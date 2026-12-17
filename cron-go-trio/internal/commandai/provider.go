package commandai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func (t *turn) request(method, endpoint string, headers http.Header, body any, timeout time.Duration, retries int) (bson.M, int) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = doc.Marshal(body)
		if err != nil {
			return nil, 0
		}
	}
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			delay := []time.Duration{time.Second, 3 * time.Second, 5 * time.Second}[min(attempt-1, 2)]
			if t.Env.Clock.Sleep(t.ctx, delay) != nil {
				return nil, 0
			}
		}
		ctx, cancel := context.WithTimeout(t.ctx, timeout)
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			return nil, 0
		}
		req.Header = headers.Clone()
		resp, err := t.Env.HTTP.Do(req)
		if err != nil {
			cancel()
			if t.ctx.Err() != nil {
				return nil, 0
			}
			continue
		}
		status := resp.StatusCode
		if attempt < retries && (status == 429 || status == 500 || status == 502 || status == 503 || status == 504) {
			resp.Body.Close()
			cancel()
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		cancel()
		var out bson.M
		if err != nil || json.Unmarshal(raw, &out) != nil {
			return nil, status
		}
		return out, status
	}
	return nil, 0
}

func (t *turn) provider(messages []bson.M, tools []any) (bson.M, string) {
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("Authorization", "Bearer "+t.Env.Vars.Get("OPENROUTER_API_KEY"))
	headers.Set("HTTP-Referer", "https://domdimabot.com")
	headers.Set("X-OpenRouter-Title", "DomDimaBot")
	headers.Set("X-OpenRouter-Description", "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.")
	headers.Set("X-Trace-ID", t.trace)
	headers.Set("X-OpenRouter-Categories", "general-chat, roleplay")
	body := bson.M{"model": t.model, "messages": messages, "tools": tools, "max_tokens": 25000, "user": t.id, "usage": bson.M{"include": true}, "session_id": t.session, "trace": bson.M{"trace_id": t.trace}}
	data, status := t.request("POST", "https://openrouter.ai/api/v1/chat/completions", headers, body, 30*time.Second, 3)
	if status != 0 && (status < 200 || status >= 300) {
		return nil, fmt.Sprintf("OpenRouter API error: %d %s", status, http.StatusText(status))
	}
	if data == nil {
		return nil, connectionError
	}
	if doc.Truthy(data["error"]) {
		msg, ok := data["message"].(string)
		if nested := doc.Map(data, "error"); nested != nil {
			msg, ok = nested["message"].(string)
		}
		if !ok {
			return nil, "Unknown error"
		}
		if msg == "" {
			if t.calls >= 5 {
				return nil, "AI error after tool execution"
			}
			return nil, "API error occurred"
		}
		return nil, msg
	}
	return data, ""
}
