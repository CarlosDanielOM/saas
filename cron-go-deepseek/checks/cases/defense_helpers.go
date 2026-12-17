package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/checks/lab"
)

func defenseRunOK(ctx context.Context, s *lab.Suite, env map[string]string, label string) (lab.Result, error) {
	result, err := s.RunOnce(ctx, env)
	if err != nil {
		return result, fmt.Errorf("%s: run error: %w", label, err)
	}
	if result.ExitCode != 0 || result.TimedOut || !result.OK() {
		return result, fmt.Errorf("%s: exit=%d timedOut=%v stdout=%q stderr=%q", label, result.ExitCode, result.TimedOut, result.Stdout, result.Stderr)
	}
	if result.TruncatedStdout || result.TruncatedStderr {
		return result, fmt.Errorf("%s: output truncated stdout=%v stderr=%v", label, result.TruncatedStdout, result.TruncatedStderr)
	}
	if !utf8.ValidString(result.Stdout) || !utf8.ValidString(result.Stderr) {
		return result, fmt.Errorf("%s: worker output is not valid UTF-8", label)
	}
	return result, nil
}

func defenseRunDry(ctx context.Context, s *lab.Suite, env map[string]string, label string) (lab.Result, error) {
	result, err := s.RunDryRun(ctx, env)
	if err != nil {
		return result, fmt.Errorf("%s: dry-run error: %w", label, err)
	}
	if result.ExitCode != 0 || result.TimedOut || !result.OK() {
		return result, fmt.Errorf("%s: dry-run exit=%d timedOut=%v stdout=%q stderr=%q", label, result.ExitCode, result.TimedOut, result.Stdout, result.Stderr)
	}
	if result.TruncatedStdout || result.TruncatedStderr {
		return result, fmt.Errorf("%s: dry-run output truncated", label)
	}
	if !utf8.ValidString(result.Stdout) || !utf8.ValidString(result.Stderr) {
		return result, fmt.Errorf("%s: dry-run output is not valid UTF-8", label)
	}
	return result, nil
}

func defenseRunExpectExit(ctx context.Context, s *lab.Suite, env map[string]string, label string) (lab.Result, error) {
	result, err := s.RunOnce(ctx, env)
	if err != nil {
		return result, fmt.Errorf("%s: expected nonzero exit, got run error: %w", label, err)
	}
	if result.TimedOut || result.ExitCode == 0 {
		return result, fmt.Errorf("%s: expected nonzero exit, got exit=%d timedOut=%v stdout=%q stderr=%q", label, result.ExitCode, result.TimedOut, result.Stdout, result.Stderr)
	}
	if result.TruncatedStdout || result.TruncatedStderr {
		return result, fmt.Errorf("%s: output truncated", label)
	}
	if !utf8.ValidString(result.Stdout) || !utf8.ValidString(result.Stderr) {
		return result, fmt.Errorf("%s: failure output is not valid UTF-8", label)
	}
	return result, nil
}

func defenseDecodeJSON(raw string) (map[string]any, error) {
	var value map[string]any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, fmt.Errorf("invalid JSON %q: %w", raw, err)
	}
	if value == nil {
		return nil, fmt.Errorf("JSON document is null")
	}
	return value, nil
}

func defenseFindOne(ctx context.Context, collection *mongo.Collection, filter any) (bson.M, bool, error) {
	var document bson.M
	err := collection.FindOne(ctx, filter).Decode(&document)
	if err == mongo.ErrNoDocuments {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return document, true, nil
}

func defenseNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func defenseStringMap(value any, label string) (map[string]any, error) {
	mapped, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object: %#v", label, value)
	}
	return mapped, nil
}

func defenseMap(value any) bson.M {
	switch typed := value.(type) {
	case bson.M:
		return typed
	case map[string]any:
		return bson.M(typed)
	case bson.D:
		out := make(bson.M, len(typed))
		for _, entry := range typed {
			out[entry.Key] = entry.Value
		}
		return out
	default:
		return nil
	}
}

func defenseArray(value any) []any {
	switch typed := value.(type) {
	case bson.A:
		return []any(typed)
	case []any:
		return typed
	default:
		return nil
	}
}

func defenseTime(value any) (time.Time, bool) {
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

func defenseJSONNumber(value any) (float64, bool) {
	typed, ok := value.(float64)
	return typed, ok
}

func defenseApprox(actual, expected, tolerance float64) bool {
	difference := actual - expected
	if difference < 0 {
		difference = -difference
	}
	return difference <= tolerance
}

func defenseActionDocID(channelID, eventID, kind string) string {
	encoded, _ := json.Marshal([]string{channelID, eventID, kind})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func defenseVariationKey(channelID, term string) string {
	normalized := strings.ToLower(strings.TrimSpace(term))
	encoded, _ := json.Marshal([]string{channelID, normalized, "spelling-variants-v1"})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func defenseUsageMarkerKey(channelID, externalID string) string {
	sum := sha256.Sum256([]byte(externalID))
	return "twitch:" + channelID + ":ai:usage-local:" + hex.EncodeToString(sum[:])
}

func defenseZScore(ctx context.Context, client *redis.Client, key, member string) (float64, bool, error) {
	score, err := client.ZScore(ctx, key, member).Result()
	if err == redis.Nil {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return score, true, nil
}

func defenseKeyType(ctx context.Context, client *redis.Client, key string) (string, error) {
	return client.Type(ctx, key).Result()
}

func defenseRequireStringContains(text, needle, label string) error {
	if !utf8.ValidString(text) {
		return fmt.Errorf("%s: output is not valid UTF-8", label)
	}
	if !strings.Contains(text, needle) {
		return fmt.Errorf("%s: expected output to contain %q, got %q", label, needle, text)
	}
	return nil
}

func defenseRequireTimeNear(label string, actual time.Time, start, end time.Time, leeway time.Duration) error {
	if actual.IsZero() {
		return fmt.Errorf("%s: timestamp is zero", label)
	}
	if actual.Before(start.Add(-leeway)) || actual.After(end.Add(leeway)) {
		return fmt.Errorf("%s: timestamp %s outside [%s, %s] (leeway %s)", label, actual.UTC().Format(time.RFC3339Nano), start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), leeway)
	}
	return nil
}
