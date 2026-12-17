package timer

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

type testLog struct{ warns, failures int }

func (l *testLog) Info(string, core.Fields)  {}
func (l *testLog) Warn(string, core.Fields)  { l.warns++ }
func (l *testLog) Error(string, core.Fields) { l.failures++ }

type testClock struct {
	core.RealClock
	waits  []time.Duration
	onWait func(int)
}

func (c *testClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	c.onWait(len(c.waits))
	return nil
}

type redisFunc func(args []any) (any, error)

func (f redisFunc) Do(ctx context.Context, args ...any) *redis.Cmd {
	cmd := redis.NewCmd(ctx, args...)
	value, err := f(args)
	cmd.SetVal(value)
	cmd.SetErr(err)
	return cmd
}

func TestDryRunNoProviders(t *testing.T) {
	var buf bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run", "--once"}, Stdout: &buf, Vars: core.MapVars{
		"TIMER_WORKER_INTERVAL_MS": "3000", "TIMER_WORKER_LOCK_TTL_SECONDS": "garbage", "TIMER_WORKER_LOCK_RETRY_MS": "", "TIMER_WORKER_RUN_ON_START": "true", "TIMER_WORKER_LOCK_KEY": "⏱️",
	}}
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	cfg, err := doc.ParseObject(buf.Bytes())
	if err != nil || doc.Int(cfg, "intervals.INTERVAL_MS") != 60000 || doc.Int(cfg, "intervals.LOCK_TTL_SECONDS") != 900 || doc.Int(cfg, "intervals.LOCK_RETRY_MS") != 2000 || doc.String(cfg, "mode") != "once" || !doc.Bool(cfg, "flags.RUN_ON_START") || doc.String(cfg, "keys.LOCK_KEY") != "⏱️" || doc.String(cfg, "keys.timerHeartbeatUnitPattern") != "timer:channel:{channelID}:heartbeat-unit:{timerID}" {
		t.Fatal(err, buf.String())
	}
}

func TestLockContentionRetryAndLostOwnership(t *testing.T) {
	log := &testLog{}
	owner := "other"
	clock := &testClock{onWait: func(n int) {
		switch n {
		case 2:
			owner = ""
		case 4:
			owner = "successor"
		case 5:
			t.Fatal("kept ticking after losing ownership")
		}
	}}
	env := &core.Env{Vars: core.MapVars{}, Log: log, Clock: clock}
	ticks, refreshes, releases := 0, 0, 0
	w := worker{env: env, settings: readSettings(env), owner: "ours", tick: func(context.Context) error { ticks++; return errors.New("cache temporarily unavailable") }}
	w.cache = redisFunc(func(args []any) (any, error) {
		switch args[0] {
		case "SET":
			if !reflect.DeepEqual(args, []any{"SET", defaultLock, "ours", "NX", "EX", "900"}) {
				t.Fatal(args)
			}
			if owner != "" {
				return nil, redis.Nil
			}
			owner = "ours"
			return "OK", nil
		case "EVAL":
			if args[3] != defaultLock || args[4] != "ours" {
				t.Fatal(args)
			}
			switch args[1] {
			case refreshScript:
				refreshes++
				if args[5] != "900" {
					t.Fatal(args)
				}
				if owner == "ours" {
					return int64(1), nil
				}
			case releaseScript:
				releases++
				if owner == "ours" {
					owner = ""
				}
			default:
				t.Fatal(args)
			}
			return int64(0), nil
		default:
			t.Fatal(args)
			return nil, nil
		}
	})
	if err := w.schedule(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ticks != 1 || refreshes != 4 || releases != 1 || owner != "successor" || log.warns != 2 || log.failures != 2 || !reflect.DeepEqual(clock.waits, []time.Duration{10 * time.Second, 10 * time.Second, time.Minute, time.Minute}) {
		t.Fatal(ticks, refreshes, releases, owner, log, clock.waits)
	}
}

type activityRows []ast.ActivityInput

func (r *activityRows) RecordActivity(a ast.ActivityInput) { *r = append(*r, a) }

type testChat struct{ sent []string }

func (c *testChat) Send(_ context.Context, channel, text string, delivery ast.ChatDelivery) (ast.SendResult, error) {
	c.sent = append(c.sent, channel+":"+delivery.Origin+":"+text)
	if text == "blocked" {
		return ast.SendResult{Error: true, Message: "held"}, nil
	}
	return ast.SendResult{}, nil
}
func (c *testChat) ExecuteReference(_ context.Context, r ast.CommandReferenceRequest) (ast.ReferenceResult, error) {
	return ast.ReferenceResult{Message: r.CommandName}, nil
}

func TestTickIsolatesFailuresAndCountsOnlyDeliveredMessages(t *testing.T) {
	log := &testLog{}
	chat := &testChat{}
	rows := activityRows{}
	store := map[string]string{heartbeatKey("7", "old"): "2"}
	var growth []any
	runtime := tick{
		env: &core.Env{Clock: core.RealClock{}, Log: log}, activity: &rows, delivery: &ast.Delivery{Send: chat, Execute: chat},
		delivered: func(channel string, id any, at time.Time) {
			if channel != "7" || at.IsZero() {
				t.Fatal(channel, id, at)
			}
			growth = append(growth, id)
		},
		account: func(context.Context, string) (*twitch.Account, error) {
			return &twitch.Account{Name: "ÉCHO⭐", PlanTier: "pro"}, nil
		},
		render: func(_ context.Context, input string, sc ast.SpecialContext) (ast.SpecialResult, error) {
			if sc.ChannelID != "7" || sc.ScopeType != "timer" || sc.UserPlan != "pro" || *sc.UserLevel != 10 || sc.EventData["chatter_user_login"] != "écho⭐" || sc.EventData["broadcaster_user_name"] != "ÉCHO⭐" || sc.EventData["chatter_user_id"] != "7" {
				t.Fatal(sc)
			}
			switch input {
			case "fail":
				return ast.SpecialResult{}, errors.New("bad template")
			case "ref":
				return ast.SpecialResult{References: []ast.CommandReferenceRequest{{ChannelID: "7", CommandName: "🎉"}}}, nil
			}
			return ast.SpecialResult{ParsedText: input}, nil
		},
		cache: redisFunc(func(a []any) (any, error) {
			switch a[0] {
			case "SMEMBERS":
				if a[1] != "timer:active" {
					t.Fatal(a)
				}
				return []any{"7"}, nil
			case "HGETALL":
				if a[1] != "timer:channel:7:timers" {
					t.Fatal(a)
				}
				return []any{
					"broken", "{",
					"inactive", `{"_id":"off","active":false}`,
					"legacy", `{"_id":"old","frequency":3,"active":true}`,
					"2", `{"_id":2,"frequency":1,"frequencyUnit":"minutes","active":true,"message":"blocked"}`,
					"1", `{"_id":1,"frequency":1,"frequencyUnit":"minutes","active":true,"message":"　你好🍵 ","name":"週末"}`,
					"failure", `{"_id":"fail","frequency":1,"frequencyUnit":"minutes","active":true,"message":"fail"}`,
					"blank", `{"_id":"blank","frequency":1,"frequencyUnit":"minutes","active":true,"message":"  "}`,
					"reference", `{"_id":"ref","frequency":1,"frequencyUnit":"minutes","active":true,"message":"ref"}`,
				}, nil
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
	if err := runtime.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(growth, []any{"1", "ref"}) || !reflect.DeepEqual(chat.sent, []string{"7:timer:你好🍵", "7:timer:blocked", "7:command:🎉"}) {
		t.Fatal(growth, chat.sent)
	}
	if len(rows) != 5 || rows[0].Name != "週末" || rows[0].Data["trigger"] != "timer" || rows[1].Reason != "send_failed" || rows[1].Data["error"] != "held" || rows[2].Reason != "error" || rows[3].Outcome != "ok" || log.failures != 2 {
		t.Fatal(rows, log)
	}
	if len(store) != 12 || store[heartbeatKey("7", "old")] != "11" {
		t.Fatal(store)
	}
	for _, id := range []string{"1", "2", "fail", "blank", "ref"} {
		if store[heartbeatKey("7", id)] != "0" || store[heartbeatUnitKey("7", id)] != "minutes" {
			t.Fatal(id, store)
		}
	}
}

type recoveryClock struct {
	core.RealClock
	now   time.Time
	waits []time.Duration
}

func (c *recoveryClock) Now() time.Time { return c.now }
func (c *recoveryClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	return nil
}

func TestRecoveryKeepsIntervalWithoutOverlappingSlowPass(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := &recoveryClock{now: time.Unix(1000, 0)}
	calls := 0
	stop := startRecovery(ctx, clock, func(context.Context) {
		calls++
		if calls == 1 {
			clock.now = clock.now.Add(3500 * time.Millisecond)
		} else {
			cancel()
		}
	})
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		stop()
		t.Fatal("recovery did not run")
	}
	stop()
	if calls != 2 || !reflect.DeepEqual(clock.waits, []time.Duration{2 * time.Second, 500 * time.Millisecond}) {
		t.Fatal(calls, clock.waits)
	}
}
