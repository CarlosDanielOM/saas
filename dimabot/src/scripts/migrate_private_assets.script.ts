import { createHash } from 'node:crypto';
import { createWriteStream } from 'node:fs';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pipeline } from 'node:stream/promises';
import { mongo } from 'mongoose';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import { BUCKET } from '../utils/s3.js';
import { assetKey, deletePrivateFile, getPrivateFile, putPrivateFile } from '../assets/private-storage.js';
import { Libraries, MAX_ASSET_BYTES } from '../assets/library.js';

// Run one instance after deploying the dual reader. Dry run by default.
// --copy switches each verified asset without deleting its original.
// --purge <id>... requires an explicit allowlist of browser-verified assets.
// Recheck both copies before removing any bytes. Never scan/delete orphan chunks.
async function run() {
  const [mode = '--dry-run', ...ids] = process.argv.slice(2);
  if (!['--dry-run', '--copy', '--purge'].includes(mode) || (mode === '--purge') !== !!ids.length ||
      ids.some(id => !/^[a-f0-9]{24}$/.test(id))) throw new Error('Expected --dry-run, --copy, or --purge <verified IDs...>');
  const db = (await getMongoDBConnection('asset-migration')).connection.db!;
  const bucket = new mongo.GridFSBucket(db, { bucketName: 'private_assets' });
  const selected = new Set(ids);
  const verified: { owner: string; id: string; bytes: number }[] = [];
  let total = 0;
  for await (const library of Libraries.find({}).lean().cursor()) {
    const owner = library._id;
    for (const asset of library.assets) {
      const { id, bytes, mime } = asset;
      if (asset.state !== 'ready' || (mode === '--purge' ? !selected.has(id) || asset.storage !== 's3' : asset.storage !== undefined)) continue;
      if (!/^[0-9]+$/.test(owner) || !/^[a-f0-9]{24}$/.test(id) || !Number.isSafeInteger(bytes) || bytes < 1 || bytes > MAX_ASSET_BYTES) throw new Error('Invalid asset metadata');
      const _id = new mongo.ObjectId(id);
      const file = await bucket.find({ _id }).next();
      if (!file || file.length !== bytes || file.metadata?.owner !== owner || file.metadata?.mime !== mime) throw new Error('GridFS metadata mismatch');
      total += bytes;
      if (mode === '--dry-run') { verified.push({ owner, id, bytes }); continue; }
      const key = assetKey(owner, id);
      const directory = await mkdtemp(join(tmpdir(), 'asset-migration-'));
      try {
        const path = join(directory, 'source');
        const source = createHash('sha256');
        const input = bucket.openDownloadStream(_id);
        input.on('data', chunk => source.update(chunk));
        await pipeline(input, createWriteStream(path, { flags: 'wx', mode: 0o600 }));
        if (mode === '--copy') await putPrivateFile(key, path, bytes, mime);
        const remote = createHash('sha256');
        const body = await getPrivateFile(key, bytes);
        let received = 0;
        for await (const chunk of body) { remote.update(chunk); received += chunk.length; }
        if (received !== bytes || !source.digest().equals(remote.digest())) {
          if (mode === '--copy') await deletePrivateFile(key);
          throw new Error('S3 content mismatch');
        }
        const host = `${process.env.S3_REGION}.${process.env.S3_ENDPOINT}`;
        const endpoints = process.env.S3_ENDPOINT_URL
          ? [`${process.env.S3_ENDPOINT_URL}/${BUCKET}`]
          : [`https://${BUCKET}.${host}`, `https://${host}/${BUCKET}`];
        for (const endpoint of endpoints) {
          const anonymous = await fetch(`${endpoint}/${key}`, { headers: { Range: 'bytes=0-0' }, redirect: 'manual', signal: AbortSignal.timeout(15000) });
          await anonymous.body?.cancel();
          if (anonymous.status !== 403) {
            if (mode === '--copy') await deletePrivateFile(key);
            throw new Error('Anonymous access denial not confirmed');
          }
        }
        if (mode === '--copy') {
          const result = await Libraries.updateOne({ _id: owner, assets: { $elemMatch: { id, bytes, state: 'ready', storage: { $exists: false } } } },
            { $set: { 'assets.$.storage': 's3' } });
          if (!result.modifiedCount) {
            const current = (await Libraries.findById(owner).lean())?.assets.find(a => a.id === id);
            if (!current || current.storage !== 's3') await deletePrivateFile(key);
            throw new Error('Asset changed during migration');
          }
        }
        verified.push({ owner, id, bytes });
        selected.delete(id);
      } finally { await rm(directory, { recursive: true, force: true }); }
    }
  }
  if (selected.size) throw new Error('Some requested assets were missing or unverified');
  if (mode === '--purge') {
    for (const { owner, id, bytes } of verified) {
      if (!await Libraries.exists({ _id: owner, assets: { $elemMatch: { id, bytes, state: 'ready', storage: 's3' } } })) throw new Error('Asset changed before purge');
      await bucket.delete(new mongo.ObjectId(id));
    }
  }
  console.log(mode, verified.length, 'assets,', total, 'bytes');
}

run().then(() => process.exit(0), error => { console.error(error instanceof Error ? error.message : 'Migration failed'); process.exit(1); });
