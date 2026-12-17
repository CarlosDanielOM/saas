package eventsub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type Options struct {
	RequestDelay, MissingGrace        time.Duration
	UnhealthyRatio, UnhealthyMinCount float64
	ShouldContinue                    func(context.Context) (bool, error)
}

type Result struct {
	ActiveChannels             int      `json:"activeChannels"`
	RemoteSubscriptions        int      `json:"remoteSubscriptions"`
	StaleLocalRemoved          int64    `json:"staleLocalRemoved"`
	RemoteSubscriptionsRemoved int      `json:"remoteSubscriptionsRemoved"`
	LocalSubscriptionsSynced   int      `json:"localSubscriptionsSynced"`
	SubscriptionsCreated       int      `json:"subscriptionsCreated"`
	Errors                     []string `json:"errors"`
}

// CircuitError exposes only the counts needed for the worker diagnostic.
type CircuitError struct{ Unhealthy, Total int }

func (e *CircuitError) Error() string {
	return fmt.Sprintf("EventSub reconciliation circuit breaker tripped: %d/%d managed subscriptions are unhealthy", e.Unhealthy, e.Total)
}

type pass struct {
	env              *core.Env
	opts             Options
	tw               helix
	repo             repository
	channels         channels
	result           Result
	awaiting, failed map[string]bool
	local            map[string][]bson.M
	best, healthy    map[string]bson.M
}

func Reconcile(ctx context.Context, env *core.Env, opts Options) (Result, error) {
	if opts.MissingGrace == 0 {
		opts.MissingGrace = 12 * time.Hour
	}
	if opts.UnhealthyMinCount == 0 {
		opts.UnhealthyMinCount = 5
		if opts.UnhealthyRatio == 0 {
			opts.UnhealthyRatio = 0.25
		}
	}
	db, err := env.Mongo.Database(ctx, "EventsubReconciliationWorker")
	if err != nil {
		return Result{}, err
	}
	p := pass{env: env, opts: opts, tw: twitch.New(env), repo: store{db, db.Collection("eventsubs")}}
	err = p.run(ctx)
	return p.result, err
}

func (p *pass) guard(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.opts.ShouldContinue != nil {
		ok, err := p.opts.ShouldContinue(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("EventSub reconciliation cancelled because worker ownership was lost")
		}
	}
	return nil
}

func (p *pass) run(ctx context.Context) error {
	var err error
	p.channels, err = p.repo.active(ctx)
	if err != nil {
		return err
	}
	p.result = Result{ActiveChannels: len(p.channels.ids), Errors: []string{}}
	if err = p.guard(ctx); err != nil {
		return err
	}
	rows, err := p.list(ctx)
	if err != nil {
		return err
	}
	if err = p.breaker(rows); err != nil {
		return err
	}
	rows, err = p.migrate(ctx, rows)
	if err != nil {
		return err
	}
	p.result.RemoteSubscriptions = len(rows)
	if err = p.indexLocal(ctx, rows); err != nil {
		return err
	}
	if err = p.indexRemote(ctx, rows); err != nil {
		return err
	}
	for _, id := range p.channels.ids {
		for _, t := range catalog {
			if err := p.guard(ctx); err != nil {
				return err
			}
			if err := p.sync(ctx, id, t); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pass) breaker(rows []bson.M) error {
	bad, total := 0, 0
	now := p.env.Clock.Now()
	for _, row := range rows {
		if p.channels.names[channel(row)] == "" {
			continue
		}
		kind := doc.String(row, "type")
		if !slices.Contains(legacy, kind) && !slices.ContainsFunc(catalog, func(t template) bool { return t.kind == kind && t.version == row["version"] }) {
			continue
		}
		total++
		if !healthy(row, now) {
			bad++
		}
	}
	if total > 0 && float64(bad) >= max(1, p.opts.UnhealthyMinCount) && float64(bad)/float64(total) > min(1, max(0, p.opts.UnhealthyRatio)) {
		return &CircuitError{Unhealthy: bad, Total: total}
	}
	return nil
}

func (p *pass) indexLocal(ctx context.Context, remote []bson.M) error {
	filter := bson.M{"channelID": bson.M{"$in": p.channels.ids}}
	rows, err := p.repo.find(ctx, filter)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, row := range remote {
		present[doc.String(row, "id")] = true
	}
	p.awaiting = map[string]bool{}
	now := p.env.Clock.Now()
	for _, row := range rows {
		if err := p.guard(ctx); err != nil {
			return err
		}
		id := doc.String(row, "id")
		if present[id] {
			if row["remote_missing_since"] != nil {
				if err := p.repo.set(ctx, bson.M{"id": id}, bson.M{"remote_missing_since": nil}, false); err != nil {
					return err
				}
			}
			continue
		}
		since := doc.Time(row, "remote_missing_since")
		if since.IsZero() || now.Sub(since) < max(time.Minute, p.opts.MissingGrace) {
			if since.IsZero() {
				since = now
			}
			if err := p.repo.set(ctx, bson.M{"id": id}, bson.M{"remote_missing_since": since}, false); err != nil {
				return err
			}
			p.awaiting[rowKey(row)] = true
			continue
		}
		n, err := p.repo.remove(ctx, bson.M{"id": id, "remote_missing_since": row["remote_missing_since"]}, false)
		if err != nil {
			return err
		}
		p.result.StaleLocalRemoved += n
	}
	current, err := p.repo.find(ctx, filter)
	if err != nil {
		return err
	}
	p.local = map[string][]bson.M{}
	p.best = map[string]bson.M{}
	// Retain the best configuration even from a stale row just removed above.
	for _, row := range append(rows, current...) {
		k := rowKey(row)
		p.local[k] = append(p.local[k], row)
		if best := p.best[k]; best == nil || score(row) > score(best) {
			p.best[k] = row
		}
	}
	return nil
}

func expected(id, k string, row bson.M) bool {
	for _, t := range catalog {
		if row["type"] == t.kind && row["version"] == t.version && key(t.kind, t.version, t.condition(id)) == k {
			return true
		}
	}
	return false
}

func (p *pass) indexRemote(ctx context.Context, rows []bson.M) error {
	groups := map[string][]bson.M{}
	var order []string
	for _, row := range rows {
		k := rowKey(row)
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], row)
	}
	p.healthy = map[string]bson.M{}
	p.failed = map[string]bool{}
	for _, k := range order {
		if err := p.guard(ctx); err != nil {
			return err
		}
		group := groups[k]
		id := channel(group[0])
		if p.channels.names[id] == "" || !expected(id, k, group[0]) {
			continue
		}
		now := p.env.Clock.Now()
		for _, row := range group {
			if best := p.healthy[k]; healthy(row, now) && (best == nil || prefer(row, best)) {
				p.healthy[k] = row
			}
		}
		for _, row := range group {
			if row["id"] == p.healthy[k]["id"] {
				continue
			}
			ok, err := p.unsubscribe(ctx, doc.String(row, "id"))
			if err != nil {
				return err
			}
			if !ok {
				p.failed[k] = true
				p.result.Errors = append(p.result.Errors, fmt.Sprintf("Failed to remove duplicate or unhealthy %s subscription %s", row["type"], row["id"]))
			} else {
				p.result.RemoteSubscriptionsRemoved++
			}
		}
	}
	return nil
}

func (p *pass) prune(ctx context.Context, k, keep string) error {
	var ids bson.A
	for _, row := range p.local[k] {
		if keep == "" || doc.String(row, "id") != keep {
			ids = append(ids, row["_id"])
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := p.guard(ctx); err != nil {
		return err
	}
	n, err := p.repo.remove(ctx, bson.M{"_id": bson.M{"$in": ids}}, true)
	if err != nil {
		return err
	}
	p.result.StaleLocalRemoved += n
	delete(p.awaiting, k)
	return nil
}

func (p *pass) sync(ctx context.Context, id string, t template) error {
	k := key(t.kind, t.version, t.condition(id))
	remote := p.healthy[k]
	if t.kind == "channel.raid" {
		allowed, err := p.repo.raid(ctx, id, t.outgoing, remote != nil && p.best[k] != nil)
		if err != nil || !allowed {
			return err
		}
	}
	cfg := bson.M{}
	maps.Copy(cfg, t.config)
	maps.Copy(cfg, config(p.best[k]))
	if remote != nil {
		if err := p.repo.upsert(ctx, payload(remote, id, p.channels.names[id], cfg)); err != nil {
			return err
		}
		if err := p.prune(ctx, k, doc.String(remote, "id")); err != nil {
			return err
		}
		p.result.LocalSubscriptionsSynced++
		return nil
	}
	if p.awaiting[k] || p.failed[k] {
		return nil
	}
	problem, err := p.subscribe(ctx, id, t, cfg, true)
	if err != nil {
		return err
	}
	if problem != "" {
		p.result.Errors = append(p.result.Errors, id+":"+t.kind+": "+problem)
	} else {
		p.result.SubscriptionsCreated++
		if err := p.prune(ctx, k, ""); err != nil {
			return err
		}
	}
	if p.opts.RequestDelay > 0 {
		return p.env.Clock.Sleep(ctx, p.opts.RequestDelay)
	}
	return nil
}
