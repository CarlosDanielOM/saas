package functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type twitchTestCall struct {
	Auth   platform.TwitchAuth
	Method string
	Path   string
	Query  url.Values
	Body   any
}

type twitchTestTwitch struct {
	mu      sync.Mutex
	calls   []twitchTestCall
	handler func(twitchTestCall) (platform.HelixResponse, error)
}

func (f *twitchTestTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	call := twitchTestCall{Auth: auth, Method: method, Path: path, Query: url.Values{}, Body: body}
	for key, values := range query {
		call.Query[key] = append([]string(nil), values...)
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler != nil {
		return handler(call)
	}
	return platform.HelixResponse{Status: http.StatusOK, Header: http.Header{}, Body: []byte(`{"data":[]}`)}, nil
}

func (f *twitchTestTwitch) recorded() []twitchTestCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]twitchTestCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func twitchTestResponse(status int, body string) platform.HelixResponse {
	return platform.HelixResponse{Status: status, Header: http.Header{}, Body: []byte(body)}
}

type twitchTestRedis struct {
	redis.UniversalClient
	mu        sync.Mutex
	data      map[string]string
	hashes    map[string]map[string]string
	sets      map[string]map[string]struct{}
	zsets     map[string]map[string]float64
	ttls      map[string]time.Duration
	published []twitchTestPublish
	ops       []string
	evalErr   error
	getErr    error
	setErr    error
}

type twitchTestPublish struct {
	Channel string
	Message string
}

func newTwitchTestRedis() *twitchTestRedis {
	return &twitchTestRedis{
		data:   make(map[string]string),
		hashes: make(map[string]map[string]string),
		sets:   make(map[string]map[string]struct{}),
		zsets:  make(map[string]map[string]float64),
		ttls:   make(map[string]time.Duration),
	}
}

func (r *twitchTestRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, "get:"+key)
	cmd := redis.NewStringCmd(context.Background())
	if r.getErr != nil {
		cmd.SetErr(r.getErr)
		return cmd
	}
	value, ok := r.data[key]
	if !ok {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (r *twitchTestRedis) Set(_ context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, "set:"+key)
	cmd := redis.NewStatusCmd(context.Background())
	if r.setErr != nil {
		cmd.SetErr(r.setErr)
		return cmd
	}
	switch typed := value.(type) {
	case string:
		r.data[key] = typed
	case []byte:
		r.data[key] = string(typed)
	default:
		r.data[key] = ""
	}
	r.ttls[key] = expiration
	cmd.SetVal("OK")
	return cmd
}

func (r *twitchTestRedis) Del(_ context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed int64
	for _, key := range keys {
		r.ops = append(r.ops, "del:"+key)
		if _, ok := r.data[key]; ok {
			removed++
			delete(r.data, key)
			delete(r.ttls, key)
		}
		if _, ok := r.hashes[key]; ok {
			removed++
			delete(r.hashes, key)
		}
		if _, ok := r.sets[key]; ok {
			removed++
			delete(r.sets, key)
		}
	}
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(removed)
	return cmd
}

func (r *twitchTestRedis) Exists(_ context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int64
	for _, key := range keys {
		exists := false
		if _, ok := r.data[key]; ok {
			exists = true
		}
		if _, ok := r.hashes[key]; ok {
			exists = true
		}
		if _, ok := r.sets[key]; ok {
			exists = true
		}
		if exists {
			count++
		}
	}
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(count)
	return cmd
}

func (r *twitchTestRedis) HMGet(_ context.Context, key string, fields ...string) *redis.SliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := redis.NewSliceCmd(context.Background())
	values := make([]any, len(fields))
	hash := r.hashes[key]
	for i, field := range fields {
		if hash != nil {
			if value, ok := hash[field]; ok {
				values[i] = value
			}
		}
	}
	cmd.SetVal(values)
	return cmd
}

func (r *twitchTestRedis) Eval(_ context.Context, script string, keys []string, args ...any) *redis.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := redis.NewCmd(context.Background())
	if r.evalErr != nil {
		cmd.SetErr(r.evalErr)
		return cmd
	}
	if len(keys) != 1 {
		cmd.SetErr(errors.New("unexpected keys"))
		return cmd
	}
	key := keys[0]
	if script == twitchStoreSnapshotScript {
		if len(args) < 10 {
			cmd.SetErr(errors.New("unexpected args"))
			return cmd
		}
		asString := func(index int) string {
			return twitchRedisString(args[index])
		}
		hash := r.hashes[key]
		if asString(0) == "seen" {
			current := ""
			if hash != nil {
				current = hash["generation"]
			}
			if current != asString(1) {
				cmd.SetVal(int64(0))
				return cmd
			}
		}
		if hash == nil {
			hash = make(map[string]string)
			r.hashes[key] = hash
		}
		hash["id"] = asString(2)
		hash["started"] = asString(3)
		hash["rank"] = asString(4)
		hash["total"] = asString(5)
		hash["at"] = asString(6)
		hash["generation"] = asString(7)
		hash["json"] = asString(8)
		if seconds, err := strconv.Atoi(asString(9)); err == nil {
			r.ttls[key] = time.Duration(seconds) * time.Second
		}
		cmd.SetVal(int64(1))
		return cmd
	}
	if script == twitchInvalidateSnapshotScript {
		if len(args) < 2 {
			cmd.SetErr(errors.New("unexpected args"))
			return cmd
		}
		hash := map[string]string{"generation": twitchRedisString(args[0])}
		r.hashes[key] = hash
		if seconds, err := strconv.Atoi(twitchRedisString(args[1])); err == nil {
			r.ttls[key] = time.Duration(seconds) * time.Second
		}
		cmd.SetVal(int64(1))
		return cmd
	}
	cmd.SetErr(errors.New("unexpected eval script"))
	return cmd
}

func (r *twitchTestRedis) SetNX(_ context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := redis.NewBoolCmd(context.Background())
	if _, exists := r.data[key]; exists {
		cmd.SetVal(false)
		return cmd
	}
	r.data[key] = twitchRedisString(value)
	r.ttls[key] = expiration
	cmd.SetVal(true)
	return cmd
}

func (r *twitchTestRedis) SMembers(_ context.Context, key string) *redis.StringSliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := redis.NewStringSliceCmd(context.Background())
	set := r.sets[key]
	members := make([]string, 0, len(set))
	for member := range set {
		members = append(members, member)
	}
	cmd.SetVal(members)
	return cmd
}

func (r *twitchTestRedis) SAdd(_ context.Context, key string, members ...any) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sets[key] == nil {
		r.sets[key] = make(map[string]struct{})
	}
	var added int64
	for _, member := range members {
		text := twitchRedisString(member)
		if _, exists := r.sets[key][text]; !exists {
			added++
		}
		r.sets[key][text] = struct{}{}
	}
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(added)
	return cmd
}

func (r *twitchTestRedis) Expire(_ context.Context, key string, expiration time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ttls[key] = expiration
	cmd := redis.NewBoolCmd(context.Background())
	cmd.SetVal(true)
	return cmd
}

func (r *twitchTestRedis) ZCard(_ context.Context, key string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(int64(len(r.zsets[key])))
	return cmd
}

func (r *twitchTestRedis) ZAdd(_ context.Context, key string, members ...redis.Z) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.zsets[key] == nil {
		r.zsets[key] = make(map[string]float64)
	}
	var added int64
	for _, member := range members {
		name := twitchRedisString(member.Member)
		if _, exists := r.zsets[key][name]; !exists {
			added++
		}
		r.zsets[key][name] = member.Score
	}
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(added)
	return cmd
}

func (r *twitchTestRedis) Publish(_ context.Context, channel string, message any) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, twitchTestPublish{Channel: channel, Message: twitchRedisString(message)})
	cmd := redis.NewIntCmd(context.Background())
	cmd.SetVal(1)
	return cmd
}

type twitchTestCacheProvider struct {
	client  redis.UniversalClient
	err     error
	callers []string
}

func (p *twitchTestCacheProvider) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	p.callers = append(p.callers, caller)
	if p.err != nil {
		return nil, p.err
	}
	return p.client, nil
}

type twitchTestClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func newTwitchTestClock(now time.Time) *twitchTestClock {
	return &twitchTestClock{now: now}
}

func (c *twitchTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *twitchTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *twitchTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	return nil
}

func (c *twitchTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type twitchTestLogEntry struct {
	Level   string
	Worker  string
	Message string
	Fields  map[string]any
}

type twitchTestLogger struct {
	mu      sync.Mutex
	entries []twitchTestLogEntry
}

func (l *twitchTestLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, _ platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, twitchTestLogEntry{Level: level, Worker: worker, Message: message, Fields: copied})
	l.mu.Unlock()
	return nil
}

type twitchTestDoer struct {
	mu      sync.Mutex
	calls   []*http.Request
	bodies  [][]byte
	handler func(*http.Request, []byte) (*http.Response, error)
}

func (d *twitchTestDoer) Do(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		body, _ = io.ReadAll(request.Body)
		_ = request.Body.Close()
		request.Body = io.NopCloser(bytes.NewReader(body))
	}
	d.mu.Lock()
	d.calls = append(d.calls, request)
	d.bodies = append(d.bodies, append([]byte(nil), body...))
	handler := d.handler
	d.mu.Unlock()
	if handler == nil {
		return nil, errors.New("unexpected http request")
	}
	return handler(request, append([]byte(nil), body...))
}

func twitchTestJSONDoerResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     strconv.Itoa(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func twitchTestContext(broadcasterID string) *ast.Context {
	ctx := ast.NewContext()
	ctx.BroadcasterID = broadcasterID
	return ctx
}

func twitchTestEnv(twitch *twitchTestTwitch, cache *twitchTestRedis) *platform.Env {
	env := &platform.Env{}
	if twitch != nil {
		env.Twitch = twitch
	}
	if cache != nil {
		env.Cache = &twitchTestCacheProvider{client: cache}
	}
	return env
}

func TestRegisterTwitchRegistersExactMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerTwitch(registry, Adapters{}); err != nil {
		t.Fatalf("registerTwitch: %v", err)
	}
	names := registry.Names()
	if len(names) != 44 {
		t.Fatalf("registered %d functions, want 44: %v", len(names), names)
	}
	expected := map[string]int{
		"raid": 7, "unraid": 7, "set.title": 7, "set.game": 7, "set.voice": 7,
		"start.prediction": 7, "get.prediction": 7, "lock.prediction": 7, "end.prediction": 7, "cancel.prediction": 7,
		"start.poll": 7, "get.poll": 7, "end.poll": 7, "cancel.poll": 7, "ad": 1, "ad.time": 1, "ai": 1,
		"twitch.live": 1, "twitch.subs": 1, "twitch.title": 1, "twitch.game": 1, "twitch.viewers": 1, "twitch.follows": 1, "twitch.channel": 1, "twitch.login": 1,
		"poll.title": 1, "poll.status": 1, "poll.options": 1, "poll.values": 1, "poll.total": 1, "poll.votes": 1, "poll.result": 1, "poll.tied": 1,
		"prediction.title": 1, "prediction.status": 1, "prediction.options": 1, "prediction.values": 1, "prediction.total": 1, "prediction.points": 1, "prediction.users": 1, "prediction.result": 1,
		"show.clip": 7, "create.clip": 7, "followage": 1,
	}
	for name, level := range expected {
		_, meta, ok := registry.Lookup(name)
		if !ok {
			t.Fatalf("missing function %q", name)
		}
		if got := meta.RequiredLevel(); got != level {
			t.Fatalf("%s required level = %d, want %d", name, got, level)
		}
		if meta.Description == "" || meta.Syntax == "" || meta.Category == "" || len(meta.Examples) == 0 {
			t.Fatalf("%s incomplete metadata: %+v", name, meta)
		}
	}
	meta, _ := registry.GetMetadata("ad")
	if meta.AliasOf != "ad.time" || len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
		t.Fatalf("ad metadata = %+v", meta)
	}
	for _, name := range []string{"end.prediction", "cancel.prediction", "end.poll", "cancel.poll"} {
		meta, _ := registry.GetMetadata(name)
		if !meta.Destructive {
			t.Fatalf("%s should be destructive", name)
		}
	}
	for _, name := range []string{"poll.title", "prediction.result"} {
		meta, _ := registry.GetMetadata(name)
		if meta.Category != "channel" || meta.RequiredLevel() != 1 {
			t.Fatalf("%s metadata = %+v", name, meta)
		}
	}
}

func TestTwitchLiveAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	live := true
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if live {
			return twitchTestResponse(200, `{"data":[{"id":"s1","title":"ñandú 😀"}]}`), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	call := &ast.Call{Env: twitchTestEnv(twitch, nil), Context: twitchTestContext("ch-1")}
	value, err := twitchLiveHandler(ctx, call, nil)
	if err != nil || value != true {
		t.Fatalf("live = %#v, %v", value, err)
	}
	live = false
	value, _ = twitchLiveHandler(ctx, call, nil)
	if value != false {
		t.Fatalf("offline = %#v", value)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Fixture unavailable"}`), nil
	}
	value, _ = twitchLiveHandler(ctx, call, nil)
	if value != false {
		t.Fatalf("provider error live = %#v, want false", value)
	}
	if last := twitch.recorded()[2]; last.Path != "streams" || last.Query.Get("user_id") != "ch-1" || last.Auth.Kind != platform.TwitchAuthApp {
		t.Fatalf("live call = %+v", last)
	}
}

func TestTwitchChannelInformationCacheUTF8AndErrors(t *testing.T) {
	ctx := context.Background()
	redisClient := newTwitchTestRedis()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "channels":
			return twitchTestResponse(200, `{"data":[{"broadcaster_id":"ch-1","broadcaster_name":"Ñandú 😀","broadcaster_login":"nandu","title":"Título ñ","game_name":"Juego 😀"}]}`), nil
		case "users":
			return twitchTestResponse(200, `{"data":[{"id":"42","login":"alice","display_name":"Alice"}]}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := twitchTestEnv(twitch, redisClient)
	call := &ast.Call{Env: env, Context: twitchTestContext("ch-1")}
	saved := twitchGetChannelInformation(ctx, env, "ch-1", true)
	if saved.Err || twitchStringField(saved.Data, "title") != "Título ñ" {
		t.Fatalf("saved channel info = %+v", saved)
	}
	if redisClient.ttls["channel:data:ch-1"] != 3*time.Hour {
		t.Fatalf("channel cache ttl = %v", redisClient.ttls["channel:data:ch-1"])
	}
	callsAfterSave := len(twitch.recorded())
	title, _ := twitchTitleHandler(ctx, call, nil)
	if title != "Título ñ" || len(twitch.recorded()) != callsAfterSave {
		t.Fatalf("cached title = %#v calls=%d want %d", title, len(twitch.recorded()), callsAfterSave)
	}
	game, _ := twitchGameHandler(ctx, call, nil)
	if game != "Juego 😀" || len(twitch.recorded()) != callsAfterSave {
		t.Fatalf("cached game = %#v calls=%d want %d", game, len(twitch.recorded()), callsAfterSave)
	}
	twitch.handler = func(twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(401, `{"error":"Unauthorized","message":"Fixture denied","status":401}`), nil
	}
	redisClient.data = map[string]string{}
	failedTitle, _ := twitchTitleHandler(ctx, call, nil)
	if failedTitle != "Error fetching channel title: Fixture denied" {
		t.Fatalf("provider error title = %#v", failedTitle)
	}
	failedGame, _ := twitchGameHandler(ctx, call, nil)
	if failedGame != "Error fetching game: Fixture denied" {
		t.Fatalf("provider error game = %#v", failedGame)
	}
}

func TestTwitchTargetsExtraContextAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "users":
			if call.Query.Get("login") == "alice" {
				return twitchTestResponse(200, `{"data":[{"id":"42","login":"alice","display_name":"Alice"}]}`), nil
			}
			return twitchTestResponse(200, `{"data":[]}`), nil
		case "channels":
			return twitchTestResponse(200, `{"data":[{"broadcaster_id":"42","broadcaster_name":"Alice","broadcaster_login":"alice","game_name":"Ajedrez ñ"}]}`), nil
		case "subscriptions":
			return twitchTestResponse(200, `{"data":[],"total":1234}`), nil
		case "channels/followers":
			return twitchTestResponse(200, `{"data":[],"total":99}`), nil
		case "chat/chatters":
			return twitchTestResponse(200, `{"data":[{"user_login":"a"},{"user_login":"b"}]}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := twitchTestEnv(twitch, nil)
	astCtx := twitchTestContext("ch-1")
	astCtx.ExtraContext = map[string]any{"game": "Extra ñ", "viewers": 17, "broadcasterName": "Nombre ñ", "broadcasterLogin": "Login_Ñ"}
	call := &ast.Call{Env: env, Context: astCtx}
	if got, _ := twitchGameHandler(ctx, call, []ast.Value{"@Alice"}); got != "Ajedrez ñ" {
		t.Fatalf("target game = %#v", got)
	}
	if got, _ := twitchChannelHandler(ctx, call, []ast.Value{"@Alice"}); got != "Alice" {
		t.Fatalf("target channel = %#v", got)
	}
	if got, _ := twitchLoginHandler(ctx, call, []ast.Value{"@Alice"}); got != "alice" {
		t.Fatalf("target login = %#v", got)
	}
	callsBefore := len(twitch.recorded())
	if got, _ := twitchGameHandler(ctx, call, []ast.Value{"@Alice"}); got != "Ajedrez ñ" || len(twitch.recorded()) != callsBefore {
		t.Fatalf("target cache missed: %#v calls=%d want %d", got, len(twitch.recorded()), callsBefore)
	}
	if got, _ := twitchGameHandler(ctx, call, nil); got != "Extra ñ" {
		t.Fatalf("extra game = %#v", got)
	}
	if got, _ := twitchViewersHandler(ctx, call, nil); got != "17" {
		t.Fatalf("extra viewers = %#v", got)
	}
	if got, _ := twitchChannelHandler(ctx, call, nil); got != "Nombre ñ" {
		t.Fatalf("extra broadcaster name = %#v", got)
	}
	if got, _ := twitchLoginHandler(ctx, call, nil); got != "Login_Ñ" {
		t.Fatalf("extra broadcaster login = %#v", got)
	}
	astCtx.ExtraContext = nil
	astCtx.SharedReads = nil
	if got, _ := twitchSubsHandler(ctx, call, nil); got != "1234" {
		t.Fatalf("subs = %#v", got)
	}
	if got, _ := twitchFollowsHandler(ctx, call, nil); got != "99" {
		t.Fatalf("follows = %#v", got)
	}
	if got, _ := twitchViewersHandler(ctx, call, nil); got != "2" {
		t.Fatalf("viewers = %#v", got)
	}
	// Provider errors surface the baseline prefixes.
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "chat/chatters" {
			return twitchTestResponse(403, `{"error":"Forbidden","message":"No chatters","status":403}`), nil
		}
		return twitchTestResponse(503, `{"error":"Unavailable","message":"Fixture denied","status":503}`), nil
	}
	if got, _ := twitchSubsHandler(ctx, call, nil); got != "Error fetching subscribers: Fixture denied" {
		t.Fatalf("subs error = %#v", got)
	}
	if got, _ := twitchFollowsHandler(ctx, call, nil); got != "Error fetching followers: Fixture denied" {
		t.Fatalf("follows error = %#v", got)
	}
	if got, _ := twitchViewersHandler(ctx, call, nil); got != "No chatters" {
		t.Fatalf("viewers error = %#v", got)
	}
	// Invalid targets never call Twitch.
	before := len(twitch.recorded())
	if got, _ := twitchChannelHandler(ctx, call, []ast.Value{"not valid!"}); got != "" || len(twitch.recorded()) != before {
		t.Fatalf("invalid target channel = %#v", got)
	}
}

func TestTwitchChannelAndLoginFallbacks(t *testing.T) {
	ctx := context.Background()
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "channels" {
			return twitchTestResponse(200, `{"data":[{"broadcaster_name":"Canal ñ","broadcaster_login":"canal_ñ"}]}`), nil
		}
		return twitchTestResponse(200, `{"data":[]}`), nil
	}
	call := &ast.Call{Env: twitchTestEnv(twitch, nil), Context: twitchTestContext("ch-1")}
	call.Context.Streamer = &ast.StreamerData{ID: "ch-1", Name: "Streamer Ñ"}
	if got, _ := twitchChannelHandler(ctx, call, nil); got != "Streamer Ñ" {
		t.Fatalf("streamer channel = %#v", got)
	}
	if got, _ := twitchLoginHandler(ctx, call, nil); got != "canal_ñ" {
		t.Fatalf("login = %#v", got)
	}
	call.Context.Streamer = nil
	if got, _ := twitchChannelHandler(ctx, call, nil); got != "Canal ñ" {
		t.Fatalf("channel info fallback = %#v", got)
	}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		return twitchTestResponse(503, `{"error":"Unavailable","message":"No channel","status":503}`), nil
	}
	if got, _ := twitchChannelHandler(ctx, call, nil); got != "Streamer with provided ID does not exist" {
		t.Fatalf("missing streamer = %#v", got)
	}
	call.Context.Streamer = &ast.StreamerData{ID: "ch-1"}
	if got, _ := twitchLoginHandler(ctx, call, nil); got != "unknown" {
		t.Fatalf("login unknown = %#v", got)
	}
}

func TestInteractionJSONListUsesUTF8WithoutHTMLEscaping(t *testing.T) {
	values := []any{"Nuke", "Mirage ñ😀 <x>&y"}
	encoded := twitchJSONList(values)
	if !strings.Contains(encoded, "ñ😀") || !strings.Contains(encoded, "<x>&y") {
		t.Fatalf("json list escaped or corrupted UTF-8: %s", encoded)
	}
	var decoded []string
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil || len(decoded) != 2 || decoded[1] != "Mirage ñ😀 <x>&y" {
		t.Fatalf("decoded = %v, %v", decoded, err)
	}
}
