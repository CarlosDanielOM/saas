package temporaryroles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/roles"
)

// Dependencies are the bounded store/Twitch/cache/clock operations one tick
// needs. Unit tests inject an in-memory fake.
type Dependencies interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error

	AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	RenewLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, token string) error

	FindExpiringVips(ctx context.Context, limit int64) ([]map[string]any, error)
	DeleteVip(ctx context.Context, id any) error
	FindExpiringModerators(ctx context.Context, now time.Time, limit int64) ([]map[string]any, error)
	DeleteModerator(ctx context.Context, id any) error

	RemoveVIP(ctx context.Context, channelID, userID string) roles.RemovalResult
	RemoveModerator(ctx context.Context, channelID, userID string) roles.RemovalResult

	EnqueueAnnouncement(ctx context.Context, channelID, role, username, userID string) error
	FlushAnnouncements(ctx context.Context, channelID string) (int, error)
	LiveStatus(ctx context.Context, channelID string) (bool, error)

	Log(ctx context.Context, level, message string, fields map[string]any, channelID string)
}

// ProcessedEntry is one removed role announcement target.
type ProcessedEntry struct {
	ChannelID string
	UserID    string
	Username  string
	Role      string
}

// TickResult reports the removals from one complete tick.
type TickResult struct {
	RemovedVips       int
	RemovedModerators int
	Events            int
}

// PassResult is the platform-loop pass outcome.
type PassResult struct {
	Events int
}

var errWorkerLockLost = errors.New("Worker lock lost; another temporary roles worker appears active")

// Service owns lock ownership, tick error policy, expiry decisions and
// announcement flushing over local interfaces.
type Service struct {
	deps Dependencies
	cfg  Config

	firstPass bool
	lockToken string
	locked    bool
}

// NewService creates the temporary-roles service over its dependencies.
func NewService(deps Dependencies, cfg Config) *Service {
	if cfg.LockKey == "" {
		cfg.LockKey = defaultLockKey
	}
	if cfg.LockTTLSeconds < minLockTTLSeconds {
		cfg.LockTTLSeconds = minLockTTLSeconds
	}
	if cfg.LockRetryMS < minLockRetryMS {
		cfg.LockRetryMS = minLockRetryMS
	}
	if cfg.BatchSize < minBatchSize {
		cfg.BatchSize = minBatchSize
	}
	if cfg.IntervalMS < minIntervalMS {
		cfg.IntervalMS = minIntervalMS
	}
	return &Service{deps: deps, cfg: cfg, firstPass: true}
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any, channelID string) {
	if s == nil || s.deps == nil {
		return
	}
	s.deps.Log(ctx, level, message, fields, channelID)
}

func (s *Service) lockOwnerID() string {
	return fmt.Sprintf("%d-%d", os.Getpid(), s.deps.Now().UnixMilli())
}

// Initialize acquires the worker lock, retrying every LOCK_RETRY_MS while
// logging the baseline wait warning until shutdown interrupts the wait.
func (s *Service) Initialize(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	token := s.lockOwnerID()
	ttl := s.cfg.lockTTL()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		acquired, err := s.deps.AcquireLock(ctx, token, ttl)
		if err != nil {
			return err
		}
		if acquired {
			s.lockToken = token
			s.locked = true
			return nil
		}
		s.log(ctx, platform.LogLevelWarn, "Another temporary roles worker is active. Waiting for lock.", map[string]any{
			"lockKey":   s.cfg.LockKey,
			"retryInMs": s.cfg.LockRetryMS,
		}, "")
		if err := s.deps.Sleep(ctx, s.cfg.lockRetry()); err != nil {
			return err
		}
	}
}

// Release releases the worker lock if this service still owns it.
func (s *Service) Release(ctx context.Context) error {
	if s == nil || !s.locked || s.lockToken == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	token := s.lockToken
	s.locked = false
	s.lockToken = ""
	return s.deps.ReleaseLock(ctx, token)
}

// HasLock reports whether Initialize acquired the worker lock.
func (s *Service) HasLock() bool {
	return s != nil && s.locked && s.lockToken != ""
}

// LogInitialized writes the baseline worker initialized log after acquiring the
// lock.
func (s *Service) LogInitialized(ctx context.Context) {
	s.log(ctx, platform.LogLevelInfo, "Temporary roles worker initialized", map[string]any{
		"intervalMs":     s.cfg.IntervalMS,
		"batchSize":      s.cfg.BatchSize,
		"runOnStart":     s.cfg.RunOnStart,
		"runOnce":        s.cfg.RunOnce,
		"lockKey":        s.cfg.LockKey,
		"lockTtlSeconds": s.cfg.LockTTLSeconds,
	}, "")
}

// Pass runs one platform-loop unit. Startup and --once ticks propagate errors;
// interval ticks log the error, verify the lock and keep running while the lock
// is valid, matching the baseline loop.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.firstPass {
		s.firstPass = false
		if s.cfg.RunOnce {
			result, err := s.Tick(ctx, "run_once")
			if err != nil {
				return PassResult{}, err
			}
			return PassResult{Events: result.Events}, nil
		}
		if !s.cfg.RunOnStart {
			return PassResult{}, nil
		}
		result, err := s.Tick(ctx, "startup")
		if err != nil {
			return PassResult{}, err
		}
		return PassResult{Events: result.Events}, nil
	}

	result, err := s.Tick(ctx, "interval")
	if err == nil {
		return PassResult{Events: result.Events}, nil
	}
	if ctx.Err() != nil {
		return PassResult{}, ctx.Err()
	}
	s.log(ctx, platform.LogLevelError, "Error during temporary roles worker tick", map[string]any{
		"error": err.Error(),
	}, "")
	valid, renewErr := s.deps.RenewLock(ctx, s.lockToken, s.cfg.lockTTL())
	if renewErr != nil {
		return PassResult{}, renewErr
	}
	if !valid {
		s.log(ctx, platform.LogLevelWarn, "Worker lock is no longer valid. Exiting process to avoid duplicate workers.", map[string]any{
			"lockKey": s.cfg.LockKey,
		}, "")
		return PassResult{}, errWorkerLockLost
	}
	return PassResult{}, nil
}

// Delay waits one configured interval between ticks.
func (s *Service) Delay(outcome platform.Outcome, err error) time.Duration {
	return s.cfg.interval()
}

// Tick renews the lock, removes due roles, enqueues announcements and flushes
// them only for channels on the fresh cached live board.
func (s *Service) Tick(ctx context.Context, reason string) (TickResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	valid, err := s.deps.RenewLock(ctx, s.lockToken, s.cfg.lockTTL())
	if err != nil {
		return TickResult{}, err
	}
	if !valid {
		return TickResult{}, errWorkerLockLost
	}
	startedAt := s.deps.Now()
	now := s.deps.Now()

	var (
		vipEntries []ProcessedEntry
		modEntries []ProcessedEntry
		vipErr     error
		modErr     error
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		vipEntries, vipErr = s.processExpiredVips(ctx, now)
	}()
	go func() {
		defer wg.Done()
		modEntries, modErr = s.processExpiredModerators(ctx, now)
	}()
	wg.Wait()
	if vipErr != nil {
		return TickResult{}, vipErr
	}
	if modErr != nil {
		return TickResult{}, modErr
	}

	allRemoved := make([]ProcessedEntry, 0, len(vipEntries)+len(modEntries))
	allRemoved = append(allRemoved, vipEntries...)
	allRemoved = append(allRemoved, modEntries...)
	if len(allRemoved) > 0 {
		for _, entry := range allRemoved {
			if err := ctx.Err(); err != nil {
				return TickResult{}, err
			}
			if err := s.deps.EnqueueAnnouncement(ctx, entry.ChannelID, entry.Role, entry.Username, entry.UserID); err != nil {
				return TickResult{}, err
			}
		}
		channels := uniqueChannels(allRemoved)
		for _, channelID := range channels {
			if err := ctx.Err(); err != nil {
				return TickResult{}, err
			}
			live, err := s.deps.LiveStatus(ctx, channelID)
			if err != nil {
				return TickResult{}, err
			}
			if !live {
				continue
			}
			if _, err := s.deps.FlushAnnouncements(ctx, channelID); err != nil {
				s.log(ctx, platform.LogLevelWarn, "Failed flushing pending role removal announcements for live channel", map[string]any{
					"channelID": channelID,
					"error":     err.Error(),
				}, channelID)
			}
		}
	}
	if len(vipEntries) > 0 || len(modEntries) > 0 {
		s.log(ctx, platform.LogLevelInfo, "Processed expired temporary roles", map[string]any{
			"reason":            reason,
			"removedVips":       len(vipEntries),
			"removedModerators": len(modEntries),
			"durationMs":        s.deps.Now().Sub(startedAt).Milliseconds(),
		}, "")
	}
	return TickResult{
		RemovedVips:       len(vipEntries),
		RemovedModerators: len(modEntries),
		Events:            len(allRemoved),
	}, nil
}

func (s *Service) processExpiredVips(ctx context.Context, now time.Time) ([]ProcessedEntry, error) {
	processed := make([]ProcessedEntry, 0)
	expiringVips, err := s.deps.FindExpiringVips(ctx, s.cfg.BatchSize)
	if err != nil {
		return processed, err
	}
	for _, vip := range expiringVips {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		expireTimestamp, ok := vipExpireTimestamp(vip)
		if !ok || expireTimestamp.After(now) {
			continue
		}
		channelID := slimString(vip, "channelID")
		userID := slimString(vip, "userID")
		result := s.deps.RemoveVIP(ctx, channelID, userID)
		if result.Error && !roles.ShouldDiscardRoleRecordForAPIError(result.Message) {
			s.log(ctx, platform.LogLevelWarn, "Failed removing expired VIP role; will retry", map[string]any{
				"channelID":    channelID,
				"userID":       userID,
				"errorMessage": result.Message,
				"status":       result.Status,
				"type":         result.Type,
			}, channelID)
			continue
		}
		if err := s.deps.DeleteVip(ctx, docID(vip)); err != nil {
			return processed, err
		}
		processed = append(processed, ProcessedEntry{
			ChannelID: channelID,
			UserID:    userID,
			Username:  slimString(vip, "username"),
			Role:      roles.RoleVIP,
		})
	}
	return processed, nil
}

func (s *Service) processExpiredModerators(ctx context.Context, now time.Time) ([]ProcessedEntry, error) {
	processed := make([]ProcessedEntry, 0)
	expiringModerators, err := s.deps.FindExpiringModerators(ctx, now, s.cfg.BatchSize)
	if err != nil {
		return processed, err
	}
	for _, mod := range expiringModerators {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		channelID := slimString(mod, "channelID")
		userID := slimString(mod, "userID")
		result := s.deps.RemoveModerator(ctx, channelID, userID)
		if result.Error && !roles.ShouldDiscardRoleRecordForAPIError(result.Message) {
			s.log(ctx, platform.LogLevelWarn, "Failed removing expired moderator role; will retry", map[string]any{
				"channelID":    channelID,
				"userID":       userID,
				"errorMessage": result.Message,
				"status":       result.Status,
				"type":         result.Type,
			}, channelID)
			continue
		}
		if err := s.deps.DeleteModerator(ctx, docID(mod)); err != nil {
			return processed, err
		}
		processed = append(processed, ProcessedEntry{
			ChannelID: channelID,
			UserID:    userID,
			Username:  slimString(mod, "username"),
			Role:      roles.RoleModerator,
		})
	}
	return processed, nil
}

func docID(raw map[string]any) any {
	if raw == nil {
		return nil
	}
	return raw["_id"]
}

func uniqueChannels(entries []ProcessedEntry) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, entry := range entries {
		if entry.ChannelID == "" {
			continue
		}
		if _, ok := seen[entry.ChannelID]; ok {
			continue
		}
		seen[entry.ChannelID] = struct{}{}
		out = append(out, entry.ChannelID)
	}
	return out
}
