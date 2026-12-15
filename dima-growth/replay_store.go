package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Hooks for store.go cleanup and erase.go.
const (
	// Use independent bounded statements. PostgreSQL modifying CTEs in
	// the same statement would not see the just-deleted frames.
	deleteOldReplaysSQL = `
DELETE FROM growth_replay_frames WHERE (session_id,seq) IN (
    SELECT f.session_id,f.seq FROM growth_replay_sessions s JOIN growth_replay_frames f ON f.session_id=s.id
    WHERE s.started_at < $1 ORDER BY s.started_at LIMIT $2)`
	deleteOldReplaySessionsSQL = `
DELETE FROM growth_replay_sessions WHERE id IN (
    SELECT s.id FROM growth_replay_sessions s WHERE s.started_at < $1
       AND NOT EXISTS (SELECT FROM growth_replay_frames f WHERE f.session_id=s.id)
    LIMIT $2)`
	// The opt-in row cascades to every session and frame.
	eraseReplaysSQL = `DELETE FROM growth_replay_preferences WHERE creator_ref=$1`
)

const replayStateSQL = `
SELECT EXISTS (SELECT FROM growth_erased WHERE digest=sha256(convert_to('creator:'||$1::text,'UTF8'))),
       NOT EXISTS (SELECT FROM growth_preferences WHERE creator_ref=$1 AND NOT product_analytics),
       coalesce(p.enabled,false), coalesce(p.version,0)
FROM (VALUES (1)) AS one(x) LEFT JOIN growth_replay_preferences p ON p.creator_ref=$1`

// Readable sessions: a current opt-in with product analytics, inside the TTL,
// even if a trigger or cleanup has not yet removed older rows.
const replayVisibleSQL = `
 FROM growth_replay_sessions s JOIN growth_replay_preferences p USING (creator_ref)
 WHERE p.enabled AND s.version=p.version AND s.started_at >= $1
   AND EXISTS (SELECT FROM growth_replay_frames f WHERE f.session_id=s.id)
   AND NOT EXISTS (SELECT FROM growth_preferences g WHERE g.creator_ref=s.creator_ref AND NOT g.product_analytics)
   AND NOT EXISTS (SELECT FROM growth_erased e WHERE e.digest=p.creator_digest)`

const replayFrameColumns = `seq,ms,page,kind,width,height,x,y,scroll,boxes`

type replayState struct {
	erased, analytics, enabled bool
	version                    int64
}

func readReplayState(ctx context.Context, q rowQuerier, creator string) (replayState, error) {
	var st replayState
	err := q.QueryRow(ctx, replayStateSQL, creator).Scan(&st.erased, &st.analytics, &st.enabled, &st.version)
	return st, err
}

func (st replayState) effective() replayPreference {
	return replayPreference{Enabled: st.enabled && st.analytics && !st.erased, Version: st.version}
}

func replayConflict(reason string) error { return &conflictError{Index: -1, Reason: reason} }

// replayTx runs one creator's replay write. Erasure and product analytics
// changes hold the exclusive erase lock, so the state read after the shared
// lock sees their committed result; the creator lock orders that creator's
// preference changes and batches.
func (s *pgStore) replayTx(ctx context.Context, creator string, fn func(pgx.Tx) error) error {
	pool := s.pool.Load()
	if pool == nil {
		return errNotReady
	}
	var err error
	for attempt := 0; attempt < ingestAttempts; attempt++ {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared($1)", eraseLock); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::int4,hashtext($2::text))", int32(replayLockClass), creator); err != nil {
				return err
			}
			return fn(tx)
		})
		if err == nil || !retryable(err) || ctx.Err() != nil {
			break
		}
	}
	return err
}

func (s *pgStore) replayPreference(ctx context.Context, creator string) (replayPreference, error) {
	pool := s.pool.Load()
	if pool == nil {
		return replayPreference{}, errNotReady
	}
	st, err := readReplayState(ctx, pool, creator)
	if err != nil {
		return replayPreference{}, err
	}
	return st.effective(), nil
}

// setReplayPreference enables only at the current version, with product
// analytics on and no erasure. Disabling always succeeds, deletes every
// recording and never creates a row.
func (s *pgStore) setReplayPreference(ctx context.Context, creator string, want replayPreference) (replayPreference, error) {
	var out replayPreference
	err := s.replayTx(ctx, creator, func(tx pgx.Tx) error {
		st, err := readReplayState(ctx, tx, creator)
		if err != nil {
			return err
		}
		out = st.effective()
		if !want.Enabled {
			out.Enabled = false
			if _, err := tx.Exec(ctx, `DELETE FROM growth_replay_sessions WHERE creator_ref=$1`, creator); err != nil {
				return err
			}
			if !st.enabled {
				return nil
			}
			out.Version = st.version + 1
			_, err = tx.Exec(ctx, `UPDATE growth_replay_preferences SET enabled=false,version=$2 WHERE creator_ref=$1`, creator, out.Version)
			return err
		}
		switch {
		case st.erased:
			return replayConflict("identity unavailable")
		case !st.analytics:
			return replayConflict("product analytics is disabled")
		case st.enabled && (want.Version == st.version || want.Version+1 == st.version):
			return nil // already enabled, or a retry of this enable
		case want.Version != st.version:
			return replayConflict("stale replay preference")
		}
		out = replayPreference{Enabled: true, Version: st.version + 1}
		_, err = tx.Exec(ctx, `INSERT INTO growth_replay_preferences (creator_ref,creator_digest,version,enabled)
 VALUES ($1,sha256(convert_to('creator:'||$1::text,'UTF8')),$2,true)
 ON CONFLICT (creator_ref) DO UPDATE SET version=excluded.version,enabled=true`, creator, out.Version)
		return err
	})
	if err != nil {
		return replayPreference{}, err
	}
	return out, nil
}

// recordReplay stores one batch atomically. Frames already stored with the
// same content are deduplicated; new frames must follow the session's last
// seq and elapsed time.
func (s *pgStore) recordReplay(ctx context.Context, creator string, b replayBatch, now time.Time) error {
	now = now.UTC().Truncate(time.Microsecond)
	return s.replayTx(ctx, creator, func(tx pgx.Tx) error {
		st, err := readReplayState(ctx, tx, creator)
		if err != nil {
			return err
		}
		switch {
		case st.erased:
			return replayConflict("identity unavailable")
		case !st.enabled || !st.analytics:
			return errReplayDisabled
		case b.Version != st.version:
			return replayConflict("stale replay preference")
		}
		var owner string
		var version int64
		var started time.Time
		var lastSeq, lastMS int
		err = tx.QueryRow(ctx, `SELECT creator_ref,version,started_at,last_seq,last_ms FROM growth_replay_sessions
 WHERE id=$1::text::uuid FOR UPDATE`, b.Session).Scan(&owner, &version, &started, &lastSeq, &lastMS)
		fresh := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !fresh {
			return err
		}
		frames := b.Frames
		if !fresh {
			if owner != creator {
				return replayConflict("session unavailable")
			}
			if version != b.Version {
				return replayConflict("stale replay preference")
			}
			dup := 0
			for dup < len(frames) && frames[dup].Seq <= lastSeq {
				dup++
			}
			if err := sameReplayFrames(ctx, tx, b.Session, frames[:dup]); err != nil {
				return err
			}
			if frames = frames[dup:]; len(frames) == 0 {
				return nil
			}
			if now.After(started.Add(replayOpenFor)) {
				return replayConflict("session closed")
			}
			if frames[0].MS < lastMS {
				return replayConflict("elapsed time went backwards")
			}
		}
		if err := checkReplayQuota(ctx, tx, creator, len(frames), fresh, now); err != nil {
			return err
		}
		last := frames[len(frames)-1]
		if fresh {
			// Start of the session estimated from the first frame's elapsed time.
			start := now.Add(-time.Duration(frames[0].MS) * time.Millisecond)
			tag, err := tx.Exec(ctx, `INSERT INTO growth_replay_sessions (id,creator_ref,version,started_at,frame_count,last_seq,last_ms)
 VALUES ($1::text::uuid,$2,$3,$4,$5,$6,$7) ON CONFLICT (id) DO NOTHING`,
				b.Session, creator, b.Version, start, len(frames), last.Seq, last.MS)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return replayConflict("session unavailable")
			}
		} else if _, err := tx.Exec(ctx, `UPDATE growth_replay_sessions SET frame_count=frame_count+$2,last_seq=$3,last_ms=$4
 WHERE id=$1::text::uuid`, b.Session, len(frames), last.Seq, last.MS); err != nil {
			return err
		}
		return insertReplayFrames(ctx, tx, b.Session, frames)
	})
}

// checkReplayQuota bounds each creator per rolling 24 hours and, when a
// session starts, all retained frames.
func checkReplayQuota(ctx context.Context, tx pgx.Tx, creator string, frames int, fresh bool, now time.Time) error {
	var sessions, stored int64
	if err := tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(frame_count),0) FROM growth_replay_sessions
 WHERE creator_ref=$1 AND started_at >= $2`, creator, now.Add(-24*time.Hour)).Scan(&sessions, &stored); err != nil {
		return err
	}
	if (fresh && sessions >= replayDailySessions) || stored+int64(frames) > replayDailyFrames {
		return errReplayQuota
	}
	if !fresh {
		return nil
	}
	var total int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(frame_count),0) FROM growth_replay_sessions WHERE started_at >= $1`,
		now.Add(-replayTTL)).Scan(&total); err != nil {
		return err
	}
	if total+int64(frames) > replayStoredFrames {
		return errReplayQuota
	}
	return nil
}

func sameReplayFrames(ctx context.Context, tx pgx.Tx, session string, frames []replayFrame) error {
	if len(frames) == 0 {
		return nil
	}
	seqs := make([]int32, len(frames))
	for i, f := range frames {
		seqs[i] = int32(f.Seq)
	}
	rows, err := tx.Query(ctx, `SELECT `+replayFrameColumns+` FROM growth_replay_frames
 WHERE session_id=$1::text::uuid AND seq=ANY($2::int4[]) ORDER BY seq`, session, seqs)
	if err != nil {
		return err
	}
	stored, err := scanReplayFrames(rows)
	if err != nil {
		return err
	}
	if len(stored) != len(frames) {
		return replayConflict("frame sequence conflict")
	}
	for i := range frames {
		if !stored[i].equal(frames[i]) {
			return replayConflict("frame sequence conflict")
		}
	}
	return nil
}

func insertReplayFrames(ctx context.Context, tx pgx.Tx, session string, frames []replayFrame) error {
	n := len(frames)
	var ints [7][]int32 // seq, ms, width, height, x, y, scroll
	for k := range ints {
		ints[k] = make([]int32, n)
	}
	pages, kinds, boxes := make([]string, n), make([]string, n), make([][]byte, n)
	for i, f := range frames {
		for k, v := range [7]int{f.Seq, f.MS, f.Width, f.Height, f.X, f.Y, f.Scroll} {
			ints[k][i] = int32(v)
		}
		pages[i], kinds[i], boxes[i] = f.Page, f.Kind, encodeReplayBoxes(f.Boxes)
	}
	_, err := tx.Exec(ctx, `INSERT INTO growth_replay_frames (session_id,`+replayFrameColumns+`)
 SELECT $1::text::uuid,f.seq,f.ms,f.page,f.kind,f.width,f.height,f.x,f.y,f.scroll,f.boxes
 FROM unnest($2::int4[],$3::int4[],$4::text[],$5::text[],$6::int4[],$7::int4[],$8::int4[],$9::int4[],$10::int4[],$11::bytea[])
   AS f(seq,ms,page,kind,width,height,x,y,scroll,boxes)`,
		session, ints[0], ints[1], pages, kinds, ints[2], ints[3], ints[4], ints[5], ints[6], boxes)
	return err
}

func scanReplayFrames(rows pgx.Rows) ([]replayFrame, error) {
	defer rows.Close()
	out := []replayFrame{}
	for rows.Next() {
		var f replayFrame
		var raw []byte
		if err := rows.Scan(&f.Seq, &f.MS, &f.Page, &f.Kind, &f.Width, &f.Height, &f.X, &f.Y, &f.Scroll, &raw); err != nil {
			return nil, err
		}
		boxes, err := decodeReplayBoxes(raw)
		if err != nil {
			return nil, err
		}
		f.Boxes = boxes
		out = append(out, f)
	}
	return out, rows.Err()
}

func replayReadTx(ctx context.Context, s *pgStore) (pgx.Tx, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	return pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}

// replaySessions lists the latest 100 readable sessions, optionally for one
// creator. Summaries read only the light frame columns.
func (s *pgStore) replaySessions(ctx context.Context, creator string, now time.Time) ([]replaySession, bool, error) {
	tx, err := replayReadTx(ctx, s)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(context.Background())
	sessions, truncated, err := readReplaySessions(ctx, tx, creator, now)
	if err != nil {
		return nil, false, err
	}
	for i := range sessions {
		sessions[i].StartedAt = sessions[i].StartedAt.Truncate(time.Millisecond)
	}
	return sessions, truncated, tx.Commit(ctx)
}

// Timelines share the snapshot, visibility rules and summary calculation with the replay list.
func readReplaySessions(ctx context.Context, tx pgx.Tx, creator string, now time.Time) ([]replaySession, bool, error) {
	statement := `SELECT s.id::text,s.creator_ref,s.started_at` + replayVisibleSQL
	statement += " AND s.started_at <= $3"
	args := []any{now.Add(-replayTTL), replayListLimit + 1, now}
	if creator != "" {
		statement += " AND s.creator_ref=$4"
		args = append(args, creator)
	}
	rows, err := tx.Query(ctx, statement+" ORDER BY s.started_at DESC,s.id DESC LIMIT $2", args...)
	if err != nil {
		return nil, false, err
	}
	sessions := []replaySession{}
	for rows.Next() {
		var r replaySession
		if err := rows.Scan(&r.ID, &r.CreatorRef, &r.StartedAt); err != nil {
			rows.Close()
			return nil, false, err
		}
		r.StartedAt = r.StartedAt.UTC()
		sessions = append(sessions, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(sessions) == 0 {
		return sessions, false, nil
	}
	truncated := len(sessions) > replayListLimit
	if truncated {
		sessions = sessions[:replayListLimit]
	}
	ids := make([]string, len(sessions))
	for i, r := range sessions {
		ids[i] = r.ID
	}
	frames := make(map[string][]replayFrame, len(ids))
	rows, err = tx.Query(ctx, `SELECT session_id::text,ms,page,kind,x,y FROM growth_replay_frames
 WHERE session_id=ANY($1::text[]::uuid[]) ORDER BY session_id,seq`, ids)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var id string
		var f replayFrame
		if err := rows.Scan(&id, &f.MS, &f.Page, &f.Kind, &f.X, &f.Y); err != nil {
			rows.Close()
			return nil, false, err
		}
		frames[id] = append(frames[id], f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	for i := range sessions {
		summarizeReplay(&sessions[i], frames[sessions[i].ID])
	}
	return sessions, truncated, nil
}

func (s *pgStore) replaySession(ctx context.Context, id string, now time.Time) (*replayDetail, error) {
	tx, err := replayReadTx(ctx, s)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var d replayDetail
	err = tx.QueryRow(ctx, `SELECT s.id::text,s.creator_ref,s.started_at`+replayVisibleSQL+` AND s.id=$2::text::uuid`,
		now.Add(-replayTTL), id).Scan(&d.ID, &d.CreatorRef, &d.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.StartedAt = d.StartedAt.UTC().Truncate(time.Millisecond)
	rows, err := tx.Query(ctx, `SELECT `+replayFrameColumns+` FROM growth_replay_frames WHERE session_id=$1::text::uuid ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	if d.Frames, err = scanReplayFrames(rows); err != nil {
		return nil, err
	}
	summarizeReplay(&d.replaySession, d.Frames)
	return &d, tx.Commit(ctx)
}
