// Regression checks on the actual editor and OBS page. Count work, not wall-clock milliseconds.
import assert from 'node:assert/strict';
import { setTimeout as delay } from 'node:timers/promises';
import { CHANNEL_ID, open, reply, siteSession, withBrowser } from './lib/browser-kit.mjs';

const publicId = 'c'.repeat(48);
const layer = { x: 80, y: 30, width: 240, height: 80, visible: true, locked: false };
const text = { ...layer, id: 'label', kind: 'text', text: 'New follower $(user)', fontSize: 64, color: '#ffffff' };
const image = { ...layer, id: 'star', kind: 'image', assetId: 'b'.repeat(24), x: 420 };
const layout = { duration: .45, widgets: [text, image] };
const design = { id: 'starter', name: 'Welcome', revision: 1, width: 800, height: 240,
  events: Object.fromEntries(['follow', 'sub', 'bits', 'raid', 'streak', 'modiversary'].map(kind => [kind, layout])) };
const box = { ...layer, id: 'box', kind: 'alert', width: 800, height: 240, designId: design.id, events: ['follow'] };
const scene = { width: 1920, height: 1080, widgets: [box], waitFor: [] };
const snapshot = { ...scene, designs: [design] };
const state = { schemaVersion: 1, revision: 1, designs: [design], live: { main: true },
  scenes: [{ ...scene, name: 'Main', id: 'main', publicId, revision: 1, published: snapshot }] };
const storage = siteSession({ plan_tier: 'pro' });
const { twitchUser: twitch, appUser: app } = storage['dimasite.session.v1'];
function api({ path, body }) {
  if (path === '/auth/session') return { twitch, app };
  if (path.startsWith('/asset-library/') && path.endsWith('/access')) return { path: '/asset-library/content/' + image.assetId };
  if (path.includes('/assets/') || path.includes('/asset-library/content/')) {
    return reply(200, '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"><circle cx="16" cy="16" r="15"/></svg>', { contentType: 'image/svg+xml' });
  }
  if (path.includes('/access')) return { allowed: true, role: 'owner', planTier: 'pro' };
  if (path === '/overlay-studio/' + CHANNEL_ID) return state;
  if (path.endsWith('/preview')) return body.texts.map(t => t.replaceAll('$(user)', 'Luna'));
  if (path.endsWith('/connections')) return { checkedAt: Date.now(), pollingFailed: false, scenes: [] };
  if (path.endsWith('/queue')) return { state: { revision: 0, all: false, platforms: {} }, events: [], connected: 0, needsRefresh: 0 };
  if (path.includes('/events/')) return { id: path.split('/').at(-1), kind: 'follow', snapshot, layouts: { starter: layout } };
  if (path.startsWith('/overlay-studio/public/')) return { revision: 1, snapshot };
}

async function editor(browser) {
  const view = await open(browser, { api, storage, width: 1440, height: 960, path: '/test/modules/overlays' });
  const { page } = view;
  await page.locator('.design-row__actions button').first().click();
  const widget = page.locator('.widget--selection[data-kind="text"]');
  const label = page.locator('.stage app-overlay-layer span').filter({ hasText: 'New follower Luna' }).first();
  await label.waitFor();
  await page.evaluate(() => document.fonts.ready);
  await widget.scrollIntoViewIfNeeded();
  await delay(350); // Let the initial debounced preview complete.
  const posts = () => view.calls.filter(call => call.endsWith('/preview')).length;
  const initial = posts();
  assert.ok(initial > 0);
  const cdp = await view.context.newCDPSession(page);
  await cdp.send('Performance.enable');
  const moveListeners = async () => (await cdp.send('Runtime.evaluate', {
    expression: 'getEventListeners(window).pointermove?.length ?? 0', includeCommandLineAPI: true,
  })).result.value;
  assert.equal(await moveListeners(), 0, 'idle mouse movement should skip the editor');
  const layouts = async () => (await cdp.send('Performance.getMetrics')).metrics.find(m => m.name === 'LayoutCount').value;
  const before = await widget.boundingBox();
  // Count whole-document comparisons separately from serializing an undo entry or local recovery copy.
  await page.evaluate(() => {
    const stringify = JSON.stringify;
    window.draftComparisons = 0;
    JSON.stringify = function (value, ...args) {
      if (value?.scenes && value.designs && !value.schemaVersion) window.draftComparisons++;
      return stringify.call(this, value, ...args);
    };
  });
  const x = before.x + before.width / 2, y = before.y + before.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  const start = await layouts();
  await page.mouse.move(x + 75, y, { steps: 15 });
  await page.mouse.up();
  assert.equal(await moveListeners(), 0, 'drag listeners must be released on pointerup');
  await delay(400);
  const count = await layouts() - start;
  assert.ok((await widget.boundingBox()).x > before.x + 30, 'drag moved the layer');
  const comparisons = await page.evaluate(() => window.draftComparisons);
  console.log('15 text drag steps', { layouts: count, extraPreviewRequests: posts() - initial, comparisons });
  assert.ok(comparisons < 10, 'dragging must not serialize the entire document at every step');
  assert.equal(posts(), initial, 'moving a text layer does not change preview templates');
  assert.ok(count < 90, 'position changes must not repeat the font-size search on every step');
  await page.locator('.history-toolbar').getByRole('button', { name: 'Undo', exact: true }).click();
  await page.waitForFunction(x => Math.abs(document.querySelector('.widget--selection[data-kind="text"]').getBoundingClientRect().x - x) < 1, before.x);
  await label.waitFor();
  for (const reason of ['pointercancel', 'blur']) {
    await page.mouse.move(x, y);
    await page.mouse.down();
    assert.equal(await moveListeners(), 1, 'a new gesture installs exactly one move handler');
    await page.evaluate(type => window.dispatchEvent(type === 'blur' ? new Event(type) : new PointerEvent(type, { pointerId: 1 })), reason);
    assert.equal(await moveListeners(), 0, 'gesture cleanup on ' + reason);
    await page.mouse.up();
  }
  view.assertClean();
  await view.close();
}

async function runtime(browser) {
  const view = await open(browser, { width: 1920, height: 1080, api });
  const { page } = view;
  const ended = [], playback = [], issues = [];
  let send;
  await page.routeWebSocket('**/socket.io/**', socket => {
    const channel = '/overlay-studio/' + publicId;
    send = (name, data) => socket.send('42' + channel + ',' + JSON.stringify([name, data]));
    socket.onMessage(raw => {
      const msg = String(raw);
      if (msg.startsWith('40' + channel)) {
        socket.send('40' + channel + ',{"sid":"fixture"}');
        send('overlay-state', { revision: 1, snapshot, widgetStates: {}, serverTime: Date.now() });
      }
      if (msg.includes('overlay-ended')) ended.push(JSON.parse(msg.slice(msg.indexOf(',') + 1))[1]);
      if (msg.includes('overlay-playback')) playback.push(JSON.parse(msg.slice(msg.indexOf(',') + 1))[1]);
      if (msg.includes('overlay-health')) {
        const { issue } = JSON.parse(msg.slice(msg.indexOf(',') + 1))[1];
        if (issue) issues.push(issue);
      }
    });
    socket.send('0{"sid":"fixture","upgrades":[],"pingInterval":1000000,"pingTimeout":1000000}');
  });
  const cdp = await view.context.newCDPSession(page);
  const retained = async () => {
    await cdp.send('HeapProfiler.collectGarbage');
    await cdp.send('HeapProfiler.collectGarbage');
    return cdp.send('Memory.getDOMCounters');
  };
  await view.goto('/overlays/' + publicId);
  await page.locator('app-overlay-scene-renderer').waitFor({ state: 'attached' });
  const picture = page.locator('[data-event="follow"] img');
  async function play(id) {
    send('overlay-event', { id, kind: 'follow' });
    await picture.waitFor({ timeout: 5000 });
    assert.ok(await picture.evaluate(img => img.naturalWidth > 0), 'alert image decoded');
    await picture.waitFor({ state: 'detached', timeout: 5000 });
    for (let i = 0; i < 80 && !ended.includes(id); i++) await delay(25);
    assert.equal(ended.at(-1), id, 'OBS acknowledged the completed alert');
  }
  await play('warmup');
  const start = await retained();
  playback.length = 0;
  for (let i = 0; i < 8; i++) await play('alert-' + i);
  const end = await retained();
  const growth = end.nodes - start.nodes;
  console.log('8 finished image alerts', { nodeGrowthAfterGC: growth, documents: end.documents, playbackReports: playback.length });
  assert.ok(growth < 80, 'completed placements must not accumulate on the OBS page');
  assert.ok(end.documents <= start.documents, 'image cleanup must not retain documents');
  assert.deepEqual(issues, [], 'cleanup must not report spurious media errors');
  assert.equal(ended.length, 9);
  assert.equal(new Set(playback.flatMap(report => report.active)).size, 8, 'all active events were reported');
  assert.deepEqual(playback.at(-1), { active: [], queued: [] });
  assert.ok(playback.length <= 25, 'at most three playback reports per alert plus a possible heartbeat');
  playback.length = 0;
  send('overlay-state', { revision: 1, snapshot, widgetStates: {}, serverTime: Date.now() });
  for (let i = 0; i < 80 && !playback.length; i++) await delay(25);
  assert.deepEqual(playback[0], { active: [], queued: [] }, 'a new state still receives a fresh playback report');
  view.assertClean();
  await view.close();
}

await withBrowser(async browser => {
  await runtime(browser);
  await editor(browser);
});
