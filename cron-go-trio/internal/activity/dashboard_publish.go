package activity

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

type publication struct {
	entry    *dashboardEntry
	previous summaryHeader
	changed  bool
	payload  bson.D
}

// Warm publication is a single guarded update. It cannot overwrite a
// concurrent writer, a new refresh request, or an active summary lease.
func (p *dashboardPass) prepare(id string, at time.Time, owner string, deltas []*dailyChange) (publication, bool) {
	e := p.entries[id]
	if !e.usable(at) {
		return publication{}, false
	}
	previous, raw := e.summaryHeader, e.raw
	catalog, ok := p.catalogAt(e, at)
	if !ok {
		return publication{}, false
	}
	for _, change := range deltas {
		if !change.day.Equal(DayStart(at)) || !change.expiresAt.After(at) {
			return publication{}, false
		}
	}
	for _, change := range deltas {
		e.ranks.addToday(change)
	}
	var payload bson.D
	if len(deltas) > 0 || e.pending || e.raw != raw || e.status != catalog.Status {
		payload = e.ranks.payload(at, catalog, false, false)
	}
	if len(deltas) > 0 {
		e.Dirty = at
	}
	e.status, e.pending = catalog.Status, false
	e.Updated, e.Owner = at, owner
	return publication{entry: e, previous: previous, changed: len(deltas) > 0, payload: payload}, true
}

func (w publication) update(at time.Time) (bson.M, bson.M) {
	old, e := w.previous, w.entry
	filter := bson.M{"_id": old.ID, "owner": old.Owner, "dirtyAt": old.Dirty, "updatedAt": old.Updated, "error": false, "leaseUntil": bson.M{"$lte": at}}
	set := bson.M{"owner": e.Owner, "updatedAt": at, "nextRefreshAt": at.Add(time.Minute)}
	if !w.changed {
		filter["nextRefreshAt"] = bson.M{"$lte": at}
	} else {
		set["dirtyAt"] = at
	}
	if w.payload != nil {
		set["payload"] = w.payload
	} else {
		set["payload.7.to"] = at
		set["payload.30.to"] = at
	}
	return filter, bson.M{"$set": set}
}

// Coalesce only identical freshness updates. All other publications still
// share a single unordered bulk command with a separate guard per channel.
func writePublications(ctx context.Context, col *mongo.Collection, at time.Time, items []publication) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	first := items[0]
	if len(items) == 1 {
		f, u := first.update(at)
		res, err := col.UpdateOne(ctx, f, u)
		if err != nil {
			return 0, err
		}
		return res.MatchedCount, nil
	}
	if first.payload == nil {
		ids := make([]string, 0, len(items))
		for _, w := range items {
			h := w.previous
			if w.payload != nil || h.Owner != first.previous.Owner || !h.Dirty.Equal(first.previous.Dirty) || !h.Updated.Equal(first.previous.Updated) {
				break
			}
			ids = append(ids, h.ID)
		}
		if len(ids) == len(items) {
			f, u := first.update(at)
			f["_id"] = bson.M{"$in": ids}
			res, err := col.UpdateMany(ctx, f, u)
			if err != nil {
				return 0, err
			}
			return res.MatchedCount, nil
		}
	}
	models := make([]mongo.WriteModel, len(items))
	for i, w := range items {
		f, u := w.update(at)
		models[i] = mongo.NewUpdateOneModel().SetFilter(f).SetUpdate(u)
	}
	res, err := col.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	if err != nil {
		return 0, err
	}
	return res.MatchedCount, nil
}

func (p *dashboardPass) publishWarm(ctx context.Context, at time.Time, changes map[string][]*dailyChange) ([]string, error) {
	var cold []string
	warm := make([]publication, 0, len(changes)+len(p.due))
	owner := doc.NewUUID()
	unqueued := make(map[string][]*dailyChange)
	for _, h := range p.due {
		if changes[h.ID] != nil {
			continue
		}
		e := p.entries[h.ID]
		if e != nil && !h.Error && h.Owner == e.Owner && h.Dirty.Equal(e.Dirty) && h.Updated.Equal(e.Updated) {
			if w, ok := p.prepare(h.ID, at, owner, nil); ok {
				warm = append(warm, w)
				continue
			}
		}
		p.forget(h.ID)
		cold = append(cold, h.ID)
	}
	for id, delta := range changes {
		if len(warm) < summaryLimit {
			if w, ok := p.prepare(id, at, owner, delta); ok {
				warm = append(warm, w)
				continue
			}
		}
		p.forget(id)
		cold = append(cold, id)
		unqueued[id] = delta
	}
	matched, err := writePublications(ctx, p.db.Collection(CollSummary), at, warm)
	if err != nil {
		return nil, err
	}
	if matched != int64(len(warm)) {
		// A bulk result doesn't identify which guards failed. Invalidate the
		// whole attempted set and durably requeue every touched channel before
		// allowing the projection checkpoint to clear.
		for _, w := range warm {
			p.forget(w.entry.ID)
		}
		p.more = true
		unqueued = changes
	} else {
		p.refreshed += len(warm)
		for _, w := range warm {
			p.remember(w.entry)
		}
	}
	if err := p.queueChanges(ctx, at, unqueued); err != nil {
		return nil, err
	}
	return cold, nil
}

// During replay or backlog processing only the oldest due channel is
// rebuilt. An indexed, descending limit-one read covers both time windows.
func (p *dashboardPass) latestPending(ctx context.Context, id string, at time.Time) (time.Time, error) {
	c, cancel := withMax(ctx, 1500*time.Millisecond)
	defer cancel()
	filter := bson.M{"channelID": id, "dashboardProcessed": nil, "kind": bson.M{"$in": []string{"command", "message"}},
		"occurredAt": bson.M{"$gte": RangeStart(30, at), "$lte": at}, "expiresAt": bson.M{"$gt": at}}
	var row struct {
		At time.Time `bson:"occurredAt"`
	}
	err := p.db.Collection(CollActivity).FindOne(c, filter, options.FindOne().SetProjection(bson.M{"occurredAt": 1, "_id": 0}).SetSort(bson.D{{Key: "occurredAt", Value: -1}})).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return time.Time{}, nil
	}
	return row.At, err
}

// Cold builds claim summaries before reading dailies or calling Twitch.
// Never hold the projection lease across provider calls.
func (p *dashboardPass) rebuild(ctx context.Context, ids []string, checkPending bool) (err error) {
	if len(ids) == 0 {
		return nil
	}
	limit := summaryLimit
	if checkPending || p.now().Before(p.isolateUntil) {
		limit = 1
	}
	if len(ids) > limit {
		ids = ids[:limit]
		p.more = true
	}
	at, owner := p.now(), doc.NewUUID()
	// Only lease the provider misses we can serve. Cached channels behind
	// them remain eligible in the same pass.
	type build struct {
		entry   *dashboardEntry
		catalog EmoteCatalog
	}
	plans := make(map[string]build, len(ids))
	misses := 0
	selected := make([]string, 0, len(ids))
	for _, id := range ids {
		e := &dashboardEntry{summaryHeader: summaryHeader{ID: id}}
		cat, ok := p.catalogAt(e, at)
		if !ok {
			if misses >= 8 {
				p.more = true
				continue
			}
			misses++
			e.raw = ""
			e.catalog = cachedCatalog{}
		}
		plans[id] = build{e, cat}
		selected = append(selected, id)
	}
	ids = selected
	col := p.db.Collection(CollSummary)
	claim := bson.M{"_id": bson.M{"$in": ids}, "nextRefreshAt": bson.M{"$lte": at}, "leaseUntil": bson.M{"$lte": at}}
	res, err := col.UpdateMany(ctx, claim, bson.M{"$set": bson.M{"owner": owner, "leaseUntil": at.Add(projectionLease)}})
	if err != nil || res.MatchedCount == 0 {
		return err
	}
	held := bson.M{"_id": bson.M{"$in": ids}, "owner": owner, "leaseUntil": bson.M{"$gt": at}}
	released := false
	var attempted []string
	defer func() {
		if released {
			return
		}
		c, cancel := withMax(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		held["leaseUntil"] = bson.M{"$gt": p.now()}
		if err != nil && len(attempted) > 0 && ctx.Err() == nil {
			// A skipped provider never inherits another channel's error.
			failed := bson.M{"_id": bson.M{"$in": attempted}, "owner": owner, "leaseUntil": held["leaseUntil"]}
			_, _ = col.UpdateMany(c, failed, bson.M{"$set": bson.M{"leaseUntil": epoch, "error": true, "nextRefreshAt": p.now().Add(30 * time.Second)}})
		}
		_, _ = col.UpdateMany(c, held, bson.M{"$set": bson.M{"leaseUntil": epoch}})
	}()
	cur, err := col.Find(ctx, held, options.Find().SetProjection(summaryProjection).SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}))
	if err != nil {
		return err
	}
	var headers []summaryHeader
	if err = cur.All(ctx, &headers); err != nil {
		return err
	}
	// Limit the total provider budget even if an individual lookup hangs.
	budget, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	builds := make([]build, 0, len(headers))
	selected = make([]string, 0, len(headers))
	for _, h := range headers {
		b := plans[h.ID]
		b.entry.summaryHeader = h
		if b.catalog.Status == "" {
			if budget.Err() != nil {
				p.more = true
				continue
			}
			b.catalog = boundedCatalog(budget, p.catalogs, h.ID)
			if budget.Err() != nil {
				p.more = true
				continue
			}
		}
		builds = append(builds, b)
		selected = append(selected, h.ID)
	}
	if len(builds) == 0 {
		return nil
	}
	var ranks map[string]*dashboardRanks
	attempted = selected
	var last time.Time
	var g errgroup.Group
	g.Go(func() error {
		var e error
		ranks, e = loadDashboardRanks(ctx, p.db, selected, at)
		if len(selected) == 1 && errors.Is(e, errRankLimit) {
			ranks, e = streamDashboardRanks(ctx, p.db, selected[0], at, builds[0].catalog)
		}
		return e
	})
	if checkPending {
		g.Go(func() error { var e error; last, e = p.latestPending(ctx, selected[0], at); return e })
	}
	if err = g.Wait(); err != nil {
		if len(selected) > 1 && ctx.Err() == nil {
			// A single malformed row, timeout, or reader limit must not
			// mark every neighbor stale or retry the same group forever.
			p.isolateUntil = p.now().Add(time.Minute)
			attempted = nil
			p.more = true
			return nil
		}
		return err
	}
	models := make([]mongo.WriteModel, 0, len(builds))
	beforeWrite := p.now()
	for _, b := range builds {
		e := b.entry
		e.ranks = ranks[e.ID]
		e.Updated, e.status, e.pending, e.Error = at, b.catalog.Status, !last.IsZero(), false
		payload := e.ranks.payload(at, b.catalog, !last.Before(RangeStart(7, at)), e.pending)
		filter := bson.M{"_id": e.ID, "owner": owner, "leaseUntil": bson.M{"$gt": beforeWrite}}
		if !e.Dirty.IsZero() {
			filter["dirtyAt"] = e.Dirty
		} else {
			filter["dirtyAt"] = nil
		}
		set := bson.M{"updatedAt": at, "leaseUntil": epoch, "error": false, "payload": payload, "nextRefreshAt": at.Add(time.Minute)}
		if e.Dirty.After(at) {
			set["nextRefreshAt"] = e.Dirty
			p.more = true
		}
		models = append(models, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(bson.M{"$set": set}))
	}
	result, err := col.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	if err != nil {
		return err
	}
	p.refreshed += int(result.MatchedCount)
	if result.MatchedCount != int64(len(models)) {
		p.more = true
		for _, id := range selected {
			p.forget(id)
		}
		return nil
	}
	released = result.MatchedCount == res.MatchedCount
	for _, b := range builds {
		p.remember(b.entry)
	}
	return nil
}
