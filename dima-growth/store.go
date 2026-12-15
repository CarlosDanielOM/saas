package main

import (
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

//go:embed measurements.sql
var measurementSchema string

//go:embed enrollment.sql
var enrollmentSchema string

//go:embed metrics.sql
var metricSchema string

//go:embed observations.sql
var observationSchema string

//go:embed commercial.sql
var commercialSchema string

const (
	startupTimeout    = 30 * time.Second
	attemptTimeout    = 5 * time.Second
	schemaLockKey     = int64(0x6772_6f77_7468) // "growth"
	cleanupInterval   = time.Hour
	cleanupBatchSize  = 5000
	cleanupMaxBatches = 200 // per table per run: at most 1M rows, then the next run continues
	ingestAttempts    = 3
)

var errNotReady = errors.New("database not ready")

// conflictError is a 409: an event_id reused with different content, or an
// anonymous ref already linked to a different creator.
type conflictError struct {
	Index  int
	Reason string
}

func (e *conflictError) Error() string {
	if e.Index < 0 {
		return e.Reason
	}
	return fmt.Sprintf("events[%d]: %s", e.Index, e.Reason)
}

type ingestResult struct {
	Accepted     int `json:"accepted"`
	Deduplicated int `json:"deduplicated"`
}

type pgStore struct {
	pool atomic.Pointer[pgxpool.Pool]
}

func poolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New(envDatabase + " is not a valid PostgreSQL connection string")
	}
	cfg.MaxConns = 4
	cfg.MinConns = 0
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = attemptTimeout
	rp := cfg.ConnConfig.RuntimeParams
	rp["application_name"] = "dima-growth"
	rp["statement_timeout"] = "10000"
	rp["lock_timeout"] = "5000"
	rp["idle_in_transaction_session_timeout"] = "15000"
	return cfg, nil
}

// connect retries until PostgreSQL accepts the schema, for at most timeout.
func (s *pgStore) connect(ctx context.Context, cfg *pgxpool.Config, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg) // lazy: does not dial yet
	if err != nil {
		return errors.New("cannot create database pool")
	}
	backoff := 500 * time.Millisecond
	for attempt := 1; ; attempt++ {
		actx, acancel := context.WithTimeout(ctx, attemptTimeout)
		err = applySchema(actx, pool)
		acancel()
		if err == nil {
			s.pool.Store(pool)
			return nil
		}
		slog.Warn("database not ready", "attempt", attempt, "reason", safeErr(err))
		select {
		case <-ctx.Done():
			pool.Close()
			return fmt.Errorf("database not ready within %s (%s)", timeout, safeErr(err))
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 3*time.Second)
	}
}

func applySchema(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockKey); err != nil {
		return err
	}
	// No arguments: pgx sends this as one simple-protocol multi-statement query.
	if _, err := tx.Exec(ctx, schemaSQL+"\n"+wrapSchema+"\n"+measurementSchema+"\n"+policySchema+"\n"+enrollmentSchema+"\n"+metricSchema+"\n"+commercialSchema+"\n"+experimentSchema+"\n"+insightIndexes+"\n"+observationSchema+"\n"+replaySchema); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *pgStore) close() {
	if p := s.pool.Load(); p != nil {
		p.Close()
	}
}

func (s *pgStore) ready(ctx context.Context) error {
	p := s.pool.Load()
	if p == nil {
		return errNotReady
	}
	return p.Ping(ctx)
}

const insertObservationSQL = `
INSERT INTO growth_stream_observations(event_id,occurred_at,fingerprint,creator_ref,creator_digest,platform,channel_ref,stream_ref,bot_state,plan_at_use)
SELECT $1,$2::timestamptz,$3::bytea,$4,sha256(convert_to('creator:'||$4,'UTF8')),$5,$6,$7,$8,NULLIF($9,'')
WHERE NOT EXISTS (SELECT FROM growth_events WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_module_metrics WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_enrollment_events WHERE event_id=$1)
ON CONFLICT (event_id) DO NOTHING`

const insertEventSQL = `
INSERT INTO growth_events (event_id, type, occurred_at, fingerprint, anon_ref, creator_ref, channel_ref,
    stream_ref, platform, scope, module, source, campaign, activity_count,
    tts_characters,voice_tier,overlay_seconds,stream_seconds,command_kind,moderation_action,moderation_reason,initiator,input_origin,measured_by,credits_spent,plan_at_use)
SELECT $1, $2, $3::timestamptz, $4::bytea, NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''),
    NULLIF($10, ''), NULLIF($11, ''), NULLIF($12, ''), NULLIF($13, ''), NULLIF($14, 0),
    NULLIF($15,0),NULLIF($16,''),NULLIF($17,0),NULLIF($18,0),NULLIF($19,''),NULLIF($20,''),NULLIF($21,''),NULLIF($22,''),NULLIF($23,''),NULLIF($24,''),NULLIF($25,0),NULLIF($26,'')
WHERE NOT EXISTS (SELECT FROM growth_enrollment_events WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_module_metrics WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_stream_observations WHERE event_id=$1)
ON CONFLICT (event_id) DO NOTHING`

const insertEnrollmentSQL = `
INSERT INTO growth_enrollment_events (event_id,type,occurred_at,fingerprint,anon_ref,creator_ref,platform,channel_ref,account_role,module)
SELECT $1,$2,$3::timestamptz,$4::bytea,NULLIF($5,''),NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),NULLIF($10,'')
WHERE NOT EXISTS (SELECT FROM growth_events WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_module_metrics WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_stream_observations WHERE event_id=$1)
ON CONFLICT (event_id) DO NOTHING`

const insertMetricSQL = `
INSERT INTO growth_module_metrics (event_id,occurred_at,fingerprint,creator_ref,platform,channel_ref,stream_ref,scope,module,metric,value)
SELECT $1,$2::timestamptz,$3::bytea,NULLIF($4,''),$5,$6,NULLIF($7,''),$8,$9,$10,$11::integer
WHERE NOT EXISTS (SELECT FROM growth_events WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_enrollment_events WHERE event_id=$1)
  AND NOT EXISTS (SELECT FROM growth_stream_observations WHERE event_id=$1)
ON CONFLICT (event_id) DO NOTHING`

const upsertLinkSQL = `
INSERT INTO growth_identity_links AS l (anon_ref, creator_ref, linked_at)
VALUES ($1, $2, $3)
ON CONFLICT (anon_ref) DO UPDATE SET linked_at = GREATEST(l.linked_at, EXCLUDED.linked_at)
WHERE l.creator_ref = EXCLUDED.creator_ref`

// ingest stores the batch all-or-none. Retries on deadlock/serialization.
func (s *pgStore) ingest(ctx context.Context, events []Event) (ingestResult, error) {
	pool := s.pool.Load()
	if pool == nil {
		return ingestResult{}, errNotReady
	}
	var err error
	for attempt := 1; attempt <= ingestAttempts; attempt++ {
		var res ingestResult
		res, err = ingestOnce(ctx, pool, events)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "growth_stream_end_once" {
			return ingestResult{}, &conflictError{Index: -1, Reason: "stream end was already recorded"}
		}
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return res, err
		}
	}
	return ingestResult{}, err
}

func ingestOnce(ctx context.Context, pool *pgxpool.Pool, events []Event) (ingestResult, error) {
	var res ingestResult
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return res, err
	}
	defer tx.Rollback(context.Background())

	if err := guardErasure(ctx, tx, events); err != nil {
		return res, err
	}

	if err := guardAnalytics(ctx, tx, events); err != nil {
		return res, err
	}
	// All runtime tables share the /events ID space. Lock in a consistent order
	// before checking the other tables in a fresh READ COMMITTED statement.
	// A hash collision only serializes the two IDs. Product IDs stay separate.
	var ids []string
	for _, e := range events {
		if e.Type != "product_action" {
			ids = append(ids, e.ID)
		}
	}
	if len(ids) != 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1,k)
 FROM (SELECT DISTINCT hashtext(id) AS k FROM unnest($1::text[]) AS ids(id) ORDER BY k) keys`, ids); err != nil {
			return res, err
		}
	}
	// 1. Insert every event; RowsAffected 0 means the event_id already exists
	// (earlier request or earlier in this batch).
	b := &pgx.Batch{}
	for i := range events {
		e := &events[i]
		if e.Type == "product_action" {
			b.Queue(insertProductSQL, e.ID, e.CreatorRef, productOrigin(e.ProductAction), e.ProductAction, e.OccurredAt, e.fingerprint[:])
			continue
		}
		if e.Type == "stream_observed" {
			b.Queue(insertObservationSQL, e.ID, e.OccurredAt, e.fingerprint[:], e.CreatorRef, e.Platform, e.ChannelRef, e.StreamRef, e.BotState, e.PlanAtUse)
			continue
		}
		if e.Type == "module_metric" {
			b.Queue(insertMetricSQL, e.ID, e.OccurredAt, e.fingerprint[:], e.CreatorRef, e.Platform, e.ChannelRef,
				e.StreamRef, e.Scope, e.Module, e.Metric, e.Value)
			continue
		}
		if enrollmentTypes[e.Type] {
			b.Queue(insertEnrollmentSQL, e.ID, e.Type, e.OccurredAt, e.fingerprint[:], e.AnonRef, e.CreatorRef,
				e.Platform, e.ChannelRef, e.AccountRole, e.Module)
			continue
		}
		b.Queue(insertEventSQL, e.ID, e.Type, e.OccurredAt, e.fingerprint[:], e.AnonRef, e.CreatorRef,
			e.ChannelRef, e.StreamRef, e.Platform, e.Scope, e.Module, e.Source, e.Campaign, e.Count,
			e.TTSCharacters, e.VoiceTier, e.OverlaySeconds, e.StreamSeconds, e.CommandKind, e.Action, e.Reason, e.Initiator, e.InputOrigin, e.MeasuredBy, e.CreditsSpent, e.PlanAtUse)
	}
	inserted := make([]bool, len(events))
	var existing []string
	if err := runBatch(ctx, tx, b, func(i int, tag pgconn.CommandTag) {
		inserted[i] = tag.RowsAffected() == 1
		if !inserted[i] {
			existing = append(existing, events[i].ID)
		}
	}); err != nil {
		return res, err
	}

	// 2. Duplicates must match the stored fingerprint exactly.
	if len(existing) > 0 {
		stored := make(map[string][]byte, len(existing))
		lookup := `SELECT event_id, fingerprint FROM growth_events WHERE event_id = ANY($1)
 UNION ALL SELECT event_id, fingerprint FROM growth_stream_observations WHERE event_id = ANY($1)
 UNION ALL SELECT event_id, fingerprint FROM growth_module_metrics WHERE event_id = ANY($1)
 UNION ALL SELECT event_id, fingerprint FROM growth_enrollment_events WHERE event_id = ANY($1)`
		if len(ids) == 0 {
			lookup = `SELECT event_id,fingerprint FROM growth_product_events WHERE event_id=ANY($1)`
		}
		rows, err := tx.Query(ctx, lookup, existing)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var id string
			var fp []byte
			if err := rows.Scan(&id, &fp); err != nil {
				rows.Close()
				return res, err
			}
			stored[id] = fp
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return res, err
		}
		for i := range events {
			if inserted[i] {
				continue
			}
			fp, ok := stored[events[i].ID]
			if !ok {
				return res, errRetry // removed concurrently (retention); retry the batch
			}
			if !bytes.Equal(fp, events[i].fingerprint[:]) {
				return res, &conflictError{Index: i, Reason: "event_id was already used for a different event"}
			}
		}
	}

	// 3. Identity links for newly stored signup/link events.
	lb := &pgx.Batch{}
	var linkIdx []int
	for i := range events {
		if inserted[i] && events[i].linksIdentity() {
			lb.Queue(upsertLinkSQL, events[i].AnonRef, events[i].CreatorRef, events[i].OccurredAt)
			linkIdx = append(linkIdx, i)
		}
	}
	if len(linkIdx) > 0 {
		var conflict *conflictError
		if err := runBatch(ctx, tx, lb, func(j int, tag pgconn.CommandTag) {
			if tag.RowsAffected() == 0 && conflict == nil {
				conflict = &conflictError{Index: linkIdx[j], Reason: "anon_ref is already linked to a different creator"}
			}
		}); err != nil {
			return res, err
		}
		if conflict != nil {
			return res, conflict
		}
	}

	// Only newly claimed IDs contribute to the recap, even after re-batching.
	var activity []string
	for i, e := range events {
		if inserted[i] && (e.Type == "module_used" || e.Type == "stream_ended") && e.CreatorRef != "" {
			activity = append(activity, e.ID)
		}
	}
	if err := recordWrap(ctx, tx, activity); err != nil {
		return res, err
	}

	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	for i := range events {
		if inserted[i] {
			res.Accepted++
		} else {
			res.Deduplicated++
		}
	}
	return res, nil
}

func runBatch(ctx context.Context, tx pgx.Tx, b *pgx.Batch, each func(int, pgconn.CommandTag)) error {
	br := tx.SendBatch(ctx, b)
	for i := 0; i < b.Len(); i++ {
		tag, err := br.Exec()
		if err != nil {
			br.Close()
			return err
		}
		each(i, tag)
	}
	return br.Close()
}

var errRetry = errors.New("retry")

func retryable(err error) bool {
	if errors.Is(err, errRetry) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "40P01" || pgErr.Code == "40001"
	}
	return false
}

// cleanupLoop enforces the five-year retention once at start and then hourly.
func (s *pgStore) cleanupLoop(ctx context.Context) {
	t := time.NewTicker(cleanupInterval)
	defer t.Stop()
	for {
		if n, err := s.cleanup(ctx, time.Now()); err != nil {
			if ctx.Err() == nil {
				slog.Warn("retention cleanup failed", "reason", safeErr(err))
			}
		} else if n > 0 {
			slog.Info("retention cleanup", "rows_deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const (
	deleteOldDailySQL = `
DELETE FROM growth_wrap_daily WHERE day < $1 AND ctid IN
    (SELECT ctid FROM growth_wrap_daily WHERE day < $1 ORDER BY day LIMIT $2)`
	deleteOldStreamsSQL = `
DELETE FROM growth_wrap_streams WHERE last_day < $1 AND ctid IN
    (SELECT ctid FROM growth_wrap_streams WHERE last_day < $1 ORDER BY last_day LIMIT $2)`
	deleteErasedSQL = `DELETE FROM growth_erased WHERE digest IN
    (SELECT digest FROM growth_erased WHERE erased_at < $1 ORDER BY erased_at LIMIT $2) AND erased_at < $1`
	deleteOldEventsSQL = `
DELETE FROM growth_events WHERE event_id IN (
    SELECT event_id FROM growth_events WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2)`
	deleteOldEnrollmentSQL = `
DELETE FROM growth_enrollment_events WHERE event_id IN (
    SELECT event_id FROM growth_enrollment_events WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2) AND occurred_at < $1`
	deleteOldObservationsSQL = `
DELETE FROM growth_stream_observations WHERE event_id IN (
    SELECT event_id FROM growth_stream_observations WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2) AND occurred_at < $1`
	deleteOldMetricsSQL = `
DELETE FROM growth_module_metrics WHERE event_id IN (
    SELECT event_id FROM growth_module_metrics WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2) AND occurred_at < $1`
	deleteOldCommercialSQL = `
DELETE FROM growth_commercial_events WHERE event_id IN (
    SELECT event_id FROM growth_commercial_events WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2) AND occurred_at < $1`
	deleteOldLinksSQL = `
DELETE FROM growth_identity_links WHERE anon_ref IN (
    SELECT anon_ref FROM growth_identity_links WHERE linked_at < $1 ORDER BY linked_at LIMIT $2) AND linked_at < $1`
)

// cleanup deletes rows older than the retention window in small indexed batches.
func (s *pgStore) cleanup(ctx context.Context, now time.Time) (int64, error) {
	pool := s.pool.Load()
	if pool == nil {
		return 0, errNotReady
	}
	var total int64
	for _, q := range []string{deleteOldEventsSQL, deleteOldEnrollmentSQL, deleteOldMetricsSQL, deleteOldObservationsSQL, deleteOldCommercialSQL, deleteOldExposuresSQL, deleteOldLinksSQL, deleteOldDailySQL, deleteOldStreamsSQL, deleteErasedSQL, deleteOldProductsSQL, deleteOldReplaysSQL, deleteOldReplaySessionsSQL} {
		cutoff := historyStart(now)
		if q == deleteOldReplaysSQL || q == deleteOldReplaySessionsSQL {
			cutoff = now.Add(-replayTTL)
		}
		for i := 0; i < cleanupMaxBatches; i++ {
			qctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			tag, err := pool.Exec(qctx, q, cutoff, cleanupBatchSize)
			cancel()
			if err != nil {
				return total, err
			}
			total += tag.RowsAffected()
			if tag.RowsAffected() < cleanupBatchSize {
				break
			}
		}
	}
	return total, nil
}

// safeErr describes an error without connection strings, hosts, users or data.
func safeErr(err error) string {
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return "database certificate verification failed"
	}
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &pgErr):
		return "sqlstate " + pgErr.Code
	case errors.Is(err, errNotReady):
		return "not ready"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "network error (" + opErr.Op + ")"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns lookup failed"
	}
	return "database unavailable"
}
