package twitch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/core"
)

const (
	testClientID     = "test-client-id"
	testClientSecret = "test-client-secret-value"
	testSecretKey    = "0123456789abcdef0123456789abcdef"
)

var testEpoch = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// ---- cache ----

type fakeKV struct {
	mu      sync.Mutex
	strs    map[string]string
	ttl     map[string]time.Duration
	hashes  map[string]map[string]string
	sets    map[string]map[string]bool
	fail    map[string]error // operation name -> error
	onHGet  func(key, field string)
	onExist func(key string)
	calls   map[string]int
}

func newFakeKV() *fakeKV {
	return &fakeKV{strs: map[string]string{}, ttl: map[string]time.Duration{}, hashes: map[string]map[string]string{},
		sets: map[string]map[string]bool{}, fail: map[string]error{}, calls: map[string]int{}}
}

func (f *fakeKV) enter(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[op]++
	return f.fail[op]
}

func (f *fakeKV) Get(_ context.Context, key string) (string, bool, error) {
	if err := f.enter("Get"); err != nil {
		return "", false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.strs[key]
	return v, ok, nil
}

func (f *fakeKV) Set(_ context.Context, key, value string, ttl time.Duration) error {
	if err := f.enter("Set"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.strs[key] = value
	f.ttl[key] = ttl
	return nil
}

func (f *fakeKV) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	if err := f.enter("SetNX"); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.strs[key]; ok {
		return false, nil
	}
	f.strs[key] = value
	f.ttl[key] = ttl
	return true, nil
}

func (f *fakeKV) Del(_ context.Context, keys ...string) error {
	if err := f.enter("Del"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		delete(f.strs, k)
		delete(f.hashes, k)
		delete(f.sets, k)
	}
	return nil
}

func (f *fakeKV) Exists(_ context.Context, key string) (bool, error) {
	if err := f.enter("Exists"); err != nil {
		return false, err
	}
	if f.onExist != nil {
		f.onExist(key)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, s := f.strs[key]
	_, h := f.hashes[key]
	return s || h, nil
}

func (f *fakeKV) HGet(_ context.Context, key, field string) (string, bool, error) {
	if err := f.enter("HGet"); err != nil {
		return "", false, err
	}
	if f.onHGet != nil {
		f.onHGet(key, field)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.hashes[key][field]
	return v, ok, nil
}

func (f *fakeKV) HGetAll(_ context.Context, key string) (map[string]string, error) {
	if err := f.enter("HGetAll"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.hashes[key] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeKV) hsetLocked(key string, pairs []string) {
	h := f.hashes[key]
	if h == nil {
		h = map[string]string{}
		f.hashes[key] = h
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		h[pairs[i]] = pairs[i+1]
	}
}

func (f *fakeKV) HSet(_ context.Context, key string, pairs ...string) error {
	if err := f.enter("HSet"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hsetLocked(key, pairs)
	return nil
}

func (f *fakeKV) HDel(_ context.Context, key string, fields ...string) error {
	if err := f.enter("HDel"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, field := range fields {
		delete(f.hashes[key], field)
	}
	return nil
}

func (f *fakeKV) SAdd(_ context.Context, key string, members ...string) error {
	if err := f.enter("SAdd"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sets[key] == nil {
		f.sets[key] = map[string]bool{}
	}
	for _, m := range members {
		f.sets[key][m] = true
	}
	return nil
}

func (f *fakeKV) SRem(_ context.Context, key string, members ...string) error {
	if err := f.enter("SRem"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range members {
		delete(f.sets[key], m)
	}
	return nil
}

func (f *fakeKV) SMembers(_ context.Context, key string) ([]string, error) {
	if err := f.enter("SMembers"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for m := range f.sets[key] {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeKV) ScanKeys(_ context.Context, pattern string) ([]string, error) {
	if err := f.enter("ScanKeys"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.hashes {
		if ok, _ := path.Match(pattern, k); ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeKV) CompareAndDelete(_ context.Context, key, value string) error {
	if err := f.enter("CompareAndDelete"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.strs[key] == value {
		delete(f.strs, key)
	}
	return nil
}

func (f *fakeKV) WritePlanAccount(_ context.Context, fenceKey, dataKey, listKey, version string, pairs []string) (bool, error) {
	if err := f.enter("WritePlanAccount"); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if fence, ok := f.strs[fenceKey]; ok && fence > version {
		return false, nil
	}
	f.hsetLocked(dataKey, pairs)
	delete(f.strs, listKey)
	return true, nil
}

func (f *fakeKV) CheckPlanAccounts(_ context.Context, fenceKeys []string, listKey string, versions []string, publish string) (bool, error) {
	if err := f.enter("CheckPlanAccounts"); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, key := range fenceKeys {
		if fence, ok := f.strs[key]; ok && fence > versions[i] {
			return false, nil
		}
	}
	if publish != "" {
		f.strs[listKey] = publish
		f.ttl[listKey] = time.Hour
	}
	return true, nil
}

func (f *fakeKV) hash(key string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.hashes[key] {
		out[k] = v
	}
	return out
}

func (f *fakeKV) str(key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.strs[key]
	return v, ok
}

func (f *fakeKV) setHash(key string, fields map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hashes[key] = fields
}

func (f *fakeKV) setStr(key, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.strs[key] = value
}

// diagnostics returns every cache log and OAuth failure record.
func (f *fakeKV) diagnostics(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k, v := range f.strs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// ---- users ----

type userUpdate struct {
	id  string
	set bson.D
	now time.Time
}

type fakeUsers struct {
	mu      sync.Mutex
	docs    []bson.Raw
	updates []userUpdate
	err     error
}

func (u *fakeUsers) TwitchUsers(context.Context) ([]bson.Raw, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]bson.Raw(nil), u.docs...), u.err
}

func (u *fakeUsers) TwitchUser(_ context.Context, id string) (bson.Raw, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return nil, u.err
	}
	for _, doc := range u.docs {
		if _, ok := findTwitchAccount(doc, id); ok {
			return doc, nil
		}
	}
	return nil, nil
}

func (u *fakeUsers) UserExists(_ context.Context, id string) (bool, error) {
	doc, err := u.TwitchUser(context.Background(), id)
	return doc != nil, err
}

func (u *fakeUsers) UpdateAccount(_ context.Context, id string, set bson.D, now time.Time) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return u.err
	}
	u.updates = append(u.updates, userUpdate{id: id, set: set, now: now})
	return nil
}

func setValue(t *testing.T, set bson.D, key string) any {
	t.Helper()
	for _, e := range set {
		if e.Key == key {
			return e.Value
		}
	}
	t.Fatalf("update has no %s: %v", key, set)
	return nil
}

// ---- HTTP ----

type recordedRequest struct {
	Method string
	URL    string
	Header http.Header
	Body   string
}

type fakeHTTP struct {
	mu       sync.Mutex
	requests []recordedRequest
	handler  func(n int, req recordedRequest) (*http.Response, error)
}

func (h *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	rec := recordedRequest{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: string(body)}
	h.mu.Lock()
	h.requests = append(h.requests, rec)
	n := len(h.requests)
	h.mu.Unlock()
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if h.handler == nil {
		return nil, errors.New("unexpected request " + rec.URL)
	}
	return h.handler(n, rec)
}

func (h *fakeHTTP) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.requests)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}
}

// ---- clock and log ----

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.sleeps = append(c.sleeps, d)
	return nil
}

func (c *fakeClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

func (c *fakeClock) slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

type logEntry struct {
	level, message string
	fields         core.Fields
}

type fakeLog struct {
	mu      sync.Mutex
	entries []logEntry
}

func (l *fakeLog) add(level, message string, fields core.Fields) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, logEntry{level, message, fields})
}
func (l *fakeLog) Info(m string, f core.Fields)  { l.add("info", m, f) }
func (l *fakeLog) Warn(m string, f core.Fields)  { l.add("warn", m, f) }
func (l *fakeLog) Error(m string, f core.Fields) { l.add("error", m, f) }

// countingReader yields 0, 1, 2, ... so IVs and lock values are deterministic.
type countingReader struct {
	mu sync.Mutex
	n  byte
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range p {
		p[i] = r.n
		r.n++
	}
	return len(p), nil
}

// ---- harness ----

type harness struct {
	t     *testing.T
	c     *Client
	kv    *fakeKV
	users *fakeUsers
	http  *fakeHTTP
	clock *fakeClock
	log   *fakeLog
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, kv: newFakeKV(), users: &fakeUsers{}, http: &fakeHTTP{},
		clock: &fakeClock{now: testEpoch}, log: &fakeLog{}}
	env := &core.Env{
		Vars: core.MapVars{"CLIENT_ID": testClientID, "CLIENT_SECRET": testClientSecret,
			"SECRET_KEY": testSecretKey, "CRON_WORKER_NAME": "test-worker"},
		Clock: h.clock, HTTP: h.http, Log: h.log, Stdout: io.Discard,
	}
	h.c = New(env)
	h.c.random = &countingReader{}
	h.c.kvFor = func(context.Context, string) (kv, error) { return h.kv, nil }
	h.c.usersFor = func(context.Context, string) (userStore, error) { return h.users, nil }
	return h
}

func (h *harness) nowSec() int64 { return h.clock.Now().Unix() }

// cacheAccount stores a ready account hash with an access token valid for ttl.
func (h *harness) cacheAccount(id, access, refresh string, ttl time.Duration) {
	h.kv.setHash(accountDataKey(id), map[string]string{
		"id": id, "name": "streamer" + id, "email": "", "plan_tier": "free", "plan_tier_until": "", "polar_sh_customer_id": "",
		"access_token": access, "refresh_token": refresh, "expires_at": fmt.Sprint(h.nowSec() + int64(ttl/time.Second)),
		"actived": "true", "chat_enabled": "true", "has_permissions": "true", "up_to_date_permissions": "true",
		PlanCacheVersionField: "",
	})
}

func (h *harness) encrypt(plain string) bson.D {
	h.t.Helper()
	enc, err := h.c.EncryptToken(Secret(plain))
	if err != nil {
		h.t.Fatal(err)
	}
	return bson.D{{Key: "iv", Value: enc.IV}, {Key: "content", Value: enc.Content}}
}

func mustRaw(t *testing.T, doc bson.D) bson.Raw {
	t.Helper()
	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// addUser stores a users document with one Twitch account.
func (h *harness) addUser(account bson.D, user bson.D) {
	h.t.Helper()
	doc := append(bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "accounts", Value: bson.A{account}}}, user...)
	h.users.docs = append(h.users.docs, mustRaw(h.t, doc))
}

func (h *harness) twitchAccount(id, name, access, refresh string, extra ...bson.E) bson.D {
	d := bson.D{
		{Key: "type", Value: "twitch"}, {Key: "id", Value: id}, {Key: "name", Value: name}, {Key: "email", Value: "a@example.test"},
		{Key: "refresh_token", Value: h.encrypt(refresh)}, {Key: "access_token", Value: h.encrypt(access)},
		{Key: "actived", Value: true}, {Key: "chat_enabled", Value: true}, {Key: "has_permissions", Value: true},
		{Key: "up_to_date_permissions", Value: true},
	}
	return append(d, extra...)
}

// assertNoSecrets fails when any log line or diagnostic record holds a secret.
func (h *harness) assertNoSecrets(secrets ...string) {
	h.t.Helper()
	secrets = append(secrets, testClientSecret)
	var texts []string
	h.log.mu.Lock()
	for _, e := range h.log.entries {
		texts = append(texts, e.message+fmt.Sprintf(" %v", e.fields))
	}
	h.log.mu.Unlock()
	texts = append(texts, h.kv.diagnostics("logger:")...)
	texts = append(texts, h.kv.diagnostics("oauth:failures:")...)
	for _, text := range texts {
		for _, s := range secrets {
			if s != "" && strings.Contains(text, s) {
				h.t.Fatalf("diagnostic leaks %q: %s", s, text)
			}
		}
	}
}

func (h *harness) hasLog(substr string) bool {
	for _, text := range h.kv.diagnostics("logger:") {
		if strings.Contains(text, substr) {
			return true
		}
	}
	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	for _, e := range h.log.entries {
		if strings.Contains(e.message+fmt.Sprintf(" %v", e.fields), substr) {
			return true
		}
	}
	return false
}

func ioNopCloser(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
