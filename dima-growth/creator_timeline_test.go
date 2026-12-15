package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func (f *fakeStore) creatorTimeline(_ context.Context, days int, _ time.Time, creator string) (*creatorTimeline, error) {
	if creator != ref('a') {
		return nil, errNotReady
	}
	return &creatorTimeline{Window: engagementWindow{Days: days}, Events: []timelineEvent{}}, nil
}

func TestTimelineAuth(t *testing.T) {
	h := newServer(config{ReadKey: testReadKey, IngestKey: testIngestKey}, &fakeStore{}).routes()
	for _, tc := range []struct {
		key, query string
		headers    []string
		code       int
	}{
		{testIngestKey, "", []string{ref('a')}, 401},
		{testReadKey, "", nil, 400},
		{testReadKey, "", []string{ref('A')}, 400},
		{testReadKey, "", []string{ref('a'), ref('a')}, 400},
		{testReadKey, "?days=14", []string{ref('a')}, 400},
		{testReadKey, "?days=7&days=30", []string{ref('a')}, 400},
		{testReadKey, "?creator_ref=x", []string{ref('a')}, 400},
		{testReadKey, "?days=365", []string{ref('a')}, 200},
		{testReadKey, "", []string{ref('b')}, 503},
	} {
		r := httptest.NewRequest("GET", "/v1/creator-timeline"+tc.query, nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		for _, v := range tc.headers {
			r.Header.Add("X-Creator-Ref", v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), ref('a')) {
			t.Fatalf("expected %d, got %d: %s", tc.code, w.Code, w.Body.String())
		}
	}
}

func TestStoreCreatorTimeline(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	c := ref('1')
	const h = time.Hour
	read := func() []timelineEvent {
		t.Helper()
		report, err := s.creatorTimeline(ctx, 7, testNow, c)
		if err != nil {
			t.Fatal(err)
		}
		if report.Events == nil || report.Truncated {
			t.Fatal("unexpected shape")
		}
		body, _ := json.Marshal(report)
		for _, forbidden := range []string{"_ref", "event_id", "frames", "boxes", c, replayID(2), replayID(3)} {
			if strings.Contains(string(body), forbidden) {
				t.Fatalf("unexpected %s in timeline", forbidden)
			}
		}
		for i := 1; i < len(report.Events); i++ {
			if report.Events[i].At.After(report.Events[i-1].At) {
				t.Fatal("unsorted")
			}
		}
		return report.Events
	}
	if len(read()) != 0 {
		t.Fatal("non-empty timeline")
	}
	engIngest(t, s, ctx, []string{
		b.signup('1', 0, -7*24*h), b.signup('2', 0, -h),
		b.authorize('1', "twitch", 'a', "broadcaster", -80*h), b.authorize('1', "twitch", 'b', "bot", -79*h),
		b.dashboard('1', -8*24*h), b.dashboard('1', -78*h), b.configure('1', "twitch", 'a', "commands", -77*h),
		b.module("twitch", 'a', "authorized", "commands", '1', -70*h), b.module("twitch", 'a', "authorized", "commands", '1', -70*h),
		b.observe("twitch", 'a', '1', 'b', "enabled", "", -50*h),
		b.observe("twitch", 'a', '1', 'b', "enabled", "", -49*h),
		b.insightUse("twitch", 'a', "authorized", "commands", '1', -48*h, fmt.Sprintf(`,"stream_ref":%q,"count":3`, ref('b'))),
		fmt.Sprintf(`{"event_id":%q,"type":"stream_ended","occurred_at":%q,"platform":"twitch","channel_ref":%q,"stream_ref":%q,"creator_ref":%q,"scope":"authorized","stream_seconds":10800}`, b.id(), b.at(-47*h), ref('a'), ref('b'), c),
		b.observe("kick", 'a', '1', 'b', "disabled", "", -46*h),
	})
	e := Event{ID: b.id(), OccurredAt: testNow.Add(-43 * h), CreatorRef: c, Type: "product_action", eventDetails: eventDetails{ProductAction: "voice_selected"}}
	e.fingerprint = fingerprint(&e)
	if _, err := s.ingest(ctx, []Event{e}); err != nil {
		t.Fatal(err)
	}
	storeCommercial(t, s, ctx, testNow, b.subscription('1', 'a', "pro", "", "monthly", -40*h, `,"amount_cents":900`), b.subscription('1', 'a', "pro", "canceling", "monthly", -39*h, ""), b.commercial('1', "pack_paid", "pro", -38*h, ""))
	v := enableReplay(t, s, ctx, c)
	mustRecord(t, s, ctx, c, replayID(2), v, replayTestFrames(0, 1, 0, "open"), testNow.Add(-replayTTL-h))
	mustRecord(t, s, ctx, c, replayID(1), v, append(replayTestFrames(0, 3, 0, "click"), replayTestFrames(3, 1, 400, "invalid")...), testNow.Add(-h))
	mustRecord(t, s, ctx, ref('2'), replayID(3), enableReplay(t, s, ctx, ref('2')), replayTestFrames(0, 1, 0, "open"), testNow)
	a := read()
	if len(a) != 12 || a[0].Session != replayID(1) || *a[0].Errors != 1 || *a[0].Repeats != 1 || a[1].Kind != "pack_paid" || a[2].Status != "canceling" || *a[3].AmountCents != 900 || a[4].Action != "voice_selected" || a[5].State != "disabled" || a[6].State != "used" || a[6].EndedAt == nil || (*a[6].Modules)["commands"] != 3 || a[7].Kind != "offline_use" || *a[7].Count != 2 || a[8].Kind != "feature_configured" || a[11].Kind != "signup" {
		t.Fatalf("unexpected events: %+v", a)
	}
	if _, err := setPreferences(ctx, s.pool.Load(), c, preferences{}); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 0 {
		t.Fatal("opted-out timeline visible")
	}
	if _, err := setPreferences(ctx, s.pool.Load(), c, preferences{Version: 1, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 11 {
		t.Fatal("expected historical events without revoked session")
	}
	if err := s.erase(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 0 {
		t.Fatal("erased timeline visible")
	}
}

func TestStoreTimelineLimit(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	events := make([]string, timelineLimit+1)
	for i := range events {
		events[i] = b.dashboard('1', -time.Duration(i)*time.Minute)
	}
	engIngest(t, s, ctx, events)
	report, err := s.creatorTimeline(ctx, 30, testNow, ref('1'))
	if err != nil {
		t.Fatal(err)
	}
	if !report.Truncated || len(report.Events) != timelineLimit || !report.Events[0].At.Equal(testNow) {
		t.Fatal("timeline not capped newest first")
	}
}
