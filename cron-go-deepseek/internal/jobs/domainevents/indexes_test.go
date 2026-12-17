package domainevents

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func resolvedIndexOptions(t *testing.T, model mongo.IndexModel) *options.IndexOptions {
	t.Helper()
	resolved := &options.IndexOptions{}
	if model.Options != nil {
		for _, apply := range model.Options.List() {
			if err := apply(resolved); err != nil {
				t.Fatalf("apply index options: %v", err)
			}
		}
	}
	return resolved
}

func TestDeliveryAndCheckpointIndexModelsExactAndOrdered(t *testing.T) {
	deliveries := deliveryIndexModels()
	type expectedIndex struct {
		name   string
		keys   bson.D
		unique bool
		ttl    bool
	}
	want := map[string]expectedIndex{
		"consumer_1": {
			name: "consumer_1",
			keys: bson.D{{Key: "consumer", Value: 1}},
		},
		"topic_1": {
			name: "topic_1",
			keys: bson.D{{Key: "topic", Value: 1}},
		},
		"status_1": {
			name: "status_1",
			keys: bson.D{{Key: "status", Value: 1}},
		},
		"consumer_1_eventKey_1": {
			name:   "consumer_1_eventKey_1",
			keys:   bson.D{{Key: "consumer", Value: 1}, {Key: "eventKey", Value: 1}},
			unique: true,
		},
		"consumer_1_status_1_nextAttemptAt_1": {
			name: "consumer_1_status_1_nextAttemptAt_1",
			keys: bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "nextAttemptAt", Value: 1}},
		},
		"consumer_1_status_1_lockedUntil_1": {
			name: "consumer_1_status_1_lockedUntil_1",
			keys: bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "lockedUntil", Value: 1}},
		},
		"consumer_1_status_1_updatedAt_1__id_1": {
			name: "consumer_1_status_1_updatedAt_1__id_1",
			keys: bson.D{{Key: "consumer", Value: 1}, {Key: "status", Value: 1}, {Key: "updatedAt", Value: 1}, {Key: "_id", Value: 1}},
		},
		"expiresAt_1": {
			name: "expiresAt_1",
			keys: bson.D{{Key: "expiresAt", Value: 1}},
			ttl:  true,
		},
	}
	if len(deliveries) != len(want) {
		t.Fatalf("delivery index models = %d, want %d", len(deliveries), len(want))
	}
	seen := map[string]bool{}
	for _, model := range deliveries {
		keys, ok := model.Keys.(bson.D)
		if !ok {
			t.Fatalf("delivery keys type = %T, want ordered bson.D", model.Keys)
		}
		resolved := resolvedIndexOptions(t, model)
		if resolved.Name == nil {
			t.Fatal("delivery index has no explicit name")
		}
		name := *resolved.Name
		expected, exists := want[name]
		if !exists {
			t.Fatalf("unexpected delivery index %q keys=%#v", name, keys)
		}
		if seen[name] {
			t.Fatalf("duplicate delivery index %q", name)
		}
		seen[name] = true
		if !reflect.DeepEqual(keys, expected.keys) {
			t.Fatalf("%s keys = %#v, want %#v", name, keys, expected.keys)
		}
		unique := resolved.Unique != nil && *resolved.Unique
		if unique != expected.unique {
			t.Fatalf("%s unique = %v, want %v", name, unique, expected.unique)
		}
		hasTTL := resolved.ExpireAfterSeconds != nil
		if hasTTL != expected.ttl {
			t.Fatalf("%s TTL = %v, want %v", name, hasTTL, expected.ttl)
		}
		if expected.ttl && *resolved.ExpireAfterSeconds != 0 {
			t.Fatalf("%s expireAfterSeconds = %d, want 0", name, *resolved.ExpireAfterSeconds)
		}
	}

	checkpoints := checkpointIndexModels()
	if len(checkpoints) != 1 {
		t.Fatalf("checkpoint index models = %d, want 1", len(checkpoints))
	}
	keys, ok := checkpoints[0].Keys.(bson.D)
	if !ok {
		t.Fatalf("checkpoint keys type = %T, want ordered bson.D", checkpoints[0].Keys)
	}
	wantKeys := bson.D{{Key: "consumer", Value: 1}, {Key: "topic", Value: 1}}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Fatalf("checkpoint keys = %#v, want %#v", keys, wantKeys)
	}
	opts := resolvedIndexOptions(t, checkpoints[0])
	if opts.Unique == nil || !*opts.Unique || opts.Name == nil || *opts.Name != "consumer_1_topic_1" {
		t.Fatalf("checkpoint options = %#v", opts)
	}

	if platform.DomainEventCollection != "domain_events" ||
		platform.DomainEventDeliveryCollection != "domain_event_deliveries" ||
		platform.DomainEventCheckpointCollection != "domain_event_checkpoints" {
		t.Fatal("domain event collection names must stay plural and exact")
	}
}

type recordingIndexCreator struct {
	mu    sync.Mutex
	calls []int
}

func (c *recordingIndexCreator) CreateMany(_ context.Context, models []mongo.IndexModel, _ ...options.Lister[options.CreateIndexesOptions]) ([]string, error) {
	c.mu.Lock()
	c.calls = append(c.calls, len(models))
	c.mu.Unlock()
	return nil, nil
}

func (c *recordingIndexCreator) count() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.calls...)
}

func TestEnsureDomainEventIndexesIsIdempotentAndCreatesBothCollections(t *testing.T) {
	deliveries := &recordingIndexCreator{}
	checkpoints := &recordingIndexCreator{}
	for i := 0; i < 2; i++ {
		if err := ensureDomainEventIndexes(context.Background(), deliveries, checkpoints); err != nil {
			t.Fatalf("ensure indexes call %d: %v", i, err)
		}
	}
	if got := deliveries.count(); !reflect.DeepEqual(got, []int{8, 8}) {
		t.Fatalf("delivery index calls = %v, want [8 8]", got)
	}
	if got := checkpoints.count(); !reflect.DeepEqual(got, []int{1, 1}) {
		t.Fatalf("checkpoint index calls = %v, want [1 1]", got)
	}
}
