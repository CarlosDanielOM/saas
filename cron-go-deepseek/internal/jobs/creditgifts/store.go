package creditgifts

import (
	"context"
	"errors"

	"dimacron/internal/doc"
	"dimacron/internal/gifts"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// processor is the bounded gift-stage operation one worker pass needs.
type processor struct {
	env    *platform.Env
	client *gifts.Client
}

// newProcessor connects MongoDB eagerly (matching getMongoDBConnection in the
// worker main), logs readiness, and creates the lazy gift client.
func newProcessor(ctx context.Context, env *platform.Env) (*processor, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("gifts: Mongo client is not configured")
	}
	if _, err := env.Mongo.Database(ctx, mongoCaller); err != nil {
		return nil, err
	}
	if env.Log != nil {
		_ = env.Log.Log(ctx, platform.LogLevelInfo, workerName, "Credit gift worker ready", map[string]any{}, platform.LogOptions{
			Destination: platform.LogDestinationConsole,
		})
	}
	return &processor{env: env, client: gifts.New(env)}, nil
}

func (p *processor) ProcessCreditGift(ctx context.Context) (bool, error) {
	return p.client.ProcessCreditGift(ctx)
}

func (p *processor) LogError(ctx context.Context, message string, fields map[string]any) {
	if p == nil || p.env == nil || p.env.Log == nil {
		return
	}
	_ = p.env.Log.Log(ctx, platform.LogLevelError, workerName, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func errorMessage(err error) string {
	if err == nil {
		return ""
	}
	text := wire.TrimSpace(err.Error())
	return doc.LimitBytes(text, 500)
}
