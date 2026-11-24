/**
 * Overlay Studio: managing custom widgets and alert designs, and new designs from the Dima default alerts.
 * Every API is mocked in the browser; nothing reaches production (other origins are aborted, websockets closed).
 * Covers:
 *  1. Custom widgets: no bare trash can; a "Manage {name}" (⋯) button opens a panel that says where the widget is used.
 *     A widget on this overlay offers "Remove from this overlay" (layers only, Undo works) and keeps "Delete from my
 *     account" off while any overlay (draft or published version) has it. An unused widget asks twice (Cancel focused,
 *     Cancel returns), then sends DELETE; the row goes, a notice says it left the account. A server refusal shows its
 *     message and keeps the row. Escape closes the panel and returns focus to ⋯.
 *     Delete/Backspace in the panel never delete the selected layer. After an account delete, Undo can't bring the
 *     widget's layers back. Live-only use (published version) gets its own wording.
 *  2. Alert designs: ⋯ on each row; a design used by an overlay draft can't be deleted (says where); one only the
 *     published version uses says OBS keeps it until the next publish. Delete asks twice; the question goes away when
 *     the design becomes used (Use). Deleting is a draft edit: nothing saves until Save, Undo brings it back. With one
 *     design left delete stays off; at 50 designs New design is off with a note.
 *  3. "New design" starts from the Dima default alerts: library badge + sound, Title/Name texts, the "Gifted subs" sub
 *     variant, 800×240; it opens on its first text; saving sends library ids. In Spanish the texts are Spanish.
 *  4. Phone (390 light, touch) and 320: ⋯ buttons are at least 44 px, panels fit, no sideways scroll; 960 px desktop
 *     (240 px rail) with 80-character unbroken names: panels don't overflow. axe (wcag2a/2aa/21aa) on
 *     app-overlay-editor with a panel open, desktop dark and phone light.
 * The PUT mock refuses what the API refuses (missing design, deleted widget, more than 50 designs).
 * SHOTS=<dir> saves screenshots.
 */
import assert from 'node:assert/strict';
import { mkdir } from 'node:fs/promises';
import { openStudio, switchStudioScene } from '/root/saas/ops/checks/overlay-studio-ui-helpers.mjs';
const tools = process.env.SAAS_BROWSER_TOOLS || '/tmp/saas-cooldown-browser';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || `${tools}/node_modules/playwright/index.mjs`);
const axePath = process.env.AXE_PATH || `${tools}/node_modules/axe-core/axe.min.js`;
const base = process.env.SAAS_PREVIEW_URL; assert(base, 'SAAS_PREVIEW_URL is required');
const shots = process.env.SHOTS || '';
const api = 'https://api.domdimabot.com';
const user = { id: '990778', login: 'manage_owner', display_name: 'Manage_Owner' };
const app = { name: 'Manage_Owner', email: 'manage@example.invalid', language: 'en', plan_tier: 'free', actived: true, chat_enabled: true,
  twitch_user_id: user.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
const SAKURA = 'a'.repeat(24), TICKER = 'b'.repeat(24), STALE = 'c'.repeat(24), CLOCK = 'd'.repeat(24);

const layer = (id, kind, x, y, width, height, extra = {}) => ({ id, kind, x, y, width, height, visible: true, locked: false, ...extra });
const manifest = name => ({ engine: 'dima', api: 1, uses: [], name });
const widgetView = (id, name) => ({ id, name, engine: 'dima', revision: 1, fields: [], data: {}, externalMedia: [], manifest: manifest(name), media: {}, files: {}, createdAt: '', updatedAt: '', usedIn: [] });
const LONG = 'Supercalifragilisticexpialidocious'.repeat(3).slice(0, 80); // 80 characters, no spaces
function overlayState({ single = false, full = false, long = false } = {}) {
  const lay = k => ({ duration: 5, widgets: [layer(k + '-art', 'animation', 50, 50, 120, 120), layer(k + '-text', 'text', 190, 65, 530, 90, { text: '$(user)', fontSize: 48 })] });
  const names = { starter: 'Aurora alerts', neon: 'Neon minimal', retro: 'Retro pixels' };
  const design = id => ({ id, name: long ? LONG : names[id] ?? `Design ${id}`, revision: 2, width: 800, height: 240, events: Object.fromEntries(['follow', 'bits', 'sub', 'raid'].map(k => [k, lay(k)])) });
  if (single || full) {
    const widgets = [layer('text-1', 'text', 80, 60, 420, 80, { text: 'Hello', fontSize: 40 })];
    const designs = full ? Array.from({ length: 50 }, (_, i) => design(`d${i + 1}`)) : [design('neon')];
    return { schemaVersion: 1, revision: 1, designs, scenes: [{ id: 'main', name: 'Gameplay', revision: 0, publicId: 'a'.repeat(48), width: 1920, height: 1080, waitFor: [], widgets }] };
  }
  const widgets = [layer('text-1', 'text', 80, 60, 420, 80, { text: 'Hello', fontSize: 40 }), layer('alert-1', 'alert', 640, 450, 640, 192, { designId: 'starter', events: ['sub', 'bits', 'follow', 'raid'] }),
    layer('custom-1', 'custom', 1300, 60, 500, 600, { name: 'Sakura Chat', config: { widgetId: SAKURA } })];
  // OBS still plays the published version: its alert box was on "Retro pixels" before the draft switched to Aurora.
  const publishedWidgets = structuredClone(widgets).map(w => w.id === 'alert-1' ? { ...w, designId: 'retro' } : w);
  const main = { id: 'main', name: long ? LONG : 'Gameplay', revision: 1, publicId: 'a'.repeat(48), width: 1920, height: 1080, waitFor: [], widgets,
    published: { width: 1920, height: 1080, widgets: publishedWidgets, waitFor: [], designs: [design('retro')] } };
  // Saved draft only (never published): the Clock widget.
  const second = { id: 'chat', name: 'Just chatting', revision: 0, publicId: 'b'.repeat(48), width: 1920, height: 1080, waitFor: [], widgets: [layer('text-2', 'text', 80, 60, 420, 80, { text: 'Chatting', fontSize: 40 }),
    layer('custom-2', 'custom', 1300, 60, 400, 200, { name: 'Clock', config: { widgetId: CLOCK } })] };
  return { schemaVersion: 1, revision: 4, scenes: [main, second], designs: [design('starter'), design('neon'), design('retro')] };
}

const errors = [];
const browser = await chromium.launch({ args: ['--no-sandbox'], executablePath: process.env.SAAS_CHROMIUM_PATH || undefined });
const until = async (fn, label, ms = 6000) => {
  const end = Date.now() + ms; let last;
  while (Date.now() < end) { try { last = await fn(); if (last) return last; } catch (e) { last = e.message; } await new Promise(r => setTimeout(r, 60)); }
  assert.fail(`timed out: ${label} (${last})`);
};
const settle = async (page, ms = 150) => { await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))); await page.waitForTimeout(ms); };
const shot = async (page, name, locator) => { if (!shots) return; await mkdir(shots, { recursive: true }); await (locator ?? page).screenshot({ path: `${shots}/studio-manage-${name}.png` }); };
async function axe(page, label) {
  await page.addScriptTag({ path: axePath });
  const result = await page.evaluate(() => window.axe.run(document.querySelector('app-overlay-editor'), { runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21aa'] } }));
  assert.deepEqual(result.violations.map(v => ({ id: v.id, nodes: v.nodes.map(n => n.target) })), [], `axe ${label}`);
}
/** Edit, Use and ⋯ of every design row stay inside the row and never overlap. */
async function designButtonsFit(page, label) {
  const bad = await page.evaluate(() => [...document.querySelectorAll('.design-row')].flatMap(row => {
    const r = row.getBoundingClientRect(), boxes = [...row.querySelectorAll('.design-row__actions button, .design-row > [data-manage-toggle]')].map(b => b.getBoundingClientRect());
    const out = boxes.filter(b => b.left < r.left - 1 || b.right > r.right + 1);
    const overlap = boxes.some((a, i) => boxes.some((b, j) => i < j && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1));
    const spill = [...row.querySelectorAll('.design-row__actions button')].filter(b => b.scrollWidth > b.clientWidth + 1);
    return out.length || overlap || spill.length ? [row.querySelector('strong')?.textContent] : [];
  }));
  assert.deepEqual(bad, [], `${label}: design row buttons fit`);
}
async function noOverflow(page, label) {
  const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  assert(wide <= 1, `${label}: page scrolls sideways by ${wide}px`);
}

async function open({ theme = 'dark', width = 1280, height = 820, touch = width < 640, language = 'en', single = false, full = false, long = false } = {}) {
  const ctx = { overlay: overlayState({ single, full, long }), puts: [], refused: [], deletes: [],
    widgets: single || full ? [widgetView(TICKER, 'Old ticker')] : [widgetView(SAKURA, 'Sakura Chat'), widgetView(TICKER, 'Old ticker'), widgetView(STALE, 'Stale widget'), widgetView(CLOCK, 'Clock')] };
  const context = await browser.newContext({ viewport: { width, height }, reducedMotion: 'reduce', hasTouch: touch });
  await context.addInitScript(({ user, app, theme, language }) => {
    if (window.top !== window) return; // widget frames are sandboxed (no storage)
    localStorage.setItem('theme', theme); localStorage.setItem('userLanguage', language); sessionStorage.clear();
    localStorage.setItem('dimasite.session.v1', JSON.stringify({ version: 2, token: 'fixture-only', createdAt: new Date().toISOString(),
      expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: user, appUser: { ...app, language }, permissions: {} }));
  }, { user, app, theme, language });
  await context.routeWebSocket(/./, ws => ws.close());
  await context.route('**/*', async route => {
    const request = route.request(), url = new URL(request.url()), method = request.method(), p = url.pathname;
    if (url.origin === new URL(base).origin) return route.continue();
    if (url.origin !== api) return route.abort();
    const ok = (data, status = 200) => route.fulfill({ status, json: { error: false, status, message: 'OK', data } });
    const body = ['POST', 'PATCH', 'PUT'].includes(method) && request.postData() ? request.postDataJSON() : undefined;
    const studio = `/overlay-studio/${user.id}`;
    if (p === '/auth/session') return ok({ twitch: user, app: { ...app, language } });
    if (p.startsWith('/auth/access/') || p.endsWith('/access')) return ok({ allowed: true, role: 'owner', planTier: 'free' });
    if (p === '/site/events') return ok([]);
    if (p.startsWith(`/bits-rules/${user.id}`)) return ok({ revision: 0, rules: [], maxRules: 50, canManage: true, looks: {}, chat: { subscribed: true, enabled: true, defaultMessage: '' } });
    if (p === studio) {
      if (method === 'PUT') {
        // What the API refuses (validateState, checkCustomLayers).
        const layers = body.scenes.flatMap(s => s.widgets), refuse = (message, status = 400, code) => { ctx.refused.push(message); return route.fulfill({ status, json: { error: true, status, code, message } }); };
        if (body.designs.length > 50) return refuse('Too many or invalid items');
        if (!body.designs.length) return refuse('Keep at least one overlay and alert design');
        if (layers.some(w => w.kind === 'alert' && !body.designs.some(d => d.id === w.designId))) return refuse('Alert design is missing');
        if (layers.some(w => w.kind === 'custom' && !ctx.widgets.some(x => x.id === w.config?.widgetId))) return refuse('A custom widget in this overlay was deleted. Remove its layer and save again.', 404, 'missing_widget');
        ctx.puts.push(structuredClone(body)); ctx.overlay = { ...ctx.overlay, scenes: body.scenes, designs: body.designs, revision: ctx.overlay.revision + 1 };
      }
      return ok(ctx.overlay);
    }
    if (p === `${studio}/custom-widgets`) return ok({ enabled: true, planTier: 'free', limit: 5, used: ctx.widgets.length, widgets: ctx.widgets });
    const one = /\/custom-widgets\/([a-f0-9]{24})$/.exec(p);
    if (one && method === 'DELETE') {
      ctx.deletes.push(one[1]);
      if (one[1] === STALE) return route.fulfill({ status: 409, json: { error: true, status: 409, code: 'in_use', message: 'Remove this widget from "Old stream" and publish first.' } });
      ctx.widgets = ctx.widgets.filter(w => w.id !== one[1]); return ok({ deleted: true });
    }
    const bundle = /\/custom-widgets\/([a-f0-9]{24})\/bundle$/.exec(p);
    if (bundle) return ok({ widgetId: bundle[1], revision: 1, engine: 'dima', manifest: manifest('Fixture'), html: '<div>Fixture widget</div>', css: '', js: '', fields: [], data: {}, media: {}, channel: { id: user.id, login: user.login, name: user.display_name } });
    if (p.endsWith('/queue')) return ok({ state: { revision: 0, all: false, platforms: {} }, connected: 1, needsRefresh: 0, events: [] });
    if (p.endsWith('/connections')) return ok({ checkedAt: Date.now(), pollingFailed: false, scenes: [] });
    if (p.endsWith('/twitch-events')) return ok({ poll: { ready: true }, prediction: { ready: true } });
    if (p.endsWith('/preview')) return ok((body?.texts ?? []).map(t => t.replaceAll('$(user)', body.user ?? 'Luna')));
    if (p.startsWith(`/asset-library/${user.id}`)) return ok({ assets: [], usedBytes: 0, quotaBytes: 1e9, maxFileBytes: 5e7, planTier: 'free' });
    if (p.startsWith('/triggers')) return ok([]);
    return ok({});
  });
  const page = await context.newPage(); page.setDefaultTimeout(12000);
  page.on('pageerror', e => errors.push(`${width}: ${e.message}`));
  page.on('console', msg => { if (msg.type() === 'error' && /TypeError|NG0/.test(msg.text())) errors.push(`${width}: ${msg.text()}`); });
  await page.goto(`${base}/${user.login}/modules/overlays`);
  await page.locator('app-overlay-editor .stage').waitFor();
  await page.locator('[data-custom-widgets]').waitFor({ state: 'attached' });
  await settle(page, 250);
  return { context, page, ctx };
}

const customRow = (page, id) => page.locator(`[data-custom-id="${id}"]`);
const designRow = (page, id) => page.locator(`.design-row[data-design-id="${id}"]`);
const noticeText = page => page.locator('app-overlay-editor .lf-toast').textContent();

// 1 + 2 + 3: desktop, dark.
{
  const { context, page, ctx } = await open();
  await openStudio(page, 'add');
  assert.equal(await page.locator('.custom-row__delete, [data-custom-widgets] button[aria-label^="Delete"]').count(), 0, 'no bare trash can on custom widgets');
  const sakura = customRow(page, SAKURA), toggle = sakura.locator('[data-manage-toggle]');
  assert.equal(await toggle.getAttribute('aria-label'), 'Manage Sakura Chat');
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
  await toggle.click();
  const panel = sakura.locator('.manage');
  await panel.waitFor();
  assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
  assert.match(await panel.textContent(), /Used in Gameplay\./);
  const deleteBtn = panel.getByRole('button', { name: 'Delete from my account', exact: true });
  assert.equal(await deleteBtn.isDisabled(), true, 'a widget on an overlay cannot be deleted from the account');
  assert.match(await panel.textContent(), /remove its layers from every overlay, then publish them\./);
  await shot(page, 'custom-in-use-dark-1280', page.locator('.studio-add'));
  await axe(page, 'desktop dark, custom widget panel open');

  // Remove from this overlay: layers only, the account keeps it; the published version still blocks the delete.
  await panel.getByRole('button', { name: 'Remove from this overlay', exact: true }).click();
  await until(async () => (await page.locator('.layer-row[data-layer-id="custom-1"]').count()) === 0, 'custom layer removed from this overlay');
  assert.match(await noticeText(page), /Removed from this overlay\. Save and publish to update OBS\./);
  assert.equal(ctx.deletes.length, 0, 'removing from the overlay never deletes from the account');
  assert.match(await panel.textContent(), /Still in the saved or live version of Gameplay until you publish\./);
  assert.match(await panel.textContent(), /Publish Gameplay first, then delete it from your account\./);
  assert.equal(await panel.getByRole('button', { name: 'Remove from this overlay', exact: true }).count(), 0);
  assert.equal(await deleteBtn.isDisabled(), true);
  await until(() => page.evaluate(id => document.activeElement?.getAttribute('aria-controls') === `custom-manage-${id}`, SAKURA), 'focus stays on ⋯ after the button went away');
  await page.locator('.tb[aria-label="Undo"]').click();
  await until(async () => (await page.locator('.layer-row[data-layer-id="custom-1"]').count()) === 1, 'Undo brings the layer back');
  console.log('PASS custom widget on an overlay: Manage panel says where; Remove from this overlay (Undo works); account delete stays off, live-only wording.');

  // An unused widget: add it, take it off again, then delete it from the account. The question asks twice (Cancel
  // focused; Backspace there never deletes the selected layer; Escape closes and focuses ⋯).
  const ticker = customRow(page, TICKER);
  await ticker.locator('.palette-item').click();
  await until(async () => (await page.locator('.layers__list .layer__name', { hasText: 'Old ticker' }).count()) === 1, 'Old ticker added');
  await openStudio(page, 'add');
  await ticker.locator('[data-manage-toggle]').click();
  const tickerPanel = ticker.locator('.manage');
  await tickerPanel.getByRole('button', { name: 'Remove from this overlay', exact: true }).click();
  await until(async () => (await page.locator('.layers__list .layer__name', { hasText: 'Old ticker' }).count()) === 0, 'Old ticker removed again');
  assert.match(await tickerPanel.textContent(), /Not in any overlay\./);
  assert.match(await tickerPanel.textContent(), /Deletes the widget and its code from your account, not just from an overlay\./);
  await page.locator('.layer-row[data-layer-id="text-1"] .layer').click();
  await tickerPanel.getByRole('button', { name: 'Delete from my account', exact: true }).click();
  await tickerPanel.locator('.manage__ask').waitFor();
  assert.equal(await tickerPanel.locator('.manage__ask').textContent(), "Delete Old ticker from your account? Its code and files are deleted for good. This can't be undone.");
  await until(() => page.evaluate(() => document.activeElement?.hasAttribute('data-manage-cancel')), 'Cancel is focused');
  const layerCount = await page.locator('.layer-row').count();
  await page.keyboard.press('Backspace'); await page.keyboard.press('Delete'); await settle(page);
  assert.equal(await page.locator('.layer-row').count(), layerCount, 'Delete/Backspace in the panel never delete the selected layer');
  assert.equal(ctx.deletes.length, 0, 'the first tap never deletes');
  await shot(page, 'custom-ask-dark-1280', page.locator('.studio-add'));
  await page.keyboard.press('Escape');
  await until(async () => (await ticker.locator('.manage').count()) === 0, 'Escape from Cancel closes the panel');
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute('aria-controls')), `custom-manage-${TICKER}`, 'focus back on ⋯');
  // Keyboard only: Enter on Delete asks, Enter on Cancel goes back; one press never also presses the next button.
  await page.keyboard.press('Enter'); // ⋯ (focused) opens the panel
  await tickerPanel.waitFor();
  await tickerPanel.getByRole('button', { name: 'Delete from my account', exact: true }).focus();
  await page.keyboard.press('Enter');
  await until(() => page.evaluate(() => document.activeElement?.hasAttribute('data-manage-cancel')), 'Enter on Delete: Cancel focused');
  await settle(page, 450);
  assert.equal(await tickerPanel.locator('.manage__ask').count(), 1, 'the question stays after Enter');
  assert.equal(await page.evaluate(() => document.activeElement?.hasAttribute('data-manage-cancel')), true);
  await page.keyboard.press('Enter'); // Cancel
  await until(async () => (await tickerPanel.locator('.manage__ask').count()) === 0, 'Cancel goes back');
  await until(() => page.evaluate(() => document.activeElement?.hasAttribute('data-manage-delete')), 'focus back on Delete');
  await settle(page, 450);
  assert.equal(await tickerPanel.locator('.manage__ask').count(), 0, 'Cancel never bounces back to the question');
  await tickerPanel.getByRole('button', { name: 'Delete from my account', exact: true }).click();
  await tickerPanel.getByRole('button', { name: 'Delete for good', exact: true }).click();
  await until(async () => (await customRow(page, TICKER).count()) === 0, 'deleted widget leaves the list');
  assert.deepEqual(ctx.deletes, [TICKER]);
  assert.match(await noticeText(page), /Widget deleted from your account\./);
  await until(() => page.evaluate(() => document.activeElement?.hasAttribute('data-custom-import')), 'focus moves to Import widget');
  // Undo past the add: the deleted widget's layer never comes back (it could not be saved any more).
  for (let i = 0; i < 3; i++) if (await page.locator('.tb[aria-label="Undo"]').isEnabled()) { await page.locator('.tb[aria-label="Undo"]').click(); await settle(page, 60); }
  assert.equal(await page.locator('.layers__list .layer__name', { hasText: 'Old ticker' }).count(), 0, 'Undo never restores a deleted widget');

  // Saved draft only: taking it off this overlay's draft still leaves the saved version, which the server checks.
  await switchStudioScene(page, 'chat');
  await openStudio(page, 'add');
  const clock = customRow(page, CLOCK);
  await clock.locator('[data-manage-toggle]').click();
  assert.match(await clock.locator('.manage').textContent(), /Used in Just chatting\./);
  await clock.getByRole('button', { name: 'Remove from this overlay', exact: true }).click();
  await until(async () => /Still in the saved or live version of Just chatting until you publish\./.test(await clock.locator('.manage').textContent()), 'saved version still counts');
  assert.equal(await clock.getByRole('button', { name: 'Delete from my account', exact: true }).isDisabled(), true);
  assert.match(await clock.locator('.manage').textContent(), /Publish Just chatting first, then delete it from your account\./);
  await page.locator('.tb[aria-label="Undo"]').click();
  await until(async () => (await page.locator('.layer-row[data-layer-id="custom-2"]').count()) === 1, 'Undo brings Clock back');
  await switchStudioScene(page, 'main');
  assert.equal(await page.locator('.manage').count(), 0, 'switching overlays closes the Manage panel');
  await openStudio(page, 'add');

  // A refusal from the server shows its message and keeps the row.
  const stale = customRow(page, STALE);
  await stale.locator('[data-manage-toggle]').click();
  await stale.getByRole('button', { name: 'Delete from my account', exact: true }).click();
  await stale.getByRole('button', { name: 'Delete for good', exact: true }).click();
  await stale.locator('.manage').getByText('Remove this widget from "Old stream" and publish first.').waitFor();
  assert.equal(await stale.count(), 1);
  assert.equal(await stale.locator('.manage__ask').count(), 0, 'back on the first step after a refusal');
  console.log('PASS unused widget: asks twice (Cancel focused, Backspace/Delete safe, Escape closes), DELETE once, Undo never restores it; server refusal shown.');

  // Alert designs.
  await openStudio(page, 'designs');
  const used = designRow(page, 'starter');
  assert.equal(await used.locator('.design-row__actions button').first().textContent().then(t => t.trim()), 'Edit', 'Edit stays the first design action');
  await used.locator('[data-manage-toggle]').click();
  assert.equal(await used.getByRole('button', { name: 'Delete design', exact: true }).isDisabled(), true);
  assert.match(await used.locator('.manage').textContent(), /Used in Gameplay\. Pick another design in the Alerts layer there first\./);
  const retro = designRow(page, 'retro');
  await retro.locator('[data-manage-toggle]').click();
  await until(async () => (await used.locator('.manage').count()) === 0 && (await retro.locator('.manage').count()) === 1, 'one Manage panel at a time');
  assert.match(await retro.locator('.manage').textContent(), /No overlay draft uses it\. OBS keeps playing it on Gameplay until you publish again\./);
  assert.equal(await retro.getByRole('button', { name: 'Delete design', exact: true }).isDisabled(), false);
  // The question goes away when the design becomes used.
  const neon = designRow(page, 'neon');
  await neon.locator('[data-manage-toggle]').click();
  assert.match(await neon.locator('.manage').textContent(), /No overlay uses it\. Files you uploaded stay in your library\./);
  await neon.getByRole('button', { name: 'Delete design', exact: true }).click();
  assert.equal(await neon.locator('.manage__ask').textContent(), 'Delete the alert design Neon minimal? All its alerts, variants and sounds go with it.');
  await shot(page, 'design-ask-dark-1280', page.locator('.designs'));
  await neon.locator('.design-row__actions button').nth(1).click(); // Use (adds an Alerts layer with this design)
  await openStudio(page, 'designs');
  await until(async () => (await neon.locator('.manage__ask').count()) === 0, 'question gone once the design is used');
  assert.equal(await neon.getByRole('button', { name: 'Delete design', exact: true }).isDisabled(), true);
  await page.locator('.tb[aria-label="Undo"]').click();
  await until(async () => (await neon.getByRole('button', { name: 'Delete design', exact: true }).isDisabled()) === false, 'Undo the Use');
  assert.equal(await neon.locator('.manage__ask').count(), 0, 'Undo never brings the delete question back armed');
  // Delete is a draft edit: nothing is saved until Save; Undo brings it back.
  await neon.getByRole('button', { name: 'Delete design', exact: true }).click();
  await neon.getByRole('button', { name: 'Delete design', exact: true }).click();
  await until(async () => (await designRow(page, 'neon').count()) === 0, 'design row gone');
  assert.match(await noticeText(page), /Design removed\. Save to make it final, or Undo to bring it back\./);
  assert.equal(ctx.puts.length, 0, 'deleting a design saves nothing by itself');
  await page.locator('.tb[aria-label="Undo"]').click();
  await designRow(page, 'neon').waitFor();
  await designRow(page, 'neon').locator('[data-manage-toggle]').click();
  await designRow(page, 'neon').getByRole('button', { name: 'Delete design', exact: true }).click();
  await designRow(page, 'neon').getByRole('button', { name: 'Delete design', exact: true }).click();
  await until(async () => (await designRow(page, 'neon').count()) === 0, 'deleted again');
  await until(() => page.evaluate(() => document.activeElement?.hasAttribute('data-new-design')), 'focus on New design after the delete');
  await page.locator('.save-button').first().click();
  await until(() => ctx.puts.length === 1, 'Save sends the studio without the design');
  assert.deepEqual(ctx.puts[0].designs.map(d => d.id).sort(), ['retro', 'starter']);
  console.log('PASS alert designs: used can\'t be deleted (says where), live-only wording, question ends on Use, delete is a draft edit (Undo, then Save).');

  // New design = Dima default alerts.
  await page.locator('[data-new-design]').click();
  await page.locator('.design-event-tabs').waitFor();
  await openStudio(page, 'layer');
  assert.equal(await page.getByLabel('Text template', { exact: true }).inputValue(), 'New follower', 'opens on the Title text');
  const names = await page.locator('.layers__list .layer__name').allTextContents();
  for (const name of ['Badge', 'Title', 'Name', 'Card']) assert(names.includes(name), `default layer ${name} in ${names.join(', ')}`);
  await until(() => page.evaluate(() => [...document.querySelectorAll('app-overlay-editor .stage img')].some(i => i.getAttribute('src') === '/overlay-library/v1/badge-follow.webp' && i.naturalWidth > 0)), 'library badge drawn');
  await shot(page, 'new-design-dark-1280');
  await page.getByRole('button', { name: 'Save design', exact: true }).click();
  await until(() => ctx.puts.length === 2, 'new design saved');
  await page.getByRole('button', { name: 'Saved', exact: true }).first().waitFor();
  assert.equal(await page.evaluate(() => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }))), false, 'nothing unsaved after Save design');
  const created = ctx.puts[1].designs.find(d => !['starter', 'retro'].includes(d.id));
  assert(created, 'the new design is saved');
  assert.equal(created.name, 'New alert design'); assert.equal(created.width, 800); assert.equal(created.height, 240);
  assert.equal(created.events.follow.widgets.find(w => w.id === 'badge').library, 'dima-follow-badge');
  assert.equal(created.events.follow.widgets.find(w => w.id === 'kicker').text, 'New follower');
  assert.equal(created.events.bits.widgets.find(w => w.id === 'amount').text, '$(cheer.amount)');
  assert.deepEqual(created.events.raid.sounds.map(s => s.library), ['dima-raid-sound']);
  // Watch streaks and mod anniversaries (2026-11-24) come with the defaults too.
  assert.equal(created.events.streak.widgets.find(w => w.id === 'badge').library, 'dima-streak-badge');
  assert.equal(created.events.modiversary.widgets.find(w => w.id === 'amount').text, '$(twitch.modiversary)');
  assert.equal(created.variants.sub[0].gift, true); assert.equal(created.variants.sub[0].name, 'Gifted subs');
  assert(JSON.stringify(created).indexOf('/overlay-library/') === -1, 'library ids, never file URLs');
  const layouts = [...Object.values(created.events), ...(created.variants.sub ?? []).map(v => v.layout)];
  assert(layouts.every(l => !('sound' in l) && l.sounds?.every(x => x.id)), 'editor form: sounds list with ids, no legacy sound mirror');
  assert.deepEqual(ctx.refused, [], 'the API refused nothing');
  console.log('PASS New design starts from the Dima default alerts (library art + sounds, gifted subs look) and opens on its Title text.');
  await context.close();
}

// 50 designs: New design is off and the list says why.
{
  const { context, page } = await open({ full: true, width: 1280 });
  await openStudio(page, 'designs');
  assert.equal(await page.locator('[data-new-design]').isDisabled(), true);
  assert.equal(await page.locator('#designs-full').textContent(), 'You have 50 alert designs, the most you can keep. Delete one to make a new one.');
  await designRow(page, 'd7').locator('[data-manage-toggle]').click();
  await designRow(page, 'd7').getByRole('button', { name: 'Delete design', exact: true }).click();
  await designRow(page, 'd7').getByRole('button', { name: 'Delete design', exact: true }).click();
  await until(() => page.locator('[data-new-design]').isEnabled(), 'New design is back after a delete');
  assert.equal(await page.locator('#designs-full').count(), 0);
  console.log('PASS 50 designs: New design off with a note; deleting one turns it back on.');
  await context.close();
}

// Long unbroken names in the 240 px desktop rail (960 px window).
{
  const { context, page } = await open({ long: true, width: 960, height: 800 });
  const panels = [[`[data-custom-id="${SAKURA}"]`, 'add'], ['.design-row[data-design-id="starter"]', 'designs']];
  for (const [row, part] of panels) {
    await openStudio(page, part);
    await page.locator(`${row} [data-manage-toggle]`).click();
    const sel = `${row} .manage`;
    await page.locator(sel).waitFor(); await settle(page);
    const fits = await page.locator(sel).evaluate(e => [e, ...e.querySelectorAll('*')].every(n => n.scrollWidth <= n.clientWidth + 1 || getComputedStyle(n).overflowX !== 'visible'));
    const box = await page.locator(sel).boundingBox(), rail = await page.locator('.studio-left').boundingBox();
    assert(fits && box.x + box.width <= rail.x + rail.width + 1, `${sel} fits the rail with long names`);
    await page.locator(sel).scrollIntoViewIfNeeded();
    await shot(page, `long-names-960-${part}`, page.locator('.studio-left'));
  }
  await noOverflow(page, '960 long names');
  await designButtonsFit(page, '960 long names');
  console.log('PASS long names: Manage panels wrap inside the 240 px desktop rail.');
  await context.close();
}

// Spanish: the new design's texts are Spanish.
{
  const { context, page } = await open({ language: 'es', theme: 'light', width: 960 });
  await openStudio(page, 'designs');
  await designButtonsFit(page, '960 Spanish'); // "Agregar al overlay" in the 240 px rail
  await page.locator('[data-new-design]').click();
  await page.locator('.design-event-tabs').waitFor();
  await page.locator('app-overlay-editor .stage').getByText('Nuevo seguidor', { exact: true }).first().waitFor();
  await page.locator('.design-event-tabs button', { hasText: 'Raid' }).first().click();
  await page.locator('app-overlay-editor .stage').getByText('¡Llegó un raid!', { exact: true }).first().waitFor();
  console.log('PASS Spanish Studio: a new design says "Nuevo seguidor" / "¡Llegó un raid!".');
  await context.close();
}

// 4: phone (390 light, touch) and 320, one design left.
for (const width of [390, 320]) {
  const { context, page, ctx } = await open({ theme: width === 390 ? 'light' : 'dark', width, height: 800, single: true });
  await openStudio(page, 'designs');
  const row = designRow(page, 'neon'), toggle = row.locator('[data-manage-toggle]');
  const box = await toggle.boundingBox();
  assert(box.width >= 44 && box.height >= 44, `design ⋯ is ${box.width}×${box.height}`);
  await toggle.click();
  assert.equal(await row.getByRole('button', { name: 'Delete design', exact: true }).isDisabled(), true);
  assert.match(await row.locator('.manage').textContent(), /This is your only alert design\. Keep at least one\./);
  await noOverflow(page, `${width} design panel`);
  await designButtonsFit(page, `${width} phone`);
  await row.locator('.manage').scrollIntoViewIfNeeded();
  await shot(page, `design-last-${width}`);
  if (width === 390) await axe(page, 'phone light, design panel open');
  await openStudio(page, 'add');
  const ticker = customRow(page, TICKER);
  await ticker.scrollIntoViewIfNeeded();
  const tbox = await ticker.locator('[data-manage-toggle]').boundingBox();
  assert(tbox.width >= 44 && tbox.height >= 44, `widget ⋯ is ${tbox.width}×${tbox.height}`);
  await ticker.locator('[data-manage-toggle]').click();
  await ticker.getByRole('button', { name: 'Delete from my account', exact: true }).click();
  await ticker.locator('.manage__ask').waitFor(); await settle(page);
  const panelBox = await ticker.locator('.manage').boundingBox();
  assert(panelBox.x >= 0 && panelBox.x + panelBox.width <= width, `panel inside the screen at ${width}`);
  for (const button of await ticker.locator('.manage button').all()) { const b = await button.boundingBox(); assert(b.height >= 44 && b.x + b.width <= width, `${width}: panel button fits`); }
  await noOverflow(page, `${width} widget panel`);
  await ticker.locator('.manage').scrollIntoViewIfNeeded();
  await shot(page, `custom-ask-${width}`);
  if (width === 390) await axe(page, 'phone light, custom widget delete question');
  await ticker.getByRole('button', { name: 'Delete for good', exact: true }).click();
  await until(() => ctx.deletes.length === 1, 'phone delete');
  console.log(`PASS phone ${width}: ⋯ targets ≥ 44 px, panels fit, last design can't be deleted, no sideways scroll.`);
  await context.close();
}

await browser.close();
assert.deepEqual(errors, [], 'page errors');
console.log('PASS overlay-studio-manage-browser');
