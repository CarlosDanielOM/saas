package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	usersCollectionName = "users"
	twitchAccountType   = "twitch"

	planCacheVersionField = "__polar_plan_version"
	planCacheFencePrefix  = "twitch:"
	planCacheFenceSuffix  = ":ai:credits:plan-version"
	planAccountsKey       = "twitch:accounts"

	streamerIDsKey   = "streamers:by:id"
	streamerNamesKey = "streamers:by:name"

	accountKeyPrefix = "accounts:"
	accountKeySuffix = ":data"
	refreshLockPre   = "locks:refresh:"
)

// Exact Lua scripts from plan_cache_fence.ts.
const writePlanAccountScript = `
local fence = redis.call('GET', KEYS[1])
if fence and fence > ARGV[1] then return 0 end
redis.call('HSET', KEYS[2], unpack(ARGV, 2))
redis.call('DEL', KEYS[3])
return 1
`

const checkPlanAccountsScript = `
for index = 1, #ARGV - 1 do
    local fence = redis.call('GET', KEYS[index])
    if fence and fence > ARGV[index] then return 0 end
end
if ARGV[#ARGV] ~= '' then
    redis.call('SET', KEYS[#KEYS], ARGV[#ARGV], 'EX', 3600)
end
return 1
`

// Account is one account entry from accounts:<type>:<id>:data. The flags and
// expires_at stay strings because that is their exact cache representation.
type Account struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Email               string `json:"email"`
	PlanTier            string `json:"plan_tier"`
	PlanTierUntil       string `json:"plan_tier_until"`
	PolarSHCustomerID   string `json:"polar_sh_customer_id"`
	RefreshToken        string `json:"refresh_token"`
	AccessToken         string `json:"access_token"`
	ExpiresAt           string `json:"expires_at,omitempty"`
	Actived             string `json:"actived"`
	ChatEnabled         string `json:"chat_enabled"`
	HasPermissions      string `json:"has_permissions"`
	UpToDatePermissions string `json:"up_to_date_permissions"`
}

func (a *Account) hasValidPermissions() bool {
	return a != nil && a.HasPermissions == "true"
}

var planAccountProjection = bson.M{
	"_id":                  1,
	"accounts":             1,
	"plan_tier":            1,
	"plan_tier_until":      1,
	"polar_sh_customer_id": 1,
	"polar_plan_event_at":  1,
	"polar_plan_event_key": 1,
}

type userStore interface {
	FindUsersWithTwitchAccounts(ctx context.Context, projection bson.M) ([]bson.M, error)
	FindUserByAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error)
	FindUserByTwitchAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error)
	UpdateAccountTokens(ctx context.Context, id string, refreshToken, accessToken any, expiresAt int64) error
	InvalidateAccountTokens(ctx context.Context, id string) error
}

type mongoUserStore struct {
	env *platform.Env
}

func (s *mongoUserStore) collection(ctx context.Context, caller string) (*mongo.Collection, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("twitch: mongo is not configured")
	}
	db, err := s.env.Mongo.Database(ensureContext(ctx), caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("twitch: mongo database is nil")
	}
	return db.Collection(usersCollectionName), nil
}

func decodeDocuments(ctx context.Context, cursor *mongo.Cursor) ([]bson.M, error) {
	var docs []bson.M
	for cursor.Next(ctx) {
		var item bson.M
		if err := cursor.Decode(&item); err != nil {
			return nil, err
		}
		docs = append(docs, item)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return docs, nil
}

func (s *mongoUserStore) FindUsersWithTwitchAccounts(ctx context.Context, projection bson.M) ([]bson.M, error) {
	collection, err := s.collection(ctx, "TwitchStreamers")
	if err != nil {
		return nil, err
	}
	findOptions := options.Find()
	if projection != nil {
		findOptions.SetProjection(projection)
	}
	cursor, err := collection.Find(ctx, bson.M{"accounts.type": twitchAccountType}, findOptions)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	return decodeDocuments(ctx, cursor)
}

func (s *mongoUserStore) findOne(ctx context.Context, caller string, filter, projection bson.M) (bson.M, error) {
	collection, err := s.collection(ctx, caller)
	if err != nil {
		return nil, err
	}
	findOptions := options.FindOne()
	if projection != nil {
		findOptions.SetProjection(projection)
	}
	var document bson.M
	err = collection.FindOne(ctx, filter, findOptions).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return document, nil
}

func (s *mongoUserStore) FindUserByAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error) {
	return s.findOne(ctx, "Tokens", bson.M{"accounts.id": id}, projection)
}

func (s *mongoUserStore) FindUserByTwitchAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error) {
	return s.findOne(ctx, "TwitchStreamers", bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{"id": id, "type": twitchAccountType}},
	}, projection)
}

func (s *mongoUserStore) UpdateAccountTokens(ctx context.Context, id string, refreshToken, accessToken any, expiresAt int64) error {
	collection, err := s.collection(ctx, "Tokens")
	if err != nil {
		return err
	}
	_, err = collection.UpdateOne(ctx, bson.M{"accounts.id": id}, bson.M{"$set": bson.M{
		"accounts.$.refresh_token":           refreshToken,
		"accounts.$.access_token":            accessToken,
		"accounts.$.access_token_expires_at": expiresAt,
		"accounts.$.has_permissions":         true,
		"accounts.$.up_to_date_permissions":  true,
	}})
	return err
}

func (s *mongoUserStore) InvalidateAccountTokens(ctx context.Context, id string) error {
	collection, err := s.collection(ctx, "Tokens")
	if err != nil {
		return err
	}
	nullToken := nullTokenDocument()
	_, err = collection.UpdateOne(ctx, bson.M{"accounts.id": id}, bson.M{"$set": bson.M{
		"accounts.$.refresh_token":           nullToken,
		"accounts.$.access_token":            nullToken,
		"accounts.$.access_token_expires_at": nil,
		"accounts.$.has_permissions":         false,
		"accounts.$.up_to_date_permissions":  false,
	}})
	return err
}

func (c *Client) userStore() userStore {
	if c != nil && c.store != nil {
		return c.store
	}
	var env *platform.Env
	if c != nil {
		env = c.env
	}
	return &mongoUserStore{env: env}
}

func accountDataKey(accountType, id string) string {
	return accountKeyPrefix + accountType + ":" + id + accountKeySuffix
}

func refreshLockKey(accountType, id string) string {
	return refreshLockPre + accountType + ":" + id
}

func planCacheFenceKey(id string) string {
	return planCacheFencePrefix + id + planCacheFenceSuffix
}

func planCacheVersion(at time.Time, key string) string {
	if at.IsZero() || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}

func boolCacheString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func formatPlanTierUntil(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Local().Format("Mon Jan 02 2006")
}

func mapFromHash(hash map[string]string) bson.M {
	if len(hash) == 0 {
		return nil
	}
	out := make(bson.M, len(hash))
	for key, value := range hash {
		out[key] = value
	}
	return out
}

func accountFromCacheMap(document bson.M) Account {
	return Account{
		ID:                  doc.String(document, "id"),
		Name:                doc.String(document, "name"),
		Email:               doc.String(document, "email"),
		PlanTier:            doc.String(document, "plan_tier"),
		PlanTierUntil:       doc.String(document, "plan_tier_until"),
		PolarSHCustomerID:   doc.String(document, "polar_sh_customer_id"),
		RefreshToken:        doc.String(document, "refresh_token"),
		AccessToken:         doc.String(document, "access_token"),
		ExpiresAt:           doc.String(document, "expires_at"),
		Actived:             doc.String(document, "actived"),
		ChatEnabled:         doc.String(document, "chat_enabled"),
		HasPermissions:      doc.String(document, "has_permissions"),
		UpToDatePermissions: doc.String(document, "up_to_date_permissions"),
	}
}

func sortAccountDocumentsByID(documents []bson.M) {
	sort.SliceStable(documents, func(i, j int) bool {
		left := doc.String(documents[i], "id")
		right := doc.String(documents[j], "id")
		leftNumber, leftErr := strconv.ParseInt(left, 10, 64)
		rightNumber, rightErr := strconv.ParseInt(right, 10, 64)
		if leftErr == nil && rightErr == nil {
			if leftNumber != rightNumber {
				return leftNumber < rightNumber
			}
			return left < right
		}
		return left < right
	})
}

func accountsFromCacheMaps(documents []bson.M) []Account {
	accounts := make([]Account, 0, len(documents))
	for _, document := range documents {
		accounts = append(accounts, accountFromCacheMap(document))
	}
	return accounts
}

func (c *Client) decryptAccountToken(accountDocument bson.M, field string) (string, error) {
	tokenDocument := doc.Map(accountDocument, field)
	if tokenDocument == nil {
		return "", nil
	}
	iv := doc.String(tokenDocument, "iv")
	content := doc.String(tokenDocument, "content")
	if iv == "" || content == "" {
		return "", nil
	}
	return c.decryptToken(iv, content)
}

func (c *Client) accountFromDocuments(userDocument, accountDocument bson.M, existingExpiresAt string) (Account, error) {
	refreshToken, err := c.decryptAccountToken(accountDocument, "refresh_token")
	if err != nil {
		return Account{}, err
	}
	accessToken, err := c.decryptAccountToken(accountDocument, "access_token")
	if err != nil {
		return Account{}, err
	}
	expiresAt := existingExpiresAt
	if expiresAt == "" {
		if persisted := doc.Int(accountDocument, "access_token_expires_at"); persisted != 0 {
			expiresAt = strconv.FormatInt(persisted, 10)
		}
	}
	planTier := "free"
	if doc.Get(userDocument, "plan_tier") != nil {
		planTier = doc.String(userDocument, "plan_tier")
	}
	return Account{
		ID:                  doc.String(accountDocument, "id"),
		Name:                doc.String(accountDocument, "name"),
		Email:               doc.String(accountDocument, "email"),
		PlanTier:            planTier,
		PlanTierUntil:       formatPlanTierUntil(doc.Time(userDocument, "plan_tier_until")),
		PolarSHCustomerID:   doc.String(userDocument, "polar_sh_customer_id"),
		RefreshToken:        refreshToken,
		AccessToken:         accessToken,
		ExpiresAt:           expiresAt,
		Actived:             boolCacheString(doc.Bool(accountDocument, "actived")),
		ChatEnabled:         boolCacheString(doc.Bool(accountDocument, "chat_enabled")),
		HasPermissions:      boolCacheString(doc.Bool(accountDocument, "has_permissions")),
		UpToDatePermissions: boolCacheString(doc.Bool(accountDocument, "up_to_date_permissions")),
	}, nil
}

// accountCachePayload builds the exact field/value pair order written by
// writeAccount's sanitizeCachePayload and spread.
func accountCachePayload(account Account, version string) []any {
	payload := []any{
		"id", account.ID,
		"name", account.Name,
		"email", account.Email,
		"plan_tier", account.PlanTier,
		"plan_tier_until", account.PlanTierUntil,
		"polar_sh_customer_id", account.PolarSHCustomerID,
		"refresh_token", account.RefreshToken,
		"access_token", account.AccessToken,
	}
	if account.ExpiresAt != "" {
		payload = append(payload, "expires_at", account.ExpiresAt)
	}
	payload = append(payload,
		"actived", account.Actived,
		"chat_enabled", account.ChatEnabled,
		"has_permissions", account.HasPermissions,
		"up_to_date_permissions", account.UpToDatePermissions,
		planCacheVersionField, version,
	)
	return payload
}

func writePlanAccount(ctx context.Context, cache redis.UniversalClient, userDocument bson.M, account Account) (bool, error) {
	version := planCacheVersion(
		doc.Time(userDocument, "polar_plan_event_at"),
		doc.String(userDocument, "polar_plan_event_key"),
	)
	keys := []string{
		planCacheFenceKey(account.ID),
		accountDataKey(twitchAccountType, account.ID),
		planAccountsKey,
	}
	args := []any{version}
	args = append(args, accountCachePayload(account, version)...)
	result, err := cache.Eval(ctx, writePlanAccountScript, keys, args...).Result()
	if err != nil {
		return false, err
	}
	written, ok := asInt64(result)
	return ok && written == 1, nil
}

func checkPlanAccounts(ctx context.Context, cache redis.UniversalClient, accounts []bson.M, publish bool) (bool, error) {
	keys := make([]string, 0, len(accounts)+1)
	args := make([]any, 0, len(accounts)+1)
	for _, account := range accounts {
		keys = append(keys, planCacheFenceKey(doc.String(account, "id")))
		args = append(args, doc.String(account, planCacheVersionField))
	}
	keys = append(keys, planAccountsKey)
	publishValue := ""
	if publish {
		encoded, err := marshalJSONNoEscape(accounts)
		if err != nil {
			return false, err
		}
		publishValue = string(encoded)
	}
	args = append(args, publishValue)
	result, err := cache.Eval(ctx, checkPlanAccountsScript, keys, args...).Result()
	if err != nil {
		return false, err
	}
	checked, ok := asInt64(result)
	return ok && checked == 1, nil
}

func scanKeys(ctx context.Context, cache redis.UniversalClient, pattern string) ([]string, error) {
	cursor := uint64(0)
	seen := map[string]struct{}{}
	keys := make([]string, 0)
	for {
		page, next, err := cache.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return nil, err
		}
		for _, key := range page {
			if _, found := seen[key]; !found {
				seen[key] = struct{}{}
				keys = append(keys, key)
			}
		}
		if next == 0 || next == cursor {
			break
		}
		cursor = next
	}
	return keys, nil
}

func (c *Client) logAccountsError(ctx context.Context, function string, fields map[string]any, err error) {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["function"] = function
	fields["error"] = err.Error()
	c.log(ctx, platform.LogLevelError, "", function, fields, platform.LogOptions{Destination: platform.LogDestinationBoth})
}

// GetTwitchAccountsFromCache mirrors getTwitchAccountsFromCache, including
// its catch-and-return-empty behavior on cache/read failures.
func (c *Client) GetTwitchAccountsFromCache(ctx context.Context) ([]Account, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) ([]Account, error) {
		c.logAccountsError(ctx, "TwitchStreamers.getTwitchAccountsFromCache", nil, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []Account{}, nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return fail(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		cached, err := cache.Get(ctx, planAccountsKey).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return fail(err)
		}
		if err == nil && cached != "" {
			var accounts []bson.M
			if decodeErr := json.Unmarshal([]byte(cached), &accounts); decodeErr != nil {
				return fail(decodeErr)
			}
			if accounts == nil && cached != "[]" {
				// JSON null parses without error in Go but throws in TS (.map on null).
				return fail(errors.New("cached twitch accounts is not an array"))
			}
			valid, err := checkPlanAccounts(ctx, cache, accounts, false)
			if err != nil {
				return fail(err)
			}
			if valid {
				return accountsFromCacheMaps(accounts), nil
			}
		}
		keys, err := scanKeys(ctx, cache, "accounts:twitch:*:data")
		if err != nil {
			return fail(err)
		}
		accounts := make([]bson.M, 0, len(keys))
		for _, key := range keys {
			hash, err := cache.HGetAll(ctx, key).Result()
			if err != nil {
				return fail(err)
			}
			document := mapFromHash(hash)
			if document == nil || doc.String(document, "id") == "" {
				continue
			}
			accounts = append(accounts, document)
		}
		sortAccountDocumentsByID(accounts)
		valid, err := checkPlanAccounts(ctx, cache, accounts, true)
		if err != nil {
			return fail(err)
		}
		if valid {
			return accountsFromCacheMaps(accounts), nil
		}
	}
	return []Account{}, nil
}

// GetTwitchAccountsFromDB refreshes accounts:twitch:*:data and streamers:by:id
// from the users collection, mirroring getTwitchAccountsFromDB's
// catch-and-return-null behavior on failures.
func (c *Client) GetTwitchAccountsFromDB(ctx context.Context) ([]Account, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) ([]Account, error) {
		c.logAccountsError(ctx, "TwitchStreamers.getTwitchAccountsFromDB", nil, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return fail(err)
	}
	users, err := c.userStore().FindUsersWithTwitchAccounts(ctx, planAccountProjection)
	if err != nil {
		return fail(err)
	}
	_ = cache.Del(ctx, streamerNamesKey).Err()
	if err := cache.Del(ctx, planAccountsKey).Err(); err != nil {
		return fail(err)
	}
	accepted := make([]Account, 0, len(users))
	for _, user := range users {
		var accountDocument bson.M
		for _, item := range doc.Array(user, "accounts") {
			candidate := doc.Map(item)
			if doc.String(candidate, "type") == twitchAccountType {
				accountDocument = candidate
				break
			}
		}
		if accountDocument == nil {
			return fail(errors.New("twitch account missing from user document"))
		}
		id := doc.String(accountDocument, "id")
		existingExpiresAt, err := cache.HGet(ctx, accountDataKey(twitchAccountType, id), "expires_at").Result()
		if errors.Is(err, redis.Nil) {
			existingExpiresAt, err = "", nil
		}
		if err != nil {
			return fail(err)
		}
		account, err := c.accountFromDocuments(user, accountDocument, existingExpiresAt)
		if err != nil {
			return fail(err)
		}
		written, err := writePlanAccount(ctx, cache, user, account)
		if err != nil {
			return fail(err)
		}
		if !written {
			continue
		}
		accepted = append(accepted, account)
		if err := cache.SAdd(ctx, streamerIDsKey, account.ID).Err(); err != nil {
			return fail(err)
		}
	}
	c.log(ctx, platform.LogLevelInfo, "", "Accounts added to cache", nil, platform.LogOptions{Destination: platform.LogDestinationConsole})
	return accepted, nil
}

// UpdateTwitchAccountsInCache mirrors updateTwitchAccountsInCache.
func (c *Client) UpdateTwitchAccountsInCache(ctx context.Context) error {
	ctx = ensureContext(ctx)
	_, err := c.GetTwitchAccountsFromDB(ctx)
	if err != nil {
		c.logAccountsError(ctx, "TwitchStreamers.updateTwitchAccountsInCache", nil, err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	c.log(ctx, platform.LogLevelInfo, "", "Accounts updated in cache", nil, platform.LogOptions{Destination: platform.LogDestinationConsole})
	return nil
}

func (c *Client) hydrateTwitchAccountByID(ctx context.Context, id string) (*Account, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) (*Account, error) {
		c.logAccountsError(ctx, "TwitchStreamers.hydrateTwitchAccountById", map[string]any{"id": id}, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return fail(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		user, err := c.userStore().FindUserByTwitchAccountID(ctx, id, planAccountProjection)
		if err != nil {
			return fail(err)
		}
		if user == nil {
			return nil, nil
		}
		var accountDocument bson.M
		for _, item := range doc.Array(user, "accounts") {
			candidate := doc.Map(item)
			if doc.String(candidate, "type") == twitchAccountType && doc.String(candidate, "id") == id {
				accountDocument = candidate
				break
			}
		}
		if accountDocument == nil {
			return nil, nil
		}
		existingExpiresAt, err := cache.HGet(ctx, accountDataKey(twitchAccountType, id), "expires_at").Result()
		if errors.Is(err, redis.Nil) {
			existingExpiresAt, err = "", nil
		}
		if err != nil {
			return fail(err)
		}
		account, err := c.accountFromDocuments(user, accountDocument, existingExpiresAt)
		if err != nil {
			return fail(err)
		}
		written, err := writePlanAccount(ctx, cache, user, account)
		if err != nil {
			return fail(err)
		}
		if !written {
			continue
		}
		if err := cache.SAdd(ctx, streamerIDsKey, id).Err(); err != nil {
			return fail(err)
		}
		if err := cache.Del(ctx, planAccountsKey).Err(); err != nil {
			return fail(err)
		}
		return &account, nil
	}
	return nil, nil
}

// GetTwitchAccountByID returns one account from accounts:twitch:<id>:data,
// hydrating and fenced-writing it from Mongo when missing or stale. Like the
// baseline it logs lookup failures and returns nil instead of throwing.
func (c *Client) GetTwitchAccountByID(ctx context.Context, id string) (*Account, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) (*Account, error) {
		c.logAccountsError(ctx, "TwitchStreamers.getTwitchAccountById", map[string]any{"id": id}, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return fail(err)
	}
	hash, err := cache.HGetAll(ctx, accountDataKey(twitchAccountType, id)).Result()
	if err != nil {
		return fail(err)
	}
	accountDocument := mapFromHash(hash)
	if accountDocument == nil || doc.String(accountDocument, "id") == "" {
		hydrated, hydrateErr := c.hydrateTwitchAccountByID(ctx, id)
		if hydrateErr != nil {
			return nil, hydrateErr
		}
		return hydrated, nil
	}
	valid, err := checkPlanAccounts(ctx, cache, []bson.M{accountDocument}, false)
	if err != nil {
		return fail(err)
	}
	if !valid {
		hydrated, hydrateErr := c.hydrateTwitchAccountByID(ctx, id)
		if hydrateErr != nil {
			return nil, hydrateErr
		}
		return hydrated, nil
	}
	account := accountFromCacheMap(accountDocument)
	return &account, nil
}

// GetTwitchStreamers returns streamers:by:id members, logging cache failures
// and returning an empty list like the baseline helper.
func (c *Client) GetTwitchStreamers(ctx context.Context) ([]string, error) {
	ctx = ensureContext(ctx)
	fail := func(err error) ([]string, error) {
		c.logAccountsError(ctx, "TwitchStreamers.getTwitchStreamers", nil, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []string{}, nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return fail(err)
	}
	members, err := cache.SMembers(ctx, streamerIDsKey).Result()
	if err != nil {
		return fail(err)
	}
	if members == nil {
		members = []string{}
	}
	return members, nil
}

func (c *Client) getAccountRefreshToken(ctx context.Context, id, accountType string) (string, error) {
	ctx = ensureContext(ctx)
	logError := func(err error) (string, error) {
		c.log(ctx, platform.LogLevelError, "", "TwitchStreamers.getAccountRefreshTokenById", map[string]any{
			"function":     "TwitchStreamers.getAccountRefreshTokenById",
			"id":           id,
			"account_type": accountType,
			"error":        err.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: id})
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return logError(err)
	}
	refreshToken, err := cache.HGet(ctx, accountDataKey(accountType, id), "refresh_token").Result()
	if errors.Is(err, redis.Nil) {
		refreshToken, err = "", nil
	}
	if err != nil {
		return logError(err)
	}
	if refreshToken == "" && accountType == twitchAccountType {
		hydrated, hydrateErr := c.hydrateTwitchAccountByID(ctx, id)
		if hydrateErr != nil && ctx.Err() != nil {
			return "", hydrateErr
		}
		if hydrateErr == nil && hydrated != nil {
			refreshToken = hydrated.RefreshToken
		}
	}
	if refreshToken == "" {
		return "", nil
	}
	return refreshToken, nil
}

// GetAccountRefreshTokenByID mirrors getAccountRefreshTokenById.
func (c *Client) GetAccountRefreshTokenByID(ctx context.Context, id, accountType string) (string, error) {
	return c.getAccountRefreshToken(ensureContext(ctx), id, accountType)
}

func (c *Client) logTokenException(ctx context.Context, id, accountType, caller string, err error) {
	c.log(ctx, platform.LogLevelError, "", "TwitchStreamers.getAccountTokenById", map[string]any{
		"function":     "TwitchStreamers.getAccountTokenById",
		"id":           id,
		"account_type": accountType,
		"caller":       caller,
		"action":       "exception",
		"error":        err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
}

func (c *Client) tokenReadFailed(ctx context.Context, id, accountType, caller string, err error) (string, error) {
	c.logTokenException(ctx, id, accountType, caller, err)
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", nil
}

func (c *Client) acquireRefreshLock(ctx context.Context, cache redis.UniversalClient, lockKey string) (string, error) {
	lockValue := c.newUUIDValue()
	acquired, err := cache.SetNX(ctx, lockKey, lockValue, accountRefreshLockTTL).Result()
	if err != nil {
		return "", err
	}
	if !acquired {
		return "", nil
	}
	return lockValue, nil
}

func (c *Client) releaseRefreshLock(ctx context.Context, cache redis.UniversalClient, lockKey, lockValue string) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ensureContext(ctx)), 2*time.Second)
	defer cancel()
	current, err := cache.Get(releaseCtx, lockKey).Result()
	if err != nil {
		return
	}
	if current == lockValue {
		_ = cache.Del(releaseCtx, lockKey).Err()
	}
}

func (c *Client) waitForRefreshedToken(ctx context.Context, cache redis.UniversalClient, dataKey, lockKey, rejectedAccessToken string) (string, error) {
	deadline := c.now().Add(accountRefreshWaitTimeout)
	for poll := 0; poll < accountRefreshWaitMaxPolls; poll++ {
		if !c.now().Before(deadline) {
			break
		}
		if err := c.sleep(ctx, accountRefreshWaitPoll); err != nil {
			return "", err
		}
		token, err := cache.HGet(ctx, dataKey, "access_token").Result()
		if errors.Is(err, redis.Nil) {
			token, err = "", nil
		}
		if err != nil {
			return "", err
		}
		expiresAt, err := cache.HGet(ctx, dataKey, "expires_at").Result()
		if errors.Is(err, redis.Nil) {
			expiresAt, err = "", nil
		}
		if err != nil {
			return "", err
		}
		if token != "" && token != rejectedAccessToken &&
			isAccessTokenUsable(token, expiresAt, accountWaitExpirySkewSecs, c.now().Unix()) {
			return token, nil
		}
		lockHeld, err := cache.Exists(ctx, lockKey).Result()
		if err != nil {
			return "", err
		}
		if lockHeld != 1 {
			break
		}
	}
	return "", nil
}

func (c *Client) performTwitchTokenRefresh(ctx context.Context, id, accountType, caller string) (RefreshResult, error) {
	refreshToken, err := c.getAccountRefreshToken(ctx, id, accountType)
	if err != nil && ctx.Err() != nil {
		return RefreshResult{}, ctx.Err()
	}
	if err != nil || refreshToken == "" {
		c.log(ctx, platform.LogLevelError, "", "TwitchStreamers.getAccountTokenById", map[string]any{
			"function":     "TwitchStreamers.getAccountTokenById",
			"id":           id,
			"account_type": accountType,
			"caller":       caller,
			"action":       "refresh_failed",
			"reason":       "refresh_token_not_found",
		}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
		return RefreshResult{}, nil
	}
	result, err := c.RefreshTwitchToken(ctx, refreshToken, id, RefreshContext{
		Endpoint: "token_refresh",
		URL:      oauthTokenURL,
		Caller:   caller,
	})
	if err != nil {
		return RefreshResult{}, err
	}
	if result.Token == "" {
		fields := map[string]any{
			"function":     "TwitchStreamers.getAccountTokenById",
			"id":           id,
			"account_type": accountType,
			"caller":       caller,
			"action":       "refresh_failed",
			"reason":       result.Kind,
			"status":       nullableInt(result.Status),
			"message":      nullableString(result.Message),
		}
		c.log(ctx, platform.LogLevelError, "", "TwitchStreamers.getAccountTokenById", fields,
			platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
		return result, nil
	}
	fields := map[string]any{
		"function":     "TwitchStreamers.getAccountTokenById",
		"id":           id,
		"account_type": accountType,
		"caller":       caller,
		"action":       "token_refreshed_successfully",
	}
	if result.ExpiresIn != nil {
		fields["expiresIn"] = *result.ExpiresIn
	} else {
		fields["expiresIn"] = nil
	}
	c.log(ctx, platform.LogLevelInfo, "", "TwitchStreamers.getAccountTokenById", fields,
		platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
	return result, nil
}

func (c *Client) getAccountToken(ctx context.Context, id, accountType, rejectedAccessToken, caller string) (string, error) {
	ctx = ensureContext(ctx)
	cache, err := c.cacheClient(ctx, "TwitchStreamers")
	if err != nil {
		return c.tokenReadFailed(ctx, id, accountType, caller, err)
	}
	dataKey := accountDataKey(accountType, id)
	token, err := cache.HGet(ctx, dataKey, "access_token").Result()
	if errors.Is(err, redis.Nil) {
		token, err = "", nil
	}
	if err != nil {
		return c.tokenReadFailed(ctx, id, accountType, caller, err)
	}
	expiresAt, err := cache.HGet(ctx, dataKey, "expires_at").Result()
	if errors.Is(err, redis.Nil) {
		expiresAt, err = "", nil
	}
	if err != nil {
		return c.tokenReadFailed(ctx, id, accountType, caller, err)
	}
	nowSeconds := c.nowUnix()
	parsedExpiry, hasExpiry := parseJavaScriptInt(expiresAt)
	var secondsUntilExpiry any
	if hasExpiry {
		secondsUntilExpiry = parsedExpiry - nowSeconds
	}
	expiresAtField := "not set"
	if expiresAt != "" {
		expiresAtField = expiresAt
	}
	c.log(ctx, platform.LogLevelDebug, "", "TwitchStreamers.getAccountTokenById", map[string]any{
		"function":           "TwitchStreamers.getAccountTokenById",
		"id":                 id,
		"account_type":       accountType,
		"caller":             caller,
		"hasToken":           token != "",
		"hasExpiresAt":       expiresAt != "",
		"expiresAt":          expiresAtField,
		"secondsUntilExpiry": secondsUntilExpiry,
	}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
	if token != "" && token != rejectedAccessToken &&
		isAccessTokenUsable(token, expiresAt, accountExpirySkewSeconds, nowSeconds) {
		c.log(ctx, platform.LogLevelDebug, "", "TwitchStreamers.getAccountTokenById", map[string]any{
			"function":           "TwitchStreamers.getAccountTokenById",
			"id":                 id,
			"account_type":       accountType,
			"caller":             caller,
			"action":             "returning_cached_token",
			"secondsUntilExpiry": secondsUntilExpiry,
		}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
		return token, nil
	}
	reason := "no_cached_token"
	if token != "" {
		switch {
		case token == rejectedAccessToken:
			reason = "rejected_by_twitch"
		case hasExpiry:
			reason = "near_or_expired"
		default:
			reason = "missing_or_invalid_expires_at"
		}
	}
	c.log(ctx, platform.LogLevelInfo, "", "TwitchStreamers.getAccountTokenById", map[string]any{
		"function":           "TwitchStreamers.getAccountTokenById",
		"id":                 id,
		"account_type":       accountType,
		"caller":             caller,
		"action":             "token_needs_refresh",
		"reason":             reason,
		"secondsUntilExpiry": secondsUntilExpiry,
		"skewSeconds":        accountExpirySkewSeconds,
	}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
	if accountType != twitchAccountType {
		c.log(ctx, platform.LogLevelError, "", "TwitchStreamers.getAccountTokenById", map[string]any{
			"function":     "TwitchStreamers.getAccountTokenById",
			"id":           id,
			"account_type": accountType,
			"caller":       caller,
			"action":       "refresh_failed",
			"reason":       "refresh_not_implemented_for_" + accountType,
		}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
		return "", nil
	}
	lockKey := refreshLockKey(accountType, id)
	lockValue, err := c.acquireRefreshLock(ctx, cache, lockKey)
	if err != nil {
		return c.tokenReadFailed(ctx, id, accountType, caller, err)
	}
	if lockValue == "" {
		winnerToken, err := c.waitForRefreshedToken(ctx, cache, dataKey, lockKey, rejectedAccessToken)
		if err != nil {
			return c.tokenReadFailed(ctx, id, accountType, caller, err)
		}
		if winnerToken != "" {
			c.log(ctx, platform.LogLevelDebug, "", "TwitchStreamers.getAccountTokenById", map[string]any{
				"function":     "TwitchStreamers.getAccountTokenById",
				"id":           id,
				"account_type": accountType,
				"caller":       caller,
				"action":       "returned_token_from_concurrent_refresh",
			}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
			return winnerToken, nil
		}
		lockValue, err = c.acquireRefreshLock(ctx, cache, lockKey)
		if err != nil {
			return c.tokenReadFailed(ctx, id, accountType, caller, err)
		}
		if lockValue == "" {
			c.log(ctx, platform.LogLevelWarn, "", "TwitchStreamers.getAccountTokenById", map[string]any{
				"function":     "TwitchStreamers.getAccountTokenById",
				"id":           id,
				"account_type": accountType,
				"caller":       caller,
				"action":       "refresh_lock_unavailable",
			}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
			return "", nil
		}
		c.log(ctx, platform.LogLevelInfo, "", "TwitchStreamers.getAccountTokenById", map[string]any{
			"function":     "TwitchStreamers.getAccountTokenById",
			"id":           id,
			"account_type": accountType,
			"caller":       caller,
			"action":       "refresh_lock_takeover",
		}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
	}
	refreshed := ""
	innerErr := func() error {
		defer c.releaseRefreshLock(ctx, cache, lockKey, lockValue)
		lockedToken, err := cache.HGet(ctx, dataKey, "access_token").Result()
		if errors.Is(err, redis.Nil) {
			lockedToken, err = "", nil
		}
		if err != nil {
			return err
		}
		lockedExpiresAt, err := cache.HGet(ctx, dataKey, "expires_at").Result()
		if errors.Is(err, redis.Nil) {
			lockedExpiresAt, err = "", nil
		}
		if err != nil {
			return err
		}
		if lockedToken != "" && lockedToken != rejectedAccessToken &&
			isAccessTokenUsable(lockedToken, lockedExpiresAt, accountExpirySkewSeconds, c.nowUnix()) {
			c.log(ctx, platform.LogLevelDebug, "", "TwitchStreamers.getAccountTokenById", map[string]any{
				"function":     "TwitchStreamers.getAccountTokenById",
				"id":           id,
				"account_type": accountType,
				"caller":       caller,
				"action":       "returned_token_refreshed_before_lock",
			}, platform.LogOptions{Destination: platform.LogDestinationCache, ChannelID: id})
			refreshed = lockedToken
			return nil
		}
		result, err := c.performTwitchTokenRefresh(ctx, id, accountType, caller)
		if err != nil {
			return err
		}
		if result.Token != "" && result.Token != rejectedAccessToken {
			refreshed = result.Token
		}
		return nil
	}()
	if innerErr != nil {
		return c.tokenReadFailed(ctx, id, accountType, caller, innerErr)
	}
	return refreshed, nil
}

// GetAccountTokenByID mirrors getAccountTokenById for the twitch account type.
func (c *Client) GetAccountTokenByID(ctx context.Context, id, accountType, rejectedAccessToken string) (string, error) {
	if accountType == "" {
		accountType = twitchAccountType
	}
	return c.getAccountToken(ensureContext(ctx), id, accountType, rejectedAccessToken, "unknown")
}
