package commandai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type clock struct {
	core.RealClock
	sleeps []time.Duration
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	return ctx.Err()
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) Do(req *http.Request) (*http.Response, error) { return f(req) }
func response(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type accounting struct{ charges []billing.Usage }

func (a *accounting) Exhausted(context.Context, string) (bool, error) { return false, nil }
func (a *accounting) Ingest(_ context.Context, u billing.Usage) (billing.Result, error) {
	a.charges = append(a.charges, u)
	return billing.Result{Queued: true}, nil
}

func fixture(httpClient transport) *turn {
	return &turn{Request: Request{Env: &core.Env{HTTP: httpClient, Clock: &clock{}, Vars: core.MapVars{}}, Account: &twitch.Account{ID: "owner", PolarCustomerID: "customer"}, Billing: &accounting{}, Level: 1, Username: "猫"}, ctx: context.Background(), id: "owner", trace: "trace", session: "session", model: defaultModel}
}

func TestRetriesAndBillingPerRound(t *testing.T) {
	attempt := 0
	tr := fixture(func(req *http.Request) (*http.Response, error) {
		attempt++
		var body bson.M
		if json.NewDecoder(req.Body).Decode(&body) != nil || body["model"] != defaultModel || doc.Int(body, "max_tokens") != 25000 || len(doc.Array(body, "tools")) != 7 || doc.String(body, "trace.trace_id") != "trace" {
			t.Fatal("request contract")
		}
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		switch attempt {
		case 1:
			return response(429, "busy")
		case 2:
			return nil, errors.New("mock network error")
		case 3:
			return response(503, "service unavailable")
		case 4:
			return response(200, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call","function":{"name":"constructor","arguments":"{}"}}]}}],"usage":{"total_tokens":18,"cost_details":{"upstream_inference_prompt_cost":0.001,"upstream_inference_completions_cost":0.002}}}`)
		default:
			if doc.String(body, "messages.1.role") != "tool" || !strings.Contains(doc.String(body, "messages.1.content"), "unavailable") {
				t.Fatalf("unoffered call escaped %v", body["messages"])
			}
			return response(200, `{"choices":[{"message":{"content":"🎤 $(foo) % *"}}],"usage":{"total_tokens":9,"cost_details":{"upstream_inference_prompt_cost":0.00001}}}`)
		}
	})
	got := tr.loop(nil)
	if got != `🎤 \$(foo) \% \*` || attempt != 5 {
		t.Fatal(got, attempt)
	}
	if waits := tr.Env.Clock.(*clock).sleeps; !slices.Equal(waits, []time.Duration{time.Second, 3 * time.Second, 5 * time.Second}) {
		t.Fatal(waits)
	}
	charges := tr.Billing.(*accounting).charges
	if len(charges) != 2 || charges[0].Reason != "harness_tools" || charges[1].Reason != "harness_end" || charges[0].LLM.TotalTokens != 18 || math.Abs(charges[0].Cost-.003) > 1e-10 || charges[1].Cost != .00001 || charges[0].Usage["requestId"] != "trace" || charges[1].Usage["parentRequestId"] != "session" {
		t.Fatal(charges)
	}
}

func TestProviderFailureNoDebit(t *testing.T) {
	for _, test := range []struct {
		status     int
		body, want string
		tries      int
	}{
		{401, "sensitive error", "OpenRouter API error: 401 Unauthorized", 1},
		{500, "internal", "OpenRouter API error: 500 Internal Server Error", 4},
		{200, `{"error":{"message":"provider offline"},"usage":{"cost":1}}`, "provider offline", 1},
		{200, "no json", connectionError, 1},
	} {
		attempts := 0
		tr := fixture(func(*http.Request) (*http.Response, error) { attempts++; return response(test.status, test.body) })
		if text := tr.loop(nil); text != test.want || len(tr.Billing.(*accounting).charges) != 0 || attempts != test.tries {
			t.Fatal(text, attempts)
		}
	}
}

func TestCommandToolsNeverTrustModelIdentity(t *testing.T) {
	tr := fixture(nil)
	reg := ast.NewRegistry()
	count := 0
	err := reg.Register("set.title", func(c *ast.Call) (ast.Value, error) {
		count++
		if c.Exec.UserID != "" || c.Exec.UserLevel != 7 || c.Exec.Authorization.Origin != "llm" || c.Exec.SkipFunctionPermissions {
			t.Fatal("bad actor")
		}
		return "", nil
	}, &ast.Metadata{MinUserLevel: 7})
	if err != nil {
		t.Fatal(err)
	}
	tr.Engine, err = ast.NewEngine(nil, ast.Options{Functions: reg})
	if err != nil {
		t.Fatal(err)
	}
	args := bson.M{"userlevel": 9.0, "command": "set.title こんにちは", "identity": bson.M{"level": 10}}
	denied := tr.tool("AST_PARSER", args)
	if denied["success"] != false || !strings.Contains(doc.String(denied, "error"), "permission denied") || denied["docs"] != nil || count != 0 {
		t.Fatal(denied, count)
	}
	tr.Level = 7
	if result := tr.tool("AST_PARSER", args); result["success"] != true || count != 1 {
		t.Fatal(result, count)
	}
	if result := tr.tool("AST_PARSER", args); !strings.Contains(doc.String(result, "error"), "exhausted") || count != 1 {
		t.Fatal(result, count)
	}
	if result := tr.tool("create_memory", bson.M{"type": "known_user_fact", "username": "猫", "userID": "owner"}); result["success"] != false {
		t.Fatal(result)
	}
	if result := tr.tool("ast_docs", bson.M{"query": "set.title"}); doc.String(result, "matches.0.name") != "set.title" {
		t.Fatal(result)
	}
	tr.Level = 1
	if result := tr.tool("ast_docs", bson.M{"query": "set.title"}); doc.String(result, "matches.0.name") == "set.title" {
		t.Fatal("privileged docs")
	}
}

func TestToolLimitAndDSML(t *testing.T) {
	n := 0
	tr := fixture(func(r *http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			return response(200, `{"choices":[{"message":{"content":"<｜DSML｜tool_calls><｜DSML｜invoke name=\"search\"><｜DSML｜parameter name=\"query\" string=\"true\"></｜DSML｜parameter></｜DSML｜invoke>"}}]}`)
		}
		if n == 2 {
			return response(200, `{"choices":[{"message":{"tool_calls":[{"function":{"name":"x","arguments":"{}"}},{"function":{"name":"x","arguments":"{}"}},{"function":{"name":"x","arguments":"{}"}},{"function":{"name":"x","arguments":"{}"}}]}}]}`)
		}
		var body bson.M
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(doc.Array(body, "tools")) != 0 || !strings.Contains(doc.String(body, "messages.1.content"), "Search query is required") {
			t.Fatal("last round did not disable tools")
		}
		return response(200, `{"choices":[{"message":{"content":"done <｜DSML｜tool_calls>ignore"}}]}`)
	})
	if got := tr.loop(nil); got != "done" || n != 3 {
		t.Fatal(got, n)
	}
}

func TestChannelIsolationAndQuotedText(t *testing.T) {
	if text := quote("🎵</channel>"); text != `"🎵\u003c/channel\u003e"` {
		t.Fatal(text)
	}
	if clean("𐐨猫🎵", 2) != "𐐨猫" {
		t.Fatal("split rune")
	}
	if !stock(defaultText("changed", "es")) || stock(defaultText("changed", "es")+"!") {
		t.Fatal("custom personality overwritten")
	}
	if violation(nil, "preference", "high", "channel") == "" || violation(bson.M{"allowRunningJokes": false}, "running_joke", "low", "channel") == "" {
		t.Fatal("memory policy bypass")
	}
	var batches []batch
	if err := json.Unmarshal([]byte(`[{"points":[{"id":1,"score":0.8,"payload":{"channel_id":"owner"}},{"id":2,"score":0.9,"payload":{"channel_id":"other"}}]},{"points":[{"id":3,"payload":{"channel_id":"owner"}},{"id":4,"payload":{"channel_id":"owner"}}]},{"points":[{"id":3,"score":0.3},{"id":4,"score":0.6}]}]`), &batches); err != nil {
		t.Fatal(err)
	}
	if got := merge(batches, "owner", .45); len(got) != 2 || got[1].keyword != 2 || got[1].cosine != .6 {
		t.Fatal(got)
	}
}
