package domain

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	drainRows  = 100     // ready deliveries in the first page of a drain
	drainAhead = 3       // times that many in the pages loaded behind it
	drainPages = 10      // then report back to the supervisor
	drainBytes = 4 << 20 // journal documents decoded ahead of their handler
)

// readyRow is a delivery that Mongo confirmed as current, with its event.
type readyRow struct {
	item   *queueItem
	event  *Event // nil when the journal no longer holds it
	unread bool   // or when it didn't fit in the page
}

type readyPage struct {
	rows        []readyRow
	read, stale int
	err         error
}

// readyFeed loads the next page while the current one is still in progress.
// It never leases anything: rows are claimed one by one, right before their
// handler, so a slow one can't spend the lease of the next.
type readyFeed struct {
	s      *Store
	d      Definition
	ctx    context.Context
	cancel context.CancelFunc
	seen   map[string]bool // only touched by the load in progress
	ahead  chan *readyPage
	loaded *readyPage
}

func (f *readyFeed) prefetch(queued int) {
	if f.ahead == nil && f.loaded == nil {
		f.ahead = make(chan *readyPage, 1)
		go func(out chan<- *readyPage) { out <- f.load(queued) }(f.ahead)
	}
}

// first returns the first row of the next page if it has arrived.
func (f *readyFeed) first() *readyRow {
	if f.ahead != nil {
		select {
		case f.loaded = <-f.ahead:
			f.ahead = nil
		default:
		}
	}
	if f.loaded == nil || len(f.loaded.rows) == 0 {
		return nil
	}
	return &f.loaded.rows[0]
}

func (f *readyFeed) next() *readyPage {
	if f.ahead != nil {
		f.loaded, f.ahead = <-f.ahead, nil
	}
	page := f.loaded
	f.loaded = nil
	if page == nil {
		page = f.load(0)
	}
	return page
}

func (f *readyFeed) close() {
	f.cancel()
	if f.ahead != nil {
		<-f.ahead
	}
}

// load reads past the rows that are still queued from the current page.
func (f *readyFeed) load(queued int) *readyPage {
	page := &readyPage{}
	s := f.s
	limit := min(s.Batch, drainRows)
	if len(f.seen) > 0 {
		limit *= drainAhead
	}
	fresh, err := s.queue.ready(f.ctx, f.d.ID, s.env.Clock.Now(), queued+limit, f.seen)
	if err != nil {
		page.err = err
		return page
	}
	for _, item := range fresh {
		f.seen[item.field] = true
	}
	page.read = len(fresh)
	if len(fresh) == 0 {
		return page
	}
	var events map[bson.ObjectID]*Event
	var all bool
	var readErr error
	done := make(chan struct{})
	ids := make([]bson.ObjectID, len(fresh))
	for i, item := range fresh {
		ids[i] = item.d.EventID
	}
	go func() {
		defer close(done)
		events, all, readErr = s.events(f.ctx, ids)
	}()
	current, err := s.currentRows(f.ctx, fresh)
	<-done
	if page.err = errors.Join(err, readErr); page.err != nil {
		return page
	}
	page.stale = page.read - len(current)
	page.rows = make([]readyRow, len(current))
	for i, item := range current {
		e := events[item.d.EventID]
		page.rows[i] = readyRow{item: item, event: e, unread: e == nil && !all}
	}
	return page
}

// events loads journal bodies, all of them unless they exceed the budget.
func (s *Store) events(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]*Event, bool, error) {
	cur, err := s.journal.Find(ctx, bson.M{"_id": bson.M{"$in": ids}}, options.Find().SetHint(idIndex).SetLimit(int64(len(ids))).SetBatchSize(int32(len(ids))))
	if err != nil {
		return nil, false, err
	}
	defer cur.Close(ctx)
	events := make(map[bson.ObjectID]*Event, len(ids))
	size := 0
	for cur.Next(ctx) {
		if size += len(cur.Current); size > drainBytes && len(events) > 0 {
			return events, false, nil
		}
		e := new(Event)
		if err = e.UnmarshalBSON(cur.Current); err != nil {
			return nil, false, err
		}
		events[e.ID] = e
	}
	return events, true, cur.Err()
}

func (s *Store) drainQueued(stop context.Context, d Definition, rt Runtime) (DrainResult, error) {
	var result DrainResult
	ctx, cancel := context.WithCancel(stop)
	feed := &readyFeed{s: s, d: d, ctx: ctx, cancel: cancel, seen: map[string]bool{}}
	defer feed.close()
	// The row after the current one may hold a claim that came with the
	// current one's completion. Give it back if its turn never comes.
	var waiting *queueItem
	defer func() {
		if waiting != nil {
			s.release(withQueueItem(stop, waiting))
		}
	}()
	for pages := 1; ; pages++ {
		page := feed.next()
		if page.err != nil {
			return result, page.err
		}
		if page.read == 0 {
			return result, nil
		}
		result.Ready += page.read
		result.AlreadyComplete += page.stale
		last := pages >= drainPages && result.Ready >= s.Batch
		for i, row := range page.rows {
			if stop.Err() != nil {
				return result, nil
			}
			left := len(page.rows) - i - 1
			if !last && left <= drainRows/2 {
				feed.prefetch(left + 1)
			}
			var next *readyRow
			if left > 0 {
				next = &page.rows[i+1]
			} else if !last {
				next = feed.first()
			}
			waiting = nil
			if next != nil && next.event != nil {
				waiting = next.item
				row.item.follow = s.claimNext(stop, d, next.item, next.event)
			}
			status, err := s.deliver(withQueueItem(stop, row.item), d, rt, row)
			row.item.follow = nil
			if err != nil {
				return result, err
			}
			result.add(status)
		}
		if last {
			return result, nil
		}
	}
}

func (s *Store) deliver(stop context.Context, d Definition, rt Runtime, row readyRow) (string, error) {
	e := row.event
	if row.unread {
		raw, err := s.journal.FindOne(stop, bson.M{"_id": row.item.d.EventID}).Raw()
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return "", err
		}
		if err == nil {
			e = new(Event)
			if err = e.UnmarshalBSON(raw); err != nil {
				return "", err
			}
		}
	}
	if e != nil {
		return s.process(stop, d, rt, *e)
	}
	now := s.env.Clock.Now()
	write, cancel := finishWrite(stop)
	defer cancel()
	pinned := row.item.d
	ok, err := s.update(write, guard{id: pinned.ID, now: now, exact: &pinned}, deadResult("journal_missing", "Journal event expired or was removed before delivery", now), false)
	if err != nil {
		return "", err
	}
	if !ok {
		return "deferred", nil
	}
	return "dead", nil
}
