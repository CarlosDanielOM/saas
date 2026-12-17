package eventsub

import (
	"reflect"
	"testing"
)

func TestBuildBitsEventsubConfigMergesCustomLegacyValues(t *testing.T) {
	legacy := []map[string]any{
		{"message": "Cheer received", "minViewers": 2},
		{"enabled": false, "delay": 10, "clipEnabled": true},
		{"cheerTiers": []any{map[string]any{"id": "large", "name": "Large", "message": "Big cheer", "min_amount": 100, "max_amount": 999}}},
	}
	config := BuildBitsEventsubConfig(nil, legacy)
	if config["message"] != "Cheer received" || config["enabled"] != false || config["delay"] != 10 || config["clipEnabled"] != true {
		t.Fatalf("merged config = %#v", config)
	}
	if config["minViewers"] != 2 {
		t.Fatalf("legacy first-present minViewers fallback = %#v, want 2", config["minViewers"])
	}
	tiers := arrayValues(config["cheerTiers"])
	if len(tiers) == 0 {
		t.Fatalf("cheerTiers = %#v", config["cheerTiers"])
	}
}

func TestBuildBitsEventsubConfigKeepsCustomCanonicalOverLegacy(t *testing.T) {
	canonical := map[string]any{"message": "Canonical", "enabled": false, "delay": 5}
	legacy := []map[string]any{{"message": "Legacy", "enabled": true, "delay": 10}}
	config := BuildBitsEventsubConfig(canonical, legacy)
	if config["message"] != "Canonical" || config["enabled"] != false || config["delay"] != 5 {
		t.Fatalf("config = %#v", config)
	}
}

func TestBuildBitsEventsubConfigNonCustomCanonicalFallsBackToLegacyCustom(t *testing.T) {
	canonical := map[string]any{"message": "   ", "delay": 0}
	legacy := []map[string]any{{"message": "Legacy custom", "delay": 10}}
	config := BuildBitsEventsubConfig(canonical, legacy)
	// message canonical is whitespace (non-custom): legacy custom wins.
	if config["message"] != "Legacy custom" {
		t.Fatalf("message = %#v", config["message"])
	}
	if config["delay"] != 10 {
		t.Fatalf("delay = %#v", config["delay"])
	}
}

func TestBuildBitsEventsubConfigMultibyteMessageAndTrim(t *testing.T) {
	message := "  ¡ñandú 漢字 😀!  "
	config := BuildBitsEventsubConfig(nil, []map[string]any{{"message": message}})
	if config["message"] != message {
		t.Fatalf("message = %q, want byte-exact %q", config["message"], message)
	}
	// Whitespace-only is not a custom value; a later custom legacy message wins
	// over the earlier whitespace fallback.
	configured := BuildBitsEventsubConfig(nil, []map[string]any{
		{"message": "\u00a0\u3000\ufeff"},
		{"message": "Legacy real 😀"},
	})
	if configured["message"] != "Legacy real 😀" {
		t.Fatalf("legacy custom message = %#v", configured["message"])
	}
}

func TestBuildBitsEventsubConfigExplicitNullRules(t *testing.T) {
	// canonical null with no legacy field resolves to undefined and is omitted.
	config := BuildBitsEventsubConfig(map[string]any{"message": nil}, nil)
	if _, present := config["message"]; present {
		t.Fatalf("undefined null should be omitted: %#v", config)
	}
	// legacy null present resolves to null and is preserved.
	config = BuildBitsEventsubConfig(map[string]any{"message": nil}, []map[string]any{{"message": nil}})
	value, present := config["message"]
	if !present || value != nil {
		t.Fatalf("null/null result = %#v present=%v", value, present)
	}
}

func TestEventsubConfigFromDocAndConfigurationScore(t *testing.T) {
	document := map[string]any{
		"enabled":            false,
		"message":            "hola ñandú 😀",
		"endMessage":         "bye",
		"endEnabled":         true,
		"clipEnabled":        true,
		"temporalBanMessage": "temp",
		"cheerTiers":         []any{map[string]any{"id": "1"}},
		"delay":              5,
		"minViewers":         7,
		"todayFollows":       true,
		"status":             "enabled",
	}
	config := EventsubConfigFromDoc(document)
	if len(config) != 10 {
		t.Fatalf("config keys = %#v", config)
	}
	if _, ok := config["status"]; ok {
		t.Fatal("unrelated fields must not be copied")
	}
	// 10 + 4 + 2 + 2 + 2 + 1 + 3 + 1 + 1 + 1 = 27
	if score := ConfigurationScore(document); score != 27 {
		t.Fatalf("ConfigurationScore = %d, want 27", score)
	}
	if score := ConfigurationScore(map[string]any{"minViewers": 2, "delay": 0}); score != 0 {
		t.Fatalf("default score = %d, want 0", score)
	}
	if score := ConfigurationScore(nil); score != 0 {
		t.Fatalf("nil score = %d", score)
	}
	if len(EventsubConfigFromDoc(nil)) != 0 {
		t.Fatal("nil document config must be empty")
	}
}

func TestEventsubInsertDefaultsAreFresh(t *testing.T) {
	first := EventsubInsertDefaults()
	first["enabled"] = false
	second := EventsubInsertDefaults()
	if second["enabled"] != true {
		t.Fatal("EventsubInsertDefaults must return a fresh map")
	}
	if second["minViewers"] != int32(2) || second["delay"] != int32(0) {
		t.Fatalf("defaults = %#v", second)
	}
	defaults := InsertDefaultsForSet(map[string]any{"message": "custom", "enabled": false})
	if _, ok := defaults["message"]; ok {
		t.Fatal("explicit set field must not be in $setOnInsert")
	}
	if _, ok := defaults["enabled"]; ok {
		t.Fatal("explicit enabled false must not be overridden by default true")
	}
	if defaults["minViewers"] != int32(2) {
		t.Fatalf("missing default = %#v", defaults)
	}
	if !reflect.DeepEqual(second["cheerTiers"], []any{}) {
		t.Fatal("cheerTiers default must be an empty array")
	}
}
