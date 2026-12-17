package growth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const growthMaxPendingWrites = 2048

// Client is the shared growth integration for one worker process. The env is
// kept intact; commercial_*.go adds read-only commercial projection methods on
// the same type.
type Client struct {
	env      *platform.Env
	counters *healthCounters

	mu               sync.Mutex
	ids              *GrowthIDs
	runtimeOn        bool
	productOn        bool
	pendingWire      int
	pendingAttribute int

	returnedMu sync.Mutex
	returned   map[string]int64

	obsMu        sync.Mutex
	observations *observationThrottle

	lookupsMu sync.Mutex
	lookups   map[string]*broadcasterLookup

	warnMu   sync.Mutex
	warnedAt int64

	productMu          sync.Mutex
	productDraining    bool
	productDirty       bool
	productIndexed     bool
	productClosed      bool
	productScheduledAt int64
	productTimer       chan struct{}
}

var _ platform.Growth = (*Client)(nil)

// New builds the growth client for env. It performs no I/O.
func New(env *platform.Env) *Client {
	return &Client{
		env:          env,
		counters:     newEnvHealthCounters(env),
		returned:     map[string]int64{},
		observations: newObservationThrottle(),
		lookups:      map[string]*broadcasterLookup{},
	}
}

func growthCaller(env *platform.Env) string {
	if env != nil {
		if env.Name != "" {
			return env.Name
		}
		switch env.Prefix {
		case "growth_delivery":
			return "growth-delivery"
		case "growth_commercial":
			return "growth-commercial"
		}
	}
	return "growth"
}

func growthVar(env *platform.Env, key string) string {
	if env == nil || env.Vars == nil {
		return ""
	}
	return env.Vars.Get(key)
}

func growthDatabase(ctx context.Context, env *platform.Env) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	db, err := env.Mongo.Database(ctx, growthCaller(env))
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	return db, nil
}

func (c *Client) growthNowMs() int64 {
	if c == nil {
		return time.Now().UnixMilli()
	}
	return growthEnvNowMs(c.env)
}

func (c *Client) growthLogWarn(ctx context.Context, message string, fields map[string]any) {
	if c == nil || c.env == nil || c.env.Log == nil {
		return
	}
	worker := growthCaller(c.env)
	_ = c.env.Log.Log(ctx, platform.LogLevelWarn, worker, message, fields, platform.LogOptions{Destination: platform.LogDestinationConsole})
}

type growthCollections struct {
	db      *mongo.Database
	runtime *mongo.Collection
	product *mongo.Collection
	gates   *mongo.Collection
}

func (c *Client) growthCollections(ctx context.Context) (*growthCollections, error) {
	db, err := growthDatabase(ctx, c.env)
	if err != nil {
		return nil, err
	}
	return &growthCollections{
		db:      db,
		runtime: db.Collection(growthQueueCollections["runtime"]),
		product: db.Collection(growthQueueCollections["product"]),
		gates:   db.Collection("growth_delivery_preferences"),
	}, nil
}

func growthEnsureGatesIndex(ctx context.Context, gates *mongo.Collection) error {
	indexes := []mongo.IndexModel{{
		Keys:    bson.D{{Key: "expires_at", Value: int32(1)}},
		Options: options.Index().SetExpireAfterSeconds(0),
	}}
	_, err := gates.Indexes().CreateMany(ctx, indexes)
	return err
}

// InitializeQueues creates the outbox indexes for role and the delivery-veto
// TTL index. role is "runtime" or "product".
func (c *Client) InitializeQueues(ctx context.Context, role string) error {
	if role != "runtime" && role != "product" {
		return errors.New("invalid growth queue role")
	}
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return err
	}
	out := cols.runtime
	if role == "product" {
		out = cols.product
	}
	if err := EnsureGrowthOutboxIndexes(ctx, newMongoOutbox(out)); err != nil {
		return err
	}
	if err := growthEnsureGatesIndex(ctx, cols.gates); err != nil {
		return err
	}
	return nil
}

// InitializeRuntime creates indexes for the runtime queue.
func (c *Client) InitializeRuntime(ctx context.Context) error {
	return c.InitializeQueues(ctx, "runtime")
}

func growthGateKey(ref string) string {
	sum := sha256.Sum256([]byte("growth-queue/v1/" + ref))
	return hex.EncodeToString(sum[:])
}

func (c *Client) deliveryWarning(ctx context.Context) {
	now := c.growthNowMs()
	c.warnMu.Lock()
	if c.warnedAt != 0 && now-c.warnedAt < 60_000 {
		c.warnMu.Unlock()
		return
	}
	c.warnedAt = now
	c.warnMu.Unlock()
	c.growthLogWarn(ctx, "[growth] delivery unavailable or saturated", nil)
}

// SyncGate mirrors the delivery veto returned by the engine. Stale versions do
// not overwrite newer state; a blocked creator's queued rows are scrubbed.
func (c *Client) SyncGate(ctx context.Context, ref string, version int64, blocked, erased bool) error {
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return err
	}
	id := growthGateKey(ref)
	state := bson.M{"_id": id, "version": version, "blocked": blocked}
	if !blocked || erased {
		state["expires_at"] = time.UnixMilli(c.growthNowMs() + 8*86_400_000).UTC()
	}
	filter := bson.M{"_id": id, "version": bson.M{"$lte": version}}
	_, err = cols.gates.ReplaceOne(ctx, filter, state, options.Replace().SetUpsert(true))
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return nil
		}
		return err
	}
	if blocked {
		if err := c.ScrubQueues(ctx, ref); err != nil {
			return err
		}
	}
	return nil
}

// ScrubQueues removes ref (and linked visitors) from both outbox collections.
func (c *Client) ScrubQueues(ctx context.Context, ref string) error {
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return err
	}
	if _, err := ScrubGrowthOutboxCreator(ctx, newMongoOutbox(cols.runtime), ref); err != nil {
		return err
	}
	_, err = ScrubGrowthOutboxCreator(ctx, newMongoOutbox(cols.product), ref)
	return err
}

type growthWriteState struct {
	stored bool
}

func (c *Client) growthVetoed(ctx context.Context, cols *growthCollections, ref string) (bool, error) {
	if ref == "" {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var doc bson.M
	err := cols.gates.FindOne(readCtx, bson.M{"_id": growthGateKey(ref), "blocked": true}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (c *Client) growthEnqueueOnce(ctx context.Context, event Event, state *growthWriteState) (bool, error) {
	cols, err := c.growthCollections(ctx)
	if err != nil {
		return false, err
	}
	role := "runtime"
	if eventType, _ := event["type"].(string); eventType == "product_action" {
		role = "product"
	}
	coll := cols.runtime
	if role == "product" {
		coll = cols.product
	}
	var ref string
	if value, ok := event["creator_ref"].(string); ok {
		ref = value
	}
	vetoed, err := c.growthVetoed(ctx, cols, ref)
	if err != nil {
		return false, err
	}
	if vetoed {
		return false, nil
	}
	result, err := EnqueueGrowthEvent(ctx, newMongoOutbox(coll), event, EnqueueOptions{
		Role: role,
		Now:  func() int64 { return c.growthNowMs() },
	})
	if err != nil {
		return false, err
	}
	if result == "conflict" {
		c.counters.dropped(1)
		return false, nil
	}
	state.stored = true
	if result == "queued" {
		c.counters.queued(c.growthNowMs())
	}
	vetoed, err = c.growthVetoed(ctx, cols, ref)
	if err != nil {
		return false, err
	}
	if vetoed {
		eventID, _ := event["event_id"].(string)
		if _, err := coll.DeleteOne(ctx, bson.M{"_id": eventID}); err != nil {
			return false, err
		}
		return false, nil
	}
	if role == "product" {
		c.wakeProduct(200)
	}
	return true, nil
}

// SaveEvent persists one event to the durable outbox. It counts losses in the
// health counters, warns at most once a minute and never throws.
func (c *Client) SaveEvent(ctx context.Context, event Event) bool {
	c.mu.Lock()
	if c.pendingWire >= growthMaxPendingWrites {
		c.mu.Unlock()
		c.counters.dropped(1)
		c.deliveryWarning(ctx)
		return false
	}
	c.pendingWire++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.pendingWire--
		c.mu.Unlock()
	}()
	state := &growthWriteState{}
	ok, err := c.growthEnqueueOnce(ctx, event, state)
	if err != nil {
		if !state.stored {
			c.counters.dropped(1)
		}
		c.deliveryWarning(ctx)
		return false
	}
	return ok
}

// Identify sets the process producer name (api, bot or cron). First name wins.
func (c *Client) Identify(service string) {
	if c != nil && c.counters != nil {
		c.counters.identify(service)
	}
}

// StartCounters starts the producer heartbeat timer.
func (c *Client) StartCounters(ctx context.Context) error {
	if c == nil || c.counters == nil {
		return nil
	}
	return c.counters.start(ctx)
}

// StopCounters stops the timer and flushes pending counters (idempotent).
func (c *Client) StopCounters(ctx context.Context) error {
	if c == nil || c.counters == nil {
		return nil
	}
	return c.counters.stop(ctx)
}

// Heartbeat writes the producer heartbeat at most once per 60 s.
func (c *Client) Heartbeat(ctx context.Context) error {
	if c == nil || c.counters == nil {
		return nil
	}
	return c.counters.beat(ctx)
}

func (c *Client) wakeProduct(delayMs int64) {
	if c == nil {
		return
	}
	now := c.growthNowMs()
	if delayMs < 0 {
		delayMs = 0
	}
	c.productMu.Lock()
	if c.productClosed {
		c.productMu.Unlock()
		return
	}
	if c.productDraining {
		c.productDirty = true
		c.productMu.Unlock()
		return
	}
	due := now + delayMs
	if c.productTimer != nil && due >= c.productScheduledAt {
		c.productMu.Unlock()
		return
	}
	if c.productTimer != nil {
		close(c.productTimer)
	}
	stop := make(chan struct{})
	c.productTimer = stop
	c.productScheduledAt = due
	c.productMu.Unlock()

	go func() {
		wait := due - c.growthNowMs()
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(time.Duration(wait) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-stop:
			return
		}
		c.flushProduct()
	}()
}

func (c *Client) flushProduct() {
	c.productMu.Lock()
	c.productDraining = true
	c.productDirty = false
	c.productMu.Unlock()
	var nextDelay *int64
	ctx := context.Background()
	func() {
		defer func() {
			if r := recover(); r != nil {
				c.deliveryWarning(ctx)
				d := int64(5000)
				nextDelay = &d
			}
		}()
		cols, err := c.growthCollections(ctx)
		if err != nil {
			c.deliveryWarning(ctx)
			d := int64(5000)
			nextDelay = &d
			return
		}
		c.productMu.Lock()
		indexed := c.productIndexed
		c.productMu.Unlock()
		if !indexed {
			if err := c.InitializeQueues(ctx, "product"); err != nil {
				c.deliveryWarning(ctx)
				d := int64(5000)
				nextDelay = &d
				return
			}
			c.productMu.Lock()
			c.productIndexed = true
			c.productMu.Unlock()
		}
		report, err := c.drainRole(ctx, "product")
		if err != nil {
			c.deliveryWarning(ctx)
			d := int64(5000)
			nextDelay = &d
			return
		}
		if report.Halted || report.Exhausted > 0 || report.Rejected > 0 {
			c.deliveryWarning(ctx)
		}
		var next struct {
			NextAt time.Time `bson:"next_at"`
		}
		now := c.growthNowMs()
		err = cols.product.FindOne(ctx,
			bson.M{"next_at": bson.M{"$lt": time.UnixMilli(now + 8*86_400_000).UTC()}, "expires_at": bson.M{"$gt": time.UnixMilli(now).UTC()}},
			options.FindOne().SetSort(bson.D{{Key: "next_at", Value: 1}}).SetProjection(bson.M{"next_at": 1}),
		).Decode(&next)
		if err == nil && !next.NextAt.IsZero() {
			d := next.NextAt.UnixMilli() - now
			if d < 0 {
				d = 0
			}
			nextDelay = &d
		} else if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			c.deliveryWarning(ctx)
			d := int64(5000)
			nextDelay = &d
		}
	}()
	c.productMu.Lock()
	c.productDraining = false
	dirty := c.productDirty
	c.productDirty = false
	closed := c.productClosed
	c.productMu.Unlock()
	if closed {
		return
	}
	if dirty {
		c.wakeProduct(0)
	} else if nextDelay != nil {
		c.wakeProduct(*nextDelay)
	}
}

// WaitForWrites is a no-op wait barrier kept for producers that close before
// draining; SaveEvent already awaits its own database write.
func (c *Client) WaitForWrites(ctx context.Context) error {
	for {
		c.mu.Lock()
		n := c.pendingWire
		c.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (c *Client) growthIDs() *GrowthIDs {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.runtimeOn {
		if growthVar(c.env, "CRON_SUPERVISOR") != "true" || growthVar(c.env, "GROWTH_HMAC_KEY") == "" {
			return nil
		}
	}
	if c.ids != nil {
		return c.ids
	}
	hmacKey := growthVar(c.env, "GROWTH_HMAC_KEY")
	if hmacKey == "" {
		return nil
	}
	ids, err := NewGrowthIDs(hmacKey)
	if err != nil {
		c.deliveryWarning(context.Background())
		return nil
	}
	c.ids = ids
	return ids
}
