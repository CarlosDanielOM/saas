import type { QdrantClient, Schemas } from '@qdrant/qdrant-js';
import { getQdrantConnection } from '../../../databases/qdrant.database.js';
import { error } from '../../../logger.js';
import { CHAT_LOGS_COLLECTION } from './chat_log_point.qdrant.js';

const MAX_FETCH_LIMIT = 1440;
/** At most this many time slices (and scroll requests) when the window holds more than `limit` messages. */
const MAX_SLICES = 12;

export interface IChatWindowParams {
    channelID: string;
    fromUnix: number;
    toUnix: number;
    limit: number;
}

export interface IChatWindowItem {
    channel_id: string;
    username: string;
    user_id: string;
    message: string;
    timestamp: number;
    language?: string;
}

export interface IChatWindowResult {
    error: boolean;
    message?: string;
    items: IChatWindowItem[];
    /** Messages stored in the window, which can exceed `items.length`. */
    total?: number;
}

type WindowClient = Pick<QdrantClient, 'count' | 'scroll'>;

function normalizeTimestamp(value: unknown): number {
    const parsed = Number(value);
    if (!Number.isFinite(parsed)) {
        return 0;
    }
    return Math.floor(parsed);
}

function parsePoint(point: unknown): IChatWindowItem | null {
    const payload = (point as { payload?: Record<string, unknown> } | undefined)?.payload || {};
    const message = String(payload.message || '').trim();
    const channelID = String(payload.channel_id || '').trim();
    const timestamp = normalizeTimestamp(payload.timestamp);

    if (!message || !channelID || timestamp <= 0) {
        return null;
    }

    return {
        channel_id: channelID,
        username: String(payload.username || 'unknown'),
        user_id: String(payload.user_id || 'unknown'),
        message,
        timestamp,
        language: payload.language ? String(payload.language) : undefined
    };
}

function windowFilter(channelID: string, range: Schemas['Range']): Schemas['Filter'] {
    return {
        must: [
            { key: 'channel_id', match: { value: channelID } },
            { key: 'timestamp', range }
        ]
    };
}

/** Messages in a range by timestamp (oldest first unless `newest`); `order_by` returns at most `limit`, with no further pages. */
async function scrollOrdered(client: WindowClient, channelID: string, range: Schemas['Range'], limit: number, newest = false): Promise<unknown[]> {
    if (limit <= 0) return [];
    const result = await client.scroll(CHAT_LOGS_COLLECTION, {
        filter: windowFilter(channelID, range),
        order_by: { key: 'timestamp', direction: newest ? 'desc' : 'asc' },
        limit,
        with_payload: true,
        with_vector: false
    });
    return result.points ?? [];
}

export interface IWindowSlice { gte: number; lt?: number; lte?: number }

/** Splits [from, to] (whole seconds, inclusive) into up to MAX_SLICES equal time slices. Exported for tests. */
export function planWindowSlices(fromUnix: number, toUnix: number, limit: number): IWindowSlice[] {
    const span = toUnix - fromUnix + 1;
    const count = Math.max(1, Math.min(MAX_SLICES, limit, span));
    const slices: IWindowSlice[] = [];
    for (let index = 0; index < count; index++) {
        const gte = fromUnix + Math.floor((span * index) / count);
        const end = fromUnix + Math.floor((span * (index + 1)) / count);
        slices.push(index === count - 1 ? { gte, lte: toUnix } : { gte, lt: end });
    }
    return slices;
}

/**
 * Shares `limit` across slices holding `counts` messages: equal shares, and what a quiet slice
 * cannot use goes to the busier ones, so the total is min(limit, all messages). Exported for tests.
 */
export function allocateSliceQuotas(counts: number[], limit: number): number[] {
    const quotas = counts.map(() => 0);
    let remaining = Math.max(0, limit);
    let open = counts.map((_, index) => index).filter((index) => counts[index] > 0);
    while (remaining > 0 && open.length > 0) {
        const share = Math.max(1, Math.floor(remaining / open.length));
        for (const index of open) {
            const give = Math.min(share, counts[index] - quotas[index], remaining);
            quotas[index] += give;
            remaining -= give;
            if (remaining === 0) break;
        }
        open = open.filter((index) => quotas[index] < counts[index]);
    }
    return quotas;
}

/**
 * Chat messages of one channel between two Unix-second timestamps, oldest first.
 *
 * The only caller summarizes a whole finished stream (`stream_summary_context.ts` samples the
 * beginning, middle and end of what it gets). So when the window holds more than `limit`
 * messages, they are spread over the window: equal time slices, each contributing its oldest
 * messages (the last slice with messages its newest, so the stream's end is included; busier slices take the
 * share quiet ones cannot use), rather than only the oldest or only the newest messages of the
 * stream. Exactly min(limit, stored) messages come back.
 */
export async function retrieveChannelChatWindow(params: IChatWindowParams, client?: WindowClient): Promise<IChatWindowResult> {
    try {
        const channelID = String(params.channelID || '').trim();
        const fromUnix = normalizeTimestamp(params.fromUnix);
        const toUnix = normalizeTimestamp(params.toUnix);
        const limit = Math.max(1, Math.min(MAX_FETCH_LIMIT, normalizeTimestamp(params.limit)));

        if (!channelID || fromUnix <= 0 || toUnix <= 0 || fromUnix > toUnix) {
            return {
                error: true,
                message: 'Invalid chat window parameters',
                items: []
            };
        }

        const qdrant = client ?? await getQdrantConnection('retrieveChannelChatWindow');
        const { count: total } = await qdrant.count(CHAT_LOGS_COLLECTION, {
            filter: windowFilter(channelID, { gte: fromUnix, lte: toUnix }),
            exact: true
        });

        let points: unknown[];
        if (total === 0) {
            points = [];
        } else if (total <= limit) {
            points = await scrollOrdered(qdrant, channelID, { gte: fromUnix, lte: toUnix }, limit);
        } else {
            const slices = planWindowSlices(fromUnix, toUnix, limit);
            const counts = await Promise.all(slices.map(async (range) => (await qdrant.count(CHAT_LOGS_COLLECTION, {
                filter: windowFilter(channelID, range),
                exact: true
            })).count));
            const quotas = allocateSliceQuotas(counts, limit);
            // The last slice holding messages takes its newest ones, so the stream's last message is included.
            const lastPopulated = quotas.reduce((last, quota, index) => quota > 0 ? index : last, -1);
            points = (await Promise.all(slices.map((range, index) =>
                scrollOrdered(qdrant, channelID, range, quotas[index], index === lastPopulated)))).flat();
        }

        const items = points
            .map(parsePoint)
            .filter((item): item is IChatWindowItem => Boolean(item))
            .filter((item) => item.channel_id === channelID && item.timestamp >= fromUnix && item.timestamp <= toUnix)
            .sort((a, b) => a.timestamp - b.timestamp)
            .slice(0, limit);

        return {
            error: false,
            items,
            total
        };
    } catch (err) {
        await error({
            function: 'retrieveChannelChatWindow',
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: params.channelID,
            fromUnix: params.fromUnix,
            toUnix: params.toUnix,
            limit: params.limit
        }, { channelId: params.channelID, destination: 'both' });

        return {
            error: true,
            message: 'Failed to retrieve chat window context',
            items: []
        };
    }
}
