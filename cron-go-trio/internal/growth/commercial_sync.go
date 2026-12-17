package growth

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/core"
)

var sources = []string{"polar", "usage"}

type lane struct {
	state
	marked time.Time
	seen   map[string]bool
	order  []string
}

func (l *lane) remember(id string) {
	if l.seen[id] {
		return
	}
	l.seen[id] = true
	l.order = append(l.order, id)
	if len(l.order) > 200000 {
		l.forget(l.order[0])
	}
}

func (l *lane) forget(through string) {
	for len(l.order) > 0 && l.order[0] <= through {
		delete(l.seen, l.order[0])
		l.order[0] = ""
		l.order = l.order[1:]
	}
}

type commercialSync struct {
	store    store
	key      string
	started  time.Time
	stopping context.Context
	now      func() time.Time
	log      core.Logger
	deliver  sender
	lanes    map[string]*lane
	failures int
	clean    bool
	// Probe reads a snapshot because the loop may time out a health call.
	mu      sync.Mutex
	cursors map[string]string
	seen    int
}
type scan struct {
	*commercialSync
	ctx              context.Context
	deadline         time.Time
	requests, events int
	more             bool
	stop, code       string
}
type item struct {
	id, kind, body, skip string
	resolved             bool
}

func (p *scan) ready() bool {
	return p.stop == "" && p.stopping.Err() == nil && p.requests < 30 && p.now().Before(p.deadline)
}

func (p *scan) project(source string, rows []M, cutoff time.Time) ([]item, error) {
	projections := make([]projection, len(rows))
	keys := map[ownerKey]bool{}
	for i, row := range rows {
		if source == "polar" {
			projections[i] = projectPolar(row, cutoff)
		} else {
			projections[i] = projectUsage(row, cutoff)
		}
		if projections[i].skip == "" {
			keys[projections[i].key] = true
		}
	}
	users, err := p.store.resolve(p.ctx, keys)
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, u := range users {
		if u.id != "" {
			refs[mac(p.key, "creator", u.id)] = true
		}
	}
	vetoed, err := p.store.veto(p.ctx, refs)
	if err != nil {
		return nil, err
	}
	items := make([]item, len(rows))
	for i, pr := range projections {
		u := users[pr.key]
		it := item{id: idString(rows[i]["_id"]), kind: text(pr.draft["type"]), skip: pr.skip}
		if it.skip == "" {
			switch {
			case u.id == "":
				it.skip = "unowned"
			case vetoed[mac(p.key, "creator", u.id)]:
				it.skip = "vetoed"
			default:
				it.body, err = pr.finalize(p.key, u)
				if err != nil {
					it.skip = "invalid"
					p.log.Warn("[growth] growth commercial event invalid", core.Fields{"type": it.kind})
				}
			}
		}
		items[i] = it
	}
	return items, nil
}

func (p *scan) send(batch []*item, counts totals) {
	if !p.ready() {
		if p.stop == "" {
			p.stop = "budget"
		}
		return
	}
	bodies := make([]string, len(batch))
	for i, it := range batch {
		bodies[i] = it.body
	}
	p.requests++
	res := p.deliver(p.ctx, bodies)
	switch res.kind {
	case "ok":
		p.events += res.accepted + res.duplicates
		counts["accepted"] += res.accepted
		counts["deduplicated"] += res.duplicates
		for _, it := range batch {
			it.resolved = true
		}
	case "rejected":
		if len(batch) == 1 {
			batch[0].resolved = true
			counts["rejected"]++
			p.log.Warn("[growth] growth commercial event refused", core.Fields{"type": batch[0].kind, "status": res.status})
			return
		}
		mid := (len(batch) + 1) / 2
		p.send(batch[:mid], counts)
		if p.stop == "" {
			p.send(batch[mid:], counts)
		}
	default:
		p.stop, p.code = res.kind, res.code
	}
}

// Only count skips in the contiguous prefix. A transient failure leaves the
// unresolved suffix eligible for the next pass, even across a process restart.
func (p *scan) deliverItems(items []item, counts totals) int {
	var pending []*item
	for i := range items {
		if items[i].skip == "" {
			pending = append(pending, &items[i])
		}
	}
	for _, batch := range chunks(pending, func(i *item) string { return i.body }) {
		p.send(batch, counts)
		if p.stop != "" {
			break
		}
	}
	for i, it := range items {
		if it.skip != "" {
			counts["skip_"+it.skip]++
		} else if !it.resolved {
			return i
		}
	}
	return len(items)
}

func (p *scan) persist(source, name string, cursor *string, to string, counts totals) error {
	if to <= *cursor {
		if len(counts) > 0 {
			return p.store.note(p.ctx, source, counts, nil)
		}
		return nil
	}
	moved, err := p.store.advance(p.ctx, source, name, *cursor, to, counts)
	if err != nil {
		return err
	}
	if !moved {
		delete(p.lanes, source)
		p.stop, p.code = "race", "cursor_race"
	} else {
		*cursor = to
	}
	return nil
}

func (p *scan) main(source string, l *lane) (time.Time, error) {
	before := idAt(p.now().Add(-time.Minute))
	mark := oid(before).Timestamp()
	if l.Cursor >= before {
		return mark, nil
	}
	if !p.ready() {
		return time.Time{}, nil
	}
	rows, err := p.store.read(p.ctx, source, l.Cursor, before, false, nil)
	if err != nil || len(rows) == 0 {
		return mark, err
	}
	items, err := p.project(source, rows, l.Cutoff)
	if err != nil {
		return time.Time{}, err
	}
	counts := totals{}
	resolved := p.deliverItems(items, counts)
	to := l.Cursor
	for _, it := range items[:resolved] {
		l.remember(it.id)
		to = it.id
	}
	if err = p.persist(source, "cursor", &l.Cursor, to, counts); err != nil {
		return time.Time{}, err
	}
	if resolved < len(items) || len(rows) >= pageSize {
		mark = oid(to).Timestamp()
	}
	if p.stop == "" && resolved == len(items) && len(rows) >= pageSize {
		p.more = true
	}
	return mark, nil
}

func (p *scan) trail(source string, l *lane) error {
	before := min(l.Cursor, idAt(p.now().Add(-6*time.Minute)))
	if l.Trail >= before || !p.ready() {
		return nil
	}
	heads, err := p.store.read(p.ctx, source, l.Trail, before, true, nil)
	if err != nil {
		return err
	}
	var unseen []string
	for _, head := range heads {
		id := idString(head["_id"])
		if !l.seen[id] {
			unseen = append(unseen, id)
		}
	}
	counts := totals{}
	unresolved := map[string]bool{}
	if len(unseen) > 0 {
		rows, err := p.store.read(p.ctx, source, l.Trail, before, false, unseen)
		if err != nil {
			return err
		}
		items, err := p.project(source, rows, l.Cutoff)
		if err != nil {
			return err
		}
		n := p.deliverItems(items, counts)
		for _, item := range items[n:] {
			unresolved[item.id] = true
		}
	}
	// Vanished rows expired between reads. Never cross an unresolved row.
	to := l.Trail
	for _, head := range heads {
		id := idString(head["_id"])
		if unresolved[id] {
			break
		}
		to = id
	}
	if len(unresolved) == 0 {
		if len(heads) < pageSize {
			to = before
		} else {
			p.more = true
		}
	}
	if err = p.persist(source, "trail", &l.Trail, to, counts); err != nil {
		return err
	}
	if p.stop != "race" {
		l.forget(to)
	}
	return nil
}

func (p *scan) run() error {
	marks := map[string]time.Time{}
	for _, source := range sources {
		if p.stop != "" || p.stopping.Err() != nil {
			break
		}
		l := p.lanes[source]
		if l == nil {
			s, err := p.store.open(p.ctx, source, p.started)
			if err != nil {
				return err
			}
			if !lowerHex(s.Cursor, 24) || !lowerHex(s.Trail, 24) || s.Trail > s.Cursor || s.Cutoff.IsZero() {
				return errors.New("invalid commercial cursor")
			}
			l = &lane{state: s, seen: map[string]bool{}}
			p.lanes[source] = l
		}
		through, err := p.main(source, l)
		if err != nil {
			return err
		}
		if p.stop != "" {
			break
		}
		if err = p.trail(source, l); err != nil {
			return err
		}
		if !through.IsZero() && (p.stop == "" || p.stop == "budget") {
			marks[source] = through
		}
	}
	if p.stop == "budget" {
		p.stop = ""
		p.more = true
	}
	at := p.now()
	for _, source := range sources {
		through, ok := marks[source]
		if !ok {
			continue
		}
		l := p.lanes[source]
		if !l.marked.IsZero() && at.Sub(l.marked) < 30*time.Second {
			continue
		}
		l.marked = at
		if p.store.scanned(p.ctx, source, at, through) != nil {
			p.log.Warn("[growth] growth commercial scan mark failed", core.Fields{"source": source})
		}
	}
	if p.stop != "" {
		if p.stop != "race" {
			p.failures++
		}
		p.clean = false
		for _, source := range sources {
			_ = p.store.note(p.ctx, source, nil, M{"failures": p.failures, "last_error": p.code, "halted": p.stop == "halt"})
		}
		p.log.Warn("[growth] growth commercial pass stopped", core.Fields{"reason": p.stop, "code": p.code, "requests": p.requests})
	} else {
		if p.requests >= 30 || !p.now().Before(p.deadline) {
			p.more = true
		}
		if p.requests > 0 && !p.clean {
			for _, source := range sources {
				if err := p.store.note(p.ctx, source, nil, M{"failures": 0, "last_error": nil, "halted": false, "last_ok_at": p.now()}); err != nil {
					return err
				}
			}
			p.failures = 0
			p.clean = true
		}
	}
	return nil
}

func (s *commercialSync) pass(ctx context.Context) (core.Outcome, bool, error) {
	p := scan{commercialSync: s, ctx: ctx, deadline: s.now().Add(12 * time.Second)}
	err := p.run()
	s.mu.Lock()
	s.cursors = map[string]string{}
	s.seen = 0
	for name, l := range s.lanes {
		s.cursors[name] = l.Cursor
		s.seen += len(l.seen)
	}
	s.mu.Unlock()
	if err != nil {
		return core.Outcome{}, false, errors.New("growth commercial storage operation failed")
	}
	return core.Outcome{Events: p.events, Failed: p.stop != "", Ready: p.more}, p.stop == "halt", nil
}

func commercialDelay(o *core.Outcome, halted bool, failures int) time.Duration {
	switch {
	case o == nil:
		return 5 * time.Second
	case halted:
		return 5 * time.Minute
	case o.Failed:
		return min(5*time.Minute, 5*time.Second<<min(6, max(0, failures-1)))
	case o.Ready:
		return 0
	default:
		return 10 * time.Second
	}
}

func Commercial(stopping context.Context, env *core.Env) (core.Runtime, error) {
	token, key, err := credentials(env.Vars, true)
	if err != nil {
		return core.Runtime{}, err
	}
	if token == "" {
		return inactive(), nil
	}
	start := env.Clock.Now().Truncate(time.Millisecond)
	db, err := env.Mongo.Database(stopping, "growth-commercial")
	if err != nil {
		return core.Runtime{}, err
	}
	m := &commercialDB{db: db, now: env.Clock.Now, cache: map[ownerKey]cachedOwner{}}
	s := commercialSync{store: m, key: key, started: start, stopping: stopping, now: env.Clock.Now, log: env.Log, deliver: provider(env.HTTP, token, true), lanes: map[string]*lane{}}
	h := heartbeat{env: env}
	var halted bool
	return core.Runtime{
		Pass: func(ctx context.Context) (core.Outcome, error) {
			h.beat(ctx, db, false)
			result, stop, err := s.pass(ctx)
			halted = stop
			return result, err
		},
		Delay: func(o *core.Outcome) time.Duration { return commercialDelay(o, halted, s.failures) },
		Health: func(ctx context.Context) (core.Health, error) {
			s.mu.Lock()
			cursors, seen := s.cursors, s.seen
			s.mu.Unlock()
			return m.health(ctx, cursors, seen)
		},
	}, nil
}
