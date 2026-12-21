package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func billingReceipts(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const (
		q          = billingReceiptQ
		processing = "cron:ai-usage-receipts:processing"
		lock       = "worker:ai-usage-receipts:lock"
		health     = "ai-usage:queue-health:receipts"
		generation = "twitch:601:ai:usage-receipts:generation"
		receipts   = "ai_usage_receipts"
		daily      = "ai_usage_dailies"
	)
	now := time.Now().UTC().Truncate(time.Millisecond)
	day := now.Truncate(billingDay).Add(-40 * billingDay)
	at := day.Add(12*time.Hour + 123*time.Millisecond)
	date := day.Format(time.DateOnly)
	if _, err := s.DB.Collection("users").InsertMany(ctx, []bson.M{
		billingUser(bson.NewObjectID(), "601", billingCustomer, "premium", day),
		billingUser(bson.NewObjectID(), "602", "pro-customer", "pro", day),
	}); err != nil {
		return err
	}

	makeRow := func(id string, credits int, extra bson.M) string {
		row := bson.M{"enqueuedAt": now.Add(-3 * time.Second), "id": id, "channelID": "601", "customerId": billingCustomer, "occurredAt": at, "credits": credits, "category": "tts", "provider": "fish", "source": "ast", "itemized": true}
		for key, value := range extra {
			row[key] = value
		}
		data, _ := json.Marshal(row)
		return string(data)
	}
	first := makeRow("e1", 48, bson.M{"model": "drama", "quantity": 32, "unit": "characters", "voice": "$credits", "discount": "brand_banner", "listCredits": 53})
	replay := makeRow("e1", 999, bson.M{"model": "wrong", "voice": "wrong", "costUsd": 0.00008, "actorId": " 72 ", "actorLogin": " CaT_1 ", "actorName": "\u0001$" + strings.Repeat("🐈", 64), "receiptSource": "redemption"})
	grant := makeRow("grant", -100, bson.M{"category": "credit_adjustment", "source": "free_credit_reset_worker"})
	debit := makeRow("debit", 7, bson.M{"category": "credit_adjustment", "entryKind": "adjustment", "operation": "correction"})
	expired := makeRow("expired", 1, bson.M{"channelID": "603"})
	pro := makeRow("pro", 12, bson.M{"channelID": "602", "customerId": "pro-customer", "occurredAt": at.Add(-40 * billingDay)})
	free := makeRow("free", 2, bson.M{"channelID": "603", "occurredAt": now, "category": "invalid", "actorLogin": "bad-login", "costUsd": -1})
	const malformed = `{"credits":"oops"}`
	claimedAt := now.Add(-time.Minute).UnixMilli()
	if err := s.Redis.HSet(ctx, health, "processingSince", claimedAt).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, processing, first, grant).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, q, malformed, debit, expired, pro, free).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, lock, "other", time.Minute).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := errors.Join(b.value(lock, "other"), b.list(processing, first, grant), b.count(receipts, bson.M{}, 0)); err != nil {
		return err
	}
	if err := s.Redis.Del(ctx, lock).Err(); err != nil {
		return err
	}

	// Force a real, recoverable write failure in this disposable database only.
	collMod := func(validator bson.M) error {
		return s.DB.RunCommand(ctx, bson.D{{Key: "collMod", Value: receipts}, {Key: "validator", Value: validator}}).Err()
	}
	exists, err := s.DB.ListCollectionNames(ctx, bson.M{"name": receipts})
	if err != nil {
		return err
	}
	if len(exists) == 0 {
		if err := s.DB.CreateCollection(ctx, receipts); err != nil {
			return err
		}
	}
	if err := collMod(bson.M{"entryId": bson.M{"$ne": "e1"}}); err != nil {
		return err
	}
	if err := s.Redis.Del(ctx, "observability:v1:inbox").Err(); err != nil {
		return err
	}
	_, err = s.Exec(ctx, map[string]string{"AI_USAGE_RECEIPTS_BATCH_SIZE": "3"}, "--once")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return fmt.Errorf("partial receipt failure expected exit 1, got %v", err)
	}
	if since, err := s.Redis.HGet(ctx, health, "processingSince").Int64(); err != nil || since != claimedAt {
		return errors.New("reclaim reset processing age")
	}
	if err := receiptMetrics(ctx, s); err != nil {
		return err
	}
	retry := q + ":attempts:" + billingHash(first)
	if err := errors.Join(b.list(q, debit, expired, pro, free, first), b.list(q+":dead", malformed),
		b.value(retry, "1"), b.ttl(retry, 7*billingDay), b.absent(processing, lock, q+":attempts:"+billingHash(malformed)),
		b.value(generation, "1"), b.count(receipts, bson.M{"entryId": "grant", "entryKind": "adjustment", "adjustmentType": "monthly_reset"}, 1)); err != nil {
		return err
	}
	if err := collMod(bson.M{}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := errors.Join(b.value(generation, "3"), b.absent(retry, q, processing, lock),
		b.count(receipts, bson.M{"channelID": "603", "entryId": "free", "category": "uncategorized", "actorLogin": bson.M{"$type": "null"}, "costUsd": bson.M{"$type": "null"}, "retentionTier": "free", "expiresAt": now.Add(30 * billingDay)}, 1),
		b.count(receipts, bson.M{"entryId": "pro", "retentionTier": "pro", "expiresAt": at.Add(50 * billingDay)}, 1),
		b.value("twitch:603:ai:usage-receipts:generation", "2")); err != nil {
		return err
	}

	// Simulate interruption between receipt insert and daily rollup. Replay enriches
	// only missing fields and repairs the missing day without charging again.
	if _, err := s.DB.Collection(daily).DeleteOne(ctx, bson.M{"channelID": "601"}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("ai_usage_dashboards").InsertOne(ctx, bson.M{"channelID": "601", "customerId": billingCustomer, "key": "one", "dirty": false, "refreshedAt": now, "expiresAt": now.Add(time.Hour),
		"request": bson.M{"channelID": "601", "customerId": billingCustomer, "planTier": "premium", "accountCreatedAt": day.Format(time.RFC3339), "window": bson.M{"from": date, "to": date, "days": bson.A{date}, "timeZone": "UTC", "startTimestamp": day.Format(time.RFC3339), "endTimestampExclusive": day.Add(billingDay).Format(time.RFC3339)}}}); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, q, replay).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	snapshot, err := s.Redis.Get(ctx, health+":snapshot").Result()
	if err != nil {
		return err
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(snapshot), &status); err != nil {
		return err
	}
	failures, err := s.Redis.HGet(ctx, health, "observedFailures").Result()
	if err != nil || failures != "2" {
		return errors.New("receipt queue failure counter mismatch")
	}
	if err := errors.Join(
		b.index(receipts, "channelID customerId aggDay aggPending", false, false),
		b.index(receipts, "channelID customerId occurredAt expiresAt category entryKind credits", false, false),
		b.count(receipts, bson.M{}, 5),
		b.count(receipts, bson.M{"_id": bson.M{"$type": "objectId"}, "entryId": "e1", "customerId": billingCustomer, "channelID": "601", "occurredAt": at, "expiresAt": at.Add(60 * billingDay), "retentionTier": "premium", "credits": 48, "actorId": "72", "actorLogin": "cat_1", "actorName": "$" + strings.Repeat("🐈", 63), "source": "redemption", "model": "drama", "voice": "$credits", "itemized": true, "costUsd": bson.M{"$type": "double", "$eq": 0.00008}, "discount": "brand_banner", "listCredits": 53}, 1),
		b.count(daily, bson.M{"date": date, "dayStart": day, "channelID": "601", "customerId": billingCustomer, "transactionCount": 1, "spentCredits": 48, "grantedCredits": 100, "netConsumedCredits": -45, "categories.tts.credits": 48, "categories.tts.transactionCount": 1, "categories.credit_adjustment": bson.M{"$exists": false}, "expiresAt": at.Add(60 * billingDay)}, 1),
		b.count("ai_usage_dashboards", bson.M{"key": "one", "dirty": false, "data.summary.netConsumedCredits": -45, "data.summary.adjustmentDebitedCredits": 7, "data.summary.savedCredits": 5, "data.summary.daily.0.credits": 48}, 1),
		b.index(receipts, "channelID customerId entryId", true, false), b.index(receipts, "expiresAt", false, true),
		b.index(daily, "channelID customerId date", true, false), b.index(daily, "expiresAt", false, true),
		b.value(generation, "4"), b.absent(q, processing, lock, "locks:ai-usage-write:"+billingHash(`["601","11111111-1111-4111-8111-111111111111"]`)),
		billingFields(status, map[string]any{"queue": "receipts", "pending": 0.0, "processing": 0.0, "dead": 1.0, "failures": 2.0, "reasons": []any{"dead_letters"}}),
		b.ttl(health+":snapshot", 300*time.Second), b.ttl(health+":alert", 300*time.Second), b.ttl("ai-usage:queue-health:backfills:snapshot", 300*time.Second)); err != nil {
		return err
	}
	return b.receiptRecovery()
}

// The first claim fails and requeues, the second is a valid grant, the
// third is malformed with no queue timestamp. None should be counted twice.
func receiptMetrics(ctx context.Context, s *lab.Suite) error {
	batches, err := s.Redis.LRange(ctx, "observability:v1:inbox", 0, 99).Result()
	if err != nil {
		return err
	}
	counts := map[string]int{}
	var deadAdded float64
	for _, raw := range batches {
		var batch struct {
			Service string
			Metrics []struct {
				Kind, Name, Channel, Outcome string
				Count                        int
				Histogram                    []int
				Sum                          float64
			}
		}
		if json.Unmarshal([]byte(raw), &batch) != nil || batch.Service != "cron" {
			return errors.New("bad receipt telemetry batch")
		}
		for _, row := range batch.Metrics {
			if row.Kind != "cron_worker" {
				continue
			}
			name, ok := strings.CutPrefix(row.Name, "ai-usage-receipts.")
			if !ok || row.Channel != "" || len(row.Histogram) != 16 {
				return errors.New("invalid receipt metric scope")
			}
			if name == "wait_ms" && (row.Sum < 3000*float64(row.Count) || row.Sum > 60000*float64(row.Count)) {
				return errors.New("receipt wait must use enqueue time")
			}
			if name == "dead_added" && row.Outcome == "ok" {
				deadAdded += row.Sum
			}
			counts[name+"."+row.Outcome] += row.Count
		}
	}
	if deadAdded != 1 {
		return fmt.Errorf("expected exactly one malformed receipt moved to dead letters, got %g", deadAdded)
	}
	for metric, want := range map[string]int{"item_ms.ok": 1, "item_ms.error": 2, "pass_ms.error": 1, "wait_ms.ok": 2, "retries.ok": 1, "items.ok": 0} {
		if counts[metric] != want {
			return fmt.Errorf("receipt metric %s count %d want %d", metric, counts[metric], want)
		}
	}
	return nil
}
