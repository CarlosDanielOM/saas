// media-optimize cron worker against the exact cron candidate (MEDIA_OPTIMIZE.md): the compiled worker entry runs pass
// by pass (`--once`) with the image's ffmpeg, disposable Mongo, and a fake S3 server on loopback (no real storage).
// Checks the copies it publishes (kinds, size/fps limits, codecs), the faststart remux, the WebP copy, and that the
// backfill canary limit holds. Run with:
//   scripts/saas-ops verify cron-<run-id> --check ops/checks/media-optimize-worker.mjs --dependency mongo --dependency redis \
//     --test-env ops/checks/cron-typescript-workers-fixtures/test-env.json --fixtures ops/checks/cron-typescript-workers-fixtures
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { once } from 'node:events';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { promisify } from 'node:util';

const exec = promisify(execFile);
const require = createRequire('/app/package.json');
const { MongoClient, ObjectId } = require('mongodb');
assert(process.env.MONGO_URI, 'disposable Mongo (MONGO_URI from the test env)');

const dir = '/tmp/media-optimize-check';
await mkdir(dir, { recursive: true });
const ff = args => exec('ffmpeg', ['-y', '-nostdin', '-hide_banner', '-loglevel', 'error', '-threads', '2', ...args], { timeout: 60_000 });
// Over the limits (1440×1080, 60 fps, ~12 Mbps), in spec with the index at the end, and a big picture.
await ff(['-f', 'lavfi', '-i', 'testsrc2=size=1440x1080:rate=60:duration=2', '-f', 'lavfi', '-i', 'sine=frequency=440:duration=2',
  '-c:v', 'libx264', '-preset', 'ultrafast', '-b:v', '12M', '-pix_fmt', 'yuv420p', '-c:a', 'aac', '-shortest', `${dir}/big.mp4`]);
await ff(['-f', 'lavfi', '-i', 'testsrc2=size=640x480:rate=30:duration=2', '-c:v', 'libx264', '-preset', 'ultrafast', '-crf', '28',
  '-pix_fmt', 'yuv420p', `${dir}/late.mp4`]);
await ff(['-f', 'lavfi', '-i', 'testsrc2=size=2400x1600', '-frames:v', '1', `${dir}/pic.png`]);
const files = { big: await readFile(`${dir}/big.mp4`), late: await readFile(`${dir}/late.mp4`), pic: await readFile(`${dir}/pic.png`) };

// Fake S3 (path style /fixtures/<key>): GET serves, PUT stores (aws-chunked decoded), DELETE removes.
const objects = new Map(), errors = [];
const decodeAwsChunks = payload => {
  const parts = [];
  for (let offset = 0; offset < payload.length;) {
    const lineEnd = payload.indexOf('\r\n', offset);
    const size = Number.parseInt(payload.toString('ascii', offset, lineEnd).split(';')[0], 16);
    if (!size) return Buffer.concat(parts);
    parts.push(payload.subarray(lineEnd + 2, lineEnd + 2 + size));
    offset = lineEnd + 2 + size + 2;
  }
  throw new Error('aws-chunked upload without its last chunk');
};
const s3 = createServer((request, response) => {
  void (async () => {
    const key = decodeURIComponent(new URL(request.url, 'http://127.0.0.1').pathname).replace(/^\/fixtures\//, '');
    if (request.method === 'GET') {
      const object = objects.get(key);
      if (!object) { response.writeHead(404).end(); return; }
      response.setHeader('content-length', object.length); response.end(object);
    } else if (request.method === 'DELETE') {
      objects.delete(key); response.writeHead(204).end();
    } else if (request.method === 'PUT') {
      const parts = []; for await (const chunk of request) parts.push(chunk);
      const body = Buffer.concat(parts);
      objects.set(key, request.headers['content-encoding']?.includes('aws-chunked') ? decodeAwsChunks(body) : body);
      response.setHeader('etag', '"fixture"'); response.end();
    } else response.writeHead(405).end();
  })().catch(error => { errors.push(error); response.writeHead(500).end(); });
});
s3.listen(0, '127.0.0.1'); await once(s3, 'listening');
const endpoint = `http://127.0.0.1:${s3.address().port}`;

const client = await new MongoClient(process.env.MONGO_URI, { serverSelectionTimeoutMS: 5000 }).connect();
const db = client.db();
const assets = db.collection('mediaassets');
const now = Date.now();
const pending = { status: 'pending', version: 1, reasons: [], attempts: 0, pendingKeys: [], failedKinds: [], updatedAt: new Date() };
const row = (name, key, mimeType, mediaType, bytes, extra = {}) => ({ _id: new ObjectId(), s3Key: key, bucket: 'fixtures', bytes,
  originalName: name, fileName: name, mimeType, mediaType, scope: 'private', ownerChannelID: '990601', createdAt: new Date(now), deletedAt: null, ...extra });
objects.set('c/big.mp4', files.big); objects.set('c/late.mp4', files.late); objects.set('c/pic.png', files.pic);
objects.set('c/legacy-a.mp4', files.late); objects.set('c/legacy-b.mp4', files.late);
const rows = {
  big: row('big.mp4', 'c/big.mp4', 'video/mp4', 'video', files.big.length, { optimize: pending }),
  late: row('late.mp4', 'c/late.mp4', 'video/mp4', 'video', files.late.length, { optimize: pending }),
  pic: row('pic.png', 'c/pic.png', 'image/png', 'image', files.pic.length, { optimize: pending }),
  // Existing media from before the feature (no optimize field): the backfill queue, limited to 1 here.
  legacyA: row('legacy-a.mp4', 'c/legacy-a.mp4', 'video/mp4', 'video', files.late.length, { createdAt: new Date(now - 60_000) }),
  legacyB: row('legacy-b.mp4', 'c/legacy-b.mp4', 'video/mp4', 'video', files.late.length, { createdAt: new Date(now - 120_000) }),
};
await assets.insertMany(Object.values(rows));

const env = { PATH: process.env.PATH, HOME: '/tmp', NODE_ENV: 'production', MONGO_URI: process.env.MONGO_URI, S3_BUCKET: 'fixtures',
  S3_ENDPOINT_URL: endpoint, S3_REGION: 'test', S3_ACCESS_KEY: 'test', S3_SECRET_KEY: 'test', OTEL_SDK_DISABLED: 'true',
  SECRET_KEY: process.env.SECRET_KEY || 'x'.repeat(32), MEDIA_OPTIMIZE_BACKFILL_LIMIT: '1' };
const started = Date.now();
for (let pass = 0; pass < 8; pass++) {
  const { stdout, stderr } = await exec('node', ['dist/workers/media_optimize.worker.js', '--once'], { cwd: '/app', env, timeout: 150_000 });
  if (pass === 0) assert.match(stdout, /media-optimize: ready/, stderr.slice(-500));
  const open = await assets.countDocuments({ $or: [{ 'optimize.status': { $in: ['pending', 'running'] } }, { optimize: { $exists: false } }] });
  if (open <= 1) break; // only the backfill row the canary limit holds back is left
}
assert.deepEqual(errors, []);
console.log(`PASS worker passes finished in ${Math.round((Date.now() - started) / 1000)} s`);

const probe = async buffer => {
  const path = `${dir}/probe-${Math.random().toString(16).slice(2)}`;
  await writeFile(path, buffer);
  const { stdout } = await exec('ffprobe', ['-v', 'error', '-show_entries', 'stream=codec_type,codec_name,width,height,avg_frame_rate:format=format_name',
    '-of', 'json', path], { timeout: 20_000 });
  const json = JSON.parse(stdout), video = json.streams.find(stream => stream.codec_type === 'video');
  const [num, den] = String(video.avg_frame_rate || '0/1').split('/').map(Number);
  return { codec: video.codec_name, width: video.width, height: video.height, fps: den ? num / den : 0, format: json.format.format_name };
};
const live = async id => assets.findOne({ _id: id });

// Over the limits: VP9, HEVC and H.264 copies, each 1080p (shorter side) / 30 fps, published and stored.
const big = await live(rows.big._id);
assert.equal(big.optimize.status, 'done', JSON.stringify(big.optimize));
assert.deepEqual(big.variants.map(variant => variant.kind).sort(), ['h264', 'hevc', 'vp9']);
for (const variant of big.variants) {
  const object = objects.get(variant.s3Key);
  assert(object, `${variant.kind} stored at ${variant.s3Key}`);
  assert.equal(variant.bytes, object.length);
  const info = await probe(object);
  assert.equal(info.codec, { vp9: 'vp9', hevc: 'hevc', h264: 'h264' }[variant.kind]);
  assert(Math.min(info.width, info.height) <= 1080 && Math.max(info.width, info.height) <= 1920, `${variant.kind} ${info.width}x${info.height}`);
  assert(info.fps <= 30.01, `${variant.kind} ${info.fps} fps`);
  assert(object.length < files.big.length, `${variant.kind} is smaller than the original`);
}
assert.deepEqual(big.optimize.pendingKeys, []);
console.log('PASS over-limit video: vp9 + hevc + h264 copies at ≤1080p/30 fps, smaller than the original');

const late = await live(rows.late._id);
assert.equal(late.optimize.status, 'done', JSON.stringify(late.optimize));
assert.deepEqual(late.variants.map(variant => [variant.kind, variant.remux]), [['h264', true]]);
const remuxed = objects.get(late.variants[0].s3Key);
assert(remuxed.indexOf('moov') !== -1 && remuxed.indexOf('moov') < remuxed.indexOf('mdat'), 'the copy has its index (moov) before the media data');
console.log('PASS in-spec H.264 with the index at the end: faststart remux copy');

const pic = await live(rows.pic._id);
assert.equal(pic.optimize.status, 'done', JSON.stringify(pic.optimize));
assert.deepEqual(pic.variants.map(variant => variant.kind), ['webp']);
const webp = await probe(objects.get(pic.variants[0].s3Key));
assert.equal(webp.codec, 'webp');
assert(webp.width <= 1920 && webp.height <= 1080, `webp ${webp.width}x${webp.height}`);
console.log('PASS picture: WebP copy fitting 1920×1080');

// Backfill canary: limit 1 → exactly one of the two older uploads converted, the other untouched.
const legacy = [await live(rows.legacyA._id), await live(rows.legacyB._id)];
const converted = legacy.filter(asset => asset.optimize?.status === 'done');
assert.equal(converted.length, 1, JSON.stringify(legacy.map(asset => asset.optimize?.status ?? null)));
assert.equal(legacy.filter(asset => asset.optimize == null).length, 1, 'the other older upload stays unconverted');
const counter = await db.collection('media_optimize_worker_state').findOne({ _id: 'backfill' });
assert.equal(counter?.used, 1);
console.log('PASS backfill canary: MEDIA_OPTIMIZE_BACKFILL_LIMIT=1 converted exactly one older upload (durable counter 1)');

s3.close();
await client.close();
process.exit(0);
