// Standalone browser check for Admin System -> Workers (/observability?tab=workers) and Maintenance (/observability?tab=maintenance).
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
  'billing-emails',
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
 * Scenario A: Fresh Trio Go telemetry covering 30 active reporting + 1 missing active
 * (`activation-reminder`) + 1 disabled (`eventsub-reconciliation`), plus:
 * - fractional bucket-average gauge (`tts-usage.active = 0.5`) and estimated TTS `backlog`
 * - `pending_min` preferred when fresher (`ai-usage-receipts`) and `pending` preferred when fresher (`chat-log-retention`)
 * - zero pending omitting stale `oldest_ms` (`follow-ledger`) + clean 0 dead / 0 dead_added
 * - stalled + watchdogs + NEW dead letters (`dead_added = 2`, `dead = 3`) + item/pass errors (`vod-clip-recommender`)
 * - 868 retained dead letters incl. 677 >24h editor auth (`dead_added = 0`) shown in Maintenance, NOT in Workers/Overview (`domain-events`)
 * - `ai-usage-backfill` double-count regression: `items=35` includes sweeps while `item_ms` has 5 handled (0 errors) -> shows 5 jobs, NOT 35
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

  // ai-usage-backfill: old window where `items` (35) includes sweep scheduling (30) + handled (5);
  // UI must compute successful handled jobs from item_ms.count - errors (5), preserving other metrics.
  rows.push(
    cw('ai-usage-backfill', 'items', { count: 6, sum: 35, average: 5.83, max: 30 }),
    cw('ai-usage-backfill', 'item_ms', { count: 5, average: 320, p50: 250, p95: 500, p99: 1000, max: 720, errors: 0 }),
    cw('ai-usage-backfill', 'wait_ms', { count: 5, average: 410, p50: 500, p95: 1000, p99: 2500, max: 1400 }),
    cw('ai-usage-backfill', 'pass_ms', { count: 6, average: 280, p50: 250, p95: 500, p99: 1000, max: 780, errors: 0 }),
    cw('ai-usage-backfill', 'pending', { lastValue: 2, max: 30, lastAt: iso(8_000) }),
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

/** Scenario C: Mixed runtime window (Go + TS-only workers) — stats & retained dead letters must NEVER be combined. */
function mixedGroups() {
  return [
    cw('tts-usage', 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
    cw('tts-usage', 'active', { lastValue: 0, lastAt: iso(8_000) }),
    cw('tts-usage', 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
    cw('tts-usage', 'pass_ms', { count: 10, average: 200, p50: 250, p95: 500, p99: 1000, max: 800, errors: 0 }),
    cw('tts-usage', 'idle_ms', { count: 5, average: 4, p50: 5, p95: 10, p99: 25, max: 12 }),
    cw('tts-usage', 'dead', { lastValue: 12, max: 12, lastAt: iso(8_000) }),
    cw('tts-usage', 'dead_added', { count: 2, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),

    cw('goals', 'heartbeat', { lastValue: 1, lastAt: iso(8_000) }),
    cw('goals', 'active', { lastValue: 1, lastAt: iso(8_000) }),
    cw('goals', 'stalled', { lastValue: 0, lastAt: iso(8_000) }),
    cw('goals', 'pass_ms', { count: 4, average: 120, p50: 100, p95: 250, p99: 500, max: 300, errors: 0 }),

    // TS-only workers with distinct numbers (99 batches, 7 errors, 5 retained dead) that must stay out of Go totals
    metric('cron', 'queue_run', 'raid_analytics.project_batch', { count: 99, average: 800, p50: 500, p95: 2500, p99: 5000, max: 6000, errors: 7 }),
    metric('cron', 'worker', 'raid_analytics.batch_channels', { count: 99, sum: 300, average: 3 }),
    metric('cron', 'worker', 'raid_analytics.dead', { lastValue: 5, max: 5, lastAt: iso(8_000) }),
    ...rt('duel', 52_000_000, 11),
  ];
}

/**
 * Scenario D: Focused edge-case regressions:
 * - retained-only Go worker missing `dead_added` (`duel`) -> healthy in Workers (new unavailable in detail), visible in Maintenance with mismatched `dead_auth` omitted
 * - new-dead-only Go worker (`goals`: `dead_added = 1`, `dead = 4`, 0 item/pass errors) -> critical live in Workers & Overview, retained shown in Maintenance
 * - stale `dead` + stale `dead_auth` (`credit-gifts`) -> NOT stale-gauge warning in Workers; flagged stale & excluded from fresh totals in Maintenance
 * - optional post-restart `last_success_age_ms` (`free-credit-reset`) with fresh core probes -> NO Stale gauges / NO Overview alert, aged history marked in detail
 * - real stale operational gauge (`widgets`: stale `pending`) -> triggers Stale gauges in Workers & Overview
 * - `ai-usage-backfill` double-count + error subtraction (`items=55`, `item_ms.count=5`, `errors=2` -> 3 jobs)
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
  // Stale dead + stale dead_auth (`credit-gifts`) -> shown as stale in Maintenance, excluded from fresh retained totals
  rows.push(
    cw('credit-gifts', 'dead', { lastValue: 15, max: 15, lastAt: iso(180_000) }),
    cw('credit-gifts', 'dead_auth', { lastValue: 9, max: 9, lastAt: iso(180_000) }),
    cw('credit-gifts', 'dead_added', { count: 3, sum: 0, average: 0, lastValue: 0, lastAt: iso(8_000) }),
  );
  // Optional post-restart `last_success_age_ms` (`free-credit-reset`): core probes fresh -> must NOT trigger Stale gauges / Overview alert
  rows.push(
    cw('free-credit-reset', 'last_success_age_ms', { lastValue: 18_000, lastAt: iso(900_000) }),
  );
  // Real stale operational gauge (`widgets`: stale `pending`) -> MUST still trigger Stale gauges in Workers & Overview
  rows.push(
    cw('widgets', 'pending', { lastValue: 7, max: 10, lastAt: iso(180_000) }),
  );
  // ai-usage-backfill double-count + error subtraction (`items=55`, `item_ms.count=5`, `errors=2` -> 3 jobs completed)
  rows.push(
    cw('ai-usage-backfill', 'items', { count: 6, sum: 55, average: 9.17, max: 50 }),
    cw('ai-usage-backfill', 'item_ms', { count: 5, average: 410, p50: 250, p95: 1000, p99: 2500, max: 1200, errors: 2 }),
    cw('ai-usage-backfill', 'pass_ms', { count: 6, average: 450, p50: 500, p95: 1000, p99: 2500, max: 1400, errors: 0 }),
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
 * across a completely healthy 31-worker Go fleet -> visible for review without critical alarm or new-failure counts.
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
 * Scenario E: All 31 Go workers reporting with NO pending probes, NO dead probes, 1 earlier stall (`goals`),
 * and `ai-usage-backfill` sweep-only (`items=30`, `pass_ms=1`, NO `item_ms`)
 * -> must NOT claim reporting smoothly, must show Pending = Unknown (not 0), Maintenance = Unavailable (not 0),
 * and must NOT show 30 scheduled jobs as completed.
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
  rows.push(
    cw('ai-usage-backfill', 'items', { count: 1, sum: 30, average: 30, max: 30 }),
    cw('ai-usage-backfill', 'pass_ms', { count: 1, average: 210, p50: 250, p95: 500, p99: 500, max: 210, errors: 0 }),
  );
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
      return reply(200, makeOverview(state.groups ?? raw, minutes, query));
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
    await page.getByText('30 / 31').waitFor();

    // Critical status banner & exact live failure counts (NO retained dead-letter stock or review alerts in Workers)
    const statusText = await page.locator('.wk-status').innerText();
    assert.match(statusText, /1 worker needs immediate attention/);
    assert.match(statusText, /1 stalled/);
    assert.match(statusText, /2 watchdog expirations/);
    assert.match(statusText, /2 new dead letters across 1 worker/);
    assert.doesNotMatch(statusText, /Retained in storage|871|868|677|1,545|1,548|\b191\b/);

    // Verify 31 active workers rendered, EventSub disabled shown separately
    assert.equal(await page.locator('.wk-item').count(), 31, `${layout.label}: 31 active workers`);
    await page.getByText('Disabled by default (1)').waitFor();

    // Verify default Attention sort puts stalled vod-clip-recommender first and keeps item/pass errors & new dead actionable without retained stock
    const firstRow = await page.locator('.wk-item').first().innerText();
    assert.match(firstRow, /VOD clip recommender/);
    assert.match(firstRow, /Stalled/);
    assert.match(firstRow, /2 watchdogs · 2 new dead/);
    assert.match(firstRow, /4 item · 1 pass/);
    assert.doesNotMatch(firstRow, /\b5 err\b|retained dead/);

    // Verify domain-events retained-only dead letters (868 incl. 677 >24h auth, 0 new) stay healthy Idle in Workers (moved to Maintenance)
    const domainScenarioARow = page.locator('.wk-item').filter({ hasText: 'domain-events' });
    assert.equal(await domainScenarioARow.evaluate((el) => el.classList.contains('wk-item--warn')), false, 'domain-events retained-only row is NOT warn in Workers');
    assert.equal(await domainScenarioARow.evaluate((el) => el.classList.contains('wk-item--live')), false, 'domain-events retained-only row is NOT live in Workers');
    const domainScenarioAText = await domainScenarioARow.innerText();
    assert.match(domainScenarioAText, /Idle/);
    assert.match(domainScenarioAText, /0 err/);
    assert.doesNotMatch(domainScenarioAText, /Retained dead|retained dead|868|677|1,545|\b191\b/);

    // Verify ai-usage-backfill double-count regression: item_ms (5 - 0 = 5 jobs), NOT items sum (35 jobs), while preserving other metrics
    const backfillRow = page.locator('.wk-item').filter({ hasText: 'ai-usage-backfill' });
    const backfillText = await backfillRow.innerText();
    assert.match(backfillText, /5 jobs/);
    assert.doesNotMatch(backfillText, /35 jobs/);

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

    // Touch target >= 44px check on filter chips, sort buttons, and quiet Maintenance link
    if (layout.width === 320 && layout.theme === 'dark') {
      const chipBox = await page.locator('.wk-chips button.lf-chip').first().boundingBox();
      assert.ok(chipBox && chipBox.height >= 44, `filter chip touch target >= 44px (got ${chipBox?.height})`);
      const sortBox = await page.locator('.wk-sort button').first().boundingBox();
      assert.ok(sortBox && sortBox.height >= 44, `sort button touch target >= 44px (got ${sortBox?.height})`);
      const maintLinkBox = await page.locator('button.wk-maint-btn').boundingBox();
      assert.ok(maintLinkBox && maintLinkBox.height >= 44, `quiet Maintenance button touch target >= 44px (got ${maintLinkBox?.height})`);
    }

    // Quiet Maintenance link opens read-only Maintenance tab at every 320/390/1280 dark & light layout
    {
      await page.locator('button.wk-maint-btn').press('Enter');
      await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();
      assert.equal(await page.evaluate(() => document.activeElement?.id), 'obs-tab-maintenance');
      assert.equal(new URL(page.url()).searchParams.get('tab'), 'maintenance', `${layout.label}: URL updated to tab=maintenance`);
      const maintText = await page.locator('app-obs-maintenance').innerText();
      assert.match(maintText, /871 retained dead letters in Trio Go storage/);
      assert.match(maintText, /Includes 677 older \(>24h\) channel editor authorization failures \(subset, not added to total\)/);
      assert.match(maintText, /no replay or deletion/i);
      assert.doesNotMatch(maintText, /1,545|1,548|\b191\b/);
      assert.equal(await page.locator('app-obs-maintenance button').filter({ hasText: /replay|delete|purge|clear/i }).count(), 0, 'Maintenance has zero replay/delete buttons');
      if (layout.width === 320 && layout.theme === 'dark') {
        const jumpBox = await page.locator('.mn-jump-btn').first().boundingBox();
        assert.ok(jumpBox && jumpBox.height >= 44, `Maintenance Workers jump button >= 44px (got ${jumpBox?.height})`);
      }
      await noOverflow(page, `${layout.label} Maintenance Go`);
      await axe(page, { include: ['app-observability-page'], label: `${layout.label} Maintenance Go` });
      if ([320, 390, 1280].includes(layout.width)) {
        await shot(page, `cron-maintenance-${layout.theme}-${layout.width}-go`, { fullPage: true });
      }
      await page.getByRole('button', { name: 'Workers', exact: true }).click();
      await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
    }

    // Keyboard interaction + a11y DOM checks + desktop timing labels + Overview deduplication on 1280 dark
    if (layout.width === 1280 && layout.theme === 'dark') {
      // Fleet issues KPI uses affected failing workers count (1), keeps new dead actionable, omits retained dead stock
      const goSummaryText = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
      assert.match(goSummaryText, /Workers with issues\s*1\b/);
      assert.match(goSummaryText, /2 new dead/);
      assert.match(goSummaryText, /4 item err · 1 pass err/);
      assert.match(goSummaryText, /~185 TTS est\. \(separate\)/);
      assert.doesNotMatch(goSummaryText, /Retained in storage|871|868|677|1,545|1,548|\b191\b/);

      // Check ai-usage-backfill drilldown: 5 jobs handled successfully (not 35), other metrics preserved
      const backfillBtn = backfillRow.locator('button.wk-row');
      await backfillBtn.click();
      await until(async () => (await backfillBtn.getAttribute('aria-expanded')) === 'true', 'ai-usage-backfill expanded');
      const backfillDetail = await page.locator('#wk-detail-ai-usage-backfill').innerText();
      assert.match(backfillDetail, /5 jobs handled successfully/);
      assert.match(backfillDetail, /derived from item_ms to exclude sweep scheduling/);
      assert.match(backfillDetail, /Busy \/ failed pass/);
      assert.match(backfillDetail, /Item wait delay/);
      assert.doesNotMatch(backfillDetail, /35 jobs/);

      // Re-open tts-usage so keyboard collapse test below exercises it
      await ttsBtn.click();
      await until(async () => (await ttsBtn.getAttribute('aria-expanded')) === 'true', 'tts-usage re-expanded');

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

      // Overview deduplicates compat queue_run (77), keeps live new dead & custom Go failures (4), omits retained dead review alerts, and alerts on stale/missing
      await page.getByRole('button', { name: 'Overview', exact: true }).click();
      await page.locator('.obs-attention__row').filter({ hasText: 'VOD clip recommender worker is stalled' }).waitFor();
      await page.locator('.obs-attention__row').filter({ hasText: '2 worker watchdog expirations' }).waitFor();
      const newDeadAttn = page.locator('.obs-attention__row').filter({ hasText: '2 new dead-letter events in workers' });
      await newDeadAttn.waitFor();
      assert.equal(await newDeadAttn.locator('.obs-attention__dot.is-live').count(), 1, 'new dead letters are live critical on Overview');
      assert.equal(await page.locator('.obs-attention__row').filter({ hasText: /retained dead/i }).count(), 0, 'Overview must NOT show retained dead-letter alerts');
      await page.locator('.obs-attention__row').filter({ hasText: 'stale or missing telemetry' }).waitFor();
      const overviewText = await page.locator('app-observability-page').innerText();
      assert.doesNotMatch(overviewText, /77 background jobs failed/);
      assert.doesNotMatch(overviewText, /871|868|677|1,545|1,548|\b191\b/);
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
      await page.getByText('3 / 31').waitFor();
      const raidBtn = page.locator('.wk-item').filter({ hasText: 'raid-analytics' }).locator('button.wk-row');
      await raidBtn.click();
      await until(async () => (await raidBtn.getAttribute('aria-expanded')) === 'true', 'TS raid-analytics expanded');
      const raidDetail = await page.locator('#wk-detail-raid-analytics').innerText();
      assert.match(raidDetail, /Batch-only coverage \(TypeScript fallback\)/);
      assert.match(raidDetail, /160 channels/);
      assert.match(raidDetail, /raid_analytics\.project_batch/);
      assert.doesNotMatch(raidDetail, /Retained dead letters/);
      assert.match(raidDetail, /not measured in TypeScript/);
      assert.match(raidDetail, /Event loop p99/);
      assert.doesNotMatch(raidDetail, /Item duration/);
      assert.doesNotMatch(raidDetail, /^Idle pass$/m);
      assert.equal(await page.locator('#wk-detail-raid-analytics .wk-timings li').count(), 1);
      const tsSummaryText = await page.locator('section[aria-label="TypeScript fallback worker summary"]').innerText();
      assert.doesNotMatch(tsSummaryText, /Retained in storage/);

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

  // 2. Mixed runtime window: Go and TS totals & Maintenance retained dead letters strictly separated, never combined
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
    assert.match(goSummary, /2 \/ 31/);
    assert.match(goSummary, /\b14\b/); // 10 + 4 Go busy passes; NOT 14 + 99 = 113
    assert.doesNotMatch(goSummary, /113/);
    const tsStrip = await page.locator('.wk-ts-strip').innerText();
    assert.match(tsStrip, /99 combined batch passes/);
    assert.match(tsStrip, /7 batch failures/);
    assert.doesNotMatch(tsStrip, /retained dead/);

    const mixedStatus = await page.locator('.wk-status').innerText();
    assert.match(mixedStatus, /Mixed runtime coverage/);
    assert.match(mixedStatus, /TS 7 failed batches/);
    assert.doesNotMatch(mixedStatus, /reporting smoothly|retained dead/i);

    await page.getByRole('button', { name: /^Trio Go/ }).click();
    await until(async () => (await page.locator('.wk-item').count()) === 2, 'mixed Go chip shows 2');
    await page.getByRole('button', { name: /^TS fallback/ }).click();
    await until(async () => (await page.locator('.wk-item').count()) === 2, 'mixed TS chip shows 2');
    await axe(page, { include: ['app-observability-page'], label: 'mixed dark 1280' });

    // Maintenance keeps Go (12) and TS (5) retained dead letters strictly separate (never 17)
    await page.getByRole('button', { name: 'Maintenance', exact: true }).click();
    await page.locator('.mn-mixed-note').waitFor();
    const mixedMaintText = await page.locator('app-obs-maintenance').innerText();
    const mixedMaintHeader = await page.locator('app-obs-maintenance .mn-status').innerText();
    const mixedMaintSummary = await page.locator('section[aria-label="Trio Go retained dead-letter summary"]').innerText();
    assert.match(mixedMaintText, /12 retained dead letters in Trio Go storage/);
    assert.match(mixedMaintText, /TypeScript fallback \(separate\): 5 retained across 1 worker/);
    assert.match(mixedMaintText, /TypeScript fallback retained dead letters \(separate\)/);
    assert.doesNotMatch(`${mixedMaintHeader}\n${mixedMaintSummary}`, /\b17\b/);
    await axe(page, { include: ['app-observability-page'], label: 'mixed maintenance dark 1280' });
    await page.getByRole('button', { name: 'Workers', exact: true }).click();
    await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();

    // Switching from mixed (with TS filter active) to Go-only normalizes obsolete mixed filter back to Active
    const refreshMixed = page.getByRole('button', { name: 'Refresh', exact: true });
    await until(async () => !(await refreshMixed.isDisabled()), 'refresh ready before mixed->go switch');
    state.mode = 'go';
    await refreshMixed.click();
    await until(async () => (await page.locator('.wk-item').count()) === 31, 'obsolete mixed ts filter normalized on Go switch');
    assert.equal(await page.locator('.wk-chips').getByRole('button', { name: /^Active/ }).getAttribute('aria-pressed'), 'true');
    view.assertClean({ unmocked: true, label: 'mixed' });
    await view.close();
  }

  // 2a. Production 868 retained / 677 >24h editor auth / 0 new case across mobile & desktop (dark + light):
  //     Workers & Overview stay completely healthy (no retained counts/review alerts/Needs look),
  //     Maintenance shows read-only retained stock + >24h subset (never added/subtracted), and TS retained-only stays separate.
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
    await page.getByText('31 / 31').waitFor();

    // Banner is green ok (NOT warn, NOT live) and omits retained storage counts
    const banner = page.locator('.wk-status');
    assert.equal(await banner.evaluate((el) => el.classList.contains('lf-status--ok')), true, `${layout.label}: retained-only Workers banner is ok`);
    assert.equal(await banner.evaluate((el) => el.classList.contains('lf-status--warn') || el.classList.contains('lf-status--live')), false, `${layout.label}: retained-only Workers banner is NOT warn/live`);
    const bannerText = await banner.innerText();
    assert.match(bannerText, /All 31 active Trio Go workers are reporting smoothly/);
    assert.doesNotMatch(bannerText, /868|677|retained dead|1,545|\b191\b/i);

    // KPI: Workers with issues = 0 (not red), 0 new dead, NO retained storage note
    const issuesCard = page.locator('section[aria-label="Trio Go worker summary"] .lf-metric').nth(1);
    assert.equal(await issuesCard.evaluate((el) => el.classList.contains('wk-metric--bad')), false, `${layout.label}: Workers with issues is NOT red for retained-only`);
    const issuesText = await issuesCard.innerText();
    assert.match(issuesText, /Workers with issues\s*0\b/);
    assert.match(issuesText, /0 new dead/);
    assert.doesNotMatch(issuesText, /Retained in storage|868|677|1,545|\b191\b/);

    // domain-events row: healthy ok Idle (NOT warn, NOT live), 0 err, NO retained counts
    const domainRow = page.locator('.wk-item').filter({ hasText: 'domain-events' });
    assert.equal(await domainRow.evaluate((el) => el.classList.contains('wk-item--warn')), false, `${layout.label}: domain-events retained-only row is NOT warn`);
    assert.equal(await domainRow.evaluate((el) => el.classList.contains('wk-item--live')), false, `${layout.label}: domain-events retained-only row is NOT live`);
    const domainRowText = await domainRow.innerText();
    assert.match(domainRowText, /Idle/);
    assert.match(domainRowText, /0 err/);
    assert.doesNotMatch(domainRowText, /Retained dead|retained dead|868|677|1,545|\b191\b/);

    // Drilldown shows New dead letters (0), NO retained counts, NO .wk-bad
    const domainBtn = domainRow.locator('button.wk-row');
    await domainBtn.click();
    await until(async () => (await domainBtn.getAttribute('aria-expanded')) === 'true', 'domain-events expanded');
    const detail = page.locator('#wk-detail-domain-events');
    const detailText = await detail.innerText();
    assert.match(detailText, /New dead letters \(last hour\)\s*0\b/);
    assert.doesNotMatch(detailText, /Retained dead letters|Older \(>24h\)|868|677|1,545|\b191\b/);
    assert.equal(await detail.locator('dd.wk-bad').count(), 0, `${layout.label}: retained-only detail has no red .wk-bad cells`);

    // Navigate via quiet Maintenance button -> Maintenance shows 868 retained + 677 >24h subset (not added) + read-only notice
    await page.locator('button.wk-maint-btn').click();
    await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();
    const maintText = await page.locator('app-obs-maintenance').innerText();
    assert.match(maintText, /868 retained dead letters in Trio Go storage/);
    assert.match(maintText, /Includes 677 older \(>24h\) channel editor authorization failures \(subset, not added to total\)/);
    assert.match(maintText, /Read-only/);
    assert.match(maintText, /no replay or deletion/i);
    assert.match(maintText, /Domain events/);
    assert.match(maintText, /subset of retained · not added/);
    assert.match(maintText, /Follow ledger/);
    assert.doesNotMatch(maintText, /1,545|\b191\b/);

    await shot(page, `retained-maintenance-${layout.theme}-${layout.width}`);
    await noOverflow(page, `${layout.label} retainedOnly Maintenance`);
    await axe(page, { include: ['app-observability-page'], label: `${layout.label} retainedOnly Maintenance` });

    if (layout.width === 1280 && layout.theme === 'dark') {
      // Jump from Maintenance worker row back into Workers with domain-events expanded
      await page.getByRole('button', { name: 'Open Domain events in Workers', exact: true }).press('Enter');
      await page.getByRole('heading', { name: 'Cron workers', exact: true }).waitFor();
      assert.equal(await page.evaluate(() => document.activeElement?.id), 'obs-tab-workers');
      assert.equal(new URL(page.url()).searchParams.get('tab'), 'workers');
      assert.equal(new URL(page.url()).searchParams.get('worker'), 'domain-events');

      // Needs look chip has 0 workers for retained-only dead letters
      await page.getByRole('button', { name: /^Needs look/ }).click();
      await until(async () => (await page.locator('.wk-item').count()) === 0, 'Needs look shows 0 for retained-only dead letters');

      // Overview: Failures = 0 (not red), health card is ok (Everything looks healthy), zero attention rows
      await page.getByRole('button', { name: 'Overview', exact: true }).click();
      const healthCard = page.locator('.obs-health');
      await healthCard.waitFor();
      assert.equal(await healthCard.evaluate((el) => el.classList.contains('obs-health--ok')), true, 'Overview health card is ok for retained-only');
      assert.equal(await healthCard.evaluate((el) => el.classList.contains('obs-health--warn') || el.classList.contains('obs-health--live')), false, 'Overview health card is NOT warn/live for retained-only');
      assert.equal(await page.locator('.obs-attention__row').count(), 0, 'Overview has zero attention items for retained-only');
      const overviewText = await page.locator('app-observability-page').innerText();
      assert.match(overviewText, /Everything looks healthy/);
      assert.match(overviewText, /Failures\s*0\b/);
      assert.match(overviewText, /API 0 · chat 0 · other 0/);
      assert.doesNotMatch(overviewText, /868|677|retained dead/i);
      assert.equal(await page.locator('.obs-metric--bad').count(), 0, 'Overview Failures card is NOT red for retained-only');

      // Switch to TS retained-only fallback -> Workers stays calm (0 TS issues, 0 Needs look, no TS retained dead status), Maintenance shows 5 retained TS
      await page.getByRole('button', { name: 'Workers', exact: true }).click();
      const refreshBtn = page.getByRole('button', { name: 'Refresh', exact: true });
      await until(async () => !(await refreshBtn.isDisabled()), 'refresh ready before tsRetainedOnly');
      state.mode = 'tsRetainedOnly';
      await refreshBtn.click();
      await page.getByText(/Showing TypeScript fallback \(31 of 31 active workers\)/).waitFor();
      assert.equal(await page.locator('.wk-status').evaluate((el) => el.classList.contains('lf-status--muted')), true, 'TS retained-only banner is muted');
      const tsIssuesCard = page.locator('section[aria-label="TypeScript fallback worker summary"] .lf-metric').nth(1);
      assert.equal(await tsIssuesCard.evaluate((el) => el.classList.contains('wk-metric--bad')), false, 'TS retained-only issues card is NOT red');
      assert.match(await tsIssuesCard.innerText(), /TS workers with issues\s*0\b/);
      await page.getByRole('button', { name: /^Active/ }).click();
      const tsRaidRow = page.locator('.wk-item').filter({ hasText: 'raid-analytics' });
      assert.equal(await tsRaidRow.evaluate((el) => el.classList.contains('wk-item--warn') || el.classList.contains('wk-item--live')), false, 'TS retained-only row is NOT warn/live');
      assert.match(await tsRaidRow.innerText(), /TS · batch-only/);
      assert.doesNotMatch(await tsRaidRow.innerText(), /retained dead/i);
      await page.getByRole('button', { name: /^Needs look/ }).click();
      await until(async () => (await page.locator('.wk-item').count()) === 0, 'TS retained-only has 0 in Needs look');

      await page.getByRole('button', { name: 'Maintenance', exact: true }).click();
      const tsMaintText = await page.locator('app-obs-maintenance').innerText();
      assert.match(tsMaintText, /5 retained dead letters in TypeScript fallback storage/);
      assert.match(tsMaintText, /TypeScript fallback retained dead letters \(separate\)/);
      assert.match(tsMaintText, /Not measured/);
      assert.match(tsMaintText, /no replay or deletion/i);
      await axe(page, { include: ['app-observability-page'], label: 'tsRetainedOnly maintenance dark 1280' });
    }

    view.assertClean({ unmocked: true, label: `${layout.label} retainedOnly` });
    await view.close();
  }

  // 2b. Edge regressions: missing dead_added (`duel`), new-dead-only critical (`goals`), stale dead/dead_auth (`credit-gifts`),
  //     stale optional `last_success_age_ms` (`free-credit-reset`), real stale gauge (`widgets`), `ai-usage-backfill` double-count + error subtraction,
  //     Go supervisor restarts/process_errors, stale badge + aged success, rollback TS over stale Go, promoted EventSub,
  //     plus earlier-stall & unknown pending/unavailable maintenance & sweep-only backfill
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

    // Promoted EventSub: 32 active workers (31 Go + 1 TS rollback), no Disabled by default accordion
    assert.equal(await page.locator('.wk-item').count(), 32, 'promoted EventSub included in active workers');
    assert.equal(await page.locator('.wk-disabled-group').count(), 0, 'disabled group hidden when EventSub reports');

    // Go KPI counts 4 failing Go workers: timer (restarts/proc err), goals (new dead_added=1), domain-events (item err), ai-usage-backfill (item err)
    // duel (retained-only, missing dead_added), credit-gifts (stale dead), and free-credit-reset (stale optional last_success_age_ms) are NOT failing/stale
    const edgeSummary = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
    assert.match(edgeSummary, /31 \/ 32/);
    assert.match(edgeSummary, /Workers with issues\s*4\b/);
    assert.match(edgeSummary, /1 new dead/);
    assert.match(edgeSummary, /2 restarts · 3 proc err/);
    assert.doesNotMatch(edgeSummary, /Retained in storage|677|\b21\b|\b30 dead\b/);

    // Banner keeps 1 new dead letter live critical and omits retained dead counts
    const edgeStatus = await page.locator('.wk-status').innerText();
    assert.match(edgeStatus, /1 new dead letter across 1 worker/);
    assert.doesNotMatch(edgeStatus, /Retained in storage|677/);

    // New-dead-only worker (`goals`): critical live even with 0 item/pass errors, no retained count on Workers row
    const goalsRow = page.locator('.wk-item').filter({ hasText: 'goals' });
    assert.equal(await goalsRow.evaluate((el) => el.classList.contains('wk-item--live')), true, 'goals new-dead-only row is live critical');
    assert.match(await goalsRow.innerText(), /New dead letters/);
    assert.match(await goalsRow.innerText(), /1 new dead/);
    assert.doesNotMatch(await goalsRow.innerText(), /retained dead/);

    // Missing dead_added + retained-only worker (`duel`): healthy Idle in Workers (NO warn/live/retained count), detail says New dead letters Unavailable
    const duelRow = page.locator('.wk-item').filter({ hasText: 'duel' });
    assert.equal(await duelRow.evaluate((el) => el.classList.contains('wk-item--warn') || el.classList.contains('wk-item--live')), false, 'duel retained-only row is NOT warn/live in Workers');
    assert.match(await duelRow.innerText(), /Idle/);
    assert.doesNotMatch(await duelRow.innerText(), /Retained dead|retained dead|677/);
    await duelRow.locator('button.wk-row').click();
    const duelDetail = await page.locator('#wk-detail-duel').innerText();
    assert.match(duelDetail, /New dead letters \(last hour\)\s*Unavailable/);
    assert.match(duelDetail, /No current counter to confirm new dead letters in this range/);
    assert.doesNotMatch(duelDetail, /Retained dead letters|677/);

    // Stale dead + stale dead_auth (`credit-gifts`): NOT a Stale gauges warning in Workers (moved to Maintenance)
    const giftsRow = page.locator('.wk-item').filter({ hasText: 'credit-gifts' });
    assert.equal(await giftsRow.evaluate((el) => el.classList.contains('wk-item--warn') || el.classList.contains('wk-item--live')), false, 'credit-gifts stale-dead-only row is NOT warn in Workers');
    assert.doesNotMatch(await giftsRow.innerText(), /Stale gauges|retained dead/);

    // Optional post-restart `last_success_age_ms` (`free-credit-reset`): core probes fresh -> stays healthy Idle, NOT Stale gauges, aged history marked in detail
    const resetRow = page.locator('.wk-item').filter({ hasText: 'free-credit-reset' });
    assert.equal(await resetRow.evaluate((el) => el.classList.contains('wk-item--warn') || el.classList.contains('wk-item--live')), false, 'free-credit-reset optional aged last_success_age_ms is NOT warn');
    const resetText = await resetRow.innerText();
    assert.match(resetText, /Idle/);
    assert.match(resetText, /success history aged/);
    assert.doesNotMatch(resetText, /Stale gauges|work 18 s ago/);
    await resetRow.locator('button.wk-row').click();
    const resetDetail = await page.locator('#wk-detail-free-credit-reset').innerText();
    assert.match(resetDetail, /Aged history \(18 s before/);
    assert.match(resetDetail, /optional after restart, does not mark worker stale/);

    // Real stale operational gauge (`widgets`: stale `pending`) -> STILL triggers Stale gauges warning
    const widgetsRow = page.locator('.wk-item').filter({ hasText: 'widgets' });
    assert.equal(await widgetsRow.evaluate((el) => el.classList.contains('wk-item--warn')), true, 'widgets real stale pending gauge IS warn');
    assert.match(await widgetsRow.innerText(), /Stale gauges/);

    // ai-usage-backfill double-count + error subtraction (`items=55`, `item_ms.count=5`, `errors=2` -> 3 jobs)
    const edgeBackfillRow = page.locator('.wk-item').filter({ hasText: 'ai-usage-backfill' });
    const edgeBackfillText = await edgeBackfillRow.innerText();
    assert.match(edgeBackfillText, /3 jobs/);
    assert.match(edgeBackfillText, /2 item errors/);
    assert.doesNotMatch(edgeBackfillText, /55 jobs|5 jobs/);
    await edgeBackfillRow.locator('button.wk-row').click();
    const edgeBackfillDetail = await page.locator('#wk-detail-ai-usage-backfill').innerText();
    assert.match(edgeBackfillDetail, /3 jobs handled successfully \(5 timed attempts · 2 failed/);
    assert.doesNotMatch(edgeBackfillDetail, /55 jobs/);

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

    // Maintenance in edge scenario: fresh retained = 6 (goals 4 + duel 2), stale credit-gifts (15 dead, 9 auth) flagged stale & excluded, mismatched duel dead_auth (677) omitted
    await page.getByRole('button', { name: 'Maintenance', exact: true }).click();
    await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();
    const edgeMaintText = await page.locator('app-obs-maintenance').innerText();
    const edgeMaintHeader = await page.locator('app-obs-maintenance .mn-status').innerText();
    const edgeMaintSummary = await page.locator('section[aria-label="Trio Go retained dead-letter summary"]').innerText();
    assert.match(edgeMaintText, /6 retained dead letters in Trio Go storage/);
    assert.match(edgeMaintText, /1 Go worker has a stale dead-letter gauge \(excluded from fresh totals\)/);
    assert.doesNotMatch(edgeMaintText, /677/);
    assert.doesNotMatch(`${edgeMaintHeader}\n${edgeMaintSummary}`, /\b21\b/);
    const duelMaintRow = page.locator('.mn-row').filter({ hasText: 'duel' });
    assert.match(await duelMaintRow.innerText(), /stale\/mismatched probe \(omitted\)/);
    assert.match(await duelMaintRow.innerText(), /no fresh dead_added counter/);
    const giftsMaintRow = page.locator('.mn-row').filter({ hasText: 'credit-gifts' });
    assert.match(await giftsMaintRow.innerText(), /Stale sample/);
    assert.match(await giftsMaintRow.innerText(), /15[\s\S]*stale · excluded from fresh total/);
    assert.match(await giftsMaintRow.innerText(), /9 \(stale\)/);
    await axe(page, { include: ['app-observability-page'], label: 'edge maintenance dark 1280' });

    // Overview attention: live new dead, Go supervisor restarts/process_errors, real stale heartbeat + real stale gauge (NOT optional last_success_age_ms), NO retained dead alert, Failures = 8
    await page.getByRole('button', { name: 'Overview', exact: true }).click();
    await page.locator('.obs-attention__row').filter({ hasText: 'Timers worker restarted or errored' }).waitFor();
    await page.locator('.obs-attention__row').filter({ hasText: '1 new dead-letter event in workers' }).waitFor();
    assert.equal(await page.locator('.obs-attention__row').filter({ hasText: /retained dead/i }).count(), 0, 'edge Overview omits retained dead alerts');
    const edgeStaleAttn = page.locator('.obs-attention__row').filter({ hasText: '2 cron workers have stale or missing telemetry' });
    await edgeStaleAttn.waitFor();
    const edgeStaleText = await edgeStaleAttn.innerText();
    assert.match(edgeStaleText, /1 stale heartbeat · 1 stale gauges/);
    assert.doesNotMatch(edgeStaleText, /Free credit reset|Credit gifts/);
    await page.locator('.obs-attention__row').filter({ hasText: 'Mixed cron worker coverage' }).waitFor();
    assert.match(await page.locator('app-observability-page').innerText(), /API 0 · chat 0 · other 8/);
    await page.getByRole('button', { name: 'Workers', exact: true }).click();

    await noOverflow(page, 'edge dark 1280');
    await axe(page, { include: ['app-observability-page'], label: 'edge dark 1280' });

    // Switch to Scenario E: unknown pending vs zero + earlier stall prevents "reporting smoothly" + sweep-only backfill does NOT show 30 completed + Maintenance shows Unavailable (not 0)
    const refreshEdge = page.getByRole('button', { name: 'Refresh', exact: true });
    await until(async () => !(await refreshEdge.isDisabled()), 'refresh ready before unknownPending switch');
    state.mode = 'unknownPending';
    await refreshEdge.click();
    await until(async () => (await page.locator('.wk-item').count()) === 31, 'switched to unknownPending');
    const upStatus = await page.locator('.wk-status').innerText();
    assert.match(upStatus, /1 stalled earlier/);
    assert.doesNotMatch(upStatus, /reporting smoothly/);
    const upSummary = await page.locator('section[aria-label="Trio Go worker summary"]').innerText();
    assert.match(upSummary, /new dead unavailable/);
    assert.match(upSummary, /Pending \(recent sample\)\s*Unknown/);
    assert.match(upSummary, /No fresh pending probes/);

    // Sweep-only ai-usage-backfill (items=30, pass_ms=1, NO item_ms) must NOT show 30 jobs completed
    const sweepBackfillRow = page.locator('.wk-item').filter({ hasText: 'ai-usage-backfill' });
    assert.doesNotMatch(await sweepBackfillRow.innerText(), /30 jobs/);
    await sweepBackfillRow.locator('button.wk-row').click();
    const sweepDetail = await page.locator('#wk-detail-ai-usage-backfill').innerText();
    assert.match(sweepDetail, /No completed backfill jobs timed \(item_ms\); sweep scheduling is not counted as completed work/);
    assert.doesNotMatch(sweepDetail, /30 jobs/);

    // Maintenance shows accurate Unavailable (NOT 0) when zero dead-letter probes exist
    await page.getByRole('button', { name: 'Maintenance', exact: true }).click();
    const unavailMaintText = await page.locator('app-obs-maintenance').innerText();
    assert.match(unavailMaintText, /Retained dead-letter storage unavailable in the last hour/);
    assert.match(unavailMaintText, /Retained in storage \(Go\)\s*Unavailable/);
    assert.match(unavailMaintText, /No retained dead-letter gauges reported/);
    assert.match(unavailMaintText, /zero retained stock cannot be confirmed/i);

    view.assertClean({ unmocked: true, label: 'edge & unknownPending' });
    await view.close();
  }

  // A fresh zero is valid, but cannot speak for an older or missing total.
  {
    const groups = [
      ...retainedOnlyGroups().filter(row => !row.name.includes('.dead')),
      cw('domain-events', 'dead', { lastValue: 0 }),
      cw('domain-events', 'dead_auth', { lastValue: 0 }),
      cw('domain-events', 'dead_added', { lastValue: 0 }),
      cw('stream-memory', 'dead', { lastValue: 134, lastAt: iso(180_000) }),
    ];
    const state = { groups, grant: { role: 'owner', channels: [], services: [] }, overviewQueries: [] };
    const view = await open(browser, { width: 320, theme: 'dark', storage: adminSession(),
      api: createApiHandler(state), path: '/observability?tab=maintenance' });
    const { page } = view;
    const summary = page.locator('app-obs-maintenance .lf-metrics');
    assert.match(await summary.innerText(), /Older \(>24h\) editor auth\s*0\b/);
    assert.match(await summary.innerText(), /1 stale excluded/);
    assert.match(await page.locator('.mn-status').innerText(), /current Go samples/);
    await page.getByRole('button', { name: 'Workers', exact: true }).click();
    assert.match(await page.locator('app-obs-workers').innerText(), /0 new dead \(1 unavailable\)/);
    state.groups = groups.filter(row => !row.name.endsWith('.dead'));
    await view.goto('/observability?tab=maintenance');
    assert.match(await summary.innerText(), /Retained in storage \(Go\)\s*Unavailable/);
    assert.match(await page.locator('.mn-row').innerText(), /Total missing/);
    await noOverflow(page, 'Unavailable readings at 320px');
    view.assertClean({ unmocked: true });
    await view.close();
  }
  // 3. Restricted scopes, deep links, time filter & UI filter guards (Workers + Maintenance)
  // 3a. Channel-scoped viewer: Workers & Maintenance tabs hidden, direct ?tab=workers and ?tab=maintenance fall back to Overview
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
    assert.equal(await page.getByRole('button', { name: 'Maintenance', exact: true }).count(), 0, 'channel-scoped viewer must not see Maintenance tab');
    assert.equal(await page.locator('app-obs-workers').count(), 0, 'channel-scoped viewer must not render worker telemetry');
    await view.goto('/observability?tab=maintenance');
    await page.getByRole('heading', { name: 'System analytics', exact: true }).waitFor();
    assert.equal(await page.locator('app-obs-maintenance').count(), 0, 'channel-scoped viewer must not render Maintenance telemetry');
    view.assertClean({ unmocked: true, label: 'channel-scoped viewer' });
    await view.close();
  }

  // 3b. Service-scoped investigator without cron: Workers & Maintenance tabs hidden, fall back to Overview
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
    assert.equal(await page.getByRole('button', { name: 'Maintenance', exact: true }).count(), 0, 'api-only grant must not see Maintenance tab');
    assert.equal(await page.locator('app-obs-workers').count(), 0, 'api-only grant must not render worker telemetry');
    await view.goto('/observability?tab=maintenance');
    await page.getByRole('heading', { name: 'System analytics', exact: true }).waitFor();
    assert.equal(await page.locator('app-obs-maintenance').count(), 0, 'api-only grant must not render Maintenance telemetry');
    view.assertClean({ unmocked: true, label: 'api-only investigator' });
    await view.close();
  }

  // 3c. Service-scoped viewer WITH cron: Workers & Maintenance tabs visible, deep link ?tab=maintenance + time filter work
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
    assert.equal(await page.getByRole('button', { name: 'Maintenance', exact: true }).count(), 1, 'cron-scoped viewer sees Maintenance tab');
    assert.equal(await page.locator('.wk-item').count(), 31);

    await view.goto('/observability?tab=maintenance');
    await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: 'Maintenance', exact: true }).getAttribute('aria-pressed'), 'true');
    await page.getByRole('button', { name: 'Last 15 minutes', exact: true }).click();
    await until(() => state.overviewQueries.some((q) => q.minutes === 15), 'Maintenance time filter 15m re-queried overview');
    view.assertClean({ unmocked: true, label: 'cron-scoped viewer' });
    await view.close();
  }

  // 3d. Owner with active channel or non-cron service filter sees clear scope message + clear action on Workers and Maintenance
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

    await view.goto('/observability?tab=maintenance&channel=123');
    await page.getByText('Maintenance telemetry runs system-wide, not per streamer').waitFor();
    await page.getByRole('button', { name: 'Show all channels', exact: true }).click();
    await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();

    await view.goto('/observability?tab=maintenance&service=api');
    await page.getByText('Service filter hides cron worker maintenance').waitFor();
    await page.getByRole('button', { name: 'Show Workers service', exact: true }).click();
    await page.getByRole('heading', { name: 'Retained dead letters by worker', exact: true }).waitFor();
    view.assertClean({ unmocked: true, label: 'UI scope filter guards' });
    await view.close();
  }
});

console.log('Admin cron workers & maintenance browser check passed (Go fresh/stale/missing/overflow, optional vs real stale gauges, ai-usage-backfill double-count regression, read-only Maintenance tab, TS fallback, mixed separation, restricted scopes, 320/390/1280 dark/light + WCAG 2.2 AA axe).');
