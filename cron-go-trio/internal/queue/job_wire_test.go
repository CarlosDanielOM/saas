package queue

import (
	"bytes"
	"context"
	"testing"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Seed Redis independently of Serialize. The fake intent store passes every
// insert, update and read through mongo-driver/v2. Both publication paths
// must match the pre-existing TypeScript bytes within LPOS MAXLEN.
func checkExistingCopy(t *testing.T, h *harness, key string, want string) {
	t.Helper()
	ctx := context.Background()
	if err := h.redis.LPush(ctx, key, want); err != nil {
		t.Fatal(err)
	}
	if pushed, err := h.queue.Publish(ctx, mustParse(t, want), key); err != nil || pushed {
		t.Fatalf("Publish = %v, %v, list = %q", pushed, err, h.redis.list(key))
	}
	if got, err := h.queue.Recover(ctx, key, 5); err != nil || got != (RecoverResult{Examined: 1}) {
		t.Fatalf("Recover = %+v, %v", got, err)
	}
	if got := h.redis.list(key); len(got) != 1 || got[0] != want {
		t.Fatalf("list = %q, want one copy of %q", got, want)
	}
}

func TestStoredMixedPayloadRoundTrip(t *testing.T) {
	const prefix = `{"id":"排-🎵","job":"stream-memory-summary","requestedAt":"2026-11-02T00:00:00.000Z"`
	for name, wire := range map[string]string{
		"summary":       typeScriptSummaryWire,
		"missing":       prefix + `}`,
		"empty":         prefix + `,"data":{}}`,
		"explicit null": prefix + `,"requestedBy":null,"userID":null,"channelID":null,"data":null,"dedupeKey":null}`,
		"stored order":  `{"job":"stream-memory-summary","dedupeKey":"k","id":"é","requestedAt":"t","data":{"z":null,"attempt":2,"a":"👩🏽‍💻<&>","nested":[{},[]]},"userID":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			payload, err := doc.ParseObject([]byte(wire))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := bson.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var j Job
			if err := bson.Unmarshal(raw, &j); err != nil {
				t.Fatal(err)
			}
			if got := Serialize(j); got != wire {
				t.Fatalf("stored JSON = %s, want %s", got, wire)
			}
			if back, err := bson.Marshal(j); err != nil || !bytes.Equal(raw, back) {
				t.Fatalf("BSON round trip changed fields or order: %s (%v)", bson.Raw(back), err)
			}
			if value, ok := doc.Lookup(j, "userID"); ok != (name == "explicit null" || name == "stored order") || value != nil {
				t.Fatalf("userID = %v, present = %v", value, ok)
			}
			h := newHarness(t)
			if _, err := h.queue.Prepare(context.Background(), j, memoryQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
				t.Fatal(err)
			}
			checkExistingCopy(t, h, memoryQueue, wire)
		})
	}
}

func TestStreamRetryPreservesStoredOrderAndMissingProperties(t *testing.T) {
	const prefix = `{"id":"ü🧩","job":"memory-maintenance-weekly","requestedAt":"2026-11-02T00:00:00.000Z","accountID":"漢"`
	const suffix = `"dedupeKey":"cron:jobs:dedupe:stream-memory-weekly:漢:2026-W45"`
	for _, tc := range []struct{ name, original, retry string }{
		{"empty", `"data":{},` + suffix, `"data":{"attempt":2},` + suffix},
		{"absent", suffix, suffix + `,"data":{"attempt":2}`},
		{"existing attempt", `"data":{"z":"ñ","attempt":2,"a":null},` + suffix, `"data":{"z":"ñ","attempt":3,"a":null},` + suffix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			wire := prefix + "," + tc.original + "}"
			j := mustParse(t, wire)
			if _, err := h.queue.Prepare(ctx, j, memoryQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
				t.Fatal(err)
			}
			checkExistingCopy(t, h, memoryQueue, wire)
			if n, err := h.redis.LRem(ctx, memoryQueue, 1, wire); n != 1 || err != nil {
				t.Fatalf("remove = %d, %v", n, err)
			}
			claimed := mustClaim(t, h, j, "w")
			if ok, err := h.queue.Retry(ctx, claimed.Claim, WithNextAttempt(claimed.Job), h.clock.Now()); !ok || err != nil {
				t.Fatalf("retry = %v, %v", ok, err)
			}
			checkExistingCopy(t, h, memoryQueue, prefix+","+tc.retry+"}")
		})
	}
}

func TestClipRetryReparsesBeforeMixedUpdate(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	input := ClipInput{ChannelID: "漢", VodID: "1", VodURL: "https://v/é?x=1&y=🎬", Source: "manual", VodDurationMinutes: 2.5}
	result, err := h.queue.EnqueueClipRecommendation(ctx, input)
	if err != nil || !result.Enqueued {
		t.Fatalf("enqueue = %+v, %v", result, err)
	}
	const header = `{"id":"00000000-0000-4000-8000-000000000001","job":"clip-recommendation-analysis","requestedAt":"2026-11-02T00:00:00.000Z",`
	const data = `"accountID":"漢","channelID":"漢","data":{"channel":"","sessionID":"","streamID":"","vodID":"1","vodUrl":"https://v/é?x=1&y=🎬","source":"manual","vodDurationMinutes":2.5,"notBeforeUnix":0`
	const tail = `},"dedupeKey":"cron:jobs:dedupe:clip-recommendation-analysis:漢:1"}`
	const original = header + data + tail
	if got := h.redis.list(ClipQueueKey); len(got) != 1 || got[0] != original {
		t.Fatalf("original = %q", got)
	}
	if n, err := h.redis.LRem(ctx, ClipQueueKey, 1, original); n != 1 || err != nil {
		t.Fatalf("remove = %d, %v", n, err)
	}
	claimed, err := h.queue.Claim(ctx, *result.Job, ClipQueueKey, "w")
	if err != nil || claimed.Status != Claimed {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if ok, err := h.queue.Retry(ctx, claimed.Claim, WithNextAttempt(claimed.Job), h.clock.Now().Add(time.Minute)); !ok || err != nil {
		t.Fatalf("retry = %v, %v", ok, err)
	}
	h.clock.Advance(time.Minute)
	checkExistingCopy(t, h, ClipQueueKey, header+`"requestedBy":null,"userID":null,`+data+`,"attempt":2`+tail)
}

func TestLegacyAdoptionWritesParsedFieldsAndKeepsBothIdentities(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	modern := durableJob("modern")
	if _, err := h.queue.Prepare(ctx, modern, memoryQueue, PrepareOptions{DedupeSeconds: 60, LegacyAccepted: true}); err != nil {
		t.Fatal(err)
	}
	const header = `{"id":"old","job":"stream-memory-summary","requestedAt":"2026-11-02T00:00:00Z",`
	const data = `"channelID":"canal-ñ","data":{"source":"stream_offline","sessionID":"sesión-😀","notBeforeUnix":0,"attempt":2}`
	old := mustParse(t, header+data+"}")
	claim := mustClaim(t, h, old, "worker")
	if claim.Status != Claimed || claim.Job.ID != "old" {
		t.Fatalf("adoption = %+v", claim)
	}
	intent := h.intents.all()[0]
	if intent.JobID != "modern" || intent.AutomaticKey != "cron:jobs:accepted:stream-memory-summary:canal-ñ:sesión-😀" ||
		intent.ActiveKey != "cron:stream-memory:queue\x00dedupe:one" {
		t.Fatalf("changed durable identity: %+v", intent)
	}
	if _, ok := doc.Get(intent.Payload, "data.notBeforeUnix").(int32); !ok {
		t.Fatal("integral timestamps must use Node BSON int32")
	}
	if ok, err := h.queue.Retry(ctx, claim.Claim, claim.Job, h.clock.Now()); !ok || err != nil {
		t.Fatalf("retry = %v, %v", ok, err)
	}
	checkExistingCopy(t, h, memoryQueue, header+`"requestedBy":null,"userID":null,"accountID":null,`+data+`,"dedupeKey":null}`)
}
