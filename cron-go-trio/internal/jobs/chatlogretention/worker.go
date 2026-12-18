package chatlogretention

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/qdrant"
	"dimacron/internal/shared"
)

const (
	workerLabel = "chat_log_retention"
	idleWake    = 60 * time.Second
	retryDelay  = 60 * time.Second
	watchdog    = 5 * time.Minute
)

type activeRun struct {
	startedAt time.Time
	queue     []string
	channels  int
	deleted   int64
	skipped   int
}

type runner struct {
	env                *core.Env
	qdrant             RetentionClient
	state              RunState
	resolveTier        TierResolver
	pageSize           int
	nextRunAt          time.Time
	run                *activeRun
	attemptRecordedFor string
	rateLimited        bool
}

func newRunner(
	ctx context.Context,
	env *core.Env,
	qdrantClient RetentionClient,
	state RunState,
	resolveTier TierResolver,
	runOnStart bool,
) *runner {
	startedUp := env.Clock.Now().UTC()
	today := UTCDay(startedUp)
	catchUp := false
	if state != nil {
		var err error
		catchUp, err = state.ShouldCatchUp(ctx, today)
		if err != nil {
			logWarn(env, "Run state unreadable; waiting for 00:00 UTC", core.Fields{
				"worker": workerLabel,
				"step":   "read_run_state",
			})
			catchUp = false
		}
	}

	nextRunAt := shared.NextUTCMidnight(startedUp)
	if runOnStart || catchUp {
		nextRunAt = startedUp
	}
	logInfo(env, "Chat log retention worker ready", core.Fields{
		"worker": workerLabel,
	})

	return &runner{
		env:         env,
		qdrant:      qdrantClient,
		state:       state,
		resolveTier: resolveTier,
		pageSize:    ChannelPageSize,
		nextRunAt:   nextRunAt,
	}
}

func (r *runner) pass(ctx context.Context) (core.Outcome, error) {
	if r.run == nil {
		now := r.env.Clock.Now().UTC()
		if now.Before(r.nextRunAt) {
			return core.Outcome{Events: 0}, nil
		}
		startedAt := now
		day := UTCDay(startedAt)
		if r.attemptRecordedFor != day {
			r.attemptRecordedFor = day
			if r.state != nil {
				if err := r.state.RecordAttempt(ctx, day); err != nil {
					logWarn(r.env, "Could not record the run start; the restart limit is not enforced for it", core.Fields{
						"worker": workerLabel,
						"step":   "record_attempt",
					})
				}
			}
		}

		listed, err := ListChatLogChannels(ctx, r.qdrant, r.pageSize)
		if err != nil {
			return core.Outcome{}, err
		}
		if listed.Truncated {
			logWarn(r.env, "More channels than the facet page bound; the rest are not processed", core.Fields{
				"worker":   workerLabel,
				"channels": len(listed.Channels),
			})
		}
		r.run = &activeRun{
			startedAt: startedAt,
			queue:     listed.Channels,
			channels:  len(listed.Channels),
		}
		logInfo(r.env, "Chat log retention run started", core.Fields{
			"worker":   workerLabel,
			"channels": len(listed.Channels),
		})
	}

	events := 0
	failed := false
	r.rateLimited = false

	if len(r.run.queue) > 0 {
		channelID := r.run.queue[0]
		r.run.queue = r.run.queue[1:]
		events = 1

		finish := core.BeginWorkerItem(r.env, r.run.startedAt)
		outcome := ProcessRetentionChannel(ctx, r.qdrant, channelID, r.run.startedAt, r.resolveTier)
		if outcome.Result != nil {
			finish(nil)
			r.run.deleted += outcome.Result.Deleted
			logInfo(r.env, "Chat log retention applied", core.Fields{
				"worker":  workerLabel,
				"deleted": outcome.Result.Deleted,
				"cutoff":  outcome.Result.Cutoff,
			})
		} else {
			finish(core.ErrPassFailed)
			failed = true
			r.rateLimited = outcome.RateLimited
			r.run.skipped++
			logWarn(r.env, "Chat log retention skipped channel", core.Fields{
				"worker": workerLabel,
				"reason": outcome.Skipped,
			})
		}
	}

	if len(r.run.queue) == 0 {
		finished := r.run
		logInfo(r.env, "Chat log retention run finished", core.Fields{
			"worker":     workerLabel,
			"channels":   finished.channels,
			"deleted":    finished.deleted,
			"skipped":    finished.skipped,
			"durationMs": r.env.Clock.Now().UTC().Sub(finished.startedAt).Milliseconds(),
		})
		r.nextRunAt = shared.NextUTCMidnight(finished.startedAt)
		if finished.skipped == 0 && r.state != nil {
			if err := r.state.MarkCompleted(ctx, UTCDay(finished.startedAt)); err != nil {
				logWarn(r.env, "Could not record the completed run", core.Fields{
					"worker": workerLabel,
					"step":   "record_completed",
				})
			}
		}
		r.run = nil
	}

	return core.Outcome{
		Events: events,
		Failed: failed,
		Ready:  r.run != nil && !r.rateLimited,
	}, nil
}

func (r *runner) delay(outcome *core.Outcome) time.Duration {
	if outcome == nil {
		return retryDelay
	}
	if r.run != nil && r.rateLimited {
		return retryDelay
	}
	if r.run != nil {
		return 0
	}
	wait := r.nextRunAt.Sub(r.env.Clock.Now().UTC())
	if wait < 0 {
		return 0
	}
	if wait > idleWake {
		return idleWake
	}
	return wait
}

func (r *runner) health(_ context.Context) (core.Health, error) {
	if r.run != nil {
		return core.Health{
			"pending_channels":    len(r.run.queue),
			"next_run_in_seconds": int64(0),
		}, nil
	}
	secs := math.Round(r.nextRunAt.Sub(r.env.Clock.Now().UTC()).Seconds())
	if secs < 0 {
		secs = 0
	}
	return core.Health{
		"pending_channels":    0,
		"next_run_in_seconds": int64(secs),
	}, nil
}

func dryRunJSON(runOnStart bool) string {
	payload := map[string]any{
		"worker":   workerLabel,
		"schedule": "daily at 00:00 UTC",
		"retentionDays": map[string]int{
			billing.Free:    RetentionDays[billing.Free],
			billing.Premium: RetentionDays[billing.Premium],
			billing.Pro:     RetentionDays[billing.Pro],
		},
		"runOnStart": runOnStart,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// Run starts the chat-log-retention worker via the shared bounded core.Run loop.
func Run(ctx context.Context, env *core.Env) error {
	if env != nil && env.Vars != nil && env.Vars.Get("CHAT_LOG_RETENTION_ENABLED") == "false" {
		logInfo(env, "Chat log retention worker disabled", core.Fields{
			"worker":  workerLabel,
			"enabled": false,
		})
		return nil
	}

	runOnStart := env != nil && env.Vars != nil && env.Vars.Get("CHAT_LOG_RETENTION_RUN_ON_START") == "true"
	return core.Run(ctx, env, core.Spec{
		Name:        "chat-log-retention",
		Prefix:      "chat_log_retention",
		BatchMetric: "batch_channels",
		DryRun:      dryRunJSON(runOnStart),
		OnFailure:   core.Retry,
		Watchdog:    watchdog,
		Setup: func(setupCtx context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(setupCtx, "ChatLogRetentionWorker")
			if err != nil {
				return core.Runtime{}, err
			}
			redisClient, err := env.Redis.Client(setupCtx, "ChatLogRetentionWorker")
			if err != nil {
				return core.Runtime{}, err
			}
			qdrantClient := qdrant.New(env)
			if _, err := qdrantClient.Ping(setupCtx); err != nil {
				return core.Runtime{}, err
			}

			billingClient := billing.New(env)
			lookup := newMongoUserLookup(db)
			resolve := func(callCtx context.Context, channelID string, now time.Time) (string, error) {
				return ResolveChannelRetentionTier(callCtx, lookup, billingClient, channelID, now)
			}

			r := newRunner(setupCtx, env, qdrantClient, newRedisRunState(redisClient), resolve, runOnStart)
			return core.Runtime{
				Pass:   r.pass,
				Delay:  r.delay,
				Health: r.health,
			}, nil
		},
	})
}

func logInfo(env *core.Env, msg string, fields core.Fields) {
	if env != nil && env.Log != nil {
		env.Log.Info(msg, fields)
	}
}

func logWarn(env *core.Env, msg string, fields core.Fields) {
	if env != nil && env.Log != nil {
		env.Log.Warn(msg, fields)
	}
}
