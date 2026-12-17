package gifts

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// fakeStore applies the Mongo store's claim, fence and guard rules in memory.
type fakeStore struct {
	mu       sync.Mutex
	clock    func() time.Time
	gifts    map[string]*Gift
	users    map[bson.ObjectID]*polar.User
	onUpdate func(g *Gift, p Patch)
	updates  int
}

func newStore(clock func() time.Time, gifts ...*Gift) *fakeStore {
	s := &fakeStore{clock: clock, gifts: map[string]*Gift{}, users: map[bson.ObjectID]*polar.User{}}
	for _, g := range gifts {
		s.gifts[g.ID] = g
	}
	return s
}

func stored(g *Gift, p Patch) {
	kept := Patch{}
	for _, e := range p {
		if e.Value != polar.Undefined {
			kept = append(kept, e)
		}
	}
	g.Apply(kept)
}

func (s *fakeStore) fenced(g *Gift, token string) bool {
	return g != nil && g.LeaseToken == token && g.LeaseUntil.After(polar.Millis(s.clock()))
}

func (s *fakeStore) Claim(_ context.Context, now time.Time, token string) (*Gift, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *Gift
	for _, g := range s.gifts {
		due := !g.NextAttemptAt.After(now) && (g.LeaseUntil.IsZero() || !g.LeaseUntil.After(now))
		open := g.Status != StatusDelivered && g.Status != StatusExpired ||
			g.Status == StatusDelivered && g.AnnouncedAt.IsZero() && g.AnnouncementStoppedAt.IsZero()
		if due && open && (best == nil || g.NextAttemptAt.Before(best.NextAttemptAt)) {
			best = g
		}
	}
	if best == nil {
		return nil, nil
	}
	best.LeaseToken, best.LeaseUntil = token, now.Add(LeaseDuration)
	c := *best
	return &c, nil
}

func (s *fakeStore) Update(_ context.Context, id, token string, p Patch) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.gifts[id]
	if s.onUpdate != nil {
		s.onUpdate(g, p)
	}
	if !s.fenced(g, token) {
		return false, nil
	}
	s.updates++
	stored(g, p)
	return true, nil
}

func (s *fakeStore) Expire(_ context.Context, id, token string, p Patch, noCheckout bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.gifts[id]
	if !s.fenced(g, token) || !g.PaidAt.IsZero() || noCheckout && g.CheckoutID != "" {
		return false, nil
	}
	stored(g, p)
	return true, nil
}

func (s *fakeStore) Alive(_ context.Context, id, token string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fenced(s.gifts[id], token), nil
}

func (s *fakeStore) Paid(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.gifts[id]
	return g != nil && !g.PaidAt.IsZero(), nil
}

func (s *fakeStore) Release(_ context.Context, id, token string, next time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.gifts[id]; s.fenced(g, token) {
		g.NextAttemptAt, g.LeaseToken, g.LeaseUntil = next, "", time.Time{}
	}
	return nil
}

func (s *fakeStore) Find(_ context.Context, id string) (*Gift, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.gifts[id]; g != nil {
		c := *g
		return &c, nil
	}
	return nil, nil
}

func (s *fakeStore) RecordPayment(_ context.Context, id string, p Patch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.gifts[id]; g != nil && g.PaidAt.IsZero() {
		stored(g, p)
	}
	return nil
}

func (s *fakeStore) User(_ context.Context, id bson.ObjectID) (*polar.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[id]; u != nil {
		c := *u
		return &c, nil
	}
	return nil, nil
}

func (s *fakeStore) LinkRecipientCustomer(_ context.Context, id bson.ObjectID, customer string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[id]
	if u == nil || u.CustomerID != "" && u.CustomerID != customer {
		return false, nil
	}
	u.CustomerID = customer
	return true, nil
}

type call struct{ Method, Path, Key, Body string }

// fakeProvider serves canned JSON by "METHOD path".
type fakeProvider struct {
	mu     sync.Mutex
	routes map[string]string
	errs   map[string]error
	hooks  map[string]func()
	calls  []call
}

func newProvider() *fakeProvider {
	return &fakeProvider{routes: map[string]string{}, errs: map[string]error{}, hooks: map[string]func(){}}
}

func (f *fakeProvider) Request(_ context.Context, method, path, key string, body []byte) (polar.Value, error) {
	f.mu.Lock()
	route := method + " " + path
	f.calls = append(f.calls, call{method, path, key, string(body)})
	raw, ok := f.routes[route]
	err, hook := f.errs[route], f.hooks[route]
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return polar.Value{}, err
	}
	if !ok {
		return polar.Value{}, &ProviderError{Status: 404}
	}
	var v polar.Value
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		panic(err)
	}
	return v, nil
}

func (f *fakeProvider) set(route string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	f.routes[route] = string(b)
}

func (f *fakeProvider) called(prefix string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if strings.HasPrefix(c.Method+" "+c.Path, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// userDoc decodes a users document through BSON like the Mongo store.
func userDoc(t *testing.T, doc bson.M) *polar.User {
	t.Helper()
	raw, err := bson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var u polar.User
	if err := bson.Unmarshal(raw, &u); err != nil {
		t.Fatal(err)
	}
	return &u
}

type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) add(level, m string, f core.Fields) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, _ := json.Marshal(f)
	l.lines = append(l.lines, level+" "+m+" "+string(b))
}
func (l *logs) Info(m string, f core.Fields)  { l.add("info", m, f) }
func (l *logs) Warn(m string, f core.Fields)  { l.add("warn", m, f) }
func (l *logs) Error(m string, f core.Fields) { l.add("error", m, f) }
