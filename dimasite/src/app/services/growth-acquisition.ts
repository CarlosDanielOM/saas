/**
 * Anonymous acquisition signals for DomDimaBot's own growth statistics (dima-growth through the
 * API). Framework-free so the prerendered landing runtime can use it without Angular.
 *
 * What is sent: `POST {API}/growth/acquisition` with `{ event, visitor, source? }` only. The
 * visitor is a random 32-hex pseudonym kept in this browser; `source` is one word from the
 * engine's closed list (never a URL, referrer or campaign text). No cookies, tokens, session data
 * or referrer header are sent, and the request never blocks navigation.
 *
 * When nothing is sent: signed-in browsers, Do Not Track / Global Privacy Control, the local
 * opt-out below, development hosts and builds, automated browsers, embedded frames, and any page
 * other than the public landing (visit) or a real Twitch sign-in start (registration_started).
 * This is separate from the site's other measurement and changes nothing about it.
 */

export type AcquisitionEvent = 'visit' | 'registration_started';

/** dima-growth `sources` (event.go). Anything else is rejected by the engine. */
export const ACQUISITION_SOURCES = [
  'direct', 'referral', 'search', 'social', 'email', 'paid', 'twitch', 'kick', 'docs', 'partner', 'other'
] as const;
export type AcquisitionSource = (typeof ACQUISITION_SOURCES)[number];

export const GROWTH_VISITOR_KEY = 'dimasite.growth.visitor.v1';
export const GROWTH_OPT_OUT_KEY = 'dimasite.growth.optout.v1';
/** Per-tab marker: one visit per visitor per tab session. */
export const GROWTH_VISIT_SENT_KEY = 'dimasite.growth.visit-sent.v1';
/** A pseudonym older than this starts over, so one browser is not followed indefinitely. */
export const GROWTH_VISITOR_MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;

const VISITOR_PATTERN = /^[0-9a-f]{32}$/;
/** CheckoutIntentService keeps a validated /r/:code here (sessionStorage). */
const PENDING_REFERRAL_KEY = 'referral.pendingCode';

// ---------------------------------------------------------------------------------------------
// Pure helpers (unit-testable, no browser globals)

/** True only for the public landing page in either language: `/`, `/es`, `/es/`. */
export function isAcquisitionLandingPath(pathname: string): boolean {
  return /^\/(?:es\/?)?$/.test(pathname);
}

export function isValidVisitor(value: unknown): value is string {
  return typeof value === 'string' && VISITOR_PATTERN.test(value);
}

/** 16 random bytes as 32 lowercase hex characters. */
export function visitorFromBytes(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

export interface StoredVisitor {
  id: string;
  at: number;
}

/** Parses the stored pseudonym; returns null when missing, malformed, from the future or too old. */
export function parseStoredVisitor(raw: string | null, now: number): StoredVisitor | null {
  if (!raw) return null;
  try {
    const value = JSON.parse(raw) as Partial<StoredVisitor> | null;
    if (!value || !isValidVisitor(value.id) || typeof value.at !== 'number' || !Number.isFinite(value.at)) return null;
    if (value.at > now + 60_000 || now - value.at > GROWTH_VISITOR_MAX_AGE_MS) return null;
    return { id: value.id, at: value.at };
  } catch {
    return null;
  }
}

export interface PrivacySignals {
  doNotTrack?: string | null;
  windowDoNotTrack?: string | null;
  msDoNotTrack?: string | null;
  globalPrivacyControl?: boolean | null;
}

/** Do Not Track (any vendor spelling) or Global Privacy Control. */
export function privacySignalsOptOut(signals: PrivacySignals): boolean {
  const dnt = [signals.doNotTrack, signals.windowDoNotTrack, signals.msDoNotTrack]
    .some((value) => value === '1' || value === 'yes');
  return dnt || signals.globalPrivacyControl === true;
}

const SEARCH_HOSTS = /(^|\.)(google|bing|duckduckgo|yahoo|yandex|baidu|ecosia|startpage|qwant|naver|seznam)\.[a-z.]+$|(^|\.)search\.brave\.com$|(^|\.)kagi\.com$/;
const SOCIAL_HOSTS = /(^|\.)(x\.com|t\.co|twitter\.com|facebook\.com|fb\.com|instagram\.com|threads\.net|reddit\.com|youtube\.com|youtu\.be|tiktok\.com|discord\.com|discord\.gg|discordapp\.com|linkedin\.com|lnkd\.in|bsky\.app|mastodon\.social|pinterest\.com|tumblr\.com|telegram\.org|t\.me|whatsapp\.com|snapchat\.com)$/;
const SOCIAL_NAMES = new Set(['x', 'twitter', 'facebook', 'fb', 'instagram', 'ig', 'threads', 'reddit', 'youtube', 'yt', 'tiktok', 'discord', 'linkedin', 'bluesky', 'bsky', 'mastodon', 'pinterest', 'tumblr', 'telegram', 'whatsapp', 'snapchat']);
const SEARCH_NAMES = new Set(['google', 'bing', 'duckduckgo', 'ddg', 'yahoo', 'yandex', 'baidu', 'ecosia', 'brave', 'kagi', 'startpage', 'qwant']);

export interface SourceInput {
  /** `document.referrer` (may be empty). */
  referrer: string;
  /** `location.search` of the landing page. */
  search: string;
  /** `location.hostname` of the landing page. */
  ownHost: string;
  /** A validated referral code is waiting from /r/:code. */
  hasPendingReferral: boolean;
}

function registrableHost(host: string): string {
  return host.toLowerCase().replace(/^www\./, '');
}

function sourceFromName(name: string): AcquisitionSource | null {
  if (name === 'twitch') return 'twitch';
  if (name === 'kick') return 'kick';
  if (name === 'docs' || name === 'dimadocs') return 'docs';
  if (SOCIAL_NAMES.has(name)) return 'social';
  if (SEARCH_NAMES.has(name)) return 'search';
  return null;
}

/**
 * Maps the landing's arrival into one allowlisted source word. Only the word is sent; the
 * referrer and query stay in the browser.
 *
 * Order: utm_medium (email / paid / partner) → referral programme link → utm_source → referrer
 * host → direct. Our own pages count as direct. Unknown outside sites and unknown utm_source
 * values are `other`.
 */
export function classifyAcquisitionSource(input: SourceInput): AcquisitionSource {
  let params: URLSearchParams;
  try {
    params = new URLSearchParams(input.search);
  } catch {
    params = new URLSearchParams();
  }
  const medium = (params.get('utm_medium') ?? '').trim().toLowerCase();
  const utmSource = (params.get('utm_source') ?? params.get('ref') ?? '').trim().toLowerCase();

  if (/^(e-?mail|newsletter)$/.test(medium)) return 'email';
  if (/^(cpc|ppc|cpm|paid|paid[-_ ]?social|paidsocial|display|ads?|sponsored)$/.test(medium)) return 'paid';
  if (/^(partner|partners|affiliate|affiliates)$/.test(medium)) return 'partner';
  if (input.hasPendingReferral) return 'referral';
  if (medium === 'social') return sourceFromName(utmSource) ?? 'social';
  if (utmSource) return sourceFromName(utmSource) ?? 'other';

  let refHost = '';
  try {
    refHost = input.referrer ? registrableHost(new URL(input.referrer).hostname) : '';
  } catch {
    refHost = '';
  }
  if (!refHost) return 'direct';

  const own = registrableHost(input.ownHost);
  if (refHost === 'docs.domdimabot.com' || (own && refHost === `docs.${own}`)) return 'docs';
  if (refHost === own || refHost === 'domdimabot.com' || refHost.endsWith('.domdimabot.com')) return 'direct';
  if (refHost === 'twitch.tv' || refHost.endsWith('.twitch.tv')) return 'twitch';
  if (refHost === 'kick.com' || refHost.endsWith('.kick.com')) return 'kick';
  if (SEARCH_HOSTS.test(refHost)) return 'search';
  if (SOCIAL_HOSTS.test(refHost)) return 'social';
  return 'other';
}

export interface AcquisitionPayload {
  event: AcquisitionEvent;
  visitor: string;
  source?: AcquisitionSource;
}

/** The exact body sent; `source` only on visit. */
export function buildAcquisitionPayload(event: AcquisitionEvent, visitor: string, source?: AcquisitionSource): AcquisitionPayload {
  return event === 'visit' && source ? { event, visitor, source } : { event, visitor };
}

// ---------------------------------------------------------------------------------------------
// Browser side (every storage or network failure is swallowed: signals are best effort)

function read(storage: () => Storage, key: string): string | null {
  try {
    return storage().getItem(key);
  } catch {
    return null;
  }
}

function write(storage: () => Storage, key: string, value: string | null): void {
  try {
    if (value === null) storage().removeItem(key);
    else storage().setItem(key, value);
  } catch {
    /* Storage is optional. */
  }
}

const local = () => localStorage;
const session = () => sessionStorage;

/** Do Not Track or Global Privacy Control in this browser (true when it cannot be read). */
export function browserPrivacyOptOut(): boolean {
  try {
    const nav = navigator as Navigator & { msDoNotTrack?: string; globalPrivacyControl?: boolean };
    const win = window as Window & { doNotTrack?: string };
    return privacySignalsOptOut({
      doNotTrack: nav.doNotTrack,
      windowDoNotTrack: win.doNotTrack,
      msDoNotTrack: nav.msDoNotTrack,
      globalPrivacyControl: nav.globalPrivacyControl
    });
  } catch {
    return true;
  }
}

export function developmentContext(): boolean {
  return ['localhost', '127.0.0.1', '::1', '[::1]', 'dima.local'].includes(window.location.hostname);
}

export function automatedOrEmbedded(): boolean {
  try {
    return navigator.webdriver === true || window.top !== window.self;
  } catch {
    return true;
  }
}

/** The person said no in this browser: DNT/GPC or the local opt-out. Also clears any pseudonym. */
export function growthOptedOut(): boolean {
  const out = browserPrivacyOptOut() || read(local, GROWTH_OPT_OUT_KEY) === '1';
  if (out) forgetGrowthVisitor();
  return out;
}

/** Whether this page may send anonymous acquisition signals at all. */
function signalsAllowed(): boolean {
  if (typeof window === 'undefined' || typeof fetch !== 'function') return false;
  if (developmentContext() || automatedOrEmbedded()) return false;
  return !growthOptedOut();
}

function newVisitor(): string | null {
  try {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return visitorFromBytes(bytes);
  } catch {
    return null;
  }
}

function ensureVisitor(): string | null {
  const now = Date.now();
  const stored = parseStoredVisitor(read(local, GROWTH_VISITOR_KEY), now);
  if (stored) return stored.id;
  const id = newVisitor();
  if (!id) return null;
  write(local, GROWTH_VISITOR_KEY, JSON.stringify({ id, at: now } satisfies StoredVisitor));
  // Keep the pseudonym only if storage really holds it; otherwise every page would mint a new one.
  return parseStoredVisitor(read(local, GROWTH_VISITOR_KEY), now)?.id === id ? id : null;
}

/** Drops the pseudonym (and this tab's visit marker) so later activity cannot be joined to it. */
export function forgetGrowthVisitor(): void {
  write(local, GROWTH_VISITOR_KEY, null);
  write(session, GROWTH_VISIT_SENT_KEY, null);
}

/** Local, growth-only opt-out for this browser. It does not change any other site measurement. */
export function setGrowthOptOut(optOut: boolean): void {
  write(local, GROWTH_OPT_OUT_KEY, optOut ? '1' : null);
  if (optOut) forgetGrowthVisitor();
}

/**
 * The pseudonym to attach to `/auth/login` as `growthVisitor`, or undefined. Never creates one and
 * honours the opt-outs. Call forgetGrowthVisitor() once the login succeeded.
 */
export function pendingGrowthVisitor(): string | undefined {
  try {
    if (developmentContext() || growthOptedOut()) return undefined;
  } catch {
    return undefined;
  }
  return parseStoredVisitor(read(local, GROWTH_VISITOR_KEY), Date.now())?.id;
}

function post(api: string, payload: AcquisitionPayload): void {
  try {
    void fetch(`${api}/growth/acquisition`, {
      method: 'POST',
      // keepalive lets registration_started finish while the page leaves for Twitch.
      keepalive: true,
      mode: 'cors',
      credentials: 'omit',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    }).catch(() => undefined);
  } catch {
    /* Best effort. */
  }
}

/** One anonymous landing visit per visitor per tab session. Call only from the public landing. */
export function sendLandingVisit(api: string): void {
  try {
    if (!isAcquisitionLandingPath(window.location.pathname) || !signalsAllowed()) return;
    const visitor = ensureVisitor();
    if (!visitor || read(session, GROWTH_VISIT_SENT_KEY) === visitor) return;
    const source = classifyAcquisitionSource({
      referrer: document.referrer,
      search: window.location.search,
      ownHost: window.location.hostname,
      hasPendingReferral: Boolean(read(session, PENDING_REFERRAL_KEY))
    });
    write(session, GROWTH_VISIT_SENT_KEY, visitor);
    post(api, buildAcquisitionPayload('visit', visitor, source));
  } catch {
    /* Best effort. */
  }
}

/**
 * Call right before leaving for Twitch's sign-in page (signed-out visitors only). Fire and forget:
 * never awaited, never delays navigation.
 */
export function sendRegistrationStarted(api: string): void {
  try {
    if (!signalsAllowed()) return;
    const visitor = ensureVisitor();
    if (visitor) post(api, buildAcquisitionPayload('registration_started', visitor));
  } catch {
    /* Best effort. */
  }
}
