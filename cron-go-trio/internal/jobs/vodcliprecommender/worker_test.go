package vodcliprecommender

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDryRunWithoutConnections(t *testing.T) {
	var buf bytes.Buffer
	e := &core.Env{Vars: core.MapVars{"CLIP_RECOMMENDATIONS_JOB_MAX_AGE_SECONDS": "100"}, Args: []string{"--dry-run"}, Stdout: &buf}
	if err := Run(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	v, err := doc.Parse(buf.Bytes())
	if err != nil || doc.Int(v, "maxJobAgeSeconds") != 300 || doc.Int(v, "reconciliationIntervalMs") != 900000 || doc.String(v, "job") != queue.ClipAnalysisJob || doc.String(v, "queueKey") != queue.ClipQueueKey {
		t.Fatal(buf.String())
	}
}

func TestCanonicalPayloadAndTransitionBeforeAck(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 125000000, time.UTC)
	const header = `{"id":"intent-🎞","job":"clip-recommendation-analysis","requestedAt":"2026-11-02T00:00:00.125Z",`
	const raw = header + `"channelID":"stale","data":{"attempt":99}}`
	const missing = `"requestedBy":null,"userID":null,"accountID":null,"channelID":"42","data":`
	const retry = header + missing + `{"attempt":2},"dedupeKey":null}`
	for _, test := range []struct {
		name                    string
		conflict, lost, expired bool
		data                    bson.D
		wire                    string
		due                     time.Duration
		events                  []string
		err                     error
	}{
		{name: "conflict", conflict: true, expired: true, events: []string{"transition"}, err: queue.ErrClaimLost},
		{name: "retry conflict", conflict: true, events: []string{"transition"}, err: queue.ErrClaimLost},
		{name: "lease lost", lost: true, expired: true, err: queue.ErrLeaseLost},
		{name: "expired", expired: true, events: []string{"transition", "mirror", "ack"}},
		{name: "retry", wire: retry, due: 5 * time.Second, events: []string{"transition", "ack"}},
		{name: "empty data", data: bson.D{}, wire: retry, due: 5 * time.Second, events: []string{"transition", "ack"}},
		{
			name: "delayed by policy", data: bson.D{{Key: "notBeforeUnix", Value: int32(now.Unix() + 1)}},
			wire: header + missing + `{"notBeforeUnix":1793577601},"dedupeKey":null}`,
			due:  5 * time.Second, events: []string{"transition", "ack"},
		},
		{
			name: "delayed by payload", data: bson.D{{Key: "notBeforeUnix", Value: int32(now.Unix() + 30)}, {Key: "attempt", Value: int32(2)}},
			wire: header + missing + `{"notBeforeUnix":1793577630,"attempt":2},"dedupeKey":null}`,
			due:  30*time.Second - 125*time.Millisecond, events: []string{"transition", "ack"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			j := queue.Job{ID: "intent-🎞", ChannelID: "42", Job: queue.ClipAnalysisJob, RequestedAt: doc.ISOTime(now), Data: test.data}
			if test.expired {
				j.RequestedAt = doc.ISOTime(now.Add(-25 * time.Hour))
			}
			w, d, ctx := newDelivery(t, now, j, raw)
			d.conflict, d.lockLost = test.conflict, test.lost
			if _, err := w.receive(ctx, raw); !errors.Is(err, test.err) || !slices.Equal(d.events, test.events) {
				t.Fatal(d.events, err)
			}
			if test.conflict || test.lost {
				if d.intent.Status != queue.StatusProcessing || d.intent.Owner != "owner" || d.intent.Token == "" ||
					!d.intent.LeaseUntil.Equal(now.Add(queue.LeaseDuration)) || queue.Serialize(d.intent.Payload) != queue.Serialize(j) {
					t.Fatal("failed delivery changed the claimed intent", d.intent)
				}
			}
			if test.wire != "" {
				d.checkRetry(ctx, w, now.Add(test.due), test.wire)
			}
			if test.name == "expired" {
				// Recovered physical hint after a process died between transition and ACK.
				if _, err := w.receive(ctx, raw); err != nil || !slices.Equal(d.events, []string{"transition", "mirror", "ack", "ack"}) {
					t.Fatal(d.events, err)
				}
			}
		})
	}
}

func TestTerminalRedeliveryRequiresAckOwnership(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	j := queue.Job{ID: "finished", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now)}
	raw := queue.Serialize(j)
	w, d, ctx := newDelivery(t, now, j, raw)
	d.intent.Status = queue.StatusDead
	d.lockLost = true
	if _, err := w.receive(ctx, raw); !errors.Is(err, queue.ErrLeaseLost) || !slices.Equal(d.events, []string{"ack rejected"}) {
		t.Fatal(d.events, err)
	}
}

func TestRetryRelaysCanonicalIdentityAndOrderedData(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	// An automatic job can be claimed through another producer's physical
	// ID. Keep both the accepted ID and the original recommendation ID.
	const raw = `{"id":"alias","job":"clip-recommendation-analysis","channelID":"漢","data":{"source":"stream_offline","sessionID":"会-🧩"}}`
	j := queue.Job{
		ID: "aceptado-ñ", Job: queue.ClipAnalysisJob, RequestedAt: doc.ISOTime(now),
		RequestedBy: "  Zoë 🎬  ", ChannelID: "漢", DedupeKey: "clave-🔒",
		Data: bson.D{
			{Key: "source", Value: "stream_offline"}, {Key: "sessionID", Value: "会-🧩"},
			{Key: "attempt", Value: int32(1)}, {Key: "recommendationQueueJobID", Value: "origen-🍀"},
			{Key: "vodUrl", Value: ""}, {Key: "extra", Value: bson.D{}}, {Key: "note", Value: nil},
		},
	}
	w, d, ctx := newDelivery(t, now, j, raw)
	if _, err := w.receive(ctx, raw); err != nil || !slices.Equal(d.events, []string{"transition", "ack"}) {
		t.Fatal(d.events, err)
	}
	if d.intent.JobID != j.ID || d.intent.AutomaticKey != "cron:jobs:accepted:clip-recommendation-analysis:漢:会-🧩" {
		t.Fatal("changed acceptance identity", d.intent)
	}
	const want = `{"id":"aceptado-ñ","job":"clip-recommendation-analysis","requestedAt":"2026-11-02T00:00:00.000Z","requestedBy":"Zoë 🎬","userID":null,"accountID":null,"channelID":"漢","data":{"source":"stream_offline","sessionID":"会-🧩","attempt":2,"recommendationQueueJobID":"origen-🍀","vodUrl":"","extra":{},"note":null},"dedupeKey":"clave-🔒"}`
	d.checkRetry(ctx, w, now.Add(5*time.Second), want)
}
