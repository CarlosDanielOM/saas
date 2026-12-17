package functions

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

type twitchCacheFixture struct{ client *redis.Client }

func (f twitchCacheFixture) Client(context.Context, string) (*redis.Client, error) {
	return f.client, nil
}

type twitchOffline func(redis.Cmder)

func (h twitchOffline) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("test attempted Redis connection") }
}
func (h twitchOffline) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, c redis.Cmder) error { h(c); return c.Err() }
}
func (h twitchOffline) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

type twitchMockHTTP func(*http.Request) (*http.Response, error)

func (h twitchMockHTTP) Do(r *http.Request) (*http.Response, error) { return h(r) }

func TestTwitchTargetLookupAndOverlayQueueOffline(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "offline.invalid:1", MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	var stored, published string
	var marked bool
	client.AddHook(twitchOffline(func(cmd redis.Cmder) {
		a := cmd.Args()
		k := a[1].(string)
		switch cmd.Name() {
		case "get":
			switch k {
			case "app:twitch:token":
				cmd.(*redis.StringCmd).SetVal("fake")
			case "channel:data:target", "twitch:target:clips":
				cmd.SetErr(redis.Nil)
			default:
				t.Fatal(k)
			}
		case "set":
			if k == "twitch:owner:clips:queue:data:000000" {
				stored = string(a[2].([]byte))
			}
		case "smembers":
			cmd.(*redis.StringSliceCmd).SetVal([]string{"seen"})
		case "exists":
			if k == "twitch:owner:clips:connected" {
				cmd.(*redis.IntCmd).SetVal(1)
			}
		case "sadd":
			marked = k == "twitch:target:clips:shown" && a[2] == "new"
		case "expire", "zcard", "zadd":
		case "publish":
			if k == "twitch:owner:clip:request" {
				published = string(a[2].([]byte))
			}
		default:
			t.Fatalf("unexpected Redis command %s", cmd.Name())
		}
	}))
	calls := map[string]int{}
	env := &core.Env{Clock: core.RealClock{}, Vars: core.MapVars{"CLIENT_ID": "offline"}, Redis: twitchCacheFixture{client}}
	env.HTTP = twitchMockHTTP(func(req *http.Request) (*http.Response, error) {
		path := req.URL.Path
		calls[path]++
		if req.Method != "GET" || req.Header.Get("Authorization") != "Bearer fake" {
			t.Fatal(path)
		}
		status, body := 200, ""
		switch path {
		case "/helix/users":
			if req.URL.Query().Get("login") != "test_user" {
				t.Fatal(req.URL.Query())
			}
			body = `{"data":[{"id":"target","login":"test_user","display_name":"星"}]}`
		case "/helix/channels":
			body = `{"data":[{"title":"星 🎲","game_name":"三国志","broadcaster_login":"test_user"}]}`
		case "/helix/clips":
			body = `{"data":[{"id":"seen","duration":5,"url":"old"},{"id":"new","duration":7,"url":"fresh","game_id":"1"}]}`
		case "/helix/chat/color":
			body = `{"data":[{"color":"#CCCCCC"}]}`
		case "/helix/games", "/helix/streams":
			status, body = 503, `{"error":"Service unavailable","message":"try later"}`
		default:
			t.Fatal(path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	d := Deps{Env: env, Twitch: twitch.New(env), Rand: func(int) int { return 0 }}
	reg := ast.NewRegistry()
	if err := registerTwitch(reg, d); err != nil {
		t.Fatal(err)
	}
	if err := registerClip(reg, d); err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "owner"
	for _, tc := range []struct {
		name, arg string
		want      any
	}{
		{"twitch.live", "", false}, {"twitch.game", "@bad/target", ""}, {"twitch.game", " @Test_User ", "三国志"}, {"twitch.login", "test_user", "test_user"}, {"show.clip", "@test_user", ""},
	} {
		entry, _ := reg.Lookup(tc.name)
		value, err := entry.Handler(&ast.Call{Ctx: context.Background(), Name: tc.name, Exec: ec, Args: []any{tc.arg}})
		if err != nil || value != tc.want {
			t.Fatal(tc.name, value, err)
		}
	}
	if calls["/helix/users"] != 1 || calls["/helix/channels"] != 1 || calls["/helix/streams"] != 1 || !marked || published != stored || !strings.Contains(stored, "Unknown Game") || !strings.Contains(stored, "fresh") || !strings.Contains(stored, "星 🎲") {
		t.Fatal(calls, marked, stored, published)
	}
}
