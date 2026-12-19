package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func billingHistory(customer, name, page string, from, until time.Time, items bson.A, maxPage int) billingCall {
	source := "user"
	if name != "ai_usage" {
		source = "system"
		from = from.Add(-5 * time.Second)
		until = until.Add(5 * time.Second)
	}
	return billingGet("/v1/events", map[string]string{"customer_id": customer, "source": source, "name": name, "sorting": "-timestamp", "page": page, "limit": "100",
		"start_timestamp": from.Format(time.RFC3339Nano), "end_timestamp": until.Format(time.RFC3339Nano)}, bson.M{"items": items, "pagination": bson.M{"max_page": maxPage, "total_count": len(items)}})
}

func billingBackfill(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const (
		q          = "cron:ai-usage-backfills:queue"
		processing = "cron:ai-usage-backfills:processing"
		dead       = "cron:ai-usage-backfills:dead"
		dedupe     = "cron:ai-usage-backfills:dedupe:v3:701:" + billingCustomer
		consumer   = "worker:ai-usage-backfill:consumer"
		sweep      = "worker:ai-usage-backfill:daily-sweep"
		generation = "twitch:701:ai:usage-receipts:generation"
		states     = "ai_usage_ledger_states"
		receipts   = "ai_usage_receipts"
	)
	now := time.Now().UTC().Truncate(time.Millisecond)
	start := now.Truncate(billingDay).Add(-59 * billingDay)
	job := func(id, customer, key string) string {
		data, _ := json.Marshal(bson.M{"channelID": "701", "customerId": customer, "planTier": "free", "coverageStart": start, "requestedAt": now, "reason": "api_request", "id": id, "dedupeKey": key, "attempts": 0})
		return string(data)
	}
	stale := job("old", "old-customer", "old-dedupe")
	if err := s.Redis.Set(ctx, "old-dedupe", "new-owner", time.Minute).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, processing, stale).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, q, "{bad").Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := errors.Join(b.absent(q, processing, consumer, sweep), b.list(dead, "{bad"), b.value("old-dedupe", "new-owner")); err != nil {
		return err
	}

	user := billingUser(bson.NewObjectID(), "701", billingCustomer, "premium", start)
	user["accounts"] = append(user["accounts"].(bson.A), bson.M{"type": "twitch", "id": "701"}, bson.M{"type": "kick", "id": "702"})
	if _, err := s.DB.Collection("users").InsertOne(ctx, user); err != nil {
		return err
	}
	// A reclaimed API job carries the old plan and owns the startup dedupe lock.
	raw := job("api", billingCustomer, dedupe)
	if err := s.Redis.Set(ctx, dedupe, "api", 2*billingDay).Err(); err != nil {
		return err
	}
	if err := s.Redis.RPush(ctx, processing, raw).Err(); err != nil {
		return err
	}
	at := now.Add(-time.Hour)
	chat := bson.M{"id": "chat", "source": "user", "name": "ai_usage", "timestamp": at, "customer_id": billingCustomer,
		"metadata": bson.M{"entry_id": "llm-1", "request_id": "r1", "schema_version": 1, "credits": 41, "category": "ai_chat", "usage_source": "ast", "provider": "openrouter", "quantity": 33, "unit": "tokens", "cost": 0.00041}}
	// A full first page and a repeated logical entry across the page boundary.
	items := bson.A{chat}
	for i := 1; i < 100; i++ {
		id := fmt.Sprintf("voice-%d", i)
		items = append(items, bson.M{"id": id, "source": "user", "name": "ai_usage", "timestamp": at, "customer_id": billingCustomer,
			"metadata": bson.M{"entry_id": id, "schema_version": 1, "credits": 1, "category": "tts", "provider": "kokoro"}})
	}
	first := billingHistory(billingCustomer, "ai_usage", "1", start, now, items, 2)
	first.response = bson.M{"items": items, "pagination": bson.M{"max_page": 2, "total_count": 101}}
	second := billingHistory(billingCustomer, "ai_usage", "2", start, now, bson.A{chat}, 2)
	second.response = bson.M{"items": bson.A{chat}, "pagination": bson.M{"max_page": 2, "total_count": 101}}
	broken := second
	broken.response = bson.M{"error": "unavailable"}
	broken.status = 400
	if err := b.inject(now, false, first, broken, first, broken); err != nil {
		return fmt.Errorf("exhausted backfill: %w", err)
	}
	failures, err := s.Redis.HGet(ctx, "ai-usage:queue-health:backfills", "failures").Result()
	if err != nil || failures != "3" {
		return errors.New("invalid backfill and two failed reads must all be counted")
	}
	if err := errors.Join(b.list(dead, "{bad", raw), b.absent(dedupe, consumer, sweep, q, processing, q+":attempts:"+billingHash(raw), generation),
		b.count(states, bson.M{}, 0), b.count(receipts, bson.M{}, 0)); err != nil {
		return err
	}

	// The next sweep imports both pages, de-duplicates and joins system credits
	// to the benefit and order. The extra five seconds are for attribution only.
	credit := bson.M{"name": "meter.credited", "source": "system", "id": "credit", "timestamp": at, "customer_id": billingCustomer, "metadata": bson.M{"meter_id": billingMeter, "units": 40000, "rollover": true}}
	benefit := bson.M{"name": "benefit.granted", "source": "system", "id": "benefit-event", "timestamp": at.Add(time.Second), "customer_id": billingCustomer, "metadata": bson.M{"benefit_id": "benefit", "benefit_grant_id": "grant", "benefit_type": "meter_credit"}}
	outside := bson.M{"name": "meter.credited", "source": "system", "id": "outside", "timestamp": start.Add(-time.Second), "metadata": credit["metadata"]}
	grant := bson.M{"id": "grant", "benefit_id": "benefit", "customer_id": billingCustomer, "order_id": "order", "benefit": bson.M{"type": "meter_credit", "id": "benefit", "properties": credit["metadata"]}}
	if err := b.inject(now, false, first, second,
		billingHistory(billingCustomer, "meter.credited", "1", start, now, bson.A{credit, outside}, 1),
		billingHistory(billingCustomer, "benefit.granted", "1", start, now, bson.A{benefit}, 1),
		billingHistory(billingCustomer, "benefit.cycled", "1", start, now, bson.A{}, 1),
		billingGet("/v1/benefit-grants", map[string]string{"customer_id": billingCustomer, "limit": "100", "sorting": "-created_at", "page": "1"}, bson.M{"items": bson.A{grant}, "pagination": bson.M{"max_page": 1}}),
		billingGet("/v1/orders/order", nil, bson.M{"id": "order", "customer_id": billingCustomer, "product_id": billingFreeProduct, "paid": true, "total_amount": 0, "metadata": bson.M{"source": "dimabot_gift_fulfillment", "gift_id": "g1"}})); err != nil {
		return fmt.Errorf("startup sweep: %w", err)
	}
	if err := errors.Join(b.count(states, bson.M{"channelID": "701", "customerId": billingCustomer, "coverageStart": start, "backfilledAt": now, "reportVersion": 3}, 1),
		b.count(receipts, bson.M{"entryId": "llm-1", "requestId": "r1", "itemized": true, "source": "ast", "quantity": 33, "unit": "tokens", "credits": 41, "costUsd": bson.M{"$type": "null"}, "expiresAt": at.Add(60 * billingDay)}, 1),
		b.count(receipts, bson.M{"entryId": "polar-credit:credit", "adjustmentType": "gifted_credits", "entryKind": "adjustment", "credits": -40000, "operation": "permanent_credit_grant"}, 1),
		b.index(states, "channelID customerId", true, false), b.value(generation, "1"), b.absent(dedupe)); err != nil {
		return err
	}
	if err := b.inject(now, false); err != nil {
		return fmt.Errorf("fresh sweep: %w", err)
	}
	// Repeat with the actual worker. The fresh ledger requires no provider
	// request. Scheduling and handling this job are two passes but one item.
	if err := backfillMetrics(ctx, s); err != nil {
		return err
	}
	if err := b.value(generation, "1"); err != nil {
		return err
	}

	// After freshness expires, use the two-day overlap and never replace live details.
	if _, err := s.DB.Collection(receipts).UpdateOne(ctx, bson.M{"entryId": "llm-1"}, bson.M{"$set": bson.M{"source": "redemption", "actorName": "Búho", "costUsd": 0.00041}}); err != nil {
		return err
	}
	later := now.Add(25 * time.Hour)
	overlap := now.Add(-2 * billingDay)
	// The initial response exceeds 100 pages. The discarded parent page
	// must never leak a transaction into the ledger. Only the middle third
	// of the actual 73-hour window contains the known entry.
	third := later.Sub(overlap) / 3
	left, right := overlap.Add(third), later.Add(-third)
	partial := bson.M{"id": "discarded", "source": "user", "name": "ai_usage", "timestamp": at, "customer_id": billingCustomer,
		"metadata": bson.M{"entry_id": "discarded", "schema_version": 1, "credits": 555, "category": "tts"}}
	oversized := billingHistory(billingCustomer, "ai_usage", "1", overlap, later, bson.A{partial}, 101)
	if err := b.inject(later, false,
		oversized,
		billingHistory(billingCustomer, "ai_usage", "1", right, later, bson.A{}, 1),
		billingHistory(billingCustomer, "ai_usage", "1", left, right, bson.A{chat}, 1),
		billingHistory(billingCustomer, "ai_usage", "1", overlap, left, bson.A{}, 1),
		billingHistory(billingCustomer, "meter.credited", "1", overlap, later, bson.A{}, 1),
		billingHistory(billingCustomer, "benefit.granted", "1", overlap, later, bson.A{}, 1),
		billingHistory(billingCustomer, "benefit.cycled", "1", overlap, later, bson.A{}, 1)); err != nil {
		return fmt.Errorf("incremental sweep: %w", err)
	}
	return errors.Join(b.count(receipts, bson.M{}, 101), b.count(receipts, bson.M{"entryId": "llm-1", "source": "redemption", "actorName": "Búho", "costUsd": 0.00041}, 1),
		b.count(states, bson.M{"coverageStart": start, "backfilledAt": later, "reportVersion": 3}, 1),
		b.count("ai_usage_dailies", bson.M{"channelID": "701", "date": at.Format(time.DateOnly), "spentCredits": 140, "grantedCredits": 40000, "netConsumedCredits": -39860, "transactionCount": 100, "categories.tts.credits": 99}, 1),
		b.value(generation, "2"), b.absent(q, processing, dedupe, consumer, sweep, billingReceiptQ, "twitch:701:ai:credits"), b.list(dead, "{bad", raw))
}

func backfillMetrics(ctx context.Context, s *lab.Suite) error {
	const inbox = "observability:v1:inbox"
	if err := s.Redis.Del(ctx, inbox).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	batches, err := s.Redis.LRange(ctx, inbox, 0, 99).Result()
	if err != nil {
		return err
	}
	var passes, handled int
	var jobs float64
	for _, raw := range batches {
		var batch struct {
			Metrics []struct {
				Kind, Name, Outcome string
				Count               int
				Sum                 float64
			}
		}
		if err := json.Unmarshal([]byte(raw), &batch); err != nil {
			return err
		}
		for _, row := range batch.Metrics {
			if row.Kind != "cron_worker" || row.Outcome != "ok" {
				continue
			}
			switch row.Name {
			case "ai-usage-backfill.pass_ms":
				passes += row.Count
			case "ai-usage-backfill.item_ms":
				handled += row.Count
			case "ai-usage-backfill.items":
				jobs += row.Sum
			}
		}
	}
	if passes != 2 || handled != 1 || jobs != 1 {
		return fmt.Errorf("backfill telemetry: %d busy passes, %d handled, %g jobs; want 2, 1, 1", passes, handled, jobs)
	}
	return nil
}
