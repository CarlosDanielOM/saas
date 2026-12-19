import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { mock, test } from 'node:test';
import mongoose from 'mongoose';

const query = <T>(value: T) => ({ lean: async () => value, select: () => ({ lean: async () => value }) });
mock.module('node:child_process', { namedExports: { execFile: (_cmd: unknown, _args: unknown, _options: unknown, cb: Function) => cb(null, { stdout: JSON.stringify({ streams: [{ width: 1, height: 1 }] }) }) } });
mock.module('../utils/databases/mongodb.database.js', { namedExports: { getMongoDBConnection: async () => {} } });
mock.module('../schemas/users.schema.js', { defaultExport: { findOne: () => query({ _id: 'owner', plan_tier: 'pro' }) } });
mock.module('../schemas/pet_settings.schema.js', { namedExports: { PetSettingsSchema: { findOne: () => query(null) } } });

const calls: string[] = [];
let failPut = false, failDelete = false, failGet = false;
mock.module('./private-storage.js', { namedExports: {
  assetKey: (owner: string, id: string) => `private-assets/${owner}/${id}`,
  putPrivateFile: async (key: string) => { calls.push(`put ${key}`); if (failPut) throw new Error('put failed'); },
  getPrivateFile: async (key: string, bytes: number, start: number, end: number) => { calls.push(`get ${key} ${bytes} ${start} ${end}`); if (failGet) throw new Error('read failed'); return Readable.from(['s3']); },
  deletePrivateFile: async (key: string) => { calls.push(`delete ${key}`); if (failDelete) throw new Error('delete failed'); },
} });
const { Libraries, uploadAsset, deleteAsset, readAsset, listAssets } = await import('./library.js');

type Row = { id: string; state: string; bytes: number; storage?: string; purpose?: string; createdAt: string; kind: string; mime: string };
const library: { usedBytes: number; assets: Row[] } = { usedBytes: 0, assets: [] };
const row = (id: string, extra: Partial<Row> = {}): Row => ({ id, state: 'ready', bytes: 10, createdAt: new Date().toISOString(), kind: 'image', mime: 'image/png', ...extra });
// Runs between findAsset and the atomic delete mark, like a concurrent storage migration.
let beforeMark: (() => void) | undefined;
Libraries.findById = (() => query(structuredClone(library))) as unknown as typeof Libraries.findById;
Libraries.updateOne = (async (filter: any, update: any) => {
  if (update.$setOnInsert) return { modifiedCount: 0 };
  if (update.$push) { library.usedBytes += update.$inc.usedBytes; library.assets.push({ ...update.$push.assets }); return { modifiedCount: 1 }; }
  if (update.$pull) {
    const before = library.assets.length;
    library.assets = library.assets.filter(a => a.id !== update.$pull.assets.id);
    if (library.assets.length !== before) library.usedBytes += update.$inc.usedBytes;
    return { modifiedCount: before - library.assets.length };
  }
  const match = filter.assets?.$elemMatch;
  const target = library.assets.find(a => match ? a.id === match.id && a.state === match.state : a.id === filter['assets.id']);
  if (!target) return { modifiedCount: 0 };
  target.state = update.$set['assets.$.state'];
  return { modifiedCount: 1 };
}) as typeof Libraries.updateOne;
Libraries.findOneAndUpdate = ((filter: any, update: any, options: any) => {
  beforeMark?.(); beforeMark = undefined;
  const match = filter.assets.$elemMatch;
  const target = library.assets.find(a => a.id === match.id && a.state === match.state);
  if (target) target.state = update.$set['assets.$.state'];
  assert.equal(options.new, true);
  return { lean: async () => target ? { assets: [structuredClone(target)] } : null };
}) as unknown as typeof Libraries.findOneAndUpdate;
const gridfs: string[] = [];
Object.defineProperty(mongoose.connection, 'db', { configurable: true, value: { collection: (name: string) => ({
  deleteMany: async (filter: any) => { gridfs.push(`${name} ${filter.files_id}`); },
  deleteOne: async (filter: any) => { gridfs.push(`${name} ${filter._id}`); },
}) } });
Object.defineProperty(mongoose.mongo, 'GridFSBucket', { configurable: true, value: class {
  openDownloadStream(id: unknown, range: { start: number; end: number }) { calls.push(`gridfs ${id} ${range.start} ${range.end}`); return Readable.from(['gridfs']); }
} });
const reset = () => { calls.length = 0; gridfs.length = 0; library.usedBytes = 0; library.assets = []; failPut = failDelete = failGet = false; };
const id = () => new mongoose.mongo.ObjectId().toHexString();

async function withFile(run: (file: { path: string; size: number; originalname: string }) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), 'private-library-'));
  const path = join(directory, 'one.png');
  const bytes = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aWQAAAABJRU5ErkJggg==', 'base64');
  await writeFile(path, bytes);
  try { await run({ path, size: bytes.length, originalname: 'one.png' }); } finally { await rm(directory, { recursive: true, force: true }); }
}

test('new uploads go to S3, are marked, and never expose storage to clients', async () => {
  reset();
  await withFile(async file => {
    const asset = await uploadAsset('owner', file);
    assert.equal('storage' in asset, false);
    assert.deepEqual(calls, [`put private-assets/owner/${asset.id}`]);
    assert.equal(library.assets[0].storage, 's3');
    assert.equal(library.assets[0].state, 'ready');
    assert.equal(library.usedBytes, file.size);
    const listed = await listAssets('owner');
    assert.equal(listed.assets.length, 1);
    assert.equal('storage' in listed.assets[0], false);
  });
});

test('a failed S3 upload releases its reservation and its object', async () => {
  reset(); failPut = true;
  await withFile(async file => {
    await assert.rejects(uploadAsset('owner', file), /put failed/);
    assert.equal(library.assets.length, 0);
    assert.equal(library.usedBytes, 0);
    assert.match(calls[1], /^delete private-assets\/owner\//);
  });
  // When cleanup also fails the record is left as "deleting" for the next recovery pass.
  reset(); failPut = true; failDelete = true;
  await withFile(async file => {
    await assert.rejects(uploadAsset('owner', file), /put failed/);
    assert.equal(library.assets[0].state, 'deleting');
    assert.equal(library.usedBytes, file.size);
    failDelete = false;
    await listAssets('owner');
    assert.equal(library.assets.length, 0);
    assert.equal(library.usedBytes, 0);
  });
});

test('reads use S3 only for marked records and never fall back to GridFS', async () => {
  reset();
  const s3 = id(), legacy = id();
  library.assets = [row(s3, { storage: 's3' }), row(legacy)];
  await readAsset('owner', s3, 2, 6);
  await readAsset('owner', legacy, 0, 10);
  await readAsset('owner', s3);
  assert.deepEqual(calls, [`get private-assets/owner/${s3} 10 2 6`, `gridfs ${legacy} 0 10`, `get private-assets/owner/${s3} 10 0 10`]);
  calls.length = 0; failGet = true;
  await assert.rejects(readAsset('owner', s3), /read failed/);
  assert.deepEqual(calls, [`get private-assets/owner/${s3} 10 0 10`]);
});

test('delete uses the metadata current at the atomic mark (migration race)', async () => {
  reset();
  const migrated = id();
  library.usedBytes = 10;
  library.assets = [row(migrated)];
  // findAsset saw a legacy record; a migration marks it s3 just before deletion takes over.
  beforeMark = () => { library.assets[0].storage = 's3'; };
  await deleteAsset('owner', migrated);
  assert.deepEqual(calls, [`delete private-assets/owner/${migrated}`]);
  assert.equal(gridfs.length, 2, 'leftover GridFS copy is removed too');
  assert.equal(library.assets.length, 0);
  assert.equal(library.usedBytes, 0);

  reset();
  const legacy = id();
  library.usedBytes = 10; library.assets = [row(legacy)];
  await deleteAsset('owner', legacy);
  assert.deepEqual(calls, []);
  assert.deepEqual(gridfs, [`private_assets.chunks ${legacy}`, `private_assets.files ${legacy}`]);
  assert.equal(library.usedBytes, 0);

  // A record that stopped being ready in between is not deleted twice.
  reset();
  const gone = id();
  library.assets = [row(gone, { storage: 's3' })];
  beforeMark = () => { library.assets[0].state = 'deleting'; };
  await assert.rejects(deleteAsset('owner', gone), { code: 'not_found' });
  assert.deepEqual(calls, []);
});

test('a failed S3 delete throws and keeps the quota until the bytes are gone', async () => {
  reset(); failDelete = true;
  const s3 = id();
  library.usedBytes = 10; library.assets = [row(s3, { storage: 's3' })];
  await assert.rejects(deleteAsset('owner', s3), /delete failed/);
  assert.equal(library.assets[0].state, 'deleting');
  assert.equal(library.usedBytes, 10);
  // Recovery during listing logs and continues while S3 is still down.
  await listAssets('owner');
  assert.equal(library.assets.length, 1);
  failDelete = false;
  await listAssets('owner');
  assert.equal(library.assets.length, 0);
  assert.equal(library.usedBytes, 0);
});
