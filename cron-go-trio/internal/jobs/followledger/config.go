package followledger

import (
	"cmp"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
)

const (
	worker        = "follow_ledger"
	caller        = "FollowLedgerWorker"
	dailyKey      = "worker:follow-ledger:daily:lock"
	channelPrefix = "cron:follow-ledger:running"
)

type config struct {
	once, start                               bool
	dailyTTL, requestDelay, channelTTL, block time.Duration
	batch                                     int
	environment                               core.Fields
}

func configure(env *core.Env) config {
	get := env.Vars.Get
	values := core.Fields{"NODE_ENV": cmp.Or(get("NODE_ENV"), "undefined")}
	read := func(key, def string) string {
		key = "FOLLOW_LEDGER_" + key
		raw := get(key)
		values[key] = cmp.Or(raw, def+" (default)")
		return cmp.Or(raw, def)
	}
	number := func(key, def string, minimum int) int {
		n := doc.StringToNumber(read(key, def))
		if !doc.IsFinite(n) {
			n = doc.StringToNumber(def)
		}
		return max(minimum, int(n))
	}
	return config{
		once: env.HasArg("--once"), start: read("RUN_ON_START", "false") == "true",
		dailyTTL:     time.Duration(number("LOCK_TTL_SECONDS", "86400", 1)) * time.Second,
		requestDelay: time.Duration(number("REQUEST_DELAY_MS", "1000", 1000)) * time.Millisecond,
		channelTTL:   time.Duration(number("CHANNEL_LOCK_SECONDS", "3600", 300)) * time.Second,
		block:        time.Duration(number("QUEUE_BLOCK_TIMEOUT_SECONDS", "5", 1)) * time.Second,
		batch:        number("WRITE_BATCH_SIZE", "250", 1), environment: values,
	}
}

func (c config) mode() string {
	if c.once {
		return "once"
	}
	return "scheduler"
}

func (c config) dryRun(env *core.Env) error {
	out, err := doc.MarshalIndent(core.Fields{
		"mode": c.mode(), "dryRun": true,
		"flags":       core.Fields{"RUN_ONCE": c.once, "RUN_ON_START": c.start, "DRY_RUN": true},
		"intervals":   core.Fields{"LOCK_TTL_SECONDS": c.dailyTTL.Seconds(), "REQUEST_DELAY_MS": c.requestDelay.Milliseconds(), "WRITE_BATCH_SIZE": c.batch, "CHANNEL_LOCK_SECONDS": c.channelTTL.Seconds(), "QUEUE_BLOCK_TIMEOUT_SECONDS": c.block.Seconds()},
		"keys":        core.Fields{"LOCK_KEY": dailyKey, "CHANNEL_LOCK_PREFIX": channelPrefix, "CRON_JOBS_QUEUE_KEY": queue.JobsQueueKey, "CRON_JOBS_DEAD_LETTER_KEY": queue.JobsDeadLetterKey, "FOLLOW_LEDGER_JOB_NAME": queue.FollowLedgerJob},
		"environment": c.environment,
	}, "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(env.Stdout, string(out))
	return err
}
