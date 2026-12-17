# Stream analytics, timeline and dashboard activity

Owner: analytics. Packages `internal/activity`, `internal/analytics`, jobs
`internal/jobs/{streamactivity,dashboardactivity,streamanalytics}` and
`internal/jobs/domainevents/wiring_analytics.go`. Behavior source: dimabot at
bb6f4075 (`stream_analytics.ts`, `stream_timeline.ts`, `stream_activity.ts`,
`dashboard_activity.ts`, `dashboard_insights.ts`,
`stream_session_event_projection.ts`, `stream_analytics_events.ts` and the three
workers). Other packages must not write these collections directly; call the
exported functions below.

## Exported API

```go
// dimacron/internal/analytics (domain consumers, bound in wiring_analytics.go)
func Timeline(ctx, env *core.Env, event domain.Event) error  // stream-timeline-v1
func Analytics(ctx, env *core.Env, event domain.Event) error // stream-analytics-v1
func New(env *core.Env) *Service                // shared deps, no I/O
func NewWith(env *core.Env, deps Deps) *Service // Deps{Twitch, Growth, Summary, Clip, Publish}
func (s *Service) ApplyTimelineEvent(ctx, domain.Event) error
func (s *Service) ApplyStreamAnalyticsEvent(ctx, domain.Event) error
func (s *Service) RecordTimelineMoment(ctx, MomentInput) error
func (s *Service) RecordStreamOnline(ctx, OnlineInput) (bool, error)
func (s *Service) RecordStreamOffline(ctx, OfflineInput) error
func (s *Service) IncrementSessionMetric(ctx, MetricInput) (MetricResult, error)
func (s *Service) RecordStreamBits / RecordStreamSub / RecordStreamFollow(...)
func (s *Service) RecordSubscriptionLedgerStart(ctx, LedgerStart) error
func (s *Service) RecordSubscriptionLedgerEnd(ctx, LedgerEnd) error
func (s *Service) CollectLiveViewerSnapshots(ctx)     // logs, never fails, like TS
func (s *Service) ReconcileLiveSessionsOnStartup(ctx)
func (s *Service) LoadAccounts(ctx) error; func (s *Service) Close(ctx) error // growth drain

// dimacron/internal/activity
func CaptureStreamActivity(ctx, env, CaptureInput) error
func FindSessionAt(ctx, db, channelID string, at time.Time, maxTime time.Duration) (*SessionRef, error)
func ProjectStreamActivityBatch(ctx, env, limit int) (int, error)       // projector-v1
func StreamActivityHealth(ctx, env, now time.Time) (core.Health, error)
func QueueDashboardActivity(ctx, env, channelID string) error
func ProjectDashboardActivityBatch(ctx, env, limit int) (int, error)    // dashboard-daily-v1
func RefreshDashboardActivityOnce(ctx, env, catalogs CatalogFunc) (bool, error)
func DashboardActivityReady(ctx, env, now time.Time) (bool, error)
func QueueDashboardInsights(ctx, env, channelID string) error
func RefreshDashboardInsightsOnce(ctx, env) (bool, error)
func DashboardInsightsReady(ctx, env, now time.Time) (bool, error)
func EmoteCatalogs(env, Helix) CatalogFunc   // getChannelEmoteCatalog
func AppHelix(*twitch.Client) Helix          // getTwitchAppHeader + getTwitchHelixUrl
func NewLease(ctx, env, every, renew) *Lease // leaseHeartbeat: Lost(), Stop()
// JS parity helpers: Num, Float, JSNumber, EnvNumber, JSMax, JSRound, Truthy,
// JSString, NumberString, Bounded, ISO, Millis, ParseDate, Hash, UUID,
// DuplicateKey, LocaleCompare; activity/fakes holds offline test doubles.

// jobs: streamactivity.Spec/Run, dashboardactivity.Spec(env, catalogs)/Run,
// streamanalytics.Resolve/DryRunJSON/Run/RunWith(ctx, env, Deps)
```

## Shared APIs this owner consumes

Only `internal/analytics/deps.go`, `internal/activity/twitch.go` and the job
`Run` functions name shared packages.

- `core.Run`, `core.IdleBackoff` (stream-activity, dashboard-activity).
  stream-analytics keeps its own Valkey lock loop like the source.
- `growth.New(env)`: `RecordStreamEnded`, `RecordStreamConfirmed`,
  `RecordOnlineObserved`, `Close`.
- `twitch.New(env)`: `AppCredential(ctx).Header()`, `Request{Path,
  RawQuery}.URL(twitch.HelixBaseURL)`, `SyncAccountsFromDB` and `StreamerIDs`
  (both log their own failures; callers do not log again).
- `queue.FromEnv(env, caller)`: `EnqueueStreamMemorySummary` and
  `EnqueueClipRecommendation` (durable path). This owner supplies the inputs
  (reason, requestedBy, `notBeforeUnix` +120 s / +300 s, `twitch-latest:<id>`).
- `operations.RecoverReconciliations` (below).

Implemented here because only these jobs use them in cron: the channel emote
catalog (`twitch:<id>:emote-catalog:v1`), the cached live board read
(`site:analytics:live:channels`) and the `widget-feed` `session.refresh`
publish (2 s cap).

## Reconciliation contract for `internal/operations`

stream-analytics calls, once per snapshot tick, after the Valkey worker lock is
refreshed and before snapshot sampling:

```go
// dimacron/internal/operations
func RecoverReconciliations(ctx context.Context, env *core.Env) error
```

- Parity with `recoverStreamOperationsReconciliations`: at most 10 rows per call
  from `streamoperationsreconciliations` (pending, due, unleased), 300 s lease
  token, `nextAttemptAt` +60 s on failure, conditional acknowledgement on
  `revision` + token + unexpired lease, always unset the lease.
- It is bounded, honors ctx, never closes env providers or growth, never logs
  secrets. A returned error is logged by stream-analytics as
  `Stream analytics authorization reconciliation failed`
  (`worker=stream_analytics`, `operation=authorization_reconciliation`) and the
  tick continues; it never fails the tick or the lock.
- stream-operations-v1 and stream-analytics-v1 consume `stream.started` and
  `stream.ended` independently. Neither reads the other's receipts; operations
  must not write `streamsessions`, analytics never writes
  `stream_operations_receipts` or reconciliation rows.

## Collections and keys (Mongoose names)

`streamsessions`, `streamviewersnapshots`, `stream_subscription_ledgers`,
`stream_markers`, `stream_activities`, `stream_activity_aggregates`,
`stream_activity_states` (`projector-v1`, `dashboard-daily-v1`),
`dashboard_activity_dailies`, `dashboard_activity_summaries`,
`dashboard_insights`, `domain_events` (read), `eventsubs` (read), `users`
(read), `cliprecommendationconfigs` (read). Valkey: stream-analytics lock
(`worker:stream-analytics:lock`), live board, emote catalogs, `widget-feed`.

Numbers are written like js-bson: int32 for safe integers in int32 range, else
double. Mongoose defaults, `created_at`/`updated_at` and `__v` are written
explicitly where Mongoose would add them. Bounded labels are cut by Unicode code
points on valid UTF-8 (never UTF-16 units).

## Deviations from TypeScript

- Helix `/streams` calls get a 30 s deadline (TS had none); the emote catalog
  keeps its 3 s timeout.
- The `widget-feed` `session.refresh` publish runs inline with a 2 s cap instead
  of fire-and-forget, so the consumer's context bounds it.
- On a stop signal, an in-flight stream-analytics tick gets 20 s to finish; any
  exit path drains growth once.
- `repairSessionID` (admin-only path) is not ported.
- Queue `data` field order follows the shared producers, which match TS.
