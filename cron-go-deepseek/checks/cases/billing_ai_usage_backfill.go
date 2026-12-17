package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	billingBackfillQueueKey      = "cron:ai-usage-backfills:queue"
	billingBackfillProcessingKey = "cron:ai-usage-backfills:processing"
	billingBackfillDeadKey       = "cron:ai-usage-backfills:dead"
	billingBackfillConsumerKey   = "worker:ai-usage-backfill:consumer"
	billingBackfillSweepKey      = "worker:ai-usage-backfill:daily-sweep"
	billingBackfillDedupePrefix  = "cron:ai-usage-backfills:dedupe:v3:"
)

func init() {
	lab.Register("ai-usage-backfill", billingGuard(billingTestAIUsageBackfill))
}

func billingBackfillDedupeKey(channelID, customerID string) string {
	return billingBackfillDedupePrefix + channelID + ":" + customerID
}

func billingBackfillJobJSON(job map[string]any) string {
	encoded, err := json.Marshal(job)
	billingNoErr(err, "encode backfill job")
	return string(encoded)
}

func billingBackfillDesiredCoverage(planTier string, now time.Time) time.Time {
	days := 30
	switch planTier {
	case "premium":
		days = 60
	case "pro":
		days = 90
	}
	utc := now.UTC()
	dayStart := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	return dayStart.AddDate(0, 0, -(days - 1))
}

func billingBackfillSeedUser(ctx context.Context, s *lab.Suite, name, tier, customer, channelID string, extraAccounts ...string) bson.ObjectID {
	id := bson.NewObjectID()
	accounts := bson.A{bson.M{"type": "twitch", "id": channelID, "name": "chan_" + name}}
	for _, accountID := range extraAccounts {
		accounts = append(accounts, bson.M{"type": "twitch", "id": accountID, "name": "chan_" + accountID})
	}
	document := bson.M{
		"_id": id, "name": name, "email": name + "@example.invalid",
		"plan_tier": tier, "polar_sh_customer_id": customer, "accounts": accounts,
	}
	billingInsertOne(ctx, s, "users", document)
	return id
}

func billingTestAIUsageBackfill(ctx context.Context, s *lab.Suite) {
	billingTestAIUsageBackfillConfig(ctx, s)
	billingTestAIUsageBackfillSweepSync(ctx, s)
	billingTestAIUsageBackfillDedupe(ctx, s)
	billingTestAIUsageBackfillRetriesAndReclaim(ctx, s)
	billingTestAIUsageBackfillConsumerContention(ctx, s)
}

func billingTestAIUsageBackfillConfig(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	raw := billingBackfillJobJSON(map[string]any{
		"id": "disabled-job", "channelID": "870001", "customerId": "billing-disabled-customer",
		"planTier": "free", "coverageStart": billingISO(time.Now().UTC().AddDate(0, 0, -29)),
		"requestedAt": billingISO(time.Now().UTC()), "reason": "api_request", "attempts": 0,
		"dedupeKey": billingBackfillDedupeKey("870001", "billing-disabled-customer"),
	})
	billingNoErr(s.Redis.RPush(ctx, billingBackfillQueueKey, raw).Err(), "seed disabled backfill queue")
	disabled := billingRunOK(ctx, s, map[string]string{"AI_USAGE_BACKFILL_ENABLED": "false"})
	billingRequireLog(disabled.Stdout, "AI usage backfill worker disabled")
	length, err := s.Redis.LLen(ctx, billingBackfillQueueKey).Result()
	billingNoErr(err, "read disabled backfill queue")
	billingRequire(length == 1, "disabled backfill consumed queue: %d", length)
	for _, key := range []string{billingBackfillConsumerKey, billingBackfillSweepKey} {
		exists, err := s.Redis.Exists(ctx, key).Result()
		billingNoErr(err, "check %s after disabled", key)
		billingRequire(exists == 0, "disabled backfill created lock %s", key)
	}

	dry := billingRunDryRun(ctx, s, nil)
	var payload map[string]any
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(dry.Stdout)), &payload), "parse backfill dry-run JSON")
	billingRequireString(payload, "worker", "ai_usage_backfill")
	billingRequireString(payload, "message", "Dry run mode - resolved configuration")
	config := billingChild(payload, "config")
	billingRequireBool(config, "runOnStart", true)
	billingRequireNumber(config, "requestDelayMs", 1000)
	billingRequireNumber(config, "maxAttempts", 3)

	custom := billingRunDryRun(ctx, s, map[string]string{
		"AI_USAGE_BACKFILL_RUN_ON_START":       "false",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS":   "10",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS":       "0",
		"AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS": "1",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS": "300",
	})
	payload = nil
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(custom.Stdout)), &payload), "parse custom backfill dry-run JSON")
	config = billingChild(payload, "config")
	billingRequireBool(config, "runOnStart", false)
	billingRequireNumber(config, "requestDelayMs", 250)
	billingRequireNumber(config, "maxAttempts", 1)
	length, err = s.Redis.LLen(ctx, billingBackfillQueueKey).Result()
	billingNoErr(err, "read queue after dry runs")
	billingRequire(length == 1, "dry-run consumed queue: %d", length)
	for _, key := range []string{billingBackfillConsumerKey, billingBackfillSweepKey} {
		exists, err := s.Redis.Exists(ctx, key).Result()
		billingNoErr(err, "check %s after dry runs", key)
		billingRequire(exists == 0, "dry-run created lock %s", key)
	}

	invalid := billingRunOnce(ctx, s, map[string]string{"AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "billing-not-a-number"})
	billingRequire(invalid.ExitCode == 1, "invalid backfill config exit = %d", invalid.ExitCode)
	billingRequire(strings.Contains(invalid.Stderr, "must be a base-10 integer"), "invalid config stderr = %q", invalid.Stderr)
	length, err = s.Redis.LLen(ctx, billingBackfillQueueKey).Result()
	billingNoErr(err, "read queue after invalid startup")
	billingRequire(length == 1, "invalid startup touched queue: %d", length)
}

func billingTestAIUsageBackfillSweepSync(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const (
		freeChannel     = "chaîne-語-😀"
		freeCustomer    = "billing-backfill-customer-free"
		premiumChannel  = "860002"
		premiumCustomer = "billing-backfill-customer-premium"
		proChannelA     = "860003a"
		proChannelB     = "860003b"
		proCustomer     = "billing-backfill-customer-pro"
		skipCustomer    = "billing-backfill-customer-skipped"
	)
	freeID := bson.NewObjectID()
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": freeID, "name": "Utilisateur Gratuit 日本語 😀", "email": "free@example.invalid",
		"plan_tier": "free", "polar_sh_customer_id": freeCustomer,
		"accounts": bson.A{
			bson.M{"type": "twitch", "id": freeChannel, "name": "canal_utf8"},
			bson.M{"type": "twitch", "id": freeChannel, "name": "duplicate_channel"},
			bson.M{"type": "twitch", "id": "", "name": "empty_channel"},
			bson.M{"type": "kick", "id": "860099", "name": "other_provider"},
		},
	})
	billingBackfillSeedUser(ctx, s, "premium", "premium", premiumCustomer, premiumChannel)
	billingBackfillSeedUser(ctx, s, "pro", "pro", proCustomer, proChannelA, proChannelB)
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": bson.NewObjectID(), "name": "No Customer", "email": "nocustomer@example.invalid",
		"plan_tier": "pro", "polar_sh_customer_id": "",
		"accounts": bson.A{bson.M{"type": "twitch", "id": "860004", "name": "no_customer"}},
	})
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": bson.NewObjectID(), "name": "No Twitch", "email": "notwitch@example.invalid",
		"plan_tier": "pro", "polar_sh_customer_id": skipCustomer,
		"accounts": bson.A{bson.M{"type": "kick", "id": "860005", "name": "kick_only"}},
	})

	eventSpecs := map[string]struct {
		credits   float64
		category  string
		operation string
		provider  string
		model     string
		entryID   string
		resource  string
	}{
		freeCustomer: {
			credits: 180, category: "tts", operation: "synthesize", provider: "fish",
			model: "fish-audio/drama-3", entryID: "usage-free-entry", resource: "resource-free",
		},
		premiumCustomer: {
			credits: 250, category: "ai_chat", operation: "message", provider: "openrouter",
			model: "openrouter/chat-1", entryID: "usage-premium-entry", resource: "resource-premium",
		},
		proCustomer: {
			credits: 320, category: "memory", operation: "stream_summary", provider: "openrouter",
			model: "openrouter/summary-2", entryID: "usage-pro-entry", resource: "resource-pro",
		},
	}
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Method != http.MethodGet || (request.Path != "/v1/events/" && request.Path != "/v1/events") {
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "unexpected path", "path": request.Path}}
		}
		customerID := request.Query.Get("customer_id")
		if request.Query.Get("name") != "ai_usage" || request.Query.Get("source") != "user" {
			return billingHTTPResponse{Body: map[string]any{
				"items": []any{}, "pagination": map[string]any{"max_page": 1},
			}}
		}
		spec, ok := eventSpecs[customerID]
		if !ok {
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "unexpected customer", "customerId": customerID}}
		}
		return billingHTTPResponse{Body: map[string]any{
			"items": []any{map[string]any{
				"id": "event-" + spec.entryID, "name": "ai_usage", "source": "user",
				"customer_id": customerID,
				"timestamp":   billingISO(time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)),
				"metadata": map[string]any{
					"schema_version": 1, "entry_id": spec.entryID, "entry_kind": "usage",
					"credits": spec.credits, "category": spec.category,
					"operation": spec.operation, "usage_source": "chat",
					"provider": spec.provider, "model": spec.model,
					"quantity": 120, "unit": "characters",
					"resource_type": "speech", "resource_id": spec.resource,
					"email": "private@example.invalid", "text": "private message 語 😀",
				},
			}},
			"pagination": map[string]any{"max_page": 1},
		}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL":                 server.URL(),
		"POLARSH_OAT":                          "billing-backfill-oat",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS":   "250",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS":       "3",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS": "300",
		"AI_USAGE_BACKFILL_DEDUPE_SECONDS":     "300",
	}
	started := time.Now().UTC()
	res := billingRunOK(ctx, s, env)
	billingRequire(res.Duration >= 900*time.Millisecond, "four backfill jobs with 250ms pacing finished in %s", res.Duration)

	sweepLog := billingRequireLog(res.Stdout, "AI usage backfill sweep queued")
	billingRequireString(sweepLog, "reason", "startup_sweep")
	billingRequireNumber(sweepLog, "users", 3)
	billingRequireNumber(sweepLog, "jobs", 4)

	syncLogs := make([]map[string]any, 0)
	for _, entry := range billingJSONLogs(res.Stdout) {
		data := billingAsMap(entry["data"])
		if data == nil {
			continue
		}
		if message, _ := data["message"].(string); message == "AI usage ledger sync completed" {
			syncLogs = append(syncLogs, data)
		}
	}
	billingRequire(len(syncLogs) == 4, "sync completion logs = %d, want 4", len(syncLogs))
	seenSyncChannels := map[string]bool{}
	for _, logData := range syncLogs {
		billingRequireString(logData, "status", "synced")
		billingRequireString(logData, "reason", "startup_sweep")
		billingRequireNumber(logData, "transactionCount", 1)
		jobID, _ := logData["jobID"].(string)
		billingRequire(jobID != "", "sync log missing jobID: %#v", logData)
		coverage, _ := logData["coverageStart"].(string)
		billingRequire(coverage != "", "sync log missing coverageStart: %#v", logData)
		fetchedFrom, _ := logData["fetchedFrom"].(string)
		billingRequire(fetchedFrom != "", "sync log missing fetchedFrom: %#v", logData)
		channelID, _ := logData["channelID"].(string)
		seenSyncChannels[channelID] = true
	}
	for _, channelID := range []string{freeChannel, premiumChannel, proChannelA, proChannelB} {
		billingRequire(seenSyncChannels[channelID], "missing sync completion log for channel %q", channelID)
	}

	requests := server.Requests()
	billingRequire(len(requests) == 16, "Polar event reads = %d, want 16", len(requests))
	requestsByCustomer := map[string]int{}
	aiUsageWindowChecked := false
	for _, request := range requests {
		billingRequire(request.Path == "/v1/events/" || request.Path == "/v1/events", "unexpected Polar path %q", request.Path)
		billingRequire(request.Header.Get("Authorization") == "Bearer billing-backfill-oat", "Polar auth header = %q", request.Header.Get("Authorization"))
		customerID := request.Query.Get("customer_id")
		requestsByCustomer[customerID]++
		if customerID != freeCustomer && customerID != premiumCustomer && customerID != proCustomer {
			billingFailf("Polar read for unexpected customer %q", customerID)
		}
		if request.Query.Get("limit") != "100" || request.Query.Get("page") != "1" {
			billingFailf("unexpected Polar pagination query: %q", request.RawQuery)
		}
		if request.Query.Get("name") == "ai_usage" && request.Query.Get("source") == "user" && customerID == freeCustomer {
			billingRequire(request.Query.Get("sorting") == "-timestamp", "sorting = %q", request.Query.Get("sorting"))
			expectedStart := billingBackfillDesiredCoverage("free", started)
			billingRequire(request.Query.Get("start_timestamp") == billingISO(expectedStart), "start_timestamp = %q, want %q", request.Query.Get("start_timestamp"), billingISO(expectedStart))
			endText := request.Query.Get("end_timestamp")
			parsedEnd, parseErr := time.Parse(time.RFC3339Nano, endText)
			billingNoErr(parseErr, "parse end_timestamp %q", endText)
			billingRequireTimeNear(parsedEnd.UTC(), started, 2*time.Minute, "Polar end_timestamp")
			aiUsageWindowChecked = true
		}
	}
	billingRequire(aiUsageWindowChecked, "free customer ai_usage query was never observed")
	billingRequire(requestsByCustomer[freeCustomer] == 4, "free customer reads = %d, want 4", requestsByCustomer[freeCustomer])
	billingRequire(requestsByCustomer[premiumCustomer] == 4, "premium customer reads = %d, want 4", requestsByCustomer[premiumCustomer])
	billingRequire(requestsByCustomer[proCustomer] == 8, "pro customer reads = %d, want 8", requestsByCustomer[proCustomer])
	billingRequire(requestsByCustomer[skipCustomer] == 0, "skipped customer was queried")

	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 4, "backfill receipts = %d, want 4", billingCount(ctx, s, "ai_usage_receipts", nil))
	receiptChecks := []struct {
		channelID     string
		customerID    string
		credits       float64
		tier          string
		category      string
		operation     string
		provider      string
		model         string
		entryID       string
		resourceID    string
		retentionDays int
	}{
		{freeChannel, freeCustomer, 180, "free", "tts", "synthesize", "fish", "fish-audio/drama-3", "usage-free-entry", "resource-free", 30},
		{premiumChannel, premiumCustomer, 250, "premium", "ai_chat", "message", "openrouter", "openrouter/chat-1", "usage-premium-entry", "resource-premium", 60},
		{proChannelA, proCustomer, 320, "pro", "memory", "stream_summary", "openrouter", "openrouter/summary-2", "usage-pro-entry", "resource-pro", 90},
		{proChannelB, proCustomer, 320, "pro", "memory", "stream_summary", "openrouter", "openrouter/summary-2", "usage-pro-entry", "resource-pro", 90},
	}
	for _, check := range receiptChecks {
		doc, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"channelID": check.channelID, "entryId": check.entryID})
		billingRequire(ok, "receipt missing for channel %q", check.channelID)
		billingRequireString(doc, "customerId", check.customerID)
		billingRequireNumber(doc, "credits", check.credits)
		billingRequireString(doc, "retentionTier", check.tier)
		billingRequireString(doc, "category", check.category)
		billingRequireString(doc, "operation", check.operation)
		billingRequireString(doc, "provider", check.provider)
		billingRequireString(doc, "model", check.model)
		billingRequireString(doc, "entryKind", "usage")
		billingRequireString(doc, "source", "chat")
		billingRequireNumber(doc, "quantity", 120)
		billingRequireString(doc, "unit", "characters")
		billingRequireString(doc, "resourceType", "speech")
		billingRequireString(doc, "resourceId", check.resourceID)
		billingRequireBool(doc, "itemized", true)
		billingRequireAbsent(doc, "email")
		billingRequireAbsent(doc, "text")
		occurredAt := billingRequireDate(doc, "occurredAt")
		expiresAt := billingRequireDate(doc, "expiresAt")
		billingRequireSameTime(expiresAt, occurredAt.Add(time.Duration(check.retentionDays)*24*time.Hour), "backfill expiresAt")
		billingRequireTimeNear(occurredAt, started.Add(-time.Hour), 2*time.Minute, "backfill occurredAt")
		billingRequirePresentDate(doc, "created_at")
		billingRequirePresentDate(doc, "updated_at")

		state, ok := billingFindOne(ctx, s, "ai_usage_ledger_states", bson.M{"channelID": check.channelID, "customerId": check.customerID})
		billingRequire(ok, "ledger state missing for channel %q", check.channelID)
		expectedCoverage := billingBackfillDesiredCoverage(check.tier, started)
		billingRequireSameTime(billingRequireDate(state, "coverageStart"), expectedCoverage, "ledger coverageStart")
		billingRequireTimeNear(billingRequirePresentDate(state, "backfilledAt"), time.Now().UTC(), 2*time.Minute, "ledger backfilledAt")
		billingRequireNumber(state, "reportVersion", 3)

		daily, ok := billingFindOne(ctx, s, "ai_usage_dailies", bson.M{"channelID": check.channelID, "customerId": check.customerID})
		billingRequire(ok, "daily row missing for channel %q", check.channelID)
		billingRequireNumber(daily, "spentCredits", check.credits)
		billingRequireNumber(daily, "netConsumedCredits", check.credits)
		billingRequireNumber(daily, "transactionCount", 1)
		billingRequireString(daily, "retentionTier", check.tier)
		categoryRow := billingChild(billingChild(daily, "categories"), check.category)
		billingRequireNumber(categoryRow, "credits", check.credits)
		generation, err := s.Redis.Get(ctx, "twitch:"+check.channelID+":ai:usage-receipts:generation").Result()
		billingNoErr(err, "read generation for channel %q", check.channelID)
		billingRequire(generation == "1", "generation for channel %q = %q", check.channelID, generation)
	}
	billingRequire(billingCount(ctx, s, "ai_usage_dailies", nil) == 4, "backfill daily rows = %d, want 4", billingCount(ctx, s, "ai_usage_dailies", nil))

	for name, key := range map[string]string{
		"queue": billingBackfillQueueKey, "processing": billingBackfillProcessingKey, "dead": billingBackfillDeadKey,
	} {
		length, err := s.Redis.LLen(ctx, key).Result()
		billingNoErr(err, "read %s length", name)
		billingRequire(length == 0, "backfill %s left %d entries", name, length)
	}
	for _, key := range []string{
		billingBackfillConsumerKey, billingBackfillSweepKey,
		billingBackfillDedupeKey(freeChannel, freeCustomer),
		billingBackfillDedupeKey(premiumChannel, premiumCustomer),
		billingBackfillDedupeKey(proChannelA, proCustomer),
		billingBackfillDedupeKey(proChannelB, proCustomer),
	} {
		exists, err := s.Redis.Exists(ctx, key).Result()
		billingNoErr(err, "check %s", key)
		billingRequire(exists == 0, "backfill key %q was not released", key)
	}
	metric := billingRequireMetric(ctx, s, "worker", "ai_usage_backfill.batch_jobs", "ok")
	billingRequire(metric.Count >= 1 && metric.Sum == 4, "backfill batch metric = %#v, want sum 4", metric)
}

func billingTestAIUsageBackfillDedupe(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const (
		channel  = "861001"
		customer = "billing-dedupe-customer"
	)
	billingBackfillSeedUser(ctx, s, "dedupe", "free", customer, channel)
	dedupeKey := billingBackfillDedupeKey(channel, customer)
	billingNoErr(s.Redis.Set(ctx, dedupeKey, "already-enqueued", 300*time.Second).Err(), "seed dedupe key")
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "dedupe should prevent sync"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-backfill-oat",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "250",
	}
	res := billingRunOK(ctx, s, env)
	sweepLog := billingRequireLog(res.Stdout, "AI usage backfill sweep queued")
	billingRequireNumber(sweepLog, "users", 1)
	billingRequireNumber(sweepLog, "jobs", 0)
	billingRequire(len(server.Requests()) == 0, "deduplicated sweep made provider requests: %d", len(server.Requests()))
	owner, err := s.Redis.Get(ctx, dedupeKey).Result()
	billingNoErr(err, "read dedupe key")
	billingRequire(owner == "already-enqueued", "dedupe key value changed to %q", owner)
	length, err := s.Redis.LLen(ctx, billingBackfillQueueKey).Result()
	billingNoErr(err, "read dedupe queue")
	billingRequire(length == 0, "deduplicated sweep queued %d jobs", length)
	billingRequireMetric(ctx, s, "worker", "ai_usage_backfill.batch_jobs", "idle")
}

func billingTestAIUsageBackfillRetriesAndReclaim(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	const (
		failChannel     = "872001"
		failCustomer    = "billing-backfill-fail"
		mismatchChannel = "872002"
		missingChannel  = "872003"
		reclaimChannel  = "reprise-語-😀"
		reclaimCustomer = "billing-backfill-reclaim"
	)
	billingBackfillSeedUser(ctx, s, "fail", "free", failCustomer, failChannel)
	billingBackfillSeedUser(ctx, s, "mismatch", "premium", "billing-backfill-real-customer", mismatchChannel)
	billingBackfillSeedUser(ctx, s, "reclaim", "free", reclaimCustomer, reclaimChannel)

	billingNoErr(s.Redis.Set(ctx, billingBackfillSweepKey, "other-sweep-owner", 300*time.Second).Err(), "seed busy sweep lock")

	now := time.Now().UTC()
	coverage := billingISO(now.AddDate(0, 0, -29))
	requested := billingISO(now.Add(-time.Minute))
	invalidRaw := `{"id":"billing-invalid-backfill"}`
	failDedupe := billingBackfillDedupeKey(failChannel, failCustomer)
	mismatchDedupe := billingBackfillDedupeKey(mismatchChannel, "billing-backfill-wrong-customer")
	missingDedupe := billingBackfillDedupeKey(missingChannel, "billing-backfill-missing-customer")
	reclaimDedupe := billingBackfillDedupeKey(reclaimChannel, reclaimCustomer)
	failRaw := billingBackfillJobJSON(map[string]any{
		"id": "job-fail-1", "channelID": failChannel, "customerId": failCustomer,
		"planTier": "free", "coverageStart": coverage, "requestedAt": requested,
		"reason": "api_request", "attempts": 0, "dedupeKey": failDedupe,
	})
	mismatchRaw := billingBackfillJobJSON(map[string]any{
		"id": "job-mismatch-1", "channelID": mismatchChannel, "customerId": "billing-backfill-wrong-customer",
		"planTier": "premium", "coverageStart": coverage, "requestedAt": requested,
		"reason": "api_request", "attempts": 0, "dedupeKey": mismatchDedupe,
	})
	missingRaw := billingBackfillJobJSON(map[string]any{
		"id": "job-missing-1", "channelID": missingChannel, "customerId": "billing-backfill-missing-customer",
		"planTier": "free", "coverageStart": coverage, "requestedAt": requested,
		"reason": "api_request", "attempts": 0, "dedupeKey": missingDedupe,
	})
	reclaimRaw := billingBackfillJobJSON(map[string]any{
		"id": "job-reclaim-1", "channelID": reclaimChannel, "customerId": reclaimCustomer,
		"planTier": "free", "coverageStart": coverage, "requestedAt": requested,
		"reason": "api_request", "attempts": 0, "dedupeKey": reclaimDedupe,
	})
	for key, value := range map[string]string{
		failDedupe: "job-fail-1", mismatchDedupe: "job-mismatch-1",
		missingDedupe: "job-missing-1", reclaimDedupe: "job-reclaim-1",
	} {
		billingNoErr(s.Redis.Set(ctx, key, value, 300*time.Second).Err(), "seed dedupe %s", key)
	}
	for _, raw := range []any{invalidRaw, failRaw, mismatchRaw, missingRaw} {
		billingNoErr(s.Redis.RPush(ctx, billingBackfillQueueKey, raw).Err(), "seed queued backfill job")
	}
	billingNoErr(s.Redis.RPush(ctx, billingBackfillProcessingKey, reclaimRaw).Err(), "seed interrupted processing job")

	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Method != http.MethodGet || (request.Path != "/v1/events/" && request.Path != "/v1/events") {
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "unexpected path", "path": request.Path}}
		}
		customerID := request.Query.Get("customer_id")
		if customerID == failCustomer {
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "polar_unavailable"}}
		}
		if customerID == reclaimCustomer {
			if request.Query.Get("name") == "ai_usage" && request.Query.Get("source") == "user" {
				return billingHTTPResponse{Body: map[string]any{
					"items": []any{map[string]any{
						"id": "event-reclaim", "name": "ai_usage", "source": "user",
						"customer_id": reclaimCustomer,
						"timestamp":   billingISO(time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)),
						"metadata": map[string]any{
							"schema_version": 1, "entry_id": "usage-reclaim-entry",
							"entry_kind": "usage", "credits": 333.0, "category": "tts",
							"operation": "synthesize", "usage_source": "chat",
							"provider": "fish", "model": "fish-audio/drama-3",
							"quantity": 90, "unit": "characters", "resource_type": "speech",
							"resource_id": "resource-reclaim",
						},
					}},
					"pagination": map[string]any{"max_page": 1},
				}}
			}
			return billingHTTPResponse{Body: map[string]any{
				"items": []any{}, "pagination": map[string]any{"max_page": 1},
			}}
		}
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "unexpected customer", "customerId": customerID}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL":                 server.URL(),
		"POLARSH_OAT":                          "billing-backfill-oat",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS":   "250",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS":       "3",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS": "300",
		"AI_USAGE_BACKFILL_DEDUPE_SECONDS":     "300",
	}
	res := billingRunOK(ctx, s, env)
	billingRequire(res.Duration >= 800*time.Millisecond, "backfill retry pacing finished too quickly: %s", res.Duration)

	requests := server.Requests()
	failReads := 0
	reclaimReads := 0
	for _, request := range requests {
		customerID := request.Query.Get("customer_id")
		switch customerID {
		case failCustomer:
			failReads++
		case reclaimCustomer:
			reclaimReads++
		default:
			billingFailf("unexpected Polar customer %q", customerID)
		}
	}
	billingRequire(failReads == 3, "failing customer Polar reads = %d, want 3 attempts", failReads)
	billingRequire(reclaimReads == 4, "reclaimed customer Polar reads = %d, want 4 streams", reclaimReads)

	deadItems, err := s.Redis.LRange(ctx, billingBackfillDeadKey, 0, -1).Result()
	billingNoErr(err, "read backfill dead letters")
	billingRequire(len(deadItems) == 2, "backfill dead letters = %#v", deadItems)
	deadHasInvalid := false
	deadHasFail := false
	for _, item := range deadItems {
		if item == invalidRaw {
			deadHasInvalid = true
		}
		if item == failRaw {
			deadHasFail = true
		}
	}
	billingRequire(deadHasInvalid && deadHasFail, "dead letters missing expected payloads: %#v", deadItems)
	queueLength, err := s.Redis.LLen(ctx, billingBackfillQueueKey).Result()
	billingNoErr(err, "read queue after retries")
	billingRequire(queueLength == 0, "queue after retries = %d", queueLength)
	processingLength, err := s.Redis.LLen(ctx, billingBackfillProcessingKey).Result()
	billingNoErr(err, "read processing after retries")
	billingRequire(processingLength == 0, "processing after retries = %d", processingLength)
	for _, key := range []string{
		failDedupe, mismatchDedupe, missingDedupe, reclaimDedupe,
		billingBackfillConsumerKey,
	} {
		exists, err := s.Redis.Exists(ctx, key).Result()
		billingNoErr(err, "check released key %s", key)
		billingRequire(exists == 0, "key %q was not released", key)
	}
	sweepOwner, err := s.Redis.Get(ctx, billingBackfillSweepKey).Result()
	billingNoErr(err, "read contended sweep lock")
	billingRequire(sweepOwner == "other-sweep-owner", "contended sweep lock changed to %q", sweepOwner)

	receipt, ok := billingFindOne(ctx, s, "ai_usage_receipts", bson.M{"channelID": reclaimChannel})
	billingRequire(ok, "reclaimed channel receipt missing")
	billingRequireString(receipt, "customerId", reclaimCustomer)
	billingRequireString(receipt, "entryId", "usage-reclaim-entry")
	billingRequireNumber(receipt, "credits", 333)
	billingRequireString(receipt, "retentionTier", "free")
	billingRequireSameTime(billingRequireDate(receipt, "expiresAt"), billingRequireDate(receipt, "occurredAt").Add(30*24*time.Hour), "reclaim expiresAt")
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 1, "unexpected receipts for failed/mismatched/missing jobs: %d", billingCount(ctx, s, "ai_usage_receipts", nil))
	state, ok := billingFindOne(ctx, s, "ai_usage_ledger_states", bson.M{"channelID": reclaimChannel, "customerId": reclaimCustomer})
	billingRequire(ok, "reclaimed ledger state missing")
	billingRequireNumber(state, "reportVersion", 3)
	generation, err := s.Redis.Get(ctx, "twitch:"+reclaimChannel+":ai:usage-receipts:generation").Result()
	billingNoErr(err, "read reclaimed generation")
	billingRequire(generation == "1", "reclaimed generation = %q", generation)

	syncLog := billingRequireLog(res.Stdout, "AI usage ledger sync completed")
	billingRequireString(syncLog, "channelID", reclaimChannel)
	billingRequireString(syncLog, "status", "synced")
	billingRequireNumber(syncLog, "transactionCount", 1)

	requeuedLogs := 0
	exhaustedLogs := 0
	for _, entry := range billingJSONLogs(res.Stderr) {
		data := billingAsMap(entry["data"])
		if data == nil {
			continue
		}
		message, _ := data["message"].(string)
		switch message {
		case "AI usage backfill requeued after failure":
			requeuedLogs++
			billingRequireString(data, "channelID", failChannel)
		case "AI usage backfill exhausted retries":
			exhaustedLogs++
			billingRequireString(data, "channelID", failChannel)
			errorText, _ := data["error"].(string)
			billingRequire(strings.Contains(errorText, "500"), "exhaustion log error = %q", errorText)
		}
	}
	billingRequire(requeuedLogs == 2, "requeued failure logs = %d, want 2", requeuedLogs)
	billingRequire(exhaustedLogs == 1, "exhausted failure logs = %d, want 1", exhaustedLogs)
	billingRequireLog(res.Stderr, "Invalid backfill job moved to dead-letter queue")
	billingRequireMetric(ctx, s, "worker", "ai_usage_backfill.batch_jobs", "ok")
}

func billingTestAIUsageBackfillConsumerContention(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	billingNoErr(s.Redis.Set(ctx, billingBackfillConsumerKey, "other-consumer", 60*time.Second).Err(), "seed consumer lock")
	raw := billingBackfillJobJSON(map[string]any{
		"id": "contended-job", "channelID": "873001", "customerId": "billing-contended-customer",
		"planTier": "free", "coverageStart": billingISO(time.Now().UTC().AddDate(0, 0, -29)),
		"requestedAt": billingISO(time.Now().UTC()), "reason": "api_request", "attempts": 0,
		"dedupeKey": billingBackfillDedupeKey("873001", "billing-contended-customer"),
	})
	billingNoErr(s.Redis.RPush(ctx, billingBackfillQueueKey, raw).Err(), "seed contended backfill queue")
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "contended consumer must not sync"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-backfill-oat",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "250",
	}
	billingRunOK(ctx, s, env)
	owner, err := s.Redis.Get(ctx, billingBackfillConsumerKey).Result()
	billingNoErr(err, "read consumer lock owner")
	billingRequire(owner == "other-consumer", "consumer lock owner changed to %q", owner)
	queue := billingRedisList(ctx, s, billingBackfillQueueKey)
	billingRequire(len(queue) == 1 && queue[0] == raw, "contended backfill queue = %#v", queue)
	billingRequire(len(server.Requests()) == 0, "contended consumer made provider calls: %d", len(server.Requests()))
	sweepExists, err := s.Redis.Exists(ctx, billingBackfillSweepKey).Result()
	billingNoErr(err, "check sweep lock after contention")
	billingRequire(sweepExists == 0, "contended consumer acquired sweep lock")
	billingRequire(billingCount(ctx, s, "ai_usage_receipts", nil) == 0, "contended consumer wrote receipts")
	billingRequireMetric(ctx, s, "worker", "ai_usage_backfill.batch_jobs", "idle")
}
