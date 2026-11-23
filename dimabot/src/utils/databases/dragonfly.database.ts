import { startTelemetry, beginSpan, observe } from '../observability/telemetry.js';
import { createClient } from "redis";
import type { RedisClientType } from "redis";
import { cacheConnectionOptions } from "./redis_connection.js";

type DragonflyClient = RedisClientType;

let connectionPromise: Promise<DragonflyClient> | null = null;
const ERROR_LOG_WINDOW_MS = 30000;
const errorLogTracker = new Map<string, { lastLoggedAt: number; suppressed: number }>();

function logDragonflyError(caller: string, error: unknown): void {
    const errorObj = error instanceof Error ? error : new Error(String(error));
    const code = (errorObj as NodeJS.ErrnoException).code || 'unknown';
    const key = `${caller}:${code}:${errorObj.message}`;
    const now = Date.now();
    const tracked = errorLogTracker.get(key);

    if (tracked && now - tracked.lastLoggedAt < ERROR_LOG_WINDOW_MS) {
        tracked.suppressed += 1;
        errorLogTracker.set(key, tracked);
        return;
    }

    const suppressedCount = tracked?.suppressed || 0;
    errorLogTracker.set(key, { lastLoggedAt: now, suppressed: 0 });

    if (suppressedCount > 0) {
        console.error(`Error connecting to the cache server (Valkey) from ${caller} (suppressed ${suppressedCount} similar errors in last ${ERROR_LOG_WINDOW_MS / 1000}s)`, errorObj);
        return;
    }

    console.error(`Error connecting to the cache server (Valkey) from ${caller}`, errorObj);
}

export const getDragonflyClient = async (caller: string = 'unknown'): Promise<DragonflyClient> => {
    if (connectionPromise) return connectionPromise;

    const initConnection = async () => {
        let client: ReturnType<typeof createClient>;
        try {
            client = createClient(cacheConnectionOptions());
        } catch (error) {
            logDragonflyError(caller, error); // settings error, e.g. DRAGONFLY_HOST missing
            throw error;
        }

        client.on('error', (error) => {
            logDragonflyError(caller, error);
        });

        client.on('connect', () => {
            console.log(`Connected to the cache server (Valkey) from ${caller}`);
        });

        try {
            await client.connect();
            startTelemetry();
            const methods = new Set(['get', 'set', 'hGet', 'hGetAll', 'hSet', 'exists', 'del', 'zAdd', 'zPopMin', 'zCard', 'lPush', 'rPush', 'lPop', 'rPop', 'eval']);
            const wrappers = new Map<string, (...args: unknown[]) => unknown>();
            return new Proxy(client, {
                get(target, property, receiver) {
                    if (typeof property !== 'string' || !methods.has(property)) {
                        const value = Reflect.get(target, property, target);
                        return typeof value === 'function' ? value.bind(target) : value;
                    }
                    if (!wrappers.has(property)) {
                        wrappers.set(property, async (...args: unknown[]) => {
                            const span = beginSpan('cache', property);
                            try {
                                const result = await (Reflect.get(target, property) as (...args: unknown[]) => Promise<unknown>).apply(target, args);
                                span.end();
                                if (['get', 'hGet'].includes(property)) observe('cache_lookup', property, 0, result === null ? 'miss' : 'hit');
                                return result;
                            } catch (error) { span.end('error'); throw error; }
                        });
                    }
                    return wrappers.get(property);
                }
            }) as DragonflyClient;
        } catch (error) {
            logDragonflyError(caller, error);
            connectionPromise = null;
            throw error;
        }
        
    }

    const pending = initConnection();
    connectionPromise = pending;
    // A failure can settle before this assignment (settings errors throw before the first await): forget any
    // failed attempt so the next call tries again instead of returning the cached rejection forever.
    pending.catch(() => { if (connectionPromise === pending) connectionPromise = null; });
    return pending;
}
