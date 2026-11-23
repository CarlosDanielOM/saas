import type { QdrantClient, Schemas } from '@qdrant/qdrant-js';
import { CHAT_LOGS_COLLECTION } from './chat_log_point.qdrant.js';

/** Days of chat logs kept per retention tier. */
export const CHAT_LOG_RETENTION_DAYS = { free: 15, premium: 45, pro: 120 } as const;
export type ChatLogRetentionTier = keyof typeof CHAT_LOG_RETENTION_DAYS;

/** Facet page size; further pages exclude the channels already listed. */
export const RETENTION_CHANNEL_PAGE = 10_000;
const RETENTION_CHANNEL_PAGES = 20;

type RetentionClient = Pick<QdrantClient, 'facet' | 'count' | 'delete'>;

export function retentionCutoffUnix(tier: ChatLogRetentionTier, now: Date): number {
    return Math.floor(now.getTime() / 1000) - CHAT_LOG_RETENTION_DAYS[tier] * 86_400;
}

/** The next 00:00 UTC strictly after `now` (the server and its containers run on UTC). */
export function nextUtcMidnight(now: Date): Date {
    const next = new Date(now);
    next.setUTCHours(24, 0, 0, 0);
    return next;
}

/** `YYYY-MM-DD` of a run, in UTC. */
export function utcDay(date: Date): string {
    return date.toISOString().slice(0, 10);
}

/** Every channel that has chat logs, from the tenant index; `truncated` when the page bound was hit. */
export async function listChatLogChannels(client: RetentionClient, pageSize = RETENTION_CHANNEL_PAGE): Promise<{ channels: string[]; truncated: boolean }> {
    // `except` takes the raw values Qdrant returned; only non-empty ones become channels.
    const raw = new Set<string>();
    for (let page = 0; page < RETENTION_CHANNEL_PAGES; page++) {
        const result = await client.facet(CHAT_LOGS_COLLECTION, {
            key: 'channel_id', limit: pageSize, exact: true,
            ...(raw.size ? { filter: { must: [{ key: 'channel_id', match: { except: [...raw] } }] } } : {})
        });
        const hits = result.hits ?? [];
        const before = raw.size;
        for (const hit of hits) raw.add(String(hit.value ?? ''));
        const channels = [...raw].filter((value) => value.trim() === value && value.length > 0).sort();
        if (hits.length < pageSize || raw.size === before) return { channels, truncated: false };
    }
    return { channels: [...raw].filter((value) => value.trim() === value && value.length > 0).sort(), truncated: true };
}

function expiredFilter(channelID: string, cutoff: number): Schemas['Filter'] {
    return {
        must: [
            { key: 'channel_id', match: { value: channelID } },
            { key: 'timestamp', range: { lt: cutoff } }
        ]
    };
}

export interface IChannelRetentionResult {
    channelID: string;
    tier: ChatLogRetentionTier;
    cutoff: number;
    deleted: number;
}

/** Counts, then deletes, one channel's points older than its tier's cutoff. */
export async function applyChannelRetention(
    client: RetentionClient,
    channelID: string,
    tier: ChatLogRetentionTier,
    now: Date
): Promise<IChannelRetentionResult> {
    const cutoff = retentionCutoffUnix(tier, now);
    const filter = expiredFilter(channelID, cutoff);
    const { count } = await client.count(CHAT_LOGS_COLLECTION, { filter, exact: true });
    if (count > 0) await client.delete(CHAT_LOGS_COLLECTION, { wait: true, filter });
    return { channelID, tier, cutoff, deleted: count };
}

export interface IRetentionChannelOutcome {
    channelID: string;
    result?: IChannelRetentionResult;
    /** Set when the channel was skipped: its tier could not be resolved or Qdrant failed. */
    skipped?: string;
    /** Polar answered 429: the caller pauses before the next channel. */
    rateLimited?: boolean;
}

/**
 * One channel of a nightly run. A tier that cannot be resolved (Mongo or Polar unreachable) skips
 * the channel; it is never treated as free.
 */
export async function processRetentionChannel(
    client: RetentionClient,
    channelID: string,
    now: Date,
    resolveTier: (channelID: string, now: Date) => Promise<ChatLogRetentionTier>
): Promise<IRetentionChannelOutcome> {
    let tier: ChatLogRetentionTier;
    try {
        tier = await resolveTier(channelID, now);
        if (!(tier in CHAT_LOG_RETENTION_DAYS)) throw new Error(`Unknown retention tier ${String(tier)}`);
    } catch (error) {
        return { channelID, skipped: `tier: ${describeError(error)}`, rateLimited: (error as { status?: unknown })?.status === 429 };
    }
    try {
        return { channelID, result: await applyChannelRetention(client, channelID, tier, now) };
    } catch (error) {
        return { channelID, skipped: `qdrant: ${describeError(error)}` };
    }
}

/** Short, credential-free error text for logs (no response bodies or URLs). */
function describeError(error: unknown): string {
    if (!(error instanceof Error)) return 'unknown error';
    const status = (error as { status?: unknown }).status;
    return `${error.name}${typeof status === 'number' ? ` ${status}` : ''}`.slice(0, 80);
}
