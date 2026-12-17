package raids

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const day = 24 * time.Hour

var errProjection = errors.New("Invalid raid analytics projection data")

func rangeStart(days int, now time.Time) time.Time {
	return now.UTC().Truncate(day).Add(-time.Duration(days-1) * day)
}

// A zero time is an absent deadline. Unix epoch is a real date in stored history.
func earliest(dates ...time.Time) time.Time {
	var first time.Time
	for _, d := range dates {
		if !d.IsZero() && (first.IsZero() || d.Before(first)) {
			first = d
		}
	}
	return first
}

type fingerprint struct {
	now, next       time.Time
	digest          hash.Hash
	period, windows bool
}

func newFingerprint(now time.Time) *fingerprint {
	return &fingerprint{now: now, digest: sha256.New()}
}

func (f *fingerprint) writeInt(n int64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(n))
	f.digest.Write(b[:])
}

// Reconstruct the legacy ordered BSON document with raw values so e.g.
// a double, int32 and int64 representing ten remain three distinct inputs.
func (f *fingerprint) add(raw bson.Raw) error {
	atMS, ok := raw.Lookup("occurredAt").DateTimeOK()
	expMS, valid := raw.Lookup("expiresAt").DateTimeOK()
	if !ok || !valid {
		return errProjection
	}
	at, expires := time.UnixMilli(atMS), time.UnixMilli(expMS)
	if !expires.After(f.now) {
		return nil
	}
	if at.After(f.now) {
		f.next = earliest(f.next, at, expires)
		return nil
	}
	direction, ok := raw.Lookup("direction").StringValueOK()
	if !ok {
		return errProjection
	}
	period := !at.Before(rangeStart(30, f.now))
	if !period && direction != "outgoing" {
		return nil
	}
	f.next = earliest(f.next, expires)
	fields := []string{"_id", "direction", "peerID", "occurredAt"}
	if period {
		f.period = true
		f.windows = f.windows || direction != "outgoing"
		fields = []string{"_id", "direction", "peerID", "peerLogin", "peerName", "viewers", "occurredAt", "followsAfter", "followWindowEnd"}
	}
	source := make(bson.D, 0, len(fields))
	for _, k := range fields {
		if v := raw.Lookup(k); v.Type != 0 {
			source = append(source, bson.E{Key: k, Value: v})
		}
	}
	buf, err := bson.Marshal(source)
	if err != nil {
		return err
	}
	f.writeInt(int64(len(buf)))
	f.digest.Write(buf)
	return nil
}

type sourceState struct {
	fingerprint string
	next        time.Time
	windows     bool
}

func (f *fingerprint) finish() sourceState {
	if f.period {
		f.writeInt(rangeStart(7, f.now).UnixMilli())
		f.writeInt(rangeStart(30, f.now).UnixMilli())
		f.next = earliest(f.next, rangeStart(1, f.now).Add(day))
	}
	return sourceState{hex.EncodeToString(f.digest.Sum(nil)), f.next, f.windows}
}
