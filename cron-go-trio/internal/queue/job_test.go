package queue

import (
	"encoding/json"
	"testing"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func fixedNow() time.Time { return time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) }
func fixedUUID() string   { return "11111111-1111-4111-8111-111111111111" }
func mustParse(t *testing.T, payload string) Job {
	t.Helper()
	job, ok := Parse(payload, fixedNow, fixedUUID)
	if !ok {
		t.Fatalf("Parse(%s) failed", payload)
	}
	return job
}

// The bytes JSON.stringify writes for the job object enqueueCronJob builds
// for enqueueStreamMemorySummaryJob (bb6f4075): literal key order id, job,
// requestedAt, [requestedBy, userID,] accountID, channelID, data, then the
// dedupeKey assigned afterwards; undefined fields are omitted.
const typeScriptSummaryWire = `{"id":"9b2f6a4e-3c1d-4e8f-9a7b-5c6d7e8f9a0b","job":"stream-memory-summary","requestedAt":"2026-11-02T00:00:00.000Z","accountID":"533538623","channelID":"533538623","data":{"reason":"stream_offline","source":"stream_offline","sessionID":"sesión-🎮","streamID":"42","notBeforeUnix":1782950400},"dedupeKey":"cron:jobs:dedupe:stream-memory-summary:533538623:sesión-🎮:42"}`

func TestJobWireRoundTripIsByteStable(t *testing.T) {
	job := mustParse(t, typeScriptSummaryWire)
	if job.ChannelID != "533538623" || doc.String(job, "data.sessionID") != "sesión-🎮" || job.NotBeforeUnix() != 1782950400 {
		t.Fatalf("parsed = %+v", job)
	}
	want := typeScriptSummaryWire
	if got := Serialize(job); got != want {
		t.Fatalf("Serialize\n got %s\nwant %s", got, want)
	}
	again := mustParse(t, Serialize(job))
	if Serialize(again) != Serialize(job) {
		t.Fatal("serialize is not idempotent")
	}
	encoded, err := json.Marshal(job)
	if err != nil || string(encoded) != Serialize(job) {
		t.Fatalf("MarshalJSON = %s %v", encoded, err)
	}
}

func TestJobSurvivesBSONWithOrderedData(t *testing.T) {
	job := mustParse(t, `{"id":"a","job":"x","requestedAt":"t","data":{"z":1,"a":"ü","2":true,"nested":{"k":[1,"漢"]}}}`)
	raw, err := bson.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var back Job
	if err := bson.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if Serialize(back) != Serialize(job) || Serialize(job) != `{"id":"a","job":"x","requestedAt":"t","data":{"2":true,"z":1,"a":"ü","nested":{"k":[1,"漢"]}}}` {
		t.Fatalf("BSON round trip %s vs %s", Serialize(back), Serialize(job))
	}
	var stored bson.D
	_ = bson.Unmarshal(raw, &stored)
	for _, element := range stored {
		if element.Key == "requestedBy" || element.Key == "dedupeKey" {
			t.Fatalf("absent fields must be omitted in BSON: %v", stored)
		}
	}
}

func TestParseNormalizesLikeParseCronQueueJob(t *testing.T) {
	job := mustParse(t, `{"job":"  follow-ledger-sync\u3000","channelID":" 12 ","userID":7,"data":[1],"requestedBy":null}`)
	if job.Job != "follow-ledger-sync" || job.ChannelID != "12" || job.UserID != "" || job.Data != nil || job.RequestedBy != "" {
		t.Fatalf("normalized = %+v", job)
	}
	if job.ID != fixedUUID() || job.RequestedAt != "2026-11-02T00:00:00.000Z" {
		t.Fatalf("defaults = %+v", job)
	}
	for _, bad := range []string{``, `null`, `5`, `"job"`, `{"job":" "}`, `{"job":1}`, `{"job":"x"`} {
		if _, ok := Parse(bad, fixedNow, fixedUUID); ok {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
	empty := mustParse(t, `{"id":"i","job":"j","requestedAt":"r","data":{}}`)
	if Serialize(empty) != `{"id":"i","job":"j","requestedAt":"r","data":{}}` {
		t.Fatalf("empty data object must survive: %s", Serialize(empty))
	}
}

func TestJobHelpers(t *testing.T) {
	job := mustParse(t, `{"id":"i","job":"j","requestedAt":"2026-11-02T00:00:00Z","accountID":" acc ","data":{"channelID":"data-channel","notBeforeUnix":"17"}}`)
	if job.Channel() != "acc" {
		t.Fatalf("Channel = %q", job.Channel())
	}
	job.AccountID = ""
	if job.Channel() != "data-channel" {
		t.Fatalf("Channel fallback = %q", job.Channel())
	}
	if job.NotBeforeUnix() != 17 {
		t.Fatal("NotBeforeUnix must coerce like Number()")
	}
	if at, ok := job.RequestedTime(); !ok || !at.Equal(fixedNow()) {
		t.Fatal("RequestedTime")
	}
	next := job.WithData("attempt", int32(2))
	if doc.Int(next, "data.attempt") != 2 || doc.Get(job, "data.attempt") != nil {
		t.Fatal("WithData must copy")
	}
	clone := job.Clone()
	clone.Data[0].Value = "changed"
	if doc.String(job, "data.channelID") != "data-channel" {
		t.Fatal("Clone must deep-copy data")
	}
}
