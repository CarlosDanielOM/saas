package memory

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

type fakeMemoryStore struct {
	now            time.Time
	personalities  map[string]map[string]any
	streamers      map[string]*StreamerAccount
	memories       map[string]map[string]any
	embeds         []EmbeddingUpsertParams
	embedDeletes   []string
	pointUpdates   []int64
	embedErr       error
	deleteEmbedErr error
	logs           []map[string]any
}

func newFakeMemoryStore(now time.Time) *fakeMemoryStore {
	return &fakeMemoryStore{
		now:           now,
		personalities: map[string]map[string]any{},
		streamers:     map[string]*StreamerAccount{},
		memories:      map[string]map[string]any{},
	}
}

func (f *fakeMemoryStore) GetPersonality(context.Context, string) (map[string]any, error) {
	return f.personalities["default"], nil
}

func (f *fakeMemoryStore) GetStreamerAccount(_ context.Context, channelID string) (*StreamerAccount, error) {
	if account, ok := f.streamers[channelID]; ok {
		return account, nil
	}
	return &StreamerAccount{ID: channelID, Name: "Canal🎬"}, nil
}

func (f *fakeMemoryStore) FindMemoryByID(_ context.Context, channelID, memoryID string) (map[string]any, error) {
	if memory, ok := f.memories[memoryID]; ok {
		if docStringValue(memory, "channelID") == channelID {
			return memory, nil
		}
	}
	return nil, nil
}

func (f *fakeMemoryStore) FindMemoryByFingerprint(_ context.Context, channelID, fingerprint string) (map[string]any, error) {
	for _, memory := range f.memories {
		if docStringValue(memory, "channelID") == channelID && docStringValue(memory, "fingerprint") == fingerprint {
			return memory, nil
		}
	}
	return nil, nil
}

func (f *fakeMemoryStore) CountMemories(_ context.Context, channelID, status string) (int64, error) {
	var count int64
	for _, memory := range f.memories {
		if docStringValue(memory, "channelID") == channelID && docStringValue(memory, "status") == status {
			count++
		}
	}
	return count, nil
}

func (f *fakeMemoryStore) InsertMemory(_ context.Context, document map[string]any) error {
	id := IDString(document["_id"])
	f.memories[id] = document
	return nil
}

func (f *fakeMemoryStore) SaveMemory(_ context.Context, memory map[string]any) error {
	f.memories[IDString(memory["_id"])] = memory
	return nil
}

func (f *fakeMemoryStore) DeleteMemory(_ context.Context, _ string, memoryID string) error {
	delete(f.memories, memoryID)
	return nil
}

func (f *fakeMemoryStore) UpdateMemoryQdrantPointID(_ context.Context, memoryID any, pointID int64) error {
	f.pointUpdates = append(f.pointUpdates, pointID)
	if memoryID != nil {
		if memory, ok := f.memories[IDString(memoryID)]; ok {
			memory["qdrantPointID"] = pointID
		}
	}
	return nil
}

func (f *fakeMemoryStore) UpsertMemoryEmbedding(_ context.Context, params EmbeddingUpsertParams) error {
	if f.embedErr != nil {
		return f.embedErr
	}
	f.embeds = append(f.embeds, params)
	return nil
}

func (f *fakeMemoryStore) DeleteMemoryEmbedding(_ context.Context, pointID int64, channelID, memoryID string) error {
	if f.deleteEmbedErr != nil {
		return f.deleteEmbedErr
	}
	f.embedDeletes = append(f.embedDeletes, memoryID)
	return nil
}

func (f *fakeMemoryStore) Now() time.Time { return f.now }

func (f *fakeMemoryStore) LogError(_ context.Context, _ string, fields map[string]any) {
	f.logs = append(f.logs, fields)
}

func docStringValue(value map[string]any, key string) string {
	if text, ok := value[key].(string); ok {
		return text
	}
	return ""
}

func TestCreateMemoryMultibyteAutoConfirmAndDedupe(t *testing.T) {
	now := testFixedTime()
	store := newFakeMemoryStore(now)
	store.personalities["default"] = map[string]any{
		"learningConfig": map[string]any{
			"enabled":              true,
			"autoConfirmEnabled":   true,
			"autoConfirmThreshold": 0.8,
		},
	}
	service := NewMemoryService(store, store.Now)
	longSummary := strings.Repeat("🎬", 190)
	confidence := 0.88
	result := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{
		ChannelID:  " ch-ñ ",
		Type:       MemoryTypeChannelLore,
		Risk:       MemoryRiskLow,
		Confidence: &confidence,
		Subject:    &MemorySubjectInput{Scope: "channel"},
		Content:    "Café ☕ 日本語 🎬",
		Summary:    longSummary,
		CreatedBy:  &MemoryActorInput{Source: "system", Username: "stream_memory_worker"},
	})
	if result.Error || result.Memory == nil {
		t.Fatalf("create result = %+v", result)
	}
	if result.Memory["status"] != MemoryStatusConfirmed {
		t.Fatalf("status = %#v", result.Memory["status"])
	}
	summary := doc.String(result.Memory, "summary")
	if runeLen(summary) != 180 || !strings.HasSuffix(summary, "...") || strings.Contains(summary, "\uFFFD") {
		t.Fatalf("summary bound = %q (%d runes)", summary, runeLen(summary))
	}
	if doc.String(result.Memory, "content") != "Café ☕ 日本語 🎬" {
		t.Fatalf("content = %q", doc.String(result.Memory, "content"))
	}
	if len(store.embeds) != 1 {
		t.Fatalf("embedding upserts = %d", len(store.embeds))
	}
	embed := store.embeds[0]
	if embed.ChannelID != "ch-ñ" || embed.MemoryID != IDString(result.Memory["_id"]) || embed.Summary != summary {
		t.Fatalf("embed params = %+v", embed)
	}
	if _, ok := result.Memory["_id"].(bson.ObjectID); !ok {
		t.Fatalf("_id type = %T", result.Memory["_id"])
	}

	// Same channel/type/scope/summary reuses and updates the memory.
	updatedConfidence := 0.95
	again := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{
		ChannelID:   "ch-ñ",
		Type:        MemoryTypeChannelLore,
		Risk:        MemoryRiskLow,
		Confidence:  &updatedConfidence,
		Subject:     &MemorySubjectInput{Scope: "channel"},
		Content:     "Café ☕ 日本語 🎬 actualizado",
		Summary:     longSummary,
		ForceStatus: MemoryStatusConfirmed,
	})
	if again.Error || again.Memory == nil {
		t.Fatalf("update result = %+v", again)
	}
	if IDString(again.Memory["_id"]) != IDString(result.Memory["_id"]) {
		t.Fatal("dedupe did not reuse existing memory")
	}
	if again.Memory["confidence"] != 0.95 {
		t.Fatalf("confidence = %#v", again.Memory["confidence"])
	}
	if len(store.memories) != 1 {
		t.Fatalf("memory count = %d", len(store.memories))
	}
}

func TestCreateMemoryValidationPolicyLearningAndLimits(t *testing.T) {
	now := testFixedTime()
	store := newFakeMemoryStore(now)
	service := NewMemoryService(store, store.Now)
	if res := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Content: ""}); !res.Error || res.Message != "channelID and content are required" {
		t.Fatalf("missing content = %+v", res)
	}
	if res := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Type: MemoryTypeKnownUserFact, Content: "x"}); !res.Error || !strings.Contains(res.Message, "User-scoped memories require a stable Twitch user ID") {
		t.Fatalf("known fact missing user id = %+v", res)
	}
	if res := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Type: MemoryTypeKnownUserFact, Subject: &MemorySubjectInput{Scope: "channel", UserID: "u1"}, Content: "x"}); !res.Error || !strings.Contains(res.Message, "Known user facts require a user subject") {
		t.Fatalf("known fact scope validation = %+v", res)
	}
	if res := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Type: MemoryTypePreference, Risk: MemoryRiskMedium, Content: "x"}); !res.Error || !strings.Contains(res.Message, "Sensitive memories are disabled") {
		t.Fatalf("policy validation = %+v", res)
	}
	store.personalities["default"] = map[string]any{"learningConfig": map[string]any{"enabled": false}}
	if res := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Type: MemoryTypePreference, Content: "x"}); res.Error || res.Message != "Learning disabled for this channel" {
		t.Fatalf("learning disabled = %+v", res)
	}
	bypass := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch", Type: MemoryTypePreference, Content: "x", BypassLearningConfig: true})
	if bypass.Error || bypass.Memory == nil {
		t.Fatalf("bypass learning = %+v", bypass)
	}
	store.personalities["default"] = map[string]any{"learningConfig": map[string]any{"enabled": true, "maxPendingMemories": 1, "autoConfirmEnabled": false}}
	pendingConfidence := 0.4
	first := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch2", Type: MemoryTypePreference, Confidence: &pendingConfidence, Content: "uno"})
	if first.Error || first.Memory["status"] != MemoryStatusPendingReview {
		t.Fatalf("pending create = %+v", first)
	}
	second := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{ChannelID: "ch2", Type: MemoryTypePreference, Confidence: &pendingConfidence, Content: "dos"})
	if !second.Error || second.Message != "Pending memory limit reached for this channel" {
		t.Fatalf("pending limit = %+v", second)
	}
}

func TestApplyActionsCreateEditArchiveDeleteAndFencing(t *testing.T) {
	now := testFixedTime()
	store := newFakeMemoryStore(now)
	store.personalities["default"] = map[string]any{
		"learningConfig": map[string]any{
			"enabled":                   true,
			"autoApplyCreates":          true,
			"autoApplyEdits":            true,
			"autoApplyArchives":         true,
			"autoApplyPermanentDeletes": true,
			"createMinConfidence":       0.5,
			"editMinConfidence":         0.5,
			"archiveMinConfidence":      0.5,
			"deleteMinConfidence":       0.5,
			"maxActionsPerRun":          20,
			"maxDeletesPerRun":          5,
			"minMemoryAgeDaysForDelete": 30,
			"minUnusedDaysForDelete":    21,
		},
	}
	old := now.AddDate(0, 0, -60)
	editID := bson.NewObjectID()
	archiveID := bson.NewObjectID()
	deleteID := bson.NewObjectID()
	store.memories[editID.Hex()] = map[string]any{
		"_id": editID, "channelID": "ch-ñ", "channel": "Canal🎬", "type": MemoryTypePreference,
		"status": MemoryStatusConfirmed, "risk": MemoryRiskLow, "confidence": 0.8,
		"subject": map[string]any{"scope": "channel", "username": "", "userID": ""},
		"content": "viejo", "summary": "viejo", "fingerprint": "old", "createdAt": old, "updatedAt": old,
	}
	store.memories[archiveID.Hex()] = map[string]any{
		"_id": archiveID, "channelID": "ch-ñ", "channel": "Canal🎬", "type": MemoryTypeChannelLore,
		"status": MemoryStatusConfirmed, "risk": MemoryRiskLow, "confidence": 0.8,
		"subject": map[string]any{"scope": "channel", "username": "", "userID": ""},
		"content": "archivar", "summary": "archivar", "fingerprint": "arch", "createdAt": old, "updatedAt": old,
	}
	store.memories[deleteID.Hex()] = map[string]any{
		"_id": deleteID, "channelID": "ch-ñ", "channel": "Canal🎬", "type": MemoryTypePreference,
		"status": MemoryStatusConfirmed, "risk": MemoryRiskLow, "confidence": 0.8,
		"subject": map[string]any{"scope": "channel", "username": "", "userID": ""},
		"content": "borrar", "summary": "borrar", "fingerprint": "del", "createdAt": old, "updatedAt": old, "lastUsedAt": old,
	}
	memories := NewMemoryService(store, store.Now)
	apply := NewApplyService(memories)
	actions := []MemoryAction{
		{Action: MemoryActionCreate, Type: MemoryTypeChannelLore, Summary: "Nueva ☕", Content: "Contenido 🎬", Confidence: 0.9, Risk: MemoryRiskLow},
		{Action: MemoryActionEdit, Type: MemoryTypePreference, TargetMemoryID: editID.Hex(), Content: "nuevo contenido 🎬", Summary: "nuevo", Confidence: 0.9, Risk: MemoryRiskLow},
		{Action: MemoryActionArchive, TargetMemoryID: archiveID.Hex(), Confidence: 0.9, Risk: MemoryRiskLow},
		{Action: MemoryActionDelete, TargetMemoryID: deleteID.Hex(), Confidence: 0.9, Risk: MemoryRiskLow},
		{Action: MemoryActionNoop},
		{Action: "unsupported"},
	}
	checks := 0
	result, err := apply.ApplyStreamMemoryActions(context.Background(), ApplyParams{
		ChannelID:    "ch-ñ",
		ChannelName:  "Canal🎬",
		Actions:      actions,
		Source:       "stream_offline",
		IsNewChannel: false,
		AssertActive: func() error {
			checks++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("apply err = %v", err)
	}
	if checks != len(actions) {
		t.Fatalf("assertActive checks = %d", checks)
	}
	if result.Totals.Proposed != 6 || result.Totals.Applied != 4 || result.Totals.Skipped != 2 || result.Totals.Failed != 0 {
		t.Fatalf("totals = %+v results=%+v", result.Totals, result.Results)
	}
	if result.Results[0].Reason != "created_memory" || result.Results[1].Reason != "updated_memory" || result.Results[2].Reason != "archived_memory" || result.Results[3].Reason != "deleted_memory" {
		t.Fatalf("results = %+v", result.Results)
	}
	if result.Results[4].Reason != "noop_action" || result.Results[5].Reason != "unsupported_action" {
		t.Fatalf("skip results = %+v", result.Results)
	}
	if doc.String(store.memories[editID.Hex()], "content") != "nuevo contenido 🎬" {
		t.Fatalf("edited memory = %#v", store.memories[editID.Hex()])
	}
	if doc.String(store.memories[archiveID.Hex()], "status") != MemoryStatusArchived {
		t.Fatalf("archived memory = %#v", store.memories[archiveID.Hex()])
	}
	if _, exists := store.memories[deleteID.Hex()]; exists {
		t.Fatal("deleted memory still present")
	}

	// Fencing: assertActive failure before the second action stops subsequent effects.
	fencingStore := newFakeMemoryStore(now)
	fencingStore.personalities["default"] = store.personalities["default"]
	fencingMemories := NewMemoryService(fencingStore, fencingStore.Now)
	fencingApply := NewApplyService(fencingMemories)
	fencingChecks := 0
	fencingResult, fencingErr := fencingApply.ApplyStreamMemoryActions(context.Background(), ApplyParams{
		ChannelID: "ch",
		Actions:   []MemoryAction{{Action: MemoryActionNoop}, {Action: MemoryActionNoop}},
		Source:    "stream_offline",
		AssertActive: func() error {
			fencingChecks++
			if fencingChecks == 2 {
				return errors.New("lease lost")
			}
			return nil
		},
	})
	if fencingErr == nil || !strings.Contains(fencingErr.Error(), "lease lost") {
		t.Fatalf("fencing err = %v", fencingErr)
	}
	if fencingChecks != 2 || len(fencingResult.Results) != 1 {
		t.Fatalf("fencing checks=%d results=%+v", fencingChecks, fencingResult.Results)
	}
}

func TestUpdateStatusDeleteMemoryOwnershipAndDeleteAges(t *testing.T) {
	now := testFixedTime()
	store := newFakeMemoryStore(now)
	store.personalities["default"] = map[string]any{"learningConfig": map[string]any{"enabled": true}}
	service := NewMemoryService(store, store.Now)
	created := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)
	id := bson.NewObjectID()
	store.memories[id.Hex()] = map[string]any{
		"_id": id, "channelID": "ch", "channel": "Canal", "type": MemoryTypePreference,
		"status": MemoryStatusConfirmed, "risk": MemoryRiskLow, "confidence": 0.8,
		"subject": map[string]any{"scope": "channel", "username": "", "userID": ""},
		"content": "contenido", "summary": "resumen", "fingerprint": "fp", "createdAt": created, "updatedAt": recent, "lastUsedAt": recent,
	}
	if age := NormalizeDeleteAge(created, now); age != 40 {
		t.Fatalf("created age = %v", age)
	}
	if age := NormalizeDeleteAge(recent, now); age != 5 {
		t.Fatalf("recent age = %v", age)
	}
	if age := NormalizeDeleteAge(nil, now); !math.IsInf(age, 1) {
		t.Fatalf("missing age = %v", age)
	}
	archiveResult := service.SetChannelMemoryStatus(context.Background(), SetMemoryStatusInput{
		ChannelID:    "ch",
		MemoryID:     id.Hex(),
		Status:       MemoryStatusArchived,
		ReviewReason: "manual",
		Reviewer:     &MemoryActorInput{Source: "system", Username: "worker"},
	})
	if archiveResult.Error || archiveResult.Memory == nil || archiveResult.Memory["status"] != MemoryStatusArchived {
		t.Fatalf("archive result = %+v", archiveResult)
	}
	if len(store.embedDeletes) != 1 || store.embedDeletes[0] != id.Hex() {
		t.Fatalf("embed deletes = %v", store.embedDeletes)
	}
	notFound := service.DeleteChannelMemoryPermanently(context.Background(), "ch", bson.NewObjectID().Hex())
	if !notFound.Error || notFound.Message != "Memory not found" {
		t.Fatalf("not found delete = %+v", notFound)
	}
	deleteResult := service.DeleteChannelMemoryPermanently(context.Background(), "ch", id.Hex())
	if deleteResult.Error || !deleteResult.Deleted {
		t.Fatalf("delete result = %+v", deleteResult)
	}
}
