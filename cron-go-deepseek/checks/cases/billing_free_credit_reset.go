package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	billingFreeDefaultLock = "worker:free-credit-reset:lock"
	billingFreeQueueKey    = "cron:ai-usage-receipts:queue"
)

func init() {
	lab.Register("free-credit-reset", billingGuard(billingTestFreeCreditReset))
}

func billingFreeAddUTCMonths(anchor time.Time, months int) time.Time {
	anchor = anchor.UTC()
	targetMonth := int(anchor.Month()) - 1 + months
	year := anchor.Year() + targetMonth/12
	monthIndex := targetMonth % 12
	if monthIndex < 0 {
		monthIndex += 12
		year--
	}
	month := time.Month(monthIndex + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	day := anchor.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
}

func billingFreeResolvePeriod(anchor, now time.Time) (time.Time, time.Time) {
	anchor = anchor.UTC().Truncate(time.Millisecond)
	now = now.UTC().Truncate(time.Millisecond)
	if anchor.After(now) {
		return time.Time{}, time.Time{}
	}
	monthOffset := (now.Year()-anchor.Year())*12 + int(now.Month()) - int(anchor.Month())
	start := billingFreeAddUTCMonths(anchor, monthOffset)
	if start.After(now) {
		monthOffset--
		start = billingFreeAddUTCMonths(anchor, monthOffset)
	}
	return start, billingFreeAddUTCMonths(anchor, monthOffset+1)
}

func billingFreeExternalID(userID string, periodStart time.Time) string {
	return "free-credit-reset-" + userID + "-" + periodStart.UTC().Format("2006-01-02")
}

func billingFreeCacheKeys(channelID string) []string {
	return []string{
		"twitch:" + channelID + ":ai:credits",
		"twitch:" + channelID + ":ai:exhaust",
		channelID + ":ai:exhaust",
	}
}

func billingFreeSeedCache(ctx context.Context, s *lab.Suite, channelID, marker string) {
	for _, key := range billingFreeCacheKeys(channelID) {
		billingNoErr(s.Redis.Set(ctx, key, marker, 10*time.Minute).Err(), "seed cache key %s", key)
	}
}

func billingFreeRequireCachePresent(ctx context.Context, s *lab.Suite, channelID, marker string) {
	for _, key := range billingFreeCacheKeys(channelID) {
		value, err := s.Redis.Get(ctx, key).Result()
		billingNoErr(err, "read cache key %s", key)
		billingRequire(value == marker, "cache key %s = %q, want %q", key, value, marker)
	}
}

func billingFreeRequireCacheDeleted(ctx context.Context, s *lab.Suite, channelID string) {
	for _, key := range billingFreeCacheKeys(channelID) {
		exists, err := s.Redis.Exists(ctx, key).Result()
		billingNoErr(err, "check cache key %s", key)
		billingRequire(exists == 0, "cache key %s was not cleared", key)
	}
}

func billingFreeStateResponse(customerID, externalID string, consumed, credited float64, native bool) map[string]any {
	subscriptions := []any{}
	if native {
		subscriptions = []any{map[string]any{
			"id": "sub-native-free", "product_id": billingFreeProductID,
			"status": "active", "current_period_start": time.Now().UTC().AddDate(0, 0, -5).Format(time.RFC3339),
			"current_period_end": time.Now().UTC().AddDate(0, 0, 25).Format(time.RFC3339),
		}}
	}
	return map[string]any{
		"id": customerID, "external_id": externalID, "deleted_at": nil,
		"active_meters": []any{map[string]any{
			"meter_id": billingAICreditsMeterID, "consumed_units": consumed,
			"credited_units": credited, "limit": 25000,
			"modified_at": billingISO(time.Now().UTC()),
		}},
		"active_subscriptions": subscriptions,
	}
}

func billingFreeSeedUser(ctx context.Context, s *lab.Suite, idHex, tier, customer string, createdAt time.Time, accounts bson.A, reset bson.M) bson.ObjectID {
	id, err := bson.ObjectIDFromHex(idHex)
	billingNoErr(err, "parse free reset user id %s", idHex)
	document := bson.M{
		"_id": id, "name": "Utilisateur " + idHex + " 語", "email": idHex + "@example.invalid",
		"plan_tier": tier, "polar_sh_customer_id": customer, "created_at": createdAt,
		"accounts": accounts,
	}
	if reset != nil {
		document["free_credit_reset"] = reset
	}
	billingInsertOne(ctx, s, "users", document)
	return id
}

func billingTestFreeCreditReset(ctx context.Context, s *lab.Suite) {
	billingTestFreeCreditResetConfig(ctx, s)
	billingTestFreeCreditResetScan(ctx, s)
	billingTestFreeCreditResetLockContention(ctx, s)
}

func billingTestFreeCreditResetConfig(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "disabled worker must not call Polar"}}
	})
	defer server.Close()
	now := time.Now().UTC()
	anchor := now.Add(-45 * 24 * time.Hour).Truncate(time.Millisecond)
	periodStart, _ := billingFreeResolvePeriod(anchor, now)
	priorStart, priorEnd := billingFreeResolvePeriod(anchor, periodStart.Add(-time.Millisecond))
	id := billingFreeSeedUser(ctx, s, "630000000000000000000001", "free", "billing-config-customer", anchor,
		bson.A{bson.M{"type": "twitch", "id": "900001", "name": "config_channel"}},
		bson.M{
			"periodStart": priorStart, "periodEnd": priorEnd, "status": "completed",
			"credits": int64(0), "externalId": billingFreeExternalID("630000000000000000000001", priorStart),
			"updatedAt": priorEnd, "completedAt": priorEnd,
		})
	disabled := billingRunOK(ctx, s, map[string]string{
		"FREE_CREDIT_RESET_ENABLED": "false",
		"POLARSH_API_BASE_URL":      server.URL(),
		"POLARSH_OAT":               "billing-reset-oat",
	})
	var disabledPayload map[string]any
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(disabled.Stdout)), &disabledPayload), "parse disabled output")
	billingRequireString(disabledPayload, "worker", "free_credit_reset")
	billingRequireBool(disabledPayload, "enabled", false)
	billingRequireString(disabledPayload, "message", "Free credit reset worker disabled; FREE_CREDIT_RESET_ENABLED=false")
	billingRequire(len(server.Requests()) == 0, "disabled worker made Polar requests: %d", len(server.Requests()))
	unchanged, ok := billingFindOne(ctx, s, "users", bson.M{"_id": id})
	billingRequire(ok, "disabled fixture user missing")
	resetRecord := billingChild(unchanged, "free_credit_reset")
	billingRequireString(resetRecord, "status", "completed")
	lockExists, err := s.Redis.Exists(ctx, billingFreeDefaultLock).Result()
	billingNoErr(err, "check disabled lock")
	billingRequire(lockExists == 0, "disabled worker acquired lock")

	dry := billingRunDryRun(ctx, s, nil)
	var dryPayload map[string]any
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(dry.Stdout)), &dryPayload), "parse default dry-run output")
	billingRequireString(dryPayload, "worker", "free_credit_reset")
	billingRequireString(dryPayload, "message", "Dry run mode - resolved configuration")
	dryConfig := billingChild(dryPayload, "config")
	billingRequireNumber(dryConfig, "intervalMs", 3600000)
	billingRequireNumber(dryConfig, "batchSize", 100)
	billingRequireString(dryConfig, "lockKey", billingFreeDefaultLock)
	billingRequireNumber(dryConfig, "lockTtlSeconds", 1800)
	billingRequireBool(dryConfig, "runOnStart", true)
	billingRequireBool(dryConfig, "runOnce", true)

	custom := billingRunDryRun(ctx, s, map[string]string{
		"FREE_CREDIT_RESET_ENABLED":          "FALSE",
		"FREE_CREDIT_RESET_INTERVAL_MS":      "10",
		"FREE_CREDIT_RESET_BATCH_SIZE":       "5000",
		"FREE_CREDIT_RESET_LOCK_KEY":         "worker:billing-free-reset:lock",
		"FREE_CREDIT_RESET_LOCK_TTL_SECONDS": "10",
		"FREE_CREDIT_RESET_RUN_ON_START":     "false",
	})
	dryPayload = nil
	billingNoErr(json.Unmarshal([]byte(strings.TrimSpace(custom.Stdout)), &dryPayload), "parse custom dry-run output")
	dryConfig = billingChild(dryPayload, "config")
	billingRequireNumber(dryConfig, "intervalMs", 60000)
	billingRequireNumber(dryConfig, "batchSize", 1000)
	billingRequireString(dryConfig, "lockKey", "worker:billing-free-reset:lock")
	billingRequireNumber(dryConfig, "lockTtlSeconds", 60)
	billingRequireBool(dryConfig, "runOnStart", false)
	billingRequireBool(dryConfig, "runOnce", true)
	billingRequire(len(server.Requests()) == 0, "dry-run called Polar")

	invalid := billingRunOnce(ctx, s, map[string]string{
		"FREE_CREDIT_RESET_INTERVAL_MS": "not-an-integer",
		"POLARSH_API_BASE_URL":          server.URL(),
		"POLARSH_OAT":                   "billing-reset-oat",
	})
	billingRequire(invalid.ExitCode == 1, "invalid free reset config exit = %d", invalid.ExitCode)
	billingRequire(strings.Contains(invalid.Stderr, "must be an integer number of milliseconds"), "invalid config stderr = %q", invalid.Stderr)
	billingRequire(len(server.Requests()) == 0, "invalid config called Polar")
}

func billingTestFreeCreditResetScan(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	anchor := now.Add(-45 * 24 * time.Hour)
	periodStart, periodEnd := billingFreeResolvePeriod(anchor, now)
	priorStart, priorEnd := billingFreeResolvePeriod(anchor, periodStart.Add(-time.Millisecond))
	settleAnchor := now.Add(-30 * time.Second)
	settlePeriodStart, _ := billingFreeResolvePeriod(settleAnchor, now)
	settlePriorStart, settlePriorEnd := billingFreeResolvePeriod(settleAnchor, settlePeriodStart.Add(-time.Millisecond))

	twitchAccount := func(channelID, name string) bson.A {
		return bson.A{bson.M{"type": "twitch", "id": channelID, "name": name, "actived": true}}
	}
	priorRecord := func(idHex string, start, end time.Time) bson.M {
		return bson.M{
			"periodStart": start, "periodEnd": end, "status": "completed",
			"credits": int64(0), "externalId": billingFreeExternalID(idHex, start),
			"updatedAt": end, "completedAt": end,
		}
	}

	const (
		baselineID      = "640000000000000000000001"
		pendingID       = "640000000000000000000002"
		pendingIngestID = "640000000000000000000003"
		stateFailID     = "640000000000000000000004"
		dueID           = "640000000000000000000005"
		zeroID          = "640000000000000000000006"
		nativeID        = "640000000000000000000007"
		settleID        = "640000000000000000000008"
		noTwitchID      = "640000000000000000000009"
		paidID          = "64000000000000000000000a"
		emptyCustomerID = "64000000000000000000000b"

		baselineChannel      = "910101"
		pendingChannel       = "910102"
		pendingIngestChannel = "910103"
		stateFailChannel     = "910104"
		dueChannel           = "chaîne-reset-語-😀"
		zeroChannel          = "910106"
		nativeChannel        = "910107"
		settleChannel        = "910108"
		paidChannel          = "910110"
		emptyCustomerChannel = "910111"

		baselineCustomer      = "billing-reset-customer-baseline"
		pendingCustomer       = "billing-reset-customer-pending"
		pendingIngestCustomer = "billing-reset-customer-pending-ingest"
		stateFailCustomer     = "billing-reset-customer-state-fail"
		dueCustomer           = "billing-reset-customer-due"
		zeroCustomer          = "billing-reset-customer-zero"
		nativeCustomer        = "billing-reset-customer-native"
		settleCustomer        = "billing-reset-customer-settle"
		paidCustomer          = "billing-reset-customer-paid"
		emptyCustomer         = ""
	)

	billingFreeSeedUser(ctx, s, baselineID, "free", baselineCustomer, anchor, twitchAccount(baselineChannel, "baseline"), nil)
	billingFreeSeedUser(ctx, s, pendingID, "free", pendingCustomer, anchor, twitchAccount(pendingChannel, "pending"), bson.M{
		"periodStart": periodStart, "periodEnd": periodEnd, "status": "pending",
		"credits": int64(700), "externalId": billingFreeExternalID(pendingID, periodStart),
		"updatedAt": now, "completedAt": nil,
	})
	billingFreeSeedUser(ctx, s, pendingIngestID, "free", pendingIngestCustomer, anchor, twitchAccount(pendingIngestChannel, "pending_ingest"), priorRecord(pendingIngestID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, stateFailID, "free", stateFailCustomer, anchor, twitchAccount(stateFailChannel, "state_fail"), priorRecord(stateFailID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, dueID, "free", dueCustomer, anchor, twitchAccount(dueChannel, "due_utf8"), priorRecord(dueID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, zeroID, "free", zeroCustomer, anchor, twitchAccount(zeroChannel, "zero"), priorRecord(zeroID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, nativeID, "free", nativeCustomer, anchor, twitchAccount(nativeChannel, "native"), priorRecord(nativeID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, settleID, "free", settleCustomer, settleAnchor, twitchAccount(settleChannel, "settle"), priorRecord(settleID, settlePriorStart, settlePriorEnd))
	billingFreeSeedUser(ctx, s, noTwitchID, "free", "billing-reset-customer-no-twitch", anchor,
		bson.A{bson.M{"type": "kick", "id": "910109", "name": "kick_only"}},
		priorRecord(noTwitchID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, paidID, "premium", paidCustomer, anchor, twitchAccount(paidChannel, "paid"), priorRecord(paidID, priorStart, priorEnd))
	billingFreeSeedUser(ctx, s, emptyCustomerID, "free", emptyCustomer, anchor, twitchAccount(emptyCustomerChannel, "empty_customer"), priorRecord(emptyCustomerID, priorStart, priorEnd))

	// Cache markers prove which grants cleared the exact three credit keys.
	markers := map[string]string{
		baselineChannel:      "keep-baseline",
		pendingChannel:       "clear-pending",
		pendingIngestChannel: "clear-pending-ingest",
		stateFailChannel:     "clear-state-fail",
		dueChannel:           "clear-due",
		zeroChannel:          "keep-zero",
		nativeChannel:        "keep-native",
		settleChannel:        "keep-settle",
		paidChannel:          "keep-paid",
		emptyCustomerChannel: "keep-empty",
	}
	for channelID, marker := range markers {
		billingFreeSeedCache(ctx, s, channelID, marker)
	}

	priorEventTime := priorStart.Add(priorEnd.Sub(priorStart) / 2).Truncate(time.Millisecond)
	currentEventTime := now.Add(-10 * time.Minute).Truncate(time.Millisecond)
	dueEvents := map[string]any{
		"items": []any{
			map[string]any{
				"id": "evt-due-current", "name": "ai_usage", "source": "user",
				"customer_id": dueCustomer, "timestamp": billingISO(currentEventTime),
				"metadata": map[string]any{
					"credits": 500.0, "entry_kind": "usage", "category": "tts",
					"operation": "synthesize", "usage_source": "chat", "provider": "fish",
				},
			},
			map[string]any{
				"id": "evt-due-prior", "name": "ai_usage", "source": "user",
				"customer_id": dueCustomer, "timestamp": billingISO(priorEventTime),
				"metadata": map[string]any{
					"credits": 3000.0, "entry_kind": "usage", "category": "tts",
					"operation": "synthesize", "usage_source": "chat", "provider": "fish",
				},
			},
		},
		"pagination": map[string]any{"total_count": 2, "max_page": 1},
	}
	emptyEvents := map[string]any{
		"items": []any{}, "pagination": map[string]any{"total_count": 0, "max_page": 0},
	}

	phase := &billingPhase{}
	phase.Set(1)
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Header.Get("Authorization") != "Bearer billing-reset-oat" {
			return billingHTTPResponse{Status: 401, Body: map[string]any{"error": "bad auth"}}
		}
		switch {
		case request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/v1/customers/") && strings.HasSuffix(request.Path, "/state"):
			rest := strings.TrimPrefix(request.Path, "/v1/customers/")
			customerID := strings.TrimSuffix(rest, "/state")
			switch customerID {
			case pendingIngestCustomer:
				return billingHTTPResponse{Body: billingFreeStateResponse(customerID, pendingIngestID, 1200, 0, false)}
			case stateFailCustomer:
				if phase.Get() == 1 {
					return billingHTTPResponse{Status: 503, Body: map[string]any{"error": "polar_unavailable"}}
				}
				return billingHTTPResponse{Body: billingFreeStateResponse(customerID, stateFailID, 1500, 0, false)}
			case dueCustomer:
				return billingHTTPResponse{Body: billingFreeStateResponse(customerID, dueID, 3500, 0, false)}
			case zeroCustomer:
				return billingHTTPResponse{Body: billingFreeStateResponse(customerID, zeroID, 0, 0, false)}
			case nativeCustomer:
				return billingHTTPResponse{Body: billingFreeStateResponse(customerID, nativeID, 1000, 0, true)}
			default:
				return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected state customer", "customerId": customerID}}
			}
		case request.Method == http.MethodGet && (request.Path == "/v1/events/" || request.Path == "/v1/events"):
			customerID := request.Query.Get("customer_id")
			switch customerID {
			case dueCustomer:
				return billingHTTPResponse{Body: dueEvents}
			case pendingIngestCustomer, stateFailCustomer:
				return billingHTTPResponse{Body: emptyEvents}
			default:
				return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "unexpected events customer", "customerId": customerID}}
			}
		case request.Method == http.MethodPost && request.Path == "/v1/events/ingest":
			var body struct {
				Events []struct {
					CustomerID string `json:"customer_id"`
				} `json:"events"`
			}
			if err := json.Unmarshal(request.Body, &body); err != nil {
				return billingHTTPResponse{Status: 400, Body: map[string]any{"error": "bad json"}}
			}
			customerID := ""
			if len(body.Events) > 0 {
				customerID = body.Events[0].CustomerID
			}
			if phase.Get() == 1 && customerID == pendingIngestCustomer {
				return billingHTTPResponse{Body: map[string]any{"inserted": 0, "duplicates": 0}}
			}
			return billingHTTPResponse{Body: map[string]any{"inserted": 1, "duplicates": 0}}
		default:
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "method": request.Method, "path": request.Path}}
		}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL":          server.URL(),
		"POLARSH_OAT":                   "billing-reset-oat",
		"FREE_CREDIT_RESET_BATCH_SIZE":  "2",
		"FREE_CREDIT_RESET_INTERVAL_MS": "60000",
	}

	run1 := billingRunOK(ctx, s, env)
	scan1 := billingRequireLog(run1.Stdout, "Free credit reset scan completed")
	billingRequireNumber(scan1, "examined", 9)
	billingRequireNumber(scan1, "initialized", 1)
	billingRequireNumber(scan1, "granted", 2)
	billingRequireNumber(scan1, "zero", 2)
	billingRequireNumber(scan1, "skipped", 2)
	billingRequireNumber(scan1, "failed", 2)
	billingRequireLog(run1.Stderr, "Failed to process free credit reset account")
	billingRequireLog(run1.Stderr, "Polar credit reset failed; pending grant will retry")

	baselineDoc := billingFreeUserDoc(ctx, s, baselineID)
	baselineReset := billingChild(baselineDoc, "free_credit_reset")
	billingRequireString(baselineReset, "status", "initialized")
	billingRequireNumber(baselineReset, "credits", 0)
	billingRequireString(baselineReset, "externalId", billingFreeExternalID(baselineID, periodStart))
	billingRequireSameTime(billingRequireDate(baselineReset, "periodStart"), periodStart, "baseline periodStart")
	billingRequireSameTime(billingRequireDate(baselineReset, "periodEnd"), periodEnd, "baseline periodEnd")
	billingRequireNil(baselineReset, "completedAt")
	billingRequirePresentDate(baselineReset, "updatedAt")
	billingRequirePresentDate(baselineDoc, "updated_at")

	pendingDoc := billingFreeUserDoc(ctx, s, pendingID)
	pendingReset := billingChild(pendingDoc, "free_credit_reset")
	billingRequireString(pendingReset, "status", "completed")
	billingRequireNumber(pendingReset, "credits", 700)
	billingRequireString(pendingReset, "externalId", billingFreeExternalID(pendingID, periodStart))
	billingRequirePresentDate(pendingReset, "completedAt")

	pendingIngestDoc := billingFreeUserDoc(ctx, s, pendingIngestID)
	pendingIngestReset := billingChild(pendingIngestDoc, "free_credit_reset")
	billingRequireString(pendingIngestReset, "status", "pending")
	billingRequireNumber(pendingIngestReset, "credits", 1200)
	billingRequireString(pendingIngestReset, "externalId", billingFreeExternalID(pendingIngestID, periodStart))
	billingRequireSameTime(billingRequireDate(pendingIngestReset, "periodStart"), periodStart, "pending ingest periodStart")
	billingRequireNil(pendingIngestReset, "completedAt")

	stateFailDoc := billingFreeUserDoc(ctx, s, stateFailID)
	stateFailReset := billingChild(stateFailDoc, "free_credit_reset")
	billingRequireString(stateFailReset, "status", "completed")
	billingRequireString(stateFailReset, "externalId", billingFreeExternalID(stateFailID, priorStart))
	billingRequireSameTime(billingRequireDate(stateFailReset, "periodStart"), priorStart, "state fail prior periodStart")

	dueDoc := billingFreeUserDoc(ctx, s, dueID)
	dueReset := billingChild(dueDoc, "free_credit_reset")
	billingRequireString(dueReset, "status", "completed")
	billingRequireNumber(dueReset, "credits", 3000)
	billingRequireString(dueReset, "externalId", billingFreeExternalID(dueID, periodStart))
	billingRequirePresentDate(dueReset, "completedAt")

	zeroDoc := billingFreeUserDoc(ctx, s, zeroID)
	zeroReset := billingChild(zeroDoc, "free_credit_reset")
	billingRequireString(zeroReset, "status", "completed")
	billingRequireNumber(zeroReset, "credits", 0)
	billingRequireString(zeroReset, "externalId", billingFreeExternalID(zeroID, periodStart))

	nativeDoc := billingFreeUserDoc(ctx, s, nativeID)
	nativeReset := billingChild(nativeDoc, "free_credit_reset")
	billingRequireString(nativeReset, "status", "completed")
	billingRequireNumber(nativeReset, "credits", 0)
	billingRequireString(nativeReset, "externalId", billingFreeExternalID(nativeID, periodStart))

	settleDoc := billingFreeUserDoc(ctx, s, settleID)
	settleReset := billingChild(settleDoc, "free_credit_reset")
	billingRequireString(settleReset, "status", "completed")
	billingRequireString(settleReset, "externalId", billingFreeExternalID(settleID, settlePriorStart))
	billingRequireSameTime(billingRequireDate(settleReset, "periodStart"), settlePriorStart, "settle period unchanged")

	noTwitchDoc := billingFreeUserDoc(ctx, s, noTwitchID)
	billingRequireString(billingChild(noTwitchDoc, "free_credit_reset"), "externalId", billingFreeExternalID(noTwitchID, priorStart))
	paidDoc := billingFreeUserDoc(ctx, s, paidID)
	billingRequireString(billingChild(paidDoc, "free_credit_reset"), "externalId", billingFreeExternalID(paidID, priorStart))
	emptyDoc := billingFreeUserDoc(ctx, s, emptyCustomerID)
	billingRequireString(billingChild(emptyDoc, "free_credit_reset"), "externalId", billingFreeExternalID(emptyCustomerID, priorStart))

	billingFreeRequireCacheDeleted(ctx, s, pendingChannel)
	billingFreeRequireCacheDeleted(ctx, s, dueChannel)
	for channelID, marker := range map[string]string{
		pendingIngestChannel: markers[pendingIngestChannel],
		stateFailChannel:     markers[stateFailChannel],
		baselineChannel:      markers[baselineChannel],
		zeroChannel:          markers[zeroChannel],
		nativeChannel:        markers[nativeChannel],
		settleChannel:        markers[settleChannel],
		paidChannel:          markers[paidChannel],
		emptyCustomerChannel: markers[emptyCustomerChannel],
	} {
		billingFreeRequireCachePresent(ctx, s, channelID, marker)
	}

	run1Requests := server.Requests()
	stateCounts1 := map[string]int{}
	eventCounts1 := map[string]int{}
	ingestBodies1 := map[string][]byte{}
	for _, request := range run1Requests {
		billingRequire(request.Header.Get("Authorization") == "Bearer billing-reset-oat", "auth header = %q", request.Header.Get("Authorization"))
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.Path, "/state"):
			customerID := strings.TrimSuffix(strings.TrimPrefix(request.Path, "/v1/customers/"), "/state")
			stateCounts1[customerID]++
		case request.Method == http.MethodGet && request.Path == "/v1/events/":
			customerID := request.Query.Get("customer_id")
			eventCounts1[customerID]++
			if customerID == dueCustomer {
				billingRequire(request.Query.Get("name") == "ai_usage", "events name = %q", request.Query.Get("name"))
				billingRequire(request.Query.Get("source") == "user", "events source = %q", request.Query.Get("source"))
				billingRequire(request.Query.Get("sorting") == "-timestamp", "events sorting = %q", request.Query.Get("sorting"))
				billingRequire(request.Query.Get("limit") == "100", "events limit = %q", request.Query.Get("limit"))
				billingRequire(request.Query.Get("page") == "1", "events page = %q", request.Query.Get("page"))
				billingRequire(request.Query.Get("start_timestamp") == billingISO(priorStart.Add(-time.Millisecond)), "events start_timestamp = %q", request.Query.Get("start_timestamp"))
				billingRequire(request.Query.Get("end_timestamp") != "", "events end_timestamp missing")
			}
		case request.Method == http.MethodPost && request.Path == "/v1/events/ingest":
			body := billingJSONMap(request.Body)
			events := billingSlice(body["events"])
			billingRequire(len(events) == 1, "ingest body events = %#v", events)
			eventMap := billingAsMap(events[0])
			customerID, _ := eventMap["customer_id"].(string)
			billingRequire(customerID != "", "ingest event missing customer_id: %#v", eventMap)
			ingestBodies1[customerID] = request.Body
		default:
			billingFailf("unexpected Polar request %s %s", request.Method, request.Path)
		}
	}
	billingRequire(stateCounts1[baselineCustomer] == 0, "baseline performed state read")
	billingRequire(stateCounts1[pendingCustomer] == 0, "pending grant performed state read")
	billingRequire(stateCounts1[settleCustomer] == 0, "settle-wait account performed state read")
	billingRequire(stateCounts1["billing-reset-customer-no-twitch"] == 0, "missing-twitch account performed state read")
	billingRequire(stateCounts1[paidCustomer] == 0, "paid account performed state read")
	billingRequire(stateCounts1[emptyCustomer] == 0, "empty-customer account performed state read")
	billingRequire(stateCounts1[pendingIngestCustomer] == 1, "pendingIngest state reads = %d", stateCounts1[pendingIngestCustomer])
	billingRequire(stateCounts1[stateFailCustomer] == 1, "stateFail state reads = %d", stateCounts1[stateFailCustomer])
	billingRequire(stateCounts1[dueCustomer] == 1, "due state reads = %d", stateCounts1[dueCustomer])
	billingRequire(stateCounts1[zeroCustomer] == 1, "zero state reads = %d", stateCounts1[zeroCustomer])
	billingRequire(stateCounts1[nativeCustomer] == 1, "native state reads = %d", stateCounts1[nativeCustomer])
	billingRequire(eventCounts1[dueCustomer] == 1, "due event reads = %d", eventCounts1[dueCustomer])
	billingRequire(eventCounts1[pendingIngestCustomer] == 1, "pendingIngest event reads = %d", eventCounts1[pendingIngestCustomer])
	billingRequire(eventCounts1[zeroCustomer] == 0, "zero account read events")
	billingRequire(eventCounts1[nativeCustomer] == 0, "native account read events")
	billingRequire(eventCounts1[pendingCustomer] == 0, "pending grant read events")
	billingRequire(len(ingestBodies1) == 3, "run1 ingest customers = %d, want 3", len(ingestBodies1))
	billingFreeAssertGrantBody(ingestBodies1[pendingCustomer], pendingCustomer, billingFreeExternalID(pendingID, periodStart), 700)
	billingFreeAssertGrantBody(ingestBodies1[dueCustomer], dueCustomer, billingFreeExternalID(dueID, periodStart), 3000)
	billingFreeAssertGrantBody(ingestBodies1[pendingIngestCustomer], pendingIngestCustomer, billingFreeExternalID(pendingIngestID, periodStart), 1200)
	billingRequire(len(ingestBodies1[stateFailCustomer]) == 0, "failed state read still granted")

	billingFreeAssertReceipt(ctx, s, billingFreeExternalID(dueID, periodStart), dueChannel, dueCustomer, 3000, dueChannel)
	billingFreeAssertReceipt(ctx, s, billingFreeExternalID(pendingID, periodStart), pendingChannel, pendingCustomer, 700, pendingChannel)
	receiptCount, err := s.Redis.LLen(ctx, billingFreeQueueKey).Result()
	billingNoErr(err, "read receipt queue after run1")
	billingRequire(receiptCount == 2, "run1 receipts = %d, want 2", receiptCount)

	// Second run clears the deferred state failure and resumes the pending ingest grant with its fixed key.
	phase.Set(2)
	run2 := billingRunOK(ctx, s, env)
	scan2 := billingRequireLog(run2.Stdout, "Free credit reset scan completed")
	billingRequireNumber(scan2, "examined", 9)
	billingRequireNumber(scan2, "initialized", 0)
	billingRequireNumber(scan2, "granted", 2)
	billingRequireNumber(scan2, "zero", 0)
	billingRequireNumber(scan2, "skipped", 7)
	billingRequireNumber(scan2, "failed", 0)

	run2Requests := server.Requests()[len(run1Requests):]
	stateCounts2 := map[string]int{}
	eventCounts2 := map[string]int{}
	ingestBodies2 := map[string][]byte{}
	for _, request := range run2Requests {
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.Path, "/state"):
			customerID := strings.TrimSuffix(strings.TrimPrefix(request.Path, "/v1/customers/"), "/state")
			stateCounts2[customerID]++
		case request.Method == http.MethodGet && request.Path == "/v1/events/":
			eventCounts2[request.Query.Get("customer_id")]++
		case request.Method == http.MethodPost && request.Path == "/v1/events/ingest":
			body := billingJSONMap(request.Body)
			events := billingSlice(body["events"])
			billingRequire(len(events) == 1, "run2 ingest body events = %#v", events)
			eventMap := billingAsMap(events[0])
			customerID, _ := eventMap["customer_id"].(string)
			ingestBodies2[customerID] = request.Body
		default:
			billingFailf("unexpected run2 Polar request %s %s", request.Method, request.Path)
		}
	}
	billingRequire(len(run2Requests) == 4, "run2 Polar requests = %d, want 4", len(run2Requests))
	billingRequire(stateCounts2[stateFailCustomer] == 1, "run2 stateFail state reads = %d", stateCounts2[stateFailCustomer])
	billingRequire(stateCounts2[pendingIngestCustomer] == 0, "pending grant reread Polar state")
	billingRequire(eventCounts2[pendingIngestCustomer] == 0, "pending grant reread Polar events")
	billingRequire(eventCounts2[stateFailCustomer] == 1, "run2 stateFail event reads = %d", eventCounts2[stateFailCustomer])
	billingRequire(len(ingestBodies2) == 2, "run2 ingest customers = %d, want 2", len(ingestBodies2))
	billingRequire(bytes.Equal(ingestBodies1[pendingIngestCustomer], ingestBodies2[pendingIngestCustomer]), "pending grant retry body changed")
	billingFreeAssertGrantBody(ingestBodies2[pendingIngestCustomer], pendingIngestCustomer, billingFreeExternalID(pendingIngestID, periodStart), 1200)
	billingFreeAssertGrantBody(ingestBodies2[stateFailCustomer], stateFailCustomer, billingFreeExternalID(stateFailID, periodStart), 1500)

	pendingIngestDoc = billingFreeUserDoc(ctx, s, pendingIngestID)
	pendingIngestReset = billingChild(pendingIngestDoc, "free_credit_reset")
	billingRequireString(pendingIngestReset, "status", "completed")
	billingRequireNumber(pendingIngestReset, "credits", 1200)
	billingRequireString(pendingIngestReset, "externalId", billingFreeExternalID(pendingIngestID, periodStart))
	stateFailDoc = billingFreeUserDoc(ctx, s, stateFailID)
	stateFailReset = billingChild(stateFailDoc, "free_credit_reset")
	billingRequireString(stateFailReset, "status", "completed")
	billingRequireNumber(stateFailReset, "credits", 1500)
	billingRequireString(stateFailReset, "externalId", billingFreeExternalID(stateFailID, periodStart))
	billingFreeRequireCacheDeleted(ctx, s, pendingIngestChannel)
	billingFreeRequireCacheDeleted(ctx, s, stateFailChannel)
	billingFreeAssertReceipt(ctx, s, billingFreeExternalID(pendingIngestID, periodStart), pendingIngestChannel, pendingIngestCustomer, 1200, pendingIngestChannel)
	billingFreeAssertReceipt(ctx, s, billingFreeExternalID(stateFailID, periodStart), stateFailChannel, stateFailCustomer, 1500, stateFailChannel)
	receiptCount, err = s.Redis.LLen(ctx, billingFreeQueueKey).Result()
	billingNoErr(err, "read receipt queue after run2")
	billingRequire(receiptCount == 4, "run2 receipts = %d, want 4", receiptCount)

	// Third run is inert: every eligible account is already in its current period.
	phase.Set(3)
	beforeRun3 := len(server.Requests())
	run3 := billingRunOK(ctx, s, env)
	scan3 := billingRequireLog(run3.Stdout, "Free credit reset scan completed")
	billingRequireNumber(scan3, "examined", 9)
	billingRequireNumber(scan3, "initialized", 0)
	billingRequireNumber(scan3, "granted", 0)
	billingRequireNumber(scan3, "zero", 0)
	billingRequireNumber(scan3, "skipped", 9)
	billingRequireNumber(scan3, "failed", 0)
	billingRequire(len(server.Requests()) == beforeRun3, "inert run3 made %d Polar requests", len(server.Requests())-beforeRun3)
	receiptCount, err = s.Redis.LLen(ctx, billingFreeQueueKey).Result()
	billingNoErr(err, "read receipt queue after run3")
	billingRequire(receiptCount == 4, "run3 receipts = %d, want 4", receiptCount)
	billingFreeRequireCachePresent(ctx, s, baselineChannel, markers[baselineChannel])
	billingFreeRequireCachePresent(ctx, s, zeroChannel, markers[zeroChannel])
	billingFreeRequireCachePresent(ctx, s, nativeChannel, markers[nativeChannel])
	billingFreeRequireCachePresent(ctx, s, settleChannel, markers[settleChannel])
	billingRequireMetric(ctx, s, "worker", "free_credit_reset.batch_users", "ok")
}

func billingFreeUserDoc(ctx context.Context, s *lab.Suite, idHex string) bson.M {
	id, err := bson.ObjectIDFromHex(idHex)
	billingNoErr(err, "parse user id %s", idHex)
	doc, ok := billingFindOne(ctx, s, "users", bson.M{"_id": id})
	billingRequire(ok, "user %s missing", idHex)
	return doc
}

func billingFreeAssertGrantBody(body []byte, customerID, externalID string, credits float64) {
	billingRequire(len(body) > 0, "missing ingest body for customer %s", customerID)
	payload := billingJSONMap(body)
	events := billingSlice(payload["events"])
	billingRequire(len(events) == 1, "grant body events = %#v", events)
	event := billingAsMap(events[0])
	billingRequireString(event, "name", "ai_usage")
	billingRequireString(event, "customer_id", customerID)
	billingRequireString(event, "external_id", externalID)
	metadata := billingChild(event, "metadata")
	billingRequireNumber(metadata, "credits", -credits)
	billingRequireNumber(metadata, "cost", 0)
	if _, hasCost := metadata["_cost"]; hasCost {
		billingFailf("fixed credit grant must not include _cost: %#v", metadata)
	}
	billingRequireString(metadata, "currency", "usd")
	billingRequireString(metadata, "reason", "free_monthly_credit_reset")
	billingRequireString(metadata, "source", "free_credit_reset_worker")
	billingRequireString(metadata, "adminLogin", "free-credit-reset-worker")
	billingRequireString(metadata, "entry_kind", "adjustment")
	billingRequireString(metadata, "category", "credit_adjustment")
	billingRequireString(metadata, "operation", "grant")
	billingRequireString(metadata, "usage_source", "free_credit_reset_worker")
	billingRequireString(metadata, "provider", "polar")
	billingRequireString(metadata, "entry_id", externalID)
	billingRequireString(metadata, "request_id", externalID)
	billingRequireNumber(metadata, "schema_version", 1)
	billingRequireString(metadata, "pricing_version", "legacy-polar-math-v1")
	billingRequire(strings.Contains(string(body), externalID), "grant body lost external id bytes")
	if _, hasChannel := metadata["channel_id"]; hasChannel {
		billingFailf("credit grant metadata must not include channel_id: %#v", metadata)
	}
}

func billingFreeAssertReceipt(ctx context.Context, s *lab.Suite, externalID, channelID, customerID string, credits float64, rawChannel string) {
	items := billingRedisList(ctx, s, billingFreeQueueKey)
	var matched map[string]any
	var matchedRaw string
	for _, raw := range items {
		candidate := billingJSONMap([]byte(raw))
		if id, _ := candidate["id"].(string); id == externalID {
			matched = candidate
			matchedRaw = raw
			break
		}
	}
	billingRequire(matched != nil, "receipt %s missing from %#v", externalID, items)
	billingRequireString(matched, "channelID", channelID)
	billingRequireString(matched, "customerId", customerID)
	billingRequireString(matched, "requestId", externalID)
	billingRequireString(matched, "entryKind", "adjustment")
	billingRequireString(matched, "category", "credit_adjustment")
	billingRequireString(matched, "operation", "grant")
	billingRequireString(matched, "source", "free_credit_reset_worker")
	billingRequireString(matched, "adjustmentType", "monthly_reset")
	billingRequireString(matched, "provider", "polar")
	billingRequireNumber(matched, "credits", -credits)
	billingRequireBool(matched, "itemized", true)
	billingRequireAbsent(matched, "costUsd")
	billingRequire(strings.Contains(matchedRaw, rawChannel), "receipt raw JSON lost UTF-8 channel %q: %s", rawChannel, matchedRaw)
	if _, parseErr := time.Parse(time.RFC3339Nano, billingReadString(matched, "occurredAt")); parseErr != nil {
		billingFailf("receipt occurredAt invalid: %v", parseErr)
	}
	if _, parseErr := time.Parse(time.RFC3339Nano, billingReadString(matched, "enqueuedAt")); parseErr != nil {
		billingFailf("receipt enqueuedAt invalid: %v", parseErr)
	}
}

func billingReadString(doc map[string]any, key string) string {
	value, _ := doc[key].(string)
	return value
}

func billingTestFreeCreditResetLockContention(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	anchor := now.Add(-45 * 24 * time.Hour)
	periodStart, _ := billingFreeResolvePeriod(anchor, now)
	priorStart, priorEnd := billingFreeResolvePeriod(anchor, periodStart.Add(-time.Millisecond))
	const idHex = "6400000000000000000000c1"
	id := billingFreeSeedUser(ctx, s, idHex, "free", "billing-contended-reset-customer", anchor,
		bson.A{bson.M{"type": "twitch", "id": "910201", "name": "contended_reset"}},
		bson.M{
			"periodStart": priorStart, "periodEnd": priorEnd, "status": "completed",
			"credits": int64(0), "externalId": billingFreeExternalID(idHex, priorStart),
			"updatedAt": priorEnd, "completedAt": priorEnd,
		})
	billingFreeSeedCache(ctx, s, "910201", "keep-contended")
	const lockKey = "worker:billing-free-reset:contended"
	billingNoErr(s.Redis.Set(ctx, lockKey, "other-lock-owner", 60*time.Second).Err(), "seed contended free reset lock")
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "contended reset must not call Polar"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL":       server.URL(),
		"POLARSH_OAT":                "billing-reset-oat",
		"FREE_CREDIT_RESET_LOCK_KEY": lockKey,
	}
	res := billingRunOK(ctx, s, env)
	billingRequire(len(server.Requests()) == 0, "contended reset made Polar requests: %d", len(server.Requests()))
	owner, err := s.Redis.Get(ctx, lockKey).Result()
	billingNoErr(err, "read contended free reset lock")
	billingRequire(owner == "other-lock-owner", "contended free reset lock changed to %q", owner)
	doc, ok := billingFindOne(ctx, s, "users", bson.M{"_id": id})
	billingRequire(ok, "contended reset user missing")
	billingRequireString(billingChild(doc, "free_credit_reset"), "externalId", billingFreeExternalID(idHex, priorStart))
	billingFreeRequireCachePresent(ctx, s, "910201", "keep-contended")
	if _, found := billingFindLog(res.Stdout, "Free credit reset scan completed"); found {
		billingFailf("contended reset logged a scan completion")
	}
	billingRequireMetric(ctx, s, "worker", "free_credit_reset.batch_users", "idle")
}
