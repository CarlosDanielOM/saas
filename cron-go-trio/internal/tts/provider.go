package tts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
)

// LookupGeneration returns (nil, nil) for a generation that is still pending.
// A reported zero is a valid provider promotion.
func LookupGeneration(ctx context.Context, env *core.Env, id string) (*float64, error) {
	key := strings.TrimSpace(env.Vars.Get("OPENROUTER_API_KEY"))
	if key == "" {
		return nil, errors.New("OpenRouter API key is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://openrouter.ai/api/v1/generation?id="+url.QueryEscape(id), nil)
	if err != nil {
		return nil, errors.New("invalid OpenRouter generation request")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := env.HTTP.Do(req)
	if err != nil {
		return nil, errors.New("OpenRouter generation lookup failed")
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return nil, nil
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenRouter generation lookup failed (HTTP %d)", res.StatusCode)
	}
	var body struct {
		Data struct {
			Total *float64 `json:"total_cost"`
		} `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &body) != nil || body.Data.Total == nil || *body.Data.Total < 0 {
		return nil, errors.New("OpenRouter generation has no total_cost")
	}
	cost := roundUSD(*body.Data.Total)
	if math.IsInf(cost, 0) {
		return nil, errors.New("invalid OpenRouter generation cost")
	}
	return &cost, nil
}
