package goals

import (
	"context"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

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
}

// Resolve all progress before making any claim. A failed total aborts this
// channel for this pass. Current goals share one active-ledger read per metric.
func (s *store) snapshot(ctx context.Context, channel string, initial state, now int64) ([]progress, error) {
	counts := map[string]int64{}
	values := make([]progress, 0, len(initial.Goals))
	for _, g := range initial.Goals {
		row := progress{goal: g}
		key := g.ID
		var err error
		if g.Mode == "monthly" {
			row.zone, err = location(g.TimeZone)
			if err != nil {
				return nil, err
			}
			current, err := month(monthKey(now, row.zone), row.zone)
			if err != nil {
				return nil, err
			}
			row.period = &current
			key += ":" + current.key
		}
		if g.Mode == "current" {
			value, ok := counts[g.Metric]
			if !ok {
				ledger, field := s.follows, "followed_id"
				if g.Metric != "follows" {
					ledger, field = s.subscriptions, "streamer_id"
				}
				value, err = ledger.CountDocuments(ctx, bson.M{"platform": "twitch", field: channel, "status": "active"})
				if err != nil {
					return nil, err
				}
				counts[g.Metric] = value
			}
			row.current = value
		} else {
			row.current, err = s.total(ctx, channel, g, now, row.period)
			if err != nil {
				return nil, err
			}
		}
		if previous, ok := initial.Outcomes[key]; ok {
			if previous.ActionStatus == "running" && now-previous.At > 300000 {
				previous.ActionStatus = "unknown"
			}
			row.previous = &previous
		}
		values = append(values, row)
	}
	return values, nil
}
