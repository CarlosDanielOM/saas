package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	billingReceiptsQueueKey      = "cron:ai-usage-receipts:queue"
	billingReceiptsProcessingKey = "cron:ai-usage-receipts:processing"
	billingReceiptsDeadKey       = "cron:ai-usage-receipts:queue:dead"
	billingReceiptsDefaultLock   = "worker:ai-usage-receipts:lock"
)

func init() {
	lab.Register("ai-usage-receipts", billingGuard(billingTestAIUsageReceipts))
}

func billingReceiptsMarshalPayload(fields map[string]any) string {
	encoded, err := json.Marshal(fields)
	billingNoErr(err, "encode receipt queue payload")
	return string(encoded)
}

func billingReceiptsRetryKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return billingReceiptsQueueKey + ":attempts:" + hex.EncodeToString(sum[:])
}

func billingReceiptsSeedUser(ctx context.Context, s *lab.Suite, tier, channelID string) bson.ObjectID {
	id := bson.NewObjectID()
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": id, "name": "Utilisateur " + tier + " 語", "email": tier + "@example.invalid",
		"plan_tier": tier,
		"accounts":  bson.A{bson.M{"type": "twitch", "id": channelID, "name": "user_" + tier}},
	})
	return id
}

func billingTestAIUsageReceipts(ctx context.Context, s *lab.Suite) {
	billingTestAIUsageReceiptsConfig(ctx, s)
	billingTestAIUsageReceiptsBacklog(ctx, s)
	billingTestAIUsageReceiptsBoundedBatch(ctx, s)
	billingTestAIUsageReceiptsLockContention(ctx, s)
	billingTestAIUsageReceiptsInvalid(ctx, s)
	billingTestAIUsageReceiptsDurableRetry(ctx, s)
}

func billingTestAIUsageReceiptsConfig(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	res := billingRunDryRun(ctx, s, nil)
	var payload map[string]any
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &payload), "parse default dry-run JSON")
	billingRequireString(payload, "worker", "ai_usage_receipts")
	billingRequireString(payload, "message", "Dry run mode - resolved configuration")
	config := billingChild(payload, "config")
	billingRequireNumber(config, "intervalMs", 1000)
	billingRequireNumber(config, "batchSize", 200)
	billingRequireString(config, "lockKey", billingReceiptsDefaultLock)
	billingRequireNumber(config, "lockTtlSeconds", 300)

	custom := billingRunDryRun(ctx, s, map[string]string{
		"AI_USAGE_RECEIPTS_ENABLED":          "FALSE",
		"AI_USAGE_RECEIPTS_INTERVAL_MS":      "100",
		"AI_USAGE_RECEIPTS_BATCH_SIZE":       "2.2",
		"AI_USAGE_RECEIPTS_LOCK_KEY":         "worker:billing-receipts:lock",
		"AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "10",
	})
	payload = nil
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(custom.Stdout)), &payload), "parse custom dry-run JSON")
	billingRequireString(payload, "worker", "ai_usage_receipts")
	config = billingChild(payload, "config")
	billingRequireNumber(config, "intervalMs", 250)
	billingRequireNumber(config, "batchSize", 3)
	billingRequireString(config, "lockKey", "worker:billing-receipts:lock")
	billingRequireNumber(config, "lockTtlSeconds", 30)

	billingReset(ctx, s)
	raw := billingReceiptsMarshalPayload(map[string]any{
		"channelID": "830001", "customerId": "billing-customer-disabled", "id": "disabled-entry",
		"occurredAt": billingISO(time.Now().UTC()), "credits": 10.0,
	})
	billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, raw).Err(), "seed disabled queue")
	disabled := billingRunOK(ctx, s, map[string]string{"AI_USAGE_RECEIPTS_ENABLED": "false"})
	billingRequire(strings.TrimSpace(disabled.Stdout) == `{"worker":"ai_usage_receipts","message":"AI usage receipts worker disabled","enabled":false}`, "disabled output = %q", disabled.Stdout)
	length, err := s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
	billingNoErr(err, "queue length after disabled run")
	billingRequire(length == 1, "disabled run consumed queue: %d", length)
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 0, "disabled run created receipts")
}

func billingTestAIUsageReceiptsBacklog(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const (
		freeChannel     = "820001"
		freeCustomer    = "billing-customer-free"
		premiumChannel  = "820002"
		premiumCustomer = "billing-customer-premium"
		proChannel      = "820003"
		proCustomer     = "billing-customer-pro"
	)
	billingReceiptsSeedUser(ctx, s, "premium", premiumChannel)
	billingReceiptsSeedUser(ctx, s, "pro", proChannel)
	// The free channel intentionally has no user document: missing users fall back to free.

	now := time.Now().UTC()
	baseDay := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -2)
	premiumFirstAt := baseDay.Add(2 * time.Hour)
	premiumDuplicateAt := baseDay.Add(3 * time.Hour)
	proAt := baseDay.Add(5 * time.Hour)
	adjustmentAt := baseDay.Add(6 * time.Hour)
	oldAt := now.Add(-40 * 24 * time.Hour).Truncate(time.Millisecond)

	freePayload := map[string]any{
		"channelID": freeChannel, "customerId": freeCustomer, "id": "entry-free-utf8",
		"requestId": "req-free-utf8", "occurredAt": billingISO(baseDay),
		"entryKind": "usage", "category": "tts", "operation": "synthesize", "source": "chat",
		"provider": "fish", "model": "modèle-語-😀", "quantity": 42.5, "unit": "characters",
		"credits": 96.0, "resourceType": "speech", "resourceId": "speech-utf8",
		"itemized": true, "actorId": "123456789", "actorLogin": "viewer_1",
		"actorName": "Zoë e\u0301 日本語 😀", "voice": "Voix-é-語-😀",
		"costUsd": 0.00042,
	}
	premiumFirst := map[string]any{
		"channelID": premiumChannel, "customerId": premiumCustomer, "id": "entry-premium-1",
		"occurredAt": billingISO(premiumFirstAt), "entryKind": "usage",
		"category": "ai_chat", "operation": "message", "source": "chat",
		"provider": "openrouter", "credits": 80.0, "itemized": true,
	}
	premiumDuplicate := map[string]any{
		"channelID": premiumChannel, "customerId": premiumCustomer, "id": "entry-premium-1",
		"occurredAt": billingISO(premiumDuplicateAt), "entryKind": "usage",
		"category": "ai_chat", "operation": "message", "source": "chat",
		"provider": "openrouter", "model": "modèle-premium-語", "credits": 80.0,
		"itemized": true, "actorId": "987654321", "actorLogin": "premium_viewer",
		"actorName": "Lecteur 日本語 😀", "voice": "Voix-premium-😀", "costUsd": 0.00042,
	}
	proPayload := map[string]any{
		"channelID": proChannel, "customerId": proCustomer, "id": "entry-pro-1",
		"occurredAt": billingISO(proAt), "entryKind": "usage", "category": "memory",
		"operation": "stream_summary", "source": "stream_offline", "provider": "openrouter",
		"model": "modèle-pro", "credits": 320.0, "itemized": true,
	}
	adjustmentPayload := map[string]any{
		"channelID": freeChannel, "customerId": freeCustomer, "id": "entry-free-grant",
		"occurredAt": billingISO(adjustmentAt), "entryKind": "adjustment",
		"category": "credit_adjustment", "operation": "grant", "source": "free_credit_reset_worker",
		"provider": "polar", "credits": -5000.0, "itemized": true,
	}
	expiredPayload := map[string]any{
		"channelID": freeChannel, "customerId": freeCustomer, "id": "entry-free-expired",
		"occurredAt": billingISO(oldAt), "entryKind": "usage", "category": "tts",
		"operation": "synthesize", "source": "chat", "provider": "fish", "credits": 10.0,
		"itemized": true,
	}
	rawFree := billingReceiptsMarshalPayload(freePayload)
	rawPremiumFirst := billingReceiptsMarshalPayload(premiumFirst)
	rawPremiumDuplicate := billingReceiptsMarshalPayload(premiumDuplicate)
	rawPro := billingReceiptsMarshalPayload(proPayload)
	rawAdjustment := billingReceiptsMarshalPayload(adjustmentPayload)
	rawExpired := billingReceiptsMarshalPayload(expiredPayload)
	queue := []any{
		rawFree, rawPremiumFirst, rawPro, rawAdjustment,
		rawPremiumDuplicate, rawExpired, rawFree,
	}
	billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, queue...).Err(), "seed seven receipt jobs")

	res := billingRunOK(ctx, s, nil)
	billingRequire(res.Duration < 1900*time.Millisecond, "seven-receipt backlog took %s", res.Duration)

	for name, key := range map[string]string{
		"queue": billingReceiptsQueueKey, "processing": billingReceiptsProcessingKey,
	} {
		length, err := s.Redis.LLen(ctx, key).Result()
		billingNoErr(err, "read %s length", name)
		billingRequire(length == 0, "%s left %d entries", name, length)
	}
	deadLength, err := s.Redis.LLen(ctx, billingReceiptsDeadKey).Result()
	billingNoErr(err, "read dead length")
	billingRequire(deadLength == 0, "dead letters = %d", deadLength)
	lockExists, err := s.Redis.Exists(ctx, billingReceiptsDefaultLock).Result()
	billingNoErr(err, "check receipt lock")
	billingRequire(lockExists == 0, "worker lock was not released")

	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 4, "receipt rows = %d, want 4", billingCount(ctx, s, "ai_usage_receipts", nil))

	freeDoc, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"entryId": "entry-free-utf8"})
	billingRequire(ok, "free receipt missing")
	billingRequireString(freeDoc, "channelID", freeChannel)
	billingRequireString(freeDoc, "customerId", freeCustomer)
	billingRequireString(freeDoc, "requestId", "req-free-utf8")
	billingRequireNumber(freeDoc, "credits", 96)
	billingRequireString(freeDoc, "category", "tts")
	billingRequireString(freeDoc, "operation", "synthesize")
	billingRequireString(freeDoc, "source", "chat")
	billingRequireString(freeDoc, "provider", "fish")
	billingRequireString(freeDoc, "model", "modèle-語-😀")
	billingRequireNumber(freeDoc, "quantity", 42.5)
	billingRequireString(freeDoc, "unit", "characters")
	billingRequireString(freeDoc, "resourceType", "speech")
	billingRequireString(freeDoc, "resourceId", "speech-utf8")
	billingRequireBool(freeDoc, "itemized", true)
	billingRequireString(freeDoc, "actorId", "123456789")
	billingRequireString(freeDoc, "actorLogin", "viewer_1")
	billingRequireString(freeDoc, "actorName", "Zoë e\u0301 日本語 😀")
	billingRequireString(freeDoc, "voice", "Voix-é-語-😀")
	billingRequireNumber(freeDoc, "costUsd", 0.00042)
	billingRequireString(freeDoc, "retentionTier", "free")
	billingRequireNil(freeDoc, "adjustmentType")
	freeOccurred := billingRequireDate(freeDoc, "occurredAt")
	billingRequireSameTime(freeOccurred, baseDay, "free occurredAt")
	billingRequireSameTime(billingRequireDate(freeDoc, "expiresAt"), baseDay.Add(30*24*time.Hour), "free expiresAt")
	billingRequirePresentDate(freeDoc, "created_at")
	billingRequirePresentDate(freeDoc, "updated_at")

	premiumDoc, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"channelID": premiumChannel, "entryId": "entry-premium-1"})
	billingRequire(ok, "premium receipt missing")
	billingRequireString(premiumDoc, "retentionTier", "premium")
	billingRequireNumber(premiumDoc, "credits", 80)
	billingRequireString(premiumDoc, "category", "ai_chat")
	billingRequireString(premiumDoc, "operation", "message")
	billingRequireString(premiumDoc, "source", "chat")
	billingRequireString(premiumDoc, "provider", "openrouter")
	billingRequireSameTime(billingRequireDate(premiumDoc, "occurredAt"), premiumFirstAt, "premium occurredAt keeps first write")
	billingRequireSameTime(billingRequireDate(premiumDoc, "expiresAt"), premiumFirstAt.Add(60*24*time.Hour), "premium expiresAt")
	billingRequireString(premiumDoc, "model", "modèle-premium-語")
	billingRequireString(premiumDoc, "voice", "Voix-premium-😀")
	billingRequireNumber(premiumDoc, "costUsd", 0.00042)
	billingRequireString(premiumDoc, "actorId", "987654321")
	billingRequireString(premiumDoc, "actorLogin", "premium_viewer")
	billingRequireString(premiumDoc, "actorName", "Lecteur 日本語 😀")
	billingRequireNil(premiumDoc, "adjustmentType")

	proDoc, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"entryId": "entry-pro-1"})
	billingRequire(ok, "pro receipt missing")
	billingRequireString(proDoc, "retentionTier", "pro")
	billingRequireNumber(proDoc, "credits", 320)
	billingRequireString(proDoc, "category", "memory")
	billingRequireString(proDoc, "operation", "stream_summary")
	billingRequireString(proDoc, "source", "stream_offline")
	billingRequireString(proDoc, "provider", "openrouter")
	billingRequireString(proDoc, "model", "modèle-pro")
	billingRequireSameTime(billingRequireDate(proDoc, "occurredAt"), proAt, "pro occurredAt")
	billingRequireSameTime(billingRequireDate(proDoc, "expiresAt"), proAt.Add(90*24*time.Hour), "pro expiresAt")

	adjustmentDoc, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"entryId": "entry-free-grant"})
	billingRequire(ok, "adjustment receipt missing")
	billingRequireNumber(adjustmentDoc, "credits", -5000)
	billingRequireString(adjustmentDoc, "entryKind", "adjustment")
	billingRequireString(adjustmentDoc, "category", "credit_adjustment")
	billingRequireString(adjustmentDoc, "operation", "grant")
	billingRequireString(adjustmentDoc, "source", "free_credit_reset_worker")
	billingRequireString(adjustmentDoc, "provider", "polar")
	billingRequireString(adjustmentDoc, "adjustmentType", "monthly_reset")
	billingRequireBool(adjustmentDoc, "itemized", true)
	billingRequireString(adjustmentDoc, "retentionTier", "free")
	billingRequireSameTime(billingRequireDate(adjustmentDoc, "occurredAt"), adjustmentAt, "adjustment occurredAt")
	billingRequireSameTime(billingRequireDate(adjustmentDoc, "expiresAt"), adjustmentAt.Add(30*24*time.Hour), "adjustment expiresAt")

	hasReceiptTTL, hasReceiptUnique := billingReceiptIndexes(ctx, s, "ai_usage_receipts")
	billingRequire(hasReceiptTTL, "ai_usage_receipts is missing the expiresAt TTL index")
	billingRequire(hasReceiptUnique, "ai_usage_receipts is missing the unique entry index")
	hasDailyTTL, _ := billingReceiptIndexes(ctx, s, "ai_usage_dailies")
	billingRequire(hasDailyTTL, "ai_usage_dailies is missing the expiresAt TTL index")

	dayLabel := baseDay.Format("2006-01-02")
	billingRequire(billingCount(ctx, s, "ai_usage_dailies", nil) == 3, "daily rows = %d, want 3", billingCount(ctx, s, "ai_usage_dailies", nil))
	freeDaily, ok := billingFindOne(ctx, s, "ai_usage_dailies", bson.M{"channelID": freeChannel, "date": dayLabel})
	billingRequire(ok, "free daily row missing")
	billingRequireString(freeDaily, "customerId", freeCustomer)
	billingRequireNumber(freeDaily, "spentCredits", 96)
	billingRequireNumber(freeDaily, "grantedCredits", 5000)
	billingRequireNumber(freeDaily, "netConsumedCredits", -4904)
	billingRequireNumber(freeDaily, "transactionCount", 1)
	billingRequireString(freeDaily, "retentionTier", "free")
	billingRequireSameTime(billingRequireDate(freeDaily, "dayStart"), baseDay.Add(-12*time.Hour), "free daily dayStart")
	billingRequireSameTime(billingRequireDate(freeDaily, "expiresAt"), adjustmentAt.Add(30*24*time.Hour), "free daily expiresAt")
	freeCategories := billingChild(freeDaily, "categories")
	ttsCategory := billingChild(freeCategories, "tts")
	billingRequireNumber(ttsCategory, "credits", 96)
	billingRequireNumber(ttsCategory, "transactionCount", 1)

	premiumDaily, ok := billingFindOne(ctx, s, "ai_usage_dailies", bson.M{"channelID": premiumChannel, "date": dayLabel})
	billingRequire(ok, "premium daily row missing")
	billingRequireNumber(premiumDaily, "spentCredits", 80)
	billingRequireNumber(premiumDaily, "grantedCredits", 0)
	billingRequireNumber(premiumDaily, "netConsumedCredits", 80)
	billingRequireNumber(premiumDaily, "transactionCount", 1)
	billingRequireString(premiumDaily, "retentionTier", "premium")
	premiumChat := billingChild(billingChild(premiumDaily, "categories"), "ai_chat")
	billingRequireNumber(premiumChat, "credits", 80)

	proDaily, ok := billingFindOne(ctx, s, "ai_usage_dailies", bson.M{"channelID": proChannel, "date": dayLabel})
	billingRequire(ok, "pro daily row missing")
	billingRequireNumber(proDaily, "spentCredits", 320)
	billingRequireNumber(proDaily, "netConsumedCredits", 320)
	billingRequireString(proDaily, "retentionTier", "pro")
	memoryCategory := billingChild(billingChild(proDaily, "categories"), "memory")
	billingRequireNumber(memoryCategory, "credits", 320)

	for channelID, want := range map[string]string{
		freeChannel: "4", premiumChannel: "2", proChannel: "1",
	} {
		value, err := s.Redis.Get(ctx, "twitch:"+channelID+":ai:usage-receipts:generation").Result()
		billingNoErr(err, "read generation for %s", channelID)
		billingRequire(value == want, "generation for %s = %q, want %q", channelID, value, want)
	}

	for _, queueName := range []string{"receipts", "backfills"} {
		rawSnapshot, err := s.Redis.Get(ctx, "ai-usage:queue-health:"+queueName+":snapshot").Result()
		billingNoErr(err, "read %s queue health snapshot", queueName)
		snapshot := billingJSONMap([]byte(rawSnapshot))
		billingRequireString(snapshot, "queue", queueName)
		billingRequireNumber(snapshot, "pending", 0)
		billingRequireNumber(snapshot, "processing", 0)
		billingRequireNumber(snapshot, "dead", 0)
		billingRequire(len(billingSlice(snapshot["reasons"])) == 0, "%s snapshot reasons = %#v", queueName, snapshot["reasons"])
	}

	data := billingRequireLog(res.Stdout, "AI usage receipt batch completed")
	billingRequireNumber(data, "processed", 7)
	billingRequireNumber(data, "inserted", 4)
	billingRequireNumber(data, "duplicates", 2)
	billingRequireNumber(data, "expired", 1)
	billingRequireNumber(data, "invalid", 0)
	billingRequireNumber(data, "failed", 0)
	billingRequireMetric(ctx, s, "worker", "ai_usage_receipts.batch_receipts", "ok")
	billingRequireMetric(ctx, s, "queue_run", "ai_usage_receipts.project_batch", "ok")
}

func billingReceiptIndexes(ctx context.Context, s *lab.Suite, collection string) (bool, bool) {
	cursor, err := s.DB.Collection(collection).Indexes().List(ctx)
	billingNoErr(err, "list %s indexes", collection)
	defer func() { _ = cursor.Close(context.Background()) }()
	var indexes []bson.M
	billingNoErr(cursor.All(ctx, &indexes), "decode %s indexes", collection)
	hasTTL := false
	hasUnique := false
	for _, index := range indexes {
		key := billingAsMap(index["key"])
		if key == nil {
			continue
		}
		if _, hasExpiry := key["expiresAt"]; hasExpiry && len(key) == 1 {
			if value, ok := billingNumberValue(index["expireAfterSeconds"]); ok && value == 0 {
				hasTTL = true
			}
		}
		if unique, _ := index["unique"].(bool); unique {
			_, hasChannel := key["channelID"]
			_, hasCustomer := key["customerId"]
			_, hasEntry := key["entryId"]
			if hasChannel && hasCustomer && hasEntry && len(key) == 3 {
				hasUnique = true
			}
		}
	}
	return hasTTL, hasUnique
}

func billingTestAIUsageReceiptsBoundedBatch(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const (
		channel  = "840001"
		customer = "billing-batch-customer"
	)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	for index := 0; index < 3; index++ {
		raw := billingReceiptsMarshalPayload(map[string]any{
			"channelID": channel, "customerId": customer, "id": "batch-entry-" + strconv.Itoa(index),
			"occurredAt": billingISO(at), "entryKind": "usage", "category": "tts",
			"operation": "synthesize", "source": "chat", "provider": "fish",
			"credits": float64(20 + index), "itemized": true,
		})
		billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, raw).Err(), "queue batch entry %d", index)
	}
	env := map[string]string{
		"AI_USAGE_RECEIPTS_BATCH_SIZE":  "2",
		"AI_USAGE_RECEIPTS_INTERVAL_MS": "250",
	}
	first := billingRunOK(ctx, s, env)
	length, err := s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
	billingNoErr(err, "read queue after first bounded batch")
	billingRequire(length == 1, "bounded batch left %d queued, want 1", length)
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 2, "bounded batch persisted %d", billingCount(ctx, s, "ai_usage_receipts", nil))
	data := billingRequireLog(first.Stdout, "AI usage receipt batch completed")
	billingRequireNumber(data, "processed", 2)
	billingRequireNumber(data, "inserted", 2)
	generation, err := s.Redis.Get(ctx, "twitch:"+channel+":ai:usage-receipts:generation").Result()
	billingNoErr(err, "generation after first batch")
	billingRequire(generation == "2", "generation after first batch = %q", generation)
	lockExists, err := s.Redis.Exists(ctx, billingReceiptsDefaultLock).Result()
	billingNoErr(err, "check lock after first bounded batch")
	billingRequire(lockExists == 0, "lock was not released after first bounded batch")

	second := billingRunOK(ctx, s, env)
	length, err = s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
	billingNoErr(err, "read queue after second bounded batch")
	billingRequire(length == 0, "queue after second bounded batch = %d", length)
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 3, "receipts after second bounded batch = %d", billingCount(ctx, s, "ai_usage_receipts", nil))
	data = billingRequireLog(second.Stdout, "AI usage receipt batch completed")
	billingRequireNumber(data, "processed", 1)
	billingRequireNumber(data, "inserted", 1)
	generation, err = s.Redis.Get(ctx, "twitch:"+channel+":ai:usage-receipts:generation").Result()
	billingNoErr(err, "generation after second batch")
	billingRequire(generation == "3", "generation after second batch = %q", generation)
}

func billingTestAIUsageReceiptsLockContention(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const lockKey = "worker:billing-receipts:contended"
	billingNoErr(s.Redis.Set(ctx, lockKey, "other-owner", 60*time.Second).Err(), "seed contended lock")
	raw := billingReceiptsMarshalPayload(map[string]any{
		"channelID": "840002", "customerId": "billing-contended-customer", "id": "contended-entry",
		"occurredAt": billingISO(time.Now().UTC().Add(-time.Hour)), "entryKind": "usage",
		"category": "tts", "operation": "synthesize", "source": "chat", "provider": "fish",
		"credits": 15.0, "itemized": true,
	})
	billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, raw).Err(), "seed contended queue")
	billingRunOK(ctx, s, map[string]string{"AI_USAGE_RECEIPTS_LOCK_KEY": lockKey})
	length, err := s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
	billingNoErr(err, "read contended queue")
	billingRequire(length == 1, "contended worker consumed queue: %d", length)
	owner, err := s.Redis.Get(ctx, lockKey).Result()
	billingNoErr(err, "read contested lock owner")
	billingRequire(owner == "other-owner", "contended lock owner changed to %q", owner)
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 0, "contended worker wrote receipts")
	generationExists, err := s.Redis.Exists(ctx, "twitch:840002:ai:usage-receipts:generation").Result()
	billingNoErr(err, "check contended generation")
	billingRequire(generationExists == 0, "contended worker incremented generation")
	billingRequireMetric(ctx, s, "worker", "ai_usage_receipts.batch_receipts", "idle")
}

func billingTestAIUsageReceiptsInvalid(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	invalid := `{"billing-invalid":`
	billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, invalid).Err(), "seed invalid receipt")
	res := billingRunOnce(ctx, s, nil)
	billingRequire(res.ExitCode != 0, "invalid receipt batch exited 0")
	billingRequire(!res.OK(), "invalid receipt batch reported OK")
	deadItems, err := s.Redis.LRange(ctx, billingReceiptsDeadKey, 0, -1).Result()
	billingNoErr(err, "read dead letters")
	billingRequire(len(deadItems) == 1 && deadItems[0] == invalid, "dead letters = %#v", deadItems)
	queueLength, err := s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
	billingNoErr(err, "read queue after invalid")
	billingRequire(queueLength == 0, "queue after invalid = %d", queueLength)
	processingLength, err := s.Redis.LLen(ctx, billingReceiptsProcessingKey).Result()
	billingNoErr(err, "read processing after invalid")
	billingRequire(processingLength == 0, "processing after invalid = %d", processingLength)
	retries, err := s.Redis.Exists(ctx, billingReceiptsRetryKey(invalid)).Result()
	billingNoErr(err, "check invalid retry key")
	billingRequire(retries == 0, "invalid retry counter was not cleared after dead-lettering")
	lockExists, err := s.Redis.Exists(ctx, billingReceiptsDefaultLock).Result()
	billingNoErr(err, "check lock after invalid")
	billingRequire(lockExists == 0, "lock was not released after invalid receipt")
	rawSnapshot, err := s.Redis.Get(ctx, "ai-usage:queue-health:receipts:snapshot").Result()
	billingNoErr(err, "read queue health snapshot after invalid")
	snapshot := billingJSONMap([]byte(rawSnapshot))
	billingRequireNumber(snapshot, "dead", 1)
	reasons := billingSlice(snapshot["reasons"])
	foundDeadReason := false
	for _, reason := range reasons {
		if text, _ := reason.(string); text == "dead_letters" {
			foundDeadReason = true
		}
	}
	billingRequire(foundDeadReason, "queue health snapshot missing dead_letters reason: %#v", snapshot)
	billingRequireMetric(ctx, s, "worker", "ai_usage_receipts.batch_receipts", "error")
	warning, ok := billingFindLog(res.Stderr, "AI usage queue requires attention")
	billingRequire(ok, "queue warning log missing from stderr: %s", res.Stderr)
	billingRequireString(warning, "queue", "receipts")
}

func billingTestAIUsageReceiptsDurableRetry(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	err := s.DB.CreateCollection(ctx, "ai_usage_receipts", options.CreateCollection().SetValidator(bson.M{
		"billingNeverPresent": bson.M{"$exists": true},
	}))
	billingNoErr(err, "create write-blocking receipts collection")
	const (
		channel  = "850001"
		customer = "billing-retry-customer"
	)
	raw := billingReceiptsMarshalPayload(map[string]any{
		"channelID": channel, "customerId": customer, "id": "retry-entry",
		"occurredAt": billingISO(time.Now().UTC().Add(-time.Hour)), "entryKind": "usage",
		"category": "tts", "operation": "synthesize", "source": "chat", "provider": "fish",
		"credits": 44.0, "itemized": true,
	})
	billingNoErr(s.Redis.RPush(ctx, billingReceiptsQueueKey, raw).Err(), "queue retry entry")
	env := map[string]string{
		"AI_USAGE_RECEIPTS_BATCH_SIZE":  "1",
		"AI_USAGE_RECEIPTS_INTERVAL_MS": "250",
	}
	retryKey := billingReceiptsRetryKey(raw)
	for attempt := 1; attempt <= 3; attempt++ {
		res := billingRunOnce(ctx, s, env)
		billingRequire(res.ExitCode == 1, "retry attempt %d exit = %d", attempt, res.ExitCode)
		billingRequire(!res.OK(), "retry attempt %d reported OK", attempt)
		data := billingRequireLog(res.Stdout, "AI usage receipt batch completed")
		billingRequireNumber(data, "processed", 1)
		billingRequireNumber(data, "failed", 1)
		billingRequireNumber(data, "inserted", 0)
		errorLog, ok := billingFindLog(res.Stderr, "Receipt persistence failed; requeued or retained in dead letters")
		billingRequire(ok, "retry attempt %d missing persistence error log: %s", attempt, res.Stderr)
		billingRequireString(errorLog, "channelID", channel)
		lockExists, err := s.Redis.Exists(ctx, billingReceiptsDefaultLock).Result()
		billingNoErr(err, "check lock after retry %d", attempt)
		billingRequire(lockExists == 0, "lock was not released after retry %d", attempt)
		queueLength, err := s.Redis.LLen(ctx, billingReceiptsQueueKey).Result()
		billingNoErr(err, "read queue at retry %d", attempt)
		processingLength, err := s.Redis.LLen(ctx, billingReceiptsProcessingKey).Result()
		billingNoErr(err, "read processing at retry %d", attempt)
		billingRequire(processingLength == 0, "processing at retry %d = %d", attempt, processingLength)
		deadItems, err := s.Redis.LRange(ctx, billingReceiptsDeadKey, 0, -1).Result()
		billingNoErr(err, "read dead at retry %d", attempt)
		if attempt < 3 {
			billingRequire(queueLength == 1, "queue at retry %d = %d, want 1", attempt, queueLength)
			requeued, err := s.Redis.LIndex(ctx, billingReceiptsQueueKey, 0).Result()
			billingNoErr(err, "read requeued payload at retry %d", attempt)
			billingRequire(requeued == raw, "requeued payload changed at retry %d: %q", attempt, requeued)
			billingRequire(len(deadItems) == 0, "retry %d dead-lettered early: %#v", attempt, deadItems)
			counter, err := s.Redis.Get(ctx, retryKey).Result()
			billingNoErr(err, "read retry counter at retry %d", attempt)
			billingRequire(counter == strconv.Itoa(attempt), "retry counter at retry %d = %q", attempt, counter)
		} else {
			billingRequire(queueLength == 0, "queue after exhaustion = %d", queueLength)
			billingRequire(len(deadItems) == 1 && deadItems[0] == raw, "dead letters after exhaustion = %#v", deadItems)
			counterExists, err := s.Redis.Exists(ctx, retryKey).Result()
			billingNoErr(err, "check retry counter after exhaustion")
			billingRequire(counterExists == 0, "retry counter was not cleared on exhaustion")
		}
	}
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 0, "blocked persistence wrote receipts")
	generationExists, err := s.Redis.Exists(ctx, "twitch:"+channel+":ai:usage-receipts:generation").Result()
	billingNoErr(err, "check generation after failed persistence")
	billingRequire(generationExists == 0, "failed persistence incremented generation")
	billingRequireMetric(ctx, s, "worker", "ai_usage_receipts.batch_receipts", "error")
}
