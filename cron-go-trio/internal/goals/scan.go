package goals

import (
	"context"
	"math"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// maxGroups bounds one scan, and with it the memory of the warm proof.
const maxGroups = 20000

const never = int64(math.MaxInt64)

type pair struct{ channel, goal string }

// summary covers every contribution row of one (channel, goal) pair. Count
// and sum come from the same $group, so a row is either in both or neither.
type summary struct {
	rows, expiring, untimed int64
	sum                     any
	first, last             float64 // NaN unless numeric
	future                  int64   // earliest row after the scan, or never
}

type groups = map[string]map[string]*summary

type scan struct {
	groups groups
	// Above maxGroups, or with a non-string channel or goal, the scan can
	// neither prove anything nor replace a filtered total.
	unusable bool
}

func (sc *scan) usable() groups {
	if sc == nil || sc.unusable {
		return nil
	}
	return sc.groups
}

func float(v bson.RawValue) (float64, bool) {
	switch v.Type {
	case bson.TypeDouble:
		return v.Double(), true
	case bson.TypeInt32:
		return float64(v.Int32()), true
	case bson.TypeInt64:
		return float64(v.Int64()), true
	}
	return 0, false
}

func nan(v bson.RawValue) float64 {
	if n, ok := float(v); ok {
		return n
	}
	return math.NaN()
}

func (s *store) scan(ctx context.Context, now int64) (*scan, error) {
	timed := bson.M{"$isNumber": "$occurredAt"}
	cursor, err := s.contributions.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$group", Value: bson.M{"_id": pairKey, "n": bson.M{"$sum": 1}, "sum": bson.M{"$sum": "$amount"},
			"ttl":  bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{bson.M{"$type": "$expiresAt"}, "missing"}}, 0, 1}}},
			"odd":  bson.M{"$sum": bson.M{"$cond": bson.A{timed, 0, 1}}},
			"lo":   bson.M{"$min": "$occurredAt"},
			"hi":   bson.M{"$max": "$occurredAt"},
			"next": bson.M{"$min": bson.M{"$cond": bson.A{bson.M{"$and": bson.A{timed, bson.M{"$gt": bson.A{"$occurredAt", number(now)}}}}, "$occurredAt", nil}}},
		}}},
		{{Key: "$limit", Value: maxGroups + 1}},
	}, options.Aggregate().SetBatchSize(maxGroups+2))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := &scan{groups: groups{}}
	for n := 0; cursor.Next(ctx); n++ {
		raw := cursor.Current
		c, ok1 := raw.Lookup("_id", "c").StringValueOK()
		g, ok2 := raw.Lookup("_id", "g").StringValueOK()
		count, ok3 := float(raw.Lookup("n"))
		if n == maxGroups || !ok1 || !ok2 || !ok3 {
			out.unusable = true
			return out, nil
		}
		var sum any
		if err := raw.Lookup("sum").Unmarshal(&sum); err != nil {
			return nil, err
		}
		expiring, _ := float(raw.Lookup("ttl"))
		untimed, _ := float(raw.Lookup("odd"))
		row := &summary{rows: int64(count), expiring: int64(expiring), untimed: int64(untimed), sum: sum,
			first: nan(raw.Lookup("lo")), last: nan(raw.Lookup("hi")), future: never}
		// A row enters the window at its own time. Beyond maxSafe it never does.
		if at, ok := float(raw.Lookup("next")); ok && at <= maxSafe {
			row.future = max(int64(math.Ceil(at)), now+1)
		}
		if out.groups[c] == nil {
			out.groups[c] = map[string]*summary{}
		}
		out.groups[c][g] = row
	}
	return out, cursor.Err()
}

// covers reports whether a goal's window holds every row, mirroring
// contributionFilter. Then the pair's sum is the goal's total.
func (m *summary) covers(r *progress, now int64) bool {
	if m.untimed > 0 || math.IsNaN(m.first) || math.IsNaN(m.last) {
		return false
	}
	from, end := float64(r.StartsAt), math.Inf(1)
	if r.period != nil {
		from, end = max(from, float64(r.period.start)), float64(r.period.end)
	} else if r.Mode == "fixed" {
		end = float64(r.EndsAt)
	}
	if m.first < from || m.last > float64(now) || m.last >= end {
		return false
	}
	return r.Mode != "rolling" || m.first > float64(now-r.WindowSeconds*1000)
}

// config fingerprints every channel_goals document, active or not.
type config struct {
	docs, revisions float64
	invalid         int64
}

func (c *config) add(raw bson.Raw) {
	c.docs++
	if n, ok := float(raw.Lookup("revision")); ok {
		c.revisions += n
	} else {
		c.invalid++
	}
}

// probe is the whole warm poll: rows outside the excluded set, plus the
// configuration fingerprint, in one aggregate.
func (s *store) probe(ctx context.Context, filter bson.M) (config, int64, error) {
	var pipeline mongo.Pipeline
	if len(filter) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: filter}})
	}
	pipeline = append(pipeline, bson.D{{Key: "$count", Value: "rows"}}, bson.D{{Key: "$unionWith", Value: bson.M{"coll": "channel_goals", "pipeline": bson.A{
		bson.M{"$group": bson.M{"_id": nil, "docs": bson.M{"$sum": 1}, "revisions": bson.M{"$sum": "$revision"},
			"invalid": bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$isNumber": "$revision"}, 0, 1}}}}},
	}}}})
	cursor, err := s.contributions.Aggregate(ctx, pipeline)
	if err != nil {
		return config{}, 0, err
	}
	defer cursor.Close(ctx)
	var cfg config
	var rows int64
	for cursor.Next(ctx) {
		raw := cursor.Current
		if n, ok := float(raw.Lookup("rows")); ok {
			rows = int64(n)
			continue
		}
		docs, ok1 := float(raw.Lookup("docs"))
		revisions, ok2 := float(raw.Lookup("revisions"))
		invalid, ok3 := float(raw.Lookup("invalid"))
		cfg = config{docs, revisions, int64(invalid)}
		if !ok1 || !ok2 || !ok3 {
			cfg.invalid++
		}
	}
	return cfg, rows, cursor.Err()
}
