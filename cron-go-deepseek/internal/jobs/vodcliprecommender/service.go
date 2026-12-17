package vodcliprecommender

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

// Lease is the worker lock boundary.
type Lease interface {
	Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	Renew(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, key, token string) error
}

// ClaimTransport is the shared Redis queue/processing-list boundary using the
// exact clip claim scripts.
type ClaimTransport interface {
	Acknowledge(ctx context.Context, owner, raw string) (removed int64, owns bool, err error)
	Requeue(ctx context.Context, owner, raw, replacement string) (moved int64, owns bool, err error)
	DeadLetter(ctx context.Context, owner, raw, deadPayload string) (moved int64, owns bool, err error)
	RecoverOne(ctx context.Context, owner string) (payload string, owns bool, err error)
	PushDeadLetter(ctx context.Context, payload string) error
	BLMove(ctx context.Context, timeout time.Duration) (string, error)
}

// Durable is the shared internal/queue durable cron job boundary.
type Durable interface {
	Claim(ctx context.Context, job queue.Job, owner string) (queue.ClaimResult, error)
	Complete(ctx context.Context, claim queue.Claim) (bool, error)
	Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error)
	Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error)
	Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error)
	Renew(ctx context.Context, claim queue.Claim) (bool, error)
	AssertActive(ctx context.Context, claim queue.Claim) (bool, error)
	Recover(ctx context.Context) (queue.RecoverResult, error)
}

// WorkflowRunner is the clip workflow boundary.
type WorkflowRunner interface {
	Run(ctx context.Context, input clips.WorkflowInput) (clips.WorkflowResult, error)
}

// Dependencies are the injected collaborators of one worker run.
type Dependencies struct {
	Clock          platform.Clock
	Lease          Lease
	Transport      ClaimTransport
	Durable        Durable
	Workflow       WorkflowRunner
	FetchLatestVod func(ctx context.Context, channelID string) (*clips.TwitchVodInfo, error)
	Reconcile      func(ctx context.Context, shouldContinue func() bool) (int, error)
	Log            platform.Logger
	RequestStop    func()
}

// Service owns lock/heartbeat lifecycle, queue consumption, claim fencing,
// recovery, reconciliation, and bounded workflow decisions.
type Service struct {
	cfg     Config
	deps    Dependencies
	OwnerID string

	stateMu      sync.Mutex
	activeClaim  *queue.Claim
	lockLost     atomic.Bool
	shutdownReq  atomic.Bool
	stopped      atomic.Bool
	durableLost  atomic.Bool
	transitioned atomic.Bool
	lockLostLog  atomic.Bool

	heartbeatStop chan struct{}
	heartbeatDone chan struct{}
	heartbeatSet  bool

	cleanupMu  sync.Mutex
	cleaned    bool
	cleanupErr error

	nextRecoveryAt  time.Time
	nextReconcileAt time.Time
}

// NewService constructs the clip worker service over local interfaces.
func NewService(deps Dependencies, cfg Config) *Service {
	owner := fmt.Sprintf("%d-%d", os.Getpid(), clips.ClockNow(deps.Clock).UnixMilli())
	return &Service{cfg: cfg, deps: deps, OwnerID: owner}
}

func (s *Service) now() time.Time { return clips.ClockNow(s.deps.Clock) }

func (s *Service) after(duration time.Duration) <-chan time.Time {
	return clips.ClockAfter(s.deps.Clock, duration)
}

func (s *Service) sleep(ctx context.Context, duration time.Duration) error {
	return clips.ClockSleep(ctx, s.deps.Clock, duration)
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any, channelID string) {
	if s.deps.Log == nil {
		return
	}
	_ = s.deps.Log.Log(ctx, level, logWorker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
		ChannelID:   channelID,
	})
}

func (s *Service) setActiveClaim(claim *queue.Claim) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if claim == nil {
		s.activeClaim = nil
		return
	}
	copyClaim := *claim
	s.activeClaim = &copyClaim
}

func (s *Service) currentClaim() *queue.Claim {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.activeClaim == nil {
		return nil
	}
	copyClaim := *s.activeClaim
	return &copyClaim
}

func (s *Service) claimMatches(claim queue.Claim) bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.activeClaim != nil && *s.activeClaim == claim
}

var errOwnershipLost = errors.New("Clip worker no longer owns the queue lease")

func (s *Service) requireOwnership(owns bool) error {
	if owns {
		return nil
	}
	s.lockLost.Store(true)
	s.shutdownReq.Store(true)
	return errOwnershipLost
}

// AcquireLock loops until it owns the worker lock or ctx stops.
func (s *Service) AcquireLock(ctx context.Context) error {
	ctx = contextOrBackground(ctx)
	for {
		acquired, err := s.deps.Lease.Acquire(ctx, s.cfg.LockKey, s.OwnerID, s.cfg.LockTTL)
		if err != nil {
			return err
		}
		if acquired {
			return nil
		}
		s.log(ctx, platform.LogLevelWarn, "Another worker is active. Waiting for lock.", map[string]any{
			"retryInMs": s.cfg.LockRetryMS,
		}, "")
		if err := s.sleep(ctx, s.cfg.LockRetry); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// StartHeartbeat starts the bounded worker lock renewal loop.
func (s *Service) StartHeartbeat() {
	stop := make(chan struct{})
	done := make(chan struct{})
	s.heartbeatStop = stop
	s.heartbeatDone = done
	s.heartbeatSet = true
	interval := s.cfg.LockTTL / time.Duration(s.cfg.HeartbeatFailureLimit+1)
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	go func() {
		defer close(done)
		failures := 0
		for {
			select {
			case <-stop:
				return
			case <-s.after(interval):
			}
			renewCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
			ok, err := s.deps.Lease.Renew(renewCtx, s.cfg.LockKey, s.OwnerID, s.cfg.LockTTL)
			cancel()
			if err != nil {
				failures++
				s.log(context.Background(), platform.LogLevelWarn, "Worker lock heartbeat failed", map[string]any{
					"consecutiveFailures": failures,
					"failureLimit":        s.cfg.HeartbeatFailureLimit,
					"error":               err.Error(),
				}, "")
				if clips.ShouldStopAfterHeartbeatFailure(float64(failures), float64(s.cfg.HeartbeatFailureLimit)) {
					s.lockLost.Store(true)
					s.shutdownReq.Store(true)
					return
				}
				continue
			}
			if ok {
				failures = 0
				continue
			}
			s.lockLost.Store(true)
			s.shutdownReq.Store(true)
			return
		}
	}()
}

// Initialize runs startup claim recovery and reconciliation, then schedules the
// periodic passes.
func (s *Service) Initialize(ctx context.Context) error {
	ctx = contextOrBackground(ctx)
	recovered, err := s.recoverInterruptedClaims(ctx)
	if err != nil {
		return err
	}
	reconciled, err := s.reconcileRecoverable(ctx)
	if err != nil {
		return err
	}
	s.nextReconcileAt = s.now().Add(s.cfg.ReconciliationInterval)
	s.nextRecoveryAt = time.Time{}
	s.log(ctx, platform.LogLevelInfo, "Worker initialized", map[string]any{
		"queueKey":                  clips.ClipRecommendationsQueueKey,
		"recoveredClaims":           recovered,
		"reconciledRecommendations": reconciled,
	}, "")
	return nil
}

// Shutdown stops the heartbeat and releases the worker lock once.
func (s *Service) Shutdown() error {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	if s.cleaned {
		return s.cleanupErr
	}
	s.cleaned = true
	s.shutdownReq.Store(true)
	if s.heartbeatSet && s.heartbeatStop != nil {
		close(s.heartbeatStop)
		<-s.heartbeatDone
		s.heartbeatStop = nil
	}
	if s.OwnerID != "" && s.deps.Lease != nil {
		releaseCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
		s.cleanupErr = s.deps.Lease.Release(releaseCtx, s.cfg.LockKey, s.OwnerID)
		cancel()
	}
	return s.cleanupErr
}

func (s *Service) assertActive(ctx context.Context) error {
	if s.lockLost.Load() {
		s.lockLost.Store(true)
		s.shutdownReq.Store(true)
		return errOwnershipLost
	}
	ok, err := s.deps.Lease.Renew(ctx, s.cfg.LockKey, s.OwnerID, s.cfg.LockTTL)
	if err != nil {
		return err
	}
	if !ok {
		s.lockLost.Store(true)
		s.shutdownReq.Store(true)
		return errOwnershipLost
	}
	claim := s.currentClaim()
	if claim != nil {
		if s.durableLost.Load() {
			return errors.New("Clip Mongo claim lost")
		}
		active, err := s.deps.Durable.AssertActive(ctx, *claim)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("Clip Mongo claim lost")
		}
	}
	return nil
}

func (s *Service) acknowledgePhysical(ctx context.Context, raw string) error {
	_, owns, err := s.deps.Transport.Acknowledge(ctx, s.OwnerID, raw)
	if err != nil {
		return err
	}
	return s.requireOwnership(owns)
}

func (s *Service) startClaimRenewal(claim queue.Claim) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-s.after(60 * time.Second):
			}
			if !s.claimMatches(claim) {
				return
			}
			renewCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			ok, err := s.deps.Durable.Renew(renewCtx, claim)
			cancel()
			if err != nil || !ok {
				if s.claimMatches(claim) {
					s.durableLost.Store(true)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
}

func (s *Service) acknowledgeClaim(ctx context.Context, raw string) error {
	s.transitioned.Store(true)
	claim := s.currentClaim()
	if claim == nil {
		return errors.New("Clip claim completion lost")
	}
	ok, err := s.deps.Durable.Complete(ctx, *claim)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("Clip claim completion lost")
	}
	s.setActiveClaim(nil)
	return s.acknowledgePhysical(ctx, raw)
}

func (s *Service) requeueClaim(ctx context.Context, raw, replacement string) error {
	job, ok := queue.Parse(replacement)
	if !ok || s.currentClaim() == nil {
		return errors.New("Missing durable clip claim or retry payload")
	}
	notBeforeRaw := clips.DataOrNumberZero(job.Data, "notBeforeUnix")
	notBeforeMillis := notBeforeRaw * 1000
	nowMillis := float64(s.now().UnixMilli())
	dueMillis := math.Max(nowMillis+float64(s.cfg.RequeueDelay.Milliseconds()), notBeforeMillis)
	if math.IsNaN(dueMillis) || math.IsInf(dueMillis, 0) ||
		dueMillis > float64(math.MaxInt64) || dueMillis < float64(math.MinInt64) {
		return errors.New("Invalid retry time")
	}
	due := time.UnixMilli(int64(math.Trunc(dueMillis))).UTC()
	s.transitioned.Store(true)
	claim := *s.currentClaim()
	retried, err := s.deps.Durable.Retry(ctx, claim, job, due)
	if err != nil {
		return err
	}
	if !retried {
		return errors.New("Clip claim retry lost")
	}
	s.setActiveClaim(nil)
	return s.acknowledgePhysical(ctx, raw)
}

func (s *Service) deadLetterClaim(ctx context.Context, raw, deadPayload string) error {
	if claim := s.currentClaim(); claim != nil {
		s.transitioned.Store(true)
		ok, err := s.deps.Durable.Dead(ctx, *claim, "Clip job failed or expired")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("Clip claim dead-letter transition lost")
		}
		s.setActiveClaim(nil)
		// Mongo is authoritative; retain the Redis operator view best-effort.
		if err := s.deps.Transport.PushDeadLetter(ctx, deadPayload); err != nil {
			s.log(ctx, platform.LogLevelError, "Clip dead-letter mirror failed", map[string]any{
				"error": err.Error(),
			}, "")
		}
		return s.acknowledgePhysical(ctx, raw)
	}
	_, owns, err := s.deps.Transport.DeadLetter(ctx, s.OwnerID, raw, deadPayload)
	if err != nil {
		return err
	}
	return s.requireOwnership(owns)
}

func (s *Service) recoverInterruptedClaims(ctx context.Context) (int, error) {
	recovered := 0
	for recovered < 100 {
		payload, owns, err := s.deps.Transport.RecoverOne(ctx, s.OwnerID)
		if err != nil {
			return recovered, err
		}
		if err := s.requireOwnership(owns); err != nil {
			return recovered, err
		}
		if payload == "" {
			break
		}
		recovered++
	}
	return recovered, nil
}

func (s *Service) reconcileRecoverable(ctx context.Context) (int, error) {
	if s.lockLost.Load() || s.shutdownReq.Load() {
		return 0, nil
	}
	if err := s.assertActive(ctx); err != nil {
		return 0, err
	}
	if s.deps.Reconcile == nil {
		return 0, errors.New("clip reconciliation is not configured")
	}
	return s.deps.Reconcile(ctx, func() bool {
		return !s.shutdownReq.Load() && ctx.Err() == nil
	})
}

func serializeJob(job queue.Job) (string, error) {
	return queue.Serialize(job)
}

func queueChannelID(job queue.Job) string {
	if job.ChannelID != "" {
		return clips.NormalizeValue(job.ChannelID)
	}
	if job.AccountID != "" {
		return clips.NormalizeValue(job.AccountID)
	}
	if value := clips.DataValue(job.Data, "channelID"); clips.JSTruthy(value) {
		return clips.NormalizeValue(value)
	}
	return ""
}

func (s *Service) processRaw(ctx context.Context, raw string) (int, error) {
	payload, ok := queue.Parse(raw)
	if !ok || payload.Job != clips.ClipRecommendationAnalysisJob {
		deadPayload := raw
		if ok {
			serialized, err := serializeJob(payload)
			if err != nil {
				return 0, err
			}
			deadPayload = serialized
		}
		if err := s.deadLetterClaim(ctx, raw, deadPayload); err != nil {
			return 0, err
		}
		return 0, nil
	}

	s.setActiveClaim(nil)
	s.durableLost.Store(false)
	s.transitioned.Store(false)
	canonicalJob := payload
	didClaim := false
	events := 0

	tryErr := func() error {
		claimed, err := s.deps.Durable.Claim(ctx, payload, s.OwnerID)
		if err != nil {
			return err
		}
		if claimed.Status != queue.ClaimStatusClaimed {
			return s.acknowledgePhysical(ctx, raw)
		}
		if claimed.Claim == nil {
			return errors.New("Durable cron job claim missing")
		}
		claim := *claimed.Claim
		s.setActiveClaim(&claim)
		didClaim = true
		canonicalJob = claimed.Job
		s.durableLost.Store(false)
		s.transitioned.Store(false)
		stopRenewal := s.startClaimRenewal(claim)
		defer stopRenewal()
		if err := s.processJob(ctx, raw, claimed.Job); err != nil {
			return err
		}
		events = 1
		return nil
	}()

	if tryErr == nil {
		return events, nil
	}

	// catch (error)
	if s.currentClaim() == nil && !didClaim && !s.lockLost.Load() {
		_, owns, err := s.deps.Transport.Requeue(ctx, s.OwnerID, raw, raw)
		if err != nil {
			return 0, err
		}
		if err := s.requireOwnership(owns); err != nil {
			return 0, err
		}
		if err := s.sleep(ctx, time.Second); err != nil {
			return 0, err
		}
	}
	if s.currentClaim() == nil || s.lockLost.Load() || s.durableLost.Load() || s.transitioned.Load() {
		s.log(ctx, platform.LogLevelError, "Claim or acknowledgement lost; retaining transport payload", map[string]any{
			"error": tryErr.Error(),
		}, "")
		if s.lockLost.Load() || s.durableLost.Load() || s.transitioned.Load() {
			s.shutdownReq.Store(true)
			s.stopped.Store(true)
			return 0, nil
		}
		return 0, nil
	}

	claim := *s.currentClaim()
	message := tryErr.Error()
	ok, err := s.deps.Durable.Uncertain(ctx, claim, message)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errors.New("Clip uncertain transition lost")
	}
	s.setActiveClaim(nil)
	if err := s.acknowledgePhysical(ctx, raw); err != nil {
		return 0, err
	}
	s.log(ctx, platform.LogLevelError, "Clip job outcome uncertain", map[string]any{
		"jobID": canonicalJob.ID,
		"error": message,
	}, "")
	return 0, nil
}

func (s *Service) processJob(ctx context.Context, raw string, job queue.Job) error {
	channelID := queueChannelID(job)
	nowUnix := math.Floor(float64(s.now().UnixMilli()) / 1000)
	notBeforeUnix := clips.DataOrNumberZero(job.Data, "notBeforeUnix")
	requestedAtMillis := clips.ParseJSDateMillis(job.RequestedAt)
	requestedAtUnix := math.NaN()
	if !math.IsNaN(requestedAtMillis) && !math.IsInf(requestedAtMillis, 0) {
		requestedAtUnix = math.Floor(requestedAtMillis / 1000)
	}

	if math.IsNaN(requestedAtUnix) || math.IsInf(requestedAtUnix, 0) ||
		nowUnix-requestedAtUnix > float64(s.cfg.JobMaxAgeSeconds) {
		serialized, err := serializeJob(job)
		if err != nil {
			return err
		}
		if err := s.deadLetterClaim(ctx, raw, serialized); err != nil {
			return err
		}
		s.log(ctx, platform.LogLevelWarn, "Stale clip recommendation job moved to dead letter without processing", map[string]any{
			"jobID":       job.ID,
			"requestedAt": job.RequestedAt,
		}, channelID)
		return nil
	}

	if channelID == "" {
		serialized, err := serializeJob(job)
		if err != nil {
			return err
		}
		if err := s.deadLetterClaim(ctx, raw, serialized); err != nil {
			return err
		}
		s.log(ctx, platform.LogLevelWarn, "Job without channel ID moved to dead letter", map[string]any{
			"jobID": job.ID,
		}, "")
		return nil
	}

	if notBeforeUnix > nowUnix {
		serialized, err := serializeJob(job)
		if err != nil {
			return err
		}
		return s.requeueClaim(ctx, raw, serialized)
	}

	vodURL := clips.DataString(job.Data, "vodUrl")
	vodID := clips.DataString(job.Data, "vodID")
	vodDurationMinutes := clips.DataOrNumberZero(job.Data, "vodDurationMinutes")
	if vodURL == "twitch-latest:"+channelID {
		if err := s.assertActive(ctx); err != nil {
			return err
		}
		if s.deps.FetchLatestVod == nil {
			return errors.New("Twitch VOD lookup is not configured")
		}
		vod, err := s.deps.FetchLatestVod(ctx, channelID)
		if err != nil {
			return err
		}
		if vod == nil {
			disposition := clips.GetClipJobFailureDisposition(job, float64(s.cfg.JobMaxAttempts))
			if disposition.Action == "requeue" {
				serialized, err := serializeJob(disposition.Job)
				if err != nil {
					return err
				}
				if err := s.requeueClaim(ctx, raw, serialized); err != nil {
					return err
				}
				s.log(ctx, platform.LogLevelWarn, "No recent Twitch VOD found; requeued job", map[string]any{
					"attempt": disposition.Attempt,
				}, channelID)
				return nil
			}
			serialized, err := serializeJob(job)
			if err != nil {
				return err
			}
			if err := s.deadLetterClaim(ctx, raw, serialized); err != nil {
				return err
			}
			s.log(ctx, platform.LogLevelWarn, "No recent Twitch VOD found; moved job to dead letter", map[string]any{
				"attempt": disposition.Attempt,
			}, channelID)
			return nil
		}
		vodURL = vod.URL
		vodID = vod.ID
		if !math.IsNaN(vod.DurationMinutes) && vod.DurationMinutes != 0 {
			vodDurationMinutes = vod.DurationMinutes
		}
	}

	source := "manual"
	rawSource := clips.FirstTruthyData(job.Data, "originalSource", "source")
	if clips.NormalizeValue(rawSource) == "stream_offline" {
		source = "stream_offline"
	}
	requestedBy := clips.NormalizeValue(job.RequestedBy)
	recommendationQueueJobID := clips.DataString(job.Data, "recommendationQueueJobID")
	queueJobID := recommendationQueueJobID
	if queueJobID == "" {
		queueJobID = job.ID
	}
	recoveryOnly := recommendationQueueJobID != ""
	cleanupOnly := false
	if recoveryMode, ok := clips.DataValue(job.Data, "recoveryMode").(string); ok && recoveryMode == "cleanup" {
		cleanupOnly = true
	}

	result, err := s.deps.Workflow.Run(ctx, clips.WorkflowInput{
		ChannelID:          channelID,
		Channel:            clips.DataString(job.Data, "channel"),
		SessionID:          clips.DataString(job.Data, "sessionID"),
		StreamID:           clips.DataString(job.Data, "streamID"),
		VodID:              vodID,
		VodURL:             vodURL,
		Source:             source,
		RequestedBy:        requestedBy,
		QueueJobID:         queueJobID,
		VodDurationMinutes: vodDurationMinutes,
		RecoveryOnly:       recoveryOnly,
		CleanupOnly:        cleanupOnly,
		AssertActive:       func(activeCtx context.Context) error { return s.assertActive(activeCtx) },
	})
	if err != nil {
		return err
	}
	if !result.Error {
		if err := s.acknowledgeClaim(ctx, raw); err != nil {
			return err
		}
		s.log(ctx, platform.LogLevelInfo, "Processed VOD clip recommendation job", map[string]any{
			"job":    job,
			"result": result,
		}, channelID)
		return nil
	}
	disposition := clips.GetClipWorkflowFailureDisposition(job, float64(s.cfg.JobMaxAttempts), result.Retryable)
	if disposition.Action == "requeue" {
		serialized, err := serializeJob(disposition.Job)
		if err != nil {
			return err
		}
		if err := s.requeueClaim(ctx, raw, serialized); err != nil {
			return err
		}
		s.log(ctx, platform.LogLevelWarn, "Failed workflow requeued for recovery", map[string]any{
			"attempt": disposition.Attempt,
			"result":  result,
		}, channelID)
		return nil
	}
	serialized, err := serializeJob(job)
	if err != nil {
		return err
	}
	if err := s.deadLetterClaim(ctx, raw, serialized); err != nil {
		return err
	}
	s.log(ctx, platform.LogLevelWarn, "Non-retryable workflow or exhausted retries moved to dead letter", map[string]any{
		"attempt": disposition.Attempt,
		"result":  result,
	}, channelID)
	return nil
}

func (s *Service) stopNormal(ctx context.Context, outcome platform.Outcome) (platform.Outcome, error) {
	if s.lockLost.Load() && s.lockLostLog.CompareAndSwap(false, true) {
		s.log(ctx, platform.LogLevelWarn, "Worker lock lost. Exiting after current work.", nil, "")
	}
	if err := s.Shutdown(); err != nil {
		s.log(context.Background(), platform.LogLevelError, "Failed to release clip worker lock", map[string]any{
			"error": err.Error(),
		}, "")
		return outcome, err
	}
	if !s.cfg.RunOnce && s.deps.RequestStop != nil {
		s.deps.RequestStop()
	}
	return outcome, nil
}

func (s *Service) failTerminal(ctx context.Context, err error) (platform.Outcome, error) {
	if releaseErr := s.Shutdown(); releaseErr != nil {
		return platform.Outcome{}, errors.Join(err, releaseErr)
	}
	return platform.Outcome{}, err
}

// Pass runs one queue/recovery/reconciliation iteration.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	ctx = contextOrBackground(ctx)
	if ctx.Err() != nil {
		_ = s.Shutdown()
		return platform.Outcome{}, nil
	}
	if s.lockLost.Load() || s.stopped.Load() {
		return s.stopNormal(ctx, platform.Outcome{})
	}
	now := s.now()
	if !s.nextReconcileAt.IsZero() && !now.Before(s.nextReconcileAt) {
		s.nextReconcileAt = now.Add(s.cfg.ReconciliationInterval)
		enqueued, err := s.reconcileRecoverable(ctx)
		if err != nil {
			s.log(ctx, platform.LogLevelError, "Clip recommendation reconciliation failed", map[string]any{
				"error": err.Error(),
			}, "")
		} else if enqueued > 0 {
			s.log(ctx, platform.LogLevelInfo, "Queued clip recommendation recovery jobs", map[string]any{
				"enqueued": enqueued,
			}, "")
		}
		if s.lockLost.Load() || s.stopped.Load() {
			return s.stopNormal(ctx, platform.Outcome{})
		}
	}
	if ctx.Err() != nil {
		_ = s.Shutdown()
		return platform.Outcome{}, nil
	}
	if s.nextRecoveryAt.IsZero() || !now.Before(s.nextRecoveryAt) {
		recovered, err := s.recoverInterruptedClaims(ctx)
		if err != nil {
			return s.failTerminal(ctx, err)
		}
		recovery, err := s.deps.Durable.Recover(ctx)
		if err != nil {
			return s.failTerminal(ctx, err)
		}
		if recovered == 100 || recovery.Examined == 100 || recovery.Uncertain == 100 {
			s.nextRecoveryAt = time.Time{}
		} else {
			s.nextRecoveryAt = now.Add(30 * time.Second)
		}
	}
	if s.lockLost.Load() || s.stopped.Load() {
		return s.stopNormal(ctx, platform.Outcome{})
	}
	if ctx.Err() != nil {
		_ = s.Shutdown()
		return platform.Outcome{}, nil
	}
	raw, err := s.deps.Transport.BLMove(ctx, s.cfg.QueueBlockTimeout)
	if err != nil {
		if ctx.Err() != nil {
			_ = s.Shutdown()
			return platform.Outcome{}, nil
		}
		return s.failTerminal(ctx, err)
	}
	if raw == "" {
		if s.cfg.RunOnce {
			if err := s.Shutdown(); err != nil {
				return platform.Outcome{}, err
			}
			return platform.Outcome{}, nil
		}
		if s.lockLost.Load() || s.stopped.Load() || s.shutdownReq.Load() {
			return s.stopNormal(ctx, platform.Outcome{})
		}
		return platform.Outcome{}, nil
	}
	if ctx.Err() != nil {
		_ = s.Shutdown()
		return platform.Outcome{}, nil
	}
	if s.lockLost.Load() || s.stopped.Load() || s.shutdownReq.Load() {
		return s.stopNormal(ctx, platform.Outcome{})
	}
	// Once a unit is claimed, finish it on a non-canceled context, mirroring
	// the TS worker's graceful "current work" behavior.
	jobCtx := context.WithoutCancel(ctx)
	events, processErr := s.processRaw(jobCtx, raw)
	if processErr != nil {
		return s.failTerminal(ctx, processErr)
	}
	outcome := platform.Outcome{Events: events}
	if s.cfg.RunOnce {
		if err := s.Shutdown(); err != nil {
			return outcome, err
		}
		return outcome, nil
	}
	if ctx.Err() != nil {
		_ = s.Shutdown()
		return outcome, nil
	}
	if s.lockLost.Load() || s.stopped.Load() || s.shutdownReq.Load() {
		return s.stopNormal(ctx, outcome)
	}
	return outcome, nil
}

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
