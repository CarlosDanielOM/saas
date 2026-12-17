package commands

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	commandsRestoreQueueKey = "twitch:moderation:banmod:restore:queue"
	commandsRestoreDataKey  = "twitch:moderation:banmod:restore:data:"
)

type commandsRestoreClock struct{}

func (commandsRestoreClock) Now() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }
func (commandsRestoreClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.UnixMilli(1_700_000_000_000).UTC()
	return ch
}
func (commandsRestoreClock) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

type commandsRestoreCache struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	callers []string
}

func (c *commandsRestoreCache) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.callers = append(c.callers, caller)
	return c.client, nil
}

func (c *commandsRestoreCache) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.callers)
}

type commandsRestoreTwitch struct {
	mu          sync.Mutex
	accountCall int
	helixCalls  []string
	redirected  chan struct{}
	redirectedO sync.Once
}

func (t *commandsRestoreTwitch) GetTwitchAccountByID(context.Context, string) (*twitch.Account, error) {
	t.mu.Lock()
	t.accountCall++
	t.mu.Unlock()
	return nil, nil
}

func (t *commandsRestoreTwitch) Helix(_ context.Context, _ platform.TwitchAuth, method, path string, _ url.Values, _ any) (platform.HelixResponse, error) {
	t.mu.Lock()
	t.helixCalls = append(t.helixCalls, method+" "+path)
	t.mu.Unlock()
	if method == http.MethodPost && path == "moderation/moderators" {
		if t.redirected != nil {
			t.redirectedO.Do(func() { close(t.redirected) })
		}
		return platform.HelixResponse{Status: http.StatusNoContent, Header: http.Header{}}, nil
	}
	return platform.HelixResponse{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte(`{}`)}, nil
}

func (t *commandsRestoreTwitch) calls() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.helixCalls...)
}

type commandsRestoreRedis struct {
	redis.UniversalClient
	mu          sync.Mutex
	values      map[string]string
	zsets       map[string]map[string]float64
	sets        map[string]map[string]struct{}
	zrangeCalls int
	jobDeleted  chan struct{}
	jobDelOnce  sync.Once
	jobDataKey  string
}

func newCommandsRestoreRedis(jobDataKey string) *commandsRestoreRedis {
	return &commandsRestoreRedis{
		values:     make(map[string]string),
		zsets:      make(map[string]map[string]float64),
		sets:       make(map[string]map[string]struct{}),
		jobDeleted: make(chan struct{}),
		jobDataKey: jobDataKey,
	}
}

func commandsRestoreStringCmd(ctx context.Context, value string, err error) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func commandsRestoreStatusCmd(ctx context.Context, err error) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal("OK")
	}
	return cmd
}

func (r *commandsRestoreRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	value, ok := r.values[key]
	if !ok {
		return commandsRestoreStringCmd(ctx, "", redis.Nil)
	}
	return commandsRestoreStringCmd(ctx, value, nil)
}

func (r *commandsRestoreRedis) Set(ctx context.Context, key string, value interface{}, _ time.Duration) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	text, _ := value.(string)
	r.values[key] = text
	return commandsRestoreStatusCmd(ctx, nil)
}

func (r *commandsRestoreRedis) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	var removed int64
	for _, key := range keys {
		if _, ok := r.values[key]; ok {
			delete(r.values, key)
			removed++
			if key == r.jobDataKey {
				r.jobDelOnce.Do(func() { close(r.jobDeleted) })
			}
		}
		if _, ok := r.zsets[key]; ok {
			delete(r.zsets, key)
			removed++
		}
		if _, ok := r.sets[key]; ok {
			delete(r.sets, key)
			removed++
		}
	}
	r.mu.Unlock()
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(removed)
	return cmd
}

func (r *commandsRestoreRedis) Exists(ctx context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	for _, key := range keys {
		if _, ok := r.values[key]; ok {
			count++
		} else if _, ok := r.zsets[key]; ok {
			count++
		} else if _, ok := r.sets[key]; ok {
			count++
		}
	}
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(count)
	return cmd
}

func (r *commandsRestoreRedis) SIsMember(ctx context.Context, key string, member interface{}) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.sets[key][member.(string)]
	cmd := redis.NewBoolCmd(ctx)
	cmd.SetVal(ok)
	return cmd
}

func (r *commandsRestoreRedis) ZAdd(ctx context.Context, key string, members ...redis.Z) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	zset := r.zsets[key]
	if zset == nil {
		zset = make(map[string]float64)
		r.zsets[key] = zset
	}
	var added int64
	for _, member := range members {
		value := member.Member.(string)
		if _, ok := zset[value]; !ok {
			added++
		}
		zset[value] = member.Score
	}
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(added)
	return cmd
}

func (r *commandsRestoreRedis) ZRem(ctx context.Context, key string, members ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	zset := r.zsets[key]
	var removed int64
	for _, member := range members {
		value := member.(string)
		if _, ok := zset[value]; ok {
			delete(zset, value)
			removed++
		}
	}
	if len(zset) == 0 {
		delete(r.zsets, key)
	}
	cmd := redis.NewIntCmd(ctx)
	cmd.SetVal(removed)
	return cmd
}

func (r *commandsRestoreRedis) ZRangeByScore(ctx context.Context, key string, opt *redis.ZRangeBy) *redis.StringSliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.zrangeCalls++
	min, _ := strconv.ParseFloat(opt.Min, 64)
	max, _ := strconv.ParseFloat(opt.Max, 64)
	zset := r.zsets[key]
	entries := make([]string, 0, len(zset))
	for member, score := range zset {
		if score >= min && score <= max {
			entries = append(entries, member)
		}
	}
	sort.Strings(entries)
	cmd := redis.NewStringSliceCmd(ctx)
	cmd.SetVal(entries)
	return cmd
}

func (r *commandsRestoreRedis) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.zrangeCalls
}

func TestNewRegistrationIsSideEffectFreeAndEligibleRenderStartsOneLoop(t *testing.T) {
	jobID := "chan:u1:1700000000000:job1"
	dataKey := commandsRestoreDataKey + jobID
	redisFake := newCommandsRestoreRedis(dataKey)
	redisFake.values[dataKey] = `{"jobId":"` + jobID + `","channelID":"chan","userID":"u1","userLogin":"user1","attempts":0,"executeAt":1700000000000}`
	redisFake.zsets[commandsRestoreQueueKey] = map[string]float64{jobID: 1_700_000_000_000}
	redisFake.sets["twitch:chan:moderators:ids"] = map[string]struct{}{"someone": {}}
	cache := &commandsRestoreCache{client: redisFake}
	twitchFake := &commandsRestoreTwitch{redirected: make(chan struct{})}
	env := &platform.Env{
		Name:   "timer",
		Prefix: "timer",
		Vars:   platform.MapVars{},
		Clock:  commandsRestoreClock{},
		Cache:  cache,
		Twitch: twitchFake,
	}

	engine, err := New(env)
	if err != nil {
		t.Fatalf("New error = %v", err)
	}
	if cache.count() != 0 || twitchFake.accountCall != 0 || len(twitchFake.calls()) != 0 || redisFake.calls() != 0 {
		t.Fatal("commands.New performed restore or I/O side effects during registration")
	}

	// Ineligible parse-only execution stays side-effect free.
	if _, err := engine.Execute(context.Background(), ast.Request{
		Mode:    ast.ModeParse,
		Source:  "$(upper ni)",
		Context: ast.ContextSpec{ChannelID: "chan"},
	}); err != nil {
		t.Fatalf("ModeParse error = %v", err)
	}
	if cache.count() != 0 || redisFake.calls() != 0 {
		t.Fatal("ModeParse started restore work")
	}

	if _, err := engine.Execute(context.Background(), ast.Request{
		Mode:    ast.ModeRender,
		Source:  "Hola $(upper ñ😀)",
		Context: ast.ContextSpec{ChannelID: "chan", ScopeType: "command"},
	}); err != nil {
		t.Fatalf("eligible Execute error = %v", err)
	}
	select {
	case <-redisFake.jobDeleted:
	case <-time.After(2 * time.Second):
		t.Fatal("eligible render did not start the restore-moderator loop")
	}
	calls := twitchFake.calls()
	sawAdd := false
	for _, call := range calls {
		if call == "POST moderation/moderators" {
			sawAdd = true
		}
	}
	if !sawAdd {
		t.Fatalf("restore job did not add moderator, calls = %#v", calls)
	}

	second, err := New(env)
	if err != nil {
		t.Fatalf("second New error = %v", err)
	}
	if _, err := second.Execute(context.Background(), ast.Request{
		Mode:    ast.ModeRender,
		Source:  "ok",
		Context: ast.ContextSpec{ChannelID: "chan", ScopeType: "command"},
	}); err != nil {
		t.Fatalf("second Execute error = %v", err)
	}
	if got := redisFake.calls(); got != 1 {
		t.Fatalf("restore passes across two engines = %d, want 1", got)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := engine.Close(closeCtx); err != nil {
		t.Fatalf("engine.Close error = %v", err)
	}
	if err := second.Close(closeCtx); err != nil {
		t.Fatalf("second Close error = %v", err)
	}
}

func TestNewDryRunNeverStartsRestoreLoop(t *testing.T) {
	redisFake := newCommandsRestoreRedis("unused")
	cache := &commandsRestoreCache{client: redisFake}
	twitchFake := &commandsRestoreTwitch{}
	env := &platform.Env{
		Args:   []string{"--dry-run"},
		Vars:   platform.MapVars{},
		Clock:  commandsRestoreClock{},
		Cache:  cache,
		Twitch: twitchFake,
	}
	engine, err := New(env)
	if err != nil {
		t.Fatalf("New error = %v", err)
	}
	if _, err := engine.Execute(context.Background(), ast.Request{
		Mode:    ast.ModeRender,
		Source:  "Hola $(upper ñ😀)",
		Context: ast.ContextSpec{ChannelID: "chan", ScopeType: "command"},
	}); err != nil {
		t.Fatalf("dry-run Execute error = %v", err)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := engine.Close(closeCtx); err != nil {
		t.Fatalf("dry-run Close error = %v", err)
	}
	if cache.count() != 0 || redisFake.calls() != 0 || len(twitchFake.calls()) != 0 {
		t.Fatalf("dry-run started restore work: cache=%d zrange=%d helix=%#v", cache.count(), redisFake.calls(), twitchFake.calls())
	}
}
