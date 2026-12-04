import { S3Client, PutObjectCommand, DeleteObjectCommand, GetObjectCommand } from '@aws-sdk/client-s3';
import { createReadStream, createWriteStream } from 'node:fs';
import { Transform, type Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';

// S3_ENDPOINT_URL (a full URL with path-style buckets) is for S3-compatible test stores; production uses region + endpoint.
export const s3Client = new S3Client({
    region: process.env.S3_REGION!,
    endpoint: process.env.S3_ENDPOINT_URL || `https://${process.env.S3_REGION!}.${process.env.S3_ENDPOINT!}`,
    forcePathStyle: !!process.env.S3_ENDPOINT_URL,
    credentials: {
        accessKeyId: process.env.S3_ACCESS_KEY!,
        secretAccessKey: process.env.S3_SECRET_KEY!
    }
});

export const BUCKET = process.env.S3_BUCKET!;
const S3_PUBLIC_URL = process.env.S3_PUBLIC_URL || `https://${BUCKET}.${process.env.S3_REGION!}.${process.env.S3_ENDPOINT!}`;

export function getS3PublicObjectUrl(key: string): string {
    return `${S3_PUBLIC_URL}/${key}`;
}

export async function uploadTriggerFileToS3(
    channelID: string,
    stream: Buffer | Uint8Array | string | Readable,
    mimeType: string,
    key: string
): Promise<string> {
    try {
        const command = new PutObjectCommand({
            Bucket: BUCKET,
            Key: key,
            Body: stream,
            ContentType: mimeType,
            ACL: 'public-read',
            CacheControl: 'public, max-age=31536000'
        });

        await s3Client.send(command);
        return getS3PublicObjectUrl(key);
    } catch (error) {
        console.error('Error uploading trigger file to S3:', error);
        throw error;
    }
}

export async function deleteTriggerFileFromS3(channelID: string, key: string): Promise<boolean> {
    try {
        const command = new DeleteObjectCommand({
            Bucket: BUCKET,
            Key: key
        });

        await s3Client.send(command);
        return true;
    } catch (error) {
        console.error('Error deleting trigger file from S3:', error);
        throw error;
    }
}

/** Deletes every key, never throwing; returns the keys that failed (for logging). */
export async function deleteS3Keys(keys: readonly string[], options?: { signal: AbortSignal }): Promise<string[]> {
    const unique = [...new Set(keys.filter(key => typeof key === 'string' && key.length > 0))];
    const results = await Promise.allSettled(unique.map(key => s3Client.send(new DeleteObjectCommand({ Bucket: BUCKET, Key: key }), { abortSignal: options?.signal })));
    return unique.filter((_, index) => results[index].status === 'rejected');
}

export class S3DownloadTooLargeError extends Error {}

export async function downloadS3ObjectToFile(key: string, destination: string, options: {
    maxBytes: number;
    timeoutMs: number;
    signal: AbortSignal;
}): Promise<void> {
    const signal = AbortSignal.any([options.signal, AbortSignal.timeout(options.timeoutMs)]);
    signal.throwIfAborted();
    const response = await s3Client.send(new GetObjectCommand({ Bucket: BUCKET, Key: key }), { abortSignal: signal });
    const body = response.Body as Readable | undefined;
    if (!body) throw new Error('Empty S3 response body');
    if (response.ContentLength !== undefined && response.ContentLength > options.maxBytes) {
        body.destroy();
        throw new S3DownloadTooLargeError('S3 object exceeds its byte limit');
    }
    let bytes = 0;
    const cap = new Transform({
        transform(chunk: Buffer, _encoding, done) {
            bytes += chunk.length;
            if (bytes > options.maxBytes) done(new S3DownloadTooLargeError('S3 object exceeds its byte limit'));
            else done(null, chunk);
        },
    });
    await pipeline(body, cap, createWriteStream(destination, { flags: 'wx', mode: 0o600 }), { signal });
}

export async function uploadMediaVariantToS3(key: string, path: string, options: {
    mimeType: string;
    bytes: number;
    timeoutMs: number;
    signal: AbortSignal;
}): Promise<void> {
    const signal = AbortSignal.any([options.signal, AbortSignal.timeout(options.timeoutMs)]);
    signal.throwIfAborted();
    const body = createReadStream(path, { signal });
    try {
        await s3Client.send(new PutObjectCommand({ Bucket: BUCKET, Key: key, Body: body, ContentLength: options.bytes,
            ContentType: options.mimeType, ACL: 'public-read', CacheControl: 'public, max-age=31536000, immutable' }), { abortSignal: signal });
    } finally {
        body.destroy();
    }
}
