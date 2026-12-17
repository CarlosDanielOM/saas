package billing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func creditKeys(id string) []string {
	return []string{"twitch:" + id + ":ai:credits", "twitch:" + id + ":ai:exhaust", id + ":ai:exhaust"}
}

func (c *Client) InvalidateCredits(ctx context.Context, id string) error {
	cache, err := c.env.Redis.Client(ctx, "InvalidateCredits")
	if err != nil {
		return err
	}
	return cache.Del(ctx, creditKeys(id)...).Err()
}

func (c *Client) RecordUsage(ctx context.Context, id string, credits float64, externalID string) bool {
	if id == "" || !finite(credits) || credits <= 0 {
		return false
	}
	cache, err := c.env.Redis.Client(ctx, "recordAiCreditUsage")
	if err != nil {
		c.warn("local credit projection failed", id, err)
		return false
	}
	return c.debit(ctx, cache, id, credits, externalID)
}
func (c *Client) debit(ctx context.Context, cache *redis.Client, id string, credits float64, externalID string) bool {
	if id == "" || credits <= 0 {
		return false
	}
	suffix, tracked := "untracked", "0"
	if externalID != "" {
		suffix = fmt.Sprintf("%x", sha256.Sum256([]byte(externalID)))
		tracked = "1"
	}
	keys := append(creditKeys(id), "twitch:"+id+":ai:usage-local:"+suffix)
	applied, err := cache.Eval(ctx, applyUsage, keys, credits, timestamp(c.env.Clock.Now()), CacheVersion, 31*86400, tracked).Int64()
	if err != nil {
		c.warn("local credit projection failed", id, err)
		return false
	}
	return applied == 1 || applied == 2 || applied == 3
}

func (c *Client) Exhausted(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	cache, err := c.env.Redis.Client(ctx, "isAiCreditsExhausted")
	if err != nil {
		return false, err
	}
	keys := creditKeys(id)
	n, err := cache.Exists(ctx, keys[1:]...).Result()
	if err != nil {
		return false, err
	}
	if n == 2 {
		return true, nil
	}
	if n == 0 {
		raw, err := cache.Get(ctx, keys[0]).Bytes()
		if err == redis.Nil {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var data struct {
			Status    string
			Available bool
			Balance   *float64
		}
		if json.Unmarshal(raw, &data) != nil || (data.Status != "exhausted" && (!data.Available || data.Balance == nil || *data.Balance > 0)) {
			return false, nil
		}
	}
	return true, cache.MSet(ctx, keys[1], "true", keys[2], "true").Err()
}

type snapshot struct {
	Credits
	PlanVersion string `json:"__polar_plan_version"`
}

func (c *Client) parseSnapshot(raw string, verified bool) (snapshot, bool) {
	var data struct {
		snapshot
		Used    *float64 `json:"used"`
		Limit   *float64 `json:"limit"`
		Balance *float64 `json:"balance"`
	}
	if json.Unmarshal([]byte(raw), &data) != nil || data.Version != CacheVersion || data.Used == nil || data.Limit == nil {
		return snapshot{}, false
	}
	s := data.snapshot
	s.Used, s.Limit = *data.Used, *data.Limit
	s.Balance = max(0, s.Limit-s.Used)
	if data.Balance != nil {
		s.Balance = *data.Balance
	}
	if s.MeterID == "" {
		s.MeterID = MeterID
	}
	if s.UpdatedAt == "" {
		s.UpdatedAt = timestamp(c.env.Clock.Now())
	}
	s.Available = !verified || (s.Available && s.Status != "unavailable")
	switch {
	case !s.Available:
		s.Status = "unavailable"
	case s.Status == "exhausted" || s.Balance <= 0:
		s.Status = "exhausted"
	default:
		s.Status = "available"
	}
	return s, true
}

func (s snapshot) accept(ctx context.Context, cache *redis.Client, id, raw, mode string) (bool, error) {
	flag := "0"
	if s.Status == "exhausted" {
		flag = "1"
	}
	keys := append(creditKeys(id), PlanCacheFenceKey(id))
	accepted, err := cache.Eval(ctx, acceptCredits, keys, s.PlanVersion, raw, mode, flag, CacheTTLSeconds).Int64()
	return accepted == 1, err
}

func (c *Client) GetCredits(ctx context.Context, user User, id string, verified bool) (Credits, error) {
	if err := ctx.Err(); err != nil {
		return c.unavailable(), err
	}
	cache, err := c.env.Redis.Client(ctx, "getAiCredits")
	if err != nil {
		return Credits{}, err
	}
	raw, err := cache.Get(ctx, creditKeys(id)[0]).Result()
	if err != nil && err != redis.Nil {
		return Credits{}, err
	}
	if s, ok := c.parseSnapshot(raw, verified); ok {
		if accepted, _ := s.accept(ctx, cache, id, raw, "read"); accepted {
			return s.Credits, nil
		}
	}
	return c.refresh(ctx, cache, user, id, verified)
}

func (c *Client) RefreshCredits(ctx context.Context, user User, id string, verified bool) (Credits, error) {
	if err := ctx.Err(); err != nil {
		return c.unavailable(), err
	}
	cache, err := c.env.Redis.Client(ctx, "getAiCredits")
	if err != nil {
		return Credits{}, err
	}
	return c.refresh(ctx, cache, user, id, verified)
}

func (c *Client) currentPlan(ctx context.Context, id, customer string) (User, error) {
	var current User
	db, err := c.env.Mongo.Database(ctx, "getAiCredits")
	if err != nil {
		return current, err
	}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": id}}}
	if customer != "" {
		filter["polar_sh_customer_id"] = customer
	}
	projection := bson.M{"plan_tier": 1, "polar_sh_customer_id": 1, "polar_plan_event_at": 1, "polar_plan_event_key": 1}
	err = db.Collection("users").FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&current)
	return current, err
}

func (c *Client) unavailable() Credits {
	return Credits{Version: CacheVersion, Limit: FreeLimit, MeterID: MeterID, UpdatedAt: timestamp(c.env.Clock.Now()), Status: "unavailable"}
}

func (c *Client) refresh(ctx context.Context, cache *redis.Client, user User, id string, verified bool) (Credits, error) {
	fence, err := cache.Get(ctx, PlanCacheFenceKey(id)).Result()
	if err != nil && err != redis.Nil {
		return c.fallback(ctx, cache, id, user.PlanTier, "", err)
	}
	version := ""
	if fence != "" {
		user, err = c.currentPlan(ctx, id, user.CustomerID)
		if err != nil {
			return c.fallback(ctx, cache, id, user.PlanTier, fence, err)
		}
		version = PlanCacheVersion(user.PlanEventAt, user.PlanEventKey)
		if version < fence {
			return c.unavailable(), nil
		}
	}
	if user.CustomerID == "" {
		out := c.unavailable()
		if fence == "" {
			out.Limit = float64(CreditLimit(user.PlanTier))
			out.Balance = out.Limit
		}
		return out, nil
	}
	var state struct {
		Meters        []map[string]any `json:"active_meters"`
		Subscriptions []map[string]any `json:"active_subscriptions"`
	}
	if err := ctx.Err(); err != nil {
		return c.unavailable(), err
	}
	err = c.Get(ctx, "/v1/customers/"+url.PathEscape(user.CustomerID)+"/state", &state)
	if ctxErr := ctx.Err(); ctxErr != nil {
		// Callers put the Polar read budget on ctx. In getAiCredits the
		// timeout signal only covers getState, not the cache reads below.
		// Never detach an explicit shutdown or lease cancellation.
		if ctxErr != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded {
			return c.unavailable(), ctxErr
		}
		readCtx, cancel := detachedCacheContext(ctx)
		defer cancel()
		return c.fallback(readCtx, cache, id, user.PlanTier, fence, ctxErr)
	}
	if err != nil {
		return c.fallback(ctx, cache, id, user.PlanTier, fence, err)
	}
	var meter map[string]any
	for _, m := range state.Meters {
		if m["meter_id"] == MeterID {
			meter = m
			meter["includesPlanCredits"] = IncludesPlanCredits(state.Subscriptions)
			break
		}
	}
	s := snapshot{Credits: BuildCredits(meter, user.PlanTier, c.env.Clock.Now()), PlanVersion: version}
	if verified && meter == nil {
		s.Available = false
		s.Status = "unavailable"
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return c.fallback(ctx, cache, id, user.PlanTier, fence, err)
	}
	accepted, err := s.accept(ctx, cache, id, string(raw), "write")
	if err != nil {
		return c.fallback(ctx, cache, id, user.PlanTier, fence, err)
	}
	if !accepted {
		return c.unavailable(), nil
	}
	return s.Credits, nil
}

func (c *Client) fallback(ctx context.Context, cache *redis.Client, id, tier, fence string, cause error) (Credits, error) {
	out := c.unavailable()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	c.warn("could not verify Polar credits", id, cause)
	if fence != "" {
		return out, nil
	}
	// A concurrent plan change must also fence the *estimate* on fetch failure.
	latest, err := cache.Get(ctx, PlanCacheFenceKey(id)).Result()
	if ctx.Err() == context.Canceled {
		return out, ctx.Err()
	}
	if latest != "" || (err != nil && err != redis.Nil) {
		return out, nil
	}
	out.Limit = float64(CreditLimit(tier))
	out.Balance = out.Limit
	if n, err := cache.Exists(ctx, creditKeys(id)[1:]...).Result(); err == nil && n > 0 {
		out.Used = out.Limit
		out.Balance = 0
		out.Status = "exhausted"
		out.Available = true
	}
	if ctx.Err() == context.Canceled {
		return c.unavailable(), ctx.Err()
	}
	return out, nil
}
