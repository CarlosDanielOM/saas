import type { LiveChannelBoardEntry, SiteAnalyticsStatus } from '../../shared/utils/site-analytics-stream';
import { twitchAvatarUrl } from '../../shared/utils/twitch-avatar.util';

/**
 * Framework-free view rules of the landing page, shared by LandingPageComponent (Angular:
 * prerender, previews, language fallback), landing-interactions.ts and landing-runtime.ts
 * (the static / and /es), so all of them show the same thing for the same data.
 */

/** Shown when Twitch gives no profile picture. */
const FALLBACK_AVATAR = 'https://static-cdn.jtvnw.net/jtv_user_pictures/xarth/404_user_70x70.png';
/** Channels listed on the live board. */
export const LIVE_ROWS = 5;
/** Avatar size in CSS px: Twitch serves a matching picture instead of the 300×300 original. */
export const AVATAR_PX = 56;

export type LiveTag = 'twitch' | 'kick' | 'none' | 'premium' | 'pro';
export type PlanKey = 'free' | 'premium' | 'pro';
export type VoiceKey = 'standard' | 'quality' | 'ai';

export interface LiveRow extends LiveChannelBoardEntry {
  /** Platforms the bot runs on, then the paid plan; "none" when the bot is off. */
  tags: LiveTag[];
}

/** Translation keys of everything written after the first paint. `{n}`-style parts are filled by fill(). */
export const LANDING_LABEL_KEYS = {
  viewers: 'landing.liveNow.viewers',
  tags: {
    twitch: 'landing.liveNow.platforms.twitch',
    kick: 'landing.liveNow.platforms.kick',
    none: 'landing.onAir.botOff',
    premium: 'landing.liveNow.tiers.premium',
    pro: 'landing.liveNow.tiers.pro'
  },
  live: {
    none: 'landing.onAir.liveNone',
    one: 'landing.onAir.liveOne',
    many: 'landing.onAir.liveMany'
  },
  status: {
    connected: 'landing.onAir.connected',
    reconnecting: 'landing.analyticsConnection.reconnecting',
    disconnected: 'landing.analyticsConnection.disconnected'
  },
  theme: {
    dark: 'landing.theme.darkActive',
    light: 'landing.theme.lightActive'
  },
  finder: {
    enough: 'landing.finder.enough',
    fits: 'landing.finder.fits',
    beyond: 'landing.finder.beyond',
    used: 'landing.finder.used',
    covers: 'landing.finder.covers',
    noLimit: 'landing.finder.noLimit',
    perStream: 'landing.finder.perStream',
    free: 'landing.plans.free.name',
    premium: 'landing.plans.premium.name',
    pro: 'landing.plans.pro.name'
  }
} as const satisfies {
  viewers: string;
  tags: Record<LiveTag, string>;
  live: Record<string, string>;
  status: Record<SiteAnalyticsStatus, string>;
  theme: Record<string, string>;
  finder: Record<string, string>;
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

const fill = (text: string, values: Record<string, string | number>): string =>
  text.replace(/\{(\w+)\}/g, (part, name: string) => String(values[name] ?? part));

/** Both page languages (en, es-MX) group thousands with a comma. */
export const formatCount = (n: number): string => n.toLocaleString('en-US');

export function formatViewers(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : String(n);
}

// ----- Live board

export function liveChannelTags(channel: LiveChannelBoardEntry): LiveTag[] {
  if (channel.botPlatforms.length === 0) return ['none'];
  return channel.planTier === 'free' ? [...channel.botPlatforms] : [...channel.botPlatforms, channel.planTier];
}

/** The first channels, already in board order, with sized avatars and tags. */
export function liveRows(channels: readonly LiveChannelBoardEntry[]): LiveRow[] {
  return channels.slice(0, LIVE_ROWS).map((channel) => ({
    ...channel,
    profileImageUrl: twitchAvatarUrl(channel.profileImageUrl, AVATAR_PX) || FALLBACK_AVATAR,
    tags: liveChannelTags(channel)
  }));
}

export function liveHeadline(count: number, { live }: LandingLabels): string {
  return count === 0 ? live.none : count === 1 ? live.one : fill(live.many, { n: formatCount(count) });
}

// ----- Plan finder. Prices and credits are the ones in dimadocs (tts.mdx, plans.mdx).

/** Credits one 90-character message costs with each voice. */
const VOICE_CREDITS: Record<VoiceKey, number> = { standard: 6, quality: 18, ai: 135 };
const PLAN_CREDITS: ReadonlyArray<readonly [PlanKey, number]> = [
  ['free', 25_000],
  ['premium', 200_000],
  ['pro', 800_000]
];
const STREAMS_A_MONTH = 12;
/** Messages a stream at each slider step: a curve from 10 to 5,000 in round numbers, so every step changes the answer. */
const FINDER_STEPS = [
  ...new Set(
    Array.from({ length: 101 }, (_, i) => {
      const raw = 10 * 500 ** (i / 100);
      const round = raw < 100 ? 5 : raw < 1000 ? 25 : 100;
      return Math.round(raw / round) * round;
    })
  )
];
export const FINDER_MAX = FINDER_STEPS.length - 1;
/** What the prerendered page shows: 100 messages a stream with the Quality voice. */
export const FINDER_START: { slider: number; voice: VoiceKey } = { slider: FINDER_STEPS.indexOf(100), voice: 'quality' };
/** How far along the track a step sits, for the filled part. */
export const finderFill = (slider: number): string => `${(slider / FINDER_MAX) * 100}%`;

export interface FinderView {
  messages: string;
  /** The slider's value for screen readers. */
  valueText: string;
  verdict: string;
  plans: Record<PlanKey, { fits: boolean; over: boolean; percent: number; use: string }>;
}

export function planFinder(slider: number, voice: VoiceKey, { finder }: LandingLabels): FinderView {
  const messages = FINDER_STEPS[slider]!;
  const need = messages * STREAMS_A_MONTH * VOICE_CREDITS[voice];
  // The Standard voice keeps talking without credits, so Free always covers it.
  const free = voice === 'standard';
  const fit = free ? 'free' : PLAN_CREDITS.find(([, credits]) => credits >= need)?.[0];
  const n = formatCount(messages);
  const percentOf = (credits: number) => Math.max(1, Math.round((need / credits) * 100));
  return {
    messages: n,
    valueText: fill(finder.perStream, { n }),
    verdict: free
      ? finder.enough
      : fit
        ? fill(finder.fits, { plan: finder[fit], percent: percentOf(PLAN_CREDITS.find(([key]) => key === fit)![1]) })
        : finder.beyond,
    plans: Object.fromEntries(
      PLAN_CREDITS.map(([key, credits]) => {
        const over = need > credits;
        const covered = Math.floor(credits / VOICE_CREDITS[voice] / STREAMS_A_MONTH);
        return [
          key,
          {
            fits: key === fit,
            over: over && !free,
            percent: Math.min(100, Math.max(2, percentOf(credits))),
            use: !over
              ? fill(finder.used, { used: formatCount(need), total: formatCount(credits) })
              : free
                ? finder.noLimit
                : fill(finder.covers, { n: formatCount(covered), total: n })
          }
        ];
      })
    ) as FinderView['plans']
  };
}
