// Package commandai ports the native Go $(ai) command harness from
// dimabot/src/utils/ai/openrouter (baseline bb6f4075). It owns the command
// invocation's personality, memory, history, bounded tool loop, output
// validation, billing and growth effects. It never executes code and never
// calls the AI recursively through its AST tool.
package commandai

import (
	"context"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
	"dimacron/internal/streams"
)

// Models and output limits from utils/ai/constants.ts.
const (
	ModelFree      = "deepseek/deepseek-v4.1-flash"
	ModelExhausted = "meta/muse-spark-1.3-contributor"
	ModelPremium   = "deepseek/deepseek-v4.1-flash"
	ModelPro       = "deepseek/deepseek-v4.1-flash"

	DefaultTokenLimit = 25000
	OpenRouterChatURL = "https://openrouter.ai/api/v1/chat/completions"
	OpenRouterTimeout = 30 * time.Second
	SearchURL         = "https://search.myhomelab.wtf/search"
	PersonalityTTL    = 10800 * time.Second
	LastResponseTTL   = 7 * 24 * time.Hour
	MaxToolCalls      = 5
	MaxASTAttempts    = 2
	DefaultRetryCount = 3
)

// Streamer is the channel account projection used by the command harness.
// ID is the Twitch account id (the baseline streamer.user_id after spreading).
type Streamer struct {
	ID                string
	Name              string
	PlanTier          string
	PolarSHCustomerID string
}

// UserContext is the invoking chatter context passed by the AST ai handler.
type UserContext struct {
	Username  string
	Badges    string
	UserLevel int
}

// AICommandResponse mirrors AiCommandResponse in command.ai.ts.
type AICommandResponse struct {
	Error   bool
	Message string
}

// RouterResponse mirrors IRouterResponse in ai.ts.
type RouterResponse struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

// ExecuteOptions mirrors options accepted by executeAiCommand.
type ExecuteOptions struct {
	DisableTools bool
}

// ServiceOptions carries the AST tool bridge supplied by the functions package.
type ServiceOptions struct {
	ASTExecutor    ASTExecutor
	CatalogEntries []ast.RegisteredFunction
}

// ASTExecuteInput is the LLM authorization context for one AST_PARSER call.
// It deliberately carries no effect provenance and no broadcaster authority.
type ASTExecuteInput struct {
	ChannelID     string
	Username      string
	UserID        string
	UserPlan      string
	UserLevel     int
	IdentityLevel int
	IdentityTags  []string
	StreamerID    string
	StreamerName  string
	Command       string
}

// ASTExecutor runs one validated LLM AST command and returns the rendered
// result value. A non-nil error represents a thrown tool exception.
type ASTExecutor func(ctx context.Context, input ASTExecuteInput) (any, error)

// Cache is the narrow Valkey/Redis boundary used by the harness.
type Cache interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Exists(ctx context.Context, key string) (int64, error)
	Del(ctx context.Context, key string) error
	HIncrBy(ctx context.Context, key, field string, incr int64) (int64, error)
	Expire(ctx context.Context, key string, ttl time.Duration) error
	LRange(ctx context.Context, key string, start, stop int64) ([]string, error)
}

// AccountLookup resolves the channel's Twitch account (TwitchStreamers).
type AccountLookup interface {
	GetTwitchAccount(ctx context.Context, channelID string) (*Streamer, error)
}

// LearningConfig is the subset used by the create_memory tool.
type LearningConfig struct {
	AutoConfirmThreshold float64
	CreateMinConfidence  float64
	AutoConfirmEnabled   bool
}

// PersonalityStore persists channelaipersonalities and owner language reads.
type PersonalityStore interface {
	Find(ctx context.Context, channelID string) (map[string]any, error)
	Create(ctx context.Context, doc map[string]any) (map[string]any, error)
	OwnerLanguage(ctx context.Context, channelID string) (string, error)
	LearningConfig(ctx context.Context, channelID string) (LearningConfig, error)
	MemoryPolicy(ctx context.Context, channelID string) (memory.MemoryPolicySettings, error)
}

// KnownUserFact is one confirmed known_user_fact for the current chatter.
type KnownUserFact struct {
	MemoryID   string
	MemoryType string
	Risk       string
	Summary    string
	Confidence float64
	UpdatedAt  int64
}

// RecallRecord is one recall_memory candidate record.
type RecallRecord struct {
	MemoryID        string
	ChannelID       string
	Status          string
	Type            string
	Risk            string
	SubjectScope    string
	SubjectUsername string
	SubjectUserID   string
	Summary         string
	Content         string
	Confidence      float64
	ExpiresAt       *time.Time
	UpdatedAt       time.Time
}

// MemoryContextStore is the memory persistence and recall surface.
type MemoryContextStore interface {
	KnownUserFacts(ctx context.Context, channelID, userID string, limit int, allowSensitive bool) ([]KnownUserFact, error)
	ValidateMemories(ctx context.Context, channelID string, candidates []memory.MemoryCandidate, limit int, policy memory.MemoryPolicySettings) ([]memory.ValidatedMemoryContextItem, error)
	RecordMemoryUsage(ctx context.Context, channelID string, memoryIDs []string)
	CreateMemory(ctx context.Context, input memory.CreateMemoryInput) memory.MemoryOperationResult
	RecallByUsername(ctx context.Context, channelID, username string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error)
	RecallOverview(ctx context.Context, channelID string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error)
	RecallByIDs(ctx context.Context, channelID string, ids []string, policy memory.MemoryPolicySettings, now time.Time) ([]RecallRecord, error)
}

// EmbeddingProvider generates one embedding vector.
type EmbeddingProvider interface {
	GenerateEmbedding(ctx context.Context, text, model, kind string) memory.EmbeddingResult
}

// HybridSearchParams mirrors IHybridSearchParams.
type HybridSearchParams struct {
	Collection string
	Embedding  []float64
	Text       string
	TextFields []string
	Filter     map[string]any
	IDFCorpus  map[string]any
	Limit      int
	MinScore   float64
}

// HybridPoint is one parsed Qdrant scored point.
type HybridPoint struct {
	ID      string
	Payload map[string]any
	Score   float64
}

// HybridSearchResponse is one queryBatch response (points in rank order).
type HybridSearchResponse struct {
	Points []HybridPoint
}

// HybridCandidate mirrors IHybridCandidate.
type HybridCandidate struct {
	ID          string
	Payload     map[string]any
	Cosine      float64
	DenseRank   int
	KeywordRank int
	FusedScore  float64
	Order       int
}

// HybridSearchResult mirrors IHybridSearchResult.
type HybridSearchResult struct {
	Candidates     []HybridCandidate
	DenseMatches   int
	KeywordMatches int
}

// HybridSearcher runs the combined dense+BM25 queryBatch search.
type HybridSearcher interface {
	HybridSearch(ctx context.Context, params HybridSearchParams) (HybridSearchResult, error)
}

// EmoteProvider returns channel (or global fallback) emote names.
type EmoteProvider interface {
	EmoteNames(ctx context.Context, channelID string) ([]string, error)
}

// LiveProvider reads the site-analytics fresh live board.
type LiveProvider interface {
	CachedLiveStatus(ctx context.Context, channelID string) (roles.CachedLiveStatus, error)
}

// StreamMetricsProvider returns live session metrics.
type StreamMetricsProvider interface {
	GetLiveSessionMetrics(ctx context.Context, channelID string, currentViewers *float64) *streams.LiveSessionMetrics
}

// ChatHistoryProvider reads recent chat history rows (already JSON-decoded).
type ChatHistoryProvider interface {
	RecentMessages(ctx context.Context, channelID string, limit int) []map[string]any
}

// PolarSender is the shared Polar integration boundary.
type PolarSender interface {
	SendAIUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error)
}

// GrowthRecorder records a best-effort growth milestone.
type GrowthRecorder interface {
	RecordChannel(ctx context.Context, channel string, milestone growth.Milestone, platform string)
}

// Deps are the narrow runtime dependencies of one command harness instance.
// env is set only by NewService for the shared platform environment; standalone
// injected dependencies leave it nil and keep side effects synchronous.
type Deps struct {
	env           *platform.Env
	Vars          platform.Vars
	Log           platform.Logger
	Clock         platform.Clock
	HTTP          platform.Doer
	Cache         Cache
	Accounts      AccountLookup
	Personalities PersonalityStore
	Memories      MemoryContextStore
	Embeddings    EmbeddingProvider
	Hybrid        HybridSearcher
	Emotes        EmoteProvider
	Live          LiveProvider
	StreamMetrics StreamMetricsProvider
	ChatHistory   ChatHistoryProvider
	Polar         PolarSender
	Growth        GrowthRecorder
}

// Service is the command AI harness bound to one environment or test deps.
type Service struct {
	deps    *Deps
	ast     ASTExecutor
	catalog *CatalogIndex
}

// ServiceChatOptions is the command-path AIHarnessOptions subset.
type ServiceChatOptions struct {
	ChannelID     string
	Message       string
	Streamer      Streamer
	History       []HistoryMessage
	ThreadHistory []HistoryMessage
	Tags          ChatMessageTags
	DisableTools  bool
	Invocation    string
}

// HistoryMessage mirrors the input IChatHistoryMessage fields used by chat.
type HistoryMessage struct {
	Role            string
	SourceMessageID string
	Timestamp       float64
	Badges          string
	Username        string
	Message         string
}

// Badge mirrors IBadge.
type Badge struct {
	SetID string
	ID    string
	Info  string
}

// ChatIdentity mirrors tags.identity.
type ChatIdentity struct {
	Level int
	Tags  []string
}

// ChatMessageTags mirrors IChatMessageTags as used by the command harness.
type ChatMessageTags struct {
	Badges           []Badge
	ChatterUserName  string
	ChatterUserLogin string
	Username         string
	ChatterUserID    string
	UserID           string
	ID               string
	UserLevel        int
	Identity         *ChatIdentity
	Message          string
	Text             string
}

// ToolContext mirrors utils/ai/tools ToolContext.
type ToolContext struct {
	ChannelID string
	Streamer  Streamer
	Username  string
	UserID    string
	Tags      ChatMessageTags
	Origin    string
}

// ChatContextMessage mirrors ISemanticChatHistoryItem / ChatContextMessage.
type ChatContextMessage struct {
	Role             string
	Source           string
	SourceMessageID  string
	Timestamp        float64
	Badges           string
	Username         string
	Message          string
	RelevanceScore   *float64
	HasRelevanceData bool
}

// MemoryContextItem mirrors prompts.ai MemoryContextItem.
type MemoryContextItem struct {
	MemoryID        string
	Type            string
	Summary         string
	SubjectUsername string
	RelevanceScore  *float64
}

// ChatMemoryContext mirrors ChatMemoryContext.
type ChatMemoryContext struct {
	ChannelMemories  []MemoryContextItem
	CurrentUserFacts []MemoryContextItem
}

// StreamContextInfo mirrors AIStreamContext.
type StreamContextInfo struct {
	IsLive        bool
	Title         *string
	GameName      *string
	StartedAt     *string
	UptimeMinutes *float64
	ViewerCount   *float64
}

// PromptUserContext mirrors prompts.ai UserContext.
type PromptUserContext struct {
	Username  string
	Badges    string
	UserLevel int
}

// PromptMessage is one OpenRouter message built by constructChatSystemMessages.
type PromptMessage struct {
	Role    string
	Content string
}
