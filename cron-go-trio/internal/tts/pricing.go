// Package tts keeps the fixed streamer charge separate from the provider bill.
package tts

import "math"

type Price struct {
	Characters                            int
	CreditsConsumed, PolarSHCost, CostUSD float64 // credits, cents and USD at the streamer rate
}

func price(characters int, credits float64) Price {
	return Price{characters, credits, credits / 1000, credits / 100000}
}

func CalculateUsage(provider string, characters int) Price {
	n := float64(characters)
	switch provider {
	case "fish":
		return price(characters, math.Ceil(n*1.5))
	case "minimax":
		return price(characters, math.Ceil(n/5))
	case "kokoro":
		return price(characters, math.Ceil(n/15))
	default:
		return price(characters, math.Ceil(n/100))
	}
}

type Coverage struct {
	FundedBits                                                             int
	GrossCredits, CoveredCredits, NetCredits, EstimatedDeveloperRevenueUSD float64
}

// Only the verified Bits of this play can cover its Fish cost.
func DimaFXFishCoverage(characters, bits int) Coverage {
	if bits < 5 || bits > 10000 {
		bits = 0
	}
	gross := CalculateUsage("fish", characters).CreditsConsumed
	covered := min(gross, float64(bits/5*800))
	return Coverage{bits, gross, covered, gross - covered, float64(bits) / 500}
}

func roundUSD(value float64) float64 { return math.Round(value*1e10) / 1e10 }

// ListPriceCostUSD uses the byte count at synthesis, never the character count.
func ListPriceCostUSD(provider, backend string, byteCount int) float64 {
	var perMillion float64
	switch backend {
	case "fish-audio/drama-3":
		perMillion = 10
	case "s2.1-pro":
		perMillion = 15
	case "hexgrad/kokoro-82m":
		perMillion = .62
	case "kokoro-82m/self-hosted", "minimax/speech-2.8-turbo":
		return 0
	default:
		if provider == "fish" {
			perMillion = 15
		} else if provider == "minimax" {
			return 0
		} else {
			perMillion = .62
		}
	}
	return roundUSD(float64(max(0, byteCount)) * perMillion / 1e6)
}

// PolarEventCostUSD returns the USD value for Polar's `cost` field. Subscription/Token Plan
// providers track their reference per-character price here while `_cost` stays 0.
func PolarEventCostUSD(provider, backend string, characters int, providerCostUSD float64) float64 {
	var perMillionChars float64
	switch backend {
	case "minimax/speech-2.8-turbo":
		perMillionChars = 60
	default:
		if provider == "minimax" {
			perMillionChars = 60
		} else {
			return providerCostUSD
		}
	}
	return roundUSD(float64(max(0, characters)) * perMillionChars / 1e6)
}
