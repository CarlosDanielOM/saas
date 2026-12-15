package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func replayID(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n) }

func replayTestFrames(seq0, n, ms0 int, kind string) []replayFrame {
	out := make([]replayFrame, n)
	for i := range out {
		out[i] = replayFrame{Seq: seq0 + i, MS: ms0 + 100*i, Page: "commands", Kind: kind, Width: 390, Height: 844, X: 500, Y: 400,
			Boxes: []replayBox{{"button", 10, 20, 100, 40}, {"panel", 0, 100, 1000, 500}}}
	}
	return out
}

// replayRows counts the creator's opt-in rows, sessions and frames.
func replayRows(t *testing.T, s *pgStore, ctx context.Context, creator string) [3]int {
	t.Helper()
	var n [3]int
	if err := s.pool.Load().QueryRow(ctx, `SELECT (SELECT count(*) FROM growth_replay_preferences WHERE creator_ref=$1),
 (SELECT count(*) FROM growth_replay_sessions WHERE creator_ref=$1),
 (SELECT count(*) FROM growth_replay_frames f JOIN growth_replay_sessions s ON s.id=f.session_id WHERE s.creator_ref=$1)`,
		creator).Scan(&n[0], &n[1], &n[2]); err != nil {
		t.Fatal(err)
	}
	return n
}

func replayPref(t *testing.T, s *pgStore, ctx context.Context, creator string) replayPreference {
	t.Helper()
	p, err := s.replayPreference(ctx, creator)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func setReplay(t *testing.T, s *pgStore, ctx context.Context, creator string, want replayPreference) replayPreference {
	t.Helper()
	p, err := s.setReplayPreference(ctx, creator, want)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// enableReplay opts the creator in at its current version.
func enableReplay(t *testing.T, s *pgStore, ctx context.Context, creator string) int64 {
	t.Helper()
	p := setReplay(t, s, ctx, creator, replayPreference{Enabled: true, Version: replayPref(t, s, ctx, creator).Version})
	if !p.Enabled {
		t.Fatalf("enable returned %+v", p)
	}
	return p.Version
}

func recordAt(s *pgStore, ctx context.Context, creator, session string, version int64, frames []replayFrame, at time.Time) error {
	return s.recordReplay(ctx, creator, replayBatch{Session: session, Version: version, Frames: frames}, at)
}

func mustRecord(t *testing.T, s *pgStore, ctx context.Context, creator, session string, version int64, frames []replayFrame, at time.Time) {
	t.Helper()
	if err := recordAt(s, ctx, creator, session, version, frames, at); err != nil {
		t.Fatal(err)
	}
}

func wantReplayConflict(t *testing.T, err error, reason string) {
	t.Helper()
	var conflict *conflictError
	if !errors.As(err, &conflict) || conflict.Reason != reason {
		t.Fatalf("expected conflict %q, got %v", reason, err)
	}
}

func TestStoreReplayPreference(t *testing.T) {
	s, ctx := testStore(t)
	c := engRef("replay-p")
	if p := replayPref(t, s, ctx, c); p != (replayPreference{}) {
		t.Fatalf("default %+v", p)
	}
	// Disabling with no opt-in stores nothing.
	if p := setReplay(t, s, ctx, c, replayPreference{Version: 7}); p != (replayPreference{}) || replayRows(t, s, ctx, c) != [3]int{} {
		t.Fatalf("disable without opt-in %+v", p)
	}
	if _, err := s.setReplayPreference(ctx, c, replayPreference{Enabled: true, Version: 1}); err == nil {
		t.Fatal("enabled from a future version")
	}
	want := replayPreference{Enabled: true, Version: 1}
	for _, version := range []int64{0, 0, 1} { // enable, its retry, an unchanged snapshot
		if p := setReplay(t, s, ctx, c, replayPreference{Enabled: true, Version: version}); p != want {
			t.Fatalf("enable at %d: %+v", version, p)
		}
	}
	mustRecord(t, s, ctx, c, replayID(1), 1, replayTestFrames(0, 3, 0, "move"), testNow)
	// Disabling always works, even from a stale page, and deletes recordings.
	if p := setReplay(t, s, ctx, c, replayPreference{Version: 0}); p != (replayPreference{Version: 2}) || replayRows(t, s, ctx, c) != [3]int{1, 0, 0} {
		t.Fatalf("stale disable %+v %v", p, replayRows(t, s, ctx, c))
	}
	if p := setReplay(t, s, ctx, c, replayPreference{Version: 2}); p != (replayPreference{Version: 2}) {
		t.Fatalf("repeated disable bumped the version: %+v", p)
	}
	_, err := s.setReplayPreference(ctx, c, replayPreference{Enabled: true, Version: 1})
	wantReplayConflict(t, err, "stale replay preference")
	if p := setReplay(t, s, ctx, c, replayPreference{Enabled: true, Version: 2}); p != (replayPreference{Enabled: true, Version: 3}) {
		t.Fatalf("re-enable %+v", p)
	}
	if p := replayPref(t, s, ctx, c); p != (replayPreference{Enabled: true, Version: 3}) {
		t.Fatalf("stored %+v", p)
	}
}

func TestStoreReplayRequiresAnalytics(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c := ref('a')
	if _, err := setPreferences(ctx, pool, c, preferences{}); err != nil {
		t.Fatal(err)
	}
	_, err := s.setReplayPreference(ctx, c, replayPreference{Enabled: true})
	wantReplayConflict(t, err, "product analytics is disabled")
	if err := recordAt(s, ctx, c, replayID(1), 0, replayTestFrames(0, 1, 0, "open"), testNow); !errors.Is(err, errReplayDisabled) {
		t.Fatalf("recorded without an opt-in: %v", err)
	}
	if replayRows(t, s, ctx, c) != [3]int{} || replayPref(t, s, ctx, c) != (replayPreference{}) {
		t.Fatal("refused enable stored data")
	}
	if _, err := setPreferences(ctx, pool, c, preferences{Version: 1, Analytics: true, Wrapped: true}); err != nil {
		t.Fatal(err)
	}
	if v := enableReplay(t, s, ctx, c); v != 1 {
		t.Fatalf("version %d", v)
	}
}

func TestStoreReplayRevocation(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c, other := engRef("replay-r"), engRef("replay-o")
	v := enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(1), v, replayTestFrames(0, 3, 0, "move"), testNow)
	ov := enableReplay(t, s, ctx, other)
	mustRecord(t, s, ctx, other, replayID(2), ov, replayTestFrames(0, 2, 0, "move"), testNow)

	// Turning product analytics off deletes recordings and revokes the opt-in.
	if _, err := setPreferences(ctx, pool, c, preferences{}); err != nil {
		t.Fatal(err)
	}
	if p := replayPref(t, s, ctx, c); p != (replayPreference{Version: 2}) || replayRows(t, s, ctx, c) != [3]int{1, 0, 0} {
		t.Fatalf("after analytics off %+v %v", p, replayRows(t, s, ctx, c))
	}
	if replayRows(t, s, ctx, other) != [3]int{1, 1, 2} {
		t.Fatal("revocation touched another creator")
	}
	if err := recordAt(s, ctx, c, replayID(3), v, replayTestFrames(0, 1, 0, "open"), testNow); !errors.Is(err, errReplayDisabled) {
		t.Fatalf("recorded after revocation: %v", err)
	}
	// Analytics back on does not restore replay.
	if _, err := setPreferences(ctx, pool, c, preferences{Version: 1, Analytics: true, Wrapped: true}); err != nil {
		t.Fatal(err)
	}
	if p := replayPref(t, s, ctx, c); p != (replayPreference{Version: 2}) {
		t.Fatalf("analytics on re-enabled replay: %+v", p)
	}
	v = enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(4), v, replayTestFrames(0, 2, 0, "move"), testNow)
	// An older binary turns analytics off without knowing about replay.
	if _, err := pool.Exec(ctx, `UPDATE growth_preferences SET product_analytics=false,wrapped=false,version=version+1 WHERE creator_ref=$1`, c); err != nil {
		t.Fatal(err)
	}
	if p := replayPref(t, s, ctx, c); p != (replayPreference{Version: v + 1}) || replayRows(t, s, ctx, c) != [3]int{1, 0, 0} {
		t.Fatalf("rollback opt-out %+v %v", p, replayRows(t, s, ctx, c))
	}
}

func TestStoreReplayErasure(t *testing.T) {
	s, ctx := testStore(t)
	c, other := ref('e'), engRef("replay-o")
	v := enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(1), v, replayTestFrames(0, 3, 0, "move"), testNow)
	ov := enableReplay(t, s, ctx, other)
	mustRecord(t, s, ctx, other, replayID(2), ov, replayTestFrames(0, 1, 0, "move"), testNow)
	if err := s.erase(ctx, c); err != nil {
		t.Fatal(err)
	}
	if replayRows(t, s, ctx, c) != [3]int{} || replayRows(t, s, ctx, other) != [3]int{1, 1, 1} {
		t.Fatal("erasure left replay data or removed another creator's")
	}
	if p := replayPref(t, s, ctx, c); p != (replayPreference{}) {
		t.Fatalf("erased preference %+v", p)
	}
	_, err := s.setReplayPreference(ctx, c, replayPreference{Enabled: true})
	wantReplayConflict(t, err, "identity unavailable")
	if p := setReplay(t, s, ctx, c, replayPreference{}); p != (replayPreference{}) || replayRows(t, s, ctx, c) != [3]int{} {
		t.Fatal("disable after erasure stored a row")
	}
	wantReplayConflict(t, recordAt(s, ctx, c, replayID(3), v, replayTestFrames(0, 1, 0, "open"), testNow), "identity unavailable")
}

func TestStoreReplayRollbackErasure(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c, other := ref('b'), engRef("replay-o")
	v := enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(1), v, replayTestFrames(0, 3, 0, "move"), testNow)
	ov := enableReplay(t, s, ctx, other)
	mustRecord(t, s, ctx, other, replayID(2), ov, replayTestFrames(0, 1, 0, "move"), testNow)
	const tombstone = `INSERT INTO growth_erased(digest) VALUES (sha256(convert_to('creator:'||$1::text,'UTF8')))`
	// A failed erasure keeps everything.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, tombstone, c); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if replayRows(t, s, ctx, c) != [3]int{1, 1, 3} {
		t.Fatal("rolled-back erasure deleted recordings")
	}
	// An older binary's erasure only writes the tombstone.
	if _, err := pool.Exec(ctx, tombstone, c); err != nil {
		t.Fatal(err)
	}
	if replayRows(t, s, ctx, c) != [3]int{} || replayRows(t, s, ctx, other) != [3]int{1, 1, 1} {
		t.Fatal("tombstone did not cascade to replay data only")
	}
}

func TestStoreReplayIngest(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c, other := engRef("replay-i"), engRef("replay-o")
	v := enableReplay(t, s, ctx, c)
	ov := enableReplay(t, s, ctx, other)
	session := replayID(1)
	first := replayTestFrames(0, 3, 1000, "move")
	mustRecord(t, s, ctx, c, session, v, first, testNow)
	mustRecord(t, s, ctx, c, session, v, first, testNow.Add(time.Second)) // retry
	changed := replayTestFrames(2, 1, 1200, "move")
	changed[0].Boxes[0].W++
	wantReplayConflict(t, recordAt(s, ctx, c, session, v, changed, testNow), "frame sequence conflict")
	// An overlapping batch keeps identical frames and appends the rest; gaps are allowed.
	overlap := append(replayTestFrames(2, 1, 1200, "move"), replayTestFrames(3, 2, 1300, "click")...)
	mustRecord(t, s, ctx, c, session, v, overlap, testNow.Add(2*time.Second))
	mustRecord(t, s, ctx, c, session, v, replayTestFrames(10, 1, 2000, "scroll"), testNow.Add(3*time.Second))
	wantReplayConflict(t, recordAt(s, ctx, c, session, v, replayTestFrames(7, 1, 2000, "move"), testNow), "frame sequence conflict")
	wantReplayConflict(t, recordAt(s, ctx, c, session, v, replayTestFrames(11, 1, 1999, "move"), testNow), "elapsed time went backwards")
	wantReplayConflict(t, recordAt(s, ctx, c, session, v-1, replayTestFrames(11, 1, 2100, "move"), testNow), "stale replay preference")
	wantReplayConflict(t, recordAt(s, ctx, other, session, ov, replayTestFrames(11, 1, 2100, "move"), testNow), "session unavailable")
	if err := recordAt(s, ctx, engRef("replay-n"), replayID(9), 1, replayTestFrames(0, 1, 0, "open"), testNow); !errors.Is(err, errReplayDisabled) {
		t.Fatalf("recorded without an opt-in: %v", err)
	}
	// A session takes new frames for 35 minutes from its estimated start; retries still deduplicate.
	start := testNow.Add(-time.Second) // first frame at 1000 ms
	wantReplayConflict(t, recordAt(s, ctx, c, session, v, replayTestFrames(11, 1, 2100, "move"), start.Add(replayOpenFor+time.Microsecond)), "session closed")
	mustRecord(t, s, ctx, c, session, v, replayTestFrames(10, 1, 2000, "scroll"), start.Add(replayOpenFor+time.Minute))
	mustRecord(t, s, ctx, c, session, v, replayTestFrames(11, 1, 2100, "move"), start.Add(replayOpenFor))

	want := append(append(first, overlap[1:]...), replayTestFrames(10, 2, 2000, "scroll")...) // seq 0-4, 10, 11
	want[len(want)-1].Kind = "move"
	var count, lastSeq, lastMS int
	var started time.Time
	if err := pool.QueryRow(ctx, `SELECT frame_count,last_seq,last_ms,started_at FROM growth_replay_sessions WHERE id=$1::text::uuid`, session).Scan(
		&count, &lastSeq, &lastMS, &started); err != nil || count != len(want) || lastSeq != 11 || lastMS != 2100 || !started.Equal(start) {
		t.Fatalf("session row %d %d %d %v %v", count, lastSeq, lastMS, started, err)
	}
	d, err := s.replaySession(ctx, session, testNow)
	if err != nil || d == nil || len(d.Frames) != len(want) {
		t.Fatalf("detail %+v %v", d, err)
	}
	for i := range want {
		if !d.Frames[i].equal(want[i]) {
			t.Fatalf("frame %d: %+v != %+v", i, d.Frames[i], want[i])
		}
	}
	if d.ID != session || d.CreatorRef != c || !d.StartedAt.Equal(start) || d.FrameCount != len(want) || d.DurationMS != 2100 || d.Clicks != 2 {
		t.Fatalf("detail summary %+v", d.replaySession)
	}
}

func TestStoreReplayConcurrentRetry(t *testing.T) {
	s, ctx := testStore(t)
	c := engRef("replay-k")
	v := enableReplay(t, s, ctx, c)
	frames := replayTestFrames(0, 3, 0, "move")
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- recordAt(s, ctx, c, replayID(1), v, frames, testNow) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if replayRows(t, s, ctx, c) != [3]int{1, 1, 3} {
		t.Fatal("concurrent retries were not deduplicated")
	}
}

// Ingestion waits for an erasure or analytics change holding the exclusive
// lock, then sees its committed result.
func TestStoreReplayLocks(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c := engRef("replay-l")
	v := enableReplay(t, s, ctx, c)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", eraseLock); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- recordAt(s, ctx, c, replayID(1), v, replayTestFrames(0, 1, 0, "open"), testNow) }()
	select {
	case err := <-done:
		t.Fatalf("ingest did not wait for the exclusive lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := tx.Exec(ctx, `INSERT INTO growth_preferences (creator_ref,version,product_analytics,wrapped) VALUES ($1,1,false,false)`, c); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errReplayDisabled) || replayRows(t, s, ctx, c) != [3]int{1, 0, 0} {
		t.Fatalf("ingest after analytics off: %v %v", err, replayRows(t, s, ctx, c))
	}
}

func TestStoreReplayQuota(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c, other := engRef("replay-q"), engRef("replay-o")
	v := enableReplay(t, s, ctx, c)
	ov := enableReplay(t, s, ctx, other)
	fill := func(creator string, version int64, n, frames int, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO growth_replay_sessions (id,creator_ref,version,started_at,frame_count,last_seq,last_ms)
 SELECT gen_random_uuid(),$1,$2,$3,$4,0,0 FROM generate_series(1,$5)`, creator, version, at, frames, n); err != nil {
			t.Fatal(err)
		}
	}
	wipe := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM growth_replay_sessions`); err != nil {
			t.Fatal(err)
		}
	}
	one := replayTestFrames(0, 1, 0, "open")
	// Sessions per creator per rolling day.
	fill(c, v, replayDailySessions-1, 1, testNow.Add(-time.Hour))
	mustRecord(t, s, ctx, c, replayID(1), v, one, testNow)
	if err := recordAt(s, ctx, c, replayID(2), v, one, testNow); !errors.Is(err, errReplayQuota) {
		t.Fatalf("session cap: %v", err)
	}
	mustRecord(t, s, ctx, c, replayID(1), v, replayTestFrames(1, 1, 100, "move"), testNow) // an open session continues
	mustRecord(t, s, ctx, c, replayID(3), v, one, testNow.Add(24*time.Hour))
	wipe()
	// Frames per creator per rolling day, including frames for open sessions.
	fill(c, v, 33, 600, testNow.Add(-time.Hour))
	fill(c, v, 1, 176, testNow.Add(-time.Hour))                                               // 19,976 frames
	mustRecord(t, s, ctx, c, replayID(4), v, replayTestFrames(0, 12, 0, "move"), testNow)     // 19,988
	mustRecord(t, s, ctx, c, replayID(4), v, replayTestFrames(12, 12, 1200, "move"), testNow) // 20,000
	if err := recordAt(s, ctx, c, replayID(4), v, replayTestFrames(24, 1, 2400, "move"), testNow); !errors.Is(err, errReplayQuota) {
		t.Fatalf("daily frame cap: %v", err)
	}
	mustRecord(t, s, ctx, c, replayID(6), v, one, testNow.Add(24*time.Hour-time.Minute)) // the filled hour has rolled off
	wipe()
	// All retained frames, checked when a session starts.
	fill(other, ov, replayStoredFrames/600+1, 600, testNow.Add(-48*time.Hour))
	if err := recordAt(s, ctx, c, replayID(5), v, one, testNow); !errors.Is(err, errReplayQuota) {
		t.Fatalf("global cap: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE growth_replay_sessions SET started_at=$1`, testNow.Add(-replayTTL-time.Second)); err != nil {
		t.Fatal(err)
	}
	mustRecord(t, s, ctx, c, replayID(5), v, one, testNow)
}

func TestStoreReplayRead(t *testing.T) {
	s, ctx := testStore(t)
	a, b := ref('1'), ref('2')
	va, vb := enableReplay(t, s, ctx, a), enableReplay(t, s, ctx, b)
	press := func(seq, ms int, page string, x, y int) replayFrame {
		return replayFrame{Seq: seq, MS: ms, Page: page, Kind: "click", Width: 1280, Height: 720, X: x, Y: y, Boxes: []replayBox{}}
	}
	frames := []replayFrame{
		{Seq: 0, MS: 0, Page: "dashboard", Kind: "open", Width: 1280, Height: 720, Boxes: []replayBox{{"heading", 0, 0, 1000, 80}}},
		press(1, 100, "commands", 500, 400), press(2, 200, "commands", 505, 400), press(3, 300, "commands", 500, 395),
		{Seq: 4, MS: 400, Page: "commands", Kind: "invalid", Width: 1280, Height: 720, Boxes: []replayBox{}},
		{Seq: 5, MS: 900, Page: "modules", Kind: "error", Width: 1280, Height: 720, Boxes: []replayBox{}},
		press(6, 5000, "modules", 0, 0),
	}
	mustRecord(t, s, ctx, a, replayID(1), va, frames, testNow.Add(-10*time.Minute))
	mustRecord(t, s, ctx, b, replayID(2), vb, replayTestFrames(0, 2, 0, "move"), testNow)

	list, truncated, err := s.replaySessions(ctx, "", testNow)
	if err != nil || truncated || len(list) != 2 || list[0].ID != replayID(2) || list[1].ID != replayID(1) {
		t.Fatalf("list %+v %v %v", list, truncated, err)
	}
	got := list[1]
	wantStart := testNow.Add(-10 * time.Minute)
	if got.CreatorRef != a || !got.StartedAt.Equal(wantStart) || got.DurationMS != 5000 || got.FrameCount != 7 || got.Clicks != 4 ||
		got.Errors != 2 || got.Repeats != 1 || !slices.Equal(got.Pages, []string{"dashboard", "commands", "modules"}) {
		t.Fatalf("summary %+v", got)
	}
	d, err := s.replaySession(ctx, replayID(1), testNow)
	if err != nil || d == nil || d.replaySession.Repeats != 1 || len(d.Frames) != len(frames) || !d.Frames[0].equal(frames[0]) {
		t.Fatalf("detail %+v %v", d, err)
	}
	if only, _, err := s.replaySessions(ctx, a, testNow); err != nil || len(only) != 1 || only[0].ID != replayID(1) {
		t.Fatalf("creator filter %+v %v", only, err)
	}
	if none, _, err := s.replaySessions(ctx, ref('9'), testNow); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("unknown creator %+v %v", none, err)
	}
	if d, err := s.replaySession(ctx, replayID(77), testNow); d != nil || err != nil {
		t.Fatalf("unknown session %+v %v", d, err)
	}

	// The latest 100 sessions, newest first.
	for i := range replayListLimit {
		mustRecord(t, s, ctx, b, replayID(100+i), vb, replayTestFrames(0, 1, 0, "open"), testNow.Add(-time.Duration(i+1)*time.Second))
	}
	list, truncated, err = s.replaySessions(ctx, "", testNow)
	if err != nil || !truncated || len(list) != replayListLimit || list[0].ID != replayID(2) || list[replayListLimit-1].ID != replayID(100+replayListLimit-2) {
		t.Fatalf("truncated list %d %v %v", len(list), truncated, err)
	}
	if only, truncated, err := s.replaySessions(ctx, a, testNow); err != nil || truncated || len(only) != 1 {
		t.Fatalf("filtered list %d %v %v", len(only), truncated, err)
	}

	// Recordings expire after seven days, before cleanup runs.
	if d, err := s.replaySession(ctx, replayID(1), wantStart.Add(replayTTL+time.Microsecond)); d != nil || err != nil {
		t.Fatalf("expired detail %+v %v", d, err)
	}
	later, _, err := s.replaySessions(ctx, a, wantStart.Add(replayTTL+time.Microsecond))
	if err != nil || len(later) != 0 {
		t.Fatalf("expired list %+v %v", later, err)
	}
}

func TestStoreReplayCleanup(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	c := engRef("replay-t")
	v := enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(1), v, replayTestFrames(0, 3, 0, "move"), testNow)
	mustRecord(t, s, ctx, c, replayID(2), v, replayTestFrames(0, 2, 0, "move"), testNow.Add(time.Hour))
	cleanAt := testNow.Add(replayTTL + time.Minute)
	if _, err := s.cleanup(ctx, cleanAt); err != nil {
		t.Fatal(err)
	}
	if replayRows(t, s, ctx, c) != [3]int{1, 1, 2} {
		t.Fatalf("after cleanup %v", replayRows(t, s, ctx, c))
	}
	var left string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM growth_replay_sessions`).Scan(&left); err != nil || left != replayID(2) {
		t.Fatalf("kept %q %v", left, err)
	}
	// Each statement deletes at most the batch size of frames.
	if _, err := pool.Exec(ctx, `UPDATE growth_replay_sessions SET started_at=$1`, testNow.Add(-replayTTL)); err != nil {
		t.Fatal(err)
	}
	if tag, err := pool.Exec(ctx, deleteOldReplaysSQL, testNow, 1); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bounded cleanup %v %v", tag, err)
	}
	if replayRows(t, s, ctx, c) != [3]int{1, 1, 1} {
		t.Fatalf("after one bounded statement %v", replayRows(t, s, ctx, c))
	}
}
