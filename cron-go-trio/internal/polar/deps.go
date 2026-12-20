// Package polar ports the Polar billing domain consumers (plan, credits and
// rewards) and the shared Polar owner and entitlement logic.
package polar

import (
	"context"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/usage"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Deps are the handler effects. Tests replace any of them; New wires the
// process services lazily, without I/O.
type Deps struct {
	Users           Users
	PlanCache       Cache
	CreditsCache    Cache
	Ledger          RewardStore
	ApplyReward     func(ctx context.Context, r RewardInput) error
	AdjustRetention func(ctx context.Context, channelIDs []string, tier string) error
	CustomerState   func(ctx context.Context, customerID string) (State, error)
	Grace           GraceLookup
	Now             func() time.Time
}

// New builds the production dependencies on the process Env.
func New(env *core.Env, caller string) *Deps {
	db := func(ctx context.Context) (*mongo.Database, error) { return env.Mongo.Database(ctx, caller) }
	now := env.Clock.Now
	client := billing.New(env)
	d := &Deps{
		Users:        mongoUsers{db: db, now: now},
		PlanCache:    NewCache(env, "PolarPlanProjection"),
		CreditsCache: NewCache(env, "PolarCreditsProjection"),
		Ledger:       mongoRewards{db: db, now: now},
		CustomerState: func(ctx context.Context, id string) (State, error) {
			return CustomerState(ctx, client, id)
		},
		Grace: func(ctx context.Context, id string, grants []GrantRef) ([]Subscription, error) {
			return GraceSubscriptions(ctx, client, id, grants)
		},
		Now: now,
	}
	d.AdjustRetention = func(ctx context.Context, ids []string, tier string) error {
		database, err := db(ctx)
		if err != nil {
			return err
		}
		cache, err := env.Redis.Client(ctx, "PolarPlanProjection")
		if err != nil {
			return err
		}
		return usage.NewLedger(database, cache, env.Clock).AdjustRetention(ctx, ids, tier)
	}
	d.ApplyReward = func(ctx context.Context, r RewardInput) error {
		return ApplyPaidOrderReward(ctx, d.Ledger, d.Users, r)
	}
	return d
}

// Plan is the polar-plan-v1 handler.
func Plan(ctx context.Context, env *core.Env, e domain.Event) error {
	return New(env, "PolarPlanProjection").Plan(ctx, e)
}

// Credits is the polar-credits-v1 handler.
func Credits(ctx context.Context, env *core.Env, e domain.Event) error {
	return New(env, "PolarCreditsProjection").Credits(ctx, e)
}

// Rewards is the polar-rewards-v1 handler.
func Rewards(ctx context.Context, env *core.Env, e domain.Event) error {
	return New(env, "PolarRewards").Rewards(ctx, e)
}
