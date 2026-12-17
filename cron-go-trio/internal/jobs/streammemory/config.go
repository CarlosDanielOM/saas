package streammemory

import (
	"fmt"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type schedule struct {
	Day    int `json:"utcDay"`
	Hour   int `json:"utcHour"`
	Minute int `json:"utcMinute"`
}

type config struct {
	lockKey, channelPrefix                         string
	lockTTL, lockRetry, channelTTL, block, requeue time.Duration
	attempts                                       int64
	start, once                                    bool
	weekly, monthly                                schedule
	environment                                    bson.D
}

func readConfig(env *core.Env) config {
	var cfg config
	cfg.once = env.HasArg("--once")
	node := env.Vars.Get("NODE_ENV")
	if node == "" {
		node = "undefined"
	}
	cfg.environment = bson.D{{Key: "NODE_ENV", Value: node}}
	read := func(key, def string) string {
		name := "STREAM_MEMORY_" + key
		v := env.Vars.Get(name)
		shown := v
		if v == "" {
			v = def
			shown = v + " (default)"
		}
		cfg.environment = append(cfg.environment, bson.E{Key: name, Value: shown})
		return v
	}
	n := func(key string, def, minimum int) int {
		v, err := strconv.Atoi(read(key, strconv.Itoa(def)))
		if err != nil {
			return def
		}
		return max(minimum, v)
	}
	cfg.lockKey = read("WORKER_LOCK_KEY", "worker:stream-memory:lock")
	cfg.lockTTL = time.Duration(n("WORKER_LOCK_TTL_SECONDS", 900, 120)) * time.Second
	cfg.lockRetry = time.Duration(n("WORKER_LOCK_RETRY_MS", 10000, 2000)) * time.Millisecond
	cfg.channelPrefix = read("CHANNEL_LOCK_PREFIX", "cron:stream-memory:running")
	cfg.channelTTL = time.Duration(n("CHANNEL_LOCK_SECONDS", 1200, 60)) * time.Second
	cfg.block = time.Duration(n("QUEUE_BLOCK_TIMEOUT_SECONDS", 5, 1)) * time.Second
	cfg.start = read("RUN_ON_START", "true") != "false"
	cfg.attempts = int64(n("JOB_MAX_ATTEMPTS", 3, 1))
	cfg.requeue = time.Duration(n("REQUEUE_DELAY_MS", 2500, 800)) * time.Millisecond
	cadence := func(prefix string, lo, hi, minute int) schedule {
		return schedule{min(hi, n(prefix+"_SCHEDULE_DAY_UTC", 1, lo)), min(23, n(prefix+"_SCHEDULE_HOUR_UTC", 0, 0)), min(59, n(prefix+"_SCHEDULE_MINUTE_UTC", minute, 0))}
	}
	cfg.weekly = cadence("WEEKLY", 0, 6, 15)
	cfg.monthly = cadence("MONTHLY", 1, 28, 30)
	return cfg
}

func (c config) dryRun(env *core.Env) error {
	now := env.Clock.Now()
	mode := "scheduler"
	if c.once {
		mode = "once"
	}
	item := func(s schedule, period string) bson.D {
		return bson.D{
			{Key: "utcDay", Value: s.Day},
			{Key: "utcHour", Value: s.Hour},
			{Key: "utcMinute", Value: s.Minute},
			{Key: "currentPeriodToken", Value: period},
		}
	}
	data, err := doc.MarshalIndent(bson.D{
		{Key: "mode", Value: mode}, {Key: "dryRun", Value: true},
		{Key: "flags", Value: bson.D{{Key: "RUN_ONCE", Value: c.once}, {Key: "RUN_ON_START", Value: c.start}, {Key: "DRY_RUN", Value: true}}},
		{Key: "intervals", Value: bson.D{
			{Key: "LOCK_TTL_SECONDS", Value: c.lockTTL.Seconds()}, {Key: "LOCK_RETRY_MS", Value: c.lockRetry.Milliseconds()},
			{Key: "CHANNEL_LOCK_SECONDS", Value: c.channelTTL.Seconds()}, {Key: "QUEUE_BLOCK_TIMEOUT_SECONDS", Value: c.block.Seconds()},
			{Key: "JOB_MAX_ATTEMPTS", Value: c.attempts}, {Key: "REQUEUE_DELAY_MS", Value: c.requeue.Milliseconds()},
		}},
		{Key: "schedule", Value: bson.D{
			{Key: "weekly", Value: item(c.weekly, queue.WeeklyPeriodToken(now))},
			{Key: "monthly", Value: item(c.monthly, queue.MonthlyPeriodToken(now))},
		}},
		{Key: "keys", Value: bson.D{
			{Key: "LOCK_KEY", Value: c.lockKey},
			{Key: "CHANNEL_LOCK_PREFIX", Value: c.channelPrefix},
			{Key: "STREAM_MEMORY_QUEUE_KEY", Value: queue.StreamMemoryQueueKey},
			{Key: "STREAM_MEMORY_DEAD_LETTER_KEY", Value: queue.StreamMemoryDeadLetterKey},
		}},
		{Key: "jobs", Value: bson.D{
			{Key: "STREAM_MEMORY_SUMMARY_JOB", Value: queue.StreamMemorySummaryJob},
			{Key: "STREAM_MEMORY_WEEKLY_JOB", Value: queue.StreamMemoryWeeklyJob},
			{Key: "STREAM_MEMORY_MONTHLY_JOB", Value: queue.StreamMemoryMonthlyJob},
		}},
		{Key: "environment", Value: c.environment},
	}, "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, string(data))
	return err
}
