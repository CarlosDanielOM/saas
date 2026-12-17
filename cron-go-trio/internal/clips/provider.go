package clips

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type permanent string

func (e permanent) Error() string { return string(e) }

var rateLimited = errors.New("rate limited")

type route struct {
	mode, model, provider string
	reasoning             bson.D
}

var (
	audio = route{"audio", audioModel, "alibaba", bson.D{{Key: "enabled", Value: false}}}
	video = route{"video", videoModel, "meta", bson.D{{Key: "effort", Value: "low"}, {Key: "exclude", Value: true}}}
)

type checkpointCache interface {
	load(context.Context, string) (string, error)
	save(context.Context, string, string, time.Duration) error
}
type redisCache struct{ client *redis.Client }

func (c redisCache) load(ctx context.Context, key string) (string, error) {
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}
func (c redisCache) save(ctx context.Context, key, body string, ttl time.Duration) error {
	return c.client.Set(ctx, key, body, ttl).Err()
}

// Ordering, escaping and number formatting must match the request sent by
// the original worker because a retry can cross a release boundary.
func requestBody(r route, channel, prompt string, data []byte) ([]byte, error) {
	if base64.StdEncoding.EncodedLen(len(data)) > 7900000 {
		return nil, permanent("Clip media exceeds the upload limit")
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	media := bson.D{{Key: "type", Value: "input_audio"}, {Key: "input_audio", Value: bson.D{{Key: "data", Value: encoded}, {Key: "format", Value: "mp3"}}}}
	if r.mode == "video" {
		media = bson.D{{Key: "type", Value: "video_url"}, {Key: "video_url", Value: bson.M{"url": "data:video/mp4;base64," + encoded}}}
	}
	provider := bson.D{{Key: "only", Value: []string{r.provider}}, {Key: "data_collection", Value: "deny"}, {Key: "allow_fallbacks", Value: false}}
	content := []any{bson.D{{Key: "type", Value: "text"}, {Key: "text", Value: prompt}}, media}
	return doc.Marshal(bson.D{
		{Key: "model", Value: r.model}, {Key: "reasoning", Value: r.reasoning}, {Key: "user", Value: channel},
		{Key: "provider", Value: provider}, {Key: "messages", Value: []bson.D{{{Key: "role", Value: "user"}, {Key: "content", Value: content}}}},
		{Key: "response_format", Value: bson.M{"type": "json_object"}}, {Key: "max_tokens", Value: 4500},
	})
}

func (f *flow) completion(ctx context.Context, r route, body []byte) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://openrouter.ai/api/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, invalid
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.env.Vars.Get("OPENROUTER_API_KEY"))
	req.Header.Set("HTTP-Referer", "https://domdimabot.com")
	req.Header.Set("X-Title", "DomDimaBot")
	start := f.now()
	resp, err := f.env.HTTP.Do(req)
	if err != nil {
		return nil, invalid
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status == 429 {
		return nil, rateLimited
	}
	if status == 408 || status >= 500 {
		return nil, invalid
	}
	if status < 200 || status >= 300 {
		return nil, permanent(fmt.Sprintf("OpenRouter clip %s request failed (HTTP %d)", r.mode, status))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, invalid
	}
	payload, err := doc.Parse(data)
	if err != nil {
		return nil, invalid
	}
	choice := doc.Get(payload, "choices.0")
	if doc.Truthy(doc.Get(payload, "error")) || doc.Truthy(doc.Get(choice, "error")) {
		return nil, invalid
	}
	model, present := doc.Lookup(payload, "model")
	if strings.ToLower(doc.String(payload, "provider")) != r.provider || present && model != r.model {
		return nil, permanent("OpenRouter clip " + r.mode + " provider or model mismatch")
	}
	if usage := doc.Get(payload, "usage"); usage != nil {
		fields := core.Fields{"worker": "clip_recommendations", "channelId": f.channel, "recommendationID": f.id(), "model": r.model, "provider": r.provider, "elapsedMs": f.now().Sub(start).Milliseconds()}
		for src, key := range map[string]string{"cost": "costUsd", "prompt_tokens": "promptTokens", "completion_tokens": "completionTokens"} {
			if n := number(usage, src); doc.IsFinite(n) {
				fields[key] = n
			}
		}
		f.env.Log.Info("OpenRouter clip usage", fields)
	}
	if doc.String(choice, "finish_reason") != "stop" {
		return nil, invalid
	}
	content := doc.Trimmed(choice, "message.content")
	if len(content) >= 6 && strings.HasPrefix(content, "```") && strings.HasSuffix(content, "```") {
		content = content[3 : len(content)-3]
		if len(content) >= 4 && strings.EqualFold(content[:4], "json") {
			content = content[4:]
		}
		content = doc.TrimSpace(content)
	}
	return doc.Parse([]byte(content))
}

func analyze[T any](ctx context.Context, f *flow, r route, path, prompt string, parse func(any) (T, error)) (T, error) {
	var zero T
	if f.env.Vars.Get("OPENROUTER_API_KEY") == "" {
		return zero, permanent("OPENROUTER_API_KEY is required for clip recommendations")
	}
	file, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 7900000*3/4+1))
	if err != nil {
		return zero, err
	}
	body, err := requestBody(r, f.channel, prompt, raw)
	if err != nil {
		return zero, err
	}
	return checkpoint(ctx, f, r, body, parse)
}

func checkpoint[T any](ctx context.Context, f *flow, r route, body []byte, parse func(any) (T, error)) (T, error) {
	var value T
	key := fmt.Sprintf("clip-recommendations:v1:%s:%x", f.id(), sha256.Sum256(body))
	saved, err := f.cache.load(ctx, key)
	if err != nil {
		return value, err
	}
	if saved != "" {
		if err = f.active(ctx); err != nil {
			return value, err
		}
		err = json.Unmarshal([]byte(saved), &value)
		return value, err
	}
	// A single budget includes malformed output, rate limits and transport failures.
	for attempt := 0; attempt < 2; attempt++ {
		if err = f.active(ctx); err != nil {
			return value, err
		}
		data, err := f.completion(ctx, r, body)
		if err == nil {
			value, err = parse(data)
		}
		if err == nil {
			if err = f.active(ctx); err != nil {
				return value, err
			}
			encoded, err := doc.MarshalString(value)
			if err != nil {
				return value, err
			}
			return value, f.cache.save(ctx, key, encoded, 24*time.Hour)
		}
		if _, ok := err.(permanent); ok {
			return value, err
		}
		if attempt == 0 {
			delay := time.Second
			if errors.Is(err, rateLimited) {
				delay = 30 * time.Second
			}
			if err = f.env.Clock.Sleep(ctx, delay); err != nil {
				return value, err
			}
		}
	}
	return value, fmt.Errorf("OpenRouter clip %s request failed or returned invalid data after two attempts", r.mode)
}
