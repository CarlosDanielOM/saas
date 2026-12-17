package tts

import "math"

// ttsCreditsPerCharacter is the fixed price streamers pay, in AI credits
// (1 credit = $0.00001). It deliberately does not follow the provider's price;
// the provider charge is stored separately on the Polar event.
var ttsCreditsPerCharacter = map[string]float64{
	"kokoro": 15,  // Standard voice: one credit per 15 characters, rounded up.
	"fish":   1.5, // AI Voices: 1.5 credits per character.
}

// UsageResult mirrors the TTS usage accounting returned by the TS helper.
type UsageResult struct {
	Characters      int64   `json:"characters"`
	CreditsConsumed int64   `json:"creditsConsumed"`
	PolarshCost     float64 `json:"polarshCost"`
	CostUSD         float64 `json:"costUsd"`
}

func roundPricingValue(value float64) float64 {
	return math.Round(value*100000) / 100000
}

// CalculateUsage computes the fixed streamer price for a provider and a stored
// caller character count. Unknown providers are treated like the Standard
// voice's old default ratio (100 characters per credit), matching TS.
func CalculateUsage(provider string, characters int64) UsageResult {
	ratio, ok := ttsCreditsPerCharacter[provider]
	if !ok {
		ratio = 100
	}
	var credits int64
	if ratio > 0 {
		if provider == "fish" {
			credits = int64(math.Ceil(float64(characters) * ratio))
		} else {
			credits = int64(math.Ceil(float64(characters) / ratio))
		}
	}

	// The credit price in cents: 1000 credits = 1 cent.
	polarshCost := roundPricingValue(float64(credits) / 1000)
	// The credit price in USD: 1 credit = $0.00001.
	costUSD := roundPricingValue(float64(credits) * 0.00001)

	return UsageResult{
		Characters:      characters,
		CreditsConsumed: credits,
		PolarshCost:     polarshCost,
		CostUSD:         costUSD,
	}
}

// FishCoverage describes how much of one DimaFX Fish line is covered by Bits.
type FishCoverage struct {
	FundedBits                   int64   `json:"fundedBits"`
	GrossCredits                 int64   `json:"grossCredits"`
	CoveredCredits               int64   `json:"coveredCredits"`
	NetCredits                   int64   `json:"netCredits"`
	EstimatedDeveloperRevenueUSD float64 `json:"estimatedDeveloperRevenueUsd"`
}

// DimafxFishCoverage covers only this speech line, never a wallet balance.
// Each complete group of five Bits covers at most 800 credits.
func DimafxFishCoverage(characters int64, bits float64) FishCoverage {
	fundedBits := int64(0)
	if !math.IsNaN(bits) && !math.IsInf(bits, 0) && bits == math.Trunc(bits) && bits >= 5 && bits <= 10000 {
		fundedBits = int64(bits)
	}
	grossCredits := CalculateUsage("fish", characters).CreditsConsumed
	coveredCredits := (fundedBits / 5) * 800
	if coveredCredits > grossCredits {
		coveredCredits = grossCredits
	}
	return FishCoverage{
		FundedBits:                   fundedBits,
		GrossCredits:                 grossCredits,
		CoveredCredits:               coveredCredits,
		NetCredits:                   grossCredits - coveredCredits,
		EstimatedDeveloperRevenueUSD: float64(fundedBits) / 500,
	}
}
