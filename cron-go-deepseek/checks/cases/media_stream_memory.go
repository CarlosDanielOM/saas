package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const (
	mediaStreamQueueKey      = "cron:stream-memory:queue"
	mediaStreamProcessingKey = "cron:stream-memory:processing"
	mediaStreamDeadLetterKey = "cron:stream-memory:dead-letter"
	mediaStreamDefaultLock   = "worker:stream-memory:lock"
	mediaStreamCustomLock    = "media:stream-memory:lock"
	mediaStreamIntentColl    = "cron_job_intents"
	mediaStreamJobWeekly     = "memory-maintenance-weekly"
	mediaStreamJobMonthly    = "memory-maintenance-monthly"
)

func init() {
	lab.Register("stream-memory", mediaStreamMemoryCase)
}

func mediaStreamMemoryCase(ctx context.Context, s *lab.Suite) error {
	return mediaRunCase(ctx, s, mediaStreamMemoryBody)
}

func mediaStreamWeeklyToken(now time.Time) string {
	utc := now.UTC()
	date := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	dayNum := int(date.Weekday())
	if dayNum == 0 {
		dayNum = 7
	}
	date = date.AddDate(0, 0, 4-dayNum)
	yearStart := time.Date(date.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	days := int(date.Sub(yearStart) / (24 * time.Hour))
	week := (days + 1 + 6) / 7
	return fmt.Sprintf("%d-W%02d", date.Year(), week)
}

func mediaStreamMonthlyToken(now time.Time) string {
	utc := now.UTC()
	return fmt.Sprintf("%d-%02d", utc.Year(), int(utc.Month()))
}

func mediaRequireScheduledPeriodToken(m *mediaCase, entry mediaLogEntry, want, label string) {
	value, present := entry.Data["periodToken"]
	m.require(present, "%s log missing periodToken; log data=%+v", label, entry.Data)
	got := mediaString(value)
	m.require(got == want, "%s periodToken=%q want=%q", label, got, want)
}

// mediaHoldStreamMemoryBackground keeps the supervised background worker from
// competing for the shared Redis queue key while this case drives its own
// --once processes with a separate custom lock key.
func mediaHoldStreamMemoryBackground(m *mediaCase) {
	m.noErr(m.s.Redis.Set(m.ctx, mediaStreamDefaultLock, "media-background-hold", 10*time.Minute).Err(), "hold background stream-memory lock")
	m.clearRedis(mediaStreamQueueKey, mediaStreamProcessingKey, mediaStreamDeadLetterKey)
	m.noErr(m.s.Redis.LPush(m.ctx, mediaStreamQueueKey, "{media-poison").Err(), "wake background stream-memory consumer")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		queueLen, _ := m.s.Redis.LLen(m.ctx, mediaStreamQueueKey).Result()
		processingLen, _ := m.s.Redis.LLen(m.ctx, mediaStreamProcessingKey).Result()
		if queueLen == 0 && processingLen == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	m.clearRedis(mediaStreamQueueKey, mediaStreamProcessingKey, mediaStreamDeadLetterKey)
	holder, err := m.s.Redis.Get(m.ctx, mediaStreamDefaultLock).Result()
	m.noErr(err, "read background hold")
	m.require(holder == "media-background-hold", "background hold lock changed: %q", holder)
}

func mediaStreamScheduleEnv(weekly bool, extra map[string]string) map[string]string {
	now := time.Now().UTC()
	env := map[string]string{
		"STREAM_MEMORY_WORKER_LOCK_KEY": mediaStreamCustomLock,
	}
	if weekly {
		monthlyDay := 1
		if now.Day() == 1 {
			monthlyDay = 2
		}
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC"] = strconv.Itoa(int(now.Weekday()))
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC"] = strconv.Itoa(now.Hour())
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC"] = "0"
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC"] = strconv.Itoa(monthlyDay)
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC"] = strconv.Itoa(now.Hour())
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC"] = "0"
	} else {
		weekday := (int(now.Weekday()) + 1) % 7
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC"] = strconv.Itoa(weekday)
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC"] = strconv.Itoa(now.Hour())
		env["STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC"] = "0"
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC"] = strconv.Itoa(now.Day())
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC"] = strconv.Itoa(now.Hour())
		env["STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC"] = "0"
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

func mediaStreamNonMatchingEnv(extra map[string]string) map[string]string {
	now := time.Now().UTC()
	env := map[string]string{
		"STREAM_MEMORY_WORKER_LOCK_KEY":            mediaStreamCustomLock,
		"STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC":    strconv.Itoa((int(now.Weekday()) + 1) % 7),
		"STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC":   strconv.Itoa(now.Hour()),
		"STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC": "0",
		"STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC": strconv.Itoa(func() int {
			if now.Day() == 1 {
				return 2
			}
			return 1
		}()),
		"STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC":   strconv.Itoa(now.Hour()),
		"STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC": "0",
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

func mediaStreamMemoryBody(m *mediaCase) {
	// Inert dry-run JSON matches the TS object shape and clamps.
	dryDefault := m.runDryRun(nil)
	var defaultConfig map[string]any
	m.noErr(json.Unmarshal([]byte(dryDefault.Stdout), &defaultConfig), "parse default dry-run JSON: %s", dryDefault.Stdout)
	m.require(mediaString(defaultConfig["mode"]) == "once", "dry-run mode=%v", defaultConfig["mode"])
	m.require(defaultConfig["dryRun"] == true, "dry-run.dryRun=%v", defaultConfig["dryRun"])
	flags := mediaAsMap(defaultConfig["flags"])
	m.require(flags != nil && flags["RUN_ONCE"] == true && flags["RUN_ON_START"] == true && flags["DRY_RUN"] == true, "dry-run flags=%+v", flags)
	intervals := mediaAsMap(defaultConfig["intervals"])
	m.require(intervals != nil &&
		m.number(intervals["LOCK_TTL_SECONDS"], "LOCK_TTL_SECONDS") == 900 &&
		m.number(intervals["LOCK_RETRY_MS"], "LOCK_RETRY_MS") == 10000 &&
		m.number(intervals["CHANNEL_LOCK_SECONDS"], "CHANNEL_LOCK_SECONDS") == 1200 &&
		m.number(intervals["QUEUE_BLOCK_TIMEOUT_SECONDS"], "QUEUE_BLOCK_TIMEOUT_SECONDS") == 5 &&
		m.number(intervals["JOB_MAX_ATTEMPTS"], "JOB_MAX_ATTEMPTS") == 3 &&
		m.number(intervals["REQUEUE_DELAY_MS"], "REQUEUE_DELAY_MS") == 2500, "default intervals=%+v", intervals)
	schedule := mediaAsMap(defaultConfig["schedule"])
	weekly := mediaAsMap(schedule["weekly"])
	monthly := mediaAsMap(schedule["monthly"])
	m.require(weekly != nil && monthly != nil, "dry-run schedule=%+v", schedule)
	dryStart := time.Now().UTC()
	m.require(m.number(weekly["utcDay"], "weekly day") == 1 && m.number(weekly["utcHour"], "weekly hour") == 0 && m.number(weekly["utcMinute"], "weekly minute") == 15,
		"weekly defaults=%+v", weekly)
	m.require(m.number(monthly["utcDay"], "monthly day") == 1 && m.number(monthly["utcHour"], "monthly hour") == 0 && m.number(monthly["utcMinute"], "monthly minute") == 30,
		"monthly defaults=%+v", monthly)
	m.require(regexp.MustCompile(`^\d{4}-W\d{2}$`).MatchString(mediaString(weekly["currentPeriodToken"])),
		"weekly currentPeriodToken=%v", weekly["currentPeriodToken"])
	m.require(mediaString(weekly["currentPeriodToken"]) == mediaStreamWeeklyToken(dryStart) ||
		mediaString(weekly["currentPeriodToken"]) == mediaStreamWeeklyToken(dryStart.Add(time.Second)), "weekly currentPeriodToken=%v want=%s", weekly["currentPeriodToken"], mediaStreamWeeklyToken(dryStart))
	m.require(mediaString(monthly["currentPeriodToken"]) == mediaStreamMonthlyToken(dryStart) ||
		mediaString(monthly["currentPeriodToken"]) == mediaStreamMonthlyToken(dryStart.Add(time.Second)), "monthly currentPeriodToken=%v want=%s", monthly["currentPeriodToken"], mediaStreamMonthlyToken(dryStart))
	keys := mediaAsMap(defaultConfig["keys"])
	m.require(keys != nil &&
		mediaString(keys["LOCK_KEY"]) == mediaStreamDefaultLock &&
		mediaString(keys["CHANNEL_LOCK_PREFIX"]) == "cron:stream-memory:running" &&
		mediaString(keys["STREAM_MEMORY_QUEUE_KEY"]) == mediaStreamQueueKey &&
		mediaString(keys["STREAM_MEMORY_DEAD_LETTER_KEY"]) == mediaStreamDeadLetterKey, "dry-run keys=%+v", keys)
	jobs := mediaAsMap(defaultConfig["jobs"])
	m.require(jobs != nil &&
		mediaString(jobs["STREAM_MEMORY_SUMMARY_JOB"]) == "stream-memory-summary" &&
		mediaString(jobs["STREAM_MEMORY_WEEKLY_JOB"]) == mediaStreamJobWeekly &&
		mediaString(jobs["STREAM_MEMORY_MONTHLY_JOB"]) == mediaStreamJobMonthly, "dry-run jobs=%+v", jobs)
	environment := mediaAsMap(defaultConfig["environment"])
	m.require(environment != nil &&
		mediaString(environment["NODE_ENV"]) == "production" &&
		mediaString(environment["STREAM_MEMORY_WORKER_LOCK_KEY"]) == "worker:stream-memory:lock (default)" &&
		mediaString(environment["STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS"]) == "900 (default)" &&
		mediaString(environment["STREAM_MEMORY_RUN_ON_START"]) == "true (default)", "dry-run environment=%+v", environment)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaStreamQueueKey).Result(); err != nil || exists != 0 {
		m.fail("dry-run touched redis queue exists=%d err=%v", exists, err)
	}

	overrideDry := m.runDryRun(map[string]string{
		"STREAM_MEMORY_WORKER_LOCK_KEY":             "media:dry-lock",
		"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS":     "60",
		"STREAM_MEMORY_WORKER_LOCK_RETRY_MS":        "1",
		"STREAM_MEMORY_CHANNEL_LOCK_PREFIX":         "media:running",
		"STREAM_MEMORY_CHANNEL_LOCK_SECONDS":        "10",
		"STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS": "0",
		"STREAM_MEMORY_JOB_MAX_ATTEMPTS":            "0",
		"STREAM_MEMORY_REQUEUE_DELAY_MS":            "1",
		"STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC":     "9",
		"STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC":    "99",
		"STREAM_MEMORY_WEEKLY_SCHEDULE_MINUTE_UTC":  "-1",
		"STREAM_MEMORY_MONTHLY_SCHEDULE_DAY_UTC":    "99",
		"STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC":   "0",
		"STREAM_MEMORY_MONTHLY_SCHEDULE_MINUTE_UTC": "0",
		"STREAM_MEMORY_RUN_ON_START":                "false",
	})
	var overrideConfig map[string]any
	m.noErr(json.Unmarshal([]byte(overrideDry.Stdout), &overrideConfig), "parse override dry-run JSON: %s", overrideDry.Stdout)
	overrideFlags := mediaAsMap(overrideConfig["flags"])
	m.require(overrideFlags["RUN_ON_START"] == false && overrideFlags["RUN_ONCE"] == true && overrideFlags["DRY_RUN"] == true, "override flags=%+v", overrideFlags)
	overrideIntervals := mediaAsMap(overrideConfig["intervals"])
	m.require(m.number(overrideIntervals["LOCK_TTL_SECONDS"], "override ttl") == 120 &&
		m.number(overrideIntervals["LOCK_RETRY_MS"], "override retry") == 2000 &&
		m.number(overrideIntervals["CHANNEL_LOCK_SECONDS"], "override channel lock") == 60 &&
		m.number(overrideIntervals["QUEUE_BLOCK_TIMEOUT_SECONDS"], "override queue block") == 1 &&
		m.number(overrideIntervals["JOB_MAX_ATTEMPTS"], "override attempts") == 1 &&
		m.number(overrideIntervals["REQUEUE_DELAY_MS"], "override requeue") == 800, "override intervals=%+v", overrideIntervals)
	overrideSchedule := mediaAsMap(overrideConfig["schedule"])
	overrideWeekly := mediaAsMap(overrideSchedule["weekly"])
	overrideMonthly := mediaAsMap(overrideSchedule["monthly"])
	m.require(m.number(overrideWeekly["utcDay"], "override weekly day") == 6 &&
		m.number(overrideWeekly["utcHour"], "override weekly hour") == 23 &&
		m.number(overrideWeekly["utcMinute"], "override weekly minute") == 0, "override weekly=%+v", overrideWeekly)
	m.require(m.number(overrideMonthly["utcDay"], "override monthly day") == 28 &&
		m.number(overrideMonthly["utcHour"], "override monthly hour") == 0 &&
		m.number(overrideMonthly["utcMinute"], "override monthly minute") == 0, "override monthly=%+v", overrideMonthly)
	overrideKeys := mediaAsMap(overrideConfig["keys"])
	m.require(mediaString(overrideKeys["LOCK_KEY"]) == "media:dry-lock" && mediaString(overrideKeys["CHANNEL_LOCK_PREFIX"]) == "media:running",
		"override keys=%+v", overrideKeys)
	overrideEnvironment := mediaAsMap(overrideConfig["environment"])
	m.require(mediaString(overrideEnvironment["STREAM_MEMORY_WORKER_LOCK_KEY"]) == "media:dry-lock" &&
		mediaString(overrideEnvironment["STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS"]) == "60" &&
		mediaString(overrideEnvironment["STREAM_MEMORY_RUN_ON_START"]) == "false", "override environment=%+v", overrideEnvironment)

	// Invalid numeric config fails before connecting or writing state.
	invalid := m.runFail(map[string]string{"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS": "abc"})
	m.require(strings.Contains(invalid.Stderr, "invalid numeric environment value"), "invalid env stderr=%s", invalid.Stderr)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaStreamQueueKey, mediaStreamDefaultLock).Result(); err != nil || exists != 0 {
		m.fail("invalid env touched redis exists=%d err=%v", exists, err)
	}

	mediaHoldStreamMemoryBackground(m)

	// Seed two twitch streamers plus a non-twitch account; the refresh writes the
	// UTF-8 account hashes and the streamer set before the scheduler tick.
	m.clearCollections("users", mediaStreamIntentColl)
	now := time.Now().UTC()
	channels := []string{"media-ch-ñandú😀", "media-ch-日本語"}
	users := m.s.DB.Collection("users")
	_, err := users.InsertMany(m.ctx, []any{
		bson.M{
			"_id":                  bson.NewObjectID(),
			"accounts":             bson.A{bson.M{"type": "twitch", "id": channels[0], "name": "Ñandú 🎬"}},
			"plan_tier":            "free",
			"polar_plan_event_at":  now.Add(-time.Hour),
			"polar_plan_event_key": "media-evt-a",
		},
		bson.M{
			"_id":                  bson.NewObjectID(),
			"accounts":             bson.A{bson.M{"type": "twitch", "id": channels[1], "name": "日本語"}},
			"plan_tier":            "premium",
			"polar_plan_event_at":  now.Add(-time.Hour),
			"polar_plan_event_key": "media-evt-b",
		},
		bson.M{
			"_id":      bson.NewObjectID(),
			"accounts": bson.A{bson.M{"type": "kick", "id": "media-kick-only"}},
		},
	})
	m.noErr(err, "insert stream-memory users")

	weeklyEnv := mediaStreamScheduleEnv(true, nil)
	started := time.Now().UTC()
	weeklyRes := m.runOK(weeklyEnv)
	ended := time.Now().UTC()
	weeklyLogs := mediaAllLogs(weeklyRes)
	scheduled := mediaRequireLog(m, weeklyLogs, "Scheduled maintenance jobs for cadence")
	m.require(mediaString(scheduled.Data["cadence"]) == "weekly", "scheduled cadence=%v", scheduled.Data["cadence"])
	token := mediaStreamWeeklyToken(started)
	mediaRequireScheduledPeriodToken(m, scheduled, token, "weekly scheduled")
	m.require(int(m.number(scheduled.Data["channels"], "scheduled channels")) == 2, "scheduled channels=%v", scheduled.Data["channels"])
	m.require(int(m.number(scheduled.Data["enqueued"], "scheduled enqueued")) == 2, "scheduled enqueued=%v", scheduled.Data["enqueued"])
	initialized := mediaRequireLogFor(m, weeklyLogs, "Stream memory worker initialized", "stream_memory")
	m.require(initialized.Data["runOnce"] == true && initialized.Data["runOnStart"] == true, "initialized log=%+v", initialized.Data)

	members, err := m.s.Redis.SMembers(m.ctx, "streamers:by:id").Result()
	m.noErr(err, "read streamers set")
	sort.Strings(members)
	m.require(mediaEqualStrings(members, mediaSortedStrings(channels)), "streamers:by:id=%v want %v", members, channels)
	accountHash, err := m.s.Redis.HGetAll(m.ctx, "accounts:twitch:"+channels[0]+":data").Result()
	m.noErr(err, "read account hash")
	m.require(accountHash["id"] == channels[0] && accountHash["name"] == "Ñandú 🎬", "account hash=%+v", accountHash)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaStreamCustomLock).Result(); err != nil || exists != 0 {
		m.fail("stream-memory custom lock not released exists=%d err=%v", exists, err)
	}
	if exists, err := m.s.Redis.Exists(m.ctx, mediaStreamDefaultLock).Result(); err != nil || exists != 1 || func() bool {
		value, _ := m.s.Redis.Get(m.ctx, mediaStreamDefaultLock).Result()
		return value != "media-background-hold"
	}() {
		m.fail("background hold lock changed exists=%d err=%v", exists, err)
	}

	rawQueue, err := m.s.Redis.LRange(m.ctx, mediaStreamQueueKey, 0, -1).Result()
	m.noErr(err, "read stream-memory queue")
	m.require(len(rawQueue) == 2, "stream-memory queue length=%d want 2", len(rawQueue))
	queuedByName := map[string]map[string]any{}
	queuedIDs := map[string]bool{}
	for _, raw := range rawQueue {
		var job map[string]any
		m.noErr(json.Unmarshal([]byte(raw), &job), "parse queued stream-memory job: %s", raw)
		jobName := mediaString(job["job"])
		m.require(jobName == mediaStreamJobWeekly, "queued job=%q want weekly", jobName)
		channel := mediaString(job["channelID"])
		m.require(job["accountID"] == channel, "queued accountID=%v channel=%q", job["accountID"], channel)
		m.require(mediaString(job["requestedBy"]) == "stream_memory_worker_scheduler", "queued requestedBy=%v", job["requestedBy"])
		wantDedupe := "cron:jobs:dedupe:stream-memory-weekly:" + channel + ":" + token
		m.require(mediaString(job["dedupeKey"]) == wantDedupe, "queued dedupeKey=%v want %s", job["dedupeKey"], wantDedupe)
		data := mediaAsMap(job["data"])
		m.require(mediaString(data["cadence"]) == "weekly" &&
			mediaString(data["periodToken"]) == token &&
			mediaString(data["reason"]) == "weekly_scheduled" &&
			mediaString(data["source"]) == "weekly_maintenance", "queued data=%+v", data)
		id := mediaString(job["id"])
		m.require(id != "", "queued job missing id")
		queuedIDs[id] = true
		queuedByName[channel] = job
	}
	m.require(len(queuedByName) == 2, "queued channels=%+v", queuedByName)

	var intents []bson.M
	cursor, err := m.s.DB.Collection(mediaStreamIntentColl).Find(m.ctx, bson.M{"queueKey": mediaStreamQueueKey})
	m.noErr(err, "query cron_job_intents")
	m.noErr(cursor.All(m.ctx, &intents), "decode cron_job_intents")
	m.require(len(intents) == 2, "intent count=%d want 2", len(intents))
	seenChannels := map[string]bool{}
	for _, intent := range intents {
		m.require(mediaString(intent["status"]) == "queued", "intent status=%v", intent["status"])
		m.require(mediaString(intent["queueKey"]) == mediaStreamQueueKey, "intent queueKey=%v", intent["queueKey"])
		if automatic, present := intent["automaticKey"]; present && automatic != nil && automatic != "" {
			m.fail("maintenance intent unexpectedly has automaticKey=%v", automatic)
		}
		payload := mediaAsMap(intent["payload"])
		m.require(payload != nil, "intent payload missing: %+v", intent)
		channel := mediaString(payload["channelID"])
		m.require(mediaString(payload["job"]) == mediaStreamJobWeekly, "intent payload job=%v", payload["job"])
		m.require(queuedIDs[mediaString(payload["id"])], "intent payload id=%v missing from queue", payload["id"])
		data := mediaAsMap(payload["data"])
		m.require(mediaString(data["cadence"]) == "weekly" && mediaString(data["source"]) == "weekly_maintenance", "intent payload data=%+v", data)
		dedupeKey := mediaString(payload["dedupeKey"])
		m.require(strings.HasPrefix(dedupeKey, "cron:jobs:dedupe:stream-memory-weekly:"), "intent dedupeKey=%q", dedupeKey)
		m.require(mediaString(intent["activeKey"]) == mediaStreamQueueKey+"\x00"+dedupeKey, "intent activeKey=%v", intent["activeKey"])
		dedupeUntil := m.timeValue(intent["dedupeUntil"], "intent dedupeUntil")
		m.require(dedupeUntil.After(started.Add(6*24*time.Hour)) && dedupeUntil.Before(ended.Add(8*24*time.Hour)),
			"intent dedupeUntil=%s not ~7d", dedupeUntil)
		for _, field := range []string{"dueAt", "nextPublishAt", "createdAt", "updatedAt"} {
			stamp := m.timeValue(intent[field], "intent "+field)
			m.require(stamp.After(started.Add(-time.Minute)) && stamp.Before(ended.Add(time.Minute)), "intent %s=%s outside run window", field, stamp)
		}
		m.require(m.timeValue(intent["dueAt"], "dueAt").Equal(m.timeValue(intent["nextPublishAt"], "nextPublishAt")), "maintenance dueAt != nextPublishAt")
		seenChannels[channel] = true
	}
	m.require(seenChannels[channels[0]] && seenChannels[channels[1]], "intent channels=%+v", seenChannels)

	// Replaying the same tick reuses the durable intents without duplicate queue items.
	replayRes := m.runOK(weeklyEnv)
	replayLogs := mediaAllLogs(replayRes)
	replayScheduled := mediaRequireLog(m, replayLogs, "Scheduled maintenance jobs for cadence")
	m.require(int(m.number(replayScheduled.Data["enqueued"], "replay enqueued")) == 0, "replay enqueued=%v want 0", replayScheduled.Data["enqueued"])
	m.require(int(m.number(replayScheduled.Data["channels"], "replay channels")) == 2, "replay channels=%v", replayScheduled.Data["channels"])
	replayQueue, err := m.s.Redis.LRange(m.ctx, mediaStreamQueueKey, 0, -1).Result()
	m.noErr(err, "read replay queue")
	m.require(len(replayQueue) == 2, "replay queue length=%d want 2", len(replayQueue))
	m.require(m.count(mediaStreamIntentColl, bson.M{"queueKey": mediaStreamQueueKey}) == 2, "replay intent count changed")

	// --once is the scheduler tick only: seeded queue and processing payloads stay untouched.
	m.clearCollections(mediaStreamIntentColl)
	m.clearRedis(mediaStreamQueueKey, mediaStreamProcessingKey, mediaStreamDeadLetterKey)
	untouchedQueue := `{"id":"media-unsupported","job":"other-job","requestedAt":"2026-12-17T00:00:00.000Z","channelID":"media-ch-x"}`
	untouchedProcessing := `{"id":"media-processing","job":"stream-memory-summary","requestedAt":"2026-12-17T00:00:00.000Z","channelID":"media-ch-y"}`
	m.noErr(m.s.Redis.LPush(m.ctx, mediaStreamQueueKey, untouchedQueue).Err(), "seed untouched queue")
	m.noErr(m.s.Redis.LPush(m.ctx, mediaStreamProcessingKey, untouchedProcessing).Err(), "seed untouched processing")
	nonMatching := mediaStreamNonMatchingEnv(nil)
	onceRes := m.runOK(nonMatching)
	mediaRequireLog(m, mediaAllLogs(onceRes), "Stream memory worker initialized")
	afterQueue, err := m.s.Redis.LRange(m.ctx, mediaStreamQueueKey, 0, -1).Result()
	m.noErr(err, "read untouched queue")
	m.require(len(afterQueue) == 1 && afterQueue[0] == untouchedQueue, "once consumed queue payload: %v", afterQueue)
	afterProcessing, err := m.s.Redis.LRange(m.ctx, mediaStreamProcessingKey, 0, -1).Result()
	m.noErr(err, "read untouched processing")
	m.require(len(afterProcessing) == 1 && afterProcessing[0] == untouchedProcessing, "once consumed processing payload: %v", afterProcessing)
	deadLetter, err := m.s.Redis.LLen(m.ctx, mediaStreamDeadLetterKey).Result()
	m.noErr(err, "read dead-letter length")
	m.require(deadLetter == 0, "once wrote dead-letter length=%d", deadLetter)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaStreamCustomLock).Result(); err != nil || exists != 0 {
		m.fail("once left custom lock exists=%d err=%v", exists, err)
	}

	// Custom lock contention waits past another owner's short TTL, then releases.
	contentionKey := "media:stream-memory:contention"
	m.clearRedis(mediaStreamQueueKey, mediaStreamProcessingKey, mediaStreamDeadLetterKey, contentionKey)
	m.noErr(m.s.Redis.Set(m.ctx, contentionKey, "other-owner", 3000*time.Millisecond).Err(), "seed contention lock")
	contentionEnv := mediaStreamNonMatchingEnv(map[string]string{
		"STREAM_MEMORY_WORKER_LOCK_KEY":         contentionKey,
		"STREAM_MEMORY_WORKER_LOCK_RETRY_MS":    "2000",
		"STREAM_MEMORY_WORKER_LOCK_TTL_SECONDS": "120",
	})
	contendStart := time.Now()
	contendRes := m.runOKTimeout(contentionEnv, 15*time.Second)
	contendDuration := time.Since(contendStart)
	m.require(contendDuration >= 1500*time.Millisecond, "lock contention returned too quickly: %s", contendDuration)
	contendLogs := mediaAllLogs(contendRes)
	mediaRequireLog(m, contendLogs, "Another stream memory worker is active. Waiting for lock.")
	if exists, err := m.s.Redis.Exists(m.ctx, contentionKey).Result(); err != nil || exists != 0 {
		m.fail("contention lock not released exists=%d err=%v", exists, err)
	}

	// Monthly schedule uses the monthly job/dedupe/data when the UTC day can match.
	if monthlyDay := now.Day(); monthlyDay <= 28 {
		m.clearCollections(mediaStreamIntentColl)
		m.clearRedis(mediaStreamQueueKey, mediaStreamProcessingKey, mediaStreamDeadLetterKey)
		monthlyEnv := mediaStreamScheduleEnv(false, nil)
		monthlyStart := time.Now().UTC()
		monthlyRes := m.runOK(monthlyEnv)
		monthlyEnd := time.Now().UTC()
		monthlyLogs := mediaAllLogs(monthlyRes)
		monthlyScheduled := mediaRequireLog(m, monthlyLogs, "Scheduled maintenance jobs for cadence")
		m.require(mediaString(monthlyScheduled.Data["cadence"]) == "monthly", "monthly cadence=%v", monthlyScheduled.Data["cadence"])
		monthToken := mediaStreamMonthlyToken(monthlyStart)
		mediaRequireScheduledPeriodToken(m, monthlyScheduled, monthToken, "monthly scheduled")
		m.require(int(m.number(monthlyScheduled.Data["channels"], "monthly channels")) == 2 && int(m.number(monthlyScheduled.Data["enqueued"], "monthly enqueued")) == 2,
			"monthly scheduled=%+v", monthlyScheduled.Data)
		monthlyRaw, err := m.s.Redis.LRange(m.ctx, mediaStreamQueueKey, 0, -1).Result()
		m.noErr(err, "read monthly queue")
		m.require(len(monthlyRaw) == 2, "monthly queue length=%d want 2", len(monthlyRaw))
		monthlyChannels := map[string]bool{}
		for _, raw := range monthlyRaw {
			var job map[string]any
			m.noErr(json.Unmarshal([]byte(raw), &job), "parse monthly job: %s", raw)
			channel := mediaString(job["channelID"])
			monthlyChannels[channel] = true
			m.require(mediaString(job["job"]) == mediaStreamJobMonthly, "monthly job=%v", job["job"])
			wantDedupe := "cron:jobs:dedupe:stream-memory-monthly:" + channel + ":" + monthToken
			m.require(mediaString(job["dedupeKey"]) == wantDedupe, "monthly dedupe=%v want %s", job["dedupeKey"], wantDedupe)
			data := mediaAsMap(job["data"])
			m.require(mediaString(data["cadence"]) == "monthly" && mediaString(data["periodToken"]) == monthToken &&
				mediaString(data["reason"]) == "monthly_scheduled" && mediaString(data["source"]) == "monthly_maintenance", "monthly data=%+v", data)
		}
		m.require(len(monthlyChannels) == 2, "monthly channels=%+v", monthlyChannels)
		var monthlyIntents []bson.M
		monthlyCursor, err := m.s.DB.Collection(mediaStreamIntentColl).Find(m.ctx, bson.M{"queueKey": mediaStreamQueueKey})
		m.noErr(err, "query monthly intents")
		m.noErr(monthlyCursor.All(m.ctx, &monthlyIntents), "decode monthly intents")
		m.require(len(monthlyIntents) == 2, "monthly intent count=%d", len(monthlyIntents))
		for _, intent := range monthlyIntents {
			m.require(mediaString(intent["status"]) == "queued", "monthly intent status=%v", intent["status"])
			payload := mediaAsMap(intent["payload"])
			m.require(mediaString(payload["job"]) == mediaStreamJobMonthly, "monthly intent payload job=%v", payload["job"])
			dedupeUntil := m.timeValue(intent["dedupeUntil"], "monthly dedupeUntil")
			m.require(dedupeUntil.After(monthlyStart.Add(30*24*time.Hour)) && dedupeUntil.Before(monthlyEnd.Add(32*24*time.Hour)),
				"monthly dedupeUntil=%s not ~31d", dedupeUntil)
		}
	}

	// Supplementary IN-PROCESS injected check (not compiled CLI coverage):
	// real stream-memory decider + Polar LLM usage billing over lab Redis/Mongo
	// with a fake HTTP Doer. The mandatory /app/cron CLI cases above are kept.
	mediaPolarStreamMemoryInjected(m)
}
