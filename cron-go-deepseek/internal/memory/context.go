package memory

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// SummaryContextStore is the bounded storage surface needed to build a
// stream summary context. The job store supplies the Mongo/Qdrant adapter.
type SummaryContextStore interface {
	FindSessionByID(ctx context.Context, channelID, sessionID string) (map[string]any, error)
	FindSessionByStreamID(ctx context.Context, channelID, streamID string) (map[string]any, error)
	FindLatestClosedSession(ctx context.Context, channelID string) (map[string]any, error)
	FindSnapshots(ctx context.Context, channelID string, sessionID any) ([]map[string]any, error)
	FindMemories(ctx context.Context, channelID, status string, limit int) ([]map[string]any, error)
	RetrieveChatWindow(ctx context.Context, params ChatWindowParams) ChatWindowResult
}

// ContextBuilder builds stream summary context from Mongo and Qdrant.
type ContextBuilder struct {
	store               SummaryContextStore
	existingMemoryLimit int
	logError            func(ctx context.Context, fields map[string]any)
	now                 func() time.Time
}

// NewContextBuilder resolves STREAM_MEMORY_EXISTING_MEMORY_LIMIT at creation.
func NewContextBuilder(env *platform.Env, store SummaryContextStore) *ContextBuilder {
	limit := DefaultExistingMemoryLimit
	if env != nil && env.Vars != nil {
		if raw := env.Vars.Get("STREAM_MEMORY_EXISTING_MEMORY_LIMIT"); raw != "" {
			value := parseJSNumber(raw)
			if math.IsNaN(value) || math.IsInf(value, 0) {
				value = DefaultExistingMemoryLimit
			}
			if value < MinExistingMemoryLimit {
				value = MinExistingMemoryLimit
			}
			limit = int(value)
		}
	}
	clock := platform.ClockOf(env)
	builder := &ContextBuilder{
		store:               store,
		existingMemoryLimit: limit,
		now:                 clock.Now,
	}
	if env != nil && env.Log != nil {
		builder.logError = func(ctx context.Context, fields map[string]any) {
			_ = env.Log.Log(ctx, platform.LogLevelError, "stream_memory", "Error in buildStreamSummaryContext", fields, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}
	return builder
}

func getChatLimit(planTier string) int64 {
	switch strings.ToLower(planTier) {
	case "premium":
		return ChatWindowLimitPremium
	case "pro":
		return ChatWindowLimitPro
	default:
		return ChatWindowLimitFree
	}
}

func getMemoryExampleLimit(planTier string) int {
	switch strings.ToLower(planTier) {
	case "premium":
		return MemoryExampleLimitPremium
	case "pro":
		return MemoryExampleLimitPro
	default:
		return MemoryExampleLimitFree
	}
}

func getChatMessageLimit(planTier string) int {
	switch strings.ToLower(planTier) {
	case "premium":
		return ChatMessageLimitPremium
	case "pro":
		return ChatMessageLimitPro
	default:
		return ChatMessageLimitFree
	}
}

// SampleChatMessages mirrors sampleChatMessages. When more messages than
// maxItems exist it samples three thirds, tops up from the tail, dedupes by
// timestamp/user/message insertion order, then stably sorts by timestamp.
func SampleChatMessages(messages []ChatMessageItem, maxItems int) []ChatMessageItem {
	if maxItems <= 0 {
		return []ChatMessageItem{}
	}
	if len(messages) <= maxItems {
		out := make([]ChatMessageItem, len(messages))
		copy(out, messages)
		return out
	}
	sampled := make([]ChatMessageItem, 0, maxItems)
	n := len(messages)
	thirds := [][]ChatMessageItem{
		messages[:n/3],
		messages[n/3 : int(math.Floor(float64(n*2)/3))],
		messages[int(math.Floor(float64(n*2)/3)):],
	}
	perBucket := maxItems / 3
	if perBucket < 1 {
		perBucket = 1
	}
	for _, bucket := range thirds {
		if len(bucket) == 0 {
			continue
		}
		step := len(bucket) / perBucket
		if step < 1 {
			step = 1
		}
		for i := 0; i < len(bucket) && len(sampled) < maxItems; i += step {
			sampled = append(sampled, bucket[i])
		}
	}
	if len(sampled) < maxItems {
		missing := maxItems - len(sampled)
		start := len(messages) - missing
		if start < 0 {
			start = 0
		}
		sampled = append(sampled, messages[start:]...)
	}
	type uniqueKey struct {
		timestamp int64
		userID    string
		message   string
	}
	seen := make(map[uniqueKey]struct{}, len(sampled))
	unique := make([]ChatMessageItem, 0, len(sampled))
	for _, message := range sampled {
		key := uniqueKey{timestamp: message.Timestamp, userID: message.UserID, message: message.Message}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, message)
	}
	sort.SliceStable(unique, func(i, j int) bool {
		return unique[i].Timestamp < unique[j].Timestamp
	})
	if len(unique) > maxItems {
		unique = unique[:maxItems]
	}
	return unique
}

func (b *ContextBuilder) resolveTargetSession(ctx context.Context, params BuildStreamSummaryContextParams) (map[string]any, error) {
	sessionID := TrimJSWhitespace(params.SessionID)
	streamID := TrimJSWhitespace(params.StreamID)
	if sessionID != "" {
		session, err := b.store.FindSessionByID(ctx, params.ChannelID, sessionID)
		if err != nil {
			return nil, err
		}
		if session != nil {
			return session, nil
		}
	}
	if streamID != "" {
		session, err := b.store.FindSessionByStreamID(ctx, params.ChannelID, streamID)
		if err != nil {
			return nil, err
		}
		if session != nil {
			return session, nil
		}
	}
	return b.store.FindLatestClosedSession(ctx, params.ChannelID)
}

func timestampMS(value any, now time.Time) float64 {
	switch typed := value.(type) {
	case time.Time:
		if !typed.IsZero() {
			return float64(typed.UnixMilli())
		}
		return math.NaN()
	case *time.Time:
		if typed != nil && !typed.IsZero() {
			return float64(typed.UnixMilli())
		}
		return math.NaN()
	case string:
		if parsed, ok := parseISOTime(typed); ok {
			return float64(parsed.UnixMilli())
		}
		return math.NaN()
	case float64:
		return typed
	case int64:
		return float64(typed)
	case int32:
		return float64(typed)
	case int:
		return float64(typed)
	default:
		return math.NaN()
	}
}

func normalizeTimestampValue(value any, now time.Time) float64 {
	ms := timestampMS(value, now)
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 {
		return float64(now.UnixMilli())
	}
	return ms
}

func dateISOString(value any) (string, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return "", false
		}
		return ISOString(typed), true
	case *time.Time:
		if typed == nil || typed.IsZero() {
			return "", false
		}
		return ISOString(*typed), true
	case string:
		parsed, ok := parseISOTime(typed)
		if !ok {
			return "", false
		}
		return ISOString(parsed), true
	default:
		// bson.DateTime is converted by doc.Time below.
		if !isNilValue(value) {
			if parsed := doc.Time(map[string]any{"v": value}, "v"); !parsed.IsZero() {
				return ISOString(parsed), true
			}
		}
		return "", false
	}
}

func isNilValue(value any) bool {
	if value == nil {
		return true
	}
	return fmt.Sprint(value) == "<nil>"
}

func (b *ContextBuilder) sessionTimestamps(session map[string]any, now time.Time) (startedMS, endedMS float64, ok bool) {
	startedMS = normalizeTimestampValue(doc.Get(session, "started_at"), now)
	endedMS = normalizeTimestampValue(doc.Get(session, "ended_at"), now)
	_, startedOK := dateISOString(doc.Get(session, "started_at"))
	_, endedOK := dateISOString(doc.Get(session, "ended_at"))
	return startedMS, endedMS, startedOK && endedOK
}

func durationMinutes(session map[string]any, startedMS, endedMS float64, now time.Time) float64 {
	duration := doc.Float(session, "duration_minutes")
	if duration > 0 {
		return duration
	}
	started := normalizeTimestampValue(doc.Get(session, "started_at"), now)
	ended := normalizeTimestampValue(doc.Get(session, "ended_at"), now)
	if doc.Get(session, "ended_at") == nil {
		ended = float64(now.UnixMilli())
	}
	// The caller passed normalized timestamps; use them when valid.
	if startedMS > 0 {
		started = startedMS
	}
	if endedMS > 0 {
		ended = endedMS
	}
	diff := (ended - started) / 60000
	if diff < 0 {
		return 0
	}
	return platform.RoundJS(diff)
}

func mapMemorySummaries(records []map[string]any, defaultStatus string, limit int) []ExistingMemorySummary {
	out := make([]ExistingMemorySummary, 0, len(records))
	for _, memory := range records {
		status := doc.String(memory, "status")
		if status == "" {
			status = defaultStatus
		}
		memoryType := doc.String(memory, "type")
		if memoryType == "" {
			memoryType = MemoryTypeChannelLore
		}
		item := ExistingMemorySummary{
			MemoryID:   IDString(doc.Get(memory, "_id")),
			Status:     status,
			Type:       memoryType,
			Confidence: doc.Float(memory, "confidence"),
			Summary:    doc.String(memory, "summary"),
			Content:    doc.String(memory, "content"),
			UseCount:   doc.Float(memory, "useCount"),
		}
		if lastUsed := doc.Get(memory, "lastUsedAt"); JSTruthy(lastUsed) {
			if formatted, ok := dateISOString(lastUsed); ok {
				item.LastUsedAt = &formatted
			}
		}
		if updated := doc.Get(memory, "updatedAt"); JSTruthy(updated) {
			if formatted, ok := dateISOString(updated); ok {
				item.UpdatedAt = &formatted
			}
		}
		out = append(out, item)
		if len(out) == limit {
			break
		}
	}
	return out
}

// Build mirrors buildStreamSummaryContext.
func (b *ContextBuilder) Build(ctx context.Context, params BuildStreamSummaryContextParams) BuildStreamSummaryContextResult {
	now := b.now()
	channelID := TrimJSWhitespace(params.ChannelID)
	if channelID == "" {
		return BuildStreamSummaryContextResult{Error: true, Message: "Invalid channel ID"}
	}
	session, err := b.resolveTargetSession(ctx, BuildStreamSummaryContextParams{
		ChannelID: channelID,
		SessionID: params.SessionID,
		StreamID:  params.StreamID,
	})
	if err != nil {
		if b.logError != nil {
			b.logError(ctx, map[string]any{
				"channelID": channelID,
				"sessionID": params.SessionID,
				"streamID":  params.StreamID,
				"error":     err.Error(),
				"timestamp": ISOString(now),
			})
		}
		return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
	}
	const invalidSessionMessage = "No closed stream session found"
	if session == nil || doc.Get(session, "ended_at") == nil {
		return BuildStreamSummaryContextResult{Error: true, Message: invalidSessionMessage}
	}
	startedMS, endedMS, timestampsOK := b.sessionTimestamps(session, now)
	if !timestampsOK {
		if b.logError != nil {
			b.logError(ctx, map[string]any{"channelID": channelID, "error": "Invalid session dates"})
		}
		return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
	}
	startedUnix := int64(math.Floor(startedMS / 1000))
	endedUnix := int64(math.Floor(endedMS / 1000))

	snapshotsRaw, snapshotsErr := b.store.FindSnapshots(ctx, channelID, doc.Get(session, "_id"))
	if snapshotsErr != nil {
		if b.logError != nil {
			b.logError(ctx, map[string]any{"channelID": channelID, "error": snapshotsErr.Error()})
		}
		return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
	}
	confirmedRaw, confirmedErr := b.store.FindMemories(ctx, channelID, MemoryStatusConfirmed, b.existingMemoryLimit)
	if confirmedErr != nil {
		if b.logError != nil {
			b.logError(ctx, map[string]any{"channelID": channelID, "error": confirmedErr.Error()})
		}
		return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
	}
	archivedRaw, archivedErr := b.store.FindMemories(ctx, channelID, MemoryStatusArchived, b.existingMemoryLimit)
	if archivedErr != nil {
		if b.logError != nil {
			b.logError(ctx, map[string]any{"channelID": channelID, "error": archivedErr.Error()})
		}
		return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
	}
	chatWindow := b.store.RetrieveChatWindow(ctx, ChatWindowParams{
		ChannelID: channelID,
		FromUnix:  startedUnix,
		ToUnix:    endedUnix,
		Limit:     getChatLimit(params.PlanTier),
	})
	chatMessages := make([]ChatMessageItem, 0)
	if !chatWindow.Error {
		chatMessages = chatWindow.Items
		if chatMessages == nil {
			chatMessages = []ChatMessageItem{}
		}
	}
	sampledItems := SampleChatMessages(chatMessages, getChatMessageLimit(params.PlanTier))
	sampledMessages := make([]SampledChatMessage, 0, len(sampledItems))
	for _, item := range sampledItems {
		sampledMessages = append(sampledMessages, SampledChatMessage{
			Username:  item.Username,
			Message:   item.Message,
			Timestamp: item.Timestamp,
		})
	}

	snapshots := make([]SnapshotSummary, 0, len(snapshotsRaw))
	for _, snapshot := range snapshotsRaw {
		capturedRaw := doc.Get(snapshot, "captured_at")
		captured, ok := dateISOString(capturedRaw)
		if !ok {
			if b.logError != nil {
				b.logError(ctx, map[string]any{"channelID": channelID, "error": "Invalid snapshot captured_at"})
			}
			return BuildStreamSummaryContextResult{Error: true, Message: "Failed to build stream summary context"}
		}
		snapshots = append(snapshots, SnapshotSummary{
			CapturedAt: captured,
			Viewers:    doc.Float(snapshot, "viewers"),
			Title:      doc.String(snapshot, "title"),
			GameName:   doc.String(snapshot, "game_name"),
		})
	}
	memoryExampleLimit := getMemoryExampleLimit(params.PlanTier)
	existingMemories := mapMemorySummaries(confirmedRaw, MemoryStatusConfirmed, memoryExampleLimit)
	archivedMemories := mapMemorySummaries(archivedRaw, MemoryStatusArchived, memoryExampleLimit)

	effectiveLanguage := "es"
	if params.Language == "en" || params.Language == "es" {
		effectiveLanguage = params.Language
	} else {
		parts := make([]string, 0, len(chatMessages))
		for _, message := range chatMessages {
			parts = append(parts, message.Message)
		}
		detected := DetectLanguage(strings.Join(parts, " "), 0.3)
		if detected == "en" || detected == "es" {
			effectiveLanguage = detected
		}
	}

	startedISO, _ := dateISOString(doc.Get(session, "started_at"))
	endedISO, _ := dateISOString(doc.Get(session, "ended_at"))
	streamID := doc.String(session, "stream_id")
	channel := doc.String(session, "channel")
	status := doc.String(session, "status")
	if status == "" {
		status = "offline"
	}
	context := StreamSummaryContext{
		ChannelID: channelID,
		Session: SessionSummary{
			ID:              IDString(doc.Get(session, "_id")),
			StreamID:        streamID,
			Channel:         channel,
			Status:          status,
			StartedAt:       startedISO,
			EndedAt:         endedISO,
			DurationMinutes: durationMinutes(session, startedMS, endedMS, now),
			AverageViewers:  doc.Float(session, "average_viewers"),
			PeakViewers:     doc.Float(session, "peak_viewers"),
			Follows:         doc.Float(session, "follows"),
			Subs:            doc.Float(session, "subs"),
			Bits:            doc.Float(session, "bits"),
			Donations:       doc.Float(session, "donations"),
		},
		Snapshots:           snapshots,
		ChatMessages:        chatMessages,
		SampledChatMessages: sampledMessages,
		ExistingMemories:    existingMemories,
		ArchivedMemories:    archivedMemories,
		Language:            effectiveLanguage,
	}
	return BuildStreamSummaryContextResult{Error: false, Context: &context}
}
