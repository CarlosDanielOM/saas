package functions

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/singleflight"
)

const (
	petRequests = "pet_requests"
	petRuntimes = "pet_runtimes"
)

type petStore interface {
	now() time.Time
	ensureIndex() error
	one(collection string, filter bson.M, fields ...string) (bson.M, error)
	insert(row bson.M) error
	count(filter bson.M) (int64, error)
	runtime(owner, channel string) (bson.M, error)
	change(collection string, filter, update bson.M, after bool) (bson.M, error)
	ttsLength(channel string) (int64, error)
	enqueue(row bson.M) error
	notify(owner string)
}

type petIndex struct {
	ready atomic.Bool
	group singleflight.Group
}

type petMongo struct {
	db    *mongo.Database
	c     *ast.Call
	d     Deps
	index *petIndex
	wake  *petWakeups
}

func (m petMongo) now() time.Time { return doc.JSTime(m.d.Env.Clock.Now()) }

// Equivalent to awaiting PetRequest.init(). An absent unique index would
// allow competing deliveries to admit two requests for the same action.
func (m petMongo) ensureIndex() error {
	if m.index.ready.Load() {
		return nil
	}
	_, err, _ := m.index.group.Do("pet_requests", func() (any, error) {
		keys := bson.D{{Key: "ownerId", Value: 1}, {Key: "origin.kind", Value: 1}, {Key: "origin.id", Value: 1}, {Key: "actionKey", Value: 1}}
		_, err := m.db.Collection(petRequests).Indexes().CreateMany(m.c.Ctx, []mongo.IndexModel{
			{Keys: keys, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "status", Value: 1}, {Key: "phaseDeadline", Value: 1}}},
			{Keys: bson.D{{Key: "ownerId", Value: 1}, {Key: "status", Value: 1}, {Key: "createdAt", Value: 1}}},
			{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		})
		if err == nil {
			m.index.ready.Store(true)
		}
		return nil, err
	})
	return err
}

func petRead(result *mongo.SingleResult) (bson.M, error) {
	var row bson.M
	err := result.Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}

func (m petMongo) one(collection string, filter bson.M, fields ...string) (bson.M, error) {
	opt := options.FindOne()
	if len(fields) > 0 {
		projection := bson.M{}
		for _, name := range fields {
			projection[name] = 1
		}
		opt.SetProjection(projection)
	}
	return petRead(m.db.Collection(collection).FindOne(m.c.Ctx, filter, opt))
}

func (m petMongo) insert(row bson.M) error {
	_, err := m.db.Collection(petRequests).InsertOne(m.c.Ctx, row)
	return err
}

func (m petMongo) count(filter bson.M) (int64, error) {
	return m.db.Collection(petRequests).CountDocuments(m.c.Ctx, filter)
}

func (m petMongo) runtime(owner, channel string) (bson.M, error) {
	filter := bson.M{"_id": owner}
	initial := bson.M{"channelId": channel, "generation": int32(1), "activeRequestId": nil, "lease": nil, "notBefore": time.Unix(0, 0).UTC(), "lastAcceptedAt": nil, "tokenHash": nil, "overlayToken": nil, "admissionClaimId": nil, "ttsReservation": nil}
	opt := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After).SetProjection(bson.M{"generation": 1, "lease": 1})
	return petRead(m.db.Collection(petRuntimes).FindOneAndUpdate(m.c.Ctx, filter, bson.M{"$setOnInsert": initial}, opt))
}

func (m petMongo) change(collection string, filter, update bson.M, after bool) (bson.M, error) {
	opt := options.FindOneAndUpdate()
	if after {
		opt.SetReturnDocument(options.After)
	}
	if collection == petRuntimes {
		opt.SetProjection(bson.M{"lastAcceptedAt": 1})
	}
	return petRead(m.db.Collection(collection).FindOneAndUpdate(m.c.Ctx, filter, update, opt))
}

func (m petMongo) ttsLength(channel string) (int64, error) {
	client, err := cache(m.c, m.d)
	if err != nil {
		return 0, err
	}
	return client.ZCard(m.c.Ctx, "twitch:"+channel+":tts:queue").Result()
}

// Declare every touched key for Dragonfly. Snapshot the stream marker in
// the same atomic operation as queue membership and payload storage.
const petEnqueueScript = `-- DIMA032_ENQUEUE
local session = redis.call('GET', KEYS[3])
local item = cjson.decode(ARGV[1])
item.queueSession = session or cjson.null
redis.call('SET', KEYS[2], cjson.encode(item))
redis.call('ZADD', KEYS[1], ARGV[2], ARGV[3])
return session or ''`

func petLanePayload(row bson.M) bson.M {
	return bson.M{"channelID": row["channelId"], "source": "ast", "mode": "speak", "provider": "kokoro",
		"text": doc.LimitRunes(doc.String(row, "text"), 500), "language": "en", "voice": "", "speechID": row["ttsSpeechId"],
		"timestamp": doc.Time(row, "createdAt").UnixMilli(), "pet": bson.M{"requestId": row["_id"], "ownerId": row["ownerId"], "operation": row["operation"]}}
}

func (m petMongo) enqueue(row bson.M) error {
	client, err := cache(m.c, m.d)
	if err != nil {
		return err
	}
	payload := petLanePayload(row)
	raw, err := doc.Marshal(payload)
	if err != nil {
		return err
	}
	prefix := "twitch:" + doc.String(row, "channelId") + ":tts:"
	speech := doc.String(row, "ttsSpeechId")
	keys := []string{prefix + "queue", prefix + "queue:data:" + speech, prefix + "session"}
	return client.Eval(m.c.Ctx, petEnqueueScript, keys, raw, payload["timestamp"], speech).Err()
}

// Keep hints off the Mongo acknowledgement path. The API also polls
// durable rows, so a failed publish or early worker shutdown is harmless.
type petWakeups struct {
	mu      sync.Mutex
	owners  []string
	busy    bool
	retryAt time.Time
}

func (m petMongo) notify(owner string) {
	env, w := m.d.Env, m.wake
	if env.Redis == nil || strings.EqualFold(env.Vars.Get("DOMAIN_EVENTS_WAKEUPS_ENABLED"), "false") {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if env.Clock.Now().Before(w.retryAt) || len(w.owners) >= 64 {
		return
	}
	for _, pending := range w.owners {
		if owner == pending {
			return
		}
	}
	w.owners = append(w.owners, owner)
	if !w.busy {
		w.busy = true
		go w.publish(env)
	}
}

func (w *petWakeups) publish(env *core.Env) {
	for {
		w.mu.Lock()
		batch := w.owners
		w.owners = nil
		w.mu.Unlock()
		raw, _ := doc.Marshal(batch)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		client, err := env.Redis.Client(ctx, "pet-wake")
		if err == nil {
			err = client.Publish(ctx, "pet:runtime:wake:v1", raw).Err()
		}
		cancel()
		w.mu.Lock()
		if err != nil {
			w.retryAt = env.Clock.Now().Add(time.Second)
			w.owners = nil
		}
		if len(w.owners) == 0 {
			w.busy = false
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
	}
}
