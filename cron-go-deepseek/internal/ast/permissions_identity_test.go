package ast

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestUserIdentitySerializationAndPermissions(t *testing.T) {
	identity := CreateUserIdentity(7, []string{"mod", "sub", "mod", "nope"}, "12345", "User123")
	wantTags := []string{"mod", "sub", "everyone"}
	if !reflect.DeepEqual(identity.Tags, wantTags) || identity.UserID != "12345" || identity.Login != "user123" {
		t.Fatalf("identity = %#v", identity)
	}
	encoded, err := json.Marshal(SerializeUserIdentity(identity))
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"level":7,"tags":["mod","sub","everyone"],"userId":"12345","login":"user123"}`
	if string(encoded) != wantJSON {
		t.Fatalf("serialized identity = %s, want %s", encoded, wantJSON)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	roundTrip := ParseUserIdentity(decoded, 1)
	if roundTrip.Level != 7 || !reflect.DeepEqual(roundTrip.Tags, wantTags) ||
		roundTrip.UserID != "12345" || roundTrip.Login != "user123" {
		t.Fatalf("round-trip identity = %#v", roundTrip)
	}
	fromStruct := ParseUserIdentity(SerializeUserIdentity(identity), 1)
	if !reflect.DeepEqual(fromStruct, roundTrip) {
		t.Fatalf("struct round-trip = %#v, want %#v", fromStruct, roundTrip)
	}

	broadcaster := CreateBroadcasterIdentity()
	if broadcaster.Level != BroadcasterUserLevel || !reflect.DeepEqual(broadcaster.Tags, []string{"broadcaster", "everyone"}) {
		t.Fatalf("broadcaster identity = %#v", broadcaster)
	}
	if plain := CreateDefaultIdentity(); plain.Level != 1 || !reflect.DeepEqual(plain.Tags, []string{"everyone"}) {
		t.Fatalf("default identity = %#v", plain)
	}

	for _, bad := range []any{nil, "mod", 7, map[string]any{}, map[string]any{"level": "nine"}, map[string]any{"level": 3, "tags": "sub"}} {
		parsed := ParseUserIdentity(bad, 3)
		if parsed.Level != 3 || !reflect.DeepEqual(parsed.Tags, []string{"everyone"}) {
			t.Fatalf("garbage identity %#v = %#v", bad, parsed)
		}
	}
	if parsed := ParseUserIdentity(map[string]any{"level": float64(99), "tags": []any{"vip", "nope"}, "userId": "bad", "login": "Bad Login"}, 1); parsed.Level != 10 ||
		!reflect.DeepEqual(parsed.Tags, []string{"vip", "everyone"}) || parsed.UserID != "" || parsed.Login != "" {
		t.Fatalf("sanitized identity = %#v", parsed)
	}
	if parsed := ParseUserIdentity(map[string]any{"level": float64(-5)}, 1); parsed.Level != 1 {
		t.Fatalf("low level identity = %#v", parsed)
	}

	viewer := CreateUserIdentity(1, nil, "42", "viewer")
	mod := CreateUserIdentity(7, []string{"mod"}, "42", "viewer")
	authored := &CommandExecutionAuthorization{Origin: "authored", Identity: CreateBroadcasterIdentity()}
	if CommandExecutionAllowed(nil, "1", nil) {
		t.Fatal("nil authorization allowed")
	}
	if !CommandExecutionAllowed(map[string]any{"bogus": true}, "1", authored) {
		t.Fatal("authored authorization did not bypass command policy")
	}
	chat := &CommandExecutionAuthorization{Origin: "chat", Identity: viewer}
	llm := &CommandExecutionAuthorization{Origin: "llm", Identity: mod}
	if CommandExecutionAllowed(nil, "7", chat) {
		t.Fatal("viewer passed level 7 gate")
	}
	if !CommandExecutionAllowed(nil, "7", llm) {
		t.Fatal("mod failed level 7 gate")
	}
	withoutOrigin := &CommandExecutionAuthorization{Identity: mod}
	if !CommandExecutionAllowed(nil, "7", withoutOrigin) {
		t.Fatal("non-nil authorization without authored origin should evaluate identity")
	}
}
