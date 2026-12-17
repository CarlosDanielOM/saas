package activationreminder

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func TestFirstInactiveAccountFollowsJavaScriptTruthiness(t *testing.T) {
	user := map[string]any{
		"accounts": bson.A{
			bson.M{"name": "active-bool", "actived": true},
			bson.M{"name": "active-number", "actived": int64(1)},
			bson.M{"name": "active-string", "actived": "false"},
			bson.M{"name": "missing-actived-ñ😀"},
		},
	}
	account := firstInactiveAccount(user)
	if account == nil || doc.String(account, "name") != "missing-actived-ñ😀" {
		t.Fatalf("expected first missing-actived account, got %#v", account)
	}

	user = map[string]any{
		"accounts": bson.A{
			bson.D{{Key: "name", Value: "active"}, {Key: "actived", Value: true}},
			bson.D{{Key: "name", Value: "false-ñ"}, {Key: "actived", Value: false}},
		},
	}
	account = firstInactiveAccount(user)
	if account == nil || doc.String(account, "name") != "false-ñ" {
		t.Fatalf("expected false account, got %#v", account)
	}

	for _, value := range []any{false, int(0), int64(0), "", float64(0)} {
		candidate := map[string]any{"accounts": bson.A{bson.M{"name": "inactive", "actived": value}}}
		if firstInactiveAccount(candidate) == nil {
			t.Fatalf("expected actived=%#v to be inactive", value)
		}
	}
	for _, value := range []any{true, int(1), "yes"} {
		candidate := map[string]any{"accounts": bson.A{bson.M{"name": "active", "actived": value}}}
		if firstInactiveAccount(candidate) != nil {
			t.Fatalf("expected actived=%#v to be active", value)
		}
	}
	if firstInactiveAccount(map[string]any{"accounts": "not-an-array"}) != nil {
		t.Fatal("non-array accounts must have no inactive account")
	}
}

func TestPickStringUserLanguageAndIDs(t *testing.T) {
	if got := pickString("Streamer", nil, "", "ñandú 😀"); got != "ñandú 😀" {
		t.Fatalf("pickString = %q", got)
	}
	if got := pickString("Streamer", nil, ""); got != "Streamer" {
		t.Fatalf("pickString fallback = %q", got)
	}
	if got := pickString("Streamer", false, int64(0), "x"); got != "x" {
		t.Fatalf("pickString ignores falsy values: %q", got)
	}

	if got := userLanguage(map[string]any{"language": "es"}); got != "es" {
		t.Fatalf("es language = %q", got)
	}
	for _, lang := range []any{"en", "ES", "", nil, int64(1)} {
		if got := userLanguage(map[string]any{"language": lang}); got != "en" {
			t.Fatalf("language %#v = %q, want en", lang, got)
		}
	}

	objectID, err := bson.ObjectIDFromHex("64b7a0f1c2d3e4f5a6b7c8d9")
	if err != nil {
		t.Fatalf("ObjectIDFromHex: %v", err)
	}
	if got := jsToString(objectID); got != "64b7a0f1c2d3e4f5a6b7c8d9" {
		t.Fatalf("ObjectID string = %q", got)
	}
	if got := jsToString(float64(42)); got != "42" {
		t.Fatalf("float string = %q", got)
	}
	if got := jsToString(nil); got != "undefined" {
		t.Fatalf("nil string = %q", got)
	}
}
