package workertest

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
)

type DatabaseFunc func(context.Context, string) (*mongo.Database, error)

func (f DatabaseFunc) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	return f(ctx, caller)
}

type Step struct {
	op, collection string
	reply          bson.D
}

func Find(collection string, rows ...bson.M) Step {
	if rows == nil {
		rows = []bson.M{}
	}
	return Step{"find", collection, bson.D{{Key: "ok", Value: 1}, {Key: "cursor", Value: bson.M{
		"id": int64(0), "ns": "offline." + collection, "firstBatch": rows,
	}}}}
}

func Insert(collection string) Step {
	return Step{"insert", collection, bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 1}}}
}

func Update(collection string) Step {
	return Step{"update", collection, bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 1}, {Key: "nModified", Value: 1}}}
}

func Claim(collection string, row bson.M) Step {
	return Step{"findAndModify", collection, bson.D{{Key: "ok", Value: 1}, {Key: "value", Value: row}}}
}

// Reply answers op on collection with a raw server reply.
func Reply(op, collection string, reply bson.D) Step { return Step{op, collection, reply} }

// ClientBulk answers a client-level bulkWrite of ops operations, each
// matching and changing one document.
func ClientBulk(ops int) Step {
	results := make(bson.A, ops)
	for i := range results {
		results[i] = bson.M{"ok": 1, "idx": int32(i), "n": int32(1), "nModified": int32(1)}
	}
	return Step{"bulkWrite", "", bson.D{{Key: "ok", Value: 1}, {Key: "nErrors", Value: 0}, {Key: "nInserted", Value: 0},
		{Key: "nMatched", Value: ops}, {Key: "nModified", Value: ops}, {Key: "nUpserted", Value: 0}, {Key: "nDeleted", Value: 0},
		{Key: "cursor", Value: bson.M{"id": int64(0), "ns": "admin.$cmd.bulkWrite", "firstBatch": results}}}}
}

func Fail(op, collection string) Step {
	return Step{op, collection, bson.D{{Key: "ok", Value: 0}, {Key: "code", Value: 2}, {Key: "errmsg", Value: "storage rejected operation"}}}
}

// Script uses the driver's in-memory deployment for sequential operations.
// It checks collection and command order and retains the actual BSON filters.
func (r *Rig) Script(t *testing.T, steps ...Step) []bson.Raw {
	t.Helper()
	md := drivertest.NewMockDeployment()
	for _, s := range steps {
		md.AddResponses(s.reply)
	}
	commands := make([]bson.Raw, len(steps))
	i := 0
	opts := options.Client()
	opts.Deployment = md
	opts.SetMonitor(&event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		if e.CommandName == "endSessions" {
			return
		}
		if i >= len(steps) {
			t.Errorf("unexpected Mongo command %s", e.CommandName)
			r.stop()
			return
		}
		s := steps[i]
		commands[i] = append(bson.Raw(nil), e.Command...)
		if collection, _ := e.Command.Lookup(e.CommandName).StringValueOK(); e.CommandName != s.op || collection != s.collection {
			t.Errorf("command %d = %s %s, want %s %s", i, e.CommandName, collection, s.op, s.collection)
		}
		i++
	}})
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if i != len(steps) {
			t.Errorf("worker issued %d of %d expected Mongo commands", i, len(steps))
		}
		md.AddResponses(bson.D{{Key: "ok", Value: 1}})
		_ = client.Disconnect(context.Background())
	})
	db := client.Database("offline")
	r.Env.Mongo = DatabaseFunc(func(context.Context, string) (*mongo.Database, error) { return db, nil })
	return commands
}
