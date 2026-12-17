package timers

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	// MaxAvailabilitySeconds is the maximum temporary availability duration.
	MaxAvailabilitySeconds = 604800

	availabilityLeaseDuration = 60000 * time.Millisecond
	availabilityRetryDuration = 30000 * time.Millisecond
	availabilityDueLimit      = 100
	availabilityBatchSize     = 5
	availabilityMaxPasses     = 4
)

// AvailabilityState mirrors the availability subdocument in schema.ts.
type AvailabilityState struct {
	Token           string
	TokenPresent    bool
	PreviousEnabled bool
	RestoreAt       *time.Time
	Pending         bool
	NextAt          time.Time
}

// AvailabilityDocument is the shared document shape read by both adapters.
type AvailabilityDocument struct {
	ID           any
	IDString     string
	ChannelID    string
	Cmd          string
	RewardID     string
	Title        string
	CreatedFor   string
	Enabled      bool
	EnabledRaw   any
	Availability *AvailabilityState
}

// AvailabilityDue identifies one due document for recovery.
type AvailabilityDue struct {
	IDString  string
	ChannelID string
}

// AvailabilityAdapter is the persistence/external-sync boundary for one
// availability target kind.
type AvailabilityAdapter interface {
	Name() string
	EnabledField() string
	Resolve(ctx context.Context, channelID, name string) (*AvailabilityDocument, error)
	Sync(ctx context.Context, document *AvailabilityDocument) error
	SetState(ctx context.Context, document *AvailabilityDocument, channelID string, enabled bool, state AvailabilityState) (bool, error)
	AcquireLease(ctx context.Context, id, channelID, owner string, until, now time.Time) (bool, error)
	RenewLease(ctx context.Context, id, channelID, owner string, until time.Time) (bool, error)
	Load(ctx context.Context, id, channelID string) (*AvailabilityDocument, error)
	Restore(ctx context.Context, id, channelID, token string, previousEnabled bool, state AvailabilityState) (bool, error)
	UpdateNextAt(ctx context.Context, id, channelID, token string, nextAt time.Time) (bool, error)
	MarkSynced(ctx context.Context, id, channelID, token string, restoreAt *time.Time) (bool, error)
	ReleaseLease(ctx context.Context, id, channelID, owner string) error
	FindDue(ctx context.Context, now time.Time, limit int64) ([]AvailabilityDue, error)
}

// AvailabilityResult is returned by setAvailability.
type AvailabilityResult struct {
	ID      string
	Changed bool
}

// AvailabilityService ports availability/service.ts over adapters.
type AvailabilityService struct {
	env      *platform.Env
	adapters []AvailabilityAdapter
	now      func() time.Time
	newToken func() string
	log      func(ctx context.Context, message string, fields map[string]any)
}

// NewAvailabilityService builds the production adapters bound to env.
func NewAvailabilityService(env *platform.Env) *AvailabilityService {
	return newAvailabilityService(env, defaultAvailabilityAdapters(env))
}

// NewAvailabilityServiceWithAdapters builds a service with injected adapters.
func NewAvailabilityServiceWithAdapters(env *platform.Env, adapters []AvailabilityAdapter) *AvailabilityService {
	return newAvailabilityService(env, adapters)
}

func newAvailabilityService(env *platform.Env, adapters []AvailabilityAdapter) *AvailabilityService {
	now := time.Now
	if env != nil && env.Clock != nil {
		now = env.Clock.Now
	}
	return &AvailabilityService{
		env:      env,
		adapters: adapters,
		now:      now,
		newToken: randomUUIDv4,
	}
}

// Adapters returns the configured availability adapters in baseline order.
func (s *AvailabilityService) Adapters() []AvailabilityAdapter {
	if s == nil {
		return nil
	}
	return append([]AvailabilityAdapter(nil), s.adapters...)
}

// GetAdapter resolves one availability target kind.
func (s *AvailabilityService) GetAdapter(kind string) (AvailabilityAdapter, error) {
	if s == nil {
		return nil, fmt.Errorf("Unsupported availability target: %s", kind)
	}
	for _, adapter := range s.adapters {
		if adapter != nil && adapter.Name() == kind {
			return adapter, nil
		}
	}
	return nil, fmt.Errorf("Unsupported availability target: %s", kind)
}

// Set mirrors setAvailability: it validates input, writes desired state with
// a compare-and-swap on the prior token and synchronizes the target.
func (s *AvailabilityService) Set(ctx context.Context, kind, channelID, name string, enabled bool, seconds *float64) (AvailabilityResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if channelID == "" || TrimJSWhitespace(name) == "" {
		return AvailabilityResult{}, errors.New("A channel and target name are required")
	}
	if seconds != nil {
		value := *seconds
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value ||
			value < 1 || value > MaxAvailabilitySeconds {
			return AvailabilityResult{}, fmt.Errorf("Duration must be a whole number of seconds from 1 to %d", MaxAvailabilitySeconds)
		}
	}
	adapter, err := s.GetAdapter(kind)
	if err != nil {
		return AvailabilityResult{}, err
	}
	for attempt := 0; attempt < 5; attempt++ {
		document, err := adapter.Resolve(ctx, channelID, name)
		if err != nil {
			return AvailabilityResult{}, err
		}
		if kind == "redemption" && document.CreatedFor != "twitch" {
			return AvailabilityResult{}, errors.New("Only Twitch redemptions are supported")
		}
		current := document.Enabled
		var prior *AvailabilityState
		if document.Availability != nil {
			copyState := *document.Availability
			prior = &copyState
		}
		previousEnabled := current
		if seconds != nil && prior != nil && prior.RestoreAt != nil && current == enabled {
			previousEnabled = prior.PreviousEnabled
		}
		now := s.now()
		var restoreAt *time.Time
		if seconds != nil {
			restore := now.Add(time.Duration(*seconds * float64(time.Second)))
			restoreAt = &restore
		}
		state := newAvailabilityState(previousEnabled, restoreAt, now, s.newToken())
		matched, err := adapter.SetState(ctx, document, channelID, enabled, state)
		if err != nil {
			return AvailabilityResult{}, err
		}
		if !matched {
			continue
		}
		syncError, fatalError := s.SynchronizeAvailability(ctx, adapter, document.IDString, channelID)
		if fatalError != nil {
			return AvailabilityResult{}, fatalError
		}
		if syncError != "" {
			return AvailabilityResult{}, fmt.Errorf("State saved; synchronization will retry automatically: %s", syncError)
		}
		return AvailabilityResult{ID: document.IDString, Changed: current != enabled}, nil
	}
	return AvailabilityResult{}, errors.New("Target changed concurrently; please try again")
}

// SynchronizeAvailability mirrors synchronizeAvailability: one lease per
// target serializes external calls, and every pass rereads desired state.
func (s *AvailabilityService) SynchronizeAvailability(ctx context.Context, adapter AvailabilityAdapter, id, channelID string) (syncError string, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	owner := s.newToken()
	now := s.now()
	locked, err := adapter.AcquireLease(ctx, id, channelID, owner, now.Add(availabilityLeaseDuration), now)
	if err != nil {
		return "", err
	}
	if !locked {
		return "", nil
	}
	defer func() {
		if releaseErr := adapter.ReleaseLease(ctx, id, channelID, owner); releaseErr != nil {
			syncError = ""
			retErr = releaseErr
		}
	}()
	for pass := 0; pass < availabilityMaxPasses; pass++ {
		now = s.now()
		renewed, err := adapter.RenewLease(ctx, id, channelID, owner, now.Add(availabilityLeaseDuration))
		if err != nil {
			return "", err
		}
		if !renewed {
			return "", nil
		}
		document, err := adapter.Load(ctx, id, channelID)
		if err != nil {
			return "", err
		}
		if document == nil || document.Availability == nil {
			return "", nil
		}
		state := *document.Availability
		if state.RestoreAt != nil && !state.RestoreAt.After(now) {
			restoredState := newAvailabilityState(state.PreviousEnabled, nil, now, s.newToken())
			if _, err := adapter.Restore(ctx, id, channelID, state.Token, state.PreviousEnabled, restoredState); err != nil {
				return "", err
			}
			continue
		}
		if !state.Pending {
			return "", nil
		}
		if err := adapter.Sync(ctx, document); err != nil {
			retryAt := now.Add(availabilityRetryDuration)
			if state.RestoreAt != nil && state.RestoreAt.Before(retryAt) {
				retryAt = *state.RestoreAt
			}
			if _, updateErr := adapter.UpdateNextAt(ctx, id, channelID, state.Token, retryAt); updateErr != nil {
				return "", updateErr
			}
			return err.Error(), nil
		}
		var restoreAt *time.Time
		if state.RestoreAt != nil {
			restore := *state.RestoreAt
			restoreAt = &restore
		}
		if _, err := adapter.MarkSynced(ctx, id, channelID, state.Token, restoreAt); err != nil {
			return "", err
		}
	}
	return "", nil
}

// Recover mirrors recoverAvailability: every adapter scans up to 100 due
// documents and synchronizes them in batches of at most five.
func (s *AvailabilityService) Recover(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return nil
	}
	for _, adapter := range s.adapters {
		if adapter == nil {
			continue
		}
		due, err := adapter.FindDue(ctx, s.now(), availabilityDueLimit)
		if err != nil {
			return err
		}
		for start := 0; start < len(due); start += availabilityBatchSize {
			end := start + availabilityBatchSize
			if end > len(due) {
				end = len(due)
			}
			batch := due[start:end]
			type result struct {
				syncError string
				err       error
			}
			results := make([]result, len(batch))
			var wait sync.WaitGroup
			for i := range batch {
				wait.Add(1)
				go func(index int) {
					defer wait.Done()
					syncError, err := s.SynchronizeAvailability(ctx, adapter, batch[index].IDString, batch[index].ChannelID)
					results[index] = result{syncError: syncError, err: err}
				}(i)
			}
			wait.Wait()
			for i, outcome := range results {
				if outcome.err != nil {
					s.logRecovery(ctx, "Availability recovery failed", map[string]any{
						"error": outcome.err.Error(),
					})
				} else if outcome.syncError != "" {
					s.logRecovery(ctx, "Availability synchronization will retry", map[string]any{
						"kind":      adapter.Name(),
						"channelID": batch[i].ChannelID,
						"error":     outcome.syncError,
					})
				}
			}
		}
	}
	return nil
}

// RecoverAvailability is the package-level convenience used by the timer
// worker.
func RecoverAvailability(ctx context.Context, env *platform.Env) error {
	return NewAvailabilityService(env).Recover(ctx)
}

// SetAvailability is the package-level convenience for callers such as AST
// availability functions.
func SetAvailability(ctx context.Context, env *platform.Env, kind, channelID, name string, enabled bool, seconds *float64) (AvailabilityResult, error) {
	return NewAvailabilityService(env).Set(ctx, kind, channelID, name, enabled, seconds)
}

func (s *AvailabilityService) logRecovery(ctx context.Context, message string, fields map[string]any) {
	if s.log != nil {
		s.log(ctx, message, fields)
		return
	}
	if s.env == nil || s.env.Log == nil {
		return
	}
	worker := s.env.Name
	if worker == "" {
		worker = "timer"
	}
	_ = s.env.Log.Log(ctx, platform.LogLevelError, worker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func newAvailabilityState(previousEnabled bool, restoreAt *time.Time, now time.Time, token string) AvailabilityState {
	var restoreCopy *time.Time
	if restoreAt != nil {
		copyValue := *restoreAt
		restoreCopy = &copyValue
	}
	return AvailabilityState{
		Token:           token,
		TokenPresent:    true,
		PreviousEnabled: previousEnabled,
		RestoreAt:       restoreCopy,
		Pending:         true,
		NextAt:          now,
	}
}

func randomUUIDv4() string {
	return wire.UUIDv4()
}
