package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/checks/lab"
)

type gameFailure string

func (f gameFailure) Error() string { return string(f) }

type gameCase struct {
	ctx context.Context
	s   *lab.Suite
}

func gameRunCase(ctx context.Context, s *lab.Suite, fn func(*gameCase)) (err error) {
	g := &gameCase{ctx: ctx, s: s}
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(gameFailure); ok {
				err = failure
				return
			}
			panic(recovered)
		}
	}()
	fn(g)
	return nil
}

func (g *gameCase) fail(format string, args ...any) {
	panic(gameFailure(fmt.Sprintf(format, args...)))
}

func (g *gameCase) runOnce(wantExit int) lab.Result {
	res, err := g.s.RunOnce(g.ctx, nil)
	if err != nil {
		g.fail("worker framework error: %v", err)
	}
	if res.TimedOut {
		g.fail("worker timed out after %s", res.Duration)
	}
	if res.ExitCode != wantExit {
		g.fail("worker exit=%d want=%d stdout=%s stderr=%s", res.ExitCode, wantExit, res.Stdout, res.Stderr)
	}
	return res
}

func (g *gameCase) runDryRun(want string) lab.Result {
	res, err := g.s.RunDryRun(g.ctx, nil)
	if err != nil {
		g.fail("dry-run framework error: %v", err)
	}
	if !res.OK() || res.ExitCode != 0 {
		g.fail("dry-run exit=%d timedOut=%v stderr=%s", res.ExitCode, res.TimedOut, res.Stderr)
	}
	if got := strings.TrimSpace(res.Stdout); got != want {
		g.fail("dry-run stdout=%q want %q", got, want)
	}
	return res
}

func (g *gameCase) listCollections() []string {
	names, err := g.s.DB.ListCollectionNames(g.ctx, bson.D{})
	if err != nil {
		g.fail("list collections: %v", err)
	}
	return names
}

func (g *gameCase) requireNoCollections() {
	if names := g.listCollections(); len(names) != 0 {
		g.fail("expected no Mongo collections, found %v", names)
	}
}

func (g *gameCase) insertOne(collection string, doc any) {
	if _, err := g.s.DB.Collection(collection).InsertOne(g.ctx, doc); err != nil {
		g.fail("insert %s: %v", collection, err)
	}
}

func (g *gameCase) insertMany(collection string, docs ...any) {
	if len(docs) == 0 {
		return
	}
	if _, err := g.s.DB.Collection(collection).InsertMany(g.ctx, docs); err != nil {
		g.fail("insert %d %s docs: %v", len(docs), collection, err)
	}
}

func (g *gameCase) updateOne(collection string, filter, update any) {
	result, err := g.s.DB.Collection(collection).UpdateOne(g.ctx, filter, update)
	if err != nil {
		g.fail("update %s %v: %v", collection, filter, err)
	}
	if result.MatchedCount == 0 {
		g.fail("update %s %v matched no document", collection, filter)
	}
}

func (g *gameCase) find(collection string, filter any) (bson.M, bool) {
	var doc bson.M
	err := g.s.DB.Collection(collection).FindOne(g.ctx, filter).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false
	}
	if err != nil {
		g.fail("find %s %v: %v", collection, filter, err)
	}
	return doc, true
}

func (g *gameCase) requireDoc(collection string, filter any) bson.M {
	doc, found := g.find(collection, filter)
	if !found {
		g.fail("missing %s document matching %v", collection, filter)
	}
	return doc
}

func (g *gameCase) requireNoDoc(collection string, filter any) {
	if _, found := g.find(collection, filter); found {
		g.fail("unexpected %s document matching %v", collection, filter)
	}
}

func (g *gameCase) count(collection string, filter any) int64 {
	n, err := g.s.DB.Collection(collection).CountDocuments(g.ctx, filter)
	if err != nil {
		g.fail("count %s %v: %v", collection, filter, err)
	}
	return n
}

func (g *gameCase) dropCollection(collection string) {
	_ = g.s.DB.Collection(collection).Drop(g.ctx)
}

func (g *gameCase) setValidator(collection string, validator bson.M) {
	cmd := bson.D{
		{Key: "collMod", Value: collection},
		{Key: "validator", Value: validator},
	}
	if err := g.s.DB.RunCommand(g.ctx, cmd).Err(); err != nil {
		g.fail("collMod %s validator=%v: %v", collection, validator, err)
	}
}

func (g *gameCase) insertUser(channel, plan string) {
	g.insertOne("users", bson.M{
		"plan_tier": plan,
		"accounts": bson.A{
			bson.M{"type": "twitch", "id": channel, "name": "fixture-ñ😀", "actived": true},
		},
	})
}

func gameNumber(value any) float64 {
	switch typed := value.(type) {
	case int:
		return float64(typed)
	case int8:
		return float64(typed)
	case int16:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint:
		return float64(typed)
	case uint8:
		return float64(typed)
	case uint16:
		return float64(typed)
	case uint32:
		return float64(typed)
	case uint64:
		return float64(typed)
	case float32:
		return float64(typed)
	case float64:
		return typed
	default:
		return math.NaN()
	}
}

func (g *gameCase) requireNumber(doc bson.M, key, label string) float64 {
	value, ok := doc[key]
	if !ok {
		g.fail("%s missing field %q in %v", label, key, doc)
	}
	number := gameNumber(value)
	if math.IsNaN(number) {
		g.fail("%s field %q is not numeric: %#v", label, key, value)
	}
	return number
}

func (g *gameCase) requireString(doc bson.M, key, label string) string {
	value, ok := doc[key]
	if !ok {
		g.fail("%s missing field %q in %v", label, key, doc)
	}
	text, ok := value.(string)
	if !ok {
		g.fail("%s field %q is not a string: %#v", label, key, value)
	}
	return text
}

func (g *gameCase) requireBool(doc bson.M, key, label string) bool {
	value, ok := doc[key]
	if !ok {
		g.fail("%s missing field %q in %v", label, key, doc)
	}
	flag, ok := value.(bool)
	if !ok {
		g.fail("%s field %q is not a bool: %#v", label, key, value)
	}
	return flag
}

func (g *gameCase) requireMap(value any, label string) bson.M {
	switch typed := value.(type) {
	case map[string]any:
		return bson.M(typed)
	case bson.M:
		return typed
	case bson.D:
		out := make(bson.M, len(typed))
		for _, entry := range typed {
			out[entry.Key] = entry.Value
		}
		return out
	default:
		g.fail("%s is not a document: %#v", label, value)
		return nil
	}
}

func (g *gameCase) requireArray(value any, label string) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case bson.A:
		return []any(typed)
	default:
		g.fail("%s is not an array: %#v", label, value)
		return nil
	}
}

type gameMetric struct {
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Outcome string  `json:"outcome"`
	Count   int64   `json:"count"`
	Sum     float64 `json:"sum"`
}

type gameEnvelope struct {
	Service string       `json:"service"`
	Metrics []gameMetric `json:"metrics"`
}

func (g *gameCase) clearTelemetry() {
	if err := g.s.Redis.Del(g.ctx, "observability:v1:inbox", "observability:v1:overflow").Err(); err != nil {
		g.fail("clear telemetry: %v", err)
	}
}

func (g *gameCase) collectMetrics() []gameMetric {
	raw, err := g.s.Redis.LRange(g.ctx, "observability:v1:inbox", 0, -1).Result()
	if err != nil {
		g.fail("read telemetry: %v", err)
	}
	out := make([]gameMetric, 0)
	for _, item := range raw {
		var envelope gameEnvelope
		if err := json.Unmarshal([]byte(item), &envelope); err != nil {
			g.fail("parse telemetry envelope %q: %v", item, err)
		}
		if envelope.Service != "cron" {
			continue
		}
		out = append(out, envelope.Metrics...)
	}
	return out
}

func gameMetricTotals(metrics []gameMetric, kind, name, outcome string) (float64, int64) {
	var sum float64
	var count int64
	for _, metric := range metrics {
		if metric.Kind == kind && metric.Name == name && metric.Outcome == outcome {
			sum += metric.Sum
			count += metric.Count
		}
	}
	return sum, count
}

func (g *gameCase) requireMetric(metrics []gameMetric, kind, name, outcome string, wantSum float64) {
	sum, count := gameMetricTotals(metrics, kind, name, outcome)
	if count == 0 {
		g.fail("missing metric %s:%s[%s] in %+v", kind, name, outcome, metrics)
	}
	if math.Abs(sum-wantSum) > 1e-6 {
		g.fail("metric %s:%s[%s] sum=%v want %v (count=%d)", kind, name, outcome, sum, wantSum, count)
	}
}

func (g *gameCase) requireNoMetric(metrics []gameMetric, kind, name, outcome string) {
	_, count := gameMetricTotals(metrics, kind, name, outcome)
	if count != 0 {
		g.fail("unexpected metric %s:%s[%s] present in %+v", kind, name, outcome, metrics)
	}
}
