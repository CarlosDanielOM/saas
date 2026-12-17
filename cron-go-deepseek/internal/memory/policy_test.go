package memory

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestExtractMemoryCandidateMultibyteAndSource(t *testing.T) {
	candidate := ExtractMemoryCandidate(ExtractMemoryCandidateParams{
		ChannelID: "chan",
		UserID:    "user-ñ",
		Username:  "Ñandú🎬",
		Message:   "Mi favorito es el café ☕ con música 🎶 todos los días",
		Badges:    []BadgeInfo{{SetID: "moderator"}},
	})
	if candidate == nil {
		t.Fatal("expected preference candidate")
	}
	if candidate.Type != MemoryTypePreference || candidate.Risk != MemoryRiskLow {
		t.Fatalf("candidate = %+v", candidate)
	}
	if candidate.Subject.Scope != "user" || candidate.Subject.Username != "Ñandú🎬" || candidate.Subject.UserID != "user-ñ" {
		t.Fatalf("subject = %+v", candidate.Subject)
	}
	if math.Abs(candidate.Confidence-0.93) > 1e-9 {
		t.Fatalf("confidence = %v, want 0.93 (0.88 + mod boost)", candidate.Confidence)
	}
	if !strings.Contains(candidate.Summary, "café ☕") {
		t.Fatalf("summary = %q", candidate.Summary)
	}
	if got := InferMemorySourceType("chan", "chan", nil); got != MemorySourceStreamer {
		t.Fatalf("streamer source = %q", got)
	}
	if got := InferMemorySourceType("chan", "viewer", []BadgeInfo{{ID: "lead_moderator"}}); got != MemorySourceMod {
		t.Fatalf("mod source = %q", got)
	}
	if got := ExtractMemoryCandidate(ExtractMemoryCandidateParams{ChannelID: "chan", Message: "!command something long enough"}); got != nil {
		t.Fatalf("commands stay noisy: %+v", got)
	}
	// Rune count 12 passes; byte count for CJK would be >12, and 11 runes stay below min.
	if got := ExtractMemoryCandidate(ExtractMemoryCandidateParams{ChannelID: "chan", UserID: "u", Username: "u", Message: "日本語のテストです"}); got != nil {
		t.Fatalf("11 CJK runes should be shorter than 12 runes: %+v", got)
	}
}

func TestMemoryPolicyAndSelection(t *testing.T) {
	policy := MemoryPolicySettings{AllowSensitiveMemories: false, AllowUserPreferenceMemories: true, AllowRunningJokes: true}
	if got := GetMemoryPolicyViolation(MemoryTypePreference, MemoryRiskMedium, "user", policy); got == "" {
		t.Fatal("sensitive memory should be blocked")
	}
	if got := GetMemoryPolicyViolation(MemoryTypeKnownUserFact, MemoryRiskLow, "channel", policy); got == "" {
		t.Fatal("known user fact in channel scope should be blocked")
	}
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Second)
	selected := SelectValidatedChannelMemories(struct {
		ChannelID  string
		Candidates []MemoryCandidate
		Records    []MemoryValidationRecord
		Policy     MemoryPolicySettings
		Limit      int
		Now        time.Time
	}{
		ChannelID: "chan",
		Candidates: []MemoryCandidate{
			{MemoryID: "m1", Score: 0.9},
			{MemoryID: "m2", Score: 0.8},
			{MemoryID: "m3", Score: 0.7},
		},
		Records: []MemoryValidationRecord{
			{MemoryID: "m1", ChannelID: "chan", Status: MemoryStatusConfirmed, Type: MemoryTypePreference, Risk: MemoryRiskLow, SubjectScope: "channel", Summary: "ok 🎬"},
			{MemoryID: "m2", ChannelID: "chan", Status: MemoryStatusConfirmed, Type: MemoryTypePreference, Risk: MemoryRiskLow, SubjectScope: "channel", ExpiresAt: &expired},
			{MemoryID: "m3", ChannelID: "other", Status: MemoryStatusConfirmed, Type: MemoryTypePreference, Risk: MemoryRiskLow, SubjectScope: "channel"},
		},
		Policy: policy,
		Limit:  5,
		Now:    now,
	})
	if len(selected) != 1 || selected[0].MemoryID != "m1" || selected[0].Summary != "ok 🎬" {
		t.Fatalf("selected = %+v", selected)
	}
}

func TestMemoryPolicySelectionZeroAndNegativeLimitsReturnEmpty(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	policy := DefaultMemoryPolicySettings()
	record := MemoryValidationRecord{
		MemoryID: "m-ñ😀", ChannelID: "chan-日本", Status: MemoryStatusConfirmed,
		Type: MemoryTypePreference, Risk: MemoryRiskLow, SubjectScope: "user",
		SubjectUsername: "Ñandú🎬", Summary: "café ☕",
	}
	for _, limit := range []int{0, -1, -50} {
		channel := SelectValidatedChannelMemories(struct {
			ChannelID  string
			Candidates []MemoryCandidate
			Records    []MemoryValidationRecord
			Policy     MemoryPolicySettings
			Limit      int
			Now        time.Time
		}{
			ChannelID:  "chan-日本",
			Candidates: []MemoryCandidate{{MemoryID: "m-ñ😀", Score: 0.9}},
			Records:    []MemoryValidationRecord{record},
			Policy:     policy,
			Limit:      limit,
			Now:        now,
		})
		if len(channel) != 0 {
			t.Fatalf("limit %d channel selection = %+v, want empty", limit, channel)
		}
		recall := SelectValidatedRecallMemories(struct {
			ChannelID string
			Records   []MemoryValidationRecord
			Policy    MemoryPolicySettings
			Limit     int
			Now       time.Time
		}{
			ChannelID: "chan-日本",
			Records:   []MemoryValidationRecord{record},
			Policy:    policy,
			Limit:     limit,
			Now:       now,
		})
		if len(recall) != 0 {
			t.Fatalf("limit %d recall selection = %+v, want empty", limit, recall)
		}
	}
}

func TestMemoryUnixSecondsAndPassiveRelevance(t *testing.T) {
	date := time.Date(2026, 9, 3, 4, 49, 56, 0, time.UTC)
	fallback := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := MemoryUnixSeconds(&date, &fallback, time.Time{}); got != date.Unix() {
		t.Fatalf("date unix = %d", got)
	}
	if got := MemoryUnixSeconds(nil, &fallback, time.Time{}); got != fallback.Unix() {
		t.Fatalf("fallback unix = %d", got)
	}
	if !IsPassiveMemoryRelevant(0.72, false) || IsPassiveMemoryRelevant(0.719, false) {
		t.Fatal("strong passive threshold")
	}
	if !IsPassiveMemoryRelevant(0.45, true) || IsPassiveMemoryRelevant(0.44, true) {
		t.Fatal("keyword passive threshold")
	}
}
