package moderation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func permitTestNow() time.Time {
	return time.UnixMilli(1_700_000_000_000).UTC()
}

func TestChatterMarkerIDNativeUTF8(t *testing.T) {
	sum := sha256.Sum256([]byte(`["ch-é","user-🎉"]`))
	want := hex.EncodeToString(sum[:])
	if got := ChatterMarkerID("ch-é", "user-🎉"); got != want {
		t.Fatalf("ChatterMarkerID = %q, want %q", got, want)
	}
}

func TestDocIntHandlesNumericBSONValues(t *testing.T) {
	cases := []struct {
		value any
		want  int64
	}{
		{value: int64(2), want: 2},
		{value: int32(3), want: 3},
		{value: int(4), want: 4},
		{value: float64(5), want: 5},
		{value: float64(0), want: 0},
		{value: "6", want: 0},
		{value: true, want: 0},
		{value: nil, want: 0},
	}
	for _, tc := range cases {
		if got := docInt(map[string]any{"seen": tc.value}, "seen"); got != tc.want {
			t.Fatalf("docInt(%#v) = %d, want %d", tc.value, got, tc.want)
		}
	}
	if got := docInt(map[string]any{}, "seen"); got != 0 {
		t.Fatalf("missing docInt = %d", got)
	}
}

func TestClaimSpamReviewBudgetUsesSharedKeysAndLimits(t *testing.T) {
	ctx := context.Background()
	if _, err := ClaimSpamReviewBudget(ctx, nil, "ch"); err == nil {
		t.Fatal("missing cache must fail")
	}
	cache := newFakeRedis()
	ok, err := ClaimSpamReviewBudget(ctx, cache, "ch-é")
	if err != nil || !ok {
		t.Fatalf("budget claim = %v, %v", ok, err)
	}
	if len(cache.evalCalls) != 1 {
		t.Fatalf("eval calls = %d", len(cache.evalCalls))
	}
	call := cache.evalCalls[0]
	if call.script != spamBudgetScript || !strings.Contains(call.script, "redis.call('TIME')") {
		t.Fatalf("budget script = %q", call.script)
	}
	wantKeys := []string{"moderation:spam-budget:channel:ch-é", "moderation:spam-budget:global"}
	if len(call.keys) != len(wantKeys) {
		t.Fatalf("budget keys = %#v", call.keys)
	}
	for i, want := range wantKeys {
		if call.keys[i] != want {
			t.Fatalf("budget key %d = %q, want %q", i, call.keys[i], want)
		}
	}
	if len(call.args) != 2 || call.args[0] != "30" || call.args[1] != "300" {
		t.Fatalf("budget args = %#v", call.args)
	}
	cache.evalReply = int64(0)
	if ok, err := ClaimSpamReviewBudget(ctx, cache, "ch-é"); err != nil || ok {
		t.Fatalf("denied budget claim = %v, %v", ok, err)
	}
	cache.evalErr = errors.New("redis down")
	if _, err := ClaimSpamReviewBudget(ctx, cache, "ch-é"); err == nil {
		t.Fatal("cache error was swallowed")
	}
}

func TestClaimObservedMessageCacheShortCircuitsAndFails(t *testing.T) {
	ctx := context.Background()
	if _, err := ClaimObservedMessage(ctx, nil, nil, "ch", "u"); err == nil {
		t.Fatal("missing database must fail")
	}
	var db mongo.Database
	if _, err := ClaimObservedMessage(ctx, &db, nil, "ch", "u"); err == nil {
		t.Fatal("missing cache must fail")
	}
	cache := newFakeRedis()
	key := "moderation:seen:" + ChatterMarkerID("ch-é", "user-🎉")
	cache.values[key] = "1"
	seen, err := ClaimObservedMessage(ctx, &db, cache, "ch-é", "user-🎉")
	if err != nil || seen != 0 {
		t.Fatalf("seen cache hit = %d, %v", seen, err)
	}
	cache.getErr = errors.New("redis down")
	if _, err := ClaimObservedMessage(ctx, &db, cache, "ch", "u"); err == nil {
		t.Fatal("cache read error was swallowed")
	}
}
