package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func driverDecode(t *testing.T, raw []byte) bson.M {
	t.Helper()
	var m bson.M
	dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(raw)))
	dec.DefaultDocumentM()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func everyType() bson.M {
	decimal, _ := bson.ParseDecimal128("1.5")
	return bson.M{"null": nil, "text": "東京 🌗", "empty": "", "yes": true, "no": false, "int": int32(-7), "long": int64(1 << 60), "double": 1.25,
		"at": bson.DateTime(-1), "id": bson.NewObjectID(), "doc": bson.M{"a": bson.M{}, "b": bson.A{bson.M{"c": bson.A{}}, "x", nil}}, "list": bson.A{},
		"decimal": decimal, "binary": bson.Binary{Subtype: 4, Data: []byte{1, 2}}, "regex": bson.Regex{Pattern: "^a", Options: "i"},
		"stamp": bson.Timestamp{T: 1, I: 2}, "min": bson.MinKey{}, "max": bson.MaxKey{}, "code": bson.JavaScript("x"), "symbol": bson.Symbol("s"),
		"scope": bson.CodeWithScope{Code: "x", Scope: bson.M{"n": int32(1)}}, "undefined": bson.Undefined{}}
}

func TestDecodeMatchesDriver(t *testing.T) {
	raw, err := bson.Marshal(everyType())
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := driverDecode(t, raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
	for n := range len(raw) {
		if _, err := decodeDocument(raw[:n]); err == nil {
			t.Fatal("truncated document accepted at", n)
		}
	}
}

// eventFromMap is the decoder that the retained events were written against.
func eventFromMap(m bson.M) Event {
	e := Event{EventKey: str(m["eventKey"]), Source: str(m["source"]), SourceEventID: str(m["sourceEventId"]), Type: str(m["type"]), Topic: str(m["topic"]),
		ChannelID: str(m["channelID"]), OwnerUserID: str(m["ownerUserId"]), StreamID: str(m["streamID"]), Subject: doc(m["subject"]), Payload: doc(m["payload"]), Metadata: doc(m["metadata"])}
	e.ID, _ = m["_id"].(bson.ObjectID)
	if n, ok := number(m["schemaVersion"]); ok && validCount(n, 1) {
		e.SchemaVersion = int(n)
	}
	for _, k := range []string{"channelID", "streamID", "ownerUserId"} {
		if v, ok := m[k]; ok && !text(v) {
			e.invalid = k
		}
	}
	if has(m, "subject") && e.Subject == nil {
		e.invalid = "subject"
	}
	if e.Metadata == nil {
		if m["metadata"] != nil {
			e.invalid = "metadata"
		}
		e.Metadata = bson.M{}
	}
	times := []*time.Time{&e.OccurredAt, &e.JournaledAt, &e.ExpiresAt}
	for i, k := range []string{"occurredAt", "journaledAt", "expiresAt"} {
		if d, ok := m[k].(bson.DateTime); ok {
			*times[i] = d.Time().UTC()
		} else {
			e.invalid = k
		}
	}
	return e
}

func TestEventDecodeKeepsItsContract(t *testing.T) {
	base := func() bson.M {
		raw, _ := bson.Marshal(followEvent())
		m := driverDecode(t, raw)
		m["ownerUserId"], m["streamID"] = bson.NewObjectID().Hex(), "880"
		return m
	}
	check := func(m bson.M) {
		t.Helper()
		raw, err := bson.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		got := Event{Type: "left over", invalid: "left over"}
		if err = got.UnmarshalBSON(raw); err != nil {
			t.Fatal(err)
		}
		if want := eventFromMap(driverDecode(t, raw)); !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %+v\nwant %+v", got, want)
		}
	}
	check(base())
	// Give every field every type, drop it, and combine violations.
	for key := range base() {
		for _, value := range everyType() {
			m := base()
			m[key] = value
			check(m)
			m["channelID"], m["metadata"] = " padded", "text"
			check(m)
		}
		m := base()
		delete(m, key)
		check(m)
	}
	for _, version := range []any{int32(0), int64(1 << 60), 1.0, 1.5, math.NaN(), -1.0, 1e300} {
		m := base()
		m["schemaVersion"] = version
		check(m)
	}
}

// archived is what a row looks like as a receipt.
func archived(t *testing.T, raw bson.Raw) bson.M {
	t.Helper()
	receipt := bson.Raw(appendReceipt([]byte("before"), raw)[len("before"):])
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	return driverDecode(t, receipt)
}

func TestNewDeliveryMatchesInitial(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 123456789, time.UTC)
	e := followEvent()
	item := newDelivery("test", &e, now)
	got := archived(t, item.raw)
	if got["_id"] != item.d.ID || item.d.ID.IsZero() {
		t.Fatal("identity")
	}
	delete(got, "_id")
	if want := normal(initial("test", e, now)); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	decoded, err := newQueueItem(item.raw)
	if err != nil || !reflect.DeepEqual(decoded, item) || item.due() != now.UnixMilli() {
		t.Fatalf("%+v\n%+v %v", decoded, item, err)
	}
	for _, field := range []string{"attempts", "replayCount"} {
		if n, ok := item.raw.Lookup(field).Int32OK(); !ok || n != 0 {
			t.Fatal("missing rollback counter", field)
		}
	}
	if len(item.raw) > 310 {
		t.Error("a fresh row grew to", len(item.raw), "bytes")
	}
}

// Run random deliveries through every change that the worker makes. The row
// must hold the same receipt as a plain Mongo update would have left.
func TestChangesMatchMongoUpdates(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s := &Store{MaxAttempts: 5, Lease: time.Minute}
	e := followEvent()
	for round := range 400 {
		var item *queueItem
		switch round % 3 {
		case 0:
			item = newDelivery("test", &e, now)
		default: // from an older version or from Mongo, in any order
			row := initial("test", e, now)
			row["_id"], row["replayCount"], row["lastReplayedAt"], row["lastError"] = bson.NewObjectID(), int32(round%2), now, "earlier"
			if round%3 == 2 {
				for k, v := range everyType() {
					row["unknown."+k] = v
				}
				delete(row, "lastReplayedAt")
			}
			raw, _ := bson.Marshal(row)
			var err error
			if item, err = newQueueItem(raw); err != nil {
				t.Fatal(err)
			}
		}
		model := archived(t, item.raw)
		for range 1 + random.IntN(8) {
			now = now.Add(time.Duration(random.IntN(5000)) * time.Millisecond / 3)
			var set bson.M
			attempts := 0
			switch random.IntN(6) {
			case 0, 1:
				_, set = s.lease(item.d, now)
				attempts = 1
			case 2:
				set = bson.M{"lockedUntil": now.Add(s.Lease), "updatedAt": now}
			case 3:
				set, _ = outcome(e, nil, 1, 5, now, int64(random.IntN(2)))
			case 4:
				var refund bool
				if set, refund = outcome(e, []error{Missing("owner:x"), errors.New("東京"), invalid("x")}[random.IntN(3)], 1+random.IntN(5), 5, now, 7); refund && item.d.Attempts > 0 {
					attempts = -1
				}
			case 5:
				set = policyResult("skipped", "too old", now, nil)
			}
			next, err := item.change(set, attempts)
			if set["status"] == "succeeded" && err == nil {
				fast := item.succeeded(now, set["lastAttemptDurationMs"].(int64))
				if !reflect.DeepEqual(fast, next) {
					t.Fatal("direct completion differs from the outcome update")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range normal(set) {
				model[k] = v
			}
			model["attempts"] = model["attempts"].(int32) + int32(attempts)
			model["queueRevision"] = item.revision + 1
			if got := archived(t, next.raw); !reflect.DeepEqual(got, model) {
				t.Fatalf("got  %v\nwant %v", got, model)
			}
			// Memory holds what the next reader decodes.
			decoded, err := newQueueItem(next.raw)
			if err != nil || !reflect.DeepEqual(&decoded.snapshot, next) {
				t.Fatalf("got  %+v\nwant %+v %v", decoded, next, err)
			}
			if bytes.HasPrefix(next.raw, item.identity()) || bytes.HasPrefix(item.raw, next.identity()) || !bytes.HasPrefix(next.raw, next.identity()) {
				t.Fatal("a script can't tell the two states apart")
			}
			item.snapshot = *next
		}
	}
	item := newDelivery("test", &e, now)
	for _, set := range []bson.M{{"consumer": "x"}, {"status": 1}, {"lockedUntil": "soon"}, {"leaseToken": 5}, {"firstAttemptAt": nil}} {
		if _, err := item.change(set, 0); err == nil {
			t.Error("accepted", set)
		}
	}
}

func TestOnlyAWholeHeadIsCompared(t *testing.T) {
	id, now := bson.NewObjectID(), bson.DateTime(5)
	base := bson.D{{Key: "_id", Value: id}, {Key: "status", Value: "pending"}, {Key: "updatedAt", Value: now}, {Key: "attempts", Value: 1},
		{Key: "consumer", Value: "a"}, {Key: "topic", Value: "domain"}, {Key: "eventID", Value: id}}
	for i, test := range []struct {
		row  bson.D
		head bool
	}{
		{base, true},
		{append(slices.Clone(base), bson.E{Key: "extra", Value: 1}), true},
		{append(slices.Clone(base), bson.E{Key: "leaseToken", Value: "x"}), false},
		{append(slices.Clone(base), bson.E{Key: "attempts", Value: 2}), false},
		{append(slices.Clone(base[1:]), base[0]), false},
		{append(bson.D{base[2], base[0], base[1]}, base[3:]...), false},
		{append(slices.Clone(base[:2]), base[3:]...), false}, // no updatedAt
	} {
		raw, _ := bson.Marshal(test.row)
		item, err := newQueueItem(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(item.identity()) < len(raw); got != test.head {
			t.Errorf("row %d: head %t", i, got)
		}
	}
}

func TestInsertCommandHoldsCompleteReceipts(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var items []*queueItem
	for i := range 12 {
		e := followEvent()
		e.EventKey = strings.Repeat("k", i+1)
		items = append(items, newDelivery("test", &e, now))
	}
	raw := insertCommand(receiptCollection, items)
	if err := raw.Validate(); err != nil {
		t.Fatal(err)
	}
	want, _ := bson.Marshal(bson.D{{Key: "insert", Value: receiptCollection}, {Key: "documents", Value: func() (docs bson.A) {
		for _, item := range items {
			docs = append(docs, bson.Raw(appendReceipt(nil, item.raw)))
		}
		return docs
	}()}, {Key: "ordered", Value: false}, {Key: "writeConcern", Value: bson.D{{Key: "w", Value: 1}, {Key: "j", Value: true}}}})
	if !bytes.Equal(raw, want) {
		t.Fatal("not what the driver would encode")
	}
	sizes := func(items []*queueItem, size int) (out []int) {
		for chunk := range insertChunks(items, size) {
			out = append(out, len(chunk))
		}
		return out
	}
	if got := sizes(items, 5); !slices.Equal(got, []int{5, 5, 2}) {
		t.Fatal(got)
	}
	items[3].raw = make([]byte, archiveBytes)
	if got := sizes(items, 5); !slices.Equal(got, []int{3, 1, 5, 3}) || sizes(nil, 5) != nil {
		t.Fatal(got)
	}
}

func TestQueueRowRejectsBadFields(t *testing.T) {
	valid := bson.M{"_id": bson.NewObjectID(), "eventID": bson.NewObjectID(), "consumer": "a", "topic": "domain", "status": "pending"}
	raw, _ := bson.Marshal(valid)
	if item, err := newQueueItem(raw); err != nil || item.due() != 0 || item.replay != 0 {
		t.Fatal("sparse legacy row", err)
	}
	for _, bad := range []bson.M{{"_id": 1}, {"eventID": nil}, {"consumer": ""}, {"topic": 5}, {"status": 1}, {"attempts": "x"}, {"lockedUntil": "soon"}, {"leaseToken": 1}, {"replayCount": -1}, {"replayCount": 1.5}} {
		m := bson.M{}
		for k, v := range valid {
			m[k] = v
		}
		for k, v := range bad {
			m[k] = v
		}
		raw, _ := bson.Marshal(m)
		if _, err := newQueueItem(raw); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestJSONSizesMatchEncoder(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	numbers := []float64{0, math.Copysign(0, -1), 1, -1, 1e-6, 9.99e-7, -1.5e-9, 1e-10, 5e-324, maxSafe, -maxSafe, 0.1, 123456.789}
	for range 20000 {
		numbers = append(numbers, (random.Float64()-0.5)*math.Pow(10, float64(random.IntN(40)-24)), float64(random.Int64N(1<<53)))
	}
	for _, n := range numbers {
		if b, _ := json.Marshal(n); numberSize(n) != len(b) {
			t.Fatalf("%s has size %d", b, numberSize(n))
		}
	}
	encoded := func(s string) int { // without HTML escaping
		var out strings.Builder
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		return out.Len() - 1
	}
	for _, s := range []string{"", "plain", "\"\\\b\f\n\r\t", "\x00\x1f\x7f", "東京 🌗", "é\n"} {
		if got := quotedSize(s); got != encoded(s) {
			t.Errorf("%q: %d want %d", s, got, encoded(s))
		}
	}
	if quotedSize("\xff") <= maxJSON || quotedSize(strings.Repeat("a", maxJSON+1)) <= maxJSON {
		t.Fatal("invalid text accepted")
	}
}
