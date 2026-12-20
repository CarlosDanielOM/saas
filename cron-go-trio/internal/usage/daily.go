package usage

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"dimacron/internal/doc"
)

const (
	pendingIndex = "channelID_1_customerId_1_aggDay_1_aggPending_1_partial"
	rollupIndex  = "channelID_1_customerId_1_occurredAt_1_expiresAt_1_rollup"
)

// An older binary can insert a receipt without marking it pending. After
// restart, promote a day only after this process has read its receipts.
var aggVer = NewUUID()

var errDailyConflict = errors.New("AI usage daily summary changed during repair")

type dailyHeader struct {
	ID        any        `bson:"_id"`
	Date      string     `bson:"date"`
	Version   any        `bson:"aggVer"` // older versions can be numeric
	Revision  *int64     `bson:"aggRev"`
	Tier      *string    `bson:"retentionTier"`
	MinExpiry *time.Time `bson:"aggMinExpiresAt"`
	Expiry    *time.Time `bson:"expiresAt"`
	Updated   *time.Time `bson:"updated_at"`
}

func (h *dailyHeader) guard() bson.M {
	// _id protects against delete/recreate. Preserve the revision even
	// when another writer has invalidated the aggregation version.
	return bson.M{"_id": h.ID, "aggVer": h.Version, "aggRev": h.Revision,
		"retentionTier": h.Tier, "expiresAt": h.Expiry, "aggMinExpiresAt": h.MinExpiry, "updated_at": h.Updated}
}

func (h *dailyHeader) canIncrement(start, now time.Time, tier string) bool {
	boundary := expiryFor(start, tier)
	return h != nil && h.Version == aggVer && h.Revision != nil && *h.Revision > 0 &&
		h.Tier != nil && *h.Tier == tier && boundary.After(now) &&
		h.MinExpiry != nil && h.MinExpiry.After(now) && h.Expiry != nil &&
		!h.Expiry.Before(*h.MinExpiry) && h.Expiry.Before(boundary.AddDate(0, 0, 1))
}

type dayWrite struct {
	start   time.Time
	header  *dailyHeader
	pending map[string][]any // token -> exact receipt identities seen before scanning
	indices []int
	inserts dailyTotals
}

// readDays snapshots all dates with two indexed reads, independent of the
// number of days in the batch. Complete both reads BEFORE making any inserts
// visible. A repair seeing an insert must change our pre-insert revision.
func (l *Ledger) readDays(ctx context.Context, channelID, customerID string, days map[string]*dayWrite) error {
	dates := make([]string, 0, len(days))
	for date, d := range days {
		d.header, d.pending = nil, nil
		dates = append(dates, date)
	}
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error {
		cursor, err := l.coll(DailyCollection).Find(ctx, bson.M{"channelID": channelID, "customerId": customerID, "date": bson.M{"$in": dates}},
			options.Find().SetProjection(bson.M{"date": 1, "retentionTier": 1, "expiresAt": 1, "updated_at": 1, "aggVer": 1, "aggRev": 1, "aggMinExpiresAt": 1}))
		if err != nil {
			return err
		}
		defer cursor.Close(ctx)
		for cursor.Next(ctx) {
			var h dailyHeader
			if err := cursor.Decode(&h); err != nil {
				return err
			}
			days[h.Date].header = &h
		}
		return cursor.Err()
	})
	group.Go(func() error {
		cursor, err := l.coll(ReceiptsCollection).Find(ctx, bson.M{"channelID": channelID, "customerId": customerID, "aggDay": bson.M{"$in": dates}, "aggPending": bson.M{"$type": "string"}},
			options.Find().SetHint(pendingIndex).SetProjection(bson.M{"aggDay": 1, "aggPending": 1}))
		if err != nil {
			return err
		}
		defer cursor.Close(ctx)
		for cursor.Next(ctx) {
			var m struct {
				ID    any    `bson:"_id"`
				Date  string `bson:"aggDay"`
				Token string `bson:"aggPending"`
			}
			if err := cursor.Decode(&m); err != nil {
				return err
			}
			d := days[m.Date]
			if d.pending == nil {
				d.pending = make(map[string][]any)
			}
			d.pending[m.Token] = append(d.pending[m.Token], m.ID)
		}
		return cursor.Err()
	})
	return group.Wait()
}

// Only a successfully completed insertion batch owns a whole token. For
// older batches a delayed insert may still arrive under the same token.
func (l *Ledger) clearPending(ctx context.Context, channelID, customerID, date, own string, prior map[string][]any) error {
	clear := func(token string, ids []any) error {
		filter := bson.M{"channelID": channelID, "customerId": customerID, "aggDay": date, "aggPending": token}
		if len(ids) > 0 {
			filter["_id"] = bson.M{"$in": ids}
		}
		_, err := l.coll(ReceiptsCollection).UpdateMany(ctx, filter,
			bson.M{"$unset": bson.M{"aggDay": "", "aggPending": ""}}, options.UpdateMany().SetHint(pendingIndex))
		return err
	}
	if own != "" {
		if err := clear(own, nil); err != nil {
			return err
		}
	}
	for token, ids := range prior {
		for part := range slices.Chunk(ids, receiptBatchSize) {
			if err := clear(token, part); err != nil {
				return err
			}
		}
	}
	return nil
}

// rebuildDay runs inside the caller's customer lock.
func (l *Ledger) rebuildDay(ctx context.Context, channelID, customerID, tier string, day time.Time) error {
	return l.repairDay(ctx, channelID, customerID, tier, utcDayStart(day), false)
}

func (l *Ledger) repairDay(ctx context.Context, channelID, customerID, tier string, day time.Time, maintenance bool) error {
	d := &dayWrite{start: day}
	date := day.Format(time.DateOnly)
	if err := l.readDays(ctx, channelID, customerID, map[string]*dayWrite{date: d}); err != nil {
		return err
	}
	if maintenance && len(d.pending) == 0 {
		return nil
	}
	return l.publishDay(ctx, channelID, customerID, tier, date, d, "", maintenance)
}

// If another writer won, the inserts might already be included. Never
// replay an increment against a newer revision. Rescan instead.
func (l *Ledger) publishDay(ctx context.Context, channelID, customerID, tier, date string, d *dayWrite, token string, maintenance bool) error {
	for attempt := 0; attempt < 4; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempt > 0 {
			token = ""
			if err := l.readDays(ctx, channelID, customerID, map[string]*dayWrite{date: d}); err != nil {
				return err
			}
			if d.header != nil && d.header.Tier != nil && *d.header.Tier != tier {
				return errDailyConflict
			}
		}
		now := l.now()
		if token != "" && len(d.pending) == 0 && d.header.canIncrement(d.start, now, tier) {
			if d.inserts.latest.IsZero() { // confirmed duplicates
				return nil
			}
			res, err := l.coll(DailyCollection).UpdateOne(ctx, d.header.guard(), d.inserts.increment(now))
			if err != nil {
				return err
			}
			if res.MatchedCount != 1 {
				continue
			}
		} else {
			ok, err := l.replaceDay(ctx, channelID, customerID, tier, date, d, now)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if d.inserts.latest.IsZero() {
				token = ""
			}
		}
		// Live receipts and backfill invalidate via their queue completion.
		// A maintenance failure must leave the markers available for retry.
		if maintenance {
			if err := BumpGeneration(ctx, l.Cache, channelID); err != nil {
				return err
			}
		}
		return l.clearPending(ctx, channelID, customerID, date, token, d.pending)
	}
	return errDailyConflict
}

// rollupIndex covers this projection. Group the sign and kind once per
// receipt instead of testing them in each of four conditional sums.
func dayPipeline(channelID, customerID string, start, now time.Time) mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"channelID": channelID, "customerId": customerID,
			"occurredAt": bson.M{"$gte": start, "$lt": start.AddDate(0, 0, 1)}, "expiresAt": bson.M{"$gt": now}}}},
		{{Key: "$project", Value: bson.M{"_id": 0, "category": 1, "entryKind": 1, "credits": 1, "expiresAt": 1}}},
		{{Key: "$group", Value: bson.M{
			"_id":     bson.M{"category": "$category", "adjustment": bson.M{"$eq": bson.A{"$entryKind", "adjustment"}}, "sign": bson.M{"$cmp": bson.A{"$credits", 0}}},
			"credits": bson.M{"$sum": "$credits"}, "count": bson.M{"$sum": 1},
			"earliest": bson.M{"$min": "$expiresAt"}, "latest": bson.M{"$max": "$expiresAt"},
		}}},
	}
}

func (l *Ledger) replaceDay(ctx context.Context, channelID, customerID, tier, date string, d *dayWrite, now time.Time) (bool, error) {
	cur, err := l.coll(ReceiptsCollection).Aggregate(ctx, dayPipeline(channelID, customerID, d.start, now), options.Aggregate().SetHint(rollupIndex))
	if err != nil {
		return false, err
	}
	defer cur.Close(ctx)
	var groups []DailyGroup
	var earliest time.Time
	for cur.Next(ctx) {
		var g struct {
			ID struct {
				Category   any
				Adjustment bool
			} `bson:"_id"`
			Credits, Count   float64
			Earliest, Latest time.Time
		}
		if err := cur.Decode(&g); err != nil {
			return false, err
		}
		if earliest.IsZero() || g.Earliest.Before(earliest) {
			earliest = g.Earliest
		}
		group := classifyDaily(g.ID.Category, g.ID.Adjustment, g.Credits, g.Count, g.Latest)
		group.ID.Date = date
		groups = append(groups, group)
	}
	if err := cur.Err(); err != nil {
		return false, err
	}
	daily := l.coll(DailyCollection)
	h := d.header
	if len(groups) == 0 {
		if h == nil {
			return true, nil
		}
		res, err := daily.DeleteOne(ctx, h.guard())
		return err == nil && res.DeletedCount == 1, err
	}
	writeAt := l.now()
	if !earliest.After(writeAt) {
		return false, nil
	}
	row := BuildDailyRows(groups)[0]
	document, err := row.document(channelID, customerID, tier, writeAt)
	if err != nil {
		return false, err
	}
	rev := int64(1)
	if h != nil && h.Revision != nil {
		rev = *h.Revision + 1
	}
	document = append(document, bson.E{Key: "aggVer", Value: aggVer}, bson.E{Key: "aggRev", Value: rev}, bson.E{Key: "aggMinExpiresAt", Value: earliest})
	if h == nil {
		_, err := daily.InsertOne(ctx, document)
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return err == nil, err
	}
	set := slices.DeleteFunc(document, func(e bson.E) bool { return e.Key == "_id" || e.Key == "created_at" || e.Key == "__v" })
	res, err := daily.UpdateOne(ctx, h.guard(), bson.M{"$set": set})
	return err == nil && res.MatchedCount == 1, err
}

// Keep fractional provider credits through a burst, including when a
// large transaction is followed by many small charges.
type creditSum struct{ value, correction float64 }

func (s *creditSum) add(v float64) {
	y := v - s.correction
	next := s.value + y
	s.correction = (next - s.value) - y
	s.value = next
}

type receiptCategoryTotal struct {
	name  string
	spent creditSum
	count float64
}

type dailyTotals struct {
	spent, granted, debited creditSum
	count                   float64
	categories              []receiptCategoryTotal
	earliest, latest        time.Time
}

// Cold scans group by sign so grants never cancel debits or charges.
// Apply exactly the same accounting rules to grouped and live receipts.
func classifyDaily(category any, adjustment bool, credits, count float64, expiry time.Time) DailyGroup {
	g := DailyGroup{ExpiresAt: expiry}
	g.ID.Category = category
	switch {
	case credits < 0:
		g.Granted = -credits
	case credits > 0 && adjustment:
		g.Debited = credits
	case credits > 0:
		g.Spent, g.Count = credits, count
	}
	return g
}

func (t *dailyTotals) add(r QueuedReceipt, expiry time.Time) {
	if t.earliest.IsZero() || expiry.Before(t.earliest) {
		t.earliest = expiry
	}
	if expiry.After(t.latest) {
		t.latest = expiry
	}
	g := classifyDaily(r.Category, r.EntryKind == "adjustment", r.Credits, 1, expiry)
	if g.Granted != 0 {
		t.granted.add(g.Granted)
	}
	if g.Debited != 0 {
		t.debited.add(g.Debited)
	}
	if g.Count == 0 {
		return
	}
	t.spent.add(g.Spent)
	t.count += g.Count
	name := safeCategory(g.ID.Category)
	i := 0
	for i < len(t.categories) && t.categories[i].name != name {
		i++
	}
	if i == len(t.categories) {
		t.categories = append(t.categories, receiptCategoryTotal{name: name})
	}
	t.categories[i].spent.add(g.Spent)
	t.categories[i].count += g.Count
}

func (t *dailyTotals) increment(now time.Time) bson.M {
	inc := bson.M{"aggRev": int64(1)}
	add := func(key string, n float64) {
		if n != 0 {
			inc[key] = doc.NumberValue(n)
		}
	}
	add("spentCredits", t.spent.value)
	add("grantedCredits", t.granted.value)
	add("netConsumedCredits", t.spent.value+t.debited.value-t.granted.value)
	add("transactionCount", t.count)
	for _, c := range t.categories {
		add("categories."+c.name+".credits", c.spent.value)
		add("categories."+c.name+".transactionCount", c.count)
	}
	return bson.M{"$inc": inc, "$set": bson.M{"updated_at": now}, "$max": bson.M{"expiresAt": t.latest}, "$min": bson.M{"aggMinExpiresAt": t.earliest}}
}
