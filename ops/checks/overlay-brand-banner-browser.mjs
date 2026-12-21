// Logo banner in Overlay Studio and in OBS: adding it from the offer card and the palette, one per overlay and always on
// top, aspect-locked mouse/slider/keyboard/exact resizing that stops at the minimum and at the canvas edge, design and
// canvas changes, no hide/duplicate/rename controls, the status card (every reason in English and Spanish, running now,
// failed check), phone + desktop in dark + light with axe, and what the OBS page reports with `overlay-health`.
// Every API call and socket is answered here; nothing reaches production.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/overlay-brand-banner-browser.mjs
import assert from 'node:assert/strict';
import { axe, CHANNEL_ID, layouts, noOverflow, open, reply, shot, siteSession, withBrowser } from './lib/browser-kit.mjs';
import { openStudio } from '/root/saas/ops/checks/overlay-studio-ui-helpers.mjs';
import { publishedCopy, withLive } from '/root/saas/ops/checks/overlay-studio-live-fixture.mjs';

const REASONS = ['several-banners', 'scene-too-small', 'not-top', 'hidden', 'too-small', 'aspect', 'off-canvas', 'no-source', 'old-source', 'no-report', 'not-obs', 'source-hidden', 'updating', 'source-size', 'banner-hidden', 'stream-offline'];
const until = async (fn, label, tries = 200) => { let last; for (let i = 0; i < tries; i++) { try { last = await fn(); if (last) return last; } catch (error) { last = error; } await new Promise(r => setTimeout(r, 50)); } throw new Error(`Timed out: ${label} (last: ${last?.message ?? JSON.stringify(last)})`); };
const text = (id, name) => ({ id, kind: 'shape', configVersion: 1, name, x: 0, y: 0, width: 1920, height: 400, visible: true, locked: false, color: '#335577' });
const banner = (extra = {}) => ({ id: 'banner', kind: 'brand-banner', configVersion: 1, config: { design: '01' }, x: 1475, y: 40, width: 405, height: 113, visible: true, locked: false, ...extra });

/** A small Studio API: one overlay, saved and published like the real one, and a banner status the check sets. */
function studio(widgets, published = true) {
  const state = { schemaVersion: 1, revision: 1, designs: [], scenes: [{ id: 'main', name: 'My overlay', revision: 1, publicId: 'a'.repeat(48), width: 1920, height: 1080, waitFor: [], widgets }] };
  if (published) state.scenes[0].published = publishedCopy(state.scenes[0], state);
  const fake = { state, status: { verified: false, since: null, sceneId: null, design: null, reason: 'no-source', live: true, checkedAt: Date.now(), nextCheckMs: 9000 }, asked: 0, fail: false };
  fake.api = ({ method, path, body }) => {
    if (path === '/auth/session') return { twitch: { id: CHANNEL_ID, login: 'test', display_name: 'Test' }, app: siteSession({ language: fake.lang ?? 'en' })['dimasite.session.v1'].appUser };
    if (path.startsWith('/auth/access/') || path.endsWith('/access')) return { allowed: true, role: 'owner', planTier: 'premium' };
    if (path === `/overlay-studio/${CHANNEL_ID}/brand-banner`) { fake.asked++; return fake.fail ? reply(500, { error: true, message: 'down' }) : fake.status; }
    if (path === `/overlay-studio/${CHANNEL_ID}` && method === 'PUT') {
      for (const scene of state.scenes) { const next = body.scenes.find(s => s.id === scene.id); Object.assign(scene, { width: next.width, height: next.height, widgets: next.widgets }); }
      state.revision++; return withLive(structuredClone(state));
    }
    if (path === `/overlay-studio/${CHANNEL_ID}`) return withLive(structuredClone(state));
    if (path.endsWith('/publish')) { const scene = state.scenes[0]; scene.revision++; state.revision++; scene.published = publishedCopy(scene, state); return withLive(structuredClone(state)); }
    if (path.endsWith('/connections')) return { checkedAt: Date.now(), pollingFailed: false, scenes: [] };
    if (path.endsWith('/queue')) return { state: { revision: 0, all: false, platforms: {} }, connected: 0, events: [] };
    return undefined;
  };
  return fake;
}
async function openEditor(browser, fake, layout) {
  fake.lang = layout.lang;
  const view = await open(browser, { ...layout, storage: siteSession({ language: layout.lang ?? 'en' }), api: fake.api, path: '/test/modules/overlays' });
  await view.page.locator('.stage').waitFor();
  return view;
}
const box = page => page.locator('.widget[data-kind="brand-banner"]');
/** The banner layer as the editor holds it, read from the exact-position fields. */
const numbers = async page => (await page.locator('.number-grid input').evaluateAll(inputs => inputs.map(i => Number(i.value))));
const openExact = async page => { await openStudio(page, 'layer'); for (const selector of ['details.acc:has(.mover)', 'details.exact']) if (!(await page.locator(selector).evaluate(e => e.open))) await page.locator(`${selector} > summary`).click(); await page.locator('.number-grid').waitFor(); };
const card = page => page.locator('app-overlay-brand-banner-offer');
const status = page => card(page).locator('.offer__status');
const layerNames = page => page.locator('.layer-row .layer__name').allTextContents();
const same = (actual, expected, label) => assert.deepEqual(actual, expected, label);
/** The page renders a frame after each action, so give the expected value a moment before comparing. */
const becomes = async (read, expected, label) => { let last; for (let i = 0; i < 40; i++) { last = await read(); try { assert.deepEqual(last, expected); return; } catch { await new Promise(r => setTimeout(r, 50)); } } assert.deepEqual(last, expected, label); };
const place = page => numbers(page).then(n => n.slice(0, 2)), size = page => numbers(page).then(n => n.slice(2)), topLayers = (page, count) => layerNames(page).then(names => names.slice(0, count));

await withBrowser(async browser => {
  // ── Desktop, dark: everything the streamer can do ──
  {
    const fake = studio([text('sky', 'Sky'), text('grass', 'Grass')]), view = await openEditor(browser, fake, { width: 1440, height: 900, theme: 'dark', label: 'dark 1440px' }), { page } = view;
    await openStudio(page, 'overlay');
    assert.match(await card(page).locator('h3').textContent(), /Show our logo, get 10% off AI credits/);
    assert.equal(fake.asked, 0, 'without a banner nothing is asked');
    await shot(page, 'offer-dark-1440');
    await card(page).locator('[data-banner-add]').click();
    await box(page).waitFor();
    await until(() => box(page).evaluate(e => e === document.activeElement), 'the keyboard continues at the new banner');
    await becomes(() => layerNames(page), ['DomDimaBot banner', 'Grass', 'Sky'], 'the banner is the top layer');
    await openExact(page);
    await becomes(() => numbers(page), [1475, 40, 405, 113], 'smallest size in the top right corner');
    // The Studio draws the real banner page exactly where the layer is, above the layers under it.
    const frame = page.locator('app-overlay-scene-renderer .placement.brand iframe');
    await until(() => frame.getAttribute('data-loaded').then(v => v === 'true'), 'the banner page loaded');
    // Reduced motion (this kit's default): the canvas art stands still until asked, and can be paused again.
    const playing = async () => (await (await frame.elementHandle()).contentFrame()).evaluate(() => document.getAnimations().filter(a => a.playState === 'running').length);
    const motion = page.locator('[data-banner-motion]');
    await until(async () => (await playing()) === 0, 'still with reduced motion'); assert.equal((await motion.textContent()).trim(), 'Play the preview');
    await motion.click(); await until(async () => (await playing()) > 0, 'plays when asked'); assert.equal((await motion.textContent()).trim(), 'Pause the preview');
    await motion.click(); await until(async () => (await playing()) === 0, 'pauses');
    const [drawn, selected] = [await frame.boundingBox(), await box(page).boundingBox()];
    for (const side of ['x', 'y', 'width', 'height']) assert.ok(Math.abs(drawn[side] - selected[side]) < 2.5, `the art fills its layer (${side}: ${drawn[side]} vs ${selected[side]})`);
    assert.equal(await frame.getAttribute('sandbox'), 'allow-scripts');
    assert.equal(await page.locator('app-overlay-scene-renderer .placement.brand').evaluate(e => getComputedStyle(e).zIndex), '900');

    // One per overlay; new layers and drags go under it; nothing hides, copies, renames or restyles it.
    await openStudio(page, 'add'); await page.locator('.palette-item[data-kind="brand-banner"]').click();
    assert.equal(await box(page).count(), 1, 'adding it again selects the one that is there');
    await page.locator('.palette-item[data-kind="shape"]').click();
    await until(async () => (await layerNames(page)).length === 4, 'a new shape'); assert.equal((await layerNames(page))[0], 'DomDimaBot banner', 'a new layer goes under it');
    await openExact(page); await page.getByRole('button', { name: 'Bring forward', exact: true }).click(); assert.equal((await layerNames(page))[0], 'DomDimaBot banner');
    const row = page.locator('.layer-row').nth(3), first = page.locator('.layer-row').first(), from = await row.boundingBox(), to = await first.boundingBox();
    await page.mouse.move(from.x + 60, from.y + 10); await page.mouse.down(); await page.mouse.move(to.x + 60, to.y + 10, { steps: 12 }); await page.mouse.up();
    await becomes(() => topLayers(page, 2), ['DomDimaBot banner', 'Sky'], 'a drag to the top lands under the banner');
    const head = await first.boundingBox(); await page.mouse.move(head.x + 60, head.y + 10); await page.mouse.down(); await page.mouse.move(from.x + 60, from.y + 10, { steps: 6 }); await page.mouse.up();
    assert.equal((await layerNames(page))[0], 'DomDimaBot banner', 'the banner row does not move');
    assert.equal(await first.locator('.layer-row__grip').count(), 0); assert.equal(await first.getByRole('button', { name: /^Hide/ }).count(), 0, 'no hide button');
    await first.locator('.layer').click(); await openExact(page);
    const panel = page.locator('.studio-pane.properties');
    for (const name of ['Duplicate', 'Bring forward', 'Send backward']) assert.equal(await panel.getByRole('button', { name, exact: true }).count(), 0, name);
    assert.equal(await panel.getByText('Show on stream', { exact: true }).count(), 0); assert.equal(await panel.locator('app-overlay-appearance').count(), 0); assert.equal(await panel.getByText('Layer name', { exact: true }).count(), 0);

    // Corner drag: keeps the shape, stops at the minimum and at the canvas edge.
    const handle = page.locator('.widget[data-kind="brand-banner"] .resize-handle');
    const drag = async (dx, dy) => { await handle.waitFor(); const b = await handle.boundingBox(); await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2); await page.mouse.down(); await page.mouse.move(b.x + b.width / 2 + dx, b.y + b.height / 2 + dy, { steps: 8 }); await page.mouse.up(); };
    await drag(-200, -60); await becomes(() => numbers(page), [1475, 40, 405, 113], 'never below the minimum');
    await drag(300, 90); await becomes(() => numbers(page), [1475, 40, 445, 124], 'stops at the edge with its shape');
    await page.keyboard.press('Control+z'); await becomes(() => numbers(page), [1475, 40, 405, 113], 'one undo step');
    // Mouse move: always whole on the canvas.
    const b = await box(page).boundingBox(); await page.mouse.move(b.x + 30, b.y + 10); await page.mouse.down(); await page.mouse.move(b.x - 2000, b.y - 900, { steps: 8 }); await page.mouse.up();
    await becomes(() => place(page), [0, 0], 'stays inside');
    // Keyboard: arrows move it, arrows on the corner resize it.
    await box(page).focus(); await page.keyboard.press('ArrowRight'); await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowUp'); await page.keyboard.press('ArrowUp');
    await becomes(() => place(page), [10, 0]);
    await handle.focus(); await page.keyboard.press('ArrowRight'); await page.keyboard.press('ArrowDown'); await becomes(() => size(page), [425, 118]);
    for (let i = 0; i < 4; i++) await page.keyboard.press('ArrowLeft'); await becomes(() => size(page), [405, 113], 'the keyboard stops at the minimum too');
    // Size slider and exact numbers.
    const slider = page.locator('.banner-size input[type=range]');
    await slider.focus(); await page.keyboard.press('End'); await becomes(() => numbers(page), [0, 0, 1920, 533]); await page.keyboard.press('Home'); await becomes(() => size(page), [405, 113]);
    assert.match(await page.locator('.banner-size').textContent(), /405 × 113/);
    const width = page.locator('.number-grid input').nth(2), x = page.locator('.number-grid input').nth(0);
    await width.fill('720'); await width.press('Tab'); await becomes(() => size(page), [720, 200], 'the height follows the width');
    await width.fill('12'); await width.press('Tab'); await becomes(() => size(page), [405, 113]); assert.equal(await width.inputValue(), '405', 'the field shows what was kept');
    await x.fill('5000'); await x.press('Tab'); await becomes(() => place(page), [1515, 0]);
    assert.equal(await page.locator('.number-grid input').nth(3).getAttribute('readonly'), '');
    // Another design refits; a canvas typed digit by digit never loses the size.
    await page.locator('.design[data-design="06"] input').check(); await becomes(() => numbers(page), [1515, 0, 405, 405], 'a square design');
    await page.locator('.design[data-design="04"] input').check(); await becomes(() => size(page), [740, 93], 'and its own minimum');
    await page.locator('.design[data-design="01"] input').check(); await width.fill('800'); await width.press('Tab');
    await openStudio(page, 'overlay'); const canvas = page.locator('.studio-overlay .settings-body input').first();
    await canvas.click(); await canvas.fill(''); await canvas.pressSequentially('2560', { delay: 20 }); await page.locator('.studio-overlay .settings-body input').nth(1).focus();
    await first.locator('.layer').click(); await openExact(page); await becomes(() => size(page), [800, 222], 'kept while 25, 256 and 2560 went by');
    await openStudio(page, 'overlay'); await canvas.fill('3840'); await canvas.press('Tab'); await first.locator('.layer').click(); await openExact(page);
    await becomes(() => size(page), [810, 225], 'a bigger canvas raises the minimum');
    await openStudio(page, 'overlay'); await canvas.fill('1920'); await canvas.press('Tab');

    // Save sends the clean layer, last. Then the card follows publishing and the API's answers.
    await first.locator('.layer').click(); await until(() => status(page).getAttribute('data-reason').then(r => r === 'not-published'), 'unpublished changes come first');
    await page.getByRole('button', { name: 'Publish live', exact: true }).click(); await until(() => fake.state.scenes[0].published.widgets.some(w => w.kind === 'brand-banner'), 'published');
    const sent = view.writes.find(w => w.method === 'PUT').body.scenes[0].widgets.at(-1);
    same(sent, { id: sent.id, kind: 'brand-banner', configVersion: 1, config: { design: '01' }, x: sent.x, y: sent.y, width: 810, height: 225, visible: true, locked: false });
    const check = card(page).locator('[data-banner-check]');
    for (const reason of REASONS) {
      fake.status = { ...fake.status, reason }; await page.waitForTimeout(1050); await check.click();
      await until(() => status(page).getAttribute('data-reason').then(r => r === reason), reason);
      const said = await status(page).locator('p').textContent(); assert.ok(said.length > 20 && !/\{\{|overlayStudio|bannerReason/.test(said), `${reason}: ${said}`);
    }
    assert.equal(await status(page).getAttribute('data-tone'), 'ready', 'waiting for the stream is not a problem to fix');
    fake.status = { ...fake.status, verified: true, reason: null, since: Date.parse('2026-12-21T15:42:00Z'), sceneId: 'main', design: '01' }; await page.waitForTimeout(1050); await check.click();
    await until(() => status(page).getAttribute('data-tone').then(t => t === 'on'), 'running now'); assert.match(await status(page).textContent(), /10% off is on.*10% less since/s);
    await shot(page, 'verified-dark-1440');
    fake.fail = true; fake.status = { ...fake.status, verified: false }; await page.waitForTimeout(1050); await check.click(); await until(() => status(page).getAttribute('data-reason').then(r => r === 'failed'), 'a failed check never leaves "on" showing');
    fake.fail = false;
    // Undo past the banner: the offer comes back; Delete works like for any layer.
    await box(page).focus(); await page.keyboard.press('Delete'); await until(async () => (await box(page).count()) === 0, 'deleted'); await openStudio(page, 'overlay'); await card(page).locator('[data-banner-add]').waitFor();
    view.assertClean(); await view.close();
  }

  // ── Every layout: the banner's settings and the offer, with axe ──
  for (const layout of [...layouts(), { width: 320, height: 700, theme: 'dark', label: 'dark 320px' }]) {
    const fake = studio([text('sky', 'Sky'), banner()]); fake.status.reason = 'source-hidden';
    const view = await openEditor(browser, fake, layout), { page } = view, name = `${layout.theme}-${layout.width}`;
    await openStudio(page, 'layers'); await page.locator('.layer-row').first().locator('.layer').click(); await openExact(page);
    await until(() => status(page).getAttribute('data-reason').then(r => r === 'source-hidden'), 'status');
    await until(async () => (await page.locator('.design iframe[data-loaded="true"]').count()) === 8, 'eight thumbnails');
    await noOverflow(page, layout.label); await axe(page, { include: ['app-overlay-editor'], label: layout.label });
    await page.waitForTimeout(500); await shot(page, `banner-${name}`);
    await page.locator('.design[data-design="06"]').evaluate(e => e.scrollIntoView({ block: 'center' })); await page.waitForTimeout(400); await shot(page, `designs-${name}`);
    await page.locator('.banner-size').evaluate(e => e.scrollIntoView({ block: 'center' })); await shot(page, `size-${name}`);
    await openStudio(page, 'overlay'); await card(page).locator('summary').click(); assert.equal(await card(page).count(), 1, 'one card at a time');
    await axe(page, { include: ['app-overlay-brand-banner-offer'], label: layout.label + ' overlay tab' }); await shot(page, `overlay-tab-${name}`);
    await openStudio(page, 'add'); await page.locator('.palette-item[data-kind="brand-banner"]').scrollIntoViewIfNeeded(); await shot(page, `add-${name}`);
    view.assertClean(); await view.close();
  }

  // ── Spanish ──
  {
    const fake = studio([text('sky', 'Cielo'), banner()]), view = await openEditor(browser, fake, { width: 390, height: 844, theme: 'dark', lang: 'es', label: 'es 390px' }), { page } = view;
    await openStudio(page, 'layers'); await page.locator('.layer-row').first().locator('.layer').click();
    await until(async () => /Muestra nuestro logo y ahorra 10% en créditos de IA/.test(await card(page).locator('h3').textContent()), 'Spanish');
    for (const reason of REASONS) { fake.status = { ...fake.status, reason }; await page.waitForTimeout(1050); await card(page).locator('[data-banner-check]').click(); await until(() => status(page).getAttribute('data-reason').then(r => r === reason), reason); assert.doesNotMatch(await card(page).textContent(), /\{\{|overlayStudio|vosotros|vuestr|ordenador|móvil/i); }
    await shot(page, 'es-390'); view.assertClean(); await view.close();
  }

  // ── The OBS page: draws the same banner and reports it ──
  {
    const publicId = 'b'.repeat(48), snapshot = { width: 1920, height: 1080, widgets: [text('sky', 'Sky'), banner({ visible: true })], designs: [], waitFor: [] };
    const view = await open(browser, { width: 1920, height: 1080, theme: 'dark', touch: false, api: ({ path }) => path.startsWith('/overlay-studio/public/') ? { revision: 1, snapshot } : undefined }), { page } = view;
    const reports = []; let auth;
    await view.context.addInitScript(() => { if (window.top === window) window.obsstudio = {}; });
    await view.context.routeWebSocket(/.*/, ws => {
      if (!ws.url().includes('/socket.io/')) return ws.close();
      ws.send('0{"sid":"fixture","upgrades":[],"pingInterval":1000000000,"pingTimeout":1000000000}');
      ws.onMessage(message => {
        const m = String(message);
        if (m.startsWith('40/overlay-studio/')) { auth = JSON.parse(m.slice(m.indexOf(',') + 1)); ws.send(`40/overlay-studio/${publicId},{"sid":"fixture"}`); ws.send(`42/overlay-studio/${publicId},${JSON.stringify(['overlay-state', { revision: 1, snapshot }])}`); }
        if (m.includes('"overlay-health"')) reports.push(JSON.parse(m.slice(m.indexOf(',') + 1))[1]);
      });
    });
    await view.goto(`/overlays/${publicId}`);
    const latest = async (test, label) => until(() => { const r = reports.at(-1)?.bannerState; return r && test(r) && r; }, `${label}: ${JSON.stringify(reports.at(-1))}`);
    const ready = await latest(r => r.loaded, 'loaded');
    assert.equal(auth.protocol, 3, 'the page says protocol 3');
    const art = await (await page.locator('.placement.brand iframe').elementHandle()).contentFrame();
    assert.ok(await art.evaluate(() => document.getAnimations().some(a => a.playState === 'running')), 'OBS always plays the banner, whatever the reduced motion setting');
    same({ ...ready, box: undefined }, { layerId: 'banner', obs: true, active: null, shown: null, visible: true, viewport: { width: 1920, height: 1080 }, box: undefined, loaded: true, hiddenBy: null });
    same(ready.box, { x: 1475, y: 40, width: 405, height: 113 }); assert.equal(reports.at(-1).revision, 1);
    const fire = (type, detail) => page.evaluate(([type, detail]) => window.dispatchEvent(new CustomEvent(type, { detail })), [type, detail]);
    await fire('obsSourceActiveChanged', { active: true }); await fire('obsSourceVisibleChanged', { visible: true }); await latest(r => r.active === true && r.shown === true, 'on air');
    await fire('obsSourceActiveChanged', { active: false }); await latest(r => r.active === false, 'off air'); await fire('obsSourceActiveChanged', { active: true });
    // Custom CSS from the OBS source: each trick is named.
    for (const [css, hiddenBy] of [['app-overlay-brand-banner{opacity:.01}', 'opacity'], ['.placement.brand{display:none!important}', 'display'], ['iframe{visibility:hidden!important}', 'visibility'], ['.canvas{transform:scale(.01)!important}', 'transform'], ['body{filter:blur(40px)}', 'filter'],
      ['.placement.brand{clip-path:inset(50%)}', 'clip-path'], ['.placement.brand{transform:translateX(3000px)}', 'transform'], ['.placement.brand{mix-blend-mode:multiply}', 'blend'], ['.placement.brand{-webkit-mask-image:linear-gradient(transparent,transparent)}', 'mask'],
      ['.canvas{width:1px!important;height:1px!important}', 'clip-path'], ['app-overlay-runtime{height:1px!important}', 'clip-path'], ['.placement.brand{clip:rect(0,0,0,0)}', 'clip-path']]) {
      const style = await page.addStyleTag({ content: css }); await fire('obsSourceVisibleChanged', { visible: true }); await latest(r => r.hiddenBy === hiddenBy, css);
      await style.evaluate(e => e.remove()); await fire('obsSourceVisibleChanged', { visible: true }); await latest(r => r.hiddenBy === null, 'back');
    }
    const squashed = await page.addStyleTag({ content: '.placement.brand{height:1px!important}' }); await fire('obsSourceVisibleChanged', { visible: true }); await latest(r => r.box.height <= 1, 'squashed: the API refuses its height');
    await squashed.evaluate(e => e.remove()); await fire('obsSourceVisibleChanged', { visible: true }); await latest(r => r.box.height === 113, 'back');
    // A smaller source says so: the API refuses it.
    await page.setViewportSize({ width: 1280, height: 720 }); const small = await latest(r => r.viewport.width === 1280 && Math.round(r.box.width) === 270, 'smaller source'); assert.equal(small.hiddenBy, null);
    await page.setViewportSize({ width: 1920, height: 1080 }); await latest(r => r.box.width === 405, 'full size'); await shot(page, 'obs-page');
    view.assertClean(); await view.close();
  }
  console.log('Logo banner: editor rules, status card, layouts, Spanish and the OBS report passed.');
});
