package streammemory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

const restoreLegacyPayloadScript = `if redis.call('GET', KEYS[1]) ~= ARGV[1] then return -1 end if redis.call('LREM', KEYS[2], 1, ARGV[2]) > 0 then return redis.call('LPUSH', KEYS[3], ARGV[2]) end return 0`

var (
	// ErrWorkerLockLost is returned when the worker lock no longer belongs to us.
	ErrWorkerLockLost = errors.New("stream memory worker lock lost")
)

// QueueOps is the shared durable cron queue surface (internal/queue.Client).
type QueueOps interface {
	Claim(ctx context.Context, job queue.Job, queueKey, owner string) (queue.ClaimResult, error)
	Complete(ctx context.Context, claim queue.Claim) (bool, error)
	Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error)
	Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error)
	Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error)
	Renew(ctx context.Context, claim queue.Claim) (bool, error)
	AssertActive(ctx context.Context, claim queue.Claim) (bool, error)
	Recover(ctx context.Context, queueKey string, options queue.RecoverOptions) (queue.RecoverResult, error)
}

// CacheOps is the bounded Redis surface used by locks and the queue consumer.
type CacheOps interface {
	AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	RenewLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, key, token string) error
	BLMove(ctx context.Context, source, destination string, timeout time.Duration) (string, error)
	RPopLPush(ctx context.Context, source, destination string) (string, error)
	LPush(ctx context.Context, key, value string) error
	RPush(ctx context.Context, key, value string) error
	LRem(ctx context.Context, key string, count int64, value string) (int64, error)
	EvalInt(ctx context.Context, script string, keys []string, args []string) (int64, error)
}

// ServiceDeps are the integration methods the worker service needs.
type ServiceDeps interface {
	QueueOps
	CacheOps
	GetStreamerIDs(ctx context.Context) ([]string, error)
	EnqueueMaintenanceJob(ctx context.Context, channelID, cadence, periodToken, requestedBy, reason string) (memory.EnqueueJobResult, error)
	RecordJobMetric(ctx context.Context, input memory.StreamMemoryJobMetricInput)
	Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions)
}

// WorkflowRunner runs one stream memory workflow (memory.WorkflowService).
type WorkflowRunner interface {
	RunStreamMemoryWorkflow(ctx context.Context, input memory.RunStreamMemoryWorkflowInput) (memory.RunStreamMemoryWorkflowResult, error)
}

// Service owns worker locks, schedule ticks, queue consumption and durable
// claim transitions over local interfaces.
type Service struct {
	deps      ServiceDeps
	workflows WorkflowRunner
	cfg       Config
	clock     platform.Clock

	lockOwner   string
	lockHeld    bool
	initialized bool

	nextRecoveryAt    time.Time
	nextSchedulerAt   time.Time
	lastWeeklyPeriod  string
	lastMonthlyPeriod string
}

// NewService creates the worker service.
func NewService(deps ServiceDeps, workflows WorkflowRunner, cfg Config, clock platform.Clock) *Service {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &Service{
		deps:      deps,
		workflows: workflows,
		cfg:       cfg,
		clock:     clock,
	}
}

func (s *Service) now() time.Time {
	return s.clock.Now()
}

func (s *Service) log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) {
	if s == nil || s.deps == nil {
		return
	}
	s.deps.Log(ctx, level, worker, message, fields, opt)
}

// AcquireWorkerLock loops with SET NX EX retry until acquired or canceled.
func (s *Service) AcquireWorkerLock(ctx context.Context) error {
	owner := fmt.Sprintf("%d-%d", os.Getpid(), s.now().UnixMilli())
	for {
		acquired, err := s.deps.AcquireLock(ctx, s.cfg.LockKey, owner, s.cfg.lockTTL())
		if err != nil {
			return err
		}
		if acquired {
			s.lockOwner = owner
			s.lockHeld = true
			return nil
		}
		s.log(ctx, platform.LogLevelWarn, "stream_memory", "Another stream memory worker is active. Waiting for lock.", map[string]any{
			"lockKey":   s.cfg.LockKey,
			"retryInMs": s.cfg.LockRetryMS,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		if err := s.clock.Sleep(ctx, s.cfg.lockRetry()); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// ReleaseWorkerLock releases the worker lock if held.
func (s *Service) ReleaseWorkerLock(ctx context.Context) error {
	if s == nil || !s.lockHeld || s.lockOwner == "" {
		return nil
	}
	err := s.deps.ReleaseLock(ctx, s.cfg.LockKey, s.lockOwner)
	if err == nil {
		s.lockHeld = false
	}
	return err
}

// LockOwner returns the active lock owner (for diagnostics/tests).
func (s *Service) LockOwner() string {
	return s.lockOwner
}

// ArmRuntime sets scheduler and recovery deadlines after bootstrap.
func (s *Service) ArmRuntime() {
	now := s.now()
	s.nextSchedulerAt = now.Add(schedulerInterval)
	s.nextRecoveryAt = time.Time{}
	s.initialized = true
}

// StartupTick runs the optional run-on-start scheduler tick.
func (s *Service) StartupTick(ctx context.Context) error {
	_, err := s.SchedulerTick(ctx)
	return err
}

// RunOncePass executes the --once scheduler tick and releases the worker lock.
func (s *Service) RunOncePass(ctx context.Context) (int, error) {
	count, err := s.SchedulerTick(ctx)
	if err != nil {
		return count, err
	}
	if err := s.ReleaseWorkerLock(ctx); err != nil {
		return count, err
	}
	return count, nil
}

func isWeeklySource(value string) bool {
	return memory.StreamMemorySummaryJob == value || memory.StreamMemoryWeeklyJob == value || memory.StreamMemoryMonthlyJob == value
}

func (s *Service) scheduleMaintenanceForCadence(ctx context.Context, cadence, periodToken string) (int, error) {
	streamers, err := s.deps.GetStreamerIDs(ctx)
	if err != nil {
		return 0, err
	}
	if len(streamers) == 0 {
		return 0, nil
	}
	enqueued := 0
	for _, channelID := range streamers {
		result, enqueueErr := s.deps.EnqueueMaintenanceJob(
			ctx,
			channelID,
			cadence,
			periodToken,
			"stream_memory_worker_scheduler",
			cadence+"_scheduled",
		)
		if enqueueErr != nil {
			return enqueued, enqueueErr
		}
		if result.Enqueued {
			enqueued++
		}
	}
	s.log(ctx, platform.LogLevelInfo, "stream_memory", "Scheduled maintenance jobs for cadence", map[string]any{
		"cadence":     cadence,
		"periodToken": periodToken,
		"channels":    len(streamers),
		"enqueued":    enqueued,
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
	return enqueued, nil
}

// SchedulerTick mirrors runSchedulerTick: weekly and monthly UTC slots only
// fire once per period token.
func (s *Service) SchedulerTick(ctx context.Context) (int, error) {
	now := s.now()
	utc := now.UTC()
	utcDay := int(utc.Weekday()) // Go Sunday=0 matches JS getUTCDay.
	utcHour := utc.Hour()
	utcMinute := utc.Minute()
	totalEnqueued := 0
	weeklyToken := memory.GetWeeklyMaintenancePeriodToken(now)
	if utcDay == int(s.cfg.WeeklyScheduleUTCDay) &&
		utcHour == int(s.cfg.WeeklyScheduleUTCHour) &&
		float64(utcMinute) >= s.cfg.WeeklyScheduleUTCMinute &&
		s.lastWeeklyPeriod != weeklyToken {
		s.lastWeeklyPeriod = weeklyToken
		enqueued, err := s.scheduleMaintenanceForCadence(ctx, "weekly", weeklyToken)
		if err != nil {
			return totalEnqueued, err
		}
		totalEnqueued += enqueued
	}
	monthlyToken := memory.GetMonthlyMaintenancePeriodToken(now)
	if utc.Day() == int(s.cfg.MonthlyScheduleUTCDay) &&
		utcHour == int(s.cfg.MonthlyScheduleUTCHour) &&
		float64(utcMinute) >= s.cfg.MonthlyScheduleUTCMinute &&
		s.lastMonthlyPeriod != monthlyToken {
		s.lastMonthlyPeriod = monthlyToken
		enqueued, err := s.scheduleMaintenanceForCadence(ctx, "monthly", monthlyToken)
		if err != nil {
			return totalEnqueued, err
		}
		totalEnqueued += enqueued
	}
	return totalEnqueued, nil
}

func (s *Service) refreshWorkerLock(ctx context.Context) (bool, error) {
	if s.lockOwner == "" {
		return false, nil
	}
	return s.deps.RenewLock(ctx, s.cfg.LockKey, s.lockOwner, s.cfg.lockTTL())
}

func (s *Service) logQueueError(ctx context.Context, err error) {
	s.log(ctx, platform.LogLevelError, "stream_memory", "Queue consumer loop error", map[string]any{
		"error": err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
}

// Pass runs one queue consumer unit. It refreshes the worker lock, ticks the
// scheduler when due, recovers stale work every 30s, and consumes at most one
// payload from the durable queue (blocking up to the configured timeout).
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx.Err() != nil {
		return platform.Outcome{}, ctx.Err()
	}
	now := s.now()
	if s.initialized && !s.nextSchedulerAt.IsZero() && !now.Before(s.nextSchedulerAt) {
		if _, err := s.SchedulerTick(ctx); err != nil {
			s.log(ctx, platform.LogLevelError, "stream_memory", "Scheduler tick failed", map[string]any{
				"error": err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
		s.nextSchedulerAt = s.now().Add(schedulerInterval)
	}
	valid, err := s.refreshWorkerLock(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return platform.Outcome{}, ctx.Err()
		}
		return platform.Outcome{}, err
	}
	if !valid {
		s.log(ctx, platform.LogLevelWarn, "stream_memory", "Worker lock is no longer valid. Exiting queue consumer.", nil,
			platform.LogOptions{Destination: platform.LogDestinationConsole})
		return platform.Outcome{}, ErrWorkerLockLost
	}
	outcome, consumeErr := s.consumeOne(ctx)
	if consumeErr != nil {
		if ctx.Err() != nil {
			return platform.Outcome{}, ctx.Err()
		}
		s.logQueueError(ctx, consumeErr)
		if err := s.clock.Sleep(ctx, queueErrorSleep); err != nil {
			if ctx.Err() != nil {
				return platform.Outcome{}, ctx.Err()
			}
			return platform.Outcome{}, err
		}
		return platform.Outcome{}, nil
	}
	return outcome, nil
}

func (s *Service) consumeOne(ctx context.Context) (platform.Outcome, error) {
	now := s.now()
	if s.nextRecoveryAt.IsZero() || !now.Before(s.nextRecoveryAt) {
		moved := 0
		for moved < 100 {
			value, err := s.deps.RPopLPush(ctx, memoryProcessingKey, memory.StreamMemoryQueueKey)
			if err != nil {
				return platform.Outcome{}, err
			}
			if value == "" {
				break
			}
			moved++
		}
		recovery, err := s.deps.Recover(ctx, memory.StreamMemoryQueueKey, queue.RecoverOptions{Limit: 100})
		if err != nil {
			return platform.Outcome{}, err
		}
		if moved == 100 || recovery.Examined == 100 || recovery.Uncertain == 100 {
			s.nextRecoveryAt = time.Time{}
		} else {
			s.nextRecoveryAt = s.now().Add(recoveryInterval)
		}
	}
	raw, err := s.deps.BLMove(ctx, memory.StreamMemoryQueueKey, memoryProcessingKey, s.cfg.queueBlockTimeout())
	if err != nil {
		return platform.Outcome{}, err
	}
	if raw == "" {
		return platform.Outcome{}, nil
	}
	payload, ok := queue.Parse(raw)
	if !ok {
		s.log(ctx, platform.LogLevelWarn, "stream_memory", "Discarding invalid stream memory payload", map[string]any{
			"raw": raw,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		if _, err := s.deps.LRem(ctx, memoryProcessingKey, 1, raw); err != nil {
			return platform.Outcome{}, err
		}
		return platform.Outcome{}, nil
	}
	if !isWeeklySource(payload.Job) {
		serialized, err := queue.Serialize(payload)
		if err != nil {
			return platform.Outcome{}, err
		}
		if err := s.deps.RPush(ctx, memory.StreamMemoryDeadLetterKey, serialized); err != nil {
			return platform.Outcome{}, err
		}
		if _, err := s.deps.LRem(ctx, memoryProcessingKey, 1, raw); err != nil {
			return platform.Outcome{}, err
		}
		s.log(ctx, platform.LogLevelWarn, "stream_memory", "Unsupported stream memory job moved to dead-letter queue", map[string]any{
			"job":   payload.Job,
			"jobID": payload.ID,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		return platform.Outcome{}, nil
	}
	removed, err := s.processJob(ctx, payload, s.lockOwner)
	if err != nil {
		_, _ = s.deps.EvalInt(ctx, restoreLegacyPayloadScript,
			[]string{s.cfg.LockKey, memoryProcessingKey, memory.StreamMemoryQueueKey},
			[]string{s.lockOwner, raw})
		return platform.Outcome{}, err
	}
	if removed {
		if _, err := s.deps.LRem(ctx, memoryProcessingKey, 1, raw); err != nil {
			return platform.Outcome{}, err
		}
		return platform.Outcome{Events: 1}, nil
	}
	return platform.Outcome{}, nil
}

func normalizeStringValue(value any) string {
	if text, ok := value.(string); ok {
		return memory.TrimJSWhitespace(text)
	}
	return ""
}

func normalizeJobChannelID(job queue.Job) string {
	if job.ChannelID != "" {
		return memory.TrimJSWhitespace(job.ChannelID)
	}
	if job.AccountID != "" {
		return memory.TrimJSWhitespace(job.AccountID)
	}
	if job.Data != nil {
		return normalizeStringValue(job.Data["channelID"])
	}
	return ""
}

func jobSource(jobName string) string {
	switch jobName {
	case memory.StreamMemorySummaryJob:
		return "stream_offline"
	case memory.StreamMemoryWeeklyJob:
		return "weekly_maintenance"
	default:
		return "monthly_maintenance"
	}
}

func getJobAttempt(job queue.Job) int64 {
	raw := any(nil)
	if job.Data != nil {
		raw = job.Data["attempt"]
	}
	if !memory.JSTruthy(raw) {
		return 1
	}
	number := memory.JSNumberFromAny(raw)
	if math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
		return 1
	}
	return int64(math.Floor(number))
}

func withNextAttempt(job queue.Job) queue.Job {
	next := job
	next.Data = make(map[string]any, len(job.Data)+1)
	for key, value := range job.Data {
		next.Data[key] = value
	}
	next.Data["attempt"] = getJobAttempt(job) + 1
	return next
}

func (s *Service) processJob(ctx context.Context, physicalJob queue.Job, owner string) (bool, error) {
	claimed, err := s.deps.Claim(ctx, physicalJob, memory.StreamMemoryQueueKey, owner)
	if err != nil {
		return false, err
	}
	if claimed.Status != queue.ClaimStatusClaimed || claimed.Claim == nil {
		return true, nil
	}
	claim := *claimed.Claim
	job := claimed.Job
	channelID := normalizeJobChannelID(job)
	assertActive := func() error {
		active, assertErr := s.deps.AssertActive(ctx, claim)
		if assertErr != nil {
			return assertErr
		}
		if !active {
			return errors.New("Stream memory Mongo claim lost")
		}
		return nil
	}
	var leaseLost atomic.Bool
	var channelLocked atomic.Bool
	channelLockOwner := owner + ":" + claim.Token
	channelLockKey := s.cfg.ChannelLockPrefix + ":" + channelID
	refreshChannelLock := func() (bool, error) {
		if !channelLocked.Load() {
			return true, nil
		}
		return s.deps.RenewLock(ctx, channelLockKey, channelLockOwner, s.cfg.channelLockTTL())
	}
	heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
	var heartbeatWG sync.WaitGroup
	heartbeatWG.Add(1)
	go func() {
		defer heartbeatWG.Done()
		for {
			timer := s.clock.After(heartbeatInterval)
			select {
			case <-heartbeatCtx.Done():
				return
			case <-timer:
			}
			if heartbeatCtx.Err() != nil {
				return
			}
			okClaim, renewErr := s.deps.Renew(heartbeatCtx, claim)
			okLock := true
			var lockErr error
			if channelLocked.Load() {
				okLock, lockErr = s.deps.RenewLock(heartbeatCtx, channelLockKey, channelLockOwner, s.cfg.channelLockTTL())
			}
			if renewErr != nil || !okClaim || lockErr != nil || !okLock {
				leaseLost.Store(true)
			}
		}
	}()
	defer func() {
		cancelHeartbeat()
		heartbeatWG.Wait()
		if channelLocked.Load() {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseLockTimeout)
			defer cancel()
			_ = s.deps.ReleaseLock(releaseCtx, channelLockKey, channelLockOwner)
		}
	}()
	checkActive := func() error {
		if leaseLost.Load() {
			return errors.New("Stream memory Mongo claim renewal failed")
		}
		if err := assertActive(); err != nil {
			return err
		}
		locked, lockErr := refreshChannelLock()
		if lockErr != nil {
			return lockErr
		}
		if !locked {
			return errors.New("Stream memory channel lock lost")
		}
		return nil
	}
	transitionAttempted := false
	transition := func(operation func() (bool, error)) error {
		transitionAttempted = true
		ok, opErr := operation()
		if opErr != nil {
			return opErr
		}
		if !ok {
			return errors.New("Stream memory claim transition lost")
		}
		return nil
	}
	execute := func() error {
		if channelID == "" {
			return transition(func() (bool, error) { return s.deps.Dead(ctx, claim, "Missing channel ID") })
		}
		notBeforeUnix := 0.0
		if job.Data != nil {
			if raw, exists := job.Data["notBeforeUnix"]; exists && memory.JSTruthy(raw) {
				notBeforeUnix = memory.JSNumberFromAny(raw)
			}
		}
		if !math.IsNaN(notBeforeUnix) && !math.IsInf(notBeforeUnix, 0) &&
			notBeforeUnix > float64(s.now().UnixMilli())/1000 {
			due := time.UnixMilli(int64(notBeforeUnix * 1000)).UTC()
			return transition(func() (bool, error) { return s.deps.Retry(ctx, claim, job, due) })
		}
		acquired, acquireErr := s.deps.AcquireLock(ctx, channelLockKey, channelLockOwner, s.cfg.channelLockTTL())
		if acquireErr != nil {
			return acquireErr
		}
		if !acquired {
			due := s.now().Add(s.cfg.requeueDelay()).UTC()
			return transition(func() (bool, error) { return s.deps.Retry(ctx, claim, job, due) })
		}
		channelLocked.Store(true)
		source := jobSource(job.Job)
		sessionID := ""
		streamID := ""
		if job.Data != nil {
			sessionID = normalizeStringValue(job.Data["sessionID"])
			streamID = normalizeStringValue(job.Data["streamID"])
		}
		startedAt := s.now()
		if err := checkActive(); err != nil {
			return err
		}
		result, workflowErr := s.workflows.RunStreamMemoryWorkflow(ctx, memory.RunStreamMemoryWorkflowInput{
			ChannelID:    channelID,
			SessionID:    sessionID,
			StreamID:     streamID,
			Source:       source,
			AssertActive: checkActive,
		})
		if workflowErr != nil {
			return workflowErr
		}
		if err := checkActive(); err != nil {
			return err
		}
		if !result.Error {
			if err := transition(func() (bool, error) { return s.deps.Complete(ctx, claim) }); err != nil {
				return err
			}
		} else if result.Uncertain {
			reason := result.Message
			if reason == "" {
				reason = "Workflow result uncertain"
			}
			if err := transition(func() (bool, error) { return s.deps.Uncertain(ctx, claim, reason) }); err != nil {
				return err
			}
		} else if float64(getJobAttempt(job)) < s.cfg.JobMaxAttempts {
			nextJob := withNextAttempt(job)
			due := s.now().Add(s.cfg.requeueDelay()).UTC()
			if err := transition(func() (bool, error) { return s.deps.Retry(ctx, claim, nextJob, due) }); err != nil {
				return err
			}
		} else {
			reason := result.Message
			if reason == "" {
				reason = "Memory workflow failed"
			}
			if err := transition(func() (bool, error) { return s.deps.Dead(ctx, claim, reason) }); err != nil {
				return err
			}
			serialized, serializeErr := queue.Serialize(job)
			if serializeErr == nil {
				if mirrorErr := s.deps.RPush(ctx, memory.StreamMemoryDeadLetterKey, serialized); mirrorErr != nil {
					s.log(ctx, platform.LogLevelError, "stream_memory", "Memory dead-letter mirror failed", map[string]any{
						"error": mirrorErr.Error(),
					}, platform.LogOptions{Destination: platform.LogDestinationConsole})
				}
			}
		}
		latencyMS := float64(s.now().Sub(startedAt).Milliseconds())
		s.deps.RecordJobMetric(ctx, memory.StreamMemoryJobMetricInput{
			ChannelID: channelID,
			JobType:   job.Job,
			Source:    source,
			Status:    result.Status,
			Failed:    result.Error,
			LatencyMS: latencyMS,
		})
		return nil
	}
	var workErr error
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recoveredErr, ok := recovered.(error); ok {
					workErr = recoveredErr
				} else {
					workErr = fmt.Errorf("%v", recovered)
				}
			}
		}()
		workErr = execute()
	}()
	if workErr != nil {
		recorded := false
		if !transitionAttempted {
			if ok, uncertainErr := s.deps.Uncertain(ctx, claim, workErr.Error()); uncertainErr == nil {
				recorded = ok
			}
		}
		s.log(ctx, platform.LogLevelError, "stream_memory", "Job outcome uncertain", map[string]any{
			"jobID": job.ID,
			"error": workErr.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationConsole, ChannelID: channelID})
		return recorded, nil
	}
	return true, nil
}
