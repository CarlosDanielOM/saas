package semanticmoderation

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/billing"
	"dimacron/internal/collections"
	"dimacron/internal/doc"
	"dimacron/internal/moderation"
	"dimacron/internal/platform"
)

const (
	usersCollection    = "users"
	decisionCollection = collections.ModerationDecisions
	settingsCollection = "channel_moderation_settings"
	cacheCollection    = collections.ModerationVariationCaches
	jobsCollection     = collections.ModerationVariationJobs
)

const variationQuotaScript = `
local words = tonumber(redis.call('GET', KEYS[1]) or '0')
local jobs = tonumber(redis.call('GET', KEYS[2]) or '0')
if words + tonumber(ARGV[1]) > 500 or jobs >= 30 then return 0 end
redis.call('INCRBY', KEYS[1], ARGV[1]); redis.call('INCR', KEYS[2])
if words == 0 then redis.call('EXPIRE', KEYS[1], 86400) end
if jobs == 0 then redis.call('EXPIRE', KEYS[2], 86400) end
return 1
`

type store struct {
	env *platform.Env
	db  *mongo.Database
	cfg Config
}

func openStore(ctx context.Context, env *platform.Env, cfg Config) (*store, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("semantic-moderation: Mongo client is not configured")
	}
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("semantic-moderation: Mongo database is nil")
	}
	return &store{env: env, db: db, cfg: cfg}, nil
}

func (s *store) clock() platform.Clock {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock
	}
	return platform.RealClock{}
}

func (s *store) vars() platform.Vars {
	if s.env != nil && s.env.Vars != nil {
		return s.env.Vars
	}
	return platform.OSVars{}
}

func (s *store) cacheClient(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if s.env == nil || s.env.Cache == nil {
		return nil, errors.New("semantic-moderation: cache client is not configured")
	}
	client, err := s.env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("semantic-moderation: cache client is nil")
	}
	return client, nil
}

func (s *store) log(ctx context.Context, level, message string, fields map[string]any) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, workerName, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func (s *store) ClaimPendingDecision(ctx context.Context, now time.Time) (*moderation.ModerationDecision, error) {
	var raw bson.M
	err := s.db.Collection(decisionCollection).FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "state", Value: "pending"},
			{Key: "deadline", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "state", Value: "processing"}}}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "createdAt", Value: 1}}).
			SetReturnDocument(options.After),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.DecisionFromDoc(raw), nil
}

func userAccountsFilter(channelID string) bson.D {
	return bson.D{{
		Key: "accounts", Value: bson.D{{
			Key: "$elemMatch", Value: bson.D{
				{Key: "type", Value: "twitch"},
				{Key: "id", Value: channelID},
			},
		}},
	}}
}

func (s *store) LoadOwner(ctx context.Context, channelID string) (*moderation.Owner, error) {
	projection := bson.D{
		{Key: "plan_tier", Value: 1},
		{Key: "polar_sh_customer_id", Value: 1},
		{Key: "accounts.type", Value: 1},
		{Key: "accounts.id", Value: 1},
		{Key: "accounts.name", Value: 1},
	}
	var raw bson.M
	err := s.db.Collection(usersCollection).FindOne(
		ctx,
		userAccountsFilter(channelID),
		options.FindOne().SetProjection(projection),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.OwnerFromDoc(raw), nil
}

func (s *store) LoadSettings(ctx context.Context, channelID string) (*moderation.ChannelModerationSettings, error) {
	var raw bson.M
	err := s.db.Collection(settingsCollection).FindOne(
		ctx,
		bson.D{{Key: "channelID", Value: channelID}},
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.SettingsFromDoc(raw), nil
}

func (s *store) IsAICreditsExhausted(ctx context.Context, channelID string) (bool, error) {
	cache, err := s.cacheClient(ctx, "isAiCreditsExhausted")
	if err != nil {
		return false, err
	}
	return moderation.IsAICreditsExhausted(ctx, cache, channelID)
}

func (s *store) GetAICredits(ctx context.Context, owner *moderation.Owner, channelID string, timeout time.Duration) (moderation.AICredits, error) {
	cache, err := s.cacheClient(ctx, "getAiCredits")
	if err != nil {
		return moderation.AICredits{}, err
	}
	record := moderation.PlanRecord{}
	if owner != nil {
		record.PlanTier = owner.PlanTier
		record.PolarSHCustomerID = owner.PolarSHCustomerID
	}
	deps := moderation.CreditReaderDeps{
		Cache: cache,
		Now:   s.clock().Now,
		GetState: func(stateCtx context.Context, customerID string) (map[string]any, error) {
			if s.env.HTTP == nil {
				return nil, errors.New("semantic-moderation: HTTP client is not configured")
			}
			client := billing.NewPolarClient(s.env)
			state, stateErr := client.Get(stateCtx, "/v1/customers/"+customerID+"/state", timeout)
			if stateErr != nil {
				return nil, stateErr
			}
			if state == nil {
				return map[string]any{}, nil
			}
			if mapped := doc.Map(state); mapped != nil {
				return map[string]any(mapped), nil
			}
			return map[string]any{}, nil
		},
		GetCurrentPlan: func(planCtx context.Context, planChannelID, customerID string) (*moderation.PlanRecord, error) {
			filter := userAccountsFilter(planChannelID)
			if customerID != "" {
				filter = append(filter, bson.E{Key: "polar_sh_customer_id", Value: customerID})
			}
			projection := bson.D{
				{Key: "plan_tier", Value: 1},
				{Key: "polar_sh_customer_id", Value: 1},
				{Key: "polar_plan_event_at", Value: 1},
				{Key: "polar_plan_event_key", Value: 1},
			}
			var raw bson.M
			planErr := s.db.Collection(usersCollection).FindOne(
				planCtx,
				filter,
				options.FindOne().SetProjection(projection),
			).Decode(&raw)
			if planErr != nil {
				if errors.Is(planErr, mongo.ErrNoDocuments) {
					return nil, nil
				}
				return nil, planErr
			}
			return moderation.PlanRecordFromDoc(raw), nil
		},
		LogError: func(logChannelID string, logErr error) {
			fields := map[string]any{"channelID": logChannelID}
			if logErr != nil {
				fields["error"] = logErr.Error()
			}
			s.log(ctx, platform.LogLevelError, "getAiCredits: Polar fetch failed, returning fallback from plan limit", fields)
		},
	}
	return moderation.GetAICredits(ctx, deps, record, channelID, true)
}

func (s *store) EvaluateSemantic(ctx context.Context, decision *moderation.ModerationDecision, model, broadcaster string) moderation.SemanticResult {
	apiKey := s.vars().Get("OPENROUTER_API_KEY")
	return moderation.EvaluateSemanticDecision(ctx, s.env.HTTP, apiKey, decision, model, broadcaster, s.clock())
}

func (s *store) CompleteDecision(ctx context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, price moderation.SemanticPriceResult, chargeStatus, externalID, customerID string, started, now time.Time) (bool, error) {
	var scores any
	if result.Scores != nil {
		scores = result.Scores
	}
	charge := bson.D{
		{Key: "billableCostUSD", Value: price.BillableCostUSD},
		{Key: "pricingVersion", Value: price.PricingVersion},
		{Key: "usdPerMillionInputTokens", Value: price.USDPerMillionInputTokens},
		{Key: "credits", Value: price.Credits},
		{Key: "status", Value: chargeStatus},
		{Key: "externalID", Value: externalID},
		{Key: "customerID", Value: customerID},
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "verdict", Value: result.Verdict},
		{Key: "status", Value: result.Status},
		{Key: "scores", Value: scores},
		{Key: "model", Value: result.Model},
		{Key: "provider", Value: result.Provider},
		{Key: "providerRequestID", Value: result.ProviderRequestID},
		{Key: "inputTokens", Value: result.InputTokens},
		{Key: "cost", Value: result.Cost},
		{Key: "state", Value: "completed"},
		{Key: "latencyMs", Value: now.Sub(started).Milliseconds()},
		{Key: "charge", Value: charge},
	}}}
	resultUpdate, err := s.db.Collection(decisionCollection).UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: decision.ID},
			{Key: "state", Value: "processing"},
			{Key: "deadline", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		update,
	)
	if err != nil {
		return false, err
	}
	return resultUpdate.ModifiedCount > 0, nil
}

func (s *store) RecordLateScores(ctx context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, started, now time.Time) error {
	var scores any
	if result.Scores != nil {
		scores = result.Scores
	}
	_, err := s.db.Collection(decisionCollection).UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: decision.ID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "scores", Value: scores},
			{Key: "model", Value: result.Model},
			{Key: "provider", Value: result.Provider},
			{Key: "providerRequestID", Value: result.ProviderRequestID},
			{Key: "inputTokens", Value: result.InputTokens},
			{Key: "cost", Value: result.Cost},
			{Key: "latencyMs", Value: now.Sub(started).Milliseconds()},
		}}},
	)
	return err
}

func (s *store) MarkDecisionUnavailable(ctx context.Context, decisionID string, started, now time.Time) error {
	_, err := s.db.Collection(decisionCollection).UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: decisionID},
			{Key: "state", Value: "processing"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "completed"},
			{Key: "verdict", Value: "uncertain"},
			{Key: "status", Value: "unavailable"},
			{Key: "latencyMs", Value: now.Sub(started).Milliseconds()},
		}}},
	)
	return err
}

func (s *store) MaintainExpire(ctx context.Context, now time.Time) error {
	_, err := s.db.Collection(decisionCollection).UpdateMany(
		ctx,
		bson.D{
			{Key: "state", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "processing"}}}},
			{Key: "deadline", Value: bson.D{{Key: "$lte", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "completed"},
			{Key: "verdict", Value: "uncertain"},
			{Key: "status", Value: "timeout"},
			{Key: "consequence.status", Value: "allowed_fallback"},
		}}},
	)
	return err
}

func (s *store) ListPendingCharges(ctx context.Context) ([]*moderation.ModerationDecision, error) {
	filter := bson.D{
		{Key: "charge.status", Value: "pending"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "charge.credits", Value: bson.D{{Key: "$lte", Value: 0}}}},
			bson.D{{Key: "consequence.status", Value: bson.D{{Key: "$in", Value: bson.A{"allowed", "allowed_fallback", "scheduled", "executed"}}}}},
		}},
	}
	cursor, err := s.db.Collection(decisionCollection).Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "createdAt", Value: 1}}).SetLimit(10),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	decisions := make([]*moderation.ModerationDecision, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		decisions = append(decisions, moderation.DecisionFromDoc(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return decisions, nil
}

func (s *store) SendUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	if s.env == nil || s.env.Polar == nil {
		return platform.Delivery{}, errors.New("semantic-moderation: Polar integration is not configured")
	}
	return s.env.Polar.SendAIUsage(ctx, usage)
}

func (s *store) MarkChargeRecorded(ctx context.Context, decisionID string) error {
	_, err := s.db.Collection(decisionCollection).UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: decisionID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "charge.status", Value: "recorded"}}}},
	)
	return err
}

func (s *store) ExpireVariationJobs(ctx context.Context, now time.Time) error {
	_, err := s.db.Collection(jobsCollection).UpdateMany(
		ctx,
		bson.D{
			{Key: "state", Value: bson.D{{Key: "$in", Value: bson.A{"reserved", "pending", "processing"}}}},
			{Key: "deadline", Value: bson.D{{Key: "$lte", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "failed"},
			{Key: "error", Value: "generation_timeout"},
		}}},
	)
	return err
}

func (s *store) ClaimVariationJob(ctx context.Context, now time.Time) (*moderation.VariationJob, error) {
	var raw bson.M
	err := s.db.Collection(jobsCollection).FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "state", Value: "pending"},
			{Key: "deadline", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "state", Value: "processing"}}}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "createdAt", Value: 1}}).
			SetReturnDocument(options.After),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.VariationJobFromDoc(raw), nil
}

func (s *store) LoadVariationPlanTier(ctx context.Context, channelID string) (string, error) {
	var raw bson.M
	err := s.db.Collection(usersCollection).FindOne(
		ctx,
		userAccountsFilter(channelID),
		options.FindOne().SetProjection(bson.D{{Key: "plan_tier", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", nil
		}
		return "", err
	}
	return doc.String(raw, "plan_tier"), nil
}

func (s *store) SavedVariations(ctx context.Context, channelID string, terms []string, priorRules []moderation.ModerationRule) (map[string]moderation.GeneratedVariation, error) {
	entries := make(map[string]moderation.GeneratedVariation)
	for _, rule := range priorRules {
		if rule.Variations == nil || rule.Variations.Mode != moderation.VariationBroad {
			continue
		}
		for _, entry := range rule.Variations.Entries {
			if entry.Version == moderation.VariationVersion {
				entries[entry.Term] = entry
			}
		}
	}
	keys := make([]string, 0, len(terms))
	for _, term := range terms {
		keys = append(keys, moderation.VariationKey(channelID, term))
	}
	now := s.clock().Now()
	cursor, err := s.db.Collection(cacheCollection).Find(
		ctx,
		bson.D{
			{Key: "_id", Value: bson.D{{Key: "$in", Value: keys}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		entry, ok := moderation.ParseGeneratedVariation(doc.Get(raw, "entry"))
		if ok {
			entries[entry.Term] = entry
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *store) GenerateVariations(ctx context.Context, terms []string, channelID string, timeout time.Duration) (moderation.GeneratedVariationsResult, error) {
	apiKey := s.vars().Get("OPENROUTER_API_KEY")
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return moderation.GenerateMuseVariations(callCtx, s.env.HTTP, apiKey, terms, channelID)
}

func (s *store) PushProviderUsage(ctx context.Context, jobID, model string, usage map[string]any) error {
	record := make(map[string]any, len(usage)+1)
	record["model"] = model
	for key, value := range usage {
		record[key] = value
	}
	_, err := s.db.Collection(jobsCollection).UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: jobID}},
		bson.D{{Key: "$push", Value: bson.D{{Key: "providerUsage", Value: record}}}},
	)
	return err
}

func (s *store) SaveVariationCache(ctx context.Context, channelID string, entry moderation.GeneratedVariation, model string, expiresAt time.Time) error {
	_, err := s.db.Collection(cacheCollection).UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: moderation.VariationKey(channelID, entry.Term)}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "entry", Value: entry},
			{Key: "model", Value: model},
			{Key: "expiresAt", Value: expiresAt},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *store) CompleteVariationJob(ctx context.Context, job *moderation.VariationJob, entries []moderation.GeneratedVariation, now time.Time) error {
	if entries == nil {
		entries = []moderation.GeneratedVariation{}
	}
	_, err := s.db.Collection(jobsCollection).UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: job.ID},
			{Key: "state", Value: "processing"},
			{Key: "deadline", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "completed"},
			{Key: "entries", Value: entries},
			{Key: "error", Value: ""},
		}}},
	)
	return err
}

func (s *store) FailVariationJob(ctx context.Context, id, fromState, code string) error {
	_, err := s.db.Collection(jobsCollection).UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: id},
			{Key: "state", Value: fromState},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "failed"},
			{Key: "error", Value: code},
		}}},
	)
	return err
}

func (s *store) FindVariationJob(ctx context.Context, id string) (*moderation.VariationJob, error) {
	var raw bson.M
	err := s.db.Collection(jobsCollection).FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.VariationJobFromDoc(raw), nil
}

func (s *store) ReserveFailedVariationJob(ctx context.Context, id string, deadline time.Time) (*moderation.VariationJob, error) {
	var raw bson.M
	err := s.db.Collection(jobsCollection).FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "_id", Value: id},
			{Key: "state", Value: "failed"},
		},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "state", Value: "reserved"},
				{Key: "error", Value: ""},
				{Key: "deadline", Value: deadline},
			}},
			{Key: "$inc", Value: bson.D{{Key: "attempts", Value: 1}}},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return moderation.VariationJobFromDoc(raw), nil
}

func (s *store) CreateVariationJob(ctx context.Context, job moderation.VariationJob) (bool, error) {
	terms := job.Terms
	if terms == nil {
		terms = []string{}
	}
	entries := job.Entries
	if entries == nil {
		entries = []moderation.GeneratedVariation{}
	}
	usage := job.ProviderUsage
	if usage == nil {
		usage = []any{}
	}
	document := bson.D{
		{Key: "_id", Value: job.ID},
		{Key: "channelID", Value: job.ChannelID},
		{Key: "terms", Value: terms},
		{Key: "state", Value: job.State},
		{Key: "entries", Value: entries},
		{Key: "error", Value: job.Error},
		{Key: "attempts", Value: job.Attempts},
		{Key: "createdAt", Value: job.CreatedAt},
		{Key: "deadline", Value: job.Deadline},
		{Key: "expiresAt", Value: job.ExpiresAt},
		{Key: "model", Value: job.Model},
		{Key: "version", Value: job.Version},
		{Key: "providerUsage", Value: usage},
		{Key: "creditsCharged", Value: job.CreditsCharged},
	}
	_, err := s.db.Collection(jobsCollection).InsertOne(ctx, document)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func (s *store) ClaimVariationQuota(ctx context.Context, channelID string, missingWords int) (bool, error) {
	cache, err := s.cacheClient(ctx, "moderation.variationGeneration")
	if err != nil {
		return false, err
	}
	result, err := cache.Eval(ctx, variationQuotaScript,
		[]string{"moderation:" + channelID + ":variation-words", "moderation:" + channelID + ":variation-jobs"},
		strconv.Itoa(missingWords),
	).Result()
	if err != nil {
		return false, err
	}
	value, ok := moderationRedisInt(result)
	return ok && value == 1, nil
}

func moderationRedisInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func (s *store) SeedVariationJob(ctx context.Context, id string, entries []moderation.GeneratedVariation) error {
	if entries == nil {
		entries = []moderation.GeneratedVariation{}
	}
	_, err := s.db.Collection(jobsCollection).UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: id},
			{Key: "state", Value: "reserved"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "state", Value: "pending"},
			{Key: "entries", Value: entries},
		}}},
	)
	return err
}
