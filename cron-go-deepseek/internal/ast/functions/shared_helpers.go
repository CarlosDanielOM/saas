package functions

import (
	"context"
	"errors"
	"net/url"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type helixOptionsCaller interface {
	HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitchint.HelixOptions) (platform.HelixResponse, error)
}

// twitchDirectHelix mirrors the baseline direct Fetch/Helix path: one request
// with headers resolved once, no 401 token refresh, retry, OAuth invalidation
// or diagnostic caching. Baseline retry-wrapper endpoints call HelixWithOptions
// directly instead.
func twitchDirectHelix(ctx context.Context, client platform.Twitch, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if caller, ok := client.(helixOptionsCaller); ok {
		return caller.HelixWithOptions(ctx, auth, method, path, query, body, twitchint.HelixOptions{DisableRetries: true})
	}
	return client.Helix(ctx, auth, method, path, query, body)
}

// internalAPIBase resolves the internal/public API base URL with the shared
// environment precedence used by chat and overlay controls.
func internalAPIBase(env *platform.Env) string {
	vars := platform.VarsOf(env)
	if internal := vars.Get("INTERNAL_API_URL"); internal != "" {
		return internal
	}
	if vars.Get("NODE_ENV") == "production" {
		return "http://dima-server:3000"
	}
	if vars.Get("ENVIRONMENT") == "production" {
		return chatMediaPublicAPIBase
	}
	return "http://localhost:3000"
}

// openMongoDatabase opens the configured Mongo database with the caller label,
// preserving each domain's baseline error strings.
func openMongoDatabase(ctx context.Context, env *platform.Env, caller, adapterError, databaseError string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New(adapterError)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	database, err := env.Mongo.Database(ctx, caller)
	switch {
	case err != nil:
		return nil, err
	case database == nil:
		return nil, errors.New(databaseError)
	}
	return database, nil
}

// openCacheClient resolves the configured cache client with the caller label,
// preserving each domain's baseline error strings.
func openCacheClient(ctx context.Context, env *platform.Env, caller, adapterError, clientError string) (redis.UniversalClient, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New(adapterError)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, caller)
	switch {
	case err != nil:
		return nil, err
	case client == nil:
		return nil, errors.New(clientError)
	}
	return client, nil
}
