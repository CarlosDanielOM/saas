package growth

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const stateName = "growth_commercial_state"
const pageSize = 200

type commercialDB struct {
	db    *mongo.Database
	now   func() time.Time
	cache map[ownerKey]cachedOwner
}
type state struct {
	Cursor string    `bson:"cursor"`
	Trail  string    `bson:"trail"`
	Cutoff time.Time `bson:"cutoff_at"`
}
type totals map[string]int
type store interface {
	open(context.Context, string, time.Time) (state, error)
	read(ctx context.Context, source, after, before string, idsOnly bool, byID []string) ([]M, error)
	resolve(context.Context, map[ownerKey]bool) (map[ownerKey]owner, error)
	veto(context.Context, map[string]bool) (map[string]bool, error)
	advance(ctx context.Context, source, lane, from, to string, counts totals) (bool, error)
	note(context.Context, string, totals, M) error
	scanned(context.Context, string, time.Time, time.Time) error
}

func idAt(at time.Time) string {
	var id bson.ObjectID
	binary.BigEndian.PutUint32(id[:4], uint32(min(int64(math.MaxUint32), max(int64(0), at.Unix()))))
	return id.Hex()
}

func oid(hex string) bson.ObjectID { id, _ := bson.ObjectIDFromHex(hex); return id }

func (m *commercialDB) journaled() *mongo.Collection {
	journal := true
	return m.db.Collection(stateName, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

func (m *commercialDB) open(ctx context.Context, source string, start time.Time) (state, error) {
	id := idAt(start.Truncate(time.Millisecond).Add(999 * time.Millisecond))
	at := m.now()
	fresh := M{"cutoff_at": start, "cursor": id, "trail": id, "created_at": at, "updated_at": at, "failures": 0, "halted": false}
	var result state
	f := M{"_id": source}
	err := m.journaled().FindOneAndUpdate(ctx, f, M{"$setOnInsert": fresh}, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&result)
	if mongo.IsDuplicateKeyError(err) {
		err = m.db.Collection(stateName).FindOne(ctx, f).Decode(&result)
	}
	return result, err
}

func change(set M, counts totals) M {
	update := M{"$set": set}
	inc := M{}
	for k, n := range counts {
		if n > 0 {
			inc["totals."+k] = n
		}
	}
	if len(inc) > 0 {
		update["$inc"] = inc
	}
	return update
}

func (m *commercialDB) advance(ctx context.Context, source, lane, from, to string, counts totals) (bool, error) {
	r, err := m.journaled().UpdateOne(ctx, M{"_id": source, lane: from}, change(M{lane: to, "updated_at": m.now()}, counts))
	return err == nil && r.MatchedCount == 1, err
}

func (m *commercialDB) note(ctx context.Context, source string, counts totals, set M) error {
	if set == nil {
		set = M{}
	}
	set["updated_at"] = m.now()
	_, err := m.db.Collection(stateName).UpdateOne(ctx, M{"_id": source}, change(set, counts))
	return err
}

func (m *commercialDB) scanned(ctx context.Context, source string, at, through time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := m.db.Collection(stateName).UpdateOne(ctx, M{"_id": source}, M{"$set": M{"last_scan_at": at, "scanned_through": through}})
	return err
}

func find(ctx context.Context, c *mongo.Collection, f M, opts *options.FindOptionsBuilder, timeout time.Duration) ([]M, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cur, err := c.Find(ctx, f, opts)
	if err != nil {
		return nil, err
	}
	var rows []M
	err = cur.All(ctx, &rows)
	return rows, err
}

func fields(names string) M {
	out := M{"_id": 1}
	for _, k := range strings.Fields(names) {
		out[k] = 1
	}
	return out
}

func (m *commercialDB) rangeQuery(source, after, before string) (*mongo.Collection, M) {
	f := M{"_id": M{"$gt": oid(after), "$lt": oid(before)}}
	if source == "polar" {
		f["topic"], f["source"] = "domain", "polar-webhook"
		return m.db.Collection("domain_events"), f
	}
	return m.db.Collection("ai_usage_receipts"), f
}

func (m *commercialDB) read(ctx context.Context, source, after, before string, idsOnly bool, byID []string) ([]M, error) {
	c, f := m.rangeQuery(source, after, before)
	if byID != nil {
		ids := make([]bson.ObjectID, len(byID))
		for i, s := range byID {
			ids[i] = oid(s)
		}
		f["_id"] = M{"$in": ids}
	}
	names := "channelID customerId entryId occurredAt entryKind category operation source adjustmentType provider model credits costUsd"
	if source == "polar" {
		names = "type"
	}
	if idsOnly {
		names = ""
	}
	opts := options.Find().SetSort(M{"_id": 1}).SetLimit(pageSize).SetProjection(fields(names))
	rows, err := find(ctx, c, f, opts, 5*time.Second)
	if err != nil || idsOnly || source != "polar" {
		return rows, err
	}
	// Load payloads only for webhook types which can project a commercial event.
	var wanted bson.A
	for _, r := range rows {
		if in(text(r["type"]), polarTypes) {
			wanted = append(wanted, r["_id"])
		}
	}
	if len(wanted) == 0 {
		return rows, nil
	}
	full, err := find(ctx, c, M{"_id": M{"$in": wanted}}, options.Find().SetProjection(fields("eventKey type occurredAt ownerUserId subject payload")), 5*time.Second)
	if err != nil {
		return nil, err
	}
	index := map[string]M{}
	for _, r := range full {
		index[idString(r["_id"])] = r
	}
	for i, r := range rows {
		if v := index[idString(r["_id"])]; v != nil {
			rows[i] = v
		}
	}
	return rows, nil
}

func (m *commercialDB) health(ctx context.Context, cursors map[string]string, seen int) (core.Health, error) {
	h := core.Health{"seen_rows": seen, "polar_backlog": nil, "usage_backlog": nil}
	rows, err := find(ctx, m.db.Collection(stateName), M{"_id": M{"$in": sources}}, options.Find(), 1500*time.Millisecond)
	if err != nil {
		return nil, errors.New("commercial health unavailable")
	}
	failures, halted := int64(0), false
	for _, r := range rows {
		failures = max(failures, doc.Int(r, "failures"))
		halted = halted || r["halted"] == true
	}
	h["failures"], h["halted"] = failures, halted
	for _, k := range []string{"accepted", "rejected", "unowned", "vetoed", "invalid"} {
		field := k
		if in(k, "unowned vetoed invalid") {
			field = "skip_" + k
		}
		var n int64
		for _, r := range rows {
			n += doc.Int(r, "totals", field)
		}
		h[k] = n
	}
	before := idAt(m.now().Add(-time.Minute))
	for source, cursor := range cursors {
		var n int64
		if cursor < before {
			c, f := m.rangeQuery(source, cursor, before)
			probe, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			n, err = c.CountDocuments(probe, f, options.Count().SetLimit(10000))
			cancel()
			if err != nil {
				return nil, errors.New("commercial backlog unavailable")
			}
		}
		h[source+"_backlog"] = n
	}
	return h, nil
}
