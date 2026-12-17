package interactions

import (
	"context"
	"net/url"
	"sync"
	"time"

	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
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
	ch <- c.Now().Add(d)
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, _ time.Duration) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type fakeRow struct {
	revision int
	state    bson.M
}

type fakeStore struct {
	mu               sync.Mutex
	rows             map[string]*fakeRow
	loadErr          error
	loadRevisionErr  error
	createErr        error
	updateErr        error
	findErr          error
	updateAlwaysMiss bool
	creates          int
	updates          int
	loads            int
	loadRevisions    int
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: make(map[string]*fakeRow)}
}

func (s *fakeStore) Load(_ context.Context, id string) (*storedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	row, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	return &storedRow{ID: id, Revision: row.revision, State: row.state}, nil
}

func (s *fakeStore) LoadRevision(_ context.Context, id string) (*int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadRevisions++
	if s.loadRevisionErr != nil {
		return nil, s.loadRevisionErr
	}
	row, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	revision := row.revision
	return &revision, nil
}

func (s *fakeStore) Create(_ context.Context, id string, revision int, state bson.M) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creates++
	if s.createErr != nil {
		return s.createErr
	}
	if _, exists := s.rows[id]; exists {
		return errDuplicateKey
	}
	s.rows[id] = &fakeRow{revision: revision, state: state}
	return nil
}

func (s *fakeStore) Update(_ context.Context, id string, expectedRevision, revision int, state bson.M) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates++
	if s.updateErr != nil {
		return false, s.updateErr
	}
	if s.updateAlwaysMiss {
		return false, nil
	}
	row, exists := s.rows[id]
	if !exists || row.revision != expectedRevision {
		return false, nil
	}
	row.revision = revision
	row.state = state
	return true, nil
}

func (s *fakeStore) FindMany(_ context.Context, ids []string) ([]storedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.findErr != nil {
		return nil, s.findErr
	}
	rows := make([]storedRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.rows[id]; ok {
			rows = append(rows, storedRow{ID: id, Revision: row.revision, State: row.state})
		}
	}
	return rows, nil
}

func (s *fakeStore) setRow(id string, revision int, state bson.M) {
	s.mu.Lock()
	s.rows[id] = &fakeRow{revision: revision, state: state}
	s.mu.Unlock()
}

func (s *fakeStore) row(id string) *fakeRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[id]
	if !ok {
		return nil
	}
	copied := &fakeRow{revision: row.revision, state: row.state}
	return copied
}

func (s *fakeStore) bumpRevision(id string) {
	s.mu.Lock()
	if row, ok := s.rows[id]; ok {
		row.revision++
	}
	s.mu.Unlock()
}

type fakeGoalCall struct {
	channelID        string
	subscriptionType string
	raw              map[string]any
	at               string
	receipt          string
}

type fakeGoalApplier struct {
	mu    sync.Mutex
	calls []fakeGoalCall
	err   error
}

func (f *fakeGoalApplier) ApplyTwitchGoalEvent(_ context.Context, channelID, subscriptionType string, raw map[string]any, at, receipt string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeGoalCall{
		channelID:        channelID,
		subscriptionType: subscriptionType,
		raw:              raw,
		at:               at,
		receipt:          receipt,
	})
	return f.err
}

type fakeTwitchCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeTwitch struct {
	mu      sync.Mutex
	calls   []fakeTwitchCall
	handler func(call fakeTwitchCall) (platform.HelixResponse, error)
}

func (f *fakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	call := fakeTwitchCall{auth: auth, method: method, path: path, query: query, body: body}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler != nil {
		return handler(call)
	}
	return platform.HelixResponse{}, nil
}

func (f *fakeTwitch) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newTestClient(store documentStore, goal twitchGoalApplier, clock *fakeClock) *Client {
	env := &platform.Env{Vars: platform.MapVars{}, Clock: clock}
	client := New(env)
	client.store = store
	client.goals = goal
	client.clock = clock
	return client
}
