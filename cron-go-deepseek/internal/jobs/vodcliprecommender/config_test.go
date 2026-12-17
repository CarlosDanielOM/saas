package vodcliprecommender

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func envWith(vars platform.MapVars, args ...string) *platform.Env {
	return &platform.Env{Vars: vars, Args: args}
}

func TestLoadConfigDefaultsClampsAndFlags(t *testing.T) {
	cfg, err := loadConfig(envWith(platform.MapVars{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LockKey != "worker:clip-recommendations:lock" || cfg.LockTTLSeconds != 1800 || cfg.LockTTL != 30*time.Minute ||
		cfg.LockRetryMS != 10000 || cfg.LockRetry != 10*time.Second || cfg.QueueBlockTimeout != 5*time.Second ||
		cfg.JobMaxAttempts != 2 || cfg.HeartbeatFailureLimit != 3 || cfg.RequeueDelay != 5*time.Second ||
		cfg.JobMaxAgeSeconds != 86400 || cfg.ReconciliationInterval != 15*time.Minute || cfg.ReconciliationBatchSize != 25 ||
		cfg.DownloadTimeout != 3*time.Hour || cfg.CommandTimeout != 30*time.Minute ||
		cfg.BillingRetryDelay != 6*time.Hour || cfg.NotificationRetryDelay != time.Hour ||
		cfg.RunOnce || cfg.DryRun {
		t.Fatalf("default config = %#v", cfg)
	}

	clamped, err := loadConfig(envWith(platform.MapVars{
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY":             "worker:clip-ñ🔒",
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_TTL_SECONDS":     "10",
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_RETRY_MS":        "1",
		"CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS": "0",
		"CLIP_RECOMMENDATIONS_JOB_MAX_ATTEMPTS":            "0",
		"CLIP_RECOMMENDATIONS_HEARTBEAT_FAILURE_LIMIT":     "1",
		"CLIP_RECOMMENDATIONS_REQUEUE_DELAY_MS":            "0",
		"CLIP_RECOMMENDATIONS_JOB_MAX_AGE_SECONDS":         "0",
		"CLIP_RECOMMENDATIONS_RECONCILIATION_INTERVAL_MS":  "0",
		"CLIP_RECOMMENDATIONS_RECONCILIATION_BATCH_SIZE":   "0",
		"CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS":          "0",
		"CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS":            "0",
		"CLIP_RECOMMENDATION_BILLING_RETRY_DELAY_MS":       "0",
		"CLIP_RECOMMENDATION_NOTIFICATION_RETRY_DELAY_MS":  "0",
	}, "--once", "--dry-run"))
	if err != nil {
		t.Fatal(err)
	}
	if clamped.LockKey != "worker:clip-ñ🔒" || clamped.LockTTLSeconds != 120 || clamped.LockTTL != 2*time.Minute ||
		clamped.LockRetryMS != 2000 || clamped.QueueBlockTimeout != time.Second || clamped.JobMaxAttempts != 1 ||
		clamped.HeartbeatFailureLimit != 2 || clamped.RequeueDelay != 800*time.Millisecond ||
		clamped.JobMaxAgeSeconds != 300 || clamped.ReconciliationInterval != time.Minute ||
		clamped.ReconciliationBatchSize != 1 || clamped.DownloadTimeout != time.Minute ||
		clamped.CommandTimeout != time.Minute || clamped.BillingRetryDelay != time.Minute ||
		clamped.NotificationRetryDelay != time.Minute || !clamped.RunOnce || !clamped.DryRun {
		t.Fatalf("clamped config = %#v", clamped)
	}
	if _, err := loadConfig(envWith(platform.MapVars{"CLIP_RECOMMENDATIONS_JOB_MAX_ATTEMPTS": "2.5"}, "--once")); err == nil {
		t.Fatal("non-integer config must fail honestly")
	}
}

func TestDryRunJSONContract(t *testing.T) {
	cfg, err := loadConfig(envWith(platform.MapVars{}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "worker": "clip_recommendations",
  "queueKey": "cron:clip-recommendations:queue",
  "processingKey": "cron:clip-recommendations:processing",
  "deadLetterKey": "cron:clip-recommendations:dead-letter",
  "lockKey": "worker:clip-recommendations:lock",
  "job": "clip-recommendation-analysis",
  "maxJobAgeSeconds": 86400,
  "reconciliationIntervalMs": 900000,
  "reconciliationBatchSize": 25
}`
	if got := cfg.DryRunJSON(); got != want {
		t.Fatalf("dry-run JSON mismatch\n got: %s\nwant: %s", got, want)
	}
	multibyte, err := loadConfig(envWith(platform.MapVars{
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY": "worker:clip-ñ😀<&>",
	}))
	if err != nil {
		t.Fatal(err)
	}
	got := multibyte.DryRunJSON()
	if !strings.Contains(got, `"lockKey": "worker:clip-ñ😀<&>"`) || strings.Contains(got, `\u`) {
		t.Fatalf("dry-run JSON escaped UTF-8 or HTML: %s", got)
	}
}
