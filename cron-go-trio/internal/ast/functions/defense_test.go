package functions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type defenseFakeRaidStore struct {
	session           bson.M
	settings          bson.M
	planTier          string
	requests          map[string]bson.M
	manualRequestSet  string
	eligibleMarks     int
	findSessionErr    error
	updateRequestHook func(filter, set bson.M)
}

func newDefenseFakeRaidStore() *defenseFakeRaidStore {
	return &defenseFakeRaidStore{
		requests: map[string]bson.M{},
	}
}

func (s *defenseFakeRaidStore) FindActiveSession(_ context.Context, channelID, sessionID string, now time.Time) (bson.M, error) {
	if s.findSessionErr != nil {
		return nil, s.findSessionErr
	}
	if s.session == nil || doc.String(s.session, "_id") != sessionID || doc.String(s.session, "channelID") != channelID {
		return nil, nil
	}
	if !doc.Time(s.session["expiresAt"]).After(now) {
		return nil, nil
	}
	return maps.Clone(s.session), nil
}

func (s *defenseFakeRaidStore) FindSettings(_ context.Context, _ string) (bson.M, error) {
	if s.settings == nil {
		return bson.M{}, nil
	}
	return maps.Clone(s.settings), nil
}

func (s *defenseFakeRaidStore) FindRequest(_ context.Context, id string) (bson.M, error) {
	row, ok := s.requests[id]
	if !ok {
		return nil, nil
	}
	return maps.Clone(row), nil
}

func (s *defenseFakeRaidStore) FindOwnerPlanTier(_ context.Context, _ string) (string, error) {
	return s.planTier, nil
}

func (s *defenseFakeRaidStore) InsertRequest(_ context.Context, id string, values bson.M) error {
	if _, exists := s.requests[id]; !exists {
		row := maps.Clone(values)
		row["_id"] = id
		s.requests[id] = row
	}
	return nil
}

func (s *defenseFakeRaidStore) SetSessionManualRequest(_ context.Context, _, requestID string) error {
	s.manualRequestSet = requestID
	return nil
}

func (s *defenseFakeRaidStore) MarkFollowersEligible(_ context.Context, _, _, _ string, _, _ time.Time) error {
	s.eligibleMarks++
	return nil
}

func (s *defenseFakeRaidStore) UpdateRequest(_ context.Context, filter, set bson.M) error {
	if s.updateRequestHook != nil {
		s.updateRequestHook(filter, set)
	}
	id := doc.String(filter, "_id")
	row, ok := s.requests[id]
	if !ok {
		return nil
	}
	if wantStatus := doc.String(filter, "status"); wantStatus != "" && doc.String(row, "status") != wantStatus {
		return nil
	}
	for k, v := range set {
		row[k] = v
	}
	return nil
}

type defenseFakeBackend struct {
	now              time.Time
	uuid             string
	randSeq          int
	raidSession      bson.M
	status           bson.M
	statusErr        error
	findErr          error
	projectErr       error
	cancelledThrough int64
	projectChanged   bool
	projectState     bson.M
	projectedCalls   []bson.M
	enqueuedEvents   []struct {
		id    string
		event bson.M
		score int64
	}
	enqueueErr error
	store      *defenseFakeRaidStore
}

func newDefenseFakeBackend() *defenseFakeBackend {
	return &defenseFakeBackend{
		now:            time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC),
		uuid:           "11111111-2222-4333-8444-555555555555",
		projectChanged: true,
		store:          newDefenseFakeRaidStore(),
	}
}

func (f *defenseFakeBackend) Now() time.Time     { return f.now }
func (f *defenseFakeBackend) NewUUID() string    { return f.uuid }
func (f *defenseFakeBackend) RandIntN(n int) int { v := f.randSeq % n; f.randSeq++; return v }

func (f *defenseFakeBackend) FindRaidSession(_ context.Context, _ string, _ int64) (bson.M, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.raidSession, nil
}

func (f *defenseFakeBackend) GetStatus(_ context.Context, _ string) (bson.M, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	return f.status, nil
}

func (f *defenseFakeBackend) ProjectState(_ context.Context, _ string, mutation bson.M) (raids.Projection, error) {
	f.projectedCalls = append(f.projectedCalls, mutation)
	if f.projectErr != nil {
		return raids.Projection{}, f.projectErr
	}
	state := f.projectState
	if state == nil {
		state = doc.Map(mutation["state"])
	}
	if f.projectChanged && state != nil {
		f.status = maps.Clone(state)
	}
	return raids.Projection{Changed: f.projectChanged, State: state}, nil
}

func (f *defenseFakeBackend) CancelledThrough(_ context.Context, _ string) (int64, error) {
	return f.cancelledThrough, nil
}

func (f *defenseFakeBackend) EnqueueManualAttack(_ context.Context, eventID string, payload bson.M, scoreMs int64) error {
	if f.enqueueErr != nil {
		return f.enqueueErr
	}
	f.enqueuedEvents = append(f.enqueuedEvents, struct {
		id    string
		event bson.M
		score int64
	}{eventID, payload, scoreMs})
	return nil
}

func (s *defenseFakeRaidStore) HasFollower(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (f *defenseFakeBackend) RaidStore(_ context.Context) (raids.BanStore, error) {
	return struct {
		*defenseFakeRaidStore
		*defenseFakeBackend
	}{f.store, f}, nil
}

func defenseTestEngine(t *testing.T, fb *defenseFakeBackend) *ast.Engine {
	t.Helper()
	reg := ast.NewRegistry()
	if err := registerDefenseWithBackend(reg, fb); err != nil {
		t.Fatalf("registerDefenseWithBackend: %v", err)
	}
	eng, err := ast.NewEngine(&core.Env{}, ast.Options{Functions: reg})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng
}

func TestDefenseRegistrationMetadataAndPermissions(t *testing.T) {
	reg := ast.NewRegistry()
	if err := registerDefense(reg, Deps{}); err != nil {
		t.Fatalf("registerDefense must be side-effect-free: %v", err)
	}
	entry, ok := reg.Lookup("bot.mode")
	if !ok || entry.Metadata == nil {
		t.Fatalf("bot.mode not registered")
	}
	if entry.Metadata.Category != "defense" || entry.Metadata.MinUserLevel != 7 || entry.Metadata.Syntax != "bot.mode attack|status" {
		t.Fatalf("unexpected bot.mode metadata: %+v", entry.Metadata)
	}

	fb := newDefenseFakeBackend()
	eng := defenseTestEngine(t, fb)

	// Viewer rejected by engine gate
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "100"
	ec.UserLevel = 1
	if got := moderationEval(t, eng, `$(bot.mode status)`, ec); !strings.Contains(got, "permission denied") {
		t.Fatalf("viewer got %q, want permission denied", got)
	}

	// Authored command bypasses function permission gate
	ec.SkipFunctionPermissions = true
	if got := moderationEval(t, eng, `$(bot.mode status)`, ec); got != "Follow defense is normal." {
		t.Fatalf("authored status got %q", got)
	}
}

func TestDefenseStatusAndManualAttack(t *testing.T) {
	fb := newDefenseFakeBackend()
	eng := defenseTestEngine(t, fb)

	makeCtx := func() *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserLevel = 7
		ec.Streamer = &ast.Streamer{ID: "100", Name: "CaféStream🎵"}
		return ec
	}

	// Usage on missing/unknown action
	if got := moderationEval(t, eng, `$(bot.mode)`, makeCtx()); got != "Usage: $(bot.mode attack) or $(bot.mode status)" {
		t.Fatalf("empty usage = %q", got)
	}
	if got := moderationEval(t, eng, `$(bot.mode unknown)`, makeCtx()); got != "Usage: $(bot.mode attack) or $(bot.mode status)" {
		t.Fatalf("unknown usage = %q", got)
	}

	// Status when normal / active / expired (with ceiling rounding)
	if got := moderationEval(t, eng, `$(bot.mode status)`, makeCtx()); got != "Follow defense is normal." {
		t.Fatalf("nil status = %q", got)
	}
	fb.status = bson.M{"mode": "protection", "expiresAt": fb.now.UnixMilli() + 1501}
	if got := moderationEval(t, eng, `$(bot.mode status)`, makeCtx()); got != "Follow defense mode: protection. 2s remaining." {
		t.Fatalf("ceil status = %q", got)
	}
	fb.status = bson.M{"mode": "attack", "expiresAt": fb.now.UnixMilli() - 5000}
	if got := moderationEval(t, eng, `$(bot.mode status)`, makeCtx()); got != "Follow defense mode: attack. 0s remaining." {
		t.Fatalf("expired status = %q", got)
	}

	// Manual attack without raid session projects state and enqueues manual_attack preserving UTF-8 channel name
	fb.status = nil
	if got := moderationEval(t, eng, `$(bot.mode attack)`, makeCtx()); got != "Attack mode queued." {
		t.Fatalf("manual attack = %q", got)
	}
	if len(fb.projectedCalls) != 1 || len(fb.enqueuedEvents) != 1 {
		t.Fatalf("expected 1 projection and 1 queued event, got %d / %d", len(fb.projectedCalls), len(fb.enqueuedEvents))
	}
	payload := doc.Map(fb.enqueuedEvents[0].event, "payload")
	if doc.String(payload, "channelName") != "CaféStream🎵" || doc.String(payload, "triggeredBy") != "manual" {
		t.Fatalf("unexpected manual_attack payload: %+v", payload)
	}

	// Unchanged projection skips enqueue and reports recorded raid followers when state is not active attack
	fb.enqueuedEvents = nil
	fb.projectChanged = false
	fb.status = bson.M{"mode": "normal", "expiresAt": int64(0)}
	if got := moderationEval(t, eng, `$(bot.mode attack)`, makeCtx()); got != "Recorded raid followers queued for moderation." {
		t.Fatalf("non-attack response = %q", got)
	}
	if len(fb.enqueuedEvents) != 0 {
		t.Fatalf("expected no enqueue when projection unchanged")
	}
}

func TestDefenseLiveRaidSessionEligibilityAndFailures(t *testing.T) {
	fb := newDefenseFakeBackend()
	eng := defenseTestEngine(t, fb)

	makeCtx := func() *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserLevel = 7
		return ec
	}

	sessionID := "raid-sess-1"
	activeSession := bson.M{
		"_id":          sessionID,
		"channelID":    "100",
		"startedAt":    fb.now.Add(-2 * time.Minute),
		"endedAt":      nil,
		"captureUntil": fb.now.Add(5 * time.Minute),
		"expiresAt":    fb.now.Add(72 * time.Hour),
	}
	fb.raidSession = activeSession
	fb.store.session = activeSession
	fb.store.settings = bson.M{"enabled": true, "attackModeEnabled": true, "silentDurationSeconds": 90}

	// 1. Free channel outside live protection must fail with eligibility error
	fb.store.planTier = billing.Free
	fb.status = bson.M{"mode": "normal", "expiresAt": int64(0)}
	parsed := eng.Parse(`$(bot.mode attack)`)
	if _, err := eng.Evaluate(t.Context(), parsed.AST, makeCtx()); err == nil || !strings.Contains(err.Error(), "Free channels can activate raid attack mode only while live protection is active") {
		t.Fatalf("expected free eligibility error, got %v", err)
	}

	// 2. Free channel during active raid protection succeeds, activates session_attack, marks followers eligible, moves authorizing -> pending
	fb.status = bson.M{"mode": "protection", "raidSessionID": sessionID, "expiresAt": fb.now.UnixMilli() + 60000}
	fb.projectChanged = true
	if got := moderationEval(t, eng, `$(bot.mode attack)`, makeCtx()); got != "Attack mode queued." {
		t.Fatalf("free live protection attack = %q", got)
	}
	if fb.store.manualRequestSet == "" || fb.store.eligibleMarks != 1 {
		t.Fatalf("expected manualRequestSet and follower eligibility mark, got req=%q marks=%d", fb.store.manualRequestSet, fb.store.eligibleMarks)
	}
	if req := fb.store.requests[fb.store.manualRequestSet]; doc.String(req, "status") != "pending" {
		t.Fatalf("expected request transitioned to pending, got %+v", req)
	}

	// 3. Free channel when session_attack projection fails to change cancels request
	fb.uuid = "22222222-2222-4333-8444-555555555555"
	fb.status = bson.M{"mode": "protection", "raidSessionID": sessionID, "expiresAt": fb.now.UnixMilli() + 60000}
	fb.projectChanged = false
	fb.projectState = bson.M{"mode": "normal", "expiresAt": int64(0)}
	if _, err := eng.Evaluate(t.Context(), parsed.AST, makeCtx()); err == nil || !strings.Contains(err.Error(), "Live protection ended before attack mode could be activated") {
		t.Fatalf("expected free protection-ended error, got %v", err)
	}

	// 4. Paid channel when session_attack projection fails degrades includeFuture=false and still queues recorded raid followers
	fb.uuid = "33333333-2222-4333-8444-555555555555"
	fb.store.planTier = billing.Pro
	fb.status = bson.M{"mode": "protection", "raidSessionID": sessionID, "expiresAt": fb.now.UnixMilli() + 60000}
	fb.projectChanged = false
	fb.projectState = bson.M{"mode": "normal", "expiresAt": int64(0)}
	if got := moderationEval(t, eng, `$(bot.mode attack)`, makeCtx()); got != "Recorded raid followers queued for moderation." {
		t.Fatalf("paid degraded raid attack = %q", got)
	}
	hash := sha256.Sum256([]byte(`["100","raid-sess-1","33333333-2222-4333-8444-555555555555"]`))
	reqID := hex.EncodeToString(hash[:])
	if req := fb.store.requests[reqID]; req["includeFuture"] != false || doc.String(req, "status") != "pending" {
		t.Fatalf("expected paid request degraded to includeFuture=false pending, got %+v", req)
	}

	// 5. Disabled settings rejected
	fb.uuid = "44444444-2222-4333-8444-555555555555"
	fb.store.settings = bson.M{"enabled": true, "attackModeEnabled": false}
	if _, err := eng.Evaluate(t.Context(), parsed.AST, makeCtx()); err == nil || !strings.Contains(err.Error(), "Enable Follow Defense and attack mode first") {
		t.Fatalf("expected disabled settings error, got %v", err)
	}

	// 6. Channel cancellation fence rejects request
	fb.store.settings = bson.M{"enabled": true, "attackModeEnabled": true}
	fb.cancelledThrough = fb.now.UnixMilli() + 1000
	if _, err := eng.Evaluate(t.Context(), parsed.AST, makeCtx()); err == nil || !strings.Contains(err.Error(), "expired or was cancelled") {
		t.Fatalf("expected cancellation fence error, got %v", err)
	}

	// 7. Provider error propagates
	fb.cancelledThrough = 0
	fb.statusErr = errors.New("redis down")
	if _, err := eng.Evaluate(t.Context(), eng.Parse(`$(bot.mode status)`).AST, makeCtx()); err == nil {
		t.Fatalf("expected status error to propagate")
	}
}

func TestDefenseLiveAdmissionDenialsDoNotWrite(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*defenseFakeBackend)
		want   string
	}{
		{"expired session", func(b *defenseFakeBackend) { b.store.session["expiresAt"] = b.now }, "expired or not found"},
		{"wrong channel", func(b *defenseFakeBackend) { b.store.session["channelID"] = "other" }, "expired or not found"},
		{"disabled", func(b *defenseFakeBackend) { b.store.settings = bson.M{"enabled": false} }, "Enable Follow Defense"},
		{"ended session", func(b *defenseFakeBackend) { b.store.session["endedAt"] = b.now }, "Free channels"},
		{"capture boundary", func(b *defenseFakeBackend) { b.store.session["captureUntil"] = b.now }, "Free channels"},
		{"wrong session", func(b *defenseFakeBackend) { b.status["raidSessionID"] = "new" }, "Free channels"},
		{"expired protection", func(b *defenseFakeBackend) { b.status["expiresAt"] = b.now.UnixMilli() }, "Free channels"},
		{"silent mode", func(b *defenseFakeBackend) { b.status["mode"] = "silent" }, "Free channels"},
		{"cancelled", func(b *defenseFakeBackend) { b.cancelledThrough = b.now.UnixMilli() }, "expired or was cancelled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fb := newDefenseFakeBackend()
			fb.raidSession = bson.M{"_id": "s", "channelID": "42", "expiresAt": fb.now.Add(time.Hour), "captureUntil": fb.now.Add(time.Minute)}
			fb.store.session = maps.Clone(fb.raidSession)
			fb.status = bson.M{"mode": "protection", "raidSessionID": "s", "expiresAt": fb.now.UnixMilli() + 1}
			test.change(fb)
			h := defenseHandlers{backend: fb}
			if err := h.triggerAttackMode(t.Context(), "42", "", ""); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q, got %v", test.want, err)
			}
			if len(fb.store.requests) != 0 || fb.store.manualRequestSet != "" || fb.store.eligibleMarks != 0 || len(fb.projectedCalls) != 0 || len(fb.enqueuedEvents) != 0 {
				t.Fatal("denial wrote a raid request, projected state or fell through to manual attack")
			}
		})
	}
}

func TestDefenseAcceptedReplayChecksIdentityAndExpiry(t *testing.T) {
	fb := newDefenseFakeBackend()
	fb.raidSession = bson.M{"_id": "s", "channelID": "42", "startedAt": fb.now, "expiresAt": fb.now.Add(2 * time.Hour), "captureUntil": fb.now.Add(time.Minute)}
	fb.store.session = maps.Clone(fb.raidSession)
	fb.status = bson.M{"mode": "protection", "raidSessionID": "s", "expiresAt": fb.now.UnixMilli() + 1}
	h := defenseHandlers{backend: fb}
	attack := func() error { return h.triggerAttackMode(t.Context(), "42", "", "") }
	if err := attack(); err != nil {
		t.Fatal(err)
	}
	request := fb.store.requests[fb.store.manualRequestSet]
	if request["actorID"] != "authorized-command" || request["userID"] != "" || request["origin"] != "live" || request["includeFuture"] != true ||
		request["expiresAt"] != fb.now.Add(time.Hour) || request["purgeAt"] != fb.now.Add(7*24*time.Hour) {
		t.Fatal(request)
	}
	fb.status = nil
	if err := attack(); err != nil {
		t.Fatal("accepted replay lost its original authority", err)
	}
	request["origin"] = "history"
	if err := attack(); err == nil || !strings.Contains(err.Error(), "different targets") {
		t.Fatal("accepted a different origin", err)
	}
	request["origin"] = "live"
	fb.now = fb.now.Add(time.Hour)
	if err := attack(); err == nil || !strings.Contains(err.Error(), "expired or was cancelled") {
		t.Fatal("accepted expired replay", err)
	}
	if len(fb.projectedCalls) != 1 || fb.store.eligibleMarks != 1 || len(fb.store.requests) != 1 {
		t.Fatal("replayed activation")
	}
}
