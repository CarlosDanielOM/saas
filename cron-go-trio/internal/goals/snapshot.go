package goals

import (
	"context"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// maxOr bounds the branches of one batched total. Each branch is an index range.
const maxOr = 100

func contributionFilter(channel string, g goal, now int64, p *period) bson.M {
	from := g.StartsAt
	bounds := bson.M{"$lte": number(now)}
	if p != nil {
		from = max(from, p.start)
		bounds["$lt"] = number(p.end)
	} else if g.Mode == "fixed" {
		bounds["$lt"] = number(g.EndsAt)
	}
	if g.Mode == "rolling" {
		bounds["$gt"] = number(now - g.WindowSeconds*1000)
	}
	bounds["$gte"] = number(from)
	return bson.M{"channel": channel, "goal": g.ID, "occurredAt": bounds}
}

func (s *store) total(ctx context.Context, channel string, g goal, now int64, p *period) (int64, error) {
	cursor, err := s.contributions.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: contributionFilter(channel, g, now, p)}},
		{{Key: "$group", Value: bson.M{"_id": nil, "total": bson.M{"$sum": "$amount"}}}},
	})
	if err != nil {
		return 0, err
	}
	defer cursor.Close(ctx)
	if !cursor.Next(ctx) {
		return 0, cursor.Err()
	}
	var row bson.M
	if err := cursor.Decode(&row); err != nil {
		return 0, err
	}
	return integer(doc.Get(row, "total"), 0, maxSafe)
}

type progress struct {
	goal
	current  int64
	previous *outcome
	period   *period
	zone     *time.Location
	latched  bool // claimed by this pass
}

type need struct {
	c *channel
	i int
}

func (n need) row() *progress { return &n.c.rows[n.i] }

// pairKey groups by (channel, goal). Writers always store both as strings.
var pairKey = bson.M{"c": "$channel", "g": "$goal"}

// Batched windows group by pair. A pair requested twice (a duplicated goal
// ID) or a row whose channel or goal is not a string keeps the per-goal read.
func (s *store) totals(ctx context.Context, needs []need, now int64) {
	for len(needs) > 0 {
		batch := needs[:min(len(needs), maxOr)]
		needs = needs[len(batch):]
		var grouped, alone []need
		var or bson.A
		seen := map[pair]bool{}
		for _, x := range batch {
			key := pair{x.c.id, x.row().ID}
			if seen[key] {
				alone = append(alone, x)
				continue
			}
			seen[key] = true
			grouped = append(grouped, x)
			or = append(or, contributionFilter(x.c.id, x.row().goal, now, x.row().period))
		}
		found, exact, err := s.windows(ctx, or)
		if !exact {
			grouped, alone = nil, batch
		}
		for _, x := range grouped {
			if err != nil {
				x.c.fail(err)
				continue
			}
			total, ok := found[pair{x.c.id, x.row().ID}]
			if !ok {
				total = int32(0)
			}
			x.c.assign(x.row(), total)
		}
		for _, x := range alone {
			n, err := s.total(ctx, x.c.id, x.row().goal, now, x.row().period)
			if err != nil {
				x.c.fail(err)
				continue
			}
			x.row().current = n
		}
	}
}

func (s *store) windows(ctx context.Context, or bson.A) (map[pair]any, bool, error) {
	if len(or) == 0 {
		return nil, true, nil
	}
	cursor, err := s.contributions.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"$or": or}}},
		{{Key: "$group", Value: bson.M{"_id": pairKey, "total": bson.M{"$sum": "$amount"}}}},
	}, options.Aggregate().SetBatchSize(int32(len(or)+1)))
	if err != nil {
		return nil, true, err
	}
	defer cursor.Close(ctx)
	found := make(map[pair]any, len(or))
	for cursor.Next(ctx) {
		var row struct {
			ID    struct{ C, G any } `bson:"_id"`
			Total any
		}
		if err := cursor.Decode(&row); err != nil {
			return nil, true, err
		}
		c, ok1 := row.ID.C.(string)
		g, ok2 := row.ID.G.(string)
		if !ok1 || !ok2 {
			return nil, false, nil
		}
		found[pair{c, g}] = row.Total
	}
	return found, true, cursor.Err()
}

// Current goals share one active-ledger read per ledger for all channels.
func (s *store) ledgers(ctx context.Context, needs [2][]need) {
	for i, list := range needs {
		if len(list) == 0 {
			continue
		}
		ledger, field := s.follows, "followed_id"
		if i == 1 {
			ledger, field = s.subscriptions, "streamer_id"
		}
		var ids bson.A
		seen := map[string]bool{}
		for _, x := range list {
			if !seen[x.c.id] {
				seen[x.c.id] = true
				ids = append(ids, x.c.id)
			}
		}
		counts, err := s.active(ctx, ledger, field, ids)
		for _, x := range list {
			if err != nil {
				x.c.fail(err)
				continue
			}
			x.row().current = counts[x.c.id]
		}
	}
}

func (s *store) active(ctx context.Context, ledger collection, field string, ids bson.A) (map[string]int64, error) {
	filter := func(id any) bson.M { return bson.M{"platform": "twitch", field: id, "status": "active"} }
	cursor, err := ledger.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: filter(bson.M{"$in": ids})}},
		{{Key: "$group", Value: bson.M{"_id": "$" + field, "n": bson.M{"$sum": 1}}}},
	}, options.Aggregate().SetBatchSize(int32(len(ids)+1)))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	counts := make(map[string]int64, len(ids))
	for cursor.Next(ctx) {
		id, ok := cursor.Current.Lookup("_id").StringValueOK()
		n, counted := float(cursor.Current.Lookup("n"))
		if !ok || !counted {
			// An array field can match several channels: count each one exactly.
			for _, id := range ids {
				n, err := ledger.CountDocuments(ctx, filter(id))
				if err != nil {
					return nil, err
				}
				counts[id.(string)] = n
			}
			return counts, nil
		}
		counts[id] = int64(n)
	}
	return counts, cursor.Err()
}

func (s *store) lives(ctx context.Context, chans []*channel) {
	if len(chans) == 0 {
		return
	}
	ids := make(bson.A, 0, len(chans))
	owners := make(map[string]*channel, len(chans))
	for _, c := range chans {
		ids = append(ids, c.id+":twitchgoals")
		owners[c.id+":twitchgoals"] = c
	}
	cursor, err := s.live.Find(ctx, bson.M{"_id": bson.M{"$in": ids}}, options.Find().SetBatchSize(int32(len(ids)+1)))
	if err == nil {
		for cursor.Next(ctx) {
			id, _ := cursor.Current.Lookup("_id").StringValueOK()
			if c := owners[id]; c != nil {
				var current liveState
				if err := cursor.Decode(&current); err != nil {
					c.fail(err)
				} else {
					c.live = &current
				}
			}
		}
		err = cursor.Err()
		_ = cursor.Close(ctx)
	}
	if err != nil {
		for _, c := range chans {
			c.fail(err)
		}
	}
}
