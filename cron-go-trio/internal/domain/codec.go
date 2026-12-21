package domain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

// The queue decodes, compares and rewrites the same few row fields for every
// delivery, and one journal document per consumer. Walk their bytes directly:
// decoding through maps cost more than the work itself. Results are the same
// as the driver's. Anything unusual still goes through the driver.

var errMalformed = errors.New("malformed domain BSON document")

// documentBody returns the elements of one document, without its frame.
func documentBody(raw []byte) ([]byte, bool) {
	size, rest, ok := bsoncore.ReadLength(raw)
	if !ok || size < 5 || int(size) != len(raw) || raw[size-1] != 0 {
		return nil, false
	}
	return rest[:len(rest)-1], true
}

// element splits the first element off a document body. The key and value
// alias the document.
func element(body []byte) (key []byte, v bsoncore.Value, rest []byte, ok bool) {
	if len(body) < 2 {
		return nil, v, nil, false
	}
	end := bytes.IndexByte(body[1:], 0)
	if end < 0 {
		return nil, v, nil, false
	}
	v.Type = bsoncore.Type(body[0])
	data := body[end+2:]
	size := valueSize(v.Type, data)
	if size < 0 || size > len(data) {
		return nil, v, nil, false
	}
	v.Data = data[:size:size]
	return body[1 : 1+end], v, data[size:], true
}

func valueSize(t bsoncore.Type, data []byte) int {
	switch t {
	case bsoncore.TypeNull:
		return 0
	case bsoncore.TypeBoolean:
		return 1
	case bsoncore.TypeInt32:
		return 4
	case bsoncore.TypeDateTime, bsoncore.TypeInt64, bsoncore.TypeDouble:
		return 8
	case bsoncore.TypeObjectID:
		return 12
	case bsoncore.TypeString, bsoncore.TypeEmbeddedDocument, bsoncore.TypeArray:
		if len(data) < 4 {
			return -1
		}
		size := int(int32(binary.LittleEndian.Uint32(data)))
		if t == bsoncore.TypeString {
			size += 4
		}
		if size < 5 || size > len(data) || data[size-1] != 0 {
			return -1
		}
		return size
	}
	v, _, ok := bsoncore.ReadValue(data, t)
	if !ok {
		return -1
	}
	return len(v.Data)
}

// eachElement visits the top-level elements of one document in stored order.
func eachElement(raw []byte, visit func(key []byte, v bsoncore.Value) error) error {
	body, ok := documentBody(raw)
	for ok && len(body) > 0 {
		var key []byte
		var v bsoncore.Value
		if key, v, body, ok = element(body); ok {
			if err := visit(key, v); err != nil {
				return err
			}
		}
	}
	if !ok {
		return errMalformed
	}
	return nil
}

func decodeDocument(raw []byte) (bson.M, error) {
	m := bson.M{}
	err := eachElement(raw, func(key []byte, v bsoncore.Value) error {
		x, err := decodeValue(v)
		m[string(key)] = x
		return err
	})
	return m, err
}

func decodeArray(raw []byte) (bson.A, error) {
	a := bson.A{}
	err := eachElement(raw, func(_ []byte, v bsoncore.Value) error {
		x, err := decodeValue(v)
		a = append(a, x)
		return err
	})
	return a, err
}

func decodeValue(v bsoncore.Value) (any, error) {
	switch v.Type {
	case bsoncore.TypeNull:
		return nil, nil
	case bsoncore.TypeString:
		if s, ok := v.StringValueOK(); ok {
			return s, nil
		}
	case bsoncore.TypeBoolean:
		if len(v.Data) == 1 && v.Data[0] <= 1 {
			return v.Data[0] == 1, nil
		}
	case bsoncore.TypeInt32:
		if n, ok := v.Int32OK(); ok {
			return n, nil
		}
	case bsoncore.TypeInt64:
		if n, ok := v.Int64OK(); ok {
			return n, nil
		}
	case bsoncore.TypeDouble:
		if n, ok := v.DoubleOK(); ok {
			return n, nil
		}
	case bsoncore.TypeDateTime:
		if ms, ok := v.DateTimeOK(); ok {
			return bson.DateTime(ms), nil
		}
	case bsoncore.TypeObjectID:
		if id, ok := v.ObjectIDOK(); ok {
			return bson.ObjectID(id), nil
		}
	case bsoncore.TypeEmbeddedDocument:
		return decodeDocument(v.Data)
	case bsoncore.TypeArray:
		return decodeArray(v.Data)
	default:
		var m bson.M
		dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(wrapValue(v))))
		dec.DefaultDocumentM()
		err := dec.Decode(&m)
		return m["v"], err
	}
	return nil, errMalformed
}

func wrapValue(v bsoncore.Value) []byte {
	return bsoncore.BuildDocument(nil, bsoncore.AppendValueElement(nil, "v", v))
}

// integer accepts the numeric types that the driver decodes into an int.
func integer(v bsoncore.Value) (int64, bool) {
	switch v.Type {
	case bsoncore.TypeInt32:
		n, ok := v.Int32OK()
		return int64(n), ok
	case bsoncore.TypeInt64:
		return v.Int64OK()
	case bsoncore.TypeDouble:
		n, ok := v.DoubleOK()
		return int64(n), ok && math.Trunc(n) == n && math.Abs(n) <= maxSafe
	}
	return 0, false
}

// record holds the typed fields shared by a queue row and its Mongo receipt.
// Receipts written by the legacy store or by an operator may lack any of them.
type record struct {
	d                         delivery
	consumer, topic, eventKey string
	replay, revision          int64
	created, updated          bson.DateTime
	bad                       string // first field with an unexpected type
}

// A row in Valkey is one BSON document. This version writes its fields in
// three parts, and leaves out those that still have their initial value:
//
//	head     what tells one state of the row from the next
//	results  what else a claim or an outcome sets
//	kept     what never changes, or what this version doesn't know
//
// Every write moves the revision, so a script only has to compare the head.
// The previous version reads such rows as well: it doesn't rely on the order,
// and a missing field means its zero value there too.
type part int8

const (
	head part = iota
	results
	kept
)

// read takes over one field and returns the part it belongs to.
func (r *record) read(key []byte, v bsoncore.Value) part {
	at, ok := kept, true
	switch string(key) {
	case "_id":
		at = head
		r.d.ID, ok = objectID(v)
	case "status":
		at = head
		r.d.Status, ok = plainText(v)
	case "leaseToken":
		at = head
		var token string
		if token, ok = plainText(v); ok && v.Type != bsoncore.TypeNull {
			r.d.Token = &token
		}
	case "queueRevision":
		at = head
		r.revision, ok = whole(v)
	case "replayCount":
		at = head
		r.replay, ok = whole(v)
		ok = ok && r.replay >= 0
	case "updatedAt":
		at = head
		r.updated, ok = instant(v)
	case "attempts":
		at = results
		var n int64
		n, ok = whole(v)
		r.d.Attempts = int(n)
	case "firstAttemptAt":
		at = results
		var ms bson.DateTime
		if ms, ok = instant(v); ok && v.Type != bsoncore.TypeNull {
			first := ms.Time().UTC()
			r.d.FirstAttempt = &first
		}
	case "lockedUntil":
		at = results
		ok = readTime(v, &r.d.LockedUntil)
	case "nextAttemptAt":
		at = results
		ok = readTime(v, &r.d.NextAttempt)
	case "eventID":
		r.d.EventID, ok = objectID(v)
	case "consumer":
		r.consumer, ok = plainText(v)
	case "topic":
		r.topic, ok = plainText(v)
	case "eventKey":
		r.eventKey, ok = plainText(v)
	case "createdAt":
		r.created, ok = instant(v)
	default:
		if slices.Contains(resultFields, string(key)) {
			at = results
		}
	}
	if !ok && r.bad == "" {
		r.bad = string(key)
	}
	return at
}

// Results that only pass through the queue, on their way to the receipt.
var resultFields = []string{"completedAt", "lastAttemptDurationMs", "lastError", "lastErrorCode", "lastPrerequisiteKind", "lastDeadLetterError", "skipReason", "deadLetteredAt"}

// These accept null as a missing field.
func objectID(v bsoncore.Value) (bson.ObjectID, bool) {
	id, ok := v.ObjectIDOK()
	return id, ok || v.Type == bsoncore.TypeNull
}
func plainText(v bsoncore.Value) (string, bool) {
	s, ok := v.StringValueOK()
	return s, ok || v.Type == bsoncore.TypeNull
}
func whole(v bsoncore.Value) (int64, bool) {
	n, ok := integer(v)
	return n, ok || v.Type == bsoncore.TypeNull
}
func instant(v bsoncore.Value) (bson.DateTime, bool) {
	ms, ok := v.DateTimeOK()
	return bson.DateTime(ms), ok || v.Type == bsoncore.TypeNull
}
func readTime(v bsoncore.Value, dst *time.Time) bool {
	ms, ok := instant(v)
	if ok && v.Type != bsoncore.TypeNull {
		*dst = ms.Time().UTC()
	}
	return ok
}

func decodeRecord(raw []byte) (record, error) {
	var r record
	body, ok := documentBody(raw)
	for ok && len(body) > 0 {
		var key []byte
		var v bsoncore.Value
		if key, v, body, ok = element(body); ok {
			r.read(key, v)
		}
	}
	if !ok {
		return r, errMalformed
	}
	return r, nil
}

func (r *record) terminal() bool { return oneOf(r.d.Status, "succeeded", "dead", "skipped") }

// Both deadlines must have passed, including on rows from the legacy store.
func (r *record) due() int64 {
	if !r.d.LockedUntil.IsZero() || !r.d.NextAttempt.IsZero() {
		return max(r.d.LockedUntil.UnixMilli(), r.d.NextAttempt.UnixMilli())
	}
	// Newly dispatched work must not keep jumping ahead of overdue retries.
	return int64(r.updated)
}

// snapshot is one stored state of a row.
type snapshot struct {
	record
	raw bson.Raw
	// Where the head ends and the kept fields start. Zero for a row with
	// another layout: from an older version, or restored from its receipt.
	headEnd, keptAt int
}

func decodeSnapshot(raw bson.Raw) (*snapshot, error) {
	s := &snapshot{raw: raw}
	body, ok := documentBody(raw)
	last, stamped, ordered := head, false, true
	for ok && len(body) > 0 {
		offset := len(raw) - 1 - len(body)
		var key []byte
		var v bsoncore.Value
		if key, v, body, ok = element(body); !ok {
			break
		}
		at := s.read(key, v)
		if at < last || at == head && stamped {
			ordered = false
		}
		if last == head && at != head {
			s.headEnd = offset
		}
		if last != kept && at == kept {
			s.keptAt = offset
		}
		last, stamped = max(last, at), stamped || string(key) == "updatedAt"
	}
	if !ok {
		return nil, errMalformed
	}
	if !ordered || !stamped || last != kept {
		s.headEnd, s.keptAt = 0, 0
	}
	return s, nil
}

// identity is what a script compares with the start of the stored row. It
// includes the length of the document.
func (s *snapshot) identity() []byte {
	if s.headEnd > 0 {
		return s.raw[:s.headEnd]
	}
	return s.raw
}

// parts returns the encoded results and kept fields.
func (s *snapshot) parts() (old, rest []byte) {
	if s.headEnd > 0 {
		return s.raw[s.headEnd:s.keptAt], s.raw[s.keptAt : len(s.raw)-1]
	}
	var r record
	for body, _ := documentBody(s.raw); len(body) > 0; {
		key, v, tail, ok := element(body)
		if !ok {
			break // not after it was decoded
		}
		switch field := body[:len(body)-len(tail)]; r.read(key, v) {
		case results:
			old = append(old, field...)
		case kept:
			rest = append(rest, field...)
		}
		body = tail
	}
	return old, rest
}

// closeDocument ends the document that begins at start with room for its size.
func closeDocument(dst []byte, start int) []byte {
	dst = append(dst, 0)
	binary.LittleEndian.PutUint32(dst[start:], uint32(len(dst)-start))
	return dst
}

func (s *snapshot) appendHead(dst []byte) []byte {
	dst = bsoncore.AppendObjectIDElement(dst, "_id", s.d.ID)
	dst = bsoncore.AppendStringElement(dst, "status", s.d.Status)
	if s.d.Token != nil {
		dst = bsoncore.AppendStringElement(dst, "leaseToken", *s.d.Token)
	}
	if s.revision != 0 {
		dst = bsoncore.AppendInt64Element(dst, "queueRevision", s.revision)
	}
	// A previous worker archives queue rows verbatim on rollback. Keep the
	// required counters present even at zero.
	dst = appendInt(dst, "replayCount", s.replay)
	dst = bsoncore.AppendDateTimeElement(dst, "updatedAt", int64(s.updated))
	s.headEnd = len(dst)
	return dst
}

// newDelivery is the row of a delivery that nobody has claimed yet.
func newDelivery(consumer string, e *Event, now time.Time) *queueItem {
	s := snapshot{record: record{d: delivery{ID: bson.NewObjectID(), EventID: e.ID, Status: "pending"},
		consumer: consumer, topic: e.Topic, eventKey: e.EventKey}}
	s.created = bson.NewDateTimeFromTime(now)
	s.updated = s.created
	dst := s.appendHead(make([]byte, 4, 240+len(consumer)+len(e.Topic)+len(e.EventKey)))
	dst = s.appendAttempt(dst)
	s.keptAt = len(dst)
	dst = bsoncore.AppendNullElement(dst, "lastReplayedAt")
	dst = bsoncore.AppendStringElement(dst, "consumer", consumer)
	dst = bsoncore.AppendStringElement(dst, "topic", e.Topic)
	dst = bsoncore.AppendObjectIDElement(dst, "eventID", e.ID)
	dst = bsoncore.AppendStringElement(dst, "eventKey", e.EventKey)
	dst = bsoncore.AppendDateTimeElement(dst, "expiresAt", int64(bson.NewDateTimeFromTime(e.ExpiresAt)))
	dst = bsoncore.AppendDateTimeElement(dst, "createdAt", int64(s.created))
	s.raw = closeDocument(dst, 0)
	return &queueItem{snapshot: s, field: deliveryField(consumer, e.ID)}
}

// succeeded is the common outcome. It replaces every result field, so it
// can copy the immutable portion directly without building an update map.
func (s *snapshot) succeeded(at time.Time, ms int64) *snapshot {
	next := &snapshot{record: s.record}
	next.d.Status = "succeeded"
	next.d.Token = nil
	next.d.NextAttempt = time.Time{}
	next.d.LockedUntil = time.Time{}
	next.revision++
	next.updated = bson.NewDateTimeFromTime(at)
	_, rest := s.parts()
	dst := next.appendHead(make([]byte, 4, len(s.raw)+64))
	dst = next.appendAttempt(dst)
	dst = bsoncore.AppendDateTimeElement(dst, "completedAt", at.UnixMilli())
	dst = bsoncore.AppendInt64Element(dst, "lastAttemptDurationMs", ms)
	next.keptAt = len(dst)
	next.raw = closeDocument(append(dst, rest...), 0)
	return next
}

func (next *snapshot) appendAttempt(dst []byte) []byte {
	dst = appendInt(dst, "attempts", int64(next.d.Attempts))
	if at := next.d.FirstAttempt; at != nil {
		dst = bsoncore.AppendDateTimeElement(dst, "firstAttemptAt", at.UnixMilli())
	}
	return dst
}

// change returns the state that a guarded write would leave behind. Fields
// that this version doesn't know keep their exact bytes.
func (s *snapshot) change(set bson.M, attempts int) (*snapshot, error) {
	next := &snapshot{record: s.record}
	next.revision++
	next.d.Attempts += attempts
	for key, value := range set {
		ok := true
		switch key {
		case "status":
			next.d.Status, ok = value.(string)
		case "leaseToken":
			next.d.Token = nil
			if token, is := value.(string); is {
				next.d.Token = &token
			} else {
				ok = value == nil
			}
		case "firstAttemptAt":
			var first time.Time
			ok = setTime(&first, value) && !first.IsZero()
			next.d.FirstAttempt = &first
		case "lockedUntil":
			ok = setTime(&next.d.LockedUntil, value)
		case "nextAttemptAt":
			ok = setTime(&next.d.NextAttempt, value)
		case "updatedAt":
			var at time.Time
			ok = setTime(&at, value)
			next.updated = bson.NewDateTimeFromTime(at)
		default:
			ok = slices.Contains(resultFields, key)
		}
		if !ok {
			return nil, errors.New("cannot set domain delivery field " + key)
		}
	}
	old, rest := s.parts()
	dst := next.appendHead(make([]byte, 4, len(s.raw)+160))
	dst = next.appendAttempt(dst)
	if at := next.d.LockedUntil; !at.IsZero() {
		dst = bsoncore.AppendDateTimeElement(dst, "lockedUntil", at.UnixMilli())
	}
	if at := next.d.NextAttempt; !at.IsZero() {
		dst = bsoncore.AppendDateTimeElement(dst, "nextAttemptAt", at.UnixMilli())
	}
	for len(old) > 0 {
		key, _, tail, ok := element(old)
		if !ok {
			return nil, errMalformed
		}
		if _, replaced := set[string(key)]; !replaced && slices.Contains(resultFields, string(key)) {
			dst = append(dst, old[:len(old)-len(tail)]...)
		}
		old = tail
	}
	for _, key := range resultFields {
		if value := set[key]; value != nil && value != "" {
			var err error
			if dst, err = appendField(dst, key, value); err != nil {
				return nil, err
			}
		}
	}
	next.keptAt = len(dst)
	next.raw = closeDocument(append(dst, rest...), 0)
	return next, nil
}

// setTime keeps the precision that the encoded row has.
func setTime(dst *time.Time, value any) bool {
	*dst = time.Time{}
	at, ok := value.(time.Time)
	if ok {
		*dst = time.UnixMilli(at.UnixMilli()).UTC()
	}
	return ok || value == nil
}

func appendInt(dst []byte, key string, n int64) []byte {
	if n >= math.MinInt32 && n <= math.MaxInt32 {
		return bsoncore.AppendInt32Element(dst, key, int32(n))
	}
	return bsoncore.AppendInt64Element(dst, key, n)
}

// appendField encodes one value exactly as the driver encodes it in a bson.M.
func appendField(dst []byte, key string, value any) ([]byte, error) {
	switch x := value.(type) {
	case string:
		return bsoncore.AppendStringElement(dst, key, x), nil
	case int64:
		return bsoncore.AppendInt64Element(dst, key, x), nil
	case time.Time:
		return bsoncore.AppendDateTimeElement(dst, key, x.UnixMilli()), nil
	}
	t, data, err := bson.MarshalValue(value)
	if err != nil {
		return dst, err
	}
	return bsoncore.AppendValueElement(dst, key, bsoncore.Value{Type: bsoncore.Type(t), Data: data}), nil
}

// Readers of the receipts expect these fields even at their initial value.
var receiptDefaults, receiptFieldNumber = func() ([][]byte, map[string]int) {
	var elements [][]byte
	number := map[string]int{}
	add := func(name string, element []byte) {
		number[name] = len(elements)
		elements = append(elements, element)
	}
	for _, name := range []string{"attempts", "replayCount"} {
		add(name, bsoncore.AppendInt32Element(nil, name, 0))
	}
	for _, name := range []string{"lastError", "lastErrorCode", "lastPrerequisiteKind", "lastDeadLetterError", "skipReason"} {
		add(name, bsoncore.AppendStringElement(nil, name, ""))
	}
	for _, name := range []string{"leaseToken", "nextAttemptAt", "lockedUntil", "firstAttemptAt", "completedAt", "lastAttemptDurationMs", "deadLetteredAt", "lastReplayedAt"} {
		add(name, bsoncore.AppendNullElement(nil, name))
	}
	return elements, number
}()

// appendReceipt appends the complete Mongo document for a decoded row.
func appendReceipt(dst []byte, raw bson.Raw) []byte {
	start := len(dst)
	dst = append(dst, raw[:len(raw)-1]...)
	present := 0
	for body, _ := documentBody(raw); len(body) > 0; {
		key, _, rest, ok := element(body)
		if !ok {
			break
		}
		if i, ok := receiptFieldNumber[string(key)]; ok {
			present |= 1 << i
		}
		body = rest
	}
	for i, field := range receiptDefaults {
		if present&(1<<i) == 0 {
			dst = append(dst, field...)
		}
	}
	return closeDocument(dst, start)
}

// Space for the defaults and for the array index of one document.
const receiptOverhead = 384

// insertCommand holds complete receipts for one unordered, journaled insert.
func insertCommand(collection string, rows []*queueItem) bson.Raw {
	size := 256
	for _, row := range rows {
		size += len(row.raw) + receiptOverhead
	}
	dst := bsoncore.AppendStringElement(make([]byte, 4, size), "insert", collection)
	documents, dst := bsoncore.AppendArrayElementStart(dst, "documents")
	for i, row := range rows {
		dst = append(dst, byte(bsoncore.TypeEmbeddedDocument))
		dst = append(strconv.AppendInt(dst, int64(i), 10), 0)
		dst = appendReceipt(dst, row.raw)
	}
	dst, _ = bsoncore.AppendArrayEnd(dst, documents)
	dst = bsoncore.AppendBooleanElement(dst, "ordered", false)
	concern, dst := bsoncore.AppendDocumentElementStart(dst, "writeConcern")
	dst = bsoncore.AppendBooleanElement(bsoncore.AppendInt32Element(dst, "w", 1), "j", true)
	dst, _ = bsoncore.AppendDocumentEnd(dst, concern)
	return closeDocument(dst, 0)
}
