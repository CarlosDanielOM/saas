import type { SiteStats } from '../../models/site-stats.model';
import { compareLiveChannels } from '../../services/live-channel-order';

/**
 * Public site metrics and live channels (a snapshot loaded every 10 s). Framework-free:
 * SiteAnalyticsService feeds signals from it, and the prerendered landing runtime
 * (landing-runtime.ts) feeds the DOM from it without loading Angular.
 *
 * Always the production API, so ng serve, previews and production show real data.
 */
const SITE_ANALYTICS_URL = 'https://api.domdimabot.com/config/site/analytics';
/** Pause after each answer or failure before the next request. */
const POLL_MS = 10_000;
/** A request still running after this long counts as a failure. */
const REQUEST_TIMEOUT_MS = 8_000;
/** Failures in a row shown as "reconnecting" before the board reads "offline". */
const QUIET_RETRIES = 3;

export interface LiveChannelBoardEntry {
  channelID: string;
  channel: string;
  viewers: number;
  profileImageUrl: string;
  botPlatforms: Array<'twitch' | 'kick'>;
  planTier: 'free' | 'premium' | 'pro';
}

export type SiteAnalyticsStatus = 'connected' | 'reconnecting' | 'disconnected';

export interface SiteAnalyticsSnapshot {
  stats: SiteStats;
  liveChannels: LiveChannelBoardEntry[];
}

export interface SiteAnalyticsListener {
  snapshot(snapshot: SiteAnalyticsSnapshot): void;
  status(status: SiteAnalyticsStatus): void;
}

export const EMPTY_SITE_STATS: SiteStats = {
  registeredUsers: 0,
  liveUsers: 0,
  botActiveAccounts: 0,
  messagesReceived: 0,
  totalCommands: 0,
  totalLiveViewer: 0
};

function count(value: unknown): number {
  const parsed = Number(value);
  return Number.isFinite(parsed) ? Math.max(0, Math.floor(parsed)) : 0;
}

/** The API payload as board data: whole non-negative counts, bot channels first, then by viewers. */
export function parseSiteAnalytics(payload: Record<string, unknown>): SiteAnalyticsSnapshot {
  const channels = Array.isArray(payload['liveChannels']) ? (payload['liveChannels'] as unknown[]) : [];
  const liveChannels: LiveChannelBoardEntry[] = [];
  for (const entry of channels) {
    if (!entry || typeof entry !== 'object') continue;
    const raw = entry as Record<string, unknown>;
    const channel = String(raw['channel'] || raw['channelID'] || '').trim();
    if (!channel) continue;
    const platforms = Array.isArray(raw['botPlatforms']) ? (raw['botPlatforms'] as unknown[]) : [];
    liveChannels.push({
      channelID: String(raw['channelID'] || ''),
      channel,
      viewers: count(raw['viewers']),
      profileImageUrl: String(raw['profileImageUrl'] || ''),
      botPlatforms: platforms
        .map((platform) => String(platform).toLowerCase())
        .filter((platform): platform is 'twitch' | 'kick' => platform === 'twitch' || platform === 'kick'),
      planTier: raw['planTier'] === 'premium' || raw['planTier'] === 'pro' ? raw['planTier'] : 'free'
    });
  }
  return {
    stats: {
      registeredUsers: count(payload['registeredUsers']),
      liveUsers: count(payload['liveUsers']),
      botActiveAccounts: count(payload['authorizedAccounts']),
      messagesReceived: count(payload['totalMessages']),
      totalCommands: count(payload['totalCommands']),
      totalLiveViewer: count(payload['totalLiveViewers'])
    },
    liveChannels: liveChannels.sort(compareLiveChannels)
  };
}

const isRecord = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object';

/**
 * Loads the snapshot, then loads it again 10 s after each answer (or failure) while the
 * page is visible. Browser only: on the server it does nothing.
 *
 * - One request at a time, cut off after 8 s.
 * - Hidden tab or page entering the back/forward cache: the request in flight is dropped and
 *   nothing runs. Back on screen it loads at once if the last answer is 10 s old, otherwise
 *   when it would have.
 * - The listener hears only changes: an identical answer, or the same status, is not repeated.
 *   The first answer reports 'connected'; failures report 'reconnecting', then 'disconnected'
 *   after QUIET_RETRIES in a row, until an answer arrives.
 *
 * Returns stop(): cancels the timer and the request, removes its listeners and drops answers
 * that arrive later.
 */
export function connectSiteAnalytics(listener: SiteAnalyticsListener): () => void {
  if (typeof document === 'undefined' || typeof fetch !== 'function') return () => undefined;

  let stopped = false;
  /** Between pagehide and pageshow (back/forward cache). */
  let pageHidden = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let request: AbortController | null = null;
  let requestTimeout: ReturnType<typeof setTimeout> | undefined;
  /** When the last request ended (answer or failure); 0 = none yet. */
  let lastEnded = 0;
  let failures = 0;
  let lastStatus: SiteAnalyticsStatus | undefined;
  let lastPayload = '';

  const paused = () => stopped || pageHidden || document.visibilityState === 'hidden';

  const setStatus = (status: SiteAnalyticsStatus) => {
    if (status === lastStatus) return;
    lastStatus = status;
    listener.status(status);
  };

  const deliver = (payload: Record<string, unknown>) => {
    // Ignore API metadata such as fetchedAt that changes independently of the board.
    const snapshot = parseSiteAnalytics(payload);
    const key = JSON.stringify(snapshot);
    if (key === lastPayload) return;
    lastPayload = key;
    listener.snapshot(snapshot);
  };

  /** Drops the request in flight without counting it as a failure. */
  const cancelRequest = () => {
    clearTimeout(requestTimeout);
    const current = request;
    request = null;
    current?.abort();
  };

  const schedule = () => {
    clearTimeout(timer);
    timer = undefined;
    if (paused() || request) return;
    const wait = lastEnded ? Math.max(0, lastEnded + POLL_MS - Date.now()) : 0;
    timer = setTimeout(load, wait);
  };

  const load = () => {
    timer = undefined;
    if (paused() || request) return;
    const current = (request = new AbortController());
    requestTimeout = setTimeout(() => current.abort(), REQUEST_TIMEOUT_MS);
    fetch(SITE_ANALYTICS_URL, { signal: current.signal })
      .then((response) => {
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        return response.json() as Promise<unknown>;
      })
      .then((body) => {
        if (current !== request) return;
        const data = isRecord(body) ? body['data'] : undefined;
        if (!isRecord(data)) throw new Error('Unexpected answer');
        failures = 0;
        deliver(data);
        setStatus('connected');
      })
      .catch(() => {
        // A request dropped on purpose (hidden, stopped) is not a failure.
        if (current !== request) return;
        failures += 1;
        setStatus(failures > QUIET_RETRIES ? 'disconnected' : 'reconnecting');
      })
      .finally(() => {
        if (current !== request) return;
        clearTimeout(requestTimeout);
        request = null;
        lastEnded = Date.now();
        schedule();
      });
  };

  const onVisibility = () => {
    if (document.visibilityState === 'hidden') {
      clearTimeout(timer);
      cancelRequest();
    } else {
      schedule();
    }
  };
  const onPageHide = () => {
    // An open request would keep the page out of the back/forward cache.
    pageHidden = true;
    clearTimeout(timer);
    cancelRequest();
  };
  const onPageShow = () => {
    pageHidden = false;
    schedule();
  };

  // Preserve the loading state until the first response, even on a slow network.
  setStatus('reconnecting');
  document.addEventListener('visibilitychange', onVisibility);
  window.addEventListener('pagehide', onPageHide);
  window.addEventListener('pageshow', onPageShow);
  schedule();

  return () => {
    if (stopped) return;
    stopped = true;
    clearTimeout(timer);
    cancelRequest();
    document.removeEventListener('visibilitychange', onVisibility);
    window.removeEventListener('pagehide', onPageHide);
    window.removeEventListener('pageshow', onPageShow);
  };
}
