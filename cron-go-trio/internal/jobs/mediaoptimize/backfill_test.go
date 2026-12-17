package mediaoptimize

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Two workers share a durable, single-slot counter. A restarted worker has
// no in-process history and must still honor a reservation by either one.
type singleSlot struct {
	reserved    atomic.Bool
	takes       atomic.Int32
	empty, miss bool
	err         error
}

func (s *singleSlot) find(context.Context, bson.M, bson.M) (bson.M, error) {
	if s.empty {
		return nil, nil
	}
	return bson.M{"_id": bson.NewObjectID()}, nil
}
func (s *singleSlot) adjustBudget(_ context.Context, change int) (bool, error) {
	return s.reserved.CompareAndSwap(change < 0, change > 0), nil
}
func (s *singleSlot) take(context.Context, bson.M, mongo.Pipeline) (*asset, error) {
	s.takes.Add(1)
	if s.miss || s.err != nil {
		return nil, s.err
	}
	return &asset{ID: bson.NewObjectID()}, nil
}

func TestBackfillReservation(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		empty, miss, uncertain bool
	}{
		{name: "empty", empty: true}, {name: "atomic claim lost", miss: true}, {name: "lost reply", uncertain: true}, {name: "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &singleSlot{empty: tc.empty, miss: tc.miss}
			if tc.uncertain {
				s.err = errors.New("dropped claim reply")
			}
			got, err := claimAsset(t.Context(), s, 1, backfill, "first", time.Now())
			if (err != nil) != tc.uncertain || (got != nil) != (!tc.miss && !tc.uncertain && !tc.empty) {
				t.Fatal(got, err)
			}
			if (tc.empty || tc.miss) == s.reserved.Load() {
				t.Fatal("incorrect reservation after first claim")
			}
			s.err = nil
			s.empty = false
			s.miss = false
			got, err = claimAsset(t.Context(), s, 1, backfill, "restarted", time.Now())
			if err != nil || (got != nil) != (tc.empty || tc.miss) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestConcurrentBackfillClaim(t *testing.T) {
	var s singleSlot
	var group sync.WaitGroup
	var successes atomic.Int32
	for range 8 {
		group.Go(func() {
			got, err := claimAsset(t.Context(), &s, 1, backfill, bson.NewObjectID().Hex(), time.Now())
			if err != nil {
				t.Error(err)
			}
			if got != nil {
				successes.Add(1)
			}
		})
	}
	group.Wait()
	if successes.Load() != 1 || s.takes.Load() != 1 {
		t.Fatal(successes.Load(), s.takes.Load())
	}
	if got, err := claimAsset(t.Context(), &s, 0, backfill, "disabled", time.Now()); got != nil || err != nil {
		t.Fatal(got, err)
	}
	if got, err := claimAsset(t.Context(), &s, -1, backfill, "unlimited", time.Now()); got == nil || err != nil {
		t.Fatal(got, err)
	}
}
