package main

// Complementary IN-PROCESS checks for the growth-commercial worker. These are
// not CLI child invocations and do not call lab.Register. They exercise the
// configured private growth URL path with the real growthcommercial.Run,
// growth.New(env) and the shared disposable Suite Mongo/Redis, while the HTTP
// transport is a strictly fake Doer that makes no live contact. The existing
// black-box dry-run/inert/credential cases remain unchanged in
// stream_growth_cases.go and run before these checks.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/jobs/growthcommercial"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	streamGrowthInProcessOwnerHex       = "64b7f0c2a1b2c3d4e5f60718"
	streamGrowthInProcessCustomerID     = "3f0e2c1a-0000-4000-8000-000000000001"
	streamGrowthInProcessChannelID      = "533538623"
	streamGrowthInProcessSubscriptionID = "sub_inprocess_premium"
	streamGrowthInProcessPremiumProduct = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	streamGrowthInProcessPackProduct    = "45c32959-3fa2-41a6-855c-bbeafcf9ce3c"
)

func streamGrowthInProcessCommercial(ctx context.Context, s *lab.Suite) error {
	streamGrowthRememberInProcessSecrets(s)
	if err := streamGrowthInProcessCommercialStrictURL(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessCommercialSuccess(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessCommercialRetry503(ctx, s); err != nil {
		return err
	}
	if err := streamGrowthInProcessCommercialReject409(ctx, s); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, "in-process growth-commercial")
}

func streamGrowthInProcessCommercialStrictURL(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-commercial strict URL"
	if err := streamGrowthResetCommercialStorage(ctx, s); err != nil {
		return err
	}
	clock := newStreamGrowthFakeClock(streamGrowthInProcessBaseTime)
	doer := newStreamGrowthFakeDoer()
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", map[string]string{
		"GROWTH_URL":          "http://127.0.0.1:3212",
		"GROWTH_BUSINESS_KEY": streamGrowthInProcessBusinessKey,
		"GROWTH_HMAC_KEY":     streamGrowthInProcessHMACKey,
	}, clock, doer)
	err := growthcommercial.Run(ctx, env)
	if err := streamGrowthRequireStartupRejected(err, "invalid growth commercial credentials", label); err != nil {
		return err
	}
	if _, err := streamGrowthRequireHTTPCalls(doer, 0, label); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthCommercialStateCollection, bson.M{}, 0, label+" state"); err != nil {
		return err
	}
	return streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, label+" health")
}

func streamGrowthInProcessCommercialVars() map[string]string {
	return map[string]string{
		"GROWTH_URL":          streamGrowthInProcessURL,
		"GROWTH_BUSINESS_KEY": streamGrowthInProcessBusinessKey,
		"GROWTH_HMAC_KEY":     streamGrowthInProcessHMACKey,
	}
}

func streamGrowthSeedCommercialOwner(ctx context.Context, s *lab.Suite, label string) error {
	ownerID, err := bson.ObjectIDFromHex(streamGrowthInProcessOwnerHex)
	if err != nil {
		return fmt.Errorf("%s: owner ObjectID: %w", label, err)
	}
	return streamInsert(ctx, s, streamUsersCollection, bson.M{
		"_id":                  ownerID,
		"polar_sh_customer_id": streamGrowthInProcessCustomerID,
		"plan_tier":            "premium",
		"accounts": bson.A{bson.M{
			"type":         "twitch",
			"id":           streamGrowthInProcessChannelID,
			"account_role": "owner",
		}},
	}, label+" seed commercial owner")
}

func streamGrowthInsertCommercialPolarRow(
	ctx context.Context,
	s *lab.Suite,
	base time.Time,
	offsetSeconds, sequence int64,
	eventType, eventKey string,
	payload bson.M,
	label string,
) (string, error) {
	oid, hexID, err := streamGrowthObjectIDAt(base, offsetSeconds, sequence)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	if err := streamInsert(ctx, s, streamDomainEventsCollection, bson.M{
		"_id":         oid,
		"topic":       "domain",
		"source":      "polar-webhook",
		"type":        eventType,
		"eventKey":    eventKey,
		"occurredAt":  base.Add(time.Duration(offsetSeconds) * time.Second),
		"ownerUserId": streamGrowthInProcessOwnerHex,
		"subject": bson.M{
			"provider": "polar",
			"kind":     "customer",
			"id":       streamGrowthInProcessCustomerID,
		},
		"payload": payload,
	}, label+" polar journal"); err != nil {
		return "", err
	}
	return hexID, nil
}

func streamGrowthInsertCommercialUsageRow(
	ctx context.Context,
	s *lab.Suite,
	base time.Time,
	offsetSeconds, sequence int64,
	fields bson.M,
	label string,
) (string, error) {
	oid, hexID, err := streamGrowthObjectIDAt(base, offsetSeconds, sequence)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	document := bson.M{
		"_id":        oid,
		"channelID":  streamGrowthInProcessChannelID,
		"customerId": streamGrowthInProcessCustomerID,
		"occurredAt": base.Add(time.Duration(offsetSeconds) * time.Second),
	}
	for key, value := range fields {
		document[key] = value
	}
	if err := streamInsert(ctx, s, "ai_usage_receipts", document, label+" usage receipt"); err != nil {
		return "", err
	}
	return hexID, nil
}

func streamGrowthRequireCommercialEventIdentity(event map[string]any, label string) (string, string, error) {
	eventID, err := streamGrowthRequireHexField(event, "event_id", 32, label)
	if err != nil {
		return "", "", err
	}
	creatorRef, err := streamGrowthRequireHexField(event, "creator_ref", 64, label)
	if err != nil {
		return "", "", err
	}
	return eventID, creatorRef, nil
}

func streamGrowthRequireNoCommercialPrivateValues(body, label string) error {
	privateValues := []string{
		streamGrowthInProcessCustomerID,
		streamGrowthInProcessChannelID,
		streamGrowthInProcessOwnerHex,
		streamGrowthInProcessSubscriptionID,
		"ord_inprocess_sub",
		"ord_inprocess_pack",
		"entry_tts_inprocess",
		"entry_ai_inprocess",
		"entry_grant_inprocess",
	}
	for _, value := range privateValues {
		if strings.Contains(body, value) {
			return fmt.Errorf("%s: commercial wire body leaked private value %q", label, value)
		}
	}
	privateKeys := []string{"customerId", "channelID", "ownerUserId", "subscriptionId", "entryId", "orderId"}
	for _, key := range privateKeys {
		if strings.Contains(body, `"`+key+`"`) {
			return fmt.Errorf("%s: commercial wire body contains private key %q", label, key)
		}
	}
	return nil
}

func streamGrowthRequireCommercialCleanState(
	ctx context.Context,
	s *lab.Suite,
	source, wantCursor string,
	base time.Time,
	wantAccepted, wantRejected int64,
	label string,
) error {
	doc, err := streamRequireFound(ctx, s, streamGrowthCommercialStateCollection, bson.M{"_id": source}, label+" state")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(doc, "cursor", wantCursor, label+" cursor"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(doc["cutoff_at"], base, label+" cutoff_at"); err != nil {
		return err
	}
	if err := streamRequireIntField(doc, "failures", 0, label+" failures"); err != nil {
		return err
	}
	if err := streamRequireBoolField(doc, "halted", false, label+" halted"); err != nil {
		return err
	}
	if err := streamRequireNilField(doc, "last_error", label+" last_error"); err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(doc, wantAccepted, label+" accepted", "totals", "accepted"); err != nil {
		return err
	}
	return streamGrowthRequireCounter(doc, wantRejected, label+" rejected", "totals", "rejected")
}

func streamGrowthInProcessCommercialSuccess(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-commercial success"
	if err := streamGrowthResetCommercialStorage(ctx, s); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	passNow := base.Add(streamGrowthInProcessClockJump)
	if err := streamGrowthSeedCommercialOwner(ctx, s, label); err != nil {
		return err
	}

	periodEnd := base.Add(30 * 24 * time.Hour)
	if _, err := streamGrowthInsertCommercialPolarRow(ctx, s, base, 10, 1,
		"billing.order.paid", "polar-webhook:billing.order.paid:wh_inprocess_sub", bson.M{
			"customerId":     streamGrowthInProcessCustomerID,
			"paid":           true,
			"productId":      streamGrowthInProcessPremiumProduct,
			"totalAmount":    int64(900),
			"currency":       "USD",
			"orderId":        "ord_inprocess_sub",
			"subscriptionId": streamGrowthInProcessSubscriptionID,
			"cadence":        "monthly",
			"periodEnd":      periodEnd,
		}, label+" subscription paid"); err != nil {
		return err
	}
	if _, err := streamGrowthInsertCommercialPolarRow(ctx, s, base, 20, 1,
		"billing.subscription.updated", "polar-webhook:billing.subscription.updated:wh_inprocess_state", bson.M{
			"customerId":        streamGrowthInProcessCustomerID,
			"subscriptionId":    streamGrowthInProcessSubscriptionID,
			"productId":         streamGrowthInProcessPremiumProduct,
			"status":            "active",
			"cadence":           "monthly",
			"intervalCount":     int64(1),
			"amount":            int64(900),
			"currency":          "USD",
			"cancelAtPeriodEnd": true,
			"periodEnd":         periodEnd,
		}, label+" subscription state"); err != nil {
		return err
	}
	polarLastID, err := streamGrowthInsertCommercialPolarRow(ctx, s, base, 30, 1,
		"billing.order.paid", "polar-webhook:billing.order.paid:wh_inprocess_pack", bson.M{
			"customerId":  streamGrowthInProcessCustomerID,
			"paid":        true,
			"productId":   streamGrowthInProcessPackProduct,
			"totalAmount": int64(500),
			"currency":    "USD",
			"orderId":     "ord_inprocess_pack",
		}, label+" pack paid")
	if err != nil {
		return err
	}

	if _, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 10, 2, bson.M{
		"entryId":   "entry_tts_inprocess",
		"entryKind": "usage",
		"category":  "tts",
		"operation": "synthesize",
		"source":    "tts_queue",
		"provider":  "fish",
		"model":     "fish-speech-1",
		"credits":   int64(15),
		"costUsd":   0.000123456,
	}, label+" usage tts"); err != nil {
		return err
	}
	if _, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 20, 2, bson.M{
		"entryId":   "entry_ai_inprocess",
		"entryKind": "usage",
		"category":  "ai_chat",
		"operation": "chat",
		"source":    "ai_chat",
		"provider":  "openrouter",
		"model":     "test-model",
		"credits":   int64(27),
	}, label+" usage ai"); err != nil {
		return err
	}
	usageLastID, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 30, 2, bson.M{
		"entryId":        "entry_grant_inprocess",
		"entryKind":      "adjustment",
		"category":       "",
		"operation":      "grant",
		"source":         "polar_grant",
		"adjustmentType": "purchased_pack",
		"credits":        int64(-8000),
	}, label+" grant")
	if err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().
		Push(200, `{"accepted":3,"deduplicated":0}`).
		Push(200, `{"accepted":3,"deduplicated":0}`)
	clock := newStreamGrowthFakeClock(base)
	env, mongoAdapter, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", streamGrowthInProcessCommercialVars(), clock, doer)
	if err := growthcommercial.Run(ctx, env); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if !mongoAdapter.HasCaller("growth-commercial") {
		return fmt.Errorf("%s: worker did not use shared lab Mongo through growth-commercial caller", label)
	}

	calls, err := streamGrowthRequireHTTPCalls(doer, 2, label)
	if err != nil {
		return err
	}
	commercialEndpoint := streamGrowthInProcessURL + streamGrowthInProcessCommercialPath
	for i, call := range calls {
		if err := streamGrowthRequireHTTPCall(call, "POST", commercialEndpoint, streamGrowthInProcessBusinessKey, fmt.Sprintf("%s request %d", label, i)); err != nil {
			return err
		}
		if err := streamGrowthRequireNoCommercialPrivateValues(call.Body, fmt.Sprintf("%s request %d", label, i)); err != nil {
			return err
		}
	}

	polarEvents, err := streamGrowthParseEvents(calls[0].Body)
	if err != nil {
		return fmt.Errorf("%s polar request: %w", label, err)
	}
	if len(polarEvents) != 3 {
		return fmt.Errorf("%s polar events = %d, want 3", label, len(polarEvents))
	}
	polarTypes := []string{"subscription_paid", "subscription_state", "pack_paid"}
	polarIDs := make([]string, len(polarEvents))
	var subscriptionRef string
	for i, event := range polarEvents {
		eventLabel := fmt.Sprintf("%s polar event %d", label, i)
		if err := streamRequireStringField(event, "type", polarTypes[i], eventLabel+" type"); err != nil {
			return err
		}
		eventID, _, err := streamGrowthRequireCommercialEventIdentity(event, eventLabel)
		if err != nil {
			return err
		}
		polarIDs[i] = eventID
		if err := streamRequireStringField(event, "plan", "premium", eventLabel+" plan"); err != nil {
			return err
		}
		if occurred, ok := streamString(event["occurred_at"]); !ok || strings.TrimSpace(occurred) == "" {
			return fmt.Errorf("%s: occurred_at = %#v, want non-empty string", eventLabel, event["occurred_at"])
		}
	}
	if err := streamRequireIntField(polarEvents[0], "amount_cents", 900, label+" subscription_paid amount_cents"); err != nil {
		return err
	}
	if err := streamRequireStringField(polarEvents[0], "cadence", "monthly", label+" subscription_paid cadence"); err != nil {
		return err
	}
	subscriptionRef, err = streamGrowthRequireHexField(polarEvents[0], "subscription_ref", 64, label+" subscription_paid subscription_ref")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(polarEvents[1], "status", "canceling", label+" subscription_state status"); err != nil {
		return err
	}
	if err := streamRequireStringField(polarEvents[1], "cadence", "monthly", label+" subscription_state cadence"); err != nil {
		return err
	}
	if err := streamRequireIntField(polarEvents[1], "amount_cents", 900, label+" subscription_state amount_cents"); err != nil {
		return err
	}
	stateRef, err := streamGrowthRequireHexField(polarEvents[1], "subscription_ref", 64, label+" subscription_state subscription_ref")
	if err != nil {
		return err
	}
	if stateRef != subscriptionRef {
		return fmt.Errorf("%s: subscription_ref changed between paid and state events", label)
	}
	if err := streamRequireIntField(polarEvents[2], "amount_cents", 500, label+" pack_paid amount_cents"); err != nil {
		return err
	}

	usageEvents, err := streamGrowthParseEvents(calls[1].Body)
	if err != nil {
		return fmt.Errorf("%s usage request: %w", label, err)
	}
	if len(usageEvents) != 3 {
		return fmt.Errorf("%s usage events = %d, want 3", label, len(usageEvents))
	}
	usageTypes := []string{"usage", "usage", "grant"}
	usageIDs := make([]string, len(usageEvents))
	for i, event := range usageEvents {
		eventLabel := fmt.Sprintf("%s usage event %d", label, i)
		if err := streamRequireStringField(event, "type", usageTypes[i], eventLabel+" type"); err != nil {
			return err
		}
		eventID, _, err := streamGrowthRequireCommercialEventIdentity(event, eventLabel)
		if err != nil {
			return err
		}
		usageIDs[i] = eventID
		if err := streamRequireStringField(event, "plan", "premium", eventLabel+" plan"); err != nil {
			return err
		}
	}
	if err := streamRequireStringField(usageEvents[0], "feature", "tts", label+" tts feature"); err != nil {
		return err
	}
	if err := streamRequireIntField(usageEvents[0], "credits", 15, label+" tts credits"); err != nil {
		return err
	}
	if err := streamRequireIntField(usageEvents[0], "cost_nanos", 123456, label+" tts cost_nanos"); err != nil {
		return err
	}
	if err := streamRequireStringField(usageEvents[1], "feature", "ai", label+" ai feature"); err != nil {
		return err
	}
	if err := streamRequireIntField(usageEvents[1], "credits", 27, label+" ai credits"); err != nil {
		return err
	}
	if _, exists := usageEvents[1]["cost_nanos"]; exists {
		return fmt.Errorf("%s: ai usage event unexpectedly has cost_nanos = %#v", label, usageEvents[1]["cost_nanos"])
	}
	if err := streamRequireIntField(usageEvents[2], "credits", 8000, label+" grant credits"); err != nil {
		return err
	}
	if err := streamRequireStringField(usageEvents[2], "kind", "pack", label+" grant kind"); err != nil {
		return err
	}
	seenIDs := map[string]bool{}
	for _, id := range append(append([]string(nil), polarIDs...), usageIDs...) {
		if seenIDs[id] {
			return fmt.Errorf("%s: duplicate commercial event_id %q", label, id)
		}
		seenIDs[id] = true
	}

	if err := streamGrowthRequireCommercialCleanState(ctx, s, "polar", polarLastID, base, 3, 0, label+" polar"); err != nil {
		return err
	}
	if err := streamGrowthRequireCommercialCleanState(ctx, s, "usage", usageLastID, base, 3, 0, label+" usage"); err != nil {
		return err
	}
	producerHealth, err := streamRequireFound(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "producer:cron"}, label+" producer health")
	if err != nil {
		return err
	}
	if err := streamRequireTimeEqual(producerHealth["last_seen_at"], passNow, label+" producer last_seen_at"); err != nil {
		return err
	}

	// A second process pass over the same durable cursors must not resend.
	doer2 := newStreamGrowthFakeDoer()
	clock2 := newStreamGrowthFakeClock(base)
	env2, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", streamGrowthInProcessCommercialVars(), clock2, doer2)
	if err := growthcommercial.Run(ctx, env2); err != nil {
		return fmt.Errorf("%s second pass: %w", label, err)
	}
	if _, err := streamGrowthRequireHTTPCalls(doer2, 0, label+" second pass"); err != nil {
		return err
	}
	if err := streamGrowthRequireCommercialCleanState(ctx, s, "polar", polarLastID, base, 3, 0, label+" polar second pass"); err != nil {
		return err
	}
	return streamGrowthRequireCommercialCleanState(ctx, s, "usage", usageLastID, base, 3, 0, label+" usage second pass")
}

func streamGrowthInProcessCommercialRetry503(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-commercial 503"
	if err := streamGrowthResetCommercialStorage(ctx, s); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	if err := streamGrowthSeedCommercialOwner(ctx, s, label); err != nil {
		return err
	}
	receiptID, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 10, 2, bson.M{
		"entryId":   "entry_tts_inprocess",
		"entryKind": "usage",
		"category":  "tts",
		"operation": "synthesize",
		"source":    "tts_queue",
		"provider":  "fish",
		"model":     "fish-speech-1",
		"credits":   int64(15),
		"costUsd":   0.000123456,
	}, label)
	if err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().Push(503, "unavailable")
	clock := newStreamGrowthFakeClock(base)
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", streamGrowthInProcessCommercialVars(), clock, doer)
	err = growthcommercial.Run(ctx, env)
	if err := streamGrowthRequirePassFailed(err, label); err != nil {
		return err
	}
	calls, err := streamGrowthRequireHTTPCalls(doer, 1, label)
	if err != nil {
		return err
	}
	commercialEndpoint := streamGrowthInProcessURL + streamGrowthInProcessCommercialPath
	if err := streamGrowthRequireHTTPCall(calls[0], "POST", commercialEndpoint, streamGrowthInProcessBusinessKey, label+" request"); err != nil {
		return err
	}
	if err := streamGrowthRequireNoCommercialPrivateValues(calls[0].Body, label+" request"); err != nil {
		return err
	}
	failedEvents, err := streamGrowthParseEvents(calls[0].Body)
	if err != nil {
		return fmt.Errorf("%s request: %w", label, err)
	}
	if len(failedEvents) != 1 {
		return fmt.Errorf("%s failed request events = %d, want 1", label, len(failedEvents))
	}
	failedEventID, _, err := streamGrowthRequireCommercialEventIdentity(failedEvents[0], label+" failed event")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(failedEvents[0], "type", "usage", label+" failed event type"); err != nil {
		return err
	}
	if err := streamRequireIntField(failedEvents[0], "credits", 15, label+" failed event credits"); err != nil {
		return err
	}
	failedBody := calls[0].Body

	cutoff := streamGrowthObjectIDHexAt(base, 0, 0)
	usageState, err := streamRequireFound(ctx, s, streamGrowthCommercialStateCollection, bson.M{"_id": "usage"}, label+" failed state")
	if err != nil {
		return err
	}
	if err := streamRequireStringField(usageState, "cursor", cutoff, label+" failed cursor"); err != nil {
		return err
	}
	if err := streamRequireStringField(usageState, "trail", cutoff, label+" failed trail"); err != nil {
		return err
	}
	if err := streamRequireTimeEqual(usageState["cutoff_at"], base, label+" failed cutoff_at"); err != nil {
		return err
	}
	if err := streamRequireIntField(usageState, "failures", 1, label+" failed failures"); err != nil {
		return err
	}
	if err := streamRequireBoolField(usageState, "halted", false, label+" failed halted"); err != nil {
		return err
	}
	if err := streamRequireStringField(usageState, "last_error", "http_503", label+" failed last_error"); err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(usageState, 0, label+" failed accepted", "totals", "accepted"); err != nil {
		return err
	}
	if err := streamGrowthRequireCounter(usageState, 0, label+" failed rejected", "totals", "rejected"); err != nil {
		return err
	}
	polarState, err := streamRequireFound(ctx, s, streamGrowthCommercialStateCollection, bson.M{"_id": "polar"}, label+" failed polar state")
	if err != nil {
		return err
	}
	if err := streamRequireIntField(polarState, "failures", 1, label+" failed polar failures"); err != nil {
		return err
	}
	if err := streamRequireStringField(polarState, "last_error", "http_503", label+" failed polar last_error"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{"_id": "queue:runtime"}, 0, label+" failed queue health"); err != nil {
		return err
	}

	// Restart later with the durable row still queued; success sends the same
	// stable event bytes and clears failures/halted status.
	base2 := base.Add(10 * time.Minute)
	passNow2 := base2.Add(streamGrowthInProcessClockJump)
	doer2 := newStreamGrowthFakeDoer().Push(200, `{"accepted":1,"deduplicated":0}`)
	clock2 := newStreamGrowthFakeClock(base2)
	env2, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", streamGrowthInProcessCommercialVars(), clock2, doer2)
	if err := growthcommercial.Run(ctx, env2); err != nil {
		return fmt.Errorf("%s retry run: %w", label, err)
	}
	calls2, err := streamGrowthRequireHTTPCalls(doer2, 1, label+" retry")
	if err != nil {
		return err
	}
	if err := streamGrowthRequireHTTPCall(calls2[0], "POST", commercialEndpoint, streamGrowthInProcessBusinessKey, label+" retry request"); err != nil {
		return err
	}
	if calls2[0].Body != failedBody {
		return fmt.Errorf("%s retry body differs from failed attempt: got %q, want %q", label, calls2[0].Body, failedBody)
	}
	retryEvents, err := streamGrowthParseEvents(calls2[0].Body)
	if err != nil {
		return fmt.Errorf("%s retry request: %w", label, err)
	}
	if len(retryEvents) != 1 {
		return fmt.Errorf("%s retry events = %d, want 1", label, len(retryEvents))
	}
	retryID, _, err := streamGrowthRequireCommercialEventIdentity(retryEvents[0], label+" retry event")
	if err != nil {
		return err
	}
	if retryID != failedEventID {
		return fmt.Errorf("%s retry event_id = %q, want stable %q", label, retryID, failedEventID)
	}
	if err := streamGrowthRequireCommercialCleanState(ctx, s, "usage", receiptID, base, 1, 0, label+" recovered"); err != nil {
		return err
	}
	recovered, err := streamRequireFound(ctx, s, streamGrowthCommercialStateCollection, bson.M{"_id": "usage"}, label+" recovered state")
	if err != nil {
		return err
	}
	if err := streamRequireTimeEqual(recovered["updated_at"], passNow2, label+" recovered updated_at"); err != nil {
		return err
	}
	return nil
}

func streamGrowthInProcessCommercialReject409(ctx context.Context, s *lab.Suite) error {
	const label = "in-process growth-commercial 409"
	if err := streamGrowthResetCommercialStorage(ctx, s); err != nil {
		return err
	}
	base := streamGrowthInProcessBaseTime
	if err := streamGrowthSeedCommercialOwner(ctx, s, label); err != nil {
		return err
	}
	if _, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 10, 2, bson.M{
		"entryId":   "entry_tts_inprocess",
		"entryKind": "usage",
		"category":  "tts",
		"operation": "synthesize",
		"source":    "tts_queue",
		"provider":  "fish",
		"model":     "fish-speech-1",
		"credits":   int64(15),
		"costUsd":   0.000123456,
	}, label+" tts"); err != nil {
		return err
	}
	secondID, err := streamGrowthInsertCommercialUsageRow(ctx, s, base, 20, 2, bson.M{
		"entryId":   "entry_ai_inprocess",
		"entryKind": "usage",
		"category":  "ai_chat",
		"operation": "chat",
		"source":    "ai_chat",
		"provider":  "openrouter",
		"model":     "test-model",
		"credits":   int64(27),
	}, label+" ai")
	if err != nil {
		return err
	}

	doer := newStreamGrowthFakeDoer().
		Push(409, `{"error":"conflict"}`).
		Push(200, `{"accepted":1,"deduplicated":0}`).
		Push(409, `{"error":"conflict"}`)
	clock := newStreamGrowthFakeClock(base)
	env, _, _ := streamGrowthInProcessSuiteEnv(s, "growth-commercial", "growth_commercial", streamGrowthInProcessCommercialVars(), clock, doer)
	if err := growthcommercial.Run(ctx, env); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	calls, err := streamGrowthRequireHTTPCalls(doer, 3, label)
	if err != nil {
		return err
	}
	commercialEndpoint := streamGrowthInProcessURL + streamGrowthInProcessCommercialPath
	for i, call := range calls {
		if err := streamGrowthRequireHTTPCall(call, "POST", commercialEndpoint, streamGrowthInProcessBusinessKey, fmt.Sprintf("%s request %d", label, i)); err != nil {
			return err
		}
		if err := streamGrowthRequireNoCommercialPrivateValues(call.Body, fmt.Sprintf("%s request %d", label, i)); err != nil {
			return err
		}
	}
	batch, err := streamGrowthParseEvents(calls[0].Body)
	if err != nil {
		return fmt.Errorf("%s initial batch: %w", label, err)
	}
	if len(batch) != 2 {
		return fmt.Errorf("%s initial batch events = %d, want 2", label, len(batch))
	}
	firstEventID, _, err := streamGrowthRequireCommercialEventIdentity(batch[0], label+" batch event 0")
	if err != nil {
		return err
	}
	secondEventID, _, err := streamGrowthRequireCommercialEventIdentity(batch[1], label+" batch event 1")
	if err != nil {
		return err
	}
	left, err := streamGrowthParseEvents(calls[1].Body)
	if err != nil {
		return fmt.Errorf("%s split left: %w", label, err)
	}
	if len(left) != 1 {
		return fmt.Errorf("%s split left events = %d, want 1", label, len(left))
	}
	leftID, _, err := streamGrowthRequireCommercialEventIdentity(left[0], label+" split left event")
	if err != nil {
		return err
	}
	if leftID != firstEventID {
		return fmt.Errorf("%s split left event_id = %q, want %q", label, leftID, firstEventID)
	}
	right, err := streamGrowthParseEvents(calls[2].Body)
	if err != nil {
		return fmt.Errorf("%s split right: %w", label, err)
	}
	if len(right) != 1 {
		return fmt.Errorf("%s split right events = %d, want 1", label, len(right))
	}
	rightID, _, err := streamGrowthRequireCommercialEventIdentity(right[0], label+" split right event")
	if err != nil {
		return err
	}
	if rightID != secondEventID {
		return fmt.Errorf("%s split right event_id = %q, want %q", label, rightID, secondEventID)
	}
	if leftID == rightID {
		return fmt.Errorf("%s split requests repeated event_id %q", label, leftID)
	}
	return streamGrowthRequireCommercialCleanState(ctx, s, "usage", secondID, base, 1, 1, label)
}
