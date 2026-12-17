package analytics

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/queue"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeTwitch struct {
	headerErr error
	streamers []string
}

func (f fakeTwitch) AppHeaders(context.Context) (http.Header, error) {
	if f.headerErr != nil {
		return nil, f.headerErr
	}
	return http.Header{"Client-Id": {"client"}, "Authorization": {"Bearer t"}, "Content-Type": {"application/json"}}, nil
}
func (fakeTwitch) HelixURL(endpoint, rawQuery string) string {
	return "https://helix.test/" + endpoint + "?" + rawQuery
}
func (fakeTwitch) LoadAccounts(context.Context) error            { return nil }
func (f fakeTwitch) Streamers(context.Context) ([]string, error) { return f.streamers, nil }

type fakeGrowth struct {
	mu    sync.Mutex
	ended []string
}

func (g *fakeGrowth) RecordStreamEnded(channel, streamID string, _, _ time.Time, _ ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended = append(g.ended, channel+":"+streamID)
}
func (*fakeGrowth) RecordStreamConfirmed(string, string, time.Time) {}
func (*fakeGrowth) RecordOnlineObserved(string, domain.Event)       {}
func (*fakeGrowth) Close(context.Context) error                     { return nil }

func newService(t *testing.T, respond func(*http.Request) (*http.Response, error), deps Deps) (*Service, *fakes.HTTP, *fakes.Log, *fakes.Clock) {
	t.Helper()
	clock := fakes.NewClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	client := &fakes.HTTP{Respond: respond}
	log := &fakes.Log{}
	if deps.Twitch == nil {
		deps.Twitch = fakeTwitch{}
	}
	if deps.Growth == nil {
		deps.Growth = &fakeGrowth{}
	}
	return NewWith(fakes.Env(nil, clock, client, log, nil), deps), client, log, clock
}

func TestToFixed1MatchesJavaScript(t *testing.T) {
	cases := map[float64]float64{
		0.05:   0.1, // binary 0.05 is slightly above the tie
		1.005:  1,   // 1.00499999999999989… keeps one decimal 1.0
		2.25:   2.3, // exact tie rounds away from zero
		-2.25:  -2.3,
		0.04:   0,
		59.95:  60, // 59.95 is 59.9500000000000028…
		1234.5: 1234.5,
	}
	for in, want := range cases {
		if got := toFixed1(in); got != want {
			t.Errorf("toFixed1(%v) = %v, want %v", in, got, want)
		}
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := durationMinutes(start, start.Add(90*time.Second+3*time.Millisecond)); got != 1.5 {
		t.Errorf("durationMinutes = %v", got)
	}
	if got := durationMinutes(start, start.Add(-time.Hour)); got != 0 {
		t.Errorf("negative duration = %v, want 0", got)
	}
}

func TestNumberCoercion(t *testing.T) {
	if got := resolveGiftQuantity(bson.M{"total": "3"}); got != 3 {
		t.Errorf("string total = %v", got)
	}
	if got := resolveGiftQuantity(bson.M{"total": 2.5}); got != 3 {
		t.Errorf("rounded total = %v", got)
	}
	for _, raw := range []bson.M{{}, {"total": nil}, {"total": -4}, {"total": "abc"}} {
		if got := resolveGiftQuantity(raw); got != 1 {
			t.Errorf("resolveGiftQuantity(%v) = %v, want 1", raw, got)
		}
	}
	if tier := resolveTier(bson.M{"tier": nil, "sub_tier": "2000"}); tier == nil || *tier != "2000" {
		t.Errorf("tier fallback = %v", tier)
	}
	if tier := resolveTier(bson.M{"tier": int32(1000)}); tier != nil {
		t.Errorf("non-string tier kept: %v", *tier)
	}
	if !math.IsNaN(numberField(bson.M{}, "x")) || numberField(bson.M{"x": nil}, "x") != 0 {
		t.Error("missing must be NaN and null must be 0")
	}
	if jsNumberOf(bson.A{"7"}) != 7 || jsNumberOf(bson.A{}) != 0 || !math.IsNaN(jsNumberOf(bson.A{1, 2})) {
		t.Error("array coercion differs from Number([..])")
	}
	if toPositiveInteger("-3", 9) != 0 || toPositiveInteger("x", 9) != 9 || toPositiveInteger(4.6, 9) != 5 {
		t.Error("toPositiveInteger")
	}
}

func TestRetryBacksOffThenSucceeds(t *testing.T) {
	s, _, log, clock := newService(t, nil, Deps{})
	attempts := 0
	v, err := retry(context.Background(), s, "recordStreamOnlineEvent", "find live session", 3, func() (int, error) {
		attempts++
		if attempts < 3 {
			return 0, errors.New("socket closed")
		}
		return 42, nil
	})
	if err != nil || v != 42 || attempts != 3 {
		t.Fatalf("v=%d err=%v attempts=%d", v, err, attempts)
	}
	slept := clock.Slept()
	if len(slept) != 2 || slept[0] != 100*time.Millisecond || slept[1] != 200*time.Millisecond {
		t.Errorf("backoff = %v", slept)
	}
	if n := len(log.Entries("error")); n != 2 {
		t.Errorf("logged %d failures, want 2", n)
	}
	for _, e := range log.Entries("") {
		if strings.Contains(e.Message, "socket closed") {
			t.Error("raw error text reached the log message")
		}
	}
}

func TestRetryGivesUpWithLastError(t *testing.T) {
	s, _, _, clock := newService(t, nil, Deps{})
	last := errors.New("third")
	n := 0
	_, err := retry(context.Background(), s, "x", "op", 2, func() (bool, error) {
		n++
		if n == 3 {
			return false, last
		}
		return false, errors.New("earlier")
	})
	if !errors.Is(err, last) || n != 3 || len(clock.Slept()) != 2 {
		t.Fatalf("err=%v n=%d slept=%v", err, n, clock.Slept())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n = 0
	if _, err := retry(ctx, s, "x", "op", 2, func() (bool, error) { n++; return false, errors.New("x") }); !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("cancelled retry: err=%v n=%d", err, n)
	}
}

func TestHelixQueryOrder(t *testing.T) {
	if got := helixQuery([]string{"1", "2"}); got != "type=live&first=100&user_id=1&user_id=2" {
		t.Errorf("helixQuery = %s", got)
	}
}

func TestFetchLiveStreamsMultibyteAndBatches(t *testing.T) {
	ids := make([]string, 0, 101)
	for i := 0; i < 101; i++ {
		ids = append(ids, "c"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+strings.Repeat("1", i/26))
	}
	s, client, _, _ := newService(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.RawQuery, "user_id="+ids[100]) {
			return fakes.Response(200, `{"data":[{"id":"s9","user_id":"`+ids[100]+`","user_login":"ñandú","user_name":"Ñandú😀","title":"日本語 stream","viewer_count":7}],"pagination":{}}`), nil
		}
		return fakes.Response(200, `{"data":[],"pagination":{}}`), nil
	}, Deps{})
	checked := map[string]bool{}
	live := s.fetchLiveStreams(context.Background(), append(ids, ids[0], ""), checked)
	if n := len(client.Requests()); n != 2 {
		t.Fatalf("requests = %d, want 2 batches", n)
	}
	got, ok := live[ids[100]]
	if !ok || got.UserName != "Ñandú😀" || got.Title != "日本語 stream" || got.UserLogin != "ñandú" {
		t.Fatalf("live = %#v", live)
	}
	if len(checked) != 101 {
		t.Errorf("checked %d channels, want all 101", len(checked))
	}
}

func TestFetchLiveStreamsProviderFailures(t *testing.T) {
	// Non-OK batch: warn, nothing counts as checked.
	s, _, log, _ := newService(t, func(*http.Request) (*http.Response, error) {
		return fakes.Response(503, `{"message":"secret upstream detail"}`), nil
	}, Deps{})
	checked := map[string]bool{}
	if live := s.fetchLiveStreams(context.Background(), []string{"1"}, checked); len(live) != 0 || len(checked) != 0 {
		t.Fatalf("live=%v checked=%v", live, checked)
	}
	warns := log.Entries("warn")
	if len(warns) != 1 || warns[0].Fields["statusCode"] != 503 {
		t.Fatalf("warns = %#v", warns)
	}

	// A paginated or foreign answer is incomplete: absence proves nothing.
	s, _, _, _ = newService(t, func(*http.Request) (*http.Response, error) {
		return fakes.Response(200, `{"data":[{"user_id":"999"}],"pagination":{"cursor":"abc"}}`), nil
	}, Deps{})
	checked = map[string]bool{}
	if live := s.fetchLiveStreams(context.Background(), []string{"1"}, checked); len(live) != 0 || len(checked) != 0 {
		t.Fatalf("incomplete answer: live=%v checked=%v", live, checked)
	}

	// Transport failure and missing token: logged once, empty result.
	for name, deps := range map[string]Deps{"transport": {}, "token": {Twitch: fakeTwitch{headerErr: errors.New("no app token")}}} {
		s, client, log, _ := newService(t, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 10.0.0.1:443: refused")
		}, deps)
		if live := s.fetchLiveStreams(context.Background(), []string{"1"}, nil); len(live) != 0 {
			t.Errorf("%s: live = %v", name, live)
		}
		errs := log.Entries("error")
		if len(errs) != 1 || errs[0].Message != "Failed fetching live streams from Helix" {
			t.Errorf("%s: errors = %#v", name, errs)
		}
		if name == "token" && len(client.Requests()) != 0 {
			t.Errorf("request sent without a token")
		}
	}
}

func TestPostStreamSummaryDuplicatesAndFailures(t *testing.T) {
	var got []queue.SummaryInput
	result := queue.ProducerResult{Enqueued: false, Message: queue.MessageQueuedRecently, DedupeKey: "cron:jobs:dedupe:x"}
	var providerErr error
	deps := Deps{Summary: func(_ context.Context, in queue.SummaryInput) (queue.ProducerResult, error) {
		got = append(got, in)
		return result, providerErr
	}}
	s, _, log, clock := newService(t, nil, deps)
	in := summaryInput{channelID: "1", sessionID: "s", streamID: "v", reason: "stream_offline", requestedBy: "recordStreamOfflineEvent", propagate: true}

	// A duplicate (not enqueued, with a dedupe key) is success: replay-safe.
	if err := s.enqueuePostStreamSummary(context.Background(), in); err != nil {
		t.Fatalf("duplicate: %v", err)
	}
	if want := float64(clock.Now().Unix() + 120); got[0].NotBeforeUnix != want || got[0].Source != "stream_offline" {
		t.Errorf("input = %#v", got[0])
	}

	result = queue.ProducerResult{Message: queue.MessageInvalidChannel}
	if err := s.enqueuePostStreamSummary(context.Background(), in); err == nil || err.Error() != queue.MessageInvalidChannel {
		t.Errorf("rejected job: %v", err)
	}
	in.propagate = false
	providerErr = errors.New("valkey down")
	if err := s.enqueuePostStreamSummary(context.Background(), in); err != nil {
		t.Errorf("non-propagating caller got %v", err)
	}
	if errs := log.Entries("error"); len(errs) != 1 || errs[0].Fields["function"] != "enqueuePostStreamSummaryJob" {
		t.Errorf("errors = %#v", errs)
	}
}

func TestLogErrorShape(t *testing.T) {
	s, _, log, _ := newService(t, nil, Deps{})
	s.logError("recordStreamOnlineEvent", core.Fields{"reason": "x"})
	e := log.Entries("error")
	if len(e) != 1 || e[0].Message != "Error in recordStreamOnlineEvent" || e[0].Fields["function"] != "recordStreamOnlineEvent" {
		t.Fatalf("entry = %#v", e)
	}
}
