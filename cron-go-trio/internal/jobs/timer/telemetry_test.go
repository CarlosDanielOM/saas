package timer

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestTimerTickTelemetryIdleAndFired(t *testing.T) {
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = core.RealClock{}
	env.Log = &testLog{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("timer", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	chat := &testChat{}
	rows := activityRows{}
	store := map[string]string{}
	runtime := tick{
		env:       env,
		activity:  &rows,
		delivery:  &ast.Delivery{Send: chat, Execute: chat},
		delivered: func(string, any, time.Time) {},
		account: func(context.Context, string) (*twitch.Account, error) {
			return &twitch.Account{Name: "streamer", PlanTier: "pro"}, nil
		},
		render: func(_ context.Context, input string, _ ast.SpecialContext) (ast.SpecialResult, error) {
			return ast.SpecialResult{ParsedText: input}, nil
		},
		cache: redisFunc(func(a []any) (any, error) {
			switch a[0] {
			case "SMEMBERS":
				return []any{"7"}, nil
			case "HGETALL":
				return []any{"1", `{"_id":"t1","frequency":2,"frequencyUnit":"minutes","active":true,"message":"hello","name":"greet"}`}, nil
			case "GET":
				v, ok := store[a[1].(string)]
				if !ok {
					return nil, redis.Nil
				}
				return v, nil
			case "SET":
				store[a[1].(string)] = a[2].(string)
				return "OK", nil
			default:
				t.Fatal(a)
				return nil, nil
			}
		}),
	}

	// 1. First tick increments heartbeat 0->1 (< 2): idle_ms, no item_ms.
	if err := runtime.run(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 2. Second tick increments heartbeat 1->2 (>= 2): fires timer -> pass_ms ok, items=1, item_ms ok.
	if err := runtime.run(t.Context()); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("timer.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
}
