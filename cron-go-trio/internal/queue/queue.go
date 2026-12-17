// Package queue ports the TypeScript cron job queues (bb6f4075): the
// CronQueueJob wire format, Redis producers with atomic dedupe, durable
// Mongo job intents (cron_job_intents) with fenced claims, retries and
// crash recovery, worker locks, and the processing-list transport used by
// the stream-memory, clip-recommendation and follow-ledger workers.
package queue

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Deps are the injected services. Redis and Intents are resolved on each
// use, so constructing a Queue never connects.
type Deps struct {
	Redis   func(context.Context) (Redis, error)
	Intents func(context.Context) (IntentStore, error)
	Vars    core.Vars
	Now     func() time.Time
	UUID    func() string
}

// Queue is the producer, durable-intent and transport API. It is safe for
// concurrent use.
type Queue struct {
	deps Deps

	indexMu    sync.Mutex
	indexReady bool
}

// New builds a Queue from explicit dependencies (tests, tools).
func New(deps Deps) *Queue {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.UUID == nil {
		deps.UUID = doc.NewUUID
	}
	return &Queue{deps: deps}
}

// FromEnv builds a Queue on the process Env: env.Redis and env.Mongo
// clients (requested with caller on first use), env.Vars and env.Clock.
// It does not connect.
func FromEnv(env *core.Env, caller string) *Queue {
	var (
		mu          sync.Mutex
		lastClient  *redis.Client
		lastRedis   Redis
		lastDB      *mongo.Database
		lastIntents IntentStore
	)
	deps := Deps{
		Vars: env.Vars,
		Redis: func(ctx context.Context) (Redis, error) {
			client, err := env.Redis.Client(ctx, caller)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			defer mu.Unlock()
			if client != lastClient || lastRedis == nil {
				lastClient, lastRedis = client, NewRedis(client)
			}
			return lastRedis, nil
		},
		Intents: func(ctx context.Context) (IntentStore, error) {
			database, err := env.Mongo.Database(ctx, caller)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			defer mu.Unlock()
			if database != lastDB || lastIntents == nil {
				lastDB, lastIntents = database, NewMongoIntentStore(database)
			}
			return lastIntents, nil
		},
	}
	if env.Clock != nil {
		deps.Now = env.Clock.Now
	}
	return New(deps)
}

func (q *Queue) now() time.Time {
	return doc.JSTime(q.deps.Now())
}

func (q *Queue) redis(ctx context.Context) (Redis, error) {
	if q.deps.Redis == nil {
		return nil, errors.New("queue: no Redis client configured")
	}
	return q.deps.Redis(ctx)
}

// intents returns the store after ensuring the schema indexes once
// (mongoose model.init()). A failed index build is retried on next use.
func (q *Queue) intents(ctx context.Context) (IntentStore, error) {
	if q.deps.Intents == nil {
		return nil, errors.New("queue: no Mongo intent store configured")
	}
	store, err := q.deps.Intents(ctx)
	if err != nil {
		return nil, err
	}
	q.indexMu.Lock()
	defer q.indexMu.Unlock()
	if !q.indexReady {
		if err := store.EnsureIndexes(ctx); err != nil {
			return nil, err
		}
		q.indexReady = true
	}
	return store, nil
}
