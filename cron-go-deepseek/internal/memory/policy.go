package memory

import "time"

// IMemoryPolicySettings mirrors memory_policy.ts.
type MemoryPolicySettings struct {
	AllowSensitiveMemories      bool
	AllowUserPreferenceMemories bool
	AllowRunningJokes           bool
}

// MemoryValidationRecord is one Mongo memory record considered during recall.
type MemoryValidationRecord struct {
	MemoryID        string
	ChannelID       string
	Status          string
	Type            string
	Risk            string
	SubjectScope    string
	SubjectUsername string
	Summary         string
	ExpiresAt       *time.Time
}

// ValidatedMemoryContextItem is a policy-approved recall item.
type ValidatedMemoryContextItem struct {
	MemoryID        string
	MemoryType      string
	Risk            string
	Summary         string
	SubjectUsername string
	Score           float64
}

// MemoryCandidate is a recall candidate with its cosine score.
type MemoryCandidate struct {
	MemoryID string
	Score    float64
}

// InactiveDefaultPolicy returns the schema defaults used when no personality
// document or field is present.
func DefaultMemoryPolicySettings() MemoryPolicySettings {
	return MemoryPolicySettings{
		AllowSensitiveMemories:      false,
		AllowUserPreferenceMemories: true,
		AllowRunningJokes:           true,
	}
}

// GetMemoryPolicyViolation mirrors getMemoryPolicyViolation.
func GetMemoryPolicyViolation(memoryType, risk, subjectScope string, policy MemoryPolicySettings) string {
	if memoryType == MemoryTypeKnownUserFact && subjectScope != "user" {
		return "Known user facts require a user subject"
	}
	if risk != MemoryRiskLow && !policy.AllowSensitiveMemories {
		return "Sensitive memories are disabled for this channel"
	}
	if memoryType == MemoryTypeRunningJoke && !policy.AllowRunningJokes {
		return "Running joke memories are disabled for this channel"
	}
	if (memoryType == MemoryTypeKnownUserFact || subjectScope == "user") && !policy.AllowUserPreferenceMemories {
		return "User memories are disabled for this channel"
	}
	return ""
}

// memoryRecordSelectable is shared by channel-context recall and explicit
// recall: both require a confirmed, unexpired record from the same channel
// that passes the channel memory policy.
func memoryRecordSelectable(record MemoryValidationRecord, channelID string, policy MemoryPolicySettings, now time.Time) bool {
	if record.ChannelID != channelID || record.Status != MemoryStatusConfirmed {
		return false
	}
	if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
		return false
	}
	return GetMemoryPolicyViolation(record.Type, record.Risk, record.SubjectScope, policy) == ""
}

// SelectValidatedChannelMemories mirrors selectValidatedChannelMemories.
func SelectValidatedChannelMemories(params struct {
	ChannelID  string
	Candidates []MemoryCandidate
	Records    []MemoryValidationRecord
	Policy     MemoryPolicySettings
	Limit      int
	Now        time.Time
}) []ValidatedMemoryContextItem {
	now := params.Now
	if now.IsZero() {
		now = time.Now()
	}
	if params.Limit <= 0 {
		return []ValidatedMemoryContextItem{}
	}
	byID := make(map[string]MemoryValidationRecord, len(params.Records))
	for _, record := range params.Records {
		byID[record.MemoryID] = record
	}
	limit := params.Limit
	out := make([]ValidatedMemoryContextItem, 0, minInt(len(params.Candidates), limit))
	for _, candidate := range params.Candidates {
		if len(out) >= limit {
			break
		}
		record, found := byID[candidate.MemoryID]
		if !found || !memoryRecordSelectable(record, params.ChannelID, params.Policy, now) {
			continue
		}
		subjectUsername := ""
		if record.SubjectScope == "user" {
			subjectUsername = record.SubjectUsername
		}
		out = append(out, ValidatedMemoryContextItem{
			MemoryID:        record.MemoryID,
			MemoryType:      record.Type,
			Risk:            record.Risk,
			Summary:         record.Summary,
			SubjectUsername: subjectUsername,
			Score:           candidate.Score,
		})
	}
	return out
}

// SelectValidatedRecallMemories mirrors selectValidatedRecallMemories.
func SelectValidatedRecallMemories(params struct {
	ChannelID string
	Records   []MemoryValidationRecord
	Policy    MemoryPolicySettings
	Limit     int
	Now       time.Time
}) []MemoryValidationRecord {
	now := params.Now
	if now.IsZero() {
		now = time.Now()
	}
	if params.Limit <= 0 {
		return []MemoryValidationRecord{}
	}
	limit := params.Limit
	out := make([]MemoryValidationRecord, 0, minInt(len(params.Records), limit))
	for _, record := range params.Records {
		if len(out) >= limit {
			break
		}
		if !memoryRecordSelectable(record, params.ChannelID, params.Policy, now) {
			continue
		}
		out = append(out, record)
	}
	return out
}

// MemoryExtra uses minInt locally to avoid leaking helper names.
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
