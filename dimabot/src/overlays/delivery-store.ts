import { stat } from 'node:fs/promises';
import { deletePrivateFile, getPrivateFile, putPrivateFile } from '../assets/private-storage.js';
import { mongo } from 'mongoose';
const { GridFSBucket, ObjectId } = mongo;
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import type { LiveEvent } from './live/index.js';
import type { QueueCommand } from './controls.js';

export const DELIVERY_TTL_MS = 30 * 60 * 1000;
export const LEASE_MS = 120000;
export const MAX_PENDING = 200;
export const MAX_MEDIA_BYTES = 100 * 1024 * 1024;
export const MAX_CHANNEL_BYTES = 512 * 1024 * 1024;
export interface SavedDelivery { ttsOwnerKey?: string; ttsEpochs?: Record<string, string>; speechID?: string; _id: string; channel: string; event: LiveEvent; recipients: string[]; expiresAt: Date; raw?: Record<string, unknown>; mediaId?: string; mime?: string; bytes?: number }
/** `version`: what the page reported (absent on leases saved before 2026-11-24). */
export interface SavedPeer { _id: string; channel: string; publicId: string; since: number; expiresAt: Date; commands: QueueCommand[]; version?: { protocol: number; build: string } }
async function db() { return (await getMongoDBConnection('overlay-delivery')).connection.db!; }
export async function deliveries() { return (await db()).collection<SavedDelivery>('overlay_deliveries'); }
export async function leases() { return (await db()).collection<SavedPeer>('overlay_source_leases'); }
async function bucket() { return new GridFSBucket(await db(), { bucketName: 'overlay_media' }); }
// A durable cleanup record precedes each PUT, including uploads interrupted before delivery.
async function playback() { return (await db()).collection<{ _id: string; expiresAt: Date }>('overlay_playback'); }
const playbackKey = (id: string) => `overlay-playback/${id.slice(3)}`;

export async function retainFile(file: string): Promise<{ mediaId: string; bytes: number }> {
  const { size: bytes } = await stat(file);
  if (bytes <= 0 || bytes > MAX_MEDIA_BYTES) throw new Error('Overlay media exceeds the 100 MB playback limit');
  const mediaId = 's3:' + new ObjectId().toHexString();
  const records = await playback();
  await records.insertOne({ _id: mediaId, expiresAt: new Date(Date.now() + DELIVERY_TTL_MS) });
  await putPrivateFile(playbackKey(mediaId), file, bytes, 'application/octet-stream');
  // Give the delivery its full lifetime even for a slow upload.
  await records.updateOne({ _id: mediaId }, { $set: { expiresAt: new Date(Date.now() + DELIVERY_TTL_MS) } });
  return { mediaId, bytes };
}

export async function readFileStream(id: string, bytes: number, start: number, end: number) {
  if (id.startsWith('s3:')) return getPrivateFile(playbackKey(id), bytes, start, end);
  return (await bucket()).openDownloadStream(new ObjectId(id), { start, end });
}

export async function releaseFile(id: string) {
  if (!id.startsWith('s3:')) {
    await (await bucket()).delete(new ObjectId(id)).catch(error => { if (!String(error).includes('File not found')) throw error; });
    return;
  }
  // Keep S3 latency and outages out of the serialized delivery queue. The sweeper retries failures.
  await (await playback()).updateOne({ _id: id }, { $set: { expiresAt: new Date() } });
}

let sweeping = false;
async function sweepPlayback() {
  if (sweeping) return;
  sweeping = true;
  try {
    const records = await playback();
    for await (const { _id } of records.find({ expiresAt: { $lte: new Date() } }).limit(200)) {
      try {
        await deletePrivateFile(playbackKey(_id));
        await records.deleteOne({ _id });
      } catch {
        console.warn('Overlay playback cleanup failed, retrying on next sweep');
        break;
      }
    }
  } finally { sweeping = false; }
}

export async function sweepFiles() {
  // The live socket loop must keep ticking during remote cleanup.
  void sweepPlayback().catch(() => console.warn('Overlay playback sweep unavailable'));
  // Drain files retained by the previous API across a rolling release.
  const database = await db();
  const files = database.collection('overlay_media.files');
  const chunks = database.collection('overlay_media.chunks');
  // An interrupted upload can leave chunks without a files document.
  const orphanCandidates = await chunks.distinct('files_id', { files_id: { $lt: ObjectId.createFromTime(Math.floor((Date.now() - DELIVERY_TTL_MS) / 1000)) } });
  for (const id of orphanCandidates) if (!await files.findOne({ _id: id })) await chunks.deleteMany({ files_id: id });
  for await (const file of files.find({ 'metadata.expiresAt': { $lte: new Date() } }, { projection: { _id: 1 } })) await releaseFile(String(file._id));
}
