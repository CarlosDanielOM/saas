import { createHash } from 'node:crypto';

/** Memory point IDs (32-bit md5 prefix); stored on each Mongo memory as `qdrantPointID`. Chat points use the EventSub UUID. */
export function generateQdrantPointId(namespace: string, entityID: string, timestamp: number): number {
    const hash = createHash('md5')
        .update(`${namespace}:${entityID}:${timestamp}`)
        .digest('hex');
    return parseInt(hash.substring(0, 8), 16);
}

export function qdrantPointBelongsToMemory(
    payload: Record<string, unknown> | null | undefined,
    memoryID: string,
    channelID: string
): boolean {
    return String(payload?.memory_id || '') === memoryID &&
        String(payload?.channel_id || '') === channelID;
}
