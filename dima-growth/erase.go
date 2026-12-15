package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// A separate transaction lock serializes rare erasures with ingest. Readers
// remain independent and concurrent ingestion uses compatible shared locks.
const eraseLock int64 = 0x67726f776572

func guardErasure(ctx context.Context, tx pgx.Tx, events []Event) error {
	var keys []string
	for _, e := range events {
		if e.CreatorRef != "" {
			keys = append(keys, "creator:"+e.CreatorRef)
		}
		if e.AnonRef != "" {
			keys = append(keys, "anon:"+e.AnonRef)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared($1)", eraseLock); err != nil {
		return err
	}
	// Separate READ COMMITTED statement sees any deletion that held the lock.
	var blocked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM unnest($1::text[]) AS refs(k)
        JOIN growth_erased ON digest=sha256(convert_to(k,'UTF8')))`, keys).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return &conflictError{Index: -1, Reason: "identity unavailable"}
	}
	return nil
}

func (s *pgStore) erase(ctx context.Context, ref string) error {
	pool := s.pool.Load()
	if pool == nil {
		return errNotReady
	}
	var err error
	for attempt := 0; attempt < ingestAttempts; attempt++ {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", eraseLock); err != nil {
				return err
			}
			// Capture linked visitors before removing their links. No account
			// data survives beyond the minimal hashed replay blocklist.
			for _, sql := range []string{
				`INSERT INTO growth_erased(digest)
                    SELECT sha256(convert_to('creator:'||$1,'UTF8'))
                    UNION ALL SELECT sha256(convert_to('anon:'||anon_ref,'UTF8'))
                    FROM growth_identity_links WHERE creator_ref=$1
                    ON CONFLICT DO NOTHING`,
				`DELETE FROM growth_events WHERE type='visit' AND anon_ref IN
                    (SELECT anon_ref FROM growth_identity_links WHERE creator_ref=$1)`,
				`DELETE FROM growth_enrollment_events WHERE type='registration_started' AND anon_ref IN
                    (SELECT anon_ref FROM growth_identity_links WHERE creator_ref=$1)`,
				`DELETE FROM growth_enrollment_events WHERE creator_ref=$1`,
				`DELETE FROM growth_events WHERE creator_ref=$1`,
				`DELETE FROM growth_module_metrics WHERE creator_ref=$1`,
				`DELETE FROM growth_product_events WHERE creator_ref=$1`,
				`DELETE FROM growth_commercial_events WHERE creator_ref=$1`,
				eraseExperimentsSQL,
				eraseReplaysSQL,
				`DELETE FROM growth_stream_observations WHERE creator_ref=$1`,
				`DELETE FROM growth_preferences WHERE creator_ref=$1`,
				`DELETE FROM growth_wrap_daily WHERE creator_ref=$1`,
				`DELETE FROM growth_wrap_streams WHERE creator_ref=$1`,
				`DELETE FROM growth_identity_links WHERE creator_ref=$1`,
			} {
				if _, err := tx.Exec(ctx, sql, ref); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil || !retryable(err) || ctx.Err() != nil {
			break
		}
	}
	return err
}

func (s *server) handleErase(w http.ResponseWriter, r *http.Request) {
	if !s.eraseEnabled {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "erasure unavailable")
		return
	}
	if !authorized(r, s.eraseHash) {
		unauthorized(w)
		return
	}
	ref := r.Header.Get("X-Creator-Ref")
	if len(r.Header.Values("X-Creator-Ref")) != 1 || !isLowerHex(ref, 64) || r.URL.RawQuery != "" || r.ContentLength != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "one creator header and no body required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.store.erase(ctx, ref); err != nil {
		slog.Error("creator erasure failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "erasure unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"erased": true})
}
