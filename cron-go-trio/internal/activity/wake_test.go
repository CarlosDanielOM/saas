package activity

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// wakeCache intercepts commands at the client boundary: no server, no socket.
type wakeCache struct {
	client *redis.Client
	mu     sync.Mutex
	sent   []string // channel=payload
	gate   chan struct{}
	err    error
}

func newWakeCache(t *testing.T) *wakeCache {
	c := &wakeCache{client: redis.NewClient(&redis.Options{MaxRetries: -1})}
	t.Cleanup(func() { _ = c.client.Close() })
	c.client.AddHook(c)
	return c
}

func (c *wakeCache) Client(context.Context, string) (*redis.Client, error) { return c.client, nil }
func (c *wakeCache) DialHook(next redis.DialHook) redis.DialHook           { return next }
func (c *wakeCache) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (c *wakeCache) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		c.mu.Lock()
		gate, err := c.gate, c.err
		c.mu.Unlock()
		if gate != nil {
			<-gate
		}
		args := cmd.Args()
		c.mu.Lock()
		if cmd.Name() == "publish" && len(args) == 3 {
			c.sent = append(c.sent, args[1].(string)+"="+args[2].(string))
		} else {
			c.sent = append(c.sent, cmd.Name())
		}
		c.mu.Unlock()
		cmd.SetErr(err)
		return err
	}
}

func (c *wakeCache) published() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

func wakeEnv(cache *wakeCache, clock *fakes.Clock) *core.Env {
	env := fakes.Env(core.MapVars{"DRAGONFLY_HOST": "cache"}, clock, nil, &fakes.Log{}, nil)
	env.Redis = cache
	return env
}

// settled waits until no publish is in flight.
func settled(t *testing.T, env *core.Env) {
	t.Helper()
	for range 500 {
		wakes.Lock()
		w := wakes.byEnv[env]
		busy := w != nil && w.busy
		wakes.Unlock()
		if !busy {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("publish still in flight")
}

func TestStreamWakeCoalescesWhilePublishing(t *testing.T) {
	cache := newWakeCache(t)
	gate := make(chan struct{})
	cache.gate = gate
	env := wakeEnv(cache, fakes.NewClock(planAt))
	for range 5 {
		notifyStreamWake(env)
	}
	cache.mu.Lock()
	cache.gate = nil
	cache.mu.Unlock()
	close(gate)
	settled(t, env)
	if got := cache.published(); len(got) != 2 || got[0] != StreamWakeChannel+"=1" || got[1] != StreamWakeChannel+"=1" {
		t.Fatalf("published %v, want one hint and one coalesced follow-up", got)
	}
	wakes.Lock()
	_, kept := wakes.byEnv[env]
	wakes.Unlock()
	if kept {
		t.Error("idle publisher stayed registered")
	}
}

func TestStreamWakePausesAfterFailure(t *testing.T) {
	cache := newWakeCache(t)
	cache.err = errors.New("cache down")
	clock := fakes.NewClock(planAt)
	env := wakeEnv(cache, clock)
	notifyStreamWake(env)
	settled(t, env)
	notifyStreamWake(env) // within the cooldown: dropped
	settled(t, env)
	if got := cache.published(); len(got) != 1 {
		t.Fatalf("published %v during the cooldown", got)
	}
	cache.mu.Lock()
	cache.err = nil
	cache.mu.Unlock()
	_ = clock.Sleep(context.Background(), wakeCooldown)
	notifyStreamWake(env)
	if err := CloseStreamWakes(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if got := cache.published(); len(got) != 2 {
		t.Fatalf("published %v after the cooldown", got)
	}
}

func TestStreamWakeNeedsACache(t *testing.T) {
	cache := newWakeCache(t)
	env := wakeEnv(cache, fakes.NewClock(planAt))
	env.Vars = core.MapVars{}
	notifyStreamWake(env)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "cache", "DOMAIN_EVENTS_WAKEUPS_ENABLED": "FALSE"}
	notifyStreamWake(env)
	env.Vars, env.Redis = core.MapVars{"DRAGONFLY_HOST": "cache"}, nil
	notifyStreamWake(env)
	if got := cache.published(); len(got) != 0 {
		t.Fatalf("published %v without a cache", got)
	}
	wakes.Lock()
	_, kept := wakes.byEnv[env]
	wakes.Unlock()
	if kept {
		t.Error("registered a publisher without a cache")
	}
}

func TestCloseStreamWakesWaitsForThePublish(t *testing.T) {
	cache := newWakeCache(t)
	gate := make(chan struct{})
	cache.gate = gate
	env := wakeEnv(cache, fakes.NewClock(planAt))
	notifyStreamWake(env)
	notifyStreamWake(env)
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := CloseStreamWakes(expired, env); !errors.Is(err, context.Canceled) {
		t.Fatalf("close with an expired context = %v", err)
	}
	close(gate)
	// Close dropped the pending follow-up; the publish in flight still ends.
	deadline := time.Now().Add(time.Second)
	for len(cache.published()) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := cache.published(); len(got) != 1 {
		t.Fatalf("published %v after close", got)
	}
}

func captureRig(t *testing.T, reply wt.Step) (*wakeCache, error) {
	r := wt.New(t)
	cache := newWakeCache(t)
	r.Env.Vars, r.Env.Redis = core.MapVars{"DRAGONFLY_HOST": "cache"}, cache
	r.Script(t, reply)
	err := CaptureStreamActivity(r.Ctx, r.Env, CaptureInput{ChannelID: "7", EventID: "e", Kind: "message", Actor: "a",
		Session: &SessionRef{ID: planSession, StartedAt: r.Now().Add(-time.Minute)}})
	if closeErr := CloseStreamWakes(context.Background(), r.Env); closeErr != nil {
		t.Fatal(closeErr)
	}
	return cache, err
}

func TestCaptureWakesOnlyForNewJournaledRows(t *testing.T) {
	upserted := wt.Reply("update", CollActivity, bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 1}, {Key: "nModified", Value: 0},
		{Key: "upserted", Value: bson.A{bson.M{"index": 0, "_id": "e"}}}})
	if cache, err := captureRig(t, upserted); err != nil || len(cache.published()) != 1 || cache.published()[0] != StreamWakeChannel+"=1" {
		t.Fatalf("new row: %v, published %v", err, cache.published())
	}
	duplicate := wt.Reply("update", CollActivity, bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 0}, {Key: "nModified", Value: 0},
		{Key: "writeErrors", Value: bson.A{bson.M{"index": 0, "code": 11000, "errmsg": "E11000 duplicate key"}}}})
	for name, step := range map[string]wt.Step{
		"replayed":  wt.Update(CollActivity), // matched an existing receipt
		"duplicate": duplicate,
		"failed":    wt.Fail("update", CollActivity),
	} {
		cache, err := captureRig(t, step)
		if (err != nil) != (name == "failed") || len(cache.published()) != 0 {
			t.Errorf("%s: %v, published %v", name, err, cache.published())
		}
	}
}

func TestSkippedCaptureSendsNothing(t *testing.T) {
	r := wt.New(t)
	cache := newWakeCache(t)
	r.Env.Vars, r.Env.Redis = core.MapVars{"DRAGONFLY_HOST": "cache"}, cache
	r.Script(t)
	for _, in := range []CaptureInput{
		{ChannelID: "7", Kind: "message"}, // no event id
		{ChannelID: "7", EventID: "e", OccurredAt: r.Now().Add(-100 * day), Kind: "message"}, // past retention
		{ChannelID: "7", EventID: "e", Kind: "message", Session: &SessionRef{ID: planSession, StartedAt: r.Now().Add(time.Minute)}},
	} {
		if err := CaptureStreamActivity(r.Ctx, r.Env, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := CloseStreamWakes(context.Background(), r.Env); err != nil || len(cache.published()) != 0 {
		t.Fatalf("skipped captures published %v (%v)", cache.published(), err)
	}
}
