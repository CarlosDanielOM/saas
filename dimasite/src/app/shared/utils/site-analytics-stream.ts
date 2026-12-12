import type { SiteStats } from '../../models/site-stats.model';
import { compareLiveChannels } from '../../services/live-channel-order';

/**
 * Public site metrics and live channels (snapshot + server-sent events). Framework-free:
 * SiteAnalyticsService feeds signals from it, and the prerendered landing runtime
 * (landing-runtime.ts) feeds the DOM from it without loading Angular.
 *
 * Always the production API, so ng serve, previews and production show real data.
 */
const SITE_ANALYTICS_URL = 'https://api.domdimabot.com/config/site/analytics';
const RECONNECT_MS = 3500;
/** Failed reconnects shown as "reconnecting" before the board reads "offline". */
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
 * Loads the snapshot, then follows the stream; after an error it reloads the snapshot and
 * reconnects every 3.5 s. Browser only. Returns stop(): closes the stream, cancels the
 * retry, and drops answers that arrive later.
 */
export function connectSiteAnalytics(listener: SiteAnalyticsListener): () => void {
  let source: EventSource | null = null;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let failures = 0;
  let stopped = false;
  let snapshot: AbortController | undefined;

  const deliver = (payload: unknown) => {
    if (!stopped && isRecord(payload)) listener.snapshot(parseSiteAnalytics(payload));
  };

  const loadSnapshot = () => {
    snapshot?.abort();
    const request = snapshot = new AbortController();
    fetch(SITE_ANALYTICS_URL, { signal: request.signal })
      .then((response) => (response.ok ? response.json() : null))
      .then((body: unknown) => {
        if (!request.signal.aborted && isRecord(body)) deliver(body['data']);
      })
      // The stream's retries recover the board.
      .catch(() => undefined);
  };

  const connect = () => {
    if (stopped) return;
    source?.close();
    listener.status('reconnecting');
    const stream = new EventSource(`${SITE_ANALYTICS_URL}/stream`);
    source = stream;
    stream.onopen = () => {
      if (stream !== source) return;
      failures = 0;
      listener.status('connected');
    };
    stream.onmessage = (event: MessageEvent<string>) => {
      let payload: unknown;
      try {
        payload = JSON.parse(event.data);
      } catch {
        return;
      }
      if (stream !== source || !isRecord(payload)) return;
      // A late HTTP snapshot must not overwrite more recent stream data.
      snapshot?.abort();
      deliver(payload);
      listener.status('connected');
    };
    stream.onerror = () => {
      if (stream !== source) return;
      stream.close();
      source = null;
      failures += 1;
      listener.status(failures > QUIET_RETRIES ? 'disconnected' : 'reconnecting');
      loadSnapshot();
      clearTimeout(retry);
      retry = setTimeout(connect, RECONNECT_MS);
    };
  };

  loadSnapshot();
  connect();

  return () => {
    stopped = true;
    snapshot?.abort();
    clearTimeout(retry);
    source?.close();
    source = null;
  };
}
