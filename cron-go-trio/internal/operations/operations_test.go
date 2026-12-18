package operations

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeEffects struct {
	steps                          map[string]outcome
	calls                          []string
	fail                           map[string]error
	revoke, reason, writeFail, key string
	checks, staleAt, lookups       int
	online                         bool
}

func (f *fakeEffects) newer(context.Context, domain.Event) (bool, error) {
	f.checks++
	return f.checks == f.staleAt, nil
}
func (f *fakeEffects) progress(_ context.Context, key string) (map[string]outcome, error) {
	f.key = key
	if f.steps == nil {
		f.steps = map[string]outcome{}
	}
	return f.steps, nil
}
func (f *fakeEffects) record(_ context.Context, _ domain.Event, name string, o outcome) error {
	if f.writeFail == name {
		return errors.New("receipt not acknowledged")
	}
	f.steps[name] = o
	return nil
}
func (f *fakeEffects) auth(context.Context, string) (string, error) { return f.reason, nil }
func (f *fakeEffects) apply(_ context.Context, _ domain.Event, name string) error {
	f.calls = append(f.calls, name)
	if name == f.revoke {
		f.reason = "permissions_disabled"
	}
	return f.fail[name]
}
func (f *fakeEffects) live(context.Context, string) (bool, error) { f.lookups++; return f.online, nil }

func TestLifecycleReplay(t *testing.T) {
	ctx := t.Context()
	e := domain.Event{Type: "stream.ended", EventKey: "終🌙", ChannelID: "5"}
	f := &fakeEffects{fail: map[string]error{"rewards": errors.New(strings.Repeat("💡", 8001)), "admins": errors.New("cache")}}
	r := runner{f, core.RealClock{}}
	if err := r.transition(ctx, e); err == nil {
		t.Fatal("failure lost")
	}
	if !slices.Equal(f.calls, []string{"timers", "rewards", "sumimetro", "channel_cache", "speech", "history", "editors", "admins"}) {
		t.Fatal(f.calls)
	}
	if msg := f.steps["rewards"].Reason; !utf8.ValidString(msg) || utf8.RuneCountInString(msg) != 8000 {
		t.Fatal("truncation")
	}
	f.fail = nil
	f.calls = nil
	if err := r.transition(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := r.transition(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"rewards", "admins"}) {
		t.Fatal(f.calls)
	}
}

func TestGuards(t *testing.T) {
	ctx := t.Context()
	e := domain.Event{Type: "stream.started", ChannelID: "3"}
	for _, source := range []string{"twitch-eventsub-test", "ignored"} {
		ignored := e
		ignored.Source = source
		if source == "ignored" {
			ignored.Type = "chat.message"
		}
		if err := Operations(ctx, nil, ignored); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeEffects{staleAt: 3}
	r := runner{f, core.RealClock{}}
	if err := r.transition(ctx, e); err != nil || !slices.Equal(f.calls, []string{"timers"}) {
		t.Fatal(err, f.calls)
	}
	f.writeFail = "editors"
	if err := r.transition(ctx, e); err == nil || !slices.Equal(f.calls, []string{"timers", "editors"}) {
		t.Fatal(err, f.calls)
	}
	for _, id := range []string{"", "..", "../x", "5:*", "foo?", "[abc]"} {
		if safeChannel(id) {
			t.Fatal(id)
		}
	}
}

func TestAuthRecheckAndCurrentState(t *testing.T) {
	ctx := t.Context()
	f := &fakeEffects{revoke: "editors", fail: map[string]error{"editors": errors.New("auth outage")}}
	r := runner{f, core.RealClock{}}
	if err := r.reconcile(ctx, "12", 8); err != nil {
		t.Fatal(err)
	}
	if f.key != "reauth:12:8" || f.lookups != 0 || f.steps["editors"].Reason != "permissions_disabled" || f.steps["stream"].Status != "skipped" {
		t.Fatal(f)
	}
	f = &fakeEffects{online: true, fail: map[string]error{"admins": errors.New("cache"), "editors": errAuth}}
	r.effects = f
	if err := r.reconcile(ctx, "12", 9); err == nil || f.steps["editors"].Status != "skipped" {
		t.Fatal(f)
	}
	f.online = false
	f.fail = nil
	if err := r.reconcile(ctx, "12", 9); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"admins", "editors", "vips", "admins", "rewards"}) || f.lookups != 2 {
		t.Fatal(f)
	}
}

func TestLeaseAndJournalPredicates(t *testing.T) {
	now := time.Unix(100, 0)
	filter, update := claim(now, "ABC")
	if filter["pending"] != true || len(doc.Array(filter, "$or")) != 2 || doc.Time(update, "$set", "leaseUntil") != now.UTC().Add(5*time.Minute) {
		t.Fatal(filter, update)
	}
	row := request{ID: "abc", Revision: 8}
	match, ack := acknowledgement(row, "ABC", now, errors.New("retry"))
	if match["revision"] != int32(8) || match["leaseToken"] != "ABC" || doc.Time(match, "leaseUntil", "$gt") != now.UTC() || doc.Time(ack, "$set", "nextAttemptAt") != now.UTC().Add(time.Minute) || doc.Get(ack, "$set", "pending") != nil {
		t.Fatal(match, ack)
	}
	_, ack = acknowledgement(row, "ABC", now, nil)
	if doc.Get(ack, "$set", "pending") != false || doc.Get(ack, "$unset", "lastError") != 1 {
		t.Fatal(ack)
	}
	oid := bson.NewObjectID()
	q := newerFilter(domain.Event{ID: oid, OccurredAt: now, ChannelID: "55"})
	if doc.Get(q, "$or", "1", "_id", "$gt") != oid || doc.String(q, "source", "$ne") != "twitch-eventsub-test" {
		t.Fatal(q)
	}
}

func TestEditorResponseClassification(t *testing.T) {
	for _, code := range []int{401, 403, 429, 500} {
		_, err := readEditors(&twitch.Response{Status: code, Body: []byte(`{"error":"private"}`)})
		if err == nil || errors.Is(err, errAuth) != (code == 401 || code == 403) || strings.Contains(err.Error(), "private") {
			t.Fatal(code, err)
		}
	}
	if _, err := readEditors(&twitch.Response{Status: 200, Body: []byte(`{"data":null}`)}); err == nil {
		t.Fatal("malformed list would clear editor roles")
	}
}

type fakeHTTP func(*http.Request) (*http.Response, error)

func (h fakeHTTP) Do(req *http.Request) (*http.Response, error) { return h(req) }
func TestRewardFailureAndVIPBoundary(t *testing.T) {
	calls := 0
	h := fakeHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		raw, err := io.ReadAll(req.Body)
		if err != nil || req.Method != "PATCH" || req.Header.Get("Authorization") != "Bearer test" || string(raw) != `{"title":"星💜","prompt":"mañana","cost":9}` {
			t.Fatal(err, string(raw))
		}
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"error":true}`))}, nil
	})
	row := doc.Document(bson.M{"title": "星💜", "prompt": "mañana", "originalCost": int32(9), "rewardID": "R"})
	if err := patchReward(t.Context(), h, "42", "test", row); err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
	expiry := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	vip := doc.Document(bson.M{"expireDate": bson.M{"year": 2026, "month": 0, "day": 1}})
	if expiredAt(vip, expiry) || !expiredAt(vip, expiry.Add(time.Millisecond)) || expiredAt(nil, expiry) {
		t.Fatal("expiry guard")
	}
}
