package streamanalytics

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// Dependencies are the bounded store/clock/log operations one worker process
// needs. Unit tests inject fakes for lock contention, renewal and loss.
type Dependencies interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error

	AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	RefreshLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, token string) error

	LoadTwitchAccounts(ctx context.Context) error
	ReconcileStartup(ctx context.Context) int
	Tick(ctx context.Context, reason string) int
	CloseGrowth(ctx context.Context) error
	Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions)
}

// Service owns the worker lock lifecycle, retry wait and tick error policy.
type Service struct {
	deps   Dependencies
	cfg    Config
	token  string
	locked bool

	firstPass bool
}

// NewService creates the worker service over its local dependencies.
func NewService(deps Dependencies, cfg Config) *Service {
	return &Service{deps: deps, cfg: cfg, firstPass: true}
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any, destination string) {
	if s == nil || s.deps == nil {
		return
	}
	if destination == "" {
		destination = platform.LogDestinationConsole
	}
	s.deps.Log(ctx, level, message, fields, platform.LogOptions{Destination: destination})
}

func (s *Service) lockOwnerID() string {
	now := time.Now()
	if s != nil && s.deps != nil {
		now = s.deps.Now()
	}
	return fmt.Sprintf("%d-%d", os.Getpid(), now.UnixMilli())
}

// Initialize acquires the distributed worker lock, waiting and logging every
// lock retry interval until shutdown cancels the wait.
func (s *Service) Initialize(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	token := s.lockOwnerID()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		acquired, err := s.deps.AcquireLock(ctx, token, s.cfg.LockTTL)
		if err != nil {
			return err
		}
		if acquired {
			s.token = token
			s.locked = true
			return nil
		}
		s.log(ctx, platform.LogLevelWarn, "Another stream analytics worker is active. Waiting for lock.", map[string]any{
			"lockKey":   s.cfg.LockKey,
			"retryInMs": s.cfg.LockRetryMS,
		}, platform.LogDestinationConsole)
		if err := s.deps.Sleep(ctx, s.cfg.LockRetry); err != nil {
			return err
		}
	}
}

// HasLock reports whether Initialize acquired the lock.
func (s *Service) HasLock() bool {
	return s != nil && s.locked && s.token != ""
}

// LogInitialized writes the baseline initialization log after acquiring the lock.
func (s *Service) LogInitialized(ctx context.Context) {
	s.log(ctx, platform.LogLevelInfo, "Stream analytics worker initialized", map[string]any{
		"intervalMs":     s.cfg.IntervalMS,
		"runOnStart":     s.cfg.RunOnStart,
		"runOnce":        s.cfg.RunOnce,
		"lockKey":        s.cfg.LockKey,
		"lockTtlSeconds": s.cfg.LockTTLSeconds,
	}, platform.LogDestinationConsole)
}

// Pass runs one platform-loop unit. --once and the startup tick propagate
// errors; interval tick errors are logged and stop only when the lock is lost.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.firstPass {
		s.firstPass = false
		if s.cfg.RunOnce {
			return s.tick(ctx, "run_once")
		}
		if !s.cfg.RunOnStart {
			return platform.Outcome{}, nil
		}
		return s.tick(ctx, "startup")
	}
	outcome, err := s.tick(ctx, "interval")
	if err == nil {
		return outcome, nil
	}
	if ctx.Err() != nil {
		return platform.Outcome{}, ctx.Err()
	}
	s.log(ctx, platform.LogLevelError, "Error during stream analytics snapshot tick", map[string]any{
		"error":     err.Error(),
		"timestamp": s.nowISO(),
	}, platform.LogDestinationConsole)
	valid, refreshErr := s.deps.RefreshLock(ctx, s.token, s.cfg.LockTTL)
	if refreshErr != nil {
		return platform.Outcome{}, refreshErr
	}
	if !valid {
		s.log(ctx, platform.LogLevelWarn, "Worker lock is no longer valid. Exiting process to avoid duplicate workers.", map[string]any{
			"lockKey": s.cfg.LockKey,
		}, platform.LogDestinationConsole)
		return platform.Outcome{}, errors.New("Worker lock is no longer valid")
	}
	return platform.Outcome{}, nil
}

func (s *Service) nowISO() string {
	if s != nil && s.deps != nil {
		return wire.FormatISO(s.deps.Now())
	}
	return ""
}

func (s *Service) tick(ctx context.Context, reason string) (platform.Outcome, error) {
	valid, err := s.deps.RefreshLock(ctx, s.token, s.cfg.LockTTL)
	if err != nil {
		return platform.Outcome{}, err
	}
	if !valid {
		return platform.Outcome{}, errors.New("Worker lock lost; another stream analytics worker appears active")
	}
	events := s.deps.Tick(ctx, reason)
	return platform.Outcome{Events: events}, nil
}

// Delay returns the configured interval between snapshot ticks.
func (s *Service) Delay(platform.Outcome, error) time.Duration {
	return s.cfg.Interval
}

// CloseGrowth flushes the growth producer before the process exits.
func (s *Service) CloseGrowth(ctx context.Context) error {
	if s == nil || s.deps == nil {
		return nil
	}
	return s.deps.CloseGrowth(ctx)
}

// Release releases the worker lock if this service still owns it.
func (s *Service) Release(ctx context.Context) error {
	if s == nil || s.deps == nil || !s.locked || s.token == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	token := s.token
	s.locked = false
	s.token = ""
	return s.deps.ReleaseLock(ctx, token)
}
