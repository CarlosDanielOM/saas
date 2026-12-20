package goals

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Poll is the authoritative interval. Deadlines and wakeups only shorten it.
const Poll = 5 * time.Second

// chunk bounds one batch when there are too many channels for a proof.
const chunk = 200

// Pass settles every goal channel. After an authoritative scan it keeps the
// proof in model.go, so an unchanged poll is one aggregate.
type Pass struct {
	env     *core.Env
	s       *store
	stop    context.Context
	deliver Deliver
	m       *model
	ready   bool
	next    time.Time
	watched atomic.Pointer[map[string]bool]
}

// New initializes the contribution indexes once. A pass finishes the
// in-flight channel on shutdown.
func New(stop context.Context, env *core.Env, deliver Deliver) (*Pass, error) {
	db, err := env.Mongo.Database(stop, "goals-completion")
	if err != nil {
		return nil, err
	}
	_, err = db.Collection("goal_contributions").Indexes().CreateMany(stop, []mongo.IndexModel{
		{Keys: bson.D{{Key: "channel", Value: 1}, {Key: "goal", Value: 1}, {Key: "occurredAt", Value: 1}}},
		{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	})
	if err != nil {
		return nil, err
	}
	return &Pass{env: env, s: open(db, env), stop: stop, deliver: deliver}, nil
}

func NewPass(stop context.Context, env *core.Env, deliver Deliver) (func(context.Context) (core.Outcome, error), error) {
	p, err := New(stop, env, deliver)
	if err != nil {
		return nil, err
	}
	return p.Run, nil
}

// Next is the wait before the next pass: none while older months remain,
// else the poll interval or the earliest deadline.
func (p *Pass) Next() time.Duration {
	if p.ready {
		return 0
	}
	return max(0, p.next.Sub(p.env.Clock.Now()))
}

// Refresh evaluates one notified channel without moving the next full poll.
// Read the configuration before computing exact totals. The regular poll
// will see the same changes and respect any already claimed outcomes.
func (p *Pass) Refresh(ctx context.Context, id string) (core.Outcome, error) {
	if p.stop.Err() != nil {
		return core.Outcome{}, nil
	}
	if id == "" || p.Next() == 0 || p.m == nil {
		return p.Run(ctx)
	}
	now := p.env.Clock.Now().UnixMilli()
	var c *channel
	err := p.s.load(ctx, p.stop, bson.M{"_id": id}, 2, func(raw bson.Raw) { c, _ = decode(raw) })
	if err != nil {
		return core.Outcome{}, err
	}
	if p.stop.Err() != nil {
		return core.Outcome{}, nil
	}
	if rev, ok := p.m.revisions[id]; c == nil || !ok || rev != c.st.Revision {
		return p.Run(ctx)
	}
	out := p.evaluate(ctx, []*channel{c}, exact, now)
	out.Ready = p.ready
	return out, nil
}

func exact(*channel) (map[string]*summary, bool) { return nil, false }

// Watches reports whether a channel had an active configuration at the
// last authoritative read. Safe for concurrent use.
func (p *Pass) Watches(channel string) bool {
	ids := p.watched.Load()
	return ids != nil && (*ids)[channel]
}

func (p *Pass) Run(ctx context.Context) (core.Outcome, error) {
	p.ready = false
	start := p.env.Clock.Now()
	out, err := p.run(ctx, start.UnixMilli())
	p.next = p.env.Clock.Now().Add(Poll)
	// A deadline crossed during a slow pass is already due.
	if p.m != nil {
		if at := p.m.wake(start.UnixMilli()); at < p.next.UnixMilli() {
			p.next = time.UnixMilli(at)
		}
	}
	out.Ready = p.ready
	return out, err
}

func (p *Pass) run(ctx context.Context, now int64) (core.Outcome, error) {
	m := p.m
	p.m = nil // any early return makes the next pass authoritative
	if m == nil {
		return p.rebuild(ctx, now)
	}
	cfg, rows, err := p.s.probe(ctx, m.filter)
	if err != nil {
		return core.Outcome{}, err
	}
	if cfg != m.cfg {
		return p.rebuild(ctx, now)
	}
	targets := m.targets(now)
	var sc *scan
	if rows != m.rows || now >= m.rescan || m.cool {
		if sc, err = p.s.scan(ctx, now); err != nil {
			return core.Outcome{}, err
		}
		if !m.absorb(sc, now, targets) {
			return p.rebuild(ctx, now)
		}
	}
	if len(targets) == 0 {
		p.m = m
		return core.Outcome{}, nil
	}
	ids := slices.Sorted(maps.Keys(targets))
	chans := make([]*channel, 0, len(ids))
	err = p.s.load(ctx, p.stop, bson.M{"_id": bson.M{"$in": ids}}, len(ids)+1, func(raw bson.Raw) {
		if c, _ := decode(raw); c != nil {
			chans = append(chans, c)
		}
	})
	if err != nil {
		return core.Outcome{}, err
	}
	// A configuration edit between the probe and the targeted load must
	// never authorize a claim against earlier totals using the new revision.
	for _, c := range chans {
		if c.st.Revision != m.revisions[c.id] {
			return p.rebuild(ctx, now)
		}
	}
	// A fresh scan covers every row. Otherwise a cold channel's last scan is
	// still exact, because the probe has just confirmed it.
	fresh := sc.usable()
	out := p.evaluate(ctx, chans, func(c *channel) (map[string]*summary, bool) {
		if fresh != nil {
			return fresh[c.id], true
		}
		if e := m.cold[c.id]; e != nil {
			return e.groups, true
		}
		return nil, false
	}, now)
	if len(chans) == len(ids) && p.stop.Err() == nil && m.update(chans, sc) {
		p.m = m
	}
	return out, nil
}

// rebuild reads every configuration. With at most maxChannels active ones,
// one scan settles them all and becomes the next proof. Beyond that, chunks
// use bounded batched reads and every pass stays authoritative.
func (p *Pass) rebuild(ctx context.Context, now int64) (core.Outcome, error) {
	var out core.Outcome
	var cfg config
	var chans []*channel
	sound := true
	ids := map[string]bool{}
	merge := func(o core.Outcome) {
		out.Events += o.Events
		out.Failed = out.Failed || o.Failed
	}

	err := p.s.load(ctx, p.stop, bson.M{}, maxChannels+maxExcluded+1, func(raw bson.Raw) {
		cfg.add(raw)
		c, active := decode(raw)
		if !active {
			return
		}
		if c == nil {
			sound, out.Failed = false, true
			p.env.Log.Error("Goal evaluation failed", core.Fields{"reason": "invalid channel ID"})
			return
		}
		if len(ids) < maxChannels {
			ids[c.id] = true
		}
		chans = append(chans, c)
		sound = sound && len(chans) <= maxChannels
		if !sound && len(chans) >= chunk {
			merge(p.evaluate(ctx, chans, exact, now))
			chans = nil
		}
	})
	if err != nil || p.stop.Err() != nil {
		return out, err
	}
	p.watched.Store(&ids)
	if !sound {
		merge(p.evaluate(ctx, chans, exact, now))
		return out, nil
	}
	sc, err := p.s.scan(ctx, now)
	if err != nil {
		return out, err
	}
	fresh := sc.usable()
	merge(p.evaluate(ctx, chans, func(c *channel) (map[string]*summary, bool) { return fresh[c.id], fresh != nil }, now))
	if fresh != nil && cfg.invalid == 0 && p.stop.Err() == nil {
		p.m = build(cfg, chans, sc)
	}
	return out, nil
}

func (s *store) load(ctx, stop context.Context, filter bson.M, batch int, each func(bson.Raw)) error {
	cursor, err := s.sets.Find(ctx, filter, options.Find().SetBatchSize(int32(batch)))
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	for stop.Err() == nil && cursor.Next(ctx) {
		each(cursor.Current)
	}
	return cursor.Err()
}
