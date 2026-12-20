import type { EcosystemReport, GrowthSummary } from '../../services/growth-api.service';
import { formatNumber, formatShare } from '../../shared/format';

/*
 * What this page reads from the two growth reports, mirrored from the Go JSON in
 * `dima-growth/` (ecosystem.go, summary.go, enrollment.go, measurements.go, activity.go).
 * The service's own interfaces are converted with a plain `as`, so a field that changes type
 * there fails the build here instead of drawing a wrong number.
 */

export interface ReportWindow {
  days: number;
  from: string;
  to: string;
  retention_years: number;
}

/** A half-open 24-hour checkpoint after signup. `rate` is null while nobody is eligible. */
export interface ReturnWindow {
  from_hour_inclusive: number;
  to_hour_exclusive: number;
  eligible: number;
  returned: number;
  incomplete: number;
  rate: number | null;
}

export interface Membership {
  creators: number;
  previous_creators: number;
  retained_creators: number;
  rate: number | null;
}

export interface ChannelActivity {
  uses: number;
  active_channels: number;
  authorized_channels: number;
  ecosystem_channels: number;
  feature_configured: number;
}

export interface ModuleActivity extends ChannelActivity {
  active_creators: number;
  adopted_creators: number;
  lost_creators: number;
  retained_creators: number;
}

export interface ModerationTotal {
  action: string;
  reason: string;
  initiator: string;
  count: number;
}

export interface Measurements {
  tts_credits_spent: number;
  tts_characters: number;
  overlay_seconds: number;
  stream_seconds: number;
  commands_by_kind: Record<string, number>;
  tts_by_tier: Record<string, number>;
  moderation: ModerationTotal[];
}

export interface StreamTotals {
  identified: number;
  closed: number;
  seconds: number;
  modules_total: number;
  modules_average: number;
  modules_max: number;
}

export interface EcosystemView extends ChannelActivity {
  window: ReportWindow;
  /** Active: a successful module use (any scope, offline too) or a live stream seen with the bot on. */
  active_creators_1d: number;
  active_creators_7d: number;
  active_creators_30d: number;
  /** Of the 30-day count, active only through a bot-on live stream with no module use. Absent before Step 4.6. */
  enabled_only_creators?: number;
  new_creators: number;
  retained_creators: number;
  returning_creators: number;
  inactive_creators: number;
  goal: { year: number; active_creators: number; remaining: number; progress: number };
  modules: Record<string, ModuleActivity>;
  bands: Record<string, Membership>;
  pairs: Array<Membership & { modules: string[] }>;
  retention: { days: number; signups: number; d1: ReturnWindow; d7: ReturnWindow; d30: ReturnWindow; d90: ReturnWindow };
  metrics: Record<string, Record<string, number>>;
  measurements: Measurements;
  streams: StreamTotals;
}

export interface PlatformCounts {
  accounts: number;
  creators: number;
}

export interface Enrollment {
  visitors: number;
  registration_starts: number;
  visitors_started: number;
  signups: number;
  signups_after_start: number;
  authorized_creators: number;
  broadcasters: { twitch: PlatformCounts; kick: PlatformCounts };
  first_configuration_creators: number;
  first_execution_creators: number;
  d7: ReturnWindow;
  d30: ReturnWindow;
}

export interface SourceRow {
  source: string;
  visitors: number;
  signups: number;
  activated: number;
}

export interface SummaryView {
  window: ReportWindow;
  enrollment: Enrollment;
  product_actions: Record<string, { events: number; creators: number }>;
  measurements: Measurements;
  visitors: number;
  signups: number;
  active_creators: number;
  active_channels: number;
  authorized_channels: number;
  ecosystem_channels: number;
  creators_3plus: number;
  modules: Record<string, number>;
  funnel: Array<{ step: string; unit: string; count: number; conversion_from_previous: number }>;
  attribution: { model: string; attributed_signups: number; unattributed_signups: number; attributed_activated: number };
  acquisition: SourceRow[];
  samples: {
    events: number;
    visit_events: number;
    signup_events: number;
    link_events: number;
    module_used_events: number;
    module_activity_total: number;
  };
}

const EMPTY_MEASUREMENTS: Measurements = {
  tts_credits_spent: 0,
  tts_characters: 0,
  overlay_seconds: 0,
  stream_seconds: 0,
  commands_by_kind: {},
  tts_by_tier: {},
  moderation: [],
};

const NO_BROADCASTERS = { twitch: { accounts: 0, creators: 0 }, kick: { accounts: 0, creators: 0 } };

/** The report with every list and map present, so a missing part reads as "nothing yet", never a crash. */
export function ecosystemView(report: EcosystemReport): EcosystemView {
  const view = report as EcosystemView;
  return {
    ...view,
    modules: view.modules ?? {},
    bands: view.bands ?? {},
    pairs: view.pairs ?? [],
    metrics: view.metrics ?? {},
    measurements: { ...EMPTY_MEASUREMENTS, ...view.measurements },
  };
}

export function summaryView(report: GrowthSummary): SummaryView {
  const view = report as SummaryView;
  return {
    ...view,
    product_actions: view.product_actions ?? {},
    modules: view.modules ?? {},
    funnel: view.funnel ?? [],
    acquisition: view.acquisition ?? [],
    measurements: { ...EMPTY_MEASUREMENTS, ...view.measurements },
    enrollment: { ...view.enrollment, broadcasters: { ...NO_BROADCASTERS, ...view.enrollment?.broadcasters } },
  };
}

/* ---------- Collection coverage ---------- */

/** First-party collection started on this UTC day; nothing older was imported. */
export const COLLECTION_START = Date.UTC(2026, 11, 13);
export const COLLECTION_START_LABEL = 'Dec 13, 2026';
const DAY_MS = 86_400_000;

export interface Coverage {
  /** Whole or part UTC days of the window that fall after collection started. */
  covered: number;
  total: number;
  partial: boolean;
}

export function coverage(window: ReportWindow | null | undefined): Coverage {
  if (!window) return { covered: 0, total: 0, partial: false };
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const start = Math.max(from, COLLECTION_START);
  const covered = Math.max(0, Math.min(window.days, Math.ceil((to - start) / DAY_MS)));
  return { covered, total: window.days, partial: Number.isFinite(from) && start > from };
}

/** Whether the 30 days before a window have data to compare with: none, some, or all of them. */
export function previousPeriod(window: ReportWindow | null | undefined): 'none' | 'partial' | 'full' {
  if (!window) return 'none';
  const from = Date.parse(window.from);
  if (!(from > COLLECTION_START)) return 'none';
  return from - window.days * DAY_MS >= COLLECTION_START ? 'full' : 'partial';
}

/** "Jan 12, 2027": the day comparisons with the previous `days` start or complete. */
export function collectionDay(afterDays: number): string {
  return utcDay(COLLECTION_START + afterDays * DAY_MS, true);
}

/** "Dec 13" or "Dec 13, 2026" in UTC: the reports count whole UTC days. */
export function utcDay(value: string | number, withYear = false): string {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return '—';
  return date.toLocaleDateString('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC', ...(withYear ? { year: 'numeric' } : {}) });
}

/** "Nov 13 – Dec 13, 2026 (UTC)". */
export function windowLabel(window: ReportWindow | null | undefined): string {
  if (!window) return '';
  const fromYear = new Date(window.from).getUTCFullYear();
  const toYear = new Date(window.to).getUTCFullYear();
  return `${utcDay(window.from, fromYear !== toYear)} – ${utcDay(window.to, true)} (UTC)`;
}

/* ---------- Numbers ---------- */

/** A 0..1 fraction as "12%", "0.4%"; null (no one to measure) as an em dash. */
export function rate(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '—';
  return formatShare(value * 10_000, 10_000);
}

/** Part of a whole as a share, or an em dash when the whole is zero (never a fake 0%). */
export function shareOf(part: number, whole: number): string {
  return whole > 0 ? formatShare(part, whole) : '—';
}

/** Bar width in percent, with a visible sliver for any non-zero value. */
export function barWidth(part: number, whole: number): number {
  if (!(whole > 0) || !(part > 0)) return 0;
  return Math.max(2, Math.min(100, (part / whole) * 100));
}

/** "3 h 20 min", "45 min", "30 s", "0 s". */
export function formatSeconds(seconds: number | null | undefined): string {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds < 0) return '—';
  if (seconds < 60) return `${Math.round(seconds)} s`;
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours >= 100) return `${formatNumber(hours)} h`;
  const rest = minutes % 60;
  return rest ? `${hours} h ${rest} min` : `${hours} h`;
}

export const sum = (values: number[]): number => values.reduce((total, value) => total + (Number.isFinite(value) ? value : 0), 0);

/* ---------- Plain names ---------- */

const titleCase = (key: string): string => {
  const words = key.replace(/[_-]+/g, ' ').trim();
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Unknown';
};

/** Modules in the order the owner thinks about them; anything the service adds later falls back to its key. */
export const MODULES: Record<string, { label: string; counts: string }> = {
  commands: { label: 'Commands', counts: 'successful chat commands' },
  tts: { label: 'Text to speech', counts: 'messages read aloud' },
  timers: { label: 'Timers', counts: 'timed messages sent' },
  alerts: { label: 'Alerts', counts: 'alerts queued in OBS' },
  overlays: { label: 'Overlays', counts: 'Overlay Studio uses' },
  triggers: { label: 'Triggers', counts: 'trigger runs accepted' },
  moderation: { label: 'Chat protection', counts: 'actions applied in chat' },
  ai: { label: 'AI chat', counts: 'chat turns reaching the model' },
  pets: { label: 'Pets', counts: 'pet interactions played' },
  rewards: { label: 'Channel rewards', counts: 'uses' },
  sounds: { label: 'Sounds', counts: 'uses' },
  widgets: { label: 'Widgets', counts: 'uses' },
  goals: { label: 'Goals', counts: 'uses' },
  roulettes: { label: 'Roulettes', counts: 'uses' },
  clips: { label: 'Clips', counts: 'uses' },
  games: { label: 'Games', counts: 'uses' },
  analytics: { label: 'Analytics', counts: 'uses' },
};
export const moduleLabel = (key: string): string => MODULES[key]?.label ?? titleCase(key);

export const BANDS: Array<{ key: string; label: string; range: string }> = [
  { key: 'exploring', label: 'Exploring', range: '1 module' },
  { key: 'adopting', label: 'Adopting', range: '2–3 modules' },
  { key: 'integrated', label: 'Integrated', range: '4–5 modules' },
  { key: 'power', label: 'Power users', range: '6+ modules' },
];

const SOURCES: Record<string, string> = {
  direct: 'Direct',
  referral: 'Referral links',
  search: 'Search engines',
  social: 'Social media',
  email: 'Email',
  paid: 'Paid ads',
  twitch: 'Twitch',
  kick: 'Kick',
  docs: 'Docs',
  partner: 'Partners',
  other: 'Other',
};
export const sourceLabel = (key: string): string => SOURCES[key] ?? titleCase(key);

const PLATFORMS: Record<string, string> = { twitch: 'Twitch', kick: 'Kick' };
export const platformLabel = (key: string): string => PLATFORMS[key] ?? titleCase(key);

const PRODUCT_ACTIONS: Record<string, { label: string; hint: string }> = {
  command_saved: { label: 'Saved a command', hint: 'Owner saves in the command editor' },
  overlay_saved: { label: 'Saved an overlay', hint: 'Owner saves in Overlay Studio' },
  voice_selected: { label: 'Picked a voice', hint: 'Chose a text-to-speech voice' },
  editor_limit_reached: { label: 'Hit an editor limit', hint: 'Reached a plan limit while editing: an upgrade moment' },
};
export const productAction = (key: string) => PRODUCT_ACTIONS[key] ?? { label: titleCase(key), hint: '' };

const COMMAND_KINDS: Record<string, string> = { custom: 'Custom commands', built_in: 'Built-in commands' };
export const commandKindLabel = (key: string): string => COMMAND_KINDS[key] ?? titleCase(key);

const VOICE_TIERS: Record<string, string> = { standard: 'Standard voice', quality: 'Quality voice', ai: 'AI voices', unknown: 'Tier not recorded' };
export const voiceTierLabel = (key: string): string => VOICE_TIERS[key] ?? titleCase(key);

const ACTIONS: Record<string, [string, string]> = {
  ban: ['ban', 'bans'],
  timeout: ['timeout', 'timeouts'],
  message_deleted: ['deleted message', 'deleted messages'],
  attack_mitigated: ['attack stopped', 'attacks stopped'],
};
export const actionLabel = (key: string, count: number): string => {
  const names = ACTIONS[key] ?? [titleCase(key).toLowerCase(), titleCase(key).toLowerCase()];
  return `${formatNumber(count)} ${count === 1 ? names[0] : names[1]}`;
};

const REASONS: Record<string, string> = {
  follow_bot: 'Follow bots',
  spam: 'Spam',
  ads: 'Ads',
  self_promotion: 'Self-promotion',
  profanity: 'Profanity',
  insults: 'Insults',
  scam: 'Scams',
  raid: 'Raid attacks',
  rule: 'Channel rules',
  other: 'Other',
};
export const reasonLabel = (key: string): string => REASONS[key] ?? titleCase(key);

/** Quantities that modules report besides their uses, as plain words. Seconds are shown as time. */
const METRICS: Record<string, string> = {
  'commands.created': 'created',
  'commands.enabled': 'turned on',
  'timers.active': 'turned on',
  'overlays.connected': 'OBS connections',
  'overlays.component': 'visible components',
  'overlays.active_seconds': 'connected',
  'triggers.activated': 'turned on',
  'triggers.actions': 'actions run',
  'tts.credits': 'credits reported',
  'tts.characters': 'characters',
  'ai.requests': 'requests',
  'ai.credits': 'credits on answers',
  'ai.tokens': 'tokens',
  'pets.sessions': 'sessions',
  'pets.interactions': 'interactions',
  'pets.active_seconds': 'on screen',
  'alerts.delivered': 'delivered',
};

/** "Created 3 · turned on 2 · connected 4 h" for one module, only the quantities that are above zero. */
export function metricLine(values: Record<string, number> | undefined, module: string): string {
  if (!values) return '';
  const parts = Object.entries(values)
    .filter(([, value]) => value > 0)
    .map(([metric, value]) => {
      const label = METRICS[`${module}.${metric}`] ?? metric.replace(/_/g, ' ');
      return metric.endsWith('_seconds') ? `${label} ${formatSeconds(value)}` : `${formatNumber(value)} ${label}`;
    });
  const line = parts.join(' · ');
  return line ? line.charAt(0).toUpperCase() + line.slice(1) : '';
}
