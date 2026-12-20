package activity

import (
	"math"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Counter positions follow aggregateCounters.
const (
	cCount = iota
	cMessages
	cCommands
	cEmotes
	cEmoteMessages
	cChatters
	cFailures
	cRedemptions
	cFollows
	cSubs
	cBits
	cRaids
	nCounters
)

// counters is an allocation-free $inc document. Like a JavaScript object it
// keeps the first-touch order, and an added zero still counts as touched.
type counters struct {
	val     [nCounters]float64
	order   [nCounters]uint8
	n       uint8
	touched uint16
}

func (c *counters) add(i int, v float64) {
	if c.touched&(1<<i) == 0 {
		c.touched |= 1 << i
		c.order[c.n] = uint8(i)
		c.n++
	}
	c.val[i] += v
}

func (c *counters) merge(o *counters) {
	for _, i := range o.order[:o.n] {
		c.add(int(i), o.val[i])
	}
}

func (c *counters) has(i int) bool { return c.touched&(1<<i) != 0 }

func (c *counters) doc() bson.D {
	out := make(bson.D, c.n)
	for k, i := range c.order[:c.n] {
		out[k] = bson.E{Key: aggregateCounters[i], Value: Num(c.val[i])}
	}
	return out
}

// field is a counter as an upsert stores it in a new document: $inc creates
// it with the increment's type, $setOnInsert writes an untouched one as 0.
func (c *counters) field(i int) bson.E {
	if c.has(i) {
		return bson.E{Key: aggregateCounters[i], Value: Num(c.val[i])}
	}
	return bson.E{Key: aggregateCounters[i], Value: int32(0)}
}

// aggKey groups on native values; only distinct documents are hashed.
// Every non-finite bucket hashes to the same JSON null.
type aggKey struct {
	channel                 string
	session                 bson.ObjectID
	scope, kind, key, actor string
	bucket                  float64
}

func keyBucket(b float64) float64 {
	if math.IsNaN(b) || math.IsInf(b, 0) {
		return math.Inf(1)
	}
	return b
}

// change is one aggregate's contribution from one batch.
type change struct {
	id         string
	key        aggKey
	bucket     float64 // the first row's value, which $setOnInsert stores
	label      string
	inc        counters
	firstAt    time.Time
	messageAt  time.Time
	hasMessage bool
	expiresAt  time.Time
}

// receipt is a distinct chatter record for one chart bucket. Like the source
// reduction, the last row in batch order supplies its expiry.
type receipt struct {
	id        string
	channel   string
	session   bson.ObjectID
	actor     string
	bucket    float64
	expiresAt time.Time
	chart     *change

	// Set by the writer: whether this sequence created it, and its stored expiry.
	counted   bool
	persisted time.Time
}

type plan struct {
	changes  []*change
	receipts []*receipt
}

// sortRows puts replayed rows in the pending query's order, so labels and
// expiries reduce exactly as in the first attempt.
func sortRows(rows []activityRow) {
	slices.SortFunc(rows, func(a, b activityRow) int {
		if c := a.OccurredAt.Compare(b.OccurredAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// planBatch reduces rows in order, exactly like the source projection.
func planBatch(rows []activityRow) *plan {
	p := &plan{}
	changes := make(map[aggKey]*change, 2*len(rows)+2)
	receipts := map[aggKey]*receipt{}
	add := func(row *activityRow, scope, kind, key, actor string, bucket float64, inc counters, label string) *change {
		k := aggKey{channel: row.ChannelID, session: row.SessionID, scope: scope, kind: kind, key: key, actor: actor, bucket: keyBucket(bucket)}
		c := changes[k]
		if c == nil {
			c = &change{id: Hash(row.ChannelID, row.SessionID.Hex(), scope, kind, key, actor, bucket), key: k, bucket: bucket,
				label: label, firstAt: row.OccurredAt, expiresAt: row.ExpiresAt}
			changes[k] = c
			p.changes = append(p.changes, c)
		}
		c.inc.merge(&inc)
		if row.OccurredAt.Before(c.firstAt) {
			c.firstAt = row.OccurredAt
		}
		if row.Kind == "message" && (!c.hasMessage || row.OccurredAt.Before(c.messageAt)) {
			c.messageAt, c.hasMessage = row.OccurredAt, true
		}
		if row.ExpiresAt.After(c.expiresAt) {
			c.expiresAt = row.ExpiresAt
		}
		return c
	}
	pair := func(a int, av float64, b int, bv float64) (m counters) {
		m.add(a, av)
		m.add(b, bv)
		return m
	}
	for i := range rows {
		row := &rows[i]
		bucket := bucketOf(row.Offset)
		var metric counters
		switch row.Kind {
		case "message":
			metric.add(cMessages, 1)
			total := 0.0
			for _, e := range row.Emotes {
				total += e.Count
			}
			metric.add(cEmotes, total)
			emoteMessages := 0.0
			if len(row.Emotes) > 0 {
				emoteMessages = 1
			}
			metric.add(cEmoteMessages, emoteMessages)
			for _, e := range row.Emotes {
				add(row, "rank", "emote", e.Key, "", -1, pair(cCount, e.Count, cMessages, 1), e.Label)
				if row.Actor != "" {
					add(row, "actor", "emote", e.Key, row.Actor, -1, pair(cCount, e.Count, cMessages, 1), either(row.ActorLabel, row.Actor))
				}
			}
		case "command":
			metric.add(cCommands, 1)
			failures := 0.0
			if row.Outcome == "error" {
				failures = 1
			}
			add(row, "rank", "command", row.Key, "", -1, pair(cCount, 1, cFailures, failures), either(row.Label, row.Key))
			if row.Actor != "" {
				add(row, "actor", "command", row.Key, row.Actor, -1, pair(cCount, 1, cFailures, failures), either(row.ActorLabel, row.Actor))
			}
		case "raid":
			metric.add(cRaids, 1)
		case "redemption", "follow", "sub", "gift", "bits":
			quantity := 1.0
			if row.Value != nil {
				quantity = *row.Value
			}
			metric.add(kindCounter[row.Kind], quantity)
		}
		chart := add(row, "chart", "", "", "", bucket, metric, "")
		add(row, "summary", "", "", "", -1, metric, "")
		// Distinct chatter receipts are bounded scalar records, never an array in a session document.
		if row.Kind == "message" && row.Actor != "" && row.Actor != BotAccountID {
			k := aggKey{channel: row.ChannelID, session: row.SessionID, scope: "distinct", actor: row.Actor, bucket: keyBucket(bucket)}
			r := receipts[k]
			if r == nil {
				r = &receipt{id: Hash(row.ChannelID, row.SessionID.Hex(), "distinct", row.Actor, bucket), channel: row.ChannelID,
					session: row.SessionID, actor: row.Actor, chart: chart}
				receipts[k] = r
				p.receipts = append(p.receipts, r)
			}
			r.bucket, r.expiresAt = bucket, row.ExpiresAt
		}
	}
	return p
}

func either(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

var kindCounter = map[string]int{"redemption": cRedemptions, "follow": cFollows, "sub": cSubs, "gift": cSubs, "bits": cBits}

// guard applies a sequence to an aggregate at most once, like the source.
func (c *change) guard(seq float64) bson.D {
	// lastSeq is numeric or absent on legacy documents.
	return bson.D{{Key: "_id", Value: c.id}, {Key: "lastSeq", Value: bson.D{{Key: "$not", Value: bson.D{{Key: "$gte", Value: Num(seq)}}}}}}
}

// with adds the distinct chatters this sequence created to a chart's counts.
func (c *change) with(chatters float64) counters {
	inc := c.inc
	if chatters > 0 {
		inc.add(cChatters, chatters)
	}
	return inc
}

// update is the source's guarded upsert.
func (c *change) update(seq float64, at time.Time, chatters float64) bson.D {
	inc := c.with(chatters)
	insert := append(make(bson.D, 0, 8+nCounters), bson.D{
		{Key: "channelID", Value: c.key.channel}, {Key: "session_id", Value: c.key.session}, {Key: "scope", Value: c.key.scope},
		{Key: "kind", Value: c.key.kind}, {Key: "key", Value: c.key.key}, {Key: "actor", Value: c.key.actor}, {Key: "bucket", Value: Num(c.bucket)},
		{Key: "label", Value: c.label}}...)
	for i, name := range aggregateCounters {
		if !inc.has(i) {
			insert = append(insert, bson.E{Key: name, Value: int32(0)})
		}
	}
	update := bson.D{{Key: "$setOnInsert", Value: insert}}
	if inc.n > 0 {
		update = append(update, bson.E{Key: "$inc", Value: inc.doc()})
	}
	minimum := bson.D{{Key: "firstAt", Value: c.firstAt}}
	if c.hasMessage {
		minimum = append(minimum, bson.E{Key: "messageStartedAt", Value: c.messageAt})
	}
	return append(update,
		bson.E{Key: "$set", Value: bson.D{{Key: "lastSeq", Value: Num(seq)}, {Key: "updatedAt", Value: at}}},
		bson.E{Key: "$min", Value: minimum}, bson.E{Key: "$max", Value: bson.D{{Key: "expiresAt", Value: c.expiresAt}}})
}

// document is the aggregate that update creates when none exists. MongoDB
// 5.0+ applies update operators to new fields in lexicographic order, so the
// fields follow that order after _id.
func (c *change) document(seq float64, at time.Time, chatters float64) bson.D {
	inc := c.with(chatters)
	d := make(bson.D, 0, 26)
	d = append(d, bson.E{Key: "_id", Value: c.id}, bson.E{Key: "actor", Value: c.key.actor}, inc.field(cBits),
		bson.E{Key: "bucket", Value: Num(c.bucket)}, bson.E{Key: "channelID", Value: c.key.channel}, inc.field(cChatters),
		inc.field(cCommands), inc.field(cCount), inc.field(cEmoteMessages), inc.field(cEmotes),
		bson.E{Key: "expiresAt", Value: c.expiresAt}, inc.field(cFailures), bson.E{Key: "firstAt", Value: c.firstAt}, inc.field(cFollows),
		bson.E{Key: "key", Value: c.key.key}, bson.E{Key: "kind", Value: c.key.kind}, bson.E{Key: "label", Value: c.label},
		bson.E{Key: "lastSeq", Value: Num(seq)})
	if c.hasMessage {
		d = append(d, bson.E{Key: "messageStartedAt", Value: c.messageAt})
	}
	return append(d, inc.field(cMessages), inc.field(cRaids), inc.field(cRedemptions), bson.E{Key: "scope", Value: c.key.scope},
		bson.E{Key: "session_id", Value: c.key.session}, inc.field(cSubs), bson.E{Key: "updatedAt", Value: at})
}

// document is the receipt the source's $setOnInsert upsert creates, with
// the same lexicographic field order.
func (r *receipt) document(seq float64) bson.D {
	var zero counters
	return bson.D{
		{Key: "_id", Value: r.id}, {Key: "actor", Value: r.actor}, zero.field(cBits), {Key: "bucket", Value: Num(r.bucket)},
		{Key: "channelID", Value: r.channel}, zero.field(cChatters), zero.field(cCommands), zero.field(cCount),
		zero.field(cEmoteMessages), zero.field(cEmotes), {Key: "expiresAt", Value: r.expiresAt}, zero.field(cFailures),
		{Key: "firstSeq", Value: Num(seq)}, zero.field(cFollows), {Key: "key", Value: ""}, {Key: "kind", Value: "message"},
		{Key: "lastSeq", Value: int32(0)}, zero.field(cMessages), zero.field(cRaids), zero.field(cRedemptions),
		{Key: "scope", Value: "distinct"}, {Key: "session_id", Value: r.session}, zero.field(cSubs),
	}
}

// receiptCache remembers persisted receipts with their exact stored expiry.
// Two bounded generations: a full current map becomes the previous one.
type receiptCache struct{ cur, prev map[string]time.Time }

const (
	receiptCacheSize = 4096
	// Covers the TTL monitor's 60-second sweep and clock skew.
	receiptMargin = 2 * time.Minute
)

// known returns the stored expiry of a receipt that certainly still exists at now.
func (c *receiptCache) known(id string, now time.Time) (time.Time, bool) {
	at, ok := c.cur[id]
	if !ok {
		at, ok = c.prev[id]
	}
	if !ok || !at.After(now.Add(receiptMargin)) {
		return time.Time{}, false
	}
	return at, true
}

func (c *receiptCache) put(id string, at time.Time) {
	if c.cur == nil {
		c.cur = make(map[string]time.Time, 64)
	}
	if _, ok := c.cur[id]; !ok && len(c.cur) >= receiptCacheSize {
		c.prev, c.cur = c.cur, make(map[string]time.Time, 64)
	}
	c.cur[id] = at
}

func (c *receiptCache) clear() { c.cur, c.prev = nil, nil }
