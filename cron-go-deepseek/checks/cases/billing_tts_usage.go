package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	billingTTSPendingCollection = "tts_usage_pending"
	billingTTSChannel           = "900000777"
	billingTTSCustomer          = "billing-tts-customer"
	billingTTSReceiptQueue      = "cron:ai-usage-receipts:queue"
	billingTTSEventQueue        = "twitch:" + billingTTSChannel + ":ai:polarshevent"
	billingTTSCreditsKey        = "twitch:" + billingTTSChannel + ":ai:credits"
	billingTTSIngestLock        = "locks:polar-ingest:" + billingTTSChannel
	billingTTSSeedUpdatedAt     = "2026-12-17T10:00:00.000Z"
)

func init() {
	lab.Register("tts-usage", billingGuard(billingTestTTSUsage))
}

func billingTTSSeedCredits(ctx context.Context, s *lab.Suite, balance float64) {
	payload, err := json.Marshal(map[string]any{
		"version": 3, "used": 10000.0 - balance, "limit": 10000.0, "balance": balance,
		"meterId": billingAICreditsMeterID, "updatedAt": billingTTSSeedUpdatedAt,
		"available": true, "status": "available",
	})
	billingNoErr(err, "encode seeded credits")
	billingNoErr(s.Redis.Set(ctx, billingTTSCreditsKey, string(payload), 10*time.Minute).Err(), "seed tts credits cache")
}

func billingTTSRequireCredits(ctx context.Context, s *lab.Suite, used, balance float64) {
	raw, err := s.Redis.Get(ctx, billingTTSCreditsKey).Result()
	billingNoErr(err, "read tts credits cache")
	cached := billingJSONMap([]byte(raw))
	billingRequireNumber(cached, "version", 3)
	billingRequireNumber(cached, "used", used)
	billingRequireNumber(cached, "balance", balance)
	billingRequireNumber(cached, "limit", 10000)
	billingRequireBool(cached, "available", true)
	billingRequireString(cached, "status", "available")
	billingRequireString(cached, "meterId", billingAICreditsMeterID)
}

func billingTTSMarkerKey(entryID string) string {
	sum := sha256.Sum256([]byte(entryID))
	return "twitch:" + billingTTSChannel + ":ai:usage-local:" + hex.EncodeToString(sum[:])
}

func billingTTSPendingRow(id bson.ObjectID, entryID string, occurredAt time.Time, queued bool) bson.M {
	return bson.M{
		"_id": id, "entryId": entryID, "channelID": billingTTSChannel, "customerId": billingTTSCustomer,
		"provider": "fish", "backend": "fish-audio/drama-3", "generationId": "gen-" + entryID,
		"bytes": int64(41), "characters": int64(32), "credits": int64(48),
		"usage": bson.M{
			"requestId": "request-" + entryID, "source": "chat", "provider": "fish",
			"quantity": 32, "unit": "characters", "resourceType": "speech",
			"resourceId": "speech-" + entryID,
			"receipt": bson.M{
				"model": "fish-audio/drama-3", "voice": "Voix-é-語-😀",
				"actor": bson.M{"id": "123456789", "login": "viewer_1", "name": "Zoë 日本語 😀"},
			},
		},
		"occurredAt": bson.NewDateTimeFromTime(occurredAt), "nextAttemptAt": time.Now().UTC().Add(-time.Second),
		"attempts": int64(0), "queued": queued, "lastError": nil,
	}
}

func billingTestTTSUsage(ctx context.Context, s *lab.Suite) {
	billingTestTTSUsageDryRun(ctx, s)
	billingTestTTSUsageYoungLookupFailure(ctx, s)
	billingTestTTSUsageOutageAndFlush(ctx, s)
	billingTestTTSUsageQueuedFlush(ctx, s)
	billingTestTTSUsageQueuedEmptyAck(ctx, s)
}

func billingTestTTSUsageDryRun(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "dry run must not call Polar"}}
	})
	defer server.Close()
	res := billingRunDryRun(ctx, s, map[string]string{
		"TTS_USAGE_ENABLED":    "false",
		"POLARSH_API_BASE_URL": server.URL(),
		"POLARSH_OAT":          "billing-tts-oat",
	})
	billingRequire(strings.TrimSpace(res.Stdout) == "Voice usage: sends each OpenRouter voice line to Polar once OpenRouter reports what it charged", "tts dry-run output = %q", res.Stdout)
	billingRequire(len(server.Requests()) == 0, "tts dry-run made %d Polar requests", len(server.Requests()))
	billingRequire(billingCount(ctx, s, billingTTSPendingCollection, nil) == 0, "tts dry-run wrote pending rows")
}

func billingTestTTSUsageYoungLookupFailure(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	billingTTSSeedCredits(ctx, s, 10000)
	rowID := bson.NewObjectID()
	occurredAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	billingInsertOne(ctx, s, billingTTSPendingCollection, billingTTSPendingRow(rowID, "entry-tts-young", occurredAt, false))
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "failed lookup must not send to Polar"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(),
		"POLARSH_OAT":          "billing-tts-oat",
	}
	res := billingRunOnce(ctx, s, env)
	billingRequire(res.ExitCode == 1, "failed tts lookup exit = %d", res.ExitCode)
	billingRequire(len(server.Requests()) == 0, "failed tts lookup made %d Polar requests", len(server.Requests()))
	row, ok := billingFindOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID})
	billingRequire(ok, "young pending row disappeared")
	billingRequireNumber(row, "attempts", 1)
	billingRequireBool(row, "queued", false)
	billingRequireString(row, "lastError", "OpenRouter API key is not configured")
	billingRequireSameTime(billingRequireDate(row, "occurredAt"), occurredAt, "young occurredAt")
	billingRequireTimeNear(billingRequireDate(row, "nextAttemptAt"), time.Now().UTC().Add(20*time.Second), 6*time.Second, "young nextAttemptAt")
	billingTTSRequireCredits(ctx, s, 0, 10000)
	markerExists, err := s.Redis.Exists(ctx, billingTTSMarkerKey("entry-tts-young")).Result()
	billingNoErr(err, "check young marker")
	billingRequire(markerExists == 0, "failed lookup debited local credits")
	receiptCount, err := s.Redis.LLen(ctx, billingTTSReceiptQueue).Result()
	billingNoErr(err, "read receipt queue after young failure")
	billingRequire(receiptCount == 0, "failed lookup queued %d receipts", receiptCount)

	health := billingRequireMetric(ctx, s, "worker", "tts_usage.health_query", "ok")
	billingRequire(health.Count >= 1, "health_query sample count = %v", health.Count)
	backlog := billingRequireMetric(ctx, s, "worker", "tts_usage.backlog_lines", "ok")
	billingRequire(backlog.Sum == 1, "health backlog_lines = %v, want 1", backlog.Sum)
	queuedMetric := billingRequireMetric(ctx, s, "worker", "tts_usage.queued_lines", "ok")
	billingRequire(queuedMetric.Sum == 0, "health queued_lines = %v, want 0", queuedMetric.Sum)
	oldest := billingRequireMetric(ctx, s, "worker", "tts_usage.oldest_age_ms", "ok")
	billingRequire(oldest.Sum > 0, "health oldest_age_ms = %v, want positive", oldest.Sum)
	billingRequireMetric(ctx, s, "worker", "tts_usage.batch_lines", "error")
}

func billingTTSAssertWireEventBody(body []byte) map[string]any {
	payload := billingJSONMap(body)
	events := billingSlice(payload["events"])
	billingRequire(len(events) == 1, "Polar ingest events = %#v", events)
	event := billingAsMap(events[0])
	billingRequireString(event, "name", "ai_usage")
	return event
}

func billingTTSAssertCostEvent(event map[string]any, customerID, entryID string, costUSD, cents float64, credits float64) {
	billingRequireString(event, "customer_id", customerID)
	billingRequireString(event, "external_id", entryID)
	metadata := billingChild(event, "metadata")
	billingRequireString(metadata, "reason", "tts_fish")
	billingRequireNumber(metadata, "credits", credits)
	billingRequireNumberNear(metadata, "cost", costUSD, 1e-9)
	costChild := billingChild(metadata, "_cost")
	billingRequireNumberNear(costChild, "amount", cents, 1e-9)
	billingRequireString(costChild, "currency", "usd")
	billingRequireString(metadata, "currency", "usd")
}

func billingTTSAssertReceipt(ctx context.Context, s *lab.Suite, entryID, requestID, resourceID string, costUSD float64) map[string]any {
	items := billingRedisList(ctx, s, billingTTSReceiptQueue)
	var matched map[string]any
	for _, raw := range items {
		candidate := billingJSONMap([]byte(raw))
		if id, _ := candidate["id"].(string); id == entryID {
			matched = candidate
			break
		}
	}
	billingRequire(matched != nil, "receipt %s missing from %#v", entryID, items)
	billingRequireString(matched, "channelID", billingTTSChannel)
	billingRequireString(matched, "customerId", billingTTSCustomer)
	billingRequireString(matched, "requestId", requestID)
	billingRequireString(matched, "entryKind", "usage")
	billingRequireString(matched, "category", "tts")
	billingRequireString(matched, "operation", "synthesize")
	billingRequireString(matched, "source", "chat")
	billingRequireString(matched, "provider", "fish")
	billingRequireString(matched, "model", "fish-audio/drama-3")
	billingRequireString(matched, "voice", "Voix-é-語-😀")
	billingRequireString(matched, "actorId", "123456789")
	billingRequireString(matched, "actorLogin", "viewer_1")
	billingRequireString(matched, "actorName", "Zoë 日本語 😀")
	billingRequireString(matched, "resourceType", "speech")
	billingRequireString(matched, "resourceId", resourceID)
	billingRequireNumber(matched, "credits", 48)
	billingRequireNumberNear(matched, "costUsd", costUSD, 1e-9)
	billingRequireNumber(matched, "quantity", 32)
	billingRequireString(matched, "unit", "characters")
	billingRequireBool(matched, "itemized", true)
	billingRequireNil(matched, "adjustmentType")
	if _, err := time.Parse(time.RFC3339Nano, billingReadString(matched, "occurredAt")); err != nil {
		billingFailf("receipt occurredAt invalid: %v", err)
	}
	if _, err := time.Parse(time.RFC3339Nano, billingReadString(matched, "enqueuedAt")); err != nil {
		billingFailf("receipt enqueuedAt invalid: %v", err)
	}
	return matched
}

func billingTestTTSUsageOutageAndFlush(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	billingTTSSeedCredits(ctx, s, 10000)
	rowID := bson.NewObjectID()
	occurredAt := time.Now().UTC().Add(-16 * time.Minute).Truncate(time.Millisecond)
	billingInsertOne(ctx, s, billingTTSPendingCollection, billingTTSPendingRow(rowID, "entry-tts-outage", occurredAt, false))
	phase := &billingPhase{}
	phase.Set(1)
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Method != http.MethodPost || request.Path != "/v1/events/ingest" {
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
		}
		if phase.Get() == 1 {
			return billingHTTPResponse{Status: 503, Body: map[string]any{"error": "polar_unavailable"}}
		}
		var payload struct {
			Events []json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			return billingHTTPResponse{Status: 400, Body: map[string]any{"error": "bad json"}}
		}
		return billingHTTPResponse{Body: map[string]any{"inserted": len(payload.Events), "duplicates": 0}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(),
		"POLARSH_OAT":          "billing-tts-oat",
	}
	first := billingRunOnce(ctx, s, env)
	billingRequire(first.ExitCode == 1, "outage run exit = %d", first.ExitCode)
	listPriceLog, ok := billingFindLog(first.Stderr, "OpenRouter never reported this voice line; using the list price")
	billingRequire(ok, "list price log missing from stderr: %s", first.Stderr)
	billingRequireString(listPriceLog, "channelID", billingTTSChannel)
	billingRequireString(listPriceLog, "entryId", "entry-tts-outage")
	billingRequireString(listPriceLog, "generationId", "gen-entry-tts-outage")
	billingRequireNumberNear(listPriceLog, "costUsd", 0.00041, 1e-9)
	billingRequireString(listPriceLog, "reason", "OpenRouter API key is not configured")
	outageLog, ok := billingFindLog(first.Stderr, "Polar unavailable; the voice usage waits in the durable queue")
	billingRequire(ok, "outage log missing from stderr: %s", first.Stderr)
	billingRequireString(outageLog, "channelID", billingTTSChannel)
	billingRequireString(outageLog, "entryId", "entry-tts-outage")
	billingRequireNumber(outageLog, "attempts", 1)
	billingRequireString(outageLog, "error", "Polar API error 503")

	row, ok := billingFindOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID})
	billingRequire(ok, "durable queued row disappeared")
	billingRequireNumber(row, "attempts", 1)
	billingRequireBool(row, "queued", true)
	billingRequireString(row, "lastError", "Polar API error 503")
	billingRequireTimeNear(billingRequireDate(row, "nextAttemptAt"), time.Now().UTC().Add(60*time.Second), 8*time.Second, "outage nextAttemptAt")

	queuedEvents := billingRedisList(ctx, s, billingTTSEventQueue)
	billingRequire(len(queuedEvents) == 1, "durable event queue length = %d, want 1", len(queuedEvents))
	queuedEvent := billingJSONMap([]byte(queuedEvents[0]))
	billingRequireString(queuedEvent, "name", "ai_usage")
	billingRequireString(queuedEvent, "customerId", billingTTSCustomer)
	billingRequireString(queuedEvent, "externalId", "entry-tts-outage")
	queuedMeta := billingChild(queuedEvent, "metadata")
	billingRequireNumberNear(queuedMeta, "cost", 0.00041, 1e-9)
	billingRequireNumberNear(billingChild(queuedMeta, "_cost"), "amount", 0.041, 1e-9)
	billingRequireNumber(queuedMeta, "credits", 48)
	billingRequireString(queuedMeta, "reason", "tts_fish")
	billingRequireNumber(queuedMeta, "characters", 32)
	billingTTSRequireCredits(ctx, s, 48, 9952)
	marker, err := s.Redis.Get(ctx, billingTTSMarkerKey("entry-tts-outage")).Result()
	billingNoErr(err, "read tts local debit marker")
	billingRequire(marker == "1", "tts local debit marker = %q", marker)
	receiptCount, err := s.Redis.LLen(ctx, billingTTSReceiptQueue).Result()
	billingNoErr(err, "read receipt queue after outage")
	billingRequire(receiptCount == 1, "outage receipts = %d, want 1", receiptCount)
	billingTTSAssertReceipt(ctx, s, "entry-tts-outage", "request-entry-tts-outage", "speech-entry-tts-outage", 0.00041)

	requests := server.Requests()
	billingRequire(len(requests) == 1, "outage Polar requests = %d, want 1", len(requests))
	billingRequire(requests[0].Header.Get("Authorization") == "Bearer billing-tts-oat", "Polar auth = %q", requests[0].Header.Get("Authorization"))
	firstBody := requests[0].Body
	event := billingTTSAssertWireEventBody(firstBody)
	billingTTSAssertCostEvent(event, billingTTSCustomer, "entry-tts-outage", 0.00041, 0.041, 48)
	metadata := billingChild(event, "metadata")
	billingRequireString(metadata, "entry_id", "entry-tts-outage")
	billingRequireString(metadata, "request_id", "request-entry-tts-outage")
	billingRequireString(metadata, "entry_kind", "usage")
	billingRequireString(metadata, "category", "tts")
	billingRequireString(metadata, "operation", "synthesize")
	billingRequireString(metadata, "usage_source", "chat")
	billingRequireString(metadata, "provider", "fish")
	// Parked voice rows keep the model only in their receipt details; the
	// Polar event keeps its voice shape without a model field.
	billingRequireAbsent(metadata, "model")
	billingRequireString(metadata, "channel_id", billingTTSChannel)
	billingRequireNumber(metadata, "quantity", 32)
	billingRequireString(metadata, "unit", "characters")
	billingRequireString(metadata, "resource_type", "speech")
	billingRequireString(metadata, "resource_id", "speech-entry-tts-outage")
	billingRequireNumber(metadata, "characters", 32)
	billingRequireNumber(metadata, "schema_version", 1)
	billingRequireString(metadata, "pricing_version", "legacy-polar-math-v1")
	lockExists, err := s.Redis.Exists(ctx, billingTTSIngestLock).Result()
	billingNoErr(err, "check ingest lock after outage")
	billingRequire(lockExists == 0, "ingest lock was not released after outage")

	// Polar recovers and the same fixed-cost event is flushed without a second lookup or debit.
	phase.Set(2)
	billingUpdateOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID}, bson.M{"$set": bson.M{
		"nextAttemptAt": time.Now().UTC().Add(-time.Second),
	}})
	second := billingRunOK(ctx, s, env)
	billingRequire(second.ExitCode == 0, "flush run exit = %d", second.ExitCode)
	if _, ok := billingFindOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID}); ok {
		billingFailf("flushed pending row was not removed")
	}
	requests = server.Requests()
	billingRequire(len(requests) == 2, "flush Polar requests = %d, want 2", len(requests))
	billingRequire(bytes.Equal(requests[0].Body, requests[1].Body), "flush resent a different Polar body")
	billingTTSRequireCredits(ctx, s, 48, 9952)
	marker, err = s.Redis.Get(ctx, billingTTSMarkerKey("entry-tts-outage")).Result()
	billingNoErr(err, "read marker after flush")
	billingRequire(marker == "1", "marker after flush = %q", marker)
	receiptCount, err = s.Redis.LLen(ctx, billingTTSReceiptQueue).Result()
	billingNoErr(err, "read receipt queue after flush")
	billingRequire(receiptCount == 1, "flush queued duplicate receipts: %d", receiptCount)
	eventQueueLength, err := s.Redis.LLen(ctx, billingTTSEventQueue).Result()
	billingNoErr(err, "read event queue after flush")
	billingRequire(eventQueueLength == 0, "event queue after flush = %d", eventQueueLength)
	lockExists, err = s.Redis.Exists(ctx, billingTTSIngestLock).Result()
	billingNoErr(err, "check ingest lock after flush")
	billingRequire(lockExists == 0, "ingest lock was not released after flush")
	flushLog := billingRequireLog(second.Stdout, "Voice usage sent with provider cost")
	billingRequireNumber(flushLog, "count", 1)
	billingRequireNumber(flushLog, "fromProvider", 0)
	billingRequireMetric(ctx, s, "worker", "tts_usage.batch_lines", "ok")
}

func billingTestTTSUsageQueuedFlush(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	billingTTSSeedCredits(ctx, s, 10000)
	rowID := bson.NewObjectID()
	occurredAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	billingInsertOne(ctx, s, billingTTSPendingCollection, billingTTSPendingRow(rowID, "entry-tts-queued", occurredAt, true))
	queuedRaw := `{"name":"ai_usage","customerId":"` + billingTTSCustomer + `","externalId":"entry-tts-queued","metadata":{"credits":48,"cost":0.00008,"_cost":{"amount":0.008,"currency":"usd"},"currency":"usd","reason":"tts_fish","characters":32}}`
	billingNoErr(s.Redis.RPush(ctx, billingTTSEventQueue, queuedRaw).Err(), "seed queued polar event")
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Method != http.MethodPost || request.Path != "/v1/events/ingest" {
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
		}
		var payload struct {
			Events []json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			return billingHTTPResponse{Status: 400, Body: map[string]any{"error": "bad json"}}
		}
		return billingHTTPResponse{Body: map[string]any{"inserted": len(payload.Events), "duplicates": 0}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(),
		"POLARSH_OAT":          "billing-tts-oat",
	}
	res := billingRunOK(ctx, s, env)
	billingRequire(res.ExitCode == 0, "queued flush exit = %d", res.ExitCode)
	if _, ok := billingFindOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID}); ok {
		billingFailf("queued pending row was not removed")
	}
	requests := server.Requests()
	billingRequire(len(requests) == 1, "queued flush requests = %d, want 1", len(requests))
	billingRequire(requests[0].Header.Get("Authorization") == "Bearer billing-tts-oat", "queued flush auth = %q", requests[0].Header.Get("Authorization"))
	event := billingTTSAssertWireEventBody(requests[0].Body)
	billingTTSAssertCostEvent(event, billingTTSCustomer, "entry-tts-queued", 0.00008, 0.008, 48)
	eventQueueLength, err := s.Redis.LLen(ctx, billingTTSEventQueue).Result()
	billingNoErr(err, "read event queue after queued flush")
	billingRequire(eventQueueLength == 0, "event queue after queued flush = %d", eventQueueLength)
	billingTTSRequireCredits(ctx, s, 0, 10000)
	if exists, err := s.Redis.Exists(ctx, billingTTSMarkerKey("entry-tts-queued")).Result(); err != nil || exists != 0 {
		billingFailf("queued flush applied a local debit (exists=%d err=%v)", exists, err)
	}
	receiptCount, err := s.Redis.LLen(ctx, billingTTSReceiptQueue).Result()
	billingNoErr(err, "read receipt queue after queued flush")
	billingRequire(receiptCount == 0, "queued flush queued %d receipts", receiptCount)
	backlog := billingRequireMetric(ctx, s, "worker", "tts_usage.backlog_lines", "ok")
	billingRequire(backlog.Sum == 1, "queued flush health backlog = %v, want 1", backlog.Sum)
	queuedMetric := billingRequireMetric(ctx, s, "worker", "tts_usage.queued_lines", "ok")
	billingRequire(queuedMetric.Sum == 1, "queued flush health queued = %v, want 1", queuedMetric.Sum)
	oldest := billingRequireMetric(ctx, s, "worker", "tts_usage.oldest_age_ms", "ok")
	billingRequire(oldest.Sum > 0, "queued flush health oldest_age_ms = %v", oldest.Sum)
	batchMetric := billingRequireMetric(ctx, s, "worker", "tts_usage.batch_lines", "ok")
	billingRequire(batchMetric.Sum == 1, "queued flush batch metric = %v, want 1", batchMetric.Sum)
}

func billingTestTTSUsageQueuedEmptyAck(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	billingTTSSeedCredits(ctx, s, 10000)
	rowID := bson.NewObjectID()
	occurredAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	billingInsertOne(ctx, s, billingTTSPendingCollection, billingTTSPendingRow(rowID, "entry-tts-empty-ack", occurredAt, true))
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "empty ack must not call Polar"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(),
		"POLARSH_OAT":          "billing-tts-oat",
	}
	billingRunOK(ctx, s, env)
	if _, ok := billingFindOne(ctx, s, billingTTSPendingCollection, bson.M{"_id": rowID}); ok {
		billingFailf("empty queued ack did not remove pending row")
	}
	billingRequire(len(server.Requests()) == 0, "empty queued ack called Polar %d times", len(server.Requests()))
	billingTTSRequireCredits(ctx, s, 0, 10000)
	receiptCount, err := s.Redis.LLen(ctx, billingTTSReceiptQueue).Result()
	billingNoErr(err, "read receipt queue after empty ack")
	billingRequire(receiptCount == 0, "empty queued ack queued %d receipts", receiptCount)
}
