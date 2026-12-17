package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const activityBotID = "698614112"

// activityClock implements core.Clock with a controllable business clock and
// real timers so watchdogs and heartbeats never fire prematurely.
type activityClock struct {
	mu  sync.Mutex
	now time.Time
}

func activityNewClock(t time.Time) *activityClock {
	return &activityClock{now: t.UTC()}
}

func (c *activityClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *activityClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t.UTC()
	c.mu.Unlock()
}

func (c *activityClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d).UTC()
	c.mu.Unlock()
}

func (c *activityClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *activityClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

// activitySHA256JSON matches Node's createHash('sha256').update(JSON.stringify(parts)).digest('hex')
// without HTML escaping.
func activitySHA256JSON(parts ...any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parts); err != nil {
		panic(fmt.Sprintf("activitySHA256JSON: %v", err))
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func activityDayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func activityRangeStart(days int, now time.Time) time.Time {
	return activityDayStart(now).AddDate(0, 0, -(days - 1))
}

func activityISO(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// activitySafeTodayTime returns a timestamp <= now that is guaranteed to fall
// on the same UTC calendar day as now (even just after 00:00:00 UTC).
func activitySafeTodayTime(now time.Time) time.Time {
	u := now.UTC().Truncate(time.Millisecond)
	start := activityDayStart(u)
	if u.Sub(start) >= 2*time.Minute {
		return u.Add(-time.Minute)
	}
	return start
}

func activityFindRaw(ctx context.Context, coll *mongo.Collection, filter any) (bson.Raw, error) {
	raw, err := coll.FindOne(ctx, filter).Raw()
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func activityFindAllRaw(ctx context.Context, coll *mongo.Collection, filter any, sortSpec bson.D) ([]bson.Raw, error) {
	opts := options.Find()
	if len(sortSpec) > 0 {
		opts.SetSort(sortSpec)
	}
	cur, err := coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []bson.Raw
	for cur.Next(ctx) {
		cp := make(bson.Raw, len(cur.Current))
		copy(cp, cur.Current)
		out = append(out, cp)
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func activityLookupField(doc bson.Raw, keys ...string) (bson.RawValue, bool) {
	rv, err := doc.LookupErr(keys...)
	if err != nil {
		return bson.RawValue{}, false
	}
	return rv, true
}

func activityMustAbsent(doc bson.Raw, label string, keys ...string) error {
	rv, ok := activityLookupField(doc, keys...)
	if ok && rv.Type != bson.TypeUndefined {
		return fmt.Errorf("%s: expected field %v to be absent, got BSON type %s", label, keys, rv.Type)
	}
	return nil
}

func activityMustNull(doc bson.Raw, label string, keys ...string) error {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return fmt.Errorf("%s: missing field %v (expected BSON null)", label, keys)
	}
	if rv.Type != bson.TypeNull {
		return fmt.Errorf("%s: field %v expected BSON null, got %s", label, keys, rv.Type)
	}
	return nil
}

func activityMustString(doc bson.Raw, label string, keys ...string) (string, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return "", fmt.Errorf("%s: missing string field %v", label, keys)
	}
	if rv.Type != bson.TypeString {
		return "", fmt.Errorf("%s: field %v expected BSON string, got %s", label, keys, rv.Type)
	}
	return rv.StringValue(), nil
}

func activityMustBool(doc bson.Raw, label string, keys ...string) (bool, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return false, fmt.Errorf("%s: missing bool field %v", label, keys)
	}
	if rv.Type != bson.TypeBoolean {
		return false, fmt.Errorf("%s: field %v expected BSON boolean, got %s", label, keys, rv.Type)
	}
	return rv.Boolean(), nil
}

func activityMustDateTime(doc bson.Raw, label string, keys ...string) (time.Time, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return time.Time{}, fmt.Errorf("%s: missing datetime field %v", label, keys)
	}
	if rv.Type != bson.TypeDateTime {
		return time.Time{}, fmt.Errorf("%s: field %v expected BSON datetime, got %s", label, keys, rv.Type)
	}
	return time.UnixMilli(rv.DateTime()).UTC(), nil
}

func activityMustObjectID(doc bson.Raw, label string, keys ...string) (bson.ObjectID, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return bson.ObjectID{}, fmt.Errorf("%s: missing ObjectID field %v", label, keys)
	}
	if rv.Type != bson.TypeObjectID {
		return bson.ObjectID{}, fmt.Errorf("%s: field %v expected BSON ObjectID, got %s", label, keys, rv.Type)
	}
	return rv.ObjectID(), nil
}

func activityRawNumber(rv bson.RawValue) (float64, bool) {
	switch rv.Type {
	case bson.TypeInt32:
		return float64(rv.Int32()), true
	case bson.TypeInt64:
		return float64(rv.Int64()), true
	case bson.TypeDouble:
		return rv.Double(), true
	default:
		return 0, false
	}
}

func activityMustInt64(doc bson.Raw, label string, keys ...string) (int64, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return 0, fmt.Errorf("%s: missing integer field %v", label, keys)
	}
	switch rv.Type {
	case bson.TypeInt32:
		return int64(rv.Int32()), nil
	case bson.TypeInt64:
		return rv.Int64(), nil
	case bson.TypeDouble:
		f := rv.Double()
		if math.Trunc(f) != f || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("%s: field %v expected whole number, got %v", label, keys, f)
		}
		return int64(f), nil
	default:
		return 0, fmt.Errorf("%s: field %v expected BSON number, got %s", label, keys, rv.Type)
	}
}

func activityMustFloat64(doc bson.Raw, label string, keys ...string) (float64, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return 0, fmt.Errorf("%s: missing number field %v", label, keys)
	}
	f, ok := activityRawNumber(rv)
	if !ok {
		return 0, fmt.Errorf("%s: field %v expected BSON number, got %s", label, keys, rv.Type)
	}
	return f, nil
}

func activityMustDoc(doc bson.Raw, label string, keys ...string) (bson.Raw, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return nil, fmt.Errorf("%s: missing document field %v", label, keys)
	}
	if rv.Type != bson.TypeEmbeddedDocument {
		return nil, fmt.Errorf("%s: field %v expected BSON document, got %s", label, keys, rv.Type)
	}
	return rv.Document(), nil
}

func activityMustArray(doc bson.Raw, label string, keys ...string) ([]bson.RawValue, error) {
	rv, ok := activityLookupField(doc, keys...)
	if !ok {
		return nil, fmt.Errorf("%s: missing array field %v", label, keys)
	}
	if rv.Type != bson.TypeArray {
		return nil, fmt.Errorf("%s: field %v expected BSON array, got %s", label, keys, rv.Type)
	}
	return rv.Array().Values()
}

func activityAssertFloatNear(got, want, eps float64, label string) error {
	if math.IsNaN(got) || math.Abs(got-want) > eps {
		return fmt.Errorf("%s: got %v, want %v (±%v)", label, got, want, eps)
	}
	return nil
}

func activityAssertTimeRange(got, low, high time.Time, label string) error {
	if got.Before(low) || got.After(high) {
		return fmt.Errorf("%s: got %s, want within [%s, %s]", label, got.Format(time.RFC3339Nano), low.Format(time.RFC3339Nano), high.Format(time.RFC3339Nano))
	}
	return nil
}

func activityAssertNonZeroExit(err error, label string) error {
	if err == nil {
		return fmt.Errorf("%s: expected nonzero exit error, got nil", label)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return fmt.Errorf("%s: expected *exec.ExitError, got %T: %w", label, err, err)
	}
	if exitErr.ExitCode() == 0 {
		return fmt.Errorf("%s: expected nonzero exit code, got 0", label)
	}
	return nil
}

// activityAssertValidTruncatedUTF8 checks native UTF-8 truncation without
// assuming UTF-16 code units: output must be valid UTF-8, a nonempty strict
// prefix of orig, bounded by maxRunes, and free of replacement runes.
func activityAssertValidTruncatedUTF8(got, orig string, maxRunes int, label string) error {
	if !utf8.ValidString(got) {
		return fmt.Errorf("%s: truncated string is not valid UTF-8", label)
	}
	if strings.ContainsRune(got, utf8.RuneError) {
		return fmt.Errorf("%s: truncated string contains UTF-8 replacement rune", label)
	}
	if len(got) == 0 || len(got) >= len(orig) {
		return fmt.Errorf("%s: expected strict truncation of len %d, got len %d", label, len(orig), len(got))
	}
	if !strings.HasPrefix(orig, got) {
		return fmt.Errorf("%s: truncated string is not a prefix of input", label)
	}
	if n := utf8.RuneCountInString(got); n > maxRunes {
		return fmt.Errorf("%s: rune count %d exceeds limit %d", label, n, maxRunes)
	}
	return nil
}

// activityCheckTTLIndexes verifies that any single-field TTL index created on
// ttlField uses expireAfterSeconds == 0 (never a non-zero or negative TTL).
func activityCheckTTLIndexes(ctx context.Context, db *mongo.Database, collection, ttlField string) error {
	cur, err := db.Collection(collection).Indexes().List(ctx)
	if err != nil {
		return fmt.Errorf("list indexes on %s: %w", collection, err)
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		raw := cur.Current
		keyDoc, err := activityMustDoc(raw, collection+" index", "key")
		if err != nil {
			continue
		}
		elems, err := keyDoc.Elements()
		if err != nil || len(elems) != 1 || elems[0].Key() != ttlField {
			continue
		}
		exp, ok := activityLookupField(raw, "expireAfterSeconds")
		if !ok {
			return fmt.Errorf("%s: index on %s missing expireAfterSeconds=0", collection, ttlField)
		}
		secs, err := activityMustInt64(raw, collection+" index", "expireAfterSeconds")
		if err != nil || secs != 0 {
			return fmt.Errorf("%s: index on %s expected expireAfterSeconds=0, got %v (err=%v, type=%s)", collection, ttlField, secs, err, exp.Type)
		}
	}
	return cur.Err()
}

// activityRaidFingerprint computes the exact Rust/TS-compatible SHA-256 source
// fingerprint from raw raid_analytics_histories documents, preserving original
// BSON numeric subtypes and exact field order.
func activityRaidFingerprint(rows []bson.Raw, now time.Time) (string, error) {
	type item struct {
		raw      bson.Raw
		occurred int64
		id       string
	}
	var sorted []item
	for _, row := range rows {
		id, err := activityMustString(row, "raid fingerprint row", "_id")
		if err != nil {
			return "", err
		}
		occ, err := activityMustDateTime(row, "raid fingerprint row", "occurredAt")
		if err != nil {
			return "", err
		}
		sorted = append(sorted, item{raw: row, occurred: occ.UnixMilli(), id: id})
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].occurred != sorted[j].occurred {
			return sorted[i].occurred > sorted[j].occurred
		}
		return sorted[i].id < sorted[j].id
	})

	nowMS := now.UTC().UnixMilli()
	range30MS := activityRangeStart(30, now).UnixMilli()
	range7MS := activityRangeStart(7, now).UnixMilli()
	periodFields := []string{"_id", "direction", "peerID", "peerLogin", "peerName", "viewers", "occurredAt", "followsAfter", "followWindowEnd"}
	oldOutgoingFields := []string{"_id", "direction", "peerID", "occurredAt"}

	digest := sha256.New()
	hasPeriodRows := false
	var lenBuf [8]byte
	for _, it := range sorted {
		exp, err := activityMustDateTime(it.raw, "raid fingerprint row", "expiresAt")
		if err != nil {
			return "", err
		}
		if exp.UnixMilli() <= nowMS || it.occurred > nowMS {
			continue
		}
		dir, err := activityMustString(it.raw, "raid fingerprint row", "direction")
		if err != nil {
			return "", err
		}
		inPeriod := it.occurred >= range30MS
		if !inPeriod && dir != "outgoing" {
			continue
		}
		if inPeriod {
			hasPeriodRows = true
		}
		fields := oldOutgoingFields
		if inPeriod {
			fields = periodFields
		}
		var doc bson.D
		for _, field := range fields {
			if rv, ok := activityLookupField(it.raw, field); ok {
				doc = append(doc, bson.E{Key: field, Value: rv})
			}
		}
		rawBytes, err := bson.Marshal(doc)
		if err != nil {
			return "", fmt.Errorf("marshal fingerprint doc: %w", err)
		}
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(rawBytes)))
		digest.Write(lenBuf[:])
		digest.Write(rawBytes)
	}
	if hasPeriodRows {
		for _, startMS := range []int64{range7MS, range30MS} {
			binary.LittleEndian.PutUint64(lenBuf[:], uint64(startMS))
			digest.Write(lenBuf[:])
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
