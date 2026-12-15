package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Creator health is the owner's private list of who may need help getting
// the bot working or has stopped using it on stream, with what was observed
// around setup, payment and cancellation. Like the creator list, each row
// carries one pseudonymous creator_ref and no other ID. Stream identity and
// states follow engagement for each period. Every figure is an observation
// of retained, visible data: no lifetime firsts, causes or predictions.
// See creator_health_rows.sql for the definitions.

//go:embed creator_health.sql
var creatorHealthSQL string

//go:embed creator_health_rows.sql
var creatorHealthRowsSQL string

const (
	maxCreatorHealthRows = 2000
	// Payments and cancellations are compared with the 14 days before them.
	creatorHealthLookback = 14 * 24 * time.Hour
)

var (
	creatorHealthFirstStreams   = set("no_setup", "waiting", "used", "quiet_enabled", "disabled", "unknown", "pending")
	creatorHealthCancelStatuses = set("canceling", "ended")
	// The configuration allowlist, sorted so the arguments are stable.
	creatorHealthModules = slices.Sorted(maps.Keys(modules))
)

// creatorHealthPeriod: stream states are exclusive and add up to streams.
// Uses and modules count stream-linked use only; active also includes
// attributed offline use or an enabled observation. Modules hold positive
// counts of allowlisted modules only.
type creatorHealthPeriod struct {
	Streams      int64            `json:"streams"`
	Used         int64            `json:"used"`
	QuietEnabled int64            `json:"quiet_enabled"`
	Disabled     int64            `json:"disabled"`
	Unknown      int64            `json:"unknown"`
	Uses         int64            `json:"uses"`
	Modules      map[string]int64 `json:"modules"`
	Active       bool             `json:"active"`
}

// creatorHealthRow: every key is always present; absent observations are
// null and lost_modules is an empty array.
type creatorHealthRow struct {
	CreatorRef    string               `json:"creator_ref"`
	Current       creatorHealthPeriod  `json:"current"`
	Previous      creatorHealthPeriod  `json:"previous"`
	LastActiveAt  *time.Time           `json:"last_active_at"`
	SetupAt       *time.Time           `json:"setup_at"`
	SetupModule   *string              `json:"setup_module"`
	FirstStreamAt *time.Time           `json:"first_stream_at"`
	FirstStream   string               `json:"first_stream"`
	SetupUsed     bool                 `json:"setup_used"`
	LostModules   []string             `json:"lost_modules"`
	SignupAt      *time.Time           `json:"signup_at"`
	PaidAt        *time.Time           `json:"paid_at"`
	CancelAt      *time.Time           `json:"cancel_at"`
	CancelStatus  *string              `json:"cancel_status"`
	BeforePaid    *creatorHealthPeriod `json:"before_paid"`
	BeforeCancel  *creatorHealthPeriod `json:"before_cancel"`
}

type creatorHealthReport struct {
	Window    engagementWindow   `json:"window"`
	Truncated bool               `json:"truncated"`
	Creators  []creatorHealthRow `json:"creators"`
}

// creatorHealthStore is implemented by pgStore. Handlers answer 503 for a
// backend without it.
type creatorHealthStore interface {
	creatorHealth(ctx context.Context, days int, now time.Time) (*creatorHealthReport, error)
}

func (s *server) creatorHealthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/creator-health", s.handleCreatorHealth)
}

func (s *server) handleCreatorHealth(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, ok := reportDays(w, r) // also refuses a body and any creator or event header
	if !ok {
		return
	}
	store, ok := s.store.(creatorHealthStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "creator health unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := store.creatorHealth(ctx, days, s.now())
	if err != nil {
		slog.Error("creator health report failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "creator health unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// creatorHealth reads one repeatable-read snapshot: the ordered list first,
// then the figures for at most maxCreatorHealthRows creators. PostgreSQL does
// the per-stream work, so memory here is bounded by the row limit and the
// module vocabulary. Windows match the creator list: the previous window has
// the same length and ends just before the current one, never before
// retained history.
func (s *pgStore) creatorHealth(ctx context.Context, days int, now time.Time) (*creatorHealthReport, error) {
	if days < 1 || days > maxEngagementDays {
		return nil, invalid("days must be between 1 and %d", maxEngagementDays)
	}
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	start := historyStart(to)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	if from.Before(start) {
		from = start
	}
	previous := from.Add(-to.Sub(from))
	if previous.Before(start) {
		previous = start
	}
	// Evidence is scanned once from the earliest period: the previous window
	// or 14 days before the window, which also covers the seven-day lookback
	// before a setup inside the window.
	scan := from.Add(-creatorHealthLookback)
	if previous.Before(scan) {
		scan = previous
	}
	if scan.Before(start) {
		scan = start
	}
	out := &creatorHealthReport{Window: engagementWindow{From: from, To: to, Days: days}, Creators: []creatorHealthRow{}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	refs, err := readCreatorHealthMembers(ctx, tx, from, to, previous)
	if err != nil {
		return nil, err
	}
	if len(refs) > maxCreatorHealthRows {
		out.Truncated = true
		refs = refs[:maxCreatorHealthRows]
	}
	if err := out.readRows(ctx, tx, refs, from, to, previous, start, scan); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if err := out.finish(); err != nil {
		return nil, err
	}
	return out, nil
}

// readCreatorHealthMembers returns at most one row more than the limit, so
// truncation is known without counting.
func readCreatorHealthMembers(ctx context.Context, tx pgx.Tx, from, to, previous time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, creatorHealthSQL, from, to, previous, maxCreatorHealthRows+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make([]string, 0, 64)
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// readRows fills the listed creators in order; the statement returns exactly
// one row per listed creator.
func (out *creatorHealthReport) readRows(ctx context.Context, tx pgx.Tx, refs []string, from, to, previous, start, scan time.Time) error {
	if len(refs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, creatorHealthRowsSQL, from, to, previous, start, refs, creatorHealthModules, scan)
	if err != nil {
		return err
	}
	defer rows.Close()
	out.Creators = make([]creatorHealthRow, 0, len(refs))
	for rows.Next() {
		i := len(out.Creators)
		if i == len(refs) {
			return errors.New("creator health returned extra rows")
		}
		var c creatorHealthRow
		if err := rows.Scan(&c.CreatorRef, &c.Current, &c.Previous, &c.LastActiveAt, &c.SetupAt, &c.SetupModule,
			&c.FirstStreamAt, &c.FirstStream, &c.SetupUsed, &c.LostModules, &c.SignupAt, &c.PaidAt, &c.CancelAt,
			&c.CancelStatus, &c.BeforePaid, &c.BeforeCancel); err != nil {
			return err
		}
		if c.CreatorRef != refs[i] {
			return errors.New("creator health rows out of order")
		}
		out.Creators = append(out.Creators, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(out.Creators) != len(refs) {
		return fmt.Errorf("creator health returned %d of %d rows", len(out.Creators), len(refs))
	}
	return nil
}

// finish keeps maps and arrays non-null, keeps only allowlisted modules with
// positive counts, renders every time in UTC and refuses any row outside the
// closed vocabulary or the null pairings the statement guarantees, so an
// unexpected value can never reach the owner API.
func (out *creatorHealthReport) finish() error {
	if out.Creators == nil {
		out.Creators = []creatorHealthRow{}
	}
	for i := range out.Creators {
		c := &out.Creators[i]
		noStream := c.FirstStream == "no_setup" || c.FirstStream == "waiting"
		if !isLowerHex(c.CreatorRef, 64) || !creatorHealthFirstStreams[c.FirstStream] ||
			(c.SetupModule != nil && !modules[*c.SetupModule]) || (c.SetupModule == nil) != (c.SetupAt == nil) ||
			(c.SetupAt == nil) != (c.FirstStream == "no_setup") || (c.FirstStreamAt == nil) != noStream ||
			(c.SetupUsed && c.FirstStream != "used") ||
			(c.CancelStatus != nil && !creatorHealthCancelStatuses[*c.CancelStatus]) ||
			(c.CancelStatus == nil) != (c.CancelAt == nil) || (c.BeforeCancel == nil) != (c.CancelAt == nil) ||
			(c.BeforePaid == nil) != (c.PaidAt == nil) {
			return errors.New("creator health row outside its closed vocabulary")
		}
		for _, p := range []*creatorHealthPeriod{&c.Current, &c.Previous, c.BeforePaid, c.BeforeCancel} {
			if p != nil {
				p.Modules = creatorModules(p.Modules)
			}
		}
		lost := make([]string, 0, len(c.LostModules))
		for _, name := range c.LostModules {
			if modules[name] {
				lost = append(lost, name)
			}
		}
		c.LostModules = lost
		for _, t := range []**time.Time{&c.LastActiveAt, &c.SetupAt, &c.FirstStreamAt, &c.SignupAt, &c.PaidAt, &c.CancelAt} {
			if *t != nil {
				v := (*t).UTC()
				*t = &v
			}
		}
	}
	return nil
}
