package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func defenseCheckLedgerQueue(ctx context.Context, s *lab.Suite) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := defenseCase{ctx, s}
	const (
		queue          = "cron:jobs:queue"
		dead           = "cron:jobs:dead-letter"
		channel        = "fl-busy"
		lock           = "cron:follow-ledger:running:" + channel
		owner          = `{"reason":"daily_utc_sweep","at":"2026-12-17T00:00:00Z"}`
		missingKey     = "cron:jobs:dedupe:follow-ledger-sync:missing"
		unsupportedKey = "cron:jobs:dedupe:unsupported"
		busyKey        = "cron:jobs:dedupe:follow-ledger-sync:" + channel
		requestedAt    = "2026-12-17T00:00:01.000Z"
	)
	if err := s.Redis.Set(ctx, lock, owner, time.Minute).Err(); err != nil {
		return err
	}
	for _, key := range []string{missingKey, unsupportedKey, busyKey} {
		if err := s.Redis.Set(ctx, key, "1", time.Minute).Err(); err != nil {
			return err
		}
	}
	unsupported := map[string]string{
		"id": "unsupported", "job": "other-job", "requestedAt": requestedAt,
		"requestedBy": "検証🌟", "dedupeKey": unsupportedKey,
	}
	busy := map[string]string{
		"id": "locked", "job": "follow-ledger-sync", "requestedAt": requestedAt,
		"channelID": channel, "dedupeKey": busyKey,
	}
	// BLPOP consumes left to right. Padding distinguishes the untouched last
	// input from the normalized job pushed back after lock contention.
	input := maps.Clone(busy)
	input["channelID"] = " " + channel + " "
	raw := defenseMustJSON(input)
	if err := s.Redis.RPush(ctx, queue, `{"job":`, `{"job":"  "}`,
		defenseMustJSON(map[string]string{"job": "follow-ledger-sync", "dedupeKey": missingKey}),
		defenseMustJSON(unsupported), raw).Err(); err != nil {
		return err
	}
	vars := map[string]string{"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "1"}
	if err := s.RunUntil(ctx, vars, func(probe context.Context) (bool, error) {
		left, err := s.Redis.LRange(probe, queue, 0, 1).Result()
		return len(left) == 1 && left[0] != raw, err
	}); err != nil {
		return err
	}
	return errors.Join(
		d.ledgerSingleJob(dead, unsupported),
		d.ledgerSingleJob(queue, busy),
		d.absentKeys(missingKey, unsupportedKey),
		d.keyValue(lock, owner),
		d.keyValue(busyKey, "1"),
		d.keyTTLBetween(lock, 50*time.Second, time.Minute),
		d.keyTTLBetween(busyKey, 50*time.Second, time.Minute),
		d.count("follow_relationship_ledgers", bson.M{}, 0),
	)
}

func (d defenseCase) ledgerSingleJob(key string, want map[string]string) error {
	items, err := d.Redis.LRange(d.ctx, key, 0, 1).Result()
	if err != nil {
		return err
	}
	var got map[string]string
	if len(items) != 1 || json.Unmarshal([]byte(items[0]), &got) != nil || !maps.Equal(got, want) {
		return fmt.Errorf("%s must contain exactly the expected normalized job", key)
	}
	return nil
}
