package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("semantic-moderation", defenseTestSemanticModeration)
}

const (
	defenseDecisionCollection = "moderation_decisions"
	defenseSettingsCollection = "channel_moderation_settings"
	defenseVariationJobs      = "moderation_variation_jobs"
	defenseVariationCaches    = "moderation_variation_caches"
)

type defensePolarEvent struct {
	Name       string         `json:"name"`
	CustomerID string         `json:"customer_id"`
	ExternalID string         `json:"external_id"`
	Metadata   map[string]any `json:"metadata"`
}

type defensePolarRequestBody struct {
	Events []defensePolarEvent `json:"events"`
}

type defensePolarRequest struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	Events        []defensePolarEvent
	Status        int
}

type defensePolarMock struct {
	mu             sync.Mutex
	requests       []defensePolarRequest
	outageCustomer string
	failOutage     bool
}

func (m *defensePolarMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body defensePolarRequestBody
	_ = json.Unmarshal(raw, &body)
	m.mu.Lock()
	fail := m.failOutage && m.outageCustomer != ""
	outage := m.outageCustomer
	m.mu.Unlock()

	status := http.StatusOK
	if fail {
		for _, event := range body.Events {
			if event.CustomerID == outage {
				status = http.StatusServiceUnavailable
				break
			}
		}
	}
	if status == http.StatusOK {
		inserted := len(body.Events)
		duplicates := 0
		for _, event := range body.Events {
			if event.CustomerID == outage && len(body.Events) > 1 {
				inserted = 1
				duplicates = len(body.Events) - 1
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]int{"inserted": inserted, "duplicates": duplicates})
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"fixture outage"}`))
	}
	m.mu.Lock()
	m.requests = append(m.requests, defensePolarRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		Authorization: r.Header.Get("Authorization"),
		ContentType:   r.Header.Get("Content-Type"),
		Events:        append([]defensePolarEvent(nil), body.Events...),
		Status:        status,
	})
	m.mu.Unlock()
}

func (m *defensePolarMock) setFailOutage(fail bool) {
	m.mu.Lock()
	m.failOutage = fail
	m.mu.Unlock()
}

func (m *defensePolarMock) snapshot() []defensePolarRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]defensePolarRequest, len(m.requests))
	for index := range m.requests {
		out[index] = m.requests[index]
		out[index].Events = append([]defensePolarEvent(nil), m.requests[index].Events...)
	}
	return out
}

func defenseModerationRule(ruleID, policy string, semanticEnabled bool) bson.M {
	return bson.M{
		"id":                ruleID,
		"type":              "blacklist",
		"enabled":           true,
		"firstOffense":      bson.M{"action": "warn", "timeoutSeconds": int64(60)},
		"secondOffense":     bson.M{"action": "delete", "timeoutSeconds": int64(60)},
		"thirdOffense":      bson.M{"action": "timeout", "timeoutSeconds": int64(60)},
		"reason":            "Message blocked by channel moderation",
		"exemptUserLevel":   int64(7),
		"capsThresholdMode": "count",
		"minCapsCount":      int64(8),
		"maxCapsPercentage": int64(70),
		"minMessageLength":  int64(10),
		"allowlistDomains":  bson.A{},
		"maxEmoteCount":     int64(10),
		"terms":             bson.A{"fuck"},
		"patterns":          bson.A{},
		"semantic": bson.M{
			"enabled":          semanticEnabled,
			"thresholdPercent": float64(85),
			"policy":           policy,
			"examples":         bson.A{},
			"onUncertain":      "allow_and_log",
		},
	}
}

func defenseModerationSettings(channelID, channel string, enabled bool, version int64, ruleID string) bson.M {
	now := time.Now().UTC()
	return bson.M{
		"channelID":            channelID,
		"channel":              channel,
		"enabled":              enabled,
		"spamProtection":       bson.M{"enabled": false, "reviewAllMessages": false},
		"offenseWindowSeconds": int64(3600),
		"rules":                bson.A{defenseModerationRule(ruleID, "Prohibit negative or hostile profanity. Allow praise.", true)},
		"settingsVersion":      version,
		"createdAt":            now,
		"updatedAt":            now,
	}
}

func defenseModerationCharge() bson.M {
	return bson.M{
		"status":     "none",
		"credits":    int64(0),
		"externalID": "",
		"customerID": "",
	}
}

func defenseModerationDecisionDoc(id, channelID, state string, deadline, createdAt time.Time, settingsVersion int64, ruleID, reviewSource string, charge, consequence bson.M) bson.M {
	now := time.Now().UTC()
	if charge == nil {
		charge = defenseModerationCharge()
	}
	if consequence == nil {
		consequence = bson.M{"status": "scheduled"}
	}
	return bson.M{
		"_id":                   id,
		"channelID":             channelID,
		"userID":                "123456789012345678",
		"username":              "Viewer Ñandú 😀",
		"userLogin":             "viewer_login",
		"messageID":             "message-ñ😀-" + id,
		"messageText":           "texto sintético 😀",
		"ruleID":                ruleID,
		"rule":                  defenseModerationRule(ruleID, "Prohibit negative or hostile profanity. Allow praise.", true),
		"settingsVersion":       settingsVersion,
		"matches":               bson.A{},
		"context":               bson.A{},
		"mode":                  "semantic",
		"reviewSource":          reviewSource,
		"state":                 state,
		"verdict":               "violation",
		"status":                "completed",
		"model":                 "respan/span-01-lite",
		"provider":              "openrouter",
		"decisionPolicyVersion": "contextual-v2",
		"scores":                nil,
		"providerRequestID":     "",
		"inputTokens":           int64(0),
		"cost":                  float64(0),
		"latencyMs":             int64(0),
		"charge":                charge,
		"consequence":           consequence,
		"deadline":              deadline.UTC(),
		"createdAt":             createdAt.UTC(),
		"expiresAt":             now.Add(180 * 24 * time.Hour),
	}
}

func defenseModerationJobDoc(id, channelID string, terms []string, state string, deadline, createdAt time.Time) bson.M {
	termsArray := make(bson.A, 0, len(terms))
	for _, term := range terms {
		termsArray = append(termsArray, term)
	}
	return bson.M{
		"_id":            id,
		"channelID":      channelID,
		"terms":          termsArray,
		"state":          state,
		"entries":        bson.A{},
		"error":          "",
		"attempts":       int64(1),
		"createdAt":      createdAt.UTC(),
		"deadline":       deadline.UTC(),
		"expiresAt":      time.Now().UTC().Add(180 * 24 * time.Hour),
		"model":          "meta/muse-spark-1.3-contributor",
		"version":        "spelling-variants-v1",
		"providerUsage":  bson.A{},
		"creditsCharged": int64(0),
	}
}

func defenseModerationFindDecision(ctx context.Context, s *lab.Suite, id string) (bson.M, error) {
	doc, found, err := defenseFindOne(ctx, s.DB.Collection(defenseDecisionCollection), bson.M{"_id": id})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("decision %s not found", id)
	}
	return doc, nil
}

func defenseModerationJob(ctx context.Context, s *lab.Suite, id string) (bson.M, error) {
	doc, found, err := defenseFindOne(ctx, s.DB.Collection(defenseVariationJobs), bson.M{"_id": id})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("variation job %s not found", id)
	}
	return doc, nil
}

// The durable Polar queue stores the same camelCase shape as JSON.stringify of
// the TypeScript EventData (customerId/externalId); only the Polar wire body
// converts those to snake_case. Field-specific diagnostics avoid echoing the
// whole event/map, which the verification report masks.
func defenseModerationAssertEventHeader(event map[string]any, label, wantCustomer, wantExternal string) error {
	if event["name"] != "ai_usage" {
		return fmt.Errorf("%s billing event name = %#v, want %q", label, event["name"], "ai_usage")
	}
	if event["customerId"] != wantCustomer {
		return fmt.Errorf("%s billing event customerId = %#v, want %q", label, event["customerId"], wantCustomer)
	}
	if event["externalId"] != wantExternal {
		return fmt.Errorf("%s billing event externalId = %#v, want %q", label, event["externalId"], wantExternal)
	}
	return nil
}

func defenseModerationAssertStringField(values map[string]any, label, field, want string) error {
	if got := values[field]; got != want {
		return fmt.Errorf("%s %s = %#v, want %q", label, field, got, want)
	}
	return nil
}

func defenseModerationAssertMetadataFields(metadata map[string]any, label string, fields []struct{ field, want string }) error {
	for _, check := range fields {
		if err := defenseModerationAssertStringField(metadata, label, check.field, check.want); err != nil {
			return err
		}
	}
	return nil
}

func defenseModerationAssertCharge(doc bson.M, status string, credits float64, externalID, customerID string) error {
	charge := defenseMap(doc["charge"])
	if charge == nil {
		return fmt.Errorf("decision charge is %#v", doc["charge"])
	}
	if charge["status"] != status {
		return fmt.Errorf("charge.status = %#v, want %q", charge["status"], status)
	}
	gotCredits, ok := defenseNumber(charge["credits"])
	if !ok || gotCredits != credits {
		return fmt.Errorf("charge.credits = %#v, want %v", charge["credits"], credits)
	}
	if externalID != "" && charge["externalID"] != externalID {
		return fmt.Errorf("charge.externalID = %#v, want %q", charge["externalID"], externalID)
	}
	if charge["customerID"] != customerID {
		return fmt.Errorf("charge.customerID = %#v, want %q", charge["customerID"], customerID)
	}
	return nil
}

func defenseModerationAssertDecisionState(doc bson.M, state, verdict, status string) error {
	if doc["state"] != state || doc["verdict"] != verdict || doc["status"] != status {
		return fmt.Errorf("decision state/verdict/status = %v/%v/%v, want %s/%s/%s", doc["state"], doc["verdict"], doc["status"], state, verdict, status)
	}
	return nil
}

func defenseModerationQueuedEvents(ctx context.Context, s *lab.Suite, channelID string) ([]map[string]any, error) {
	raw, err := s.Redis.LRange(ctx, "twitch:"+channelID+":ai:polarshevent", 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("channel queue %q: %w", channelID, err)
	}
	events := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(item), &decoded); err != nil {
			return nil, fmt.Errorf("queued event JSON for %q: %w", channelID, err)
		}
		events = append(events, decoded)
	}
	return events, nil
}

func defenseModerationReceipt(ctx context.Context, s *lab.Suite, externalID string) (map[string]any, error) {
	receiptRaw, err := s.Redis.LRange(ctx, "cron:ai-usage-receipts:queue", 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("receipt queue: %w", err)
	}
	for _, raw := range receiptRaw {
		var item map[string]any
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, fmt.Errorf("receipt JSON: %w", err)
		}
		if item["id"] == externalID {
			return item, nil
		}
	}
	return nil, fmt.Errorf("receipt %q missing from %v", externalID, receiptRaw)
}

func defenseModerationAssertDebited(ctx context.Context, s *lab.Suite, creditsKey, channelID, externalID string, wantBalance, wantUsed float64) error {
	raw, err := s.Redis.Get(ctx, creditsKey).Result()
	if err != nil {
		return fmt.Errorf("credits key %q: %w", creditsKey, err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return fmt.Errorf("credits JSON: %w", err)
	}
	balance, ok := defenseNumber(data["balance"])
	if !ok || balance != wantBalance {
		return fmt.Errorf("credits balance = %#v, want %v", data["balance"], wantBalance)
	}
	used, ok := defenseNumber(data["used"])
	if !ok || used != wantUsed {
		return fmt.Errorf("credits used = %#v, want %v", data["used"], wantUsed)
	}
	if exists, err := s.Redis.Exists(ctx, defenseUsageMarkerKey(channelID, externalID)).Result(); err != nil || exists != 1 {
		return fmt.Errorf("debit marker missing: exists=%d err=%v", exists, err)
	}
	return nil
}

func defenseTestSemanticModeration(ctx context.Context, s *lab.Suite) error {
	dry, err := defenseRunDry(ctx, s, nil, "semantic dry-run")
	if err != nil {
		return err
	}
	if dry.Stdout != "semantic-moderation: dry run\n" {
		return fmt.Errorf("semantic dry-run stdout = %q", dry.Stdout)
	}
	keyCount, err := s.Redis.DBSize(ctx).Result()
	if err != nil {
		return err
	}
	if keyCount != 0 {
		return fmt.Errorf("semantic dry-run touched redis (%d keys)", keyCount)
	}
	collections, err := s.DB.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return err
	}
	if len(collections) != 0 {
		return fmt.Errorf("semantic dry-run touched mongo collections: %v", collections)
	}

	now := time.Now().UTC()
	decisions := s.DB.Collection(defenseDecisionCollection)
	settings := s.DB.Collection(defenseSettingsCollection)
	jobsColl := s.DB.Collection(defenseVariationJobs)
	caches := s.DB.Collection(defenseVariationCaches)
	users := s.DB.Collection("users")

	// --- Maintenance: timeouts, retention, and Polar billing ---
	successChannel := "defense-mod-billing-ñ😀"
	successCustomer := "customer-ñ😀"
	successExternal := "moderation:defense-bill-ñ😀"
	successCharge := bson.M{
		"status":                   "pending",
		"credits":                  int64(1),
		"billableCostUSD":          0.0000063,
		"pricingVersion":           "span-lite-jev-equivalent-v1",
		"usdPerMillionInputTokens": 0.042,
		"externalID":               successExternal,
		"customerID":               successCustomer,
	}
	includedChannel := "defense-mod-included-ñ😀"
	includedCustomer := "customer-included-ñ😀"
	includedExternal := "moderation:defense-included-ñ😀"
	includedCharge := bson.M{
		"status":                   "pending",
		"credits":                  int64(0),
		"billableCostUSD":          0.0,
		"pricingVersion":           "span-lite-jev-equivalent-v1",
		"usdPerMillionInputTokens": 0.042,
		"externalID":               includedExternal,
		"customerID":               includedCustomer,
	}
	oldRetainedID := "defense-old-decision-ñ"
	expiredPendingID := "defense-expired-pending-ñ😀"
	expiredProcessingID := "defense-expired-processing-ñ"
	docs := []any{
		defenseModerationDecisionDoc(expiredPendingID, "defense-mod-expired-a", "pending", now.Add(-10*time.Second), now.Add(-2*time.Hour), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(expiredProcessingID, "defense-mod-expired-b", "processing", now.Add(-5*time.Second), now.Add(-2*time.Hour), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(oldRetainedID, "defense-mod-old", "completed", now.Add(time.Hour), now.Add(-31*24*time.Hour), int64(2), "words", "rule", nil, bson.M{"status": "allowed"}),
		defenseModerationDecisionDoc("defense-billable-ñ😀", successChannel, "completed", now.Add(time.Hour), now.Add(-3*time.Minute), int64(2), "words", "rule", successCharge, bson.M{"status": "executed", "action": "warn"}),
		defenseModerationDecisionDoc("defense-included-ñ😀", includedChannel, "completed", now.Add(time.Hour), now.Add(-150*time.Second), int64(2), "spam", "first_message", includedCharge, bson.M{"status": "executed", "action": "warn"}),
	}
	if _, err := decisions.InsertMany(ctx, docs); err != nil {
		return fmt.Errorf("seed maintenance decisions: %w", err)
	}
	// Give billing docs richer UTF-8 identity and cost fields.
	if _, err := decisions.UpdateOne(ctx, bson.M{"_id": "defense-billable-ñ😀"}, bson.M{"$set": bson.M{
		"userID": "123456789012345678", "username": "Viewer Ñandú 😀", "userLogin": "viewer_login",
		"messageID": "msg-ñ😀", "inputTokens": int64(150), "cost": 0.000005,
		"model": "respan/span-01-lite", "provider": "openrouter",
	}}); err != nil {
		return err
	}
	if _, err := decisions.UpdateOne(ctx, bson.M{"_id": "defense-included-ñ😀"}, bson.M{"$set": bson.M{
		"userID": "123456789012345678", "username": "Viewer Ñandú 😀", "userLogin": "viewer_login",
		"messageID": "msg-included-ñ😀", "inputTokens": int64(120), "cost": 0.000005,
		"model": "openai/gpt-6-luna-decisions", "provider": "openrouter",
	}}); err != nil {
		return err
	}

	// A funded balance lets us observe that billable moderation debits once
	// while an included review (chargeCredits:false) never debits or marks.
	creditSnapshot := `{"available":true,"version":3,"used":0,"balance":5,"status":"available","updatedAt":"2026-01-01T00:00:00.000Z"}`
	successCreditsKey := "twitch:" + successChannel + ":ai:credits"
	includedCreditsKey := "twitch:" + includedChannel + ":ai:credits"
	if err := s.Redis.Set(ctx, successCreditsKey, creditSnapshot, 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, includedCreditsKey, creditSnapshot, 0).Err(); err != nil {
		return err
	}

	polarMock := &defensePolarMock{}
	polarServer := httptest.NewServer(polarMock)
	defer polarServer.Close()
	polarEnv := map[string]string{
		"POLARSH_API_BASE_URL": polarServer.URL,
		"POLARSH_OAT":          "defense-polar-oat",
		"POLARSH_ENVIRONMENT":  "sandbox",
	}
	firstRun, err := defenseRunOK(ctx, s, polarEnv, "semantic maintenance billing")
	if err != nil {
		return err
	}
	if err := defenseRequireStringContains(firstRun.Stdout+firstRun.Stderr, "semantic-moderation: ready", "semantic ready output"); err != nil {
		return err
	}

	for _, id := range []string{expiredPendingID, expiredProcessingID} {
		doc, err := defenseModerationFindDecision(ctx, s, id)
		if err != nil {
			return err
		}
		if err := defenseModerationAssertDecisionState(doc, "completed", "uncertain", "timeout"); err != nil {
			return fmt.Errorf("expired decision %s: %w", id, err)
		}
		consequence := defenseMap(doc["consequence"])
		if consequence == nil || consequence["status"] != "allowed_fallback" {
			return fmt.Errorf("expired decision %s consequence = %#v", id, doc["consequence"])
		}
		if err := defenseModerationAssertCharge(doc, "none", 0, "", ""); err != nil {
			return fmt.Errorf("expired decision %s charge: %w", id, err)
		}
	}
	oldDoc, err := defenseModerationFindDecision(ctx, s, oldRetainedID)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertDecisionState(oldDoc, "completed", "violation", "completed"); err != nil {
		return fmt.Errorf("31-day-old decision changed: %w", err)
	}

	// Moderation billing uses the durable cache mode: events are accepted into
	// the channel queue with charge.status recorded and no live Polar request.
	if requests := polarMock.snapshot(); len(requests) != 0 {
		return fmt.Errorf("moderation cache-mode sends made Polar requests: %#v", requests)
	}
	successDoc, err := defenseModerationFindDecision(ctx, s, "defense-billable-ñ😀")
	if err != nil {
		return err
	}
	if err := defenseModerationAssertCharge(successDoc, "recorded", 1, successExternal, successCustomer); err != nil {
		return fmt.Errorf("successful charge: %w", err)
	}
	successEvents, err := defenseModerationQueuedEvents(ctx, s, successChannel)
	if err != nil {
		return err
	}
	if len(successEvents) != 1 {
		return fmt.Errorf("successful billing queue length = %d, want 1", len(successEvents))
	}
	if err := defenseModerationAssertEventHeader(successEvents[0], "successful", successCustomer, successExternal); err != nil {
		return err
	}
	successMetadata, err := defenseStringMap(successEvents[0]["metadata"], "successful billing metadata")
	if err != nil {
		return err
	}
	if err := defenseModerationAssertMetadataFields(successMetadata, "successful billing metadata", []struct{ field, want string }{
		{"reason", "contextual_moderation"}, {"operation", "contextual_moderation"},
		{"category", "other"}, {"usage_source", "moderation"}, {"provider", "openrouter"},
		{"resource_type", "llm_generation"}, {"resource_id", "msg-ñ😀"},
	}); err != nil {
		return err
	}
	costBonus, ok := defenseNumber(successMetadata["cost"])
	if !ok || !defenseApprox(costBonus, 0.0000063, 1e-12) {
		return fmt.Errorf("moderation metadata cost = %#v, want 0.0000063 USD", successMetadata["cost"])
	}
	creditsValue, ok := defenseNumber(successMetadata["credits"])
	if !ok || creditsValue != 1 {
		return fmt.Errorf("moderation metadata credits = %#v, want 1", successMetadata["credits"])
	}
	costMap := defenseMap(successMetadata["_cost"])
	if costMap == nil {
		return fmt.Errorf("moderation metadata _cost = %#v", successMetadata["_cost"])
	}
	amount, ok := defenseNumber(costMap["amount"])
	if !ok || !defenseApprox(amount, 0.00063, 1e-10) || costMap["currency"] != "usd" {
		return fmt.Errorf("moderation _cost = %#v, want amount 0.00063 cents USD", costMap)
	}
	llm := defenseMap(successMetadata["_llm"])
	if llm == nil {
		return fmt.Errorf("moderation metadata _llm = %#v", successMetadata["_llm"])
	}
	if err := defenseModerationAssertStringField(llm, "moderation _llm", "vendor", "respan"); err != nil {
		return err
	}
	if err := defenseModerationAssertStringField(llm, "moderation _llm", "model", "span-01-lite"); err != nil {
		return err
	}
	if input, _ := defenseNumber(llm["inputTokens"]); input != 150 {
		return fmt.Errorf("moderation _llm inputTokens = %#v, want 150", llm["inputTokens"])
	}
	if output, _ := defenseNumber(llm["outputTokens"]); output != 0 {
		return fmt.Errorf("moderation _llm outputTokens = %#v, want 0", llm["outputTokens"])
	}
	if total, _ := defenseNumber(llm["totalTokens"]); total != 150 {
		return fmt.Errorf("moderation _llm totalTokens = %#v, want 150", llm["totalTokens"])
	}
	// Receipt carries real provider cost separate from billable price and the
	// native UTF-8 actor identity.
	foundReceipt, err := defenseModerationReceipt(ctx, s, successExternal)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertMetadataFields(foundReceipt, "moderation receipt", []struct{ field, want string }{
		{"channelID", successChannel}, {"customerId", successCustomer}, {"actorId", "123456789012345678"},
		{"actorLogin", "viewer_login"}, {"actorName", "Viewer Ñandú 😀"}, {"model", "respan/span-01-lite"},
		{"resourceId", "msg-ñ😀"},
	}); err != nil {
		return err
	}
	if receiptCredits, _ := defenseNumber(foundReceipt["credits"]); receiptCredits != 1 {
		return fmt.Errorf("receipt credits = %#v, want 1", foundReceipt["credits"])
	}
	if receiptCost, _ := defenseNumber(foundReceipt["costUsd"]); !defenseApprox(receiptCost, 0.000005, 1e-12) {
		return fmt.Errorf("receipt costUsd = %#v, want provider cost 0.000005", foundReceipt["costUsd"])
	}
	if err := defenseModerationAssertDebited(ctx, s, successCreditsKey, successChannel, successExternal, 4, 1); err != nil {
		return fmt.Errorf("billable debit: %w", err)
	}

	// Included first-message moderation reports provider cost with
	// chargeCredits:false: credits stay zero in event, receipt, and balance.
	includedDoc, err := defenseModerationFindDecision(ctx, s, "defense-included-ñ😀")
	if err != nil {
		return err
	}
	if err := defenseModerationAssertCharge(includedDoc, "recorded", 0, includedExternal, includedCustomer); err != nil {
		return fmt.Errorf("included charge: %w", err)
	}
	includedEvents, err := defenseModerationQueuedEvents(ctx, s, includedChannel)
	if err != nil {
		return err
	}
	if len(includedEvents) != 1 {
		return fmt.Errorf("included moderation queue length = %d, want 1", len(includedEvents))
	}
	if err := defenseModerationAssertEventHeader(includedEvents[0], "included", includedCustomer, includedExternal); err != nil {
		return err
	}
	includedMetadata, err := defenseStringMap(includedEvents[0]["metadata"], "included billing metadata")
	if err != nil {
		return err
	}
	if err := defenseModerationAssertMetadataFields(includedMetadata, "included billing metadata", []struct{ field, want string }{
		{"reason", "contextual_moderation"}, {"operation", "contextual_moderation"},
		{"category", "other"}, {"usage_source", "moderation"}, {"provider", "openrouter"},
		{"resource_type", "llm_generation"}, {"resource_id", "msg-included-ñ😀"},
	}); err != nil {
		return err
	}
	if includedCost, ok := defenseNumber(includedMetadata["cost"]); !ok || !defenseApprox(includedCost, 0.000005, 1e-12) {
		return fmt.Errorf("included metadata cost = %#v, want provider cost 0.000005 USD", includedMetadata["cost"])
	}
	if includedCredits, ok := defenseNumber(includedMetadata["credits"]); !ok || includedCredits != 0 {
		return fmt.Errorf("included metadata credits = %#v, want 0 (chargeCredits:false)", includedMetadata["credits"])
	}
	includedCostMap := defenseMap(includedMetadata["_cost"])
	if includedCostMap == nil {
		return fmt.Errorf("included metadata _cost = %#v", includedMetadata["_cost"])
	}
	if includedAmount, ok := defenseNumber(includedCostMap["amount"]); !ok || !defenseApprox(includedAmount, 0.0005, 1e-10) || includedCostMap["currency"] != "usd" {
		return fmt.Errorf("included _cost = %#v, want amount 0.0005 cents USD", includedCostMap)
	}
	includedLLM := defenseMap(includedMetadata["_llm"])
	if includedLLM == nil {
		return fmt.Errorf("included metadata _llm = %#v", includedMetadata["_llm"])
	}
	if err := defenseModerationAssertStringField(includedLLM, "included _llm", "vendor", "openai"); err != nil {
		return err
	}
	if err := defenseModerationAssertStringField(includedLLM, "included _llm", "model", "gpt-6-luna-decisions"); err != nil {
		return err
	}
	if input, _ := defenseNumber(includedLLM["inputTokens"]); input != 120 {
		return fmt.Errorf("included _llm inputTokens = %#v, want 120", includedLLM["inputTokens"])
	}
	includedReceipt, err := defenseModerationReceipt(ctx, s, includedExternal)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertMetadataFields(includedReceipt, "included receipt", []struct{ field, want string }{
		{"channelID", includedChannel}, {"customerId", includedCustomer}, {"actorName", "Viewer Ñandú 😀"},
		{"resourceId", "msg-included-ñ😀"}, {"model", "openai/gpt-6-luna-decisions"},
	}); err != nil {
		return err
	}
	if receiptCredits, _ := defenseNumber(includedReceipt["credits"]); receiptCredits != 0 {
		return fmt.Errorf("included receipt credits = %#v, want 0", includedReceipt["credits"])
	}
	if receiptCost, _ := defenseNumber(includedReceipt["costUsd"]); !defenseApprox(receiptCost, 0.000005, 1e-12) {
		return fmt.Errorf("included receipt costUsd = %#v, want provider cost 0.000005", includedReceipt["costUsd"])
	}
	if got, err := s.Redis.Get(ctx, includedCreditsKey).Result(); err != nil || got != creditSnapshot {
		return fmt.Errorf("included moderation debited credits: %q err=%v", got, err)
	}
	if exists, err := s.Redis.Exists(ctx, defenseUsageMarkerKey(includedChannel, includedExternal)).Result(); err != nil || exists != 0 {
		return fmt.Errorf("included moderation wrote debit marker: exists=%d err=%v", exists, err)
	}

	// A charge that cannot be durably queued stays pending with no receipt or
	// debit; once the queue is usable the same identity is accepted and recorded.
	pendingChannel := "defense-mod-pending-ñ😀"
	pendingCustomer := "customer-pending-ñ"
	pendingExternal := "moderation:defense-pending-ñ😀"
	pendingID := "defense-pending-ñ"
	now = time.Now().UTC()
	pendingCharge := bson.M{
		"status":                   "pending",
		"credits":                  int64(1),
		"billableCostUSD":          0.0000063,
		"pricingVersion":           "span-lite-jev-equivalent-v1",
		"usdPerMillionInputTokens": 0.042,
		"externalID":               pendingExternal,
		"customerID":               pendingCustomer,
	}
	pendingDoc := defenseModerationDecisionDoc(pendingID, pendingChannel, "completed", now.Add(time.Hour), now.Add(-time.Minute), int64(2), "words", "rule", pendingCharge, bson.M{"status": "executed", "action": "warn"})
	pendingDoc["userID"] = "123456789012345678"
	pendingDoc["username"] = "Viewer Ñandú 😀"
	pendingDoc["userLogin"] = "viewer_login"
	pendingDoc["messageID"] = "msg-pending-ñ😀"
	pendingDoc["inputTokens"] = int64(150)
	pendingDoc["cost"] = 0.000005
	pendingDoc["model"] = "respan/span-01-lite"
	pendingDoc["provider"] = "openrouter"
	if _, err := decisions.InsertOne(ctx, pendingDoc); err != nil {
		return fmt.Errorf("seed pending queue-failure decision: %w", err)
	}
	pendingCreditsKey := "twitch:" + pendingChannel + ":ai:credits"
	if err := s.Redis.Set(ctx, pendingCreditsKey, creditSnapshot, 0).Err(); err != nil {
		return err
	}
	pendingQueueKey := "twitch:" + pendingChannel + ":ai:polarshevent"
	if err := s.Redis.HSet(ctx, pendingQueueKey, "invalid", "type-ñ😀").Err(); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, polarEnv, "semantic pending queue failure"); err != nil {
		return err
	}
	pendingAfterFailure, err := defenseModerationFindDecision(ctx, s, pendingID)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertCharge(pendingAfterFailure, "pending", 1, pendingExternal, pendingCustomer); err != nil {
		return fmt.Errorf("failed queue charge: %w", err)
	}
	if keyType, err := s.Redis.Type(ctx, pendingQueueKey).Result(); err != nil || keyType != "hash" {
		return fmt.Errorf("pending queue key changed on failed queue: type=%q err=%v", keyType, err)
	}
	if _, err := defenseModerationReceipt(ctx, s, pendingExternal); err == nil {
		return fmt.Errorf("pending decision with failed queue wrote a receipt")
	}
	if got, err := s.Redis.Get(ctx, pendingCreditsKey).Result(); err != nil || got != creditSnapshot {
		return fmt.Errorf("pending queue failure debited credits: %q err=%v", got, err)
	}
	if requests := polarMock.snapshot(); len(requests) != 0 {
		return fmt.Errorf("failed queue sent a Polar request: %#v", requests)
	}

	if err := s.Redis.Del(ctx, pendingQueueKey).Err(); err != nil {
		return err
	}
	if _, err := defenseRunOK(ctx, s, polarEnv, "semantic pending queue recovery"); err != nil {
		return err
	}
	pendingAfterRecovery, err := defenseModerationFindDecision(ctx, s, pendingID)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertCharge(pendingAfterRecovery, "recorded", 1, pendingExternal, pendingCustomer); err != nil {
		return fmt.Errorf("recovered queue charge: %w", err)
	}
	pendingEvents, err := defenseModerationQueuedEvents(ctx, s, pendingChannel)
	if err != nil {
		return err
	}
	if len(pendingEvents) != 1 {
		return fmt.Errorf("recovered pending queue length = %d, want 1", len(pendingEvents))
	}
	if err := defenseModerationAssertEventHeader(pendingEvents[0], "recovered pending", pendingCustomer, pendingExternal); err != nil {
		return err
	}
	pendingReceipt, err := defenseModerationReceipt(ctx, s, pendingExternal)
	if err != nil {
		return err
	}
	if credits, _ := defenseNumber(pendingReceipt["credits"]); credits != 1 {
		return fmt.Errorf("recovered pending receipt credits = %#v, want 1", pendingReceipt["credits"])
	}
	if err := defenseModerationAssertDebited(ctx, s, pendingCreditsKey, pendingChannel, pendingExternal, 4, 1); err != nil {
		return fmt.Errorf("recovered pending debit: %w", err)
	}

	// Recorded charges are not replayed and queued events stay durable on a
	// subsequent maintenance pass (semantic moderation is not the queue flusher).
	if _, err := defenseRunOK(ctx, s, polarEnv, "semantic recorded idempotent rerun"); err != nil {
		return err
	}
	for channel, wantExternal := range map[string]string{
		successChannel:  successExternal,
		includedChannel: includedExternal,
		pendingChannel:  pendingExternal,
	} {
		events, err := defenseModerationQueuedEvents(ctx, s, channel)
		if err != nil {
			return err
		}
		if len(events) != 1 {
			return fmt.Errorf("queue length for channel %q after idempotent rerun = %d, want 1", channel, len(events))
		}
		if err := defenseModerationAssertStringField(events[0], fmt.Sprintf("queue for channel %q after idempotent rerun", channel), "externalId", wantExternal); err != nil {
			return err
		}
	}
	if requests := polarMock.snapshot(); len(requests) != 0 {
		return fmt.Errorf("recorded moderation rerun made Polar requests: %#v", requests)
	}

	// --- Offline review fallbacks, ordering and concurrency bound ---
	freeChannel := "defense-mod-free-ñ😀"
	changedChannel := "defense-mod-changed"
	quotaChannel := "defense-mod-quota-ñ"
	disabledChannel := "defense-mod-disabled"
	fifthChannel := "defense-mod-fifth"
	reviewUsers := []any{
		bson.M{"_id": "defense-owner-free", "accounts": bson.A{bson.M{"type": "twitch", "id": freeChannel, "name": "Free Ñ"}}, "plan_tier": "free"},
		bson.M{"_id": "defense-owner-quota", "accounts": bson.A{bson.M{"type": "twitch", "id": quotaChannel, "name": "Quota Ñ"}}, "plan_tier": "premium", "polar_sh_customer_id": "customer-quota-ñ😀"},
		bson.M{"_id": "defense-owner-fifth", "accounts": bson.A{bson.M{"type": "twitch", "id": fifthChannel, "name": "Fifth"}}, "plan_tier": "free"},
	}
	if _, err := users.InsertMany(ctx, reviewUsers); err != nil {
		return fmt.Errorf("seed review owners: %w", err)
	}
	settingsDocs := []any{
		defenseModerationSettings(freeChannel, "Free Ñ", true, int64(2), "words"),
		defenseModerationSettings(quotaChannel, "Quota Ñ", true, int64(2), "words"),
		defenseModerationSettings(disabledChannel, "Disabled", false, int64(2), "words"),
	}
	if _, err := settings.InsertMany(ctx, settingsDocs); err != nil {
		return fmt.Errorf("seed review settings: %w", err)
	}
	// Exhausted quota short-circuits before any credit read or provider call.
	if err := s.Redis.Set(ctx, "twitch:"+quotaChannel+":ai:exhaust", "true", 0).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, quotaChannel+":ai:exhaust", "true", 0).Err(); err != nil {
		return err
	}
	reviewNow := time.Now().UTC()
	freeID := "defense-review-free-ñ"
	changedID := "defense-review-changed-ñ"
	quotaID := "defense-review-quota-ñ"
	disabledID := "defense-review-disabled-ñ"
	fifthID := "defense-review-fifth-ñ"
	reviewDocs := []any{
		defenseModerationDecisionDoc(freeID, freeChannel, "pending", reviewNow.Add(time.Minute), reviewNow.Add(-50*time.Second), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(changedID, changedChannel, "pending", reviewNow.Add(time.Minute), reviewNow.Add(-40*time.Second), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(quotaID, quotaChannel, "pending", reviewNow.Add(time.Minute), reviewNow.Add(-30*time.Second), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(disabledID, disabledChannel, "pending", reviewNow.Add(time.Minute), reviewNow.Add(-20*time.Second), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
		defenseModerationDecisionDoc(fifthID, fifthChannel, "pending", reviewNow.Add(time.Minute), reviewNow.Add(-10*time.Second), int64(2), "words", "rule", nil, bson.M{"status": "scheduled"}),
	}
	if _, err := decisions.InsertMany(ctx, reviewDocs); err != nil {
		return fmt.Errorf("seed review decisions: %w", err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "semantic review fallbacks first pass"); err != nil {
		return err
	}
	expectations := []struct {
		id     string
		status string
	}{
		{freeID, "plan_required"},
		{changedID, "policy_changed"},
		{quotaID, "quota_exhausted"},
		{disabledID, "policy_changed"},
	}
	for _, want := range expectations {
		doc, err := defenseModerationFindDecision(ctx, s, want.id)
		if err != nil {
			return err
		}
		if err := defenseModerationAssertDecisionState(doc, "completed", "uncertain", want.status); err != nil {
			return fmt.Errorf("review %s: %w", want.id, err)
		}
		if err := defenseModerationAssertCharge(doc, "none", 0, "moderation:"+want.id, ""); err != nil {
			return fmt.Errorf("review %s charge: %w", want.id, err)
		}
		consequence := defenseMap(doc["consequence"])
		if consequence == nil || consequence["status"] != "scheduled" {
			return fmt.Errorf("review %s changed consequence = %#v", want.id, doc["consequence"])
		}
	}
	fifthDoc, err := defenseModerationFindDecision(ctx, s, fifthID)
	if err != nil {
		return err
	}
	if fifthDoc["state"] != "pending" {
		return fmt.Errorf("fifth review state = %#v, want pending after four review slots", fifthDoc["state"])
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+quotaChannel+":ai:credits").Result(); err != nil || exists != 0 {
		return fmt.Errorf("quota fallback touched user credits: exists=%d err=%v", exists, err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "semantic review fifth pass"); err != nil {
		return err
	}
	fifthDoc, err = defenseModerationFindDecision(ctx, s, fifthID)
	if err != nil {
		return err
	}
	if err := defenseModerationAssertDecisionState(fifthDoc, "completed", "uncertain", "policy_changed"); err != nil {
		return fmt.Errorf("fifth review: %w", err)
	}

	// --- Variation generation jobs: timeout, plan, cache reuse, unavailable ---
	paidChannel := "defense-mod-var-paid-ñ"
	freeVarChannel := "defense-mod-var-free-ñ"
	cacheVarChannel := "defense-mod-var-cache-ñ"
	unavailableVarChannel := "defense-mod-var-unavail-ñ"
	varUsers := []any{
		bson.M{"_id": "defense-var-owner-paid", "accounts": bson.A{bson.M{"type": "twitch", "id": paidChannel, "name": "Paid Var"}}, "plan_tier": "premium"},
		bson.M{"_id": "defense-var-owner-free", "accounts": bson.A{bson.M{"type": "twitch", "id": freeVarChannel, "name": "Free Var"}}, "plan_tier": "free"},
		bson.M{"_id": "defense-var-owner-cache", "accounts": bson.A{bson.M{"type": "twitch", "id": cacheVarChannel, "name": "Cache Var"}}, "plan_tier": "premium"},
		bson.M{"_id": "defense-var-owner-unavail", "accounts": bson.A{bson.M{"type": "twitch", "id": unavailableVarChannel, "name": "Unavailable Var"}}, "plan_tier": "pro"},
	}
	if _, err := users.InsertMany(ctx, varUsers); err != nil {
		return fmt.Errorf("seed variation owners: %w", err)
	}
	jobNow := time.Now().UTC()
	reservedExpiredID := "defense-var-reserved-exp-ñ"
	processingExpiredID := "defense-var-processing-exp-ñ"
	freeJobID := "defense-var-free-job-ñ"
	expiredJobs := []any{
		defenseModerationJobDoc(reservedExpiredID, paidChannel, []string{"fuck"}, "reserved", jobNow.Add(-10*time.Second), jobNow.Add(-40*time.Second)),
		defenseModerationJobDoc(processingExpiredID, paidChannel, []string{"fuck"}, "processing", jobNow.Add(-5*time.Second), jobNow.Add(-35*time.Second)),
		defenseModerationJobDoc(freeJobID, freeVarChannel, []string{"fuck"}, "pending", jobNow.Add(5*time.Minute), jobNow.Add(-20*time.Second)),
	}
	if _, err := jobsColl.InsertMany(ctx, expiredJobs); err != nil {
		return fmt.Errorf("seed variation jobs: %w", err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "semantic variation timeout and plan pass"); err != nil {
		return err
	}
	for _, id := range []string{reservedExpiredID, processingExpiredID} {
		job, err := defenseModerationJob(ctx, s, id)
		if err != nil {
			return err
		}
		if job["state"] != "failed" || job["error"] != "generation_timeout" {
			return fmt.Errorf("expired variation job %s = state %v error %v", id, job["state"], job["error"])
		}
	}
	freeJob, err := defenseModerationJob(ctx, s, freeJobID)
	if err != nil {
		return err
	}
	if freeJob["state"] != "failed" || freeJob["error"] != "plan_required" {
		return fmt.Errorf("free variation job = state %v error %v", freeJob["state"], freeJob["error"])
	}
	if cacheCount, err := caches.CountDocuments(ctx, bson.M{"channelID": freeVarChannel}); err != nil || cacheCount != 0 {
		return fmt.Errorf("free variation job wrote cache: count=%d err=%v", cacheCount, err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+freeVarChannel+":ai:credits").Result(); err != nil || exists != 0 {
		return fmt.Errorf("free variation job touched credits: exists=%d err=%v", exists, err)
	}

	// Cache reuse completes a paid job without generation calls or user debit.
	cachedEntry := bson.M{
		"term":      "fuck",
		"spellings": bson.A{"fuck", "fffuck"},
		"pattern": bson.M{
			"id":         "auto-cache-ñ",
			"source":     "(?:f+u+c+k+|fffuck)",
			"boundary":   "whole_word",
			"ignoreCase": true,
		},
		"version": "spelling-variants-v1",
	}
	cacheKey := defenseVariationKey(cacheVarChannel, "fuck")
	if _, err := caches.InsertOne(ctx, bson.M{
		"_id":       cacheKey,
		"channelID": cacheVarChannel,
		"entry":     cachedEntry,
		"model":     "meta/muse-spark-1.3-contributor",
		"expiresAt": time.Now().UTC().Add(24 * time.Hour),
	}); err != nil {
		return fmt.Errorf("seed variation cache: %w", err)
	}
	cacheJobID := "defense-var-cache-job-ñ"
	if _, err := jobsColl.InsertOne(ctx, defenseModerationJobDoc(cacheJobID, cacheVarChannel, []string{"fuck"}, "pending", time.Now().UTC().Add(5*time.Minute), time.Now().UTC().Add(-5*time.Second))); err != nil {
		return fmt.Errorf("seed cache job: %w", err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "semantic variation cache reuse"); err != nil {
		return err
	}
	cacheJob, err := defenseModerationJob(ctx, s, cacheJobID)
	if err != nil {
		return err
	}
	if cacheJob["state"] != "completed" || cacheJob["error"] != "" {
		return fmt.Errorf("cache job = state %v error %v", cacheJob["state"], cacheJob["error"])
	}
	jobEntries := defenseArray(cacheJob["entries"])
	if len(jobEntries) != 1 {
		return fmt.Errorf("cache job entries = %#v", cacheJob["entries"])
	}
	entryMap := defenseMap(jobEntries[0])
	if entryMap == nil || entryMap["term"] != "fuck" || entryMap["version"] != "spelling-variants-v1" {
		return fmt.Errorf("cache job entry = %#v", jobEntries[0])
	}
	if usage := defenseArray(cacheJob["providerUsage"]); usage == nil || len(usage) != 0 {
		return fmt.Errorf("cache job providerUsage = %#v, want empty", cacheJob["providerUsage"])
	}
	if charged, _ := defenseNumber(cacheJob["creditsCharged"]); charged != 0 {
		return fmt.Errorf("cache job creditsCharged = %v, want 0", cacheJob["creditsCharged"])
	}
	cacheAfter, found, err := defenseFindOne(ctx, caches, bson.M{"_id": cacheKey})
	if err != nil || !found {
		return fmt.Errorf("cache entry disappeared: found=%v err=%v", found, err)
	}
	if afterEntry := defenseMap(cacheAfter["entry"]); afterEntry == nil || afterEntry["term"] != "fuck" {
		return fmt.Errorf("cache entry changed = %#v", cacheAfter)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+cacheVarChannel+":ai:credits").Result(); err != nil || exists != 0 {
		return fmt.Errorf("cache reuse touched credits: exists=%d err=%v", exists, err)
	}

	// Missing provider key fails closed as generation_unavailable and leaves no
	// cache or user debit; no external request is made because the key is absent.
	unavailableJobID := "defense-var-unavail-job-ñ"
	if _, err := jobsColl.InsertOne(ctx, defenseModerationJobDoc(unavailableJobID, unavailableVarChannel, []string{"fuck"}, "pending", time.Now().UTC().Add(5*time.Minute), time.Now().UTC().Add(-time.Second))); err != nil {
		return fmt.Errorf("seed unavailable job: %w", err)
	}
	if _, err := defenseRunOK(ctx, s, nil, "semantic variation unavailable"); err != nil {
		return err
	}
	unavailableJob, err := defenseModerationJob(ctx, s, unavailableJobID)
	if err != nil {
		return err
	}
	if unavailableJob["state"] != "failed" || unavailableJob["error"] != "generation_unavailable" {
		return fmt.Errorf("unavailable variation job = state %v error %v", unavailableJob["state"], unavailableJob["error"])
	}
	if cacheCount, err := caches.CountDocuments(ctx, bson.M{"channelID": unavailableVarChannel}); err != nil || cacheCount != 0 {
		return fmt.Errorf("unavailable job wrote cache: count=%d err=%v", cacheCount, err)
	}
	if exists, err := s.Redis.Exists(ctx, "twitch:"+unavailableVarChannel+":ai:credits").Result(); err != nil || exists != 0 {
		return fmt.Errorf("unavailable job touched credits: exists=%d err=%v", exists, err)
	}

	return nil
}
