package memory

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// MemoryStore is the bounded persistence/Qdrant surface used by the memory
// service and apply decisions. The job store supplies the Mongo/Qdrant adapter.
type MemoryStore interface {
	GetPersonality(ctx context.Context, channelID string) (map[string]any, error)
	GetStreamerAccount(ctx context.Context, channelID string) (*StreamerAccount, error)
	FindMemoryByID(ctx context.Context, channelID, memoryID string) (map[string]any, error)
	FindMemoryByFingerprint(ctx context.Context, channelID, fingerprint string) (map[string]any, error)
	CountMemories(ctx context.Context, channelID, status string) (int64, error)
	InsertMemory(ctx context.Context, document map[string]any) error
	SaveMemory(ctx context.Context, memory map[string]any) error
	DeleteMemory(ctx context.Context, channelID, memoryID string) error
	UpdateMemoryQdrantPointID(ctx context.Context, memoryID any, pointID int64) error
	UpsertMemoryEmbedding(ctx context.Context, params EmbeddingUpsertParams) error
	DeleteMemoryEmbedding(ctx context.Context, pointID int64, channelID, memoryID string) error
	Now() time.Time
	LogError(ctx context.Context, function string, fields map[string]any)
}

// MemoryOperationResult mirrors create/update/status result envelopes.
type MemoryOperationResult struct {
	Error   bool
	Message string
	Memory  map[string]any
}

// DeleteMemoryResult mirrors IDeleteChannelMemoryPermanentlyResult.
type DeleteMemoryResult struct {
	Error   bool
	Message string
	Deleted bool
}

// MemorySubjectInput mirrors subject input.
type MemorySubjectInput struct {
	Scope    string
	Username string
	UserID   string
}

// MemoryEvidenceInput is one source evidence row.
type MemoryEvidenceInput struct {
	Source    string
	Username  string
	UserID    string
	Message   string
	MessageID string
	Timestamp int64
}

// MemoryActorInput identifies who created/reviewed a memory.
type MemoryActorInput struct {
	Source   string
	Username string
	UserID   string
}

// CreateMemoryInput mirrors ICreateOrUpdateChannelMemoryInput.
type CreateMemoryInput struct {
	ChannelID            string
	ChannelName          string
	Type                 string
	Risk                 string
	Confidence           *float64
	Subject              *MemorySubjectInput
	Content              string
	Summary              string
	Evidence             []MemoryEvidenceInput
	CreatedBy            *MemoryActorInput
	ForceStatus          string
	BypassLearningConfig bool
	BypassMemoryPolicy   bool
	PreserveConfirmed    bool
}

// UpdateMemoryInput mirrors IUpdateChannelMemoryParams.
type UpdateMemoryInput struct {
	ChannelID  string
	MemoryID   string
	Type       string
	Risk       string
	Confidence *float64
	Content    *string
	Summary    *string
	Subject    *MemorySubjectInput
}

// SetMemoryStatusInput mirrors ISetChannelMemoryStatusParams.
type SetMemoryStatusInput struct {
	ChannelID    string
	MemoryID     string
	Status       string
	ReviewReason string
	Reviewer     *MemoryActorInput
}

// LearningConfig mirrors ILearningConfig.
type LearningConfig struct {
	Enabled              bool
	AutoConfirmEnabled   bool
	AutoConfirmThreshold float64
	MaxPendingMemories   float64
	MaxConfirmedMemories float64
}

// ApplyConfig mirrors IApplyConfig.
type ApplyConfig struct {
	AutoApplyCreates          bool
	AutoApplyEdits            bool
	AutoApplyArchives         bool
	AutoApplyPermanentDeletes bool
	CreateMinConfidence       float64
	EditMinConfidence         float64
	ArchiveMinConfidence      float64
	DeleteMinConfidence       float64
	MaxActionsPerRun          float64
	MaxDeletesPerRun          float64
	MinMemoryAgeDaysForDelete float64
	MinUnusedDaysForDelete    float64
}

// MemoryService contains memory create/edit/status/delete decisions over a
// local store interface.
type MemoryService struct {
	store MemoryStore
	now   func() time.Time
}

// NewMemoryService creates the service over store and clock.
func NewMemoryService(store MemoryStore, now func() time.Time) *MemoryService {
	if now == nil {
		now = time.Now
	}
	return &MemoryService{store: store, now: now}
}

func (s *MemoryService) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func normalizeSummaryText(content, summary string) string {
	normalizedSummary := NormalizeText(summary)
	if normalizedSummary != "" {
		if runeLen(normalizedSummary) <= 180 {
			return normalizedSummary
		}
		return trimRuneLimit(normalizedSummary, 177) + "..."
	}
	normalizedContent := NormalizeText(content)
	if runeLen(normalizedContent) <= 180 {
		return normalizedContent
	}
	return trimRuneLimit(normalizedContent, 177) + "..."
}

func buildMemoryFingerprint(channelID, memoryType, scope, username, summary string) string {
	digestInput := strings.Join([]string{
		NormalizeText(channelID),
		NormalizeText(memoryType),
		normalizeLower(NormalizeText(scope)),
		normalizeLower(NormalizeText(username)),
		normalizeLower(NormalizeText(summary)),
	}, "|")
	sum := sha256.Sum256([]byte(digestInput))
	return hex.EncodeToString(sum[:])
}

func resolveLearningConfig(personality map[string]any) LearningConfig {
	config := doc.Map(personality, "learningConfig")
	getBool := func(key string, fallback bool) bool {
		if config == nil {
			return fallback
		}
		value := doc.Get(config, key)
		if value == nil {
			return fallback
		}
		return JSTruthy(value)
	}
	getNumber := func(key string, fallback float64) float64 {
		if config == nil {
			return fallback
		}
		value := doc.Get(config, key)
		if value == nil {
			return fallback
		}
		return JSNumberFromAny(value)
	}
	return LearningConfig{
		Enabled:              getBool("enabled", true),
		AutoConfirmEnabled:   getBool("autoConfirmEnabled", true),
		AutoConfirmThreshold: getNumber("autoConfirmThreshold", 0.82),
		MaxPendingMemories:   getNumber("maxPendingMemories", 250),
		MaxConfirmedMemories: getNumber("maxConfirmedMemories", 2000),
	}
}

func resolveMemoryPolicy(personality map[string]any) MemoryPolicySettings {
	policy := doc.Map(personality, "memoryPolicy")
	getBool := func(key string, fallback bool) bool {
		if policy == nil {
			return fallback
		}
		value := doc.Get(policy, key)
		if value == nil {
			return fallback
		}
		return JSTruthy(value)
	}
	return MemoryPolicySettings{
		AllowSensitiveMemories:      getBool("allowSensitiveMemories", false),
		AllowUserPreferenceMemories: getBool("allowUserPreferenceMemories", true),
		AllowRunningJokes:           getBool("allowRunningJokes", true),
	}
}

func shouldAutoConfirm(risk string, confidence float64, config LearningConfig) bool {
	if !config.AutoConfirmEnabled {
		return false
	}
	if risk != MemoryRiskLow {
		return false
	}
	return confidence >= config.AutoConfirmThreshold
}

func objectIDTime(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case bson.ObjectID:
		if len(typed) < 4 {
			return time.Time{}, false
		}
		seconds := int64(binary.BigEndian.Uint32(typed[0:4]))
		if seconds <= 0 {
			return time.Time{}, false
		}
		return time.Unix(seconds, 0).UTC(), true
	case *bson.ObjectID:
		if typed == nil {
			return time.Time{}, false
		}
		return objectIDTime(*typed)
	default:
		return time.Time{}, false
	}
}

func timeFromValue(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed, !typed.IsZero()
	case *time.Time:
		if typed != nil && !typed.IsZero() {
			return *typed, true
		}
		return time.Time{}, false
	case bson.DateTime:
		t := typed.Time()
		return t, !t.IsZero()
	case string:
		return parseISOTime(typed)
	default:
		if !isNilValue(value) {
			if parsed := doc.Time(map[string]any{"v": value}, "v"); !parsed.IsZero() {
				return parsed, true
			}
		}
		return time.Time{}, false
	}
}

func memoryUnixSecondsFor(dateValue any, objectID any) int64 {
	if date, ok := timeFromValue(dateValue); ok {
		return date.Unix()
	}
	if timestamp, ok := objectIDTime(objectID); ok {
		return timestamp.Unix()
	}
	return 0
}

func resolveQdrantPointID(memory map[string]any) int64 {
	raw := doc.Get(memory, "qdrantPointID")
	switch typed := raw.(type) {
	case int:
		if typed >= 0 {
			return int64(typed)
		}
	case int32:
		if typed >= 0 {
			return int64(typed)
		}
	case int64:
		if typed >= 0 {
			return typed
		}
	case float64:
		if typed >= 0 && math.Trunc(typed) == typed {
			return int64(typed)
		}
	case float32:
		if typed >= 0 && math.Trunc(float64(typed)) == float64(typed) {
			return int64(typed)
		}
	}
	channelID := doc.String(memory, "channelID")
	memoryID := IDString(doc.Get(memory, "_id"))
	timestamp := memoryUnixSecondsFor(doc.Get(memory, "createdAt"), doc.Get(memory, "_id"))
	return GenerateQdrantPointID(channelID, memoryID, timestamp)
}

func (s *MemoryService) syncMemoryToQdrant(ctx context.Context, memory map[string]any) error {
	pointID := resolveQdrantPointID(memory)
	currentRaw := doc.Get(memory, "qdrantPointID")
	currentID, hasCurrent := optionalNonNegativeInt(currentRaw)
	if !hasCurrent || currentID != pointID {
		memory["qdrantPointID"] = pointID
		if err := s.store.UpdateMemoryQdrantPointID(ctx, doc.Get(memory, "_id"), pointID); err != nil {
			return err
		}
	}
	channelID := doc.String(memory, "channelID")
	memoryID := IDString(doc.Get(memory, "_id"))
	if doc.String(memory, "status") == MemoryStatusConfirmed {
		subject := doc.Map(memory, "subject")
		params := EmbeddingUpsertParams{
			QdrantPointID:   pointID,
			MemoryID:        memoryID,
			ChannelID:       channelID,
			MemoryType:      doc.String(memory, "type"),
			Status:          doc.String(memory, "status"),
			Risk:            doc.String(memory, "risk"),
			Confidence:      doc.Float(memory, "confidence"),
			SubjectScope:    doc.String(subject, "scope"),
			SubjectUsername: doc.String(subject, "username"),
			SubjectUserID:   doc.String(subject, "userID"),
			Content:         doc.String(memory, "content"),
			Summary:         doc.String(memory, "summary"),
			CreatedAtUnix:   memoryUnixSecondsFor(doc.Get(memory, "createdAt"), doc.Get(memory, "_id")),
			UpdatedAtUnix:   memoryUnixSecondsFor(doc.Get(memory, "updatedAt"), doc.Get(memory, "_id")),
		}
		if err := s.store.UpsertMemoryEmbedding(ctx, params); err != nil {
			message := err.Error()
			if message == "" {
				message = "Failed to sync memory to Qdrant"
			}
			return errors.New(message)
		}
		return nil
	}
	if err := s.store.DeleteMemoryEmbedding(ctx, pointID, channelID, memoryID); err != nil {
		message := err.Error()
		if message == "" {
			message = "Failed to remove memory from Qdrant"
		}
		return errors.New(message)
	}
	return nil
}

func optionalNonNegativeInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), typed >= 0
	case int32:
		return int64(typed), typed >= 0
	case int64:
		return typed, typed >= 0
	case float64:
		if typed >= 0 && math.Trunc(typed) == typed && !math.IsInf(typed, 0) && !math.IsNaN(typed) {
			return int64(typed), true
		}
	case float32:
		return optionalNonNegativeInt(float64(typed))
	}
	return 0, false
}

func normalizeEvidenceList(evidence []MemoryEvidenceInput, now time.Time) []any {
	if len(evidence) == 0 {
		return nil
	}
	start := 0
	if len(evidence) > 25 {
		start = len(evidence) - 25
	}
	out := make([]any, 0, len(evidence)-start)
	defaultTimestamp := now.Unix()
	for _, item := range evidence[start:] {
		source := item.Source
		if source == "" {
			source = MemorySourceChat
		}
		timestamp := item.Timestamp
		if timestamp == 0 {
			timestamp = defaultTimestamp
		}
		out = append(out, map[string]any{
			"source":    source,
			"username":  NormalizeText(item.Username),
			"userID":    NormalizeText(item.UserID),
			"message":   NormalizeText(item.Message),
			"messageId": NormalizeText(item.MessageID),
			"timestamp": timestamp,
		})
	}
	return out
}

func (s *MemoryService) logStoreError(ctx context.Context, function string, err error, fields map[string]any) {
	if s.store == nil {
		return
	}
	merged := map[string]any{
		"function": function,
		"error":    err.Error(),
	}
	for key, value := range fields {
		merged[key] = value
	}
	s.store.LogError(ctx, function, merged)
}

// CreateOrUpdateChannelMemory mirrors createOrUpdateChannelMemory.
func (s *MemoryService) CreateOrUpdateChannelMemory(ctx context.Context, input CreateMemoryInput) MemoryOperationResult {
	channelID := NormalizeText(input.ChannelID)
	content := NormalizeText(input.Content)
	confidence := 0.5
	if input.Confidence != nil {
		confidence = clampConfidenceDefault(*input.Confidence)
	}
	summary := normalizeSummaryText(content, input.Summary)
	if channelID == "" || content == "" {
		return MemoryOperationResult{Error: true, Message: "channelID and content are required"}
	}
	risk := input.Risk
	if risk == "" {
		risk = MemoryRiskLow
	}
	if validationError := ValidateChannelMemoryEnums(input.Type, risk); validationError != "" {
		return MemoryOperationResult{Error: true, Message: validationError}
	}
	scope := "channel"
	if input.Subject != nil && input.Subject.Scope == "user" {
		scope = "user"
	}
	subject := map[string]any{
		"scope":    scope,
		"username": "",
		"userID":   "",
	}
	if input.Subject != nil {
		subject["username"] = NormalizeText(input.Subject.Username)
		subject["userID"] = NormalizeText(input.Subject.UserID)
	}
	subjectUserID := doc.String(subject, "userID")
	if (scope == "user" || input.Type == MemoryTypeKnownUserFact) && subjectUserID == "" {
		return MemoryOperationResult{Error: true, Message: "User-scoped memories require a stable Twitch user ID"}
	}
	if input.Type == MemoryTypeKnownUserFact && scope != "user" {
		return MemoryOperationResult{Error: true, Message: "Known user facts require a user subject"}
	}
	fingerprint := buildMemoryFingerprint(channelID, input.Type, scope, doc.String(subject, "username"), summary)
	now := s.currentTime()
	personality, personalityErr := s.store.GetPersonality(ctx, channelID)
	if personalityErr != nil {
		s.logStoreError(ctx, "createOrUpdateChannelMemory", personalityErr, map[string]any{"channelID": channelID})
		return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
	}
	learningConfig := resolveLearningConfig(personality)
	if !learningConfig.Enabled && !input.BypassLearningConfig {
		return MemoryOperationResult{Error: false, Message: "Learning disabled for this channel"}
	}
	policy := resolveMemoryPolicy(personality)
	policyViolation := GetMemoryPolicyViolation(input.Type, risk, scope, policy)
	if policyViolation != "" && !input.BypassMemoryPolicy {
		return MemoryOperationResult{Error: true, Message: policyViolation}
	}
	targetStatus := input.ForceStatus
	if targetStatus == "" {
		if shouldAutoConfirm(risk, confidence, learningConfig) {
			targetStatus = MemoryStatusConfirmed
		} else {
			targetStatus = MemoryStatusPendingReview
		}
	}

	existing, findErr := s.store.FindMemoryByFingerprint(ctx, channelID, fingerprint)
	if findErr != nil {
		s.logStoreError(ctx, "createOrUpdateChannelMemory", findErr, map[string]any{"channelID": channelID})
		return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
	}
	if existing != nil {
		if input.PreserveConfirmed && doc.String(existing, "status") == MemoryStatusConfirmed {
			return MemoryOperationResult{Error: false, Memory: existing}
		}
		finalRisk := input.Risk
		if finalRisk == "" {
			finalRisk = doc.String(existing, "risk")
		}
		if validationError := ValidateChannelMemoryRisk(finalRisk); validationError != "" {
			return MemoryOperationResult{Error: true, Message: validationError}
		}
		nextStatus := doc.String(existing, "status")
		if input.ForceStatus != "" {
			nextStatus = targetStatus
		} else if nextStatus != MemoryStatusConfirmed {
			existingConfidence := doc.Float(existing, "confidence")
			maxConfidence := confidence
			if existingConfidence > maxConfidence {
				maxConfidence = existingConfidence
			}
			existingRisk := input.Risk
			if existingRisk == "" {
				existingRisk = doc.String(existing, "risk")
			}
			if shouldAutoConfirm(existingRisk, maxConfidence, learningConfig) {
				nextStatus = MemoryStatusConfirmed
			} else {
				nextStatus = targetStatus
			}
		}
		pointID := resolveQdrantPointID(existing)
		existing["qdrantPointID"] = pointID
		if nextStatus != MemoryStatusConfirmed {
			existingChannelID := doc.String(existing, "channelID")
			if existingChannelID == "" {
				existingChannelID = channelID
			}
			if err := s.store.DeleteMemoryEmbedding(ctx, pointID, existingChannelID, IDString(doc.Get(existing, "_id"))); err != nil {
				s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
				return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
			}
		}
		existing["content"] = content
		existing["summary"] = summary
		if input.Risk != "" {
			existing["risk"] = input.Risk
		}
		existingConfidence := doc.Float(existing, "confidence")
		if confidence > existingConfidence {
			existingConfidence = confidence
		}
		existing["confidence"] = existingConfidence
		existing["type"] = input.Type
		existing["subject"] = subject
		existing["status"] = nextStatus
		if nextStatus == MemoryStatusConfirmed {
			existing["reviewReason"] = "auto_confirm_threshold_met"
		} else if input.ForceStatus != "" {
			existing["reviewReason"] = "manual_status_set"
		} else {
			existing["reviewReason"] = "awaiting_review"
		}
		if len(input.Evidence) > 0 {
			existingEvidence := doc.Array(existing, "sourceEvidence")
			combined := make([]MemoryEvidenceInput, 0, len(existingEvidence)+len(input.Evidence))
			for _, item := range existingEvidence {
				entry := doc.Map(item)
				if entry == nil {
					continue
				}
				combined = append(combined, MemoryEvidenceInput{
					Source:    doc.String(entry, "source"),
					Username:  doc.String(entry, "username"),
					UserID:    doc.String(entry, "userID"),
					Message:   doc.String(entry, "message"),
					MessageID: doc.String(entry, "messageId"),
					Timestamp: doc.Int(entry, "timestamp"),
				})
			}
			combined = append(combined, input.Evidence...)
			if len(combined) > 25 {
				combined = combined[len(combined)-25:]
			}
			normalized := normalizeEvidenceList(combined, now)
			if normalized != nil {
				existing["sourceEvidence"] = normalized
			}
		}
		existing["updatedAt"] = now
		if doc.String(existing, "status") == MemoryStatusConfirmed {
			if err := s.syncMemoryToQdrant(ctx, existing); err != nil {
				s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
				return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
			}
		}
		if err := s.store.SaveMemory(ctx, existing); err != nil {
			s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
			return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
		}
		return MemoryOperationResult{Error: false, Memory: existing}
	}

	if targetStatus == MemoryStatusPendingReview {
		count, err := s.store.CountMemories(ctx, channelID, MemoryStatusPendingReview)
		if err != nil {
			s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
			return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
		}
		if !(learningConfig.MaxPendingMemories <= 0) && !(float64(count) < learningConfig.MaxPendingMemories) {
			return MemoryOperationResult{Error: true, Message: "Pending memory limit reached for this channel"}
		}
	}
	if targetStatus == MemoryStatusConfirmed {
		count, err := s.store.CountMemories(ctx, channelID, MemoryStatusConfirmed)
		if err != nil {
			s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
			return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
		}
		if !(learningConfig.MaxConfirmedMemories <= 0) && !(float64(count) < learningConfig.MaxConfirmedMemories) {
			return MemoryOperationResult{Error: true, Message: "Confirmed memory limit reached for this channel"}
		}
	}
	streamer, _ := s.store.GetStreamerAccount(ctx, channelID)
	channelName := NormalizeText(input.ChannelName)
	if channelName == "" && streamer != nil {
		channelName = NormalizeText(streamer.Name)
	}
	if channelName == "" {
		channelName = "Unknown"
	}
	memoryID := bson.NewObjectID()
	pointID := GenerateQdrantPointID(channelID, memoryID.Hex(), now.Unix())
	createdBySource := "system"
	createdByUsername := ""
	createdByUserID := ""
	if input.CreatedBy != nil {
		if input.CreatedBy.Source != "" {
			createdBySource = input.CreatedBy.Source
		}
		createdByUsername = NormalizeText(input.CreatedBy.Username)
		createdByUserID = NormalizeText(input.CreatedBy.UserID)
	}
	reviewReason := "awaiting_review"
	if input.ForceStatus != "" {
		reviewReason = "manual_status_set"
	} else if targetStatus == MemoryStatusConfirmed {
		reviewReason = "auto_confirm_threshold_met"
	}
	evidence := normalizeEvidenceList(input.Evidence, now)
	if evidence == nil {
		evidence = []any{}
	}
	document := map[string]any{
		"_id":            memoryID,
		"qdrantPointID":  pointID,
		"channelID":      channelID,
		"channel":        channelName,
		"type":           input.Type,
		"status":         targetStatus,
		"risk":           risk,
		"confidence":     confidence,
		"subject":        subject,
		"content":        content,
		"summary":        summary,
		"fingerprint":    fingerprint,
		"sourceEvidence": evidence,
		"createdBy": map[string]any{
			"source":   createdBySource,
			"username": createdByUsername,
			"userID":   createdByUserID,
		},
		"reviewReason": reviewReason,
		"useCount":     int64(0),
		"createdAt":    now,
		"updatedAt":    now,
	}
	if targetStatus == MemoryStatusConfirmed {
		if err := s.syncMemoryToQdrant(ctx, document); err != nil {
			s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
			return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
		}
	}
	if err := s.store.InsertMemory(ctx, document); err != nil {
		if targetStatus == MemoryStatusConfirmed {
			_ = s.store.DeleteMemoryEmbedding(ctx, pointID, channelID, memoryID.Hex())
		}
		s.logStoreError(ctx, "createOrUpdateChannelMemory", err, map[string]any{"channelID": channelID})
		return MemoryOperationResult{Error: true, Message: "Failed to create or update memory"}
	}
	return MemoryOperationResult{Error: false, Memory: document}
}

// UpdateChannelMemory mirrors updateChannelMemory.
func (s *MemoryService) UpdateChannelMemory(ctx context.Context, input UpdateMemoryInput) MemoryOperationResult {
	if input.Type != "" {
		if validationError := ValidateChannelMemoryType(input.Type); validationError != "" {
			return MemoryOperationResult{Error: true, Message: validationError}
		}
	}
	if input.Risk != "" {
		if validationError := ValidateChannelMemoryRisk(input.Risk); validationError != "" {
			return MemoryOperationResult{Error: true, Message: validationError}
		}
	}
	existing, findErr := s.store.FindMemoryByID(ctx, input.ChannelID, input.MemoryID)
	if findErr != nil {
		s.logStoreError(ctx, "updateChannelMemory", findErr, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
		return MemoryOperationResult{Error: true, Message: "Failed to update memory"}
	}
	if existing == nil {
		return MemoryOperationResult{Error: true, Message: "Memory not found"}
	}
	memoryType := input.Type
	if memoryType == "" {
		memoryType = doc.String(existing, "type")
	}
	risk := input.Risk
	if risk == "" {
		risk = doc.String(existing, "risk")
	}
	if validationError := ValidateChannelMemoryEnums(memoryType, risk); validationError != "" {
		return MemoryOperationResult{Error: true, Message: validationError}
	}
	currentSubject := doc.Map(existing, "subject")
	nextScope := "channel"
	nextUsername := ""
	nextUserID := ""
	if currentSubject != nil {
		nextScope = doc.String(currentSubject, "scope")
		if nextScope != "user" {
			nextScope = "channel"
		}
		nextUsername = doc.String(currentSubject, "username")
		nextUserID = doc.String(currentSubject, "userID")
	}
	if input.Subject != nil {
		nextScope = "channel"
		if input.Subject.Scope == "user" {
			nextScope = "user"
		}
		nextUsername = NormalizeText(input.Subject.Username)
		nextUserID = NormalizeText(input.Subject.UserID)
	}
	if (nextScope == "user" || memoryType == MemoryTypeKnownUserFact) && nextUserID == "" {
		return MemoryOperationResult{Error: true, Message: "User-scoped memories require a stable Twitch user ID"}
	}
	if memoryType == MemoryTypeKnownUserFact && nextScope != "user" {
		return MemoryOperationResult{Error: true, Message: "Known user facts require a user subject"}
	}
	personality, personalityErr := s.store.GetPersonality(ctx, input.ChannelID)
	if personalityErr != nil {
		s.logStoreError(ctx, "updateChannelMemory", personalityErr, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
		return MemoryOperationResult{Error: true, Message: "Failed to update memory"}
	}
	policy := resolveMemoryPolicy(personality)
	if violation := GetMemoryPolicyViolation(memoryType, risk, nextScope, policy); violation != "" {
		return MemoryOperationResult{Error: true, Message: violation}
	}
	now := s.currentTime()
	if doc.String(existing, "status") != MemoryStatusConfirmed {
		pointID := resolveQdrantPointID(existing)
		existingChannelID := doc.String(existing, "channelID")
		if existingChannelID == "" {
			existingChannelID = input.ChannelID
		}
		if err := s.store.DeleteMemoryEmbedding(ctx, pointID, existingChannelID, IDString(doc.Get(existing, "_id"))); err != nil {
			message := err.Error()
			if message == "" {
				message = "Failed to remove stale memory from Qdrant"
			}
			return MemoryOperationResult{Error: true, Message: message}
		}
		existing["qdrantPointID"] = pointID
	}
	if input.Type != "" {
		existing["type"] = input.Type
	}
	if input.Risk != "" {
		existing["risk"] = input.Risk
	}
	if input.Confidence != nil {
		existing["confidence"] = clampConfidenceDefault(*input.Confidence)
	}
	if input.Content != nil {
		existing["content"] = NormalizeText(*input.Content)
	}
	if input.Summary != nil {
		existing["summary"] = normalizeSummaryText(doc.String(existing, "content"), *input.Summary)
	}
	if input.Subject != nil {
		existing["subject"] = map[string]any{
			"scope":    nextScope,
			"username": nextUsername,
			"userID":   nextUserID,
		}
	}
	if doc.String(existing, "content") != "" && doc.String(existing, "summary") == "" {
		existing["summary"] = normalizeSummaryText(doc.String(existing, "content"), "")
	}
	subject := doc.Map(existing, "subject")
	existing["fingerprint"] = buildMemoryFingerprint(
		input.ChannelID,
		doc.String(existing, "type"),
		doc.String(subject, "scope"),
		doc.String(subject, "username"),
		doc.String(existing, "summary"),
	)
	existing["updatedAt"] = now
	if doc.String(existing, "status") == MemoryStatusConfirmed {
		if err := s.syncMemoryToQdrant(ctx, existing); err != nil {
			s.logStoreError(ctx, "updateChannelMemory", err, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
			return MemoryOperationResult{Error: true, Message: "Failed to update memory"}
		}
	}
	if err := s.store.SaveMemory(ctx, existing); err != nil {
		s.logStoreError(ctx, "updateChannelMemory", err, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
		return MemoryOperationResult{Error: true, Message: "Failed to update memory"}
	}
	return MemoryOperationResult{Error: false, Memory: existing}
}

// SetChannelMemoryStatus mirrors setChannelMemoryStatus.
func (s *MemoryService) SetChannelMemoryStatus(ctx context.Context, input SetMemoryStatusInput) MemoryOperationResult {
	existing, findErr := s.store.FindMemoryByID(ctx, input.ChannelID, input.MemoryID)
	if findErr != nil {
		s.logStoreError(ctx, "setChannelMemoryStatus", findErr, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
		return MemoryOperationResult{Error: true, Message: "Failed to update memory status"}
	}
	if existing == nil {
		return MemoryOperationResult{Error: true, Message: "Memory not found"}
	}
	if validationError := ValidateChannelMemoryEnums(doc.String(existing, "type"), doc.String(existing, "risk")); validationError != "" {
		return MemoryOperationResult{Error: true, Message: validationError}
	}
	now := s.currentTime()
	if input.Status == MemoryStatusConfirmed {
		subject := doc.Map(existing, "subject")
		if doc.String(existing, "type") == MemoryTypeKnownUserFact &&
			(doc.String(subject, "scope") != "user" || NormalizeText(doc.String(subject, "userID")) == "") {
			return MemoryOperationResult{Error: true, Message: "Known user facts require a verified Twitch user ID before confirmation"}
		}
		personality, personalityErr := s.store.GetPersonality(ctx, input.ChannelID)
		if personalityErr != nil {
			s.logStoreError(ctx, "setChannelMemoryStatus", personalityErr, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
			return MemoryOperationResult{Error: true, Message: "Failed to update memory status"}
		}
		policy := resolveMemoryPolicy(personality)
		if violation := GetMemoryPolicyViolation(doc.String(existing, "type"), doc.String(existing, "risk"), doc.String(subject, "scope"), policy); violation != "" {
			return MemoryOperationResult{Error: true, Message: violation}
		}
	} else {
		pointID := resolveQdrantPointID(existing)
		existingChannelID := doc.String(existing, "channelID")
		if existingChannelID == "" {
			existingChannelID = input.ChannelID
		}
		if err := s.store.DeleteMemoryEmbedding(ctx, pointID, existingChannelID, IDString(doc.Get(existing, "_id"))); err != nil {
			message := err.Error()
			if message == "" {
				message = "Failed to remove memory from Qdrant"
			}
			return MemoryOperationResult{Error: true, Message: message}
		}
		existing["qdrantPointID"] = pointID
	}
	existing["status"] = input.Status
	existing["reviewReason"] = NormalizeText(input.ReviewReason)
	existing["reviewedAt"] = now
	if input.Reviewer != nil {
		source := input.Reviewer.Source
		if source == "" {
			source = "system"
		}
		existing["reviewedBy"] = map[string]any{
			"source":   source,
			"username": NormalizeText(input.Reviewer.Username),
			"userID":   NormalizeText(input.Reviewer.UserID),
		}
	} else {
		delete(existing, "reviewedBy")
	}
	existing["updatedAt"] = now
	if input.Status == MemoryStatusConfirmed {
		if err := s.syncMemoryToQdrant(ctx, existing); err != nil {
			s.logStoreError(ctx, "setChannelMemoryStatus", err, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
			return MemoryOperationResult{Error: true, Message: "Failed to update memory status"}
		}
	}
	if err := s.store.SaveMemory(ctx, existing); err != nil {
		s.logStoreError(ctx, "setChannelMemoryStatus", err, map[string]any{"channelID": input.ChannelID, "memoryID": input.MemoryID})
		return MemoryOperationResult{Error: true, Message: "Failed to update memory status"}
	}
	return MemoryOperationResult{Error: false, Memory: existing}
}

// DeleteChannelMemoryPermanently mirrors deleteChannelMemoryPermanently.
func (s *MemoryService) DeleteChannelMemoryPermanently(ctx context.Context, channelID, memoryID string) DeleteMemoryResult {
	existing, findErr := s.store.FindMemoryByID(ctx, channelID, memoryID)
	if findErr != nil {
		s.logStoreError(ctx, "deleteChannelMemoryPermanently", findErr, map[string]any{"channelID": channelID, "memoryID": memoryID})
		return DeleteMemoryResult{Error: true, Message: "Failed to permanently delete memory"}
	}
	if existing == nil {
		return DeleteMemoryResult{Error: true, Message: "Memory not found"}
	}
	pointID := resolveQdrantPointID(existing)
	existingChannelID := doc.String(existing, "channelID")
	if existingChannelID == "" {
		existingChannelID = channelID
	}
	if err := s.store.DeleteMemoryEmbedding(ctx, pointID, existingChannelID, IDString(doc.Get(existing, "_id"))); err != nil {
		message := err.Error()
		if message == "" {
			message = "Failed to remove memory embedding"
		}
		return DeleteMemoryResult{Error: true, Message: message}
	}
	if err := s.store.DeleteMemory(ctx, channelID, memoryID); err != nil {
		s.logStoreError(ctx, "deleteChannelMemoryPermanently", err, map[string]any{"channelID": channelID, "memoryID": memoryID})
		return DeleteMemoryResult{Error: true, Message: "Failed to permanently delete memory"}
	}
	return DeleteMemoryResult{Error: false, Deleted: true}
}

func getLearningNumber(config map[string]any, key string, fallback float64) float64 {
	if config == nil {
		return fallback
	}
	value := doc.Get(config, key)
	if value == nil {
		return fallback
	}
	return JSNumberFromAny(value)
}

func getLearningBool(config map[string]any, key string, fallback bool) bool {
	if config == nil {
		return fallback
	}
	value := doc.Get(config, key)
	if value == nil {
		return fallback
	}
	return JSTruthy(value)
}

// GetApplyConfig mirrors getApplyConfig in stream_memory_apply.ts.
func (s *MemoryService) GetApplyConfig(ctx context.Context, channelID string, isNewChannel bool) (ApplyConfig, error) {
	personality, err := s.store.GetPersonality(ctx, channelID)
	if err != nil {
		return ApplyConfig{}, err
	}
	config := doc.Map(personality, "learningConfig")
	createMinConfidence := getLearningNumber(config, "createMinConfidence", 0.72)
	if isNewChannel {
		createMinConfidence = 0.5
	}
	return ApplyConfig{
		AutoApplyCreates:          getLearningBool(config, "autoApplyCreates", true),
		AutoApplyEdits:            getLearningBool(config, "autoApplyEdits", true),
		AutoApplyArchives:         getLearningBool(config, "autoApplyArchives", true),
		AutoApplyPermanentDeletes: getLearningBool(config, "autoApplyPermanentDeletes", true),
		CreateMinConfidence:       createMinConfidence,
		EditMinConfidence:         getLearningNumber(config, "editMinConfidence", 0.74),
		ArchiveMinConfidence:      getLearningNumber(config, "archiveMinConfidence", 0.8),
		DeleteMinConfidence:       getLearningNumber(config, "deleteMinConfidence", 0.88),
		MaxActionsPerRun:          getLearningNumber(config, "maxActionsPerRun", 20),
		MaxDeletesPerRun:          getLearningNumber(config, "maxDeletesPerRun", 5),
		MinMemoryAgeDaysForDelete: getLearningNumber(config, "minMemoryAgeDaysForDelete", 30),
		MinUnusedDaysForDelete:    getLearningNumber(config, "minUnusedDaysForDelete", 21),
	}, nil
}

// FindMemoryByID exposes the raw memory record for delete-age policy checks.
func (s *MemoryService) FindMemoryByID(ctx context.Context, channelID, memoryID string) (map[string]any, error) {
	return s.store.FindMemoryByID(ctx, channelID, memoryID)
}

func memoryAgeInDays(dateValue any, now time.Time) float64 {
	if dateValue == nil || !JSTruthy(dateValue) {
		return math.Inf(1)
	}
	date, ok := timeFromValue(dateValue)
	if !ok {
		return math.NaN()
	}
	ms := float64(now.UnixMilli() - date.UnixMilli())
	days := math.Floor(ms / (24 * 60 * 60 * 1000))
	if days < 0 {
		return 0
	}
	return days
}
