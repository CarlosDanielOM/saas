package main

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestRouletteConflictIndexFixtureUsesDistinctNameAndNonIdKey(t *testing.T) {
	if gameRouletteConflictField == "_id" || gameRouletteConflictField == "dueAt" || gameRouletteConflictField == "actionDueAt" {
		t.Fatalf("conflict field %q collides with the worker index keys", gameRouletteConflictField)
	}
	for _, name := range []string{gameRouletteDueAtIndexName, gameRouletteActionDueAtIndexName} {
		if name != "dueAt_1" && name != "actionDueAt_1" {
			t.Fatalf("conflict index name = %q", name)
		}
		model := gameRouletteConflictIndexModel(name)
		keys, ok := model.Keys.(bson.D)
		if !ok || len(keys) != 1 || keys[0].Key != gameRouletteConflictField || keys[0].Value != 1 {
			t.Fatalf("%s conflict keys = %#v", name, model.Keys)
		}
		parsed := &options.IndexOptions{}
		if model.Options == nil {
			t.Fatalf("%s conflict options missing", name)
		}
		for _, apply := range model.Options.List() {
			if err := apply(parsed); err != nil {
				t.Fatalf("%s apply option: %v", name, err)
			}
		}
		if parsed.Name == nil || *parsed.Name != name {
			t.Fatalf("%s conflict index name = %#v", name, parsed.Name)
		}
	}
}
