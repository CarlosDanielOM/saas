// Media copies (MEDIA_OPTIMIZE.md → "Choosing a copy") against the real candidate API: GET /media/:id/sources order and
// signing, plain GET /media/:id redirect target, deleted assets, malformed copies, and the OBS helper script.
// Disposable Mongo/Redis, no S3 (all URLs are fixture keys). Run with:
//   scripts/saas-ops verify api-<run-id> --dependency mongo --dependency redis \
//     --test-env ops/checks/overlay-fixtures/test-env.json --fixtures ops/checks/overlay-fixtures --check ops/checks/media-sources-api.mjs
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { MediaAssetSchema } = await import('/app/dist/schemas/media_asset.schema.js');
const { getS3PublicObjectUrl } = await import('/app/dist/utils/s3.js');
await getMongoDBConnection('media-sources-check');
assert(process.env.SECRET_KEY, 'the candidate signs media links (SECRET_KEY set in the test env)');
const sign = id => createHmac('sha256', process.env.SECRET_KEY).update(`media:${id}`).digest('base64url').slice(0, 22);

const now = new Date();
const key = name => `fixture/media-sources/${name}`;
const url = name => getS3PublicObjectUrl(key(name));
const variant = (kind, name, mimeType, extra = {}) => ({ kind, remux: false, s3Key: key(name), mimeType, bytes: 50, version: 1, createdAt: now, ...extra });
const asset = (name, mediaType, mimeType, scope, extra = {}) => ({ ownerUserID: 'u1', ownerChannelID: '990501', ownerChannelName: 'sourcesfixture',
  uploadedByUserID: 'u1', originalName: name, displayName: name, fileName: name, extension: name.split('.').pop(), mimeType, mediaType, bytes: 100,
  bucket: 'fixture', s3Key: key(name), storageUrl: `https://fixture.invalid/${name}`, proxyPath: null, scope, marketplaceStatus: 'not_listed',
  thumbnailStatus: 'skipped', libraryCount: 1, triggerReferenceCount: 0, alertReferenceCount: 0, extensionReferenceCount: 0, deletedAt: null,
  createdAt: now, updatedAt: now, ...extra });

const docs = {
  // Over-limit video with all three copies (stored out of order, plus a duplicate kind that must be ignored).
  video: asset('big.mp4', 'video', 'video/mp4', 'public', { optimize: { status: 'done', version: 1, reasons: ['bitrate'] }, variants: [
    variant('h264', 'big-h264.mp4', 'video/mp4'), variant('vp9', 'big-vp9.webm', 'video/webm'), variant('hevc', 'big-hevc.mp4', 'video/mp4'),
    variant('h264', 'big-h264-dup.mp4', 'video/mp4')] }),
  // Transparent video: only the VP9-with-alpha copy may ever be offered (an H.264 entry would turn alpha black).
  alpha: asset('alpha.webm', 'video', 'video/webm', 'public', { probe: { alpha: true }, variants: [
    variant('vp9', 'alpha-vp9.webm', 'video/webm', { alpha: true }), variant('h264', 'alpha-h264.mp4', 'video/mp4')] }),
  image: asset('pic.png', 'image', 'image/png', 'public', { variants: [variant('webp', 'pic.webp', 'image/webp')] }),
  gif: asset('anim.gif', 'gif', 'image/gif', 'public', { variants: [variant('webp', 'anim.webp', 'image/webp')] }),
  // Not optimized yet / audio / junk entries: the original only.
  plain: asset('plain.mp4', 'video', 'video/mp4', 'public'),
  audio: asset('sound.mp3', 'audio', 'audio/mpeg', 'public', { variants: [variant('h264', 'sound-h264.mp4', 'video/mp4')] }),
  junk: asset('junk.mp4', 'video', 'video/mp4', 'public', { variants: [null, 'x', { kind: 'h264' }, { kind: 'vp9', s3Key: '', mimeType: 'video/webm' }] }),
  // In-spec H.264 with its index at the end: a remuxed (faststart) h264 copy is what old pages get.
  remux: asset('late-index.mp4', 'video', 'video/mp4', 'public', { variants: [variant('h264', 'late-index-faststart.mp4', 'video/mp4', { remux: true })] }),
  private: asset('mine.mp4', 'video', 'video/mp4', 'private', { variants: [variant('h264', 'mine-h264.mp4', 'video/mp4')] }),
  gone: asset('gone.mp4', 'video', 'video/mp4', 'public', { deletedAt: now, deletion: { requestedAt: now, keys: [key('gone.mp4')] },
    variants: [variant('h264', 'gone-h264.mp4', 'video/mp4')] }),
};
const inserted = (await MediaAssetSchema.collection.insertMany(Object.values(docs))).insertedIds;
const ids = Object.fromEntries(Object.keys(docs).map((name, index) => [name, String(inserted[index])]));

const base = 'http://127.0.0.1:3000';
async function sources(path) {
  const response = await fetch(base + path, { headers: { 'User-Agent': 'media-sources-check' } });
  const body = await response.json();
  return { status: response.status, cache: response.headers.get('cache-control') || '', body };
}
async function plain(path) {
  const response = await fetch(base + path, { redirect: 'manual', headers: { 'User-Agent': 'media-sources-check' } });
  return { status: response.status, location: response.headers.get('location'), cache: response.headers.get('cache-control') || '' };
}
const kinds = data => data.sources.map(source => source.kind);

// Order: VP9 → HEVC → H.264 → original (one per kind); never cached.
let r = await sources(`/media/${ids.video}/sources`);
assert.equal(r.status, 200, JSON.stringify(r.body));
assert.match(r.cache, /no-store/);
assert.deepEqual(kinds(r.body.data), ['vp9', 'hevc', 'h264', 'original']);
assert.deepEqual(r.body.data.sources.map(source => source.url), [url('big-vp9.webm'), url('big-hevc.mp4'), url('big-h264.mp4'), url('big.mp4')]);
assert.deepEqual(r.body.data.sources.map(source => source.mimeType), ['video/webm', 'video/mp4', 'video/mp4', 'video/mp4']);
assert.equal(r.body.data.alpha, false);
let p = await plain(`/media/${ids.video}`);
assert.deepEqual([p.status, p.location], [307, url('big-h264.mp4')], 'old pages get the H.264 copy, never VP9/HEVC');
assert.match(p.cache, /no-store/);
console.log('PASS video copies: vp9, hevc, h264, original; plain link → h264; no-store');

r = await sources(`/media/${ids.alpha}/sources`);
assert.deepEqual([kinds(r.body.data), r.body.data.alpha], [['vp9', 'original'], true]);
p = await plain(`/media/${ids.alpha}`);
assert.deepEqual([p.status, p.location], [307, url('alpha.webm')], 'transparent video: old pages keep the original');
console.log('PASS transparent video: VP9-alpha copy only; plain link → original');

for (const [name, copy, original] of [['image', 'pic.webp', 'pic.png'], ['gif', 'anim.webp', 'anim.gif']]) {
  r = await sources(`/media/${ids[name]}/sources`);
  assert.deepEqual(r.body.data.sources.map(source => [source.kind, source.url]), [['webp', url(copy)], ['original', url(original)]]);
  p = await plain(`/media/${ids[name]}`);
  assert.deepEqual([p.status, p.location], [307, url(copy)]);
}
console.log('PASS pictures and GIFs: webp, original; plain link → webp');

for (const name of ['plain', 'audio', 'junk']) {
  r = await sources(`/media/${ids[name]}/sources`);
  assert.deepEqual(kinds(r.body.data), ['original'], name);
  p = await plain(`/media/${ids[name]}`);
  assert.equal(p.location, url(docs[name].fileName), name);
}
r = await sources(`/media/${ids.remux}/sources`);
assert.deepEqual(kinds(r.body.data), ['h264', 'original']);
assert.equal((await plain(`/media/${ids.remux}`)).location, url('late-index-faststart.mp4'));
console.log('PASS no copies / audio / malformed copies → original only; faststart remux served to old pages');

// Private: same signature rules as the plain link (valid k, wrong k 404, missing k = grace period).
r = await sources(`/media/${ids.private}/sources?k=${sign(ids.private)}`);
assert.deepEqual([r.status, kinds(r.body.data)], [200, ['h264', 'original']]);
r = await sources(`/media/${ids.private}/sources?k=wrong`);
assert.equal(r.status, 404); assert.match(r.cache, /no-store/, 'errors are never cached either');
r = await sources(`/media/${ids.private}/sources?k=${sign(ids.video)}`);
assert.equal(r.status, 404, 'another asset signature');
r = await sources(`/media/${ids.private}/sources`);
assert.equal(r.status, 200, 'grace: unsigned private links still resolve');
console.log('PASS private sources: signed ok, wrong/other signature 404, unsigned grace');

// Deleted (tombstoned) assets: gone everywhere at once.
assert.equal((await sources(`/media/${ids.gone}/sources`)).status, 404);
assert.equal((await plain(`/media/${ids.gone}`)).status, 404);
assert.equal((await sources(`/media/not-an-id/sources`)).status, 404);
console.log('PASS deleted and invalid ids → 404 on /sources and the plain link');

// The OBS helper: served, with the shared start budget numbers (player_budget.ts).
const script = await fetch(`${base}/overlays/media-sources.js`);
assert.equal(script.status, 200);
const text = await script.text();
for (const constant of ['START_BUDGET_MS = 8000', 'STALL_MS = 3500', 'ORIGINAL_RESERVE_MS = 2500', 'MIN_CANDIDATE_MS = 750']) {
  assert(text.includes(constant), `media-sources.js carries ${constant}`);
}
// The OBS trigger page (no token needed) loads the helper; the DimaFX page needs a signed overlay token (unit-tested).
const triggerPage = await fetch(`${base}/overlays/triggers/990501`);
assert.equal(triggerPage.status, 200);
assert.match(await triggerPage.text(), /<script[^>]+src="\/overlays\/media-sources\.js"/, 'trigger.html loads /overlays/media-sources.js');
console.log('PASS /overlays/media-sources.js served with the shared budget; the OBS trigger page loads it');
process.exit(0); // the Mongo connection would keep the check alive
