package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type fakeContextStore struct {
	session         map[string]any
	sessionByID     map[string]any
	sessionByStream map[string]any
	sessionErr      error
	snapshots       []map[string]any
	memories        map[string][]map[string]any
	chat            ChatWindowResult
	chatParams      []ChatWindowParams
}

func (f *fakeContextStore) FindSessionByID(context.Context, string, string) (map[string]any, error) {
	if f.sessionErr != nil {
		return nil, f.sessionErr
	}
	return f.sessionByID, nil
}

func (f *fakeContextStore) FindSessionByStreamID(context.Context, string, string) (map[string]any, error) {
	if f.sessionErr != nil {
		return nil, f.sessionErr
	}
	return f.sessionByStream, nil
}

func (f *fakeContextStore) FindLatestClosedSession(context.Context, string) (map[string]any, error) {
	if f.sessionErr != nil {
		return nil, f.sessionErr
	}
	return f.session, nil
}

func (f *fakeContextStore) FindSnapshots(context.Context, string, any) ([]map[string]any, error) {
	return f.snapshots, nil
}

func (f *fakeContextStore) FindMemories(_ context.Context, _ string, status string, _ int) ([]map[string]any, error) {
	return f.memories[status], nil
}

func (f *fakeContextStore) RetrieveChatWindow(_ context.Context, params ChatWindowParams) ChatWindowResult {
	f.chatParams = append(f.chatParams, params)
	return f.chat
}

func testContextStore(now time.Time) *fakeContextStore {
	sessionID := bson.NewObjectID()
	started := time.Date(2026, 6, 7, 18, 0, 0, 0, time.UTC)
	ended := started.Add(90 * time.Minute)
	session := map[string]any{
		"_id": sessionID, "channelID": "ch-ñ", "channel": "Canal🎬", "stream_id": "stream-ñ",
		"status": "offline", "started_at": started, "ended_at": ended,
		"average_viewers": int32(10), "peak_viewers": int32(20), "follows": int32(3),
		"subs": int32(2), "bits": int32(50), "donations": int32(1),
	}
	confirmed := make([]map[string]any, 0, 6)
	for i := 0; i < 6; i++ {
		confirmed = append(confirmed, map[string]any{
			"_id": bson.NewObjectID(), "status": "confirmed", "type": "channel_lore",
			"confidence": 0.8, "summary": "Resumen ☕", "content": "Contenido 🎬",
			"useCount": int32(i), "updatedAt": started.Add(time.Duration(i) * time.Minute),
			"lastUsedAt": started.Add(time.Duration(i) * time.Hour),
		})
	}
	archived := []map[string]any{{
		"_id": bson.NewObjectID(), "status": "archived", "type": "preference",
		"confidence": 0.5, "summary": "viejo", "content": "viejo", "useCount": int32(0),
		"updatedAt": started,
	}}
	return &fakeContextStore{
		session:   session,
		snapshots: []map[string]any{{"captured_at": started.Add(time.Minute), "viewers": int32(12), "title": "Título 🎬", "game_name": "Juego"}},
		memories:  map[string][]map[string]any{"confirmed": confirmed, "archived": archived},
		chat: ChatWindowResult{Items: []ChatMessageItem{
			{ChannelID: "ch-ñ", Username: "u1", UserID: "id1", Message: "hola café ☕", Timestamp: 1749320400},
			{ChannelID: "ch-ñ", Username: "u2", UserID: "id2", Message: "日本語 🎬", Timestamp: 1749320500},
		}},
	}
}

func TestBuildStreamSummaryContextMultibyteAndTierLimits(t *testing.T) {
	now := testFixedTime()
	store := testContextStore(now)
	builder := NewContextBuilder(&platform.Env{Vars: platform.MapVars{"STREAM_MEMORY_EXISTING_MEMORY_LIMIT": "30"}, Clock: newTestClock(now)}, store)
	result := builder.Build(context.Background(), BuildStreamSummaryContextParams{
		ChannelID: "ch-ñ",
		PlanTier:  "premium",
		Language:  "es",
	})
	if result.Error || result.Context == nil {
		t.Fatalf("result = %+v", result)
	}
	ctx := result.Context
	if ctx.Session.ID == "" || ctx.Session.DurationMinutes != 90 || ctx.Session.Channel != "Canal🎬" {
		t.Fatalf("session = %+v", ctx.Session)
	}
	if ctx.Session.StartedAt != "2026-06-07T18:00:00.000Z" || ctx.Session.EndedAt != "2026-06-07T19:30:00.000Z" {
		t.Fatalf("session dates = %+v", ctx.Session)
	}
	if len(ctx.Snapshots) != 1 || ctx.Snapshots[0].Title != "Título 🎬" {
		t.Fatalf("snapshots = %+v", ctx.Snapshots)
	}
	if len(ctx.ExistingMemories) != 5 || ctx.ExistingMemories[0].Summary != "Resumen ☕" || len(ctx.ArchivedMemories) != 1 {
		t.Fatalf("memories existing=%d archived=%d", len(ctx.ExistingMemories), len(ctx.ArchivedMemories))
	}
	if ctx.Language != "es" || len(ctx.ChatMessages) != 2 || len(ctx.SampledChatMessages) != 2 || ctx.SampledChatMessages[1].Message != "日本語 🎬" {
		t.Fatalf("language/chat = %s %+v", ctx.Language, ctx.SampledChatMessages)
	}
	if len(store.chatParams) != 1 || store.chatParams[0].Limit != ChatWindowLimitPremium {
		t.Fatalf("chat params = %+v", store.chatParams)
	}
	// Without a configured language, baseline detection keys are English/Spanish
	// names that never equal 'en'/'es', so the effective language falls back to es.
	langResult := builder.Build(context.Background(), BuildStreamSummaryContextParams{ChannelID: "ch-ñ", PlanTier: "free"})
	if langResult.Error || langResult.Context.Language != "es" {
		t.Fatalf("language fallback = %+v", langResult.Context)
	}
	if len(langResult.Context.ExistingMemories) != MemoryExampleLimitFree {
		t.Fatalf("free memory examples = %d", len(langResult.Context.ExistingMemories))
	}
}

func TestBuildStreamSummaryContextErrors(t *testing.T) {
	now := testFixedTime()
	store := testContextStore(now)
	builder := NewContextBuilder(&platform.Env{Clock: newTestClock(now)}, store)
	if res := builder.Build(context.Background(), BuildStreamSummaryContextParams{ChannelID: "   "}); !res.Error || res.Message != "Invalid channel ID" {
		t.Fatalf("invalid channel = %+v", res)
	}
	store.session = nil
	if res := builder.Build(context.Background(), BuildStreamSummaryContextParams{ChannelID: "ch"}); !res.Error || res.Message != "No closed stream session found" {
		t.Fatalf("no session = %+v", res)
	}
	store.session = testContextStore(now).session
	store.sessionErr = errors.New("mongo down")
	if res := builder.Build(context.Background(), BuildStreamSummaryContextParams{ChannelID: "ch"}); !res.Error || res.Message != "Failed to build stream summary context" {
		t.Fatalf("mongo error = %+v", res)
	}
}

type fakeWorkflowStore struct {
	now         time.Time
	personality map[string]any
	streamer    *StreamerAccount
	language    string
	upserts     []map[string]any
	user        map[string]any
	config      *RunConfig
}

func (f *fakeWorkflowStore) GetRunConfig(context.Context, string) (RunConfig, error) {
	if f.config != nil {
		return *f.config, nil
	}
	return RunConfigFromPersonality(f.personality), nil
}

func (f *fakeWorkflowStore) GetStreamerAccount(context.Context, string) (*StreamerAccount, error) {
	return f.streamer, nil
}

func (f *fakeWorkflowStore) GetLanguage(context.Context, string) (string, error) {
	return f.language, nil
}

func (f *fakeWorkflowStore) FindPersonality(context.Context, string) (map[string]any, error) {
	return f.personality, nil
}

func (f *fakeWorkflowStore) UpsertSummary(_ context.Context, channelID, sessionID, source string, setFields map[string]any, setOnInsert map[string]any) (string, error) {
	f.upserts = append(f.upserts, map[string]any{
		"channelID": channelID, "sessionID": sessionID, "source": source,
		"set": setFields, "insert": setOnInsert,
	})
	return "summary-1", nil
}

func (f *fakeWorkflowStore) FindUserByTwitchAccount(context.Context, string) (map[string]any, error) {
	return f.user, nil
}

func TestRunStreamMemoryWorkflowSkippedAndThresholdNoop(t *testing.T) {
	now := testFixedTime()
	env := &platform.Env{Vars: platform.MapVars{}, Clock: newTestClock(now)}
	store := &fakeWorkflowStore{
		now: now,
		personality: map[string]any{
			"streamSummariesEnabled": false,
			"learningConfig":         map[string]any{"enabled": true, "postStreamSummaryEnabled": true},
		},
		streamer: &StreamerAccount{ID: "ch", Name: "Canal🎬"},
	}
	svc := NewWorkflowService(env, store, nil, nil, nil, nil)
	svc.Stdout = &bytes.Buffer{}
	result, err := svc.RunStreamMemoryWorkflow(context.Background(), RunStreamMemoryWorkflowInput{ChannelID: "ch", Source: "stream_offline"})
	if err != nil || result.Error || result.Status != "skipped" || !strings.Contains(result.Message, "disabled") {
		t.Fatalf("skip result = %+v err=%v", result, err)
	}

	contextStore := testContextStore(now)
	contextStore.chat = ChatWindowResult{Items: []ChatMessageItem{{ChannelID: "ch", Username: "u", UserID: "u", Message: "hola", Timestamp: 1749320400}}}
	builder := NewContextBuilder(env, contextStore)
	store.personality = map[string]any{
		"streamSummariesEnabled": true,
		"language":               "en",
		"learningConfig": map[string]any{
			"enabled": true, "postStreamSummaryEnabled": true,
			"summaryMinDurationMinutes": 20, "summaryMinChatMessages": 30,
		},
	}
	svc = NewWorkflowService(env, store, builder, nil, nil, nil)
	svc.Stdout = &bytes.Buffer{}
	checks := 0
	noop, err := svc.RunStreamMemoryWorkflow(context.Background(), RunStreamMemoryWorkflowInput{
		ChannelID:    "ch-ñ",
		Source:       "stream_offline",
		AssertActive: func() error { checks++; return nil },
	})
	if err != nil || noop.Error || noop.Status != "noop" || noop.SummaryID != "summary-1" {
		t.Fatalf("noop result = %+v err=%v", noop, err)
	}
	if checks == 0 || len(store.upserts) != 1 {
		t.Fatalf("checks=%d upserts=%+v", checks, store.upserts)
	}
	setFields := store.upserts[0]["set"].(map[string]any)
	if setFields["status"] != "noop" || setFields["headline"] != "Stream summary for Canal🎬" {
		t.Fatalf("saved noop fields = %#v", setFields)
	}
}

func TestRunStreamMemoryWorkflowAppliedWithFakeProvider(t *testing.T) {
	now := testFixedTime()
	clock := newTestClock(now)
	env := &platform.Env{Vars: platform.MapVars{"OPENROUTER_API_KEY": "test"}, Clock: clock}
	contextStore := testContextStore(now)
	builder := NewContextBuilder(env, contextStore)
	personality := map[string]any{
		"streamSummariesEnabled": true,
		"language":               "en",
		"learningConfig": map[string]any{
			"enabled": true, "postStreamSummaryEnabled": true,
			"autoApplyCreates": true, "autoApplyEdits": true, "autoApplyArchives": true, "autoApplyPermanentDeletes": true,
			"createMinConfidence": 0.5, "editMinConfidence": 0.5, "archiveMinConfidence": 0.5, "deleteMinConfidence": 0.5,
			"maxActionsPerRun": 20, "maxDeletesPerRun": 5,
			"summaryMinDurationMinutes": 1, "summaryMinChatMessages": 1,
		},
	}
	workflowStore := &fakeWorkflowStore{
		now:         now,
		personality: personality,
		streamer:    &StreamerAccount{ID: "ch-ñ", Name: "Canal🎬", PlanTier: "free"},
		language:    "en",
		user:        nil,
	}
	memoryStore := newFakeMemoryStore(now)
	memoryStore.personalities["default"] = personality
	memoryStore.streamers["ch-ñ"] = workflowStore.streamer
	memories := NewMemoryService(memoryStore, memoryStore.Now)
	apply := NewApplyService(memories)

	responseContent := `{"summary":{"headline":"Resumen 🎬","recap":"Recap ñ","highlights":["Uno ☕"]},"actions":[{"action":"create","type":"channel_lore","targetMemoryId":"","summary":"Nueva ☕","content":"Contenido 🎬","confidence":0.9,"risk":"low","reason":"repetido","evidence":["chat"]}]}`
	responsePayload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": responseContent}}},
	})
	decider := &Decider{
		store:      workflowStore,
		http:       doerReturning(200, string(responsePayload)),
		vars:       platform.MapVars{},
		clock:      clock,
		now:        clock.Now,
		maxActions: 24,
		SendUsage: func(context.Context, platform.AIUsage) error {
			return nil
		},
	}
	svc := NewWorkflowService(env, workflowStore, builder, decider, apply, memories)
	stdout := &bytes.Buffer{}
	svc.Stdout = stdout
	var metricActions []StreamMemoryActionMetricInput
	svc.RecordActionMetric = func(_ context.Context, input StreamMemoryActionMetricInput) {
		metricActions = append(metricActions, input)
	}
	checks := 0
	result, err := svc.RunStreamMemoryWorkflow(context.Background(), RunStreamMemoryWorkflowInput{
		ChannelID:    "ch-ñ",
		SessionID:    "session",
		StreamID:     "stream",
		Source:       "stream_offline",
		AssertActive: func() error { checks++; return nil },
	})
	if err != nil || result.Error || result.Status != "applied" || result.SummaryID != "summary-1" {
		t.Fatalf("result = %+v err=%v", result, err)
	}
	if checks == 0 || len(workflowStore.upserts) != 1 || len(memoryStore.memories) != 1 {
		t.Fatalf("checks=%d upserts=%d memories=%d", checks, len(workflowStore.upserts), len(memoryStore.memories))
	}
	setFields := workflowStore.upserts[0]["set"].(map[string]any)
	if setFields["status"] != "applied" || setFields["headline"] != "Resumen 🎬" {
		t.Fatalf("summary set = %#v", setFields)
	}
	if len(metricActions) != 1 || metricActions[0].Action != "create:applied" || metricActions[0].Count != 1 {
		t.Fatalf("metrics = %+v", metricActions)
	}
	if !strings.Contains(stdout.String(), "[STREAM MEMORY] channelID=ch-ñ") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}
