package raids

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func latestFirst() bson.D { return bson.D{{Key: "occurredAt", Value: -1}, {Key: "_id", Value: 1}} }

func top(direction string) A {
	return A{
		M{"$match": M{"direction": direction}},
		M{"$group": M{"_id": "$peerID", "count": M{"$sum": 1}, "viewers": M{"$sum": "$viewers"},
			"name": M{"$first": "$peerName"}, "login": M{"$first": "$peerLogin"}, "lastAt": M{"$first": "$occurredAt"}}},
		M{"$sort": bson.D{{Key: "count", Value: -1}, {Key: "_id", Value: 1}}},
		M{"$limit": 5},
	}
}

func recent(direction string) A {
	return A{
		M{"$match": M{"direction": direction}}, M{"$limit": 5},
		M{"$project": M{"_id": 0, "peerID": 1, "peerName": 1, "peerLogin": 1, "viewers": 1, "occurredAt": 1, "followsAfter": 1, "followWindowEnd": 1}},
	}
}

func (p *projection) aggregate(ctx context.Context, timeout time.Duration, pipeline A) ([]M, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cursor, err := p.history.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	var rows []M
	err = cursor.All(ctx, &rows)
	return rows, err
}

func (p *projection) period(ctx context.Context, days int) (M, error) {
	from := rangeStart(days, p.now)
	totals := M{"_id": "$direction", "raids": M{"$sum": 1}, "viewers": M{"$sum": "$viewers"}, "biggest": M{"$max": "$viewers"},
		"followsAfter": M{"$sum": "$followsAfter"}, "evaluatedRaids": M{"$sum": M{"$cond": A{M{"$ne": A{"$followsAfter", nil}}, 1, 0}}},
		"firstAt": M{"$min": "$occurredAt"}}
	data, err := p.aggregate(ctx, 3*time.Second, A{
		M{"$match": M{"channelID": p.id, "occurredAt": M{"$gte": from, "$lte": p.now}, "expiresAt": activeAt(p.now)}},
		M{"$sort": latestFirst()},
		M{"$facet": M{"totals": A{M{"$group": totals}}, "incoming": recent("incoming"), "outgoing": recent("outgoing"),
			"topIncoming": top("incoming"), "topOutgoing": top("outgoing")}},
	})
	if err != nil {
		return nil, err
	}
	if len(data) != 1 {
		return nil, errProjection
	}
	result := data[0]
	result["days"], result["from"], result["to"] = int32(days), dateValue(from), dateValue(p.now)
	return result, nil
}

func (p *projection) reciprocity(ctx context.Context, data M) error {
	groups := []struct{ name, id string }{{"incoming", "peerID"}, {"topIncoming", "_id"}}
	peers := A{}
	byPeer := map[string][]M{}
	for _, group := range groups {
		items := doc.Array(data, group.name)
		for i, item := range items {
			row := doc.Map(item)
			if row == nil {
				return errProjection
			}
			id := str(row[group.id])
			if _, seen := byPeer[id]; !seen {
				peers = append(peers, id)
			}
			byPeer[id] = append(byPeer[id], row)
			items[i] = row
		}
	}
	// Reciprocity spans all retained outgoing history, even before this period.
	outgoing, err := p.aggregate(ctx, 2*time.Second, A{
		M{"$match": M{"channelID": p.id, "direction": "outgoing", "peerID": M{"$in": peers}, "expiresAt": activeAt(p.now), "occurredAt": dueAt(p.now)}},
		M{"$group": M{"_id": "$peerID", "lastAt": M{"$max": "$occurredAt"}}},
	})
	if err != nil {
		return err
	}
	last := make(map[string]any, len(outgoing))
	for _, row := range outgoing {
		last[str(row["_id"])] = row["lastAt"]
	}
	for id, rows := range byPeer {
		for _, row := range rows {
			row["lastOutgoingAt"] = last[id]
		}
	}
	return nil
}

func (p *projection) payload(ctx context.Context) (M, error) {
	candidate := M{}
	for _, days := range []int{7, 30} {
		key := strconv.Itoa(days)
		var period M
		err := timed(p.phases, "period"+key+"Ms", func() error {
			var err error
			period, err = p.period(ctx, days)
			return err
		})
		if err != nil {
			return nil, err
		}
		if err = timed(p.phases, "reciprocityMs", func() error { return p.reciprocity(ctx, period) }); err != nil {
			return nil, err
		}
		candidate[key] = period
	}
	return candidate, nil
}

// Node promotes BSON numerics on normal reads. Only the raw fingerprint
// scan distinguishes numeric widths. Never sort in place on the saved data.
func comparableValue(v any) any {
	switch v.(type) {
	case M, bson.D, map[string]any:
		out := M{}
		for k, value := range doc.Map(v) {
			out[k] = comparableValue(value)
		}
		return out
	case A, []any:
		values := doc.Array(v)
		out := make(A, len(values))
		for i, value := range values {
			out[i] = comparableValue(value)
		}
		return out
	case int, int32, int64, float64:
		return doc.Float(v)
	case time.Time:
		return dateValue(date(v))
	}
	return v
}

func stable(payload M) M {
	result := comparableValue(payload).(M)
	for _, key := range []string{"7", "30"} {
		period := doc.Map(result[key])
		delete(period, "to")
		totals := doc.Array(period, "totals")
		slices.SortStableFunc(totals, func(a, b any) int { return strings.Compare(doc.String(a, "_id"), doc.String(b, "_id")) })
	}
	return result
}
func samePayload(old, candidate M) bool { return reflect.DeepEqual(stable(old), stable(candidate)) }
