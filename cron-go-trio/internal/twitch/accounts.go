package twitch

import (
	"context"
	"encoding/json"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/core"
)

// Account is a cached Twitch account (IUsersCache) without cache metadata.
type Account struct {
	ID              string
	Name            string
	Email           string
	PlanTier        string // "free", "premium" or "pro" as stored
	PlanTierUntil   string // Date.toDateString() text, or ""
	PolarCustomerID string
	AccessToken     Secret
	RefreshToken    Secret
	ExpiresAt       string // unix seconds as text, "" when unknown

	Actived             bool
	ChatEnabled         bool
	HasPermissions      bool
	UpToDatePermissions bool
}

func accountFromHash(h map[string]string) Account {
	return Account{
		ID:                  h["id"],
		Name:                h["name"],
		Email:               h["email"],
		PlanTier:            h["plan_tier"],
		PlanTierUntil:       h["plan_tier_until"],
		PolarCustomerID:     h["polar_sh_customer_id"],
		AccessToken:         Secret(h["access_token"]),
		RefreshToken:        Secret(h["refresh_token"]),
		ExpiresAt:           h["expires_at"],
		Actived:             h["actived"] == "true",
		ChatEnabled:         h["chat_enabled"] == "true",
		HasPermissions:      h["has_permissions"] == "true",
		UpToDatePermissions: h["up_to_date_permissions"] == "true",
	}
}

func (c *Client) checkAccountVersions(ctx context.Context, store kv, accounts []map[string]string, publish bool) (bool, error) {
	fenceKeys := make([]string, len(accounts))
	versions := make([]string, len(accounts))
	for i, a := range accounts {
		id, ok := a["id"]
		if !ok {
			id = "undefined"
		}
		fenceKeys[i] = PlanCacheFenceKey(id)
		versions[i] = a[PlanCacheVersionField]
	}
	payload := ""
	if publish {
		raw, err := marshalJSON(accounts)
		if err != nil {
			return false, err
		}
		payload = string(raw)
	}
	return store.CheckPlanAccounts(ctx, fenceKeys, accountsListKey, versions, payload)
}

// Account returns a Twitch account by ID, hydrating it from Mongo when the
// cache has no entry or the plan fence is newer. nil, nil means not found.
func (c *Client) Account(ctx context.Context, id string) (*Account, error) {
	hash, err := c.accountHash(ctx, id)
	if err != nil || hash == nil {
		return nil, err
	}
	acct := accountFromHash(hash)
	return &acct, nil
}

func (c *Client) accountHash(ctx context.Context, id string) (map[string]string, error) {
	hash, err := c.loadAccountHash(ctx, id)
	if err != nil {
		c.record(ctx, levelError, toBoth, "", core.Fields{
			"function": "TwitchStreamers.getTwitchAccountById", "id": id, "error": errText(err),
		})
		return nil, err
	}
	return hash, nil
}

func (c *Client) loadAccountHash(ctx context.Context, id string) (map[string]string, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	hash, err := store.HGetAll(ctx, accountDataKey(id))
	if err != nil {
		return nil, err
	}
	fresh := hash["id"] != ""
	if fresh {
		if fresh, err = c.checkAccountVersions(ctx, store, []map[string]string{hash}, false); err != nil {
			return nil, err
		}
	}
	if !fresh {
		if hash, err = c.hydrate(ctx, id); err != nil {
			return nil, err
		}
	}
	if hash == nil || hash["id"] == "" {
		return nil, nil
	}
	return hash, nil
}

// Accounts is getTwitchAccountsFromCache: the fenced twitch:accounts list,
// rebuilt from account hashes when missing or stale.
func (c *Client) Accounts(ctx context.Context) ([]Account, error) {
	accounts, err := c.accounts(ctx)
	if err != nil {
		c.record(ctx, levelError, toBoth, "", core.Fields{
			"function": "TwitchStreamers.getTwitchAccountsFromCache", "error": errText(err),
		})
		return nil, err
	}
	return accounts, nil
}

func (c *Client) accounts(ctx context.Context) ([]Account, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	for range 2 {
		cached, _, err := store.Get(ctx, accountsListKey)
		if err != nil {
			return nil, err
		}
		if cached != "" {
			list, err := decodeAccountList(cached)
			if err != nil {
				return nil, err
			}
			ok, err := c.checkAccountVersions(ctx, store, list, false)
			if err != nil {
				return nil, err
			}
			if ok {
				return publicAccounts(list), nil
			}
		}
		keys, err := store.ScanKeys(ctx, accountScanMatch)
		if err != nil {
			return nil, err
		}
		list := make([]map[string]string, 0, len(keys))
		for _, key := range keys {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			hash, err := store.HGetAll(ctx, key)
			if err != nil {
				return nil, err
			}
			if hash["id"] != "" {
				list = append(list, hash)
			}
		}
		ok, err := c.checkAccountVersions(ctx, store, list, true)
		if err != nil {
			return nil, err
		}
		if ok {
			return publicAccounts(list), nil
		}
	}
	return []Account{}, nil
}

func decodeAccountList(raw string) ([]map[string]string, error) {
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, fmt.Errorf("twitch:accounts is not an account list: %w", err)
	}
	out := make([]map[string]string, 0, len(items))
	for _, item := range items {
		m := make(map[string]string, len(item))
		for k, v := range item {
			if s, ok := v.(string); ok {
				m[k] = s
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func publicAccounts(list []map[string]string) []Account {
	out := make([]Account, 0, len(list))
	for _, h := range list {
		out = append(out, accountFromHash(h))
	}
	return out
}

// StreamerIDs is getTwitchStreamers: SMEMBERS streamers:by:id.
func (c *Client) StreamerIDs(ctx context.Context) ([]string, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err == nil {
		var ids []string
		if ids, err = store.SMembers(ctx, streamersByIDKey); err == nil {
			return ids, nil
		}
	}
	c.record(ctx, levelError, toBoth, "", core.Fields{"function": "TwitchStreamers.getTwitchStreamers", "error": errText(err)})
	return nil, err
}

// SyncAccountsFromDB is getTwitchAccountsFromDB (and updateTwitchAccountsInCache):
// every Twitch account is written to the cache unless its plan fence is
// newer. It returns the IDs that were written.
func (c *Client) SyncAccountsFromDB(ctx context.Context) ([]string, error) {
	accepted, err := c.syncAccounts(ctx)
	if err != nil {
		c.record(ctx, levelError, toBoth, "", core.Fields{"function": "TwitchStreamers.getTwitchAccountsFromDB", "error": errText(err)})
		return nil, err
	}
	c.record(ctx, levelInfo, toConsole, "", core.Fields{"message": "Accounts added to cache", "accepted": len(accepted)})
	return accepted, nil
}

func (c *Client) syncAccounts(ctx context.Context) ([]string, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	users, err := c.usersFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	docs, err := users.TwitchUsers(ctx)
	if err != nil {
		return nil, err
	}
	_ = store.Del(ctx, "streamers:by:name") // not awaited in TypeScript
	if err := store.Del(ctx, accountsListKey); err != nil {
		return nil, err
	}
	accepted := []string{}
	for _, user := range docs {
		if err := ctx.Err(); err != nil {
			return accepted, err
		}
		account, ok := findTwitchAccount(user, "")
		if !ok {
			return nil, fmt.Errorf("user %s has no Twitch account", userIDText(user))
		}
		id, _ := rawString(account, "id", "")
		written, err := c.writeAccountFromDoc(ctx, store, user, account, id)
		if err != nil {
			return nil, fmt.Errorf("account %s: %w", id, err)
		}
		if written == nil {
			continue
		}
		accepted = append(accepted, id)
		if err := store.SAdd(ctx, streamersByIDKey, id); err != nil {
			return nil, err
		}
	}
	return accepted, nil
}

// hydrate is hydrateTwitchAccountById; nil when the user is missing or the
// plan fence rejected two attempts.
func (c *Client) hydrate(ctx context.Context, id string) (map[string]string, error) {
	hash, err := c.hydrateOnce(ctx, id)
	if err != nil {
		c.record(ctx, levelError, toBoth, "", core.Fields{
			"function": "TwitchStreamers.hydrateTwitchAccountById", "id": id, "error": errText(err),
		})
		return nil, err
	}
	return hash, nil
}

func (c *Client) hydrateOnce(ctx context.Context, id string) (map[string]string, error) {
	store, err := c.kvFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	users, err := c.usersFor(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	for range 2 {
		user, err := users.TwitchUser(ctx, id)
		if err != nil {
			return nil, err
		}
		if user == nil {
			return nil, nil
		}
		account, ok := findTwitchAccount(user, id)
		if !ok {
			return nil, nil
		}
		written, err := c.writeAccountFromDoc(ctx, store, user, account, id)
		if err != nil {
			return nil, err
		}
		if written == nil {
			continue
		}
		if err := store.SAdd(ctx, streamersByIDKey, id); err != nil {
			return nil, err
		}
		if err := store.Del(ctx, accountsListKey); err != nil {
			return nil, err
		}
		return written.toMap(), nil
	}
	return nil, nil
}

// writeAccountFromDoc builds the cache payload and writes it through the
// plan fence. It returns nil when the fence is newer than the user's plan.
func (c *Client) writeAccountFromDoc(ctx context.Context, store kv, user, account bson.Raw, id string) (cacheRecord, error) {
	existing, _, err := store.HGet(ctx, accountDataKey(id), "expires_at")
	if err != nil {
		return nil, err
	}
	record, err := c.buildCacheRecord(user, account, existing)
	if err != nil {
		return nil, err
	}
	version := ""
	if ms, ok := rawDateMillis(user, "polar_plan_event_at"); ok {
		if key, keep := rawString(user, "polar_plan_event_key", ""); keep && key != "" {
			version = planVersionFromMillis(ms, key)
		}
	}
	ok, err := store.WritePlanAccount(ctx, PlanCacheFenceKey(id), accountDataKey(id), accountsListKey, version, record.pairs(version))
	if err != nil || !ok {
		return nil, err
	}
	return record, nil
}

func (c *Client) buildCacheRecord(user, account bson.Raw, existingExpiresAt string) (cacheRecord, error) {
	tc, err := c.tokenCipher()
	if err != nil {
		return nil, err
	}
	decrypt := func(key string) (string, error) {
		t := rawToken(account, key)
		plain, _, err := tc.decrypt(t.IV, t.Content)
		return plain, err
	}
	refresh, err := decrypt("refresh_token")
	if err != nil {
		return nil, err
	}
	access, err := decrypt("access_token")
	if err != nil {
		return nil, err
	}
	var record cacheRecord
	addString := func(key string, doc bson.Raw, field, fallback string) {
		if v, keep := rawString(doc, field, fallback); keep {
			record = append(record, cacheField{key, v})
		}
	}
	boolText := func(field string) string {
		if rawTruthy(account, field) {
			return "true"
		}
		return "false"
	}
	addString("id", account, "id", "")
	addString("name", account, "name", "")
	addString("email", account, "email", "")
	addString("plan_tier", user, "plan_tier", "free")
	record = append(record, cacheField{"plan_tier_until", rawDateString(user, "plan_tier_until")})
	addString("polar_sh_customer_id", user, "polar_sh_customer_id", "")
	record = append(record, cacheField{"refresh_token", refresh}, cacheField{"access_token", access})
	if existingExpiresAt != "" {
		record = append(record, cacheField{"expires_at", existingExpiresAt})
	} else if persisted, ok := rawNumberText(account, "access_token_expires_at"); ok {
		record = append(record, cacheField{"expires_at", persisted})
	}
	record = append(record,
		cacheField{"actived", boolText("actived")},
		cacheField{"chat_enabled", boolText("chat_enabled")},
		cacheField{"has_permissions", boolText("has_permissions")},
		cacheField{"up_to_date_permissions", boolText("up_to_date_permissions")},
	)
	return record, nil
}

func userIDText(user bson.Raw) string {
	rv, ok := lookupRaw(user, "_id")
	if !ok {
		return "unknown"
	}
	if oid, isOID := rv.ObjectIDOK(); isOID {
		return oid.Hex()
	}
	return "unknown"
}
