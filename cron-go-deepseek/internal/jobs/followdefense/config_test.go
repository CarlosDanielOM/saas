package followdefense

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndClamps(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}, Args: []string{"--once"}}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if cfg.Interval != time.Second || cfg.LockKey != "worker:follow-defense:lock" ||
		cfg.LockTTL != 120*time.Second || cfg.LockRetry != 5*time.Second ||
		cfg.QueueBatchSize != 250 || cfg.FollowDataTTLSeconds != 86400 ||
		cfg.RecentRetentionSeconds != 300 || !cfg.RunOnce || cfg.NodeEnv != "development" {
		t.Fatalf("default config = %+v", cfg)
	}

	clampedEnv := &platform.Env{
		Vars: platform.MapVars{
			"FOLLOW_DEFENSE_WORKER_INTERVAL_MS":       "1",
			"FOLLOW_DEFENSE_WORKER_LOCK_KEY":          "custom:lock:ñ",
			"FOLLOW_DEFENSE_WORKER_LOCK_TTL_SECONDS":  "1",
			"FOLLOW_DEFENSE_WORKER_LOCK_RETRY_MS":     "1",
			"FOLLOW_DEFENSE_QUEUE_BATCH_SIZE":         "1",
			"FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS":  "1",
			"FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS": "1",
			"NODE_ENV": "production",
		},
		Args: []string{"--dry-run"},
	}
	cfg, err = loadConfig(clampedEnv)
	if err != nil {
		t.Fatalf("clamped: %v", err)
	}
	if cfg.Interval != 250*time.Millisecond || cfg.LockKey != "custom:lock:ñ" ||
		cfg.LockTTL != 30*time.Second || cfg.LockRetry != time.Second ||
		cfg.QueueBatchSize != 25 || cfg.FollowDataTTLSeconds != 3600 ||
		cfg.RecentRetentionSeconds != 60 || cfg.RunOnce || cfg.NodeEnv != "production" {
		t.Fatalf("clamped config = %+v", cfg)
	}

	badEnv := &platform.Env{Vars: platform.MapVars{"FOLLOW_DEFENSE_WORKER_INTERVAL_MS": "not-a-number"}}
	if _, err := loadConfig(badEnv); err == nil {
		t.Fatalf("invalid interval accepted")
	}
}

func TestDryRunTextExactShapeAndRunIsInert(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{"NODE_ENV": "production"},
		Args: []string{"--dry-run", "--once"},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	text := dryRunText(cfg)
	want := `{
  "worker": "follow_defense",
  "message": "Dry run mode - resolved configuration",
  "config": {
    "intervalMs": 1000,
    "runOnce": true,
    "dryRun": true,
    "lockKey": "worker:follow-defense:lock",
    "lockTtlSeconds": 120,
    "lockRetryMs": 5000,
    "nodeEnv": "production"
  }
}`
	if text != want {
		t.Fatalf("dry-run text mismatch:\n%s\nwant:\n%s", text, want)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("dry-run JSON invalid: %v", err)
	}

	// --dry-run must return before Setup touches Mongo/Cache.
	oldStdout := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = writer
	runErr := Run(context.Background(), env)
	_ = writer.Close()
	os.Stdout = oldStdout
	output, _ := io.ReadAll(reader)
	_ = reader.Close()
	if runErr != nil {
		t.Fatalf("dry-run Run error: %v", runErr)
	}
	if strings.TrimSpace(string(output)) != want {
		t.Fatalf("dry-run stdout = %q", string(output))
	}
}
