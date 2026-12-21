package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	flash      = "deepseek/deepseek-v4.1-flash"
	muse       = "meta/muse-spark-1.2-contributor"
	summaryURL = "https://openrouter.ai/api/v1/chat/completions"
)

type request struct {
	url     string
	body    any
	headers map[string]string
	timeout time.Duration
	retries int
	delays  []time.Duration
}

func (c *Client) post(ctx context.Context, in Input, r request, out any) error {
	body, err := doc.Marshal(r.body)
	if err != nil {
		return err
	}
	for i := 0; i <= r.retries; i++ {
		if i > 0 {
			if err := c.env.Clock.Sleep(ctx, r.delays[min(i-1, len(r.delays)-1)]); err != nil {
				return err
			}
		}
		if err := in.check(ctx); err != nil {
			return err
		}
		retry, err := c.attempt(ctx, r, body, out)
		if !retry || i == r.retries {
			return err
		}
	}
	return errors.New("invalid request attempt count")
}

func (c *Client) attempt(ctx context.Context, r request, body []byte, out any) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("invalid provider endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	res, err := c.env.HTTP.Do(req)
	if err != nil {
		return true, errors.New("provider transport failed")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 429, 500, 502, 503, 504:
		return true, fmt.Errorf("provider HTTP %d", res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return false, fmt.Errorf("provider HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil || json.Unmarshal(data, out) != nil {
		return false, errors.New("invalid provider response")
	}
	return false, nil
}

func summaryRequest(model, prompt, user, ch, key string) request {
	tokens := 50000
	if model == flash || model == "deepseek/deepseek-v4-pro" {
		tokens = 256000
	}
	body := bson.M{
		"model": model, "messages": []bson.M{{"role": "system", "content": prompt}, {"role": "user", "content": user}},
		"response_format": bson.M{"type": "json_schema", "json_schema": json.RawMessage(schemaJSON)},
		"max_tokens":      tokens, "user": ch,
	}
	if model == "deepseek/deepseek-v4-pro" {
		body["provider"] = bson.M{"only": []string{"deepseek"}}
	}
	return request{
		url: summaryURL, body: body,
		headers: map[string]string{
			"Authorization": "Bearer " + key,
			"HTTP-Referer":  "https://domdimabot.com",
			"X-Title":       "DomDimaBot",
		},
		timeout: time.Minute, retries: 3,
		delays: []time.Duration{15 * time.Second, 30 * time.Second, time.Minute},
	}
}

// Only the last accepted response contributes usage. Correction attempts do not
// produce independent charges, matching the original summary decider.
func (c *Client) decide(ctx context.Context, in Input, s *stream, p bson.M) (decision, error) {
	user, err := doc.MarshalString(s.payload(in.Source, p))
	if err != nil {
		return s.fallback("Failed to generate stream summary decision"), nil
	}
	model := muse
	if s.tier == "pro" || s.tier == "premium" {
		model = flash
	}
	models := []string{model}
	if s.tier == "pro" {
		models = append(models, flash)
	}
	var usage map[string]any
	var output decision
	attempts := 0
outer:
	for _, candidate := range models {
		correction := ""
		for range 2 {
			attempts++
			var res map[string]any
			req := summaryRequest(candidate, s.prompt(candidate, correction), user, s.channelID, c.env.Vars.Get("OPENROUTER_API_KEY"))
			err := c.post(ctx, in, req, &res)
			if errors.Is(err, errInactive) || ctx.Err() != nil {
				return decision{}, errInactive
			}
			if err != nil || res["error"] != nil {
				c.env.Log.Warn("Stream memory model request failed", map[string]any{"model": candidate, "attempt": attempts})
				break
			}
			usage, _ = res["usage"].(map[string]any)
			content := doc.Trimmed(res, "choices.0.message.content")
			if content == "" {
				break
			}
			output, err = parseDecision(content, s.defaultHeadline(), c.setting("STREAM_MEMORY_SUMMARY_MAX_ACTIONS", 24, 5))
			if err == nil {
				model = candidate
				break outer
			}
			correction = err.Error()
		}
	}
	if usage != nil && s.customerID != "" {
		if charge, ok := s.charge(in.Source, model, usage); ok {
			if err := in.check(ctx); err != nil {
				return decision{}, err
			}
			if _, err := c.ingest(ctx, charge); err != nil {
				c.env.Log.Warn("Stream summary usage tracking failed", nil)
			}
		}
	}
	if output.headline == "" {
		output = s.fallback(fmt.Sprintf("All decider attempts failed. See logs for details. (Attempts: %d)", attempts))
	}
	return output, nil
}

func (s *stream) charge(source, model string, u map[string]any) (billing.Usage, bool) {
	cost := doc.Float(u, "cost")
	if cost == 0 {
		cost = doc.Float(u, "upstream_inference_cost")
	}
	if cost == 0 {
		cost = doc.Float(u, "upstream_inference_prompt_cost") + doc.Float(u, "upstream_inference_completions_cost")
	}
	if cost <= 0 {
		return billing.Usage{}, false
	}
	reason := "monthly_summary"
	switch source {
	case Offline:
		reason = "stream_summary"
	case Weekly:
		reason = "weekly_summary"
	}
	id := s.session["_id"].(bson.ObjectID).Hex()
	var reported any
	if v := billing.ProviderReportedCostUSD(u); v != nil {
		reported = *v
	}
	// Stream, weekly and monthly summaries run after the stream: never
	// discounted (owner rule).
	return billing.Usage{CustomerID: s.customerID, ChannelID: s.channelID, Cost: cost, Reason: reason, Mode: "batch", Discount: billing.ApplyDiscount(false),
		LLM: &billing.LLM{
			Model:            model,
			PromptTokens:     int(doc.Int(u, "prompt_tokens")),
			CompletionTokens: int(doc.Int(u, "completion_tokens")),
			TotalTokens:      int(doc.Int(u, "total_tokens")),
		},
		Usage: map[string]any{
			"requestId":    id,
			"source":       source,
			"provider":     "openrouter",
			"resourceType": "llm_generation",
			"resourceId":   first(doc.String(s.session, "stream_id"), id),
			"receipt":      map[string]any{"costUsd": reported},
		},
	}, true
}

func (c *Client) embed(ctx context.Context, in Input, text string) ([]float64, error) {
	url := first(c.env.Vars.Get("LFM2_EMBEDDINGS_URL"), "http://lfm2.5-embeddings:8080/v1/embeddings")
	timeout := time.Duration(c.setting("LFM2_EMBEDDINGS_TIMEOUT_MS", 10000, 1)) * time.Millisecond
	req := request{
		url:     url,
		body:    bson.M{"model": "lfm2.5-embedding-350m", "kind": "document", "input": text},
		timeout: timeout, retries: c.setting("LFM2_EMBEDDINGS_RETRIES", 2, 0),
		delays: []time.Duration{time.Second, 3 * time.Second, 5 * time.Second},
	}
	var res struct {
		Data  []struct{ Embedding []float64 }
		Error any
	}
	if err := c.post(ctx, in, req, &res); err != nil {
		return nil, err
	}
	if res.Error != nil || len(res.Data) == 0 || len(res.Data[0].Embedding) == 0 {
		return nil, errors.New("invalid memory embedding")
	}
	return res.Data[0].Embedding, nil
}
