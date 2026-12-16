/**
 * Wording and arithmetic for the Commercial report. Only what the commercial contract sends is shown:
 * dollars are gross billed USD from paid orders with a known amount (taxes included, before refunds, not
 * net cash), rates are fractions (null when nothing was eligible), costs exist only where a provider
 * charge was recorded, a contribution the API leaves null stays unshown (never a ceiling or a partial
 * profit), and every date is a UTC day.
 */
import type { CommercialReport } from '../../services/growth-api.service';
import { formatNumber, formatUSD, shortDay } from '../../shared/format';

/** The windows the report API accepts (`?days=`). */
export const WINDOWS = [
  { days: 7, short: '7d', label: '7 days' },
  { days: 30, short: '30d', label: '30 days' },
  { days: 90, short: '90d', label: '90 days' },
  { days: 365, short: '1y', label: '365 days' },
] as const;
export type WindowDays = (typeof WINDOWS)[number]['days'];
export const DEFAULT_DAYS: WindowDays = 30;
export const isWindowDays = (value: number): value is WindowDays => WINDOWS.some((item) => item.days === value);

const DAY_MS = 86_400_000;
const UTC_DAY = new Intl.DateTimeFormat('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC' });
const UTC_DAY_YEAR = new Intl.DateTimeFormat('en-US', { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' });

function time(iso: string | null | undefined): number | null {
  if (!iso) return null;
  const value = new Date(iso).getTime();
  return Number.isFinite(value) ? value : null;
}

/** A window that ends exactly at midnight UTC does not include that day: show the day before. */
function lastIncluded(toMs: number): number {
  return toMs % DAY_MS === 0 ? toMs - 1 : toMs;
}

/** "Dec 2" (UTC), with the year when `withYear`. */
export function utcDay(iso: string | null | undefined, withYear = false): string {
  const at = time(iso);
  if (at === null) return '—';
  return (withYear ? UTC_DAY_YEAR : UTC_DAY).format(at);
}

/** "Nov 14 – Dec 13, 2026" for the report window, in UTC. */
export function windowText(window: CommercialReport['window']): string {
  const from = time(window.from);
  const to = time(window.to);
  if (from === null || to === null) return `Last ${window.days} days`;
  const end = lastIncluded(to);
  const sameYear = new Date(from).getUTCFullYear() === new Date(end).getUTCFullYear();
  return `${(sameYear ? UTC_DAY : UTC_DAY_YEAR).format(from)} – ${UTC_DAY_YEAR.format(end)}`;
}

/**
 * How much of the window can have records. `first_event_at` is the first commercial event on record; null
 * only means none has been recorded yet (not that collection is off). When the first event falls inside
 * the window, the days before it have no records: they are shown as such, never as zero.
 */
export function coverage(report: CommercialReport): { started: boolean; partial: boolean; coveredDays: number } {
  const first = time(report.first_event_at);
  const from = time(report.window.from);
  const to = time(report.window.to);
  if (first === null) return { started: false, partial: false, coveredDays: 0 };
  if (from === null || to === null || first <= from) return { started: true, partial: false, coveredDays: report.window.days };
  const covered = Math.ceil((to - first) / DAY_MS);
  return { started: true, partial: true, coveredDays: Math.max(0, Math.min(report.window.days, covered)) };
}

/** A fraction 0..1 as a percent: "12%", "4.5%", "<0.1%". Null means nothing was eligible: "—". */
export function formatRate(rate: number | null | undefined): string {
  if (typeof rate !== 'number' || !Number.isFinite(rate)) return '—';
  const percent = rate * 100;
  const abs = Math.abs(percent);
  if (abs > 0 && abs < 0.1) return percent < 0 ? '>-0.1%' : '<0.1%';
  return `${abs >= 10 || abs === 0 ? Math.round(percent) : Math.round(percent * 10) / 10}%`;
}

/** Width of a meter for a rate, 0–100, never past the ends. */
export const ratePct = (rate: number | null | undefined): number =>
  typeof rate === 'number' && Number.isFinite(rate) ? Math.max(0, Math.min(100, rate * 100)) : 0;

/** "3.2 days", "1 day", "—". */
export function formatDays(days: number | null | undefined): string {
  if (typeof days !== 'number' || !Number.isFinite(days)) return '—';
  const rounded = days >= 10 ? Math.round(days) : Math.round(days * 10) / 10;
  return `${rounded} ${rounded === 1 ? 'day' : 'days'}`;
}

/**
 * A contribution or margin the API sent. The API leaves both null whenever an input is incomplete (a use
 * without a recorded cost, a payment without a known amount, or no recorded cost at all), so a null is
 * shown as "Not shown", never as a ceiling, a partial figure or $0.
 */
export function contributionText(value: number | null | undefined): string {
  return typeof value === 'number' && Number.isFinite(value) ? formatUSD(value) : 'Not shown';
}
export function marginText(value: number | null | undefined): string {
  return typeof value === 'number' && Number.isFinite(value) ? formatRate(value) : '—';
}
export const isLoss = (value: number | null | undefined): boolean => typeof value === 'number' && Number.isFinite(value) && value < 0;

/**
 * Why the overall contribution (gross billed USD minus recorded provider cost) is not shown. Empty when
 * it is shown.
 */
export function overallContributionGaps(report: CommercialReport): string[] {
  const { costs, revenue } = report;
  if (typeof costs.contribution_usd === 'number') return [];
  const gaps: string[] = [];
  if (revenue.unknown_amounts > 0) gaps.push(`${countText(revenue.unknown_amounts, 'payment')} with no known amount`);
  if (costs.missing > 0) gaps.push(`${countText(costs.missing, 'use')} with no recorded cost`);
  if (costs.measured === 0 && costs.missing === 0) gaps.push('No provider cost recorded in this window');
  if (!gaps.length) gaps.push('Inputs incomplete');
  return gaps;
}

/** Why a feature's contribution (nominal credit value minus recorded cost) is not shown. Null when shown. */
export function featureContributionGap(row: { cost_usd: number | null; missing_costs: number; contribution_usd: number | null }): string | null {
  if (typeof row.contribution_usd === 'number') return null;
  if (row.cost_usd === null) return 'no use has a recorded cost';
  if (row.missing_costs > 0) return `${countText(row.missing_costs, 'use')} without a recorded cost`;
  return 'inputs incomplete';
}

/**
 * Gross billed USD. Paid orders always carry a positive amount when it is known, so "nothing counted"
 * with orders of unknown amount is "Unknown", never $0.
 */
export function grossText(knownUsd: number, unknownAmounts: number): string {
  return knownUsd === 0 && unknownAmounts > 0 ? 'Unknown' : formatUSD(knownUsd);
}

function countText(count: number, noun: string): string {
  return `${formatNumber(count)} ${count === 1 ? noun : noun + 's'}`;
}

const PLAN_LABEL: Record<string, string> = { free: 'Free', premium: 'Premium', pro: 'Pro', unknown: 'Plan not known' };
export function planLabel(plan: string): string {
  return PLAN_LABEL[plan] ?? (plan ? plan.charAt(0).toUpperCase() + plan.slice(1) : 'Plan not known');
}
/** Chip tone for a plan: Premium and Pro wear the gold plan treatment. */
export function planChip(plan: string): string {
  return plan === 'pro' ? 'lf-chip--pro' : plan === 'premium' ? 'lf-chip--gold' : 'lf-chip--muted';
}

const FEATURE: Record<string, { label: string; icon: string }> = {
  tts: { label: 'Voices (TTS)', icon: 'mic' },
  ai: { label: 'AI', icon: 'sparkles' },
  moderation: { label: 'Chat protection', icon: 'shield' },
  clips: { label: 'Clips', icon: 'play' },
  other: { label: 'Other', icon: 'more' },
};
export const featureLabel = (feature: string): string => FEATURE[feature]?.label ?? (feature === 'rewards' ? 'Channel rewards' : feature.charAt(0).toUpperCase() + feature.slice(1));
export const featureIcon = (feature: string): string => FEATURE[feature]?.icon ?? 'more';

export const num = formatNumber;
export const usd = formatUSD;

// ---------- Trend buckets ----------

export type DailyRow = CommercialReport['daily'][number];

export interface Bucket {
  key: string;
  /** Short axis label: "Dec 4", "Nov 4 – Nov 10", "Nov 2026". */
  label: string;
  /** Full label for the read-out and screen readers. */
  long: string;
  subscription_usd: number;
  pack_usd: number;
  cost_usd: number;
  credits: number;
  payments: number;
  /** Every day in the bucket is before the first recorded commercial event. */
  notCollected: boolean;
  /** Some (not all) days are before the first recorded commercial event. */
  partlyCollected: boolean;
}

const isoDay = (ms: number): string => new Date(ms).toISOString().slice(0, 10);
const dayMs = (day: string): number => Date.parse(`${day}T00:00:00Z`);
const MONTH = new Intl.DateTimeFormat('en-US', { month: 'short', year: 'numeric', timeZone: 'UTC' });

/**
 * Days → bars. 7 and 30 days stay daily; 90 days becomes weeks counted back from the newest day; a year
 * becomes calendar months. Days the API left out inside the window count as zero; days before the
 * first recorded event are flagged, never drawn as zero.
 */
export function bucketDaily(report: CommercialReport): Bucket[] {
  const rows = new Map<string, DailyRow>();
  for (const row of report.daily ?? []) if (/^\d{4}-\d{2}-\d{2}$/.test(row.date)) rows.set(row.date, row);
  const known = [...rows.keys()].sort();
  const to = time(report.window.to);
  const from = time(report.window.from);
  let end = to !== null ? isoDay(lastIncluded(to)) : known[known.length - 1];
  let start = from !== null ? isoDay(from) : known[0];
  if (!start || !end) return [];
  if (known.length && known[0] < start) start = known[0];
  if (known.length && known[known.length - 1] > end) end = known[known.length - 1];
  const firstDay = report.first_event_at ? isoDay(time(report.first_event_at) ?? 0) : null;

  const days: Array<DailyRow & { collected: boolean }> = [];
  for (let at = dayMs(start); at <= dayMs(end) && days.length < 400; at += DAY_MS) {
    const date = isoDay(at);
    const row = rows.get(date);
    days.push({
      date,
      subscription_usd: row?.subscription_usd ?? 0,
      pack_usd: row?.pack_usd ?? 0,
      cost_usd: row?.cost_usd ?? 0,
      credits: row?.credits ?? 0,
      payments: row?.payments ?? 0,
      collected: firstDay !== null && date >= firstDay,
    });
  }

  const groups: Array<typeof days> = [];
  if (report.window.days <= 31) {
    for (const day of days) groups.push([day]);
  } else if (report.window.days <= 120) {
    for (let index = days.length; index > 0; index -= 7) groups.unshift(days.slice(Math.max(0, index - 7), index));
  } else {
    const byMonth = new Map<string, typeof days>();
    for (const day of days) {
      const month = day.date.slice(0, 7);
      if (!byMonth.has(month)) byMonth.set(month, []);
      byMonth.get(month)!.push(day);
    }
    groups.push(...byMonth.values());
  }

  return groups.map((group) => {
    const first = group[0].date;
    const last = group[group.length - 1].date;
    const collected = group.filter((day) => day.collected).length;
    const sum = (key: 'subscription_usd' | 'pack_usd' | 'cost_usd' | 'credits' | 'payments') =>
      group.reduce((total, day) => total + (Number.isFinite(day[key]) ? day[key] : 0), 0);
    const range = first === last ? shortDay(first) : `${shortDay(first)} – ${shortDay(last)}`;
    const monthly = report.window.days > 120;
    return {
      key: first,
      label: monthly ? MONTH.format(dayMs(first)) : range,
      long: monthly ? `${MONTH.format(dayMs(first))} (${range})` : range,
      subscription_usd: sum('subscription_usd'),
      pack_usd: sum('pack_usd'),
      cost_usd: sum('cost_usd'),
      credits: sum('credits'),
      payments: sum('payments'),
      notCollected: collected === 0,
      partlyCollected: collected > 0 && collected < group.length,
    };
  });
}

// ---------- Polar fees (estimate) ----------

/**
 * The Polar plan this business is on: Early Member, shown in the Polar dashboard on 2026-12-16. Fixed terms, not
 * read from Polar. Update them here if the plan changes.
 */
export const POLAR_TERMS = {
  plan: 'Early Member',
  price: 'Free',
  /** Percent of every transaction, in basis points (4.00%). */
  transactionBps: 400,
  /** Flat fee per transaction, in cents ($0.40). */
  transactionCents: 40,
  /** Extra percent on subscription payments, in basis points (0.50%). */
  subscriptionBps: 50,
  includes: ['All features to sell', 'Standard Support'],
} as const;

export type PolarFeeEstimate =
  | { state: 'shown'; orders: number; feeUsd: number; afterUsd: number }
  | { state: 'withheld'; reason: string };

/**
 * Estimated Polar fee for the window: 4% + $0.40 per paid order (subscriptions and credit packs) plus 0.5% of
 * subscription payments, on gross billed USD (taxes included, before refunds). The report's amounts are whole cents,
 * so the fee is worked out exactly in cents and rounded to the cent once, at the end. It is an estimate, not
 * Polar's payout: Polar's own fee base, refunds, disputes and payout fees can differ. Withheld when any paid
 * order has no known amount, because a fee with a missing amount would be too low.
 */
export function polarFeeEstimate(report: CommercialReport): PolarFeeEstimate {
  const { revenue } = report;
  const orders = (report.subscriptions.payments ?? 0) + (report.credits.pack_orders ?? 0);
  if (revenue.unknown_amounts > 0) {
    return { state: 'withheld', reason: `${countText(revenue.unknown_amounts, 'paid order')} in this window ${revenue.unknown_amounts === 1 ? 'has' : 'have'} no known amount.` };
  }
  if (revenue.total_usd > 0 && orders === 0) return { state: 'withheld', reason: 'The paid order count is missing for this window.' };
  const grossCents = Math.round(revenue.total_usd * 100);
  const subCents = Math.round(revenue.subscription_usd * 100);
  // Integer math in 1/10,000 of a cent: bps × cents, plus the flat cents scaled by 10,000.
  const t = POLAR_TERMS;
  const scaled = t.transactionBps * grossCents + t.transactionCents * 10_000 * orders + t.subscriptionBps * subCents;
  const feeCents = Math.round(scaled / 10_000);
  return { state: 'shown', orders, feeUsd: feeCents / 100, afterUsd: (grossCents - feeCents) / 100 };
}
