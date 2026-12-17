package raids

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestInclusiveUTCPeriod(t *testing.T) {
	for _, at := range []int64{-86400001, -1, 0, 1, 86399999, 86400000, 1710000012345} {
		for _, days := range []int{7, 30} {
			now := time.UnixMilli(at).In(time.FixedZone("Pacific", -8*3600))
			y, m, d := now.UTC().Date()
			expected := time.Date(y, m, d-days+1, 0, 0, 0, 0, time.UTC)
			if actual := rangeStart(days, now); actual != expected {
				t.Fatalf("%v period %d got %v want %v", now, days, actual, expected)
			}
		}
	}
}

func TestHalfOpenWindowsAndRepairs(t *testing.T) {
	start := time.UnixMilli(1000000)
	for _, tc := range []struct{ next, now, end, computed, open int64 }{
		{-1, 1100000, 1100000, 0, 1160000}, {-1, 1300000, 1300000, 1300000, -1},
		{-1, 1900000, 1300000, 1900000, -1}, {1050000, 1100000, 1050000, 1100000, -1},
		{1130000, 1100000, 1100000, 0, 1130000}, {1000000, 1100000, 1000000, 1100000, -1},
	} {
		at := func(n int64) time.Time {
			if n == -1 {
				return time.Time{}
			}
			return time.UnixMilli(n)
		}
		end, computed, open := window(start, at(tc.next), at(tc.now))
		if !end.Equal(at(tc.end)) || !computed.Equal(at(tc.computed)) || !open.Equal(at(tc.open)) {
			t.Fatalf("%+v => %v %v %v", tc, end, computed, open)
		}
	}
	row := M{"followsAfter": int32(0), "followWindowEnd": dateValue(start), "followsComputedAt": bson.DateTime(0)}
	if values, changed := followValues(row, 0, start.Add(time.Minute), epoch); changed || len(values) > 0 {
		t.Fatal(values)
	}
	if values, changed := followValues(row, 1, start.Add(time.Minute), epoch); !changed || values["followsAfter"] != int32(1) || len(values) != 2 {
		t.Fatal(values)
	}
	if values, changed := followValues(row, 0, start, start.Add(repair)); changed || len(values) != 1 || values["followsComputedAt"] == nil {
		t.Fatal(values)
	}
	row["followsAfter"] = nil
	if values, changed := followValues(row, 0, start, epoch); !changed || values["followsAfter"] != int32(0) {
		t.Fatal(values)
	}
}

func TestFingerprintBSONWidthsAndDeadlines(t *testing.T) {
	now := time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)
	source := bson.D{
		{Key: "_id", Value: "今日"}, {Key: "direction", Value: "incoming"}, {Key: "peerID", Value: "🦊"},
		{Key: "viewers", Value: float64(10)}, {Key: "occurredAt", Value: now}, {Key: "followsAfter", Value: int64(1)}, {Key: "followWindowEnd", Value: nil},
	}
	marshal := func(data any) bson.Raw {
		raw, err := bson.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	fingerprintOf := func(row M) sourceState {
		f := newFingerprint(now)
		if err := f.add(marshal(row)); err != nil {
			t.Fatal(err)
		}
		return f.finish()
	}
	row := doc.Map(source)
	row["expiresAt"] = now.Add(day)
	row["channelID"] = "ignored"
	row["followsComputedAt"] = now
	typed := fingerprintOf(row)
	h := sha256.New()
	raw := marshal(source)
	_ = binary.Write(h, binary.LittleEndian, uint64(len(raw)))
	h.Write(raw)
	for _, days := range []int{7, 30} {
		_ = binary.Write(h, binary.LittleEndian, rangeStart(days, now).UnixMilli())
	}
	if typed.fingerprint != hex.EncodeToString(h.Sum(nil)) || !typed.windows || !typed.next.Equal(now.Add(12*time.Hour)) {
		t.Fatalf("typed fingerprint %+v", typed)
	}
	row["viewers"] = int32(10)
	if fingerprintOf(row).fingerprint == typed.fingerprint {
		t.Fatal("numeric width was dropped")
	}
	empty := newFingerprint(now).finish()
	row["occurredAt"] = now.Add(-40 * day)
	if fingerprintOf(row) != empty {
		t.Fatal("stale incoming row")
	}
	row["direction"] = "outgoing"
	if r := fingerprintOf(row); r.fingerprint == empty.fingerprint || r.windows || !r.next.Equal(now.Add(day)) {
		t.Fatalf("old outgoing %+v", r)
	}
	row["occurredAt"] = now.Add(2 * day)
	if r := fingerprintOf(row); r.fingerprint != empty.fingerprint || !r.next.Equal(now.Add(day)) {
		t.Fatal(r)
	}
	row["expiresAt"] = now
	if fingerprintOf(row) != empty {
		t.Fatal("expiry is exclusive")
	}
	row["occurredAt"] = "not a BSON date"
	if err := newFingerprint(now).add(marshal(row)); !errors.Is(err, errProjection) {
		t.Fatal(err)
	}
}

func TestPayloadEqualityOnlyIgnoresToAndTotalsOrder(t *testing.T) {
	old := M{"7": M{"to": epoch, "from": epoch, "totals": A{M{"_id": "outgoing"}, M{"_id": "incoming"}}, "incoming": A{"a", "b"}}}
	candidate := doc.Clone(old).(M)
	period := doc.Map(candidate, "7")
	period["to"] = epoch.Add(day)
	period["totals"] = A{M{"_id": "incoming"}, M{"_id": "outgoing"}}
	if !samePayload(old, candidate) || doc.String(old, "7.totals.0._id") != "outgoing" {
		t.Fatal("payload comparison mutated data")
	}
	period["incoming"] = A{"b", "a"}
	if samePayload(old, candidate) {
		t.Fatal("recent order is significant")
	}
}

func TestReplayPendingAndDirtyDuringPass(t *testing.T) {
	now := time.UnixMilli(123456789)
	previous := M{"version": int32(1), "dirtyAt": dateValue(now), "nextRepairAt": now}
	state := M{"payload": M{}, "dirtyAt": now, "rustRefresh": previous}
	if needsSource(state, previousRefresh(state), false, now) {
		t.Fatal("unchanged repair should skip source scan")
	}
	for _, key := range []string{"rustPending", "error", "nextRefreshAt"} {
		state[key] = true
		if key == "nextRefreshAt" {
			state[key] = now
		}
		if !needsSource(state, previous, false, now) {
			t.Fatal(key)
		}
		delete(state, key)
	}
	src := sourceState{windows: true, next: now.Add(day)}
	refresh, next := refreshState(state, previous, src, followCounts{pending: true}, now)
	if !next.Equal(now) || !date(refresh["nextRepairAt"]).Equal(now) {
		t.Fatal(refresh)
	}
	refresh, next = refreshState(state, previous, src, followCounts{}, now)
	if !next.Equal(now.Add(repair)) || !date(refresh["nextRepairAt"]).Equal(next) {
		t.Fatal(refresh)
	}
	if _, next = refreshState(state, previous, sourceState{}, followCounts{}, now); !next.IsZero() {
		t.Fatal("expected unscheduled empty channel")
	}
	p := &projection{Analytics: &Analytics{clock: &fixtureClock{now: now}}, id: "peer", owner: "worker"}
	filter := p.publishFilter(state)
	state["dirtyAt"] = now.Add(time.Millisecond)
	if !reflect.DeepEqual(filter, M{"_id": "peer", "owner": "worker", "leaseUntil": activeAt(now), "dirtyAt": now}) {
		t.Fatal(filter)
	}
}

type fixtureClock struct {
	core.RealClock
	now   time.Time
	ticks chan time.Time
}

func (c *fixtureClock) Now() time.Time                         { return c.now }
func (c *fixtureClock) After(d time.Duration) <-chan time.Time { return c.ticks }

func TestRenewalFailsClosed(t *testing.T) {
	clock := &fixtureClock{ticks: make(chan time.Time, 2)}
	p := &projection{Analytics: &Analytics{clock: clock}}
	calls := 0
	failed := make(chan struct{})
	stop := p.startRenewal(t.Context(), func() bool {
		calls++
		if calls == 2 {
			close(failed)
			return false
		}
		return true
	})
	clock.ticks <- epoch
	clock.ticks <- epoch
	select {
	case <-failed:
	case <-time.After(time.Second):
		stop()
		t.Fatal("no renewal")
	}
	stop()
	if calls != 2 || !errors.Is(p.assertOwner(t.Context()), errLost) {
		t.Fatal("renewal failure must fence subsequent writes")
	}
}

func TestCountGroupsSettleBeforeRelease(t *testing.T) {
	var active, peak, calls atomic.Int32
	barrier := make(chan struct{})
	failure := errors.New("count failed")
	phases := core.Phases{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := timed(phases, "followQueriesMs", func() error {
		_, err := countGroups(ctx, make([]M, 25), func(context.Context) error { return nil }, func(ctx context.Context, _ M) (countUpdate, error) {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			i := calls.Add(1)
			if i == 5 {
				close(barrier)
			}
			select {
			case <-barrier:
			case <-ctx.Done():
				return countUpdate{}, ctx.Err()
			}
			if i == 1 {
				return countUpdate{}, failure
			}
			return countUpdate{}, nil
		})
		return err
	})
	_, recorded := phases["followQueriesMs"]
	if !errors.Is(err, failure) || !recorded || active.Load() != 0 || peak.Load() != 5 || calls.Load() != 5 {
		t.Fatalf("err %v active %d peak %d calls %d", err, active.Load(), peak.Load(), calls.Load())
	}
}
