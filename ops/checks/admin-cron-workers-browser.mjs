// Standalone browser check for Admin System -> Workers (/observability?tab=workers).
// Uses browser-kit with fully mocked /observability/api/* and /auth/session endpoints; nothing reaches live services.
//
// Run against an isolated preview:
//   SAAS_PREVIEW_URL=http://127.0.0.1:<port> node ops/checks/admin-cron-workers-browser.mjs
// Or via saas-ops verify:
//   scripts/saas-ops verify admin-<run-id> --check ops/checks/admin-cron-workers-browser.mjs
import assert from 'node:assert/strict';
import {
  adminSession,
  axe,
  layouts,
  noOverflow,
  open,
  reply,
  shot,
  withBrowser,
} from './lib/browser-kit.mjs';

const ACTIVE_WORKERS = [
  'dashboard-activity', 'raid-analytics', 'stream-activity', 'goals', 'duel', 'widgets',
  'credit-gifts', 'semantic-moderation', 'roulette-actions', 'roulette-completion',
  'follow-defense-baseline', 'raid-sessions', 'follow-defense-actions', 'follow-defense',
  'follow-ledger', 'stream-analytics', 'domain-events', 'free-credit-reset',
  'ai-usage-receipts', 'ai-usage-backfill', 'tts-usage', 'stream-memory', 'temporary-roles',
  'timer', 'activation-reminder', 'vod-clip-recommender', 'chat-log-retention',
  'media-optimize', 'growth-commercial', 'growth-delivery',
];

const NOW = Date.now();
const iso = (ageMs = 0) => new Date(NOW - ageMs).toISOString();
const EMPTY_SUMMARY = { count: 0, sum: 0, average: null, p50: null, p95: null, p99: null, errors: 0, max: 0 };

function metric(service, kind, name, opts = {}) {
  const count = opts.count ?? 1;
  const average = opts.average !== undefined ? opts.average : (opts.lastValue ?? 0);
  const sum = opts.sum !== undefined ? opts.sum : (average ?? 0) * count;
  return {
    service,
    kind,
    name,
    channel: opts.channel ?? '',
    count,
    sum,
    average,
    p50: opts.p50 !== undefined ? opts.p50 : null,
    p95: opts.p95 !== undefined ? opts.p95 : null,
    p99: opts.p99 !== undefined ? opts.p99 : null,
    errors: opts.errors ?? 0,
    max: opts.max !== undefined ? opts.max : (opts.lastValue ?? average ?? 0),
    lastAt: opts.lastAt ?? iso(8000),
    lastValue: opts.lastValue !== undefined ? opts.lastValue : (average ?? 0),
  };
}

const cw = (worker, key, opts = {}) => metric('cron', 'cron_worker', `${worker}.${key}`, opts);
const rt = (prefix, rss, lag, ageMs = 10000) => [
  metric('cron', 'runtime', `${prefix}.worker.rss_bytes`, { lastValue: rss, lastAt: iso(ageMs) }),
  metric('cron', 'runtime', `${prefix}.worker.heap_bytes`, { lastValue: Math.round(rss * 0.55), lastAt: iso(ageMs) }),
  metric('cron', 'runtime', `${prefix}.worker.cpu_cores`, { lastValue: 0.035, lastAt: iso(ageMs) }),
  metric('cron', 'runtime', `${prefix}.worker.event_loop_p99_ms`, { lastValue: lag, lastAt: iso(ageMs) }),
  metric('cron', 'runtime', `${prefix}.worker.telemetry_dropped`, { lastValue: 0, lastAt: iso(ageMs) }),
];

/**
 * Scenario A: Fresh Trio Go telemetry covering 29 active reporting + 1 missing active
 * (`activation-reminder`) + 1 disabled (`eventsub-reconciliation`), plus:
 * - fractional bucket-average gauge (`tts-usage.active = 0.5`) and estimated TTS `backlog`
 * - `pending_min` preferred when fresher (`ai-usage-receipts`) and `pending` preferred when fresher (`chat-log-retention`)
 * - zero pending omitting stale `oldest_ms` (`follow-ledger`) + clean 0 dead / 0 dead_added
 * - stalled + watchdogs + NEW dead letters (`dead_added = 2`, `dead = 3`) + item/pass errors (`vod-clip-recommender`)
 * - 868 retained dead letters incl. 677 >24h editor auth (`dead_added = 0`) alongside active failures (`domain-events`)
 * - histogram overflow > 300,000 ms (`media-optimize` p95/p99 = null)
 * - stale heartbeat (`stream-memory` 3 min old)
 * - backward-compat `worker.*` / `project_batch` alongside Go `tts-usage` to prove zero mixing/double-counting
 */
function freshGoGroups() {
  const rows = [];
  for (const name of ACTIVE_WORKERS) {
    if (name === 'activation-reminder') continue; // intentionally missing active worker
    if (name === 'stream-memory') {
      rows.push(
        cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(185_000) }),
        cw(name, 'active', { lastValue: 0, lastAt: iso(185_000) }),
        cw(name, 'stalled', { lastValue: 0, lastAt: iso(185_000) }),
      );
      continue;
    }
    rows.push(
      cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(10_000) }),
      cw(name, 'active', { lastValue: name === 'tts-usage' ? 0.5 : 0, count: 2, lastAt: iso(10_000) }),
      cw(name, 'active_ms', { lastValue: name === 'tts-usage' ? 420 : 0, max: name === 'tts-usage' ? 1200 : 80, lastAt: iso(10_000) }),
      cw(name, 'stalled', { lastValue: name === 'vod-clip-recommender' ? 1 : 0, max: name === 'vod-clip-recommender' ? 1 : 0, lastAt: iso(10_000) }),
      cw(name, 'idle_ms', { count: 40, average: 5, p50: 5, p95: 10, p99: 25, max: 18 }),
    );
  }

  // tts-usage: rich healthy Go metrics + estimated TTS backlog + legacy compat rows (must NOT be mixed)
  rows.push(
    cw('tts-usage', 'last_success_age_ms', { lastValue: 15_000, lastAt: iso(10_000) }),
    cw('tts-usage', 'backlog', { lastValue: 185, max: 210, lastAt: iso(12_000) }),
    cw('tts-usage', 'processing', { lastValue: 2, max: 4, lastAt: iso(10_000) }),
    cw('tts-usage', 'oldest_ms', { lastValue: 28_000, max: 45_000, lastAt: iso(12_000) }),
    cw('tts-usage', 'retries', { count: 3, sum: 3, average: 1 }),
    cw('tts-usage', 'item_ms', { count: 42, average: 140, p50: 100, p95: 250, p99: 500, max: 620, errors: 0 }),
    cw('tts-usage', 'wait_ms', { count: 42, average: 310, p50: 250, p95: 1000, p99: 2500, max: 3200 }),
    cw('tts-usage', 'pass_ms', { count: 12, average: 480, p50: 500, p95: 1000, p99: 2500, max: 2100, errors: 0 }),
    cw('tts-usage', 'items', { count: 12, sum: 420, average: 35, max: 50 }),
    ...rt('tts_usage', 48_000_000, 12),
    // Legacy compatibility rows emitted by Trio Go loop_metrics: MUST NOT pollute Go stats
    metric('cron', 'worker', 'tts_usage.batch_lines', { count: 999, sum: 99999, average: 100 }),
    metric('cron', 'queue_run', 'tts_usage.project_batch', { count: 999, average: 12, p50: 10, p95: 25, p99: 50, max: 80, errors: 77 }),
  );

  // ai-usage-receipts: fresher pending_min (10,000) preferred over older pending (400)
  rows.push(
    cw('ai-usage-receipts', 'pending', { lastValue: 400, max: 400, lastAt: iso(45_000) }),
    cw('ai-usage-receipts', 'pending_min', { lastValue: 10_000, max: 10_000, lastAt: iso(6_000) }),
    cw('ai-usage-receipts', 'processing', { lastValue: 5, max: 8, lastAt: iso(6_000) }),
    cw('ai-usage-receipts', 'pass_ms', { count: 20, average: 210, p50: 250, p95: 500, p99: 1000, max: 980 }),
    cw('ai-usage-receipts', 'items', { count: 20, sum: 310, average: 15.5, max: 25 }),
  );

  // chat-log-retention: fresher pending (12) preferred over older pending_min (10,000)
  rows.push(
    cw('chat-log-retention', 'pending_min', { lastValue: 10_000, max: 10_000, lastAt: iso(55_000) }),
    cw('chat-log-retention', 'pending', { lastValue: 12, max: 12, lastAt: iso(5_000) }),
    cw('chat-log-retention', 'pass_ms', { count: 4, average: 350, p50: 250, p95: 500, p99: 1000, max: 600 }),
  );

  // follow-ledger: fresh pending=0 with stale oldest_ms=480000 (8.0 min) -> must omit stale reading
  rows.push(
    cw('follow-ledger', 'pending', { lastValue: 0, max: 15, lastAt: iso(6_000) }),
    cw('follow-ledger', 'oldest_ms', { lastValue: 480_000, max: 480_000, lastAt: iso(130_000) }),
    cw('follow-ledger', 'dead', { lastValue: 0, max: 0, lastAt: iso(6_000) }),
    cw('follow-ledger', 'dead_added', { count: 4, sum: 0, average: 0, lastValue: 0, lastAt: iso(6_000) }),
  );

  // domain-events: 868 retained dead letters incl. 677 older (>24h) editor auth, 0 new in selected window
  rows.push(
    cw('domain-events', 'dead', { lastValue: 868, max: 868, lastAt: iso(8_000) }),
    cw('domain-events', 'dead_auth', { lastValue: 677, max: 677, lastAt: iso(8_000) }),
    cw('domain-events', 'dead_added', { count: 6, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),
  );

  // vod-clip-recommender: stalled + watchdogs + newly persisted dead letters + retained dead + errors
  rows.push(
    cw('vod-clip-recommender', 'active', { lastValue: 1, lastAt: iso(8_000) }),
    cw('vod-clip-recommender', 'active_ms', { lastValue: 360_000, max: 360_000, lastAt: iso(8_000) }),
    cw('vod-clip-recommender', 'watchdogs', { count: 2, sum: 2, average: 1, errors: 2 }),
    cw('vod-clip-recommender', 'dead', { lastValue: 3, max: 3, lastAt: iso(10_000) }),
    cw('vod-clip-recommender', 'dead_added', { count: 2, sum: 2, average: 1, lastValue: 1, lastAt: iso(10_000) }),
    cw('vod-clip-recommender', 'pending', { lastValue: 4, max: 7, lastAt: iso(10_000) }),
    cw('vod-clip-recommender', 'oldest_ms', { lastValue: 95_000, max: 120_000, lastAt: iso(10_000) }),
    cw('vod-clip-recommender', 'item_ms', { count: 10, average: 4500, p50: 2500, p95: 10_000, p99: 30_000, max: 29_000, errors: 4 }),
    cw('vod-clip-recommender', 'pass_ms', { count: 5, average: 12_000, p50: 10_000, p95: 30_000, p99: 60_000, max: 45_000, errors: 1 }),
  );

  // media-optimize: histogram overflow > 300,000 ms (p95/p99 = null with count > 0)
  rows.push(
    cw('media-optimize', 'item_ms', { count: 9, average: 345_000, p50: 300_000, p95: null, p99: null, max: 480_000, errors: 0 }),
    cw('media-optimize', 'pass_ms', { count: 3, average: 350_000, p50: 300_000, p95: null, p99: null, max: 480_000, errors: 0 }),
    cw('media-optimize', 'items', { count: 3, sum: 9, average: 3, max: 4 }),
  );

  return rows;
}

/** Scenario B: TypeScript-only fallback (zero cron_worker rows). */
function tsOnlyGroups() {
  return [
    metric('cron', 'queue_run', 'raid_analytics.project_batch', { count: 40, average: 900, p50: 500, p95: 2500, p99: 5000, max: 6200, errors: 2 }),
    metric('cron', 'worker', 'raid_analytics.batch_channels', { count: 40, sum: 160, average: 4, max: 10 }),
    metric('cron', 'worker', 'raid_analytics.restarts', { count: 1, sum: 1, average: 1, errors: 1 }),
    metric('cron', 'worker', 'raid_analytics.health_query', { lastValue: 1, lastAt: iso(12_000) }),
    metric('cron', 'worker', 'raid_analytics.backlog_channels', { lastValue: 14, max: 20, lastAt: iso(12_000) }),
    metric('cron', 'worker', 'raid_analytics.oldest_due_age_ms', { lastValue: 45_000, max: 60_000, lastAt: iso(12_000) }),
    metric('cron', 'worker', 'raid_analytics.last_success_age_ms', { lastValue: 18_000, lastAt: iso(12_000) }),
    metric('cron', 'worker', 'raid_analytics.dead', { lastValue: 5, max: 5, lastAt: iso(12_000) }),
    ...rt('raid_analytics', 96_000_000, 42),

    // TS batch overflow > 5 min
    metric('cron', 'queue_run', 'tts_usage.project_batch', { count: 5, average: 360_000, p50: 300_000, p95: null, p99: null, max: 420_000, errors: 0 }),
    metric('cron', 'worker', 'tts_usage.batch_lines', { count: 5, sum: 75, average: 15, max: 20 }),
    ...rt('tts_usage', 64_000_000, 18),

    // TS hyphenated legacy prefix (`roulette-actions`) runtime-only
    ...rt('roulette-actions', 54_000_000, 14),
  ];
}

/** Scenario C: Mixed runtime window (Go + TS-only workers) — stats must NEVER be combined. */
function mixedGroups() {
  return [
    cw('tts-usage', 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
    cw('tts-usage', 'active', { lastValue: 0, lastAt: iso(8_000) }),
    cw('tts-usage', 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
    cw('tts-usage', 'pass_ms', { count: 10, average: 200, p50: 250, p95: 500, p99: 1000, max: 800, errors: 0 }),
    cw('tts-usage', 'idle_ms', { count: 5, average: 4, p50: 5, p95: 10, p99: 25, max: 12 }),

    cw('goals', 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
    cw('goals', 'active', { lastValue: 1, lastAt: iso(8_000) }),
    cw('goals', 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
    cw('goals', 'pass_ms', { count: 4, average: 120, p50: 100, p95: 250, p99: 500, max: 300, errors: 0 }),

    // TS-only workers with distinct numbers (99 batches, 7 errors) that must stay out of Go totals
    metric('cron', 'queue_run', 'raid_analytics.project_batch', { count: 99, average: 800, p50: 500, p95: 2500, p99: 5000, max: 6000, errors: 7 }),
    metric('cron', 'worker', 'raid_analytics.batch_channels', { count: 99, sum: 300, average: 3 }),
    ...rt('duel', 52_000_000, 11),
  ];
}

/**
 * Scenario D: Focused edge-case regressions:
 * - retained-only Go worker missing `dead_added` (`duel`) -> visible for review, NOT in Workers with issues, new unavailable
 * - new-dead-only Go worker (`goals`: `dead_added = 1`, `dead = 4`, 0 item/pass errors) -> critical live + counted in issues & Overview failures
 * - stale `dead` + stale `dead_auth` (`credit-gifts`) -> excluded from fresh retained totals, flagged as stale
 * - Go supervisor canonical `cron_worker` `.restarts` & `.process_errors` (`timer`)
 * - stale heartbeat NOT hidden behind errors + aged `last_success_age_ms` NOT shown as live (`domain-events`)
 * - rollback precedence: fresh TS overrides stale historical Go (`raid-analytics`)
 * - default-disabled `eventsub-reconciliation` promoted into active when reporting
 */
function edgeGroups() {
  const rows = [];
  for (const name of ACTIVE_WORKERS) {
    if (name === 'raid-analytics') {
      // Stale historical Go (15 min old) + fresh TS (10s old) -> must pick fresh TS
      rows.push(
        cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(900_000) }),
        cw(name, 'active', { lastValue: 0, lastAt: iso(900_000) }),
        cw(name, 'stalled', { lastValue: 0, lastAt: iso(900_000) }),
        metric('cron', 'queue_run', 'raid_analytics.project_batch', { count: 18, average: 420, p50: 250, p95: 1000, p99: 2500, max: 1900, errors: 0, lastAt: iso(10_000) }),
        metric('cron', 'worker', 'raid_analytics.batch_channels', { count: 18, sum: 90, average: 5, lastAt: iso(10_000) }),
        ...rt('raid_analytics', 80_000_000, 15, 10_000),
      );
      continue;
    }
    if (name === 'domain-events') {
      // Errors + stale heartbeat + aged last_success_age_ms -> must keep stale badge & never show aged success as live
      rows.push(
        cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(100_000) }),
        cw(name, 'active', { lastValue: 0, lastAt: iso(100_000) }),
        ...rt('domain_events', 50_000_000, 10, 78_000),
        cw(name, 'stalled', { lastValue: 1, max: 1, lastAt: iso(100_000) }),
        cw(name, 'last_success_age_ms', { lastValue: 12_000, lastAt: iso(100_000) }),
        cw(name, 'item_ms', { count: 6, average: 220, p50: 250, p95: 500, p99: 1000, max: 700, errors: 2, lastAt: iso(100_000) }),
      );
      continue;
    }
    rows.push(
      cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
      cw(name, 'active', { lastValue: 0, lastAt: iso(8_000) }),
      cw(name, 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
      cw(name, 'idle_ms', { count: 20, average: 4, p50: 5, p95: 10, p99: 25, max: 12 }),
    );
  }
  // Retained-only worker (`duel`) WITHOUT dead_added counter -> visible for review, new unavailable, NOT a critical issue
  rows.push(cw('duel', 'dead', { lastValue: 2, max: 2, lastAt: iso(8_000) }));
  // An old zero cannot prove coverage, and a mismatched subset cannot exceed retained stock.
  rows.push(cw('duel', 'dead_added', { count: 6, sum: 0, average: 0, lastAt: iso(180_000) }),
    cw('duel', 'dead_auth', { lastValue: 677, max: 677, lastAt: iso(18_000) }));
  // New-dead-only worker (`goals`): no stalls, no watchdogs, no item/pass errors, 1 new dead letter in range -> critical issue
  rows.push(
    cw('goals', 'dead', { lastValue: 4, max: 4, lastAt: iso(8_000) }),
    cw('goals', 'dead_added', { count: 2, sum: 1, average: 0.5, lastValue: 1, lastAt: iso(8_000) }),
  );
  // Stale dead + stale dead_auth (`credit-gifts`) -> must NOT inflate fresh retained totals
  rows.push(
    cw('credit-gifts', 'dead', { lastValue: 15, max: 15, lastAt: iso(180_000) }),
    cw('credit-gifts', 'dead_auth', { lastValue: 9, max: 9, lastAt: iso(180_000) }),
    cw('credit-gifts', 'dead_added', { count: 3, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),
  );
  // Go supervisor canonical restarts & process_errors (`timer`), separate from TS worker.*
  rows.push(
    cw('timer', 'restarts', { count: 2, sum: 2, average: 1, errors: 2, lastAt: iso(8_000) }),
    cw('timer', 'process_errors', { count: 3, sum: 3, average: 1, errors: 3, lastAt: iso(8_000) }),
  );
  // Promoted default-disabled EventSub worker reporting fresh Go metrics
  rows.push(
    cw('eventsub-reconciliation', 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
    cw('eventsub-reconciliation', 'active', { lastValue: 0, lastAt: iso(8_000) }),
    cw('eventsub-reconciliation', 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
    cw('eventsub-reconciliation', 'pass_ms', { count: 3, average: 180, p50: 250, p95: 500, p99: 1000, max: 320 }),
  );
  return rows;
}

/**
 * Scenario F: Production retained-only dead letters case (868 retained, 677 editor authorization failures older than 24h, 0 new in range)
 * across a completely healthy 30-worker Go fleet -> visible for review without critical alarm or new-failure counts.
 */
function retainedOnlyGroups() {
  const rows = [];
  for (const name of ACTIVE_WORKERS) {
    rows.push(
      cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
      cw(name, 'active', { lastValue: 0, lastAt: iso(8_000) }),
      cw(name, 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
      cw(name, 'idle_ms', { count: 20, average: 4, p50: 5, p95: 10, p99: 25, max: 12 }),
    );
  }
  rows.push(
    cw('domain-events', 'dead', { lastValue: 868, max: 868, lastAt: iso(8_000) }),
    cw('domain-events', 'dead_auth', { lastValue: 677, max: 677, lastAt: iso(8_000) }),
    cw('domain-events', 'dead_added', { count: 6, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),
    cw('follow-ledger', 'dead', { lastValue: 0, max: 0, lastAt: iso(8_000) }),
    cw('follow-ledger', 'dead_added', { count: 6, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),
  );
  return rows;
}

/** Scenario G: TS-only fallback with ONLY retained dead letters (no restarts, no batch errors). */
function tsRetainedOnlyGroups() {
  return [
    // This scenario isolates retained stock. Missing runtime rows would also trigger a fleet warning.
    ...ACTIVE_WORKERS.filter(name => name !== 'raid-analytics').flatMap(name =>
      rt(['roulette-actions', 'activation-reminder'].includes(name) ? name : name.replaceAll('-', '_'), 84_000_000, 14, 10_000)),
    metric('cron', 'queue_run', 'raid_analytics.project_batch', { count: 20, average: 400, p50: 250, p95: 1000, p99: 2500, max: 1800, errors: 0, lastAt: iso(10_000) }),
    metric('cron', 'worker', 'raid_analytics.batch_channels', { count: 20, sum: 80, average: 4, max: 8, lastAt: iso(10_000) }),
    metric('cron', 'worker', 'raid_analytics.dead', { lastValue: 5, max: 5, lastAt: iso(10_000) }),
    ...rt('raid_analytics', 84_000_000, 14, 10_000),
  ];
}

/**
 * Scenario E: All 30 Go workers reporting with NO pending probes and 1 earlier stall (`goals`)
 * -> must NOT claim reporting smoothly and must show Pending = Unknown (not 0).
 */
function unknownPendingGroups() {
  const rows = [];
  for (const name of ACTIVE_WORKERS) {
    rows.push(
      cw(name, 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
      cw(name, 'active', { lastValue: 0, lastAt: iso(8_000) }),
      cw(name, 'stalled', { lastValue: 0, max: name === 'goals' ? 1 : 0, lastAt: iso(8_000) }),
      cw(name, 'idle_ms', { count: 15, average: 5, p50: 5, p95: 10, p99: 25, max: 14 }),
    );
  }
  return rows;
}

function makeOverview(groups, minutes = 60, query = new URLSearchParams()) {
  const service = query.get('service') || '';
  const channel = query.get('channel') || '';
  let filtered = groups;
  if (service) filtered = filtered.filter((g) => g.service === service);
  if (channel) filtered = filtered.filter((g) => g.channel === channel);
  return {
    generatedAt: iso(0),
    lastAt: iso(5000),
    minutes,
    http: { count: 120, sum: 2400, average: 20, p50: 25, p95: 100, p99: 250, errors: 0, max: 320 },
    chat: { count: 80, sum: 1600, average: 20, p50: 25, p95: 50, p99: 100, errors: 0, max: 90 },
    groups: filtered,
    timeline: [],
    channelNames: { '123': 'pixelpilot' },
  };
}

async function until(fn, label, timeoutMs = 10000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await fn()) return;
    await new Promise((r) => setTimeout(r, 60));
  }
  throw new Error(`Timed out waiting for: ${label}`);
}

function createApiHandler(state) {
  return ({ method, path, query }) => {
    if (path === '/auth/session') {
      return {
        twitch: { id: '533538623', login: 'admin_fixture', display_name: 'Alex' },
        app: { name: 'Alex', language: 'en', actived: true, twitch_user_id: '533538623', administrating: [] },
      };
    }
    if (path === '/users') {
      return { id: '533538623', username: query.get('username') || 'admin_fixture', display_name: 'Alex', profile_image_url: '' };
    }
    if (!path.startsWith('/observability/api/')) return undefined;
    assert.equal(method, 'GET', 'worker telemetry check never mutates');
    const endpoint = path.slice('/observability/api/'.length);
    if (endpoint === 'session') {
      return reply(200, {
        grant: state.grant,
        channelNames: state.grant.channels.length ? { '123': 'pixelpilot' } : { '123': 'pixelpilot' },
      });
    }
    if (endpoint === 'overview') {
      const minutes = Number(query.get('minutes') || 60);
      state.overviewQueries.push({ minutes, service: query.get('service') || '', channel: query.get('channel') || '' });
      const raw =
        state.mode === 'go'
          ? freshGoGroups()
          : state.mode === 'ts'
            ? tsOnlyGroups()
            : state.mode === 'tsRetainedOnly'
              ? tsRetainedOnlyGroups()
              : state.mode === 'mixed'
                ? mixedGroups()
                : state.mode === 'edge'
                  ? edgeGroups()
                  : state.mode === 'retainedOnly'
                    ? retainedOnlyGroups()
                    : unknownPendingGroups();
      return reply(200, makeOverview(raw, minutes, query));
    }
    if (endpoint === 'resources') {
      return reply(200, { samples: [], limited: false });
    }
    return reply(200, {});
  };
}

await withBrowser(async (browser) => {
  // 1. Fresh Go, TS-only, overflow, stale/missing across 320 / 390 / 1280 in dark (first) & light + axe WCAG 2.2 AA
  for (const layout of layouts({ widths: [320, 390, 1280], themes: ['dark', 'light'] })) {
    const state = {
      mode: 'go',
      grant: { role: 'owner', channels: [], services: [] },
      overviewQueries: [],
    };
    const view = await open(browser, {
      ...layout,
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    page.setDefaultTimeout(15000);

    // Wait for Workers view to render
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
    await page.getByText('29 / 30').waitFor();

    // Critical status banner & exact counts (new dead vs retained storage + historical auth, no double-count or subtraction)
    const statusText = await page.locator('.wk-status').innerText();
    assert.match(statusText, /1 worker needs immediate attention/);
    assert.match(statusText, /1 stalled/);
    assert.match(statusText, /2 watchdog expirations/);
    assert.match(statusText, /2 new dead letters across 1 worker/);
    assert.match(statusText, /Retained in storage: 871 dead letters across 2 workers \(incl\. 677 editor authorization failures older than 24h\)/);
    assert.doesNotMatch(statusText, /1,545|1,548|\b191\b/);

    // Verify 30 active workers rendered, EventSub disabled shown separately
    assert.equal(await page.locator('.wk-item').count(), 30, `${layout.label}: 30 active workers`);
    await page.getByText('Disabled by default (1)').waitFor();

    // Verify default Attention sort puts stalled vod-clip-recommender first and keeps item/pass errors, new dead, and retained separate
    const firstRow = await page.locator('.wk-item').first().innerText();
    assert.match(firstRow, /VOD clip recommender/);
    assert.match(firstRow, /Stalled/);
    assert.match(firstRow, /2 watchdogs · 2 new dead/);
    assert.match(firstRow, /3 retained dead/);
    assert.match(firstRow, /4 item · 1 pass/);
    assert.doesNotMatch(firstRow, /\b5 err\b/);

    // Verify domain-events retained-only dead letters (868 incl. 677 >24h auth, 0 new) stay warn, NOT live critical
    const domainScenarioARow = page.locator('.wk-item').filter({ hasText: 'domain-events' });
    assert.equal(await domainScenarioARow.evaluate((el) => el.classList.contains('wk-item--warn')), true, 'domain-events retained-only row is warn');
    assert.equal(await domainScenarioARow.evaluate((el) => el.classList.contains('wk-item--live')), false, 'domain-events retained-only row is NOT live');
    const domainScenarioAText = await domainScenarioARow.innerText();
    assert.match(domainScenarioAText, /Retained dead/);
    assert.match(domainScenarioAText, /0 err/);
    assert.match(domainScenarioAText, /868 retained dead \(677 >24h auth\) · 0 new/);
    assert.doesNotMatch(domainScenarioAText, /1,545|\b191\b/);

    // Verify pending_min preferred over older pending (ai-usage-receipts) and fresher pending preferred over older pending_min (chat-log-retention)
    const receiptsRow = page.locator('.wk-item').filter({ hasText: 'ai-usage-receipts' });
    assert.match(await receiptsRow.innerText(), /≥ 10\.0K/);
    assert.match(await receiptsRow.innerText(), /capped min/);

    const retentionRow = page.locator('.wk-item').filter({ hasText: 'chat-log-retention' });
    assert.match(await retentionRow.innerText(), /Pending \(recent\)\s*12|12/);
    assert.doesNotMatch(await retentionRow.innerText(), /10\.0K/);

    // Verify stale oldest_ms omitted when pending=0 (follow-ledger)
    const ledgerRow = page.locator('.wk-item').filter({ hasText: 'follow-ledger' });
    const ledgerText = await ledgerRow.innerText();
    assert.match(ledgerText, /None pending/);
    assert.doesNotMatch(ledgerText, /8\.0 min/);

    // Verify histogram overflow (> 300,000 ms -> null) shows "> 5 min" and sorts first under Slowest
    const mediaRow = page.locator('.wk-item').filter({ hasText: 'media-optimize' });
    assert.match(await mediaRow.innerText(), /> 5 min/);

    // Verify stale & missing states
    const staleRow = page.locator('.wk-item').filter({ hasText: 'stream-memory' });
    assert.match(await staleRow.innerText(), /Stale heartbeat/);
    const missingRow = page.locator('.wk-item').filter({ hasText: 'activation-reminder' });
    assert.match(await missingRow.innerText(), /No telemetry/);

    // Expand tts-usage drilldown: verify fractional bucket avg, estimated TTS backlog, units, timings, and NO legacy 999 mixing
    const ttsBtn = page.locator('.wk-item').filter({ hasText: 'tts-usage' }).locator('button.wk-row');
    await ttsBtn.click();
    await until(async () => (await ttsBtn.getAttribute('aria-expanded')) === 'true', 'tts-usage expanded');
    const ttsDetail = await page.locator('#wk-detail-tts-usage').innerText();
    assert.match(ttsDetail, /Trio Go · cron_worker/);
    assert.match(ttsDetail, /Active \(50% of bucket\)/);
    assert.match(ttsDetail, /~185 est\./);
    assert.match(ttsDetail, /420 lines/);
    assert.match(ttsDetail, /Item duration/);
    assert.match(ttsDetail, /Item wait delay/);
    assert.match(ttsDetail, /Busy \/ failed pass/);
    assert.match(ttsDetail, /Idle pass/);
    assert.match(ttsDetail, /Scheduler p99/);
    assert.doesNotMatch(ttsDetail, /99,999/);
    assert.doesNotMatch(ttsDetail, /\b77\b/);

    await noOverflow(page, `${layout.label} Go drilldown`);
    await axe(page, { include: ['app-observability-page'], label: `${layout.label} Go drilldown` });
    if ([320, 390, 1280].includes(layout.width)) {
      await shot(page, `cron-workers-${layout.theme}-${layout.width}-go`, { fullPage: true });
    }

    // Touch target >= 44px check on filter chips and sort buttons
    if (layout.width === 320 && layout.theme === 'dark') {
      const chipBox = await page.locator('.wk-chips button.lf-chip').first().boundingBox();
      assert.ok(chipBox && chipBox.height >= 44, `filter chip touch target >= 44px (got ${chipBox?.height})`);
      const sortBox = await page.locator('.wk-sort button').first().boundingBox();
      assert.ok(sortBox && sortBox.height >= 44, `sort button touch target >= 44px (got ${sortBox?.height})`);
    }

    // Keyboard interaction + a11y DOM checks + desktop timing labels + Overview deduplication on 1280 dark
    if (layout.width === 1280 && layout.theme === 'dark') {
      // Fleet issues KPI uses affected failing workers count (1, NOT 2), separates new dead vs retained storage + historical auth, and separate TTS estimate
      const goSummaryText = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
      assert.match(goSummaryText, /Workers with issues\s*1\b/);
      assert.match(goSummaryText, /2 new dead/);
      assert.match(goSummaryText, /4 item err · 1 pass err/);
      assert.match(goSummaryText, /Retained in storage: 871 dead across 2 workers \(incl\. 677 >24h editor auth\)/);
      assert.match(goSummaryText, /~185 TTS est\. \(separate\)/);
      assert.doesNotMatch(goSummaryText, /1,545|1,548|\b191\b/);

      // A11y DOM checks: no divs inside buttons, aria-controls only when expanded, sr-only desktop .wk-cell__label preserved
      assert.equal(await page.locator('button.wk-row div').count(), 0, 'worker row buttons must use spans, not divs');
      assert.equal(await ttsBtn.getAttribute('aria-controls'), 'wk-detail-tts-usage', 'expanded button sets aria-controls');
      assert.equal(await ledgerRow.locator('button.wk-row').getAttribute('aria-controls'), null, 'collapsed button omits aria-controls');
      const labelDisplay = await page.locator('.wk-row .wk-cell__label').first().evaluate((el) => getComputedStyle(el).display);
      assert.notEqual(labelDisplay, 'none', 'desktop .wk-cell__label must stay sr-only, not display:none');

      // Desktop visibly distinguishes Item p95, Pass p95, and Idle only (never idle as processing speed)
      assert.match(await page.locator('.wk-item').filter({ hasText: 'tts-usage' }).locator('button.wk-row').innerText(), /Item p95/);
      assert.match(await receiptsRow.innerText(), /Pass p95/);
      assert.match(ledgerText, /Idle only/);
      assert.match(ledgerText, /Idle p95/);

      // Collapse tts-usage via Space key
      await ttsBtn.focus();
      await page.keyboard.press('Space');
      await until(async () => (await ttsBtn.getAttribute('aria-expanded')) === 'false', 'tts-usage collapsed via keyboard');
      assert.equal(await ttsBtn.getAttribute('aria-controls'), null, 'collapsed tts-usage removes aria-controls');

      // Expand follow-ledger via Enter key and check omitted stale oldest explanation
      const ledgerBtn = ledgerRow.locator('button.wk-row');
      await ledgerBtn.focus();
      await page.keyboard.press('Enter');
      await until(async () => (await ledgerBtn.getAttribute('aria-expanded')) === 'true', 'follow-ledger expanded via Enter');
      assert.match(await page.locator('#wk-detail-follow-ledger').innerText(), /omitted because fresher pending is 0/);

      // Sort by Slowest -> media-optimize (overflow) is first, and drilldown shows > 5 min + exact avg/max
      await page.getByRole('button', { name: 'Slowest', exact: true }).click();
      await until(async () => /Media optimize/.test(await page.locator('.wk-item').first().innerText()), 'overflow worker first on Slowest');
      await mediaRow.locator('button.wk-row').click();
      const mediaDetail = await page.locator('#wk-detail-media-optimize').innerText();
      assert.match(mediaDetail, /> 5 min/);
      assert.match(mediaDetail, /5\.8 min/);
      assert.match(mediaDetail, /8\.0 min/);

      // Filter chips: Stale / missing shows stream-memory + activation-reminder (2)
      await page.getByRole('button', { name: /^Stale \/ missing/ }).click();
      await until(async () => (await page.locator('.wk-item').count()) === 2, 'stale/missing filter count');

      // Disabled chip shows eventsub-reconciliation
      await page.getByRole('button', { name: /^Disabled/ }).click();
      await until(async () => (await page.locator('.wk-item').count()) === 1, 'disabled filter count');
      assert.match(await page.locator('.wk-item').first().innerText(), /EventSub reconciliation/);
      await page.locator('.wk-item').first().locator('button.wk-row').click();
      assert.match(await page.locator('#wk-detail-eventsub-reconciliation').innerText(), /EVENTSUB_RECONCILIATION_ENABLED/);

      // Time filter re-queries /overview with minutes=15
      await page.getByRole('button', { name: 'Last 15 minutes', exact: true }).click();
      await until(() => state.overviewQueries.some((q) => q.minutes === 15), 'time filter 15m re-queried overview');

      // Overview deduplicates compat queue_run (77), separates live new dead vs warn retained dead, keeps custom Go failures (4), and alerts on stale/missing
      await page.getByRole('button', { name: 'Overview', exact: true }).click();
      await page.locator('.obs-attention__row').filter({ hasText: 'VOD clip recommender worker is stalled' }).waitFor();
      await page.locator('.obs-attention__row').filter({ hasText: '2 worker watchdog expirations' }).waitFor();
      const newDeadAttn = page.locator('.obs-attention__row').filter({ hasText: '2 new dead-letter events in workers' });
      await newDeadAttn.waitFor();
      assert.equal(await newDeadAttn.locator('.obs-attention__dot.is-live').count(), 1, 'new dead letters are live critical on Overview');
      const retainedDeadAttn = page.locator('.obs-attention__row').filter({ hasText: '871 retained dead letters in worker storage' });
      await retainedDeadAttn.waitFor();
      assert.equal(await retainedDeadAttn.locator('.obs-attention__dot.is-live').count(), 0, 'retained dead letters are warn (not live) on Overview');
      assert.match(await retainedDeadAttn.innerText(), /incl\. 677 older \(>24h\) channel editor auth failures/);
      await page.locator('.obs-attention__row').filter({ hasText: 'stale or missing telemetry' }).waitFor();
      const overviewText = await page.locator('app-observability-page').innerText();
      assert.doesNotMatch(overviewText, /77 background jobs failed/);
      assert.doesNotMatch(overviewText, /1,545|1,548|\b191\b/);
      assert.match(overviewText, /API 0 · chat 0 · other 4/);
      await page.locator('.obs-attention__row').filter({ hasText: 'VOD clip recommender worker is stalled' }).click();
      await until(async () => (await page.getByRole('button', { name: 'Workers', exact: true }).getAttribute('aria-pressed')) === 'true', 'Overview attention deep-linked to Workers');
    }

    // Switch to TS-only fallback across 320 / 390 / 1280 in dark & light, verify batch-only coverage + zero invented claims + axe
    {
      const refreshBtn = page.getByRole('button', { name: 'Refresh', exact: true });
      await until(async () => !(await refreshBtn.isDisabled()), 'refresh button ready before TS switch');
      state.mode = 'ts';
      await refreshBtn.click();
      await page.getByText(/TypeScript fallback:/).waitFor();
      await page.getByText('3 / 30').waitFor();
      const raidBtn = page.locator('.wk-item').filter({ hasText: 'raid-analytics' }).locator('button.wk-row');
      await raidBtn.click();
      await until(async () => (await raidBtn.getAttribute('aria-expanded')) === 'true', 'TS raid-analytics expanded');
      const raidDetail = await page.locator('#wk-detail-raid-analytics').innerText();
      assert.match(raidDetail, /Batch-only coverage \(TypeScript fallback\)/);
      assert.match(raidDetail, /160 channels/);
      assert.match(raidDetail, /raid_analytics\.project_batch/);
      assert.match(raidDetail, /Retained dead letters \(legacy probe\)/);
      assert.match(raidDetail, /new-in-range not measured in TS/);
      assert.match(raidDetail, /not measured in TypeScript/);
      assert.match(raidDetail, /Event loop p99/);
      assert.doesNotMatch(raidDetail, /Item duration/);
      assert.doesNotMatch(raidDetail, /^Idle pass$/m);
      assert.equal(await page.locator('#wk-detail-raid-analytics .wk-timings li').count(), 1);
      const tsSummaryText = await page.locator('section[aria-label="TypeScript fallback worker summary"]').innerText();
      assert.match(tsSummaryText, /Retained in storage: 5 dead across 1 worker \(new in range not measured in TS\)/);

      // Verify TS overflow (> 5 min) on tts-usage
      const tsTtsRow = page.locator('.wk-item').filter({ hasText: 'tts-usage' });
      assert.match(await tsTtsRow.innerText(), /> 5 min/);

      await noOverflow(page, `${layout.label} TS fallback`);
      await axe(page, { include: ['app-observability-page'], label: `${layout.label} TS fallback` });
      if (layout.width === 390) {
        await shot(page, `cron-workers-${layout.theme}-390-ts`, { fullPage: true });
      }
    }

    view.assertClean({ unmocked: true, label: layout.label });
    await view.close();
  }

  // 2. Mixed runtime window: Go and TS totals strictly separated, never combined
  {
    const state = {
      mode: 'mixed',
      grant: { role: 'owner', channels: [], services: [] },
      overviewQueries: [],
    };
    const view = await open(browser, {
      width: 1280, height: 900, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    await page.locator('.wk-mixed-note').waitFor();
    assert.match(await page.locator('.wk-mixed-note').innerText(), /2 Trio Go and 2 TypeScript fallback workers are kept separate/);
    const goSummary = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
    assert.match(goSummary, /2 \/ 30/);
    assert.match(goSummary, /\b14\b/); // 10 + 4 Go busy passes; NOT 14 + 99 = 113
    assert.doesNotMatch(goSummary, /113/);
    const tsStrip = await page.locator('.wk-ts-strip').innerText();
    assert.match(tsStrip, /99 combined batch passes/);
    assert.match(tsStrip, /7 batch failures/);

    const mixedStatus = await page.locator('.wk-status').innerText();
    assert.match(mixedStatus, /Mixed runtime coverage/);
    assert.match(mixedStatus, /TS 7 failed batches/);
    assert.doesNotMatch(mixedStatus, /reporting smoothly/);

    await page.getByRole('button', { name: /^Trio Go/ }).click();
    await until(async () => (await page.locator('.wk-item').count()) === 2, 'mixed Go chip shows 2');
    await page.getByRole('button', { name: /^TS fallback/ }).click();
    await until(async () => (await page.locator('.wk-item').count()) === 2, 'mixed TS chip shows 2');
    await axe(page, { include: ['app-observability-page'], label: 'mixed dark 1280' });

    // Switching from mixed (with TS filter active) to Go-only normalizes obsolete mixed filter back to Active
    const refreshMixed = page.getByRole('button', { name: 'Refresh', exact: true });
    await until(async () => !(await refreshMixed.isDisabled()), 'refresh ready before mixed->go switch');
    state.mode = 'go';
    await refreshMixed.click();
    await until(async () => (await page.locator('.wk-item').count()) === 30, 'obsolete mixed ts filter normalized on Go switch');
    assert.equal(await page.locator('.wk-chips').getByRole('button', { name: /^Active/ }).getAttribute('aria-pressed'), 'true');
    view.assertClean({ unmocked: true, label: 'mixed' });
    await view.close();
  }

  // 2a. Production 868 retained / 677 >24h editor auth / 0 new case across mobile & desktop (dark + light)
  //     and TS retained-only fallback (no critical alarms, no double counting, no subtraction)
  for (const layout of layouts({ widths: [390, 1280], themes: ['dark', 'light'] })) {
    const state = {
      mode: 'retainedOnly',
      grant: { role: 'owner', channels: [], services: [] },
      overviewQueries: [],
    };
    const view = await open(browser, {
      ...layout,
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    page.setDefaultTimeout(15000);
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
    await page.getByText('30 / 30').waitFor();

    // Banner is amber warn (NOT red critical live) and answers window failures vs retained storage distinctly
    const banner = page.locator('.wk-status');
    assert.equal(await banner.evaluate((el) => el.classList.contains('lf-status--warn')), true, `${layout.label}: retained-only banner is warn`);
    assert.equal(await banner.evaluate((el) => el.classList.contains('lf-status--live')), false, `${layout.label}: retained-only banner is NOT live`);
    const bannerText = await banner.innerText();
    assert.match(bannerText, /No worker failures in the last hour · 868 retained dead letters in storage/);
    assert.match(bannerText, /0 new dead letters in the last hour/);
    assert.match(bannerText, /868 dead letters across 1 worker \(incl\. 677 editor authorization failures older than 24h\)/);
    assert.doesNotMatch(bannerText, /needs immediate attention|1,545|\b191\b/);

    // KPI: Workers with issues = 0 (not red), 0 new dead, distinct retained storage note
    const issuesCard = page.locator('section[aria-label="Trio Go worker summary"] .lf-metric').nth(1);
    assert.equal(await issuesCard.evaluate((el) => el.classList.contains('wk-metric--bad')), false, `${layout.label}: Workers with issues is NOT red for retained-only`);
    const issuesText = await issuesCard.innerText();
    assert.match(issuesText, /Workers with issues\s*0\b/);
    assert.match(issuesText, /0 new dead/);
    assert.match(issuesText, /Retained in storage: 868 dead across 1 worker \(incl\. 677 >24h editor auth\)/);
    assert.doesNotMatch(issuesText, /1,545|\b191\b/);

    // domain-events row: amber Retained dead (NOT live), 0 err, distinct retained & auth subset & 0 new
    const domainRow = page.locator('.wk-item').filter({ hasText: 'domain-events' });
    assert.equal(await domainRow.evaluate((el) => el.classList.contains('wk-item--warn')), true, `${layout.label}: domain-events row is warn`);
    assert.equal(await domainRow.evaluate((el) => el.classList.contains('wk-item--live')), false, `${layout.label}: domain-events row is NOT live`);
    const domainRowText = await domainRow.innerText();
    assert.match(domainRowText, /Retained dead/);
    assert.match(domainRowText, /0 err/);
    assert.match(domainRowText, /868 retained dead \(677 >24h auth\) · 0 new/);
    assert.doesNotMatch(domainRowText, /1,545|\b191\b/);

    // Drilldown separates New dead letters (0), Retained dead letters (868, not .wk-bad), Older >24h auth subset (677)
    const domainBtn = domainRow.locator('button.wk-row');
    await domainBtn.click();
    await until(async () => (await domainBtn.getAttribute('aria-expanded')) === 'true', 'domain-events expanded');
    const detail = page.locator('#wk-detail-domain-events');
    const detailText = await detail.innerText();
    assert.match(detailText, /New dead letters \(last hour\)\s*0\b/);
    assert.match(detailText, /Retained dead letters \(storage\)\s*868\b/);
    assert.match(detailText, /Older \(>24h\) editor auth dead letters\s*677\b/);
    assert.match(detailText, /Subset of retained dead letters \(dead_auth\) — not added to total/);
    assert.equal(await detail.locator('dd.wk-bad').count(), 0, `${layout.label}: retained-only detail has no red .wk-bad cells`);
    assert.doesNotMatch(detailText, /1,545|\b191\b/);

    await shot(page, `retained-${layout.theme}-${layout.width}`);
    await noOverflow(page, `${layout.label} retainedOnly`);
    await axe(page, { include: ['app-observability-page'], label: `${layout.label} retainedOnly` });

    if (layout.width === 1280 && layout.theme === 'dark') {
      // Needs look chip surfaces domain-events (1) for review
      await page.getByRole('button', { name: /^Needs look/ }).click();
      await until(async () => (await page.locator('.wk-item').count()) === 1, 'Needs look shows 1 retained-dead worker');

      // Overview: Failures = 0 (not red), health card is warn (not live), attention row is warn (not live)
      await page.getByRole('button', { name: 'Overview', exact: true }).click();
      const healthCard = page.locator('.obs-health');
      await healthCard.waitFor();
      assert.equal(await healthCard.evaluate((el) => el.classList.contains('obs-health--warn')), true, 'Overview health card is warn for retained-only');
      assert.equal(await healthCard.evaluate((el) => el.classList.contains('obs-health--live')), false, 'Overview health card is NOT live for retained-only');
      const attnRow = page.locator('.obs-attention__row').filter({ hasText: '868 retained dead letters in worker storage' });
      await attnRow.waitFor();
      assert.equal(await attnRow.locator('.obs-attention__dot.is-live').count(), 0, 'Overview retained-only row dot is NOT live');
      const attnText = await attnRow.innerText();
      assert.match(attnText, /Review · 868 retained/);
      assert.match(attnText, /0 new in selected range/);
      assert.match(attnText, /incl\. 677 older \(>24h\) channel editor auth failures/);
      assert.doesNotMatch(attnText, /1,545|\b191\b/);
      const overviewText = await page.locator('app-observability-page').innerText();
      assert.match(overviewText, /Failures\s*0\b/);
      assert.match(overviewText, /API 0 · chat 0 · other 0/);
      assert.equal(await page.locator('.obs-metric--bad').count(), 0, 'Overview Failures card is NOT red for retained-only');

      // Switch to TS retained-only fallback -> warn, 0 TS workers with issues, NOT live critical
      await page.getByRole('button', { name: 'Workers', exact: true }).click();
      const refreshBtn = page.getByRole('button', { name: 'Refresh', exact: true });
      await until(async () => !(await refreshBtn.isDisabled()), 'refresh ready before tsRetainedOnly');
      state.mode = 'tsRetainedOnly';
      await refreshBtn.click();
      await page.getByText(/no batch failures in the last hour · 5 retained dead in storage/).waitFor();
      assert.equal(await page.locator('.wk-status').evaluate((el) => el.classList.contains('lf-status--live')), false, 'TS retained-only banner is NOT live');
      const tsIssuesCard = page.locator('section[aria-label="TypeScript fallback worker summary"] .lf-metric').nth(1);
      assert.equal(await tsIssuesCard.evaluate((el) => el.classList.contains('wk-metric--bad')), false, 'TS retained-only issues card is NOT red');
      assert.match(await tsIssuesCard.innerText(), /TS workers with issues\s*0\b/);
      const tsRaidRow = page.locator('.wk-item').filter({ hasText: 'raid-analytics' });
      assert.equal(await tsRaidRow.evaluate((el) => el.classList.contains('wk-item--live')), false, 'TS retained-only row is NOT live');
      assert.match(await tsRaidRow.innerText(), /TS · retained dead/);
      assert.match(await tsRaidRow.innerText(), /5 retained dead · new unavailable in TS/);
    }

    view.assertClean({ unmocked: true, label: `${layout.label} retainedOnly` });
    await view.close();
  }

  // 2b. Edge regressions: missing dead_added (`duel`), new-dead-only critical (`goals`), stale dead/dead_auth (`credit-gifts`),
  //     Go supervisor restarts/process_errors, stale badge + aged success, rollback TS over stale Go, promoted EventSub,
  //     plus earlier-stall & unknown pending vs zero
  {
    const state = {
      mode: 'edge',
      grant: { role: 'owner', channels: [], services: [] },
      overviewQueries: [],
    };
    const view = await open(browser, {
      width: 1280, height: 900, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();

    // Promoted EventSub: 31 active workers (30 Go + 1 TS rollback), no Disabled by default accordion
    assert.equal(await page.locator('.wk-item').count(), 31, 'promoted EventSub included in active workers');
    assert.equal(await page.locator('.wk-disabled-group').count(), 0, 'disabled group hidden when EventSub reports');

    // Go KPI counts 3 failing Go workers: timer (restarts/proc err), goals (new dead_added=1), domain-events (item err)
    // duel (retained-only, missing dead_added) and credit-gifts (stale dead/dead_auth) are NOT counted as failing workers
    const edgeSummary = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
    assert.match(edgeSummary, /30 \/ 31/);
    assert.match(edgeSummary, /Workers with issues\s*3\b/);
    assert.match(edgeSummary, /1 new dead \(1 unavailable\)/);
    assert.match(edgeSummary, /2 restarts · 3 proc err/);
    assert.match(edgeSummary, /Retained in storage: 6 dead across 2 workers/);
    assert.doesNotMatch(edgeSummary, /677/);
    assert.doesNotMatch(edgeSummary, /\b21\b|\b30 dead\b/);

    // Banner separates 1 new dead letter vs 6 fresh retained + 1 unavailable (stale credit-gifts excluded)
    const edgeStatus = await page.locator('.wk-status').innerText();
    assert.match(edgeStatus, /1 new dead letter across 1 worker/);
    assert.match(edgeStatus, /Retained in storage: 6 dead letters across 2 workers · new-in-range counter unavailable for 1 worker/);

    assert.doesNotMatch(edgeStatus, /677/);
    // New-dead-only worker (`goals`): critical live even with 0 item/pass errors
    const goalsRow = page.locator('.wk-item').filter({ hasText: 'goals' });
    assert.equal(await goalsRow.evaluate((el) => el.classList.contains('wk-item--live')), true, 'goals new-dead-only row is live critical');
    assert.match(await goalsRow.innerText(), /New dead letters/);
    assert.match(await goalsRow.innerText(), /1 new dead/);
    assert.match(await goalsRow.innerText(), /4 retained dead/);

    // Missing dead_added worker (`duel`): warn Retained dead, NOT live, explicitly says new unavailable
    const duelRow = page.locator('.wk-item').filter({ hasText: 'duel' });
    assert.equal(await duelRow.evaluate((el) => el.classList.contains('wk-item--warn')), true, 'duel missing dead_added row is warn');
    assert.equal(await duelRow.evaluate((el) => el.classList.contains('wk-item--live')), false, 'duel missing dead_added row is NOT live');
    assert.match(await duelRow.innerText(), /Retained dead/);
    assert.match(await duelRow.innerText(), /2 retained dead · new unavailable/);
    await duelRow.locator('button.wk-row').click();
    const duelDetail = await page.locator('#wk-detail-duel').innerText();
    assert.match(duelDetail, /New dead letters \(last hour\)\s*Unavailable/);
    assert.match(duelDetail, /No current counter to confirm new dead letters in this range/);
    assert.match(duelDetail, /Retained dead letters \(storage\)\s*2\b/);

    // Stale dead + stale dead_auth (`credit-gifts`): flagged stale, excluded from fresh retained totals
    const giftsRow = page.locator('.wk-item').filter({ hasText: 'credit-gifts' });
    assert.match(await giftsRow.innerText(), /Stale gauges/);
    assert.match(await giftsRow.innerText(), /15 retained dead \(stale\) · 0 new/);
    await giftsRow.locator('button.wk-row').click();
    const giftsDetail = await page.locator('#wk-detail-credit-gifts').innerText();
    assert.match(giftsDetail, /Retained dead letters \(storage\)\s*15[\s\S]*stale/);
    assert.match(giftsDetail, /Older \(>24h\) editor auth dead letters\s*9[\s\S]*stale/);

    // Go supervisor restarts & process_errors in detail and Overview attention
    const timerRow = page.locator('.wk-item').filter({ hasText: 'timer' }).first();
    assert.match(await timerRow.innerText(), /2 restarts · 3 proc err/);
    await timerRow.locator('button.wk-row').click();
    assert.match(await page.locator('#wk-detail-timer').innerText(), /2 restarts · 3 proc errors/);

    // Stale heartbeat NOT hidden behind item errors & aged last_success_age_ms NOT shown as live
    const domainRow = page.locator('.wk-item').filter({ hasText: 'domain-events' });
    const domainText = await domainRow.innerText();
    assert.match(domainText, /2 item errors/);
    assert.match(domainText, /Stale heartbeat/);
    assert.doesNotMatch(domainText, /TS fallback/);
    assert.match(domainText, /success sample stale/);
    assert.doesNotMatch(domainText, /work 12 s ago/);
    await domainRow.locator('button.wk-row').click();
    assert.match(await page.locator('#wk-detail-domain-events').innerText(), /Stale sample \(12 s before/);

    const stalledDetail = await page.locator('#wk-detail-domain-events').innerText();
    assert.match(stalledDetail, /Stalled in last sample · current state unknown/);
    assert.doesNotMatch(stalledDetail, /Not stalled now|Recovered in latest sample/);

    // Rollback precedence: raid-analytics resolves as fresh TS instead of stale historical Go
    const raidRow = page.locator('.wk-item').filter({ hasText: 'raid-analytics' });
    assert.match(await raidRow.innerText(), /TS fallback · batch-only/);
    assert.match(await raidRow.innerText(), /fresher than stale Go/);
    await raidRow.locator('button.wk-row').click();
    assert.match(await page.locator('#wk-detail-raid-analytics').innerText(), /Fresh TS telemetry was preferred over stale historical Trio Go/);

    // Overview attention surfaces live new dead, warn retained with unavailable counter, Go supervisor restarts/process_errors, mixed coverage, and counts 1 new dead in Failures
    await page.getByRole('button', { name: 'Overview', exact: true }).click();
    await page.locator('.obs-attention__row').filter({ hasText: 'Timers worker restarted or errored' }).waitFor();
    await page.locator('.obs-attention__row').filter({ hasText: '1 new dead-letter event in workers' }).waitFor();
    const edgeRetainedAttn = page.locator('.obs-attention__row').filter({ hasText: '6 retained dead letters in worker storage' });
    await edgeRetainedAttn.waitFor();
    assert.match(await edgeRetainedAttn.innerText(), /new-in-range counter unavailable for 1 worker/);
    assert.equal(await edgeRetainedAttn.locator('.obs-attention__dot.is-live').count(), 0, 'edge retained dead row is warn, not live');
    await page.locator('.obs-attention__row').filter({ hasText: 'Mixed cron worker coverage' }).waitFor();
    assert.match(await page.locator('app-observability-page').innerText(), /API 0 · chat 0 · other 6/);
    await page.getByRole('button', { name: 'Workers', exact: true }).click();

    await noOverflow(page, 'edge dark 1280');
    await axe(page, { include: ['app-observability-page'], label: 'edge dark 1280' });

    // Switch to Scenario E: unknown pending vs zero + earlier stall prevents "reporting smoothly" + missing dead_added says unavailable
    const refreshEdge = page.getByRole('button', { name: 'Refresh', exact: true });
    await until(async () => !(await refreshEdge.isDisabled()), 'refresh ready before unknownPending switch');
    state.mode = 'unknownPending';
    await refreshEdge.click();
    await until(async () => (await page.locator('.wk-item').count()) === 30, 'switched to unknownPending');
    const upStatus = await page.locator('.wk-status').innerText();
    assert.match(upStatus, /1 stalled earlier/);
    assert.doesNotMatch(upStatus, /reporting smoothly/);
    const upSummary = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
    assert.match(upSummary, /new dead unavailable/);
    assert.match(upSummary, /Pending \(recent sample\)\s*Unknown/);
    assert.match(upSummary, /No fresh pending probes/);

    view.assertClean({ unmocked: true, label: 'edge & unknownPending' });
    await view.close();
  }

  // 3. Restricted scopes & UI filter guards
  // 3a. Channel-scoped viewer: Workers tab hidden, direct ?tab=workers falls back to Overview
  {
    const state = { mode: 'go', grant: { role: 'viewer', channels: ['123'], services: [] }, overviewQueries: [] };
    const view = await open(browser, {
      width: 390, height: 844, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    await page.getByRole('heading', { name: 'System analytics', exact: true }).waitFor();
    await page.getByText('Limited to pixelpilot').waitFor();
    assert.equal(await page.getByRole('button', { name: 'Workers', exact: true }).count(), 0, 'channel-scoped viewer must not see Workers tab');
    assert.equal(await page.locator('app-obs-workers').count(), 0, 'channel-scoped viewer must not render worker telemetry');
    view.assertClean({ unmocked: true, label: 'channel-scoped viewer' });
    await view.close();
  }

  // 3b. Service-scoped investigator without cron: Workers tab hidden, falls back to Overview
  {
    const state = { mode: 'go', grant: { role: 'investigator', channels: [], services: ['api'] }, overviewQueries: [] };
    const view = await open(browser, {
      width: 1280, height: 900, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    await page.getByRole('heading', { name: 'System analytics', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: 'Workers', exact: true }).count(), 0, 'api-only grant must not see Workers tab');
    assert.equal(await page.locator('app-obs-workers').count(), 0, 'api-only grant must not render worker telemetry');
    view.assertClean({ unmocked: true, label: 'api-only investigator' });
    await view.close();
  }

  // 3c. Service-scoped viewer WITH cron: Workers tab visible and functional
  {
    const state = { mode: 'go', grant: { role: 'viewer', channels: [], services: ['cron'] }, overviewQueries: [] };
    const view = await open(browser, {
      width: 390, height: 844, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers',
    });
    const { page } = view;
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: 'Workers', exact: true }).count(), 1, 'cron-scoped viewer sees Workers tab');
    assert.equal(await page.locator('.wk-item').count(), 30);
    view.assertClean({ unmocked: true, label: 'cron-scoped viewer' });
    await view.close();
  }

  // 3d. Owner with active channel or non-cron service filter sees clear scope message + clear action
  {
    const state = { mode: 'go', grant: { role: 'owner', channels: [], services: [] }, overviewQueries: [] };
    const view = await open(browser, {
      width: 390, height: 844, theme: 'dark',
      storage: adminSession(),
      api: createApiHandler(state),
      path: '/observability?tab=workers&channel=123',
    });
    const { page } = view;
    await page.getByText('Cron workers run system-wide, not per streamer').waitFor();
    await page.getByRole('button', { name: 'Show all channels', exact: true }).click();
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();

    await view.goto('/observability?tab=workers&service=api');
    await page.getByText('Service filter hides cron workers').waitFor();
    await page.getByRole('button', { name: 'Show Workers service', exact: true }).click();
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
    view.assertClean({ unmocked: true, label: 'UI scope filter guards' });
    await view.close();
  }
});

console.log('Admin cron workers browser check passed (Go fresh/stale/missing/overflow, TS fallback, mixed separation, restricted scopes, 320/390/1280 dark/light + WCAG 2.2 AA axe).');
