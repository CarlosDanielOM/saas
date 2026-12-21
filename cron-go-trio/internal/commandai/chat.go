// Package commandai implements the command invocation of the chat harness.
// A command supplies a display name and permission level, never a verified
// chatter ID, badge list or chat thread.
package commandai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/growth"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type Growth interface {
	RecordAIRequested(channel, requestID string)
	RecordAIAnswered(channel, requestID string, tokens, credits int64)
}

type Billing interface {
	Exhausted(context.Context, string) (bool, error)
	Ingest(context.Context, billing.Usage) (billing.Result, error)
}

type Request struct {
	Env              *core.Env
	Engine           *ast.Engine
	Delivery         *ast.Delivery
	Billing          Billing
	Growth           Growth
	Account          *twitch.Account
	Prompt, Username string
	Level            int
	Emotes           func() []string
}

type turn struct {
	Request
	cache                     *redis.Client
	ctx                       context.Context
	id, model, trace, session string
	personality               bson.M
	tally                     growth.AITally
	calls, attempts           int
	// brandBanner is the logo banner discount, read once when the turn
	// starts and carried to every billed round.
	brandBanner bool
}

const connectionError = "[AI: Connection error]"
const defaultModel = "deepseek/deepseek-v4.1-flash"
const exhaustedModel = "meta/muse-spark-1.3-contributor"

func traceID(now time.Time) string {
	random := doc.NewUUID()
	stamp := fmt.Sprintf("%012x", now.UnixMilli())
	return stamp[:8] + "-" + stamp[8:] + "-7" + random[15:]
}

type running struct{}

func (r Request) Execute(ctx context.Context) string {
	if doc.TrimSpace(r.Prompt) == "" {
		return "[AI: No prompt provided]"
	}
	if r.Account == nil || r.Account.ID == "" {
		return "[AI: Channel context unavailable]"
	}
	if ctx.Value(running{}) != nil {
		return "[AI: Service error]"
	}
	ctx = context.WithValue(ctx, running{}, true)
	cache, err := r.Env.Redis.Client(ctx, "Messages")
	if err != nil {
		return connectionError
	}
	t := &turn{Request: r, ctx: ctx, id: r.Account.ID, cache: cache, model: defaultModel}
	t.brandBanner = billing.BrandBannerEligible(ctx, cache, t.id)
	exhausted, err := r.Billing.Exhausted(ctx, t.id)
	if err != nil {
		return connectionError
	}
	if exhausted {
		t.model = exhaustedModel
	}
	t.personality, err = t.loadPersonality()
	if err != nil {
		return connectionError
	}
	t.session = traceID(r.Env.Clock.Now())
	t.trace = traceID(r.Env.Clock.Now())
	messages := t.messages()
	if r.Growth != nil {
		r.Growth.RecordAIRequested(t.id, t.trace)
	}
	return t.loop(messages)
}

var escapeOutput = strings.NewReplacer("$", "\\$", "%", "\\%", "*", "\\*")

func (t *turn) loop(messages []bson.M) string {
	var spec struct{ Tools []any }
	if json.Unmarshal(toolsJSON, &spec) != nil || len(spec.Tools) == 0 {
		return connectionError
	}
	tools := spec.Tools
	for {
		final := t.calls >= 5
		if final {
			tools = []any{}
		}
		data, problem := t.provider(messages, tools)
		if problem != "" {
			return problem
		}
		assistant := doc.Map(data, "choices.0.message")
		content := doc.String(assistant, "content")
		calls := doc.Array(assistant, "tool_calls")
		if final {
			content = stripMarkup(content)
			calls = nil
		} else if len(calls) == 0 && strings.Contains(content, marker) {
			calls = recoverCalls(content, t.Env.Clock.Now().UnixMilli())
			content = stripMarkup(content)
			assistant["content"] = content
			if len(calls) > 0 {
				assistant["tool_calls"] = calls
				if content == "" {
					delete(assistant, "content")
				}
			}
		}
		usage := doc.Map(data, "usage")
		if usage != nil {
			t.track(usage, len(calls) > 0)
		}
		if len(calls) == 0 {
			if !final && t.cache != nil {
				last := bson.M{"messageData": bson.M{"content": content}, "model": t.model, "timestamp": doc.ISOTime(t.Env.Clock.Now())}
				if usage != nil {
					last["usageData"] = usage
				}
				raw, _ := doc.Marshal(last)
				if t.cache.Set(t.ctx, t.id+":chatbot:response:last", raw, 7*24*time.Hour).Err() != nil {
					return connectionError
				}
			}
			if t.Growth != nil {
				t.Growth.RecordAIAnswered(t.id, t.trace, t.tally.Tokens, t.tally.Credits)
			}
			return escapeOutput.Replace(content)
		}
		// Decode the entire batch before executing any action.
		args := make([]bson.M, len(calls))
		for i, call := range calls {
			if json.Unmarshal([]byte(doc.String(call, "function.arguments")), &args[i]) != nil {
				return connectionError
			}
		}
		messages = append(messages, assistant)
		for i, call := range calls {
			t.calls++
			if t.calls >= 5 {
				break
			}
			result := t.tool(doc.String(call, "function.name"), args[i])
			text, _ := doc.MarshalString(result)
			messages = append(messages, bson.M{"role": "tool", "tool_call_id": doc.String(call, "id"), "content": text})
		}
	}
}

func (t *turn) track(usage bson.M, tools bool) {
	customer := t.Account.PolarCustomerID
	t.tally.Add(usage, customer != "")
	if t.cache != nil {
		k := t.id + ":chatbot:usage"
		now := t.Env.Clock.Now()
		ttl := max(3600, (30-now.Day())*86400-now.Hour()*3600-now.Minute()*60-now.Second()-now.Nanosecond()/1000000)
		for _, field := range []string{"total_tokens", "prompt_tokens", "completion_tokens"} {
			t.cache.HIncrBy(t.ctx, k, field, doc.Int(usage, field))
		}
		t.cache.Expire(t.ctx, k, time.Duration(ttl)*time.Second)
	}
	if customer == "" {
		return
	}
	reason := "harness_end"
	if tools {
		reason = "harness_tools"
	}
	// bb6f4075 passes the upstream breakdown to billing and the independently
	// reported cost to the receipt. Each round is a distinct batch entry.
	cost := doc.Float(usage, "cost_details.upstream_inference_prompt_cost") + doc.Float(usage, "cost_details.upstream_inference_completions_cost")
	receipt := map[string]any{"actor": map[string]any{"name": t.Username, "id": nil, "login": nil}}
	if actual := billing.ProviderReportedCostUSD(usage); actual != nil {
		receipt["costUsd"] = *actual
	}
	_, err := t.Billing.Ingest(t.ctx, billing.Usage{
		CustomerID: customer, ChannelID: t.id, Reason: reason, Mode: "batch", Cost: cost,
		Discount: billing.ApplyDiscount(t.brandBanner),
		LLM:      &billing.LLM{Model: t.model, TotalTokens: int(doc.Int(usage, "total_tokens")), PromptTokens: int(doc.Int(usage, "prompt_tokens")), CompletionTokens: int(doc.Int(usage, "completion_tokens"))},
		Usage:    map[string]any{"requestId": t.trace, "parentRequestId": t.session, "source": "chat", "provider": "openrouter", "resourceType": "llm_generation", "receipt": receipt},
	})
	if err != nil && t.Env.Log != nil {
		t.Env.Log.Warn("AI usage recording unavailable", nil)
	}
}

const marker = "<｜DSML｜tool_calls>"

var stray = regexp.MustCompile(`</?｜DSML｜[^>]*>?`)
var invokes = regexp.MustCompile(`(?s)<｜DSML｜invoke name="([^"]+)"\s*>(.*?)(?:</｜DSML｜invoke>|$)`)
var parameters = regexp.MustCompile(`(?s)<｜DSML｜parameter name="([^"]+)" string="(true|false)"\s*>(.*?)(?:</｜DSML｜parameter>|$)`)

func stripMarkup(s string) string {
	prefix, _, _ := strings.Cut(s, marker)
	return doc.TrimSpace(stray.ReplaceAllString(prefix, ""))
}
func recoverCalls(content string, now int64) []any {
	var calls []any
	for i, m := range invokes.FindAllStringSubmatch(content, -1) {
		args := bson.M{}
		for _, p := range parameters.FindAllStringSubmatch(m[2], -1) {
			v := doc.TrimSpace(p[3])
			args[p[1]] = v
			if p[2] != "true" {
				if v == "true" || v == "false" {
					args[p[1]] = v == "true"
				} else if n := doc.StringToNumber(v); v != "" && !math.IsNaN(n) {
					args[p[1]] = n
				}
			}
		}
		raw, _ := doc.MarshalString(args)
		calls = append(calls, bson.M{"id": fmt.Sprintf("dsml_%d_%d", now, i), "type": "function", "function": bson.M{"name": m[1], "arguments": raw}})
	}
	return calls
}
