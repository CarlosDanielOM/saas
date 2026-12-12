import type { LiveChannelBoardEntry, SiteAnalyticsStatus } from '../../shared/utils/site-analytics-stream';
import { twitchAvatarUrl } from '../../shared/utils/twitch-avatar.util';

/**
 * Framework-free view rules of the landing page, shared by LandingPageComponent (Angular:
 * previews, CSR, language fallback) and landing-runtime.ts (the prerendered / and /es),
 * so both draw the same live board from the same data.
 */

/** Shown when Twitch gives no profile picture. */
export const LIVE_BOARD_FALLBACK_AVATAR = 'https://static-cdn.jtvnw.net/jtv_user_pictures/xarth/404_user_70x70.png';
/** Channels listed under the featured one. */
export const LIVE_BOARD_ROWS = 4;
/** Avatar sizes in CSS px: Twitch serves a matching picture instead of the 300×300 original. */
export const FEATURED_AVATAR_PX = 72;
export const ROW_AVATAR_PX = 32;

export type LiveTag = 'twitch' | 'kick' | 'none' | 'premium' | 'pro';

export interface LiveBoardChannel extends LiveChannelBoardEntry {
  /** Platforms the bot runs on, then the paid plan; "none" when the bot is off. */
  tags: LiveTag[];
}

/** Translation keys of everything the runtime writes after the first paint. */
export const LANDING_LABEL_KEYS = {
  viewers: 'landing.liveNow.viewers',
  tags: {
    twitch: 'landing.liveNow.platforms.twitch',
    kick: 'landing.liveNow.platforms.kick',
    none: 'landing.liveNow.platforms.none',
    premium: 'landing.liveNow.tiers.premium',
    pro: 'landing.liveNow.tiers.pro'
  },
  status: {
    connected: 'landing.analyticsConnection.connected',
    reconnecting: 'landing.analyticsConnection.reconnecting',
    disconnected: 'landing.analyticsConnection.disconnected'
  },
  theme: {
    dark: 'landing.theme.dark',
    light: 'landing.theme.light',
    darkName: 'landing.theme.darkActive',
    lightName: 'landing.theme.lightActive'
  },
  rows: {
    more: 'landing.pricing.showMoreFeatures',
    less: 'landing.pricing.showLessFeatures'
  }
} as const satisfies {
  viewers: string;
  tags: Record<LiveTag, string>;
  status: Record<SiteAnalyticsStatus, string>;
  theme: Record<string, string>;
  rows: Record<string, string>;
};

type Translated<T> = { [K in keyof T]: T[K] extends string ? string : Translated<T[K]> };
/** LANDING_LABEL_KEYS in the page's language; the page carries it as JSON in `data-lf-labels`. */
export type LandingLabels = Translated<typeof LANDING_LABEL_KEYS>;

export function translateLandingLabels(translate: (key: string) => string): LandingLabels {
  const walk = (node: object): object =>
    Object.fromEntries(
      Object.entries(node).map(([name, value]) => [name, typeof value === 'string' ? translate(value) : walk(value)])
    );
  return walk(LANDING_LABEL_KEYS) as LandingLabels;
}

export function liveChannelTags(channel: LiveChannelBoardEntry): LiveTag[] {
  if (channel.botPlatforms.length === 0) return ['none'];
  return channel.planTier === 'free' ? [...channel.botPlatforms] : [...channel.botPlatforms, channel.planTier];
}

function boardChannel(channel: LiveChannelBoardEntry, avatarPx: number): LiveBoardChannel {
  return {
    ...channel,
    profileImageUrl: twitchAvatarUrl(channel.profileImageUrl, avatarPx) || LIVE_BOARD_FALLBACK_AVATAR,
    tags: liveChannelTags(channel)
  };
}

/** The featured channel and the rows under it, from channels already in board order. */
export function liveBoard(channels: readonly LiveChannelBoardEntry[]): {
  featured: LiveBoardChannel | null;
  others: LiveBoardChannel[];
} {
  return {
    featured: channels[0] ? boardChannel(channels[0], FEATURED_AVATAR_PX) : null,
    others: channels.slice(1, 1 + LIVE_BOARD_ROWS).map((channel) => boardChannel(channel, ROW_AVATAR_PX))
  };
}

export function formatViewers(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : String(n);
}
