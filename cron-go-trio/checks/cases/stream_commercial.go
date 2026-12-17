package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("growth-commercial", streamCommercial) }

// Independently frame the UTF-8 bytes from the commercial wire contract.
func streamMAC(domain string, parts ...string) string {
	mac := hmac.New(sha256.New, []byte(streamHMAC))
	for _, part := range append([]string{"dima-growth/v1/" + domain}, parts...) {
		mac.Write(binary.BigEndian.AppendUint32([]byte{1}, uint32(len(part))))
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func streamCommercial(ctx context.Context, s *lab.Suite) error {
	vars := streamGrowthVars(true)
	if err := streamGrowthStart(ctx, s, vars); err != nil {
		return err
	}
	start := time.Now().UTC().Truncate(time.Second).Add(123 * time.Millisecond)
	cutoff := fmt.Sprintf("%08x%016x", start.Unix()+1, 0)
	state := s.DB.Collection("growth_commercial_state")
	if err := streamGrowthPass(ctx, s, vars, start, false); err != nil {
		return err
	}
	if err := streamCount(ctx, state, bson.M{
		"_id": bson.M{"$in": bson.A{"polar", "usage"}}, "cursor": cutoff, "trail": cutoff, "cutoff_at": start,
		"last_scan_at": start, "created_at": start, "halted": false, "failures": 0,
	}, 2, "both initial cutoffs at next whole second"); err != nil {
		return err
	}

	owner, veto := bson.NewObjectID(), bson.NewObjectID()
	customer := "private-customer"
	if _, err := s.DB.Collection("users").InsertMany(ctx, []bson.M{
		{"_id": owner, "plan_tier": "premium", "polar_sh_customer_id": customer, "accounts": bson.A{
			bson.M{"id": "885551", "type": "twitch"},
			bson.M{"id": "885553", "type": "twitch", "account_role": "bot"},
		}},
		{"_id": veto, "polar_sh_customer_id": "blocked", "accounts": bson.A{bson.M{"id": "885552", "type": "twitch"}}},
	}); err != nil {
		return err
	}
	gate := sha256.Sum256([]byte("growth-queue/v1/" + streamMAC("creator", veto.Hex())))
	if _, err := s.DB.Collection("growth_delivery_preferences").InsertOne(ctx, bson.M{
		"_id": hex.EncodeToString(gate[:]), "blocked": true, "version": 1,
	}); err != nil {
		return err
	}
	at := start.Add(10 * time.Second)
	stamp := at.Format("2006-01-02T15:04:05.000Z")
	creator := streamMAC("creator", owner.Hex())
	orderID := bson.NewObjectIDFromTimestamp(at)
	journal := s.DB.Collection("domain_events")
	order := bson.M{
		"_id": orderID, "topic": "domain", "source": "polar-webhook", "type": "billing.order.paid",
		"eventKey": "polar:private", "occurredAt": at, "ownerUserId": owner.Hex(),
		"subject": bson.M{"provider": "polar", "kind": "customer", "id": customer},
		"payload": bson.M{
			"orderId": "order-私", "customerId": customer, "paid": true,
			"productId": "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134", "totalAmount": 900, "currency": "usd",
			"subscriptionId": "sub-private", "cadence": "month",
		},
	}
	if _, err := journal.InsertOne(ctx, order); err != nil {
		return err
	}
	receipts := s.DB.Collection("ai_usage_receipts")
	receipt := func(offset int, entry, channel, cust string, when time.Time, credits int) bson.M {
		return bson.M{
			"_id": bson.NewObjectIDFromTimestamp(at.Add(time.Duration(offset) * time.Second)), "channelID": channel,
			"customerId": cust, "entryId": entry, "actorLogin": "private", "occurredAt": when, "entryKind": "usage",
			"category": "tts", "operation": "synthesize", "credits": credits, "costUsd": 0.000123456,
		}
	}
	rows := []bson.M{
		receipt(0, "声🧪", "885551", customer, at, 15),
		receipt(1, "reject", "885551", customer, at, 440404),
		receipt(2, "bot", "885553", customer, at, 77),
		receipt(3, "veto", "885552", "blocked", at, 90),
		receipt(4, "old", "885551", customer, start.Add(-time.Hour), 33),
	}
	if _, err := receipts.InsertMany(ctx, rows); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, start.Add(time.Minute), false); err != nil {
		return fmt.Errorf("settlement delay: %w", err)
	}

	paid := map[string]any{
		"event_id": streamMAC("commercial/event", "subscription_paid", "polar", "order", "order-私")[:32],
		"type":     "subscription_paid", "creator_ref": creator, "occurred_at": stamp, "plan": "premium",
		"cadence": "monthly", "amount_cents": float64(900),
		"subscription_ref": streamMAC("commercial/subscription", "polar", "sub-private"),
	}
	usage := func(id string, credits float64) map[string]any {
		return map[string]any{
			"event_id": streamMAC("commercial/event", "usage", "usage", "receipt", "885551", customer, id)[:32],
			"type":     "usage", "creator_ref": creator, "occurred_at": stamp, "plan": "premium", "feature": "tts",
			"credits": credits, "cost_nanos": float64(123456),
		}
	}
	a, b := usage("声🧪", 15), usage("reject", 440404)
	now := start.Add(2 * time.Minute)
	if err := streamGrowthPass(ctx, s, vars, now, true, streamBatch{[]map[string]any{paid}, 503, 0}); err != nil {
		return err
	}
	if err := streamCount(ctx, state, bson.M{
		"cursor": cutoff, "trail": cutoff, "last_error": "http_503", "failures": 1, "halted": false,
	}, 2, "503 preserves cursor and blocks later source"); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now, false,
		streamBatch{[]map[string]any{paid}, 200, 0},
		streamBatch{[]map[string]any{a, b}, 409, 0},
		streamBatch{[]map[string]any{a}, 200, 0},
		streamBatch{[]map[string]any{b}, 409, 0}); err != nil {
		return err
	}
	last := rows[4]["_id"].(bson.ObjectID).Hex()
	if err := streamCount(ctx, state, bson.M{
		"_id": "usage", "cutoff_at": start, "cursor": last, "trail": cutoff, "totals.accepted": 1,
		"totals.rejected": 1, "totals.skip_unowned": 1, "totals.skip_vetoed": 1, "totals.skip_pre_cutoff": 1,
		"scanned_through": now.Add(-time.Minute).Truncate(time.Second),
	}, 1, "usage counters, ownership and lag"); err != nil {
		return err
	}
	if err := streamCount(ctx, state, bson.M{
		"_id": "polar", "cursor": orderID.Hex(), "totals.accepted": 1, "last_error": streamType("null"),
		"last_ok_at": now, "failures": 0,
	}, 1, "journal recovery"); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, now, false); err != nil {
		return err
	}
	// A restarted trailing lane scans strictly below the main cursor. Replay
	// through the five-minute overlap must keep IDs stable and count duplicates.
	later := start.Add(8 * time.Minute)
	if err := streamGrowthPass(ctx, s, vars, later, false,
		streamBatch{[]map[string]any{a, b}, 409, 0},
		streamBatch{[]map[string]any{a}, 200, 1},
		streamBatch{[]map[string]any{b}, 409, 0}); err != nil {
		return err
	}
	if err := streamGrowthPass(ctx, s, vars, later, false); err != nil {
		return err
	}
	if err := streamCount(ctx, state, bson.M{
		"_id": "usage", "cursor": last, "trail": last, "totals.accepted": 1, "totals.deduplicated": 1,
		"totals.rejected": 2,
	}, 1, "trailing replay exactly once"); err != nil {
		return err
	}
	if err := streamCount(ctx, journal, bson.M{
		"_id": orderID, "eventKey": order["eventKey"], "ownerUserId": owner.Hex(), "subject.id": customer,
		"payload.orderId": "order-私", "payload.totalAmount": 900,
	}, 1, "original journal intact"); err != nil {
		return err
	}
	if err := streamCount(ctx, receipts, bson.M{"actorLogin": "private", "costUsd": 0.000123456}, 5, "original receipts intact"); err != nil {
		return err
	}
	return streamCount(ctx, s.DB.Collection("growth_outbox"), bson.M{}, 0, "commercial has no local payload outbox")
}
