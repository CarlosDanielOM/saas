import { signal } from '@angular/core';
import type { Observable, Subscription } from 'rxjs';

import type { Envelope } from '../../services/api-util';

/*
 * The Overview's growth and money sections read three owner reports (ecosystem, commercial, growth summary).
 * Each one loads, fails and retries on its own, so one slow or broken report never blanks the others.
 * Reports are read field by field: a missing number makes that report "couldn't be read", it never turns
 * into a zero, because an unmeasured value is not a measured nothing.
 */

/** One report's state: the last good reading, whether a request is on its way, and whether the last one failed. */
export class ReportSource<T> {
  readonly data = signal<T | null>(null);
  readonly loading = signal(false);
  readonly failed = signal(false);
  /** When the shown reading arrived (ms). */
  readonly at = signal<number | null>(null);
  private request?: Subscription;
  private lastAttempt = 0;

  constructor(
    private readonly fetch: () => Observable<Envelope<unknown>>,
    private readonly read: (raw: unknown) => T | null,
  ) {}

  load(): void {
    // Never stack requests: a tap while one is on its way waits for that one.
    if (this.request && !this.request.closed) return;
    this.lastAttempt = Date.now();
    this.loading.set(true);
    this.request = this.fetch().subscribe({
      next: (response) => {
        const value = this.read(response?.data);
        if (value) {
          this.data.set(value);
          this.at.set(Date.now());
          this.failed.set(false);
        } else {
          this.failed.set(true);
        }
        this.loading.set(false);
      },
      error: () => {
        this.failed.set(true);
        this.loading.set(false);
      },
    });
  }

  /** Loads again when the last attempt is older than `ms`. */
  loadIfOlder(ms: number): void {
    if (Date.now() - this.lastAttempt >= ms) this.load();
  }

  destroy(): void {
    this.request?.unsubscribe();
  }
}

// ---------- Reading helpers ----------
class Missing extends Error {}
type Obj = Record<string, unknown>;
const obj = (value: unknown): Obj | null =>
  value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : null;
const num = (value: unknown): number | null => (typeof value === 'number' && Number.isFinite(value) ? value : null);
/** A field the contract always sends. */
const need = (source: Obj | null, key: string): number => {
  const value = num(source?.[key]);
  if (value === null || value < 0) throw new Missing(key);
  return value;
};
/** A field the contract may send as null (a rate with no denominator, an unpriced total). */
const maybe = (source: Obj | null, key: string): number | null => num(source?.[key]);
const text = (source: Obj | null, key: string): string | null => {
  const value = source?.[key];
  return typeof value === 'string' && value.length > 0 ? value : null;
};
const attempt = <T>(build: () => T): T | null => {
  try {
    return build();
  } catch (error) {
    if (error instanceof Missing) return null;
    throw error;
  }
};

// ---------- Ecosystem: the road to 1,000 active streamers ----------
export type BandKey = 'exploring' | 'adopting' | 'integrated' | 'power';
export const BANDS: Array<{ key: BandKey; label: string; one: string; many: string }> = [
  { key: 'exploring', label: '1 feature', one: 'uses 1 feature', many: 'use 1 feature' },
  { key: 'adopting', label: '2–3', one: 'uses 2–3', many: 'use 2–3' },
  { key: 'integrated', label: '4–5', one: 'uses 4–5', many: 'use 4–5' },
  { key: 'power', label: '6+', one: 'uses 6 or more', many: 'use 6 or more' },
];

export interface GoalReport {
  /** The goal's year, when the report names one. */
  year: number | null;
  target: number;
  /** Active streamers in the last 30, 7 and 1 days: a feature use (live or offline) or a live stream seen with the bot on. */
  active30: number;
  /** Of the 30-day count, those active only through a live stream with the bot on (no feature use); null before the report sends it. */
  enabledOnly: number | null;
  active7: number | null;
  active1: number | null;
  remaining: number;
  /** 0..1 */
  progress: number;
  /** Current period: first seen, back after a break, used it both periods; and gone quiet since the period before. */
  fresh: number | null;
  returning: number | null;
  retained: number | null;
  inactive: number | null;
  /** How many features the current streamers use; null when the report has no breakdown. */
  bands: Array<{ key: BandKey; creators: number }> | null;
}

export function readEcosystem(raw: unknown): GoalReport | null {
  return attempt(() => {
    const data = obj(raw);
    const goal = obj(data?.['goal']);
    const target = need(goal, 'active_creators');
    if (target <= 0) throw new Missing('goal');
    const active30 = need(data, 'active_creators_30d');
    const bandsRaw = obj(data?.['bands']);
    const bands = bandsRaw
      ? BANDS.map(({ key }) => ({ key, creators: num(obj(bandsRaw[key])?.['creators']) ?? 0 }))
      : null;
    return {
      year: maybe(goal, 'year'),
      target,
      active30,
      enabledOnly: maybe(data, 'enabled_only_creators'),
      active7: maybe(data, 'active_creators_7d'),
      active1: maybe(data, 'active_creators_1d'),
      remaining: Math.max(0, maybe(goal, 'remaining') ?? target - active30),
      progress: Math.min(1, Math.max(0, maybe(goal, 'progress') ?? active30 / target)),
      fresh: maybe(data, 'new_creators'),
      returning: maybe(data, 'returning_creators'),
      retained: maybe(data, 'retained_creators'),
      inactive: maybe(data, 'inactive_creators'),
      bands,
    };
  });
}

// ---------- Commercial: what Dima earned ----------
export interface MoneyReport {
  days: number | null;
  /** Window start (ISO). */
  from: string | null;
  /** First commercial event ever recorded; null before any data. */
  firstEventAt: string | null;
  events: number;
  /** Known USD from actual paid orders only. */
  revenue: number;
  subscriptionUSD: number;
  packUSD: number;
  unknownAmounts: number;
  payingCreators: number;
  /** Observed monthly recurring revenue; null when unpriced or no subscription was seen. */
  mrr: number | null;
  activePaid: number;
  premium: number;
  pro: number;
  signups: number;
  convertedSignups: number;
  conversionRate: number | null;
  churned: number;
  startingPaid: number;
  churnRate: number | null;
}

export function readCommercial(raw: unknown): MoneyReport | null {
  return attempt(() => {
    const data = obj(raw);
    const range = obj(data?.['window']);
    const subs = obj(data?.['subscriptions']);
    const revenue = obj(data?.['revenue']);
    if (!subs || !revenue) throw new Missing('sections');
    return {
      days: maybe(range, 'days'),
      from: text(range, 'from'),
      firstEventAt: text(data, 'first_event_at'),
      events: need(data, 'events'),
      revenue: need(revenue, 'total_usd'),
      subscriptionUSD: need(revenue, 'subscription_usd'),
      packUSD: need(revenue, 'pack_usd'),
      unknownAmounts: need(revenue, 'unknown_amounts'),
      payingCreators: need(revenue, 'paying_creators'),
      mrr: maybe(subs, 'mrr_usd'),
      activePaid: need(subs, 'active_paid'),
      premium: need(subs, 'premium'),
      pro: need(subs, 'pro'),
      signups: need(subs, 'signups'),
      convertedSignups: need(subs, 'converted_signups'),
      conversionRate: maybe(subs, 'conversion_rate'),
      churned: need(subs, 'churned'),
      startingPaid: need(subs, 'starting_paid'),
      churnRate: maybe(subs, 'churn_rate'),
    };
  });
}

// ---------- Growth summary: how new streamers get started ----------
export interface SignupReport {
  days: number | null;
  visitors: number;
  signups: number;
  /** Sign-ups who then connected Twitch or Kick. */
  connected: number;
  /** Sign-ups who saw a feature run after connecting and setting it up. */
  firstUse: number;
  /** Came back to the dashboard a week after signing up; null when the report has no week-later window. */
  weekLater: { eligible: number; returned: number; rate: number | null } | null;
}

export function readSummary(raw: unknown): SignupReport | null {
  return attempt(() => {
    const data = obj(raw);
    const enrollment = obj(data?.['enrollment']);
    if (!enrollment) throw new Missing('enrollment');
    const d7 = obj(enrollment['d7']);
    const eligible = num(d7?.['eligible']);
    const returned = num(d7?.['returned']);
    return {
      days: maybe(obj(data?.['window']), 'days'),
      visitors: need(enrollment, 'visitors'),
      signups: need(enrollment, 'signups'),
      connected: need(enrollment, 'authorized_creators'),
      firstUse: need(enrollment, 'first_execution_creators'),
      weekLater: eligible !== null && returned !== null ? { eligible, returned, rate: maybe(d7, 'rate') } : null,
    };
  });
}

// ---------- Shared wording ----------
/** 0.254 → "25%", 0.004 → "0.4%". Null stays unknown. */
export function percent(rate: number | null | undefined): string {
  if (typeof rate !== 'number' || !Number.isFinite(rate)) return '—';
  const value = rate * 100;
  if (value > 0 && value < 0.1) return '<0.1%';
  return `${value >= 10 || value === 0 ? Math.round(value) : Math.round(value * 10) / 10}%`;
}
