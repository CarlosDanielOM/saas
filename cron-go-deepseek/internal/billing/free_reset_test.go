package billing

import (
	"context"
	"testing"
	"time"
)

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed
}

func TestBuildFreeCreditResetExternalID(t *testing.T) {
	periodStart := mustTime(t, "2026-09-07T10:30:00.000Z")
	if got := BuildFreeCreditResetExternalID("user", periodStart); got != "free-credit-reset-user-2026-09-07" {
		t.Fatalf("external id = %q", got)
	}
	// Native UTF-8 is preserved byte-for-byte in the stable Polar external ID.
	if got := BuildFreeCreditResetExternalID("ñandú-😀", periodStart); got != "free-credit-reset-ñandú-😀-2026-09-07" {
		t.Fatalf("utf8 external id = %q", got)
	}
	// The day is the UTC date of the instant, not the local offset date.
	offset := time.Date(2026, 9, 7, 23, 30, 0, 0, time.FixedZone("UTC-5", -5*3600))
	if got := BuildFreeCreditResetExternalID("user", offset); got != "free-credit-reset-user-2026-09-08" {
		t.Fatalf("utc external id = %q", got)
	}
}

func TestDecideFreeCreditResetMatchesBaseline(t *testing.T) {
	periodStart := mustTime(t, "2026-09-07T10:30:00.000Z")
	previous := func(overrides map[string]any) *FreeResetRecord {
		record := &FreeResetRecord{
			PeriodStart: "2026-08-07T10:30:00.000Z",
			PeriodEnd:   "2026-09-07T10:30:00.000Z",
			Status:      "completed",
			Credits:     0,
			ExternalID:  "free-credit-reset-user-2026-08-07",
		}
		if period, ok := overrides["periodStart"]; ok {
			record.PeriodStart = period
		}
		if status, ok := overrides["status"]; ok {
			record.Status, _ = status.(string)
		}
		if credits, ok := overrides["credits"]; ok {
			record.Credits = credits
		}
		if externalID, ok := overrides["externalId"]; ok {
			record.ExternalID, _ = externalID.(string)
		}
		return record
	}
	decision := func(period any, previous *FreeResetRecord, used int64) FreeResetDecision {
		return DecideFreeCreditReset(FreeResetDecisionInput{
			UserID:              "user",
			PeriodSource:        "free_monthly",
			PeriodStartsAt:      period,
			Previous:            previous,
			UsedCredits:         used,
			MaximumResetCredits: 25_000,
		})
	}

	t.Run("baselines existing account without ledger", func(t *testing.T) {
		got := decision(periodStart, nil, 5000)
		want := FreeResetDecision{Action: FreeResetInitialize, ExternalID: "free-credit-reset-user-2026-09-07"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("grants prior period usage", func(t *testing.T) {
		got := decision(periodStart, previous(nil), 5000)
		want := FreeResetDecision{Action: FreeResetGrant, Credits: 5000, ExternalID: "free-credit-reset-user-2026-09-07"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("caps at free allowance", func(t *testing.T) {
		got := decision(periodStart, previous(nil), 80_000)
		want := FreeResetDecision{Action: FreeResetGrant, Credits: 25_000, ExternalID: "free-credit-reset-user-2026-09-07"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("zero usage completes without grant", func(t *testing.T) {
		got := decision(periodStart, previous(nil), 0)
		want := FreeResetDecision{Action: FreeResetCompleteZero, ExternalID: "free-credit-reset-user-2026-09-07"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("retries pending grant with persisted amount and id", func(t *testing.T) {
		prev := previous(map[string]any{
			"periodStart": periodStart,
			"status":      "pending",
			"credits":     4321,
			"externalId":  "persisted-id",
		})
		got := decision(periodStart, prev, 999)
		want := FreeResetDecision{Action: FreeResetGrant, Credits: 4321, ExternalID: "persisted-id"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("pending zero completes with persisted id", func(t *testing.T) {
		prev := previous(map[string]any{
			"periodStart": periodStart,
			"status":      "pending",
			"credits":     -3,
			"externalId":  "persisted-zero",
		})
		got := decision(periodStart, prev, 999)
		want := FreeResetDecision{Action: FreeResetCompleteZero, ExternalID: "persisted-zero"}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("skips completed current period and non-free periods", func(t *testing.T) {
		prev := previous(map[string]any{"periodStart": periodStart})
		if got := decision(periodStart, prev, 0); got.Action != FreeResetSkip {
			t.Fatalf("current period decision = %+v", got)
		}
		got := DecideFreeCreditReset(FreeResetDecisionInput{
			UserID:              "user",
			PeriodSource:        "subscription",
			PeriodStartsAt:      periodStart,
			MaximumResetCredits: 25_000,
		})
		if got.Action != FreeResetSkip {
			t.Fatalf("subscription decision = %+v", got)
		}
	})
	t.Run("later anniversary cannot replace unconfirmed pending reset", func(t *testing.T) {
		prior := previous(map[string]any{"status": "pending", "credits": 1312})
		got := decision(periodStart, prior, 25_000)
		want := FreeResetDecision{Action: FreeResetGrant, Credits: 1312, ExternalID: prior.ExternalID}
		if got != want {
			t.Fatalf("decision = %+v, want %+v", got, want)
		}
	})
	t.Run("future prior period and invalid start are skipped", func(t *testing.T) {
		future := previous(map[string]any{"periodStart": "2026-10-07T10:30:00.000Z"})
		if got := decision(periodStart, future, 100); got.Action != FreeResetSkip {
			t.Fatalf("future prior decision = %+v", got)
		}
		if got := decision("not-a-date", previous(nil), 100); got.Action != FreeResetSkip {
			t.Fatalf("invalid start decision = %+v", got)
		}
	})
	t.Run("fractional pending credits floor and invalid values clamp to zero", func(t *testing.T) {
		prev := previous(map[string]any{"status": "pending", "credits": 12.9, "externalId": "frac"})
		got := decision(periodStart, prev, 0)
		if got.Action != FreeResetGrant || got.Credits != 12 || got.ExternalID != "frac" {
			t.Fatalf("fractional decision = %+v", got)
		}
		prev = previous(map[string]any{"status": "pending", "credits": "not-a-number", "externalId": "bad"})
		got = decision(periodStart, prev, 0)
		if got.Action != FreeResetCompleteZero || got.ExternalID != "bad" {
			t.Fatalf("invalid credits decision = %+v", got)
		}
	})
}

func TestResolveFreeCreditPeriodBoundaries(t *testing.T) {
	cases := []struct {
		name       string
		anchor     string
		now        string
		wantStart  string
		wantEnd    string
		wantExists bool
	}{
		{
			name: "january 31 clamps february 28", anchor: "2025-01-31T10:30:00.000Z",
			now: "2025-02-27T10:30:00.000Z", wantStart: "2025-01-31T10:30:00.000Z", wantEnd: "2025-02-28T10:30:00.000Z", wantExists: true,
		},
		{
			name: "anniversary moves to february 28", anchor: "2025-01-31T10:30:00.000Z",
			now: "2025-02-28T10:30:00.000Z", wantStart: "2025-02-28T10:30:00.000Z", wantEnd: "2025-03-31T10:30:00.000Z", wantExists: true,
		},
		{
			name: "leap year keeps february 29", anchor: "2024-01-31T10:30:00.000Z",
			now: "2024-02-29T09:00:00.000Z", wantStart: "2024-01-31T10:30:00.000Z", wantEnd: "2024-02-29T10:30:00.000Z", wantExists: true,
		},
		{
			name: "march 31 previous end is february 28", anchor: "2025-03-31T10:30:00.000Z",
			now: "2025-03-31T10:30:00.000Z", wantStart: "2025-03-31T10:30:00.000Z", wantEnd: "2025-04-30T10:30:00.000Z", wantExists: true,
		},
		{
			name: "december to january rollover", anchor: "2025-12-31T23:59:59.999Z",
			now: "2026-01-31T23:59:59.999Z", wantStart: "2026-01-31T23:59:59.999Z", wantEnd: "2026-02-28T23:59:59.999Z", wantExists: true,
		},
		{
			name: "now before anchor has no period", anchor: "2025-02-01T00:00:00.000Z",
			now: "2025-01-31T23:59:59.999Z", wantExists: false,
		},
		{
			name: "exact anchor starts period", anchor: "2025-02-01T00:00:00.000Z",
			now: "2025-02-01T00:00:00.000Z", wantStart: "2025-02-01T00:00:00.000Z", wantEnd: "2025-03-01T00:00:00.000Z", wantExists: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			anchor := mustTime(t, tc.anchor)
			now := mustTime(t, tc.now)
			got, ok := ResolveFreeCreditPeriod(anchor, now)
			if ok != tc.wantExists {
				t.Fatalf("exists = %v, want %v", ok, tc.wantExists)
			}
			if !ok {
				return
			}
			if !got.Start.Equal(mustTime(t, tc.wantStart)) || !got.End.Equal(mustTime(t, tc.wantEnd)) {
				t.Fatalf("period = [%s, %s), want [%s, %s)", got.Start.Format(time.RFC3339Nano), got.End.Format(time.RFC3339Nano), tc.wantStart, tc.wantEnd)
			}
			if got.Start.Location() != time.UTC || got.End.Location() != time.UTC {
				t.Fatalf("period must be UTC, got %v / %v", got.Start.Location(), got.End.Location())
			}
		})
	}
}

func TestIncludesPolarPlanCredits(t *testing.T) {
	if !IncludesPolarPlanCredits(nil) {
		t.Fatal("missing subscription list must be treated as Polar-managed")
	}
	if IncludesPolarPlanCredits([]any{}) {
		t.Fatal("empty subscription list is not Polar-managed")
	}
	for _, productID := range []string{ProductFreeID, ProductPremiumID, ProductProID} {
		if !IncludesPolarPlanCredits([]any{map[string]any{"product_id": productID}}) {
			t.Fatalf("product %s must be detected", productID)
		}
	}
	if IncludesPolarPlanCredits([]any{map[string]any{"product_id": "other"}}) {
		t.Fatal("unknown product is not detected")
	}
}

func TestPlanHelpersAndMissingMongo(t *testing.T) {
	if _, err := Plan(context.Background(), nil, "channel"); err == nil {
		t.Fatal("Plan without Mongo must return an error")
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{"pro", "pro"}, {"premium", "premium"}, {"free", "free"},
		{"unknown", "free"}, {nil, "free"}, {42, "free"},
	} {
		if got := NormalizePlanTier(tc.value); got != tc.want {
			t.Fatalf("NormalizePlanTier(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	if CreditLimitForPlan("free") != 25_000 || CreditLimitForPlan("premium") != 200_000 ||
		CreditLimitForPlan("pro") != 800_000 || CreditLimitForPlan("other") != 25_000 {
		t.Fatal("credit limits do not match billing.ts")
	}
}
