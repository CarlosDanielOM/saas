import type { ParamMap } from '@angular/router';

import type { EngagementDays, EngagementPlatform, TimelineEvent, TimelineKind } from '../../services/growth-api.service';
import { dateTime, formatNumber, formatUSD, plural } from '../../shared/format';
import { DEFAULT_DAYS, PLATFORM_LABEL, isPlatform, parseDays } from '../engagement/engagement-model';
import { moduleLabel, productAction } from '../growth/growth-model';
import { PLAN_LABEL, moduleList } from '../creator-health/creator-health-model';

/*
 * What a creator's timeline reads from `/admin-site/growth/creator-timeline/:platform/:channelID` and how each event
 * reads in plain words. Without a window or an events list the report is "couldn't be read". An event with an unknown
 * kind or time is left out and counted. Visits are shown but never treated as activity; use with no stream linked
 * says it could still have been live. A stream's time is its first sign in the period, never its start.
 */

const KINDS: TimelineKind[] = [
  'signup', 'account_authorized', 'dashboard_return', 'feature_configured', 'product_action', 'stream',
  'offline_use', 'subscription_paid', 'subscription_state', 'pack_paid', 'replay',
];
const STATES = ['used', 'quiet_enabled', 'disabled', 'unknown'] as const;
const MODULE_KEY = /^[a-z][a-z0-9_]{0,39}$/;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

type Obj = Record<string, unknown>;
const obj = (value: unknown): Obj | null => (value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : null);
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0);
const word = (value: unknown, max = 40): string => (typeof value === 'string' && /^[a-z][a-z0-9_]*$/.test(value) ? value.slice(0, max) : '');
const time = (value: unknown): string | null => (typeof value === 'string' && Number.isFinite(Date.parse(value)) ? value : null);

/* ---------- Filters ---------- */

export type TimelineShow = 'all' | 'streams' | 'setup' | 'use' | 'money' | 'replays' | 'visits' | 'friction';
export const SHOWS: Array<{ key: TimelineShow; label: string; hint: string }> = [
  { key: 'all', label: 'Everything', hint: 'Every event in the period' },
  { key: 'friction', label: 'Possible friction', hint: 'Replays with errors, refusals or repeat clicks; streams with nothing used or the bot off; editor limits' },
  { key: 'streams', label: 'Streams', hint: 'Each stream Dima saw, with its bot status and uses' },
  { key: 'use', label: 'Use', hint: 'Streams and use with no stream linked' },
  { key: 'setup', label: 'Setup', hint: 'Setup saves and editor actions' },
  { key: 'money', label: 'Payments', hint: 'Subscription payments and states, credit packs' },
  { key: 'replays', label: 'Replays', hint: 'Recorded dashboard sessions, for creators who turned replays on' },
  { key: 'visits', label: 'Visits', hint: 'Signup, account approval and dashboard visits: not bot use' },
];
const isShow = (value: string | null): value is TimelineShow => SHOWS.some((s) => s.key === value);

const GROUPS: Record<TimelineKind, TimelineShow[]> = {
  signup: ['visits'],
  account_authorized: ['visits'],
  dashboard_return: ['visits'],
  feature_configured: ['setup'],
  product_action: ['setup'],
  stream: ['streams', 'use'],
  offline_use: ['use'],
  subscription_paid: ['money'],
  subscription_state: ['money'],
  pack_paid: ['money'],
  replay: ['replays'],
};

/* ---------- Events ---------- */

export type Tone = 'ok' | 'warn' | 'muted' | 'accent';

export interface EventView extends TimelineEvent {
  key: string;
  ms: number;
  icon: string;
  title: string;
  /** Plain facts under the title, joined with " · ". */
  detail: string;
  /** One short state chip, when the event has one. */
  chip: { label: string; tone: Tone } | null;
  friction: boolean;
  groups: TimelineShow[];
}

export interface TimelineView {
  window: { days: number; from: string; to: string };
  truncated: boolean;
  skipped: number;
  name: string | null;
  events: EventView[];
}

const STREAM_CHIP: Record<(typeof STATES)[number], { label: string; tone: Tone }> = {
  used: { label: 'Used Dima', tone: 'ok' },
  quiet_enabled: { label: 'Bot on, no use', tone: 'warn' },
  disabled: { label: 'Bot off', tone: 'warn' },
  unknown: { label: 'Status unclear', tone: 'muted' },
};

const SUB_STATUS: Record<string, { text: string; tone: Tone }> = {
  active: { text: 'Subscription active', tone: 'ok' },
  trialing: { text: 'Trial started', tone: 'accent' },
  canceling: { text: 'Set the plan to cancel', tone: 'warn' },
  canceled: { text: 'Subscription canceled', tone: 'warn' },
  ended: { text: 'Subscription ended', tone: 'warn' },
  past_due: { text: 'Payment past due', tone: 'warn' },
  unpaid: { text: 'Payment failed', tone: 'warn' },
  revoked: { text: 'Subscription revoked', tone: 'warn' },
};

const planName = (plan: string | undefined): string =>
  plan && plan in PLAN_LABEL ? PLAN_LABEL[plan as keyof typeof PLAN_LABEL] : plan ? plan.charAt(0).toUpperCase() + plan.slice(1) : '';
const money = (cents: number | undefined): string => (typeof cents === 'number' ? formatUSD(cents / 100) : '');
const times = (n: number | undefined): string => (n && n > 1 ? ` ×${formatNumber(n)}` : '');
/** "5:10 PM", or "Dec 15, 5:10 PM" when the end is on another local day than the first sign. */
function endClock(at: string, ended: string): string {
  const end = new Date(ended);
  return new Date(at).toDateString() === end.toDateString()
    ? end.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })
    : dateTime(ended);
}

function describe(e: TimelineEvent): Pick<EventView, 'icon' | 'title' | 'detail' | 'chip' | 'friction'> {
  const where = e.platform ? PLATFORM_LABEL[e.platform] : '';
  switch (e.kind) {
    case 'signup':
      return { icon: 'user', title: 'Signed up', detail: where, chip: null, friction: false };
    case 'account_authorized':
      return { icon: 'key', title: where ? `Approved a ${where} account` : 'Approved an account', detail: '', chip: null, friction: false };
    case 'dashboard_return':
      return {
        icon: 'monitor',
        title: `Came back to the dashboard${times(e.count)}`,
        detail: 'A visit, not bot use',
        chip: null,
        friction: false,
      };
    case 'feature_configured':
      return {
        icon: 'settings',
        title: e.module ? `Saved a ${moduleLabel(e.module)} setup` : 'Saved a setup',
        detail: where,
        chip: null,
        friction: false,
      };
    case 'product_action': {
      const action = e.action === 'credit_pack_purchased'
        ? { label: 'Credit pack purchase recorded', hint: 'Product event' }
        : productAction(e.action ?? '');
      const limit = e.action === 'editor_limit_reached';
      return {
        icon: limit ? 'alert' : 'note',
        title: `${action.label}${times(e.count)}`,
        detail: [e.module ? moduleLabel(e.module) : '', action.hint].filter(Boolean).join(' · '),
        chip: limit ? { label: 'Plan limit', tone: 'warn' } : null,
        friction: limit,
      };
    }
    case 'stream': {
      // `at` is the first sign of the stream in the period, not its start, so no length is worked out from it.
      const state = e.state ?? 'unknown';
      const parts: string[] = [];
      if (e.ended_at && Date.parse(e.ended_at) === Date.parse(e.at)) parts.push('Only the end was seen');
      else if (e.ended_at) parts.push(`End seen ${endClock(e.at, e.ended_at)}`);
      else parts.push('End not seen');
      parts.push(e.count ? plural(e.count, 'use') : 'no use');
      const mods = moduleList(e.modules ?? {});
      if (mods) parts.push(mods);
      return {
        icon: 'pulse',
        title: `${where || 'Live'} stream`,
        detail: parts.join(' · '),
        chip: STREAM_CHIP[state],
        friction: state === 'quiet_enabled' || state === 'disabled',
      };
    }
    case 'offline_use':
      return {
        icon: 'bolt',
        title: `Used ${e.module ? moduleLabel(e.module) : 'a feature'} with no stream linked${times(e.count)}`,
        detail: 'Could have been during a stream · counts as activity',
        chip: null,
        friction: false,
      };
    case 'subscription_paid':
      return {
        icon: 'dollar',
        title: e.plan && e.plan !== 'unknown' ? `Paid for ${planName(e.plan)}` : 'Paid for a subscription',
        detail: [money(e.amount_cents), 'Could be a renewal'].filter(Boolean).join(' · '),
        chip: { label: 'Payment', tone: 'ok' },
        friction: false,
      };
    case 'subscription_state': {
      const status = SUB_STATUS[e.status ?? ''] ?? { text: e.status ? `Subscription ${e.status.replace(/_/g, ' ')}` : 'Subscription changed', tone: 'muted' as Tone };
      return { icon: 'credits', title: status.text, detail: planName(e.plan), chip: null, friction: false };
    }
    case 'pack_paid':
      return { icon: 'credits', title: 'Bought a credit pack', detail: money(e.amount_cents), chip: { label: 'Payment', tone: 'ok' }, friction: false };
    case 'replay': {
      const errors = e.errors ?? 0;
      const repeats = e.repeats ?? 0;
      const parts = [errors ? plural(errors, 'error or refusal', 'errors or refusals') : '', repeats ? plural(repeats, 'repeat click') : ''].filter(Boolean);
      return {
        icon: 'play',
        title: 'Dashboard session recorded',
        detail: parts.length ? parts.join(' · ') : 'No errors, refusals or repeat clicks',
        chip: parts.length ? { label: 'Possible friction', tone: 'warn' } : null,
        friction: parts.length > 0,
      };
    }
  }
}

function event(value: unknown, index: number): EventView | null {
  const e = obj(value);
  const kind = e?.['kind'];
  const at = time(e?.['at']);
  if (!e || !at || !KINDS.includes(kind as TimelineKind)) return null;
  const raw: TimelineEvent = { at, kind: kind as TimelineKind };
  if (isPlatform(e['platform'] as string)) raw.platform = e['platform'] as EngagementPlatform;
  const module = word(e['module']);
  if (module && MODULE_KEY.test(module)) raw.module = module;
  const action = word(e['action']);
  if (action) raw.action = action;
  if (STATES.includes(e['state'] as (typeof STATES)[number])) raw.state = e['state'] as TimelineEvent['state'];
  const modules: Record<string, number> = {};
  for (const [key, n] of Object.entries(obj(e['modules']) ?? {})) if (MODULE_KEY.test(key) && count(n)) modules[key] = count(n);
  if (Object.keys(modules).length) raw.modules = modules;
  if (count(e['count'])) raw.count = count(e['count']);
  const ended = time(e['ended_at']);
  if (ended) raw.ended_at = ended;
  const plan = word(e['plan'], 20);
  if (plan) raw.plan = plan;
  const status = word(e['status'], 30);
  if (status) raw.status = status;
  if (typeof e['amount_cents'] === 'number' && Number.isFinite(e['amount_cents']) && e['amount_cents'] >= 0) raw.amount_cents = e['amount_cents'];
  if (typeof e['session'] === 'string' && UUID.test(e['session'])) raw.session = e['session'].toLowerCase();
  if (count(e['errors'])) raw.errors = count(e['errors']);
  if (count(e['repeats'])) raw.repeats = count(e['repeats']);
  if (raw.kind === 'replay' && !raw.session) return null;
  const words = describe(raw);
  const groups = [...GROUPS[raw.action === 'credit_pack_purchased' ? 'pack_paid' : raw.kind]];
  if (words.friction) groups.push('friction');
  return { ...raw, ...words, groups, key: `${index}:${raw.kind}:${at}`, ms: Date.parse(at) };
}

/** The timeline with every event checked, newest first, or null when it lacks its window or events list. */
export function readTimeline(raw: unknown): TimelineView | null {
  const data = obj(raw);
  const window = obj(data?.['window']);
  if (!data || !window || !Array.isArray(data['events'])) return null;
  const from = typeof window['from'] === 'string' ? window['from'] : '';
  const to = typeof window['to'] === 'string' ? window['to'] : '';
  if (!Number.isFinite(Date.parse(from)) || !Number.isFinite(Date.parse(to))) return null;
  const events: EventView[] = [];
  let skipped = 0;
  (data['events'] as unknown[]).forEach((value, index) => {
    const view = event(value, index);
    if (view) events.push(view);
    else skipped += 1;
  });
  events.sort((a, b) => b.ms - a.ms);
  const name = typeof data['name'] === 'string' && data['name'].trim() ? data['name'].trim().slice(0, 100) : null;
  return { window: { from, to, days: count(window['days']) || DEFAULT_DAYS }, truncated: data['truncated'] === true, skipped, name, events };
}

/* ---------- Page state in the URL ---------- */

export const PAGE_SIZE = 100;

export interface TimelineState {
  days: EngagementDays;
  show: TimelineShow;
  page: number;
}

export function parseState(query: ParamMap): TimelineState {
  const show = query.get('show');
  const page = Number(query.get('page'));
  return {
    days: parseDays(query.get('days')),
    show: isShow(show) ? show : 'all',
    page: Number.isInteger(page) && page > 1 ? Math.min(page, 3) : 1,
  };
}

export function stateParams(state: Partial<TimelineState>): Record<string, string | number | null> {
  const out: Record<string, string | number | null> = {};
  if ('days' in state) out['days'] = state.days === DEFAULT_DAYS ? null : state.days!;
  if ('show' in state) out['show'] = state.show === 'all' ? null : state.show!;
  if ('page' in state) out['page'] = state.page && state.page > 1 ? state.page : null;
  return out;
}
