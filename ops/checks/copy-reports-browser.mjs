// Copy reports from the Overlay Studio OBS page (MEDIA_OPTIMIZE.md → Copy reports): after each showing of a trigger
// file the page sends `media-played` on its own socket with the copy that played, its timings and frames, and the
// event id; never a URL. Fake socket and API, local fixture media only.
// Run: scripts/saas-ops verify site-<run> --check ops/checks/copy-reports-browser.mjs
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || '/opt/saas-browser-tools/node_modules/playwright/index.mjs');
const base = process.env.SAAS_PREVIEW_URL; assert(base, 'SAAS_PREVIEW_URL is required');
const repo = process.env.SAAS_REPO_ROOT || '/root/saas';
const webm = await readFile(`${repo}/ops/checks/clip-recommendations-fixtures/moment-1.webm`);
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=', 'base64');
const api = 'https://api.domdimabot.com', publicId = 'd'.repeat(48), errors = [];
const asset = n => n.toString(16).padStart(24, 'a');
const layer = { id: 'trig', name: 'trig', kind: 'trigger', x: 20, y: 20, width: 640, height: 360, visible: true, locked: false };
const snapshot = { width: 1280, height: 720, waitFor: ['trigger'], widgets: [layer], designs: [] };
// Per asset: the copies /sources lists, and which fixture URLs answer (others 404).
const files = {
  [asset(1)]: { sources: [{ kind: 'vp9', url: 'https://copies.fixture.invalid/a1.vp9.webm', mimeType: 'video/webm' }, { kind: 'original', url: 'https://copies.fixture.invalid/a1.orig.webm' }] },
  [asset(2)]: { sources: [{ kind: 'vp9', url: 'https://copies.fixture.invalid/missing.vp9.webm', mimeType: 'video/webm' }, { kind: 'original', url: 'https://copies.fixture.invalid/a2.orig.webm' }] },
  [asset(3)]: { sources: [{ kind: 'webp', url: 'https://copies.fixture.invalid/a3.webp', mimeType: 'image/webp' }, { kind: 'original', url: 'https://copies.fixture.invalid/a3.png' }] },
  [asset(4)]: { sources: [{ kind: 'vp9', url: 'https://copies.fixture.invalid/missing-a.webm', mimeType: 'video/webm' }, { kind: 'original', url: 'https://copies.fixture.invalid/missing-b.webm' }] },
};
const browser = await chromium.launch({ args: ['--no-sandbox', '--autoplay-policy=no-user-gesture-required'] });
async function until(predicate, label) { for (let i = 0; i < 600; i++) { if (await predicate()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error(label); }
try {
  const runtime = await browser.newContext({ viewport: { width: 1280, height: 720 } });
  // A streaming PC with hardware video decode (headless Chromium has none, so the chooser would skip VP9 for the original).
  await runtime.addInitScript(() => {
    if (navigator.mediaCapabilities) navigator.mediaCapabilities.decodingInfo = async () => ({ supported: true, smooth: true, powerEfficient: true });
  });
  let socket; const revision = 1, ended = [], reports = [], frames = [], events = new Map();
  const send = (name, value) => socket.send(`42/overlay-studio/${publicId},${JSON.stringify([name, value])}`);
  await runtime.routeWebSocket('**/*', ws => {
    if (!ws.url().includes('/socket.io/')) return ws.close(); socket = ws;
    ws.send('0{"sid":"fixture","upgrades":[],"pingInterval":1000000000,"pingTimeout":1000000000}');
    ws.onMessage(message => {
      const m = String(message); frames.push(m);
      if (m.startsWith('40/overlay-studio/')) { ws.send(`40/overlay-studio/${publicId},{"sid":"fixture"}`); send('overlay-state', { revision, snapshot }); }
      else if (m.includes('"overlay-ended"')) ended.push(JSON.parse(m.slice(m.indexOf(',') + 1))[1]);
      else if (m.includes('"media-played"')) reports.push(JSON.parse(m.slice(m.indexOf(',') + 1))[1]);
    });
  });
  let lookups = 0, releaseEvent;
  await runtime.route('**/*', async route => {
    const url = new URL(route.request().url());
    if (url.origin === new URL(base).origin) return route.continue();
    if (url.hostname === 'copies.fixture.invalid') {
      if (url.pathname.includes('missing')) return route.fulfill({ status: 404, body: '' });
      if (url.pathname.endsWith('.webm')) return route.fulfill({ contentType: 'video/webm', body: webm });
      return route.fulfill({ contentType: url.pathname.endsWith('.webp') ? 'image/webp' : 'image/png', body: png });
    }
    if (url.origin !== api) return route.abort();
    const sources = url.pathname.match(/^\/media\/([0-9a-f]{24})\/sources$/);
    if (sources && sources[1] === asset(1)) {
      assert.equal(url.searchParams.get('k'), 'fixturesignature00000a');
      lookups++;
    }
    if (sources) return route.fulfill({ json: { data: { alpha: false, sources: files[sources[1]].sources } }, headers: { 'cache-control': 'private, no-store' } });
    if (url.pathname.includes('/events/') && releaseEvent) await releaseEvent.promise;
    if (url.pathname.includes('/events/')) return route.fulfill({ json: { data: events.get(url.pathname.split('/').at(-1)) } });
    if (url.pathname.startsWith('/overlay-studio/public/')) return route.fulfill({ json: { data: { revision, snapshot } } });
    return route.abort();
  });
  const source = await runtime.newPage(); source.on('pageerror', e => errors.push(e.message));
  await source.goto(base + '/overlays/' + publicId); await source.locator('.canvas').waitFor();

  async function show(id, assetId, type, { end = true, refused = false } = {}) {
    events.set(id, { id, kind: 'trigger', snapshot: structuredClone(snapshot), media: { type, url: `${api}/media/${assetId}?k=fixturesignature00000a`, title: id, volume: .5 } });
    if (refused) await source.evaluate(() => {
      const play = HTMLMediaElement.prototype.play;
      window.attempts = 0;
      HTMLMediaElement.prototype.play = function () {
        window.attempts++;
        if (window.attempts === 1) return Promise.reject(new DOMException('Gesture required', 'NotAllowedError'));
        HTMLMediaElement.prototype.play = play;
        return play.call(this);
      };
    });
    const early = assetId === asset(1);
    const before = lookups;
    if (early) releaseEvent = Promise.withResolvers();
    send('overlay-event', { id, kind: 'trigger', media: early ? events.get(id).media : undefined });
    if (early) {
      // Hold the authorized details back until the signed lookup starts. The media must wait for them.
      try {
        await until(() => lookups > before, 'copy lookup parallel to event details');
        assert.equal(await source.locator('[data-event="trigger"] video').count(), 0);
      } finally { releaseEvent.resolve(); releaseEvent = undefined; }
    }
    if (end && type === 'video') {
      const video = source.locator('[data-event="trigger"] video');
      if (refused) {
        const retry = source.locator('[data-event="trigger"] app-overlay-media button');
        await retry.waitFor({ timeout: 5000 });
        await video.evaluate(v => v.dispatchEvent(new Event('canplay')));
        assert.equal(await source.evaluate(() => window.attempts), 1, 'canplay must wait for the user gesture');
        await retry.press('Enter');
      }
      await until(async () => await video.count() === 1 && await video.evaluate(v => !v.paused && v.readyState >= 2 && v.currentTime > 0.2), `${id} plays`);
      await video.evaluate(v => v.dispatchEvent(new Event('ended')));
    }
    await until(() => ended.includes(id), `${id} completes`);
    await until(() => reports.some(r => r.eventId === id), `${id} reported`);
    return reports.find(r => r.eventId === id);
  }

  const vp9 = await show('vp9-event', asset(1), 'video');
  assert.deepEqual([vp9.assetId, vp9.kind, vp9.failed, vp9.stepDowns], [asset(1), 'vp9', false, 0], JSON.stringify(vp9));
  assert(Number.isFinite(vp9.startMs) && vp9.startMs >= 0 && vp9.startMs < 8000, `startMs ${vp9.startMs}`);
  assert(Number.isFinite(vp9.loadMs) && vp9.loadMs >= 0, `loadMs ${vp9.loadMs}`);
  assert(Number.isFinite(vp9.frames) && vp9.frames > 0, `frames ${vp9.frames}`);
  assert.equal(vp9.hw, true, 'the hardware decode answer reaches the report');
  assert.equal(typeof vp9.playId, 'string');
  console.log('PASS a VP9 copy that plays: kind vp9, no step-down, start/load times, frames shown');

  const repeat = await show('repeat-event', asset(1), 'video', { refused: true });
  assert.equal(repeat.kind, 'vp9');
  assert.equal(lookups, 2, 'one fresh signed copy lookup per event, including a repeat');

  const fallback = await show('fallback-event', asset(2), 'video');
  assert.deepEqual([fallback.kind, fallback.failed, fallback.stepDowns], ['original', false, 1], JSON.stringify(fallback));
  console.log('PASS a missing VP9 copy steps down: kind original, one copy switch');

  const picture = await show('picture-event', asset(3), 'image');
  assert.deepEqual([picture.kind, picture.failed, picture.frames], ['webp', false, null], JSON.stringify(picture));
  console.log('PASS a picture: kind webp, no frame counts');

  const broken = await show('broken-event', asset(4), 'video', { end: false });
  assert.deepEqual([broken.kind, broken.failed, broken.startMs], [null, true, null], JSON.stringify(broken));
  assert(broken.stepDowns >= 1, JSON.stringify(broken));
  console.log('PASS no copy plays: a failed report without a kind');

  // One report per showing, and nothing in any report (or anything else the page sent) names a media or storage URL.
  assert.equal(reports.length, 5, JSON.stringify(reports));
  for (const report of reports) assert(!/https?:|fixture\.invalid|\?k=|\.webm|\.png|\.webp/.test(JSON.stringify(report)), JSON.stringify(report));
  assert(!frames.some(m => m.includes('media-played') && m.includes('copies.fixture.invalid')));
  assert.deepEqual(errors, []);
  console.log('PASS one report per showing; no URL, signed link or file name in any report');
  await runtime.close();
} finally { await browser.close(); }
process.exit(0);
