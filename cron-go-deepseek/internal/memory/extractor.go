package memory

// Memory extractor constants and pure helpers ported from memory_extractor.ts.

var moderatorBadgeIDs = map[string]struct{}{
	"moderator":      {},
	"lead_mod":       {},
	"lead_moderator": {},
	"mod":            {},
}

// BadgeInfo is one chat badge entry.
type BadgeInfo struct {
	SetID string
	ID    string
}

func hasModeratorBadge(badges []BadgeInfo) bool {
	for _, badge := range badges {
		setID := badge.SetID
		if setID == "" {
			setID = badge.ID
		}
		if _, ok := moderatorBadgeIDs[normalizeLower(setID)]; ok {
			return true
		}
	}
	return false
}

// InferMemorySourceType mirrors inferMemorySourceType.
func InferMemorySourceType(channelID, userID string, badges []BadgeInfo) string {
	if userID != "" && userID == channelID {
		return MemorySourceStreamer
	}
	if hasModeratorBadge(badges) {
		return MemorySourceMod
	}
	return MemorySourceChat
}

// ExtractMemoryCandidateParams mirrors IExtractMemoryCandidateParams.
type ExtractMemoryCandidateParams struct {
	ChannelID string
	UserID    string
	Username  string
	Message   string
	Badges    []BadgeInfo
	Timestamp *int64
}

// ExtractedMemoryCandidate mirrors IMemoryCandidate.
type ExtractedMemoryCandidate struct {
	Type       string
	Risk       string
	Confidence float64
	Content    string
	Summary    string
	Subject    struct {
		Scope    string
		Username string
		UserID   string
	}
	Source    string
	Timestamp int64
}

func sanitizeForMemory(message string) string {
	fields := splitWhitespaceFields(message)
	return joinWithSpace(fields)
}

func looksNoisy(message string) bool {
	if len(message) > 0 && message[0] == '!' {
		return true
	}
	if runeLen(message) < 12 {
		return true
	}
	if containsHTTPPrefix(message) {
		return true
	}
	if startsAtOrHashWord(message) {
		return true
	}
	return false
}

// ExtractMemoryCandidate ports extractMemoryCandidate using native UTF-8
// rune length checks and case-insensitive matching.
func ExtractMemoryCandidate(params ExtractMemoryCandidateParams) *ExtractedMemoryCandidate {
	message := sanitizeForMemory(NormalizeText(params.Message))
	if message == "" || looksNoisy(message) {
		return nil
	}
	lower := normalizeLower(message)
	source := InferMemorySourceType(params.ChannelID, params.UserID, params.Badges)
	confidenceBoost := 0.0
	switch source {
	case MemorySourceStreamer:
		confidenceBoost = 0.1
	case MemorySourceMod:
		confidenceBoost = 0.05
	}
	timestamp := timeNowUnixSeconds()
	if params.Timestamp != nil && *params.Timestamp != 0 {
		timestamp = *params.Timestamp
	}
	if matchAnyPattern(preferencePattern, message) {
		base := 0.78
		if matchAnyPattern(favoritePattern, message) {
			base = 0.88
		}
		return &ExtractedMemoryCandidate{
			Type:       MemoryTypePreference,
			Risk:       MemoryRiskLow,
			Confidence: clampConfidenceMax(base + confidenceBoost),
			Content:    message,
			Summary:    params.Username + " preference: " + message,
			Subject: struct {
				Scope    string
				Username string
				UserID   string
			}{Scope: "user", Username: NormalizeText(params.Username), UserID: NormalizeText(params.UserID)},
			Source:    source,
			Timestamp: timestamp,
		}
	}
	if matchAnyPattern(boundaryPattern, message) {
		return &ExtractedMemoryCandidate{
			Type:       MemoryTypeBoundary,
			Risk:       MemoryRiskMedium,
			Confidence: clampConfidenceMax(0.74 + confidenceBoost),
			Content:    message,
			Summary:    "Boundary request from " + params.Username + ": " + message,
			Subject: struct {
				Scope    string
				Username string
				UserID   string
			}{Scope: "user", Username: NormalizeText(params.Username), UserID: NormalizeText(params.UserID)},
			Source:    source,
			Timestamp: timestamp,
		}
	}
	if matchAnyPattern(channelLorePattern, message) {
		return &ExtractedMemoryCandidate{
			Type:       MemoryTypeChannelLore,
			Risk:       MemoryRiskLow,
			Confidence: clampConfidenceMax(0.8 + confidenceBoost),
			Content:    message,
			Summary:    "Channel lore note: " + message,
			Subject: struct {
				Scope    string
				Username string
				UserID   string
			}{Scope: "channel"},
			Source:    source,
			Timestamp: timestamp,
		}
	}
	if matchAnyPattern(runningJokePattern, lower) {
		return &ExtractedMemoryCandidate{
			Type:       MemoryTypeRunningJoke,
			Risk:       MemoryRiskLow,
			Confidence: clampConfidenceMax(0.7 + confidenceBoost),
			Content:    message,
			Summary:    "Potential running joke: " + message,
			Subject: struct {
				Scope    string
				Username string
				UserID   string
			}{Scope: "channel"},
			Source:    source,
			Timestamp: timestamp,
		}
	}
	if matchAnyPattern(knownUserFactPattern, message) {
		return &ExtractedMemoryCandidate{
			Type:       MemoryTypeKnownUserFact,
			Risk:       MemoryRiskMedium,
			Confidence: clampConfidenceMax(0.73 + confidenceBoost),
			Content:    message,
			Summary:    "Known user fact from " + params.Username + ": " + message,
			Subject: struct {
				Scope    string
				Username string
				UserID   string
			}{Scope: "user", Username: NormalizeText(params.Username), UserID: NormalizeText(params.UserID)},
			Source:    source,
			Timestamp: timestamp,
		}
	}
	return nil
}
