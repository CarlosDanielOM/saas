import { formatMs, telemetryDroppedReading } from './observability-format';

/** One aggregated metric group from GET /observability/api/overview. */
export interface WorkerOverviewGroup {
  service: string;
  kind: string;
  name: string;
  channel: string;
  count: number;
  sum?: number;
  average: number | null;
  p50: number | null;
  p95: number | null;
  p99: number | null;
  errors: number;
  max: number;
  lastAt: string;
  lastValue: number;
}

export interface WorkerRegistryEntry {
  /** Exact canonical hyphenated name from cron-go-trio/internal/registry/registry.go. */
  name: string;
  /** Exact legacy metric & runtime prefix (two entries keep hyphenated file names). */
  prefix: string;
  /** Human-readable label shown first in the UI. */
  label: string;
  /** Short plain-language role for operators. */
  role: string;
  /** Unit for reported work counts (`items` in Go, `<batchMetric>` in TS). */
  unitSingular: string;
  unitPlural: string;
  /** Legacy TS `worker.<prefix>.<batchMetric>` name when the worker uses workerMetrics. */
  batchMetric?: string;
  /** Environment toggle from registry.go when gated. */
  enabledEnv?: string;
  /** True only for workers disabled in production by default (EventSub reconciliation). */
  defaultDisabled?: boolean;
}

/**
 * Exact worker registry in launch order, mirroring cron-go-trio/internal/registry/registry.go:
 * 30 active workers + eventsub-reconciliation (disabled by default).
 */
export const WORKER_REGISTRY: readonly WorkerRegistryEntry[] = [
  { name: 'dashboard-activity', prefix: 'dashboard_activity', label: 'Dashboard activity', role: 'Projects channel activity into dashboard feeds', unitSingular: 'event', unitPlural: 'events', batchMetric: 'batch_events' },
  { name: 'raid-analytics', prefix: 'raid_analytics', label: 'Raid analytics', role: 'Refreshes raid follow totals and reciprocity', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch_channels' },
  { name: 'stream-activity', prefix: 'stream_activity', label: 'Stream activity', role: 'Projects live stream events into timelines', unitSingular: 'event', unitPlural: 'events', batchMetric: 'batch_events' },
  { name: 'goals', prefix: 'goals', label: 'Goals', role: 'Evaluates channel goal completions and actions', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch' },
  { name: 'duel', prefix: 'duel', label: 'Duels', role: 'Settles pending chat duels and timeouts', unitSingular: 'duel', unitPlural: 'duels' },
  { name: 'widgets', prefix: 'widgets', label: 'Widgets', role: 'Runs scheduled widget feed updates', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch_channels' },
  { name: 'credit-gifts', prefix: 'credit_gifts', label: 'Credit gifts', role: 'Processes durable credit gift stages and chat notices', unitSingular: 'gift', unitPlural: 'gifts', batchMetric: 'batch_items' },
  { name: 'semantic-moderation', prefix: 'semantic_moderation', label: 'Semantic moderation', role: 'Reviews flagged messages and updates moderation rules', unitSingular: 'review', unitPlural: 'reviews' },
  { name: 'roulette-actions', prefix: 'roulette-actions', label: 'Roulette actions', role: 'Executes due roulette outcomes', unitSingular: 'action', unitPlural: 'actions' },
  { name: 'roulette-completion', prefix: 'roulette_completion', label: 'Roulette completion', role: 'Closes finished roulette rounds', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch_channels' },
  { name: 'follow-defense-baseline', prefix: 'follow_defense_baseline', label: 'Follow defense baseline', role: 'Computes channel follow-rate baselines', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch_channels' },
  { name: 'raid-sessions', prefix: 'raid_sessions', label: 'Raid sessions', role: 'Tracks and closes incoming raid sessions', unitSingular: 'item', unitPlural: 'items', batchMetric: 'batch_items' },
  { name: 'follow-defense-actions', prefix: 'follow_defense_actions', label: 'Follow defense actions', role: 'Applies queued follow-bot defense actions', unitSingular: 'action', unitPlural: 'actions' },
  { name: 'follow-defense', prefix: 'follow_defense', label: 'Follow defense', role: 'Detects suspicious follow bursts', unitSingular: 'event', unitPlural: 'events' },
  { name: 'follow-ledger', prefix: 'follow_ledger', label: 'Follow ledger', role: 'Consumes follow ledger queue jobs and sweeps', unitSingular: 'job', unitPlural: 'jobs' },
  { name: 'stream-analytics', prefix: 'stream_analytics', label: 'Stream analytics', role: 'Samples viewer snapshots and reconciles live sessions', unitSingular: 'channel', unitPlural: 'channels' },
  { name: 'domain-events', prefix: 'domain_events', label: 'Domain events', role: 'Dispatches durable domain events to consumers', unitSingular: 'event', unitPlural: 'events' },
  { name: 'eventsub-reconciliation', prefix: 'eventsub_reconciliation', label: 'EventSub reconciliation', role: 'Reconciles Twitch EventSub subscriptions', unitSingular: 'channel', unitPlural: 'channels', enabledEnv: 'EVENTSUB_RECONCILIATION_ENABLED', defaultDisabled: true },
  { name: 'free-credit-reset', prefix: 'free_credit_reset', label: 'Free credit reset', role: 'Resets monthly free-tier credit allowances', unitSingular: 'account', unitPlural: 'accounts', enabledEnv: 'FREE_CREDIT_RESET_ENABLED' },
  { name: 'ai-usage-receipts', prefix: 'ai_usage_receipts', label: 'AI usage receipts', role: 'Ingests queued AI usage receipts and Polar events', unitSingular: 'receipt', unitPlural: 'receipts', batchMetric: 'batch_receipts', enabledEnv: 'AI_USAGE_RECEIPTS_ENABLED' },
  { name: 'ai-usage-backfill', prefix: 'ai_usage_backfill', label: 'AI usage backfill', role: 'Syncs channel ledgers from Polar usage history', unitSingular: 'job', unitPlural: 'jobs', enabledEnv: 'AI_USAGE_BACKFILL_ENABLED' },
  { name: 'tts-usage', prefix: 'tts_usage', label: 'TTS usage', role: 'Resolves pending OpenRouter TTS charges and posts Polar usage', unitSingular: 'line', unitPlural: 'lines', batchMetric: 'batch_lines' },
  { name: 'stream-memory', prefix: 'stream_memory', label: 'Stream memory', role: 'Summarizes and indexes stream chat memory jobs', unitSingular: 'job', unitPlural: 'jobs' },
  { name: 'temporary-roles', prefix: 'temporary_roles', label: 'Temporary roles', role: 'Expires temporary channel role grants', unitSingular: 'role', unitPlural: 'roles' },
  { name: 'timer', prefix: 'timer', label: 'Timers', role: 'Dispatches recurring channel chat timers', unitSingular: 'timer', unitPlural: 'timers' },
  { name: 'activation-reminder', prefix: 'activation-reminder', label: 'Activation reminders', role: 'Sends daily onboarding activation reminders', unitSingular: 'reminder', unitPlural: 'reminders' },
  { name: 'vod-clip-recommender', prefix: 'vod_clip_recommender', label: 'VOD clip recommender', role: 'Analyzes VODs and recommends clip candidates', unitSingular: 'job', unitPlural: 'jobs' },
  { name: 'chat-log-retention', prefix: 'chat_log_retention', label: 'Chat log retention', role: 'Prunes expired channel chat logs by plan tier', unitSingular: 'channel', unitPlural: 'channels', batchMetric: 'batch_channels', enabledEnv: 'CHAT_LOG_RETENTION_ENABLED' },
  { name: 'media-optimize', prefix: 'media_optimize', label: 'Media optimize', role: 'Transcodes and cleans up uploaded media assets', unitSingular: 'asset', unitPlural: 'assets', batchMetric: 'batch_assets', enabledEnv: 'MEDIA_OPTIMIZE_ENABLED' },
  { name: 'growth-commercial', prefix: 'growth_commercial', label: 'Growth commercial', role: 'Projects commercial growth events', unitSingular: 'event', unitPlural: 'events', batchMetric: 'batch_events', enabledEnv: 'GROWTH_COMMERCIAL_ENABLED' },
  { name: 'growth-delivery', prefix: 'growth_delivery', label: 'Growth delivery', role: 'Delivers queued growth analytics batches', unitSingular: 'event', unitPlural: 'events', batchMetric: 'batch_events', enabledEnv: 'GROWTH_DELIVERY_ENABLED' },
];

export const ACTIVE_WORKER_COUNT = WORKER_REGISTRY.filter((entry) => !entry.defaultDisabled).length;

/** Legacy TS batch metric name by worker prefix (for Overview deduplication against project_batch). */
export const WORKER_BATCH_METRICS: ReadonlyMap<string, string> = new Map(
  WORKER_REGISTRY.filter((entry): entry is WorkerRegistryEntry & { batchMetric: string } => !!entry.batchMetric)
    .map((entry) => [entry.prefix, entry.batchMetric]),
);

/** Readings older than 90 seconds relative to overview.generatedAt are marked stale. */
export const WORKER_STALE_MS = 90_000;
/** Top finite histogram bucket in dima-analytics / cron-go-trio (300,000 ms = 5 min). */
export const HISTOGRAM_OVERFLOW_MS = 300_000;

export type WorkerSource = 'go' | 'ts' | 'missing' | 'disabled';
export type WorkerSeverity = 'live' | 'warn' | 'ok' | 'muted';

export interface GaugeReading {
  value: number;
  max: number;
  count: number;
  lastAt: string;
  ageMs: number;
  stale: boolean;
  /** True when the bucket average combines multiple samples or is fractional. */
  bucketAveraged: boolean;
}

export interface TimingStats {
  metric: string;
  label: string;
  hint: string;
  count: number;
  errors: number;
  average: number | null;
  p50: number | null;
  p95: number | null;
  p99: number | null;
  max: number;
  lastAt: string;
  p50Overflow: boolean;
  p95Overflow: boolean;
  p99Overflow: boolean;
  anyOverflow: boolean;
}

export interface PendingReading {
  kind: 'exact' | 'capped' | 'boolean' | 'estimated';
  sourceMetric: string;
  reading: GaugeReading;
  /** True when `pending_min` was chosen over `pending` because it had a fresher timestamp. */
  preferredOverOther: boolean;
  otherAt: string | null;
}

export interface OldestReading {
  reading: GaugeReading | null;
  omittedStale: boolean;
  nonePending: boolean;
  omittedAt: string | null;
}

export interface WorkerRuntimeView {
  rss: number | null;
  heap: number | null;
  cpu: number | null;
  lag: number | null;
  dropped: number | null;
  lastAt: string | null;
  stale: boolean;
}

export interface WorkerTelemetryView {
  index: number;
  entry: WorkerRegistryEntry;
  source: WorkerSource;
  /** For TS fallback: distinguishes batch-metric coverage from runtime-only presence. */
  tsCoverage: 'batch' | 'runtime-only' | null;
  severity: WorkerSeverity;
  statusLabel: string;
  /** Primary operator attention score for default sorting. */
  attentionRank: number;
  hasAttention: boolean;
  hasIssue: boolean;
  hasBacklog: boolean;
  isActiveRecent: boolean;
  isStaleOrMissing: boolean;
  hasStaleGauge: boolean;
  hasMissingCoreGauges: boolean;
  /** Explicit stale/missing badge kept visible even when another status badge leads. */
  staleBadgeLabel: string | null;
  /** True when fresh TS readings overrode stale historical Go telemetry on rollback. */
  rolledBackFromGo: boolean;
  historicalGoAt: string | null;

  // Freshness & liveness (Go cron_worker)
  heartbeat: GaugeReading | null;
  active: GaugeReading | null;
  activeMs: GaugeReading | null;
  lastSuccessAgeMs: GaugeReading | null;
  stalled: GaugeReading | null;
  stalledNow: boolean;
  stalledEarlier: boolean;
  watchdogs: number;
  goRestarts: number;
  goProcessErrors: number;
  retries: number;
  probeErrors: number;

  // Queue / backlog (Go cron_worker or legacy TS health, never mixed)
  pending: PendingReading | null;
  estimatedBacklog: GaugeReading | null;
  processing: GaugeReading | null;
  oldest: OldestReading;
  /** Retained dead letters in storage (latest bucket gauge, not selected-window additions). */
  dead: GaugeReading | null;
  /** Sum of newly persisted dead-letter events in the selected range (`dead_added`); null when uninstrumented/unavailable. */
  deadAdded: number | null;
  /** Fresh gauge subset of `dead` for older (>24h) channel editor authorization failures (`domain-events.dead_auth`). */
  deadAuth: GaugeReading | null;
  hasNewDead: boolean;
  hasRetainedDead: boolean;
  hasFreshDeadAuth: boolean;

  // Timings (Go: item_ms, wait_ms, pass_ms, idle_ms; TS: project_batch only)
  itemMs: TimingStats | null;
  waitMs: TimingStats | null;
  passMs: TimingStats | null;
  idleMs: TimingStats | null;
  tsBatchMs: TimingStats | null;
  /** Primary processing timing shown in Speed column (never uses idle_ms and never mixes Go/TS). */
  primaryTiming: TimingStats | null;

  // Reported work units (Go `items` sum, or TS `<batchMetric>` sum)
  reportedUnits: number | null;
  reportedUnitPasses: number;

  // Separate error counts (never summed across items, passes, restarts, or process errors)
  itemErrors: number;
  passErrors: number;
  tsBatchErrors: number;

  // Legacy TS supervisor & health diagnostics (populated only when source === 'ts')
  tsRestarts: number;
  tsProcessErrors: number;
  tsHealthStatus: string | null;
  tsHealthFailed: boolean;

  /** Slowness sort key in ms; Infinity for histogram overflow (> 5 min). */
  slowSortScore: number;
  /** Backlog sort key. */
  backlogSortScore: number;

  /** Process runtime gauges (kept separate from worker pass/item metrics). */
  runtime: WorkerRuntimeView | null;
  /** Go metrics not reported by this worker in the selected range (honest availability). */
  missingGoMetrics: string[];
}

export interface GoFleetTotals {
  reporting: number;
  activeRecent: number;
  stale: number;
  staleGaugeWorkers: number;
  missingGaugeWorkers: number;
  missing: number;
  issueWorkers: number;
  stalledNow: number;
  stalledEarlierWorkers: number;
  watchdogs: number;
  restarts: number;
  processErrors: number;
  deadWorkers: number;
  deadTotal: number;
  deadAuthWorkers: number;
  deadAuthTotal: number;
  deadAddedReportedWorkers: number;
  deadAddedWorkers: number;
  deadAddedTotal: number;
  deadAddedMissingWithRetained: number;
  retainedOnlyDeadWorkers: number;
  staleDeadWorkers: number;
  itemErrors: number;
  passErrors: number;
  retries: number;
  probeErrors: number;
  busyPasses: number;
  idlePasses: number;
  pendingExactProbed: number;
  pendingExact: number;
  pendingCappedCount: number;
  pendingCappedSum: number;
  pendingBooleanProbed: number;
  pendingBooleanWaiting: number;
  estimatedBacklogProbed: number;
  estimatedBacklog: number;
  stalePendingWorkers: number;
  processingTotal: number;
  oldestMaxMs: number | null;
  overflowWorkers: number;
}

export interface TsFleetTotals {
  reporting: number;
  batchCovered: number;
  runtimeOnly: number;
  stale: number;
  missing: number;
  issueWorkers: number;
  rolledBackWorkers: number;
  batchPasses: number;
  batchErrors: number;
  restarts: number;
  processErrors: number;
  deadWorkers: number;
  deadTotal: number;
  staleDeadWorkers: number;
  healthFailedWorkers: number;
  probeErrors: number;
  pendingExactProbed: number;
  pendingExact: number;
  estimatedBacklogProbed: number;
  estimatedBacklog: number;
  stalePendingWorkers: number;
  oldestMaxMs: number | null;
  overflowWorkers: number;
}

export interface WorkersOverviewSummary {
  fleetMode: 'go' | 'ts' | 'mixed' | 'empty';
  referenceNow: number;
  activeWorkers: WorkerTelemetryView[];
  disabledWorkers: WorkerTelemetryView[];
  allWorkers: WorkerTelemetryView[];
  goTotals: GoFleetTotals;
  tsTotals: TsFleetTotals;
}

export interface WorkerAttentionItem {
  tone: 'live' | 'warn';
  title: string;
  text: string;
}

const RUNTIME_RE = /^(.*)\.(cpu_cores|event_loop_p99_ms|heap_bytes|rss_bytes|telemetry_dropped)$/;

const GO_METRICS_TRACKED = [
  'heartbeat', 'active', 'active_ms', 'last_success_age_ms', 'stalled', 'watchdogs',
  'pending', 'pending_min', 'pending_work', 'backlog', 'processing', 'oldest_ms',
  'dead', 'dead_added', 'retries', 'probe_errors', 'item_ms', 'wait_ms', 'pass_ms', 'idle_ms', 'items',
] as const;

const TS_PENDING_KEYS = ['backlog_channels', 'pending_channels', 'backlog', 'pending'] as const;
const TS_OLDEST_KEYS = ['oldest_due_age_ms', 'oldest_pending_age_ms', 'oldest_due_ms', 'oldest_age_ms'] as const;

export function metricSum(row: Pick<WorkerOverviewGroup, 'sum' | 'average' | 'count'> | undefined): number {
  if (!row) return 0;
  if (typeof row.sum === 'number' && Number.isFinite(row.sum)) return row.sum;
  if (typeof row.average === 'number' && Number.isFinite(row.average)) return row.average * row.count;
  return 0;
}

function parseAt(iso: string | null | undefined): number {
  if (!iso) return NaN;
  return Date.parse(iso);
}

function isValidGauge(row: WorkerOverviewGroup | undefined): row is WorkerOverviewGroup {
  return !!row && Number.isFinite(row.lastValue) && row.lastValue >= 0 && Number.isFinite(parseAt(row.lastAt));
}

function makeGauge(row: WorkerOverviewGroup, refNow: number): GaugeReading {
  const at = parseAt(row.lastAt);
  const ageMs = Math.max(0, refNow - at);
  return {
    value: row.lastValue,
    max: Number.isFinite(row.max) ? row.max : row.lastValue,
    count: row.count,
    lastAt: row.lastAt,
    ageMs,
    stale: ageMs > WORKER_STALE_MS,
    bucketAveraged: row.count > 1 || Math.abs(row.lastValue - Math.round(row.lastValue)) > 1e-6,
  };
}

function makeTiming(row: WorkerOverviewGroup, metric: string, label: string, hint: string): TimingStats {
  const hasCount = row.count > 0;
  const p50Overflow = hasCount && row.p50 === null;
  const p95Overflow = hasCount && row.p95 === null;
  const p99Overflow = hasCount && row.p99 === null;
  return {
    metric,
    label,
    hint,
    count: row.count,
    errors: row.errors,
    average: row.average,
    p50: row.p50,
    p95: row.p95,
    p99: row.p99,
    max: row.max,
    lastAt: row.lastAt,
    p50Overflow,
    p95Overflow,
    p99Overflow,
    anyOverflow: p50Overflow || p95Overflow || p99Overflow,
  };
}

function timingSortScore(t: TimingStats | null): number {
  if (!t || !t.count) return -1;
  if (t.p99Overflow || t.p95Overflow) return Number.POSITIVE_INFINITY;
  return t.p99 ?? t.p95 ?? t.max ?? t.average ?? 0;
}

function resolvePending(
  pendingRow: WorkerOverviewGroup | undefined,
  pendingMinRow: WorkerOverviewGroup | undefined,
  pendingWorkRow: WorkerOverviewGroup | undefined,
  backlogRow: WorkerOverviewGroup | undefined,
  refNow: number,
): PendingReading | null {
  const validExact = isValidGauge(pendingRow) ? pendingRow : undefined;
  const validMin = isValidGauge(pendingMinRow) ? pendingMinRow : undefined;

  if (validExact && validMin) {
    const exactAt = parseAt(validExact.lastAt);
    const minAt = parseAt(validMin.lastAt);
    // Prefer whichever is fresher; on exact timestamp tie, prefer capped lower bound.
    if (minAt >= exactAt) {
      return {
        kind: 'capped',
        sourceMetric: 'pending_min',
        reading: makeGauge(validMin, refNow),
        preferredOverOther: true,
        otherAt: validExact.lastAt,
      };
    }
    return {
      kind: 'exact',
      sourceMetric: 'pending',
      reading: makeGauge(validExact, refNow),
      preferredOverOther: true,
      otherAt: validMin.lastAt,
    };
  }
  if (validMin) {
    return { kind: 'capped', sourceMetric: 'pending_min', reading: makeGauge(validMin, refNow), preferredOverOther: false, otherAt: null };
  }
  if (validExact) {
    return { kind: 'exact', sourceMetric: 'pending', reading: makeGauge(validExact, refNow), preferredOverOther: false, otherAt: null };
  }
  if (isValidGauge(pendingWorkRow)) {
    return { kind: 'boolean', sourceMetric: 'pending_work', reading: makeGauge(pendingWorkRow, refNow), preferredOverOther: false, otherAt: null };
  }
  if (isValidGauge(backlogRow)) {
    return { kind: 'estimated', sourceMetric: 'backlog', reading: makeGauge(backlogRow, refNow), preferredOverOther: false, otherAt: null };
  }
  return null;
}

function resolveOldest(
  oldestRow: WorkerOverviewGroup | undefined,
  pending: PendingReading | null,
  estimatedBacklog: GaugeReading | null,
  refNow: number,
): OldestReading {
  // Determine if a fresh pending/backlog indicator confirms zero work waiting.
  const zeroCheck = pending && !pending.reading.stale && pending.reading.value === 0
    ? pending.reading
    : !pending && estimatedBacklog && !estimatedBacklog.stale && estimatedBacklog.value === 0
      ? estimatedBacklog
      : null;

  if (!isValidGauge(oldestRow)) {
    return { reading: null, omittedStale: false, nonePending: !!zeroCheck, omittedAt: null };
  }

  const gauge = makeGauge(oldestRow, refNow);
  if (zeroCheck) {
    const oldestAt = parseAt(oldestRow.lastAt);
    const zeroAt = parseAt(zeroCheck.lastAt);
    if (gauge.stale || oldestAt < zeroAt) {
      return { reading: null, omittedStale: true, nonePending: true, omittedAt: oldestRow.lastAt };
    }
    if (gauge.value === 0) {
      return { reading: null, omittedStale: false, nonePending: true, omittedAt: null };
    }
  }

  return { reading: gauge, omittedStale: false, nonePending: false, omittedAt: null };
}

function buildRuntimeMap(groups: readonly WorkerOverviewGroup[], refNow: number): Map<string, WorkerRuntimeView> {
  const map = new Map<string, WorkerRuntimeView>();
  for (const row of groups) {
    if (row.service !== 'cron' || row.kind !== 'runtime' || row.channel !== '') continue;
    const match = RUNTIME_RE.exec(row.name);
    if (!match) continue;
    const [, proc, metric] = match;
    if (!proc.endsWith('.worker')) continue;
    const prefix = proc.slice(0, -'.worker'.length);
    const view = map.get(prefix) ?? { rss: null, heap: null, cpu: null, lag: null, dropped: null, lastAt: null, stale: false };
    if (metric === 'rss_bytes' && Number.isFinite(row.lastValue)) view.rss = row.lastValue;
    if (metric === 'heap_bytes' && Number.isFinite(row.lastValue)) view.heap = row.lastValue;
    if (metric === 'cpu_cores' && Number.isFinite(row.lastValue)) view.cpu = row.lastValue;
    if (metric === 'event_loop_p99_ms' && Number.isFinite(row.lastValue)) view.lag = row.lastValue;
    if (metric === 'telemetry_dropped') view.dropped = telemetryDroppedReading(row);
    const at = parseAt(row.lastAt);
    if (Number.isFinite(at) && (!view.lastAt || at > parseAt(view.lastAt))) {
      view.lastAt = row.lastAt;
      view.stale = Math.max(0, refNow - at) > WORKER_STALE_MS;
    }
    map.set(prefix, view);
  }
  return map;
}

function unknownRegistryEntry(name: string): WorkerRegistryEntry {
  const clean = name.replace(/[-_]+/g, ' ');
  return {
    name,
    prefix: name.replaceAll('-', '_'),
    label: clean ? clean.charAt(0).toUpperCase() + clean.slice(1) : name,
    role: 'Unregistered Go worker reporting cron_worker telemetry',
    unitSingular: 'unit',
    unitPlural: 'units',
  };
}

function maxLastAt(rows: Iterable<WorkerOverviewGroup | undefined>): number {
  let best = NaN;
  for (const row of rows) {
    if (!row) continue;
    const at = parseAt(row.lastAt);
    if (Number.isFinite(at) && (!Number.isFinite(best) || at > best)) best = at;
  }
  return best;
}

function latestOf(rows: Array<WorkerOverviewGroup | undefined>): WorkerOverviewGroup | undefined {
  let best: WorkerOverviewGroup | undefined;
  let bestAt = -Infinity;
  for (const row of rows) {
    if (!row) continue;
    const at = parseAt(row.lastAt);
    if (Number.isFinite(at) && at >= bestAt) {
      best = row;
      bestAt = at;
    }
  }
  return best;
}

export function buildWorkersView(
  groups: readonly WorkerOverviewGroup[],
  generatedAt: string | null | undefined,
): WorkersOverviewSummary {
  const parsedGen = parseAt(generatedAt);
  const refNow = Number.isFinite(parsedGen) ? parsedGen : Date.now();

  // Partition cron system-wide rows cleanly by kind.
  const goByWorker = new Map<string, Map<string, WorkerOverviewGroup>>();
  const tsWorkerByPrefix = new Map<string, Map<string, WorkerOverviewGroup>>();
  const tsBatchByPrefix = new Map<string, WorkerOverviewGroup>();

  const knownPrefixes = new Set(WORKER_REGISTRY.map((entry) => entry.prefix));

  for (const row of groups) {
    if (row.service !== 'cron' || row.channel !== '') continue;
    if (row.kind === 'cron_worker') {
      const dot = row.name.indexOf('.');
      if (dot <= 0 || dot >= row.name.length - 1) continue;
      const workerName = row.name.slice(0, dot);
      const metric = row.name.slice(dot + 1);
      let metrics = goByWorker.get(workerName);
      if (!metrics) {
        metrics = new Map();
        goByWorker.set(workerName, metrics);
      }
      const existing = metrics.get(metric);
      if (!existing || parseAt(row.lastAt) >= parseAt(existing.lastAt)) {
        metrics.set(metric, row);
      }
    } else if (row.kind === 'worker') {
      const dot = row.name.indexOf('.');
      if (dot <= 0 || dot >= row.name.length - 1) continue;
      const prefix = row.name.slice(0, dot);
      if (!knownPrefixes.has(prefix)) continue;
      const metric = row.name.slice(dot + 1);
      let metrics = tsWorkerByPrefix.get(prefix);
      if (!metrics) {
        metrics = new Map();
        tsWorkerByPrefix.set(prefix, metrics);
      }
      const existing = metrics.get(metric);
      if (!existing || parseAt(row.lastAt) >= parseAt(existing.lastAt)) {
        metrics.set(metric, row);
      }
    } else if (row.kind === 'queue_run' && row.name.endsWith('.project_batch')) {
      const prefix = row.name.slice(0, -'.project_batch'.length);
      if (!knownPrefixes.has(prefix)) continue;
      const existing = tsBatchByPrefix.get(prefix);
      if (!existing || parseAt(row.lastAt) >= parseAt(existing.lastAt)) {
        tsBatchByPrefix.set(prefix, row);
      }
    }
  }

  const runtimeByPrefix = buildRuntimeMap(groups, refNow);

  // Start with the exact 31-worker registry; append any unexpected Go cron_worker names cleanly.
  const entries: WorkerRegistryEntry[] = [...WORKER_REGISTRY];
  const knownNames = new Set(WORKER_REGISTRY.map((e) => e.name));
  for (const name of [...goByWorker.keys()].sort()) {
    if (!knownNames.has(name)) entries.push(unknownRegistryEntry(name));
  }

  const allWorkers: WorkerTelemetryView[] = entries.map((entry, index) => {
    const goMetrics = goByWorker.get(entry.name);
    const tsWorker = tsWorkerByPrefix.get(entry.prefix);
    const tsBatch = tsBatchByPrefix.get(entry.prefix);
    const runtime = runtimeByPrefix.get(entry.prefix) ?? null;

    const hasGo = !!goMetrics && goMetrics.size > 0;
    const hasTs = (!!tsWorker && tsWorker.size > 0) || !!tsBatch || !!runtime;

    const goLatestAt = hasGo ? maxLastAt(goMetrics.values()) : NaN;
    const goFresh = Number.isFinite(goLatestAt) && Math.max(0, refNow - goLatestAt) <= WORKER_STALE_MS;

    let tsLatestAt = hasTs ? maxLastAt([...(tsWorker?.values() ?? []), tsBatch]) : NaN;
    if (runtime?.lastAt) {
      const rtAt = parseAt(runtime.lastAt);
      if (Number.isFinite(rtAt) && (!Number.isFinite(tsLatestAt) || rtAt > tsLatestAt)) tsLatestAt = rtAt;
    }
    const tsFresh = Number.isFinite(tsLatestAt) && Math.max(0, refNow - tsLatestAt) <= WORKER_STALE_MS;

    // Prefer fresh TS readings over stale historical Go telemetry on rollback.
    // Both runtimes publish compatibility rows. A final runtime flush can
    // outlive the 30s Go heartbeat by a full probe cycle plus a bucket.
    const advancedBeyondGo = tsLatestAt - goLatestAt > 45_000;
    if (hasGo && (!hasTs || goFresh || !tsFresh || !advancedBeyondGo)) {
      return buildGoWorker(entry, index, goMetrics, runtime, refNow);
    }

    if (hasTs) {
      const rolledBackFromGo = hasGo && !goFresh && tsFresh;
      const historicalGoAt = rolledBackFromGo && Number.isFinite(goLatestAt) ? new Date(goLatestAt).toISOString() : null;
      return buildTsWorker(entry, index, tsWorker ?? new Map(), tsBatch, runtime, refNow, rolledBackFromGo, historicalGoAt);
    }

    return buildEmptyWorker(entry, index);
  });

  // Promote default-disabled workers (e.g. EventSub reconciliation) into active when actually reporting.
  const activeWorkers = allWorkers.filter((w) => !w.entry.defaultDisabled || w.source === 'go' || w.source === 'ts');
  const disabledWorkers = allWorkers.filter((w) => !!w.entry.defaultDisabled && w.source === 'disabled');

  const goActive = activeWorkers.filter((w) => w.source === 'go');
  const tsActive = activeWorkers.filter((w) => w.source === 'ts');

  const fleetMode: WorkersOverviewSummary['fleetMode'] =
    goActive.length > 0 && tsActive.length > 0
      ? 'mixed'
      : goActive.length > 0
        ? 'go'
        : tsActive.length > 0
          ? 'ts'
          : 'empty';

  const goTotals = summarizeGoFleet(activeWorkers);
  const tsTotals = summarizeTsFleet(activeWorkers);

  return { fleetMode, referenceNow: refNow, activeWorkers, disabledWorkers, allWorkers, goTotals, tsTotals };
}

function buildGoWorker(
  entry: WorkerRegistryEntry,
  index: number,
  metrics: Map<string, WorkerOverviewGroup>,
  runtime: WorkerRuntimeView | null,
  refNow: number,
): WorkerTelemetryView {
  const get = (name: string) => metrics.get(name);
  const gauge = (name: string) => {
    const row = get(name);
    return isValidGauge(row) ? makeGauge(row, refNow) : null;
  };

  const heartbeat = gauge('heartbeat');
  const active = gauge('active');
  const activeMs = gauge('active_ms');
  const lastSuccessAgeMs = gauge('last_success_age_ms');
  const stalled = gauge('stalled');
  const stalledNow = !!stalled && !stalled.stale && stalled.value > 0;
  const stalledEarlier = !!stalled && !stalled.stale && stalled.value === 0 && stalled.max > 0;

  const watchdogs = Math.round(metricSum(get('watchdogs')));
  const goRestarts = Math.round(metricSum(get('restarts')) || (get('restarts')?.errors ?? 0));
  const goProcessErrors = Math.round(metricSum(get('process_errors')) || (get('process_errors')?.errors ?? 0));
  const retries = Math.round(metricSum(get('retries')));
  const probeErrors = Math.round(metricSum(get('probe_errors')) || (get('probe_errors')?.errors ?? 0));

  const backlogRow = get('backlog');
  const estimatedBacklog = isValidGauge(backlogRow) ? makeGauge(backlogRow, refNow) : null;
  const pending = resolvePending(get('pending'), get('pending_min'), get('pending_work'), backlogRow, refNow);
  const processing = gauge('processing');
  const oldest = resolveOldest(get('oldest_ms'), pending, estimatedBacklog, refNow);
  const dead = gauge('dead');
  // Two independent probes may straddle a purge or an optional query timeout.
  const authSample = gauge('dead_auth');
  const deadAuth = authSample && (!dead || dead.stale || authSample.value > dead.value ||
      parseAt(authSample.lastAt) < parseAt(dead.lastAt)) ? { ...authSample, stale: true } : authSample;
  const deadAddedRow = get('dead_added');
  const deadAddedRaw = deadAddedRow && deadAddedRow.count > 0 ? metricSum(deadAddedRow) : NaN;
  const staleZero = deadAddedRaw === 0 && refNow - parseAt(deadAddedRow?.lastAt) > WORKER_STALE_MS;
  const deadAdded = !staleZero && Number.isFinite(deadAddedRaw) && deadAddedRaw >= 0 ? Math.round(deadAddedRaw) : null;

  const itemRow = get('item_ms');
  const waitRow = get('wait_ms');
  const passRow = get('pass_ms');
  const idleRow = get('idle_ms');
  const itemsRow = get('items');

  const itemMs = itemRow && itemRow.count > 0 ? makeTiming(itemRow, 'item_ms', 'Item duration', 'Actual per-item handling duration') : null;
  const waitMs = waitRow && waitRow.count > 0 ? makeTiming(waitRow, 'wait_ms', 'Item wait delay', 'Actual per-item wait before handling') : null;
  const passMs = passRow && passRow.count > 0 ? makeTiming(passRow, 'pass_ms', 'Busy / failed pass', 'Nonempty, unknown-count, or failed passes') : null;
  const idleMs = idleRow && idleRow.count > 0 ? makeTiming(idleRow, 'idle_ms', 'Idle pass', 'Empty poll passes') : null;

  // Never treat idle poll duration as processing speed.
  const primaryTiming = itemMs ?? passMs;
  const reportedUnits = itemsRow ? Math.round(metricSum(itemsRow)) : null;
  const reportedUnitPasses = itemsRow?.count ?? 0;

  const itemErrors = itemMs?.errors ?? 0;
  const passErrors = passMs?.errors ?? 0;
  const hasNewDead = deadAdded !== null && deadAdded > 0;
  const hasRetainedDead = !!dead && !dead.stale && dead.value > 0;
  const hasFreshDeadAuth = !!deadAuth && !deadAuth.stale && deadAuth.value > 0;
  const heartbeatStale = heartbeat ? heartbeat.stale : [...metrics.values()].every((row) => Math.max(0, refNow - parseAt(row.lastAt)) > WORKER_STALE_MS);
  const hasMissingCoreGauges = !heartbeat || !active || !stalled;
  const hasStaleGauge = [
    heartbeat, active, activeMs, stalled, lastSuccessAgeMs,
    pending?.reading ?? null, estimatedBacklog, processing, oldest.reading, dead,
  ].some((g) => !!g?.stale);

  const isActiveRecent = !!active && !active.stale && active.value > 0;
  const hasBacklog =
    (!!pending && !pending.reading.stale && pending.reading.value > 0) ||
    (!!estimatedBacklog && !estimatedBacklog.stale && estimatedBacklog.value > 0) ||
    (!!processing && !processing.stale && processing.value > 0);
  const anyTimingOverflow = !!(itemMs?.anyOverflow || passMs?.anyOverflow || waitMs?.anyOverflow || idleMs?.anyOverflow);
  const hasIssue =
    stalledNow ||
    watchdogs > 0 ||
    goRestarts > 0 ||
    goProcessErrors > 0 ||
    hasNewDead ||
    itemErrors > 0 ||
    passErrors > 0 ||
    probeErrors > 0;

  let severity: WorkerSeverity = 'ok';
  let statusLabel = isActiveRecent ? 'Active' : 'Idle';
  let attentionRank = isActiveRecent ? 10 : 5;

  if (stalledNow) {
    severity = 'live';
    statusLabel = 'Stalled';
    attentionRank = 1000;
  } else if (watchdogs > 0) {
    severity = 'live';
    statusLabel = `Watchdog (${watchdogs})`;
    attentionRank = 900 + Math.min(99, watchdogs);
  } else if (goRestarts > 0 || goProcessErrors > 0) {
    severity = 'live';
    statusLabel =
      goRestarts > 0 && goProcessErrors > 0
        ? `${goRestarts} restarts · ${goProcessErrors} proc err`
        : goRestarts > 0
          ? `${goRestarts} ${goRestarts === 1 ? 'restart' : 'restarts'}`
          : `${goProcessErrors} proc ${goProcessErrors === 1 ? 'error' : 'errors'}`;
    attentionRank = 850 + Math.min(49, Math.max(goRestarts, goProcessErrors));
  } else if (hasNewDead) {
    severity = 'live';
    statusLabel = 'New dead letters';
    attentionRank = 800 + Math.min(49, deadAdded!);
  } else if (itemErrors > 0 || passErrors > 0) {
    severity = 'warn';
    statusLabel =
      itemErrors > 0 && passErrors > 0
        ? `${itemErrors} item / ${passErrors} pass err`
        : itemErrors > 0
          ? `${itemErrors} item ${itemErrors === 1 ? 'error' : 'errors'}`
          : `${passErrors} pass ${passErrors === 1 ? 'error' : 'errors'}`;
    attentionRank = 700 + Math.min(99, Math.max(itemErrors, passErrors));
  } else if (heartbeatStale) {
    severity = 'warn';
    statusLabel = 'Stale heartbeat';
    attentionRank = 600;
  } else if (probeErrors > 0) {
    severity = 'warn';
    statusLabel = 'Probe error';
    attentionRank = 550;
  } else if (anyTimingOverflow) {
    severity = 'warn';
    statusLabel = 'Slow (> 5 min)';
    attentionRank = 500;
  } else if (stalledEarlier) {
    severity = 'warn';
    statusLabel = 'Stalled earlier';
    attentionRank = 450;
  } else if (!heartbeat) {
    severity = 'warn';
    statusLabel = 'No heartbeat';
    attentionRank = 420;
  } else if (hasMissingCoreGauges) {
    severity = 'warn';
    statusLabel = 'Missing gauges';
    attentionRank = 410;
  } else if (hasStaleGauge) {
    severity = 'warn';
    statusLabel = 'Stale gauges';
    attentionRank = 400;
  } else if (hasRetainedDead || hasFreshDeadAuth) {
    severity = 'warn';
    statusLabel = 'Retained dead';
    attentionRank = 250;
  }

  const staleBadgeLabel =
    heartbeatStale && statusLabel !== 'Stale heartbeat'
      ? 'Stale heartbeat'
      : !heartbeat && statusLabel !== 'No heartbeat'
        ? 'No heartbeat'
        : hasStaleGauge && !heartbeatStale && statusLabel !== 'Stale gauges'
          ? 'Stale gauges'
          : null;

  const backlogSortScore =
    (pending && !pending.reading.stale ? pending.reading.value : 0) +
    (!pending && estimatedBacklog && !estimatedBacklog.stale ? estimatedBacklog.value : 0) +
    (processing && !processing.stale ? processing.value * 0.5 : 0) +
    (oldest.reading && !oldest.reading.stale ? oldest.reading.value / 1e7 : 0);

  const idleOverflowScore = idleMs?.p99Overflow || idleMs?.p95Overflow ? Number.POSITIVE_INFINITY : -1;
  const slowSortScore = Math.max(
    timingSortScore(itemMs),
    timingSortScore(passMs),
    timingSortScore(waitMs),
    idleOverflowScore,
  );

  const missingGoMetrics = GO_METRICS_TRACKED.filter((metric) => !metrics.has(metric));

  return {
    index,
    entry,
    source: 'go',
    tsCoverage: null,
    severity,
    statusLabel,
    attentionRank,
    hasAttention: severity === 'live' || severity === 'warn',
    hasIssue,
    hasBacklog,
    isActiveRecent,
    isStaleOrMissing: heartbeatStale || !heartbeat || hasStaleGauge,
    hasStaleGauge,
    hasMissingCoreGauges,
    staleBadgeLabel,
    rolledBackFromGo: false,
    historicalGoAt: null,
    heartbeat,
    active,
    activeMs,
    lastSuccessAgeMs,
    stalled,
    stalledNow,
    stalledEarlier,
    watchdogs,
    goRestarts,
    goProcessErrors,
    retries,
    probeErrors,
    pending,
    estimatedBacklog,
    processing,
    oldest,
    dead,
    deadAdded,
    deadAuth,
    hasNewDead,
    hasRetainedDead,
    hasFreshDeadAuth,
    itemMs,
    waitMs,
    passMs,
    idleMs,
    tsBatchMs: null,
    primaryTiming,
    reportedUnits,
    reportedUnitPasses,
    itemErrors,
    passErrors,
    tsBatchErrors: 0,
    tsRestarts: 0,
    tsProcessErrors: 0,
    tsHealthStatus: null,
    tsHealthFailed: false,
    slowSortScore,
    backlogSortScore,
    runtime,
    missingGoMetrics,
  };
}

function buildTsWorker(
  entry: WorkerRegistryEntry,
  index: number,
  tsWorker: Map<string, WorkerOverviewGroup>,
  tsBatch: WorkerOverviewGroup | undefined,
  runtime: WorkerRuntimeView | null,
  refNow: number,
  rolledBackFromGo: boolean,
  historicalGoAt: string | null,
): WorkerTelemetryView {
  const get = (name: string) => tsWorker.get(name);
  const tsBatchMs = tsBatch && tsBatch.count > 0
    ? makeTiming(tsBatch, 'project_batch', 'Batch pass (TS)', 'Combined busy, idle and failed passes in TypeScript')
    : null;

  const batchRow = entry.batchMetric ? get(entry.batchMetric) : undefined;
  const reportedUnits = batchRow ? Math.round(metricSum(batchRow)) : null;
  const reportedUnitPasses = batchRow?.count ?? 0;

  const tsBatchErrors = tsBatchMs?.errors ?? 0;
  const tsRestarts = Math.round(metricSum(get('restarts')) || (get('restarts')?.errors ?? 0));
  const tsProcessErrors = Math.round(metricSum(get('errors')) || (get('errors')?.errors ?? 0));
  const probeErrors = Math.round(metricSum(get('health_errors')) || (get('health_errors')?.errors ?? 0));

  // Legacy health gauges (only when exact worker.<prefix>.* exists; never mix with Go)
  const healthQuery = get('health_query');
  const healthGauge = isValidGauge(healthQuery) ? makeGauge(healthQuery, refNow) : null;
  const healthOk = !!healthGauge && !healthGauge.stale && healthGauge.value === 1;
  const healthFailed = !!healthGauge && healthGauge.value === 0;
  const healthStale = !!healthGauge && healthGauge.stale;

  const pendingRow = latestOf(TS_PENDING_KEYS.map((k) => get(k)));
  const pendingMinRow = get('pending_min');
  const pendingWorkRow = get('pending_work');
  const backlogLinesRow = get('backlog_lines');
  const estimatedBacklog = isValidGauge(backlogLinesRow) ? makeGauge(backlogLinesRow, refNow) : null;
  const pending = resolvePending(pendingRow, pendingMinRow, pendingWorkRow, backlogLinesRow, refNow);

  const oldestRow = latestOf(TS_OLDEST_KEYS.map((k) => get(k)));
  const oldest = resolveOldest(oldestRow, pending, estimatedBacklog, refNow);

  const lastSuccessRow = get('last_success_age_ms');
  const lastSuccessAgeMs = isValidGauge(lastSuccessRow) ? makeGauge(lastSuccessRow, refNow) : null;
  const deadRow = get('dead');
  const dead = isValidGauge(deadRow) ? makeGauge(deadRow, refNow) : null;
  const freshDead = !!dead && !dead.stale && dead.value > 0;
  const procRow = get('processing');
  const processing = isValidGauge(procRow) ? makeGauge(procRow, refNow) : null;

  const tsHealthStatus = !healthQuery
    ? null
    : healthStale
      ? 'Health check stale'
      : healthFailed
        ? 'Health check failed'
        : healthOk
          ? 'Health check ok'
          : 'Mixed health query results';

  const tsCoverage: 'batch' | 'runtime-only' = tsBatchMs || batchRow || tsWorker.size > 0 ? 'batch' : 'runtime-only';

  const latestAny = latestOf([tsBatch, ...tsWorker.values()]);
  const allStale = latestAny
    ? Math.max(0, refNow - parseAt(latestAny.lastAt)) > WORKER_STALE_MS
    : runtime ? runtime.stale : true;
  const hasStaleGauge = [
    healthGauge, pending?.reading ?? null, estimatedBacklog, processing, oldest.reading, dead, lastSuccessAgeMs,
  ].some((g) => !!g?.stale);

  const hasBacklog =
    (!!pending && !pending.reading.stale && pending.reading.value > 0) ||
    (!!estimatedBacklog && !estimatedBacklog.stale && estimatedBacklog.value > 0);
  const hasIssue =
    tsRestarts > 0 ||
    tsProcessErrors > 0 ||
    tsBatchErrors > 0 ||
    healthFailed ||
    probeErrors > 0;

  let severity: WorkerSeverity = 'muted';
  let statusLabel = tsCoverage === 'batch' ? 'TS · batch-only' : 'TS · runtime-only';
  let attentionRank = 20;

  if (tsRestarts > 0 || tsProcessErrors > 0) {
    severity = 'live';
    statusLabel =
      tsRestarts > 0 && tsProcessErrors > 0
        ? `TS · ${tsRestarts} restarts · ${tsProcessErrors} proc err`
        : tsRestarts > 0
          ? `TS · ${tsRestarts} ${tsRestarts === 1 ? 'restart' : 'restarts'}`
          : `TS · ${tsProcessErrors} proc ${tsProcessErrors === 1 ? 'error' : 'errors'}`;
    attentionRank = 850 + Math.min(49, Math.max(tsRestarts, tsProcessErrors));
  } else if (tsBatchErrors > 0) {
    severity = 'warn';
    statusLabel = `TS · ${tsBatchErrors} batch ${tsBatchErrors === 1 ? 'error' : 'errors'}`;
    attentionRank = 700 + Math.min(99, tsBatchErrors);
  } else if (healthFailed) {
    severity = 'warn';
    statusLabel = 'TS · health failed';
    attentionRank = 620;
  } else if (allStale) {
    severity = 'warn';
    statusLabel = 'TS · stale';
    attentionRank = 580;
  } else if (probeErrors > 0) {
    severity = 'warn';
    statusLabel = 'TS · probe error';
    attentionRank = 550;
  } else if (tsBatchMs?.anyOverflow) {
    severity = 'warn';
    statusLabel = 'TS · slow (> 5 min)';
    attentionRank = 500;
  } else if (hasStaleGauge) {
    severity = 'warn';
    statusLabel = 'TS · stale gauges';
    attentionRank = 400;
  } else if (freshDead) {
    severity = 'warn';
    statusLabel = 'TS · retained dead';
    attentionRank = 250;
  }

  const staleBadgeLabel =
    allStale && statusLabel !== 'TS · stale'
      ? 'Stale'
      : hasStaleGauge && !allStale && statusLabel !== 'TS · stale gauges'
        ? 'Stale gauges'
        : null;

  const backlogSortScore =
    (pending && !pending.reading.stale ? pending.reading.value : 0) +
    (!pending && estimatedBacklog && !estimatedBacklog.stale ? estimatedBacklog.value : 0);

  return {
    index,
    entry,
    source: 'ts',
    tsCoverage,
    severity,
    statusLabel,
    attentionRank,
    hasAttention: severity === 'live' || severity === 'warn',
    hasIssue,
    hasBacklog,
    isActiveRecent: false,
    isStaleOrMissing: allStale || hasStaleGauge,
    hasStaleGauge,
    hasMissingCoreGauges: false,
    staleBadgeLabel,
    rolledBackFromGo,
    historicalGoAt,
    heartbeat: null,
    active: null,
    activeMs: null,
    lastSuccessAgeMs,
    stalled: null,
    stalledNow: false,
    stalledEarlier: false,
    watchdogs: 0,
    goRestarts: 0,
    goProcessErrors: 0,
    retries: 0,
    probeErrors,
    pending,
    estimatedBacklog,
    processing,
    oldest,
    dead,
    deadAdded: null,
    deadAuth: null,
    hasNewDead: false,
    hasRetainedDead: freshDead,
    hasFreshDeadAuth: false,
    itemMs: null,
    waitMs: null,
    passMs: null,
    idleMs: null,
    tsBatchMs,
    primaryTiming: tsBatchMs,
    reportedUnits,
    reportedUnitPasses,
    itemErrors: 0,
    passErrors: 0,
    tsBatchErrors,
    tsRestarts,
    tsProcessErrors,
    tsHealthStatus,
    tsHealthFailed: healthFailed,
    slowSortScore: timingSortScore(tsBatchMs),
    backlogSortScore,
    runtime,
    missingGoMetrics: [],
  };
}

function buildEmptyWorker(entry: WorkerRegistryEntry, index: number): WorkerTelemetryView {
  const disabled = !!entry.defaultDisabled;
  return {
    index,
    entry,
    source: disabled ? 'disabled' : 'missing',
    tsCoverage: null,
    severity: 'muted',
    statusLabel: disabled ? 'Disabled by default' : 'No telemetry',
    attentionRank: disabled ? 0 : 300,
    hasAttention: !disabled,
    hasIssue: false,
    hasBacklog: false,
    isActiveRecent: false,
    isStaleOrMissing: !disabled,
    hasStaleGauge: false,
    hasMissingCoreGauges: false,
    staleBadgeLabel: null,
    rolledBackFromGo: false,
    historicalGoAt: null,
    heartbeat: null,
    active: null,
    activeMs: null,
    lastSuccessAgeMs: null,
    stalled: null,
    stalledNow: false,
    stalledEarlier: false,
    watchdogs: 0,
    goRestarts: 0,
    goProcessErrors: 0,
    retries: 0,
    probeErrors: 0,
    pending: null,
    estimatedBacklog: null,
    processing: null,
    oldest: { reading: null, omittedStale: false, nonePending: false, omittedAt: null },
    dead: null,
    deadAdded: null,
    deadAuth: null,
    hasNewDead: false,
    hasRetainedDead: false,
    hasFreshDeadAuth: false,
    itemMs: null,
    waitMs: null,
    passMs: null,
    idleMs: null,
    tsBatchMs: null,
    primaryTiming: null,
    reportedUnits: null,
    reportedUnitPasses: 0,
    itemErrors: 0,
    passErrors: 0,
    tsBatchErrors: 0,
    tsRestarts: 0,
    tsProcessErrors: 0,
    tsHealthStatus: null,
    tsHealthFailed: false,
    slowSortScore: -1,
    backlogSortScore: 0,
    runtime: null,
    missingGoMetrics: [],
  };
}

function summarizeGoFleet(activeWorkers: readonly WorkerTelemetryView[]): GoFleetTotals {
  const totals: GoFleetTotals = {
    reporting: 0, activeRecent: 0, stale: 0, staleGaugeWorkers: 0, missingGaugeWorkers: 0,
    missing: 0, issueWorkers: 0, stalledNow: 0, stalledEarlierWorkers: 0, watchdogs: 0,
    restarts: 0, processErrors: 0, deadWorkers: 0, deadTotal: 0, deadAuthWorkers: 0, deadAuthTotal: 0,
    deadAddedReportedWorkers: 0, deadAddedWorkers: 0, deadAddedTotal: 0, deadAddedMissingWithRetained: 0,
    retainedOnlyDeadWorkers: 0, staleDeadWorkers: 0, itemErrors: 0, passErrors: 0,
    retries: 0, probeErrors: 0, busyPasses: 0, idlePasses: 0,
    pendingExactProbed: 0, pendingExact: 0, pendingCappedCount: 0, pendingCappedSum: 0,
    pendingBooleanProbed: 0, pendingBooleanWaiting: 0, estimatedBacklogProbed: 0, estimatedBacklog: 0,
    stalePendingWorkers: 0, processingTotal: 0, oldestMaxMs: null, overflowWorkers: 0,
  };
  for (const w of activeWorkers) {
    if (w.source === 'missing') {
      totals.missing++;
      continue;
    }
    if (w.source !== 'go') continue;
    totals.reporting++;
    if (w.isActiveRecent) totals.activeRecent++;
    if (!w.heartbeat || w.heartbeat.stale) totals.stale++;
    if (w.hasStaleGauge) totals.staleGaugeWorkers++;
    if (w.hasMissingCoreGauges) totals.missingGaugeWorkers++;
    if (w.hasIssue) totals.issueWorkers++;
    if (w.stalledNow) totals.stalledNow++;
    if (w.stalledEarlier) totals.stalledEarlierWorkers++;
    totals.watchdogs += w.watchdogs;
    totals.restarts += w.goRestarts;
    totals.processErrors += w.goProcessErrors;
    if (w.deadAdded !== null) {
      totals.deadAddedReportedWorkers++;
      if (w.deadAdded > 0) {
        totals.deadAddedWorkers++;
        totals.deadAddedTotal += w.deadAdded;
      }
    }
    if (w.hasRetainedDead) {
      totals.deadWorkers++;
      totals.deadTotal += w.dead!.value;
      if (!w.hasNewDead) totals.retainedOnlyDeadWorkers++;
    } else if (w.dead && w.dead.stale && w.dead.value > 0) {
      totals.staleDeadWorkers++;
    }
    if (w.hasFreshDeadAuth) {
      totals.deadAuthWorkers++;
      totals.deadAuthTotal += w.deadAuth!.value;
    }
    if ((w.hasRetainedDead || w.hasFreshDeadAuth) && w.deadAdded === null) {
      totals.deadAddedMissingWithRetained++;
    }
    totals.itemErrors += w.itemErrors;
    totals.passErrors += w.passErrors;
    totals.retries += w.retries;
    totals.probeErrors += w.probeErrors;
    totals.busyPasses += w.passMs?.count ?? 0;
    totals.idlePasses += w.idleMs?.count ?? 0;
    let workerStalePending = false;
    if (w.pending) {
      if (w.pending.reading.stale) {
        workerStalePending = true;
      } else if (w.pending.kind === 'exact') {
        totals.pendingExactProbed++;
        totals.pendingExact += w.pending.reading.value;
      } else if (w.pending.kind === 'capped') {
        totals.pendingCappedCount++;
        totals.pendingCappedSum += w.pending.reading.value;
      } else if (w.pending.kind === 'boolean') {
        totals.pendingBooleanProbed++;
        if (w.pending.reading.value > 0) totals.pendingBooleanWaiting++;
      } else if (w.pending.kind === 'estimated') {
        totals.estimatedBacklogProbed++;
        totals.estimatedBacklog += w.pending.reading.value;
      }
    }
    if (w.pending?.kind !== 'estimated' && w.estimatedBacklog) {
      if (w.estimatedBacklog.stale) workerStalePending = true;
      else {
        totals.estimatedBacklogProbed++;
        totals.estimatedBacklog += w.estimatedBacklog.value;
      }
    }
    if (workerStalePending) totals.stalePendingWorkers++;
    if (w.processing && !w.processing.stale) totals.processingTotal += w.processing.value;
    if (w.oldest.reading && !w.oldest.reading.stale && w.oldest.reading.value > 0) {
      totals.oldestMaxMs = totals.oldestMaxMs === null ? w.oldest.reading.value : Math.max(totals.oldestMaxMs, w.oldest.reading.value);
    }
    if (w.itemMs?.anyOverflow || w.waitMs?.anyOverflow || w.passMs?.anyOverflow || w.idleMs?.anyOverflow) {
      totals.overflowWorkers++;
    }
  }
  return totals;
}

function summarizeTsFleet(activeWorkers: readonly WorkerTelemetryView[]): TsFleetTotals {
  const totals: TsFleetTotals = {
    reporting: 0, batchCovered: 0, runtimeOnly: 0, stale: 0, missing: 0, issueWorkers: 0,
    rolledBackWorkers: 0, batchPasses: 0, batchErrors: 0, restarts: 0, processErrors: 0,
    deadWorkers: 0, deadTotal: 0, staleDeadWorkers: 0, healthFailedWorkers: 0, probeErrors: 0,
    pendingExactProbed: 0, pendingExact: 0, estimatedBacklogProbed: 0, estimatedBacklog: 0,
    stalePendingWorkers: 0, oldestMaxMs: null, overflowWorkers: 0,
  };
  for (const w of activeWorkers) {
    if (w.source === 'missing') {
      totals.missing++;
      continue;
    }
    if (w.source !== 'ts') continue;
    totals.reporting++;
    if (w.tsCoverage === 'batch') totals.batchCovered++;
    else totals.runtimeOnly++;
    if (w.isStaleOrMissing) totals.stale++;
    if (w.hasIssue) totals.issueWorkers++;
    if (w.rolledBackFromGo) totals.rolledBackWorkers++;
    totals.batchPasses += w.tsBatchMs?.count ?? 0;
    totals.batchErrors += w.tsBatchErrors;
    totals.restarts += w.tsRestarts;
    totals.processErrors += w.tsProcessErrors;
    if (w.hasRetainedDead) {
      totals.deadWorkers++;
      totals.deadTotal += w.dead!.value;
    } else if (w.dead && w.dead.stale && w.dead.value > 0) {
      totals.staleDeadWorkers++;
    }
    if (w.tsHealthFailed) totals.healthFailedWorkers++;
    totals.probeErrors += w.probeErrors;
    let workerStalePending = false;
    if (w.pending) {
      if (w.pending.reading.stale) workerStalePending = true;
      else if (w.pending.kind === 'exact' || w.pending.kind === 'capped') {
        totals.pendingExactProbed++;
        totals.pendingExact += w.pending.reading.value;
      } else if (w.pending.kind === 'estimated') {
        totals.estimatedBacklogProbed++;
        totals.estimatedBacklog += w.pending.reading.value;
      }
    }
    if (w.pending?.kind !== 'estimated' && w.estimatedBacklog) {
      if (w.estimatedBacklog.stale) workerStalePending = true;
      else {
        totals.estimatedBacklogProbed++;
        totals.estimatedBacklog += w.estimatedBacklog.value;
      }
    }
    if (workerStalePending) totals.stalePendingWorkers++;
    if (w.oldest.reading && !w.oldest.reading.stale && w.oldest.reading.value > 0) {
      totals.oldestMaxMs = totals.oldestMaxMs === null ? w.oldest.reading.value : Math.max(totals.oldestMaxMs, w.oldest.reading.value);
    }
    if (w.tsBatchMs?.anyOverflow) totals.overflowWorkers++;
  }
  return totals;
}

/**
 * High-signal Go worker issues surfaced on the System Overview attention card.
 * Emits nothing when only TS metrics exist so existing Overview health checks stay intact.
 */
export function goWorkerAttention(summary: WorkersOverviewSummary): WorkerAttentionItem[] {
  if (summary.goTotals.reporting === 0) return [];
  const items: WorkerAttentionItem[] = [];
  const go = summary.goTotals;
  const goWorkers = summary.activeWorkers.filter((w) => w.source === 'go');

  const stalled = goWorkers.filter((w) => w.stalledNow);
  if (stalled.length) {
    items.push({
      tone: 'live',
      title: stalled.length === 1 ? `${stalled[0].entry.label} worker is stalled` : `${stalled.length} cron workers are stalled`,
      text: `${stalled.slice(0, 3).map((w) => w.entry.label).join(', ')} active for 5 min+ without item progress.`,
    });
  }

  const watchdogWorkers = goWorkers.filter((w) => w.watchdogs > 0);
  if (watchdogWorkers.length) {
    const total = go.watchdogs;
    items.push({
      tone: 'live',
      title: `${formatCount(total)} worker watchdog ${total === 1 ? 'expiration' : 'expirations'}`,
      text: `Deadline expired in ${watchdogWorkers.slice(0, 3).map((w) => w.entry.label).join(', ')}.`,
    });
  }

  const supervisorWorkers = goWorkers.filter((w) => w.goRestarts > 0 || w.goProcessErrors > 0);
  if (supervisorWorkers.length) {
    const parts: string[] = [];
    if (go.restarts > 0) parts.push(`${formatCount(go.restarts)} ${go.restarts === 1 ? 'restart' : 'restarts'}`);
    if (go.processErrors > 0) parts.push(`${formatCount(go.processErrors)} process ${go.processErrors === 1 ? 'error' : 'errors'}`);
    items.push({
      tone: 'live',
      title: supervisorWorkers.length === 1
        ? `${supervisorWorkers[0].entry.label} worker restarted or errored`
        : `${supervisorWorkers.length} cron workers restarted or errored`,
      text: `${parts.join(' · ')} in ${supervisorWorkers.slice(0, 3).map((w) => w.entry.label).join(', ')}.`,
    });
  }

  const newDeadWorkers = goWorkers.filter((w) => w.hasNewDead);
  if (newDeadWorkers.length) {
    const total = go.deadAddedTotal;
    items.push({
      tone: 'live',
      title: `${formatCount(total)} new dead-letter ${total === 1 ? 'event' : 'events'} in workers`,
      text: `Persisted in selected range in ${newDeadWorkers.slice(0, 3).map((w) => w.entry.label).join(', ')}.`,
    });
  }

  const retainedDeadWorkers = goWorkers.filter((w) => w.hasRetainedDead);
  const freshAuthOnlyWorkers = goWorkers.filter((w) => !w.hasRetainedDead && w.hasFreshDeadAuth);
  if (retainedDeadWorkers.length || freshAuthOnlyWorkers.length) {
    const workersList = retainedDeadWorkers.length ? retainedDeadWorkers : freshAuthOnlyWorkers;
    const names = workersList.slice(0, 3).map((w) => w.entry.label).join(', ');
    const details: string[] = [];
    if (go.deadAddedTotal > 0) {
      details.push(`${formatCount(go.deadAddedTotal)} new in selected range (listed separately)`);
    } else if (go.deadAddedMissingWithRetained === 0) {
      details.push('0 new in selected range');
    }
    if (go.deadAddedMissingWithRetained > 0) {
      details.push(`new-in-range counter unavailable for ${go.deadAddedMissingWithRetained} ${go.deadAddedMissingWithRetained === 1 ? 'worker' : 'workers'}`);
    }
    if (retainedDeadWorkers.length && go.deadAuthTotal > 0) {
      details.push(`incl. ${formatGaugeNumber(go.deadAuthTotal)} older (>24h) channel editor auth failures`);
    }
    const closing = go.deadAddedMissingWithRetained === 0 && go.deadAddedTotal === 0
      ? 'Stored backlog for review, not new failures.'
      : 'Retained storage gauge for review, separate from selected-range additions.';
    if (retainedDeadWorkers.length) {
      items.push({
        tone: 'warn',
        title: `${formatGaugeNumber(go.deadTotal)} retained dead ${go.deadTotal === 1 ? 'letter' : 'letters'} in worker storage`,
        text: `In ${names} (recent bucket sample · ${details.join(' · ')}). ${closing}`,
      });
    } else {
      items.push({
        tone: 'warn',
        title: `${formatGaugeNumber(go.deadAuthTotal)} older (>24h) editor auth dead ${go.deadAuthTotal === 1 ? 'letter' : 'letters'} in worker storage`,
        text: `In ${names} (recent bucket sample · total retained gauge unavailable · ${details.join(' · ')}). ${closing}`,
      });
    }
  }

  const errorWorkers = goWorkers.filter((w) => w.itemErrors > 0 || w.passErrors > 0);
  if (errorWorkers.length) {
    const parts: string[] = [];
    if (go.itemErrors > 0) parts.push(`${formatCount(go.itemErrors)} failed ${go.itemErrors === 1 ? 'item' : 'items'}`);
    if (go.passErrors > 0) parts.push(`${formatCount(go.passErrors)} failed ${go.passErrors === 1 ? 'pass' : 'passes'}`);
    items.push({
      tone: 'warn',
      title: errorWorkers.length === 1
        ? `${errorWorkers[0].entry.label} worker has failures`
        : `${errorWorkers.length} cron workers have failures`,
      text: `${parts.join(' · ')} in ${errorWorkers.slice(0, 3).map((w) => w.entry.label).join(', ')}.`,
    });
  }

  const earlierStalled = goWorkers.filter((w) => w.stalledEarlier);
  if (earlierStalled.length && !stalled.length) {
    items.push({
      tone: 'warn',
      title: earlierStalled.length === 1
        ? `${earlierStalled[0].entry.label} worker stalled earlier`
        : `${earlierStalled.length} cron workers stalled earlier`,
      text: `Recovered in latest sample (${earlierStalled.slice(0, 3).map((w) => w.entry.label).join(', ')}).`,
    });
  }

  const staleOrMissing = summary.activeWorkers.filter(
    (w) => (w.source === 'go' && (w.isStaleOrMissing || w.hasMissingCoreGauges)) || w.source === 'missing',
  );
  if (staleOrMissing.length) {
    const parts: string[] = [];
    const staleHb = goWorkers.filter((w) => !!w.heartbeat?.stale).length;
    const noHb = goWorkers.filter((w) => !w.heartbeat).length;
    const staleOther = goWorkers.filter((w) => !!w.heartbeat && !w.heartbeat.stale && w.hasStaleGauge).length;
    const missingOther = goWorkers.filter((w) => !!w.heartbeat && w.hasMissingCoreGauges).length;
    if (staleHb > 0) parts.push(`${staleHb} stale ${staleHb === 1 ? 'heartbeat' : 'heartbeats'}`);
    if (noHb > 0) parts.push(`${noHb} missing heartbeat`);
    if (staleOther > 0) parts.push(`${staleOther} stale gauges`);
    if (missingOther > 0) parts.push(`${missingOther} missing core gauges`);
    if (go.missing > 0) parts.push(`${go.missing} not reporting`);
    items.push({
      tone: 'warn',
      title: staleOrMissing.length === 1
        ? `${staleOrMissing[0].entry.label} worker telemetry is stale or missing`
        : `${staleOrMissing.length} cron workers have stale or missing telemetry`,
      text: `${parts.join(' · ')} (${staleOrMissing.slice(0, 3).map((w) => w.entry.label).join(', ')}).`,
    });
  }

  if (summary.fleetMode === 'mixed') {
    const ts = summary.tsTotals;
    const extra = ts.issueWorkers > 0
      ? `${ts.issueWorkers} TS fallback ${ts.issueWorkers === 1 ? 'worker also has' : 'workers also have'} issues.`
      : 'Trio Go and TypeScript fallback metrics are kept separate.';
    items.push({
      tone: 'warn',
      title: `Mixed cron worker coverage (${go.reporting} Go · ${ts.reporting} TS fallback)`,
      text: extra,
    });
  }

  return items;
}

/** Formats histogram percentiles; null with traffic means > 5 min (> 300,000 ms overflow). */
export function formatPercentileBound(value: number | null, count: number): string {
  if (!count) return '—';
  return value === null ? '> 5 min' : `≤ ${formatMs(value)}`;
}

/** Formats gauge bucket-average numbers honestly (preserving fractional averages). */
export function formatGaugeNumber(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '—';
  const abs = Math.abs(value);
  if (abs >= 1e6) return `${(value / 1e6).toFixed(abs >= 1e7 ? 0 : 1)}M`;
  if (abs >= 1e4) return `${(value / 1e3).toFixed(abs >= 1e5 ? 0 : 1)}K`;
  if (Math.abs(value - Math.round(value)) > 0.05 && abs < 100) {
    return `≈ ${value.toFixed(1)}`;
  }
  return Math.round(value).toLocaleString('en-US');
}

export function formatCount(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '—';
  const abs = Math.abs(value);
  if (abs >= 1e6) return `${(value / 1e6).toFixed(abs >= 1e7 ? 0 : 1)}M`;
  if (abs >= 1e4) return `${(value / 1e3).toFixed(abs >= 1e5 ? 0 : 1)}K`;
  return Math.round(value).toLocaleString('en-US');
}

export function formatSampleAge(ageMs: number): string {
  const seconds = Math.max(0, ageMs / 1000);
  if (seconds < 5) return 'just now';
  if (seconds < 90) return `${Math.round(seconds)} s ago`;
  if (seconds < 5400) return `${Math.round(seconds / 60)} min ago`;
  if (seconds < 172800) return `${Math.round(seconds / 3600)} h ago`;
  return `${Math.round(seconds / 86400)} d ago`;
}

export function formatActiveReading(reading: GaugeReading): string {
  if (reading.value <= 0) return 'Idle (0)';
  if (reading.value >= 0.995) return 'Active (1)';
  return `Active (${Math.round(reading.value * 100)}% of bucket)`;
}

export function formatPendingShort(pending: PendingReading | null): string {
  if (!pending) return '—';
  if (pending.kind === 'boolean') return pending.reading.value > 0 ? 'Waiting' : 'None';
  const formatted = formatGaugeNumber(pending.reading.value);
  if (pending.kind === 'capped') return `≥ ${formatted}`;
  if (pending.kind === 'estimated') return `~${formatted} est.`;
  return formatted;
}

export function unitLabel(count: number, entry: Pick<WorkerRegistryEntry, 'unitSingular' | 'unitPlural'>): string {
  return count === 1 ? entry.unitSingular : entry.unitPlural;
}
