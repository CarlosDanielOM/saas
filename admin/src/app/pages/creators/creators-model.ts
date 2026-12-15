import type { ParamMap } from '@angular/router';

import type { CreatorAccount, CreatorPlan, CreatorRow, EngagementDays, EngagementPlatform } from '../../services/growth-api.service';
import { DEFAULT_DAYS, isChannelID, isPlatform, parseDays } from '../engagement/engagement-model';
import { moduleLabel } from '../growth/growth-model';
import type { CreatorBand, CreatorFilter, CreatorSort } from './creators-links';

/*
 * What the Creators page reads from `/admin-site/growth/creators` and how it filters it. The report is checked once
 * here: without a window or a creator list it is "couldn't be read", never an empty page. A row without a name,
 * platform or channel is left out and counted, never shown as "Unknown". Filters and sorts work on the rows only, so
 * every count on the page is a count of listed creators.
 */

export type CreatorStatus = 'active' | 'enabled_only' | 'stopped' | 'seen' | 'inactive';

export interface CreatorView extends CreatorRow {
  /** `twitch:123`: the primary account, unique per creator. */
  key: string;
  /** Position in the API's list (most recent first), the tie-break for every sort. */
  order: number;
  status: CreatorStatus;
  moduleCount: number;
  liveModuleCount: number;
  lastMs: number | null;
  /** Lower-case names and channel IDs of every linked account, for search. */
  haystack: string;
}

export interface CreatorsView {
  window: { days: number; from: string; to: string };
  truncated: boolean;
  unresolved: number;
  /** Rows the page couldn't read (missing name, platform or channel) and left out. */
  skipped: number;
  rows: CreatorView[];
}

/* ---------- Reading ---------- */

type Obj = Record<string, unknown>;
const obj = (value: unknown): Obj | null => (value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : null);
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0);
const text = (value: unknown, max = 100): string => (typeof value === 'string' ? value.trim().slice(0, max) : '');
const PLANS: CreatorPlan[] = ['free', 'premium', 'pro', 'unknown'];
const isPlan = (value: unknown): value is CreatorPlan => PLANS.includes(value as CreatorPlan);
const MODULE_KEY = /^[a-z][a-z0-9_]{0,39}$/;

function counts(value: unknown): Record<string, number> {
  const out: Record<string, number> = {};
  for (const [key, n] of Object.entries(obj(value) ?? {})) if (MODULE_KEY.test(key) && count(n)) out[key] = count(n);
  return out;
}

function account(value: unknown): CreatorAccount | null {
  const a = obj(value);
  const platform = a?.['platform'];
  const channelID = a?.['channelID'];
  const name = text(a?.['name']);
  if (!a || !isPlatform(platform as string) || !isChannelID(channelID as string) || !name) return null;
  return { platform: platform as EngagementPlatform, channelID: channelID as string, name };
}

function row(value: unknown, order: number): CreatorView | null {
  const r = obj(value);
  const primary = account(r);
  if (!r || !primary) return null;
  // The primary account first, then the other linked accounts once each.
  const accounts: CreatorAccount[] = [primary];
  for (const linked of Array.isArray(r['accounts']) ? r['accounts'] : []) {
    const a = account(linked);
    if (a && !accounts.some((seen) => seen.platform === a.platform && seen.channelID === a.channelID)) accounts.push(a);
  }
  const modules = counts(r['modules']);
  const live = counts(r['live_modules']);
  const last = typeof r['last_active_at'] === 'string' && Number.isFinite(Date.parse(r['last_active_at'])) ? r['last_active_at'] : null;
  const cost = r['cost_usd'];
  const active = r['active'] === true;
  const previous = r['previous'] === true;
  const enabledOnly = active && r['enabled_only'] === true;
  const streams = count(r['streams']);
  const view: CreatorView = {
    ...primary,
    plan: isPlan(r['plan']) ? r['plan'] : 'unknown',
    accounts,
    active,
    previous,
    enabled_only: enabledOnly,
    last_active_at: last,
    streams,
    used: count(r['used']),
    quiet_enabled: count(r['quiet_enabled']),
    disabled: count(r['disabled']),
    unknown: count(r['unknown']),
    seconds: count(r['seconds']),
    longest_streak: count(r['longest_streak']),
    uses: count(r['uses']),
    modules,
    live_modules: live,
    credits: count(r['credits']),
    cost_usd: typeof cost === 'number' && Number.isFinite(cost) && cost >= 0 ? cost : null,
    missing_costs: count(r['missing_costs']),
    key: `${primary.platform}:${primary.channelID}`,
    order,
    status: active ? (enabledOnly ? 'enabled_only' : 'active') : previous ? 'stopped' : streams > 0 ? 'seen' : 'inactive',
    moduleCount: Object.keys(modules).length,
    liveModuleCount: Object.keys(live).length,
    lastMs: last ? Date.parse(last) : null,
    haystack: accounts.map((a) => `${a.name.toLowerCase()} ${a.channelID}`).join(' '),
  };
  return view;
}

/** The report with every row checked, or null when it lacks its window or creator list. */
export function readCreators(raw: unknown): CreatorsView | null {
  const data = obj(raw);
  const window = obj(data?.['window']);
  if (!data || !window || !Array.isArray(data['creators'])) return null;
  const from = typeof window['from'] === 'string' ? window['from'] : '';
  const to = typeof window['to'] === 'string' ? window['to'] : '';
  if (!Number.isFinite(Date.parse(from)) || !Number.isFinite(Date.parse(to))) return null;
  const rows: CreatorView[] = [];
  const seen = new Set<string>();
  let skipped = 0;
  (data['creators'] as unknown[]).forEach((value, index) => {
    const view = row(value, index);
    if (!view || seen.has(view.key)) {
      skipped += 1;
      return;
    }
    seen.add(view.key);
    rows.push(view);
  });
  return {
    window: { from, to, days: count(window['days']) || DEFAULT_DAYS },
    truncated: data['truncated'] === true,
    unresolved: count(data['unresolved']),
    skipped,
    rows,
  };
}

/* ---------- Filters ---------- */

export interface FilterDef {
  key: CreatorFilter;
  label: string;
  hint: string;
  /** Shown in the chip strip; the others live in the filter sheet. */
  common: boolean;
  test: (row: CreatorView) => boolean;
}

export const FILTERS: FilterDef[] = [
  { key: 'all', label: 'Everyone', hint: 'Every listed creator', common: true, test: () => true },
  { key: 'active', label: 'Active', hint: 'Used a feature, live or offline, or went live with the bot on', common: true, test: (r) => r.active },
  { key: 'used', label: 'Used a feature', hint: 'At least one successful use, live or offline', common: true, test: (r) => r.uses > 0 },
  { key: 'enabled_only', label: 'Bot on only', hint: 'Went live with the bot on but used no feature', common: true, test: (r) => r.enabled_only },
  { key: 'new_or_back', label: 'New or back', hint: 'Active now, not in the period before', common: true, test: (r) => r.active && !r.previous },
  { key: 'retained', label: 'Kept', hint: 'Active in this period and the one before', common: true, test: (r) => r.active && r.previous },
  { key: 'stopped', label: 'Stopped', hint: 'Active in the period before, not in this one', common: true, test: (r) => r.previous && !r.active },
  { key: 'streamed', label: 'Seen live', hint: 'At least one stream observed', common: true, test: (r) => r.streams > 0 },
  { key: 'used_live', label: 'Used Dima live', hint: 'A stream with a real module use', common: false, test: (r) => r.used > 0 },
  { key: 'quiet_enabled', label: 'Bot on, no use', hint: 'A stream with the bot on and no module use', common: false, test: (r) => r.quiet_enabled > 0 },
  { key: 'disabled', label: 'Bot off', hint: 'A stream seen with the bot off', common: false, test: (r) => r.disabled > 0 },
  { key: 'unknown', label: 'Status unknown', hint: 'A stream with no clear bot status', common: false, test: (r) => r.unknown > 0 },
];
export const filterDef = (key: CreatorFilter): FilterDef => FILTERS.find((f) => f.key === key) ?? FILTERS[0];
const isFilter = (value: string | null): value is CreatorFilter => FILTERS.some((f) => f.key === value);

export const BANDS: Array<{ key: CreatorBand; label: string }> = [
  { key: 'quiet', label: 'None' },
  { key: 'exploring', label: '1' },
  { key: 'adopting', label: '2–3' },
  { key: 'integrated', label: '4–5' },
  { key: 'power', label: '6+' },
];
const isBand = (value: string | null): value is CreatorBand => BANDS.some((b) => b.key === value);
export const bandOf = (n: number): CreatorBand => (n <= 0 ? 'quiet' : n === 1 ? 'exploring' : n <= 3 ? 'adopting' : n <= 5 ? 'integrated' : 'power');

/** "2–3 modules used while live", "No module, seen live". */
export function bandText(band: CreatorBand, live: boolean): string {
  if (band === 'quiet') return live ? 'Seen live, no module used in a stream' : 'Seen live, no module use';
  const range = BANDS.find((b) => b.key === band)!.label;
  return `${range} ${range === '1' ? 'module' : 'modules'}${live ? ' used while live' : ' used'}`;
}

export const PLAN_LABEL: Record<CreatorPlan, string> = { free: 'Free', premium: 'Premium', pro: 'Pro', unknown: 'Plan unknown' };
export const PLAN_OPTIONS: CreatorPlan[] = PLANS;

/* ---------- Sorts ---------- */

export const SORTS: Array<{ key: CreatorSort; label: string }> = [
  { key: 'recent', label: 'Recent' },
  { key: 'uses', label: 'Most uses' },
  { key: 'streams', label: 'Most streams' },
  { key: 'time', label: 'Stream time' },
  { key: 'streak', label: 'Longest run' },
  { key: 'credits', label: 'Credits' },
  { key: 'name', label: 'Name A–Z' },
];
const isSort = (value: string | null): value is CreatorSort => SORTS.some((s) => s.key === value);

const byNumber = (pick: (r: CreatorView) => number) => (a: CreatorView, b: CreatorView) => pick(b) - pick(a) || a.order - b.order;
const COMPARE: Record<CreatorSort, (a: CreatorView, b: CreatorView) => number> = {
  recent: (a, b) => (b.lastMs ?? -Infinity) - (a.lastMs ?? -Infinity) || a.order - b.order,
  uses: byNumber((r) => r.uses),
  streams: byNumber((r) => r.streams),
  time: byNumber((r) => r.seconds),
  streak: byNumber((r) => r.longest_streak),
  credits: byNumber((r) => r.credits),
  name: (a, b) => a.name.localeCompare(b.name, 'en', { sensitivity: 'base' }) || a.order - b.order,
};
export const sortRows = (rows: CreatorView[], sort: CreatorSort): CreatorView[] => [...rows].sort(COMPARE[sort]);

/* ---------- Page state in the URL ---------- */

export const PAGE_SIZE = 50;

export interface CreatorsState {
  days: EngagementDays;
  filter: CreatorFilter;
  module: string | null;
  live: boolean;
  band: CreatorBand | null;
  plan: CreatorPlan | null;
  platform: EngagementPlatform | null;
  q: string;
  sort: CreatorSort;
  page: number;
  open: string | null;
}

/** Any address opens the page: unknown values fall back to the default instead of an error. */
export function parseState(query: ParamMap): CreatorsState {
  const filter = query.get('filter');
  const module = query.get('module');
  const band = query.get('band');
  const plan = query.get('plan');
  const platform = query.get('platform');
  const sort = query.get('sort');
  const page = Number(query.get('page'));
  const open = query.get('open');
  return {
    days: parseDays(query.get('days')),
    filter: isFilter(filter) ? filter : 'all',
    module: module && MODULE_KEY.test(module) ? module : null,
    live: query.get('use') === 'live' && (!!module && MODULE_KEY.test(module) || isBand(band)),
    band: isBand(band) ? band : null,
    plan: isPlan(plan) ? plan : null,
    platform: isPlatform(platform) ? platform : null,
    q: (query.get('q') ?? '').slice(0, 100),
    sort: isSort(sort) ? sort : 'recent',
    page: Number.isInteger(page) && page > 1 ? Math.min(page, 40) : 1,
    open: open && /^(twitch|kick):[1-9]\d{0,19}$/.test(open) ? open : null,
  };
}

/** The URL form of a state change: defaults become null so `queryParamsHandling: 'merge'` removes them. */
export function stateParams(state: Partial<CreatorsState>): Record<string, string | number | null> {
  const out: Record<string, string | number | null> = {};
  if ('days' in state) out['days'] = state.days === DEFAULT_DAYS ? null : state.days!;
  if ('filter' in state) out['filter'] = state.filter === 'all' ? null : state.filter!;
  if ('module' in state) out['module'] = state.module || null;
  if ('live' in state) out['use'] = state.live ? 'live' : null;
  if ('band' in state) out['band'] = state.band || null;
  if ('plan' in state) out['plan'] = state.plan || null;
  if ('platform' in state) out['platform'] = state.platform || null;
  if ('q' in state) out['q'] = state.q?.trim() || null;
  if ('sort' in state) out['sort'] = state.sort === 'recent' ? null : state.sort!;
  if ('page' in state) out['page'] = state.page && state.page > 1 ? state.page : null;
  if ('open' in state) out['open'] = state.open || null;
  return out;
}

/** Rows that pass the sheet filters and the search, before the chip filter: the base every chip counts on. */
export function baseRows(rows: CreatorView[], state: CreatorsState): CreatorView[] {
  const q = state.q.trim().toLowerCase();
  return rows.filter((r) => {
    if (state.module && !((state.live ? r.live_modules : r.modules)[state.module] > 0)) return false;
    if (state.band) {
      const n = state.live ? r.liveModuleCount : r.moduleCount;
      if (state.band === 'quiet' ? !(r.streams > 0 && n === 0) : bandOf(n) !== state.band) return false;
    }
    if (state.plan && r.plan !== state.plan) return false;
    if (state.platform && !r.accounts.some((a) => a.platform === state.platform)) return false;
    if (q && !r.haystack.includes(q)) return false;
    return true;
  });
}

/** Module keys to offer in the sheet: the known ones in the usual order, then anything the rows add. */
export function moduleOptions(rows: CreatorView[], current: string | null): Array<{ key: string; label: string }> {
  const keys = new Set<string>();
  for (const r of rows) for (const key of Object.keys(r.modules)) keys.add(key);
  if (current) keys.add(current);
  return [...keys].map((key) => ({ key, label: moduleLabel(key) })).sort((a, b) => a.label.localeCompare(b.label));
}
