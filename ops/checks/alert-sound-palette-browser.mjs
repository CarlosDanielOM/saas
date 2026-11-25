// "Add a source → Sound" in an alert design: the palette offers sounds (streamers said alerts could not have sound
// because Add a source listed only Text/Image/Video/Animation/Shape), opens the audio picker, and brings the new
// sound's settings into view (phone Edit tab, Test drawer closed, scrolled past many timeline rows, focused).
// Every API and socket is mocked; nothing reaches production.
import { openStudio } from '/root/saas/ops/checks/overlay-studio-ui-helpers.mjs';
import assert from 'node:assert/strict';
import { mkdir } from 'node:fs/promises';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || '/tmp/saas-cooldown-browser/node_modules/playwright/index.mjs');
const AXE = process.env.AXE_MODULE || '/tmp/saas-cooldown-browser/node_modules/axe-core/axe.min.js';
const base = process.env.SAAS_PREVIEW_URL; assert(base, 'SAAS_PREVIEW_URL required');
const shots = process.env.SAAS_SCREENSHOT_DIR;
const api = 'https://api.domdimabot.com';
const user = { id: '990191', login: 'fixture', display_name: 'Fixture' };
const app = { name: 'Fixture', email: 'fixture@example.invalid', language: 'en', plan_tier: 'pro', actived: true, chat_enabled: true, twitch_user_id: user.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
const layer = (id, kind, x, y, width, height, extra = {}) => ({ id, kind, x, y, width, height, visible: true, locked: false, ...extra });
// The follow layout has as many objects as the Dima default follow alert (13), so the sounds panel starts below the timeline rows.
function initialState(followSounds) {
  const objects = k => k === 'follow'
    ? Array.from({ length: 13 }, (_, i) => i % 3 ? layer(`${k}-art-${i}`, 'animation', 20 + i * 40, 30, 60, 60) : layer(`${k}-text-${i}`, 'text', 20 + i * 40, 120, 200, 60, { text: '$(user)', fontSize: 32 }))
    : [layer(k + '-text', 'text', 190, 65, 530, 90, { text: '$(user)', fontSize: 48 })];
  const design = { id: 'starter', name: 'Aurora alerts', revision: 2, width: 800, height: 240, events: Object.fromEntries(['follow', 'bits', 'sub', 'raid'].map(k => [k, { duration: 5, widgets: objects(k) }])) };
  if (followSounds) design.events.follow.sounds = followSounds;
  const widgets = [layer('tts-1', 'tts', 670, 60, 580, 160), layer('alert-1', 'alert', 640, 450, 640, 192, { designId: 'starter', events: ['sub', 'bits', 'follow', 'raid'] })];
  const main = { id: 'main', name: 'Gameplay', revision: 3, publicId: 'a'.repeat(48), width: 1920, height: 1080, waitFor: ['tts'], widgets };
  main.published = { width: 1920, height: 1080, widgets: structuredClone(widgets), waitFor: ['tts'], designs: [design] };
  return { schemaVersion: 1, revision: 4, scenes: [main], designs: [design] };
}
const wave = Buffer.alloc(44 + 16000 * 4); wave.write('RIFF'); wave.writeUInt32LE(wave.length - 8, 4); wave.write('WAVEfmt ', 8); wave.writeUInt32LE(16, 16); wave.writeUInt16LE(1, 20); wave.writeUInt16LE(1, 22); wave.writeUInt32LE(8000, 24); wave.writeUInt32LE(16000, 28); wave.writeUInt16LE(2, 32); wave.writeUInt16LE(16, 34); wave.write('data', 36); wave.writeUInt32LE(wave.length - 44, 40);
const browser = await chromium.launch({ args: ['--no-sandbox'] });
const errors = [];
async function until(predicate, label, tries = 200) { for (let i = 0; i < tries; i++) { if (await predicate()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + label); }
async function fixture({ width = 1280, height = 900, dark = false, touch = false, lang = 'en', state } = {}) {
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch });
  await context.addInitScript(({ user, app, dark, lang }) => {
    localStorage.setItem('dimasite.session.v1', JSON.stringify({ version: 2, token: 'fixture-only', createdAt: new Date().toISOString(), expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: user, appUser: app, permissions: {} }));
    localStorage.setItem('userLanguage', lang); localStorage.setItem('theme', dark ? 'dark' : 'light');
  }, { user, app: { ...app, language: lang }, dark, lang });
  await context.routeWebSocket('**/*', ws => ws.close());
  const assets = [{ id: '1'.repeat(24), name: 'Chime.wav', kind: 'audio', mime: 'audio/wav', duration: 4, bytes: wave.length, width: 0, height: 0 }, { id: '5'.repeat(24), name: 'Drum.wav', kind: 'audio', mime: 'audio/wav', duration: 4, bytes: wave.length, width: 0, height: 0 }, { id: '2'.repeat(24), name: 'Picture.png', kind: 'image', mime: 'image/png', bytes: 100, width: 10, height: 10 }];
  const ctx = { bodies: [], state: state ?? initialState() };
  await context.route('**/*', route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin === new URL(base).origin) return route.continue();
    if (url.origin !== api) return route.abort();
    let data = {}; const body = req.headers()['content-type']?.includes('application/json') ? req.postDataJSON() : undefined;
    if (url.pathname.startsWith('/asset-library/content/')) return route.fulfill({ status: 200, contentType: 'audio/wav', body: wave });
    if (url.pathname === `/asset-library/${user.id}`) data = { assets, usedBytes: wave.length, quotaBytes: 5000000000, maxFileBytes: 50000000, planTier: 'pro' };
    else if (url.pathname.startsWith('/asset-library/') && url.pathname.endsWith('/access')) data = { path: '/asset-library/content/' + url.pathname.split('/').at(-2) };
    else if (url.pathname === '/auth/session') data = { twitch: user, app: { ...app, language: lang } };
    else if (url.pathname.endsWith('/access') || url.pathname.startsWith('/auth/access/')) data = { allowed: true, role: 'owner', planTier: 'pro' };
    else if (url.pathname.endsWith('/preview')) data = body.texts.map(t => t.replaceAll('$(user)', body.user));
    else if (url.pathname.endsWith('/queue')) data = { state: { revision: 0, all: false, platforms: {} }, connected: 1, needsRefresh: 0, events: [] };
    else if (url.pathname.endsWith('/connections')) data = { checkedAt: Date.now(), pollingFailed: false, scenes: ctx.state.scenes.map(s => ({ id: s.id, published: !!s.published, revision: s.revision, width: 1920, height: 1080, receives: ['tts'], sources: [] })) };
    else if (url.pathname === `/overlay-studio/${user.id}`) {
      if (req.method() === 'PUT') { ctx.bodies.push(structuredClone(body)); const prev = ctx.state; const { writer: _w, build: _b, ...rest } = structuredClone(body); ctx.state = { ...rest, revision: prev.revision + 1, scenes: body.scenes.map(s => { const old = prev.scenes.find(p => p.id === s.id); return { ...s, publicId: old?.publicId || 'e'.repeat(48), revision: old?.revision ?? 0, published: old?.published }; }) }; }
      data = ctx.state;
    } else if (url.pathname.startsWith('/triggers/')) data = [];
    return route.fulfill({ json: { error: false, status: 200, data } });
  });
  const page = await context.newPage(); page.setDefaultTimeout(12000); page.on('pageerror', e => errors.push(e.message));
  await page.goto(base + '/fixture/modules/overlays'); await page.locator('app-overlay-editor .stage').waitFor();
  return { context, page, ctx };
}
async function axe(page, label) {
  await page.addScriptTag({ path: AXE });
  const violations = await page.evaluate(async () => (await window.axe.run(document.querySelector('app-overlay-editor'), { runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa'] } })).violations.map(v => ({ id: v.id, nodes: v.nodes.map(n => n.target) })));
  assert.deepEqual(violations, [], 'axe ' + label);
}
const overflow = page => page.evaluate(() => document.documentElement.scrollWidth > innerWidth);
/** The element really on screen at the centre of `locator` belongs to it (not covered, not scrolled out of its dock). */
const onScreen = locator => locator.evaluate(el => { const r = el.getBoundingClientRect(); if (r.height === 0 || r.bottom <= 0 || r.top >= innerHeight) return false; const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return !!hit && el.contains(hit); });
const shot = async (page, name) => { if (shots) { await mkdir(shots, { recursive: true }); await page.screenshot({ path: `${shots}/${name}.png` }); } };
try {
  for (const options of [{ width: 1280 }, { width: 1100, height: 760, test: true, dark: true }, { width: 390, height: 844, dark: true, touch: true }, { width: 320, height: 700, lang: 'es', touch: true }]) {
    const { context, page, ctx } = await fixture(options), es = options.lang === 'es', phone = options.width < 960, tag = `${options.width}-${options.dark ? 'dark' : 'light'}`;
    // Editing the overlay itself (no design open): no Sound source, an overlay has no alert to play it with.
    assert.equal(await page.locator('.palette-item[data-kind=sound]').count(), 0, 'no Sound source outside an alert design');
    await page.locator('.design-row__actions button').first().click();
    await page.locator('app-overlay-sounds').waitFor({ state: 'attached' });
    if (options.test) { await openStudio(page, 'test'); assert.equal(await page.locator('.studio__timeline').isVisible(), false, 'Test drawer hides the timeline (desktop)'); }
    await openStudio(page, 'add');
    const source = page.locator('.palette-item[data-kind=sound]');
    await source.waitFor();
    assert.equal(await source.locator('.palette-item__name').innerText(), es ? 'Sonido' : 'Sound');
    const hint = es ? 'Suena con la alerta · MP3, WAV u Ogg' : 'Plays with the alert · MP3, WAV or Ogg';
    if (phone) { assert.equal(await source.locator('.palette-item__hint').isVisible(), true, 'phone: hint shown'); assert.equal(await source.locator('.palette-item__hint').innerText(), hint); }
    else assert.equal(await source.getAttribute('title'), hint, 'desktop: hint as the tooltip (palette hints are hidden there)');
    if (options.dark) assert.equal(await source.locator('.palette-item__icon').evaluate(el => getComputedStyle(el).color), 'rgb(45, 212, 191)', 'dark: the Sound icon keeps its own tint');
    assert.deepEqual(await page.locator('.palette-item').evaluateAll(n => n.map(e => e.dataset.kind)).then(k => k.slice(-2)), ['shape', 'sound'], 'Sound is listed with the media sources');
    assert.equal(await source.getAttribute('draggable'), null, 'Sound is not dragged onto the canvas');
    if (options.touch) assert((await source.boundingBox()).height >= 44, 'finger-sized Sound source');
    await shot(page, `sound-source-${tag}`);
    await axe(page, 'add pane ' + tag); assert.equal(await overflow(page), false, 'no sideways scroll ' + tag);
    const dialog = page.locator('app-asset-library-dialog');
    // Cancelling the picker changes nothing: same tab on phones, Test drawer still open on desktop, focus back on Sound.
    await source.click(); await dialog.locator('.asset').first().waitFor(); await page.keyboard.press('Escape'); await dialog.waitFor({ state: 'detached' });
    if (phone) assert.equal(await page.locator('.studio').getAttribute('data-mobile-tab'), 'add', 'cancel keeps the Add tab');
    if (options.test) assert.equal(await page.locator('.tester').isVisible(), true, 'cancel keeps the Test drawer');
    await until(() => source.evaluate(el => document.activeElement === el), 'cancel returns focus to Sound');
    assert.equal(await page.locator('app-overlay-sounds .sound').count(), 0, 'cancel adds nothing');
    // Desktop at 1280: the timeline dock was scrolled to its end (sounds panel top out of view) before adding.
    if (options.width === 1280) await page.locator('.studio-timeline').evaluate(el => { el.scrollTop = el.scrollHeight; });
    await source.click();
    await dialog.locator('.asset').first().waitFor();
    assert.equal(await dialog.locator('.asset').count(), 2, 'the picker offers sounds only');
    await dialog.locator('.asset').filter({ hasText: 'Chime.wav' }).click(); await dialog.locator('.use').click(); await dialog.waitFor({ state: 'detached' });
    const rows = page.locator('app-overlay-sounds .sound');
    await until(() => rows.count().then(n => n === 1), 'sound added from Add a source');
    if (phone) assert.equal(await page.locator('.studio').getAttribute('data-mobile-tab'), 'edit', 'phone: Edit tab opens (where the sound settings are)');
    if (options.test) assert.equal(await page.locator('.tester').isVisible(), false, 'desktop: the Test drawer closes so the timeline shows');
    const row = rows.first();
    await row.locator('input[type=range]').waitFor();
    await until(() => row.locator('.sound__main').evaluate(el => document.activeElement === el), 'new sound row focused');
    await until(() => onScreen(row.locator('.sound__main')), 'new sound row scrolled into view');
    assert.equal(await row.locator('.sound__name').innerText(), 'Chime.wav');
    assert.equal(await page.locator('app-overlay-timeline [data-track^="$sound:"]').count(), 1, 'timeline row for the sound');
    // Smooth scrolling: the header shows up while the row is still moving, so wait for the volume control too.
    if (phone) await until(() => onScreen(row.locator('input[type=range]')), 'phone: the new sound\'s volume is between the pinned canvas and the save bar');
    await shot(page, `sound-added-${tag}`);
    await axe(page, 'after add ' + tag); assert.equal(await overflow(page), false, 'no sideways scroll after add ' + tag);
    if (options.width === 1280) {
      // Keys pressed on the focused sound row never act on the canvas (Delete used to delete the selected layer).
      const layers = await page.locator('.layers .layer-row').count();
      await page.keyboard.press('Delete'); await page.keyboard.press('Backspace'); await page.waitForTimeout(150);
      assert.equal(await page.locator('.layers .layer-row').count(), layers, 'Delete on a sound row keeps the canvas layers');
      assert.equal(await rows.count(), 1, 'and the sound');
      // Undo removes the focused row: focus moves to Redo, so keyboard redo still works.
      await page.keyboard.press('Control+z'); await until(() => rows.count().then(n => n === 0), 'undo the sound');
      await until(() => page.evaluate(() => document.activeElement?.closest('.history-toolbar') !== null && document.activeElement !== document.body), 'focus kept in the history toolbar');
      await page.keyboard.press('Control+y'); await until(() => rows.count().then(n => n === 1), 'keyboard redo after undo');
    }
    // The panel's own Add sound still works and lands next to it.
    await page.locator('app-overlay-sounds .sounds__add').click(); await dialog.locator('.asset').filter({ hasText: 'Drum.wav' }).click(); await dialog.locator('.use').click(); await dialog.waitFor({ state: 'detached' });
    await until(() => rows.count().then(n => n === 2), 'second sound from the panel');
    await page.locator('.save-button').click(); await until(() => ctx.bodies.length === 1, 'save');
    assert.deepEqual(ctx.bodies[0].designs[0].events.follow.sounds, [
      { id: 'sound-1', assetId: '1'.repeat(24), name: 'Chime.wav', volume: 1, delay: 0, fadeIn: 0, fadeOut: 0 },
      { id: 'sound-2', assetId: '5'.repeat(24), name: 'Drum.wav', volume: 1, delay: 0, fadeIn: 0, fadeOut: 0 }], 'saved sounds ' + tag);
    assert.equal(ctx.bodies[0].designs[0].events.sub.sounds, undefined, 'other events untouched');
    await context.close();
  }
  console.log('PASS Add a source → Sound: listed only in alert designs (after Shape, not draggable, 44px on touch), opens the sounds-only picker, adds the sound, reveals it (phone Edit tab with the volume between canvas and save bar, desktop Test drawer closed, scrolled past 13 timeline rows, focused), cancel changes nothing, a scrolled dock, Delete on the row keeps canvas layers, keyboard undo then redo, dark tint, saves; EN/ES, dark/light, 320/390/1100/1280, axe, no overflow');
  for (const options of [{ width: 390, height: 844, touch: true }, { width: 1280 }]) {
    const full = Array.from({ length: 10 }, (_, i) => ({ id: 's' + i, assetId: '1'.repeat(24), name: `Chime ${i}.wav`, volume: 1, delay: 0, fadeIn: 0, fadeOut: 0 }));
    const { context, page } = await fixture({ ...options, state: initialState(full) });
    await page.locator('.design-row__actions button').first().click(); await page.locator('app-overlay-sounds .sound').nth(9).waitFor({ state: 'attached' });
    await openStudio(page, 'add');
    const source = page.locator('.palette-item[data-kind=sound]');
    if (options.touch) assert.equal(await source.locator('.palette-item__hint').innerText(), 'Up to 10 sounds per alert. Remove one to add another.', 'phone: the hint says the limit');
    // Desktop hides palette hints, so the source stays usable and shows the list with its visible limit note.
    await source.click(); await page.waitForTimeout(300);
    assert.equal(await page.locator('app-asset-library-dialog').count(), 0, 'no picker when full');
    await until(() => onScreen(page.locator('app-overlay-sounds #sounds-full')), 'the limit note is on screen ' + options.width);
    assert.match(await page.locator('app-overlay-sounds #sounds-full').innerText(), /Up to 10 sounds per alert/);
    await until(() => page.locator('app-overlay-sounds .sound').nth(9).locator('.sound__main').evaluate(el => document.activeElement === el), 'focus on the last sound');
    await axe(page, 'full ' + options.width); await context.close();
  }
  console.log('PASS ten sounds: no picker; the Sound source shows the list and its visible "Up to 10 sounds" note (phone + desktop)');
  assert.deepEqual(errors, [], 'no page errors');
} finally { await browser.close(); }
