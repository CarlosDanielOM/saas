package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Nullable quantities distinguish a measured zero from a missing observation.
type commercialEvent struct {
	ID, Type, CreatorRef, Plan       string
	OccurredAt                       time.Time
	SubscriptionRef, Cadence, Status string
	PeriodEnd                        *time.Time
	AmountCents, Credits, CostNanos  *int64
	Feature, Kind                    string
	fingerprint                      [32]byte
}

var (
	commercialFields     = set("event_id", "type", "creator_ref", "plan", "occurred_at", "subscription_ref", "cadence", "status", "period_end", "amount_cents", "credits", "cost_nanos", "feature", "kind")
	commercialNumbers    = set("amount_cents", "credits", "cost_nanos")
	commercialPlans      = set("free", "premium", "pro", "unknown")
	subscriptionStatuses = set("trialing", "active", "past_due", "canceling", "ended")
	commercialFeatures   = set("tts", "ai", "moderation", "clips", "other")
	grantKinds           = set("pack", "plan", "other")
	commercialVariants   = map[string]map[string]bool{
		"subscription_paid":  set("subscription_ref", "cadence", "period_end", "amount_cents"),
		"subscription_state": set("subscription_ref", "cadence", "status", "period_end", "amount_cents"),
		"pack_paid":          set("amount_cents", "credits"),
		"usage":              set("credits", "cost_nanos", "feature"),
		"grant":              set("credits", "kind"),
		"debit":              set("credits"),
	}
	commercialCommon = set("event_id", "type", "creator_ref", "plan", "occurred_at")
)

func parseCommercialEvents(body []byte, now time.Time) ([]commercialEvent, error) {
	return parseBatch(body, now, commercialFields, commercialNumbers, buildCommercialEvent)
}

// time.Parse accepts a zone hour of 24 and minute of 60. Both are invalid
// RFC 3339 offsets. The end of a billing period can be in the future.
func validCommercialTime(s string) bool {
	if !rfc3339Shape.MatchString(s) {
		return false
	}
	n := len(s)
	return s[n-1] == 'Z' || (s[n-5:n-3] <= "23" && s[n-2:] <= "59")
}

func buildCommercialEvent(f map[string]string, idx int, now time.Time) (commercialEvent, error) {
	e := commercialEvent{
		ID: f["event_id"], Type: f["type"], CreatorRef: f["creator_ref"], Plan: f["plan"],
		SubscriptionRef: f["subscription_ref"], Cadence: f["cadence"], Status: f["status"],
		Feature: f["feature"], Kind: f["kind"],
	}
	allowed := commercialVariants[e.Type]
	if allowed == nil || !isLowerHex(e.ID, 32) || !isLowerHex(e.CreatorRef, 64) || !commercialPlans[e.Plan] {
		return e, invalid("events[%d]: invalid commercial event identity, type or plan", idx)
	}
	for name := range f {
		if !commercialCommon[name] && !allowed[name] {
			return e, invalid("events[%d]: field not allowed for commercial event type", idx)
		}
	}
	at, err := parseOccurredAt(f["occurred_at"], now)
	if err != nil || !validCommercialTime(f["occurred_at"]) {
		return e, invalid("events[%d].occurred_at: invalid event timestamp", idx)
	}
	e.OccurredAt = at
	f["occurred_at"] = at.Format(time.RFC3339Nano)
	if allowed["subscription_ref"] {
		if !isLowerHex(e.SubscriptionRef, 64) || (e.Cadence != "monthly" && e.Cadence != "yearly") ||
			(e.Plan != "premium" && e.Plan != "pro") || (e.Type == "subscription_state" && !subscriptionStatuses[e.Status]) {
			return e, invalid("events[%d]: invalid subscription", idx)
		}
		if raw, ok := f["period_end"]; ok {
			end, err := time.Parse(time.RFC3339Nano, raw)
			end = end.UTC().Truncate(time.Microsecond)
			if err != nil || !validCommercialTime(raw) || end.Year() < 1 || end.Year() > 9999 {
				return e, invalid("events[%d].period_end: invalid timestamp", idx)
			}
			e.PeriodEnd = &end
			f["period_end"] = end.Format(time.RFC3339Nano)
		}
	}
	if (e.Type == "usage" && !commercialFeatures[e.Feature]) || (e.Type == "grant" && !grantKinds[e.Kind]) {
		return e, invalid("events[%d]: invalid feature or grant kind", idx)
	}
	for _, field := range []struct {
		name  string
		value **int64
		limit uint64
		zero  bool
	}{
		{"amount_cents", &e.AmountCents, 1_000_000_000, false},
		{"credits", &e.Credits, 1_000_000_000_000, e.Type == "usage"},
		{"cost_nanos", &e.CostNanos, 100_000_000_000_000, true},
	} {
		raw, ok := f[field.name]
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n > field.limit || (!field.zero && n == 0) {
			return e, invalid("events[%d].%s: invalid integer or out of range", idx, field.name)
		}
		v := int64(n)
		*field.value = &v
	}
	if allowed["credits"] && e.Type != "pack_paid" && e.Credits == nil {
		return e, invalid("events[%d].credits: required", idx)
	}
	// String map keys sort deterministically. Integers already have a single
	// accepted spelling and both instants use UTC microsecond precision.
	canonical, err := json.Marshal(f)
	if err != nil {
		return e, invalid("events[%d]: invalid commercial fields", idx)
	}
	e.fingerprint = sha256.Sum256(canonical)
	return e, nil
}

func (s *server) handleCommercialEvents(w http.ResponseWriter, r *http.Request) {
	key, enabled := s.policyKeys["cdom_business"]
	if !enabled {
		writeError(w, 503, "unavailable", "role unavailable")
		return
	}
	if !authorized(r, key) {
		unauthorized(w)
		return
	}
	if r.URL.RawQuery != "" || len(r.Header.Values("X-Creator-Ref")) != 0 || len(r.Header.Values("X-Event-ID")) != 0 {
		writeError(w, 400, "invalid_request", "unexpected commercial event parameters")
		return
	}
	body, ok := readEventBody(w, r)
	if !ok {
		return
	}
	events, err := parseCommercialEvents(body, s.now())
	if err != nil {
		writeError(w, 400, "invalid_request", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ingestTimeout)
	defer cancel()
	res, err := s.store.ingestCommercial(ctx, events)
	writeIngestResult(w, len(events), res, err)
}

func (s *server) handleCommercial(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, msg := parseDays(r)
	if r.ContentLength != 0 || len(r.Header.Values("X-Creator-Ref")) != 0 || len(r.Header.Values("X-Event-ID")) != 0 ||
		msg != "" || (days != 7 && days != 30 && days != 90 && days != 365) ||
		(r.URL.RawQuery != "" && r.URL.RawQuery != "days="+strconv.Itoa(days)) {
		writeError(w, 400, "invalid_request", "expected only days=7, 30, 90 or 365")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := s.store.commercial(ctx, days, s.now())
	if err != nil {
		slog.Error("commercial query failed", "reason", safeErr(err))
		writeError(w, 503, "unavailable", "commercial report unavailable")
		return
	}
	writeJSON(w, 200, out)
}

const insertCommercialSQL = `
INSERT INTO growth_commercial_events (event_id,fingerprint,occurred_at,creator_ref,creator_digest,type,plan,
    subscription_ref,cadence,status,period_end,amount_cents,feature,credits,cost_nanos,kind)
VALUES ($1,$2,$3,$4,sha256(convert_to('creator:'||$4,'UTF8')),$5,$6,
    nullif($7,''),nullif($8,''),nullif($9,''),$10,$11,nullif($12,''),$13,$14,nullif($15,''))
ON CONFLICT (event_id) DO NOTHING`

func (s *pgStore) ingestCommercial(ctx context.Context, events []commercialEvent) (ingestResult, error) {
	pool := s.pool.Load()
	if pool == nil {
		return ingestResult{}, errNotReady
	}
	var err error
	for attempt := 0; attempt < ingestAttempts; attempt++ {
		var res ingestResult
		res, err = ingestCommercialOnce(ctx, pool, events)
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return res, err
		}
	}
	return ingestResult{}, err
}

func ingestCommercialOnce(ctx context.Context, pool *pgxpool.Pool, events []commercialEvent) (ingestResult, error) {
	var zero ingestResult
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(context.Background())
	identities := make([]Event, len(events))
	var subscriptions []string
	b := &pgx.Batch{}
	for i, e := range events {
		identities[i].CreatorRef = e.CreatorRef
		if e.SubscriptionRef != "" {
			subscriptions = append(subscriptions, e.SubscriptionRef)
		}
		b.Queue(insertCommercialSQL, e.ID, e.fingerprint[:], e.OccurredAt, e.CreatorRef, e.Type, e.Plan,
			e.SubscriptionRef, e.Cadence, e.Status, e.PeriodEnd, e.AmountCents, e.Feature, e.Credits, e.CostNanos, e.Kind)
	}
	if err := guardErasure(ctx, tx, identities); err != nil {
		return zero, err
	}
	if err := guardAnalytics(ctx, tx, identities); err != nil {
		return zero, err
	}
	// Serialize ownership checks for each subscription, including simultaneous
	// first observations. Lock namespace 1 is reserved for runtime event IDs.
	if len(subscriptions) > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(2,k) FROM (
		    SELECT DISTINCT hashtext(ref) AS k FROM unnest($1::text[]) s(ref) ORDER BY k
		) keys`, subscriptions); err != nil {
			return zero, err
		}
	}
	var duplicates []string
	if err := runBatch(ctx, tx, b, func(i int, tag pgconn.CommandTag) {
		if tag.RowsAffected() == 0 {
			duplicates = append(duplicates, events[i].ID)
		}
	}); err != nil {
		return zero, err
	}
	if len(duplicates) > 0 {
		rows, err := tx.Query(ctx, `SELECT event_id,fingerprint FROM growth_commercial_events WHERE event_id=ANY($1)`, duplicates)
		if err != nil {
			return zero, err
		}
		stored := make(map[string][]byte, len(duplicates))
		for rows.Next() {
			var id string
			var fp []byte
			if err := rows.Scan(&id, &fp); err != nil {
				rows.Close()
				return zero, err
			}
			stored[id] = fp
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return zero, err
		}
		for _, id := range duplicates {
			if stored[id] == nil {
				return zero, errRetry
			}
		}
		for i, e := range events {
			if fp, ok := stored[e.ID]; ok && !bytes.Equal(fp, e.fingerprint[:]) {
				return zero, &conflictError{Index: i, Reason: "event_id was already used for a different event"}
			}
		}
	}
	if len(subscriptions) > 0 {
		var conflict bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM growth_commercial_events
		    WHERE subscription_ref=ANY($1) GROUP BY subscription_ref HAVING min(creator_ref)<>max(creator_ref))`, subscriptions).Scan(&conflict)
		if err != nil {
			return zero, err
		}
		if conflict {
			return zero, &conflictError{Index: -1, Reason: "subscription unavailable"}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return ingestResult{Accepted: len(events) - len(duplicates), Deduplicated: len(duplicates)}, nil
}
