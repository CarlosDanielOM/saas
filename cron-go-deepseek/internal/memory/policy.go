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
	byID := make(map[string]MemoryValidationRecord, len(params.Records))
	for _, record := range params.Records {
		byID[record.MemoryID] = record
	}
	limit := params.Limit
	if limit < 0 {
		limit = 0
	}
	out := make([]ValidatedMemoryContextItem, 0, minInt(len(params.Candidates), limit))
	for _, candidate := range params.Candidates {
		record, found := byID[candidate.MemoryID]
		if !found || record.ChannelID != params.ChannelID || record.Status != MemoryStatusConfirmed {
			continue
		}
		if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
			continue
		}
		if GetMemoryPolicyViolation(record.Type, record.Risk, record.SubjectScope, params.Policy) != "" {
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
		if len(out) >= limit {
			break
		}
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
	limit := params.Limit
	if limit < 0 {
		limit = 0
	}
	out := make([]MemoryValidationRecord, 0, minInt(len(params.Records), limit))
	for _, record := range params.Records {
		if record.ChannelID != params.ChannelID || record.Status != MemoryStatusConfirmed {
			continue
		}
		if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
			continue
		}
		if GetMemoryPolicyViolation(record.Type, record.Risk, record.SubjectScope, params.Policy) != "" {
			continue
		}
		out = append(out, record)
		if len(out) >= limit {
			break
		}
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
