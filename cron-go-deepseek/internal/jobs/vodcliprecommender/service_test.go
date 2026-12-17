package vodcliprecommender

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

type serviceFakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func (c *serviceFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *serviceFakeClock) After(duration time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *serviceFakeClock) Sleep(ctx context.Context, duration time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, duration)
	return nil
}

func (c *serviceFakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

type serviceLogEntry struct {
	Level   string
	Message string
	Fields  map[string]any
}

type serviceFakeLogger struct {
	mu      sync.Mutex
	entries []serviceLogEntry
}

func (l *serviceFakeLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, serviceLogEntry{Level: level, Message: message, Fields: fields})
	return nil
}

func (l *serviceFakeLogger) find(level, message string) (serviceLogEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, entry := range l.entries {
		if entry.Level == level && entry.Message == message {
			return entry, true
		}
	}
	return serviceLogEntry{}, false
}

type serviceFakeLease struct {
	acquireOK    bool
	acquireCalls int
	acquireErr   error
	renewOK      bool
	renewCalls   int
	renewErr     error
	releaseCalls int
	releaseErr   error
}

func newServiceFakeLease() *serviceFakeLease {
	return &serviceFakeLease{acquireOK: true, renewOK: true}
}

func (l *serviceFakeLease) Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.acquireCalls++
	return l.acquireOK, l.acquireErr
}

func (l *serviceFakeLease) Renew(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	l.renewCalls++
	return l.renewOK, l.renewErr
}

func (l *serviceFakeLease) Release(ctx context.Context, key, token string) error {
	l.releaseCalls++
	return l.releaseErr
}

type serviceRequeueCall struct {
	owner       string
	raw         string
	replacement string
}

type serviceFakeTransport struct {
	mu                    sync.Mutex
	bmoveResults          []string
	bmoveCalls            int
	bmoveErr              error
	ackCalls              []string
	ackOwns               bool
	ackErr                error
	requeueCalls          []serviceRequeueCall
	requeueOwns           bool
	requeueErr            error
	deadLetterCalls       []serviceRequeueCall
	deadLetterOwns        bool
	deadLetterErr         error
	recoverQueue          []string
	recoverCalls          int
	recoverOwns           bool
	recoverErr            error
	pushDeadLetterPayload []string
	pushDeadLetterErr     error
}

func newServiceFakeTransport() *serviceFakeTransport {
	return &serviceFakeTransport{ackOwns: true, requeueOwns: true, deadLetterOwns: true, recoverOwns: true}
}

func (t *serviceFakeTransport) Acknowledge(ctx context.Context, owner, raw string) (int64, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ackCalls = append(t.ackCalls, raw)
	if t.ackErr != nil {
		return 0, false, t.ackErr
	}
	return 1, t.ackOwns, nil
}

func (t *serviceFakeTransport) Requeue(ctx context.Context, owner, raw, replacement string) (int64, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requeueCalls = append(t.requeueCalls, serviceRequeueCall{owner: owner, raw: raw, replacement: replacement})
	if t.requeueErr != nil {
		return 0, false, t.requeueErr
	}
	return 1, t.requeueOwns, nil
}

func (t *serviceFakeTransport) DeadLetter(ctx context.Context, owner, raw, deadPayload string) (int64, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.deadLetterCalls = append(t.deadLetterCalls, serviceRequeueCall{owner: owner, raw: raw, replacement: deadPayload})
	if t.deadLetterErr != nil {
		return 0, false, t.deadLetterErr
	}
	return 1, t.deadLetterOwns, nil
}

func (t *serviceFakeTransport) RecoverOne(ctx context.Context, owner string) (string, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recoverCalls++
	if t.recoverErr != nil {
		return "", false, t.recoverErr
	}
	if len(t.recoverQueue) == 0 {
		return "", t.recoverOwns, nil
	}
	payload := t.recoverQueue[0]
	t.recoverQueue = t.recoverQueue[1:]
	return payload, t.recoverOwns, nil
}

func (t *serviceFakeTransport) PushDeadLetter(ctx context.Context, payload string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pushDeadLetterPayload = append(t.pushDeadLetterPayload, payload)
	return t.pushDeadLetterErr
}

func (t *serviceFakeTransport) BLMove(ctx context.Context, timeout time.Duration) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.bmoveCalls++
	if t.bmoveErr != nil {
		return "", t.bmoveErr
	}
	if len(t.bmoveResults) == 0 {
		return "", nil
	}
	result := t.bmoveResults[0]
	t.bmoveResults = t.bmoveResults[1:]
	return result, nil
}

type serviceRetryCall struct {
	claim queue.Claim
	job   queue.Job
	due   time.Time
}

type serviceFakeDurable struct {
	mu             sync.Mutex
	claimResult    queue.ClaimResult
	claimErr       error
	claimCalls     int
	claimOwner     string
	completeCalls  int
	completeFalse  bool
	completeErr    error
	retryCalls     []serviceRetryCall
	retryFalse     bool
	retryErr       error
	deadCalls      []string
	deadFalse      bool
	deadErr        error
	uncertainCalls []string
	uncertainFalse bool
	uncertainErr   error
	renewCalls     int
	renewOK        bool
	renewErr       error
	assertCalls    int
	assertOK       bool
	assertErr      error
	recoverCalls   int
	recoverResult  queue.RecoverResult
	recoverErr     error
}

func newServiceFakeDurable() *serviceFakeDurable {
	return &serviceFakeDurable{renewOK: true, assertOK: true}
}

func (d *serviceFakeDurable) Claim(ctx context.Context, job queue.Job, owner string) (queue.ClaimResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.claimCalls++
	d.claimOwner = owner
	if d.claimErr != nil {
		return queue.ClaimResult{}, d.claimErr
	}
	if d.claimResult.Status == "" {
		claim := queue.Claim{IntentID: "intent-1", QueueKey: clips.ClipRecommendationsQueueKey, Owner: owner, Token: "token-1"}
		return queue.ClaimResult{Status: queue.ClaimStatusClaimed, Job: job, Claim: &claim}, nil
	}
	return d.claimResult, nil
}

func (d *serviceFakeDurable) Complete(ctx context.Context, claim queue.Claim) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.completeCalls++
	if d.completeErr != nil {
		return false, d.completeErr
	}
	return !d.completeFalse, nil
}

func (d *serviceFakeDurable) Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.retryCalls = append(d.retryCalls, serviceRetryCall{claim: claim, job: job, due: due})
	if d.retryErr != nil {
		return false, d.retryErr
	}
	return !d.retryFalse, nil
}

func (d *serviceFakeDurable) Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadCalls = append(d.deadCalls, reason)
	if d.deadErr != nil {
		return false, d.deadErr
	}
	return !d.deadFalse, nil
}

func (d *serviceFakeDurable) Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.uncertainCalls = append(d.uncertainCalls, reason)
	if d.uncertainErr != nil {
		return false, d.uncertainErr
	}
	return !d.uncertainFalse, nil
}

func (d *serviceFakeDurable) Renew(ctx context.Context, claim queue.Claim) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.renewCalls++
	return d.renewOK, d.renewErr
}

func (d *serviceFakeDurable) AssertActive(ctx context.Context, claim queue.Claim) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.assertCalls++
	return d.assertOK, d.assertErr
}

func (d *serviceFakeDurable) Recover(ctx context.Context) (queue.RecoverResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recoverCalls++
	return d.recoverResult, d.recoverErr
}

type serviceFakeWorkflow struct {
	mu     sync.Mutex
	calls  int
	inputs []clips.WorkflowInput
	result clips.WorkflowResult
	err    error
	onRun  func(ctx context.Context, input clips.WorkflowInput) (clips.WorkflowResult, error)
}

func (w *serviceFakeWorkflow) Run(ctx context.Context, input clips.WorkflowInput) (clips.WorkflowResult, error) {
	w.mu.Lock()
	w.calls++
	w.inputs = append(w.inputs, input)
	fn := w.onRun
	result := w.result
	err := w.err
	w.mu.Unlock()
	if fn != nil {
		return fn(ctx, input)
	}
	return result, err
}

type serviceHarness struct {
	svc        *Service
	cfg        Config
	clock      *serviceFakeClock
	lease      *serviceFakeLease
	transport  *serviceFakeTransport
	durable    *serviceFakeDurable
	workflow   *serviceFakeWorkflow
	logger     *serviceFakeLogger
	stopCalls  int
	fetchCalls []string
	reconciles int
}

func newServiceHarness(now time.Time) *serviceHarness {
	clock := &serviceFakeClock{now: now}
	lease := newServiceFakeLease()
	transport := newServiceFakeTransport()
	durable := newServiceFakeDurable()
	workflow := &serviceFakeWorkflow{}
	logger := &serviceFakeLogger{}
	h := &serviceHarness{
		clock: clock, lease: lease, transport: transport, durable: durable, workflow: workflow, logger: logger,
		cfg: Config{
			LockKey:                 "worker:clip-recommendations:lock",
			LockTTLSeconds:          1800,
			LockTTL:                 30 * time.Minute,
			LockRetryMS:             10000,
			LockRetry:               10 * time.Second,
			QueueBlockTimeout:       5 * time.Second,
			JobMaxAttempts:          2,
			HeartbeatFailureLimit:   3,
			RequeueDelay:            5 * time.Second,
			JobMaxAgeSeconds:        86400,
			ReconciliationInterval:  15 * time.Minute,
			ReconciliationBatchSize: 25,
			RunOnce:                 true,
		},
	}
	h.svc = NewService(Dependencies{
		Clock:     clock,
		Lease:     lease,
		Transport: transport,
		Durable:   durable,
		Workflow:  workflow,
		FetchLatestVod: func(ctx context.Context, channelID string) (*clips.TwitchVodInfo, error) {
			h.fetchCalls = append(h.fetchCalls, channelID)
			return nil, nil
		},
		Reconcile: func(ctx context.Context, shouldContinue func() bool) (int, error) {
			h.reconciles++
			return 0, nil
		},
		Log:         logger,
		RequestStop: func() { h.stopCalls++ },
	}, h.cfg)
	h.svc.OwnerID = "owner-1"
	return h
}

func serviceJob(requestedAt time.Time, data map[string]any) queue.Job {
	return queue.Job{
		ID:          "job-1",
		Job:         clips.ClipRecommendationAnalysisJob,
		RequestedAt: requestedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		ChannelID:   "channel-123",
		RequestedBy: "viewer",
		Data:        data,
	}
}

func serializeForService(t *testing.T, job queue.Job) string {
	t.Helper()
	raw, err := queue.Serialize(job)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestServiceStaleMissingChannelFutureAndSuccessPaths(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("stale-dead-letter-without-workflow", func(t *testing.T) {
		h := newServiceHarness(now)
		raw := serializeForService(t, serviceJob(now.Add(-25*time.Hour), map[string]any{"vodUrl": "url"}))
		h.transport.bmoveResults = []string{raw}
		outcome, err := h.svc.Pass(context.Background())
		if err != nil || outcome.Events != 1 {
			t.Fatalf("pass = %#v, %v", outcome, err)
		}
		if h.workflow.calls != 0 || len(h.durable.deadCalls) != 1 || h.durable.deadCalls[0] != "Clip job failed or expired" ||
			len(h.transport.pushDeadLetterPayload) != 1 || len(h.transport.ackCalls) != 1 || h.durable.completeCalls != 0 {
			t.Fatalf("stale effects workflow=%d dead=%#v mirror=%d ack=%d complete=%d",
				h.workflow.calls, h.durable.deadCalls, len(h.transport.pushDeadLetterPayload), len(h.transport.ackCalls), h.durable.completeCalls)
		}
		if h.lease.releaseCalls != 1 {
			t.Fatalf("release calls = %d", h.lease.releaseCalls)
		}
		if _, ok := h.logger.find("warn", "Stale clip recommendation job moved to dead letter without processing"); !ok {
			t.Fatal("missing stale warning")
		}
	})
	t.Run("missing-channel-dead", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
		job.ChannelID = ""
		job.AccountID = ""
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.workflow.calls != 0 || len(h.durable.deadCalls) != 1 || len(h.transport.ackCalls) != 1 {
			t.Fatalf("missing channel effects workflow=%d dead=%d ack=%d", h.workflow.calls, len(h.durable.deadCalls), len(h.transport.ackCalls))
		}
		if _, ok := h.logger.find("warn", "Job without channel ID moved to dead letter"); !ok {
			t.Fatal("missing channel warning")
		}
	})
	t.Run("future-not-before-requeues", func(t *testing.T) {
		h := newServiceHarness(now)
		future := float64(now.Unix() + 3600)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url", "notBeforeUnix": future})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.workflow.calls != 0 || len(h.durable.retryCalls) != 1 || len(h.transport.ackCalls) != 1 || h.durable.completeCalls != 0 {
			t.Fatalf("future effects workflow=%d retry=%d ack=%d", h.workflow.calls, len(h.durable.retryCalls), len(h.transport.ackCalls))
		}
		retry := h.durable.retryCalls[0]
		if !retry.due.Equal(time.Unix(now.Unix()+3600, 0).UTC()) || retry.job.ID != "job-1" {
			t.Fatalf("retry = %#v", retry)
		}
	})
	t.Run("near-future-not-before-requeues-with-delay", func(t *testing.T) {
		h := newServiceHarness(now)
		future := float64(now.Unix() + 3)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url", "notBeforeUnix": future})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.workflow.calls != 0 || len(h.durable.retryCalls) != 1 || len(h.transport.ackCalls) != 1 || h.durable.completeCalls != 0 {
			t.Fatalf("near-future effects workflow=%d retry=%d ack=%d", h.workflow.calls, len(h.durable.retryCalls), len(h.transport.ackCalls))
		}
		retry := h.durable.retryCalls[0]
		if !retry.due.Equal(now.Add(5*time.Second)) || retry.job.ID != "job-1" {
			t.Fatalf("near-future retry = %#v want due %s", retry, now.Add(5*time.Second))
		}
		if got := retry.job.Data["notBeforeUnix"]; got != future {
			t.Fatalf("near-future retry notBeforeUnix = %#v want %v", got, future)
		}
	})
	t.Run("workflow-success-completes-then-acks", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{
			"channel": " streamer ", "sessionID": " session ", "streamID": "stream", "vodID": "123",
			"vodUrl": "https://www.twitch.tv/videos/123", "vodDurationMinutes": 90.0, "source": "stream_offline",
		})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.result = clips.WorkflowResult{Error: false, Status: "completed", Message: "done", RecommendationID: "rec-1", CandidateCount: intPtrTest(1), ApprovedCount: intPtrTest(1)}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.workflow.calls != 1 || h.durable.completeCalls != 1 || len(h.transport.ackCalls) != 1 || h.durable.claimCalls != 1 {
			t.Fatalf("success effects workflow=%d complete=%d ack=%d claim=%d", h.workflow.calls, h.durable.completeCalls, len(h.transport.ackCalls), h.durable.claimCalls)
		}
		input := h.workflow.inputs[0]
		if input.ChannelID != "channel-123" || input.Channel != "streamer" || input.SessionID != "session" ||
			input.StreamID != "stream" || input.VodID != "123" || input.VodURL != "https://www.twitch.tv/videos/123" ||
			input.Source != "stream_offline" || input.RequestedBy != "viewer" || input.QueueJobID != "job-1" ||
			input.VodDurationMinutes != 90 || input.RecoveryOnly || input.CleanupOnly {
			t.Fatalf("workflow input = %#v", input)
		}
		if _, ok := h.logger.find("info", "Processed VOD clip recommendation job"); !ok {
			t.Fatal("missing processed log")
		}
	})
}

func TestServiceWorkflowRetriesDeadLettersAndUncertainty(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("retryable-attempt-requeue", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url", "attempt": 1.0})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.result = clips.WorkflowResult{Error: true, Status: "failed", Message: "retry", Retryable: boolPtrTest(true)}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.durable.retryCalls) != 1 || len(h.durable.deadCalls) != 0 || len(h.transport.ackCalls) != 1 || h.durable.completeCalls != 0 ||
			len(h.transport.requeueCalls) != 0 {
			t.Fatalf("retryable effects retry=%d dead=%d ack=%d transportRequeue=%d", len(h.durable.retryCalls), len(h.durable.deadCalls), len(h.transport.ackCalls), len(h.transport.requeueCalls))
		}
		retry := h.durable.retryCalls[0]
		if retry.job.Data["attempt"] != 2.0 || !retry.due.Equal(now.Add(5*time.Second)) {
			t.Fatalf("retry job/due = %#v %s", retry.job.Data, retry.due)
		}
		if _, ok := h.logger.find("warn", "Failed workflow requeued for recovery"); !ok {
			t.Fatal("missing requeue log")
		}
	})
	t.Run("nonretryable-dead-letters-with-mirror", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.result = clips.WorkflowResult{Error: true, Status: "failed", Message: "permanent", Retryable: boolPtrTest(false)}
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.durable.deadCalls) != 1 || len(h.durable.retryCalls) != 0 || len(h.transport.pushDeadLetterPayload) != 1 || len(h.transport.ackCalls) != 1 {
			t.Fatalf("dead effects dead=%d retry=%d mirror=%d ack=%d", len(h.durable.deadCalls), len(h.durable.retryCalls), len(h.transport.pushDeadLetterPayload), len(h.transport.ackCalls))
		}
		if h.transport.pushDeadLetterPayload[0] != raw {
			t.Fatalf("dead mirror payload changed: %s", h.transport.pushDeadLetterPayload[0])
		}
		if _, ok := h.logger.find("warn", "Non-retryable workflow or exhausted retries moved to dead letter"); !ok {
			t.Fatal("missing dead-letter log")
		}
	})
	t.Run("unexpected-exception-marks-uncertain-and-acks", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.err = errors.New("boom after effect")
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.durable.uncertainCalls) != 1 || h.durable.uncertainCalls[0] != "boom after effect" ||
			h.durable.completeCalls != 0 || len(h.durable.retryCalls) != 0 || len(h.durable.deadCalls) != 0 ||
			len(h.transport.ackCalls) != 1 {
			t.Fatalf("uncertain effects uncertain=%#v complete=%d ack=%d", h.durable.uncertainCalls, h.durable.completeCalls, len(h.transport.ackCalls))
		}
		entry, ok := h.logger.find("error", "Clip job outcome uncertain")
		if !ok || entry.Fields["jobID"] != "job-1" || entry.Fields["error"] != "boom after effect" {
			t.Fatalf("uncertain log = %#v %v", entry, ok)
		}
	})
	t.Run("retry-transition-loss-retains-transport", func(t *testing.T) {
		h := newServiceHarness(now)
		cfg := h.cfg
		cfg.RunOnce = false
		h.svc.cfg = cfg
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url", "attempt": 1.0})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.result = clips.WorkflowResult{Error: true, Status: "failed", Message: "retry", Retryable: boolPtrTest(true)}
		h.durable.retryFalse = true
		outcome, err := h.svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("retry transition loss pass = %#v, %v", outcome, err)
		}
		if len(h.durable.retryCalls) != 1 || len(h.transport.ackCalls) != 0 || len(h.transport.requeueCalls) != 0 ||
			h.lease.releaseCalls != 1 || h.stopCalls != 1 {
			t.Fatalf("retry transition loss retry=%d ack=%d requeue=%d release=%d stop=%d",
				len(h.durable.retryCalls), len(h.transport.ackCalls), len(h.transport.requeueCalls), h.lease.releaseCalls, h.stopCalls)
		}
		if _, ok := h.logger.find("error", "Claim or acknowledgement lost; retaining transport payload"); !ok {
			t.Fatal("missing retry transition retained payload log")
		}
	})
	t.Run("claim-transition-loss-retains-transport", func(t *testing.T) {
		h := newServiceHarness(now)
		cfg := h.cfg
		cfg.RunOnce = false
		h.svc.cfg = cfg
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.workflow.result = clips.WorkflowResult{Error: false, Status: "completed", Message: "done"}
		h.durable.completeFalse = true
		outcome, err := h.svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("transition loss pass = %#v, %v", outcome, err)
		}
		if len(h.transport.ackCalls) != 0 || len(h.transport.pushDeadLetterPayload) != 0 || h.lease.releaseCalls != 1 || h.stopCalls != 1 {
			t.Fatalf("transition loss ack=%d mirror=%d release=%d stop=%d", len(h.transport.ackCalls), len(h.transport.pushDeadLetterPayload), h.lease.releaseCalls, h.stopCalls)
		}
		if _, ok := h.logger.find("error", "Claim or acknowledgement lost; retaining transport payload"); !ok {
			t.Fatal("missing retained payload log")
		}
	})
}

func TestServiceClaimErrorRequeuesTransportWithDelayAndLockLossStops(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("claim-error-requeue", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		h.durable.claimErr = errors.New("mongo unavailable")
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.transport.requeueCalls) != 1 || h.transport.requeueCalls[0].owner != "owner-1" ||
			h.transport.requeueCalls[0].raw != raw || h.transport.requeueCalls[0].replacement != raw {
			t.Fatalf("requeue call = %#v", h.transport.requeueCalls)
		}
		sleeps := h.clock.Sleeps()
		if len(sleeps) != 1 || sleeps[0] != time.Second {
			t.Fatalf("claim error sleeps = %#v", sleeps)
		}
		if len(h.transport.ackCalls) != 0 || len(h.durable.uncertainCalls) != 0 || len(h.durable.deadCalls) != 0 {
			t.Fatal("claim error should not ack or dead-letter")
		}
		if _, ok := h.logger.find("error", "Claim or acknowledgement lost; retaining transport payload"); !ok {
			t.Fatal("missing claim error log")
		}
	})
	t.Run("lock-loss-stops-and-releases", func(t *testing.T) {
		h := newServiceHarness(now)
		cfg := h.cfg
		cfg.RunOnce = false
		h.svc.cfg = cfg
		h.svc.lockLost.Store(true)
		outcome, err := h.svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("lock loss pass = %#v, %v", outcome, err)
		}
		if h.lease.releaseCalls != 1 || h.stopCalls != 1 || h.transport.bmoveCalls != 0 {
			t.Fatalf("lock loss release=%d stop=%d bmove=%d", h.lease.releaseCalls, h.stopCalls, h.transport.bmoveCalls)
		}
		if _, ok := h.logger.find("warn", "Worker lock lost. Exiting after current work."); !ok {
			t.Fatal("missing lock lost warning")
		}
	})
	t.Run("once-empty-queue-releases", func(t *testing.T) {
		h := newServiceHarness(now)
		if outcome, err := h.svc.Pass(context.Background()); err != nil || outcome.Events != 0 {
			t.Fatalf("empty once pass = %#v, %v", outcome, err)
		}
		if h.transport.bmoveCalls != 1 || h.lease.releaseCalls != 1 || h.stopCalls != 0 {
			t.Fatalf("empty once bmove=%d release=%d stop=%d", h.transport.bmoveCalls, h.lease.releaseCalls, h.stopCalls)
		}
	})
	t.Run("initialize-recovers-claims-and-reconciles", func(t *testing.T) {
		h := newServiceHarness(now)
		h.transport.recoverQueue = []string{"payload-一", "payload-二"}
		if err := h.svc.Initialize(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.transport.recoverCalls != 3 || h.reconciles != 1 || h.lease.renewCalls != 1 || h.durable.assertCalls != 0 {
			t.Fatalf("initialize transport=%d reconcile=%d renew=%d assert=%d", h.transport.recoverCalls, h.reconciles, h.lease.renewCalls, h.durable.assertCalls)
		}
		entry, ok := h.logger.find("info", "Worker initialized")
		if !ok || entry.Fields["recoveredClaims"] != 2 || entry.Fields["reconciledRecommendations"] != 0 ||
			entry.Fields["queueKey"] != clips.ClipRecommendationsQueueKey {
			t.Fatalf("initialize log = %#v %v", entry, ok)
		}
	})
	t.Run("latest-vod-miss-retries-then-dead", func(t *testing.T) {
		h := newServiceHarness(now)
		job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "twitch-latest:channel-123", "attempt": 1.0})
		raw := serializeForService(t, job)
		h.transport.bmoveResults = []string{raw}
		// fetchLatestVod returns nil (no recent VOD): attempt 1 of 2 requeues.
		if _, err := h.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.fetchCalls) != 1 || len(h.durable.retryCalls) != 1 || len(h.transport.ackCalls) != 1 || h.workflow.calls != 0 {
			t.Fatalf("latest vod miss retry fetch=%d retry=%d ack=%d workflow=%d", len(h.fetchCalls), len(h.durable.retryCalls), len(h.transport.ackCalls), h.workflow.calls)
		}
		// Attempt 2 hits the cap and dead-letters.
		h2 := newServiceHarness(now)
		job2 := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "twitch-latest:channel-123", "attempt": 2.0})
		raw2 := serializeForService(t, job2)
		h2.transport.bmoveResults = []string{raw2}
		if _, err := h2.svc.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h2.fetchCalls) != 1 || len(h2.durable.deadCalls) != 1 || len(h2.transport.pushDeadLetterPayload) != 1 || len(h2.transport.ackCalls) != 1 {
			t.Fatalf("latest vod miss dead fetch=%d dead=%d mirror=%d ack=%d", len(h2.fetchCalls), len(h2.durable.deadCalls), len(h2.transport.pushDeadLetterPayload), len(h2.transport.ackCalls))
		}
		if _, ok := h2.logger.find("warn", "No recent Twitch VOD found; moved job to dead letter"); !ok {
			t.Fatal("missing latest VOD dead warning")
		}
	})
}

func TestServiceWorkflowAssertActiveFencesLockAndClaim(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	h := newServiceHarness(now)
	job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
	raw := serializeForService(t, job)
	h.transport.bmoveResults = []string{raw}
	called := false
	h.workflow.onRun = func(ctx context.Context, input clips.WorkflowInput) (clips.WorkflowResult, error) {
		called = true
		if err := input.AssertActive(ctx); err != nil {
			return clips.WorkflowResult{}, err
		}
		return clips.WorkflowResult{Error: false, Status: "completed", Message: "done"}, nil
	}
	if _, err := h.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !called || h.lease.renewCalls != 1 || h.durable.assertCalls != 1 || h.durable.completeCalls != 1 {
		t.Fatalf("assert active called=%v renew=%d assert=%d complete=%d", called, h.lease.renewCalls, h.durable.assertCalls, h.durable.completeCalls)
	}
	// Lost claim renewal is reported as a Mongo claim loss.
	h2 := newServiceHarness(now)
	h2.durable.assertOK = false
	h2.workflow.onRun = func(ctx context.Context, input clips.WorkflowInput) (clips.WorkflowResult, error) {
		return clips.WorkflowResult{}, input.AssertActive(ctx)
	}
	h2.transport.bmoveResults = []string{raw}
	if _, err := h2.svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h2.durable.uncertainCalls) != 1 || !strings.Contains(h2.durable.uncertainCalls[0], "Clip Mongo claim lost") {
		t.Fatalf("lost claim uncertain = %#v", h2.durable.uncertainCalls)
	}
}

func TestServiceClaimBusyOrTerminalAcknowledgesWithoutReplay(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, status := range []string{queue.ClaimStatusBusy, queue.ClaimStatusTerminal} {
		t.Run(status, func(t *testing.T) {
			h := newServiceHarness(now)
			job := serviceJob(now.Add(-time.Minute), map[string]any{"vodUrl": "url"})
			raw := serializeForService(t, job)
			h.transport.bmoveResults = []string{raw}
			h.durable.claimResult = queue.ClaimResult{Status: status, Job: job}
			outcome, err := h.svc.Pass(context.Background())
			if err != nil || outcome.Events != 0 {
				t.Fatalf("pass = %#v, %v", outcome, err)
			}
			if h.durable.claimCalls != 1 || h.workflow.calls != 0 || len(h.transport.ackCalls) != 1 ||
				h.durable.completeCalls != 0 || len(h.durable.retryCalls) != 0 || len(h.durable.deadCalls) != 0 ||
				len(h.durable.uncertainCalls) != 0 || len(h.transport.requeueCalls) != 0 {
				t.Fatalf("replay effects claim=%d workflow=%d ack=%d complete=%d retry=%d dead=%d uncertain=%d requeue=%d",
					h.durable.claimCalls, h.workflow.calls, len(h.transport.ackCalls), h.durable.completeCalls,
					len(h.durable.retryCalls), len(h.durable.deadCalls), len(h.durable.uncertainCalls), len(h.transport.requeueCalls))
			}
			if len(h.transport.ackCalls) != 1 || h.transport.ackCalls[0] != raw {
				t.Fatalf("ack payloads = %#v", h.transport.ackCalls)
			}
		})
	}
}

func TestServiceRecoveryInterruptedClaimsOwnershipLossStops(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	h := newServiceHarness(now)
	h.transport.recoverOwns = false
	if err := h.svc.Initialize(context.Background()); err == nil || err.Error() != "Clip worker no longer owns the queue lease" {
		t.Fatalf("ownership loss error = %v", err)
	}
	if !h.svc.lockLost.Load() || !h.svc.shutdownReq.Load() {
		t.Fatal("ownership loss did not mark lock lost")
	}
}

func intPtrTest(value int) *int    { return &value }
func boolPtrTest(value bool) *bool { return &value }
