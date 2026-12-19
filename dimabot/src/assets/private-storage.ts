import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { stat } from 'node:fs/promises';
import { Transform, pipeline as pipe, type Readable } from 'node:stream';
import { DeleteObjectCommand, GetObjectCommand, PutObjectCommand } from '@aws-sdk/client-s3';
import { BUCKET, s3Client } from '../utils/s3.js';

// Private Asset Library objects in the shared S3 bucket. Keys and the bucket never
// leave the server: clients only ever see asset IDs and scoped API URLs.

export const PRIVATE_UPLOAD_TIMEOUT_MS = 120_000;
/** Time allowed until S3 answers a read with headers; the body then streams at the consumer's pace. */
export const PRIVATE_READ_TIMEOUT_MS = 20_000;
export const PRIVATE_DELETE_TIMEOUT_MS = 20_000;

export class PrivateStorageError extends Error {
  constructor(message: string, options?: { cause?: unknown }) { super(message, options); this.name = 'PrivateStorageError'; }
}

const KEY_PART = /^[A-Za-z0-9_-]{1,64}$/;
export function assetKey(owner: string, id: string): string {
  if (!KEY_PART.test(owner) || !KEY_PART.test(id)) throw new PrivateStorageError('Invalid private asset key');
  return `private-assets/${owner}/${id}`;
}

function checkKey(key: string) {
  if (/^overlay-playback\/[a-f0-9]{24}$/.test(key)) return;
  if (!/^private-assets\/[A-Za-z0-9_-]{1,64}\/[A-Za-z0-9_-]{1,64}$/.test(key)) throw new PrivateStorageError('Invalid private asset key');
}

function signalFor(timeoutMs: number, signal?: AbortSignal) {
  return signal ? AbortSignal.any([signal, AbortSignal.timeout(timeoutMs)]) : AbortSignal.timeout(timeoutMs);
}

async function digests(path: string, signal: AbortSignal) {
  const md5 = createHash('md5'), sha256 = createHash('sha256');
  let bytes = 0;
  for await (const chunk of createReadStream(path, { signal })) {
    md5.update(chunk); sha256.update(chunk); bytes += chunk.length;
  }
  return { bytes, md5: md5.digest('base64'), sha256: sha256.digest('base64') };
}

/**
 * Uploads a local file as a private object. The body streams from disk with an exact
 * Content-Length. Precomputed checksums matter: the SDK's flexible-checksums middleware
 * (default WHEN_SUPPORTED) wraps any streaming body in `aws-chunked` with a trailing
 * CRC32 unless an `x-amz-checksum-*` header is already present. Sending ChecksumSHA256
 * keeps a plain body; Content-MD5 lets every S3-compatible store reject a changed file.
 */
export async function putPrivateFile(key: string, path: string, bytes: number, mime: string,
  options: { timeoutMs?: number; signal?: AbortSignal } = {}): Promise<void> {
  checkKey(key);
  if (!Number.isSafeInteger(bytes) || bytes < 1) throw new PrivateStorageError('Invalid private asset size');
  if (!mime || /[\r\n]/.test(mime)) throw new PrivateStorageError('Invalid private asset type');
  const signal = signalFor(options.timeoutMs ?? PRIVATE_UPLOAD_TIMEOUT_MS, options.signal);
  if ((await stat(path)).size !== bytes) throw new PrivateStorageError('Private asset file size changed');
  const sums = await digests(path, signal);
  if (sums.bytes !== bytes) throw new PrivateStorageError('Private asset file size changed');
  const body = createReadStream(path, { signal });
  try {
    await s3Client.send(new PutObjectCommand({
      Bucket: BUCKET, Key: key, Body: body, ContentLength: bytes, ContentType: mime,
      ContentMD5: sums.md5, ChecksumSHA256: sums.sha256,
      ACL: 'private', CacheControl: 'private, no-store',
    }), { abortSignal: signal });
  } finally {
    body.destroy();
  }
}

/**
 * Opens bytes [start, end) of a private object (end exclusive). Resolves only after S3
 * answered with the expected length and range, so callers can still send an error
 * response; the returned stream errors if S3 sends fewer or more bytes than promised.
 */
export async function getPrivateFile(key: string, bytes: number, start = 0, end = bytes,
  options: { timeoutMs?: number; signal?: AbortSignal } = {}): Promise<Readable> {
  checkKey(key);
  if (!Number.isSafeInteger(bytes) || bytes < 1 || !Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start < 0 || end > bytes || start >= end) {
    throw new PrivateStorageError('Invalid private asset range');
  }
  const expected = end - start;
  // The timeout covers the request until headers arrive; the caller's signal covers the whole read.
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(new PrivateStorageError('Private asset read timed out')), options.timeoutMs ?? PRIVATE_READ_TIMEOUT_MS);
  const signal = options.signal ? AbortSignal.any([options.signal, controller.signal]) : controller.signal;
  let response;
  try {
    // Always ask for an explicit range: S3 then reports the stored object's total size,
    // and stores do not attach whole-object checksums to ranged answers.
    response = await s3Client.send(new GetObjectCommand({ Bucket: BUCKET, Key: key, Range: `bytes=${start}-${end - 1}` }), { abortSignal: signal });
  } catch (error) {
    throw new PrivateStorageError('Private asset read failed', { cause: error });
  } finally {
    clearTimeout(timer);
  }
  const body = response.Body as Readable | undefined;
  const fail = (message: string): never => { body?.destroy(); throw new PrivateStorageError(message); };
  if (!body || typeof body.pipe !== 'function') fail('Empty private asset response');
  if (response.ContentLength !== expected) fail('Private asset length mismatch');
  const status = response.$metadata.httpStatusCode;
  if (response.ContentRange !== undefined || status === 206) {
    if (response.ContentRange !== `bytes ${start}-${end - 1}/${bytes}`) fail('Private asset range mismatch');
  } else if (start !== 0 || end !== bytes) fail('Private asset range ignored');
  let seen = 0;
  const counter = new Transform({
    transform(chunk: Buffer, _encoding, done) {
      seen += chunk.length;
      if (seen > expected) done(new PrivateStorageError('Private asset longer than expected'));
      else done(null, chunk);
    },
    flush(done) { done(seen === expected ? null : new PrivateStorageError('Private asset shorter than expected')); },
  });
  // Destroying the returned stream (client went away) also releases the S3 socket.
  return pipe(body!, counter, () => {});
}

/** Deletes a private object; throws when S3 does not confirm it (a missing key counts as deleted). */
export async function deletePrivateFile(key: string, options: { timeoutMs?: number; signal?: AbortSignal } = {}): Promise<void> {
  checkKey(key);
  try {
    await s3Client.send(new DeleteObjectCommand({ Bucket: BUCKET, Key: key }), { abortSignal: signalFor(options.timeoutMs ?? PRIVATE_DELETE_TIMEOUT_MS, options.signal) });
  } catch (error) {
    throw new PrivateStorageError('Private asset delete failed', { cause: error });
  }
}
