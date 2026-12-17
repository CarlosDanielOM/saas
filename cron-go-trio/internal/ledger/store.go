package ledger

import (
	"context"
	"slices"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type change struct {
	filter, update bson.M
	upsert         bool
}

type storage interface {
	rows(context.Context, bson.M, bson.M, func(bson.M) error) error
	bulk(context.Context, []change) error
	many(context.Context, bson.M, bson.M) error
}

type mongoStore struct{ coll *mongo.Collection }

func (m mongoStore) rows(ctx context.Context, filter, projection bson.M, visit func(bson.M) error) error {
	cur, err := m.coll.Find(ctx, filter, options.Find().SetProjection(projection))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var row bson.M
		if err := cur.Decode(&row); err != nil {
			return err
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return cur.Err()
}

func (m mongoStore) bulk(ctx context.Context, changes []change) error {
	models := make([]mongo.WriteModel, 0, len(changes))
	for _, ch := range changes {
		models = append(models, mongo.NewUpdateOneModel().SetFilter(ch.filter).SetUpdate(ch.update).SetUpsert(ch.upsert))
	}
	_, err := m.coll.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

func (m mongoStore) many(ctx context.Context, filter, update bson.M) error {
	_, err := m.coll.UpdateMany(ctx, filter, update)
	return err
}

// EligibleIDs retains Mongo traversal order, including multiple Twitch
// identities on one account. The cache list alone does not enforce consent.
func EligibleIDs(ctx context.Context, db *mongo.Database) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "actived": true, "has_permissions": true}}}
	users := mongoStore{db.Collection("users")}
	err := users.rows(ctx, filter, bson.M{"accounts": 1}, func(user bson.M) error {
		for _, a := range doc.Array(user, "accounts") {
			if id := eligible(a); id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		return nil
	})
	return ids, err
}

func eligible(a any) string {
	if doc.String(a, "type") != "twitch" || !doc.Truthy(doc.Get(a, "actived")) || !doc.Truthy(doc.Get(a, "has_permissions")) || !doc.Truthy(doc.Get(a, "refresh_token.content")) {
		return ""
	}
	return doc.Trimmed(a, "id")
}

func (c *Client) write(ctx context.Context, ops []change) error {
	for chunk := range slices.Chunk(ops, c.batch) {
		if err := c.db.bulk(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) activeIDs(ctx context.Context, id string, d direction, within []string) (map[string]bool, error) {
	ids := map[string]bool{}
	key := d.peer() + "_id"
	filter := active(id, d)
	if within != nil {
		filter[key] = bson.M{"$in": within}
	}
	err := c.db.rows(ctx, filter, bson.M{key: 1, "_id": 0}, func(row bson.M) error {
		if peerID := doc.Trimmed(row, key); peerID != "" {
			ids[peerID] = true
		}
		return nil
	})
	return ids, err
}

func (c *Client) mutual(ctx context.Context, id string, d direction, ids []string, value, reset bool) error {
	// Keep even very large follower sets under the BSON command size limit.
	for batch := range slices.Chunk(ids, 10000) {
		filter := active(id, d)
		filter[d.peer()+"_id"] = bson.M{"$in": batch}
		if reset {
			filter["mutual"] = true
		}
		if err := c.db.many(ctx, filter, bson.M{"$set": bson.M{"mutual": value, "updated_at": doc.JSTime(c.clock.Now())}}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) upsert(ctx context.Context, id, login string, d direction, entries []peer, seen map[string]bool) error {
	if len(entries) == 0 {
		return nil
	}
	ids := make([]string, 0, len(entries))
	for _, p := range entries {
		ids = append(ids, p.id)
		seen[p.id] = true
	}
	reverse, err := c.activeIDs(ctx, id, d.reverse(), ids)
	if err != nil {
		return err
	}
	now := doc.JSTime(c.clock.Now())
	ops := make([]change, 0, len(entries))
	for _, p := range entries {
		filter := active(id, d)
		filter[d.peer()+"_id"] = p.id
		fields := bson.M{
			d.peer() + "_login": p.login, d.peer() + "_name": p.name,
			d.reverse().peer() + "_login": login, d.reverse().peer() + "_name": login,
			"followed_at": p.at, "mutual": reverse[p.id], "ended_at": nil, "ended_reason": nil,
			"last_event_at": p.at, "status": "active", "updated_at": now,
		}
		update := bson.M{"$set": fields, "$setOnInsert": bson.M{"platform": "twitch", "created_at": now, "__v": int32(0)}}
		ops = append(ops, change{filter, update, true})
	}
	if err = c.write(ctx, ops); err != nil {
		return err
	}
	mutual := make([]string, 0, len(reverse))
	for key := range reverse {
		mutual = append(mutual, key)
	}
	return c.mutual(ctx, id, d.reverse(), mutual, true, false)
}

func endChange(rowID any, d direction, at time.Time) change {
	return change{filter: bson.M{"_id": rowID, "status": "active"}, update: bson.M{"$set": bson.M{
		"status": "ended", "ended_at": at, "ended_reason": d.reason(), "mutual": false, "last_event_at": at, "updated_at": at,
	}}}
}

func (c *Client) endMissing(ctx context.Context, id string, d direction, seen map[string]bool) (int, error) {
	key := d.peer() + "_id"
	at := doc.JSTime(c.clock.Now())
	var ops []change
	var reset []string
	ended := 0
	err := c.db.rows(ctx, active(id, d), bson.M{"_id": 1, key: 1, "mutual": 1}, func(row bson.M) error {
		peerID := doc.Trimmed(row, key)
		if peerID == "" || seen[peerID] {
			return nil
		}
		ops = append(ops, endChange(row["_id"], d, at))
		if doc.Bool(row, "mutual") {
			reset = append(reset, peerID)
		}
		ended++
		if len(ops) >= c.batch {
			if err := c.write(ctx, ops); err != nil {
				return err
			}
			ops = ops[:0]
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err = c.write(ctx, ops); err != nil {
		return 0, err
	}
	return ended, c.mutual(ctx, id, d.reverse(), reset, false, true)
}

func (c *Client) reconcile(ctx context.Context, id string) error {
	var sides [2]map[string]bool
	for _, d := range []direction{outgoing, incoming} {
		ids, err := c.activeIDs(ctx, id, d, nil)
		if err != nil {
			return err
		}
		sides[d] = ids
	}
	for _, d := range []direction{outgoing, incoming} {
		var both, only []string
		for peerID := range sides[d] {
			if sides[d.reverse()][peerID] {
				both = append(both, peerID)
			} else {
				only = append(only, peerID)
			}
		}
		if err := c.mutual(ctx, id, d, both, true, false); err != nil {
			return err
		}
		if err := c.mutual(ctx, id, d, only, false, false); err != nil {
			return err
		}
	}
	return nil
}
