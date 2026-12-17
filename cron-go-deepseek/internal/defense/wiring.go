package defense

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
)

type platformActionQueue struct {
	db    *mongo.Database
	clock platform.Clock
}

func newPlatformActionQueue(db *mongo.Database, clock platform.Clock) *platformActionQueue {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &platformActionQueue{db: db, clock: clock}
}

func (a *platformActionQueue) now() time.Time {
	return a.clock.Now()
}

func (a *platformActionQueue) EnqueueFollowDefenseBan(ctx context.Context, follow FollowPayload, reason string) error {
	return ActionEnqueueFollowDefenseBan(ctx, a.db, follow, reason, nil, a.now())
}

func (a *platformActionQueue) EnqueueFollowDefenseBans(ctx context.Context, follows []FollowPayload, reason string, authorizedAt *int64) error {
	return ActionEnqueueFollowDefenseBans(ctx, a.db, follows, reason, authorizedAt, a.now())
}

func (a *platformActionQueue) EnqueueFollowDefenseAnnouncement(ctx context.Context, channelID, eventID, mode, message string, authorizedAt int64) error {
	return ActionEnqueueFollowDefenseAnnouncement(ctx, a.db, channelID, eventID, mode, message, authorizedAt, a.now())
}

func (a *platformActionQueue) FollowDefenseCancelledThrough(ctx context.Context, channelID string) (int64, error) {
	return ActionCancelledThrough(ctx, a.db, channelID)
}

func (a *platformActionQueue) GetDurableFollowDefenseBanResult(ctx context.Context, channelID, eventID string) (*ActionBanResult, error) {
	return ActionDurableBanResult(ctx, a.db, channelID, eventID)
}

func (a *platformActionQueue) RefreshFollowDefenseLogActions(ctx context.Context, channelID string, eventIDs []string) error {
	return ActionRefreshLogActions(ctx, a.db, channelID, eventIDs, a.now())
}

type platformBaselineProvider struct {
	env *platform.Env
}

func (b *platformBaselineProvider) DefenseAttackThreshold(ctx context.Context, channelID string) (*float64, error) {
	baseline, err := GetDefenseBaseline(ctx, b.env, channelID)
	if err != nil || baseline == nil {
		return nil, err
	}
	return baseline.AttackThreshold, nil
}

// NewPlatformService builds the full production follow-defense rules over the
// platform Mongo/Cache/Twitch clients and the shared action/baseline logic.
func NewPlatformService(env *platform.Env, db *mongo.Database, config ProcessingConfig) (*Service, error) {
	if env == nil {
		return nil, errors.New("follow defense service: environment is not configured")
	}
	if db == nil {
		return nil, errors.New("follow defense service: Mongo database is not configured")
	}
	actions := newPlatformActionQueue(db, env.Clock)
	baseline := &platformBaselineProvider{env: env}
	backend, err := NewPlatformBackend(StoreDependencies{
		Env:                  env,
		Database:             db,
		Actions:              actions,
		Baseline:             baseline,
		FollowDataTTLSeconds: config.FollowDataTTLSeconds,
	})
	if err != nil {
		return nil, err
	}
	return NewService(backend, actions, baseline, env.Log, env.Clock, config), nil
}

// ServiceDomainDependencies adapts a Service to the domain-event consumer's
// follow/raid effects.
type ServiceDomainDependencies struct {
	Service *Service
}

func (d ServiceDomainDependencies) GetStreamer(ctx context.Context, channelID string) (bool, error) {
	if d.Service == nil {
		return false, errors.New("follow defense service is not configured")
	}
	return d.Service.UserExists(ctx, channelID)
}

func (d ServiceDomainDependencies) ProcessFollow(ctx context.Context, follow FollowPayload) error {
	if d.Service == nil {
		return errors.New("follow defense service is not configured")
	}
	return d.Service.ProcessDurableFollowDefenseFollow(ctx, follow)
}

func (d ServiceDomainDependencies) SetRaidMarker(ctx context.Context, marker RaidMarker) error {
	if d.Service == nil {
		return errors.New("follow defense service is not configured")
	}
	return d.Service.ApplyRaidSessionMarker(ctx, marker)
}
