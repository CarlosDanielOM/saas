package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

var streamEventsubErrorLogKeyRE = regexp.MustCompile(`^logger:twitch:global:error:[0-9]+-[0-9a-z]{4}$`)

func init() {
	lab.Register("eventsub-reconciliation", streamEventsubReconciliationCase)
}

func streamEventsubReconciliationCase(ctx context.Context, s *lab.Suite) error {
	if err := streamEventsubDisabledAndDryRunCase(ctx, s); err != nil {
		return err
	}
	if err := streamEventsubInvalidConfigCase(ctx, s); err != nil {
		return err
	}
	if err := streamEventsubLockBusyCase(ctx, s); err != nil {
		return err
	}
	return streamEventsubFailureReleasesLockCase(ctx, s)
}

func streamEventsubScanKeys(ctx context.Context, s *lab.Suite, pattern string) ([]string, error) {
	var (
		cursor uint64
		keys   []string
	)
	for {
		batch, next, err := s.Redis.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		cursor = next
		if cursor == 0 {
			return keys, nil
		}
	}
}

func streamEventsubRequireNoCacheLogs(ctx context.Context, s *lab.Suite, label string) error {
	keys, err := streamEventsubScanKeys(ctx, s, "logger:twitch:*")
	if err != nil {
		return fmt.Errorf("%s: scan cache logs: %w", label, err)
	}
	if len(keys) != 0 {
		return fmt.Errorf("%s: wrote unexpected cache log keys %v", label, keys)
	}
	return nil
}

func streamEventsubRequireDryRunConfig(ctx context.Context, s *lab.Suite, env map[string]string, want map[string]any, label string) error {
	res, err := s.RunDryRun(ctx, env)
	if err != nil {
		return fmt.Errorf("%s: framework error: %w", label, err)
	}
	if err := streamRequireOK(res, nil, label); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, label+" stdout"); err != nil {
		return err
	}
	payload, err := streamParseJSONObject(res.Stdout)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := streamRequireStringField(payload, "worker", "eventsub_reconciliation", label); err != nil {
		return err
	}
	if err := streamRequireStringField(payload, "message", "Dry run mode - resolved configuration", label); err != nil {
		return err
	}
	config := streamMap(payload["config"])
	if config == nil {
		return fmt.Errorf("%s: config is not an object", label)
	}
	for key, expected := range want {
		switch typed := expected.(type) {
		case string:
			if err := streamRequireStringField(config, key, typed, label); err != nil {
				return err
			}
		case bool:
			if err := streamRequireBoolField(config, key, typed, label); err != nil {
				return err
			}
		case int64:
			if err := streamRequireIntField(config, key, typed, label); err != nil {
				return err
			}
		case float64:
			got, ok := streamFloat(config[key])
			if !ok || got != typed {
				return fmt.Errorf("%s: config.%s = %#v, want %v", label, key, config[key], typed)
			}
		default:
			return fmt.Errorf("%s: unsupported expected type %T for %s", label, expected, key)
		}
	}
	exists, err := s.Redis.Exists(ctx, streamEventsubDefaultLockKey).Result()
	if err != nil {
		return fmt.Errorf("%s: check default lock: %w", label, err)
	}
	if exists != 0 {
		return fmt.Errorf("%s: dry-run created the default lock key", label)
	}
	return nil
}

func streamEventsubDisabledAndDryRunCase(ctx context.Context, s *lab.Suite) error {
	if err := s.Redis.Set(ctx, "stream:eventsub:sentinel", "sentinel-漢字😀", 0).Err(); err != nil {
		return fmt.Errorf("seed eventsub sentinel: %w", err)
	}
	const disabledWant = "{\n  \"worker\": \"eventsub_reconciliation\",\n  \"message\": \"EventSub reconciliation worker disabled; EVENTSUB_RECONCILIATION_ENABLED=false\",\n  \"enabled\": false\n}"
	disabledEnv := map[string]string{
		"EVENTSUB_RECONCILIATION_ENABLED":     "false",
		"EVENTSUB_RECONCILIATION_INTERVAL_MS": "not-a-number",
	}
	res, err := s.RunDryRun(ctx, disabledEnv)
	if err != nil {
		return fmt.Errorf("eventsub disabled: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "eventsub disabled"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "eventsub disabled stdout"); err != nil {
		return err
	}
	if got := strings.TrimSpace(res.Stdout); got != disabledWant {
		return fmt.Errorf("eventsub disabled stdout = %q, want %q", got, disabledWant)
	}
	if strings.Contains(res.Stdout, "Dry run mode") {
		return fmt.Errorf("disabled worker continued into dry-run config: %q", streamClip(res.Stdout))
	}
	exists, err := s.Redis.Exists(ctx, streamEventsubDefaultLockKey).Result()
	if err != nil {
		return fmt.Errorf("check disabled lock: %w", err)
	}
	if exists != 0 {
		return fmt.Errorf("disabled worker created a lock key")
	}

	defaultWant := map[string]any{
		"intervalMs":                      int64(21600000),
		"requestDelayMs":                  int64(250),
		"missingGraceMs":                  int64(43200000),
		"unhealthyCircuitBreakerRatio":    0.25,
		"unhealthyCircuitBreakerMinCount": int64(5),
		"lockKey":                         streamEventsubDefaultLockKey,
		"lockTtlSeconds":                  int64(10800),
		"runOnStart":                      true,
		"runOnce":                         true,
	}
	if err := streamEventsubRequireDryRunConfig(ctx, s, nil, defaultWant, "eventsub dry-run defaults"); err != nil {
		return err
	}
	lockKey := "lock:ñandú-漢字-😀-combining-e\u0301"
	clampEnv := map[string]string{
		"EVENTSUB_RECONCILIATION_INTERVAL_MS":         "1000",
		"EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS":    "-5",
		"EVENTSUB_RECONCILIATION_LOCK_KEY":            lockKey,
		"EVENTSUB_RECONCILIATION_LOCK_TTL_SECONDS":    "100",
		"EVENTSUB_RECONCILIATION_MISSING_GRACE_MS":    "1000",
		"EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO":     "2",
		"EVENTSUB_RECONCILIATION_UNHEALTHY_MIN_COUNT": "0",
		"EVENTSUB_RECONCILIATION_RUN_ON_START":        "false",
	}
	clampWant := map[string]any{
		"intervalMs":                      int64(3600000),
		"requestDelayMs":                  int64(0),
		"missingGraceMs":                  int64(60000),
		"unhealthyCircuitBreakerRatio":    1.0,
		"unhealthyCircuitBreakerMinCount": int64(1),
		"lockKey":                         lockKey,
		"lockTtlSeconds":                  int64(600),
		"runOnStart":                      false,
		"runOnce":                         true,
	}
	if err := streamEventsubRequireDryRunConfig(ctx, s, clampEnv, clampWant, "eventsub dry-run clamps"); err != nil {
		return err
	}
	zeroEnv := map[string]string{
		"EVENTSUB_RECONCILIATION_INTERVAL_MS":         "0",
		"EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS":    "0",
		"EVENTSUB_RECONCILIATION_LOCK_TTL_SECONDS":    "0",
		"EVENTSUB_RECONCILIATION_MISSING_GRACE_MS":    "0",
		"EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO":     "-1",
		"EVENTSUB_RECONCILIATION_UNHEALTHY_MIN_COUNT": "0",
	}
	zeroWant := map[string]any{
		"intervalMs":                      int64(3600000),
		"requestDelayMs":                  int64(0),
		"missingGraceMs":                  int64(60000),
		"unhealthyCircuitBreakerRatio":    0.0,
		"unhealthyCircuitBreakerMinCount": int64(1),
		"lockKey":                         streamEventsubDefaultLockKey,
		"lockTtlSeconds":                  int64(600),
		"runOnStart":                      true,
		"runOnce":                         true,
	}
	if err := streamEventsubRequireDryRunConfig(ctx, s, zeroEnv, zeroWant, "eventsub dry-run zero clamping"); err != nil {
		return err
	}
	sentinel, err := s.Redis.Get(ctx, "stream:eventsub:sentinel").Result()
	if err != nil {
		return fmt.Errorf("read eventsub sentinel: %w", err)
	}
	if sentinel != "sentinel-漢字😀" {
		return fmt.Errorf("eventsub sentinel changed to %q", sentinel)
	}
	if err := streamRequireCount(ctx, s, streamEventsubsCollection, bson.M{}, 0, "eventsub dry-run must not write eventsubs"); err != nil {
		return err
	}
	return streamEventsubRequireNoCacheLogs(ctx, s, "eventsub dry-run")
}

func streamEventsubInvalidConfigCase(ctx context.Context, s *lab.Suite) error {
	cases := []struct {
		label string
		env   map[string]string
		want  string
	}{
		{
			label: "interval not number",
			env:   map[string]string{"EVENTSUB_RECONCILIATION_INTERVAL_MS": "abc"},
			want:  "EVENTSUB_RECONCILIATION_INTERVAL_MS",
		},
		{
			label: "ratio not number",
			env:   map[string]string{"EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO": "NaN"},
			want:  "EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO",
		},
		{
			label: "delay fraction",
			env:   map[string]string{"EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS": "1.5"},
			want:  "EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS",
		},
	}
	for _, tc := range cases {
		res, err := s.RunOnceWithTimeout(ctx, tc.env, 20*time.Second)
		if err != nil {
			return fmt.Errorf("eventsub invalid config (%s): framework error: %w", tc.label, err)
		}
		if err := streamRequireExit(res, nil, 1, "eventsub invalid config ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireUTF8(res.Stderr, "eventsub invalid config stderr"); err != nil {
			return err
		}
		if err := streamRequireContains(res.Stderr, tc.want, "eventsub invalid config ("+tc.label+")"); err != nil {
			return err
		}
		exists, err := s.Redis.Exists(ctx, streamEventsubDefaultLockKey).Result()
		if err != nil {
			return fmt.Errorf("eventsub invalid config lock check: %w", err)
		}
		if exists != 0 {
			return fmt.Errorf("eventsub invalid config (%s) created a lock key", tc.label)
		}
	}
	if err := streamRequireCount(ctx, s, streamEventsubsCollection, bson.M{}, 0, "eventsub invalid config no writes"); err != nil {
		return err
	}
	return streamEventsubRequireNoCacheLogs(ctx, s, "eventsub invalid config")
}

func streamEventsubLockBusyCase(ctx context.Context, s *lab.Suite) error {
	const lockKey = "lock:eventsub:ñandú-漢字-😀"
	const owner = "fixture-holder-😀"
	if err := s.Redis.Set(ctx, lockKey, owner, 0).Err(); err != nil {
		return fmt.Errorf("seed eventsub busy lock: %w", err)
	}
	env := map[string]string{"EVENTSUB_RECONCILIATION_LOCK_KEY": lockKey}
	res, err := s.RunOnceWithTimeout(ctx, env, 20*time.Second)
	if err != nil {
		return fmt.Errorf("eventsub lock busy: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "eventsub lock busy"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, "eventsub lock busy stdout"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "eventsub lock busy stderr"); err != nil {
		return err
	}
	if strings.Contains(res.Stdout, "EventSub reconciliation completed") {
		return fmt.Errorf("lock-busy run reported a completed reconciliation: %q", streamClip(res.Stdout))
	}
	if strings.Contains(res.Stderr, "EventSub reconciliation failed") {
		return fmt.Errorf("lock-busy run logged a reconciliation failure: %q", streamClip(res.Stderr))
	}
	got, err := s.Redis.Get(ctx, lockKey).Result()
	if err != nil {
		return fmt.Errorf("read busy lock: %w", err)
	}
	if got != owner {
		return fmt.Errorf("busy lock value changed to %q, want %q", got, owner)
	}
	ttl, err := s.Redis.TTL(ctx, lockKey).Result()
	if err != nil {
		return fmt.Errorf("read busy lock ttl: %w", err)
	}
	if ttl > 0 {
		return fmt.Errorf("busy lock gained an expiry ttl of %s", ttl)
	}
	return streamEventsubRequireNoCacheLogs(ctx, s, "eventsub lock busy")
}

func streamEventsubFailureReleasesLockCase(ctx context.Context, s *lab.Suite) error {
	res, err := s.RunOnceWithTimeout(ctx, map[string]string{}, 20*time.Second)
	if err != nil {
		return fmt.Errorf("eventsub failure pass: framework error: %w", err)
	}
	if err := streamRequireExit(res, nil, 1, "eventsub failure pass"); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stderr, "eventsub failure stderr"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stderr, "EventSub reconciliation failed", "eventsub failure log"); err != nil {
		return err
	}
	if err := streamRequireContains(res.Stderr, "Unable to list EventSub subscriptions without an app token and client ID", "eventsub failure reason"); err != nil {
		return err
	}
	if strings.Contains(res.Stdout, "EventSub reconciliation completed") {
		return fmt.Errorf("failed reconciliation logged completion: %q", streamClip(res.Stdout))
	}
	exists, err := s.Redis.Exists(ctx, streamEventsubDefaultLockKey).Result()
	if err != nil {
		return fmt.Errorf("check released eventsub lock: %w", err)
	}
	if exists != 0 {
		return fmt.Errorf("failed eventsub pass left the worker lock behind")
	}
	keys, err := streamEventsubScanKeys(ctx, s, "logger:twitch:*")
	if err != nil {
		return fmt.Errorf("scan eventsub cache logs: %w", err)
	}
	if len(keys) != 1 {
		return fmt.Errorf("failed eventsub pass wrote %d cache logger keys, want 1: %v", len(keys), keys)
	}
	key := keys[0]
	if !streamEventsubErrorLogKeyRE.MatchString(key) {
		return fmt.Errorf("cache error log key %q does not match logger:twitch:global:error:<ms>-<id>", key)
	}
	value, err := s.Redis.Get(ctx, key).Result()
	if err != nil {
		return fmt.Errorf("read cache log %s: %w", key, err)
	}
	if err := streamRequireUTF8(value, "eventsub cache error log value"); err != nil {
		return err
	}
	entry, err := streamParseJSONObject(value)
	if err != nil {
		return fmt.Errorf("cache error log %s: %w", key, err)
	}
	if err := streamRequireStringField(entry, "level", "error", "cache error log"); err != nil {
		return err
	}
	if err := streamRequireStringField(entry, "platform", "twitch", "cache error log"); err != nil {
		return err
	}
	if timestamp, ok := streamString(entry["timestamp"]); !ok || strings.TrimSpace(timestamp) == "" {
		return fmt.Errorf("cache error log timestamp = %#v, want non-empty string", entry["timestamp"])
	}
	if _, exists := entry["channelId"]; exists {
		return fmt.Errorf("default cache error log unexpectedly carries channelId = %#v", entry["channelId"])
	}
	data := streamMap(entry["data"])
	if data == nil {
		return fmt.Errorf("cache error log data is not an object: %#v", entry["data"])
	}
	if err := streamRequireStringField(data, "worker", "eventsub_reconciliation", "cache error log data"); err != nil {
		return err
	}
	if err := streamRequireStringField(data, "message", "EventSub reconciliation failed", "cache error log data"); err != nil {
		return err
	}
	errorText, ok := streamString(data["error"])
	if !ok || !strings.Contains(errorText, "Unable to list EventSub subscriptions without an app token and client ID") {
		return fmt.Errorf("cache error log data.error = %#v, want the reconciliation failure reason", data["error"])
	}
	ttl, err := s.Redis.TTL(ctx, key).Result()
	if err != nil {
		return fmt.Errorf("read cache log ttl: %w", err)
	}
	if ttl <= 6*24*time.Hour || ttl > 7*24*time.Hour {
		return fmt.Errorf("cache log %s TTL = %s, want just over 6d and at most 7d", key, ttl)
	}
	if err := streamRequireCount(ctx, s, streamEventsubsCollection, bson.M{}, 0, "eventsub failure must not write eventsubs"); err != nil {
		return err
	}
	return nil
}
