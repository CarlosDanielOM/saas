package roulette

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func rouletteIndexModelName(t *testing.T, model mongo.IndexModel) string {
	t.Helper()
	if model.Options == nil {
		return ""
	}
	parsed := &options.IndexOptions{}
	for _, apply := range model.Options.List() {
		if err := apply(parsed); err != nil {
			t.Fatalf("apply index option: %v", err)
		}
	}
	if parsed.Name == nil {
		return ""
	}
	return *parsed.Name
}

func TestChannelIndexModelsMatchMongooseContract(t *testing.T) {
	models := channelIndexModels()
	want := []struct {
		name string
		key  string
	}{
		{name: dueAtIndexName, key: "dueAt"},
		{name: actionDueAtIndexName, key: "actionDueAt"},
	}
	if len(models) != len(want) {
		t.Fatalf("index models = %d, want %d", len(models), len(want))
	}
	for index, model := range models {
		if got := rouletteIndexModelName(t, model); got != want[index].name {
			t.Fatalf("index %d name = %q, want %q", index, got, want[index].name)
		}
		keys, ok := model.Keys.(bson.D)
		if !ok || len(keys) != 1 {
			t.Fatalf("index %d keys = %#v, want one-field bson.D", index, model.Keys)
		}
		if keys[0].Key != want[index].key || keys[0].Value != 1 {
			t.Fatalf("index %d key = %s:%v, want %s:1", index, keys[0].Key, keys[0].Value, want[index].key)
		}
		if keys[0].Key == "_id" || want[index].key == "_id" {
			t.Fatalf("index %d must not rely on the special _id index", index)
		}
	}
	if dueAtIndexName != "dueAt_1" || actionDueAtIndexName != "actionDueAt_1" {
		t.Fatalf("index names = %q, %q", dueAtIndexName, actionDueAtIndexName)
	}
}
