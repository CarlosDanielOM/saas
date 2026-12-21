package commandai

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/billing"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type cacheHook func(redis.Cmder)

func (h cacheHook) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("network forbidden") }
}
func (h cacheHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error { h(cmd); return cmd.Err() }
}
func (h cacheHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

type offlineCache struct{ client *redis.Client }

func (c offlineCache) Client(context.Context, string) (*redis.Client, error) { return c.client, nil }

type exhausted struct{ accounting }

func (e *exhausted) Exhausted(context.Context, string) (bool, error) { return true, nil }

type growthEvents struct {
	requested, answered string
	tokens, credits     int64
}

func (g *growthEvents) RecordAIRequested(_, id string) { g.requested = id }
func (g *growthEvents) RecordAIAnswered(_, id string, tokens, credits int64) {
	g.answered = id
	g.tokens = tokens
	g.credits = credits
}

func TestCommandContextWithDisabledChatAndExhaustedCredits(t *testing.T) {
	cache := redis.NewClient(&redis.Options{Addr: "offline.invalid:1", MaxRetries: -1})
	t.Cleanup(func() { _ = cache.Close() })
	var stored bool
	var counters, bannerReads int
	cache.AddHook(cacheHook(func(cmd redis.Cmder) {
		key := cmd.Args()[1].(string)
		switch cmd.Name() {
		case "get":
			switch key {
			case "twitch:owner:chatbot:personality":
				cmd.(*redis.StringCmd).SetVal(`{"enabled":false,"personality":"Friendly 猫","rules":["<play>"],"knownUsers":[{"username":"guest","description":"hi"}]}`)
			case "site:analytics:live:channels":
				cmd.(*redis.StringCmd).SetVal("[]")
			case "twitch:owner:brand-banner:verified":
				// The logo banner is verified: read once when the turn starts.
				bannerReads++
				cmd.(*redis.StringCmd).SetVal(`{"since":1,"sceneId":"s","design":"01"}`)
			default:
				t.Fatalf("unexpected key %s", key)
			}
		case "hincrby":
			if key == "owner:chatbot:usage" {
				counters++
			}
		case "expire":
		case "set":
			stored = key == "owner:chatbot:response:last"
		default:
			t.Fatal(cmd.Name())
		}
	}))
	g := &growthEvents{}
	tr := fixture(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/embeddings" {
			return response(403, "{}")
		}
		var body bson.M
		if json.NewDecoder(req.Body).Decode(&body) != nil || body["model"] != exhaustedModel || g.requested != doc.String(body, "trace.trace_id") || g.requested == "" {
			t.Fatal("model or trace")
		}
		if len(doc.Array(body, "messages")) != 3 || !strings.Contains(doc.String(body, "messages.0.content"), "Friendly 猫") || strings.Contains(doc.String(body, "messages.0.content"), "<play>") || !strings.Contains(doc.String(body, "messages.1.content"), "guest") || !strings.Contains(doc.String(body, "messages.1.content"), "Kappa") || !strings.Contains(doc.String(body, "messages.2.content"), "🎲") {
			t.Fatal("command context")
		}
		return response(200, `{"choices":[{"message":{"content":"hi 🎲"}}],"usage":{"total_tokens":12,"cost_details":{"upstream_inference_prompt_cost":0.0001}}}`)
	})
	tr.Env.Redis = offlineCache{cache}
	ledger := &exhausted{}
	tr.Billing = ledger
	tr.Growth = g
	tr.Prompt = "roll 🎲"
	tr.Emotes = func() []string { return []string{"Kappa"} }
	got := tr.Request.Execute(context.Background())
	if got != "hi 🎲" || !stored || counters != 3 || g.requested != g.answered || g.tokens != 12 || g.credits != 10 {
		t.Fatal(got, stored, counters, g)
	}
	// Growth keeps the list price; the charge carries the turn's eligibility.
	if bannerReads != 1 || len(ledger.charges) != 1 || ledger.charges[0].Discount != billing.ApplyDiscount(true) {
		t.Fatal("logo banner discount", bannerReads, ledger.charges)
	}
}
