import { createHash } from 'node:crypto';
import { getDragonflyClient } from '../../databases/dragonfly.database.js';

// A queue retry may follow hours of successful requests. Only reuse parsed results
// from this recommendation and exact request (model, prompt, locale and media).
export async function clipCheckpoint<T>(
    recommendationID: string | undefined, body: string,
    run: () => Promise<T>, assertActive?: () => Promise<void>
): Promise<T> {
    if (!recommendationID) return run();
    const cache = await getDragonflyClient('clip-recommendation-checkpoint');
    const digest = createHash('sha256').update(body).digest('hex');
    const key = `clip-recommendations:v1:${recommendationID}:${digest}`;
    const saved = await cache.get(key);
    if (saved) {
        await assertActive?.();
        return JSON.parse(saved) as T;
    }
    const result = await run();
    await assertActive?.();
    await cache.set(key, JSON.stringify(result), { EX: 86400 });
    return result;
}
