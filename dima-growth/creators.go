package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The owner creator list is the one private report that returns a
// pseudonymous creator_ref per row, so the API can resolve the owner's view.
// It carries no names, channel, stream or event IDs. Each row's stream
// figures are the engagement definitions for that creator alone: step 2 is
// built from engagement.sql itself, not a copy of it.

//go:embed creators.sql
var creatorsSQL string

//go:embed creators_streams.sql
var creatorStreamsTail string

const maxCreatorRows = 2000

// Markers in engagement.sql that the per-creator statement depends on: the
// creator filter on its four scans and the line where its aggregate
// projection starts. A change there fails TestCreatorStreamsQuery.
const (
	creatorFilterMarker  = "{{creator}}"
	creatorFilter        = "AND creator_ref = ANY($3::text[])"
	creatorProjectionCut = "-- engagement:aggregate-projection"
)

var creatorStreamsSQL, errCreatorStreams = buildCreatorStreams(engagementSQL)

// buildCreatorStreams keeps engagement's CTEs, limits their four scans to the
// listed creators and replaces the aggregate projection with the per-creator
// one.
func buildCreatorStreams(base string) (string, error) {
	shared, _, found := strings.Cut(base, creatorProjectionCut)
	if !found || strings.Count(base, creatorProjectionCut) != 1 || strings.Count(shared, creatorFilterMarker) != 4 {
		return "", errors.New("engagement statement does not match the creator report")
	}
	return strings.ReplaceAll(shared, creatorFilterMarker, creatorFilter) + creatorStreamsTail, nil
}

// creatorRow: stream states are exclusive and add up to streams. Uses and
// modules count every attributed use, offline included; live_modules only
// stream-linked use. Maps hold positive counts only.
type creatorRow struct {
	CreatorRef    string           `json:"creator_ref"`
	Active        bool             `json:"active"`
	Previous      bool             `json:"previous"`
	EnabledOnly   bool             `json:"enabled_only"`
	LastActiveAt  *time.Time       `json:"last_active_at"`
	Streams       int64            `json:"streams"`
	Used          int64            `json:"used"`
	QuietEnabled  int64            `json:"quiet_enabled"`
	Disabled      int64            `json:"disabled"`
	Unknown       int64            `json:"unknown"`
	Seconds       float64          `json:"seconds"`
	LongestStreak int64            `json:"longest_streak"`
	Uses          int64            `json:"uses"`
	Modules       map[string]int64 `json:"modules"`
	LiveModules   map[string]int64 `json:"live_modules"`
	Credits       int64            `json:"credits"`
	CostUSD       *float64         `json:"cost_usd"`
	MissingCosts  int64            `json:"missing_costs"`
}

type creatorsReport struct {
	Window    engagementWindow `json:"window"`
	Truncated bool             `json:"truncated"`
	Creators  []creatorRow     `json:"creators"`
}

// creatorsStore is implemented by pgStore. Handlers answer 503 for a
// backend without it.
type creatorsStore interface {
	creators(ctx context.Context, days int, now time.Time) (*creatorsReport, error)
}

func (s *server) creatorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/creators", s.handleCreators)
}

func (s *server) handleCreators(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, ok := reportDays(w, r) // also refuses any creator header
	if !ok {
		return
	}
	store, ok := s.store.(creatorsStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "creators unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := store.creators(ctx, days, s.now())
	if err != nil {
		slog.Error("creator report failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "creators unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// creators reads one repeatable-read snapshot: the ordered list first, then
// the figures for at most maxCreatorRows creators. The window and visibility
// are engagement's; the previous window has the same length and ends just
// before it, never before retained history.
func (s *pgStore) creators(ctx context.Context, days int, now time.Time) (*creatorsReport, error) {
	if days < 1 || days > maxEngagementDays {
		return nil, invalid("days must be between 1 and %d", maxEngagementDays)
	}
	if errCreatorStreams != nil {
		return nil, errCreatorStreams
	}
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	start := historyStart(to)
	if from.Before(start) {
		from = start
	}
	previous := from.Add(-to.Sub(from))
	if previous.Before(start) {
		previous = start
	}
	out := &creatorsReport{Window: engagementWindow{From: from, To: to, Days: days}, Creators: []creatorRow{}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	if err := out.readMembers(ctx, tx, from, to, previous); err != nil {
		return nil, err
	}
	if err := out.readFigures(ctx, tx, from, to); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out.finish()
	return out, nil
}

func (out *creatorsReport) readMembers(ctx context.Context, tx pgx.Tx, from, to, previous time.Time) error {
	rows, err := tx.Query(ctx, creatorsSQL, from, to, previous, maxCreatorRows+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c creatorRow
		if err := rows.Scan(&c.CreatorRef, &c.Active, &c.Previous, &c.EnabledOnly, &c.LastActiveAt); err != nil {
			return err
		}
		if c.LastActiveAt != nil {
			t := c.LastActiveAt.UTC()
			c.LastActiveAt = &t
		}
		out.Creators = append(out.Creators, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(out.Creators) > maxCreatorRows {
		out.Truncated = true
		out.Creators = out.Creators[:maxCreatorRows]
	}
	return nil
}

// readFigures fills the listed rows in order; the statement returns exactly
// one row per listed creator.
func (out *creatorsReport) readFigures(ctx context.Context, tx pgx.Tx, from, to time.Time) error {
	if len(out.Creators) == 0 {
		return nil
	}
	refs := make([]string, len(out.Creators))
	for i, c := range out.Creators {
		refs[i] = c.CreatorRef
	}
	rows, err := tx.Query(ctx, creatorStreamsSQL, from, to, refs)
	if err != nil {
		return err
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		if i == len(out.Creators) {
			return errors.New("creator figures returned extra rows")
		}
		c := &out.Creators[i]
		var ref string
		if err := rows.Scan(&ref, &c.Streams, &c.Used, &c.QuietEnabled, &c.Disabled, &c.Unknown, &c.Seconds,
			&c.LongestStreak, &c.Uses, &c.Modules, &c.LiveModules, &c.Credits, &c.CostUSD, &c.MissingCosts); err != nil {
			return err
		}
		if ref != c.CreatorRef {
			return errors.New("creator figures out of order")
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(out.Creators) {
		return fmt.Errorf("creator figures returned %d of %d rows", i, len(out.Creators))
	}
	return nil
}

// finish keeps maps non-null and only known modules with positive counts.
func (out *creatorsReport) finish() {
	if out.Creators == nil {
		out.Creators = []creatorRow{}
	}
	for i := range out.Creators {
		c := &out.Creators[i]
		c.Modules = creatorModules(c.Modules)
		c.LiveModules = creatorModules(c.LiveModules)
	}
}

func creatorModules(in map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for name, n := range in {
		if modules[name] && n > 0 {
			out[name] = n
		}
	}
	return out
}
