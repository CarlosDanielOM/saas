package main

// Shared helpers for the complementary IN-PROCESS growth integration checks.
// These checks run the actual growth workers in the check process against the
// same disposable lab Mongo/Redis as the black-box cases. Only the HTTP Doer,
// clock and environment are fake; no application source or fixture is changed.
// The configured private growth URL is exercised here with an in-process fake
// Doer, never through a child process or a real network request.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	streamGrowthInProcessURL            = "http://dima-growth:3212"
	streamGrowthInProcessEventsPath     = "/v1/events"
	streamGrowthInProcessCommercialPath = "/v1/commercial/events"
	streamGrowthInProcessIngestKey      = "stream-inprocess-ingest-key-000000000000000000000000"
	streamGrowthInProcessBusinessKey    = "stream-inprocess-business-key-000000000000000000000000"
	streamGrowthInProcessHMACKey        = "stream-inprocess-hmac-key-0000000000000000000000000000"
	streamGrowthInProcessClockJump      = 2 * time.Minute
)

var streamGrowthInProcessBaseTime = time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)

// streamGrowthFakeClock is a controlled clock for in-process workers. It keeps
// setup's startedAt at the base time and advances once when the shared loop
// registers its health-probe timer, putting the first pass two minutes later.
// That lets the commercial worker's 60s lag window see the seeded rows while
// preserving a first-run cutoff at the base time. Watchdog/health timers never
// fire, so nothing stalls or races with the fake clock.
type streamGrowthFakeClock struct {
	mu       sync.Mutex
	now      time.Time
	jump     time.Duration
	advanced bool
	sleeps   []time.Duration
}

func newStreamGrowthFakeClock(start time.Time) *streamGrowthFakeClock {
	return &streamGrowthFakeClock{now: start, jump: streamGrowthInProcessClockJump}
}

func (c *streamGrowthFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *streamGrowthFakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	if !c.advanced && d == platform.HealthTimeout {
		c.now = c.now.Add(c.jump)
		c.advanced = true
	}
	c.mu.Unlock()
	return make(chan time.Time)
}

func (c *streamGrowthFakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

// streamGrowthMongoAdapter serves the shared lab.Suite database through
// platform.Mongo and records the callers used by the workers.
type streamGrowthMongoAdapter struct {
	mu      sync.Mutex
	db      *mongo.Database
	callers []string
}

func (a *streamGrowthMongoAdapter) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil || a.db == nil {
		return nil, errors.New("in-process lab mongo database unavailable")
	}
	a.mu.Lock()
	a.callers = append(a.callers, caller)
	a.mu.Unlock()
	return a.db, nil
}

func (a *streamGrowthMongoAdapter) HasCaller(caller string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, got := range a.callers {
		if got == caller {
			return true
		}
	}
	return false
}

// streamGrowthCacheAdapter serves the shared lab.Suite Redis client through
// platform.Cache. Growth checks do not require cache I/O; this keeps the Env
// complete without opening any other connection.
type streamGrowthCacheAdapter struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	callers []string
}

func (a *streamGrowthCacheAdapter) Client(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil || a.client == nil {
		return nil, errors.New("in-process lab cache client unavailable")
	}
	a.mu.Lock()
	a.callers = append(a.callers, caller)
	a.mu.Unlock()
	return a.client, nil
}

type streamGrowthHTTPCall struct {
	Method        string
	URL           string
	Authorization string
	ContentType   string
	Body          string
}

type streamGrowthHTTPReply struct {
	Status int
	Body   string
	Err    error
}

// streamGrowthFakeDoer is the only HTTP transport for in-process growth checks.
// It captures each request and returns queued fake responses; an unqueued
// request fails instead of ever touching a network service.
type streamGrowthFakeDoer struct {
	mu      sync.Mutex
	replies []streamGrowthHTTPReply
	calls   []streamGrowthHTTPCall
}

func newStreamGrowthFakeDoer() *streamGrowthFakeDoer {
	return &streamGrowthFakeDoer{}
}

func (d *streamGrowthFakeDoer) Push(status int, body string) *streamGrowthFakeDoer {
	d.mu.Lock()
	d.replies = append(d.replies, streamGrowthHTTPReply{Status: status, Body: body})
	d.mu.Unlock()
	return d
}

func (d *streamGrowthFakeDoer) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("in-process fake HTTP received nil request")
	}
	var body string
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read in-process fake HTTP request body: %w", err)
		}
		body = string(data)
	}
	url := ""
	if req.URL != nil {
		url = req.URL.String()
	}
	call := streamGrowthHTTPCall{
		Method:        req.Method,
		URL:           url,
		Authorization: req.Header.Get("authorization"),
		ContentType:   req.Header.Get("content-type"),
		Body:          body,
	}

	d.mu.Lock()
	d.calls = append(d.calls, call)
	if len(d.replies) == 0 {
		d.mu.Unlock()
		return nil, fmt.Errorf("in-process fake HTTP has no reply for %s %s", call.Method, call.URL)
	}
	reply := d.replies[0]
	d.replies = d.replies[1:]
	d.mu.Unlock()

	if reply.Err != nil {
		return nil, reply.Err
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(reply.Body)),
		Request:    req,
	}, nil
}

func (d *streamGrowthFakeDoer) Calls() []streamGrowthHTTPCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]streamGrowthHTTPCall(nil), d.calls...)
}

func (d *streamGrowthFakeDoer) PendingReplies() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.replies)
}

// streamGrowthRememberInProcessSecrets registers all synthetic growth provider
// keys and their expected Authorization headers for failure redaction. It is
// called before any fixture reset/seed in supplied injected checks and never
// records real-binary execution coverage.
func streamGrowthRememberInProcessSecrets(s *lab.Suite) {
	if s == nil {
		return
	}
	s.RememberEnvSecrets(map[string]string{
		"GROWTH_INGEST_KEY":   streamGrowthInProcessIngestKey,
		"GROWTH_BUSINESS_KEY": streamGrowthInProcessBusinessKey,
		"GROWTH_HMAC_KEY":     streamGrowthInProcessHMACKey,
	})
	s.RememberSecretValues(
		"Bearer "+streamGrowthInProcessIngestKey,
		"Bearer "+streamGrowthInProcessBusinessKey,
	)
}

// streamGrowthInProcessSuiteEnv constructs the platform.Env for one in-process
// growth worker invocation. It uses the real shared growth.New(env) client on
// the same env, with the lab Suite's Mongo/Redis and a strictly fake HTTP Doer.
func streamGrowthInProcessSuiteEnv(
	s *lab.Suite,
	worker, prefix string,
	vars map[string]string,
	clock *streamGrowthFakeClock,
	doer *streamGrowthFakeDoer,
) (*platform.Env, *streamGrowthMongoAdapter, *streamGrowthCacheAdapter) {
	streamGrowthRememberInProcessSecrets(s)
	mongoAdapter := &streamGrowthMongoAdapter{db: s.DB}
	cacheAdapter := &streamGrowthCacheAdapter{client: s.Redis}
	env := &platform.Env{
		Name:   worker,
		Prefix: prefix,
		Args:   []string{"--once"},
		Vars:   platform.MapVars(vars),
		Clock:  clock,
		Mongo:  mongoAdapter,
		Cache:  cacheAdapter,
		HTTP:   doer,
	}
	env.Growth = growth.New(env)
	return env, mongoAdapter, cacheAdapter
}

func streamGrowthRequireRunSucceeded(err error, label string) error {
	if err != nil {
		return fmt.Errorf("%s: in-process worker run failed: %w", label, err)
	}
	return nil
}

func streamGrowthRequirePassFailed(err error, label string) error {
	if err == nil {
		return fmt.Errorf("%s: expected in-process --once pass failure, got nil", label)
	}
	if !errors.Is(err, platform.ErrPassFailed) {
		return fmt.Errorf("%s: expected ErrPassFailed, got %v", label, err)
	}
	var passErr *platform.PassError
	if !errors.As(err, &passErr) {
		return fmt.Errorf("%s: expected *platform.PassError, got %T (%v)", label, err, err)
	}
	return nil
}

func streamGrowthRequireStartupRejected(err error, wantText, label string) error {
	if err == nil {
		return fmt.Errorf("%s: expected startup rejection, got nil", label)
	}
	if !errors.Is(err, platform.ErrStartupFailed) {
		return fmt.Errorf("%s: expected ErrStartupFailed, got %v", label, err)
	}
	var startupErr *platform.StartupError
	if !errors.As(err, &startupErr) {
		return fmt.Errorf("%s: expected *platform.StartupError, got %T (%v)", label, err, err)
	}
	if !strings.Contains(err.Error(), wantText) {
		return fmt.Errorf("%s: startup error %q does not contain %q", label, err.Error(), wantText)
	}
	return nil
}

func streamGrowthRequireHTTPCalls(doer *streamGrowthFakeDoer, want int, label string) ([]streamGrowthHTTPCall, error) {
	calls := doer.Calls()
	if len(calls) != want {
		return nil, fmt.Errorf("%s: in-process HTTP calls = %d, want %d (%+v)", label, len(calls), want, calls)
	}
	if pending := doer.PendingReplies(); pending != 0 {
		return nil, fmt.Errorf("%s: %d unused in-process fake HTTP replies", label, pending)
	}
	return calls, nil
}

func streamGrowthRequireHTTPCall(call streamGrowthHTTPCall, method, url, authKey, label string) error {
	if call.Method != method {
		return fmt.Errorf("%s: HTTP method = %q, want %q", label, call.Method, method)
	}
	if call.URL != url {
		return fmt.Errorf("%s: HTTP URL = %q, want %q", label, call.URL, url)
	}
	if call.Authorization != "Bearer "+authKey {
		return fmt.Errorf("%s: Authorization header = %q, want Bearer fixture key", label, call.Authorization)
	}
	if call.ContentType != "application/json" {
		return fmt.Errorf("%s: Content-Type = %q, want application/json", label, call.ContentType)
	}
	return nil
}

func streamGrowthParseEvents(body string) ([]map[string]any, error) {
	object, err := streamParseJSONObject(body)
	if err != nil {
		return nil, fmt.Errorf("decode events envelope: %w", err)
	}
	raw, ok := object["events"]
	if !ok {
		return nil, errors.New("events envelope has no events field")
	}
	items := streamArray(raw)
	if items == nil && raw != nil {
		return nil, errors.New("events envelope events is not an array")
	}
	events := make([]map[string]any, len(items))
	for i, item := range items {
		event := streamMap(item)
		if event == nil {
			return nil, fmt.Errorf("events[%d] is not an object", i)
		}
		events[i] = event
	}
	return events, nil
}

func streamGrowthRequireHexField(doc map[string]any, key string, length int, label string) (string, error) {
	value, ok := streamString(doc[key])
	if !ok || !streamHex(value, length) {
		return "", fmt.Errorf("%s: %s = %#v, want %d lowercase hex characters", label, key, doc[key], length)
	}
	return value, nil
}

func streamGrowthRequireCounter(doc map[string]any, want int64, label string, path ...string) error {
	value := streamGetPath(doc, path...)
	if value == nil {
		if want == 0 {
			return nil
		}
		return fmt.Errorf("%s: %s is missing/nil, want %d", label, strings.Join(path, "."), want)
	}
	got, ok := streamInt(value)
	if !ok {
		return fmt.Errorf("%s: %s is not numeric (%#v)", label, strings.Join(path, "."), value)
	}
	if got != want {
		return fmt.Errorf("%s: %s = %d, want %d", label, strings.Join(path, "."), got, want)
	}
	return nil
}

func streamGrowthDeleteCollection(ctx context.Context, s *lab.Suite, collection string, filter any) error {
	if _, err := s.DB.Collection(collection).DeleteMany(ctx, filter); err != nil {
		return fmt.Errorf("reset in-process %s: %w", collection, err)
	}
	return nil
}

func streamGrowthResetCommercialStorage(ctx context.Context, s *lab.Suite) error {
	for _, collection := range []string{
		streamGrowthCommercialStateCollection,
		streamGrowthHealthCollection,
		streamDomainEventsCollection,
		"ai_usage_receipts",
		streamUsersCollection,
		streamGrowthPreferencesCollection,
	} {
		if err := streamGrowthDeleteCollection(ctx, s, collection, bson.M{}); err != nil {
			return err
		}
	}
	return nil
}

func streamGrowthResetDeliveryStorage(ctx context.Context, s *lab.Suite, outboxIDs []string) error {
	if err := streamGrowthDeleteCollection(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": bson.M{"$in": outboxIDs}}); err != nil {
		return err
	}
	return streamGrowthDeleteCollection(ctx, s, streamGrowthHealthCollection, bson.M{})
}

// streamGrowthRequireLabPrivateURLRejected is a lab/CLI policy check, distinct
// from the in-process configured-path checks below: the child-process lab
// environment validator must keep rejecting the private growth host before a
// process is launched.
func streamGrowthRequireLabPrivateURLRejected(ctx context.Context, s *lab.Suite, env map[string]string, label string) error {
	result, err := s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	if err == nil {
		return fmt.Errorf("%s: lab accepted private growth URL (exit=%d stdout=%q stderr=%q)", label, result.ExitCode, streamClip(result.Stdout), streamClip(result.Stderr))
	}
	if !strings.Contains(err.Error(), "GROWTH_URL") || !strings.Contains(err.Error(), "loopback only") {
		return fmt.Errorf("%s: lab rejection = %v, want GROWTH_URL loopback-only validation error", label, err)
	}
	if result.Stdout != "" || result.Stderr != "" {
		return fmt.Errorf("%s: rejected lab child wrote output stdout=%q stderr=%q", label, streamClip(result.Stdout), streamClip(result.Stderr))
	}
	return nil
}

func streamGrowthObjectIDAt(base time.Time, offsetSeconds, sequence int64) (bson.ObjectID, string, error) {
	hexID := fmt.Sprintf("%08x%016x", uint32(base.Unix()+offsetSeconds), uint64(sequence))
	oid, err := bson.ObjectIDFromHex(hexID)
	if err != nil {
		return bson.NilObjectID, "", fmt.Errorf("in-process growth fixture object ID %q: %w", hexID, err)
	}
	return oid, hexID, nil
}

func streamGrowthObjectIDHexAt(base time.Time, offsetSeconds, sequence int64) string {
	return fmt.Sprintf("%08x%016x", uint32(base.Unix()+offsetSeconds), uint64(sequence))
}
