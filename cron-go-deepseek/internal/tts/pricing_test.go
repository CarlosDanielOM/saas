package tts

import (
	"math"
	"testing"
)

func TestCalculateUsageKokoroCreditsAlwaysRoundUp(t *testing.T) {
	cases := []struct {
		characters int64
		want       int64
	}{
		{0, 0}, {1, 1}, {15, 1}, {16, 2}, {30, 2}, {31, 3}, {45, 3}, {46, 4}, {500, 34},
	}
	for _, tc := range cases {
		got := CalculateUsage("kokoro", tc.characters)
		if got.CreditsConsumed != tc.want {
			t.Fatalf("CalculateUsage(kokoro, %d).CreditsConsumed = %d, want %d", tc.characters, got.CreditsConsumed, tc.want)
		}
		if got.Characters != tc.characters {
			t.Fatalf("Characters = %d, want %d", got.Characters, tc.characters)
		}
	}
}

func TestCalculateUsageFishAndDefaultRates(t *testing.T) {
	fish := CalculateUsage("fish", 100)
	if fish.CreditsConsumed != 150 || fish.PolarshCost != 0.15 || fish.CostUSD != 0.0015 {
		t.Fatalf("fish 100 = %+v", fish)
	}
	multibyte := CalculateUsage("fish", 32)
	if multibyte.CreditsConsumed != 48 || multibyte.PolarshCost != 0.048 || multibyte.CostUSD != 0.00048 {
		t.Fatalf("fish 32 = %+v", multibyte)
	}
	if got := CalculateUsage("pyro", 100).CreditsConsumed; got != 1 {
		t.Fatalf("default 100 characters = %d credits, want 1", got)
	}
	if got := CalculateUsage("pyro", 101).CreditsConsumed; got != 2 {
		t.Fatalf("default 101 characters = %d credits, want 2", got)
	}
	kokoro := CalculateUsage("kokoro", 16)
	if kokoro.CreditsConsumed != 2 || kokoro.PolarshCost != 0.002 || kokoro.CostUSD != 0.00002 {
		t.Fatalf("kokoro 16 = %+v", kokoro)
	}
}

func TestDimafxFishCoverage(t *testing.T) {
	got := DimafxFishCoverage(500, 5)
	if got.FundedBits != 5 || got.GrossCredits != 750 || got.CoveredCredits != 750 || got.NetCredits != 0 || got.EstimatedDeveloperRevenueUSD != 0.01 {
		t.Fatalf("coverage(500, 5) = %+v", got)
	}
	if got := DimafxFishCoverage(600, 5); got.NetCredits != 100 {
		t.Fatalf("coverage(600, 5).NetCredits = %d, want 100", got.NetCredits)
	}
	if got := DimafxFishCoverage(600, 10); got.NetCredits != 0 {
		t.Fatalf("coverage(600, 10).NetCredits = %d, want 0", got.NetCredits)
	}
	for _, invalid := range []float64{0, 4, -5, math.Inf(1), math.NaN(), 5.5} {
		got := DimafxFishCoverage(200, invalid)
		if got.NetCredits != 300 || got.FundedBits != 0 || got.CoveredCredits != 0 {
			t.Fatalf("coverage(200, %v) = %+v, want uncovered 300", invalid, got)
		}
	}
	// Stored caller character counts are already normalized; 32 characters of
	// Fish cost 48 credits.
	covered := DimafxFishCoverage(32, 5)
	if covered.GrossCredits != 48 || covered.CoveredCredits != 48 || covered.NetCredits != 0 {
		t.Fatalf("coverage(32, 5) = %+v", covered)
	}
}
