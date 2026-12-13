import type { InsightsReport, Rate, Retention, StageKey } from '../../services/growth-api.service';
import { formatNumber } from '../../shared/format';
import { moduleLabel, rate as pct, utcDay } from '../growth/growth-model';

/*
 * What the Insights page reads from `/admin-site/growth/insights`, `/health` and `/experiments`
 * (dima-growth 4.5). Aggregates only, no IDs. Rates are fractions with a null rate when nobody is
 * eligible; a null is shown as "—", never as 0%.
 */

export type { InsightsReport, Rate, Retention, StageKey };

/** Highlights and comparisons need at least this many mature, eligible creators on every side. */
export const MIN_SAMPLE = 20;

export type InsightsDays = 7 | 30 | 90 | 365;
export const PERIODS: Array<{ days: InsightsDays; short: string; long: string }> = [
  { days: 7, short: '7d', long: '7 days' },
  { days: 30, short: '30d', long: '30 days' },
  { days: 90, short: '90d', long: '90 days' },
  { days: 365, short: '1y', long: '1 year' },
];
export const DEFAULT_DAYS: InsightsDays = 30;
export const parseDays = (value: string | null): InsightsDays => PERIODS.find((p) => p.days === Number(value))?.days ?? DEFAULT_DAYS;
export const periodText = (days: number): string => (days === 365 ? 'Last year' : `Last ${days} days`);

/* ---------- Rates ---------- */

const NO_RATE: Rate = { eligible: 0, converted: 0, rate: null };
const asRate = (value: Rate | null | undefined): Rate =>
  value && typeof value.eligible === 'number' ? { ...value, rate: Number.isFinite(value.rate) ? value.rate : null } : NO_RATE;

/** Mature, large enough to talk about. */
export const enough = (value: Rate | null | undefined): value is Rate & { rate: number } =>
  !!value && value.eligible >= MIN_SAMPLE && typeof value.rate === 'number';
export const rateText = (value: Rate): string => (value.eligible > 0 ? pct(value.rate) : '—');
export const ofText = (value: Rate): string => `${formatNumber(value.converted)} of ${formatNumber(value.eligible)}`;
export const share = (part: number, whole: number): string => (whole > 0 ? pct(part / whole) : '—');

/* ---------- Normalising ---------- */

export const DAY_KEYS = ['d1', 'd7', 'd14', 'd30', 'd60', 'd90'] as const;
export type DayKey = (typeof DAY_KEYS)[number];
export const DAY_LABELS: Record<DayKey, string> = { d1: 'Day 1', d7: 'Day 7', d14: 'Day 14', d30: 'Day 30', d60: 'Day 60', d90: 'Day 90' };

const cohorts = (rows: Retention[] | null | undefined): Retention[] =>
  (rows ?? []).map((row) => ({ ...row, d1: asRate(row.d1), d7: asRate(row.d7), d14: asRate(row.d14), d30: asRate(row.d30), d60: asRate(row.d60), d90: asRate(row.d90) }));

/** Every list and rate present, so a missing part reads as "nothing yet", never a crash. */
export function insightsView(report: InsightsReport): InsightsReport {
  const activity = report.activity ?? ({} as InsightsReport['activity']);
  return {
    ...report,
    window: report.window ?? { from: '', to: '', days: DEFAULT_DAYS },
    signups: report.signups ?? 0,
    stages: (report.stages ?? []).map((s) => ({ ...s, h1: asRate(s.h1), h24: asRate(s.h24), d7: asRate(s.d7) })),
    weeks: cohorts(report.weeks),
    first_modules: cohorts(report.first_modules),
    plans: cohorts(report.plans),
    breadth: cohorts(report.breadth),
    activity: {
      weekly: asRate(activity.weekly),
      monthly: asRate(activity.monthly),
      inactive: activity.inactive ?? 0,
      reactivated: activity.reactivated ?? 0,
      streaks: activity.streaks ?? [],
    },
    journeys: (report.journeys ?? []).filter((row) => row.second !== 'none'),
    features: (report.features ?? []).map((f) => ({ ...f, abandoned: asRate(f.abandoned), paid: asRate(f.paid) })),
    coverage: report.coverage ?? [],
    modules: report.modules ?? [],
  };
}

/* ---------- Plain names ---------- */

const titleCase = (key: string): string => {
  const words = key.replace(/[_-]+/g, ' ').trim();
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Unknown';
};
export const labelOf = (names: Record<string, string>, key: string): string => names[key] ?? titleCase(key);

export interface StageInfo {
  label: string;
  /** Where the clock starts. */
  from: string;
  /** Who the base counts, in the plural. */
  base: string;
  /** "… of {subject} {verb} within 7 days". */
  subject: string;
  verb: string;
  about: string;
}
export const STAGES: Record<StageKey, StageInfo> = {
  registration: { label: 'Signed up', from: 'first visit', base: 'visitors', subject: 'visitors', verb: 'signed up', about: 'From the first visit in the period to the first linked signup. The base is distinct visitors.' },
  authorization: { label: 'Turned the bot on', from: 'signup', base: 'signups', subject: 'new creators', verb: 'turned the bot on', about: 'Ever gave the bot broadcaster access after signing up.' },
  configuration: { label: 'Saved a setting', from: 'signup', base: 'signups', subject: 'new creators', verb: 'saved a setting', about: 'Ever saved a feature setting, counted on its own (not after the bot step).' },
  activation: { label: 'Used a module', from: 'signup', base: 'signups', subject: 'new creators', verb: 'used a module', about: 'First module use on a channel with the bot on, linked to the creator.' },
  repeat: { label: 'Came back another day', from: 'first use', base: 'first-time users', subject: 'first-time users', verb: 'used a module again on a later day', about: 'Used a module again on a later UTC date than the first use (can be under 24 hours later).' },
  expansion: { label: 'Tried a second module', from: 'first use', base: 'first-time users', subject: 'first-time users', verb: 'tried a second module', about: 'First use of a different module after the first one.' },
};
export const STAGE_ORDER: StageKey[] = ['registration', 'authorization', 'configuration', 'activation', 'repeat', 'expansion'];

export type CohortGroup = 'weeks' | 'first_modules' | 'plans' | 'breadth';
export const GROUPS: Array<{ key: CohortGroup; label: string; noun: string; about: string }> = [
  { key: 'weeks', label: 'Signup week', noun: 'signup week', about: 'Grouped by the ISO week (starting Monday, UTC) of the first signup. Every signup in the period is here.' },
  { key: 'first_modules', label: 'First module', noun: 'first module', about: 'The first module used in the first 24 hours. Only signups at least 24 hours old; "None" used no module.' },
  { key: 'plans', label: 'Plan', noun: 'plan', about: 'The plan at first use, only when the server knew it. Never assumed free.' },
  { key: 'breadth', label: 'Modules on day 1', noun: 'number of modules', about: 'How many different modules were used in the first 24 hours. Only signups at least 24 hours old.' },
];
export const isGroup = (value: unknown): value is CohortGroup => GROUPS.some((g) => g.key === value);

const PLANS: Record<string, string> = { free: 'Free', premium: 'Premium', pro: 'Pro', none: 'No use on day 1', unknown: 'Plan not known' };

/** A cohort's name in plain words: "Week of Dec 7", "Text to speech", "3+ modules". */
export function cohortLabel(group: CohortGroup, key: string): string {
  switch (group) {
    case 'weeks':
      if (/^\d{4}-\d{2}-\d{2}$/.test(key)) return `Week of ${utcDay(key, true)}`;
      return /^\d{4}-W\d{2}$/.test(key) ? `Week ${Number(key.slice(6))}, ${key.slice(0, 4)}` : key;
    case 'breadth':
      if (key === 'unknown') return 'Not known';
      return key === '0' ? 'No module' : key === '1' ? '1 module' : `${key} modules`;
    case 'plans':
      return labelOf(PLANS, key);
    default:
      return key === 'none' ? 'None' : key === 'unknown' ? 'Not known' : moduleLabel(key);
  }
}
/**
 * None, unknown and similar buckets are shown but never compared as if they were a choice. For day-1
 * breadth, "0" (no module on day 1) is such a bucket too.
 */
export const isBucket = (key: string, group?: CohortGroup): boolean => key === 'none' || key === 'unknown' || (group === 'breadth' && key === '0');

/** Day-1 breadth in numeric order: 0, 1, 2, 3+; anything not numeric last. */
export const breadthOrder = (key: string): number => {
  const n = Number.parseInt(key, 10);
  return Number.isFinite(n) ? n : Number.POSITIVE_INFINITY;
};

export const FEEDS: Record<string, string> = {
  acquisition: 'Site visits',
  enrollment: 'Signups and logins',
  runtime: 'Bot activity',
  product: 'Dashboard saves',
  commercial: 'Payments and credits',
};
export const PRODUCERS: Record<string, string> = { api: 'API server', bot: 'Twitch bot', cron: 'Background workers' };
export const QUEUES: Record<string, string> = { runtime: 'Bot activity queue', product: 'Dashboard saves queue' };
export const COMMERCIAL_SOURCES: Record<string, string> = { polar: 'Polar orders', usage: 'Credit usage' };

/** "onboarding_checklist_v1" → "Onboarding checklist (v1)". */
export function experimentLabel(name: string): string {
  const match = /^(.*?)_v(\d+)$/.exec(name);
  return match ? `${titleCase(match[1])} (v${match[2]})` : titleCase(name);
}

/** "Nov 13 – Dec 13, 2026 (UTC)". */
export function rangeLabel(from: string | undefined, to: string | undefined): string {
  if (!from || !to) return '';
  const sameYear = new Date(from).getUTCFullYear() === new Date(to).getUTCFullYear();
  return `${utcDay(from, !sameYear)} – ${utcDay(to, true)} (UTC)`;
}
