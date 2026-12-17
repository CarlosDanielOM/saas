package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSyncAccountsFromDBWritesThroughPlanFence(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	eventAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2027, 1, 3, 12, 0, 0, 0, time.Local)
	h.addUser(h.twitchAccount("100", "Señor Oso 🐻", "access-100", "refresh-100",
		bson.E{Key: "access_token_expires_at", Value: int32(1800000000)}),
		bson.D{{Key: "plan_tier", Value: "pro"}, {Key: "plan_tier_until", Value: until},
			{Key: "polar_sh_customer_id", Value: "cus_1"}, {Key: "polar_plan_event_at", Value: eventAt},
			{Key: "polar_plan_event_key", Value: "evt-a"}})
	h.addUser(h.twitchAccount("200", "fenced", "access-200", "refresh-200"), nil)
	h.kv.setStr(PlanCacheFenceKey("200"), "9999999999999:newer")
	h.kv.setStr(accountsListKey, "[]")
	h.kv.setStr("streamers:by:name", "x")

	accepted, err := h.c.SyncAccountsFromDB(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted) != 1 || accepted[0] != "100" {
		t.Fatalf("accepted %v", accepted)
	}
	got := h.kv.hash(accountDataKey("100"))
	want := map[string]string{
		"id": "100", "name": "Señor Oso 🐻", "email": "a@example.test", "plan_tier": "pro",
		"plan_tier_until": until.Format("Mon Jan 02 2006"), "polar_sh_customer_id": "cus_1",
		"refresh_token": "refresh-100", "access_token": "access-100", "expires_at": "1800000000",
		"actived": "true", "chat_enabled": "true", "has_permissions": "true", "up_to_date_permissions": "true",
		PlanCacheVersionField: planVersionFromMillis(eventAt.UnixMilli(), "evt-a"),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(h.kv.hash(accountDataKey("200"))) != 0 {
		t.Fatal("fenced account was written")
	}
	if ids, _ := h.kv.SMembers(ctx, streamersByIDKey); len(ids) != 1 || ids[0] != "100" {
		t.Fatalf("streamers:by:id %v", ids)
	}
	if _, ok := h.kv.str(accountsListKey); ok {
		t.Fatal("twitch:accounts must be dropped")
	}
	if _, ok := h.kv.str("streamers:by:name"); ok {
		t.Fatal("streamers:by:name must be dropped")
	}
	h.assertNoSecrets("access-100", "refresh-100", "access-200", "refresh-200")
}

func TestSyncKeepsCachedExpiryAndAppliesJavaScriptValues(t *testing.T) {
	h := newHarness(t)
	h.kv.setHash(accountDataKey("300"), map[string]string{"expires_at": "1700000123"})
	account := bson.D{
		{Key: "type", Value: "twitch"}, {Key: "id", Value: "300"}, {Key: "name", Value: nil}, {Key: "email", Value: int32(5)},
		{Key: "refresh_token", Value: bson.D{{Key: "iv", Value: nil}, {Key: "content", Value: nil}}},
		{Key: "chat_enabled", Value: "yes"}, {Key: "has_permissions", Value: int32(0)},
		{Key: "access_token_expires_at", Value: 1800000000.0},
	}
	h.addUser(account, nil)
	if _, err := h.c.SyncAccountsFromDB(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.kv.hash(accountDataKey("300"))
	checks := map[string]string{"name": "", "plan_tier": "free", "plan_tier_until": "", "refresh_token": "", "access_token": "",
		"expires_at": "1700000123", "actived": "false", "chat_enabled": "true", "has_permissions": "false", PlanCacheVersionField: ""}
	for k, v := range checks {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got["email"]; ok {
		t.Error("non-string email must be dropped like sanitizeCachePayload")
	}
}

func TestSyncFailsOnUndecryptableToken(t *testing.T) {
	h := newHarness(t)
	h.addUser(bson.D{{Key: "type", Value: "twitch"}, {Key: "id", Value: "1"},
		{Key: "access_token", Value: bson.D{{Key: "iv", Value: "00"}, {Key: "content", Value: "aa"}}}}, nil)
	if _, err := h.c.SyncAccountsFromDB(context.Background()); err == nil {
		t.Fatal("bad IV must fail the sync like the TypeScript")
	}
	if !h.hasLog("TwitchStreamers.getTwitchAccountsFromDB") {
		t.Fatal("failure was not logged")
	}
}

func TestAccountUsesCacheThenHydratesOnFence(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cacheAccount("42", "cached-access", "cached-refresh", time.Hour)
	acct, err := h.c.Account(ctx, "42")
	if err != nil || acct == nil || acct.Name != "streamer42" || !acct.HasPermissions || acct.AccessToken.Reveal() != "cached-access" {
		t.Fatalf("cached account %+v %v", acct, err)
	}

	eventAt := time.UnixMilli(5000)
	h.addUser(h.twitchAccount("42", "Ünïcode Name", "db-access", "db-refresh"),
		bson.D{{Key: "plan_tier", Value: "premium"}, {Key: "polar_plan_event_at", Value: eventAt}, {Key: "polar_plan_event_key", Value: "k"}})
	h.kv.setStr(PlanCacheFenceKey("42"), planVersionFromMillis(4000, "z"))
	acct, err = h.c.Account(ctx, "42")
	if err != nil || acct == nil || acct.Name != "Ünïcode Name" || acct.PlanTier != "premium" {
		t.Fatalf("hydrated account %+v %v", acct, err)
	}
	if h.kv.hash(accountDataKey("42"))[PlanCacheVersionField] != planVersionFromMillis(5000, "k") {
		t.Fatal("hydration must store the new plan version")
	}

	// A fence newer than both the cache and the database: no account.
	h.kv.setStr(PlanCacheFenceKey("42"), planVersionFromMillis(9000, "z"))
	acct, err = h.c.Account(ctx, "42")
	if err != nil || acct != nil {
		t.Fatalf("fenced account %+v %v", acct, err)
	}
	if acct, err := h.c.Account(ctx, "missing"); err != nil || acct != nil {
		t.Fatalf("missing account %+v %v", acct, err)
	}
}

func TestAccountReportsInfrastructureErrors(t *testing.T) {
	h := newHarness(t)
	h.kv.fail["HGetAll"] = errors.New("cache down")
	if _, err := h.c.Account(context.Background(), "1"); err == nil {
		t.Fatal("expected error")
	}
}

func TestAccountsPublishesFencedList(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cacheAccount("1", "a1", "r1", time.Hour)
	h.cacheAccount("2", "a2", "r2", time.Hour)
	accounts, err := h.c.Accounts(ctx)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts %d %v", len(accounts), err)
	}
	published, ok := h.kv.str(accountsListKey)
	if !ok || h.kv.ttl[accountsListKey] != time.Hour {
		t.Fatal("list was not published with a one-hour TTL")
	}
	var list []map[string]string
	if err := json.Unmarshal([]byte(published), &list); err != nil || len(list) != 2 || list[0][PlanCacheVersionField] != "" {
		t.Fatalf("published list %s", published)
	}
	scans := h.kv.calls["ScanKeys"]
	if _, err := h.c.Accounts(ctx); err != nil || h.kv.calls["ScanKeys"] != scans {
		t.Fatal("a valid published list must be reused")
	}

	h.kv.setStr(PlanCacheFenceKey("2"), "9")
	accounts, err = h.c.Accounts(ctx)
	if err != nil || len(accounts) != 0 {
		t.Fatalf("fenced list must give no accounts, got %d %v", len(accounts), err)
	}

	h.kv.setStr(accountsListKey, "not json")
	if _, err := h.c.Accounts(ctx); err == nil {
		t.Fatal("corrupt list must fail")
	}
}

func TestStreamerIDs(t *testing.T) {
	h := newHarness(t)
	_ = h.kv.SAdd(context.Background(), streamersByIDKey, "b", "a")
	ids, err := h.c.StreamerIDs(context.Background())
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids %v %v", ids, err)
	}
}

func TestPlanCacheVersion(t *testing.T) {
	at := time.UnixMilli(1234)
	if got := PlanCacheVersion(&at, "key"); got != "0000000001234:key" {
		t.Fatalf("version %q", got)
	}
	if PlanCacheVersion(nil, "key") != "" || PlanCacheVersion(&at, "") != "" {
		t.Fatal("missing parts give an empty version")
	}
	if PlanCacheFenceKey("9") != "twitch:9:ai:credits:plan-version" {
		t.Fatal("fence key")
	}
}
