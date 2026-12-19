import { randomUUID } from 'node:crypto';
import { open } from 'node:fs/promises';
import type { Readable } from 'node:stream';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import mongoose, { Schema, model } from 'mongoose';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import Users from '../schemas/users.schema.js';
import { PetSettingsSchema } from '../schemas/pet_settings.schema.js';
import { moodImageLimit, moodImageSlots, savedPetMoods } from '../pets/moods.js';
import { assetKey, deletePrivateFile, getPrivateFile, putPrivateFile } from './private-storage.js';

export const ASSET_QUOTAS = { free: 100_000_000, premium: 500_000_000, pro: 5_000_000_000 } as const;
export const MAX_ASSET_BYTES = 50_000_000;
export const MAX_ASSETS = 2000;
export class AssetError extends Error {
  constructor(readonly code: string, readonly status = 400) { super(code); }
}
export interface Asset {
  id: string; name: string; kind: 'image' | 'video' | 'audio'; mime: string;
  bytes: number; width: number; height: number; duration?: number; createdAt: string;
  state: 'uploading' | 'ready' | 'deleting'; purpose?: 'pet-mood';
  /** Where the bytes live. Absent = legacy GridFS (`private_assets`), read and delete only. Server-side only. */
  storage?: 's3';
}
export type PublicAsset = Omit<Asset, 'storage'>;
/** The client view of an asset: storage details never leave the server. */
export function publicAsset({ storage: _storage, ...asset }: Asset): PublicAsset { return asset; }
interface Library { _id: string; usedBytes: number; assets: Asset[] }
const assetSchema = new Schema<Asset>({ id: String, name: String, kind: String, mime: String, bytes: Number, width: Number, height: Number, duration: Number, createdAt: String, state: String, purpose: String, storage: String }, { _id: false });
const schema = new Schema<Library>({ _id: String, usedBytes: { type: Number, default: 0 }, assets: { type: [assetSchema], default: [] } }, { versionKey: false, collection: 'asset_libraries' });
export const Libraries = model<Library>('AssetLibrary', schema);

// The API is a single process. Consumers use this same boundary for reference
// updates and deletion; quota reservations also use an atomic Mongo condition.
const locks = new Map<string, Promise<unknown>>();
export async function withAssetLibrary<T>(owner: string, operation: () => Promise<T>): Promise<T> {
  const previous = locks.get(owner) ?? Promise.resolve();
  const current = previous.catch(() => {}).then(operation);
  locks.set(owner, current);
  try { return await current; } finally { if (locks.get(owner) === current) locks.delete(owner); }
}
const consumers = new Map<string, (owner: string, asset: string) => Promise<boolean>>();
export function registerAssetConsumer(name: string, inUse: (owner: string, asset: string) => Promise<boolean>) { consumers.set(name, inUse); }
async function bucket() {
  await getMongoDBConnection('asset-library');
  return new mongoose.mongo.GridFSBucket(mongoose.connection.db!, { bucketName: 'private_assets' });
}
export async function assetQuota(owner: string) {
  await getMongoDBConnection('asset-library');
  const user = await Users.findOne({ accounts: { $elemMatch: { type: 'twitch', id: owner } } }).select('plan_tier').lean();
  if (!user) throw new AssetError('owner_missing', 404);
  const tier = user.plan_tier === 'pro' || user.plan_tier === 'premium' ? user.plan_tier : 'free';
  return { planTier: tier, quotaBytes: ASSET_QUOTAS[tier], maxFileBytes: MAX_ASSET_BYTES };
}
export async function requireMoodAssetPlan(owner: string, asset: Asset): Promise<void> {
  if (asset.purpose === 'pet-mood' && (await assetQuota(owner)).planTier === 'free') throw new AssetError('plan_required', 403);
}
export async function findAsset(owner: string, id: string, includeMood = false): Promise<Asset> {
  await getMongoDBConnection('asset-library');
  const library = await Libraries.findById(owner).lean();
  const asset = library?.assets.find(a => a.id === id && a.state === 'ready' && (includeMood || a.purpose !== 'pet-mood'));
  if (!asset) throw new AssetError('not_found', 404);
  return asset;
}
async function removeGridFsBytes(id: string) {
  await bucket();
  const fileId = new mongoose.mongo.ObjectId(id);
  // Delete chunks even if an interrupted upload never created its files record.
  await mongoose.connection.db!.collection('private_assets.chunks').deleteMany({ files_id: fileId });
  await mongoose.connection.db!.collection('private_assets.files').deleteOne({ _id: fileId });
}
// Releases the record (and its quota) only after the bytes are gone; a failed delete
// leaves the record for the next recovery pass.
async function removeBytes(owner: string, asset: Asset) {
  if (asset.storage === 's3') {
    await deletePrivateFile(assetKey(owner, asset.id));
    // A migrated asset may still have its old GridFS copy if the migration had not removed it yet.
    if (mongoose.mongo.ObjectId.isValid(asset.id)) await removeGridFsBytes(asset.id);
  } else await removeGridFsBytes(asset.id);
  await Libraries.updateOne({ _id: owner, 'assets.id': asset.id }, { $pull: { assets: { id: asset.id } }, $inc: { usedBytes: asset.purpose === 'pet-mood' ? 0 : -asset.bytes } });
}
async function recover(owner: string) {
  const library = await Libraries.findById(owner).lean();
  for (const asset of library?.assets ?? []) {
    if (asset.state !== 'deleting' && !(asset.state === 'uploading' && Date.parse(asset.createdAt) < Date.now() - 60 * 60_000)) continue;
    // Storage outages must not lock owners out of their library; the record stays for a later retry.
    try { await removeBytes(owner, asset); }
    catch (error) { console.warn('[asset-library] cleanup failed', { owner, id: asset.id, error: error instanceof Error ? error.message : String(error) }); }
  }
}
async function configuredMoodImages(owner: string): Promise<number> {
  const user = await Users.findOne({ accounts: { $elemMatch: { type: 'twitch', id: owner } } }).select('_id').lean();
  const record = user && await PetSettingsSchema.findOne({ userId: user._id }).select('settings.moods').lean();
  return moodImageSlots(savedPetMoods(record?.settings?.moods)).length;
}
export async function listAssets(owner: string, purpose?: 'pet-mood') {
  const quota = await assetQuota(owner);
  if (purpose === 'pet-mood' && quota.planTier === 'free') throw new AssetError('plan_required', 403);
  return withAssetLibrary(owner, async () => {
    await recover(owner);
    const library = await Libraries.findById(owner).lean();
    return { ...quota, usedBytes: library?.usedBytes ?? 0, ...(purpose ? { configuredMoodImages: await configuredMoodImages(owner), storedMoodImages: (library?.assets ?? []).filter(a => a.purpose === 'pet-mood').length, moodImageLimit: moodImageLimit(quota.planTier) } : {}), assets: (library?.assets ?? []).filter(a => a.state === 'ready' && (purpose === 'pet-mood' ? a.purpose === 'pet-mood' : a.purpose !== 'pet-mood')).reverse().map(publicAsset) };
  });
}
async function inspectFile(path: string): Promise<Pick<Asset, 'mime' | 'kind' | 'width' | 'height' | 'duration'>> {
  const file = await open(path, 'r'); const bytes = Buffer.alloc(32);
  try { await file.read(bytes, 0, bytes.length, 0); } finally { await file.close(); }
  let mime = '';
  if (bytes.subarray(0, 8).equals(Buffer.from([137,80,78,71,13,10,26,10]))) mime = 'image/png';
  else if (bytes[0] === 255 && bytes[1] === 216 && bytes[2] === 255) mime = 'image/jpeg';
  else if (['GIF87a', 'GIF89a'].includes(bytes.toString('ascii', 0, 6))) mime = 'image/gif';
  else if (bytes.toString('ascii', 0, 4) === 'RIFF' && bytes.toString('ascii', 8, 12) === 'WEBP') mime = 'image/webp';
  else if (bytes.toString('ascii', 4, 8) === 'ftyp') mime = 'video/mp4';
  else if (bytes.subarray(0, 4).equals(Buffer.from([26,69,223,163]))) mime = 'video/webm';
  else if (bytes.toString('ascii', 0, 4) === 'RIFF' && bytes.toString('ascii', 8, 12) === 'WAVE') mime = 'audio/wav';
  else if (bytes.toString('ascii', 0, 4) === 'OggS') mime = 'audio/ogg';
  else if (bytes.toString('ascii', 0, 3) === 'ID3' || bytes[0] === 255 && (bytes[1] & 0xe0) === 0xe0) mime = 'audio/mpeg';
  if (!mime) throw new AssetError('unsupported_type', 415);
  try {
    if (mime.startsWith('audio/')) {
      const { stdout } = await promisify(execFile)('ffprobe', ['-v', 'error', '-protocol_whitelist', 'file', '-show_entries', 'stream=codec_type,codec_name:format=duration', '-of', 'json', path], { timeout: 10_000, maxBuffer: 65536 });
      const probe = JSON.parse(stdout), audio = probe.streams?.find((s: { codec_type: string }) => s.codec_type === 'audio');
      const duration = Number(probe.format?.duration);
      const codecs: Record<string, string[]> = { 'audio/wav': ['pcm_u8', 'pcm_s16le', 'pcm_s24le', 'pcm_s32le', 'pcm_f32le'], 'audio/mpeg': ['mp3'], 'audio/ogg': ['opus', 'vorbis'] };
      if (!audio || !codecs[mime].includes(audio.codec_name) || !Number.isFinite(duration) || duration <= 0 || duration > 600
        || probe.streams.some((s: { codec_type: string }) => s.codec_type === 'video')) throw new Error('Invalid audio');
      return { mime, kind: 'audio', width: 0, height: 0, duration };
    }
    const { stdout } = await promisify(execFile)('ffprobe', ['-v', 'error', '-protocol_whitelist', 'file', '-select_streams', 'v:0', '-show_entries', 'stream=width,height,codec_name', '-of', 'json', path], { timeout: 10_000, maxBuffer: 65536 });
    const stream = JSON.parse(stdout).streams?.[0];
    if (!stream || !Number.isInteger(stream.width) || !Number.isInteger(stream.height) || stream.width < 1 || stream.height < 1 || stream.width > 16384 || stream.height > 16384) throw new Error('Invalid dimensions');
    if (mime === 'video/mp4' && !['h264', 'hevc', 'av1', 'vp9'].includes(stream.codec_name)) throw new Error('Unsupported MP4');
    if (mime === 'video/webm' && !['vp8', 'vp9', 'av1'].includes(stream.codec_name)) throw new Error('Unsupported WebM');
    return { mime, kind: mime.startsWith('image/') ? 'image' : 'video', width: stream.width, height: stream.height };
  } catch { throw new AssetError('invalid_media', 415); }
}
export async function uploadAsset(owner: string, file: { path: string; originalname: string; size: number }, purpose?: 'pet-mood') {
  if (!file.size || file.size > MAX_ASSET_BYTES) throw new AssetError('file_size', 413);
  const media = await inspectFile(file.path);
  return withAssetLibrary(owner, async () => {
    const { quotaBytes, planTier } = await assetQuota(owner);
    if (purpose === 'pet-mood' && planTier === 'free') throw new AssetError('plan_required', 403);
    if (purpose === 'pet-mood') {
      if (await configuredMoodImages(owner) > moodImageLimit(planTier)) throw new AssetError('mood_image_limit', 413);
    }
    if (purpose === 'pet-mood' && media.kind !== 'image') throw new AssetError('unsupported_type', 415);
    await Libraries.updateOne({ _id: owner }, { $setOnInsert: { usedBytes: 0, assets: [] } }, { upsert: true });
    await recover(owner);
    const asset: Asset = { id: new mongoose.mongo.ObjectId().toHexString(), name: file.originalname.replace(/[\x00-\x1f\x7f/\\]/g, '_').slice(0, 120) || randomUUID(), bytes: file.size, ...media, createdAt: new Date().toISOString(), state: 'uploading', ...(purpose ? { purpose } : {}), storage: 's3' };
    const countFilter = { $expr: { $lt: [{ $size: { $filter: { input: { $ifNull: ['$assets', []] }, as: 'item', cond: purpose ? { $eq: ['$$item.purpose', 'pet-mood'] } : { $ne: [{ $ifNull: ['$$item.purpose', ''] }, 'pet-mood'] } } } }, purpose ? moodImageLimit(planTier) : MAX_ASSETS] } };
    const reserved = await Libraries.updateOne({ _id: owner, ...countFilter, ...(purpose ? {} : { usedBytes: { $lte: quotaBytes - asset.bytes } }) }, { $inc: { usedBytes: purpose ? 0 : asset.bytes }, $push: { assets: asset } });
    if (!reserved.modifiedCount) throw new AssetError(purpose ? 'mood_image_limit' : 'quota_exceeded', 413);
    try {
      await putPrivateFile(assetKey(owner, asset.id), file.path, asset.bytes, asset.mime);
      const ready = await Libraries.updateOne({ _id: owner, assets: { $elemMatch: { id: asset.id, state: 'uploading' } } }, { $set: { 'assets.$.state': 'ready' } });
      if (!ready.modifiedCount) throw new AssetError('upload_interrupted', 409);
      return publicAsset({ ...asset, state: 'ready' });
    } catch (error) {
      // Mark first so an interrupted cleanup is retried by the next recovery pass, not after an hour.
      try {
        await Libraries.updateOne({ _id: owner, 'assets.id': asset.id }, { $set: { 'assets.$.state': 'deleting' } });
        await removeBytes(owner, asset);
      } catch (cleanup) { console.warn('[asset-library] failed upload cleanup', { owner, id: asset.id, error: cleanup instanceof Error ? cleanup.message : String(cleanup) }); }
      throw error;
    }
  });
}
export async function deleteAsset(owner: string, id: string) {
  return withAssetLibrary(owner, async () => {
    const asset = await findAsset(owner, id, true);
    for (const inUse of consumers.values()) if (await inUse(owner, asset.id)) throw new AssetError('in_use', 409);
    // Mark and read back in one step: a storage migration only rewrites ready records,
    // so the returned row says where the bytes live at the moment deletion took over.
    const marked = await Libraries.findOneAndUpdate(
      { _id: owner, assets: { $elemMatch: { id: asset.id, state: 'ready' } } },
      { $set: { 'assets.$.state': 'deleting' } },
      { new: true, projection: { assets: { $elemMatch: { id: asset.id } } } },
    ).lean();
    const latest = marked?.assets?.[0];
    if (!latest || latest.id !== asset.id) throw new AssetError('not_found', 404);
    await removeBytes(owner, latest);
  });
}
/** Opens bytes [start, end) (end exclusive). S3 failures reject before any byte is sent; there is no GridFS fallback. */
export async function readAsset(owner: string, id: string, start = 0, end?: number, includeMood = false): Promise<{ asset: Asset; stream: Readable }> {
  const asset = await findAsset(owner, id, includeMood);
  const stop = end ?? asset.bytes;
  if (asset.storage === 's3') return { asset, stream: await getPrivateFile(assetKey(owner, asset.id), asset.bytes, start, stop) };
  const b = await bucket();
  return { asset, stream: b.openDownloadStream(new mongoose.mongo.ObjectId(asset.id), { start, end: stop }) };
}
