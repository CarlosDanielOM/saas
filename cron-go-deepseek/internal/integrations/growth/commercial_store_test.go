package growth

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestCommercialContractHelpers(t *testing.T) {
	inc := commercialIncrements(map[string]int64{
		"accepted": 2, "skip_pre_cutoff": 1, "zero": 0, "negative": -1,
		"UPPER": 1, "with-dash": 1, strings.Repeat("a", 41): 1,
	})
	if len(inc) != 2 || inc["totals.accepted"] != int64(2) || inc["totals.skip_pre_cutoff"] != int64(1) {
		t.Fatalf("increments = %v", inc)
	}
	if commercialVetoKey("abc") != growthGateKey("abc") || len(commercialVetoKey(strings.Repeat("a", 64))) != 64 {
		t.Fatal("veto key must mirror growth-queue/v1 sha256")
	}
	oid, err := bson.ObjectIDFromHex("675c2a000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if commercialIDString(oid) != "675c2a000000000000000001" || commercialIDString("x") != "x" || commercialIDString(nil) != "" {
		t.Fatal("id conversion")
	}
	if _, ok := commercialObjectID("bad"); ok {
		t.Fatal("invalid object id must fail")
	}
	if got, ok := commercialObjectID(oid); !ok || got != oid {
		t.Fatal("object id round-trip")
	}
}

func TestCommercialReceiptFromDocUsesDocAccessors(t *testing.T) {
	occurred := time.Date(2026, 12, 13, 12, 30, 0, 0, time.UTC)
	oid, _ := bson.ObjectIDFromHex("675c2a000000000000000002")
	document := bson.M{
		"_id": oid, "channelID": "533538623", "customerId": commercialTestCustomer, "entryId": "aiu_1",
		"occurredAt": bson.NewDateTimeFromTime(occurred), "entryKind": "usage", "category": "tts",
		"operation": nil, "source": "tts_queue", "adjustmentType": nil, "provider": "fish",
		"model": nil, "credits": int32(15), "costUsd": 0.000123456,
	}
	row := commercialReceiptFromDoc(document)
	if row.ID != oid.Hex() || row.ChannelID != "533538623" || row.CustomerID != commercialTestCustomer ||
		row.EntryID != "aiu_1" || row.EntryKind != "usage" || row.Category != "tts" || row.Source != "tts_queue" ||
		row.Operation != "" || row.AdjustmentType != "" || row.Model != "" {
		t.Fatalf("row = %+v", row)
	}
	projection := commercialProjectUsageReceipt(row, commercialTestCutoff)
	if projection.Skip != "" || projection.Draft == nil || projection.Draft.Feature != "tts" ||
		projection.Draft.Credits != 15 || projection.Draft.CostNanos == nil || *projection.Draft.CostNanos != 123456 {
		t.Fatalf("projection = %+v %+v", projection, projection.Draft)
	}
}

func TestCommercialHealthNumbers(t *testing.T) {
	cases := []struct {
		value any
		want  int64
	}{
		{nil, 0}, {int32(4), 4}, {int64(7), 7}, {float64(2.9), 2}, {float64(-1), 0},
		{math.NaN(), 0}, {math.Inf(1), 0}, {"5", 0}, {true, 0},
	}
	for _, tc := range cases {
		if got := commercialHealthNumber(tc.value); got != tc.want {
			t.Fatalf("health number %v = %d want %d", tc.value, got, tc.want)
		}
	}
}

type commercialTestMongo struct {
	caller string
}

func (m *commercialTestMongo) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	m.caller = caller
	return nil, errors.New("database down")
}

func TestCommercialOpenStoreCallerAndErrors(t *testing.T) {
	if _, err := commercialOpenStore(context.Background(), nil, nil, nil); err == nil {
		t.Fatal("nil env must fail")
	}
	fake := &commercialTestMongo{}
	_, err := commercialOpenStore(context.Background(), &platform.Env{Mongo: fake}, nil, nil)
	if err == nil || fake.caller != "growth-commercial" {
		t.Fatalf("open store: caller=%q err=%v", fake.caller, err)
	}
}
