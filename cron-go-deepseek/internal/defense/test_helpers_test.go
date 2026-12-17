package defense

import (
	"context"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type testClock struct {
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }
func (c *testClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}
func (c *testClock) Sleep(ctx context.Context, d time.Duration) error { return ctx.Err() }

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type captureLogger struct {
	mu   sync.Mutex
	logs []logEntry
}

func (l *captureLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.logs = append(l.logs, logEntry{level: level, worker: worker, message: message, fields: fields, opt: opt})
	return nil
}

type fakeActions struct {
	cancelled       map[string]int64
	announcements   map[string]bool
	announcementLog []string
	bans            []FollowPayload
	banBatches      [][]FollowPayload
	durable         map[string]*ActionBanResult
	durableErr      error
	announcementErr error
	banErr          error
	refreshLogCalls []string
	cancelledErr    error
}

func newFakeActions() *fakeActions {
	return &fakeActions{
		cancelled:     map[string]int64{},
		announcements: map[string]bool{},
		durable:       map[string]*ActionBanResult{},
	}
}

func (a *fakeActions) EnqueueFollowDefenseBan(_ context.Context, follow FollowPayload, _ string) error {
	if a.banErr != nil {
		return a.banErr
	}
	a.bans = append(a.bans, follow)
	a.banBatches = append(a.banBatches, []FollowPayload{follow})
	return nil
}

func (a *fakeActions) EnqueueFollowDefenseBans(_ context.Context, follows []FollowPayload, _ string, _ *int64) error {
	if a.banErr != nil {
		return a.banErr
	}
	a.banBatches = append(a.banBatches, append([]FollowPayload(nil), follows...))
	a.bans = append(a.bans, follows...)
	return nil
}

func (a *fakeActions) EnqueueFollowDefenseAnnouncement(_ context.Context, channelID, eventID, mode, message string, _ int64) error {
	if a.announcementErr != nil {
		return a.announcementErr
	}
	key := channelID + "|" + eventID + "|" + mode
	if a.announcements[key] {
		return nil
	}
	a.announcements[key] = true
	a.announcementLog = append(a.announcementLog, message)
	return nil
}

func (a *fakeActions) FollowDefenseCancelledThrough(_ context.Context, channelID string) (int64, error) {
	if a.cancelledErr != nil {
		return 0, a.cancelledErr
	}
	return a.cancelled[channelID], nil
}

func (a *fakeActions) GetDurableFollowDefenseBanResult(_ context.Context, channelID, eventID string) (*ActionBanResult, error) {
	if a.durableErr != nil {
		return nil, a.durableErr
	}
	return a.durable[channelID+"|"+eventID], nil
}

func (a *fakeActions) RefreshFollowDefenseLogActions(_ context.Context, channelID string, eventIDs []string) error {
	a.refreshLogCalls = append(a.refreshLogCalls, channelID)
	for _, id := range eventIDs {
		a.refreshLogCalls = append(a.refreshLogCalls, id)
	}
	return nil
}

type fakeBackend struct {
	clock      *testClock
	projectErr func(mutation StateMutation) error

	settings       map[string]RuntimeSettings
	settingsErr    map[string]error
	settingsFn     func(channelID, fallback string) (RuntimeSettings, error)
	cachedDisabled map[string]bool
	cachedState    map[string]*FollowDefenseState
	rawStates      map[string]string
	active         map[string]int64
	recent         map[string]map[string]int64
	tracked        map[string]map[string]int64
	payloads       map[string]map[string]FollowPayload
	payloadErr     error
	raidMarkers    map[string]*RaidMarker
	banCache       map[string]*BanCacheResult
	banCacheErr    error

	queueDue     []string
	queueData    map[string]string
	queueAcks    []string
	queueRemoves []string
	queueRetry   map[string]int64
	queueErr     error

	completed    map[string]bool
	completedErr error
	markErr      error
	marks        []string

	suppressed map[string]bool

	summaryDue     []string
	summaries      map[string]*StoredSummary
	summaryLocks   map[string]string
	finalized      []finalizeCall
	preferences    map[string]SummaryPreferences
	preferencesErr error
	outcomes       map[string]SummaryOutcome
	outcomesErr    error
	sendResult     ChatResult
	sendErr        error
	sentMessages   []string

	recordRaidFollowCalls []FollowPayload
	session               *RaidSession
	findRaidErr           error
	applyMarkerCalls      []RaidMarker
	userExists            bool

	attackLogs   map[bson.ObjectID]*AttackLog
	sourceCalls  []string
	createLogErr error
	sourceErr    error

	logs *captureLogger
}

type finalizeCall struct {
	channelID string
	token     string
	summaryID string
	count     int64
	acked     bool
}

func newFakeBackend(clock *testClock) *fakeBackend {
	return &fakeBackend{
		clock:          clock,
		settings:       map[string]RuntimeSettings{},
		settingsErr:    map[string]error{},
		cachedDisabled: map[string]bool{},
		cachedState:    map[string]*FollowDefenseState{},
		rawStates:      map[string]string{},
		active:         map[string]int64{},
		recent:         map[string]map[string]int64{},
		tracked:        map[string]map[string]int64{},
		payloads:       map[string]map[string]FollowPayload{},
		raidMarkers:    map[string]*RaidMarker{},
		banCache:       map[string]*BanCacheResult{},
		queueData:      map[string]string{},
		queueRetry:     map[string]int64{},
		completed:      map[string]bool{},
		suppressed:     map[string]bool{},
		summaries:      map[string]*StoredSummary{},
		summaryLocks:   map[string]string{},
		preferences:    map[string]SummaryPreferences{},
		outcomes:       map[string]SummaryOutcome{},
		attackLogs:     map[bson.ObjectID]*AttackLog{},
	}
}

func (b *fakeBackend) now() int64 { return b.clock.Now().UnixMilli() }

func (b *fakeBackend) Settings(_ context.Context, channelID, fallback string) (RuntimeSettings, error) {
	if b.settingsFn != nil {
		return b.settingsFn(channelID, fallback)
	}
	if err := b.settingsErr[channelID]; err != nil {
		return RuntimeSettings{}, err
	}
	if settings, ok := b.settings[channelID]; ok {
		return settings, nil
	}
	settings := defaultRuntimeSettings()
	settings.ChannelID = channelID
	settings.Channel = fallback
	return settings, nil
}

func (b *fakeBackend) CachedSettingsDisabled(_ context.Context, channelID string) (bool, error) {
	return b.cachedDisabled[channelID], nil
}

func (b *fakeBackend) CachedState(_ context.Context, channelID string) (*FollowDefenseState, error) {
	return b.cachedState[channelID], nil
}

func (b *fakeBackend) stateFor(channelID string) (*FollowDefenseState, string) {
	raw := b.rawStates[channelID]
	if raw == "" {
		return nil, ""
	}
	return parseStoredState(raw), raw
}

func (b *fakeBackend) storeState(channelID string, state *FollowDefenseState) string {
	encoded, _ := marshalNoEscape(state)
	raw := string(encoded)
	b.rawStates[channelID] = raw
	if state != nil && state.ExpiresAt > 0 {
		b.active[channelID] = state.ExpiresAt
	} else {
		delete(b.active, channelID)
	}
	return raw
}

func (b *fakeBackend) ProjectState(_ context.Context, channelID string, mutation StateMutation) (ProjectStateResult, error) {
	if b.projectErr != nil {
		if err := b.projectErr(mutation); err != nil {
			return ProjectStateResult{}, err
		}
	}
	now := b.now()
	if mutation.Type == "" {
		mutation.Type = "repair"
	}
	current, raw := b.stateFor(channelID)
	if mutation.Type == "repair" {
		if current != nil && current.ExpiresAt > 0 {
			b.active[channelID] = current.ExpiresAt
		}
		return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
	}
	if mutation.Type == "reset" {
		if raw == "" || raw != mutation.Token || (current != nil && current.ExpiresAt > now) {
			if current != nil && current.ExpiresAt > 0 {
				b.active[channelID] = current.ExpiresAt
			}
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		delete(b.rawStates, channelID)
		delete(b.active, channelID)
		delete(b.tracked, channelID)
		return ProjectStateResult{Changed: true, State: nil, Token: ""}, nil
	}
	incoming := mutation.State
	if incoming == nil {
		return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
	}
	if incoming.ExpiresAt <= now || (mutation.ModerationExpiresAt > 0 && mutation.ModerationExpiresAt <= now) {
		return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
	}
	active := current != nil && current.ExpiresAt > now
	if mutation.Type == "refresh" {
		if !active || current.Version != incoming.Version || current.Mode != incoming.Mode || current.ModeStartedAt != incoming.ModeStartedAt {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		if incoming.ExpiresAt <= current.ExpiresAt {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		updated := *current
		updated.ExpiresAt = incoming.ExpiresAt
		updated.LastUpdatedAt = now
		newRaw := b.storeState(channelID, &updated)
		return ProjectStateResult{Changed: true, State: &updated, Token: newRaw}, nil
	}
	next := *incoming
	switch mutation.Type {
	case "transition":
		rank := map[string]int{"normal": 0, "silent": 1, "protection": 2, "attack": 3}
		if active && rank[current.Mode] >= rank[next.Mode] {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
	case "manual", "session_attack":
		if current != nil && current.ModeStartedAt > next.ModeStartedAt {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		if mutation.Type == "manual" && mutation.PreserveExpiry && !active {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		if !mutation.PreserveExpiry && current != nil && current.ModeStartedAt == next.ModeStartedAt &&
			current.ManualEventID != "" && current.ManualEventID != next.ManualEventID {
			return ProjectStateResult{Changed: false, State: current, Token: raw}, nil
		}
		if next.ChannelLogin == "" && current != nil {
			next.ChannelLogin = current.ChannelLogin
		}
		if next.ChannelName == "" && current != nil {
			next.ChannelName = current.ChannelName
		}
		if mutation.PreserveExpiry && active {
			next.ExpiresAt = current.ExpiresAt
		}
	}
	if active {
		next.BurstStartedAt = current.BurstStartedAt
		if next.RaidSessionID == "" {
			next.RaidSessionID = current.RaidSessionID
		}
		if next.RaidStartedAt == nil {
			next.RaidStartedAt = current.RaidStartedAt
		}
		if next.RaidRequestID == "" {
			next.RaidRequestID = current.RaidRequestID
		}
	}
	next.Version = "test-version"
	newRaw := b.storeState(channelID, &next)
	return ProjectStateResult{Changed: true, State: &next, Token: newRaw}, nil
}

func (b *fakeBackend) SaveFollowPayload(_ context.Context, follow FollowPayload) error {
	byChannel := b.payloads[follow.ChannelID]
	if byChannel == nil {
		byChannel = map[string]FollowPayload{}
		b.payloads[follow.ChannelID] = byChannel
	}
	byChannel[follow.EventID] = follow
	return nil
}

func (b *fakeBackend) GetFollowPayload(_ context.Context, channelID, eventID string) (*FollowPayload, error) {
	if b.payloadErr != nil {
		return nil, b.payloadErr
	}
	follow, ok := b.payloads[channelID][eventID]
	if !ok {
		return nil, nil
	}
	copied := follow
	return &copied, nil
}

func (b *fakeBackend) GetFollowPayloads(_ context.Context, channelID string, eventIDs []string) ([]*FollowPayload, error) {
	if b.payloadErr != nil {
		return nil, b.payloadErr
	}
	out := make([]*FollowPayload, len(eventIDs))
	for i, id := range eventIDs {
		if follow, ok := b.payloads[channelID][id]; ok {
			copied := follow
			out[i] = &copied
		}
	}
	return out, nil
}

func (b *fakeBackend) GetRaidMarker(_ context.Context, channelID string) (*RaidMarker, error) {
	return b.raidMarkers[channelID], nil
}

func (b *fakeBackend) GetBanCacheResult(_ context.Context, channelID, eventID string) (*BanCacheResult, error) {
	if b.banCacheErr != nil {
		return nil, b.banCacheErr
	}
	return b.banCache[channelID+"|"+eventID], nil
}

func (b *fakeBackend) AddRecentFollow(_ context.Context, channelID, eventID string, score int64) error {
	if b.recent[channelID] == nil {
		b.recent[channelID] = map[string]int64{}
	}
	b.recent[channelID][eventID] = score
	return nil
}

func (b *fakeBackend) TrimRecent(_ context.Context, channelID string, cutoff int64) error {
	for id, score := range b.recent[channelID] {
		if score <= cutoff {
			delete(b.recent[channelID], id)
		}
	}
	return nil
}

func (b *fakeBackend) AddTrackedFollow(_ context.Context, channelID, eventID string, score int64) error {
	if b.tracked[channelID] == nil {
		b.tracked[channelID] = map[string]int64{}
	}
	b.tracked[channelID][eventID] = score
	return nil
}

func (b *fakeBackend) AddRecentWindowToTracked(_ context.Context, channelID string, windowStart, now int64) error {
	for id, score := range b.recent[channelID] {
		if score >= windowStart && score <= now {
			if b.tracked[channelID] == nil {
				b.tracked[channelID] = map[string]int64{}
			}
			b.tracked[channelID][id] = now
		}
	}
	return nil
}

func sortedScores(entries map[string]int64, min, max int64) []string {
	type pair struct {
		id    string
		score int64
	}
	pairs := make([]pair, 0, len(entries))
	for id, score := range entries {
		if score >= min && score <= max {
			pairs = append(pairs, pair{id: id, score: score})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].score != pairs[j].score {
			return pairs[i].score < pairs[j].score
		}
		return pairs[i].id < pairs[j].id
	})
	out := make([]string, len(pairs))
	for i, item := range pairs {
		out[i] = item.id
	}
	return out
}

func (b *fakeBackend) TrackedEventIDs(_ context.Context, channelID string, now int64) ([]string, error) {
	return sortedScores(b.tracked[channelID], 0, now), nil
}

func (b *fakeBackend) CountRecent(_ context.Context, channelID string, min, max int64) (int64, error) {
	return int64(len(sortedScores(b.recent[channelID], min, max))), nil
}

func (b *fakeBackend) CountTracked(_ context.Context, channelID string, min, max int64) (int64, error) {
	return int64(len(sortedScores(b.tracked[channelID], min, max))), nil
}

func (b *fakeBackend) ActiveChannels(_ context.Context, now int64) ([]string, error) {
	ids := make([]string, 0)
	for id, expiresAt := range b.active {
		if expiresAt <= now {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (b *fakeBackend) QueueDue(_ context.Context, _ int64, _ int) ([]string, error) {
	if b.queueErr != nil {
		return nil, b.queueErr
	}
	return append([]string(nil), b.queueDue...), nil
}

func (b *fakeBackend) QueueData(_ context.Context, eventID string) (string, bool, error) {
	raw, ok := b.queueData[eventID]
	return raw, ok, nil
}

func (b *fakeBackend) QueueAck(_ context.Context, eventID string) error {
	b.queueAcks = append(b.queueAcks, eventID)
	delete(b.queueData, eventID)
	return nil
}

func (b *fakeBackend) QueueRemove(_ context.Context, eventID string) error {
	b.queueRemoves = append(b.queueRemoves, eventID)
	return nil
}

func (b *fakeBackend) QueueRetry(_ context.Context, eventID string, at int64) error {
	b.queueRetry[eventID] = at
	return nil
}

func (b *fakeBackend) Completed(_ context.Context, channelID, eventID string) (bool, error) {
	if b.completedErr != nil {
		return false, b.completedErr
	}
	return b.completed[channelID+"|"+eventID], nil
}

func (b *fakeBackend) MarkCompleted(_ context.Context, channelID, eventID string) error {
	if b.markErr != nil {
		return b.markErr
	}
	b.marks = append(b.marks, channelID+"|"+eventID)
	b.completed[channelID+"|"+eventID] = true
	return nil
}

func (b *fakeBackend) SuppressAnnouncement(_ context.Context, channelID, eventID string) (bool, error) {
	key := channelID + "|" + eventID
	if b.suppressed[key] {
		return true, nil
	}
	state := b.cachedState[channelID]
	if b.cachedDisabled[channelID] || state == nil || state.ExpiresAt <= b.now() ||
		(state.Mode != "silent" && state.Mode != "protection" && state.Mode != "attack") {
		return false, nil
	}
	b.suppressed[key] = true
	summary := b.summaries[channelID]
	if summary == nil {
		summary = &StoredSummary{ID: "summary-id", NotBefore: state.ExpiresAt}
		b.summaries[channelID] = summary
	}
	summary.Count++
	summary.Attack = summary.Attack || state.Mode == "attack"
	if state.ExpiresAt > summary.NotBefore {
		summary.NotBefore = state.ExpiresAt
	}
	return true, nil
}

func (b *fakeBackend) DueSummaries(_ context.Context, _ int64, limit int) ([]string, error) {
	out := append([]string(nil), b.summaryDue...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (b *fakeBackend) ClaimSummary(_ context.Context, channelID, token string) (*StoredSummary, bool, error) {
	summary := b.summaries[channelID]
	if summary == nil || b.summaryLocks[channelID] != "" {
		return nil, false, nil
	}
	state := b.cachedState[channelID]
	if state != nil && state.Mode != "normal" {
		if state.ExpiresAt > summary.NotBefore {
			summary.NotBefore = state.ExpiresAt
		}
		if state.Mode == "attack" {
			summary.Attack = true
		}
	}
	if summary.NotBefore > b.now() {
		return nil, false, nil
	}
	b.summaryLocks[channelID] = token
	copied := *summary
	return &copied, true, nil
}

func (b *fakeBackend) FinalizeSummary(_ context.Context, channelID, token, summaryID string, count int64, acked bool) error {
	b.finalized = append(b.finalized, finalizeCall{channelID: channelID, token: token, summaryID: summaryID, count: count, acked: acked})
	if b.summaryLocks[channelID] != token {
		return nil
	}
	delete(b.summaryLocks, channelID)
	if summary := b.summaries[channelID]; summary != nil && summary.ID == summaryID {
		if acked {
			summary.Count -= count
			if summary.Count <= 0 {
				delete(b.summaries, channelID)
			}
		}
	}
	return nil
}

func (b *fakeBackend) Preferences(_ context.Context, channelID string) (SummaryPreferences, error) {
	if b.preferencesErr != nil {
		return SummaryPreferences{}, b.preferencesErr
	}
	return b.preferences[channelID], nil
}

func (b *fakeBackend) Outcomes(_ context.Context, channelID string, startedAt, endedAt int64) (SummaryOutcome, error) {
	if b.outcomesErr != nil {
		return SummaryOutcome{}, b.outcomesErr
	}
	return b.outcomes[channelID], nil
}

func (b *fakeBackend) SendChat(_ context.Context, channelID, message string) (ChatResult, error) {
	if b.sendErr != nil {
		return ChatResult{}, b.sendErr
	}
	b.sentMessages = append(b.sentMessages, message)
	return b.sendResult, nil
}

func (b *fakeBackend) RecordRaidFollow(_ context.Context, follow FollowPayload) (*RaidSession, error) {
	b.recordRaidFollowCalls = append(b.recordRaidFollowCalls, follow)
	return b.session, nil
}

func (b *fakeBackend) FindRaidSession(_ context.Context, _ string, _ int64) (*RaidSession, error) {
	if b.findRaidErr != nil {
		return nil, b.findRaidErr
	}
	return b.session, nil
}

func (b *fakeBackend) ApplyRaidSessionMarker(_ context.Context, marker RaidMarker) error {
	b.applyMarkerCalls = append(b.applyMarkerCalls, marker)
	return nil
}

func (b *fakeBackend) FindAttackLog(_ context.Context, id bson.ObjectID) (*AttackLog, error) {
	return b.attackLogs[id], nil
}

func (b *fakeBackend) CreateAttackLog(_ context.Context, id bson.ObjectID, log *AttackLog) (*AttackLog, error) {
	if b.createLogErr != nil {
		return nil, b.createLogErr
	}
	if existing := b.attackLogs[id]; existing != nil {
		return existing, nil
	}
	b.attackLogs[id] = log
	return log, nil
}

func (b *fakeBackend) UpdateHateRaidSource(_ context.Context, _ bson.ObjectID, log *AttackLog) error {
	if b.sourceErr != nil {
		return b.sourceErr
	}
	b.sourceCalls = append(b.sourceCalls, log.TargetChannelID)
	return nil
}

func (b *fakeBackend) UserExists(_ context.Context, _ string) (bool, error) {
	return b.userExists, nil
}
