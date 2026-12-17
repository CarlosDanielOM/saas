package polarevents

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

type recordedHTTPCall struct {
	Method      string
	URL         string
	Auth        string
	ContentType string
	Accept      string
}

type fakeDoer struct {
	mu      sync.Mutex
	calls   []recordedHTTPCall
	handler func(call recordedHTTPCall) (int, string, error)
}

func (d *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	call := recordedHTTPCall{
		Method:      req.Method,
		URL:         req.URL.String(),
		Auth:        req.Header.Get("Authorization"),
		ContentType: req.Header.Get("Content-Type"),
		Accept:      req.Header.Get("Accept"),
	}
	d.mu.Lock()
	d.calls = append(d.calls, call)
	handler := d.handler
	d.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("unexpected HTTP request %s %s", req.Method, req.URL.String())
	}
	status, body, err := handler(call)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (d *fakeDoer) recorded() []recordedHTTPCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recordedHTTPCall(nil), d.calls...)
}

type evalRecord struct {
	Script string
	Keys   []string
	Args   []any
}

type fakeRedis struct {
	redis.UniversalClient
	mu        sync.Mutex
	evalCalls []evalRecord
	delCalls  [][]string
	evalErr   error
}

func (r *fakeRedis) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evalCalls = append(r.evalCalls, evalRecord{
		Script: script,
		Keys:   append([]string(nil), keys...),
		Args:   append([]any(nil), args...),
	})
	cmd := redis.NewCmd(ctx)
	if r.evalErr != nil {
		cmd.SetErr(r.evalErr)
		return cmd
	}
	cmd.SetVal(int64(1))
	return cmd
}

func (r *fakeRedis) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delCalls = append(r.delCalls, append([]string(nil), keys...))
	return redis.NewIntResult(int64(len(keys)), nil)
}

type fakeCacheProvider struct {
	client  redis.UniversalClient
	callers []string
	err     error
}

func (c *fakeCacheProvider) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.callers = append(c.callers, caller)
	if c.err != nil {
		return nil, c.err
	}
	if c.client == nil {
		return nil, fmt.Errorf("missing fake redis")
	}
	return c.client, nil
}

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time                             { return c.now }
func (c *fakeClock) After(time.Duration) <-chan time.Time       { return make(chan time.Time) }
func (c *fakeClock) Sleep(context.Context, time.Duration) error { return nil }

type fakePlanStore struct {
	findCustomerID    string
	findCustomerFound bool
	findCustomerErr   error
	findCustomerCalls []string
	findLink          *domain.PolarOwner
	findLinkFound     bool
	findLinkErr       error
	findLinkCalls     []string
	findLegacyID      string
	findLegacyFound   bool
	findLegacyErr     error
	findLegacyCalls   []struct{ channelID, subjectID string }
	owner             *domain.PolarOwner
	ownerFound        bool
	ownerErr          error
	ownerCalls        []string
	project           *domain.PolarOwner
	projectFound      bool
	projectErr        error
	projectCalls      []domain.PolarPlanWrite
	fallback          *domain.PolarOwner
	fallbackFound     bool
	fallbackErr       error
	fallbackCalls     []string
	clearErr          error
	clearCalls        []struct{ ownerID, eventKey string }
	save              *domain.PolarOwner
	saveFound         bool
	saveErr           error
	saveFunc          func(ownerID string, occurredAt time.Time, eventKey string, meters []any) (*domain.PolarOwner, bool, error)
	saveCalls         []struct {
		ownerID    string
		occurredAt time.Time
		eventKey   string
		meters     []any
	}
}

func (s *fakePlanStore) FindOwnerIDByCustomerID(_ context.Context, customerID string) (string, bool, error) {
	s.findCustomerCalls = append(s.findCustomerCalls, customerID)
	return s.findCustomerID, s.findCustomerFound, s.findCustomerErr
}

func (s *fakePlanStore) FindOwnerLinkByID(_ context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	s.findLinkCalls = append(s.findLinkCalls, ownerID)
	return s.findLink, s.findLinkFound, s.findLinkErr
}

func (s *fakePlanStore) FindOwnerIDByLegacyTwitch(_ context.Context, channelID, subjectID string) (string, bool, error) {
	s.findLegacyCalls = append(s.findLegacyCalls, struct{ channelID, subjectID string }{channelID, subjectID})
	return s.findLegacyID, s.findLegacyFound, s.findLegacyErr
}

func (s *fakePlanStore) FindOwnerByID(_ context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	s.ownerCalls = append(s.ownerCalls, ownerID)
	return s.owner, s.ownerFound, s.ownerErr
}

func (s *fakePlanStore) ProjectPlan(_ context.Context, input domain.PolarPlanWrite) (*domain.PolarOwner, bool, error) {
	s.projectCalls = append(s.projectCalls, input)
	return s.project, s.projectFound, s.projectErr
}

func (s *fakePlanStore) FindOwnerFallback(_ context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	s.fallbackCalls = append(s.fallbackCalls, ownerID)
	return s.fallback, s.fallbackFound, s.fallbackErr
}

func (s *fakePlanStore) ClearPlanEffectsPending(_ context.Context, ownerID, eventKey string) error {
	s.clearCalls = append(s.clearCalls, struct{ ownerID, eventKey string }{ownerID, eventKey})
	return s.clearErr
}

func (s *fakePlanStore) SaveCreditSnapshot(_ context.Context, ownerID string, occurredAt time.Time, eventKey string, meters []any) (*domain.PolarOwner, bool, error) {
	s.saveCalls = append(s.saveCalls, struct {
		ownerID    string
		occurredAt time.Time
		eventKey   string
		meters     []any
	}{ownerID, occurredAt, eventKey, append([]any(nil), meters...)})
	if s.saveFunc != nil {
		return s.saveFunc(ownerID, occurredAt, eventKey, meters)
	}
	return s.save, s.saveFound, s.saveErr
}

func testPolarEnv(doer platform.Doer, cache platform.Cache) *platform.Env {
	return &platform.Env{
		Vars: platform.MapVars{
			"POLARSH_OAT":          "test-token",
			"POLARSH_API_BASE_URL": "http://polar.test",
		},
		HTTP:  doer,
		Cache: cache,
		Clock: &fakeClock{now: time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)},
	}
}
