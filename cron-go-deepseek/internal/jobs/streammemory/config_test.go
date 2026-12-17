package streammemory

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndDryRunJSON(t *testing.T) {
	now := time.Date(2024, 1, 1, 0, 15, 0, 0, time.UTC)
	env := &platform.Env{Vars: platform.MapVars{}, Args: []string{"--once"}}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig err = %v", err)
	}
	if cfg.LockKey != "worker:stream-memory:lock" || cfg.LockTTLSeconds != 900 || cfg.LockRetryMS != 10000 {
		t.Fatalf("lock config = %+v", cfg)
	}
	if cfg.ChannelLockPrefix != "cron:stream-memory:running" || cfg.ChannelLockSeconds != 1200 || cfg.QueueBlockTimeoutSeconds != 5 {
		t.Fatalf("channel config = %+v", cfg)
	}
	if !cfg.RunOnStart || !cfg.RunOnce || cfg.DryRun {
		t.Fatalf("flags = %+v", cfg)
	}
	if cfg.JobMaxAttempts != 3 || cfg.RequeueDelayMS != 2500 {
		t.Fatalf("retry config = %+v", cfg)
	}
	if cfg.WeeklyScheduleUTCDay != 1 || cfg.WeeklyScheduleUTCHour != 0 || cfg.WeeklyScheduleUTCMinute != 15 {
		t.Fatalf("weekly schedule = %+v", cfg)
	}
	if cfg.MonthlyScheduleUTCDay != 1 || cfg.MonthlyScheduleUTCHour != 0 || cfg.MonthlyScheduleUTCMinute != 30 {
		t.Fatalf("monthly schedule = %+v", cfg)
	}
	raw := dryRunText(cfg, now)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("dry-run json = %s: %v", raw, err)
	}
	if decoded["mode"] != "once" || decoded["dryRun"] != true {
		t.Fatalf("mode/dryRun = %#v", decoded)
	}
	flags := decoded["flags"].(map[string]any)
	if flags["RUN_ONCE"] != true || flags["RUN_ON_START"] != true || flags["DRY_RUN"] != false {
		t.Fatalf("flags = %#v", flags)
	}
	schedule := decoded["schedule"].(map[string]any)
	weekly := schedule["weekly"].(map[string]any)
	monthly := schedule["monthly"].(map[string]any)
	if weekly["currentPeriodToken"] != "2024-W01" || monthly["currentPeriodToken"] != "2024-01" {
		t.Fatalf("schedule = %#v", schedule)
	}
	keys := decoded["keys"].(map[string]any)
	if keys["LOCK_KEY"] != "worker:stream-memory:lock" || keys["CHANNEL_LOCK_PREFIX"] != "cron:stream-memory:running" ||
		keys["STREAM_MEMORY_QUEUE_KEY"] != memory.StreamMemoryQueueKey || keys["STREAM_MEMORY_DEAD_LETTER_KEY"] != memory.StreamMemoryDeadLetterKey {
		t.Fatalf("keys = %#v", keys)
	}
	jobs := decoded["jobs"].(map[string]any)
	if jobs["STREAM_MEMORY_SUMMARY_JOB"] != memory.StreamMemorySummaryJob || jobs["STREAM_MEMORY_WEEKLY_JOB"] != memory.StreamMemoryWeeklyJob || jobs["STREAM_MEMORY_MONTHLY_JOB"] != memory.StreamMemoryMonthlyJob {
		t.Fatalf("jobs = %#v", jobs)
	}
	environment := decoded["environment"].(map[string]any)
	if environment["NODE_ENV"] != "undefined" || environment["STREAM_MEMORY_WORKER_LOCK_KEY"] != "worker:stream-memory:lock (default)" ||
		environment["STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS"] != "900 (default)" || environment["STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC"] != "15 (default)" {
		t.Fatalf("environment = %#v", environment)
	}
	if !strings.Contains(raw, `"dryRun": true`) || !strings.Contains(raw, `"LOCK_TTL_SECONDS": 900`) {
		t.Fatalf("dry-run indentation/content: %s", raw)
	}
}

func TestLoadConfigClampsAndCustomEnv(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{
			"STREAM_MEMORY_WORKER_LOCK_KEY":             "custom:lock",
			"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS":     "5",
			"STREAM_MEMORY_WORKER_LOCK_RETRY_MS":        "100",
			"STREAM_MEMORY_CHANNEL_LOCK_PREFIX":         "custom:channel",
			"STREAM_MEMORY_CHANNEL_LOCK_SECONDS":        "10",
			"STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS": "0",
			"STREAM_MEMORY_RUN_ON_START":                "false",
			"STREAM_MEMORY_JOB_MAX_ATTEMPTS":            "0",
			"STREAM_MEMORY_REQUEUE_DELAY_MS":            "10",
			"STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC":     "99",
			"STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC":    "-5",
			"STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC":  "99",
			"STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC":    "0",
			"STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC":   "99",
			"STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC": "-1",
		},
		Args: []string{"--dry-run"},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig err = %v", err)
	}
	if cfg.LockKey != "custom:lock" || cfg.LockTTLSeconds != 120 || cfg.LockRetryMS != 2000 || cfg.ChannelLockPrefix != "custom:channel" {
		t.Fatalf("custom config = %+v", cfg)
	}
	if cfg.ChannelLockSeconds != 60 || cfg.QueueBlockTimeoutSeconds != 1 || cfg.JobMaxAttempts != 1 || cfg.RequeueDelayMS != 800 {
		t.Fatalf("clamped config = %+v", cfg)
	}
	if cfg.WeeklyScheduleUTCDay != 6 || cfg.WeeklyScheduleUTCHour != 0 || cfg.WeeklyScheduleUTCMinute != 59 {
		t.Fatalf("weekly clamp = %+v", cfg)
	}
	if cfg.MonthlyScheduleUTCDay != 1 || cfg.MonthlyScheduleUTCHour != 23 || cfg.MonthlyScheduleUTCMinute != 0 {
		t.Fatalf("monthly clamp = %+v", cfg)
	}
	if cfg.RunOnStart || !cfg.DryRun || cfg.RunOnce {
		t.Fatalf("flags = %+v", cfg)
	}
	if _, err := loadConfig(&platform.Env{Vars: platform.MapVars{"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS": "abc"}}); err == nil {
		t.Fatal("invalid numeric env should fail")
	}
}
