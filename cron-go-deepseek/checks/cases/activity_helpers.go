package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/checks/lab"
)

const (
	activityStreamActivitiesCollection   = "stream_activities"
	activityStreamAggregatesCollection   = "stream_activity_aggregates"
	activityStreamStatesCollection       = "stream_activity_states"
	activityDashboardDailiesCollection   = "dashboard_activity_dailies"
	activityDashboardSummariesCollection = "dashboard_activity_summaries"
	activityDashboardStatesCollection    = "stream_activity_states"
	activityDashboardInsightsCollection  = "dashboard_insights"
	activityStreamSessionsCollection     = "streamsessions"
	activityStreamSnapshotsCollection    = "streamviewersnapshots"
	activityDomainEventsCollection       = "domain_events"
	activityRaidHistoryCollection        = "raid_analytics_histories"
	activityRaidSummaryCollection        = "raid_analytics_summaries"
	activityRaidSessionCollection        = "raid_sessions"
	activityRaidFollowerCollection       = "raid_followers"
	activityTelemetryInboxKey            = "observability:v1:inbox"
	activityTelemetryOverflowKey         = "observability:v1:overflow"
	activityRaidHealthIndexName          = "nextRefreshAt_1_leaseUntil_1"
	activityDashboardStateID             = "dashboard-daily-v1"
	activityStreamStateID                = "projector-v1"

	activityDryRunDashboardActivityString = "Dashboard activity: bounded metadata batches and cached 7/30-day ranks"
	activityDryRunRaidAnalyticsString     = "Raid analytics: one channel per pass, bounded follow-count refresh"
	activityDryRunRaidSessionsString      = `{"worker":"raid-sessions","batchSize":200}`
	activityDryRunStreamActivityString    = "Stream activity: bounded 500-event batches"
)

type activityFailure string

func (f activityFailure) Error() string { return string(f) }

type activityCase struct {
	ctx context.Context
	s   *lab.Suite
}

func (a *activityCase) fail(format string, args ...any) {
	panic(activityFailure(fmt.Sprintf(format, args...)))
}

func activityRunCase(ctx context.Context, s *lab.Suite, fn func(*activityCase)) error {
	return sharedRunCase[*activityCase, activityFailure](&activityCase{ctx: ctx, s: s}, fn)
}

type activityTelemetryMetric struct {
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Outcome string  `json:"outcome"`
	Count   int64   `json:"count"`
	Sum     float64 `json:"sum"`
	Max     float64 `json:"max"`
}

type activityTelemetryEnvelope struct {
	Service string                    `json:"service"`
	Metrics []activityTelemetryMetric `json:"metrics"`
}

func activityAssertDryRun(a *activityCase, expected string) {
	res, err := a.s.RunDryRun(a.ctx, nil)
	if err != nil {
		a.fail("dry-run framework error: %v", err)
	}
	if !res.OK() || res.ExitCode != 0 {
		a.fail("dry-run exit=%d timedOut=%v stderr=%s", res.ExitCode, res.TimedOut, res.Stderr)
	}
	if strings.TrimSpace(res.Stdout) != expected {
		a.fail("dry-run stdout=%q want %q", strings.TrimSpace(res.Stdout), expected)
	}
	names, err := a.s.DB.ListCollectionNames(a.ctx, bson.D{})
	if err != nil {
		a.fail("list collections after dry-run: %v", err)
	}
	if len(names) != 0 {
		a.fail("dry-run created Mongo collections: %v", names)
	}
}

func activityRunOnceExit(a *activityCase, wantExit int) lab.Result {
	return sharedRunOnce(a.ctx, a.s, nil, wantExit, a.fail)
}

func activityClearTelemetry(a *activityCase) {
	if err := a.s.Redis.Del(a.ctx, activityTelemetryInboxKey, activityTelemetryOverflowKey).Err(); err != nil {
		a.fail("clear telemetry: %v", err)
	}
}

func activityCollectTelemetry(a *activityCase) []activityTelemetryMetric {
	raw, err := a.s.Redis.LRange(a.ctx, activityTelemetryInboxKey, 0, -1).Result()
	if err != nil {
		a.fail("read telemetry: %v", err)
	}
	out := make([]activityTelemetryMetric, 0)
	for _, item := range raw {
		var envelope activityTelemetryEnvelope
		if err := json.Unmarshal([]byte(item), &envelope); err != nil {
			a.fail("parse telemetry envelope %q: %v", item, err)
		}
		if envelope.Service != "cron" {
			continue
		}
		out = append(out, envelope.Metrics...)
	}
	return out
}

func activityMetricTotals(metrics []activityTelemetryMetric, kind, name, outcome string) (float64, int64) {
	return sharedMetricTotals(metrics, kind, name, outcome, func(metric activityTelemetryMetric) sharedMetricFields {
		return sharedMetricFields{kind: metric.Kind, name: metric.Name, outcome: metric.Outcome, sum: metric.Sum, count: metric.Count}
	})
}

func activityRequireMetric(a *activityCase, metrics []activityTelemetryMetric, kind, name, outcome string, wantSum float64) {
	sum, count := activityMetricTotals(metrics, kind, name, outcome)
	if count == 0 {
		a.fail("missing metric %s:%s[%s]: %+v", kind, name, outcome, metrics)
	}
	diff := sum - wantSum
	if diff > 1e-6 || diff < -1e-6 {
		a.fail("metric %s:%s[%s] sum=%v want %v (count=%d)", kind, name, outcome, sum, wantSum, count)
	}
}

func activityRequireMetricPresent(a *activityCase, metrics []activityTelemetryMetric, kind, name, outcome string) float64 {
	sum, count := activityMetricTotals(metrics, kind, name, outcome)
	if count == 0 {
		a.fail("missing metric %s:%s[%s]: %+v", kind, name, outcome, metrics)
	}
	return sum
}

func activityRequireNoMetric(a *activityCase, metrics []activityTelemetryMetric, kind, name, outcome string) {
	_, count := activityMetricTotals(metrics, kind, name, outcome)
	if count != 0 {
		a.fail("unexpected metric %s:%s[%s] present in %+v", kind, name, outcome, metrics)
	}
}

func activityFindOptional(a *activityCase, collection string, filter any) (bson.M, bool) {
	return sharedFindOptional(a.ctx, a.s.DB, collection, filter, a.fail)
}

func activityRequireDoc(a *activityCase, collection string, filter any) bson.M {
	doc, found := activityFindOptional(a, collection, filter)
	if !found {
		a.fail("missing %s document matching %v", collection, filter)
	}
	return doc
}

func activityDropCollections(a *activityCase, names ...string) {
	for _, name := range names {
		_ = a.s.DB.Collection(name).Drop(a.ctx)
	}
}

func activityCreateWriteBlockingCollection(a *activityCase, name string) {
	err := a.s.DB.CreateCollection(a.ctx, name, options.CreateCollection().SetValidator(bson.M{
		"activityNeverPresent": bson.M{"$exists": true},
	}))
	if err != nil {
		a.fail("create blocking collection %s: %v", name, err)
	}
}

func activityMap(value any) map[string]any {
	return sharedAsMap(value)
}

func activityArray(value any) []any {
	return sharedAsArray(value)
}

func activityNumber(value any) float64 {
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
		return 0
	}
}

func activityString(value any) string {
	text, _ := value.(string)
	return text
}

func activityBool(value any) bool {
	flag, _ := value.(bool)
	return flag
}

func activityTime(value any) (time.Time, bool) {
	return sharedUTCTime(value)
}

func activityRequireTime(a *activityCase, value any, label string) time.Time {
	got, ok := activityTime(value)
	if !ok {
		a.fail("%s is not a date: %#v", label, value)
	}
	return got
}

func activityRequireMap(a *activityCase, value any, label string) map[string]any {
	out := activityMap(value)
	if out == nil {
		a.fail("%s is not a map: %#v", label, value)
	}
	return out
}

func activityRequireArray(a *activityCase, value any, label string) []any {
	out := activityArray(value)
	if out == nil {
		a.fail("%s is not an array: %#v", label, value)
	}
	return out
}

func activityNormalize(value any) any {
	switch typed := value.(type) {
	case bson.M:
		out := make(map[string]any, len(typed))
		for key, entry := range typed {
			out[key] = activityNormalize(entry)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, entry := range typed {
			out[key] = activityNormalize(entry)
		}
		return out
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, entry := range typed {
			out[entry.Key] = activityNormalize(entry.Value)
		}
		return out
	case bson.A:
		out := make([]any, len(typed))
		for index, entry := range typed {
			out[index] = activityNormalize(entry)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, entry := range typed {
			out[index] = activityNormalize(entry)
		}
		return out
	case bson.DateTime:
		return typed.Time().UTC().Format(time.RFC3339Nano)
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	default:
		return typed
	}
}

func activityJSON(a *activityCase, value any) string {
	encoded, err := json.Marshal(activityNormalize(value))
	if err != nil {
		a.fail("marshal %#v: %v", value, err)
	}
	return string(encoded)
}

func activityInsertMany(a *activityCase, collection string, docs ...any) {
	if err := sharedInsertMany(a.ctx, a.s.DB, collection, docs); err != nil {
		a.fail("insert %d %s docs: %v", len(docs), collection, err)
	}
}

func activityUpdateOne(a *activityCase, collection string, filter, update any) {
	sharedUpdateOne(a.ctx, a.s.DB, collection, filter, update, a.fail)
}

func activityDeleteMany(a *activityCase, collection string, filter any) {
	if _, err := a.s.DB.Collection(collection).DeleteMany(a.ctx, filter); err != nil {
		a.fail("delete %s %v: %v", collection, filter, err)
	}
}

func activityCount(a *activityCase, collection string, filter any) int64 {
	return sharedCountOrFail(a.ctx, a.s.DB, collection, filter, a.fail)
}
