package activity

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

var errDashboardLease = errors.New("Dashboard activity lease lost")

// DayStart is the UTC midnight of at.
func DayStart(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// RangeStart is the first UTC day of a days-long range ending today.
func RangeStart(days int, now time.Time) time.Time {
	return DayStart(now).Add(-time.Duration(days-1) * day)
}

func dashboardPending(now time.Time) bson.D {
	return bson.D{{Key: "dashboardProcessed", Value: nil}, {Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
		{Key: "occurredAt", Value: bson.D{{Key: "$lte", Value: now}}}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}
}

// QueueDashboardActivity marks a channel summary dirty and due now.
func QueueDashboardActivity(ctx context.Context, env *core.Env, channelID string) error {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return err
	}
	now := Millis(env.Clock.Now())
	set := bson.E{Key: "$set", Value: bson.D{{Key: "dirtyAt", Value: now}, {Key: "nextRefreshAt", Value: now}}}
	summaries := db.Collection(CollSummary)
	_, err = summaries.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}},
		bson.D{set, {Key: "$setOnInsert", Value: bson.D{{Key: "leaseUntil", Value: epoch}, {Key: "error", Value: false}}}},
		options.UpdateOne().SetUpsert(true))
	if err != nil && isDuplicate(err) {
		_, err = summaries.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}}, bson.D{set})
	}
	return err
}

// DashboardActivityReady reports whether the projection or a channel summary
// could run now. It is never inferred from counts.
func DashboardActivityReady(ctx context.Context, env *core.Env, now time.Time) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	probe, cancel := withMax(ctx, time.Second)
	defer cancel()
	var state struct {
		LeaseUntil any `bson:"leaseUntil"`
		Active     *struct {
			IDs []string `bson:"ids"`
		} `bson:"active"`
	}
	found := true
	err = db.Collection(CollState).FindOne(probe, bson.D{{Key: "_id", Value: DashboardStateID}},
		options.FindOne().SetProjection(bson.D{{Key: "leaseUntil", Value: 1}, {Key: "active.ids", Value: 1}, {Key: "_id", Value: 0}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		found, err = false, nil
	}
	if err != nil {
		return false, err
	}
	lease, isDate := state.LeaseUntil.(bson.DateTime)
	if !found || (isDate && !lease.Time().After(now)) {
		if state.Active != nil && len(state.Active.IDs) > 0 {
			return true, nil
		}
		if ok, err := Exists(ctx, db.Collection(CollActivity), dashboardPending(now), time.Second); err != nil || ok {
			return ok, err
		}
	}
	return Exists(ctx, db.Collection(CollSummary), bson.D{{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}}, time.Second)
}

// catalogLimit keeps a stalled provider from holding the summary until the
// watchdog fires: publish without streamer emotes instead.
const catalogLimit = 10 * time.Second

func boundedCatalog(ctx context.Context, catalogs CatalogFunc, channelID string) EmoteCatalog {
	c, cancel := context.WithTimeout(ctx, catalogLimit)
	defer cancel()
	result := make(chan EmoteCatalog, 1)
	go func() { result <- catalogs(c, channelID) }()
	select {
	case r := <-result:
		return r
	case <-c.Done():
		return unavailableCatalog()
	}
}

// Dashboard belongs to a single worker loop. Only the projection path mutates
// the cache. Insights read disjoint collections and can run alongside it.
type Dashboard struct {
	env           *core.Env
	db            *mongo.Database
	catalogs      CatalogFunc
	batchCatalogs bool
	settled       bool
	seq           float64
	entries       map[string]*dashboardEntry
	weight        int
	// After a failed multi-channel read, retry channels individually.
	isolateUntil time.Time
}

// NewDashboard binds the worker to its stores. Only the default Twitch source
// may read the shared Valkey catalog ahead of the channel-specific resolver.
func NewDashboard(ctx context.Context, env *core.Env, catalogs CatalogFunc, batchCatalogs bool) (*Dashboard, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return nil, err
	}
	return &Dashboard{env: env, db: db, catalogs: catalogs, batchCatalogs: batchCatalogs, entries: make(map[string]*dashboardEntry)}, nil
}

func (d *Dashboard) now() time.Time { return Millis(d.env.Clock.Now()) }

const (
	dashboardLimit = 500
	summaryLimit   = 100
)

type dashboardPass struct {
	*Dashboard
	at                   time.Time
	checkpoint           dashboardCheckpoint
	rows                 []activityRow
	due                  []summaryHeader
	raw                  map[string]string
	more                 bool
	projected, refreshed int
}

// Pass issues bounded reads together, then validates ownership before using
// their results. Each queue asks for one extra row to distinguish a full batch
// from a backlog without delaying the next ready batch.
func (d *Dashboard) Pass(ctx context.Context) (core.Outcome, error) {
	p := &dashboardPass{Dashboard: d, at: d.now()}
	var insights []string
	var moreInsights bool
	var reads errgroup.Group
	reads.Go(func() error { return p.readState(ctx) })
	reads.Go(func() error { return p.readActivity(ctx, nil, dashboardLimit) })
	reads.Go(func() error { return p.readDue(ctx, p.at, summaryLimit) })
	reads.Go(func() error {
		var err error
		insights, moreInsights, err = scanDueInsights(ctx, d.db, p.at, maxInsightBatch)
		return err
	})
	// Predictions only save a round trip. The MongoDB scan determines eligibility.
	if ids := d.predict(p.at); len(ids) > 0 {
		reads.Go(func() error { p.raw = d.readCatalogs(ctx, ids); return nil })
	}
	if err := reads.Wait(); err != nil {
		return core.Outcome{}, err
	}
	var jobs errgroup.Group
	var refreshed int
	if len(insights) > 0 {
		jobs.Go(func() error {
			var err error
			refreshed, moreInsights, err = refreshDueInsightsBatch(ctx, d.env, d.db, p.at, insights, moreInsights)
			return err
		})
	}
	err := p.run(ctx, dashboardLimit)
	if err != nil {
		d.reset()
	}
	if err = errors.Join(err, jobs.Wait()); err != nil {
		return core.Outcome{}, err
	}
	// Recheck promptly if provider work crossed a poll interval.
	events := p.projected + p.refreshed + refreshed
	ready := p.more || moreInsights || (events > 0 && d.now().Sub(p.at) >= time.Second)
	return core.Outcome{Events: events, Ready: ready}, nil
}

func (d *Dashboard) reset() {
	clear(d.entries)
	d.weight = 0
	d.settled = false
}

func (p *dashboardPass) run(ctx context.Context, limit int) error {
	st := p.checkpoint
	stable := p.settled && st.Seq == p.seq
	replay := st.Active != nil && len(st.Active.IDs) > 0
	if !stable || replay {
		p.reset()
	}
	if st.LeaseUntil.After(p.at) {
		// Summary leases are independent. Refresh the oldest due channel
		// without trusting or retaining ranks from a partial projection.
		p.reset()
		p.more = false
		if p.catalogs == nil || len(p.due) == 0 {
			return nil
		}
		p.more = len(p.due) > 1
		p.due = p.due[:1]
		p.fillCatalogs(ctx, nil)
		err := p.rebuild(ctx, []string{p.due[0].ID}, true)
		p.reset()
		return err
	}
	if replay {
		// IDs in the checkpoint remain authoritative even after the processed
		// flags were written. Replay never applies an in-memory delta.
		if err := p.readActivity(ctx, st.Active.IDs, limit); err != nil {
			return err
		}
	} else if !stable && len(p.rows) > 0 {
		// The pending cursor could predate a concurrent commit seen by the
		// checkpoint cursor. Re-read after observing its sequence number.
		if err := p.readActivity(ctx, nil, limit); err != nil {
			return err
		}
	}
	p.seq, p.settled = st.Seq, true
	if len(p.rows) > 0 || replay {
		return p.project(ctx, limit)
	}
	if p.catalogs == nil || len(p.due) == 0 {
		return nil
	}
	p.fillCatalogs(ctx, nil)
	cold, err := p.publishWarm(ctx, p.at, nil)
	if err != nil {
		return err
	}
	return p.rebuild(ctx, cold, false)
}

// ProjectDashboardActivityBatch retains the projection-only entry point.
func ProjectDashboardActivityBatch(ctx context.Context, env *core.Env, limit int) (int, error) {
	d, err := NewDashboard(ctx, env, nil, false)
	if err != nil {
		return 0, err
	}
	p := &dashboardPass{Dashboard: d, at: d.now()}
	if err := p.readState(ctx); err != nil {
		return 0, err
	}
	p.seq, p.settled = p.checkpoint.Seq, true
	limit = max(1, min(dashboardLimit, limit))
	if err := p.readActivity(ctx, nil, limit); err != nil {
		return 0, err
	}
	err = p.run(ctx, limit)
	return p.projected, err
}

// RefreshDashboardActivityOnce retains the single-summary entry point.
func RefreshDashboardActivityOnce(ctx context.Context, env *core.Env, catalogs CatalogFunc) (bool, error) {
	d, err := NewDashboard(ctx, env, catalogs, false)
	if err != nil {
		return false, err
	}
	p := &dashboardPass{Dashboard: d, at: d.now()}
	if err := p.readDue(ctx, p.at, 1); err != nil {
		return false, err
	}
	if len(p.due) == 0 {
		return false, nil
	}
	err = p.rebuild(ctx, []string{p.due[0].ID}, true)
	return p.refreshed > 0, err
}
