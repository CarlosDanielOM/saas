import type {
  EngagementDay,
  EngagementDays,
  EngagementModule,
  EngagementPlatform,
  EngagementReport,
  EngagementTotals,
} from '../../services/growth-api.service';
import { formatNumber, shortDay } from '../../shared/format';
import { COLLECTION_START, MODULES, formatSeconds, rate } from '../growth/growth-model';

/*
 * What the engagement page reads from `/admin-site/growth/engagement` (mirrors `dima-growth` Step 4.6).
 * The report is checked once here: a response without its window or totals is "couldn't be read", never a page of
 * zeros. Every list and map is filled in, every module is present, and counts that aren't numbers become 0, while
 * ratios without a denominator stay null and show as "—".
 */

export const PERIODS: Array<{ days: EngagementDays; short: string; long: string }> = [
  { days: 7, short: '7d', long: '7 days' },
  { days: 30, short: '30d', long: '30 days' },
  { days: 90, short: '90d', long: '90 days' },
  { days: 365, short: '1y', long: '1 year' },
];
export const DEFAULT_DAYS: EngagementDays = 30;
export const parseDays = (value: string | null): EngagementDays =>
  PERIODS.find((period) => period.days === Number(value))?.days ?? DEFAULT_DAYS;
export const periodText = (days: number): string => (days === 365 ? 'Last year' : `Last ${days} days`);

/** The broadcaster accounts the server can resolve; the same rule as the API, so a bad link never makes a request. */
export const PLATFORMS: EngagementPlatform[] = ['twitch', 'kick'];
export const PLATFORM_LABEL: Record<EngagementPlatform, string> = { twitch: 'Twitch', kick: 'Kick' };
export const isPlatform = (value: string | null): value is EngagementPlatform => value === 'twitch' || value === 'kick';
export const isChannelID = (value: string | null): value is string => !!value && /^[1-9]\d{0,19}$/.test(value);

/* ---------- Reading ---------- */

type Obj = Record<string, unknown>;
const obj = (value: unknown): Obj | null => (value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : null);
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0);
const ratio = (value: unknown): number | null => (typeof value === 'number' && Number.isFinite(value) ? value : null);

const COUNT_KEYS = [
  'creators', 'channels', 'streams', 'closed', 'used', 'quiet_enabled', 'disabled', 'unknown', 'enabled',
  'repeated_creators', 'longest_streak', 'seconds', 'covered_seconds', 'uses', 'timed_uses', 'distinct_modules',
] as const;
const RATIO_KEYS = ['coverage', 'use_rate', 'uses_per_hour', 'uses_per_stream'] as const;

function totals(raw: unknown): EngagementTotals {
  const source = obj(raw);
  const out = {} as Record<string, number | null>;
  for (const key of COUNT_KEYS) out[key] = count(source?.[key]);
  for (const key of RATIO_KEYS) out[key] = ratio(source?.[key]);
  return out as unknown as EngagementTotals;
}

/** The report with every part present, or null when it lacks its window or totals. */
export function readEngagement(raw: unknown): EngagementReport | null {
  const data = obj(raw);
  const window = obj(data?.['window']);
  if (!data || !window || !obj(data['totals'])) return null;
  const from = typeof window['from'] === 'string' ? window['from'] : '';
  const to = typeof window['to'] === 'string' ? window['to'] : '';
  if (!Number.isFinite(Date.parse(from)) || !Number.isFinite(Date.parse(to))) return null;

  const platforms = obj(data['platforms']);
  const depth = obj(data['depth']);
  const modulesRaw = obj(data['modules']) ?? {};
  const modules: Record<string, EngagementModule> = {};
  for (const key of new Set([...Object.keys(MODULES), ...Object.keys(modulesRaw)])) {
    const m = obj(modulesRaw[key]);
    modules[key] = { uses: count(m?.['uses']), streams: count(m?.['streams']), creators: count(m?.['creators']), per_hour: ratio(m?.['per_hour']) };
  }
  const measurements = obj(data['measurements']);
  const moderationRaw: unknown = measurements?.['moderation'];
  const repeat = obj(data['repeat']);
  const metrics: Record<string, Record<string, number>> = {};
  for (const [module, values] of Object.entries(obj(data['metrics']) ?? {})) {
    const row: Record<string, number> = {};
    for (const [metric, value] of Object.entries(obj(values) ?? {})) if (count(value)) row[metric] = count(value);
    metrics[module] = row;
  }
  const daily: EngagementDay[] = (Array.isArray(data['daily']) ? data['daily'] : [])
    .map(obj)
    .filter((row): row is Obj => !!row && typeof row['date'] === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(row['date'] as string))
    .map((row) => ({ date: row['date'] as string, streams: count(row['streams']), used: count(row['used']), uses: count(row['uses']), seconds: count(row['seconds']) }));

  return {
    window: { from, to, days: count(window['days']) || DEFAULT_DAYS },
    totals: totals(data['totals']),
    platforms: { twitch: totals(platforms?.['twitch']), kick: totals(platforms?.['kick']) },
    active_creators: count(data['active_creators']),
    module_creators: count(data['module_creators']),
    enabled_only_creators: count(data['enabled_only_creators']),
    depth: {
      quiet: count(depth?.['quiet']),
      exploring: count(depth?.['exploring']),
      adopting: count(depth?.['adopting']),
      integrated: count(depth?.['integrated']),
      power: count(depth?.['power']),
    },
    modules,
    measurements: {
      tts_characters: count(measurements?.['tts_characters']),
      tts_credits_spent: count(measurements?.['tts_credits_spent']),
      moderation: (Array.isArray(moderationRaw) ? moderationRaw : [])
        .map(obj)
        .filter((row): row is Obj => !!row && count(row['count']) > 0)
        .map((row) => ({ action: String(row['action'] ?? ''), reason: String(row['reason'] ?? ''), initiator: String(row['initiator'] ?? ''), count: count(row['count']) })),
    },
    metrics,
    repeat: { eligible: count(repeat?.['eligible']), returned: count(repeat?.['returned']), rate: ratio(repeat?.['rate']) },
    daily,
    // A creator report names the routed account when the API could resolve it; the aggregate never has one.
    ...(typeof data['name'] === 'string' && data['name'].trim() ? { name: data['name'].trim().slice(0, 100) } : {}),
  };
}

/* ---------- Stream states and depth ---------- */

export type StateKey = 'used' | 'quiet_enabled' | 'disabled' | 'unknown';
export const STATES: Array<{ key: StateKey; label: string; hint: string }> = [
  { key: 'used', label: 'Used Dima', hint: 'At least one real module use during the stream' },
  { key: 'quiet_enabled', label: 'Bot on, no use', hint: 'Seen live with the bot set up to work, no module use' },
  { key: 'disabled', label: 'Bot off', hint: 'Seen with the bot off, never enabled or used' },
  { key: 'unknown', label: 'Status unknown', hint: 'No clear bot status: an end alone, or an unclear check' },
];

export type BandKey = 'quiet' | 'exploring' | 'adopting' | 'integrated' | 'power';
export const DEPTH: Array<{ key: BandKey; label: string; range: string }> = [
  { key: 'quiet', label: 'No module yet', range: '0 modules' },
  { key: 'exploring', label: 'Exploring', range: '1 module' },
  { key: 'adopting', label: 'Adopting', range: '2–3 modules' },
  { key: 'integrated', label: 'Integrated', range: '4–5 modules' },
  { key: 'power', label: 'Power users', range: '6+ modules' },
];

export const isEmptyTotals = (t: EngagementTotals): boolean => !t.streams && !t.uses && !t.seconds && !t.creators;

/* ---------- Numbers ---------- */

export { rate, formatSeconds };

/** "2.4", "12", "0.3": rates per hour or per stream. Null (no denominator) is an em dash. */
export function decimal(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '—';
  if (value === 0) return '0';
  if (value >= 100) return formatNumber(value);
  return (Math.round(value * 10) / 10).toLocaleString('en-US', { maximumFractionDigits: 1 });
}

/** "4 h" of stream time, as hours with one decimal under 10. */
export function hours(seconds: number): string {
  const h = seconds / 3600;
  if (!(h > 0)) return '0 h';
  return `${h < 10 ? (Math.round(h * 10) / 10).toLocaleString('en-US') : formatNumber(h)} h`;
}

/* ---------- Days ---------- */

const DAY_MS = 86_400_000;
const isoDay = (ms: number): string => new Date(ms).toISOString().slice(0, 10);
const dayMs = (day: string): number => Date.parse(`${day}T00:00:00Z`);

export interface DayBucket {
  key: string;
  /** "Dec 14" or "Dec 8 – Dec 14". */
  label: string;
  days: number;
  streams: number;
  used: number;
  uses: number;
  seconds: number;
  /** Every day of the bucket is before first-party collection started. */
  before: boolean;
}

/**
 * Sparse daily rows as a full run of UTC days from the window start to its last day, missing days as zero. A year
 * groups into 7-day steps counted back from the last day, so the newest bar is always a full week.
 */
export function dayBuckets(report: EngagementReport): DayBucket[] {
  const rows = new Map(report.daily.map((row) => [row.date, row]));
  const from = Date.parse(report.window.from);
  const to = Date.parse(report.window.to);
  const start = dayMs(isoDay(from));
  const end = dayMs(isoDay(to));
  const days: DayBucket[] = [];
  for (let at = start; at <= end && days.length < 400; at += DAY_MS) {
    const date = isoDay(at);
    const row = rows.get(date);
    days.push({
      key: date,
      label: shortDay(date),
      days: 1,
      streams: row?.streams ?? 0,
      used: row?.used ?? 0,
      uses: row?.uses ?? 0,
      seconds: row?.seconds ?? 0,
      before: at + DAY_MS <= COLLECTION_START && !row,
    });
  }
  if (report.window.days <= 30) return days;
  const weeks: DayBucket[] = [];
  for (let index = days.length; index > 0; index -= 7) {
    const group = days.slice(Math.max(0, index - 7), index);
    const sum = (key: 'streams' | 'used' | 'uses' | 'seconds') => group.reduce((total, day) => total + day[key], 0);
    weeks.unshift({
      key: group[0].key,
      label: group.length > 1 ? `${group[0].label} – ${group[group.length - 1].label}` : group[0].label,
      days: group.length,
      streams: sum('streams'),
      used: sum('used'),
      uses: sum('uses'),
      seconds: sum('seconds'),
      before: group.every((day) => day.before),
    });
  }
  return weeks;
}

/** Whole or part UTC days of the window after collection started, and whether some of it is before. */
export function collected(window: EngagementReport['window']): { covered: number; total: number; partial: boolean } {
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const start = Math.max(from, COLLECTION_START);
  const covered = Math.max(0, Math.min(window.days, Math.ceil((to - start) / DAY_MS)));
  return { covered, total: window.days, partial: start > from };
}
