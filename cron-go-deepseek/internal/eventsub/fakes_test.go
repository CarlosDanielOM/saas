package eventsub

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"time"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type fakeRepository struct {
	users []map[string]any
	docs  []map[string]any
	prefs map[string]map[string]any

	nextID          int
	upsertCalls     []map[string]any
	updateCalls     []map[string]any
	deleteManyIDs   [][]any
	deleteByIDCalls []string
}

func newFakeRepository() *fakeRepository {
	return &fakeRepository{prefs: map[string]map[string]any{}}
}

func cloneMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = cloneAny(value)
	}
	return out
}

func cloneAny(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneAny(item)
		}
		return out
	default:
		return value
	}
}

func (r *fakeRepository) addDoc(document map[string]any) map[string]any {
	copied := cloneMap(document)
	r.nextID++
	if _, ok := copied["_id"]; !ok {
		copied["_id"] = "oid-" + string(rune('a'+r.nextID))
	}
	r.docs = append(r.docs, copied)
	return copied
}

func (r *fakeRepository) ActiveUsers(context.Context) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(r.users))
	for _, user := range r.users {
		out = append(out, cloneMap(user))
	}
	return out, nil
}

func (r *fakeRepository) UpsertRemote(_ context.Context, id string, set map[string]any) (map[string]any, error) {
	r.upsertCalls = append(r.upsertCalls, cloneMap(set))
	for _, document := range r.docs {
		if docString(document, "id") == id {
			for key, value := range set {
				document[key] = cloneAny(value)
			}
			return cloneMap(document), nil
		}
	}
	document := map[string]any{"id": id}
	for key, value := range EventsubInsertDefaults() {
		document[key] = value
	}
	for key, value := range set {
		document[key] = cloneAny(value)
	}
	created := r.addDoc(document)
	return cloneMap(created), nil
}

func docString(document map[string]any, key string) string {
	if value, ok := document[key].(string); ok {
		return value
	}
	return ""
}

func docIDEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func (r *fakeRepository) FindStaleCanonical(_ context.Context, channelID string, remoteIDs []string) (map[string]any, error) {
	for _, document := range r.docs {
		if docString(document, "channelID") != channelID || docString(document, "type") != CanonicalBitsEventType {
			continue
		}
		found := false
		for _, id := range remoteIDs {
			if docString(document, "id") == id {
				found = true
				break
			}
		}
		if !found {
			return cloneMap(document), nil
		}
	}
	return nil, nil
}

func (r *fakeRepository) UpdateLegacyConfig(_ context.Context, channelID string, config map[string]any) error {
	r.updateCalls = append(r.updateCalls, cloneMap(config))
	for _, document := range r.docs {
		if docString(document, "channelID") != channelID || !IsLegacyBitsEventType(docString(document, "type")) {
			continue
		}
		for key, value := range config {
			document[key] = cloneAny(value)
		}
	}
	return nil
}

func (r *fakeRepository) DeleteByID(_ context.Context, id string) error {
	r.deleteByIDCalls = append(r.deleteByIDCalls, id)
	out := r.docs[:0]
	for _, document := range r.docs {
		if docString(document, "id") == id {
			continue
		}
		out = append(out, document)
	}
	r.docs = out
	return nil
}

func (r *fakeRepository) FindLocalByChannelIDs(_ context.Context, channelIDs []string) ([]map[string]any, error) {
	wanted := make(map[string]bool, len(channelIDs))
	for _, id := range channelIDs {
		wanted[id] = true
	}
	out := make([]map[string]any, 0)
	for _, document := range r.docs {
		if wanted[docString(document, "channelID")] {
			out = append(out, cloneMap(document))
		}
	}
	return out, nil
}

func (r *fakeRepository) SetRemoteMissingSince(_ context.Context, id string, value any) error {
	for _, document := range r.docs {
		if docString(document, "id") == id {
			document["remote_missing_since"] = value
			return nil
		}
	}
	return nil
}

func (r *fakeRepository) DeleteMissingLocal(_ context.Context, id string, expected any) (int64, error) {
	out := make([]map[string]any, 0, len(r.docs))
	var deleted int64
	for _, document := range r.docs {
		if docString(document, "id") == id && docIDEqual(document["remote_missing_since"], expected) {
			deleted++
			continue
		}
		out = append(out, document)
	}
	r.docs = out
	return deleted, nil
}

func (r *fakeRepository) DeleteManyByObjectIDs(_ context.Context, ids []any) (int64, error) {
	r.deleteManyIDs = append(r.deleteManyIDs, append([]any(nil), ids...))
	out := make([]map[string]any, 0, len(r.docs))
	var deleted int64
	for _, document := range r.docs {
		remove := false
		for _, id := range ids {
			if docIDEqual(document["_id"], id) {
				remove = true
				break
			}
		}
		if remove {
			deleted++
			continue
		}
		out = append(out, document)
	}
	r.docs = out
	return deleted, nil
}

func (r *fakeRepository) RaidPreference(_ context.Context, preferenceID string) (map[string]any, error) {
	preference, ok := r.prefs[preferenceID]
	if !ok {
		return nil, nil
	}
	return cloneMap(preference), nil
}

func (r *fakeRepository) RaidDeletedExists(_ context.Context, preferenceID string) (bool, error) {
	preference, ok := r.prefs[preferenceID]
	if !ok {
		return false, nil
	}
	deleted, isBool := preference["deleted"].(bool)
	return isBool && deleted, nil
}

func (r *fakeRepository) FindOneLocal(_ context.Context, channelID, typ string) (map[string]any, error) {
	for _, document := range r.docs {
		if docString(document, "channelID") == channelID && docString(document, "type") == typ {
			return cloneMap(document), nil
		}
	}
	return nil, nil
}

func (r *fakeRepository) FindLocalByType(_ context.Context, channelID string, types []string) ([]map[string]any, error) {
	wanted := make(map[string]bool, len(types))
	for _, typ := range types {
		wanted[typ] = true
	}
	out := make([]map[string]any, 0)
	for _, document := range r.docs {
		if docString(document, "channelID") == channelID && wanted[docString(document, "type")] {
			out = append(out, cloneMap(document))
		}
	}
	return out, nil
}

func (r *fakeRepository) UpdateByObjectID(_ context.Context, objectID any, set map[string]any) (map[string]any, error) {
	for _, document := range r.docs {
		if docIDEqual(document["_id"], objectID) {
			for key, value := range set {
				document[key] = cloneAny(value)
			}
			return cloneMap(document), nil
		}
	}
	return nil, nil
}

func (r *fakeRepository) FindByChannelTypeVersion(_ context.Context, channelID, typ, version string) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	for _, document := range r.docs {
		if docString(document, "channelID") == channelID &&
			docString(document, "type") == typ &&
			docString(document, "version") == version {
			out = append(out, cloneMap(document))
		}
	}
	return out, nil
}

type fakeTwitch struct {
	calls []fakeTwitchCall
	fn    func(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error)
}

type fakeTwitchCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

func (f *fakeTwitch) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	f.calls = append(f.calls, fakeTwitchCall{auth: auth, method: method, path: path, query: query, body: body})
	if f.fn == nil {
		return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{}`)}, nil
	}
	return f.fn(ctx, auth, method, path, query, body)
}

type fakeDirectory struct {
	accounts     map[string]*twitch.Account
	tokens       map[string]string
	syncCalls    int
	syncErr      error
	accountErr   error
	tokenErr     error
	accountCalls []string
	tokenCalls   []string
}

func (f *fakeDirectory) GetTwitchAccountsFromDB(context.Context) ([]twitch.Account, error) {
	f.syncCalls++
	if f.syncErr != nil {
		return nil, f.syncErr
	}
	out := make([]twitch.Account, 0, len(f.accounts))
	for _, account := range f.accounts {
		out = append(out, *account)
	}
	return out, nil
}

func (f *fakeDirectory) GetTwitchAccountByID(_ context.Context, id string) (*twitch.Account, error) {
	f.accountCalls = append(f.accountCalls, id)
	if f.accountErr != nil {
		return nil, f.accountErr
	}
	account, ok := f.accounts[id]
	if !ok {
		return nil, nil
	}
	copied := *account
	return &copied, nil
}

func (f *fakeDirectory) GetAccountTokenByID(_ context.Context, id, accountType, rejectedAccessToken string) (string, error) {
	f.tokenCalls = append(f.tokenCalls, id+":"+accountType+":"+rejectedAccessToken)
	if f.tokenErr != nil {
		return "", f.tokenErr
	}
	token := f.tokens[id]
	if token != "" && token == rejectedAccessToken {
		return "", nil
	}
	return token, nil
}

type fakeClock struct {
	now       time.Time
	sleeps    []time.Duration
	afterChan chan time.Time
}

func (f *fakeClock) Now() time.Time {
	if f.now.IsZero() {
		return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	}
	return f.now
}

func (f *fakeClock) After(time.Duration) <-chan time.Time {
	if f.afterChan == nil {
		f.afterChan = make(chan time.Time)
	}
	return f.afterChan
}

func (f *fakeClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	f.sleeps = append(f.sleeps, delay)
	return nil
}

type logEntry struct {
	level       string
	worker      string
	message     string
	fields      map[string]any
	destination string
}

type fakeLogger struct {
	entries []logEntry
	err     error
}

func (f *fakeLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	f.entries = append(f.entries, logEntry{
		level:       level,
		worker:      worker,
		message:     message,
		fields:      cloneMap(fields),
		destination: opt.Destination,
	})
	return f.err
}
