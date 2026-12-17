package goals

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type fakeStore struct {
	goalSets       map[string]bson.M
	contributions  map[string]Contribution
	customReceipts map[string]CustomReceipt
	users          map[string]string
	follows        map[string]int64
	subs           map[string]int64
	canonicalBits  map[string]string
	twitchStates   map[string]LiveStateDocument
	fail           map[string]error

	concurrentCustomInsert       bool
	concurrentContributionInsert bool
	conflictTwitchUpdateOnce     bool
	alwaysConflictTwitchUpdate   bool
	updateHook                   func(filter, update bson.M) (handled bool, modified bool, err error)
	updateCalls                  []bson.M
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		goalSets:       make(map[string]bson.M),
		contributions:  make(map[string]Contribution),
		customReceipts: make(map[string]CustomReceipt),
		users:          make(map[string]string),
		follows:        make(map[string]int64),
		subs:           make(map[string]int64),
		canonicalBits:  make(map[string]string),
		twitchStates:   make(map[string]LiveStateDocument),
		fail:           make(map[string]error),
	}
}

func (f *fakeStore) failOn(name string, err error) {
	f.fail[name] = err
}

func (f *fakeStore) errFor(name string) error {
	if f == nil {
		return nil
	}
	return f.fail[name]
}

func cloneFakeValue(value any) any {
	switch v := value.(type) {
	case bson.M:
		out := make(bson.M, len(v))
		for key, item := range v {
			out[key] = cloneFakeValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cloneFakeValue(item)
		}
		return out
	case bson.A:
		out := make(bson.A, len(v))
		for i, item := range v {
			out[i] = cloneFakeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cloneFakeValue(item)
		}
		return out
	default:
		return value
	}
}

func cloneFakeDoc(document bson.M) bson.M {
	if document == nil {
		return nil
	}
	copied := cloneFakeValue(document).(bson.M)
	return copied
}

func (f *fakeStore) seedGoalSet(channelID string, revision int64, goals []Goal, outcomes map[string]GoalOutcome, cursors map[string]string, rules []TwitchGoalRule) {
	document := bson.M{
		"_id":            channelID,
		"revision":       float64(revision),
		"goals":          encodeGoals(goals),
		"outcomes":       bson.M{},
		"monthlyCursors": bson.M{},
	}
	if outcomes != nil {
		rawOutcomes := document["outcomes"].(bson.M)
		for key, outcome := range outcomes {
			rawOutcomes[key] = encodeGoalOutcome(outcome)
		}
	}
	if cursors != nil {
		rawCursors := document["monthlyCursors"].(bson.M)
		for key, cursor := range cursors {
			rawCursors[key] = cursor
		}
	}
	if rules != nil {
		document["twitchActions"] = encodeTwitchRules(rules)
	}
	f.goalSets[channelID] = document
}

func (f *fakeStore) addContribution(id string, contribution Contribution) {
	f.contributions[id] = contribution
}

func goalFilterValue(document bson.M, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var current any = document
	for _, part := range parts {
		switch typed := current.(type) {
		case bson.M:
			value, ok := typed[part]
			if !ok {
				return nil, false
			}
			current = value
		case map[string]any:
			value, ok := typed[part]
			if !ok {
				return nil, false
			}
			current = value
		default:
			return nil, false
		}
	}
	return current, true
}

func fakeNumberEqual(a, b any) (bool, bool) {
	fa, okA := numberValue(a)
	fb, okB := numberValue(b)
	if !okA || !okB {
		return false, false
	}
	return fa == fb, true
}

func fakeValueEqual(actual, expected any) bool {
	if equal, ok := fakeNumberEqual(actual, expected); ok {
		return equal
	}
	return reflect.DeepEqual(actual, expected)
}

func fakeMatchGoalSet(document bson.M, filter bson.M) bool {
	for key, expected := range filter {
		if key == "_id" {
			if !fakeValueEqual(document["_id"], expected) {
				return false
			}
			continue
		}
		if key == "goals.id" {
			goals := docArray(document["goals"])
			matched := false
			for _, rawGoal := range goals {
				goalMap := docMap(rawGoal)
				if goalMap != nil && fakeValueEqual(goalMap["id"], expected) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
			continue
		}
		actual, exists := goalFilterValue(document, key)
		if condition, ok := expected.(bson.M); ok {
			if existsExpected, has := condition["$exists"]; has {
				want, _ := existsExpected.(bool)
				if exists != want {
					return false
				}
				continue
			}
		}
		if !exists || !fakeValueEqual(actual, expected) {
			return false
		}
	}
	return true
}

// Small local wrappers keep fake filter evaluation independent of Mongo.
func docArray(value any) []any {
	arr, _ := arrayValue(value)
	return arr
}

func docMap(value any) map[string]any {
	m, ok := objectValueAllowNil(value)
	if !ok {
		return nil
	}
	return m
}

func fakeSetPath(document bson.M, path string, value any) {
	parts := strings.Split(path, ".")
	var current bson.M = document
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		next, ok := current[part]
		if !ok || next == nil {
			created := bson.M{}
			current[part] = created
			current = created
			continue
		}
		switch typed := next.(type) {
		case bson.M:
			current = typed
		case map[string]any:
			current = bson.M(typed)
		default:
			created := bson.M{}
			current[part] = created
			current = created
		}
	}
	current[parts[len(parts)-1]] = cloneFakeValue(value)
}

func fakeGetPath(document bson.M, path string) (any, bool) {
	value, ok := goalFilterValue(document, path)
	return value, ok
}

func fakeDeletePath(document bson.M, path string) {
	parts := strings.Split(path, ".")
	var current any = document
	for i := 0; i < len(parts)-1; i++ {
		switch typed := current.(type) {
		case bson.M:
			next, ok := typed[parts[i]]
			if !ok {
				return
			}
			current = next
		case map[string]any:
			next, ok := typed[parts[i]]
			if !ok {
				return
			}
			current = next
		default:
			return
		}
	}
	last := parts[len(parts)-1]
	switch typed := current.(type) {
	case bson.M:
		delete(typed, last)
	case map[string]any:
		delete(typed, last)
	}
}

func (f *fakeStore) FindUserPlan(_ context.Context, channelID string) (string, bool, error) {
	if err := f.errFor("FindUserPlan"); err != nil {
		return "", false, err
	}
	plan, ok := f.users[channelID]
	if !ok {
		return "", false, nil
	}
	return plan, true, nil
}

func (f *fakeStore) FindGoalSet(_ context.Context, channelID string) (*GoalSet, error) {
	if err := f.errFor("FindGoalSet"); err != nil {
		return nil, err
	}
	raw, ok := f.goalSets[channelID]
	if !ok {
		return nil, nil
	}
	return decodeGoalSetDocument(cloneFakeDoc(raw)), nil
}

func (f *fakeStore) FindGoalProgress(_ context.Context, channelID string) (*GoalProgress, error) {
	if err := f.errFor("FindGoalProgress"); err != nil {
		return nil, err
	}
	raw, ok := f.goalSets[channelID]
	if !ok {
		return nil, nil
	}
	return decodeGoalProgress(cloneFakeDoc(raw)), nil
}

func (f *fakeStore) CreateGoalSet(_ context.Context, document bson.M) error {
	if err := f.errFor("CreateGoalSet"); err != nil {
		return err
	}
	id := docString(document, "_id")
	if _, exists := f.goalSets[id]; exists {
		return ErrDuplicateKey
	}
	f.goalSets[id] = cloneFakeDoc(document)
	return nil
}

func docString(document map[string]any, key string) string {
	if text, ok := document[key].(string); ok {
		return text
	}
	return ""
}

func (f *fakeStore) UpdateGoalSet(_ context.Context, filter, update bson.M) (bool, error) {
	if err := f.errFor("UpdateGoalSet"); err != nil {
		return false, err
	}
	f.updateCalls = append(f.updateCalls, cloneFakeDoc(update))
	if f.updateHook != nil {
		handled, modified, err := f.updateHook(filter, update)
		if handled {
			return modified, err
		}
	}
	id := docString(filter, "_id")
	document, ok := f.goalSets[id]
	if !ok {
		return false, nil
	}
	if !fakeMatchGoalSet(document, filter) {
		return false, nil
	}
	if set, ok := update["$set"].(bson.M); ok {
		for path, value := range set {
			fakeSetPath(document, path, value)
		}
	}
	if unset, ok := update["$unset"].(bson.M); ok {
		for path := range unset {
			fakeDeletePath(document, path)
		}
	}
	if inc, ok := update["$inc"].(bson.M); ok {
		for path, delta := range inc {
			existing, _ := fakeGetPath(document, path)
			existingNumber, _ := numberValue(existing)
			deltaNumber, _ := numberValue(delta)
			fakeSetPath(document, path, existingNumber+deltaNumber)
		}
	}
	f.goalSets[id] = document
	return true, nil
}

func (f *fakeStore) ForEachGoalChannel(ctx context.Context, visit func(channelID string) error) error {
	if err := f.errFor("ForEachGoalChannel"); err != nil {
		return err
	}
	ids := make([]string, 0, len(f.goalSets))
	for id := range f.goalSets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		document := f.goalSets[id]
		hasGoals := len(docArray(document["goals"])) > 0
		hasTwitchActions := len(docArray(document["twitchActions"])) > 0
		if !hasGoals && !hasTwitchActions {
			continue
		}
		if err := visit(id); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeStore) CountActiveFollows(_ context.Context, channelID string) (int64, error) {
	if err := f.errFor("CountActiveFollows"); err != nil {
		return 0, err
	}
	return f.follows[channelID], nil
}

func (f *fakeStore) CountActiveSubscriptions(_ context.Context, channelID string) (int64, error) {
	if err := f.errFor("CountActiveSubscriptions"); err != nil {
		return 0, err
	}
	return f.subs[channelID], nil
}

func (f *fakeStore) SumContributions(_ context.Context, match bson.M) (float64, error) {
	if err := f.errFor("SumContributions"); err != nil {
		return 0, err
	}
	channel, _ := match["channel"].(string)
	goalID, _ := match["goal"].(string)
	bounds, _ := match["occurredAt"].(bson.M)
	total := float64(0)
	for _, contribution := range f.contributions {
		if contribution.Channel != channel || contribution.Goal != goalID {
			continue
		}
		at := float64(contribution.OccurredAt)
		eligible := true
		if gte, ok := bounds["$gte"]; ok {
			bound, _ := numberValue(gte)
			if at < bound {
				eligible = false
			}
		}
		if gt, ok := bounds["$gt"]; ok {
			bound, _ := numberValue(gt)
			if at <= bound {
				eligible = false
			}
		}
		if lt, ok := bounds["$lt"]; ok {
			bound, _ := numberValue(lt)
			if at >= bound {
				eligible = false
			}
		}
		if lte, ok := bounds["$lte"]; ok {
			bound, _ := numberValue(lte)
			if at > bound {
				eligible = false
			}
		}
		if eligible {
			total += float64(contribution.Amount)
		}
	}
	return total, nil
}

func (f *fakeStore) UpsertContribution(_ context.Context, id string, contribution Contribution) error {
	if err := f.errFor("UpsertContribution"); err != nil {
		return err
	}
	if _, exists := f.contributions[id]; exists {
		return nil
	}
	f.contributions[id] = contribution
	if f.concurrentContributionInsert {
		f.concurrentContributionInsert = false
		return ErrDuplicateKey
	}
	return nil
}

func (f *fakeStore) FindContribution(_ context.Context, id string) (*Contribution, error) {
	if err := f.errFor("FindContribution"); err != nil {
		return nil, err
	}
	contribution, ok := f.contributions[id]
	if !ok {
		return nil, nil
	}
	return &contribution, nil
}

func (f *fakeStore) DeleteContributions(_ context.Context, channelID, goalID string) error {
	if err := f.errFor("DeleteContributions"); err != nil {
		return err
	}
	for id, contribution := range f.contributions {
		if contribution.Channel == channelID && contribution.Goal == goalID {
			delete(f.contributions, id)
		}
	}
	return nil
}

func (f *fakeStore) FindCustomReceipt(_ context.Context, id string) (*CustomReceipt, error) {
	if err := f.errFor("FindCustomReceipt"); err != nil {
		return nil, err
	}
	receipt, ok := f.customReceipts[id]
	if !ok {
		return nil, nil
	}
	copied := receipt
	return &copied, nil
}

func (f *fakeStore) UpsertCustomReceipt(_ context.Context, id, fingerprint string, receipt CustomReceipt) (*CustomReceipt, error) {
	if err := f.errFor("UpsertCustomReceipt"); err != nil {
		return nil, err
	}
	if existing, ok := f.customReceipts[id]; ok {
		if existing.Fingerprint != fingerprint {
			return nil, ErrDuplicateKey
		}
		copied := existing
		return &copied, nil
	}
	receipt.ID = id
	f.customReceipts[id] = receipt
	if f.concurrentCustomInsert {
		f.concurrentCustomInsert = false
		return nil, ErrDuplicateKey
	}
	copied := receipt
	return &copied, nil
}

func (f *fakeStore) FindCanonicalBitsCreatedAt(_ context.Context, channelID string) (string, bool, error) {
	if err := f.errFor("FindCanonicalBitsCreatedAt"); err != nil {
		return "", false, err
	}
	createdAt, ok := f.canonicalBits[channelID]
	return createdAt, ok, nil
}

func (f *fakeStore) ReadTwitchState(_ context.Context, id string) (*LiveStateDocument, error) {
	if err := f.errFor("ReadTwitchState"); err != nil {
		return nil, err
	}
	document, ok := f.twitchStates[id]
	if !ok {
		return nil, nil
	}
	return &LiveStateDocument{
		ID:       id,
		Revision: document.Revision,
		State:    cloneStoredTwitchGoals(document.State),
	}, nil
}

func (f *fakeStore) CreateTwitchState(_ context.Context, id string, revision int64, state StoredTwitchGoals) error {
	if err := f.errFor("CreateTwitchState"); err != nil {
		return err
	}
	if _, exists := f.twitchStates[id]; exists {
		return ErrDuplicateKey
	}
	f.twitchStates[id] = LiveStateDocument{ID: id, Revision: revision, State: cloneStoredTwitchGoals(&state)}
	return nil
}

func (f *fakeStore) UpdateTwitchState(_ context.Context, id string, revision int64, state StoredTwitchGoals, nextRevision int64) (bool, error) {
	if err := f.errFor("UpdateTwitchState"); err != nil {
		return false, err
	}
	document, ok := f.twitchStates[id]
	if !ok || document.Revision != revision {
		return false, nil
	}
	if f.alwaysConflictTwitchUpdate {
		return false, nil
	}
	if f.conflictTwitchUpdateOnce {
		f.conflictTwitchUpdateOnce = false
		document.Revision++
		f.twitchStates[id] = document
		return false, nil
	}
	f.twitchStates[id] = LiveStateDocument{ID: id, Revision: nextRevision, State: cloneStoredTwitchGoals(&state)}
	return true, nil
}

type fixedGoalClock struct {
	now time.Time
}

func (c fixedGoalClock) Now() time.Time { return c.now }
func (c fixedGoalClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}
func (c fixedGoalClock) Sleep(ctx context.Context, _ time.Duration) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

type actionCall struct {
	kind      string
	channelID string
	goalID    string
	text      string
	plan      GoalPlan
}

type fakeActionExecutor struct {
	calls []actionCall
	err   error
	fail  map[string]error
}

func (f *fakeActionExecutor) ExecuteMessageAction(_ context.Context, channelID, text string) error {
	f.calls = append(f.calls, actionCall{kind: "message", channelID: channelID, text: text})
	if err, ok := f.fail[text]; ok && err != nil {
		return err
	}
	return f.err
}

func (f *fakeActionExecutor) ExecuteASTAction(_ context.Context, channelID, goalID, source string, plan GoalPlan) error {
	f.calls = append(f.calls, actionCall{kind: "ast", channelID: channelID, goalID: goalID, text: source, plan: plan})
	if err, ok := f.fail[source]; ok && err != nil {
		return err
	}
	return f.err
}

type publisherCall struct {
	channel   string
	timestamp int64
}

type fakePublisher struct {
	calls []publisherCall
	err   error
}

func (p *fakePublisher) PublishSessionRefresh(_ context.Context, channelID string, timestampMs int64) error {
	p.calls = append(p.calls, publisherCall{channel: channelID, timestamp: timestampMs})
	return p.err
}

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
}

type recordingLogger struct {
	entries []logEntry
}

func (l *recordingLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, _ platform.LogOptions) error {
	l.entries = append(l.entries, logEntry{level: level, worker: worker, message: message, fields: fields})
	return nil
}

func newGoalTestClient(store *fakeStore, nowMs int64) (*Client, *fakeActionExecutor, *fakePublisher, *recordingLogger) {
	executor := &fakeActionExecutor{fail: make(map[string]error)}
	publisher := &fakePublisher{}
	logger := &recordingLogger{}
	client := &Client{
		clock:          fixedGoalClock{now: time.UnixMilli(nowMs).UTC()},
		logger:         logger,
		store:          store,
		actionExecutor: executor,
		publisher:      publisher,
	}
	return client, executor, publisher, logger
}

var _ Store = (*fakeStore)(nil)
