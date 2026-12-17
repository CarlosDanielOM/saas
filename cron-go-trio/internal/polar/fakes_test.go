package polar

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// fakeCache evaluates the two projection scripts with Redis string order.
type fakeCache struct {
	mu    sync.Mutex
	kv    map[string]string
	ttl   map[string]string
	evals int
	err   error
}

func newCache() *fakeCache { return &fakeCache{kv: map[string]string{}, ttl: map[string]string{}} }

func (f *fakeCache) Eval(_ context.Context, script string, keys []string, args ...string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evals++
	if f.err != nil {
		return 0, f.err
	}
	switch script {
	case InvalidatePlanScript:
		if prev, ok := f.kv[keys[0]]; ok && prev > args[0] {
			return 0, nil
		}
		f.kv[keys[0]] = args[0]
		for _, k := range keys[1:5] {
			delete(f.kv, k)
		}
		return 1, nil
	case SyncCreditsScript:
		if cur, ok := f.kv[keys[4]]; ok && cur > args[4] {
			return 0, nil
		}
		if prev, ok := f.kv[keys[3]]; ok && prev > args[0] {
			return 0, nil
		}
		f.kv[keys[3]] = args[0]
		if args[1] != "" {
			f.kv[keys[0]] = args[1]
			f.ttl[keys[0]] = args[3]
		}
		switch args[2] {
		case "1":
			f.kv[keys[1]], f.kv[keys[2]] = "true", "true"
		case "0":
			delete(f.kv, keys[1])
			delete(f.kv, keys[2])
		}
		return 1, nil
	}
	return 0, errors.New("unknown script")
}

func (f *fakeCache) Del(_ context.Context, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	for _, k := range keys {
		delete(f.kv, k)
	}
	return nil
}

// fakeUsers applies the same filters as the Mongo adapter in memory.
type fakeUsers struct {
	mu      sync.Mutex
	users   map[bson.ObjectID]*User
	cleared int
	writes  int
}

func newUsers(us ...*User) *fakeUsers {
	f := &fakeUsers{users: map[bson.ObjectID]*User{}}
	for _, u := range us {
		f.users[u.ID] = u
	}
	return f
}

func clone(u *User) *User {
	c := *u
	c.Accounts = append([]Account(nil), u.Accounts...)
	return &c
}

func (f *fakeUsers) FindByID(_ context.Context, id bson.ObjectID, snapshot bool) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.users[id]
	if u == nil {
		return nil, nil
	}
	c := clone(u)
	if !snapshot {
		c.CreditSnapshot = nil
	}
	return c, nil
}

func (f *fakeUsers) FindLinked(_ context.Context, customerID string) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.CustomerID == customerID {
			return clone(u), nil
		}
	}
	return nil, nil
}

func (f *fakeUsers) FindByTwitch(_ context.Context, provider, id, unlinkedOr string) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		for _, a := range u.Accounts {
			if a.Type == provider && a.ID == id && (unlinkedOr == "" || u.CustomerID == "" || u.CustomerID == unlinkedOr) {
				return clone(u), nil
			}
		}
	}
	return nil, nil
}

func (f *fakeUsers) ProjectPlan(_ context.Context, w PlanWrite) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.users[w.OwnerID]
	if u == nil || u.CustomerID != w.CustomerID {
		return nil, nil
	}
	ordered := u.PlanEventAt == nil || u.PlanEventAt.Before(w.ObservedAt) || u.PlanEventAt.Equal(w.ObservedAt) && u.PlanEventKey <= w.EventKey
	if !ordered {
		return nil, nil
	}
	f.writes++
	at, fp := w.ObservedAt, w.Fingerprint
	u.PlanTier, u.PlanUntil, u.PlanEventAt, u.PlanEventKey, u.Fingerprint = w.Tier, w.Until, &at, w.EventKey, &fp
	if w.SetPending {
		u.PlanEffectsPending = true
	}
	c := clone(u)
	c.CreditSnapshot = nil
	return c, nil
}

func (f *fakeUsers) ClearPending(_ context.Context, id bson.ObjectID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u := f.users[id]; u != nil && u.PlanEventKey == key {
		u.PlanEffectsPending = false
		f.cleared++
	}
	return nil
}

func (f *fakeUsers) SaveCreditSnapshot(_ context.Context, id bson.ObjectID, s CreditSnapshot) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.users[id]
	if u == nil {
		return nil, nil
	}
	cur := u.CreditSnapshot
	if cur == nil || cur.OccurredAt.Before(s.OccurredAt) || cur.OccurredAt.Equal(s.OccurredAt) && cur.EventKey <= s.EventKey {
		copied := s
		u.CreditSnapshot = &copied
	}
	return clone(u), nil
}

// fakeGetter serves canned Polar JSON by path.
type fakeGetter struct {
	mu    sync.Mutex
	pages map[string]string
	err   map[string]error
	calls []string
}

func (g *fakeGetter) Get(_ context.Context, path string, out any) error {
	g.mu.Lock()
	g.calls = append(g.calls, path)
	body, ok := g.pages[path]
	err := g.err[path]
	g.mu.Unlock()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("Polar HTTP 404")
	}
	return json.Unmarshal([]byte(body), out)
}

func oid(t *testing.T, hex string) bson.ObjectID {
	t.Helper()
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func ptr[T any](v T) *T { return &v }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
