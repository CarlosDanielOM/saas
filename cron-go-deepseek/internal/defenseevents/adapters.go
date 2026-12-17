package defenseevents

import (
	"context"
	"errors"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/defense"
	"dimacron/internal/platform"
)

// actionQueue adapts the follow-defense durable action-store functions to the
// narrow ActionQueue interface consumed by defense.Service.
type actionQueue struct {
	db    *mongo.Database
	clock platform.Clock
}

func newActionQueue(db *mongo.Database, clock platform.Clock) *actionQueue {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &actionQueue{db: db, clock: clock}
}

func (a *actionQueue) now() time.Time {
	if a == nil || a.clock == nil {
		return time.Now()
	}
	return a.clock.Now()
}

func (a *actionQueue) EnqueueFollowDefenseBan(ctx context.Context, follow defense.FollowPayload, reason string) error {
	return defense.ActionEnqueueFollowDefenseBan(ctx, a.db, follow, reason, nil, a.now())
}

func (a *actionQueue) EnqueueFollowDefenseBans(ctx context.Context, follows []defense.FollowPayload, reason string, authorizedAt *int64) error {
	return defense.ActionEnqueueFollowDefenseBans(ctx, a.db, follows, reason, authorizedAt, a.now())
}

func (a *actionQueue) EnqueueFollowDefenseAnnouncement(ctx context.Context, channelID, eventID, mode, message string, authorizedAt int64) error {
	return defense.ActionEnqueueFollowDefenseAnnouncement(ctx, a.db, channelID, eventID, mode, message, authorizedAt, a.now())
}

func (a *actionQueue) FollowDefenseCancelledThrough(ctx context.Context, channelID string) (int64, error) {
	return defense.ActionCancelledThrough(ctx, a.db, channelID)
}

func (a *actionQueue) GetDurableFollowDefenseBanResult(ctx context.Context, channelID, eventID string) (*defense.ActionBanResult, error) {
	return defense.ActionDurableBanResult(ctx, a.db, channelID, eventID)
}

func (a *actionQueue) RefreshFollowDefenseLogActions(ctx context.Context, channelID string, eventIDs []string) error {
	return defense.ActionRefreshLogActions(ctx, a.db, channelID, eventIDs, a.now())
}

// baselineProvider reads the dynamic attack threshold through the shared
// follow-defense baseline cache rule (including refresh scheduling).
type baselineProvider struct {
	env *platform.Env
}

func (b *baselineProvider) DefenseAttackThreshold(ctx context.Context, channelID string) (*float64, error) {
	baseline, err := defense.GetDefenseBaseline(ctx, b.env, channelID)
	if err != nil || baseline == nil {
		return nil, err
	}
	return baseline.AttackThreshold, nil
}

// followDefenseConfig carries the environment bounds used by the durable
// follow path of follow_defense.ts.
type followDefenseConfig struct {
	QueueBatchSize         int
	FollowDataTTLSeconds   int64
	RecentRetentionSeconds int64
}

func loadFollowDefenseConfig(env *platform.Env) (followDefenseConfig, error) {
	if env == nil {
		return followDefenseConfig{}, errors.New("defense events: environment is not configured")
	}
	queueBatch, err := env.Int("FOLLOW_DEFENSE_QUEUE_BATCH_SIZE", 250, 25, math.MaxInt64)
	if err != nil {
		return followDefenseConfig{}, err
	}
	followTTL, err := env.Int("FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS", 24*60*60, 3600, math.MaxInt64)
	if err != nil {
		return followDefenseConfig{}, err
	}
	recentRetention, err := env.Int("FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS", 300, 60, math.MaxInt64)
	if err != nil {
		return followDefenseConfig{}, err
	}
	return followDefenseConfig{
		QueueBatchSize:         int(queueBatch),
		FollowDataTTLSeconds:   followTTL,
		RecentRetentionSeconds: recentRetention,
	}, nil
}

func clockOf(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}
