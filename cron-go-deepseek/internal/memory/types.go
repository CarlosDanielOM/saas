// Package memory holds the native Go port of the stream memory workflow and
// the channel memory helpers it depends on (dimabot/src/utils/ai/memory/*).
// Strings are native UTF-8; bounds count Go runes, never UTF-16 code units.
package memory

import "time"

const (
	// StreamMemory queue and job names match stream_memory_queue.ts exactly.
	StreamMemoryQueueKey       = "cron:stream-memory:queue"
	StreamMemoryDeadLetterKey  = "cron:stream-memory:dead-letter"
	StreamMemorySummaryJob     = "stream-memory-summary"
	StreamMemoryWeeklyJob      = "memory-maintenance-weekly"
	StreamMemoryMonthlyJob     = "memory-maintenance-monthly"
	StreamMemoryDedupePrefix   = "cron:jobs:dedupe"
	StreamMemorySummaryDedupe  = 12 * 60 * 60
	StreamMemoryWeeklyDedupe   = 7 * 24 * 60 * 60
	StreamMemoryMonthlyDedupe  = 31 * 24 * 60 * 60
	DefaultExistingMemoryLimit = 120
	MinExistingMemoryLimit     = 25
	DefaultSummaryMaxActions   = 24
	MinSummaryMaxActions       = 5
	MemoryExampleLimitFree     = 3
	MemoryExampleLimitPremium  = 5
	MemoryExampleLimitPro      = 7
	ChatMessageLimitFree       = 90
	ChatMessageLimitPremium    = 180
	ChatMessageLimitPro        = 720
	ChatWindowLimitFree        = 250
	ChatWindowLimitPremium     = 500
	ChatWindowLimitPro         = 1000
	ChatWindowMaxFetchLimit    = 1440
	ChatWindowMaxSlices        = 12
	QdrantChatLogsCollection   = "twitch_chat_logs"
	QdrantMemoriesCollection   = "twitch_channel_memories"
	LFM2DefaultURL             = "http://lfm2.5-embeddings:8080/v1/embeddings"
	LFM2DefaultTimeoutMS       = 10000
	LFM2DefaultRetries         = 2
	OpenRouterChatURL          = "https://openrouter.ai/api/v1/chat/completions"
	OpenRouterTimeout          = 60 * time.Second
	OpenRouterRetries          = 3
	DefaultResendBaseURL       = "https://api.resend.com"
	DefaultResendUserAgent     = "resend-node:6.18.1"
	DefaultDashboardURL        = "https://domdimabot.com"
	StreamSummaryEmailFrom     = "DomDimaBot <summaries@notifications.domdimabot.com>"
	BackgroundModelFree        = "meta/muse-spark-1.2-contributor"
	BackgroundModelPremium     = "deepseek/deepseek-v4.1-flash"
	BackgroundModelPro         = "deepseek/deepseek-v4.1-flash"
	BackgroundModelFallback    = "deepseek/deepseek-v4.1-flash"
	BackgroundSummaryMaxTokens = 50000
	ProSummaryMaxTokens        = 256000
	ProSummaryModelID          = "deepseek/deepseek-v4-pro"
	FlashSummaryModelID        = "deepseek/deepseek-v4.1-flash"
	BotMetricsDefaultPrefix    = "metrics:bot"
	SemanticMetricsTTLSeconds  = 24 * 60 * 60
	MemoryStatusConfirmed      = "confirmed"
	MemoryStatusPendingReview  = "pending_review"
	MemoryStatusArchived       = "archived"
	MemoryStatusCandidate      = "candidate"
	MemoryStatusRejected       = "rejected"
	MemoryTypeChannelLore      = "channel_lore"
	MemoryTypeRunningJoke      = "running_joke"
	MemoryTypeKnownUserFact    = "known_user_fact"
	MemoryTypePreference       = "preference"
	MemoryTypeBoundary         = "boundary"
	MemoryRiskLow              = "low"
	MemoryRiskMedium           = "medium"
	MemoryRiskHigh             = "high"
	MemorySourceChat           = "chat"
	MemorySourceMod            = "mod"
	MemorySourceStreamer       = "streamer"
	MemorySourceSystem         = "system"
	MemorySourceOAuthDesktop   = "oauth_desktop"
	MemoryActionNoop           = "noop"
	MemoryActionCreate         = "create"
	MemoryActionEdit           = "edit"
	MemoryActionArchive        = "archive"
	MemoryActionDelete         = "delete"
	ActionResultApplied        = "applied"
	ActionResultSkipped        = "skipped"
	ActionResultFailed         = "failed"
)

// Collection names match Mongoose's lowercase pluralized model names.
const (
	CollectionUsers                  = "users"
	CollectionChannelAIPersonality   = "channelaipersonalities"
	CollectionChannelAIMemory        = "channelaimemories"
	CollectionChannelStreamSummaries = "channelstreamsummaries"
	CollectionStreamSessions         = "streamsessions"
	CollectionStreamViewerSnapshots  = "streamviewersnapshots"
)

// StreamerAccount is the cached Twitch account projection read by summaries.
type StreamerAccount struct {
	ID                string
	Name              string
	Email             string
	PlanTier          string
	PolarSHCustomerID string
}

// MemoryAction is one validated stream summary memory action.
type MemoryAction struct {
	Action         string   `json:"action" bson:"action"`
	Type           string   `json:"type" bson:"type"`
	TargetMemoryID string   `json:"targetMemoryId" bson:"targetMemoryId"`
	Summary        string   `json:"summary" bson:"summary"`
	Content        string   `json:"content" bson:"content"`
	Confidence     float64  `json:"confidence" bson:"confidence"`
	Risk           string   `json:"risk" bson:"risk"`
	Reason         string   `json:"reason" bson:"reason"`
	Evidence       []string `json:"evidence" bson:"evidence"`
}

// ActionResult is the per-action outcome recorded on the summary document.
type ActionResult struct {
	Action         string `json:"action" bson:"action"`
	TargetMemoryID string `json:"targetMemoryId" bson:"targetMemoryId"`
	Status         string `json:"status" bson:"status"`
	Reason         string `json:"reason,omitempty" bson:"reason"`
	Error          string `json:"error,omitempty" bson:"error"`
}

// ActionTotals is the summary document action count block.
type ActionTotals struct {
	Proposed int `json:"proposed" bson:"proposed"`
	Applied  int `json:"applied" bson:"applied"`
	Skipped  int `json:"skipped" bson:"skipped"`
	Failed   int `json:"failed" bson:"failed"`
}

// SummaryText is the model-produced summary block.
type SummaryText struct {
	Headline   string   `json:"headline"`
	Recap      string   `json:"recap"`
	Highlights []string `json:"highlights"`
}

// SummaryOutput is the validated and sanitized decider output.
type SummaryOutput struct {
	Summary SummaryText    `json:"summary"`
	Actions []MemoryAction `json:"actions"`
}

// SessionSummary is the stream session portion sent to the LLM.
type SessionSummary struct {
	ID              string  `json:"id"`
	StreamID        string  `json:"streamID"`
	Channel         string  `json:"channel"`
	Status          string  `json:"status"`
	StartedAt       string  `json:"startedAt"`
	EndedAt         string  `json:"endedAt"`
	DurationMinutes float64 `json:"durationMinutes"`
	AverageViewers  float64 `json:"averageViewers"`
	PeakViewers     float64 `json:"peakViewers"`
	Follows         float64 `json:"follows"`
	Subs            float64 `json:"subs"`
	Bits            float64 `json:"bits"`
	Donations       float64 `json:"donations"`
}

// SnapshotSummary is one viewer snapshot sent to the LLM.
type SnapshotSummary struct {
	CapturedAt string  `json:"capturedAt"`
	Viewers    float64 `json:"viewers"`
	Title      string  `json:"title"`
	GameName   string  `json:"gameName"`
}

// ChatMessageItem is one Qdrant chat log point.
type ChatMessageItem struct {
	ChannelID string `json:"channel_id"`
	Username  string `json:"username"`
	UserID    string `json:"user_id"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
	Language  string `json:"language,omitempty"`
}

// SampledChatMessage is one sampled chat message sent to the LLM.
type SampledChatMessage struct {
	Username  string `json:"username"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

// ExistingMemorySummary is one confirmed or archived memory example.
type ExistingMemorySummary struct {
	MemoryID   string  `json:"memoryID"`
	Status     string  `json:"status"`
	Type       string  `json:"type"`
	Confidence float64 `json:"confidence"`
	Summary    string  `json:"summary"`
	Content    string  `json:"content"`
	UseCount   float64 `json:"useCount"`
	LastUsedAt *string `json:"lastUsedAt,omitempty"`
	UpdatedAt  *string `json:"updatedAt,omitempty"`
}

// StreamSummaryContext is the generated stream summary context.
type StreamSummaryContext struct {
	ChannelID           string                  `json:"channelID"`
	Session             SessionSummary          `json:"session"`
	Snapshots           []SnapshotSummary       `json:"snapshots"`
	ChatMessages        []ChatMessageItem       `json:"chatMessages"`
	SampledChatMessages []SampledChatMessage    `json:"sampledChatMessages"`
	ExistingMemories    []ExistingMemorySummary `json:"existingMemories"`
	ArchivedMemories    []ExistingMemorySummary `json:"archivedMemories"`
	Language            string                  `json:"language"`
}

// BuildStreamSummaryContextParams selects a closed session for summarization.
type BuildStreamSummaryContextParams struct {
	ChannelID string
	SessionID string
	StreamID  string
	PlanTier  string
	Language  string
}

// BuildStreamSummaryContextResult mirrors the TS result envelope.
type BuildStreamSummaryContextResult struct {
	Error   bool
	Message string
	Context *StreamSummaryContext
}

// DecisionResult is the decider outcome.
type DecisionResult struct {
	Error        bool
	Message      string
	Output       *SummaryOutput
	Model        string
	UsedFallback bool
}

// RunStreamMemoryWorkflowInput is one stream memory workflow invocation.
type RunStreamMemoryWorkflowInput struct {
	ChannelID    string
	SessionID    string
	StreamID     string
	Source       string
	AssertActive func() error
}

// RunStreamMemoryWorkflowResult mirrors runStreamMemoryWorkflow's result.
type RunStreamMemoryWorkflowResult struct {
	Error     bool
	Message   string
	Status    string
	SummaryID string
	Uncertain bool
}
