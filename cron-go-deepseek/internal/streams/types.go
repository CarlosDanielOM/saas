package streams

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Baseline constants from dimabot/src/utils/stream_analytics.ts.
const (
	DefaultDashboardDays    = 30
	OfflineCheckThreshold   = 2
	SnapshotOfflineWindowMs = int64(60_000)
	SnapshotRetentionDays   = 90
	LedgerEventKeyHistory   = 10_000
	RetentionCleanupMS      = int64(6 * 60 * 60 * 1000)
	DayMS                   = int64(24 * 60 * 60 * 1000)
	SnapshotRetentionMS     = int64(SnapshotRetentionDays) * DayMS
	TimelineRetentionMS     = int64(90) * DayMS
	TimelineBucketMS        = int64(5 * 60 * 1000)
	BotAccountID            = "698614112"
)

// Clock is the bounded time contract used by the service. platform.Clock
// satisfies it.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// ErrDuplicateKey marks a MongoDB duplicate-key write (code 11000).
var ErrDuplicateKey = errors.New("duplicate key")

// ErrReconciliationInvalid marks an invalid reconciliation lease request.
var ErrReconciliationInvalid = errors.New("invalid reconciliation lease")

// PrerequisiteMissingError mirrors DomainEventPrerequisiteMissingError. Its
// prerequisite string is preserved verbatim for the domain engine.
type PrerequisiteMissingError struct {
	Prerequisite string
}

func (e *PrerequisiteMissingError) Error() string {
	if e == nil {
		return "Missing prerequisite"
	}
	return "Missing prerequisite: " + e.Prerequisite
}

// Prerequisite returns the prerequisite token.
func (e *PrerequisiteMissingError) PrerequisiteValue() string {
	if e == nil {
		return ""
	}
	return e.Prerequisite
}

// IsPrerequisiteMissing reports whether err is a *PrerequisiteMissingError.
func IsPrerequisiteMissing(err error) bool {
	var target *PrerequisiteMissingError
	return errors.As(err, &target)
}

// DomainEvent is the handler-neutral envelope subset used by the stream
// analytics and stream operations domain-event ports.
type DomainEvent struct {
	ID            bson.ObjectID
	EventKey      string
	Source        string
	SourceEventID string
	Type          string
	Topic         string
	SchemaVersion int
	OwnerUserID   string
	ChannelID     string
	StreamID      string
	OccurredAt    time.Time
	JournaledAt   time.Time
	Payload       map[string]any
	Metadata      map[string]any
	ExpiresAt     time.Time
}

// OnlineEvent is the structural subset of a journaled stream.started used for
// growth stream_observed receipts.
type OnlineEvent struct {
	EventKey                 string
	Source                   string
	Type                     string
	StreamID                 string
	PayloadID                string
	JournaledAt              time.Time
	MetadataMessageTimestamp string
	StaleRetry               bool
}

// OnlineInput is recordStreamOnlineEvent input.
type OnlineInput struct {
	ChannelID    string
	Channel      string
	StreamID     string
	StartedAt    *time.Time
	EventKey     string
	ReopenClosed *bool
}

// OfflineInput is recordStreamOfflineEvent input.
type OfflineInput struct {
	ChannelID       string
	EndedAt         *time.Time
	EventKey        string
	RepairSessionID string
}

// BitsInput is recordStreamBitsEvent input.
type BitsInput struct {
	ChannelID  string
	Bits       float64
	OccurredAt *time.Time
	EventKey   string
}

// SubInput is recordStreamSubEvent input.
type SubInput struct {
	ChannelID  string
	Quantity   float64
	Tier       string
	OccurredAt *time.Time
	EventKey   string
}

// FollowInput is recordStreamFollowEvent input.
type FollowInput struct {
	ChannelID  string
	OccurredAt *time.Time
	EventKey   string
}

// DonationInput is recordStreamDonationEvent input.
type DonationInput struct {
	ChannelID string
	Amount    float64
}

// MessageInput is recordStreamMessageEvent input.
type MessageInput struct {
	ChannelID  string
	Quantity   float64
	UserID     string
	ReceivedAt *time.Time
	MessageID  string
	ActorLabel string
	Message    *ChatMessage
}

// ChatMessage mirrors the fragments subset of IChatMessage['message'].
type ChatMessage struct {
	Fragments []ChatFragment
}

// ChatFragment is one Twitch chat message fragment.
type ChatFragment struct {
	Type  string
	Text  string
	Emote *ChatEmote
}

// ChatEmote is the emote payload of a fragment.
type ChatEmote struct {
	ID string
}

// CommandInput is recordStreamCommandEvent input.
type CommandInput struct {
	ChannelID string
	Quantity  float64
}

// LedgerStartInput is recordSubscriptionLedgerStart input.
type LedgerStartInput struct {
	Platform      string
	StreamerID    string
	StreamerLogin string
	StreamerName  string
	UserID        string
	UserLogin     string
	UserName      string
	Tier          string
	IsGift        bool
	SubbedAt      *time.Time
	EventKey      string
}

// LedgerEndInput is recordSubscriptionLedgerEnd input.
type LedgerEndInput struct {
	Platform   string
	StreamerID string
	UserID     string
	EndedAt    *time.Time
	EventKey   string
}

// MetricInput is incrementSessionMetricAtEventTime input.
type MetricInput struct {
	ChannelID  string
	OccurredAt *time.Time
	EventKey   string
	Field      string
	Quantity   float64
}

// MetricOutcome mirrors 'applied' | 'already-applied' | boolean result.
type MetricOutcome string

const (
	MetricNone           MetricOutcome = ""
	MetricApplied        MetricOutcome = "applied"
	MetricAlreadyApplied MetricOutcome = "already-applied"
	MetricIgnored        MetricOutcome = "ignored"
)

// Session is the bounded stream session document shape shared by stores.
type Session struct {
	ID                       bson.ObjectID
	ChannelID                string
	Channel                  string
	StreamID                 string
	StartedAt                time.Time
	EndedAt                  *time.Time
	Status                   string
	ClosureSource            string
	HasClosureSource         bool
	ChatTrackingStartedAt    *time.Time
	PeakViewers              float64
	AverageViewers           float64
	SampleCount              float64
	SampleTotalViewers       float64
	DurationMinutes          float64
	Follows                  float64
	Subs                     float64
	Bits                     float64
	Donations                float64
	Messages                 float64
	Commands                 float64
	AppliedDomainEventKeys   []string
	OfflineSummaryEnqueuedAt *time.Time
	OfflineClipsCompletedAt  *time.Time
	LastSeenLiveAt           *time.Time
	ConsecutiveOfflineChecks float64
}

// HistoricalSessionInput is the upsert for a stream.online superseded by a newer session.
type HistoricalSessionInput struct {
	ChannelID       string
	StreamID        string
	StartedAt       time.Time
	EndedAt         time.Time
	Channel         string
	DurationMinutes float64
	EventKey        string
}

// CreateSessionInput is the live session upsert for stream.online.
type CreateSessionInput struct {
	ChannelID     string
	StreamID      string
	Channel       string
	StartedAt     time.Time
	FilterStatus  string
	FilterEndedAt *time.Time
	EventKey      string
	ReopenClosed  *bool
	Now           time.Time
}

// MessageSession is the select('_id started_at') result of the message increment.
type MessageSession struct {
	ID        bson.ObjectID
	StartedAt time.Time
}

// LiveStream is one Twitch Helix /streams entry.
type LiveStream struct {
	ID          string
	UserID      string
	UserLogin   string
	UserName    string
	Title       string
	GameName    string
	ViewerCount float64
	StartedAt   string
}

// LiveChannel is one normalized cached live board entry.
type LiveChannel struct {
	ChannelID       string
	Channel         string
	StreamID        string
	Title           string
	GameName        string
	Viewers         float64
	ProfileImageURL string
	StartedAt       string
	FetchedAt       string
	BotPlatforms    []string
	PlanTier        string
}

// ViewerSnapshot is one streamviewersnapshots row.
type ViewerSnapshot struct {
	ChannelID  string
	SessionID  bson.ObjectID
	StreamID   string
	CapturedAt time.Time
	Viewers    float64
	Title      string
	GameName   string
	Messages   float64
	Commands   float64
}

// SampleUpdate is the live-session sampling update.
type SampleUpdate struct {
	SessionID       bson.ObjectID
	SessionStreamID string
	LiveStreamID    string
	SampleCount     float64
	SampleTotal     float64
	Average         float64
	Peak            float64
	CapturedAt      time.Time
}

// LiveSessionMetrics mirrors the TS response shape.
type LiveSessionMetrics struct {
	IsLive          bool    `json:"isLive"`
	StartedAt       *string `json:"startedAt"`
	DurationMinutes float64 `json:"durationMinutes"`
	AverageViewers  float64 `json:"averageViewers"`
	PeakViewers     float64 `json:"peakViewers"`
	CurrentViewers  float64 `json:"currentViewers"`
	Follows         float64 `json:"follows"`
	Subs            float64 `json:"subs"`
	Bits            float64 `json:"bits"`
	Donations       float64 `json:"donations"`
	Messages        float64 `json:"messages"`
	Commands        float64 `json:"commands"`
}

// DashboardStreamHistoryPoint mirrors the TS dashboard history point.
type DashboardStreamHistoryPoint struct {
	Date      string  `json:"date"`
	Viewers   float64 `json:"viewers"`
	Hours     float64 `json:"hours"`
	Bits      float64 `json:"bits"`
	Donations float64 `json:"donations"`
	Follows   float64 `json:"follows"`
	Subs      float64 `json:"subs"`
}

// DashboardTrendPoint mirrors the TS dashboard trend point.
type DashboardTrendPoint struct {
	Date    string  `json:"date"`
	Viewers float64 `json:"viewers"`
	Hours   float64 `json:"hours"`
}

// DashboardKpis mirrors the TS dashboard KPI shape.
type DashboardKpis struct {
	ActiveViewers         float64 `json:"activeViewers"`
	AverageViewers        float64 `json:"averageViewers"`
	MonthlyAverageViewers float64 `json:"monthlyAverageViewers"`
	AverageHoursPerStream float64 `json:"averageHoursPerStream"`
	TotalBits             float64 `json:"totalBits"`
	TotalStreams          int     `json:"totalStreams"`
	TotalDonations        float64 `json:"totalDonations"`
	ActiveFollows         float64 `json:"activeFollows"`
	ActiveSubs            float64 `json:"activeSubs"`
	MonthlyGoalSubs       float64 `json:"monthlyGoalSubs"`
	SubsProgressPct       float64 `json:"subsProgressPct"`
}

// DashboardAnalyticsResult mirrors the TS dashboard response.
type DashboardAnalyticsResult struct {
	KPIs          DashboardKpis                 `json:"kpis"`
	Trend         []DashboardTrendPoint         `json:"trend"`
	StreamHistory []DashboardStreamHistoryPoint `json:"streamHistory"`
}

// EmoteAggregate is one normalized emote usage row.
type EmoteAggregate struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	Count float64 `json:"count"`
}

// ActivityCapture is captureStreamActivity input with a resolved or nil session.
type ActivityCapture struct {
	ChannelID  string
	EventID    string
	Kind       string
	OccurredAt *time.Time
	Session    *Session
	Actor      string
	ActorLabel string
	Key        string
	Label      string
	Value      *float64
	Outcome    string
	Emotes     []EmoteAggregate
}

// TimelineMoment is recordTimelineMoment input.
type TimelineMoment struct {
	ChannelID string
	EventID   string
	Kind      string
	At        time.Time
	Label     string
	Value     float64
}

// Ledger is a stream_subscription_ledgers document.
type Ledger struct {
	ID                bson.ObjectID
	Platform          string
	StreamerID        string
	StreamerLogin     string
	StreamerName      string
	UserID            string
	UserLogin         string
	UserName          string
	SubTierRaw        string
	SubTierNormalized string
	IsGift            bool
	Status            string
	SubbedAt          time.Time
	EndedAt           *time.Time
	LastEventAt       time.Time
	EventKey          string
	AppliedEventKeys  []string
}

// LedgerStartFields carries normalized start fields to the store update.
type LedgerStartFields struct {
	StreamerLogin     string
	StreamerName      string
	UserLogin         string
	UserName          string
	SubTierRaw        string
	SubTierNormalized string
	IsGift            bool
}

// OperationResult mirrors OperationResult in stream_operations_events.ts.
type OperationResult struct {
	Error   bool
	Message string
	Type    string
}

// StepOutcome mirrors StepOutcome in stream_operations_events.ts.
type StepOutcome struct {
	Status string    `json:"status" bson:"status"`
	Reason string    `json:"reason,omitempty" bson:"reason,omitempty"`
	At     time.Time `json:"at" bson:"at"`
}

// OperationsDependencies mirrors StreamOperationsDependencies.
type OperationsDependencies interface {
	LoadChannelTimersIntoCache(ctx context.Context, channelID string) error
	UnloadChannelTimersFromCache(ctx context.Context, channelID string) error
	GetChannelEditors(ctx context.Context, channelID string, cache bool) (OperationResult, error)
	LoadChannelAdminsIntoCache(ctx context.Context, channelID string) error
	UnVIPExpiredUser(ctx context.Context, broadcasterUserID, broadcasterUserLogin string) (*OperationResult, error)
	ResetRedemptionCost(ctx context.Context, channelID string) (OperationResult, error)
	ResetSumimetro(ctx context.Context, channelID string) error
	ClearChannelCache(ctx context.Context, channelID string) error
	ClearSpeechFiles(ctx context.Context, channelID string) error
	ClearHistory(ctx context.Context, channelID string) error
	HasNewerLifecycleEvent(ctx context.Context, event DomainEvent) (bool, error)
	GetAuthSkipReason(ctx context.Context, channelID string) (reason string, skip bool, err error)
	ReadProgress(ctx context.Context, event DomainEvent) (map[string]StepOutcome, error)
	WriteProgress(ctx context.Context, event DomainEvent, step string, outcome StepOutcome) error
	Now() time.Time
}

// ReconciliationRow is one stream_operations_reconciliations document.
type ReconciliationRow struct {
	ID            string
	Revision      int64
	LeaseToken    string
	LeaseUntil    *time.Time
	Pending       bool
	NextAttemptAt time.Time
	LastError     string
}

// OperationsReconciliationStore owns durable reauthorization reconciliation.
type OperationsReconciliationStore interface {
	EnqueueReconciliation(ctx context.Context, channelID string, now time.Time) error
	ClaimReconciliation(ctx context.Context, now time.Time, token string) (*ReconciliationRow, error)
	FailReconciliation(ctx context.Context, row ReconciliationRow, token string, failure string, nextAttemptAt, now time.Time) error
	CompleteReconciliation(ctx context.Context, row ReconciliationRow, token string, now time.Time) error
	ClearReconciliationLease(ctx context.Context, id, token string) error
}

// Store is the bounded persistence/veil boundary used by Service. Every method
// is implemented by *Backend; tests inject an in-memory fake.
type Store interface {
	HasSessionEventKey(ctx context.Context, channelID, eventKey string) (bool, error)
	GetSessionByEventKey(ctx context.Context, channelID, eventKey string) (*Session, error)
	HasSessionIDEventKey(ctx context.Context, sessionID bson.ObjectID, eventKey string) (bool, error)
	FindSessionByChannelStream(ctx context.Context, channelID, streamID string) (*Session, error)
	FindLiveSession(ctx context.Context, channelID string) (*Session, error)
	FindNewerSession(ctx context.Context, channelID, streamID string, startedAt time.Time) (*Session, error)
	AddClosedOnlineReceipt(ctx context.Context, session *Session, channel, eventKey string, recoverSnapshot bool, now time.Time) (bool, error)
	TouchLiveSession(ctx context.Context, session *Session, channel, eventKey string, now time.Time) (bool, error)
	UpsertHistoricalSession(ctx context.Context, input HistoricalSessionInput) (bool, error)
	OrphanLiveSession(ctx context.Context, session *Session, startedAt time.Time) (bool, error)
	CreateLiveSession(ctx context.Context, input CreateSessionInput) (*Session, error)
	FindOfflineActiveSession(ctx context.Context, channelID string, endedAt time.Time, repairSessionID string) (*Session, error)
	FindAmbiguousNewerSession(ctx context.Context, channelID string, excludeID bson.ObjectID, startedFrom, startedTo time.Time) (bool, error)
	FindAmbiguousOtherClosedSession(ctx context.Context, channelID string, excludeID bson.ObjectID, endedAt time.Time) (bool, error)
	MarkSessionOffline(ctx context.Context, active *Session, endedAt time.Time, eventKey string) (bool, error)
	SetOfflineStepReceipt(ctx context.Context, sessionID bson.ObjectID, eventKey, step string, at time.Time) (bool, error)
	IncrementLiveDonation(ctx context.Context, channelID string, amount float64) error
	IncrementLiveCommand(ctx context.Context, channelID string, quantity float64) error
	IncrementLiveMessage(ctx context.Context, channelID string, quantity float64) (*MessageSession, error)
	FindNewestSessionInWindow(ctx context.Context, channelID string, occurredAt time.Time) (*bson.ObjectID, error)
	IncrementSessionMetricKeyed(ctx context.Context, sessionID bson.ObjectID, channelID, field string, quantity float64, eventKey string, occurredAt time.Time) (bool, error)
	IncrementSessionMetricUnkeyed(ctx context.Context, channelID, field string, quantity float64, occurredAt time.Time) (bool, error)
	FindCompletedSessions(ctx context.Context, channelID string, since time.Time) ([]Session, error)
	FindLatestSnapshotViewers(ctx context.Context, channelID string, sessionID bson.ObjectID) (*float64, error)
	RecordTimelineParticipant(ctx context.Context, channelID string, sessionID bson.ObjectID, startedAt time.Time, userID string, at time.Time) error
	CaptureStreamActivity(ctx context.Context, input ActivityCapture) error
	RecordTimelineMoment(ctx context.Context, input TimelineMoment) error
	HasLedgerEventKey(ctx context.Context, eventKey string) (bool, error)
	FindLatestLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error)
	FindActiveLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error)
	UpdateActiveLedgerStart(ctx context.Context, active *Ledger, eventKey string, eventAt time.Time, fields LedgerStartFields) error
	EndActiveLedger(ctx context.Context, active *Ledger, eventKey string, endedAt time.Time) error
	UpdateEndedLedgerEnd(ctx context.Context, ended *Ledger, eventKey string, endedAt time.Time) error
	InsertLedger(ctx context.Context, ledger Ledger, now time.Time) error
	ReadCachedLiveBoard(ctx context.Context) ([]LiveChannel, error)
	FindLiveSessionsForChannels(ctx context.Context, channelIDs []string) ([]Session, error)
	DeleteSnapshotsBefore(ctx context.Context, cutoff time.Time) error
	FindActiveLiveSessions(ctx context.Context) ([]Session, error)
	CreateViewerSnapshot(ctx context.Context, snapshot ViewerSnapshot) error
	UpdateLiveSessionSample(ctx context.Context, input SampleUpdate) (bool, error)
	IncrementOfflineChecks(ctx context.Context, session *Session) (*Session, error)
	CloseSnapshotSession(ctx context.Context, updated *Session, now time.Time) (bool, error)
	PublishWidgetSessionRefresh(ctx context.Context, channelID string) error
	LoadTwitchAccountsIntoCache(ctx context.Context, now time.Time) error
	ListTwitchStreamerIDs(ctx context.Context) ([]string, error)
	CanonicalBitsCreatedAt(ctx context.Context, channelID string) (time.Time, bool, bool, error)
	FindClipRecommendationConfig(ctx context.Context, channelID string) (*ClipRecommendationConfig, error)
	FindUsersPlanTierByTwitchID(ctx context.Context, channelID string) (string, bool, error)
}

// Enqueuer is the durable cron queue boundary for post-stream jobs.
type Enqueuer interface {
	EnqueueStreamMemorySummary(ctx context.Context, input SummaryEnqueueInput) (QueueResult, error)
	EnqueueClipRecommendation(ctx context.Context, input ClipEnqueueInput) (QueueResult, error)
}

// ClipRecommendationConfig is the decision subset of cliprecommendationconfigs.
type ClipRecommendationConfig struct {
	AutoAnalyzeEnabled bool
}

// QueueResult is one enqueue outcome.
type QueueResult struct {
	Enqueued  bool
	Message   string
	DedupeKey string
}

// SummaryEnqueueInput is enqueueStreamMemorySummaryJob input.
type SummaryEnqueueInput struct {
	ChannelID       string
	SessionID       string
	StreamID        string
	Reason          string
	Source          string
	NotBeforeUnix   int64
	RequestedBy     string
	PropagateErrors bool
}

// ClipEnqueueInput is enqueueAutomaticClipRecommendationJob input.
type ClipEnqueueInput struct {
	ChannelID       string
	Channel         string
	SessionID       string
	StreamID        string
	DurationMinutes float64
	NotBeforeUnix   int64
	RequestedBy     string
	Source          string
	PropagateErrors bool
}

// GrowthRecorder mirrors the growth producer helpers used by stream analytics.
type GrowthRecorder interface {
	RecordStreamEnded(ctx context.Context, channelID string, session map[string]any, endedAt time.Time, platform string)
	RecordStreamObserved(ctx context.Context, channelID string, streamID any, observedAt time.Time, receipt string, platform string)
	RecordStreamConfirmed(ctx context.Context, channelID string, streamID any, capturedAt time.Time)
	RecordOnlineObserved(ctx context.Context, channelID string, event OnlineEvent)
	Close(ctx context.Context) error
}

// GrowthSessionMap maps the bounded session fields growth reads.
func (s *Session) GrowthSessionMap() map[string]any {
	if s == nil {
		return nil
	}
	return map[string]any{
		"stream_id":  s.StreamID,
		"started_at": s.StartedAt,
		"status":     s.Status,
		"ended_at":   s.EndedAt,
	}
}

// ErrorString mirrors `error instanceof Error ? error.message : String(error)`.
func ErrorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func prerequisite(format string, args ...any) error {
	return &PrerequisiteMissingError{Prerequisite: fmt.Sprintf(format, args...)}
}
