package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

type gameFailure string

func (f gameFailure) Error() string { return string(f) }

type gameCase struct {
	ctx context.Context
	s   *lab.Suite
}

func gameRunCase(ctx context.Context, s *lab.Suite, fn func(*gameCase)) error {
	return sharedRunCase[*gameCase, gameFailure](&gameCase{ctx: ctx, s: s}, fn)
}

func (g *gameCase) fail(format string, args ...any) {
	panic(gameFailure(fmt.Sprintf(format, args...)))
}

func (g *gameCase) runOnce(wantExit int) lab.Result {
	return sharedRunOnce(g.ctx, g.s, nil, wantExit, g.fail)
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
	if err := sharedInsertMany(g.ctx, g.s.DB, collection, docs); err != nil {
		g.fail("insert %d %s docs: %v", len(docs), collection, err)
	}
}

func (g *gameCase) updateOne(collection string, filter, update any) {
	sharedUpdateOne(g.ctx, g.s.DB, collection, filter, update, g.fail)
}

func (g *gameCase) find(collection string, filter any) (bson.M, bool) {
	return sharedFindOptional(g.ctx, g.s.DB, collection, filter, g.fail)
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
	return sharedCountOrFail(g.ctx, g.s.DB, collection, filter, g.fail)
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
	return sharedMetricTotals(metrics, kind, name, outcome, func(metric gameMetric) sharedMetricFields {
		return sharedMetricFields{kind: metric.Kind, name: metric.Name, outcome: metric.Outcome, sum: metric.Sum, count: metric.Count}
	})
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
