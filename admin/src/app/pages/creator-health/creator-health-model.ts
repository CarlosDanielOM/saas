import type { ParamMap } from '@angular/router';

import type {
  CreatorAccount,
  CreatorHealthRow,
  CreatorPlan,
  EngagementDays,
  EngagementPlatform,
  FirstStream,
  HealthPeriod,
} from '../../services/growth-api.service';
import { DEFAULT_DAYS, isChannelID, isPlatform, parseDays } from '../engagement/engagement-model';
import { moduleLabel, utcDay } from '../growth/growth-model';

/*
 * What Creator health reads from `/admin-site/growth/creator-health` and the signals it draws from each row. The
 * report is checked once here: without a window or a creator list it is "couldn't be read", never an empty page. A
 * row without a name, platform or channel is left out and counted. Every signal is something the row shows directly;
 * none is a prediction, and silence (no stream, no use) is never read as someone leaving.
 */

const DAY_MS = 86_400_000;
/** Stream and setup collection is complete from this moment; comparisons wait until the period before is all after it. */
export const HEALTH_FLOOR = Date.parse('2026-12-14T02:00:00Z');
export const HEALTH_FLOOR_LABEL = 'Dec 14, 2026, 02:00 UTC';
/** The look-back before a payment or a cancellation. */
export const LOOKBACK_DAYS = 14;
/** "Less use live" needs this many streams with a known bot status in both periods. */
export const MIN_KNOWN = 3;
/** …and the share of those streams with a use must fall by at least this many percentage points. */
export const MIN_DROP_POINTS = 20;

/**
 * Whether the used share fell by MIN_DROP_POINTS or more, in whole numbers so an exact drop counts (3 of 5 → 2 of 5 is
 * exactly 20 points; the floating-point difference is a hair under 0.2).
 */
export function fellByPoints(now: { used: number; known: number }, before: { used: number; known: number }): boolean {
  if (!now.known || !before.known) return false;
  return 100 * (before.used * now.known - now.used * before.known) >= MIN_DROP_POINTS * before.known * now.known;
}

type Obj = Record<string, unknown>;
const obj = (value: unknown): Obj | null => (value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : null);
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0);
const text = (value: unknown, max = 100): string => (typeof value === 'string' ? value.trim().slice(0, max) : '');
const time = (value: unknown): string | null => (typeof value === 'string' && Number.isFinite(Date.parse(value)) ? value : null);
const MODULE_KEY = /^[a-z][a-z0-9_]{0,39}$/;
const PLANS: CreatorPlan[] = ['free', 'premium', 'pro', 'unknown'];
const FIRST: FirstStream[] = ['no_setup', 'waiting', 'used', 'quiet_enabled', 'disabled', 'unknown', 'pending'];

/* ---------- Periods ---------- */

export interface PeriodView extends HealthPeriod {
  /** Streams with a known bot status: used, bot on with no use, or bot off. */
  known: number;
  /** Share of known streams with a use, or null without any. */
  share: number | null;
}

function period(value: unknown): PeriodView {
  const p = obj(value);
  const modules: Record<string, number> = {};
  for (const [key, n] of Object.entries(obj(p?.['modules']) ?? {})) if (MODULE_KEY.test(key) && count(n)) modules[key] = count(n);
  const used = count(p?.['used']);
  const quiet = count(p?.['quiet_enabled']);
  const disabled = count(p?.['disabled']);
  const known = used + quiet + disabled;
  return {
    streams: count(p?.['streams']),
    used,
    quiet_enabled: quiet,
    disabled,
    unknown: count(p?.['unknown']),
    uses: count(p?.['uses']),
    modules,
    active: p?.['active'] === true,
    known,
    share: known ? used / known : null,
  };
}
const optionalPeriod = (value: unknown): PeriodView | null => (obj(value) ? period(value) : null);

/* ---------- Rows ---------- */

export type Compare = 'none' | 'partial' | 'full';

/** Signals on one row. The gated ones (`inactive`, `dropped`, `declining`) are false until comparisons are on. */
export interface Signals {
  /** Signed up in the period, no setup save seen since, and not active. */
  signup: boolean;
  /** Saved a setup, then the first stream after it didn't use that feature: nothing used, bot off, or another feature. */
  setupUnused: boolean;
  /** Went live in the period (bot on or off) and no stream had a use. Streams with an unclear status don't count. */
  liveNoUse: boolean;
  /** Active in the period before, not in this one. */
  inactive: boolean;
  /** A feature used on 2+ streams before and on none now, with 2+ known streams now. */
  dropped: boolean;
  /** Clearly less use on streams than the period before (see MIN_KNOWN / MIN_DROP_POINTS). */
  declining: boolean;
  /** Saved a setup and hasn't been seen live since. */
  waiting: boolean;
  /** The first stream after the setup used that feature. */
  worked: boolean;
  paid: boolean;
  canceled: boolean;
  /** Any signal worth a look: the default list. */
  look: boolean;
}

export type Situation =
  | 'first_quiet'
  | 'first_off'
  | 'first_other'
  | 'live_no_use'
  | 'inactive'
  | 'dropped'
  | 'declining'
  | 'no_setup_signup'
  | 'waiting'
  | 'first_pending'
  | 'first_unknown'
  | 'canceled'
  | 'first_worked'
  | 'active'
  | 'quiet';

export const SITUATION: Record<Situation, { label: string; tone: 'warn' | 'accent' | 'ok' | 'muted' }> = {
  first_quiet: { label: 'First stream: no use', tone: 'warn' },
  first_off: { label: 'First stream: bot off', tone: 'warn' },
  first_other: { label: 'Setup not used live', tone: 'warn' },
  live_no_use: { label: 'Live, no use', tone: 'warn' },
  inactive: { label: 'Not active now', tone: 'warn' },
  dropped: { label: 'Feature unused now', tone: 'accent' },
  declining: { label: 'Less use live', tone: 'accent' },
  no_setup_signup: { label: 'Signed up, no setup', tone: 'warn' },
  waiting: { label: 'Not live since setup', tone: 'muted' },
  first_pending: { label: 'First stream open', tone: 'muted' },
  first_unknown: { label: 'First stream unclear', tone: 'muted' },
  canceled: { label: 'Canceled', tone: 'muted' },
  first_worked: { label: 'Setup worked live', tone: 'ok' },
  active: { label: 'Active', tone: 'ok' },
  quiet: { label: 'No activity seen', tone: 'muted' },
};

export interface HealthView extends Omit<CreatorHealthRow, 'current' | 'previous' | 'before_paid' | 'before_cancel'> {
  current: PeriodView;
  previous: PeriodView;
  before_paid: PeriodView | null;
  before_cancel: PeriodView | null;
  /** `twitch:123`: the primary account, unique per creator. */
  key: string;
  /** Position in the API's list (latest evidence first), the tie-break for every sort. */
  order: number;
  signals: Signals;
  situation: Situation;
  /** The look-back before the payment / cancellation reaches before collection was complete. */
  paidLookbackPartial: boolean;
  cancelLookbackPartial: boolean;
  /** Lower-case names and channel IDs of every linked account, for search. */
  haystack: string;
}

export interface HealthReportView {
  window: { days: number; from: string; to: string };
  truncated: boolean;
  unresolved: number;
  skipped: number;
  compare: Compare;
  rows: HealthView[];
}

function account(value: unknown): CreatorAccount | null {
  const a = obj(value);
  const platform = a?.['platform'];
  const channelID = a?.['channelID'];
  const name = text(a?.['name']);
  if (!a || !isPlatform(platform as string) || !isChannelID(channelID as string) || !name) return null;
  return { platform: platform as EngagementPlatform, channelID: channelID as string, name };
}

/** Whether the period before the window is collected: not at all, partly, or fully (comparisons on). */
export function compareOf(window: { days: number; from: string }): Compare {
  const from = Date.parse(window.from);
  if (!Number.isFinite(from) || from <= HEALTH_FLOOR) return 'none';
  return from - window.days * DAY_MS >= HEALTH_FLOOR ? 'full' : 'partial';
}

/** "Dec 28, 2026": comparisons for a period of `days` start that UTC day at 02:00. */
export const compareStart = (days: number): string => utcDay(HEALTH_FLOOR + 2 * days * DAY_MS, true);

const lookbackPartial = (at: string | null): boolean => !!at && Date.parse(at) - LOOKBACK_DAYS * DAY_MS < HEALTH_FLOOR;

function signalsOf(row: Omit<HealthView, 'signals' | 'situation' | 'key' | 'order' | 'haystack' | 'paidLookbackPartial' | 'cancelLookbackPartial'>, compare: Compare): Signals {
  const now = row.current;
  const before = row.previous;
  const on = compare === 'full';
  const first = row.first_stream;
  const setupUnused = !!row.setup_at && (first === 'quiet_enabled' || first === 'disabled' || (first === 'used' && !row.setup_used));
  const signup = !!row.signup_at && first === 'no_setup' && !now.active;
  // An open first stream with nothing used yet is counted as bot on (or off) by the API; on its own it isn't a sign.
  const liveNoUse = now.used === 0 && now.quiet_enabled + now.disabled - (first === 'pending' ? 1 : 0) > 0;
  const inactive = on && before.active && !now.active;
  const dropped = on && row.lost_modules.length > 0 && now.known >= 2;
  const declining = on && now.known >= MIN_KNOWN && before.known >= MIN_KNOWN && fellByPoints(now, before);
  const out: Signals = {
    signup,
    setupUnused,
    liveNoUse,
    inactive,
    dropped,
    declining,
    waiting: !!row.setup_at && first === 'waiting',
    worked: !!row.setup_at && first === 'used' && row.setup_used,
    paid: !!row.paid_at,
    canceled: !!row.cancel_at,
    look: false,
  };
  out.look = signup || setupUnused || liveNoUse || inactive || dropped || declining;
  return out;
}

function situationOf(row: Pick<HealthView, 'first_stream' | 'setup_at' | 'setup_used' | 'current'>, s: Signals): Situation {
  const first = row.first_stream;
  if (s.setupUnused) return first === 'quiet_enabled' ? 'first_quiet' : first === 'disabled' ? 'first_off' : 'first_other';
  if (s.liveNoUse) return 'live_no_use';
  if (s.inactive) return 'inactive';
  if (s.dropped) return 'dropped';
  if (s.declining) return 'declining';
  if (s.signup) return 'no_setup_signup';
  if (s.waiting) return 'waiting';
  if (row.setup_at && first === 'pending') return 'first_pending';
  if (row.setup_at && first === 'unknown') return 'first_unknown';
  if (s.canceled) return 'canceled';
  if (s.worked) return 'first_worked';
  return row.current.active ? 'active' : 'quiet';
}

function row(value: unknown, order: number, compare: Compare): HealthView | null {
  const r = obj(value);
  const primary = account(r);
  if (!r || !primary) return null;
  const accounts: CreatorAccount[] = [primary];
  for (const linked of Array.isArray(r['accounts']) ? r['accounts'] : []) {
    const a = account(linked);
    if (a && !accounts.some((seen) => seen.platform === a.platform && seen.channelID === a.channelID)) accounts.push(a);
  }
  const setupModule = text(r['setup_module'], 40);
  const lost = (Array.isArray(r['lost_modules']) ? r['lost_modules'] : []).filter((m): m is string => typeof m === 'string' && MODULE_KEY.test(m));
  const cancelStatus = r['cancel_status'] === 'canceling' || r['cancel_status'] === 'ended' ? (r['cancel_status'] as 'canceling' | 'ended') : null;
  const setupAt = time(r['setup_at']);
  const first = FIRST.includes(r['first_stream'] as FirstStream) ? (r['first_stream'] as FirstStream) : setupAt ? 'unknown' : 'no_setup';
  const paidAt = time(r['paid_at']);
  const cancelAt = time(r['cancel_at']);
  const base = {
    ...primary,
    plan: PLANS.includes(r['plan'] as CreatorPlan) ? (r['plan'] as CreatorPlan) : 'unknown',
    accounts,
    current: period(r['current']),
    previous: period(r['previous']),
    last_active_at: time(r['last_active_at']),
    setup_at: setupAt,
    setup_module: setupAt && MODULE_KEY.test(setupModule) ? setupModule : null,
    first_stream_at: setupAt ? time(r['first_stream_at']) : null,
    first_stream: first,
    setup_used: first === 'used' && r['setup_used'] === true,
    lost_modules: [...new Set(lost)],
    signup_at: time(r['signup_at']),
    paid_at: paidAt,
    cancel_at: cancelAt,
    cancel_status: cancelAt ? cancelStatus : null,
    before_paid: paidAt ? optionalPeriod(r['before_paid']) : null,
    before_cancel: cancelAt ? optionalPeriod(r['before_cancel']) : null,
  } satisfies CreatorHealthRow;
  const signals = signalsOf(base, compare);
  return {
    ...base,
    key: `${primary.platform}:${primary.channelID}`,
    order,
    signals,
    situation: situationOf(base, signals),
    paidLookbackPartial: lookbackPartial(paidAt),
    cancelLookbackPartial: lookbackPartial(cancelAt),
    haystack: accounts.map((a) => `${a.name.toLowerCase()} ${a.channelID}`).join(' '),
  };
}

/** The report with every row checked, or null when it lacks its window or creator list. */
export function readHealth(raw: unknown): HealthReportView | null {
  const data = obj(raw);
  const window = obj(data?.['window']);
  if (!data || !window || !Array.isArray(data['creators'])) return null;
  const from = typeof window['from'] === 'string' ? window['from'] : '';
  const to = typeof window['to'] === 'string' ? window['to'] : '';
  if (!Number.isFinite(Date.parse(from)) || !Number.isFinite(Date.parse(to))) return null;
  const days = count(window['days']) || DEFAULT_DAYS;
  const compare = compareOf({ days, from });
  const rows: HealthView[] = [];
  const seen = new Set<string>();
  let skipped = 0;
  (data['creators'] as unknown[]).forEach((value, index) => {
    const view = row(value, index, compare);
    if (!view || seen.has(view.key)) {
      skipped += 1;
      return;
    }
    seen.add(view.key);
    rows.push(view);
  });
  return { window: { from, to, days }, truncated: data['truncated'] === true, unresolved: count(data['unresolved']), skipped, compare, rows };
}

/* ---------- Filters ---------- */

export type HealthShow =
  | 'look'
  | 'all'
  | 'setup_unused'
  | 'live_no_use'
  | 'signup'
  | 'inactive'
  | 'dropped'
  | 'declining'
  | 'waiting'
  | 'worked'
  | 'paid'
  | 'canceled';

export interface ShowDef {
  key: HealthShow;
  label: string;
  hint: string;
  /** Needs the period before fully collected; hidden until then. */
  gated: boolean;
  test: (row: HealthView) => boolean;
}

export const SHOWS: ShowDef[] = [
  { key: 'look', label: 'Needs a look', hint: 'Any sign below that someone may need help', gated: false, test: (r) => r.signals.look },
  { key: 'all', label: 'Everyone', hint: 'Every listed creator', gated: false, test: () => true },
  {
    key: 'setup_unused',
    label: 'Setup not used live',
    hint: 'Saved a setup, then the first stream after it used nothing, had the bot off, or used another feature',
    gated: false,
    test: (r) => r.signals.setupUnused,
  },
  {
    key: 'live_no_use',
    label: 'Live, no use',
    hint: 'Streamed with the bot on or off and no stream had a feature use. Unclear streams don’t count',
    gated: false,
    test: (r) => r.signals.liveNoUse,
  },
  { key: 'signup', label: 'Signed up, no setup', hint: 'Signed up in the period, no setup save since, not active', gated: false, test: (r) => r.signals.signup },
  { key: 'inactive', label: 'Not active now', hint: 'Active in the period before, not in this one. Silence isn’t proof they left', gated: true, test: (r) => r.signals.inactive },
  { key: 'dropped', label: 'Feature unused now', hint: 'A feature used on 2+ streams before and on none of 2+ known streams now', gated: true, test: (r) => r.signals.dropped },
  { key: 'declining', label: 'Less use live', hint: `Share of known streams with a use fell ${MIN_DROP_POINTS}+ points, ${MIN_KNOWN}+ known streams in each period`, gated: true, test: (r) => r.signals.declining },
  { key: 'waiting', label: 'Not live since setup', hint: 'Saved a setup and no stream seen since. Not a problem by itself', gated: false, test: (r) => r.signals.waiting },
  { key: 'worked', label: 'Setup worked live', hint: 'The first stream after a setup save used that feature', gated: false, test: (r) => r.signals.worked },
  { key: 'paid', label: 'Paid', hint: 'First observed payment in the period (could be a renewal)', gated: false, test: (r) => r.signals.paid },
  { key: 'canceled', label: 'Canceled', hint: 'A canceling or ended subscription seen in the period', gated: false, test: (r) => r.signals.canceled },
];
export const showDef = (key: HealthShow): ShowDef => SHOWS.find((s) => s.key === key) ?? SHOWS[0];
const isShow = (value: string | null): value is HealthShow => SHOWS.some((s) => s.key === value);
/** The signals the answer offers as "worth a look", in the order they're listed. */
export const LOOK_SHOWS: HealthShow[] = ['setup_unused', 'live_no_use', 'signup', 'inactive', 'dropped', 'declining'];

/** The first stream after a setup save, as the outcome buttons and the `first` filter name it. */
export type FirstOutcome = 'worked' | 'other' | 'quiet_enabled' | 'disabled' | 'unknown' | 'pending' | 'waiting';
export const OUTCOMES: Array<{ key: FirstOutcome; label: string; hint: string; tone: 'ok' | 'warn' | 'muted' }> = [
  { key: 'worked', label: 'Used what they set up', hint: 'The feature they saved was used on that stream', tone: 'ok' },
  { key: 'other', label: 'Used another feature', hint: 'Dima was used, but not the feature they saved', tone: 'warn' },
  { key: 'quiet_enabled', label: 'Bot on, nothing used', hint: 'Bot on and no feature use: still counts as active', tone: 'warn' },
  { key: 'disabled', label: 'Bot off', hint: 'The stream was seen with the bot off', tone: 'warn' },
  { key: 'unknown', label: 'Status unclear', hint: 'The stream had no clear bot status', tone: 'muted' },
  { key: 'pending', label: 'Still open', hint: 'The stream hasn’t ended and nothing was used yet', tone: 'muted' },
  { key: 'waiting', label: 'Not live yet', hint: 'No stream seen since the setup save', tone: 'muted' },
];
const isOutcome = (value: string | null): value is FirstOutcome => OUTCOMES.some((o) => o.key === value);
export function outcomeOf(row: HealthView): FirstOutcome | null {
  if (!row.setup_at) return null;
  switch (row.first_stream) {
    case 'used':
      return row.setup_used ? 'worked' : 'other';
    case 'quiet_enabled':
    case 'disabled':
    case 'unknown':
    case 'pending':
    case 'waiting':
      return row.first_stream;
    default:
      return null;
  }
}

/* ---------- Sorts ---------- */

export type HealthSort = 'recent' | 'name' | 'streams' | 'uses';
export const SORTS: Array<{ key: HealthSort; label: string }> = [
  { key: 'recent', label: 'Recent' },
  { key: 'streams', label: 'Most streams' },
  { key: 'uses', label: 'Most uses live' },
  { key: 'name', label: 'Name A–Z' },
];
const isSort = (value: string | null): value is HealthSort => SORTS.some((s) => s.key === value);
const COMPARE: Record<HealthSort, (a: HealthView, b: HealthView) => number> = {
  recent: (a, b) => a.order - b.order,
  streams: (a, b) => b.current.streams - a.current.streams || a.order - b.order,
  uses: (a, b) => b.current.uses - a.current.uses || a.order - b.order,
  name: (a, b) => a.name.localeCompare(b.name, 'en', { sensitivity: 'base' }) || a.order - b.order,
};
export const sortRows = (rows: HealthView[], sort: HealthSort): HealthView[] => [...rows].sort(COMPARE[sort]);

/* ---------- Page state in the URL ---------- */

export const PAGE_SIZE = 50;

export interface HealthState {
  days: EngagementDays;
  show: HealthShow;
  first: FirstOutcome | null;
  dropped: string | null;
  q: string;
  sort: HealthSort;
  page: number;
  open: string | null;
}

/** Any address opens the page: unknown values fall back to the default instead of an error. */
export function parseState(query: ParamMap): HealthState {
  const show = query.get('show');
  const first = query.get('first');
  const dropped = query.get('dropped');
  const sort = query.get('sort');
  const page = Number(query.get('page'));
  const open = query.get('open');
  return {
    days: parseDays(query.get('days')),
    show: isShow(show) ? show : 'look',
    first: isOutcome(first) ? first : null,
    dropped: dropped && MODULE_KEY.test(dropped) ? dropped : null,
    q: (query.get('q') ?? '').slice(0, 100),
    sort: isSort(sort) ? sort : 'recent',
    page: Number.isInteger(page) && page > 1 ? Math.min(page, 40) : 1,
    open: open && /^(twitch|kick):[1-9]\d{0,19}$/.test(open) ? open : null,
  };
}

/** The URL form of a state change: defaults become null so `queryParamsHandling: 'merge'` removes them. */
export function stateParams(state: Partial<HealthState>): Record<string, string | number | null> {
  const out: Record<string, string | number | null> = {};
  if ('days' in state) out['days'] = state.days === DEFAULT_DAYS ? null : state.days!;
  if ('show' in state) out['show'] = state.show === 'look' ? null : state.show!;
  if ('first' in state) out['first'] = state.first || null;
  if ('dropped' in state) out['dropped'] = state.dropped || null;
  if ('q' in state) out['q'] = state.q?.trim() || null;
  if ('sort' in state) out['sort'] = state.sort === 'recent' ? null : state.sort!;
  if ('page' in state) out['page'] = state.page && state.page > 1 ? state.page : null;
  if ('open' in state) out['open'] = state.open || null;
  return out;
}

/** Rows that pass the outcome, feature and search filters: the base every chip counts on. */
export function baseRows(rows: HealthView[], state: HealthState, compare: Compare): HealthView[] {
  const q = state.q.trim().toLowerCase();
  const dropped = compare === 'full' ? state.dropped : null;
  return rows.filter((r) => {
    if (state.first && outcomeOf(r) !== state.first) return false;
    if (dropped && !(r.signals.dropped && r.lost_modules.includes(dropped))) return false;
    if (q && !r.haystack.includes(q)) return false;
    return true;
  });
}

/* ---------- Words ---------- */

export const PLAN_LABEL: Record<CreatorPlan, string> = { free: 'Free', premium: 'Premium', pro: 'Pro', unknown: 'Plan unknown' };

/** "Commands 4 · Text to speech 2" for a module count map, most used first. */
export function moduleList(modules: Record<string, number>, limit = 4): string {
  const entries = Object.entries(modules)
    .filter(([, n]) => n > 0)
    .sort((a, b) => b[1] - a[1] || moduleLabel(a[0]).localeCompare(moduleLabel(b[0])));
  const shown = entries.slice(0, limit).map(([key, n]) => `${moduleLabel(key)} ${n.toLocaleString('en-US')}`);
  return shown.join(' · ') + (entries.length > limit ? ` · +${entries.length - limit} more` : '');
}

/** "3 streams: 1 used Dima, 2 bot on with no use" / "No stream seen". */
export function streamsLine(p: PeriodView): string {
  if (!p.streams) return 'No stream seen';
  const parts: string[] = [];
  if (p.used) parts.push(`${p.used.toLocaleString('en-US')} used Dima`);
  if (p.quiet_enabled) parts.push(`${p.quiet_enabled.toLocaleString('en-US')} bot on, no use`);
  if (p.disabled) parts.push(`${p.disabled.toLocaleString('en-US')} bot off`);
  if (p.unknown) parts.push(`${p.unknown.toLocaleString('en-US')} unclear`);
  return `${p.streams.toLocaleString('en-US')} ${p.streams === 1 ? 'stream' : 'streams'}: ${parts.join(', ')}`;
}

export const FIRST_TEXT: Record<FirstStream, string> = {
  no_setup: 'No setup save seen in this period',
  waiting: 'Not live since the setup save',
  used: 'Used Dima',
  quiet_enabled: 'Bot on, nothing used',
  disabled: 'Bot off',
  unknown: 'Bot status unclear',
  pending: 'Still open, nothing used yet',
};
