package raids

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type followCounts struct {
	changed, pending bool
	open             time.Time
}
type countUpdate struct {
	id      string
	values  M
	changed bool
	open    time.Time
}

func (p *projection) due() M {
	return M{"channelID": p.id, "direction": "incoming", "occurredAt": M{"$gte": rangeStart(30, p.now), "$lte": p.now}, "expiresAt": activeAt(p.now),
		"$or": A{M{"followsComputedAt": nil}, M{"followsComputedAt": dueAt(p.now.Add(-repair))}}}
}

func window(start, next, now time.Time) (end, computed, open time.Time) {
	cutoff := earliest(start.Add(quiet), next)
	if now.Before(cutoff) {
		return now, epoch, earliest(now.Add(time.Minute), cutoff)
	}
	return cutoff, now, time.Time{}
}

func followValues(row M, count int64, end, computed time.Time) (M, bool) {
	values := M{}
	changed := !validNumber(row["followsAfter"]) || doc.Float(row, "followsAfter") != float64(count)
	if changed {
		values["followsAfter"] = doc.NumberValue(float64(count))
	}
	// Open, unchanged windows retain their original end until finalization.
	if (changed || !computed.Equal(epoch)) && !date(row["followWindowEnd"]).Equal(end) {
		values["followWindowEnd"] = end
		changed = true
	}
	if !date(row["followsComputedAt"]).Equal(computed) {
		values["followsComputedAt"] = computed
	}
	return values, changed
}

func (p *projection) count(ctx context.Context, row M) (countUpdate, error) {
	u := countUpdate{id: str(row["_id"])}
	at := date(row["occurredAt"])
	if u.id == "" || at.IsZero() {
		return u, errProjection
	}
	c, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	next, err := one(p.history.FindOne(c, M{"channelID": p.id, "direction": "incoming", "expiresAt": activeAt(p.now),
		"$or": A{M{"occurredAt": activeAt(at)}, M{"occurredAt": at, "_id": M{"$gt": u.id}}}},
		options.FindOne().SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).SetProjection(M{"occurredAt": 1})))
	cancel()
	if err != nil {
		return u, err
	}
	end, computed, open := window(at, date(next["occurredAt"]), p.now)
	c, cancel = context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	n, err := p.events.CountDocuments(c, M{"channelID": p.id, "source": "twitch-eventsub", "type": "channel.follow.received",
		"occurredAt": M{"$gte": at, "$lt": end}, "expiresAt": activeAt(p.now)})
	if err != nil {
		return u, err
	}
	u.values, u.changed = followValues(row, n, end, computed)
	u.open = open
	return u, nil
}

// Settle every sibling before reporting an error, even when the first query
// fails. No query may outlive its lease or overlap the next group.
func countGroups(ctx context.Context, rows []M, assert func(context.Context) error, count func(context.Context, M) (countUpdate, error)) ([]countUpdate, error) {
	updates := make([]countUpdate, len(rows))
	for offset := 0; offset < len(rows); offset += 5 {
		if err := assert(ctx); err != nil {
			return nil, err
		}
		var group sync.WaitGroup
		var failures [5]error
		for i := offset; i < min(offset+5, len(rows)); i++ {
			group.Go(func() { updates[i], failures[i-offset] = count(ctx, rows[i]) })
		}
		group.Wait()
		for _, err := range failures {
			if err != nil {
				return nil, err
			}
		}
	}
	return updates, nil
}

func (p *projection) refreshCounts(ctx context.Context) (followCounts, error) {
	var counts followCounts
	ids := make(A, 0, 25)
	var ops []mongo.WriteModel
	err := timed(p.phases, "followQueriesMs", func() error {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		due, err := rows(c, p.history, p.due(), bson.D{{Key: "followsComputedAt", Value: 1}, {Key: "occurredAt", Value: 1}}, 25)
		cancel()
		if err != nil {
			return err
		}
		updates, err := countGroups(ctx, due, p.assertOwner, p.count)
		if err != nil {
			return err
		}
		for _, u := range updates {
			ids = append(ids, u.id)
			counts.changed = counts.changed || u.changed
			counts.open = earliest(counts.open, u.open)
			if len(u.values) > 0 {
				ops = append(ops, mongo.NewUpdateOneModel().SetFilter(M{"_id": u.id}).SetUpdate(M{"$set": u.values}))
			}
		}
		return nil
	})
	if err != nil {
		return counts, err
	}
	if len(ops) > 0 {
		err = timed(p.phases, "followWriteMs", func() error {
			if err := p.assertOwner(ctx); err != nil {
				return err
			}
			if counts.changed {
				marked, err := p.summary.UpdateOne(ctx, p.ownerFilter(), M{"$set": M{"rustPending": true}})
				if err != nil {
					return err
				}
				if marked.MatchedCount == 0 {
					return errLost
				}
			}
			_, err := p.history.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(false))
			return err
		})
		if err != nil {
			return counts, err
		}
	}
	err = timed(p.phases, "followQueriesMs", func() error {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		q := p.due()
		q["_id"] = M{"$nin": ids}
		var err error
		counts.pending, err = exists(c, p.history, q)
		return err
	})
	return counts, err
}
