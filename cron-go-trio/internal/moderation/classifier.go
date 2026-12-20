package moderation

import (
	"math"

	"dimacron/internal/doc"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type Result struct {
	Verdict, Status, Model, Provider, RequestID string
	Scores                                      bson.M
	InputTokens                                 int
	Cost                                        float64
}

func fallback(status, model string) Result {
	return Result{Verdict: "uncertain", Status: status, Model: model, Provider: "openrouter"}
}

func numeric(v any) bool { return shared.IsFiniteNumber(v) }

func score(raw any, key string) (float64, bool) {
	answer := doc.Get(raw, "answers", key)
	value := doc.Get(answer, "noul")
	n := doc.Float(value)
	return n, doc.String(answer, "type") == "noul" && numeric(value) && n >= 0 && n <= 1
}

// A nil category list selects the single policy question. An empty but
// present list is a malformed classifier response, never a safe vote.
func ParseResponse(raw any, categories []string, threshold float64) Result {
	invalid := fallback("invalid_response", SemanticModel)
	if !doc.IsFinite(threshold) || threshold < 0 || threshold > 100 {
		return fallback("invalid_configuration", SemanticModel)
	}
	scores := bson.M{}
	verdict := "uncertain"
	if categories == nil {
		p, ok := score(raw, "violation")
		if !ok {
			return invalid
		}
		scores["violation"] = doc.NumberValue(p)
		if p >= threshold/100 {
			verdict = "violation"
		} else if p <= 0.1 {
			verdict = "allow"
		}
	} else {
		if len(categories) == 0 {
			return invalid
		}
		// Keep the deciding pair together. A higher but safely vetoed
		// category must not hide an uncertain review or a contradiction.
		bestRank, selected := -1, -1.0
		groups := categoryGroups(categories)
		for _, group := range groups {
			highest := 0.0
			for _, category := range group.categories {
				p, ok := score(raw, category)
				if !ok {
					return invalid
				}
				scores[category] = doc.NumberValue(p)
				highest = max(highest, p)
			}
			overall, ok := score(raw, group.overall)
			if !ok {
				return invalid
			}
			safe := 1 - overall
			if group.overall == "solicitation_unsafe" {
				scores["solicitation_safe"] = doc.NumberValue(safe)
			} else if len(groups) > 1 {
				scores["standard_safe"] = doc.NumberValue(safe)
			}
			rank, outcome := 0, "allow"
			switch {
			case safe < highest && highest >= threshold/100:
				if overall >= .3 {
					rank, outcome = 3, "violation"
				} else {
					rank, outcome = 2, "uncertain"
				} // contradiction
			case safe <= highest:
				rank, outcome = 1, "uncertain"
			}
			if rank > bestRank || (rank == bestRank && highest > selected) {
				verdict, bestRank, selected = outcome, rank, highest
				scores["safe"] = doc.NumberValue(safe)
				scores["violation"] = doc.NumberValue(highest)
			}
		}
	}
	cost, tokens := doc.Get(raw, "usage.cost"), doc.Get(raw, "usage.input_tokens")
	n := doc.Float(tokens)
	if !numeric(cost) || doc.Float(cost) < 0 || !numeric(tokens) || n < 0 || n > 9007199254740991 || math.Trunc(n) != n {
		return invalid
	}
	usd := doc.Float(cost)
	if upstream := doc.Get(raw, "usage.cost_details.upstream_inference_cost"); numeric(upstream) && doc.Float(upstream) > 0 {
		usd += doc.Float(upstream)
	}
	if !doc.IsFinite(usd) {
		return invalid
	}
	result := Result{Verdict: verdict, Status: "completed", Scores: scores, Model: SemanticModel, Provider: "openrouter",
		RequestID: doc.LimitRunes(doc.String(raw, "id"), 200), InputTokens: int(n), Cost: usd}
	if verdict == "uncertain" {
		result.Status = "uncertain"
	}
	if model, ok := doc.Get(raw, "model").(string); ok {
		result.Model = doc.LimitRunes(model, 150)
	}
	if provider, ok := doc.Get(raw, "provider").(string); ok {
		result.Provider = doc.LimitRunes(provider, 100)
	}
	return result
}
