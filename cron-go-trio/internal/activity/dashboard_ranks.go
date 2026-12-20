package activity

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

// Each channel belongs to exactly one reader, even if requested twice. Build
// the map before starting any readers so they can share it without a lock.
func loadDashboardRanks(ctx context.Context, db *mongo.Database, channels []string, now time.Time) (map[string]*dashboardRanks, error) {
	const readers = 4
	var groups [readers][]string
	out := make(map[string]*dashboardRanks, len(channels))
	for _, id := range channels {
		if out[id] == nil {
			i := len(out) % readers
			groups[i] = append(groups[i], id)
			out[id] = new(dashboardRanks)
		}
	}
	g, ctx := errgroup.WithContext(ctx)
	for _, ids := range groups {
		if len(ids) != 0 {
			g.Go(func() error { return readDashboardRanks(ctx, db.Collection(CollDaily), ids, now, out, nil) })
		}
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

var errRankLimit = errors.New("dashboard ranking key limit exceeded")

// An oversized isolated channel can still be published. Sort its rows by
// key and retain only the running key, top five scores and catalog members.
// Do not use a partial key map for subsequent incremental updates.
func streamDashboardRanks(ctx context.Context, db *mongo.Database, id string, now time.Time, catalog EmoteCatalog) (map[string]*dashboardRanks, error) {
	owned := make(map[string]bool, len(catalog.Emotes))
	for _, e := range catalog.Emotes {
		owned["twitch:"+e.ID] = true
	}
	out := map[string]*dashboardRanks{id: {streamed: true}}
	err := readDashboardRanks(ctx, db.Collection(CollDaily), []string{id}, now, out, owned)
	return out, err
}

func readDashboardRanks(ctx context.Context, daily *mongo.Collection, ids []string, now time.Time, out map[string]*dashboardRanks, owned map[string]bool) error {
	timeout := 3 * time.Second
	if owned != nil {
		timeout = 8 * time.Second
	}
	ctx, cancel := withMax(ctx, timeout)
	defer cancel()
	// The production index supplies ascending day order, so the first row
	// for each key in each window supplies its label (including empty labels).
	index := bson.D{{Key: "channelID", Value: 1}, {Key: "day", Value: 1}, {Key: "kind", Value: 1}}
	filter := bson.M{
		"channelID": bson.M{"$in": ids},
		"day":       bson.M{"$gte": RangeStart(30, now), "$lte": now},
		"expiresAt": bson.M{"$gt": now},
	}
	opts := options.Find().SetSort(index).SetHint(index).SetBatchSize(12000).SetProjection(bson.M{
		"_id": 0, "channelID": 1, "day": 1, "kind": 1, "key": 1,
		"label": 1, "count": 1, "firstAt": 1, "expiresAt": 1,
	})
	if owned != nil {
		opts.SetSort(bson.D{{Key: "kind", Value: 1}, {Key: "key", Value: 1}, {Key: "day", Value: 1}}).SetAllowDiskUse(true)
	}
	cur, err := daily.Find(ctx, filter, opts)
	if err != nil {
		return err
	}
	defer cur.Close(ctx)

	// Stream rows, retaining just one pair of scores per distinct key.
	// Guard the transient build as well as the caller's longer-lived cache.
	const maxKeysPerReader = 100_000
	keys := 0
	weekStart := RangeStart(7, now)
	var previous dailyChange
	for cur.Next(ctx) {
		// Read native BSON scalars straight from the driver batch. Decode
		// through reflection would allocate a decoder for every daily row.
		raw := cur.Current
		ch, _ := raw.Lookup("channelID").StringValueOK()
		r := out[ch]
		at, dayOK := raw.Lookup("day").DateTimeOK()
		exp, expOK := raw.Lookup("expiresAt").DateTimeOK()
		if r == nil || !dayOK || !expOK {
			return errors.New("invalid dashboard daily header")
		}
		var d dailyChange
		d.expiresAt = time.UnixMilli(exp).UTC()
		d.kind, _ = raw.Lookup("kind").StringValueOK()
		if d.kind == "coverage" {
			if first, ok := raw.Lookup("firstAt").DateTimeOK(); ok {
				d.firstAt = time.UnixMilli(first).UTC()
			}
		} else {
			d.key, _ = raw.Lookup("key").StringValueOK()
			d.label, _ = raw.Lookup("label").StringValueOK()
			count := raw.Lookup("count")
			if value, ok := count.DoubleOK(); ok {
				d.count = value
			} else if n, ok := count.AsInt64OK(); ok {
				d.count = float64(n)
			} else {
				return errors.New("invalid dashboard daily count")
			}
		}
		if owned != nil && (previous.key != d.key || previous.kind != d.kind) {
			if previous.kind == "command" {
				delete(r.commands.items, previous.key)
			}
			if previous.kind == "emote" && !owned[previous.key] {
				delete(r.emotes.items, previous.key)
			}
			previous = d
		}
		before := r.size()
		r.add(&d, at >= weekStart.UnixMilli())
		keys += r.size() - before
		if owned == nil && keys > maxKeysPerReader {
			return errRankLimit
		}
	}
	return cur.Err()
}

type dashboardRanks struct {
	streamed              bool
	commands, emotes      dashboardKind
	coverage7, coverage30 time.Time
	expiry                time.Time
}

func (r *dashboardRanks) size() int            { return len(r.commands.items) + len(r.emotes.items) }
func (r *dashboardRanks) minExpiry() time.Time { return r.expiry }

// A backfill or a UTC day change needs a fresh ordered read. Today's deltas
// always come last, preserving the original $setOnInsert label.
func (r *dashboardRanks) addToday(d *dailyChange) { r.add(d, true) }

func (r *dashboardRanks) add(d *dailyChange, inWeek bool) {
	// If $max extends an existing row's TTL, the old deadline is still a
	// safe (possibly early) time to rebuild.
	if r.expiry.IsZero() || d.expiresAt.Before(r.expiry) {
		r.expiry = d.expiresAt
	}
	switch d.kind {
	case "coverage":
		if !d.firstAt.IsZero() {
			if r.coverage30.IsZero() || d.firstAt.Before(r.coverage30) {
				r.coverage30 = d.firstAt
			}
			if inWeek && (r.coverage7.IsZero() || d.firstAt.Before(r.coverage7)) {
				r.coverage7 = d.firstAt
			}
		}
	case "command":
		r.commands.add(d, inWeek)
	case "emote":
		r.emotes.add(d, inWeek)
	}
}

type dashboardKind struct {
	items       map[string]*dashboardItem
	week, month dashboardBoard
}

type dashboardItem struct {
	week, month dashboardScore
	inWeek      bool
}

type dashboardScore struct {
	key, label string
	count      float64
}

func (k *dashboardKind) add(d *dailyChange, inWeek bool) {
	if k.items == nil {
		k.items = make(map[string]*dashboardItem)
	}
	item := k.items[d.key]
	if item == nil {
		item = &dashboardItem{month: dashboardScore{key: d.key, label: d.label}}
		k.items[d.key] = item
	}
	item.month.count += d.count
	k.month.record(&item.month, d.count)
	if inWeek {
		if !item.inWeek {
			item.week = dashboardScore{key: item.month.key, label: d.label}
			item.inWeek = true
		}
		item.week.count += d.count
		k.week.record(&item.week, d.count)
	}
}

type dashboardBoard struct {
	top   [5]*dashboardScore
	total float64
}

func (s *dashboardScore) ahead(other *dashboardScore) bool {
	return s.count > other.count || (s.count == other.count && s.key < other.key)
}

// Daily counts only increase. A changed score can only move up, including
// when it was previously outside the top five. Ties use Mongo's binary order.
func (b *dashboardBoard) record(s *dashboardScore, delta float64) {
	b.total += delta
	i := 0
	for i < len(b.top) && b.top[i] != nil && b.top[i] != s {
		i++
	}
	if i == len(b.top) {
		i--
		if !s.ahead(b.top[i]) {
			return
		}
	}
	for i > 0 && s.ahead(b.top[i-1]) {
		b.top[i] = b.top[i-1]
		i--
	}
	b.top[i] = s
}

func (b *dashboardBoard) list() bson.A {
	items := make(bson.A, 0, len(b.top))
	for _, s := range b.top {
		if s == nil {
			break
		}
		items = append(items, bson.D{{Key: "key", Value: s.key}, {Key: "label", Value: s.label}, {Key: "count", Value: Num(s.count)}})
	}
	return items
}

// Resolve ownership against today's catalog, independently of the global
// top five. This visits only catalog IDs, even on a large cached channel.
func (r *dashboardRanks) streamerBoards(catalog EmoteCatalog) (week, month dashboardBoard) {
	if catalog.Status == "unavailable" || len(r.emotes.items) == 0 {
		return
	}
	seen := make(map[*dashboardItem]bool)
	for _, e := range catalog.Emotes {
		item := r.emotes.items["twitch:"+e.ID]
		if item == nil || seen[item] {
			continue
		}
		seen[item] = true
		month.record(&item.month, item.month.count)
		if item.inWeek {
			week.record(&item.week, item.week.count)
		}
	}
	return
}

func (r *dashboardRanks) payload(now time.Time, catalog EmoteCatalog, pending7, pending30 bool) bson.D {
	owned7, owned30 := r.streamerBoards(catalog)
	var checkedAt any
	if catalog.CheckedAt != nil {
		checkedAt = *catalog.CheckedAt
	}
	period := func(days int, commands, emotes, owned *dashboardBoard, first time.Time, pending bool) bson.D {
		var streamerEmotes, streamerUses, coverage any
		if catalog.Status != "unavailable" {
			streamerEmotes, streamerUses = owned.list(), Num(owned.total)
		}
		if !first.IsZero() {
			coverage = first
		}
		return bson.D{
			{Key: "days", Value: Num(float64(days))}, {Key: "from", Value: RangeStart(days, now)}, {Key: "to", Value: now},
			{Key: "streamerEmotes", Value: streamerEmotes}, {Key: "streamerEmoteUses", Value: streamerUses},
			{Key: "emoteCatalog", Value: bson.D{{Key: "status", Value: catalog.Status}, {Key: "checkedAt", Value: checkedAt}}},
			{Key: "commands", Value: commands.list()}, {Key: "emotes", Value: emotes.list()}, {Key: "pending", Value: pending},
			{Key: "commandRuns", Value: Num(commands.total)}, {Key: "emoteUses", Value: Num(emotes.total)}, {Key: "coverageStartedAt", Value: coverage},
		}
	}
	return bson.D{
		{Key: "7", Value: period(7, &r.commands.week, &r.emotes.week, &owned7, r.coverage7, pending7)},
		{Key: "30", Value: period(30, &r.commands.month, &r.emotes.month, &owned30, r.coverage30, pending30)},
	}
}
