package growthdelivery

import (
	"context"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

type growthStore struct {
	env    *platform.Env
	client *growth.Client
}

func newGrowthStore(env *platform.Env) *growthStore {
	return &growthStore{env: env, client: growth.New(env)}
}

func (s *growthStore) Initialize(ctx context.Context) error {
	if s.env == nil || s.env.Mongo == nil {
		return growth.ErrGrowthDatabaseUnavailable
	}
	if _, err := s.env.Mongo.Database(ctx, mongoCaller); err != nil {
		return err
	}
	return s.client.InitializeRuntime(ctx)
}

func (s *growthStore) IdentifyCron() {
	s.client.Identify("cron")
}

func (s *growthStore) Heartbeat(ctx context.Context) error {
	return s.client.Heartbeat(ctx)
}

func (s *growthStore) DrainRuntime(ctx context.Context) (DrainResult, error) {
	drain, err := s.client.DrainRuntime(ctx)
	if err != nil {
		return DrainResult{}, err
	}
	return DrainResult{
		Claimed:   drain.Claimed,
		Sent:      drain.Sent,
		Rejected:  drain.Rejected,
		Retried:   drain.Retried,
		Exhausted: drain.Exhausted,
		Deferred:  drain.Deferred,
		Requests:  drain.Requests,
		Halted:    drain.Halted,
	}, nil
}

func (s *growthStore) DeliveryHealth(ctx context.Context) (map[string]any, error) {
	return s.client.DeliveryHealth(ctx)
}

func (s *growthStore) Warn(ctx context.Context, result DrainResult) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, platform.LogLevelWarn, workerName, "[growth] delivery pass", map[string]any{
		"claimed": result.Claimed, "sent": result.Sent, "rejected": result.Rejected,
		"retried": result.Retried, "exhausted": result.Exhausted, "deferred": result.Deferred,
		"requests": result.Requests, "halted": result.Halted,
	}, platform.LogOptions{Destination: platform.LogDestinationConsole})
}
