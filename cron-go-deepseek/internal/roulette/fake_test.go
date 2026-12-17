package roulette

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func cloneTestValue(value any) any {
	switch v := value.(type) {
	case bson.M:
		if v == nil {
			return nil
		}
		out := make(bson.M, len(v))
		for key, item := range v {
			out[key] = cloneTestValue(item)
		}
		return out
	case map[string]any:
		if v == nil {
			return nil
		}
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cloneTestValue(item)
		}
		return out
	case bson.D:
		if v == nil {
			return nil
		}
		out := make(bson.D, len(v))
		for index, item := range v {
			out[index] = bson.E{Key: item.Key, Value: cloneTestValue(item.Value)}
		}
		return out
	case bson.A:
		if v == nil {
			return nil
		}
		out := make(bson.A, len(v))
		for index, item := range v {
			out[index] = cloneTestValue(item)
		}
		return out
	case []any:
		if v == nil {
			return nil
		}
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = cloneTestValue(item)
		}
		return out
	default:
		return v
	}
}

func cloneTestDocument(document bson.M) bson.M {
	if document == nil {
		return nil
	}
	return cloneTestValue(document).(bson.M)
}

type fakeStore struct {
	mu    sync.Mutex
	docs  map[string]bson.M
	calls map[string]int

	findErr                 error
	insertErr               error
	updateSettledErr        error
	updateClaimedErr        error
	finishErr               error
	duplicateInsertDocument func(string) bson.M
	settleFailures          int
	settleConflictAdvances  int
	claimFailures           int
}

func newFakeStore() *fakeStore {
	return &fakeStore{docs: make(map[string]bson.M), calls: make(map[string]int)}
}

func (s *fakeStore) put(id string, document bson.M) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := cloneTestDocument(document)
	if doc == nil {
		doc = bson.M{}
	}
	doc["_id"] = id
	s.docs[id] = doc
}

func (s *fakeStore) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[name]
}

func (s *fakeStore) stored(id string) bson.M {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneTestDocument(s.docs[id])
}

func (s *fakeStore) dueIDsLocked(nowMs int64) []string {
	ids := make([]string, 0)
	for id, document := range s.docs {
		raw, ok := document["dueAt"]
		if !ok || raw == nil {
			continue
		}
		value, valid := jsToNumber(raw)
		if valid && !math.IsNaN(value) && value <= float64(nowMs) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (s *fakeStore) FindDueChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.calls["FindDueChannelIDs"]++
	if s.findErr != nil {
		return nil, s.findErr
	}
	ids := s.dueIDsLocked(nowMs)
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func (s *fakeStore) DueChannelExists(ctx context.Context, nowMs int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.calls["DueChannelExists"]++
	if s.findErr != nil {
		return false, s.findErr
	}
	return len(s.dueIDsLocked(nowMs)) > 0, nil
}

func (s *fakeStore) FindChannel(ctx context.Context, channelID string) (*ChannelRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.calls["FindChannel"]++
	if s.findErr != nil {
		return nil, s.findErr
	}
	document, ok := s.docs[channelID]
	if !ok {
		return nil, nil
	}
	return recordFromDocument(cloneTestDocument(document)), nil
}

func (s *fakeStore) InsertChannel(ctx context.Context, channelID string, document bson.M) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.calls["InsertChannel"]++
	if s.insertErr != nil {
		return s.insertErr
	}
	if s.duplicateInsertDocument != nil {
		other := s.duplicateInsertDocument(channelID)
		if other != nil {
			s.docs[channelID] = cloneTestDocument(other)
			return ErrDuplicateChannel
		}
	}
	if _, exists := s.docs[channelID]; exists {
		return ErrDuplicateChannel
	}
	s.docs[channelID] = cloneTestDocument(document)
	return nil
}

func (s *fakeStore) UpdateSettled(ctx context.Context, channelID string, revision int64, state bson.M, dueAt any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.calls["UpdateSettled"]++
	if s.updateSettledErr != nil {
		return false, s.updateSettledErr
	}
	if s.settleConflictAdvances > 0 {
		s.settleConflictAdvances--
		if stored := s.docs[channelID]; stored != nil {
			stored["revision"] = jsNumberBSON(float64(doc.Int(stored, "revision") + 1))
		}
		return false, nil
	}
	if s.settleFailures > 0 {
		s.settleFailures--
		return false, nil
	}
	stored := s.docs[channelID]
	if stored == nil || doc.Int(stored, "revision") != revision {
		return false, nil
	}
	stored["state"] = cloneTestDocument(state)
	stored["dueAt"] = cloneTestValue(dueAt)
	stored["revision"] = jsNumberBSON(float64(revision + 1))
	return true, nil
}

func (s *fakeStore) FindDueActionChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.calls["FindDueActionChannelIDs"]++
	if s.findErr != nil {
		return nil, s.findErr
	}
	type row struct {
		id  string
		due float64
	}
	rows := make([]row, 0)
	for id, document := range s.docs {
		raw, ok := document["actionDueAt"]
		if !ok || raw == nil {
			continue
		}
		value, valid := jsToNumber(raw)
		if valid && !math.IsNaN(value) && value <= float64(nowMs) {
			rows = append(rows, row{id: id, due: value})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].due != rows[j].due {
			return rows[i].due < rows[j].due
		}
		return rows[i].id < rows[j].id
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	ids := make([]string, len(rows))
	for index, item := range rows {
		ids[index] = item.id
	}
	return ids, nil
}

func (s *fakeStore) UpdateClaimed(ctx context.Context, channelID string, revision int64, actions bson.A, actionDueAt any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.calls["UpdateClaimed"]++
	if s.updateClaimedErr != nil {
		return false, s.updateClaimedErr
	}
	if s.claimFailures > 0 {
		s.claimFailures--
		return false, nil
	}
	stored := s.docs[channelID]
	if stored == nil || doc.Int(stored, "revision") != revision {
		return false, nil
	}
	stored["actions"] = cloneTestValue(actions)
	stored["actionDueAt"] = cloneTestValue(actionDueAt)
	stored["revision"] = jsNumberBSON(float64(revision + 1))
	return true, nil
}

func (s *fakeStore) FinishAction(ctx context.Context, channelID, drawID, status string, finishedAtMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.calls["FinishAction"]++
	if s.finishErr != nil {
		return s.finishErr
	}
	stored := s.docs[channelID]
	if stored == nil {
		return nil
	}
	actions := doc.Array(stored, "actions")
	if actions == nil {
		return nil
	}
	for index := range actions {
		action := mutableArrayDocument(actions, index)
		if action == nil {
			continue
		}
		draw, _ := rawStringAt(action, "drawId")
		actionStatus, _ := rawStringAt(action, "status")
		if draw != drawID || actionStatus != string(ActionRunning) {
			continue
		}
		action["status"] = status
		action["finishedAt"] = jsNumberBSON(float64(finishedAtMs))
		actions[index] = action
		stored["actions"] = actions
		stored["revision"] = jsNumberBSON(float64(doc.Int(stored, "revision") + 1))
		return nil
	}
	return nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(ms int64) *fakeClock {
	return &fakeClock{now: time.UnixMilli(ms).UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) SetMillis(ms int64) {
	c.mu.Lock()
	c.now = time.UnixMilli(ms).UTC()
	c.mu.Unlock()
}
