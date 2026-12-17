# internal/streams — stream analytics & stream operations shared logic

Native Go port of `dimabot/src/utils/stream_analytics.ts`,
`dimabot/src/domain_events/stream_analytics_events.ts` and
`dimabot/src/domain_events/stream_operations_events.ts`. The package owns no
process entry point; `internal/jobs/streamanalytics` owns the worker loop and
`internal/domain` owns the two domain-event handlers. `internal/streams` does
not import either of them.

## Exact signatures for domain handlers (stream_analytics_events / stream_operations_events)

```go
package streams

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

type OperationResult struct {
	Error   bool
	Message string
	Type    string
}

type StepOutcome struct {
	Status string // "completed" | "skipped" | "failed"
	Reason string
	At     time.Time
}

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

type ReconciliationRow struct {
	ID            string
	Revision      int64
	LeaseToken    string
	LeaseUntil    *time.Time
	Pending       bool
	NextAttemptAt time.Time
	LastError     string
}

type OperationsReconciliationStore interface {
	EnqueueReconciliation(ctx context.Context, channelID string, now time.Time) error
	ClaimReconciliation(ctx context.Context, now time.Time, token string) (*ReconciliationRow, error)
	FailReconciliation(ctx context.Context, row ReconciliationRow, token string, failure string, nextAttemptAt, now time.Time) error
	CompleteReconciliation(ctx context.Context, row ReconciliationRow, token string, now time.Time) error
	ClearReconciliationLease(ctx context.Context, id, token string) error
}

// stream_analytics_events.ts
func (s *Service) ApplyStreamAnalyticsDomainEvent(ctx context.Context, event DomainEvent) error
func (s *Service) ApplyTimelineDomainEvent(ctx context.Context, event DomainEvent) error
func (s *Service) ShouldSkipLegacyBitsEvent(ctx context.Context, event DomainEvent, originalEventType string) (bool, error)

// stream_operations_events.ts (pure functions, also bound on *Service)
func ApplyStreamOperationsDomainEvent(ctx context.Context, event DomainEvent, operations OperationsDependencies) error
func ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64, operations OperationsDependencies, currentStreamIsLive func(context.Context, string) (bool, error)) error
func RecoverStreamOperationsReconciliations(ctx context.Context, store OperationsReconciliationStore, operations OperationsDependencies, currentStreamIsLive func(context.Context, string) (bool, error)) error
func EnqueueStreamOperationsReconciliation(ctx context.Context, store OperationsReconciliationStore, channelID string) error

func (s *Service) ApplyStreamOperationsDomainEvent(ctx context.Context, event DomainEvent) error
func (s *Service) ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64) error
func (s *Service) RecoverStreamOperationsReconciliations(ctx context.Context) error
func (s *Service) EnqueueStreamOperationsReconciliation(ctx context.Context, channelID string) error
```

`ApplyStreamAnalyticsDomainEvent` returns `*PrerequisiteMissingError` for missing
metric sessions/stream sessions and preserves the exact prerequisite strings
(`metric-session:<channelID>:<ISO>`, `stream-session:...`,
`ambiguous-stream-session:...`). The domain handler can map it to
`domain.PrerequisiteMissingError`. `GetAuthSkipReason` returns `(reason, true, nil)`
to skip, `("", false, nil)` to run, and an error when the authoritative account
lookup failed (which must be retried).

## Service API (worker and handlers)

```go
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

type Deps struct {
	Store                   Store
	Queues                  Enqueuer
	Growth                  GrowthRecorder
	Twitch                  platform.Twitch
	Log                     platform.Logger
	Clock                   Clock
	CachedLiveBoardMaxAgeMs float64 // NaN preserves the baseline Math.max(30000, Number(...)) result
	Operations              OperationsDependencies
	Reconciliations         OperationsReconciliationStore
}

func NewService(deps Deps) *Service
func NewBackend(env *platform.Env, db *mongo.Database, cache redis.UniversalClient) *Backend
func NewGrowthRecorder(env *platform.Env) GrowthRecorder
func CachedLiveBoardMaxAgeMs(vars platform.Vars) float64
func ParseDateOrNow(value string) time.Time

// Worker tick building blocks
func (s *Service) LoadTwitchAccountsIntoCache(ctx context.Context) error
func (s *Service) ReconcileLiveSessionsOnStartup(ctx context.Context) int
func (s *Service) CollectLiveViewerSnapshots(ctx context.Context) int
func (s *Service) RunSnapshotTick(ctx context.Context, reason string) int
func (s *Service) ReconcileLiveSessionsFromCachedBoard(ctx context.Context, reason string) (recovered int, boardLiveCount int)
func (s *Service) FetchLiveStreamsByChannelIDs(ctx context.Context, channelIDs []string, checked map[string]bool) map[string]LiveStream

// Event recording / session ledger
func (s *Service) RecordStreamOnlineEvent(ctx context.Context, input OnlineInput) (bool, error)
func (s *Service) RecordStreamOfflineEvent(ctx context.Context, input OfflineInput) error
func (s *Service) RecordStreamBitsEvent(ctx context.Context, input BitsInput) error
func (s *Service) RecordStreamSubEvent(ctx context.Context, input SubInput) error
func (s *Service) RecordStreamFollowEvent(ctx context.Context, input FollowInput) error
func (s *Service) RecordStreamDonationEvent(ctx context.Context, input DonationInput) error
func (s *Service) RecordStreamMessageEvent(ctx context.Context, input MessageInput) error
func (s *Service) RecordStreamCommandEvent(ctx context.Context, input CommandInput) error
func (s *Service) RecordSubscriptionLedgerStart(ctx context.Context, input LedgerStartInput) error
func (s *Service) RecordSubscriptionLedgerEnd(ctx context.Context, input LedgerEndInput) error
func (s *Service) IncrementSessionMetricAtEventTime(ctx context.Context, input MetricInput) (MetricOutcome, error)

// Aggregates
func (s *Service) GetLiveSessionMetrics(ctx context.Context, channelID string, currentViewers *float64) *LiveSessionMetrics
func (s *Service) GetDashboardAnalytics(ctx context.Context, channelID string, days int) (DashboardAnalyticsResult, error)
```

Input/result structs are defined in `types.go`; `DomainEvent`, `OperationResult`,
`StepOutcome`, `OperationsDependencies`, `ReconciliationRow` and
`OperationsReconciliationStore` are stable for handler/wiring code.
