package ast

import (
	"context"
	"encoding/json"
	"net/url"
	"sync"
	"time"

	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

type memStore struct {
	mu      sync.Mutex
	cache   map[string]string
	vars    map[state.VariableKey]string
	viewers map[string]string
}

func newMemStore() *memStore {
	return &memStore{
		cache:   make(map[string]string),
		vars:    make(map[state.VariableKey]string),
		viewers: make(map[string]string),
	}
}

func (s *memStore) CacheGet(ctx context.Context, key string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.cache[key]
	return value, ok, nil
}

func (s *memStore) CacheSet(ctx context.Context, key, value string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[key] = value
	return nil
}

func (s *memStore) CacheDel(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, key)
	return nil
}

func (s *memStore) CacheExists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.cache[key]
	return ok, nil
}

func (s *memStore) LoadVariable(ctx context.Context, k state.VariableKey) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.vars[k]
	return value, ok, nil
}

func (s *memStore) SaveVariable(ctx context.Context, k state.VariableKey, value string, plan Plan) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == "" {
		delete(s.vars, k)
		return true, nil
	}
	s.vars[k] = value
	return true, nil
}

func (s *memStore) DeleteVariable(ctx context.Context, k state.VariableKey, plan Plan) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.vars, k)
	return true, nil
}

func (s *memStore) ResolveViewerID(ctx context.Context, login string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.viewers[login]
	return id, ok, nil
}

type fakeAccounts struct {
	accounts map[string]*AccountInfo
}

func (f fakeAccounts) GetTwitchAccount(ctx context.Context, channelID string) (*AccountInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account, ok := f.accounts[channelID]
	if !ok {
		return nil, nil
	}
	clone := *account
	return &clone, nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

type fakeSender struct {
	mu      sync.Mutex
	calls   []senderCall
	results []ChatSendResult
}

type senderCall struct {
	channelID string
	text      string
	options   DeliveryOptions
}

func (s *fakeSender) SendChat(ctx context.Context, channelID, text string, options DeliveryOptions) (ChatSendResult, error) {
	if err := ctx.Err(); err != nil {
		return ChatSendResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, senderCall{channelID: channelID, text: text, options: options})
	if len(s.results) > 0 {
		result := s.results[0]
		s.results = s.results[1:]
		return result, nil
	}
	return ChatSendResult{Error: false, Message: "Message sent", Status: 200, Type: "success", Outcome: "sent", MessageID: "m1"}, nil
}

type fakeActivity struct {
	mu     sync.Mutex
	inputs []ActivityInput
}

func (a *fakeActivity) Record(ctx context.Context, input ActivityInput) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inputs = append(a.inputs, input)
	return nil
}

type twitchRequest struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeTwitch struct {
	mu       sync.Mutex
	requests []twitchRequest
	response platform.HelixResponse
	err      error
}

func (t *fakeTwitch) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	if err := ctx.Err(); err != nil {
		return platform.HelixResponse{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = append(t.requests, twitchRequest{auth: auth, method: method, path: path, query: query, body: body})
	return t.response, t.err
}

func jsonBody(value any) []byte {
	encoded, _ := json.Marshal(value)
	return encoded
}
