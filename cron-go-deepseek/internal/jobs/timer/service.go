package timer

import (
	"context"
	"errors"
	"sort"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

// Streamer is the cached account data needed by a timer tick.
type Streamer struct {
	Name     string
	PlanTier string
}

// Dependencies are the bounded store operations one timer tick needs.
type Dependencies interface {
	Now() time.Time
	RefreshLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string) error
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	SMembers(ctx context.Context, key string) ([]string, error)
	GetStreamer(ctx context.Context, channelID string) (*Streamer, error)
	ExecuteTimer(ctx context.Context, options timers.TimerMessageOptions) (ast.Result, error)
	RecordActivity(ctx context.Context, activity timers.TimerActivity)
	RecordTimerDelivered(ctx context.Context, channelID, timerID string, firedAtMs int64)
	Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions)
}

// Service contains timer tick, heartbeat and firing decisions over local
// interfaces.
type Service struct {
	deps      Dependencies
	cfg       Config
	token     string
	firstPass bool
}

func NewService(deps Dependencies, cfg Config, token string) *Service {
	return &Service{deps: deps, cfg: cfg, token: token, firstPass: true}
}

// Pass runs one platform-loop tick. The first scheduler pass only skips when
// run-on-start is off; run-on-start and --once run the tick immediately and
// propagate its error (matching bootstrap), while later scheduler ticks catch
// errors and stop only when the worker lock is lost.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.cfg.RunOnce {
		return s.tick(ctx)
	}
	if s.firstPass {
		s.firstPass = false
		if !s.cfg.RunOnStart {
			return platform.Outcome{}, nil
		}
		return s.tick(ctx)
	}
	outcome, err := s.tick(ctx)
	if err == nil {
		return outcome, nil
	}
	s.log(ctx, platform.LogLevelError, "Error during timer tick", map[string]any{
		"error": err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
	if ctx.Err() != nil {
		return platform.Outcome{}, ctx.Err()
	}
	valid, refreshErr := s.deps.RefreshLock(ctx, s.token, s.cfg.LockTTL)
	if refreshErr != nil {
		return platform.Outcome{}, refreshErr
	}
	if !valid {
		s.log(ctx, platform.LogLevelWarn, "Worker lock is no longer valid. Exiting process to avoid duplicate workers.", map[string]any{
			"lockKey": s.cfg.LockKey,
		}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		return platform.Outcome{}, errors.New("Worker lock is no longer valid")
	}
	return platform.Outcome{}, nil
}

// Delay returns the configured interval between timer ticks.
func (s *Service) Delay(platform.Outcome, error) time.Duration {
	return s.cfg.Interval
}

func (s *Service) tick(ctx context.Context) (platform.Outcome, error) {
	valid, err := s.deps.RefreshLock(ctx, s.token, s.cfg.LockTTL)
	if err != nil {
		return platform.Outcome{}, err
	}
	if !valid {
		return platform.Outcome{}, errors.New("Worker lock lost; another timer worker appears active")
	}
	channels, err := s.deps.SMembers(ctx, timers.TimerActiveKey)
	if err != nil {
		return platform.Outcome{}, err
	}
	if len(channels) == 0 {
		return platform.Outcome{}, nil
	}
	fired := 0
	for _, channelID := range channels {
		if ctx.Err() != nil {
			return platform.Outcome{Events: fired}, ctx.Err()
		}
		channelFired, err := s.processChannel(ctx, channelID)
		fired += channelFired
		if err != nil {
			if ctx.Err() != nil {
				return platform.Outcome{Events: fired}, ctx.Err()
			}
			s.log(ctx, platform.LogLevelError, "Error processing channel timers", map[string]any{
				"channelID": channelID,
				"error":     err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}
	return platform.Outcome{Events: fired}, nil
}

func (s *Service) processChannel(ctx context.Context, channelID string) (int, error) {
	timersData, err := s.deps.HGetAll(ctx, timers.TimerChannelKey(channelID))
	if err != nil {
		return 0, err
	}
	if len(timersData) == 0 {
		return 0, nil
	}
	streamer, err := s.deps.GetStreamer(ctx, channelID)
	if err != nil {
		return 0, err
	}
	if streamer == nil {
		return 0, nil
	}
	planTier := ast.PlanFree
	if streamer.PlanTier != "" {
		planTier = ast.Plan(streamer.PlanTier)
	}
	keys := make([]string, 0, len(timersData))
	for timerID := range timersData {
		keys = append(keys, timerID)
	}
	sort.Strings(keys)
	fired := 0
	for _, timerID := range keys {
		if ctx.Err() != nil {
			return fired, ctx.Err()
		}
		timer, skip, parseErr := parseTimerJSON(timersData[timerID])
		if parseErr != nil {
			s.log(ctx, platform.LogLevelError, "Error parsing timer from cache", map[string]any{
				"channelID": channelID,
				"timerID":   timerID,
				"error":     parseErr.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			continue
		}
		if skip {
			continue
		}
		didFire, err := s.processTimerTick(ctx, channelID, timer, streamer.Name, planTier)
		if err != nil {
			if ctx.Err() != nil {
				return fired, ctx.Err()
			}
			s.log(ctx, platform.LogLevelError, "Error parsing timer from cache", map[string]any{
				"channelID": channelID,
				"timerID":   timerID,
				"error":     err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			continue
		}
		if didFire {
			fired++
		}
	}
	return fired, nil
}

func (s *Service) processTimerTick(ctx context.Context, channelID string, timer *Timer, streamerName string, planTier ast.Plan) (bool, error) {
	heartbeatKey := timers.TimerHeartbeatKey(channelID, timer.ID)
	heartbeatUnitKey := timers.TimerHeartbeatUnitKey(channelID, timer.ID)
	rawHeartbeatString, err := s.deps.Get(ctx, heartbeatKey)
	if err != nil {
		return false, err
	}
	heartbeatUnit, err := s.deps.Get(ctx, heartbeatUnitKey)
	if err != nil {
		return false, err
	}
	if rawHeartbeatString == "" {
		rawHeartbeatString = "0"
	}
	rawHeartbeat := timers.ParseIntPrefix(rawHeartbeatString)
	frequency := timer.frequencyValue()
	currentHeartbeat := timers.GetTimerHeartbeatMinutes(frequency, rawHeartbeat, heartbeatUnit)
	newHeartbeat := currentHeartbeat + 1
	intervalMinutes := timers.GetTimerIntervalMinutes(frequency)

	if heartbeatUnit != timers.TimerFrequencyUnit {
		if err := s.deps.Set(ctx, heartbeatUnitKey, timers.TimerFrequencyUnit); err != nil {
			return false, err
		}
	}

	if newHeartbeat >= intervalMinutes {
		firedAt := s.deps.Now()
		firing := timers.TimerActivity{
			ChannelID: channelID,
			Name:      timer.FiringName,
			Trigger:   "timer",
			Func:      "timer",
			Key:       timer.ID,
		}
		fireErr := func() error {
			result, err := s.deps.ExecuteTimer(ctx, timers.TimerMessageOptions{
				ChannelID:    channelID,
				StreamerName: streamerName,
				TimerName:    timer.Name,
				Message:      timer.Message,
				PlanTier:     planTier,
			})
			if err != nil {
				return err
			}
			delivered := result.Delivery
			activity := firing
			if delivered.Error {
				activity.Outcome = "failed"
				activity.Reason = "send_failed"
				activity.Error = delivered.Message
			} else {
				activity.Outcome = "ok"
			}
			activity.DurationMs = s.deps.Now().Sub(firedAt).Milliseconds()
			s.deps.RecordActivity(ctx, activity)
			if !delivered.Error && delivered.Sent > 0 {
				s.deps.RecordTimerDelivered(ctx, channelID, timer.ID, firedAt.UnixMilli())
			}
			if err := s.deps.Set(ctx, heartbeatKey, "0"); err != nil {
				return err
			}
			if err := s.deps.Set(ctx, heartbeatUnitKey, timers.TimerFrequencyUnit); err != nil {
				return err
			}
			return nil
		}()
		if fireErr != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			failure := firing
			failure.Outcome = "failed"
			failure.Reason = "error"
			failure.Error = fireErr.Error()
			failure.DurationMs = s.deps.Now().Sub(firedAt).Milliseconds()
			s.deps.RecordActivity(ctx, failure)
			s.log(ctx, platform.LogLevelError, "Error processing timer", map[string]any{
				"channelID": channelID,
				"timerName": timer.Name,
				"error":     fireErr.Error(),
			}, platform.LogOptions{
				Destination: platform.LogDestinationConsole,
				ChannelID:   channelID,
			})
			if err := s.deps.Set(ctx, heartbeatKey, "0"); err != nil {
				return false, err
			}
			if err := s.deps.Set(ctx, heartbeatUnitKey, timers.TimerFrequencyUnit); err != nil {
				return false, err
			}
		}
		return true, nil
	}

	if err := s.deps.Set(ctx, heartbeatKey, timers.FormatJSNumber(newHeartbeat)); err != nil {
		return false, err
	}
	return false, nil
}

func (s *Service) log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if s.deps == nil || s.deps.Log == nil {
		return
	}
	s.deps.Log(ctx, level, message, fields, opt)
}
