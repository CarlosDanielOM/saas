package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("stream-memory", mediaMemory) }

func mediaMemory(ctx context.Context, s *lab.Suite) error {
	const queue = "cron:stream-memory:queue"
	const channel = "7921"
	const lock = "worker:stream-memory:lock"
	_, err := s.DB.Collection("users").InsertOne(ctx, bson.M{"plan_tier": "premium", "accounts": bson.A{
		bson.M{"type": "kick", "id": "other"}, bson.M{"type": "twitch", "id": channel, "name": "mañana猫", "actived": true},
	}})
	if err != nil {
		return err
	}
	// bb6f4075 --once is scheduler-only, even with a ready summary in Redis.
	const untouched = `{"id":"untouched","job":"stream-memory-summary","channelID":"7921","requestedAt":"2026-01-01T00:00:00Z"}`
	if err := s.Redis.RPush(ctx, queue, untouched).Err(); err != nil {
		return err
	}
	hour := strconv.Itoa((time.Now().UTC().Hour() + 12) % 24)
	vars := map[string]string{"SECRET_KEY": "fixture", "STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC": hour,
		"STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC": hour, "STREAM_MEMORY_RUN_ON_START": "false"}
	if err := s.Once(ctx, vars); err != nil {
		return err
	}
	if list, err := s.Redis.LRange(ctx, queue, 0, -1).Result(); err != nil || !slices.Equal(list, []string{untouched}) {
		return fmt.Errorf("off-schedule tick changed existing queue")
	}
	if err := mediaCount(ctx, s, mediaIntents, bson.M{}, 0); err != nil {
		return err
	}
	if ok, err := s.Redis.SIsMember(ctx, "streamers:by:id", channel).Result(); err != nil || !ok {
		return fmt.Errorf("missing Twitch streamer")
	}
	account, err := s.Redis.HGetAll(ctx, "accounts:twitch:"+channel+":data").Result()
	if err != nil || account["name"] != "mañana猫" || account["plan_tier"] != "premium" || account["actived"] != "true" {
		return fmt.Errorf("incorrect streamer projection")
	}
	if n, err := s.Redis.Exists(ctx, lock, "accounts:twitch:other:data").Result(); err != nil || n != 0 {
		return fmt.Errorf("leaked lock or non-Twitch projection")
	}

	// January 1 falls in the preceding ISO year. The two jobs have distinct
	// acceptance windows, with the monthly LPUSH ahead of the weekly one.
	at := time.Date(2027, 1, 1, 3, 31, 0, 0, time.UTC)
	vars["STREAM_MEMORY_WEEKLY_SCHEDULE_DAY_UTC"] = "5"
	vars["STREAM_MEMORY_WEEKLY_SCHEDULE_HOUR_UTC"] = "3"
	vars["STREAM_MEMORY_MONTHLY_SCHEDULE_HOUR_UTC"] = "3"
	tick := func() error { return s.Injected(ctx, vars, nil, mediaAt(at)) }
	// Force publication to fail after Mongo acceptance. A later scheduler
	// tick must republish that same weekly intent before scheduling monthly.
	if err := s.Redis.Set(ctx, queue, "wrong-type", time.Minute).Err(); err != nil {
		return err
	}
	if err := tick(); err == nil || ctx.Err() != nil {
		return fmt.Errorf("queue publication failure was not reported")
	}
	var accepted struct {
		ID string `bson:"jobID"`
	}
	if err := s.DB.Collection(mediaIntents).FindOne(ctx, bson.M{
		"status": "queued", "queueKey": queue, "payload.job": "memory-maintenance-weekly",
	}).Decode(&accepted); err != nil {
		return err
	}
	// Simulate expiry of a crashed scheduler's worker lock as well.
	if err := s.Redis.Del(ctx, queue, lock).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, queue, untouched).Err(); err != nil {
		return err
	}
	if err := tick(); err != nil {
		return err
	}
	original, err := s.Redis.LRange(ctx, queue, 0, -1).Result()
	if err != nil || len(original) != 3 || original[2] != untouched {
		return fmt.Errorf("expected two scheduled messages ahead of summary")
	}
	for i, c := range []struct {
		cadence, token string
		days           int
	}{{"monthly", "2027-01", 31}, {"weekly", "2026-W53", 7}} {
		var j struct {
			ID, Job, ChannelID, AccountID, RequestedBy, DedupeKey string
			RequestedAt                                           time.Time
			Data                                                  struct{ Cadence, PeriodToken, Reason, Source string }
		}
		if err := json.Unmarshal([]byte(original[i]), &j); err != nil {
			return err
		}
		if c.cadence == "weekly" && j.ID != accepted.ID {
			return fmt.Errorf("weekly recovery replaced the original acceptance")
		}
		key := "cron:jobs:dedupe:stream-memory-" + c.cadence + ":" + channel + ":" + c.token
		if j.ID == "" || j.Job != "memory-maintenance-"+c.cadence || j.ChannelID != channel || j.AccountID != channel ||
			j.RequestedBy != "stream_memory_worker_scheduler" || j.DedupeKey != key || !j.RequestedAt.Equal(at) ||
			j.Data.Cadence != c.cadence || j.Data.PeriodToken != c.token || j.Data.Source != c.cadence+"_maintenance" || j.Data.Reason != c.cadence+"_scheduled" {
			return fmt.Errorf("invalid %s memory payload", c.cadence)
		}
		filter := mediaIntent(j.ID, "queued")
		filter["queueKey"] = queue
		filter["activeKey"] = queue + "\x00" + key
		filter["payload.data.periodToken"] = c.token
		filter["payload.job"] = j.Job
		filter["payload.channelID"] = channel
		filter["dueAt"] = at
		filter["dedupeUntil"] = at.AddDate(0, 0, c.days)
		if err := mediaCount(ctx, s, mediaIntents, filter, 1); err != nil {
			return err
		}
	}
	if err := mediaIntentIndexes(ctx, s); err != nil {
		return err
	}
	if err := tick(); err != nil {
		return err
	}
	if got, err := s.Redis.LRange(ctx, queue, 0, -1).Result(); err != nil || !slices.Equal(got, original) {
		return fmt.Errorf("repeated tick duplicated work")
	}
	if err := s.Redis.LPop(ctx, queue).Err(); err != nil {
		return err
	}
	if err := tick(); err != nil {
		return err
	}
	if got, err := s.Redis.LRange(ctx, queue, 0, -1).Result(); err != nil || !slices.Equal(got, original) {
		return fmt.Errorf("lost monthly transport was not republished with its canonical identity")
	}
	if n, err := s.Redis.Exists(ctx, lock, "cron:stream-memory:processing", "cron:stream-memory:dead-letter").Result(); err != nil || n != 0 {
		return fmt.Errorf("unexpected memory worker residue")
	}
	if err := mediaCount(ctx, s, mediaIntents, bson.M{}, 2); err != nil {
		return err
	}
	if err := mediaMemoryRecovery(ctx, s, untouched); err != nil {
		return err
	}
	return mediaMemoryMaintenanceSkip(ctx, s)
}
