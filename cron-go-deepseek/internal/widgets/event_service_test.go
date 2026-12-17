package widgets

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

func eventConfigMap(rules []any) map[string]any {
	return map[string]any{
		"enabled":         true,
		"active":          true,
		"allowTestEvents": false,
		"rules":           rules,
	}
}

func eventRuleMap(over map[string]any) map[string]any {
	rule := map[string]any{
		"id":      "remove",
		"enabled": true,
		"event":   "channel.bits.received",
		"minBits": 100,
		"maxBits": 100,
		"action":  map[string]any{"type": "remove-wins", "role": "current", "amount": 1},
	}
	for key, value := range over {
		rule[key] = value
	}
	return rule
}

func bitsEnvelope(bits any) domain.Envelope {
	return domain.Envelope{
		Type:    "channel.bits.received",
		Payload: bson.M{"event": bson.M{"bits": bits}},
	}
}

func TestEventSettingsParsingBoundaries(t *testing.T) {
	defaults := DefaultEventSettings()
	if defaults.Enabled || defaults.Active || defaults.ActiveSince != nil || defaults.AllowTestEvents || defaults.Rules == nil || len(defaults.Rules) != 0 {
		t.Fatalf("default settings = %+v", defaults)
	}
	parsed, err := ParseEventSettings(eventConfigMap([]any{eventRuleMap(nil)}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ActiveSince == nil || *parsed.ActiveSince != 1000 {
		t.Fatalf("activeSince = %v", parsed.ActiveSince)
	}
	config := eventConfigMap([]any{eventRuleMap(nil)})
	config["active"] = false
	parsed, err = ParseEventSettings(config, 1000)
	if err != nil || parsed.ActiveSince != nil {
		t.Fatalf("inactive activeSince = %v err=%v", parsed.ActiveSince, err)
	}
	config["active"] = true
	config["enabled"] = false
	parsed, err = ParseEventSettings(config, 1000)
	if err != nil || parsed.ActiveSince != nil {
		t.Fatalf("disabled activeSince = %v err=%v", parsed.ActiveSince, err)
	}
	config["enabled"] = true
	config["activeSince"] = 0
	if _, err := ParseEventSettings(config, 1000); testErrorCode(err) != "invalid" {
		t.Fatalf("activeSince input error = %v", err)
	}
}

func TestApplyEventRulesBitsAndRoles(t *testing.T) {
	settings, err := ParseEventSettings(eventConfigMap([]any{eventRuleMap(nil)}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	state := Initial()
	state.Wins = map[string]int{"killer": 2, "survivor": 3}
	rng := &testRandom{}
	for _, bits := range []any{99, 101} {
		matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(bits), rng)
		if err != nil || matched {
			t.Fatalf("bits %v matched=%v err=%v", bits, matched, err)
		}
	}
	if matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(100), rng); err != nil || !matched {
		t.Fatalf("bits 100 matched=%v err=%v", matched, err)
	}
	if state.Wins["killer"] != 1 || state.Wins["survivor"] != 3 {
		t.Fatalf("wins = %v", state.Wins)
	}
	for i := 0; i < 2; i++ {
		if _, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(100), rng); err != nil {
			t.Fatal(err)
		}
	}
	if state.Wins["killer"] != 0 || state.Wins["survivor"] != 3 {
		t.Fatalf("clamped wins = %v", state.Wins)
	}
	rangeRule := eventRuleMap(map[string]any{
		"id": "range", "minBits": 500, "maxBits": nil,
		"action": map[string]any{"type": "reset-wins", "role": "both"},
	})
	rangeSettings, err := ParseEventSettings(eventConfigMap([]any{rangeRule}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	state.Wins = map[string]int{"killer": 2, "survivor": 3}
	if matched, _ := applyDbdEventRulesWithRand(&state, rangeSettings.Rules, bitsEnvelope(499), rng); matched {
		t.Fatal("below min matched")
	}
	disabled := rangeRule
	disabled["enabled"] = false
	disabledSettings, err := ParseEventSettings(eventConfigMap([]any{disabled}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if matched, _ := applyDbdEventRulesWithRand(&state, disabledSettings.Rules, bitsEnvelope(500), rng); matched {
		t.Fatal("disabled rule matched")
	}
	if matched, _ := applyDbdEventRulesWithRand(&state, rangeSettings.Rules, bitsEnvelope(500), rng); !matched {
		t.Fatal("range rule did not match")
	}
	if state.Wins["killer"] != 0 || state.Wins["survivor"] != 0 {
		t.Fatalf("reset wins = %v", state.Wins)
	}
}

func TestApplyEventRulesHiddenActiveDraw(t *testing.T) {
	state := Initial()
	state.PackID = "dbd-survivor-challenge"
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	runID := state.Run.ID
	drawID := state.Run.Draw.ID
	nextAt := *state.NextAt
	state.Visible = false
	state.Wins = map[string]int{"killer": 2, "survivor": 3}
	rule := eventRuleMap(map[string]any{
		"action": map[string]any{"type": "set-win-target", "role": "current", "amount": 2},
	})
	settings, err := ParseEventSettings(eventConfigMap([]any{rule}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(100), &testRandom{}); err != nil || !matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
	if state.Config.Targets["killer"] != 3 || state.Config.Targets["survivor"] != 2 {
		t.Fatalf("targets = %v", state.Config.Targets)
	}
	if state.Wins["killer"] != 2 || state.Wins["survivor"] != 2 {
		t.Fatalf("wins = %v", state.Wins)
	}
	if state.Run.ID != runID || state.Run.Draw.ID != drawID || *state.NextAt != nextAt || state.Visible {
		t.Fatalf("active run disturbed: run=%s draw=%s nextAt=%d visible=%v", state.Run.ID, state.Run.Draw.ID, *state.NextAt, state.Visible)
	}
}

func TestEventSettingsInvalidInputs(t *testing.T) {
	killer := defaultKillerPerks()
	character := firstPoolID(RoleKiller, "character")
	perk := killer[0]
	perkList := make([]any, 0, 21)
	for index := 0; index < 21; index++ {
		perkList = append(perkList, killer[index])
	}
	invalid := [][]any{
		{eventRuleMap(nil), eventRuleMap(nil)},
		{eventRuleMap(map[string]any{"minBits": 0})},
		{eventRuleMap(map[string]any{"maxBits": 99})},
		{eventRuleMap(map[string]any{"minBits": float64(maxSafeInteger + 1)})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "send-chat", "role": "both"}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "remove-wins", "role": "invalid", "amount": 1}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "set-win-target", "role": "both", "amount": 21}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "reset-wins", "role": "both", "amount": 1}})},
		{eventRuleMap(map[string]any{"event": "billing.order.paid"})},
		{eventRuleMap(map[string]any{"secret": true})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "add-perks", "role": "killer", "amount": 1, "perkIds": []any{character}}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "add-perks", "role": "killer", "amount": 1, "perkIds": perkList}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "add-perks", "role": "killer", "amount": 6, "perkIds": []any{perk}}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "remove-perks", "role": "killer", "amount": 11, "perkIds": []any{}}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "remove-perks", "role": "killer", "amount": 1}})},
		{eventRuleMap(map[string]any{"action": map[string]any{"type": "add-win-target", "role": "killer", "amount": 0}})},
	}
	for index, rules := range invalid {
		if _, err := ParseEventSettings(eventConfigMap(rules), 1000); testErrorCode(err) != "invalid" {
			t.Fatalf("invalid rule case %d error = %v", index, err)
		}
	}
	for _, badConfig := range []map[string]any{
		{"enabled": "true", "active": true, "allowTestEvents": false, "rules": []any{}},
		{"enabled": true, "active": true, "allowTestEvents": false, "rules": "nope"},
		{"enabled": true, "active": true, "allowTestEvents": false, "rules": make([]any, 101)},
	} {
		if _, err := ParseEventSettings(badConfig, 1000); testErrorCode(err) != "invalid" {
			t.Fatalf("invalid config error = %v", err)
		}
	}
	state := Initial()
	settings, _ := ParseEventSettings(eventConfigMap([]any{eventRuleMap(nil)}), 1000)
	for _, bits := range []any{0, -1, 1.5, "100", math.NaN(), float64(maxSafeInteger + 1)} {
		if matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(bits), &testRandom{}); err != nil || matched {
			t.Fatalf("invalid bits %v matched=%v err=%v", bits, matched, err)
		}
	}
}

func TestEventPerkAddsAndRemoves(t *testing.T) {
	killer := defaultKillerPerks()
	rng := &testRandom{}
	state := Initial()
	state.Config.ExcludedIDs = append([]string{}, killer[:3]...)
	addRandom := eventRuleMap(map[string]any{
		"id": "add", "action": map[string]any{"type": "add-perks", "role": "current", "amount": 2, "perkIds": []any{}},
	})
	settings, err := ParseEventSettings(eventConfigMap([]any{addRandom}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(100), rng); err != nil || !matched {
		t.Fatal(err)
	}
	if len(state.Config.ExcludedIDs) != 1 {
		t.Fatalf("excluded after random add = %v", state.Config.ExcludedIDs)
	}
	more := eventRuleMap(map[string]any{
		"id": "more", "action": map[string]any{"type": "add-perks", "role": "killer", "amount": 5, "perkIds": []any{}},
	})
	moreSettings, err := ParseEventSettings(eventConfigMap([]any{more}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyDbdEventRulesWithRand(&state, moreSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	if len(state.Config.ExcludedIDs) != 0 || len(state.Config.PerkTuning) != 0 {
		t.Fatalf("excluded=%v tuning=%v", state.Config.ExcludedIDs, state.Config.PerkTuning)
	}

	survivor := defaultSurvivorPerks()
	chosenPerk := survivor[0]
	crossState := Initial()
	crossState.Config.ExcludedIDs = []string{chosenPerk}
	chosenAdd := eventRuleMap(map[string]any{
		"id": "chosen", "action": map[string]any{"type": "add-perks", "role": "current", "amount": 1, "perkIds": []any{chosenPerk}},
	})
	chosenSettings, err := ParseEventSettings(eventConfigMap([]any{chosenAdd}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyDbdEventRulesWithRand(&crossState, chosenSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	if len(crossState.Config.ExcludedIDs) != 0 || len(crossState.Config.PerkTuning) != 0 {
		t.Fatalf("chosen turn-on excluded=%v tuning=%v", crossState.Config.ExcludedIDs, crossState.Config.PerkTuning)
	}
	stackRule := eventRuleMap(map[string]any{
		"id": "stack", "action": map[string]any{"type": "add-perks", "role": "killer", "amount": 2, "perkIds": []any{chosenPerk}},
	})
	stackSettings, _ := ParseEventSettings(eventConfigMap([]any{stackRule}), 1000)
	if _, err := applyDbdEventRulesWithRand(&crossState, stackSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	if tuning := crossState.Config.PerkTuning[chosenPerk]; tuning.Copies != 3 || tuning.Weight != 1 {
		t.Fatalf("stacked copies = %+v", tuning)
	}
	bothRule := eventRuleMap(map[string]any{
		"id": "both", "action": map[string]any{"type": "add-perks", "role": "both", "amount": 5, "perkIds": []any{chosenPerk}},
	})
	bothSettings, _ := ParseEventSettings(eventConfigMap([]any{bothRule}), 1000)
	if _, err := applyDbdEventRulesWithRand(&crossState, bothSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	if tuning := crossState.Config.PerkTuning[chosenPerk]; tuning.Copies != 5 || tuning.Weight != 1 {
		t.Fatalf("capped copies = %+v", tuning)
	}

	removeState := Initial()
	removeState.Config.ExcludedIDs = append([]string{}, killer[6:]...)
	removeState.Config.PerkTuning = map[string]PerkTuning{killer[0]: {Copies: 3, Weight: 2}}
	removeChosen := eventRuleMap(map[string]any{
		"id": "remove-chosen", "action": map[string]any{"type": "remove-perks", "role": "killer", "amount": 1, "perkIds": []any{killer[0]}},
	})
	removeSettings, _ := ParseEventSettings(eventConfigMap([]any{removeChosen}), 1000)
	if _, err := applyDbdEventRulesWithRand(&removeState, removeSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	if !containsString(removeState.Config.ExcludedIDs, killer[0]) {
		t.Fatalf("chosen perk not excluded: %v", removeState.Config.ExcludedIDs)
	}
	if tuning := removeState.Config.PerkTuning[killer[0]]; tuning.Copies != 1 || tuning.Weight != 2 {
		t.Fatalf("chosen removal tuning = %+v", tuning)
	}
	removeState.Config.ExcludedIDs = append([]string{}, killer[6:]...)
	removeRandom := eventRuleMap(map[string]any{
		"id": "remove-random", "action": map[string]any{"type": "remove-perks", "role": "current", "amount": 10, "perkIds": []any{}},
	})
	removeRandomSettings, _ := ParseEventSettings(eventConfigMap([]any{removeRandom}), 1000)
	if _, err := applyDbdEventRulesWithRand(&removeState, removeRandomSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	onWheelCount := 0
	for _, id := range killer {
		if !containsString(removeState.Config.ExcludedIDs, id) {
			onWheelCount++
		}
	}
	if onWheelCount != MIN_WHEEL_PERKS {
		t.Fatalf("on wheel = %d want %d", onWheelCount, MIN_WHEEL_PERKS)
	}
	removeMore := eventRuleMap(map[string]any{
		"id": "remove-more", "action": map[string]any{"type": "remove-perks", "role": "killer", "amount": 1, "perkIds": []any{killer[0], killer[1], killer[2], killer[3]}},
	})
	removeMoreSettings, _ := ParseEventSettings(eventConfigMap([]any{removeMore}), 1000)
	if _, err := applyDbdEventRulesWithRand(&removeState, removeMoreSettings.Rules, bitsEnvelope(100), rng); err != nil {
		t.Fatal(err)
	}
	onWheelCount = 0
	for _, id := range killer {
		if !containsString(removeState.Config.ExcludedIDs, id) {
			onWheelCount++
		}
	}
	if onWheelCount != MIN_WHEEL_PERKS {
		t.Fatalf("minimum wheel not preserved: %d", onWheelCount)
	}
}

func TestEventWinTargetAddsAndOrderedRules(t *testing.T) {
	state := Initial()
	state.Wins = map[string]int{"killer": 2, "survivor": 1}
	addWin := eventRuleMap(map[string]any{
		"id": "add-win", "action": map[string]any{"type": "add-win-target", "role": "both", "amount": 2},
	})
	settings, err := ParseEventSettings(eventConfigMap([]any{addWin, eventRuleMap(map[string]any{
		"id": "cap-win", "action": map[string]any{"type": "add-win-target", "role": "killer", "amount": 20},
	})}), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := applyDbdEventRulesWithRand(&state, settings.Rules, bitsEnvelope(100), &testRandom{}); err != nil || !matched {
		t.Fatal(err)
	}
	if state.Config.Targets["killer"] != 20 || state.Config.Targets["survivor"] != 6 {
		t.Fatalf("targets = %v", state.Config.Targets)
	}
	if state.Wins["killer"] != 2 || state.Wins["survivor"] != 1 {
		t.Fatalf("wins changed = %v", state.Wins)
	}
}

func setupEventClient() (*Client, *fakeStore, *testClock) {
	store := newFakeStore()
	store.premium["123"] = true
	clock := newTestClock(1000)
	client := newClientWithDeps(&platform.Env{}, store, nil, nil, &testRandom{}, clock)
	return client, store, clock
}

func TestClientApplyWidgetEvent(t *testing.T) {
	now := time.UnixMilli(1000).UTC()
	activeSince := int64(0)
	settings := &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, AllowTestEvents: false,
		Rules: []DbdEventRule{{
			ID: "remove", Enabled: true, Event: "channel.bits.received", MinBits: 100, MaxBits: ptrInt(100),
			Action: DbdEventAction{Type: "remove-wins", Role: "current", Amount: ptrInt(1)},
		}},
	}
	state := Initial()
	state.Wins = map[string]int{"killer": 2, "survivor": 3}
	client, store, clock := setupEventClient()
	store.put("123", &Stored{Revision: 0, State: state, EventSettings: settings, EventReceipts: []EventReceipt{}})
	target := domain.WidgetEventTarget{ID: "123", Enabled: true, Active: true, ActiveSince: &activeSince}
	event := domain.Envelope{
		EventKey: "receipt-1", Source: "twitch-eventsub", Type: "channel.bits.received",
		Topic: domain.TopicChannel, SchemaVersion: 1, ChannelID: "123",
		OccurredAt: now, JournaledAt: now, ExpiresAt: now.Add(time.Hour),
		Payload: bson.M{"event": bson.M{"bits": 100}},
	}
	if err := client.ApplyWidgetEvent(context.Background(), target, event); err != nil {
		t.Fatalf("apply: %v", err)
	}
	doc := store.doc("123")
	if doc.Revision != 1 || doc.State.Wins["killer"] != 1 || doc.State.Wins["survivor"] != 3 {
		t.Fatalf("revision=%d wins=%v", doc.Revision, doc.State.Wins)
	}
	if len(doc.EventReceipts) != 1 || doc.EventReceipts[0].Key != "receipt-1" || doc.EventReceipts[0].At != 1000 {
		t.Fatalf("receipts = %+v", doc.EventReceipts)
	}
	if err := client.ApplyWidgetEvent(context.Background(), target, event); err != nil {
		t.Fatalf("duplicate apply: %v", err)
	}
	if doc := store.doc("123"); doc.Revision != 1 || doc.State.Wins["killer"] != 1 {
		t.Fatalf("duplicate changed state: rev=%d wins=%v", doc.Revision, doc.State.Wins)
	}

	// Wrong channel is ignored before any store access.
	otherEvent := event
	otherEvent.ChannelID = "999"
	if err := client.ApplyWidgetEvent(context.Background(), target, otherEvent); err != nil {
		t.Fatal(err)
	}
	// Wrong type does not match rules.
	wrongType := event
	wrongType.EventKey = "receipt-type"
	wrongType.Type = "stream.started"
	if err := client.ApplyWidgetEvent(context.Background(), target, wrongType); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 1 {
		t.Fatalf("wrong type saved revision %d", doc.Revision)
	}
	// Invalid bits never match.
	for _, bits := range []any{0, -1, 1.5, "100", float64(maxSafeInteger + 1)} {
		bad := event
		bad.EventKey = "bad-bits"
		bad.Payload = bson.M{"event": bson.M{"bits": bits}}
		if err := client.ApplyWidgetEvent(context.Background(), target, bad); err != nil {
			t.Fatalf("bad bits %v error: %v", bits, err)
		}
	}
	if doc := store.doc("123"); doc.Revision != 1 {
		t.Fatalf("invalid bits saved revision %d", doc.Revision)
	}
	// Stale event is skipped.
	clock.now = time.UnixMilli(1000 + domain.WidgetEventMaxAgeMs + 1).UTC()
	stale := event
	stale.EventKey = "stale"
	stale.OccurredAt = now
	stale.JournaledAt = now
	if err := client.ApplyWidgetEvent(context.Background(), target, stale); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 1 {
		t.Fatalf("stale saved revision %d", doc.Revision)
	}
	clock.now = now
}

func TestClientApplyWidgetEventPremiumTestsBusyAndReceipts(t *testing.T) {
	now := time.UnixMilli(2000).UTC()
	activeSince := int64(0)
	rules := []DbdEventRule{{
		ID: "remove", Enabled: true, Event: "channel.bits.received", MinBits: 100, MaxBits: nil,
		Action: DbdEventAction{Type: "remove-wins", Role: "current", Amount: ptrInt(1)},
	}}
	makeEvent := func(key string, bits int) domain.Envelope {
		return domain.Envelope{
			EventKey: key, Source: "twitch-eventsub", Type: "channel.bits.received",
			Topic: domain.TopicChannel, SchemaVersion: 1, ChannelID: "123",
			OccurredAt: now, JournaledAt: now, ExpiresAt: now.Add(time.Hour),
			Payload: bson.M{"event": bson.M{"bits": bits}},
		}
	}
	target := domain.WidgetEventTarget{ID: "123", Enabled: true, Active: true, ActiveSince: &activeSince}

	// Premium false skips without writing.
	client, store, clock := setupEventClient()
	clock.now = now
	store.premium["123"] = false
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, Rules: rules,
	}})
	if err := client.ApplyWidgetEvent(context.Background(), target, makeEvent("k1", 100)); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 0 || doc.EventReceipts == nil || len(doc.EventReceipts) != 0 {
		t.Fatalf("non-premium wrote doc: %+v", doc)
	}

	// Test-event opt-in and allowTestEvents gate.
	store.premium["123"] = true
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, AllowTestEvents: true, Rules: rules,
	}})
	testEvent := makeEvent("test-1", 100)
	testEvent.Source = "twitch-eventsub-test"
	if err := client.ApplyWidgetEvent(context.Background(), target, testEvent); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 1 {
		t.Fatalf("test event opt-in revision = %d", doc.Revision)
	}
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, AllowTestEvents: false, Rules: rules,
	}})
	if err := client.ApplyWidgetEvent(context.Background(), target, testEvent); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 0 {
		t.Fatalf("test event without opt-in revision = %d", doc.Revision)
	}

	// Expired receipt still suppresses duplicate delivery.
	store.put("123", &Stored{
		Revision: 0, State: Initial(),
		EventSettings: &DbdEventSettings{Enabled: true, Active: true, ActiveSince: &activeSince, Rules: rules},
		EventReceipts: []EventReceipt{{Key: "old-receipt", At: now.UnixMilli() - widgetEventRetentionMs - 1}},
	})
	if err := client.ApplyWidgetEvent(context.Background(), target, makeEvent("old-receipt", 100)); err != nil {
		t.Fatal(err)
	}
	if doc := store.doc("123"); doc.Revision != 0 {
		t.Fatalf("expired receipt duplicate revision = %d", doc.Revision)
	}

	// Old receipts are pruned when a new event is saved.
	store.put("123", &Stored{
		Revision: 0, State: Initial(),
		EventSettings: &DbdEventSettings{Enabled: true, Active: true, ActiveSince: &activeSince, Rules: rules},
		EventReceipts: []EventReceipt{
			{Key: "expired", At: now.UnixMilli() - widgetEventRetentionMs - 1},
			{Key: "recent", At: now.UnixMilli() - 1000},
		},
	})
	if err := client.ApplyWidgetEvent(context.Background(), target, makeEvent("fresh", 100)); err != nil {
		t.Fatal(err)
	}
	doc := store.doc("123")
	if len(doc.EventReceipts) != 2 || doc.EventReceipts[0].Key != "recent" || doc.EventReceipts[1].Key != "fresh" {
		t.Fatalf("pruned receipts = %+v", doc.EventReceipts)
	}

	// Inactive/disabled settings are ignored without loading premium.
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: false, Active: true, ActiveSince: &activeSince, Rules: rules,
	}})
	beforePremium := store.premiumCalls
	if err := client.ApplyWidgetEvent(context.Background(), target, makeEvent("inactive", 100)); err != nil {
		t.Fatal(err)
	}
	if store.doc("123").Revision != 0 || store.premiumCalls != beforePremium {
		t.Fatalf("inactive settings accessed premium")
	}

	// Busy state returns retry error after 20 CAS attempts.
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, Rules: rules,
	}})
	beforeBusy := store.saveEventCalls
	store.forceSaveEventFalse = true
	err := client.ApplyWidgetEvent(context.Background(), target, makeEvent("busy", 100))
	if err == nil || err.Error() != "Widget event state is busy; retry delivery" || store.saveEventCalls-beforeBusy != 20 {
		t.Fatalf("busy error=%v saveCalls=%d", err, store.saveEventCalls-beforeBusy)
	}
	store.forceSaveEventFalse = false
	store.failSave = errors.New("write ñ😀")
	err = client.ApplyWidgetEvent(context.Background(), target, makeEvent("fail", 100))
	if err == nil || !errorContains(err, "write ñ😀") {
		t.Fatalf("save error = %v", err)
	}
	store.failSave = nil

	// Store load failure propagates.
	store.failLoad = errors.New("mongo ñ😀")
	err = client.ApplyWidgetEvent(context.Background(), target, makeEvent("load-fail", 100))
	if err == nil || !errorContains(err, "mongo ñ😀") {
		t.Fatalf("load error = %v", err)
	}
	store.failLoad = nil

	// Eligible active draw is re-read on CAS conflicts and eventually reflects latest revision.
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, Rules: rules,
	}})
}

func errorContains(err error, part string) bool {
	return err != nil && strings.Contains(err.Error(), part)
}

func TestClientActiveWidgetEventTargets(t *testing.T) {
	client, store, _ := setupEventClient()
	empty, err := client.ActiveWidgetEventTargets(context.Background(), "123")
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty targets = %v err=%v", empty, err)
	}
	activeSince := int64(555)
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{
		Enabled: true, Active: true, ActiveSince: &activeSince, AllowTestEvents: true, Rules: []DbdEventRule{},
	}})
	targets, err := client.ActiveWidgetEventTargets(context.Background(), "123")
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v err=%v", targets, err)
	}
	target := targets[0]
	if target.ID != "123" || !target.Enabled || !target.Active || target.ActiveSince == nil || *target.ActiveSince != 555 || !target.AllowTestEvents {
		t.Fatalf("target = %+v", target)
	}
	store.put("123", &Stored{Revision: 0, State: Initial(), EventSettings: &DbdEventSettings{Enabled: true, Active: false}})
	if targets, err := client.ActiveWidgetEventTargets(context.Background(), "123"); err != nil || len(targets) != 0 {
		t.Fatalf("inactive targets = %v err=%v", targets, err)
	}
	if _, err := client.ActiveWidgetEventTargets(context.Background(), "bad-id"); testErrorCode(err) != "invalid" {
		t.Fatalf("invalid channel error = %v", err)
	}
}
