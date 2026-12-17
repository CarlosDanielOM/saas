package moderation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var errInvalidPolicy = errors.New("invalid_configuration")

// Never propagate transport or provider errors containing credentials or chat.
func (c *Client) post(ctx context.Context, path string, body bson.M, budget time.Duration) (any, int, error) {
	key := c.env.Vars.Get("OPENROUTER_API_KEY")
	if key == "" {
		return nil, 0, errUnavailable
	}
	payload, err := doc.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://openrouter.ai/api/"+path, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", "https://domdimabot.com")
	req.Header.Set("X-OpenRouter-Title", "DomDimaBot")
	req.Header.Set("X-OpenRouter-Description", "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.")
	req.Header.Set("X-OpenRouter-Categories", "general-chat, roleplay")
	res, err := c.env.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return nil, 0, context.DeadlineExceeded
		}
		return nil, 0, errInvalidGeneration
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, res.StatusCode, errUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if ctx.Err() == context.DeadlineExceeded {
		return nil, 0, context.DeadlineExceeded
	}
	if err != nil || len(data) > 4<<20 {
		return nil, 0, errInvalidGeneration
	}
	raw, err := doc.Parse(data)
	if err != nil {
		return nil, 0, errInvalidGeneration
	}
	return raw, res.StatusCode, nil
}

func (c *Client) evaluate(ctx context.Context, d any, model, broadcaster string) Result {
	body, categories, err := semanticRequest(d, model, broadcaster)
	if err != nil {
		return fallback("invalid_configuration", model)
	}
	deadline := doc.Time(d, "deadline")
	remaining := deadline.Sub(c.env.Clock.Now())
	if remaining <= 0 {
		return fallback("timeout", model)
	}
	if doc.Trimmed(d, "channelID") == "" {
		return fallback("invalid_context", model)
	}
	raw, status, err := c.post(ctx, "alpha/decisions", body, remaining)
	if err != nil {
		switch {
		case status == 429:
			return fallback("rate_limited", model)
		case status == 0 && (errors.Is(err, context.DeadlineExceeded) || !c.env.Clock.Now().Before(deadline)):
			return fallback("timeout", model)
		default:
			return fallback("unavailable", model)
		}
	}
	threshold := float64(defaultThreshold)
	if t := doc.Get(d, "rule.semantic.thresholdPercent"); t != nil {
		if !numeric(t) {
			return fallback("invalid_configuration", model)
		}
		threshold = doc.Float(t)
	}
	result := ParseResponse(raw, categories, threshold)
	if result.RequestID == "" {
		result.Model = model
	}
	return result
}
