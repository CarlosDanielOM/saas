import type { CommercialHealth, FeedCoverage, HealthReport, ProducerHealth, QueueHealth } from '../../services/growth-api.service';
import { formatNumber, plural, relativeTime } from '../../shared/format';
import { formatSeconds } from '../growth/growth-model';
import { COMMERCIAL_SOURCES, FEEDS, PRODUCERS, QUEUES, labelOf } from './insights-model';

/*
 * Client rules from the 4.5 contract. Nothing is estimated: unknown stays unknown, and dropped events
 * are shown as the best-effort count the producers measured, never as an estimated loss.
 */
export const SILENT_MS = 5 * 60_000;
export const BACKLOG_SECONDS = 5 * 60;
export const STALE_MS = 48 * 3_600_000;

const time = (value: string | null | undefined): number => (value ? Date.parse(value) : NaN);

/** Silent when the last heartbeat is more than 5 minutes before the report time, or never came. */
export function producerStatus(p: ProducerHealth, asOf: string): 'ok' | 'silent' {
  const seen = time(p.last_seen_at);
  return Number.isFinite(seen) && time(asOf) - seen <= SILENT_MS ? 'ok' : 'silent';
}

export function queueStatus(q: QueueHealth): 'ok' | 'backlog' | 'dead' {
  if (q.dead > 0) return 'dead';
  return (q.oldest_due_seconds ?? 0) > BACKLOG_SECONDS ? 'backlog' : 'ok';
}

export function commercialStatus(c: CommercialHealth): 'ok' | 'halted' | 'failing' | 'behind' | 'unknown' {
  if (c.halted) return 'halted';
  if (c.failures > 0) return 'failing';
  if (c.lag_seconds === null) return 'unknown';
  return c.lag_seconds > BACKLOG_SECONDS ? 'behind' : 'ok';
}

/**
 * Stale: normally active (at least one event a day in the preceding window) and nothing for 48 hours
 * before the report end. Quiet: nothing in this period, but it wasn't normally active either.
 */
export function feedStatus(f: FeedCoverage, to: string, days: number): 'ok' | 'stale' | 'quiet' {
  const last = time(f.last_at);
  const silentFor = Number.isFinite(last) ? time(to) - last : Infinity;
  if (f.previous_events >= days && silentFor >= STALE_MS) return 'stale';
  return f.events === 0 ? 'quiet' : 'ok';
}

export interface Problem {
  key: string;
  text: string;
  target: string;
}

/** Everything that may make the numbers low, in plain words, each pointing at its row. */
export function healthProblems(health: HealthReport | null, coverage: { feeds: FeedCoverage[]; to: string; days: number } | null): Problem[] {
  const out: Problem[] = [];
  if (health) {
    const asOf = Date.parse(health.as_of);
    for (const p of health.producers) {
      if (producerStatus(p, health.as_of) === 'ok') continue;
      const name = labelOf(PRODUCERS, p.name);
      out.push({
        key: `producer-${p.name}`,
        text: p.last_seen_at ? `${name} stopped reporting (last heartbeat ${relativeTime(p.last_seen_at, asOf)})` : `${name} has never sent a heartbeat`,
        target: `ins-producer-${p.name}`,
      });
    }
    for (const q of health.queues) {
      const name = labelOf(QUEUES, q.name);
      if (q.dead > 0) out.push({ key: `dead-${q.name}`, text: `${name}: ${plural(q.dead, 'event')} could not be delivered`, target: `ins-queue-${q.name}` });
      if ((q.oldest_due_seconds ?? 0) > BACKLOG_SECONDS) {
        out.push({ key: `backlog-${q.name}`, text: `${name}: oldest event waiting ${formatSeconds(q.oldest_due_seconds)}`, target: `ins-queue-${q.name}` });
      }
    }
    for (const c of health.commercial) {
      const status = commercialStatus(c);
      if (status === 'ok') continue;
      const name = labelOf(COMMERCIAL_SOURCES, c.source);
      out.push({
        key: `commercial-${c.source}`,
        text: status === 'halted' ? `${name} collection has stopped`
          : status === 'behind' ? `${name} are more than five minutes behind`
          : status === 'unknown' ? `Waiting for the first ${name} scan`
          : `${name} had ${plural(c.failures, 'failed send')}`,
        target: `ins-commercial-${c.source}`,
      });
    }
  }
  if (coverage) {
    for (const f of coverage.feeds) {
      if (feedStatus(f, coverage.to, coverage.days) !== 'stale') continue;
      out.push({
        key: `feed-${f.source}`,
        text: f.last_at ? `${labelOf(FEEDS, f.source)}: nothing received since ${relativeTime(f.last_at, Date.parse(coverage.to))}, usually active` : `${labelOf(FEEDS, f.source)}: nothing received, usually active`,
        target: `ins-feed-${f.source}`,
      });
    }
  }
  return out;
}

/** "3 queued · 0 dropped" etc.: counts with their nouns, zeros included, so silence isn't read as health. */
export const counts = (parts: Array<[number, string]>): string => parts.map(([n, label]) => `${formatNumber(n)} ${label}`).join(' · ');
