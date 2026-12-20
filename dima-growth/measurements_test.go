package main

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDetailValidation(t *testing.T) {
	activity := func(module, extra string) []byte {
		return body(fmt.Sprintf(`{"type":"module_used","channel_ref":%q,"event_id":%q,"occurred_at":%q,"platform":"kick","scope":"authorized","module":%q,%s}`, ref('a'), eid(1), ts(-time.Hour), module, extra))
	}
	const ban = `"action":"ban","initiator":"automatic","reason":"follow_bot","outcome":"applied"`
	for _, v := range [][2]string{
		{"commands", `"command_kind":"unknown"`}, {"commands", `"tts_characters":1`},
		{"overlays", `"overlay_seconds":86401`}, {"tts", `"tts_characters":"2"`},
		{"tts", `"tts_characters":1.0`}, {"tts", `"tts_characters":1e2`},
		{"tts", `"tts_characters":0`}, {"tts", `"tts_characters":1000001`},
		{"tts", `"voice_tier":"standard","voice_tier":"ai"`}, {"tts", `"voice_tier":"minimax"`},
		{"tts", ban}, {"moderation", `"action":"ban"`}, {"moderation", ban + `,"count":2`},
		{"moderation", strings.Replace(ban, "applied", "already_banned", 1)},
		{"moderation", strings.Replace(ban, "follow_bot", "private text", 1)},
		{"moderation", strings.Replace(ban, "automatic", "unsure", 1)},
		{"moderation", strings.Replace(ban, "applied", "failed", 1)},
	} {
		if _, err := parseEvents(activity(v[0], v[1]), testNow); err == nil || strings.Contains(err.Error(), "private text") {
			t.Errorf("validation: %v %v", v, err)
		}
	}
	for _, v := range [][3]string{
		{"tts", `"tts_characters":1`, `"tts_characters":2`},
		{"overlays", `"overlay_seconds":1`, `"overlay_seconds":86400`},
		{"tts", `"voice_tier":"ai"`, `"voice_tier":"standard"`},
		{"tts", `"voice_tier":"quality"`, `"voice_tier":"ai"`},
		{"commands", `"command_kind":"custom"`, `"command_kind":"built_in"`},
		{"moderation", ban, strings.Replace(ban, "follow_bot", "spam", 1)},
	} {
		a, err := parseEvents(activity(v[0], v[1]), testNow)
		b, err2 := parseEvents(activity(v[0], v[2]), testNow)
		if err != nil || err2 != nil || a[0].fingerprint == b[0].fingerprint {
			t.Errorf("fingerprint %v %v %v", v, err, err2)
		}
	}
}

func TestEraseKey(t *testing.T) {
	env := map[string]string{envDatabase: "test", envReadKey: testReadKey, envIngestKey: testIngestKey}
	for _, key := range []string{"short", testIngestKey, testReadKey} {
		env[envEraseKey] = key
		if _, err := loadConfig(envMap(env)); err == nil {
			t.Fatal("invalid erasure key accepted")
		}
	}
	for _, tc := range []struct {
		configured bool
		auth       string
		code       int
	}{
		{false, testReadKey, 503}, {true, testReadKey, 401}, {true, testIngestKey, 401}, {true, ref('c'), 503},
	} {
		cfg := config{ReadKey: testReadKey, IngestKey: testIngestKey}
		if tc.configured {
			cfg.EraseKey = ref('c')
		}
		req := httptest.NewRequest("DELETE", "/v1/creator", nil)
		req.Header.Set("X-Creator-Ref", ref('b'))
		req.Header.Set("Authorization", "Bearer "+tc.auth)
		w := httptest.NewRecorder()
		newServer(cfg, &fakeStore{readyErr: errNotReady}).routes().ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Errorf("got %d expected %d", w.Code, tc.code)
		}
	}
}

func TestStoreUpgradeAndErase(t *testing.T) {
	store, ctx := testStore(t)
	pool := store.pool.Load()
	// Recreate the first-release tables in a separate disposable schema.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `CREATE SCHEMA growth_upgrade_fixture; SET LOCAL search_path=growth_upgrade_fixture;`+schemaSQL+"\n"+wrapSchema); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO growth_events(event_id,type,occurred_at,fingerprint,channel_ref,module,activity_count)
        VALUES (repeat('1',32),'module_used',now(),decode(repeat('00',32),'hex'),repeat('2',64),'commands',1)`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = tx.Exec(ctx, schemaSQL+"\n"+wrapSchema+"\n"+measurementSchema+"\n"+policySchema+"\n"+measurementSchema); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM growth_events WHERE activity_count=1 AND command_kind IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatal(err, n)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	b := &evb{now: testNow}
	events := mustParse(t, testNow, b.visit('a', "direct", -2*time.Hour), b.signup('c', 'a', -time.Hour), b.module("kick", 'd', "authorized", "commands", 'c', 0), b.visit('e', "direct", -time.Hour))
	if _, err = store.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = store.erase(ctx, ref('c')); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range events[:3] {
		if _, err = store.ingest(ctx, []Event{e}); err == nil {
			t.Fatal("erased event was replayed")
		}
	}
	if err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM growth_events)+(SELECT count(*) FROM growth_identity_links)+(SELECT count(*) FROM growth_wrap_daily)+(SELECT count(*) FROM growth_wrap_streams)`).Scan(&n); err != nil || n != 1 {
		t.Fatal(err, n)
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM growth_erased`).Scan(&n); err != nil || n != 2 {
		t.Fatal(err, n)
	}
	if _, err = store.cleanup(ctx, time.Now().AddDate(6, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM growth_erased`).Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
}
