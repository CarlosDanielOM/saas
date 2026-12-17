package streammemory

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

const (
	workerName  = "stream-memory"
	prefix      = "stream_memory"
	batchMetric = "batch_jobs"

	defaultLockKey            = "worker:stream-memory:lock"
	defaultLockTTLSeconds     = 900
	minLockTTLSeconds         = 120
	defaultLockRetryMS        = 10000
	minLockRetryMS            = 2000
	defaultChannelLockPrefix  = "cron:stream-memory:running"
	defaultChannelLockSeconds = 1200
	minChannelLockSeconds     = 60
	memoryProcessingKey       = "cron:stream-memory:processing"
	defaultQueueBlockSeconds  = 5
	minQueueBlockSeconds      = 1
	defaultJobMaxAttempts     = 3
	minJobMaxAttempts         = 1
	defaultRequeueDelayMS     = 2500
	minRequeueDelayMS         = 800
	defaultWeeklyDay          = 1
	defaultWeeklyHour         = 0
	defaultWeeklyMinute       = 15
	defaultMonthlyDay         = 1
	defaultMonthlyHour        = 0
	defaultMonthlyMinute      = 30
	schedulerInterval         = 60 * time.Second
	heartbeatInterval         = 60 * time.Second
	recoveryInterval          = 30 * time.Second
	queueErrorSleep           = time.Second
	releaseLockTimeout        = 5 * time.Second
)

// Config holds the worker's environment settings and flags.
type Config struct {
	LockKey                  string
	LockTTLSeconds           float64
	LockRetryMS              float64
	ChannelLockPrefix        string
	ChannelLockSeconds       float64
	QueueBlockTimeoutSeconds float64
	RunOnStart               bool
	RunOnce                  bool
	DryRun                   bool
	JobMaxAttempts           float64
	RequeueDelayMS           float64
	WeeklyScheduleUTCDay     float64
	WeeklyScheduleUTCHour    float64
	WeeklyScheduleUTCMinute  float64
	MonthlyScheduleUTCDay    float64
	MonthlyScheduleUTCHour   float64
	MonthlyScheduleUTCMinute float64

	rawVars platform.Vars
}

func varsFor(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func envNumberMax(vars platform.Vars, key string, fallback, min float64) (float64, error) {
	value := fallback
	if raw := vars.Get(key); raw != "" {
		value = memory.JSNumberFromAny(raw)
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, errors.New("invalid numeric environment value: " + key)
		}
	}
	if value < min {
		value = min
	}
	return value, nil
}

func envNumberClamp(vars platform.Vars, key string, fallback, min, max float64) (float64, error) {
	value, err := envNumberMax(vars, key, fallback, min)
	if err != nil {
		return 0, err
	}
	if value > max {
		value = max
	}
	return value, nil
}

// loadConfig mirrors the module-level constants in stream_memory.worker.ts.
func loadConfig(env *platform.Env) (Config, error) {
	vars := varsFor(env)
	lockKey := vars.Get("STREAM_MEMORY_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	channelPrefix := vars.Get("STREAM_MEMORY_CHANNEL_LOCK_PREFIX")
	if channelPrefix == "" {
		channelPrefix = defaultChannelLockPrefix
	}
	lockTTL, err := envNumberMax(vars, "STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds)
	if err != nil {
		return Config{}, err
	}
	lockRetry, err := envNumberMax(vars, "STREAM_MEMORY_WORKER_LOCK_RETRY_MS", defaultLockRetryMS, minLockRetryMS)
	if err != nil {
		return Config{}, err
	}
	channelLockSeconds, err := envNumberMax(vars, "STREAM_MEMORY_CHANNEL_LOCK_SECONDS", defaultChannelLockSeconds, minChannelLockSeconds)
	if err != nil {
		return Config{}, err
	}
	queueBlock, err := envNumberMax(vars, "STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS", defaultQueueBlockSeconds, minQueueBlockSeconds)
	if err != nil {
		return Config{}, err
	}
	jobMaxAttempts, err := envNumberMax(vars, "STREAM_MEMORY_JOB_MAX_ATTEMPTS", defaultJobMaxAttempts, minJobMaxAttempts)
	if err != nil {
		return Config{}, err
	}
	requeueDelay, err := envNumberMax(vars, "STREAM_MEMORY_REQUEUE_DELAY_MS", defaultRequeueDelayMS, minRequeueDelayMS)
	if err != nil {
		return Config{}, err
	}
	weeklyDay, err := envNumberClamp(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC", defaultWeeklyDay, 0, 6)
	if err != nil {
		return Config{}, err
	}
	weeklyHour, err := envNumberClamp(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC", defaultWeeklyHour, 0, 23)
	if err != nil {
		return Config{}, err
	}
	weeklyMinute, err := envNumberClamp(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC", defaultWeeklyMinute, 0, 59)
	if err != nil {
		return Config{}, err
	}
	monthlyDay, err := envNumberClamp(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC", defaultMonthlyDay, 1, 28)
	if err != nil {
		return Config{}, err
	}
	monthlyHour, err := envNumberClamp(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC", defaultMonthlyHour, 0, 23)
	if err != nil {
		return Config{}, err
	}
	monthlyMinute, err := envNumberClamp(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC", defaultMonthlyMinute, 0, 59)
	if err != nil {
		return Config{}, err
	}
	args := []string(nil)
	if env != nil {
		args = env.Args
	}
	return Config{
		LockKey:                  lockKey,
		LockTTLSeconds:           lockTTL,
		LockRetryMS:              lockRetry,
		ChannelLockPrefix:        channelPrefix,
		ChannelLockSeconds:       channelLockSeconds,
		QueueBlockTimeoutSeconds: queueBlock,
		RunOnStart:               vars.Get("STREAM_MEMORY_RUN_ON_START") != "false",
		RunOnce:                  hasFlag(args, "--once"),
		DryRun:                   hasFlag(args, "--dry-run"),
		JobMaxAttempts:           jobMaxAttempts,
		RequeueDelayMS:           requeueDelay,
		WeeklyScheduleUTCDay:     weeklyDay,
		WeeklyScheduleUTCHour:    weeklyHour,
		WeeklyScheduleUTCMinute:  weeklyMinute,
		MonthlyScheduleUTCDay:    monthlyDay,
		MonthlyScheduleUTCHour:   monthlyHour,
		MonthlyScheduleUTCMinute: monthlyMinute,
		rawVars:                  vars,
	}, nil
}

func (c Config) lockTTL() time.Duration {
	return time.Duration(c.LockTTLSeconds * float64(time.Second))
}

func (c Config) lockRetry() time.Duration {
	return time.Duration(c.LockRetryMS * float64(time.Millisecond))
}

func (c Config) channelLockTTL() time.Duration {
	return time.Duration(c.ChannelLockSeconds * float64(time.Second))
}

func (c Config) queueBlockTimeout() time.Duration {
	return time.Duration(c.QueueBlockTimeoutSeconds * float64(time.Second))
}

func (c Config) requeueDelay() time.Duration {
	return time.Duration(c.RequeueDelayMS * float64(time.Millisecond))
}

type dryRunWeeklySchedule struct {
	UTCDay             float64 `json:"utcDay"`
	UTCHour            float64 `json:"utcHour"`
	UTCMinute          float64 `json:"utcMinute"`
	CurrentPeriodToken string  `json:"currentPeriodToken"`
}

type dryRunMonthlySchedule struct {
	UTCDay             float64 `json:"utcDay"`
	UTCHour            float64 `json:"utcHour"`
	UTCMinute          float64 `json:"utcMinute"`
	CurrentPeriodToken string  `json:"currentPeriodToken"`
}

type dryRunFlags struct {
	RunOnce    bool `json:"RUN_ONCE"`
	RunOnStart bool `json:"RUN_ON_START"`
	DryRun     bool `json:"DRY_RUN"`
}

type dryRunIntervals struct {
	LockTTLSeconds        float64 `json:"LOCK_TTL_SECONDS"`
	LockRetryMS           float64 `json:"LOCK_RETRY_MS"`
	ChannelLockSeconds    float64 `json:"CHANNEL_LOCK_SECONDS"`
	QueueBlockTimeoutSecs float64 `json:"QUEUE_BLOCK_TIMEOUT_SECONDS"`
	JobMaxAttempts        float64 `json:"JOB_MAX_ATTEMPTS"`
	RequeueDelayMS        float64 `json:"REQUEUE_DELAY_MS"`
}

type dryRunSchedule struct {
	Weekly  dryRunWeeklySchedule  `json:"weekly"`
	Monthly dryRunMonthlySchedule `json:"monthly"`
}

type dryRunKeys struct {
	LockKey           string `json:"LOCK_KEY"`
	ChannelLockPrefix string `json:"CHANNEL_LOCK_PREFIX"`
	QueueKey          string `json:"STREAM_MEMORY_QUEUE_KEY"`
	DeadLetterKey     string `json:"STREAM_MEMORY_DEAD_LETTER_KEY"`
}

type dryRunJobs struct {
	Summary string `json:"STREAM_MEMORY_SUMMARY_JOB"`
	Weekly  string `json:"STREAM_MEMORY_WEEKLY_JOB"`
	Monthly string `json:"STREAM_MEMORY_MONTHLY_JOB"`
}

type dryRunEnvironment struct {
	NodeEnv                  string `json:"NODE_ENV"`
	LockKey                  string `json:"STREAM_MEMORY_WORKER_LOCK_KEY"`
	LockTTLSeconds           string `json:"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS"`
	LockRetryMS              string `json:"STREAM_MEMORY_WORKER_LOCK_RETRY_MS"`
	ChannelLockPrefix        string `json:"STREAM_MEMORY_CHANNEL_LOCK_PREFIX"`
	ChannelLockSeconds       string `json:"STREAM_MEMORY_CHANNEL_LOCK_SECONDS"`
	QueueBlockTimeoutSeconds string `json:"STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS"`
	RunOnStart               string `json:"STREAM_MEMORY_RUN_ON_START"`
	JobMaxAttempts           string `json:"STREAM_MEMORY_JOB_MAX_ATTEMPTS"`
	RequeueDelayMS           string `json:"STREAM_MEMORY_REQUEUE_DELAY_MS"`
	WeeklyScheduleUTCDay     string `json:"STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC"`
	WeeklyScheduleUTCHour    string `json:"STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC"`
	WeeklyScheduleUTCMinute  string `json:"STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC"`
	MonthlyScheduleUTCDay    string `json:"STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC"`
	MonthlyScheduleUTCHour   string `json:"STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC"`
	MonthlyScheduleUTCMinute string `json:"STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC"`
}

type dryRunConfig struct {
	Mode        string            `json:"mode"`
	DryRun      bool              `json:"dryRun"`
	Flags       dryRunFlags       `json:"flags"`
	Intervals   dryRunIntervals   `json:"intervals"`
	Schedule    dryRunSchedule    `json:"schedule"`
	Keys        dryRunKeys        `json:"keys"`
	Jobs        dryRunJobs        `json:"jobs"`
	Environment dryRunEnvironment `json:"environment"`
}

func envDisplay(vars platform.Vars, key, fallback string) string {
	if value := vars.Get(key); value != "" {
		return value
	}
	return fallback
}

func dryRunText(cfg Config, now time.Time) string {
	vars := cfg.rawVars
	if vars == nil {
		vars = platform.OSVars{}
	}
	mode := "scheduler"
	if cfg.RunOnce {
		mode = "once"
	}
	config := dryRunConfig{
		Mode:   mode,
		DryRun: true,
		Flags: dryRunFlags{
			RunOnce:    cfg.RunOnce,
			RunOnStart: cfg.RunOnStart,
			DryRun:     cfg.DryRun,
		},
		Intervals: dryRunIntervals{
			LockTTLSeconds:        cfg.LockTTLSeconds,
			LockRetryMS:           cfg.LockRetryMS,
			ChannelLockSeconds:    cfg.ChannelLockSeconds,
			QueueBlockTimeoutSecs: cfg.QueueBlockTimeoutSeconds,
			JobMaxAttempts:        cfg.JobMaxAttempts,
			RequeueDelayMS:        cfg.RequeueDelayMS,
		},
		Schedule: dryRunSchedule{
			Weekly: dryRunWeeklySchedule{
				UTCDay:             cfg.WeeklyScheduleUTCDay,
				UTCHour:            cfg.WeeklyScheduleUTCHour,
				UTCMinute:          cfg.WeeklyScheduleUTCMinute,
				CurrentPeriodToken: memory.GetWeeklyMaintenancePeriodToken(now),
			},
			Monthly: dryRunMonthlySchedule{
				UTCDay:             cfg.MonthlyScheduleUTCDay,
				UTCHour:            cfg.MonthlyScheduleUTCHour,
				UTCMinute:          cfg.MonthlyScheduleUTCMinute,
				CurrentPeriodToken: memory.GetMonthlyMaintenancePeriodToken(now),
			},
		},
		Keys: dryRunKeys{
			LockKey:           cfg.LockKey,
			ChannelLockPrefix: cfg.ChannelLockPrefix,
			QueueKey:          memory.StreamMemoryQueueKey,
			DeadLetterKey:     memory.StreamMemoryDeadLetterKey,
		},
		Jobs: dryRunJobs{
			Summary: memory.StreamMemorySummaryJob,
			Weekly:  memory.StreamMemoryWeeklyJob,
			Monthly: memory.StreamMemoryMonthlyJob,
		},
		Environment: dryRunEnvironment{
			NodeEnv:                  envDisplay(vars, "NODE_ENV", "undefined"),
			LockKey:                  envDisplay(vars, "STREAM_MEMORY_WORKER_LOCK_KEY", "worker:stream-memory:lock (default)"),
			LockTTLSeconds:           envDisplay(vars, "STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS", "900 (default)"),
			LockRetryMS:              envDisplay(vars, "STREAM_MEMORY_WORKER_LOCK_RETRY_MS", "10000 (default)"),
			ChannelLockPrefix:        envDisplay(vars, "STREAM_MEMORY_CHANNEL_LOCK_PREFIX", "cron:stream-memory:running (default)"),
			ChannelLockSeconds:       envDisplay(vars, "STREAM_MEMORY_CHANNEL_LOCK_SECONDS", "1200 (default)"),
			QueueBlockTimeoutSeconds: envDisplay(vars, "STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS", "5 (default)"),
			RunOnStart:               envDisplay(vars, "STREAM_MEMORY_RUN_ON_START", "true (default)"),
			JobMaxAttempts:           envDisplay(vars, "STREAM_MEMORY_JOB_MAX_ATTEMPTS", "3 (default)"),
			RequeueDelayMS:           envDisplay(vars, "STREAM_MEMORY_REQUEUE_DELAY_MS", "2500 (default)"),
			WeeklyScheduleUTCDay:     envDisplay(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC", "1 (default)"),
			WeeklyScheduleUTCHour:    envDisplay(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC", "0 (default)"),
			WeeklyScheduleUTCMinute:  envDisplay(vars, "STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC", "15 (default)"),
			MonthlyScheduleUTCDay:    envDisplay(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC", "1 (default)"),
			MonthlyScheduleUTCHour:   envDisplay(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC", "0 (default)"),
			MonthlyScheduleUTCMinute: envDisplay(vars, "STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC", "30 (default)"),
		},
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(config)
	return string(bytes.TrimSuffix(buffer.Bytes(), []byte("\n")))
}
