package commands

import (
	"testing"

	"dimacron/internal/ast"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestCommandAuthorization(t *testing.T) {
	named := bson.M{"user": bson.M{"id": "12", "login": "Test_1"}}
	mod := bson.M{"role": "mod"}
	everyone := bson.M{"role": "everyone"}
	not := func(x any) bson.M { return bson.M{"not": x} }
	and := func(a, b any) bson.M { return bson.M{"and": bson.A{a, b}} }
	or := func(a, b any) bson.M { return bson.M{"or": bson.A{a, b}} }
	p := ast.NewIdentity(7, []string{"mod"}, "12", "")
	missing := ast.NewIdentity(7, p.Tags, "", "")
	owner := ast.BroadcasterIdentity()
	decimal, err := bson.ParseDecimal128("3")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, origin  string
		who           ast.Identity
		policy, level any
		want          bool
	}{
		{"authored", "authored", missing, not(everyone), 10, true},
		{"omitted", "", owner, everyone, 1, false},
		{"level", "llm", p, nil, "8x", false},
		{"legacy", "chat", p, nil, 7, true},
		{"invalid overrides level", "llm", owner, or(everyone, bson.M{"role": "fake"}), 1, false},
		{"unknown not", "llm", missing, not(named), 1, false},
		{"unknown or", "llm", missing, or(named, mod), 10, true},
		{"named over role", "chat", p, and(named, not(mod)), 10, true},
		{"excluded", "chat", p, and(mod, not(named)), 1, false},
		{"role over default", "chat", p, and(mod, not(everyone)), 1, true},
		{"valid owner", "chat", owner, not(named), 1, true},
		{"nested unknown", "llm", missing, not(and(named, bson.M{"level": 5})), 1, false},
		{"too deep", "chat", owner, not(not(not(not(everyone)))), 1, false},
		{"invalid level", "chat", owner, bson.M{"level": "3"}, 1, false},
		{"decimal object", "chat", owner, bson.M{"level": decimal}, 1, false},
		{"extra fields", "chat", owner, bson.M{"role": "mod", "nested": nil}, 1, false},
	} {
		if got := allowed(tc.origin, tc.who, tc.policy, tc.level); got != tc.want {
			t.Errorf("%s = %t", tc.name, got)
		}
	}
	leaves := bson.A{}
	for range 25 {
		leaves = append(leaves, everyone)
	}
	if allowed("llm", owner, bson.M{"or": leaves}, 0) {
		t.Fatal("oversized expression granted")
	}
}
