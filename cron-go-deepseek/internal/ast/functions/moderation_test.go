package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

type moderationTestHelixCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type moderationTestTwitch struct {
	mu      sync.Mutex
	calls   []moderationTestHelixCall
	respond func(call moderationTestHelixCall) (platform.HelixResponse, error)
}

func (t *moderationTestTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	var copiedQuery url.Values
	if query != nil {
		copiedQuery = url.Values{}
		for key, values := range query {
			copiedQuery[key] = append([]string(nil), values...)
		}
	}
	call := moderationTestHelixCall{auth: auth, method: method, path: path, query: copiedQuery, body: body}
	if t != nil {
		t.mu.Lock()
		t.calls = append(t.calls, call)
		respond := t.respond
		t.mu.Unlock()
		if respond != nil {
			return respond(call)
		}
	}
	return platform.HelixResponse{Status: http.StatusOK, Header: http.Header{}}, nil
}

func (t *moderationTestTwitch) recorded() []moderationTestHelixCall {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]moderationTestHelixCall, len(t.calls))
	copy(out, t.calls)
	return out
}

type moderationTestCache struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	err     error
	callers []string
}

func (c *moderationTestCache) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.mu.Lock()
	c.callers = append(c.callers, caller)
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.client, nil
}

type moderationTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newModerationTestClock(ms int64) *moderationTestClock {
	return &moderationTestClock{now: time.UnixMilli(ms).UTC()}
}

func (c *moderationTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *moderationTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *moderationTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

func (c *moderationTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type moderationTestLogEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type moderationTestLogger struct {
	mu      sync.Mutex
	entries []moderationTestLogEntry
}

func (l *moderationTestLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, moderationTestLogEntry{level: level, worker: worker, message: message, fields: copied, opt: opt})
	l.mu.Unlock()
	return nil
}

type moderationTestRedis struct {
	redis.UniversalClient
	mu           sync.Mutex
	values       map[string]string
	ttls         map[string]time.Duration
	sets         map[string]map[string]struct{}
	hashes       map[string]map[string]string
	zsets        map[string]map[string]float64
	getErr       error
	setErr       error
	delErr       error
	existsErr    error
	saddErr      error
	sismemberErr error
	smembersErr  error
	hgetallErr   error
	hsetErr      error
	hdelErr      error
	expireErr    error
	zaddErr      error
	zremErr      error
	zrangeErr    error
}

func newModerationTestRedis() *moderationTestRedis {
	return &moderationTestRedis{
		values: make(map[string]string),
		ttls:   make(map[string]time.Duration),
		sets:   make(map[string]map[string]struct{}),
		hashes: make(map[string]map[string]string),
		zsets:  make(map[string]map[string]float64),
	}
}

func moderationTestStringCmd(ctx context.Context, value string, err error) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func moderationTestStatusCmd(ctx context.Context, value string, err error) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func moderationTestIntCmd(ctx context.Context, value int64, err error) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func moderationTestBoolCmd(ctx context.Context, value bool, err error) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func moderationTestStringSliceCmd(ctx context.Context, value []string, err error) *redis.StringSliceCmd {
	cmd := redis.NewStringSliceCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func moderationTestMapCmd(ctx context.Context, value map[string]string, err error) *redis.MapStringStringCmd {
	cmd := redis.NewMapStringStringCmd(ctx)
	if err != nil {
		cmd.SetErr(err)
	} else {
		cmd.SetVal(value)
	}
	return cmd
}

func (r *moderationTestRedis) keyExistsLocked(key string) bool {
	if _, ok := r.values[key]; ok {
		return true
	}
	if _, ok := r.sets[key]; ok {
		return true
	}
	if _, ok := r.hashes[key]; ok {
		return true
	}
	if _, ok := r.zsets[key]; ok {
		return true
	}
	return false
}

func (r *moderationTestRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return moderationTestStringCmd(ctx, "", r.getErr)
	}
	value, ok := r.values[key]
	if !ok {
		return moderationTestStringCmd(ctx, "", redis.Nil)
	}
	return moderationTestStringCmd(ctx, value, nil)
}

func (r *moderationTestRedis) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setErr != nil {
		return moderationTestStatusCmd(ctx, "", r.setErr)
	}
	text := ""
	switch typed := value.(type) {
	case string:
		text = typed
	case []byte:
		text = string(typed)
	default:
		text = fmt.Sprint(value)
	}
	r.values[key] = text
	r.ttls[key] = expiration
	return moderationTestStatusCmd(ctx, "OK", nil)
}

func (r *moderationTestRedis) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.delErr != nil {
		return moderationTestIntCmd(ctx, 0, r.delErr)
	}
	var removed int64
	for _, key := range keys {
		existed := r.keyExistsLocked(key)
		delete(r.values, key)
		delete(r.ttls, key)
		delete(r.sets, key)
		delete(r.hashes, key)
		delete(r.zsets, key)
		if existed {
			removed++
		}
	}
	return moderationTestIntCmd(ctx, removed, nil)
}

func (r *moderationTestRedis) Exists(ctx context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.existsErr != nil {
		return moderationTestIntCmd(ctx, 0, r.existsErr)
	}
	var count int64
	for _, key := range keys {
		if r.keyExistsLocked(key) {
			count++
		}
	}
	return moderationTestIntCmd(ctx, count, nil)
}

func (r *moderationTestRedis) SIsMember(ctx context.Context, key string, member interface{}) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sismemberErr != nil {
		return moderationTestBoolCmd(ctx, false, r.sismemberErr)
	}
	set := r.sets[key]
	if set == nil {
		return moderationTestBoolCmd(ctx, false, nil)
	}
	_, ok := set[fmt.Sprint(member)]
	return moderationTestBoolCmd(ctx, ok, nil)
}

func (r *moderationTestRedis) SAdd(ctx context.Context, key string, members ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saddErr != nil {
		return moderationTestIntCmd(ctx, 0, r.saddErr)
	}
	set := r.sets[key]
	if set == nil {
		set = make(map[string]struct{})
		r.sets[key] = set
	}
	var added int64
	for _, member := range members {
		text := fmt.Sprint(member)
		if _, exists := set[text]; !exists {
			set[text] = struct{}{}
			added++
		}
	}
	return moderationTestIntCmd(ctx, added, nil)
}

func (r *moderationTestRedis) SRem(ctx context.Context, key string, members ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := r.sets[key]
	if set == nil {
		return moderationTestIntCmd(ctx, 0, nil)
	}
	var removed int64
	for _, member := range members {
		text := fmt.Sprint(member)
		if _, exists := set[text]; exists {
			delete(set, text)
			removed++
		}
	}
	if len(set) == 0 {
		delete(r.sets, key)
	}
	return moderationTestIntCmd(ctx, removed, nil)
}

func (r *moderationTestRedis) SMembers(ctx context.Context, key string) *redis.StringSliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.smembersErr != nil {
		return moderationTestStringSliceCmd(ctx, nil, r.smembersErr)
	}
	set := r.sets[key]
	out := make([]string, 0, len(set))
	for member := range set {
		out = append(out, member)
	}
	sort.Strings(out)
	return moderationTestStringSliceCmd(ctx, out, nil)
}

func (r *moderationTestRedis) HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hgetallErr != nil {
		return moderationTestMapCmd(ctx, nil, r.hgetallErr)
	}
	hash := r.hashes[key]
	out := make(map[string]string, len(hash))
	for field, value := range hash {
		out[field] = value
	}
	return moderationTestMapCmd(ctx, out, nil)
}

func (r *moderationTestRedis) HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hsetErr != nil {
		return moderationTestIntCmd(ctx, 0, r.hsetErr)
	}
	hash := r.hashes[key]
	if hash == nil {
		hash = make(map[string]string)
		r.hashes[key] = hash
	}
	var added int64
	for index := 0; index+1 < len(values); index += 2 {
		field := fmt.Sprint(values[index])
		value := fmt.Sprint(values[index+1])
		if _, exists := hash[field]; !exists {
			added++
		}
		hash[field] = value
	}
	return moderationTestIntCmd(ctx, added, nil)
}

func (r *moderationTestRedis) HDel(ctx context.Context, key string, fields ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hdelErr != nil {
		return moderationTestIntCmd(ctx, 0, r.hdelErr)
	}
	hash := r.hashes[key]
	var removed int64
	for _, field := range fields {
		if _, exists := hash[field]; exists {
			delete(hash, field)
			removed++
		}
	}
	if len(hash) == 0 {
		delete(r.hashes, key)
	}
	return moderationTestIntCmd(ctx, removed, nil)
}

func (r *moderationTestRedis) Expire(ctx context.Context, key string, expiration time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.expireErr != nil {
		return moderationTestBoolCmd(ctx, false, r.expireErr)
	}
	if !r.keyExistsLocked(key) {
		return moderationTestBoolCmd(ctx, false, nil)
	}
	r.ttls[key] = expiration
	return moderationTestBoolCmd(ctx, true, nil)
}

func (r *moderationTestRedis) ZAdd(ctx context.Context, key string, members ...redis.Z) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.zaddErr != nil {
		return moderationTestIntCmd(ctx, 0, r.zaddErr)
	}
	zset := r.zsets[key]
	if zset == nil {
		zset = make(map[string]float64)
		r.zsets[key] = zset
	}
	var added int64
	for _, member := range members {
		text := fmt.Sprint(member.Member)
		if _, exists := zset[text]; !exists {
			added++
		}
		zset[text] = member.Score
	}
	return moderationTestIntCmd(ctx, added, nil)
}

func (r *moderationTestRedis) ZRem(ctx context.Context, key string, members ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.zremErr != nil {
		return moderationTestIntCmd(ctx, 0, r.zremErr)
	}
	zset := r.zsets[key]
	var removed int64
	for _, member := range members {
		text := fmt.Sprint(member)
		if _, exists := zset[text]; exists {
			delete(zset, text)
			removed++
		}
	}
	if len(zset) == 0 {
		delete(r.zsets, key)
	}
	return moderationTestIntCmd(ctx, removed, nil)
}

func (r *moderationTestRedis) ZRangeByScore(ctx context.Context, key string, opt *redis.ZRangeBy) *redis.StringSliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.zrangeErr != nil {
		return moderationTestStringSliceCmd(ctx, nil, r.zrangeErr)
	}
	min, _ := strconv.ParseFloat(opt.Min, 64)
	max, _ := strconv.ParseFloat(opt.Max, 64)
	zset := r.zsets[key]
	type entry struct {
		member string
		score  float64
	}
	entries := make([]entry, 0, len(zset))
	for member, score := range zset {
		if score >= min && score <= max {
			entries = append(entries, entry{member: member, score: score})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].score == entries[j].score {
			return entries[i].member < entries[j].member
		}
		return entries[i].score < entries[j].score
	})
	out := make([]string, len(entries))
	for index, entry := range entries {
		out[index] = entry.member
	}
	return moderationTestStringSliceCmd(ctx, out, nil)
}

func moderationTestEnv(twitch *moderationTestTwitch, cache *moderationTestCache, clock *moderationTestClock) *platform.Env {
	env := &platform.Env{
		Twitch: twitch,
		Cache:  cache,
		Clock:  clock,
		Log:    &moderationTestLogger{},
	}
	return env
}

func moderationTestContext(level int) *ast.Context {
	ctx := ast.NewContext()
	ctx.BroadcasterID = "chan"
	ctx.Platform = "twitch"
	ctx.UserLevel = level
	ctx.UserPlan = ast.PlanFree
	ctx.ScopeType = "command"
	ctx.Streamer = &ast.StreamerData{ID: "chan", Name: "StreamerName"}
	return ctx
}

func moderationTestJSONBody(t *testing.T, body any) map[string]any {
	t.Helper()
	if body == nil {
		return nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal request body: %v", err)
	}
	return decoded
}

func moderationTestResponse(status int, body string) platform.HelixResponse {
	return platform.HelixResponse{Status: status, Header: http.Header{}, Body: []byte(body)}
}

func TestModerationRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerModeration(registry, Adapters{}); err != nil {
		t.Fatalf("registerModeration: %v", err)
	}
	expectedNames := []string{
		"warn", "vip", "add.vip", "channel.add.vip", "twitch.add.vip", "unvip",
		"ban", "ban.self", "ban.mod", "mod", "add.mod", "channel.add.mod", "twitch.add.mod",
		"unmod", "permit", "clear.chat", "emoteonly", "bot.mode",
		"pin", "pin.create", "pin.update", "pin.del", "pin.delete",
	}
	for _, name := range expectedNames {
		if !registry.Exists(name) {
			t.Fatalf("missing registered function %q", name)
		}
	}
	aliases := map[string]string{
		"vip":             "add.vip",
		"channel.add.vip": "add.vip",
		"twitch.add.vip":  "add.vip",
		"mod":             "add.mod",
		"channel.add.mod": "add.mod",
		"twitch.add.mod":  "add.mod",
		"pin":             "pin.create",
		"pin.delete":      "pin.del",
	}
	for name, target := range aliases {
		meta, ok := registry.GetMetadata(name)
		if !ok || meta.AliasOf != target {
			t.Fatalf("%s metadata alias = %+v, want %s", name, meta, target)
		}
	}
	banSelf, ok := registry.GetMetadata("ban.self")
	if !ok || banSelf.MinUserLevel != 1 || !banSelf.Destructive || len(banSelf.Surfaces) != 1 || banSelf.Surfaces[0] != "action" ||
		!strings.Contains(banSelf.Description, "AI chat only") {
		t.Fatalf("ban.self metadata = %+v", banSelf)
	}
	banMod, _ := registry.GetMetadata("ban.mod")
	if banMod.MinUserLevel != 8 || !banMod.Destructive || banMod.Syntax != "ban.mod username seconds [true|false]" ||
		!strings.Contains(banMod.Description, "return_mod=true") || len(banMod.Keywords) == 0 {
		t.Fatalf("ban.mod metadata = %+v", banMod)
	}
	warn, _ := registry.GetMetadata("warn")
	if warn.MinUserLevel != 7 || !warn.Destructive || warn.Category != "moderation" ||
		len(warn.Examples) != 1 || len(warn.Keywords) != 4 {
		t.Fatalf("warn metadata = %+v", warn)
	}
	permit, _ := registry.GetMetadata("permit")
	if permit.MinUserLevel != 7 || permit.Destructive || permit.Syntax != "permit [username] [seconds]" ||
		!strings.Contains(permit.Description, "60 seconds") {
		t.Fatalf("permit metadata = %+v", permit)
	}
	botMode, _ := registry.GetMetadata("bot.mode")
	if botMode.Category != "defense" || botMode.MinUserLevel != 7 || botMode.Syntax != "bot.mode attack|status" ||
		len(botMode.Examples) != 2 || len(botMode.Keywords) != 5 {
		t.Fatalf("bot.mode metadata = %+v", botMode)
	}
	pinCreate, _ := registry.GetMetadata("pin.create")
	if pinCreate.Category != "pin" || pinCreate.MinUserLevel != 7 || pinCreate.Destructive ||
		pinCreate.Syntax != "pin.create [duration] message" || len(pinCreate.Keywords) != 4 {
		t.Fatalf("pin.create metadata = %+v", pinCreate)
	}
	pinDel, _ := registry.GetMetadata("pin.del")
	if pinDel.Category != "pin" || !pinDel.Destructive || pinDel.Syntax != "pin.del" {
		t.Fatalf("pin.del metadata = %+v", pinDel)
	}
}

func TestModerationArgumentParsing(t *testing.T) {
	user, days := moderationParseTargetAndDays([]ast.Value{"  @@GoodUser  ", " 7abc "}, "")
	if user != "gooduser" || days == nil || *days != "7abc" {
		t.Fatalf("parseTargetAndDays args = %q, %v", user, days)
	}
	user, days = moderationParseTargetAndDays(nil, "  @TargetUser 30 extra")
	if user != "targetuser" || days == nil || *days != "30" {
		t.Fatalf("parseTargetAndDays fallback = %q, %v", user, days)
	}
	user, days = moderationParseTargetAndDays([]ast.Value{"", nil}, "FallbackUser")
	if user != "" || days != nil {
		t.Fatalf("parseTargetAndDays empty arg = %q, %v", user, days)
	}
	empty := "  "
	if parsed, state := moderationParseDurationDays(&empty); parsed != 0 || state != moderationDaysInvalid {
		t.Fatalf("parseDurationDays whitespace = %d, %v", parsed, state)
	}
	if _, state := moderationParseDurationDays(nil); state != moderationDaysNone {
		t.Fatalf("parseDurationDays nil state = %v", state)
	}
	blank := ""
	if _, state := moderationParseDurationDays(&blank); state != moderationDaysNone {
		t.Fatalf("parseDurationDays empty state = %v", state)
	}
	daysValue := "30abc"
	if parsed, state := moderationParseDurationDays(&daysValue); parsed != 30 || state != moderationDaysValid {
		t.Fatalf("parseDurationDays prefix = %d, %v", parsed, state)
	}
	for _, raw := range []string{"0", "366", "abc"} {
		value := raw
		if _, state := moderationParseDurationDays(&value); state != moderationDaysInvalid {
			t.Fatalf("parseDurationDays(%q) state = %v, want invalid", raw, state)
		}
	}
	timeoutCases := []struct {
		raw   any
		value int64
		state moderationTimeoutState
	}{
		{nil, 0, moderationTimeoutNull},
		{"  ", 0, moderationTimeoutNull},
		{"300", 300, moderationTimeoutValid},
		{" 604800 ", 604800, moderationTimeoutValid},
		{"1e2", 100, moderationTimeoutValid},
		{"0x10", 16, moderationTimeoutValid},
		{"0", 0, moderationTimeoutInvalid},
		{"-5", 0, moderationTimeoutInvalid},
		{"300abc", 0, moderationTimeoutInvalid},
		{"300.5", 0, moderationTimeoutInvalid},
		{"604801", 0, moderationTimeoutInvalid},
		{"ñandú", 0, moderationTimeoutInvalid},
	}
	for _, tc := range timeoutCases {
		value, state := moderationParseTimeoutSeconds(tc.raw)
		if value != tc.value || state != tc.state {
			t.Fatalf("parseTimeoutSeconds(%#v) = %d, %v; want %d, %v", tc.raw, value, state, tc.value, tc.state)
		}
	}
	for raw, want := range map[any]*bool{
		"true":    moderationBoolPointer(true),
		" FALSE ": moderationBoolPointer(false),
		"yes":     nil,
		"":        nil,
	} {
		got := moderationParseBooleanFlag(raw)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("parseBooleanFlag(%#v) = %v, want %v", raw, got, want)
		}
	}

	target, errText := moderationParsePermitArgs(nil)
	if errText != "" || target.Login != nil || target.Seconds != 60 {
		t.Fatalf("permit default = %+v, %q", target, errText)
	}
	target, errText = moderationParsePermitArgs([]string{"@@GoodUser", "120"})
	if errText != "" || target.Login == nil || *target.Login != "gooduser" || target.Seconds != 120 {
		t.Fatalf("permit user seconds = %+v, %q", target, errText)
	}
	target, errText = moderationParsePermitArgs([]string{"120"})
	if errText != "" || target.Login != nil || target.Seconds != 120 {
		t.Fatalf("permit seconds = %+v, %q", target, errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"0"}); errText != "Duration must be between 1 and 600 seconds." {
		t.Fatalf("permit 0 error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"601"}); errText != "Duration must be between 1 and 600 seconds." {
		t.Fatalf("permit 601 error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"gooduser", "0"}); errText != "Duration must be a number between 1 and 600 seconds." {
		t.Fatalf("permit user 0 error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"bad-login"}); errText != moderationPermitUsage() {
		t.Fatalf("permit bad login error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"a", "b", "c"}); errText != moderationPermitUsage() {
		t.Fatalf("permit too many error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"120", "alice"}); errText != moderationPermitUsage() {
		t.Fatalf("permit numeric first in two args error = %q", errText)
	}
	if _, errText = moderationParsePermitArgs([]string{"ñandú"}); errText != moderationPermitUsage() {
		t.Fatalf("permit multibyte login error = %q", errText)
	}
}

func moderationBoolPointer(value bool) *bool {
	return &value
}

func TestModerationPermissionGuardsAndBanSelf(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerModeration(registry, Adapters{}); err != nil {
		t.Fatalf("registerModeration: %v", err)
	}
	ctx := moderationTestContext(6)
	call := &ast.Call{Context: ctx}
	value, err := warnHandler(context.Background(), call, []ast.Value{"alice", "spam"})
	if err != nil || value != ast.BuildPermissionDeniedMessage("warn", 7, 6) {
		t.Fatalf("warn denied = %#v, %v", value, err)
	}
	value, err = clearChatHandler(context.Background(), call, nil)
	if err != nil || value != ast.BuildPermissionDeniedMessage("clear.chat", 7, 6) {
		t.Fatalf("clear.chat denied = %#v, %v", value, err)
	}
	value, err = emoteonlyHandler(context.Background(), call, nil)
	if err != nil || value != ast.BuildPermissionDeniedMessage("emoteonly", 7, 6) {
		t.Fatalf("emoteonly denied = %#v, %v", value, err)
	}
	value, err = banModHandler(context.Background(), call, []ast.Value{"bob", "300"})
	if err != nil || value != ast.BuildPermissionDeniedMessage("ban", 7, 6) {
		t.Fatalf("ban.mod inner denied = %#v, %v", value, err)
	}
	value, err = botModeHandler(context.Background(), call, []ast.Value{"status"})
	if err != nil || value != "" {
		t.Fatalf("bot.mode denied = %#v, %v", value, err)
	}
	// Streamer-authored contexts skip the inner permission gate.
	authored := moderationTestContext(1)
	authored.EnforceFunctionPermissions = false
	value = moderationDenyIfBelowLevel("permit", authored)
	if value != "" {
		t.Fatalf("authored deny = %q", value)
	}

	base := moderationTestContext(1)
	base.Authorization = &ast.Authorization{Origin: "authored"}
	base.UserID = "12345"
	base.EnforceFunctionPermissions = true
	deniedValue, _ := banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self authored denial = %#v", deniedValue)
	}
	base.Authorization.Origin = "llm"
	base.EnforceFunctionPermissions = false
	deniedValue, _ = banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self enforce=false denial = %#v", deniedValue)
	}
	base.EnforceFunctionPermissions = true
	base.UserID = "not-digits"
	deniedValue, _ = banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self nonnumeric denial = %#v", deniedValue)
	}
	base.UserID = "chan"
	deniedValue, _ = banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self broadcaster denial = %#v", deniedValue)
	}
	base.UserID = moderationBotAccountID
	deniedValue, _ = banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self bot denial = %#v", deniedValue)
	}
	base.UserID = "12345"
	base.UserLevel = 7
	deniedValue, _ = banSelfHandler(context.Background(), &ast.Call{Context: base}, nil)
	if deniedValue != "Error: self moderation requires a verified non-moderator chat message" {
		t.Fatalf("ban.self moderator denial = %#v", deniedValue)
	}
	base.UserLevel = 1
	value, err = banSelfHandler(context.Background(), &ast.Call{Context: base}, []ast.Value{"1", "2"})
	if err != nil || value != "Usage: $(ban.self [seconds])" {
		t.Fatalf("ban.self usage = %#v, %v", value, err)
	}
	value, err = banSelfHandler(context.Background(), &ast.Call{Context: base}, []ast.Value{"abc"})
	if err != nil || value != "Error: seconds must be an integer between 1 and 604800" {
		t.Fatalf("ban.self invalid seconds = %#v, %v", value, err)
	}
}

func TestModerationBanSelfAndBanHandlerSuccess(t *testing.T) {
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "users":
			login := call.query.Get("login")
			return moderationTestResponse(200, fmt.Sprintf(`{"data":[{"id":"u-%s","login":"%s","display_name":"%s"}]}`, login, login, login)), nil
		case call.method == http.MethodPost && call.path == "moderation/bans":
			return platform.HelixResponse{
				Status: 200,
				Header: http.Header{
					"Ratelimit-Remaining": []string{"9.5"},
					"Ratelimit-Reset":     []string{"1700000000"},
					"Retry-After":         []string{"3"},
				},
				Body: []byte(`{"data":[{"user_id":"u-alice","broadcaster_id":"chan","moderator_id":"698614112"}]}`),
			}, nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	clock := newModerationTestClock(1_700_000_000_000)
	env := moderationTestEnv(twitch, &moderationTestCache{client: newModerationTestRedis()}, clock)
	ctx := context.Background()

	authCtx := moderationTestContext(1)
	authCtx.Authorization = &ast.Authorization{Origin: "llm"}
	authCtx.EnforceFunctionPermissions = true
	authCtx.UserID = "12345"
	call := &ast.Call{Env: env, Context: authCtx}
	value, err := banSelfHandler(ctx, call, []ast.Value{"600"})
	if err != nil || value != "" {
		t.Fatalf("ban.self success = %#v, %v", value, err)
	}
	calls := twitch.recorded()
	banCall := calls[len(calls)-1]
	if banCall.auth.Kind != platform.TwitchAuthBot || banCall.path != "moderation/bans" ||
		banCall.query.Get("broadcaster_id") != "chan" || banCall.query.Get("moderator_id") != moderationBotAccountID {
		t.Fatalf("ban.self helix call = %+v", banCall)
	}
	body := moderationTestJSONBody(t, banCall.body)
	data, _ := body["data"].(map[string]any)
	if data["user_id"] != "12345" || data["duration"] != float64(600) || data["reason"] != "DimaBot AI channel rule violation" {
		t.Fatalf("ban.self body = %#v", body)
	}

	banCtx := moderationTestContext(7)
	banCallAST := &ast.Call{Env: env, Context: banCtx}
	value, err = banHandler(ctx, banCallAST, []ast.Value{"Alice", "300"})
	if err != nil || value != "" {
		t.Fatalf("ban success = %#v, %v", value, err)
	}
	calls = twitch.recorded()
	last := calls[len(calls)-1]
	if last.path != "moderation/bans" || last.method != http.MethodPost {
		t.Fatalf("ban request = %+v", last)
	}
	banBody := moderationTestJSONBody(t, last.body)
	banData, _ := banBody["data"].(map[string]any)
	if banData["duration"] != float64(300) {
		t.Fatalf("ban body = %#v", banBody)
	}
	result := moderationBan(ctx, env, "chan", "u-alice", moderationBotAccountID, nil, "")
	if result.Error {
		t.Fatalf("ban direct error = %+v", result)
	}
	if result.RateLimitRemaining == nil || *result.RateLimitRemaining != 9.5 ||
		result.RateLimitResetAt == nil || *result.RateLimitResetAt != 1700000000000 ||
		result.RetryAfterMs == nil || *result.RetryAfterMs != 3000 {
		t.Fatalf("ban rate headers = %+v", result)
	}
	// Provider error message is returned by banHandler; non-duration ban omits duration.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "users":
			return moderationTestResponse(200, `{"data":[{"id":"u-bob","login":"bob","display_name":"Bob"}]}`), nil
		case "moderation/bans":
			return moderationTestResponse(400, `{"error":"Bad Request","status":400,"message":"already banned"}`), nil
		default:
			return moderationTestResponse(404, `{}`), nil
		}
	}
	value, err = banHandler(ctx, banCallAST, []ast.Value{"bob"})
	if err != nil || value != "already banned" {
		t.Fatalf("ban provider error = %#v, %v", value, err)
	}
}

func TestModerationWarnHandlerAndUnicodeLength(t *testing.T) {
	reason := strings.Repeat("😀", 300)
	var warningBody map[string]any
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "users":
			return moderationTestResponse(200, `{"data":[{"id":"u1","login":"target","display_name":"Target"}]}`), nil
		case call.method == http.MethodPost && call.path == "moderation/warnings":
			warningBody = moderationTestJSONBody(t, call.body)
			return moderationTestResponse(200, `{}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	clock := newModerationTestClock(1_700_000_000_000)
	env := moderationTestEnv(twitch, &moderationTestCache{client: newModerationTestRedis()}, clock)
	ctx := moderationTestContext(7)
	call := &ast.Call{Env: env, Context: ctx}
	value, err := warnHandler(context.Background(), call, []ast.Value{"@Target", reason})
	if err != nil || value != "" {
		t.Fatalf("warn multibyte success = %#v, %v", value, err)
	}
	data, _ := warningBody["data"].(map[string]any)
	if data["user_id"] != "u1" || data["reason"] != reason {
		t.Fatalf("warn body = %#v", warningBody)
	}
	calls := twitch.recorded()
	warnCall := calls[len(calls)-1]
	if warnCall.query.Get("broadcaster_id") != "chan" || warnCall.query.Get("moderator_id") != moderationBotAccountID ||
		warnCall.auth.Kind != platform.TwitchAuthBot {
		t.Fatalf("warn helix call = %+v", warnCall)
	}
	tooLong := strings.Repeat("ñ", 501)
	value, err = warnHandler(context.Background(), call, []ast.Value{"target", tooLong})
	if err != nil || value != "warn: reason must be at most 500 characters" {
		t.Fatalf("warn >500 runes = %#v, %v", value, err)
	}
	value, err = warnHandler(context.Background(), call, []ast.Value{"target"})
	if err != nil || value != "Usage: $(warn username reason)" {
		t.Fatalf("warn usage = %#v, %v", value, err)
	}
	// Provider error maps to warn: message; lookup failure maps to warn: message.
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.path == "users" {
			return moderationTestResponse(200, `{"data":[{"id":"u1","login":"target","display_name":"Target"}]}`), nil
		}
		return moderationTestResponse(400, `{"error":"Bad Request","message":"bad warn"}`), nil
	}
	value, err = warnHandler(context.Background(), call, []ast.Value{"target", "reason"})
	if err != nil || value != "warn: bad warn" {
		t.Fatalf("warn provider error = %#v, %v", value, err)
	}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `{"data":[]}`), nil
	}
	value, err = warnHandler(context.Background(), call, []ast.Value{"missing", "reason"})
	if err != nil || value != "warn: User not found" {
		t.Fatalf("warn user missing = %#v, %v", value, err)
	}
}

func TestModerationPermitHandlerAndCacheKeys(t *testing.T) {
	redisFake := newModerationTestRedis()
	clock := newModerationTestClock(1_700_000_000_000)
	env := moderationTestEnv(&moderationTestTwitch{}, &moderationTestCache{client: redisFake}, clock)
	ctx := moderationTestContext(8)
	call := &ast.Call{Env: env, Context: ctx}
	value, err := permitHandler(context.Background(), call, []ast.Value{"@@GoodUser", "120"})
	if err != nil || value != "@gooduser has been permitted to bypass moderation filters for 120 seconds" {
		t.Fatalf("permit user = %#v, %v", value, err)
	}
	key := "moderation:chan:permit:user:gooduser"
	if redisFake.values[key] != strconv.FormatInt(1_700_000_000_000+120000, 10) || redisFake.ttls[key] != 120*time.Second {
		t.Fatalf("permit user cache = %q ttl %v", redisFake.values[key], redisFake.ttls[key])
	}
	ctx.Argument = "120"
	value, err = permitHandler(context.Background(), call, nil)
	if err != nil || value != "Everyone has been permitted to bypass moderation filters for 120 seconds" {
		t.Fatalf("permit channel = %#v, %v", value, err)
	}
	channelKey := "moderation:chan:permit:channel"
	if redisFake.values[channelKey] != strconv.FormatInt(1_700_000_000_000+120000, 10) || redisFake.ttls[channelKey] != 120*time.Second {
		t.Fatalf("permit channel cache = %q ttl %v", redisFake.values[channelKey], redisFake.ttls[channelKey])
	}
	ctx.Argument = ""
	value, err = permitHandler(context.Background(), call, nil)
	if err != nil || value != "Everyone has been permitted to bypass moderation filters for 60 seconds" {
		t.Fatalf("permit default = %#v, %v", value, err)
	}
	failing := moderationTestEnv(&moderationTestTwitch{}, &moderationTestCache{err: errors.New("cache down")}, clock)
	value, err = permitHandler(context.Background(), &ast.Call{Env: failing, Context: ctx}, []ast.Value{"alice"})
	if err != nil || value != "Failed to grant permit" {
		t.Fatalf("permit cache failure = %#v, %v", value, err)
	}
}

func TestModerationRestoreJobSchedulingAndProcessing(t *testing.T) {
	redisFake := newModerationTestRedis()
	ctx := context.Background()
	redisFake.SAdd(ctx, "twitch:chan:moderators:ids", "u-mod")
	clock := newModerationTestClock(1_700_000_000_000)
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "users" && call.query.Get("login") == "badmod":
			return moderationTestResponse(200, `{"data":[{"id":"u-mod","login":"badmod","display_name":"Bad Mod"}]}`), nil
		case call.method == http.MethodGet && call.path == "users" && call.query.Get("id") == "u-mod":
			return moderationTestResponse(200, `{"data":[{"id":"u-mod","login":"badmod","display_name":"Bad Mod"}]}`), nil
		case call.method == http.MethodDelete && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodPost && call.path == "moderation/moderators":
			return moderationTestResponse(204, ``), nil
		case call.method == http.MethodGet && call.path == "moderation/moderators":
			return moderationTestResponse(200, `{"data":[]}`), nil
		case call.method == http.MethodPost && call.path == "moderation/bans":
			return moderationTestResponse(200, `{"data":[{"user_id":"u-mod"}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	astContext := moderationTestContext(10)
	call := &ast.Call{Env: env, Context: astContext}
	value, err := banModHandler(ctx, call, []ast.Value{"badmod", "900", "true"})
	if err != nil || value != "" {
		t.Fatalf("ban.mod restore = %#v, %v", value, err)
	}
	queue := redisFake.zsets[moderationRemodQueueKey]
	if len(queue) != 1 {
		t.Fatalf("restore queue = %#v", queue)
	}
	var jobID string
	var scheduledAt int64
	for id, score := range queue {
		jobID = id
		scheduledAt = int64(score)
	}
	if scheduledAt != 1_700_000_000_000+905000 || !strings.HasPrefix(jobID, "chan:u-mod:1700000000000:") {
		t.Fatalf("restore job id=%q score=%d", jobID, scheduledAt)
	}
	raw := redisFake.values[moderationRemodDataKeyPrefix+jobID]
	var job moderationRestoreJob
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		t.Fatalf("unmarshal restore data: %v raw=%q", err, raw)
	}
	if job.JobID != jobID || job.ChannelID != "chan" || job.UserID != "u-mod" || job.UserLogin != "badmod" ||
		job.Attempts != 0 || job.ExecuteAt != scheduledAt {
		t.Fatalf("restore job = %+v", job)
	}
	if redisFake.ttls[moderationRemodDataKeyPrefix+jobID] != 691200*time.Second {
		t.Fatalf("restore ttl = %v", redisFake.ttls[moderationRemodDataKeyPrefix+jobID])
	}
	// Before due, processing leaves the job queued.
	if err := ProcessModerationRestoreJobs(ctx, env); err != nil {
		t.Fatalf("process before due: %v", err)
	}
	if len(redisFake.zsets[moderationRemodQueueKey]) != 1 {
		t.Fatalf("job processed early: %#v", redisFake.zsets[moderationRemodQueueKey])
	}
	clock.Advance(906 * time.Second)
	if err := ProcessModerationRestoreJobs(ctx, env); err != nil {
		t.Fatalf("process due job: %v", err)
	}
	if len(redisFake.zsets[moderationRemodQueueKey]) != 0 || redisFake.values[moderationRemodDataKeyPrefix+jobID] != "" {
		t.Fatalf("due restore job not cleared: queue=%#v data=%q", redisFake.zsets[moderationRemodQueueKey], redisFake.values[moderationRemodDataKeyPrefix+jobID])
	}
	sawAdd := false
	for _, recorded := range twitch.recorded() {
		if recorded.method == http.MethodPost && recorded.path == "moderation/moderators" &&
			recorded.query.Get("user_id") == "u-mod" {
			sawAdd = true
		}
	}
	if !sawAdd {
		t.Fatal("restore job did not call addModerator")
	}
}

func TestModerationRestoreRetriesAndFailure(t *testing.T) {
	ctx := context.Background()
	redisFake := newModerationTestRedis()
	clock := newModerationTestClock(1_700_000_000_000)
	redisFake.SAdd(ctx, "twitch:chan:moderators:ids", "someone-else")
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.path == "moderation/moderators" && call.method == http.MethodPost {
			return moderationTestResponse(500, `{"error":"server","message":"fail"}`), nil
		}
		return moderationTestResponse(404, `{"message":"unexpected"}`), nil
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	job := moderationRestoreJob{
		JobID:     "job1",
		ChannelID: "chan",
		UserID:    "u1",
		UserLogin: "user1",
		Attempts:  0,
		ExecuteAt: 1_700_000_000_000,
	}
	encoded, _ := json.Marshal(job)
	redisFake.values[moderationRemodDataKeyPrefix+"job1"] = string(encoded)
	redisFake.zsets[moderationRemodQueueKey] = map[string]float64{"job1": float64(job.ExecuteAt)}
	if err := ProcessModerationRestoreJobs(ctx, env); err != nil {
		t.Fatalf("process retry: %v", err)
	}
	retriedRaw := redisFake.values[moderationRemodDataKeyPrefix+"job1"]
	var retried moderationRestoreJob
	if err := json.Unmarshal([]byte(retriedRaw), &retried); err != nil {
		t.Fatalf("unmarshal retried: %v", err)
	}
	if retried.Attempts != 1 || retried.ExecuteAt != job.ExecuteAt+30000 ||
		redisFake.zsets[moderationRemodQueueKey]["job1"] != float64(job.ExecuteAt+30000) {
		t.Fatalf("retry job = %+v queue=%#v", retried, redisFake.zsets[moderationRemodQueueKey])
	}
	// Fifth failure removes the job without requeueing.
	redisFake.zsets[moderationRemodQueueKey] = map[string]float64{"job4": float64(job.ExecuteAt)}
	job.JobID = "job4"
	job.Attempts = 4
	encoded, _ = json.Marshal(job)
	redisFake.values[moderationRemodDataKeyPrefix+"job4"] = string(encoded)
	if err := ProcessModerationRestoreJobs(ctx, env); err != nil {
		t.Fatalf("process exhausted: %v", err)
	}
	if _, exists := redisFake.values[moderationRemodDataKeyPrefix+"job4"]; exists {
		t.Fatal("exhausted restore job data was not deleted")
	}
	if _, exists := redisFake.zsets[moderationRemodQueueKey]["job4"]; exists {
		t.Fatal("exhausted restore job was requeued")
	}
	// Schedule failure surfaces the exact baseline string and does not queue.
	twitch2 := &moderationTestTwitch{}
	twitch2.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.path == "users":
			return moderationTestResponse(200, `{"data":[{"id":"u2","login":"usermod","display_name":"User Mod"}]}`), nil
		case call.path == "moderation/moderators" && call.method == http.MethodDelete:
			return moderationTestResponse(204, ``), nil
		case call.path == "moderation/bans":
			return moderationTestResponse(200, `{"data":[{}]}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	// Use a cache wrapper whose client fails only Set after the role check.
	failingRedis := newModerationTestRedis()
	failingRedis.sets["twitch:chan:moderators:ids"] = map[string]struct{}{"u2": {}}
	failingRedis.setErr = errors.New("set failed")
	env2 := moderationTestEnv(twitch2, &moderationTestCache{client: failingRedis}, clock)
	value, err := banModHandler(ctx, &ast.Call{Env: env2, Context: moderationTestContext(10)}, []ast.Value{"usermod", "900", "true"})
	if err != nil || value != "Timeout applied, but failed to schedule moderator restore" {
		t.Fatalf("ban.mod schedule failure = %#v, %v", value, err)
	}
	if len(failingRedis.zsets[moderationRemodQueueKey]) != 0 {
		t.Fatalf("failed schedule queued job: %#v", failingRedis.zsets[moderationRemodQueueKey])
	}
}

func TestModerationOrdinaryViewerNotRestored(t *testing.T) {
	ctx := context.Background()
	redisFake := newModerationTestRedis()
	redisFake.sets["twitch:chan:moderators:ids"] = map[string]struct{}{"someone": {}}
	clock := newModerationTestClock(1_700_000_000_000)
	twitch := &moderationTestTwitch{}
	sawDelete := false
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.path == "users":
			return moderationTestResponse(200, `{"data":[{"id":"u-viewer","login":"viewer","display_name":"Viewer"}]}`), nil
		case call.path == "moderation/bans":
			return moderationTestResponse(200, `{"data":[{}]}`), nil
		case call.path == "moderation/moderators" && call.method == http.MethodDelete:
			sawDelete = true
			return moderationTestResponse(204, ``), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	value, err := banModHandler(ctx, &ast.Call{Env: env, Context: moderationTestContext(10)}, []ast.Value{"viewer", "900", "true"})
	if err != nil || value != "" {
		t.Fatalf("ban.mod viewer = %#v, %v", value, err)
	}
	if sawDelete {
		t.Fatal("ban.mod removed moderator status from ordinary viewer")
	}
	if len(redisFake.zsets[moderationRemodQueueKey]) != 0 {
		t.Fatalf("ordinary viewer queued restore: %#v", redisFake.zsets[moderationRemodQueueKey])
	}
	// ban.mod validation errors.
	value, err = banModHandler(ctx, &ast.Call{Env: env, Context: moderationTestContext(8)}, []ast.Value{"@user", "0"})
	if err != nil || value != moderationUsageError("Invalid seconds value") {
		t.Fatalf("ban.mod invalid seconds = %#v, %v", value, err)
	}
	value, err = banModHandler(ctx, &ast.Call{Env: env, Context: moderationTestContext(8)}, []ast.Value{"user", "30", "maybe"})
	if err != nil || value != moderationUsageError("return_mod must be true or false") {
		t.Fatalf("ban.mod invalid flag = %#v, %v", value, err)
	}
	value, err = banModHandler(ctx, &ast.Call{Env: env, Context: moderationTestContext(8)}, []ast.Value{"user", "", "true"})
	if err != nil || value != moderationUsageError("return_mod=true requires a valid timeout seconds value") {
		t.Fatalf("ban.mod flag without timeout = %#v, %v", value, err)
	}
	value, err = banModHandler(ctx, &ast.Call{Env: env, Context: moderationTestContext(8)}, nil)
	if err != nil || value != moderationUsageError("Missing target user") {
		t.Fatalf("ban.mod missing user = %#v, %v", value, err)
	}
}

func moderationTestBSONMap(value any) map[string]any {
	switch typed := value.(type) {
	case bson.M:
		return map[string]any(typed)
	case map[string]any:
		return typed
	default:
		return nil
	}
}

func TestModerationUpdateBuilders(t *testing.T) {
	now := time.Date(2026, 1, 31, 23, 15, 0, 0, time.UTC)
	update := moderationVIPUpdate("chan", "u1", "alice", "Streamer", 7, now)
	set := moderationTestBSONMap(update["$set"])
	if set["username"] != "alice" || set["channel"] != "Streamer" || set["vip"] != true || set["duration"] != int64(7) {
		t.Fatalf("vip set = %#v", set)
	}
	expireDate := moderationTestBSONMap(set["expireDate"])
	if expireDate["day"] != 7 || expireDate["month"] != 1 || expireDate["year"] != 2026 {
		t.Fatalf("vip expireDate = %#v", set["expireDate"])
	}
	date := moderationTestBSONMap(set["date"])
	if date["day"] != 31 || date["month"] != 0 || date["year"] != 2026 {
		t.Fatalf("vip date = %#v", set["date"])
	}
	expireAt, ok := set["expireTimestamp"].(time.Time)
	if !ok || !expireAt.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("vip expireTimestamp = %#v", set["expireTimestamp"])
	}
	insert := moderationTestBSONMap(update["$setOnInsert"])
	if createdAt, ok := insert["createdAt"].(time.Time); !ok || !createdAt.Equal(now) {
		t.Fatalf("vip createdAt = %#v", insert)
	}
	tempExpire := now.Add(30 * 24 * time.Hour)
	tempUpdate := moderationTemporaryModeratorUpdate("chan", "u2", "bob", "Streamer", 30, tempExpire, now)
	tempSet := moderationTestBSONMap(tempUpdate["$set"])
	if tempSet["username"] != "bob" || tempSet["channel"] != "Streamer" || tempSet["durationDays"] != int64(30) {
		t.Fatalf("temp mod set = %#v", tempSet)
	}
	if got, ok := tempSet["expireTimestamp"].(time.Time); !ok || !got.Equal(tempExpire) {
		t.Fatalf("temp mod expire = %#v", tempSet["expireTimestamp"])
	}
	if err := moderationSaveVIP(context.Background(), &platform.Env{}, "chan", "u1", "alice", "Streamer", 7, now); err == nil {
		t.Fatal("moderationSaveVIP without Mongo should fail")
	}
	if err := moderationSaveTemporaryModerator(context.Background(), &platform.Env{}, "chan", "u2", "bob", "Streamer", 30, tempExpire, now); err == nil {
		t.Fatal("moderationSaveTemporaryModerator without Mongo should fail")
	}
}

func TestDefenseTriggerAttackWithFakeDeps(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000).UTC()
	clock := newModerationTestClock(now.UnixMilli())
	baseNow := func() time.Time { return clock.Now() }

	fake := &defenseTestDeps{nowFn: baseNow}
	if err := defenseTriggerAttack(context.Background(), fake, "chan", "login", "Name"); err != nil {
		t.Fatalf("defenseTriggerAttack manual: %v", err)
	}
	if fake.findAt != now.UnixMilli() || fake.enqueued == nil {
		t.Fatalf("manual trigger calls = %+v", fake)
	}
	if fake.projectMutation.Type != "manual" || !fake.projectMutation.PreserveExpiry ||
		fake.projectMutation.State == nil || fake.projectMutation.State.Mode != "attack" ||
		fake.projectMutation.State.ExpiresAt != now.UnixMilli()+60000 ||
		fake.projectMutation.State.LastTransitionReason != "manual_attack_command" ||
		fake.projectMutation.State.ManualEventID != fake.enqueued.EventID ||
		!strings.HasPrefix(fake.enqueued.EventID, "chan:manual-attack:1700000000000:") {
		t.Fatalf("manual mutation = %+v enqueued=%+v", fake.projectMutation, fake.enqueued)
	}
	if fake.enqueued.ChannelLogin != "state-login" || fake.enqueued.ChannelName != "state-name" || fake.enqueued.TriggeredAt != now.UnixMilli() {
		t.Fatalf("manual enqueue = %+v", fake.enqueued)
	}

	// Unchanged projection does not enqueue.
	fake = &defenseTestDeps{nowFn: baseNow, projectUnchanged: true}
	if err := defenseTriggerAttack(context.Background(), fake, "chan", "", ""); err != nil {
		t.Fatalf("defenseTriggerAttack unchanged: %v", err)
	}
	if fake.enqueued != nil {
		t.Fatalf("unchanged projection enqueued %+v", fake.enqueued)
	}

	// Active raid session requests raid bans instead of manual attack.
	fake = &defenseTestDeps{nowFn: baseNow, session: &raids.RaidSession{
		ID:        "session1",
		ExpiresAt: now.Add(time.Minute),
	}}
	if err := defenseTriggerAttack(context.Background(), fake, "chan", "", ""); err != nil {
		t.Fatalf("defenseTriggerAttack raid: %v", err)
	}
	if fake.requested == nil || fake.requested.ChannelID != "chan" || fake.requested.SessionID != "session1" ||
		fake.requested.ActorID != "authorized-command" || fake.requested.UserID != "" ||
		!fake.requested.IncludeFuture || fake.requested.Origin != "live" ||
		len(fake.requested.RequestID) != 36 {
		t.Fatalf("raid request = %+v", fake.requested)
	}
	if fake.enqueued != nil || fake.projectMutation.Type != "" {
		t.Fatalf("raid request also manual path: %+v", fake)
	}

	// Expired session falls through to manual attack.
	fake = &defenseTestDeps{nowFn: baseNow, session: &raids.RaidSession{
		ID:        "session-expired",
		ExpiresAt: now.Add(-time.Second),
	}}
	if err := defenseTriggerAttack(context.Background(), fake, "chan", "", ""); err != nil {
		t.Fatalf("defenseTriggerAttack expired session: %v", err)
	}
	if fake.enqueued == nil || fake.requested != nil {
		t.Fatalf("expired session path = %+v", fake)
	}

	// Error propagation from each dependency.
	boom := errors.New("boom")
	for name, deps := range map[string]*defenseTestDeps{
		"find":    {nowFn: baseNow, findErr: boom},
		"project": {nowFn: baseNow, projectErr: boom},
		"enqueue": {nowFn: baseNow, enqueueErr: boom},
		"request": {nowFn: baseNow, sessionExpiresIn: time.Minute, requestErr: boom},
	} {
		if deps.nowFn == nil {
			deps.nowFn = baseNow
		}
		if err := defenseTriggerAttack(context.Background(), deps, "chan", "", ""); !errors.Is(err, boom) {
			t.Fatalf("%s error = %v, want boom", name, err)
		}
	}
}

type defenseTestEnqueue struct {
	EventID      string
	ChannelID    string
	ChannelLogin string
	ChannelName  string
	TriggeredAt  int64
}

type defenseTestRequest struct {
	ChannelID     string
	SessionID     string
	ActorID       string
	RequestID     string
	UserID        string
	IncludeFuture bool
	Origin        string
}

type defenseTestDeps struct {
	nowFn            func() time.Time
	session          *raids.RaidSession
	sessionExpiresIn time.Duration
	findErr          error
	findAt           int64
	projectMutation  raids.StateMutation
	projectUnchanged bool
	projectErr       error
	enqueueErr       error
	enqueued         *defenseTestEnqueue
	requested        *defenseTestRequest
	requestErr       error
}

func (d *defenseTestDeps) now() time.Time { return d.nowFn() }

func (d *defenseTestDeps) findRaidSession(_ context.Context, _ string, atMs int64, _ time.Time) (*raids.RaidSession, error) {
	d.findAt = atMs
	if d.sessionExpiresIn != 0 {
		expires := d.now().Add(d.sessionExpiresIn)
		session := &raids.RaidSession{ID: "session-auto", ExpiresAt: expires}
		if d.session != nil {
			copy := *d.session
			session = &copy
			session.ExpiresAt = expires
		}
		return session, d.findErr
	}
	return d.session, d.findErr
}

func (d *defenseTestDeps) requestRaidBans(_ context.Context, channelID, sessionID, actorID, requestID, userID string, includeFuture bool, origin string) (*raids.RaidRequest, error) {
	d.requested = &defenseTestRequest{
		ChannelID: channelID, SessionID: sessionID, ActorID: actorID,
		RequestID: requestID, UserID: userID, IncludeFuture: includeFuture, Origin: origin,
	}
	return &raids.RaidRequest{ID: requestID}, d.requestErr
}

func (d *defenseTestDeps) projectState(_ context.Context, _ string, mutation raids.StateMutation) (raids.ProjectStateResult, error) {
	d.projectMutation = mutation
	if d.projectErr != nil {
		return raids.ProjectStateResult{}, d.projectErr
	}
	if d.projectUnchanged {
		return raids.ProjectStateResult{Changed: false, State: mutation.State}, nil
	}
	if mutation.State == nil {
		return raids.ProjectStateResult{}, nil
	}
	copy := *mutation.State
	copy.ChannelLogin = "state-login"
	copy.ChannelName = "state-name"
	return raids.ProjectStateResult{Changed: true, State: &copy}, nil
}

func (d *defenseTestDeps) enqueueManualAttack(_ context.Context, eventID, channelID, channelLogin, channelName string, triggeredAt int64) error {
	d.enqueued = &defenseTestEnqueue{
		EventID: eventID, ChannelID: channelID, ChannelLogin: channelLogin,
		ChannelName: channelName, TriggeredAt: triggeredAt,
	}
	return d.enqueueErr
}

func (d *defenseTestDeps) getStatus(_ context.Context, _ string) (*raids.FollowDefenseState, error) {
	return nil, nil
}

func TestDefenseStatusHandler(t *testing.T) {
	const nowMs = int64(1_700_000_000_000)
	clock := newModerationTestClock(nowMs)
	redisFake := newModerationTestRedis()
	env := moderationTestEnv(&moderationTestTwitch{}, &moderationTestCache{client: redisFake}, clock)
	stateKey := "twitch:chan:follow-defense:state"
	astContext := moderationTestContext(7)
	call := &ast.Call{Env: env, Context: astContext}

	redisFake.values[stateKey] = fmt.Sprintf(`{"mode":"attack","expiresAt":%d}`, nowMs+1500)
	value, err := botModeHandler(context.Background(), call, []ast.Value{"status"})
	if err != nil || value != "Follow defense mode: attack. 2s remaining." {
		t.Fatalf("bot.mode attack status = %#v, %v", value, err)
	}
	redisFake.values[stateKey] = fmt.Sprintf(`{"mode":"silent","expiresAt":%d}`, nowMs-5000)
	value, err = botModeHandler(context.Background(), call, []ast.Value{"status"})
	if err != nil || value != "Follow defense mode: silent. 0s remaining." {
		t.Fatalf("bot.mode expired status = %#v, %v", value, err)
	}
	redisFake.values[stateKey] = `{"mode":"normal","expiresAt":0}`
	value, err = botModeHandler(context.Background(), call, []ast.Value{"status"})
	if err != nil || value != "Follow defense is normal." {
		t.Fatalf("bot.mode normal = %#v, %v", value, err)
	}
	delete(redisFake.values, stateKey)
	astContext.Argument = " STATUS "
	value, err = botModeHandler(context.Background(), call, nil)
	if err != nil || value != "Follow defense is normal." {
		t.Fatalf("bot.mode argument fallback = %#v, %v", value, err)
	}
	value, err = botModeHandler(context.Background(), call, []ast.Value{"unknown"})
	if err != nil || value != "Usage: $(bot.mode attack) or $(bot.mode status)" {
		t.Fatalf("bot.mode usage = %#v, %v", value, err)
	}
	// Streamer-authored contexts skip the handler's defense permission gate.
	authored := moderationTestContext(1)
	authored.EnforceFunctionPermissions = false
	value, err = botModeHandler(context.Background(), &ast.Call{Env: env, Context: authored}, []ast.Value{"status"})
	if err != nil || value != "Follow defense is normal." {
		t.Fatalf("bot.mode authored = %#v, %v", value, err)
	}
	// Cache error surfaces as an error (baseline rejected promise).
	redisFake.getErr = errors.New("cache down")
	if _, err = botModeHandler(context.Background(), call, []ast.Value{"status"}); err == nil {
		t.Fatal("bot.mode status cache error did not fail")
	}
}
