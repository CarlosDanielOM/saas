package domainevents

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestLoadConfigDefaultsAndOverrides(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}}
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatalf("default config error: %v", err)
	}
	if cfg.PollInterval != time.Second || cfg.BatchSize != 100 || cfg.MaxAttempts != 5 ||
		cfg.LeaseMs != 60*time.Second || cfg.ExecutionTimeout != 120*time.Second ||
		cfg.OperationTimeout != 60*time.Second || cfg.LeaseSafety != 10*time.Second ||
		cfg.ShutdownGrace != 5*time.Second || cfg.RestartDelay != time.Second || !cfg.WakeupsEnabled {
		t.Fatalf("default config = %#v", cfg)
	}
	env = &platform.Env{Vars: platform.MapVars{
		"DOMAIN_EVENTS_POLL_INTERVAL_MS":     "250",
		"DOMAIN_EVENTS_BATCH_SIZE":           "500",
		"DOMAIN_EVENTS_MAX_ATTEMPTS":         "1",
		"DOMAIN_EVENTS_LEASE_MS":             "5000",
		"DOMAIN_EVENTS_EXECUTION_TIMEOUT_MS": "1000",
		"DOMAIN_EVENTS_OPERATION_TIMEOUT_MS": "1250",
		"DOMAIN_EVENTS_SHUTDOWN_GRACE_MS":    "100",
		"DOMAIN_EVENTS_RESTART_DELAY_MS":     "100",
		"DOMAIN_EVENTS_WAKEUPS_ENABLED":      "FALSE",
	}}
	cfg, err = LoadConfig(env)
	if err != nil {
		t.Fatalf("custom config error: %v", err)
	}
	if cfg.PollInterval != 250*time.Millisecond || cfg.BatchSize != 500 || cfg.MaxAttempts != 1 ||
		cfg.LeaseMs != 5*time.Second || cfg.OperationTimeout != 1250*time.Millisecond ||
		cfg.LeaseSafety != 833*time.Millisecond || cfg.ShutdownGrace != 100*time.Millisecond ||
		cfg.RestartDelay != 100*time.Millisecond || cfg.WakeupsEnabled {
		t.Fatalf("custom config = %#v", cfg)
	}
	env = &platform.Env{Vars: platform.MapVars{"DOMAIN_EVENTS_WAKEUPS_ENABLED": "true"}}
	if cfg, err = LoadConfig(env); err != nil || !cfg.WakeupsEnabled {
		t.Fatalf("enabled wakeups = %#v, %v", cfg, err)
	}
}

func TestLoadConfigRejectsInvalidSettings(t *testing.T) {
	cases := []map[string]string{
		{"DOMAIN_EVENTS_BATCH_SIZE": "501"},
		{"DOMAIN_EVENTS_BATCH_SIZE": "0"},
		{"DOMAIN_EVENTS_BATCH_SIZE": "1.5"},
		{"DOMAIN_EVENTS_BATCH_SIZE": "abc"},
		{"DOMAIN_EVENTS_BATCH_SIZE": ""},
		{"DOMAIN_EVENTS_LEASE_MS": "4999"},
		{"DOMAIN_EVENTS_POLL_INTERVAL_MS": "249"},
		{"DOMAIN_EVENTS_OPERATION_TIMEOUT_MS": "5000", "DOMAIN_EVENTS_POLL_INTERVAL_MS": "5000"},
		{"DOMAIN_EVENTS_SHUTDOWN_GRACE_MS": "99"},
		{"DOMAIN_EVENTS_RESTART_DELAY_MS": "99"},
		{"DOMAIN_EVENTS_MAX_ATTEMPTS": "0"},
		{"DOMAIN_EVENTS_LEASE_MS": "2147483648"},
	}
	for _, values := range cases {
		env := &platform.Env{Vars: platform.MapVars(values)}
		if _, err := LoadConfig(env); err == nil {
			t.Fatalf("invalid config %v accepted", values)
		}
	}
}

func TestParseConsumerArgValidation(t *testing.T) {
	if _, present, err := ParseConsumerArg([]string{"--once"}); err != nil || present {
		t.Fatalf("no consumer = present %v err %v", present, err)
	}
	definition, present, err := ParseConsumerArg([]string{"--once", "--consumer=polar-plan-v1"})
	if err != nil || !present || definition.Consumer != "polar-plan-v1" {
		t.Fatalf("valid consumer = %#v present=%v err=%v", definition, present, err)
	}
	for _, args := range [][]string{
		{"--consumer"},
		{"--consumer="},
		{"--consumer=unknown"},
		{"--consumer=polar-plan-v1", "--consumer=polar-credits-v1"},
		{"--consumer-extra=x"},
	} {
		if _, _, err := ParseConsumerArg(args); err == nil || !strings.Contains(err.Error(), "Invalid internal --consumer ID") {
			t.Fatalf("args %v err = %v", args, err)
		}
	}
}

func TestDryRunJSONShape(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}}
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatalf("config error: %v", err)
	}
	raw := dryRunJSON(cfg, "", false, true)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("dry-run JSON invalid: %v", err)
	}
	if parsed["worker"] != "domain_events" || parsed["message"] != "Dry run mode - resolved configuration" {
		t.Fatalf("dry-run header = %#v", parsed)
	}
	config, ok := parsed["config"].(map[string]any)
	if !ok {
		t.Fatalf("config missing: %#v", parsed)
	}
	if config["consumer"] != nil || config["runOnce"] != true || config["maxChildren"] != float64(15) ||
		config["isolation"] != "persistent-child-per-consumer" ||
		config["wakeups"] != "redis-hints-with-mongo-polling-fallback" ||
		config["pollIntervalMs"] != float64(1000) || config["batchSize"] != float64(100) ||
		config["maxAttempts"] != float64(5) || config["leaseMs"] != float64(60000) ||
		config["executionTimeoutMs"] != float64(120000) || config["operationTimeoutMs"] != float64(60000) ||
		config["leaseSafetyMs"] != float64(10000) || config["shutdownGraceMs"] != float64(5000) ||
		config["restartDelayMs"] != float64(1000) {
		t.Fatalf("dry-run config = %#v", config)
	}
	consumers, ok := config["consumers"].([]any)
	if !ok || len(consumers) != 15 {
		t.Fatalf("consumers = %#v", config["consumers"])
	}
	first := consumers[0].(map[string]any)
	last := consumers[14].(map[string]any)
	if first["consumer"] != "raid-history-v1" || last["consumer"] != "polar-gifts-v1" {
		t.Fatalf("consumer order = %#v %#v", first, last)
	}
	cfg.WakeupsEnabled = false
	raw = dryRunJSON(cfg, "polar-plan-v1", true, false)
	parsed = nil
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("consumer dry-run JSON invalid: %v", err)
	}
	config = parsed["config"].(map[string]any)
	if config["consumer"] != "polar-plan-v1" || config["runOnce"] != false ||
		config["wakeups"] != "mongo-polling-only" {
		t.Fatalf("consumer dry-run config = %#v", config)
	}
}

func TestRegistryConsumersAndFilters(t *testing.T) {
	wantOrder := []string{
		"raid-history-v1", "stream-timeline-v1", "channel-goals-v1", "goal-custom-contributions-v1",
		"widget-actions-v1", "overlay-interactions-v1", "follow-defense-v1", "stream-analytics-v1",
		"stream-operations-v1", "chat-announcements-v1", "account-health-notifications-v1",
		"polar-plan-v1", "polar-credits-v1", "polar-rewards-v1", "polar-gifts-v1",
	}
	definitions := DomainEventConsumers()
	if len(definitions) != len(wantOrder) {
		t.Fatalf("definitions = %d, want %d", len(definitions), len(wantOrder))
	}
	ephemeral := map[string]bool{
		"chat-announcements-v1": true, "account-health-notifications-v1": true,
		"follow-defense-v1": true, "widget-actions-v1": true, "overlay-interactions-v1": true,
	}
	for i, definition := range definitions {
		if definition.Consumer != wantOrder[i] {
			t.Fatalf("definition %d = %q, want %q", i, definition.Consumer, wantOrder[i])
		}
		if len(definition.SchemaVersions) != 1 || definition.SchemaVersions[0] != 1 {
			t.Fatalf("%s schemaVersions = %v", definition.Consumer, definition.SchemaVersions)
		}
		if definition.AdminReplay == ephemeral[definition.Consumer] {
			t.Fatalf("%s adminReplay = %v", definition.Consumer, definition.AdminReplay)
		}
		if ephemeral[definition.Consumer] {
			wantAge := int64(300_000)
			if definition.Consumer == "overlay-interactions-v1" {
				wantAge = 86_400_000
			}
			if definition.MaxEventAgeMs == nil || *definition.MaxEventAgeMs != wantAge {
				t.Fatalf("%s maxAge = %v, want %d", definition.Consumer, definition.MaxEventAgeMs, wantAge)
			}
		} else if definition.MaxEventAgeMs != nil {
			t.Fatalf("%s unexpectedly age limited", definition.Consumer)
		}
	}
	widget, _ := FindConsumerDefinition("widget-actions-v1")
	filter := widget.EventFilter
	source, sourceOK := filter["source"].(bson.M)
	typeFilter, typeOK := filter["type"].(bson.M)
	if !sourceOK || !typeOK || filter["channelID"] == nil {
		t.Fatalf("widget filter = %#v", filter)
	}
	live, ok := typeFilter["$nin"].(bson.A)
	if !ok || len(live) != 7 {
		t.Fatalf("widget live exclusions = %#v", typeFilter["$nin"])
	}
	if excludes, ok := source["$in"].(bson.A); !ok || len(excludes) != 2 {
		t.Fatalf("widget sources = %#v", source)
	}
	defense, _ := FindConsumerDefinition("follow-defense-v1")
	if defense.EventFilter["source"] != "twitch-eventsub" || defense.EventFilter["metadata.durableDefenseHandled"] != true {
		t.Fatalf("defense filter = %#v", defense.EventFilter)
	}
	chat, _ := FindConsumerDefinition("chat-announcements-v1")
	if chat.EventFilter["metadata.durableChatHandled"] != true || chat.EventFilter["$or"] == nil {
		t.Fatalf("chat filter = %#v", chat.EventFilter)
	}
	plan, _ := FindConsumerDefinition("polar-plan-v1")
	if plan.Topics[0] != "domain" || plan.Policy().AdminReplay != true {
		t.Fatalf("plan definition = %#v", plan)
	}
	if _, ok := FindConsumerDefinition("unknown"); ok {
		t.Fatal("unknown consumer resolved")
	}
}
