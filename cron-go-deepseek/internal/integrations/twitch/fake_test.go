package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	sleeps    []time.Duration
	sleepHook func(context.Context, time.Duration) error
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	_ = c.Sleep(context.Background(), d)
	ch <- c.Now()
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	hook := c.sleepHook
	c.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, d); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.now = c.now.Add(d)
		c.sleeps = append(c.sleeps, d)
	}
	return nil
}

func (c *fakeClock) setSleepHook(hook func(context.Context, time.Duration) error) {
	c.mu.Lock()
	c.sleepHook = hook
	c.mu.Unlock()
}

func (c *fakeClock) sleepValues() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeLogger struct {
	mu      sync.Mutex
	entries []logEntry
}

func (l *fakeLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	frozen := make(map[string]any, len(fields))
	for key, value := range fields {
		frozen[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, logEntry{
		level:   level,
		worker:  worker,
		message: message,
		fields:  frozen,
		opt:     opt,
	})
	l.mu.Unlock()
	return nil
}

func (l *fakeLogger) snapshot() []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]logEntry, len(l.entries))
	copy(out, l.entries)
	return out
}

func (l *fakeLogger) serialized() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	encoded, _ := json.Marshal(l.entries)
	return string(encoded)
}

type recordedRequest struct {
	method string
	url    string
	header http.Header
	body   []byte
}

type fakeDoer struct {
	mu      sync.Mutex
	calls   []recordedRequest
	handler func(req *http.Request, body []byte) (*http.Response, error)
}

func (d *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	d.mu.Lock()
	d.calls = append(d.calls, recordedRequest{
		method: req.Method,
		url:    req.URL.String(),
		header: req.Header.Clone(),
		body:   append([]byte(nil), body...),
	})
	handler := d.handler
	d.mu.Unlock()
	if handler == nil {
		return nil, errors.New("unexpected HTTP request")
	}
	return handler(req, append([]byte(nil), body...))
}

func (d *fakeDoer) snapshot() []recordedRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]recordedRequest, len(d.calls))
	copy(out, d.calls)
	return out
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func platformTwitchAuthApp() platform.TwitchAuth {
	return platform.TwitchAuth{Kind: platform.TwitchAuthApp}
}

func platformTwitchAuthBot() platform.TwitchAuth {
	return platform.TwitchAuth{Kind: platform.TwitchAuthBot}
}

func platformTwitchAuthModerator() platform.TwitchAuth {
	return platform.TwitchAuth{Kind: platform.TwitchAuthModerator}
}

func platformTwitchAuthStreamer(channelID, rejectedAccessToken string) platform.TwitchAuth {
	return platform.TwitchAuth{
		Kind:                platform.TwitchAuthStreamer,
		ChannelID:           channelID,
		RejectedAccessToken: rejectedAccessToken,
	}
}

func countString(values []string, target string) int {
	count := 0
	for _, value := range values {
		if value == target {
			count++
		}
	}
	return count
}

type fakeCacheProvider struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	err     error
	callers []string
}

func (p *fakeCacheProvider) Client(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.callers = append(p.callers, caller)
	p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	return p.client, nil
}

func (p *fakeCacheProvider) callerNames() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.callers...)
}

type redisEvalCall struct {
	script string
	keys   []string
	args   []string
}

type fakeCacheClient struct {
	redis.UniversalClient

	mu         sync.Mutex
	values     map[string]string
	hashes     map[string]map[string]string
	sets       map[string]map[string]bool
	ttls       map[string]time.Duration
	setCalls   []string
	setNXKeys  []string
	hsetFields map[string]map[string]string
	evals      []redisEvalCall
	scanCalls  []string
	delCalls   []string
	saddCalls  []string
	hsetErr    error
	delErr     error
}

func newFakeCacheClient() *fakeCacheClient {
	return &fakeCacheClient{
		values:     map[string]string{},
		hashes:     map[string]map[string]string{},
		sets:       map[string]map[string]bool{},
		ttls:       map[string]time.Duration{},
		hsetFields: map[string]map[string]string{},
	}
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

func copyHash(hash map[string]string) map[string]string {
	if hash == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(hash))
	for key, value := range hash {
		out[key] = value
	}
	return out
}

func (f *fakeCacheClient) Get(ctx context.Context, key string) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.values[key]
	if !ok {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (f *fakeCacheClient) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	f.values[key] = stringValue(value)
	f.setCalls = append(f.setCalls, key)
	if expiration > 0 {
		f.ttls[key] = expiration
	} else {
		delete(f.ttls, key)
	}
	f.mu.Unlock()
	cmd.SetVal("OK")
	return cmd
}

func (f *fakeCacheClient) SetNX(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, existsValue := f.values[key]
	_, existsHash := f.hashes[key]
	_, existsSet := f.sets[key]
	f.setNXKeys = append(f.setNXKeys, key)
	if existsValue || existsHash || existsSet {
		cmd.SetVal(false)
		return cmd
	}
	f.values[key] = stringValue(value)
	if expiration > 0 {
		f.ttls[key] = expiration
	}
	cmd.SetVal(true)
	return cmd
}

func (f *fakeCacheClient) HGet(ctx context.Context, key, field string) *redis.StringCmd {
	cmd := redis.NewStringCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	hash, ok := f.hashes[key]
	if !ok {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	value, found := hash[field]
	if !found {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (f *fakeCacheClient) HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd {
	cmd := redis.NewMapStringStringCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd.SetVal(copyHash(f.hashes[key]))
	return cmd
}

func (f *fakeCacheClient) HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hsetErr != nil {
		cmd.SetErr(f.hsetErr)
		return cmd
	}
	hash, ok := f.hashes[key]
	if !ok {
		hash = map[string]string{}
		f.hashes[key] = hash
	}
	fields := f.hsetFields[key]
	if fields == nil {
		fields = map[string]string{}
		f.hsetFields[key] = fields
	}
	if len(values) == 1 {
		if mapping, ok := values[0].(map[string]interface{}); ok {
			keys := make([]string, 0, len(mapping))
			for field := range mapping {
				keys = append(keys, field)
			}
			sort.Strings(keys)
			for _, field := range keys {
				hash[field] = stringValue(mapping[field])
				fields[field] = hash[field]
			}
		}
	}
	added := int64(0)
	for index := 0; index+1 < len(values); index += 2 {
		field := stringValue(values[index])
		value := stringValue(values[index+1])
		if _, exists := hash[field]; !exists {
			added++
		}
		hash[field] = value
		fields[field] = value
	}
	cmd.SetVal(added)
	return cmd
}

func (f *fakeCacheClient) keyExistsLocked(key string) bool {
	if _, ok := f.values[key]; ok {
		return true
	}
	if _, ok := f.hashes[key]; ok {
		return true
	}
	if _, ok := f.sets[key]; ok {
		return true
	}
	return false
}

func (f *fakeCacheClient) Exists(ctx context.Context, keys ...string) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	count := int64(0)
	for _, key := range keys {
		if f.keyExistsLocked(key) {
			count++
		}
	}
	cmd.SetVal(count)
	return cmd
}

func (f *fakeCacheClient) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delErr != nil {
		f.delCalls = append(f.delCalls, keys...)
		cmd.SetErr(f.delErr)
		return cmd
	}
	removed := int64(0)
	for _, key := range keys {
		f.delCalls = append(f.delCalls, key)
		if _, ok := f.values[key]; ok {
			delete(f.values, key)
			removed++
		}
		if _, ok := f.hashes[key]; ok {
			delete(f.hashes, key)
			removed++
		}
		if _, ok := f.sets[key]; ok {
			delete(f.sets, key)
			removed++
		}
		delete(f.ttls, key)
	}
	cmd.SetVal(removed)
	return cmd
}

func (f *fakeCacheClient) SAdd(ctx context.Context, key string, members ...interface{}) *redis.IntCmd {
	cmd := redis.NewIntCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	set, ok := f.sets[key]
	if !ok {
		set = map[string]bool{}
		f.sets[key] = set
	}
	added := int64(0)
	for _, member := range members {
		value := stringValue(member)
		f.saddCalls = append(f.saddCalls, key+":"+value)
		if !set[value] {
			added++
		}
		set[value] = true
	}
	cmd.SetVal(added)
	return cmd
}

func (f *fakeCacheClient) SMembers(ctx context.Context, key string) *redis.StringSliceCmd {
	cmd := redis.NewStringSliceCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	set := f.sets[key]
	members := make([]string, 0, len(set))
	for member := range set {
		members = append(members, member)
	}
	sort.Strings(members)
	cmd.SetVal(members)
	return cmd
}

func (f *fakeCacheClient) Scan(ctx context.Context, cursor uint64, match string, count int64) *redis.ScanCmd {
	cmd := redis.NewScanCmd(ctx, nil)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scanCalls = append(f.scanCalls, match)
	if cursor != 0 {
		cmd.SetVal([]string{}, 0)
		return cmd
	}
	keys := make([]string, 0)
	for key := range f.values {
		if matchSimpleGlob(match, key) {
			keys = append(keys, key)
		}
	}
	for key := range f.hashes {
		if matchSimpleGlob(match, key) {
			keys = append(keys, key)
		}
	}
	for key := range f.sets {
		if matchSimpleGlob(match, key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	cmd.SetVal(keys, 0)
	return cmd
}

func matchSimpleGlob(pattern, key string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == key
	}
	if !strings.HasPrefix(key, parts[0]) {
		return false
	}
	rest := key[len(parts[0]):]
	for index := 1; index < len(parts)-1; index++ {
		position := strings.Index(rest, parts[index])
		if position < 0 {
			return false
		}
		rest = rest[position+len(parts[index]):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

func (f *fakeCacheClient) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	cmd := redis.NewCmd(ctx)
	if err := ctx.Err(); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	stringArgs := make([]string, len(args))
	for index, arg := range args {
		stringArgs[index] = stringValue(arg)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evals = append(f.evals, redisEvalCall{
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]string(nil), stringArgs...),
	})
	switch script {
	case writePlanAccountScript:
		if len(keys) < 3 || len(stringArgs) < 1 {
			cmd.SetErr(errors.New("bad write plan account args"))
			return cmd
		}
		if fence, ok := f.values[keys[0]]; ok && fence > stringArgs[0] {
			cmd.SetVal(int64(0))
			return cmd
		}
		hash, ok := f.hashes[keys[1]]
		if !ok {
			hash = map[string]string{}
			f.hashes[keys[1]] = hash
		}
		for index := 1; index+1 < len(args); index += 2 {
			hash[stringArgs[index]] = stringArgs[index+1]
		}
		delete(f.values, keys[2])
		delete(f.hashes, keys[2])
		delete(f.sets, keys[2])
		cmd.SetVal(int64(1))
		return cmd
	case checkPlanAccountsScript:
		if len(keys) < 1 || len(stringArgs) < 1 {
			cmd.SetErr(errors.New("bad check plan accounts args"))
			return cmd
		}
		for index := 0; index < len(stringArgs)-1 && index < len(keys)-1; index++ {
			if fence, ok := f.values[keys[index]]; ok && fence > stringArgs[index] {
				cmd.SetVal(int64(0))
				return cmd
			}
		}
		publish := stringArgs[len(stringArgs)-1]
		if publish != "" {
			lastKey := keys[len(keys)-1]
			f.values[lastKey] = publish
			f.ttls[lastKey] = time.Hour
		}
		cmd.SetVal(int64(1))
		return cmd
	default:
		cmd.SetErr(errors.New("unexpected Lua script"))
		return cmd
	}
}

type tokenUpdate struct {
	id           string
	refreshToken any
	accessToken  any
	expiresAt    int64
}

type fakeStore struct {
	mu          sync.Mutex
	users       []bson.M
	updates     []tokenUpdate
	invalidated []string
	findUser    int
	findAll     int
	findErr     error
}

func (s *fakeStore) FindUsersWithTwitchAccounts(ctx context.Context, projection bson.M) ([]bson.M, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findAll++
	if s.findErr != nil {
		return nil, s.findErr
	}
	out := make([]bson.M, 0, len(s.users))
	for _, user := range s.users {
		if userHasTwitchAccount(user) {
			out = append(out, user)
		}
	}
	return out, nil
}

func (s *fakeStore) FindUserByAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findUser++
	if s.findErr != nil {
		return nil, s.findErr
	}
	for _, user := range s.users {
		if userAccountByID(user, id) != nil {
			return user, nil
		}
	}
	return nil, nil
}

func (s *fakeStore) FindUserByTwitchAccountID(ctx context.Context, id string, projection bson.M) (bson.M, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findUser++
	if s.findErr != nil {
		return nil, s.findErr
	}
	for _, user := range s.users {
		account := userAccountByID(user, id)
		if account != nil && doc.String(account, "type") == twitchAccountType {
			return user, nil
		}
	}
	return nil, nil
}

func (s *fakeStore) UpdateAccountTokens(ctx context.Context, id string, refreshToken, accessToken any, expiresAt int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, tokenUpdate{
		id:           id,
		refreshToken: refreshToken,
		accessToken:  accessToken,
		expiresAt:    expiresAt,
	})
	return nil
}

func (s *fakeStore) InvalidateAccountTokens(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidated = append(s.invalidated, id)
	return nil
}

func userHasTwitchAccount(user bson.M) bool {
	for _, item := range doc.Array(user, "accounts") {
		if doc.String(item, "type") == twitchAccountType && doc.String(item, "id") != "" {
			return true
		}
	}
	return false
}

func userAccountByID(user bson.M, id string) bson.M {
	for _, item := range doc.Array(user, "accounts") {
		account := doc.Map(item)
		if doc.String(account, "id") == id {
			return account
		}
	}
	return nil
}

func newTestFixture() (*platform.Env, *fakeClock, *fakeLogger, *fakeDoer, *fakeCacheClient, *fakeCacheProvider, *fakeStore) {
	clock := newFakeClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &fakeLogger{}
	doer := &fakeDoer{}
	cacheClient := newFakeCacheClient()
	cacheProvider := &fakeCacheProvider{client: cacheClient}
	store := &fakeStore{}
	env := &platform.Env{
		Name:   "twitch-test",
		Prefix: "twitch_test",
		Vars: platform.MapVars{
			"CLIENT_ID":     "client-1",
			"CLIENT_SECRET": "secret-1",
			"SECRET_KEY":    strings.Repeat("k", 32),
		},
		Clock: clock,
		Log:   logger,
		HTTP:  doer,
		Cache: cacheProvider,
	}
	client := New(env)
	client.store = store
	return env, clock, logger, doer, cacheClient, cacheProvider, store
}

func seedAccountHash(cache *fakeCacheClient, accountType, id string, fields map[string]string) {
	hash := map[string]string{
		"id":                     id,
		"name":                   "name-" + id,
		"email":                  id + "@example.com",
		"plan_tier":              "free",
		"plan_tier_until":        "",
		"polar_sh_customer_id":   "",
		"refresh_token":          "",
		"access_token":           "",
		"expires_at":             "2000000000",
		"actived":                "true",
		"chat_enabled":           "true",
		"has_permissions":        "true",
		"up_to_date_permissions": "true",
	}
	for key, value := range fields {
		hash[key] = value
	}
	cache.hashes[accountKeyPrefix+accountType+":"+id+accountKeySuffix] = hash
}

func assertNoCredentialsLogged(t *testing.T, logger *fakeLogger, secrets ...string) {
	t.Helper()
	text := logger.serialized()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(text, secret) {
			t.Fatalf("logs contain credential %q: %s", secret, text)
		}
	}
}

func decodeJSONBody[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode JSON body %q: %v", body, err)
	}
	return out
}
