package followdefense

import (
	"context"
	"errors"

	"dimacron/internal/defense"
	"dimacron/internal/platform"
)

var errMissingMongo = errors.New("follow defense worker: Mongo client is not configured")

// Run is the follow-defense worker entry point. It preserves the legacy lock
// loop: acquire worker:follow-defense:lock, keep it across interval sleeps,
// refresh at every tick, release on errors/once/shutdown and re-acquire after
// lock contention or lock loss.
func Run(ctx context.Context, env *platform.Env) error {
	config, err := loadConfig(env)
	if err != nil {
		return err
	}
	var activeRunner *runner
	runErr := platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(config),
		OnFailure:   platform.Exit,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			if env == nil || env.Mongo == nil {
				return nil, errMissingMongo
			}
			db, err := env.Mongo.Database(ctx, mongoCaller)
			if err != nil {
				return nil, err
			}
			service, err := newService(env, db, defense.ProcessingConfig{
				QueueBatchSize:         config.QueueBatchSize,
				FollowDataTTLSeconds:   config.FollowDataTTLSeconds,
				RecentRetentionSeconds: config.RecentRetentionSeconds,
			})
			if err != nil {
				return nil, err
			}
			activeRunner = newRunner(env, config, service)
			return &platform.Runtime{
				Pass:  activeRunner.Pass,
				Delay: activeRunner.Delay,
			}, nil
		},
	})
	if activeRunner != nil {
		activeRunner.releaseAfterRun()
	}
	return runErr
}
