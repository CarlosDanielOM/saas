package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func billingReset(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const lock = "worker:free-credit-reset:lock"
	users := s.DB.Collection("users")
	created := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	baseline := bson.NewObjectID()
	if _, err := users.InsertOne(ctx, billingUser(baseline, "800", "baseline", "free", created)); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := errors.Join(b.absent(lock, billingReceiptQ), b.count("users", bson.M{"_id": baseline, "free_credit_reset.status": "initialized", "free_credit_reset.credits": 0,
		"free_credit_reset.periodStart": created, "free_credit_reset.completedAt": bson.M{"$type": "null"}, "free_credit_reset.externalId": "free-credit-reset-" + baseline.Hex() + "-" + created.Format(time.DateOnly)}, 1)); err != nil {
		return err
	}
	// A January 31 anniversary lands on leap day and then returns to March 31.
	prior := time.Date(2024, 1, 31, 9, 10, 11, 123000000, time.UTC)
	start := prior.Add(29 * billingDay)
	end := start.Add(31 * billingDay)
	now := start.Add(10 * billingDay)
	uid, native := bson.NewObjectID(), bson.NewObjectID()
	id := "free-credit-reset-" + uid.Hex() + "-2024-02-29"
	due := billingUser(uid, "801", billingCustomer, "free", prior)
	legacy := billingUser(native, "802", "legacy", "free", prior)
	for _, user := range []bson.M{due, legacy} {
		user["free_credit_reset"] = bson.M{"status": "completed", "periodStart": prior, "periodEnd": start, "credits": 3, "externalId": "old", "completedAt": prior, "updatedAt": prior}
	}
	if _, err := users.InsertMany(ctx, []bson.M{due, legacy, billingUser(bson.NewObjectID(), "803", "paid", "pro", prior)}); err != nil {
		return err
	}
	keys := []string{"twitch:801:ai:credits", "twitch:801:ai:exhaust", "801:ai:exhaust"}
	for _, key := range keys {
		if err := s.Redis.Set(ctx, key, "stale", time.Minute).Err(); err != nil {
			return err
		}
	}
	state := billingGet("/v1/customers/"+billingCustomer+"/state", nil, bson.M{"id": billingCustomer, "external_id": uid.Hex(), "active_subscriptions": bson.A{},
		"active_meters": bson.A{bson.M{"meter_id": billingMeter, "consumed_units": 3100, "credited_units": 1800, "modified_at": now}}})
	legacyState := billingGet("/v1/customers/legacy/state", nil, bson.M{"id": "legacy", "active_subscriptions": bson.A{bson.M{"product_id": "fccf0669-adab-447d-89c8-d77d8b83bea5"}},
		"active_meters": bson.A{bson.M{"meter_id": billingMeter, "consumed_units": 5000, "credited_units": 25000}}})
	event := func(number int, when time.Time, credits int, kind string) bson.M {
		return bson.M{"customer_id": billingCustomer, "id": fmt.Sprint(number), "timestamp": when, "name": "ai_usage", "source": "user", "metadata": bson.M{"credits": credits, "entry_kind": kind, "category": "ai_chat"}}
	}
	items := bson.A{event(0, start, 500, "usage")}
	for i := 1; i < 100; i++ {
		items = append(items, event(i, start.Add(-time.Duration(i)*time.Minute), 5, "usage"))
	}
	tail := bson.A{event(100, prior.Add(time.Hour), 900, "adjustment"), event(101, prior.Add(time.Minute), -500, "adjustment"), event(102, prior, 800, "usage"), event(103, prior.Add(-time.Millisecond), 9000, "usage")}
	page := func(n string, rows bson.A) billingCall {
		call := billingHistory(billingCustomer, "ai_usage", n, prior.Add(-time.Millisecond), now.Add(time.Millisecond), rows, 2)
		call.response = bson.M{"items": rows, "pagination": bson.M{"total_count": 104, "max_page": 2}}
		return call
	}
	// A truncated page must not advance the period. Native Free is already funded.
	if err := b.inject(now, false, state, legacyState, page("1", items), page("2", tail[:3])); err != nil {
		return fmt.Errorf("incomplete history: %w", err)
	}
	if err := errors.Join(b.count("users", bson.M{"_id": uid, "free_credit_reset.externalId": "old"}, 1),
		b.count("users", bson.M{"_id": native, "free_credit_reset.status": "completed", "free_credit_reset.credits": 0, "free_credit_reset.periodEnd": end}, 1),
		b.absent(lock, billingReceiptQ)); err != nil {
		return err
	}

	// Prior spend 99*5 + 800 exceeds the pack-adjusted floor of 800.
	// The 500 at the anniversary and both adjustments are excluded.
	meta := map[string]any{"entry_id": id, "request_id": id, "entry_kind": "adjustment", "category": "credit_adjustment", "operation": "grant", "provider": "polar",
		"credits": -1295.0, "currency": "usd", "cost": 0.0, "reason": "free_monthly_credit_reset", "usage_source": "free_credit_reset_worker", "source": "free_credit_reset_worker", "adminLogin": "free-credit-reset-worker"}
	if err := b.inject(now, false, state, page("1", items), page("2", tail), billingIngest(billingCustomer, id, meta, 0, 0)); err != nil {
		return fmt.Errorf("incomplete grant: %w", err)
	}
	if err := errors.Join(b.count("users", bson.M{"_id": uid, "free_credit_reset.status": "pending", "free_credit_reset.periodStart": start, "free_credit_reset.periodEnd": end,
		"free_credit_reset.credits": 1295, "free_credit_reset.completedAt": bson.M{"$type": "null"}, "free_credit_reset.externalId": id}, 1), b.absent(lock, billingReceiptQ)); err != nil {
		return err
	}
	for _, key := range keys {
		if err := b.value(key, "stale"); err != nil {
			return err
		}
	}
	// Retry from the persisted claim only. A duplicate is successful ingestion.
	if err := b.inject(now.Add(time.Minute), false, billingIngest(billingCustomer, id, meta, 0, 1)); err != nil {
		return fmt.Errorf("grant recovery: %w", err)
	}
	if err := b.inject(now.Add(2*time.Minute), false); err != nil {
		return fmt.Errorf("completed reset replay: %w", err)
	}
	return errors.Join(b.absent(keys...), b.absent(lock),
		b.count("users", bson.M{"_id": uid, "free_credit_reset.externalId": id, "free_credit_reset.status": "completed", "free_credit_reset.credits": 1295, "free_credit_reset.completedAt": bson.M{"$type": "date"}}, 1),
		b.count("users", bson.M{"plan_tier": "pro", "free_credit_reset": bson.M{"$exists": false}}, 1),
		b.jsonList(billingReceiptQ, map[string]any{"id": id, "channelID": "801", "customerId": billingCustomer, "source": "free_credit_reset_worker", "adjustmentType": "monthly_reset", "credits": -1295.0, "itemized": true}))
}
