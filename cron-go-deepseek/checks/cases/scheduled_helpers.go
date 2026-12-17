package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/checks/lab"
)

type scheduledFailure string

func (f scheduledFailure) Error() string { return string(f) }

type scheduledCase struct {
	ctx context.Context
	s   *lab.Suite
}

func (c *scheduledCase) scheduledFail(format string, args ...any) {
	panic(scheduledFailure(fmt.Sprintf(format, args...)))
}

func scheduledRunCase(ctx context.Context, s *lab.Suite, fn func(*scheduledCase)) (err error) {
	c := &scheduledCase{ctx: ctx, s: s}
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(scheduledFailure); ok {
				err = failure
				return
			}
			panic(recovered)
		}
	}()
	fn(c)
	return nil
}

func scheduledEnv(overrides map[string]string) map[string]string {
	out := make(map[string]string, len(overrides))
	for key, value := range overrides {
		out[key] = value
	}
	return out
}

func scheduledRequireResult(c *scheduledCase, res lab.Result, err error, label string, wantExit int) lab.Result {
	if err != nil {
		c.scheduledFail("%s framework error: %v", label, err)
	}
	if res.TimedOut {
		c.scheduledFail("%s timed out after %s (stdout=%s stderr=%s)", label, res.Duration, res.Stdout, res.Stderr)
	}
	if res.ExitCode != wantExit {
		c.scheduledFail("%s exit=%d want=%d stdout=%s stderr=%s", label, res.ExitCode, wantExit, res.Stdout, res.Stderr)
	}
	if res.TruncatedStdout || res.TruncatedStderr {
		c.scheduledFail("%s output truncated (stdout=%v stderr=%v)", label, res.TruncatedStdout, res.TruncatedStderr)
	}
	if !utf8.ValidString(res.Stdout) || !utf8.ValidString(res.Stderr) {
		c.scheduledFail("%s output is not valid UTF-8", label)
	}
	return res
}

func scheduledRunOnce(c *scheduledCase, env map[string]string, wantExit int) lab.Result {
	res, err := c.s.RunOnce(c.ctx, env)
	return scheduledRequireResult(c, res, err, "worker", wantExit)
}

func scheduledRunDryRunExact(c *scheduledCase, env map[string]string, expected string) lab.Result {
	res, err := c.s.RunDryRun(c.ctx, env)
	res = scheduledRequireResult(c, res, err, "dry-run", 0)
	if strings.TrimSpace(res.Stderr) != "" {
		c.scheduledFail("dry-run wrote stderr=%q", res.Stderr)
	}
	if got := strings.TrimSpace(res.Stdout); got != expected {
		c.scheduledFail("dry-run stdout mismatch\n--- got ---\n%s\n--- want ---\n%s", got, expected)
	}
	return res
}

func scheduledRequireNoCollections(c *scheduledCase) {
	names, err := c.s.DB.ListCollectionNames(c.ctx, bson.D{})
	if err != nil {
		c.scheduledFail("list collections: %v", err)
	}
	if len(names) != 0 {
		c.scheduledFail("unexpected Mongo collections: %v", names)
	}
}

func scheduledRedisKeys(c *scheduledCase) []string {
	keys := make([]string, 0)
	cursor := uint64(0)
	for {
		page, next, err := c.s.Redis.Scan(c.ctx, cursor, "*", 100).Result()
		if err != nil {
			c.scheduledFail("redis scan: %v", err)
		}
		keys = append(keys, page...)
		if next == 0 || next == cursor {
			break
		}
		cursor = next
	}
	return keys
}

func scheduledRequireRedisEmpty(c *scheduledCase) {
	size, err := c.s.Redis.DBSize(c.ctx).Result()
	if err != nil {
		c.scheduledFail("redis dbsize: %v", err)
	}
	if size != 0 {
		keys := scheduledRedisKeys(c)
		c.scheduledFail("dry-run/config-failure side effect in Redis: %d keys %v", size, keys)
	}
}

func scheduledAssertDryRunClean(c *scheduledCase) {
	scheduledRequireNoCollections(c)
	scheduledRequireRedisEmpty(c)
}

func scheduledReset(c *scheduledCase) {
	names, err := c.s.DB.ListCollectionNames(c.ctx, bson.D{})
	if err != nil {
		c.scheduledFail("list collections before reset: %v", err)
	}
	for _, name := range names {
		if err := c.s.DB.Collection(name).Drop(c.ctx); err != nil {
			c.scheduledFail("drop collection %s: %v", name, err)
		}
	}
	if err := c.s.Redis.FlushDB(c.ctx).Err(); err != nil {
		c.scheduledFail("flush redis: %v", err)
	}
}

func scheduledInsert(c *scheduledCase, collection string, docs ...any) {
	if len(docs) == 0 {
		return
	}
	if _, err := c.s.DB.Collection(collection).InsertMany(c.ctx, docs); err != nil {
		c.scheduledFail("insert %d docs into %s: %v", len(docs), collection, err)
	}
}

func scheduledFindOne(c *scheduledCase, collection string, filter any) (bson.M, bool) {
	var doc bson.M
	err := c.s.DB.Collection(collection).FindOne(c.ctx, filter).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false
	}
	if err != nil {
		c.scheduledFail("find %s %v: %v", collection, filter, err)
	}
	return doc, true
}

func scheduledRequireDoc(c *scheduledCase, collection string, filter any) bson.M {
	doc, found := scheduledFindOne(c, collection, filter)
	if !found {
		c.scheduledFail("missing %s document matching %v", collection, filter)
	}
	return doc
}

func scheduledCount(c *scheduledCase, collection string, filter any) int64 {
	count, err := c.s.DB.Collection(collection).CountDocuments(c.ctx, filter)
	if err != nil {
		c.scheduledFail("count %s %v: %v", collection, filter, err)
	}
	return count
}

// scheduledActivityLogsCollection is the TS Mongoose collection name for the
// ActivityLog model. Keep the literal in test code independent of production.
const scheduledActivityLogsCollection = "activity_logs"

const scheduledActivityLogsSentinelID = "scheduled-activity-logs-sentinel"
const scheduledActivityLogsSentinelChannel = "scheduled-activity-logs-sentinel-channel"
const scheduledActivityLogsSentinelText = "sentinel ñ😀 e\u0301 你好"

func scheduledSeedActivityLogsSentinel(c *scheduledCase) {
	at := time.Now().UTC()
	scheduledInsert(c, scheduledActivityLogsCollection, bson.D{
		{Key: "_id", Value: scheduledActivityLogsSentinelID},
		{Key: "at", Value: bson.DateTime(at.UnixMilli())},
		{Key: "channelID", Value: scheduledActivityLogsSentinelChannel},
		{Key: "kind", Value: "system"},
		{Key: "name", Value: "scheduled-sentinel"},
		{Key: "outcome", Value: "ok"},
		{Key: "reason", Value: ""},
		{Key: "actorID", Value: ""},
		{Key: "actorLogin", Value: ""},
		{Key: "actorName", Value: ""},
		{Key: "text", Value: scheduledActivityLogsSentinelText},
		{Key: "ref", Value: ""},
		{Key: "durationMs", Value: int64(0)},
		{Key: "data", Value: bson.M{}},
		{Key: "service", Value: "cron"},
		{Key: "expiresAt", Value: bson.DateTime(at.Add(30 * 24 * time.Hour).UnixMilli())},
	})
}

func scheduledRequireActivityLogsCount(c *scheduledCase, label string, want int64) {
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{}); got != want {
		c.scheduledFail("%s: activity_logs rows=%d want=%d", label, got, want)
	}
}

func scheduledRequireActivityLogsOnlySentinel(c *scheduledCase, label string) {
	if got := scheduledCount(c, scheduledActivityLogsCollection, bson.M{}); got != 1 {
		c.scheduledFail("%s: activity_logs rows=%d want=1 sentinel row", label, got)
	}
	doc := scheduledRequireDoc(c, scheduledActivityLogsCollection, bson.M{"_id": scheduledActivityLogsSentinelID})
	if doc["channelID"] != scheduledActivityLogsSentinelChannel ||
		doc["kind"] != "system" ||
		doc["name"] != "scheduled-sentinel" ||
		doc["text"] != scheduledActivityLogsSentinelText {
		c.scheduledFail("%s: sentinel activity_logs row changed: %+v", label, doc)
	}
}

func scheduledObjectID(c *scheduledCase, hex string) bson.ObjectID {
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		c.scheduledFail("object id %q: %v", hex, err)
	}
	return id
}

func scheduledJSON(c *scheduledCase, value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		c.scheduledFail("marshal JSON: %v", err)
	}
	return string(encoded)
}

type scheduledLogLine struct {
	Level     string         `json:"level"`
	Timestamp string         `json:"timestamp"`
	Platform  string         `json:"platform"`
	ChannelID string         `json:"channelId"`
	Data      map[string]any `json:"data"`
}

func scheduledParseLogs(c *scheduledCase, res lab.Result) []scheduledLogLine {
	lines := make([]scheduledLogLine, 0)
	for _, stream := range []string{res.Stdout, res.Stderr} {
		for _, raw := range strings.Split(stream, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			var entry scheduledLogLine
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				c.scheduledFail("non-JSON worker log line %q: %v", line, err)
			}
			if entry.Level == "" || entry.Data == nil {
				c.scheduledFail("unexpected worker output line %q", line)
			}
			lines = append(lines, entry)
		}
	}
	return lines
}

func scheduledMatchingLogs(logs []scheduledLogLine, level, worker, message string) []scheduledLogLine {
	out := make([]scheduledLogLine, 0)
	for _, entry := range logs {
		if entry.Level != level {
			continue
		}
		if worker != "" && scheduledLogString(entry, "worker") != worker {
			continue
		}
		if scheduledLogString(entry, "message") != message {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func scheduledRequireLog(c *scheduledCase, logs []scheduledLogLine, level, worker, message string) scheduledLogLine {
	matches := scheduledMatchingLogs(logs, level, worker, message)
	if len(matches) == 0 {
		c.scheduledFail("missing log level=%s worker=%s message=%q in %+v", level, worker, message, logs)
	}
	return matches[0]
}

func scheduledLogString(entry scheduledLogLine, key string) string {
	value, ok := entry.Data[key]
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return text
}

func scheduledRequireStringField(c *scheduledCase, entry scheduledLogLine, key, want string) {
	raw, ok := entry.Data[key]
	if !ok {
		c.scheduledFail("log missing field %q: %+v", key, entry)
	}
	text, ok := raw.(string)
	if !ok {
		c.scheduledFail("log field %q is not a string: %#v", key, raw)
	}
	if want != "" && text != want {
		c.scheduledFail("log field %q = %q want %q", key, text, want)
	}
}

func scheduledRequireStringContains(c *scheduledCase, entry scheduledLogLine, key, fragment string) {
	raw, ok := entry.Data[key]
	if !ok {
		c.scheduledFail("log missing field %q: %+v", key, entry)
	}
	text, ok := raw.(string)
	if !ok {
		c.scheduledFail("log field %q is not a string: %#v", key, raw)
	}
	if !strings.Contains(text, fragment) {
		c.scheduledFail("log field %q = %q does not contain %q", key, text, fragment)
	}
}

func scheduledRequireNumberField(c *scheduledCase, entry scheduledLogLine, key string, want float64) {
	raw, ok := entry.Data[key]
	if !ok {
		c.scheduledFail("log missing field %q: %+v", key, entry)
	}
	var number float64
	switch typed := raw.(type) {
	case float64:
		number = typed
	case int:
		number = float64(typed)
	case int64:
		number = float64(typed)
	default:
		c.scheduledFail("log field %q is not numeric: %#v", key, raw)
	}
	if math.Abs(number-want) > 1e-9 {
		c.scheduledFail("log field %q = %v want %v", key, number, want)
	}
}

func scheduledRedisGet(c *scheduledCase, key string) (string, bool) {
	value, err := c.s.Redis.Get(c.ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false
	}
	if err != nil {
		c.scheduledFail("redis get %s: %v", key, err)
	}
	return value, true
}

func scheduledRedisRequireString(c *scheduledCase, key, want string) {
	value, found := scheduledRedisGet(c, key)
	if !found {
		c.scheduledFail("redis key %s is missing, want %q", key, want)
	}
	if value != want {
		c.scheduledFail("redis key %s = %q want %q", key, value, want)
	}
}

func scheduledRedisRequireAbsent(c *scheduledCase, key string) {
	if value, found := scheduledRedisGet(c, key); found {
		c.scheduledFail("redis key %s unexpectedly exists with %q", key, value)
	}
}
