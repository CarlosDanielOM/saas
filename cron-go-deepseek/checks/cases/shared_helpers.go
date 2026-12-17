package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/checks/lab"
)

// sharedRunCase invokes one fixture case and converts its private failure panic
// type into the error returned to lab. Other panics propagate unchanged.
func sharedRunCase[C any, F error](c C, fn func(C)) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(F); ok {
				err = failure
				return
			}
			panic(recovered)
		}
	}()
	fn(c)
	return nil
}

type sharedMetricFields struct {
	kind, name, outcome string
	sum                 float64
	count               int64
}

func sharedMetricTotals[M any](metrics []M, kind, name, outcome string, fields func(M) sharedMetricFields) (float64, int64) {
	var sum float64
	var count int64
	for _, metric := range metrics {
		entry := fields(metric)
		if entry.kind == kind && entry.name == name && entry.outcome == outcome {
			sum += entry.sum
			count += entry.count
		}
	}
	return sum, count
}

func sharedAsMap(value any) map[string]any {
	switch typed := value.(type) {
	case bson.M:
		return map[string]any(typed)
	case map[string]any:
		return typed
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, entry := range typed {
			out[entry.Key] = entry.Value
		}
		return out
	default:
		return nil
	}
}

func sharedAsArray(value any) []any {
	switch typed := value.(type) {
	case bson.A:
		return []any(typed)
	case []any:
		return typed
	default:
		return nil
	}
}

func sharedUTCTime(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed.UTC(), true
	case *time.Time:
		if typed == nil {
			return time.Time{}, false
		}
		return typed.UTC(), true
	case bson.DateTime:
		return typed.Time().UTC(), true
	default:
		return time.Time{}, false
	}
}

func sharedCloseServer(server *httptest.Server) {
	if server != nil {
		server.Close()
	}
}

func sharedRunOnce(ctx context.Context, s *lab.Suite, env map[string]string, wantExit int, fail func(string, ...any)) lab.Result {
	res, err := s.RunOnce(ctx, env)
	if err != nil {
		fail("worker framework error: %v", err)
	}
	if res.TimedOut {
		fail("worker timed out after %s", res.Duration)
	}
	if res.ExitCode != wantExit {
		fail("worker exit=%d want=%d stdout=%s stderr=%s", res.ExitCode, wantExit, res.Stdout, res.Stderr)
	}
	return res
}

func sharedInsertMany(ctx context.Context, db *mongo.Database, collection string, docs []any) error {
	if len(docs) == 0 {
		return nil
	}
	_, err := db.Collection(collection).InsertMany(ctx, docs)
	return err
}

func sharedUpdateOne(ctx context.Context, db *mongo.Database, collection string, filter, update any, fail func(string, ...any)) {
	result, err := db.Collection(collection).UpdateOne(ctx, filter, update)
	if err != nil {
		fail("update %s %v: %v", collection, filter, err)
		return
	}
	if result.MatchedCount == 0 {
		fail("update %s %v matched no document", collection, filter)
	}
}

func sharedFindOptional(ctx context.Context, db *mongo.Database, collection string, filter any, fail func(string, ...any)) (bson.M, bool) {
	var doc bson.M
	err := db.Collection(collection).FindOne(ctx, filter).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false
	}
	if err != nil {
		fail("find %s %v: %v", collection, filter, err)
		return nil, false
	}
	return doc, true
}

func sharedCountOrFail(ctx context.Context, db *mongo.Database, collection string, filter any, fail func(string, ...any)) int64 {
	count, err := db.Collection(collection).CountDocuments(ctx, filter)
	if err != nil {
		fail("count %s %v: %v", collection, filter, err)
	}
	return count
}
