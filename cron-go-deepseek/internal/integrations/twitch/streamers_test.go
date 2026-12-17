package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPlanCacheVersionAndPayload(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 123000000, time.UTC)
	want := fmt.Sprintf("%013d:evt", at.UnixMilli())
	if got := planCacheVersion(at, "evt"); got != want {
		t.Fatalf("planCacheVersion = %q, want %q", got, want)
	}
	if got := planCacheVersion(time.Time{}, "evt"); got != "" {
		t.Fatalf("zero time version = %q", got)
	}
	if got := planCacheVersion(at, ""); got != "" {
		t.Fatalf("empty key version = %q", got)
	}
	account := Account{
		ID:                  "1",
		Name:                "名前😀",
		Email:               "a@example.com",
		PlanTier:            "pro",
		PlanTierUntil:       "Thu Dec 17 2026",
		PolarSHCustomerID:   "cust",
		RefreshToken:        "ref",
		AccessToken:         "acc",
		ExpiresAt:           "123",
		Actived:             "true",
		ChatEnabled:         "false",
		HasPermissions:      "true",
		UpToDatePermissions: "false",
	}
	payload := accountCachePayload(account, "ver")
	if len(payload)%2 != 0 {
		t.Fatalf("payload is not key/value pairs: %#v", payload)
	}
	if payload[len(payload)-2] != planCacheVersionField || payload[len(payload)-1] != "ver" {
		t.Fatalf("payload tail = %#v", payload[len(payload)-2:])
	}
	if !payloadHasPair(payload, "expires_at", "123") {
		t.Fatalf("payload missing expires_at: %#v", payload)
	}
	if payload[0] != "id" || payload[1] != "1" {
		t.Fatalf("payload head = %#v", payload[:2])
	}
	account.ExpiresAt = ""
	withoutExpires := accountCachePayload(account, "ver")
	if payloadHasPair(withoutExpires, "expires_at", "") {
		t.Fatalf("empty expires_at should be omitted: %#v", withoutExpires)
	}
	if len(withoutExpires) != len(payload)-2 {
		t.Fatalf("payload length without expires_at = %d, want %d", len(withoutExpires), len(payload)-2)
	}
}

func payloadHasPair(payload []any, key, value string) bool {
	for index := 0; index+1 < len(payload); index += 2 {
		if payload[index] == key {
			return payload[index+1] == value
		}
	}
	return false
}

func TestAccountFromDocumentsDecryptsUTF8AndFields(t *testing.T) {
	env, _, _, _, _, _, _ := newTestFixture()
	client := New(env)
	refreshCipher, err := client.encryptToken("refresh-😀-中文")
	if err != nil {
		t.Fatalf("encrypt refresh: %v", err)
	}
	accessCipher, err := client.encryptToken("access-é-e\u0301")
	if err != nil {
		t.Fatalf("encrypt access: %v", err)
	}
	planUntil := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	user := bson.M{
		"plan_tier":            "pro",
		"plan_tier_until":      planUntil,
		"polar_sh_customer_id": "cust-1",
		"polar_plan_event_at":  planUntil,
		"polar_plan_event_key": "evt",
	}
	accountDoc := bson.M{
		"id":                      "42",
		"type":                    "twitch",
		"name":                    "日本語😀",
		"email":                   "é@example.com",
		"refresh_token":           bson.M{"iv": refreshCipher["iv"], "content": refreshCipher["content"]},
		"access_token":            bson.M{"iv": accessCipher["iv"], "content": accessCipher["content"]},
		"access_token_expires_at": int64(1234567890),
		"actived":                 true,
		"chat_enabled":            false,
		"has_permissions":         true,
		"up_to_date_permissions":  false,
	}
	account, err := client.accountFromDocuments(user, accountDoc, "")
	if err != nil {
		t.Fatalf("accountFromDocuments: %v", err)
	}
	if account.ID != "42" || account.Name != "日本語😀" || account.Email != "é@example.com" {
		t.Fatalf("identity fields = %+v", account)
	}
	if account.RefreshToken != "refresh-😀-中文" || account.AccessToken != "access-é-e\u0301" {
		t.Fatalf("decrypted tokens = %q / %q", account.RefreshToken, account.AccessToken)
	}
	if account.PlanTier != "pro" || account.PlanTierUntil != formatPlanTierUntil(planUntil) || account.PolarSHCustomerID != "cust-1" {
		t.Fatalf("plan fields = %+v", account)
	}
	if account.ExpiresAt != "1234567890" || account.Actived != "true" || account.ChatEnabled != "false" ||
		account.HasPermissions != "true" || account.UpToDatePermissions != "false" {
		t.Fatalf("account fields = %+v", account)
	}
	withExisting, err := client.accountFromDocuments(user, accountDoc, "999")
	if err != nil || withExisting.ExpiresAt != "999" {
		t.Fatalf("existing expires_at = %q, %v", withExisting.ExpiresAt, err)
	}
	minimalDoc := bson.M{
		"id":            "7",
		"refresh_token": bson.M{"iv": nil, "content": nil},
		"access_token":  nil,
	}
	minimal, err := client.accountFromDocuments(bson.M{}, minimalDoc, "")
	if err != nil {
		t.Fatalf("minimal account: %v", err)
	}
	if minimal.PlanTier != "free" || minimal.PlanTierUntil != "" || minimal.ExpiresAt != "" ||
		minimal.RefreshToken != "" || minimal.AccessToken != "" ||
		minimal.Actived != "false" || minimal.ChatEnabled != "false" ||
		minimal.HasPermissions != "false" || minimal.UpToDatePermissions != "false" {
		t.Fatalf("minimal account = %+v", minimal)
	}
}

func TestGetTwitchAccountByIDHydratesAndThenReadsCache(t *testing.T) {
	env, _, _, _, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	refreshCipher, _ := client.encryptToken("refresh-plain")
	accessCipher, _ := client.encryptToken("access-plain")
	planAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	planUntil := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	store.users = []bson.M{{
		"_id":                  "u1",
		"plan_tier":            "pro",
		"plan_tier_until":      planUntil,
		"polar_sh_customer_id": "cust",
		"polar_plan_event_at":  planAt,
		"polar_plan_event_key": "evt",
		"accounts": bson.A{bson.M{
			"id":                      "42",
			"type":                    "twitch",
			"name":                    "名前😀",
			"email":                   "n@example.com",
			"refresh_token":           bson.M{"iv": refreshCipher["iv"], "content": refreshCipher["content"]},
			"access_token":            bson.M{"iv": accessCipher["iv"], "content": accessCipher["content"]},
			"access_token_expires_at": int64(1234567890),
			"actived":                 true,
			"chat_enabled":            false,
			"has_permissions":         true,
			"up_to_date_permissions":  false,
		}},
	}}
	account, err := client.GetTwitchAccountByID(context.Background(), "42")
	if err != nil {
		t.Fatalf("GetTwitchAccountByID: %v", err)
	}
	if account == nil || account.ID != "42" || account.Name != "名前😀" ||
		account.RefreshToken != "refresh-plain" || account.AccessToken != "access-plain" {
		t.Fatalf("account = %+v", account)
	}
	expectedVersion := planCacheVersion(planAt, "evt")
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["id"] != "42" || hash["name"] != "名前😀" || hash["email"] != "n@example.com" ||
		hash["plan_tier"] != "pro" || hash["plan_tier_until"] != formatPlanTierUntil(planUntil) ||
		hash["polar_sh_customer_id"] != "cust" || hash["refresh_token"] != "refresh-plain" ||
		hash["access_token"] != "access-plain" || hash["expires_at"] != "1234567890" ||
		hash["actived"] != "true" || hash["chat_enabled"] != "false" ||
		hash["has_permissions"] != "true" || hash["up_to_date_permissions"] != "false" ||
		hash["__polar_plan_version"] != expectedVersion {
		t.Fatalf("hydrated hash = %#v", hash)
	}
	if cache.sets["streamers:by:id"]["42"] != true {
		t.Fatalf("streamers:by:id = %#v", cache.sets["streamers:by:id"])
	}
	if _, exists := cache.hashes["twitch:accounts"]; exists {
		t.Fatal("twitch:accounts should be deleted after hydration")
	}
	if store.findUser != 1 {
		t.Fatalf("store find calls = %d, want 1", store.findUser)
	}
	if len(cache.evals) == 0 || cache.evals[0].script != writePlanAccountScript {
		t.Fatalf("write eval missing: %#v", cache.evals)
	}
	writeCall := cache.evals[0]
	wantKeys := []string{"twitch:42:ai:credits:plan-version", "accounts:twitch:42:data", "twitch:accounts"}
	if len(writeCall.keys) != len(wantKeys) {
		t.Fatalf("write keys = %v", writeCall.keys)
	}
	for index := range wantKeys {
		if writeCall.keys[index] != wantKeys[index] {
			t.Fatalf("write keys = %v", writeCall.keys)
		}
	}
	if writeCall.args[0] != expectedVersion {
		t.Fatalf("write version arg = %q, want %q", writeCall.args[0], expectedVersion)
	}
	// Second call comes from the cache and does not touch Mongo again.
	second, err := client.GetTwitchAccountByID(context.Background(), "42")
	if err != nil || second == nil || second.Name != "名前😀" {
		t.Fatalf("second GetTwitchAccountByID = %+v, %v", second, err)
	}
	if store.findUser != 1 {
		t.Fatalf("second call re-hydrated: find calls = %d", store.findUser)
	}
	foundCheck := false
	for _, call := range cache.evals {
		if call.script == checkPlanAccountsScript {
			foundCheck = true
		}
	}
	if !foundCheck {
		t.Fatal("expected checkPlanAccountsScript eval")
	}
}

func TestGetTwitchAccountByIDHydratesOnFenceMismatchAndStopsWhenFenced(t *testing.T) {
	env, _, _, _, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	planAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	newVersion := planCacheVersion(planAt, "new")
	seedAccountHash(cache, "twitch", "42", map[string]string{
		"name":                 "old-name",
		"__polar_plan_version": "0000000000001:old",
	})
	cache.values["twitch:42:ai:credits:plan-version"] = newVersion
	store.users = []bson.M{{
		"_id":                  "u1",
		"plan_tier":            "free",
		"polar_plan_event_at":  planAt,
		"polar_plan_event_key": "new",
		"accounts": bson.A{bson.M{
			"id":                     "42",
			"type":                   "twitch",
			"name":                   "new-name",
			"actived":                true,
			"chat_enabled":           true,
			"has_permissions":        true,
			"up_to_date_permissions": true,
		}},
	}}
	account, err := client.GetTwitchAccountByID(context.Background(), "42")
	if err != nil || account == nil || account.Name != "new-name" {
		t.Fatalf("fence mismatch hydrate = %+v, %v", account, err)
	}
	if store.findUser != 1 {
		t.Fatalf("store find calls = %d, want 1", store.findUser)
	}
	if cache.hashes["accounts:twitch:42:data"]["name"] != "new-name" ||
		cache.hashes["accounts:twitch:42:data"]["__polar_plan_version"] != newVersion {
		t.Fatalf("fenced hash = %#v", cache.hashes["accounts:twitch:42:data"])
	}

	// A newer fence blocks the write on both attempts and hydration returns nil.
	seedAccountHash(cache, "twitch", "43", map[string]string{
		"name":                 "blocked",
		"__polar_plan_version": "0000000000001:old",
	})
	cache.values["twitch:43:ai:credits:plan-version"] = "9999999999999:future"
	store.users = []bson.M{{
		"_id":                  "u2",
		"polar_plan_event_at":  planAt,
		"polar_plan_event_key": "new",
		"accounts": bson.A{bson.M{
			"id":              "43",
			"type":            "twitch",
			"name":            "should-not-write",
			"actived":         true,
			"has_permissions": true,
		}},
	}}
	beforeFind := store.findUser
	blocked, err := client.GetTwitchAccountByID(context.Background(), "43")
	if err != nil || blocked != nil {
		t.Fatalf("blocked hydrate = %+v, %v", blocked, err)
	}
	if store.findUser-beforeFind != 2 {
		t.Fatalf("blocked hydration attempts = %d, want 2", store.findUser-beforeFind)
	}
	if cache.hashes["accounts:twitch:43:data"]["name"] != "blocked" {
		t.Fatalf("fenced hash changed: %#v", cache.hashes["accounts:twitch:43:data"])
	}
}

func TestGetTwitchAccountsFromCacheScansAndPublishes(t *testing.T) {
	env, _, _, _, cache, _, _ := newTestFixture()
	client := New(env)
	seedAccountHash(cache, "twitch", "1", map[string]string{"name": "one"})
	seedAccountHash(cache, "twitch", "10", map[string]string{"name": "two"})
	cache.hashes["accounts:twitch:2:data"] = map[string]string{"name": "missing-id"}
	accounts, err := client.GetTwitchAccountsFromCache(context.Background())
	if err != nil {
		t.Fatalf("GetTwitchAccountsFromCache: %v", err)
	}
	if len(accounts) != 2 || accounts[0].ID != "1" || accounts[1].ID != "10" {
		t.Fatalf("accounts = %+v", accounts)
	}
	if len(cache.scanCalls) != 1 || cache.scanCalls[0] != "accounts:twitch:*:data" {
		t.Fatalf("scan calls = %v", cache.scanCalls)
	}
	raw, ok := cache.values["twitch:accounts"]
	if !ok {
		t.Fatal("twitch:accounts was not published")
	}
	if ttl := cache.ttls["twitch:accounts"]; ttl != time.Hour {
		t.Fatalf("twitch:accounts TTL = %v, want 1h", ttl)
	}
	var published []map[string]any
	if err := json.Unmarshal([]byte(raw), &published); err != nil {
		t.Fatalf("published JSON: %v", err)
	}
	if len(published) != 2 || published[0]["id"] != "1" || published[1]["id"] != "10" {
		t.Fatalf("published = %#v", published)
	}
	// A valid published cache is used without another SCAN.
	second, err := client.GetTwitchAccountsFromCache(context.Background())
	if err != nil || len(second) != 2 {
		t.Fatalf("second GetTwitchAccountsFromCache = %+v, %v", second, err)
	}
	if len(cache.scanCalls) != 1 {
		t.Fatalf("second call rescanned: %v", cache.scanCalls)
	}
}

func TestGetTwitchAccountsFromDBRefreshesCache(t *testing.T) {
	env, _, logger, _, cache, _, store := newTestFixture()
	client := New(env)
	client.store = store
	refreshCipher, _ := client.encryptToken("refresh-db")
	accessCipher, _ := client.encryptToken("access-db")
	cache.values["twitch:accounts"] = "stale-list"
	cache.values["streamers:by:name"] = "stale-names"
	seedAccountHash(cache, "twitch", "42", map[string]string{"expires_at": "777"})
	store.users = []bson.M{{
		"_id": "u1",
		"accounts": bson.A{bson.M{
			"id":                      "42",
			"type":                    "twitch",
			"name":                    "Name 😀",
			"email":                   "e@example.com",
			"refresh_token":           bson.M{"iv": refreshCipher["iv"], "content": refreshCipher["content"]},
			"access_token":            bson.M{"iv": accessCipher["iv"], "content": accessCipher["content"]},
			"access_token_expires_at": int64(123),
			"actived":                 true,
			"chat_enabled":            true,
			"has_permissions":         true,
			"up_to_date_permissions":  true,
		}},
	}}
	accounts, err := client.GetTwitchAccountsFromDB(context.Background())
	if err != nil {
		t.Fatalf("GetTwitchAccountsFromDB: %v", err)
	}
	if len(accounts) != 1 || accounts[0].ID != "42" || accounts[0].Name != "Name 😀" ||
		accounts[0].RefreshToken != "refresh-db" || accounts[0].AccessToken != "access-db" ||
		accounts[0].PlanTier != "free" || accounts[0].ExpiresAt != "777" {
		t.Fatalf("accounts = %+v", accounts)
	}
	hash := cache.hashes["accounts:twitch:42:data"]
	if hash["id"] != "42" || hash["name"] != "Name 😀" || hash["expires_at"] != "777" ||
		hash["refresh_token"] != "refresh-db" || hash["access_token"] != "access-db" ||
		hash["plan_tier"] != "free" || hash["__polar_plan_version"] != "" {
		t.Fatalf("db hash = %#v", hash)
	}
	if cache.sets["streamers:by:id"]["42"] != true {
		t.Fatalf("streamers:by:id = %#v", cache.sets["streamers:by:id"])
	}
	if countString(cache.delCalls, "streamers:by:name") == 0 || countString(cache.delCalls, "twitch:accounts") == 0 {
		t.Fatalf("delete calls = %v", cache.delCalls)
	}
	if _, exists := cache.values["twitch:accounts"]; exists {
		t.Fatal("stale twitch:accounts list was not cleared")
	}
	foundInfo := false
	for _, entry := range logger.snapshot() {
		if entry.message == "Accounts added to cache" && entry.opt.Destination == "console" {
			foundInfo = true
		}
	}
	if !foundInfo {
		t.Fatal("missing info log for accounts added to cache")
	}
	if store.findAll != 1 {
		t.Fatalf("store find all = %d", store.findAll)
	}
}

func TestGetTwitchAccountsFromDBNilStoreErrorLogs(t *testing.T) {
	env, _, logger, _, _, _, store := newTestFixture()
	store.findErr = fmt.Errorf("mongo down")
	client := New(env)
	client.store = store
	accounts, err := client.GetTwitchAccountsFromDB(context.Background())
	if err != nil || accounts != nil {
		t.Fatalf("expected nil, nil like baseline catch, got %v %v", accounts, err)
	}
	found := false
	for _, entry := range logger.snapshot() {
		if entry.fields["function"] == "TwitchStreamers.getTwitchAccountsFromDB" &&
			strings.Contains(fmt.Sprint(entry.fields["error"]), "mongo down") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing DB error log: %#v", logger.snapshot())
	}
}

func TestAccountReadFailuresMatchTSNullsAndCallers(t *testing.T) {
	t.Run("cache provider failure returns nulls and logs", func(t *testing.T) {
		env, _, logger, _, _, provider, store := newTestFixture()
		provider.err = errors.New("cache down 😀")
		client := New(env)
		client.store = store
		accounts, err := client.GetTwitchAccountsFromCache(context.Background())
		if err != nil || accounts == nil || len(accounts) != 0 {
			t.Fatalf("GetTwitchAccountsFromCache = %v, %v", accounts, err)
		}
		streamers, err := client.GetTwitchStreamers(context.Background())
		if err != nil || len(streamers) != 0 {
			t.Fatalf("GetTwitchStreamers = %v, %v", streamers, err)
		}
		account, err := client.GetTwitchAccountByID(context.Background(), "42")
		if err != nil || account != nil {
			t.Fatalf("GetTwitchAccountByID = %+v, %v", account, err)
		}
		token, err := client.GetAccountTokenByID(context.Background(), "42", "twitch", "")
		if err != nil || token != "" {
			t.Fatalf("GetAccountTokenByID = %q, %v", token, err)
		}
		refreshToken, err := client.GetAccountRefreshTokenByID(context.Background(), "42", "twitch")
		if err != nil || refreshToken != "" {
			t.Fatalf("GetAccountRefreshTokenByID = %q, %v", refreshToken, err)
		}
		appToken, err := client.GetAppToken(context.Background())
		if err != nil || appToken != "" {
			t.Fatalf("GetAppToken = %q, %v", appToken, err)
		}
		header, err := client.StreamerHeader(context.Background(), "42", "")
		var authErr *AuthError
		if !errors.As(err, &authErr) || authErr.Kind != "streamer" ||
			authErr.Status != 403 || header != nil ||
			authErr.Message != "[⚠️] Streamer not found for ID: 42 [/⚠️]" {
			t.Fatalf("StreamerHeader = %v, %v", header, err)
		}
		found := map[string]bool{}
		for _, entry := range logger.snapshot() {
			function, _ := entry.fields["function"].(string)
			errorText, _ := entry.fields["error"].(string)
			if strings.Contains(errorText, "cache down 😀") {
				found[function] = true
			}
		}
		for _, function := range []string{
			"TwitchStreamers.getTwitchAccountsFromCache",
			"TwitchStreamers.getTwitchStreamers",
			"TwitchStreamers.getTwitchAccountById",
			"TwitchStreamers.getAccountTokenById",
			"TwitchStreamers.getAccountRefreshTokenById",
		} {
			if !found[function] {
				t.Fatalf("missing error log for %s: %#v", function, logger.snapshot())
			}
		}
	})

	t.Run("hydrate mongo failure logs and returns null", func(t *testing.T) {
		env, _, logger, _, _, _, store := newTestFixture()
		store.findErr = errors.New("mongo down 😀")
		client := New(env)
		client.store = store
		account, err := client.GetTwitchAccountByID(context.Background(), "42")
		if err != nil || account != nil {
			t.Fatalf("GetTwitchAccountByID = %+v, %v", account, err)
		}
		found := false
		for _, entry := range logger.snapshot() {
			if entry.fields["function"] == "TwitchStreamers.hydrateTwitchAccountById" &&
				entry.fields["id"] == "42" &&
				strings.Contains(fmt.Sprint(entry.fields["error"]), "mongo down 😀") {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing hydrate error log: %#v", logger.snapshot())
		}
	})
}
