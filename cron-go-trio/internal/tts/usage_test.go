package tts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type stubHTTP func(*http.Request) (*http.Response, error)

func (f stubHTTP) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenRouterLookup(t *testing.T) {
	for _, tc := range []struct {
		code            int
		body            string
		failed, pending bool
		want            float64
	}{
		{200, `{"data":{"total_cost":0.00041000000001}}`, false, false, .00041},
		{200, `{"data":{"total_cost":0}}`, false, false, 0},
		{404, "", false, true, 0},
		{503, "", true, false, 0},
		{200, `{"data":{"total_cost":-1}}`, true, false, 0},
		{200, `{"data":{"total_cost":"0"}}`, true, false, 0},
		{200, `{"data":{}}`, true, false, 0},
		{0, "", true, false, 0},
	} {
		env := &core.Env{Vars: core.MapVars{"OPENROUTER_API_KEY": " test-key "}, HTTP: stubHTTP(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://openrouter.ai/api/v1/generation?id=a%2Fb" || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Fatal("lookup request")
			}
			if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 5*time.Second {
				t.Fatal("missing deadline")
			}
			if tc.code == 0 {
				return nil, errors.New("sensitive provider error")
			}
			return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		got, err := LookupGeneration(t.Context(), env, "a/b")
		if (err != nil) != tc.failed || (got == nil) != (tc.failed || tc.pending) || (got != nil && *got != tc.want) || (err != nil && strings.Contains(err.Error(), "sensitive")) {
			t.Fatalf("%+v got %v %v", tc, got, err)
		}
	}
}

type recording struct {
	debitIDs []string
	events   []billing.Usage
	queued   bool
	err      error
}

func (r *recording) RecordUsage(_ context.Context, _ string, _ float64, id string) bool {
	r.debitIDs = append(r.debitIDs, id)
	return true
}
func (r *recording) Ingest(_ context.Context, u billing.Usage) (billing.Result, error) {
	r.events = append(r.events, u)
	return billing.Result{Queued: r.queued}, r.err
}

func TestFishBytesAndStoredPrice(t *testing.T) {
	o := TrackOptions{ChannelID: "42", CustomerID: "c", EntryID: "e", Provider: "fish", Text: "é😀"}
	now := time.Now()
	line, p := o.line(now)
	if line.Bytes != 6 || p.Characters != 2 || p.CreditsConsumed != 3 || p.CostUSD != .00003 || p.PolarSHCost != .003 {
		t.Fatalf("%+v %+v", line, p)
	}
	r := new(recording)
	if err := deliver(t.Context(), line, r, nil, true); err != nil || r.events[0].Cost != .00009 {
		t.Fatal("Fish bytes", err)
	}
	stored := 32
	o.Characters = &stored
	o.ProviderCost = &ProviderCost{Backend: "fish-audio/drama-3", GenerationID: "g", Bytes: 41}
	line, p = o.line(now)
	if line.Characters != 32 || p.CreditsConsumed != 48 || line.NextAttemptAt.Sub(now) != 30*time.Second {
		t.Fatal(line)
	}
	if got := ListPriceCostUSD(line.Provider, line.Backend, line.Bytes); got != .00041 {
		t.Fatal(got)
	}
	for _, parkErr := range []error{nil, mongo.WriteException{WriteErrors: []mongo.WriteError{{Code: 11000}}}} {
		r = new(recording)
		err := deliver(t.Context(), line, r, func(Pending) error { return parkErr }, true)
		if err != nil || len(r.events) != 0 || len(r.debitIDs) != 1 || r.debitIDs[0] != "e" {
			t.Fatalf("park %+v %v", r, err)
		}
	}
	r = new(recording)
	err := deliver(t.Context(), line, r, func(Pending) error { return errors.New("offline") }, true)
	if err != nil || len(r.debitIDs) != 0 || len(r.events) != 1 || r.events[0].ExternalID != "e" || r.events[0].Cost != .00041 {
		t.Fatal("park fallback", r)
	}
}

func TestDimaFXAndKokoro(t *testing.T) {
	if DimaFXFishCoverage(600, 5).NetCredits != 100 || DimaFXFishCoverage(600, 10001).NetCredits != 900 {
		t.Fatal("Bits coverage")
	}
	o := TrackOptions{ChannelID: "42", CustomerID: "c", EntryID: "e", Provider: "fish", Text: "😀", Source: "dimafx", DimaFXBits: 5}
	line, p := o.line(time.Now())
	r := &recording{queued: true, err: errors.New("outage")}
	if err := deliver(t.Context(), line, r, nil, true); err != nil || p.CreditsConsumed != 0 || *r.events[0].Credits != 0 || r.events[0].Cost != .00006 {
		t.Fatal("covered", err)
	}
	o.Provider = "piper"
	o.Source = "reward"
	o.ProviderCost = &ProviderCost{Backend: "kokoro-82m/self-hosted", Bytes: 16}
	o.Text = strings.Repeat("x", 16)
	line, p = o.line(time.Now())
	if err := deliver(t.Context(), line, r, nil, true); err == nil || p.CreditsConsumed != 2 || r.events[1].Cost != 0 || r.events[1].Reason != "tts_kokoro" {
		t.Fatal("standard", err)
	}
	o.Provider = "minimax"
	o.ProviderCost = &ProviderCost{Backend: "minimax/speech-2.8-turbo", Bytes: 15}
	o.Text = "¡Hola Mini!"
	line, p = o.line(time.Now())
	if err := deliver(t.Context(), line, r, nil, true); err == nil || p.CreditsConsumed != 3 ||
		r.events[2].Cost != 0.00066 || r.events[2].ProviderCost == nil || *r.events[2].ProviderCost != 0 ||
		r.events[2].Usage["receipt"].(map[string]any)["costUsd"] != 0.0 || r.events[2].Reason != "tts_minimax" {
		t.Fatal("quality", err, p.CreditsConsumed, r.events[2])
	}
}

func TestPendingBSON(t *testing.T) {
	id := bson.NewObjectID()
	data, err := bson.Marshal(bson.M{"_id": id, "channelID": "42", "entryId": "fixed", "customerId": "cust", "provider": "fish",
		"characters": 32.0, "credits": 7.0, "bytes": 41, "usage": bson.M{"receipt": bson.M{"model": "drama", "voice": "v"}}})
	if err != nil {
		t.Fatal(err)
	}
	var row Pending
	if err = bson.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	u := row.Event(.00041)
	receipt := u.Usage["receipt"].(map[string]any)
	if row.ID != id || u.ExternalID != "fixed" || u.ChannelID != "42" || u.CustomerID != "cust" || *u.Characters != 32 || *u.Credits != 7 ||
		u.Cost != .00041 || receipt["costUsd"] != .00041 || receipt["model"] != "drama" || receipt["voice"] != "v" {
		t.Fatalf("%+v %+v", row, u)
	}
}

func TestBrandBannerParkedLines(t *testing.T) {
	// A 48-credit Fish line spoken with the logo banner live is parked at 44
	// and only labelled, never discounted again, when the cost is known.
	o := TrackOptions{ChannelID: "42", CustomerID: "c", EntryID: "e", Provider: "fish", Text: strings.Repeat("x", 32)}
	o.ProviderCost = &ProviderCost{Backend: "fish-audio/drama-3", GenerationID: "g", Bytes: 41}
	line, p := o.line(time.Now())
	if line.Credits != 48 || p.CreditsConsumed != 48 {
		t.Fatal(line.Credits, p.CreditsConsumed)
	}
	unchanged := line
	unchanged.applyBrandBanner(false)
	if unchanged.Credits != 48 || unchanged.ListCredits != nil || unchanged.Event(.00041).Discount != billing.PreappliedDiscount(48) {
		t.Fatalf("not eligible %+v", unchanged)
	}
	small := Pending{Credits: 7}
	small.applyBrandBanner(true)
	if small.Credits != 7 || small.ListCredits != nil {
		t.Fatalf("7 credits saved nothing %+v", small)
	}
	line.applyBrandBanner(true)
	if line.Credits != 44 || line.ListCredits == nil || *line.ListCredits != 48 {
		t.Fatalf("eligible %+v", line)
	}
	u := line.Event(.00041)
	if *u.Credits != 44 || u.Discount != billing.PreappliedDiscount(48) || u.Cost != .00041 {
		t.Fatalf("event %+v", u)
	}
	var parked []Pending
	r := new(recording)
	if err := deliver(t.Context(), line, r, func(row Pending) error { parked = append(parked, row); return nil }, true); err != nil ||
		len(parked) != 1 || parked[0].Credits != 44 || *parked[0].ListCredits != 48 || len(r.events) != 0 {
		t.Fatal("park", err, parked)
	}
	r = new(recording)
	if err := deliver(t.Context(), line, r, func(Pending) error { return errors.New("offline") }, true); err != nil || len(r.events) != 1 ||
		*r.events[0].Credits != 44 || r.events[0].Discount != billing.PreappliedDiscount(48) || r.events[0].Cost != .00041 {
		t.Fatal("park fallback", err, r.events)
	}
	data, err := bson.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	var row Pending
	if err = bson.Unmarshal(data, &row); err != nil || row.Credits != 44 || row.ListCredits == nil || *row.ListCredits != 48 {
		t.Fatal("round trip", err, row)
	}
	data, _ = bson.Marshal(unchanged)
	if bson.Raw(data).Lookup("listCredits").Type != 0 {
		t.Fatal("listCredits stored on a line the discount did not lower")
	}
}
