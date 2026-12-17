package memory

import (
	"context"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type guardSpyStore struct {
	*fakeMemoryStore
	calls  int
	writes int
}

func (s *guardSpyStore) GetPersonality(ctx context.Context, channelID string) (map[string]any, error) {
	s.calls++
	return s.fakeMemoryStore.GetPersonality(ctx, channelID)
}

func (s *guardSpyStore) GetStreamerAccount(ctx context.Context, channelID string) (*StreamerAccount, error) {
	s.calls++
	return s.fakeMemoryStore.GetStreamerAccount(ctx, channelID)
}

func (s *guardSpyStore) FindMemoryByID(ctx context.Context, channelID, memoryID string) (map[string]any, error) {
	s.calls++
	return s.fakeMemoryStore.FindMemoryByID(ctx, channelID, memoryID)
}

func (s *guardSpyStore) FindMemoryByFingerprint(ctx context.Context, channelID, fingerprint string) (map[string]any, error) {
	s.calls++
	return s.fakeMemoryStore.FindMemoryByFingerprint(ctx, channelID, fingerprint)
}

func (s *guardSpyStore) CountMemories(ctx context.Context, channelID, status string) (int64, error) {
	s.calls++
	return s.fakeMemoryStore.CountMemories(ctx, channelID, status)
}

func (s *guardSpyStore) InsertMemory(ctx context.Context, document map[string]any) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.InsertMemory(ctx, document)
}

func (s *guardSpyStore) SaveMemory(ctx context.Context, memory map[string]any) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.SaveMemory(ctx, memory)
}

func (s *guardSpyStore) DeleteMemory(ctx context.Context, channelID, memoryID string) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.DeleteMemory(ctx, channelID, memoryID)
}

func (s *guardSpyStore) UpdateMemoryQdrantPointID(ctx context.Context, memoryID any, pointID int64) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.UpdateMemoryQdrantPointID(ctx, memoryID, pointID)
}

func (s *guardSpyStore) UpsertMemoryEmbedding(ctx context.Context, params EmbeddingUpsertParams) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.UpsertMemoryEmbedding(ctx, params)
}

func (s *guardSpyStore) DeleteMemoryEmbedding(ctx context.Context, pointID int64, channelID, memoryID string) error {
	s.calls++
	s.writes++
	return s.fakeMemoryStore.DeleteMemoryEmbedding(ctx, pointID, channelID, memoryID)
}

func (s *guardSpyStore) LogError(ctx context.Context, function string, fields map[string]any) {
	s.calls++
	s.fakeMemoryStore.LogError(ctx, function, fields)
}

func TestChannelMemoryEnumValidatorsMatchSchema(t *testing.T) {
	for _, value := range []string{MemoryTypeChannelLore, MemoryTypeRunningJoke, MemoryTypeKnownUserFact, MemoryTypePreference, MemoryTypeBoundary} {
		if got := ValidateChannelMemoryType(value); got != "" {
			t.Fatalf("valid type %q rejected: %q", value, got)
		}
	}
	for _, value := range []string{"", "preference ", "PREFERENCE", "preference🎬", "unknown"} {
		if got := ValidateChannelMemoryType(value); got == "" {
			t.Fatalf("invalid type %q accepted", value)
		}
	}
	for _, value := range []string{MemoryRiskLow, MemoryRiskMedium, MemoryRiskHigh} {
		if got := ValidateChannelMemoryRisk(value); got != "" {
			t.Fatalf("valid risk %q rejected: %q", value, got)
		}
	}
	for _, value := range []string{"", "critical", " low", "LOW", "high🎬"} {
		if got := ValidateChannelMemoryRisk(value); got == "" {
			t.Fatalf("invalid risk %q accepted", value)
		}
	}
}

func TestChannelMemoryMalformedEnumsHaveNoSideEffects(t *testing.T) {
	now := testFixedTime()
	cases := []struct {
		name string
		typ  string
		risk string
		want string
	}{
		{name: "trimmed type", typ: "preference ", risk: MemoryRiskLow, want: "Invalid memory type"},
		{name: "uppercase type", typ: "PREFERENCE", risk: MemoryRiskLow, want: "Invalid memory type"},
		{name: "multibyte type", typ: "preference🎬", risk: MemoryRiskLow, want: "Invalid memory type"},
		{name: "missing type", typ: "", risk: MemoryRiskLow, want: "Invalid memory type"},
		{name: "unknown risk", typ: MemoryTypePreference, risk: "critical", want: "Invalid memory risk"},
		{name: "uppercase risk", typ: MemoryTypePreference, risk: "LOW", want: "Invalid memory risk"},
		{name: "padded risk", typ: MemoryTypePreference, risk: "low ", want: "Invalid memory risk"},
	}
	for _, tcCase := range cases {
		t.Run("create/"+tcCase.name, func(t *testing.T) {
			store := &guardSpyStore{fakeMemoryStore: newFakeMemoryStore(now)}
			service := NewMemoryService(store, store.Now)
			result := service.CreateOrUpdateChannelMemory(context.Background(), CreateMemoryInput{
				ChannelID: "ch", Type: tcCase.typ, Risk: tcCase.risk, Content: "x",
			})
			if !result.Error || !strings.Contains(result.Message, tcCase.want) || result.Memory != nil {
				t.Fatalf("result = %+v", result)
			}
			if store.calls != 0 || store.writes != 0 || len(store.memories) != 0 || len(store.embeds) != 0 || len(store.logs) != 0 {
				t.Fatalf("side effects: calls=%d writes=%d memories=%d embeds=%d logs=%d", store.calls, store.writes, len(store.memories), len(store.embeds), len(store.logs))
			}
		})
	}

	id := bson.NewObjectID()
	seed := func(store *guardSpyStore, memoryType, risk string) {
		store.memories[id.Hex()] = map[string]any{
			"_id": id, "channelID": "ch", "channel": "Canal🎬", "type": memoryType,
			"status": MemoryStatusConfirmed, "risk": risk, "confidence": 0.8,
			"subject": map[string]any{"scope": "channel", "username": "", "userID": ""},
			"content": "old", "summary": "old", "fingerprint": "fp", "qdrantPointID": int64(1),
		}
	}
	for _, tcCase := range []struct {
		name string
		typ  string
		risk string
		want string
	}{
		{name: "invalid input type", typ: "bogus🎬", risk: MemoryRiskLow, want: "Invalid memory type"},
		{name: "invalid input risk", typ: MemoryTypePreference, risk: "critical", want: "Invalid memory risk"},
	} {
		t.Run("update/"+tcCase.name, func(t *testing.T) {
			store := &guardSpyStore{fakeMemoryStore: newFakeMemoryStore(now)}
			seed(store, MemoryTypePreference, MemoryRiskLow)
			service := NewMemoryService(store, store.Now)
			result := service.UpdateChannelMemory(context.Background(), UpdateMemoryInput{
				ChannelID: "ch", MemoryID: id.Hex(), Type: tcCase.typ, Risk: tcCase.risk,
			})
			if !result.Error || !strings.Contains(result.Message, tcCase.want) || result.Memory != nil {
				t.Fatalf("result = %+v", result)
			}
			if store.calls != 0 || store.writes != 0 {
				t.Fatalf("side effects: calls=%d writes=%d", store.calls, store.writes)
			}
			if store.memories[id.Hex()]["content"] != "old" {
				t.Fatalf("memory mutated: %#v", store.memories[id.Hex()])
			}
		})
	}
	t.Run("update rejects legacy invalid stored risk before writes", func(t *testing.T) {
		store := &guardSpyStore{fakeMemoryStore: newFakeMemoryStore(now)}
		seed(store, MemoryTypePreference, "critical")
		service := NewMemoryService(store, store.Now)
		content := "new"
		result := service.UpdateChannelMemory(context.Background(), UpdateMemoryInput{
			ChannelID: "ch", MemoryID: id.Hex(), Content: &content,
		})
		if !result.Error || !strings.Contains(result.Message, "Invalid memory risk") {
			t.Fatalf("result = %+v", result)
		}
		if store.writes != 0 || len(store.embedDeletes) != 0 || len(store.embeds) != 0 {
			t.Fatalf("writes=%d deletes=%d embeds=%d", store.writes, len(store.embedDeletes), len(store.embeds))
		}
		if store.memories[id.Hex()]["content"] != "old" {
			t.Fatalf("memory mutated: %#v", store.memories[id.Hex()])
		}
	})
	t.Run("status update rejects legacy invalid stored risk before writes", func(t *testing.T) {
		store := &guardSpyStore{fakeMemoryStore: newFakeMemoryStore(now)}
		seed(store, MemoryTypePreference, "critical")
		service := NewMemoryService(store, store.Now)
		result := service.SetChannelMemoryStatus(context.Background(), SetMemoryStatusInput{
			ChannelID: "ch", MemoryID: id.Hex(), Status: MemoryStatusArchived, ReviewReason: "manual",
		})
		if !result.Error || !strings.Contains(result.Message, "Invalid memory risk") {
			t.Fatalf("result = %+v", result)
		}
		if store.writes != 0 || len(store.embedDeletes) != 0 {
			t.Fatalf("writes=%d deletes=%d", store.writes, len(store.embedDeletes))
		}
		if store.memories[id.Hex()]["status"] != MemoryStatusConfirmed {
			t.Fatalf("status mutated: %#v", store.memories[id.Hex()])
		}
	})
}
