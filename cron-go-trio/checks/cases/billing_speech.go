package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func billingSpeech(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const (
		pending = "tts_usage_pending"
		queue   = "twitch:901:ai:polarshevent"
		credits = "twitch:901:ai:credits"
		lock    = "locks:polar-ingest:901"
		text    = "é猫🐈a"
		model   = "fish-audio/drama-3"
	)
	now := time.Now().UTC().Truncate(time.Millisecond)
	rows := s.DB.Collection(pending)
	row := func(id string, due time.Time) bson.M {
		return bson.M{"entryId": id, "channelID": "901", "customerId": billingCustomer, "generationId": "gen+/" + id, "provider": "fish", "backend": model,
			"occurredAt": now.Add(-time.Minute), "attempts": 0, "nextAttemptAt": due, "queued": false, "lastError": nil,
			"bytes": len(text), "characters": utf8.RuneCountInString(text), "credits": 6,
			"usage": bson.M{"requestId": "req-" + id, "source": "chat", "provider": "fish", "quantity": 4, "unit": "characters", "resourceType": "speech", "resourceId": "speech-" + id, "receipt": bson.M{"model": model, "voice": "海🐈"}}}
	}
	if _, err := rows.InsertOne(ctx, row("future", now.Add(time.Hour))); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if err := b.count(pending, bson.M{"entryId": "future", "nextAttemptAt": now.Add(time.Hour), "attempts": 0}, 1); err != nil {
		return err
	}
	old := row("old", now.Add(-4*time.Second))
	old["occurredAt"] = now.Add(-15 * time.Minute)
	if _, err := rows.InsertMany(ctx, []bson.M{row("outage", now), row("pending", now.Add(-3*time.Second)), old, row("error", now.Add(-2*time.Second))}); err != nil {
		return err
	}
	marker := func(id string) string { return "twitch:901:ai:usage-local:" + billingHash(id) }
	// One line has already been debited when parked. The other models a
	// crash after the insert but before the local debit.
	if err := s.Redis.Set(ctx, credits, `{"version":3,"limit":1000,"used":6,"balance":994,"available":true,"status":"available"}`, time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, marker("outage"), "1", 31*billingDay).Err(); err != nil {
		return err
	}
	lookup := func(id string, status int) billingCall {
		call := billingGet("/api/v1/generation", map[string]string{"id": "gen+/" + id}, bson.M{"data": bson.M{"total_cost": 0.00002345671}})
		call.status = status
		return call
	}
	meta := func(id string, usd, cents float64) map[string]any {
		return map[string]any{"entry_id": id, "request_id": "req-" + id, "entry_kind": "usage", "schema_version": 1.0, "pricing_version": "legacy-polar-math-v1", "usage_source": "chat", "category": "tts", "operation": "synthesize", "provider": "fish",
			"quantity": 4.0, "unit": "characters", "channel_id": "901", "resource_type": "speech", "resource_id": "speech-" + id,
			"characters": 4.0, "credits": 6.0, "currency": "usd", "reason": "tts_fish", "cost": usd, "_cost": map[string]any{"currency": "usd", "amount": cents}}
	}
	actual := meta("outage", 0.0000234567, 0.00234567)
	durable := map[string]any{"externalId": "outage", "customerId": billingCustomer, "name": "ai_usage", "metadata": actual}
	outage := billingIngest(billingCustomer, "outage", actual, 0, 0)
	check := outage.check
	outage.check = func(r *http.Request) error {
		return errors.Join(check(r), b.jsonList(queue, durable), b.count(pending, bson.M{"entryId": "outage", "attempts": 1, "nextAttemptAt": now.Add(2 * time.Minute)}, 1))
	}
	if err := b.inject(now, true, lookup("old", 404), billingIngest(billingCustomer, "old", meta("old", 0.0001, 0.01), 1, 0),
		lookup("pending", 404), lookup("error", 502), lookup("outage", 200), outage); err != nil {
		return fmt.Errorf("speech pass: %w", err)
	}
	if err := errors.Join(b.index(pending, "entryId", true, false), b.index(pending, "nextAttemptAt", false, false), b.count(pending, bson.M{}, 4),
		b.count(pending, bson.M{"entryId": "pending", "nextAttemptAt": now.Add(20 * time.Second), "attempts": 1, "lastError": bson.M{"$type": "null"}}, 1),
		b.count(pending, bson.M{"entryId": "error", "nextAttemptAt": now.Add(20 * time.Second), "attempts": 1, "lastError": bson.M{"$regex": "502"}}, 1),
		b.count(pending, bson.M{"entryId": "outage", "nextAttemptAt": now.Add(time.Minute), "attempts": 1, "queued": true, "lastError": bson.M{"$regex": "."}}, 1),
		b.jsonList(queue, durable), b.absent(lock)); err != nil {
		return err
	}

	// Bring only the failed delivery forward. A queued retry must never look
	// the generation up again, project another debit or enqueue a second receipt.
	if _, err := rows.UpdateOne(ctx, bson.M{"entryId": "outage"}, bson.M{"$set": bson.M{"nextAttemptAt": now}}); err != nil {
		return err
	}
	if err := b.inject(now, false, billingIngest(billingCustomer, "outage", actual, 0, 1)); err != nil {
		return fmt.Errorf("speech recovery: %w", err)
	}
	if err := b.inject(now, false); err != nil {
		return err
	}
	raw, err := s.Redis.Get(ctx, credits).Result()
	if err != nil {
		return err
	}
	var balance map[string]any
	if err := json.Unmarshal([]byte(raw), &balance); err != nil {
		return err
	}
	receipt := func(id string, cost float64) map[string]any {
		return map[string]any{"id": id, "channelID": "901", "customerId": billingCustomer, "credits": 6.0, "costUsd": cost, "quantity": 4.0, "model": model, "voice": "海🐈", "requestId": "req-" + id, "source": "chat", "resourceType": "speech", "resourceId": "speech-" + id}
	}
	if err := errors.Join(b.count(pending, bson.M{}, 3), b.count(pending, bson.M{"entryId": bson.M{"$in": bson.A{"old", "outage"}}}, 0), b.absent(lock, queue),
		b.jsonList(billingReceiptQ, receipt("old", 0.0001), receipt("outage", 0.0000234567)),
		billingFields(balance, map[string]any{"balance": 988.0, "used": 12.0, "version": 3.0, "status": "available"}),
		b.value(marker("outage"), "1"), b.value(marker("old"), "1"), b.ttl(marker("old"), 31*billingDay), b.ttl(credits, 31*billingDay)); err != nil {
		return err
	}

	// A line spoken with the logo banner live was parked at the discounted
	// price (48 -> 44). The key is live again here on purpose: the late event
	// must keep 44, labelled with the list price, never discount it to 40.
	if err := s.Redis.Set(ctx, "twitch:901:brand-banner:verified", `{"since":1,"sceneId":"s","design":"01"}`, time.Minute).Err(); err != nil {
		return err
	}
	banner := row("banner", now)
	banner["credits"], banner["listCredits"] = 44, 48
	if _, err := rows.InsertOne(ctx, banner); err != nil {
		return err
	}
	discounted := meta("banner", 0.0000234567, 0.00234567)
	discounted["credits"], discounted["credits_list"], discounted["discount"], discounted["discount_bps"] = 44.0, 48.0, "brand_banner", 1000.0
	if err := b.inject(now, false, lookup("banner", 200), billingIngest(billingCustomer, "banner", discounted, 1, 0)); err != nil {
		return fmt.Errorf("speech logo banner: %w", err)
	}
	if raw, err = s.Redis.Get(ctx, credits).Result(); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), &balance); err != nil {
		return err
	}
	saved := receipt("banner", 0.0000234567)
	saved["credits"], saved["listCredits"], saved["discount"] = 44.0, 48.0, "brand_banner"
	return errors.Join(b.count(pending, bson.M{"entryId": "banner"}, 0),
		b.jsonList(billingReceiptQ, receipt("old", 0.0001), receipt("outage", 0.0000234567), saved),
		billingFields(balance, map[string]any{"balance": 944.0, "used": 56.0}))
}
