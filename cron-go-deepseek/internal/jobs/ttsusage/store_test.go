package ttsusage

import (
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/tts"
)

func TestPendingFromDocReadsExactCollectionFields(t *testing.T) {
	oid, err := bson.ObjectIDFromHex("0123456789abcdef01234567")
	if err != nil {
		t.Fatalf("ObjectIDFromHex: %v", err)
	}
	occurred := time.Date(2026, 11, 16, 16, 59, 20, 0, time.UTC)
	raw := bson.M{
		"_id":          oid,
		"entryId":      "entry-utf",
		"channelID":    "42",
		"customerId":   "customer",
		"provider":     "fish",
		"backend":      "fish-audio/drama-3",
		"generationId": "gen-utf",
		"bytes":        int32(41),
		"characters":   int64(32),
		"credits":      int64(48),
		"usage": bson.M{
			"source":    "chat",
			"quantity":  int32(32),
			"unit":      "characters",
			"requestId": "request-utf",
			"receipt":   bson.M{"model": "fish-audio/drama-3", "voice": "voz-ñandú"},
		},
		"occurredAt": occurred,
		"attempts":   int32(2),
		"queued":     true,
	}
	row := pendingFromDoc(raw)
	if row.ID != oid.Hex() || row.EntryID != "entry-utf" || row.ChannelID != "42" || row.CustomerID != "customer" {
		t.Fatalf("identity = %+v", row)
	}
	if row.Provider != "fish" || row.Backend != "fish-audio/drama-3" || row.GenerationID != "gen-utf" {
		t.Fatalf("provider fields = %+v", row)
	}
	if row.Bytes != 41 || row.Characters != 32 || row.Credits != 48 || row.Attempts != 2 || !row.Queued {
		t.Fatalf("numeric/flag fields = %+v", row)
	}
	if !row.OccurredAt.Equal(occurred) {
		t.Fatalf("occurredAt = %v, want %v", row.OccurredAt, occurred)
	}
	if row.Usage["source"] != "chat" || row.Usage["unit"] != "characters" || row.Usage["requestId"] != "request-utf" {
		t.Fatalf("usage = %+v", row.Usage)
	}
}

func TestPendingFromDocReadsMongoV2BSONDUsageReceipt(t *testing.T) {
	occurred := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	raw := bson.M{
		"_id":          "id-bson",
		"entryId":      "entry-bson",
		"channelID":    "900000777",
		"customerId":   "customer-tts-usage",
		"provider":     "fish",
		"backend":      "fish-audio/drama-3",
		"generationId": "gen-bson",
		"bytes":        int32(41),
		"characters":   int32(32),
		"credits":      int32(48),
		"usage": bson.D{
			{Key: "requestId", Value: "request-é"},
			{Key: "source", Value: "chat"},
			{Key: "quantity", Value: int32(32)},
			{Key: "unit", Value: "characters"},
			{Key: "receipt", Value: bson.D{
				{Key: "voice", Value: "Voix-é-語-😀"},
				{Key: "model", Value: "fish-audio/drama-3"},
				{Key: "actor", Value: bson.D{
					{Key: "id", Value: "123456789"},
					{Key: "login", Value: "viewer_1"},
					{Key: "name", Value: "Zoë 日本語 😀"},
				}},
			}},
		},
		"occurredAt": occurred,
		"attempts":   int32(1),
		"queued":     false,
	}
	row := pendingFromDoc(raw)
	if row.ID != "id-bson" || row.EntryID != "entry-bson" || row.Characters != 32 || row.Credits != 48 {
		t.Fatalf("row = %+v", row)
	}
	if got := doc.String(row.Usage, "requestId"); got != "request-é" {
		t.Fatalf("requestId = %q", got)
	}
	if got := doc.String(row.Usage, "receipt.voice"); got != "Voix-é-語-😀" {
		t.Fatalf("voice = %q", got)
	}
	if got := doc.String(row.Usage, "receipt.model"); got != "fish-audio/drama-3" {
		t.Fatalf("model = %q", got)
	}
	if got := doc.String(row.Usage, "receipt.actor.name"); got != "Zoë 日本語 😀" {
		t.Fatalf("actor name = %q", got)
	}
}

func TestPendingFromDocDefaultsMissingUsageAndQueued(t *testing.T) {
	raw := bson.M{
		"_id":          "plain-string-id",
		"occurredAt":   testNow,
		"characters":   int64(7),
		"credits":      int64(1),
		"bytes":        int64(0),
		"provider":     "kokoro",
		"backend":      "kokoro-82m/self-hosted",
		"generationId": "gen",
		"entryId":      "entry",
		"channelID":    "1",
		"customerId":   "c",
	}
	row := pendingFromDoc(raw)
	if row.ID != "plain-string-id" || row.Usage == nil || len(row.Usage) != 0 || row.Queued || row.Attempts != 0 {
		t.Fatalf("row = %+v", row)
	}
	if row.Characters != 7 || row.Credits != 1 || !row.OccurredAt.Equal(testNow) {
		t.Fatalf("row values = %+v", row)
	}
}

func TestUsageEventUsesStoredCallerCountsAndFixedCredits(t *testing.T) {
	usage := map[string]any{"source": "chat", "quantity": int64(32), "unit": "characters"}
	row := &tts.PendingUsage{
		ID:           "id",
		EntryID:      "entry-utf",
		ChannelID:    "900000777",
		CustomerID:   "customer-tts-usage",
		Provider:     "fish",
		Backend:      "fish-audio/drama-3",
		GenerationID: "gen-found-0.00008",
		Bytes:        41,
		Characters:   32,
		Credits:      48,
		Usage:        usage,
		OccurredAt:   testNow,
		Attempts:     1,
	}
	event := usageEvent(row)
	want := tts.UsageEvent{
		CustomerID: "customer-tts-usage",
		ChannelID:  "900000777",
		EntryID:    "entry-utf",
		Provider:   "fish",
		Credits:    48,
		Characters: 32,
		Usage:      usage,
	}
	if !reflect.DeepEqual(event, want) {
		t.Fatalf("usageEvent = %+v, want %+v", event, want)
	}
}

func TestIDFilterCastsHexObjectIDsAndKeepsOtherStrings(t *testing.T) {
	const hexID = "0123456789abcdef01234567"
	filter := idFilter(hexID)
	if len(filter) != 1 || filter[0].Key != "_id" {
		t.Fatalf("filter = %+v", filter)
	}
	objectID, ok := filter[0].Value.(bson.ObjectID)
	if !ok || objectID.Hex() != hexID {
		t.Fatalf("hex id filter = %#v", filter[0].Value)
	}
	plain := idFilter("not-an-object-id")
	if value, ok := plain[0].Value.(string); !ok || value != "not-an-object-id" {
		t.Fatalf("plain id filter = %#v", plain[0].Value)
	}
}
