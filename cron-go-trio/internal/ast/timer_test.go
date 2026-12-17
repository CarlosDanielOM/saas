package ast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func timerContext() *ExecutionContext {
	ec := NewExecutionContext()
	ec.BroadcasterID, ec.UserID = "test", "viewer"
	return ec
}

func TestTimerDefersBodyAndKeepsPermissionGate(t *testing.T) {
	reg := testRegistry(t)
	effects := 0
	_ = reg.Register("timer.testaction", func(*Call) (Value, error) { effects++; return "", nil }, nil)
	_ = reg.Register("timer.restricted", func(*Call) (Value, error) {
		return nil, errors.New("permission bypass")
	}, &Metadata{MinUserLevel: 7})
	te := newTestEngine(t, Options{Functions: reg})

	ec := timerContext()
	if got := te.run(t, `$(timer 300 5 minutes over $(timer.testaction))`, ec); got != "" {
		t.Errorf("immediate text = %q", got)
	}
	if effects != 0 || len(te.timers.bodies) != 1 || te.timers.seconds[0] != 300 {
		t.Fatalf("effects %d scheduled %v", effects, te.timers.seconds)
	}
	res, err := te.Evaluate(context.Background(), te.timers.bodies[0], ec)
	if err != nil || JSString(res.Value) != "5 minutes over" || effects != 1 {
		t.Errorf("body = %v, %v, effects %d", res.Value, err, effects)
	}

	ec.Variables["seconds"] = "90"
	te.run(t, `$(timer %(seconds) "Time is up!")`, ec)
	if te.timers.seconds[1] != 90 {
		t.Errorf("computed duration = %v", te.timers.seconds[1])
	}

	te.run(t, `$(timer 300 $(timer.restricted))`, ec)
	res, err = te.Evaluate(context.Background(), te.timers.bodies[2], ec)
	if err != nil || !strings.Contains(JSString(res.Value), "permission denied") {
		t.Errorf("restricted body = %v, %v", res.Value, err)
	}
}

func TestTimerValidation(t *testing.T) {
	te := newTestEngine(t, Options{})
	for _, src := range []string{`$(timer)`, `$(timer 300)`, `$(timer -1 $(say x))`, `$(timer 0 $(say x))`,
		`$(timer nope $(say x))`, fmt.Sprintf(`$(timer %d $(say x))`, MaxTimerSeconds+1), `$(timer Infinity hi)`} {
		if got := te.run(t, src, timerContext()); !strings.HasPrefix(got, "timer:") {
			t.Errorf("%s = %q", src, got)
		}
	}
	for name, mutate := range map[string]func(*ExecutionContext){
		"depth":    func(ec *ExecutionContext) { ec.TimerDepth = MaxTimerDepth },
		"channel":  func(ec *ExecutionContext) { ec.BroadcasterID = "" },
		"platform": func(ec *ExecutionContext) { ec.Platform = "youtube" },
	} {
		ec := timerContext()
		mutate(ec)
		if got := te.run(t, `$(timer 300 $(say x))`, ec); !strings.HasPrefix(got, "timer:") {
			t.Errorf("%s = %q", name, got)
		}
	}
	if len(te.timers.bodies) != 0 {
		t.Errorf("invalid timers scheduled: %d", len(te.timers.bodies))
	}
	if got := te.run(t, fmt.Sprintf(`$(timer %d ok)`, MaxTimerSeconds), timerContext()); got != "" {
		t.Errorf("max duration = %q", got)
	}
	te.timers.err = ErrTimerLimit
	if got := te.run(t, `$(timer 10 later)`, timerContext()); got != "timer: could not schedule timer" {
		t.Errorf("limit = %q", got)
	}
	if !te.log.has("AST timer scheduling failed") {
		t.Error("scheduling failure must be logged")
	}
}

func TestTimerSnapshotJSON(t *testing.T) {
	ec := timerContext()
	ec.Authorization = &Authorization{Origin: "llm", AuditOrigin: "oauth_desktop", Identity: &AuthorizationIdentity{Level: 1, Tags: []string{"subscriber"}, UserID: "0012", Login: "Real_User"}}
	ec.Variables["name"] = "Original"
	ec.LoopVars["i"] = "3"
	snapshot := SnapshotTimerContext(ec)
	ec.Authorization.Identity.UserID = "42"
	ec.Authorization.Identity.Login = "changed"
	ec.Authorization.Identity.Tags[0] = "broadcaster"
	raw, err := marshalNoEscape(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ec.Variables["name"] = "Changed"
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	checks := map[string]any{
		"variables":                  []any{[]any{"name", "Original"}},
		"loopVars":                   []any{[]any{"i", "3"}},
		"enforceFunctionPermissions": true,
		"timerDepth":                 float64(1),
		"authorization": map[string]any{"origin": "llm", "auditOrigin": "oauth_desktop", "identity": map[string]any{
			"level": float64(1), "tags": []any{"subscriber"}, "userId": "0012", "login": "Real_User"}},
		"commandRefBudget": map[string]any{"remaining": float64(DefaultReferenceBudget)},
	}
	for key, want := range checks {
		if !reflect.DeepEqual(saved[key], want) {
			t.Errorf("%s = %#v, want %#v", key, saved[key], want)
		}
	}
	if _, ok := saved["argument"]; ok {
		t.Error("empty argument must be absent")
	}

	var back TimerContext
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	base := NewExecutionContext()
	base.UserPlan = PlanPro
	base.Argument = "kept"
	restored := RestoreTimerContext(base, back)
	if restored.UserPlan != PlanPro || restored.Argument != "kept" || restored.Variables["name"] != "Original" ||
		restored.LoopVars["i"] != "3" || restored.TimerDepth != 1 || restored.SkipFunctionPermissions ||
		restored.Authorization.Identity.Tags[0] != "subscriber" || restored.Effect != nil {
		t.Errorf("restored = %+v", restored)
	}
	if id := ResolveReferenceAuthorization(restored).Identity; !reflect.DeepEqual(id, NewIdentity(1, nil, "0012", "real_user")) {
		t.Errorf("restored caller = %+v", id)
	}
}

// fakeTimerRedis keeps jobs in memory and answers the two scripts.
type fakeTimerRedis struct {
	jobs     map[string]string
	accept   int64
	evalKeys [][]string
	evalArgs [][]interface{}
	cutoff   string
}

func (f *fakeTimerRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	f.evalKeys = append(f.evalKeys, keys)
	f.evalArgs = append(f.evalArgs, args)
	cmd := redis.NewCmd(ctx)
	switch script {
	case enqueueScript:
		if f.accept == 1 {
			f.jobs[keys[0]] = args[0].(string)
		}
		cmd.SetVal(f.accept)
	case claimScript:
		raw, ok := f.jobs[keys[0]]
		if !ok {
			cmd.SetErr(redis.Nil)
			break
		}
		delete(f.jobs, keys[0])
		cmd.SetVal(raw)
	default:
		cmd.SetErr(errors.New("unknown script"))
	}
	return cmd
}

func (f *fakeTimerRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if raw, ok := f.jobs[key]; ok {
		cmd.SetVal(raw)
	} else {
		cmd.SetErr(redis.Nil)
	}
	return cmd
}

func (f *fakeTimerRedis) ZRem(ctx context.Context, _ string, _ ...interface{}) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(1)
	return cmd
}

func (f *fakeTimerRedis) ZRemRangeByScore(ctx context.Context, _, _, max string) *redis.IntCmd {
	f.cutoff = max
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(0)
	return cmd
}

func (f *fakeTimerRedis) ZRangeWithScores(ctx context.Context, _ string, _, _ int64) *redis.ZSliceCmd {
	cmd := redis.NewZSliceCmd(ctx)
	var out []redis.Z
	for key := range f.jobs {
		out = append(out, redis.Z{Score: 1000, Member: strings.TrimPrefix(key, TimerJobPrefix)})
	}
	cmd.SetVal(out)
	return cmd
}

type chatLog struct {
	texts []string
	fail  string
}

func (c *chatLog) Send(_ context.Context, channelID, text string, _ ChatDelivery) (SendResult, error) {
	if c.fail != "" && strings.Contains(text, c.fail) {
		return SendResult{Error: true, Message: "chat refused", Status: 400}, nil
	}
	c.texts = append(c.texts, channelID+": "+text)
	return SendResult{Status: 200, Sent: 1}, nil
}

func TestTimerQueueRoundTrip(t *testing.T) {
	clock := &fixedClock{t: time.UnixMilli(1_700_000_000_000)}
	fake := &fakeTimerRedis{jobs: map[string]string{}, accept: 1}
	queue := NewTimerQueueWith(fake, clock, func() string { return "job-1" })
	te := newTestEngine(t, Options{Timers: queue, Clock: clock})

	ec := timerContext()
	ec.BroadcasterID = "chan1"
	ec.Variables["name"] = "Zoë"
	if got := te.run(t, `$(timer 60 hola %(name) $(say ñ 🎉))`, ec); got != "" {
		t.Fatalf("schedule = %q", got)
	}
	keys, args := fake.evalKeys[0], fake.evalArgs[0]
	wantKeys := []string{TimerJobPrefix + "job-1", TimerIndexKey, TimerChannelPrefix + "chan1"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("keys = %v", keys)
	}
	wantArgs := []interface{}{"job-1", "1700000060000", "1700000660000", "1700000000000", "600000", "10000", "100"}
	if !reflect.DeepEqual(args[1:], wantArgs) {
		t.Errorf("args = %v", args[1:])
	}

	pending, err := queue.Pending(context.Background())
	if err != nil || len(pending) != 1 || pending[0].ID != "job-1" || fake.cutoff != "1699999400000" {
		t.Errorf("pending = %v %v cutoff %s", pending, err, fake.cutoff)
	}

	job, ok, err := queue.Claim(context.Background(), "job-1")
	if err != nil || !ok || job.DueAt != 1700000060000 || job.Context.UserID != "viewer" {
		t.Fatalf("claim = %+v %v %v", job, ok, err)
	}
	if _, ok, err := queue.Claim(context.Background(), "job-1"); ok || err != nil {
		t.Errorf("second claim = %v %v", ok, err)
	}

	chat := &chatLog{}
	base := func(_ context.Context, sc SpecialContext) (*ExecutionContext, error) {
		if sc.ChannelID != "chan1" || sc.EventData["chatter_user_id"] != "viewer" {
			return nil, fmt.Errorf("unexpected base request %+v", sc)
		}
		b := NewExecutionContext()
		b.UserPlan = PlanPremium
		return b, nil
	}
	if err := ExecuteTimerJob(context.Background(), te.Engine, job, base, &Delivery{Send: chat, Clock: clock}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chat.texts, []string{"chan1: hola Zoë ñ 🎉"}) {
		t.Errorf("sent = %q", chat.texts)
	}

	chat.fail = "hola"
	fake.jobs[TimerJobPrefix+"job-1"], _ = EncodeTimerJob(job)
	job2, _, _ := queue.Claim(context.Background(), "job-1")
	if err := ExecuteTimerJob(context.Background(), te.Engine, job2, base, &Delivery{Send: chat}); err == nil || err.Error() != "chat refused" {
		t.Errorf("failed send err = %v", err)
	}
}

func TestTimerQueueLimits(t *testing.T) {
	fake := &fakeTimerRedis{jobs: map[string]string{}, accept: 0}
	queue := NewTimerQueueWith(fake, nil, nil)
	if _, err := queue.Enqueue(context.Background(), 5, Root(Lit("x")), timerContext()); !errors.Is(err, ErrTimerLimit) {
		t.Errorf("limit err = %v", err)
	}
	fake.accept = 1
	huge := Root(Lit(strings.Repeat("ñ", MaxTimerJobBytes/2+1)))
	if _, err := queue.Enqueue(context.Background(), 5, huge, timerContext()); !errors.Is(err, ErrTimerTooLarge) {
		t.Errorf("size err = %v", err)
	}
	if len(fake.jobs) != 0 {
		t.Errorf("oversized job stored")
	}

	te := newTestEngine(t, Options{Timers: queue})
	big := `$(timer 5 ` + strings.Repeat("🎉", MaxTimerJobBytes/4+1) + `)`
	if got := te.run(t, big, timerContext()); got != "timer: could not schedule timer" {
		t.Errorf("oversized via engine = %q", got)
	}

	if _, err := DecodeTimerJob(`{"version":2,"id":"x"}`); !errors.Is(err, ErrTimerVersion) {
		t.Errorf("version err = %v", err)
	}
	if _, err := DecodeTimerJob(`{"version":1,"body":{"type":"nope"}}`); err == nil {
		t.Error("unknown node type must fail")
	}
	id := NewUUID()
	if len(id) != 36 || id[14] != '4' || strings.Count(id, "-") != 4 {
		t.Errorf("uuid = %s", id)
	}
}
