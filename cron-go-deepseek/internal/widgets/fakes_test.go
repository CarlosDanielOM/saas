package widgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

func cloneStored(stored *Stored) *Stored {
	if stored == nil {
		return nil
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		panic(err)
	}
	var out Stored
	if err := json.Unmarshal(encoded, &out); err != nil {
		panic(err)
	}
	if out.Receipts == nil {
		out.Receipts = []Receipt{}
	}
	if out.EventReceipts == nil {
		out.EventReceipts = []EventReceipt{}
	}
	return &out
}

type fakeStore struct {
	docs                 map[string]*Stored
	premium              map[string]bool
	loadCalls            int
	saveExecuteCalls     int
	saveStateCalls       int
	savePollCalls        int
	saveEventCalls       int
	premiumCalls         int
	listDueCalls         int
	activeSettingsCalls  int
	failLoad             error
	failListDue          error
	failSave             error
	forceSaveEventFalse  bool
	forceSaveExecuteMiss bool
	forceSaveStateMiss   bool
	lastPollPatch        map[string]any
	lastDeletedDue       *int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{docs: map[string]*Stored{}, premium: map[string]bool{}}
}

func (s *fakeStore) put(id string, stored *Stored) {
	if stored == nil {
		stored = &Stored{}
	}
	stored.ID = id
	if stored.State.PackID == "" {
		stored.State = Initial()
	}
	if stored.Receipts == nil {
		stored.Receipts = []Receipt{}
	}
	if stored.EventReceipts == nil {
		stored.EventReceipts = []EventReceipt{}
	}
	s.docs[id] = cloneStored(stored)
}

func (s *fakeStore) doc(id string) *Stored {
	if s.docs == nil || s.docs[id] == nil {
		return nil
	}
	return cloneStored(s.docs[id])
}

func (s *fakeStore) Load(ctx context.Context, id string) (*Stored, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.loadCalls++
	if s.failLoad != nil {
		return nil, s.failLoad
	}
	if s.docs[id] == nil {
		s.docs[id] = &Stored{
			ID:            id,
			Revision:      0,
			State:         Initial(),
			Receipts:      []Receipt{},
			EventReceipts: []EventReceipt{},
		}
	}
	return s.doc(id), nil
}

func (s *fakeStore) ExistsPremium(ctx context.Context, channelID string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	s.premiumCalls++
	return s.premium[channelID], nil
}

func (s *fakeStore) flattenDue(nowMs int64) []*Stored {
	due := make([]*Stored, 0)
	for _, stored := range s.docs {
		if stored.DueAt != nil && *stored.DueAt <= nowMs {
			due = append(due, stored)
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].DueAt != nil && due[j].DueAt != nil && *due[i].DueAt != *due[j].DueAt {
			return *due[i].DueAt < *due[j].DueAt
		}
		return due[i].ID < due[j].ID
	})
	return due
}

func (s *fakeStore) ListDue(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.listDueCalls++
	if s.failListDue != nil {
		return nil, s.failListDue
	}
	due := s.flattenDue(nowMs)
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	ids := make([]string, 0, len(due))
	for _, stored := range due {
		ids = append(ids, stored.ID)
	}
	return ids, nil
}

func (s *fakeStore) DueExists(ctx context.Context, nowMs int64) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	if s.failListDue != nil {
		return false, s.failListDue
	}
	return len(s.flattenDue(nowMs)) > 0, nil
}

func (s *fakeStore) SaveExecute(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64, receipts []Receipt, eventSettings *DbdEventSettings, setEventSettings bool) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	s.saveExecuteCalls++
	if s.failSave != nil {
		return false, s.failSave
	}
	if s.forceSaveExecuteMiss {
		return false, nil
	}
	stored := s.docs[id]
	if stored == nil || stored.Revision != expectedRevision {
		return false, nil
	}
	encoded, _ := json.Marshal(state)
	var copiedState State
	_ = json.Unmarshal(encoded, &copiedState)
	stored.State = copiedState
	stored.DueAt = copyInt64Ptr(dueAt)
	stored.Receipts = append([]Receipt{}, receipts...)
	if setEventSettings {
		stored.EventSettings = eventSettings
	}
	stored.Revision++
	return true, nil
}

func (s *fakeStore) SaveState(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	s.saveStateCalls++
	if s.failSave != nil {
		return false, s.failSave
	}
	if s.forceSaveStateMiss {
		return false, nil
	}
	stored := s.docs[id]
	if stored == nil || stored.Revision != expectedRevision {
		return false, nil
	}
	encoded, _ := json.Marshal(state)
	var copiedState State
	_ = json.Unmarshal(encoded, &copiedState)
	stored.State = copiedState
	stored.DueAt = copyInt64Ptr(dueAt)
	stored.Revision++
	return true, nil
}

func (s *fakeStore) SavePoll(ctx context.Context, id, runID string, patch map[string]any) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	s.savePollCalls++
	if s.failSave != nil {
		return s.failSave
	}
	s.lastPollPatch = patch
	stored := s.docs[id]
	if stored == nil || stored.State.Run == nil || stored.State.Run.ID != runID || stored.State.Phase != PhasePollStarting {
		return nil
	}
	state := &stored.State
	run := state.Run
	for key, value := range patch {
		switch key {
		case "state.phase":
			state.Phase = Phase(value.(string))
		case "state.run.pollId":
			state.Run.PollID = ptrString(value.(string))
		case "state.run.choiceIds":
			state.Run.ChoiceIDs = append([]string{}, value.([]string)...)
		case "state.run.pollEndsAt":
			state.Run.PollEndsAt = ptrInt64(value.(int64))
		case "state.run.error":
			if value == nil {
				run.Error = nil
			} else {
				run.Error = ptrString(value.(string))
			}
		case "state.nextAt":
			if value == nil {
				state.NextAt = nil
			} else {
				state.NextAt = ptrInt64(value.(int64))
			}
		case "dueAt":
			if value == nil {
				stored.DueAt = nil
			} else {
				stored.DueAt = ptrInt64(value.(int64))
			}
		}
	}
	stored.Revision++
	return nil
}

func (s *fakeStore) UpdateDueAt(ctx context.Context, id string, expectedRevision int, dueAt int64) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if s.failSave != nil {
		return s.failSave
	}
	stored := s.docs[id]
	if stored == nil || stored.Revision != expectedRevision {
		return nil
	}
	stored.DueAt = ptrInt64(dueAt)
	return nil
}

func (s *fakeStore) LoadActiveEvent(ctx context.Context, id string) (*Stored, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.activeSettingsCalls++
	if s.failLoad != nil {
		return nil, s.failLoad
	}
	stored := s.doc(id)
	if stored == nil || stored.EventSettings == nil || !stored.EventSettings.Enabled || !stored.EventSettings.Active {
		return nil, nil
	}
	return stored, nil
}

func (s *fakeStore) SaveEvent(ctx context.Context, id string, expectedRevision int, state *State, receipts []EventReceipt) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	s.saveEventCalls++
	if s.failSave != nil {
		return false, s.failSave
	}
	if s.forceSaveEventFalse {
		return false, nil
	}
	stored := s.docs[id]
	if stored == nil || stored.Revision != expectedRevision || stored.EventSettings == nil ||
		!stored.EventSettings.Enabled || !stored.EventSettings.Active {
		return false, nil
	}
	encoded, _ := json.Marshal(state)
	var copiedState State
	_ = json.Unmarshal(encoded, &copiedState)
	stored.State = copiedState
	stored.EventReceipts = append([]EventReceipt{}, receipts...)
	stored.Revision++
	return true, nil
}

func (s *fakeStore) ActiveEventSettings(ctx context.Context, id string) (*DbdEventSettings, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.failLoad != nil {
		return nil, s.failLoad
	}
	stored := s.doc(id)
	if stored == nil || stored.EventSettings == nil || !stored.EventSettings.Enabled || !stored.EventSettings.Active {
		return nil, nil
	}
	settings := *stored.EventSettings
	return &settings, nil
}

func (s *fakeStore) FindOverlayToken(ctx context.Context, id string) (*OverlayTokenDocument, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.failLoad != nil {
		return nil, s.failLoad
	}
	stored := s.doc(id)
	if stored == nil {
		return nil, nil
	}
	return &OverlayTokenDocument{TokenHash: copyStringPtr(stored.TokenHash), OverlayToken: stored.OverlayToken}, nil
}

func (s *fakeStore) SaveOverlayToken(ctx context.Context, id string, expectedHash *string, tokenHash string, encrypted EncryptedOverlayToken, replace bool) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	if s.failSave != nil {
		return false, s.failSave
	}
	stored := s.docs[id]
	if stored == nil {
		return false, nil
	}
	if expectedHash == nil {
		if stored.TokenHash != nil {
			return false, nil
		}
	} else if stored.TokenHash == nil || *stored.TokenHash != *expectedHash {
		return false, nil
	}
	stored.TokenHash = ptrString(tokenHash)
	copied := encrypted
	stored.OverlayToken = &copied
	if replace {
		stored.Revision++
	}
	return true, nil
}

type fakePollSource struct {
	responses []PollResult
	errors    []error
	calls     int
	channels  []string
	pollIDs   []*string
}

func (f *fakePollSource) GetPoll(ctx context.Context, channelID string, pollID *string) (PollResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return PollResult{}, ctx.Err()
	}
	index := f.calls
	f.calls++
	f.channels = append(f.channels, channelID)
	f.pollIDs = append(f.pollIDs, copyStringPtr(pollID))
	if index < len(f.errors) && f.errors[index] != nil {
		return PollResult{}, f.errors[index]
	}
	if len(f.responses) == 0 {
		return PollResult{Error: true, Message: "Poll not found"}, nil
	}
	if index >= len(f.responses) {
		return f.responses[len(f.responses)-1], nil
	}
	return f.responses[index], nil
}

type fakeRenderer struct {
	calls   int
	sources []string
	specs   []SpecialContext
	parsed  string
	err     error
}

func (r *fakeRenderer) RenderSpecial(ctx context.Context, source string, spec SpecialContext) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	r.calls++
	r.sources = append(r.sources, source)
	r.specs = append(r.specs, spec)
	if r.err != nil {
		return "", r.err
	}
	return r.parsed, nil
}

type testRandom struct {
	ints     []int
	intIndex int
	uuids    []string
	uuidIdx  int
	counter  int
	bounds   []int
}

func (r *testRandom) Intn(n int) int {
	r.bounds = append(r.bounds, n)
	if r.intIndex < len(r.ints) {
		value := r.ints[r.intIndex]
		r.intIndex++
		if n > 0 {
			value %= n
			if value < 0 {
				value += n
			}
			return value
		}
		return 0
	}
	return 0
}

func (r *testRandom) UUID() string {
	if r.uuidIdx < len(r.uuids) {
		value := r.uuids[r.uuidIdx]
		r.uuidIdx++
		return value
	}
	r.counter++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", r.counter)
}

type testClock struct {
	now    time.Time
	sleeps []time.Duration
}

func newTestClock(ms int64) *testClock {
	return &testClock{now: time.UnixMilli(ms).UTC()}
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func testErrorCode(err error) string {
	var widgetErr *WidgetError
	if errors.As(err, &widgetErr) {
		return widgetErr.Code
	}
	return ""
}
