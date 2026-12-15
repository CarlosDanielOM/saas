package main

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed creator_timeline.sql
var creatorTimelineTail string

const timelineLimit = 300

type timelineEvent struct {
	At          time.Time         `json:"at"`
	Kind        string            `json:"kind"`
	Platform    string            `json:"platform,omitempty"`
	Module      string            `json:"module,omitempty"`
	Action      string            `json:"action,omitempty"`
	State       string            `json:"state,omitempty"`
	Modules     *map[string]int64 `json:"modules,omitempty"`
	Count       *int64            `json:"count,omitempty"`
	EndedAt     *time.Time        `json:"ended_at,omitempty"`
	Plan        string            `json:"plan,omitempty"`
	Status      string            `json:"status,omitempty"`
	AmountCents *int64            `json:"amount_cents,omitempty"`
	Session     string            `json:"session,omitempty"`
	Errors      *int              `json:"errors,omitempty"`
	Repeats     *int              `json:"repeats,omitempty"`
}

type creatorTimeline struct {
	Window    engagementWindow `json:"window"`
	Truncated bool             `json:"truncated"`
	Events    []timelineEvent  `json:"events"`
}

type timelineStore interface {
	creatorTimeline(context.Context, int, time.Time, string) (*creatorTimeline, error)
}

func (s *server) handleCreatorTimeline(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, ok := windowDays(w, r, true)
	if !ok {
		return
	}
	refs := r.Header.Values("X-Creator-Ref")
	if len(refs) != 1 || !isLowerHex(refs[0], 64) {
		writeError(w, 400, "invalid_request", "expected one creator header")
		return
	}
	if store, ok := s.store.(timelineStore); ok {
		ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
		defer cancel()
		report, err := store.creatorTimeline(ctx, days, s.now(), refs[0])
		if err == nil {
			writeJSON(w, 200, report)
			return
		}
		slog.Error("creator timeline failed", "reason", safeErr(err))
	}
	writeError(w, 503, "unavailable", "timeline unavailable")
}

func (s *pgStore) creatorTimeline(ctx context.Context, days int, now time.Time, creator string) (*creatorTimeline, error) {
	if !isLowerHex(creator, 64) || days < 7 || days > maxEngagementDays {
		return nil, invalid("invalid timeline scope")
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	if start := historyStart(to); from.Before(start) {
		from = start
	}
	query, args := engagementQuery(from, to, creator)
	prefix, _, ok := strings.Cut(query, creatorProjectionCut)
	if !ok || strings.Count(prefix, "AND creator_ref = $3") != 4 {
		return nil, errors.New("missing creator filters in timeline")
	}
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, prefix+creatorTimelineTail, append(args, timelineLimit+1)...)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[timelineEvent])
	if err != nil {
		return nil, err
	}
	// PostgreSQL renders timestamps in JSON using the database session's
	// time zone. Admin always receives UTC, including for grouped rows.
	for i := range events {
		events[i].At = events[i].At.UTC()
		if events[i].EndedAt != nil {
			end := events[i].EndedAt.UTC()
			events[i].EndedAt = &end
		}
	}
	sessions, more, err := readReplaySessions(ctx, tx, creator, to)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	for _, session := range sessions {
		events = append(events, timelineEvent{At: session.StartedAt, Kind: "replay", Session: session.ID, Errors: &session.Errors, Repeats: &session.Repeats})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.After(events[j].At) })
	if len(events) > timelineLimit {
		more = true
		events = events[:timelineLimit]
	}
	if events == nil {
		events = []timelineEvent{}
	}
	return &creatorTimeline{Window: engagementWindow{From: from, To: to, Days: days}, Truncated: more, Events: events}, nil
}
