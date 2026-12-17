package growth

import (
	"math"
	"strconv"
	"time"

	"dimacron/internal/doc"
)

// A request can contain several billed tool rounds. Mirror the rounding
// of the reported upstream costs without touching balances or Polar.
type AITally struct{ Calls, Tokens, Credits int64 }

func LLMCreditsForCost(usd float64) int64 {
	if !doc.IsFinite(usd) || usd <= 0 {
		return 0
	}
	cents := nearest(usd*100*1e8) / 1e8
	if s := doc.FormatNumber(cents); len(s) > 12 {
		for end := 12; end > 0; end-- {
			if n, err := strconv.ParseFloat(s[:end], 64); err == nil {
				cents = n
				break
			}
		}
	}
	return int64(math.Ceil(cents * 1000))
}

func (a *AITally) Add(usage any, charged bool) {
	if a == nil || usage == nil {
		return
	}
	a.Calls++
	if tokens := doc.Number(usage, "total_tokens"); tokens > 0 && tokens <= 9007199254740991 && tokens == math.Trunc(tokens) {
		a.Tokens += int64(tokens)
	}
	if charged {
		a.Credits += LLMCreditsForCost(doc.Float(usage, "cost_details.upstream_inference_prompt_cost") + doc.Float(usage, "cost_details.upstream_inference_completions_cost"))
	}
}

// RecordAIRequested counts the first model call, even if it fails. All tool
// rounds share the same usage request ID (or trace ID for chat).
func (c *Client) RecordAIRequested(channel, requestID string) {
	if channel == "" || c.key == "" {
		return
	}
	if receipt := Receipt(requestID); receipt != "" {
		c.RecordChannel(channel, aiMetric(receipt, "requests", 1))
	}
}

func aiMetric(receipt, name string, value int64) M {
	return M{"type": "module_metric", "module": "ai", "metric": name, "value": value, "receipt": receipt}
}

func aiAnswer(receipt string, at time.Time, tokens, credits int64) []M {
	events := make([]M, 1, 3)
	events[0] = M{"type": "module_used", "module": "ai", "receipt": receipt, "occurredAt": at}
	for _, metric := range []struct {
		name  string
		value int64
	}{{"tokens", tokens}, {"credits", credits}} {
		if metric.value > 0 && metric.value <= 1e9 {
			m := aiMetric(receipt, metric.name, metric.value)
			m["occurredAt"] = at
			events = append(events, m)
		}
	}
	return events
}

// RecordAIAnswered attributes one completed answer and its aggregate usage.
// Credits are already rounded per charged call. No billing occurs here.
func (c *Client) RecordAIAnswered(channel, requestID string, tokens, credits int64) {
	if channel == "" || c.key == "" {
		return
	}
	receipt := Receipt(requestID)
	if receipt == "" {
		return
	}
	for _, event := range aiAnswer(receipt, c.env.Clock.Now(), tokens, credits) {
		c.RecordChannel(channel, event)
	}
}
