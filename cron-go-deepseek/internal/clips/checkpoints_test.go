package clips

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestCheckpointReusesExactRecommendationAndBody(t *testing.T) {
	cache := newFakeCheckpointCache()
	ctx := context.Background()
	calls := 0
	run := func() ([]AudioCandidate, error) {
		calls++
		return []AudioCandidate{{StartSeconds: 10, PayoffSeconds: 15, EndSeconds: 18, Reason: "chiste ñ😀", Confidence: 0.9}}, nil
	}
	first, err := Checkpoint(ctx, cache, "one", "body-a", run, nil)
	if err != nil || calls != 1 {
		t.Fatalf("first = %#v, %v calls=%d", first, err, calls)
	}
	second, err := Checkpoint(ctx, cache, "one", "body-a", run, nil)
	if err != nil || calls != 1 || !reflect.DeepEqual(second, first) {
		t.Fatalf("cached = %#v, %v calls=%d", second, err, calls)
	}
	key := ClipCheckpointKey("one", "body-a")
	if cache.ttls[key] != 24*time.Hour {
		t.Fatalf("ttl = %s", cache.ttls[key])
	}
	if _, err := Checkpoint(ctx, cache, "one", "body-b", run, nil); err != nil || calls != 2 {
		t.Fatalf("different body calls=%d err=%v", calls, err)
	}
	if _, err := Checkpoint(ctx, cache, "two", "body-a", run, nil); err != nil || calls != 3 {
		t.Fatalf("different recommendation calls=%d err=%v", calls, err)
	}
	// A cached hit checks ownership before returning.
	leaseErr := errors.New("lost")
	if _, err := Checkpoint(ctx, cache, "one", "body-a", run, func(context.Context) error { return leaseErr }); !errors.Is(err, leaseErr) {
		t.Fatalf("cached assert error = %v", err)
	}
}

func TestCheckpointOwnershipFailureAfterRunDoesNotPersist(t *testing.T) {
	cache := newFakeCheckpointCache()
	ctx := context.Background()
	leaseErr := errors.New("lost")
	_, err := Checkpoint(ctx, cache, "one", "body", func() (int, error) { return 7, nil }, func(context.Context) error { return leaseErr })
	if !errors.Is(err, leaseErr) {
		t.Fatalf("error = %v", err)
	}
	if cache.sets != 0 || len(cache.values) != 0 {
		t.Fatalf("checkpoint persisted after lost lease: %#v", cache.values)
	}
}

func TestCheckpointWithoutRecommendationBypassesCacheAndAssert(t *testing.T) {
	cache := newFakeCheckpointCache()
	called := false
	result, err := Checkpoint(context.Background(), cache, "", "body", func() (int, error) {
		called = true
		return 5, nil
	}, func(context.Context) error { return errors.New("must not assert") })
	if err != nil || result != 5 || !called || cache.gets != 0 || cache.sets != 0 {
		t.Fatalf("result=%d err=%v called=%v gets=%d sets=%d", result, err, called, cache.gets, cache.sets)
	}
}

func TestCheckpointRejectsInvalidSavedJSONAndCacheErrors(t *testing.T) {
	cache := newFakeCheckpointCache()
	ctx := context.Background()
	cache.values[ClipCheckpointKey("one", "body")] = "{"
	if _, err := Checkpoint(ctx, cache, "one", "body", func() (int, error) { return 1, nil }, nil); err == nil {
		t.Fatal("expected invalid saved JSON error")
	}
	cache.getErr = errors.New("redis down")
	if _, err := Checkpoint(ctx, cache, "one", "other", func() (map[string]string, error) { return nil, nil }, nil); err == nil || !errors.Is(err, cache.getErr) {
		t.Fatalf("get error = %v", err)
	}
}
