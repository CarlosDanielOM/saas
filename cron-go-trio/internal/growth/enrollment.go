package growth

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type lookup struct {
	done  chan struct{}
	value M
	err   error
}
type observation struct {
	key, state string
	at         int64
}

type Client struct {
	env           *core.Env
	key           string
	health        heartbeat
	mu            sync.Mutex
	warned        time.Time
	active        int
	tasks         sync.WaitGroup
	ctx           context.Context
	cancel        context.CancelFunc
	armed, closed bool
	done          chan struct{}
	lookups       map[string]*lookup
	runs          map[string]bool
	observations  map[string]*list.Element
	order         list.List
}

var clients sync.Map

// New returns the shared producer for this worker process. It starts no I/O.
func New(env *core.Env) *Client {
	if c, ok := clients.Load(env); ok {
		return c.(*Client)
	}
	c := &Client{env: env, health: heartbeat{env: env}, done: make(chan struct{}), lookups: map[string]*lookup{}, observations: map[string]*list.Element{}}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	if env.Vars != nil && !env.HasArg("--dry-run") && env.Vars.Get("CRON_SUPERVISOR") == "true" {
		c.key = env.Vars.Get("GROWTH_HMAC_KEY")
	}
	actual, loaded := clients.LoadOrStore(env, c)
	if loaded {
		c.cancel()
	}
	return actual.(*Client)
}

func (c *Client) warn() {
	c.mu.Lock()
	now := c.env.Clock.Now()
	if !c.warned.IsZero() && now.Sub(c.warned) < time.Minute {
		c.mu.Unlock()
		return
	}
	c.warned = now
	c.mu.Unlock()
	c.env.Log.Warn("[growth] delivery unavailable or saturated", nil)
}

func (c *Client) count(queued bool) {
	c.health.count(queued)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed || c.closed {
		return
	}
	c.armed = true
	c.tasks.Add(1)
	go func() {
		defer c.tasks.Done()
		for {
			select {
			case <-c.ctx.Done():
				return
			case <-c.env.Clock.After(time.Minute):
				if db, err := c.env.Mongo.Database(c.ctx, "growth-producer"); err == nil {
					c.health.beat(c.ctx, db, true)
				}
			}
		}
	}()
}

func (c *Client) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		go func() {
			defer close(c.done)
			defer clients.CompareAndDelete(c.env, c)
			// Keep in-flight attributes alive during graceful shutdown.
			c.mu.Lock()
			if c.active == 0 {
				c.cancel()
			}
			c.mu.Unlock()
			c.tasks.Wait()
			if c.key != "" && c.env.Mongo != nil && ctx.Err() == nil {
				if db, err := c.env.Mongo.Database(ctx, "growth-producer"); err == nil {
					c.health.beat(ctx, db, true)
				}
			}
		}()
	}
	c.mu.Unlock()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		c.cancel()
		return ctx.Err()
	}
}

// RecordChannel snapshots a milestone and schedules attribution and persistence.
// The reporting feature never waits on the database.
func (c *Client) RecordChannel(channel string, milestone M, platform ...string) {
	p := "twitch"
	if len(platform) > 0 {
		p = platform[0]
	}
	if c.key == "" || channel == "" || !in(p, "twitch kick") {
		return
	}
	if len(c.key) < 32 {
		c.warn()
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.active >= 512 {
		c.mu.Unlock()
		c.count(false)
		c.warn()
		return
	}
	c.active++
	c.tasks.Add(1)
	c.mu.Unlock()
	m := maps.Clone(milestone)
	at := doc.Time(m, "occurredAt")
	if at.IsZero() {
		at = c.env.Clock.Now()
	}
	go func() {
		defer c.tasks.Done()
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.active--
			if c.closed && c.active == 0 {
				c.cancel()
			}
		}()
		if err := c.attribute(c.ctx, p, channel, m, at.Truncate(time.Millisecond)); err != nil {
			c.count(false)
			c.warn()
		}
	}()
}

// Coalesce only concurrent reads. A later action must see a revoked grant.
func (c *Client) lookup(key string, read func() (M, error)) (M, error) {
	c.mu.Lock()
	if old := c.lookups[key]; old != nil {
		c.mu.Unlock()
		<-old.done
		return old.value, old.err
	}
	l := &lookup{done: make(chan struct{})}
	c.lookups[key] = l
	c.mu.Unlock()
	l.value, l.err = read()
	c.mu.Lock()
	delete(c.lookups, key)
	close(l.done)
	c.mu.Unlock()
	return l.value, l.err
}

func (c *Client) resolve(ctx context.Context, db *mongo.Database, p, channel string) (M, error) {
	return c.lookup(p+":"+channel, func() (M, error) {
		f := M{"accounts": M{"$elemMatch": M{"type": p, "id": channel, "account_role": M{"$ne": "bot"}}}}
		projection := fields("plan_tier accounts.type accounts.id accounts.account_role accounts.actived accounts.chat_enabled accounts.has_permissions")
		users, err := find(ctx, db.Collection("users"), f, options.Find().SetProjection(projection).SetLimit(2), 1500*time.Millisecond)
		if err != nil || len(users) != 1 || broadcaster(users[0], p, channel, true) == nil {
			return nil, err
		}
		return users[0], nil
	})
}

func covers(s M, at time.Time) bool {
	seen := doc.Time(s, "last_seen_live_at")
	if seen.IsZero() {
		return true
	}
	if s["status"] == "live" && s["ended_at"] == nil {
		return at.Sub(seen) <= 20*time.Minute
	}
	if s["status"] == "orphaned" && s["closure_source"] == "snapshot" {
		return !at.After(seen)
	}
	return true
}

func (c *Client) streamAt(ctx context.Context, db *mongo.Database, channel string, at time.Time) string {
	session, err := c.lookup(fmt.Sprintf("stream:%s/%d", channel, at.UnixMilli()), func() (M, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		filter := M{"channelID": channel, "status": M{"$in": []string{"live", "offline", "orphaned"}}, "started_at": M{"$lte": at}, "$or": []M{{"ended_at": nil}, {"ended_at": M{"$gt": at}}}}
		opts := options.FindOne().SetProjection(fields("stream_id status closure_source ended_at last_seen_live_at")).SetSort(M{"started_at": -1})
		var session M
		err := db.Collection("streamsessions").FindOne(ctx, filter, opts).Decode(&session)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return session, err
	})
	if err != nil {
		c.warn()
		return ""
	}
	id := text(session["stream_id"])
	if strings.HasPrefix(id, "stream-") || !covers(session, at) {
		return ""
	}
	return id
}

func botState(a M) string {
	if a["chat_enabled"] == true || a["actived"] == true && a["has_permissions"] == true {
		return "enabled"
	}
	if a["chat_enabled"] == false && (a["actived"] == false || a["has_permissions"] == false) {
		return "disabled"
	}
	return "unknown"
}

func (c *Client) claim(o observation) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.observations[o.key]; el != nil {
		prev := el.Value.(observation)
		if prev.state == o.state && o.at-prev.at < (10*time.Minute-30*time.Second).Milliseconds() {
			return false
		}
		c.order.Remove(el)
	} else if c.order.Len() >= 20000 {
		for k, el := range c.observations {
			if o.at-el.Value.(observation).at > (20 * time.Minute).Milliseconds() {
				delete(c.observations, k)
				c.order.Remove(el)
			}
		}
		if c.order.Len() >= 20000 {
			old := c.order.Front()
			delete(c.observations, old.Value.(observation).key)
			c.order.Remove(old)
		}
	}
	c.observations[o.key] = c.order.PushBack(o)
	return true
}

func (c *Client) release(o observation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.observations[o.key]; el != nil && el.Value.(observation) == o {
		delete(c.observations, o.key)
		c.order.Remove(el)
	}
}

func (c *Client) attribute(ctx context.Context, p, channel string, m M, at time.Time) error {
	kind := text(m["type"])
	if kind == "stream_observed" && !fresh(c.env.Clock.Now(), at) {
		return nil
	}
	db, err := c.env.Mongo.Database(ctx, "growth-producer")
	if err != nil {
		return err
	}
	user, err := c.resolve(ctx, db, p, channel)
	if err != nil || user == nil {
		return err
	}
	stream := text(m["streamId"])
	if stream == "" && p == "twitch" && in(kind, "module_used module_metric") && text(m["receipt"]) != "" {
		stream = c.streamAt(ctx, db, channel, at)
	}
	event, obs, err := c.event(p, channel, stream, m, at, user)
	if err != nil || event == nil {
		return err
	}
	if obs != nil && !c.claim(*obs) {
		return nil
	}
	saved, err := c.save(ctx, db, event)
	if !saved && obs != nil {
		c.release(*obs)
	}
	return err
}

func (c *Client) event(p, channel, stream string, m M, at time.Time, user M) (M, *observation, error) {
	kind := text(m["type"])
	id := idString(user["_id"])
	if !validID(channel, 512) || !validID(id, 512) || stream != "" && !validID(stream, 512) {
		return nil, nil, invalidEvent
	}
	account := broadcaster(user, p, channel, true)
	if account == nil {
		return nil, nil, nil
	}
	tier := plan(user["plan_tier"])
	e := M{"type": kind, "occurred_at": iso(at), "platform": p, "creator_ref": mac(c.key, "creator", id), "channel_ref": mac(c.key, "channel", p, channel)}
	receipt := text(m["receipt"])
	streamPart := ""
	var obs *observation
	if kind == "stream_ended" || kind == "stream_observed" {
		if stream == "" {
			return nil, nil, invalidEvent
		}
		streamPart = stream
	}
	if stream != "" {
		e["stream_ref"] = mac(c.key, "stream", p, channel, stream)
	}
	switch kind {
	case "feature_configured":
		receipt = doc.NewUUID()
		e["module"] = m["module"]
	case "stream_observed":
		if !fresh(c.env.Clock.Now(), at) || !validID(receipt, 400) {
			return nil, nil, nil
		}
		state := botState(account)
		e["bot_state"] = state
		if tier != "" {
			e["plan_at_use"] = tier
		} else {
			tier = "-"
		}
		obs = &observation{p + ":" + channel + "/" + stream, state + "/" + tier + "/" + id, at.UnixMilli()}
		receipt = fmt.Sprintf("observed/%s/%d/%s", receipt, obs.at, obs.state)
	case "stream_ended":
		receipt = "stream_ended"
		e["stream_seconds"] = m["stream_seconds"]
	case "module_used", "module_metric":
		if receipt == "" {
			return nil, nil, nil
		}
		prefix := text(m["module"])
		if kind == "module_metric" {
			prefix += "/" + text(m["metric"])
		} else if tier != "" {
			e["plan_at_use"] = tier
		}
		receipt = prefix + "/" + receipt
		for k, v := range m {
			if in(k, "occurredAt receipt streamId type") {
				continue
			}
			if !in(k, "module metric value") && !in(k, shapes["module_used"].optional) {
				return nil, nil, invalidEvent
			}
			if in(k, "creator_ref stream_ref plan_at_use") {
				return nil, nil, invalidEvent
			}
			e[k] = v
		}
	default:
		return nil, nil, nil // Dashboard and product capabilities belong to the API.
	}
	if in(kind, "module_used module_metric stream_ended") {
		e["scope"] = "ecosystem"
		if doc.Truthy(account["actived"]) && doc.Truthy(account["has_permissions"]) || doc.Truthy(account["chat_enabled"]) {
			e["scope"] = "authorized"
		}
	}
	if !validID(receipt, 512) {
		return nil, nil, invalidEvent
	}
	e["event_id"] = mac(c.key, "event", kind, p, channel, streamPart, receipt)[:32]
	return e, obs, nil
}

func (c *Client) save(ctx context.Context, db *mongo.Database, e M) (bool, error) {
	vetoed := func() (bool, error) {
		read, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		err := db.Collection(preferences).FindOne(read, M{"_id": vetoKey(text(e["creator_ref"])), "blocked": true}).Err()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return err == nil, err
	}
	q := db.Collection(queueName)
	return c.persist(vetoed, func() (string, error) { return enqueue(ctx, q, e, c.env.Clock.Now()) }, func() error {
		_, err := q.DeleteOne(ctx, M{"_id": e["event_id"]})
		return err
	})
}

func (c *Client) persist(vetoed func() (bool, error), put func() (string, error), scrub func() error) (bool, error) {
	if blocked, err := vetoed(); blocked || err != nil {
		return false, err
	}
	result, err := put()
	if err != nil {
		return false, err
	}
	if result == "conflict" {
		c.count(false)
		return false, nil
	}
	if result == "queued" {
		c.count(true)
	}
	// A concurrent erasure can complete between the initial gate and the insert.
	blocked, err := vetoed()
	if blocked {
		err = scrub()
	}
	if err != nil {
		c.warn()
		return false, nil
	} // Already durable. Do not double-count a loss.
	return !blocked, nil
}
