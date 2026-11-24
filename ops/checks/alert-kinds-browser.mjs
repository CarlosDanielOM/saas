// Watch streak and mod anniversary alerts in Overlay Studio (2026-11-24): the event tabs (six, scrolling on phones), the
// count rule control (at least / exactly / between) for watch streak looks, the alert layer's event choices, the save
// body (current editor = writer 3), English and es-MX, phone and desktop, dark and light, axe and no sideways scroll.
// Every API and socket is mocked; nothing reaches production.
//   scripts/saas-ops verify site-<run> --check ops/checks/alert-kinds-browser.mjs
import { openStudio } from '/root/saas/ops/checks/overlay-studio-ui-helpers.mjs';
import assert from 'node:assert/strict';
import { mkdir } from 'node:fs/promises';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || '/tmp/saas-cooldown-browser/node_modules/playwright/index.mjs');
const AXE = process.env.AXE_MODULE || '/tmp/saas-cooldown-browser/node_modules/axe-core/axe.min.js';
const base = process.env.SAAS_PREVIEW_URL; assert(base, 'SAAS_PREVIEW_URL required');
const shots = process.env.SAAS_SCREENSHOT_DIR;
const api = 'https://api.domdimabot.com';
const user = { id: '990621', login: 'fixture', display_name: 'Fixture' };
const app = { name: 'Fixture', email: 'fixture@example.invalid', language: 'en', plan_tier: 'pro', actived: true, chat_enabled: true, twitch_user_id: user.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
const EVENTS = ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary'];
const layer = (id, kind, x, y, width, height, extra = {}) => ({ id, kind, x, y, width, height, visible: true, locked: false, ...extra });
// What the API serves after this release: every event has a layout, and the layer lists the new events (eventsVersion 1).
function initialState() {
  const design = { id: 'starter', name: 'Aurora alerts', revision: 2, width: 800, height: 240, events: Object.fromEntries(EVENTS.map(k => [k, { duration: 5, widgets: [layer(k + '-art', 'animation', 50, 50, 120, 120), layer(k + '-text', 'text', 190, 65, 530, 90, { text: k === 'streak' ? '$(user) $(twitch.streak)' : '$(user)', fontSize: 48 })] }])) };
  const widgets = [layer('tts-1', 'tts', 670, 60, 580, 160), layer('alert-1', 'alert', 640, 450, 640, 192, { name: 'Alerts', designId: 'starter', events: [...EVENTS], eventsVersion: 1 })];
  const main = { id: 'main', name: 'Gameplay', revision: 3, publicId: 'a'.repeat(48), width: 1920, height: 1080, waitFor: ['tts'], widgets };
  main.published = { width: 1920, height: 1080, widgets: structuredClone(widgets), waitFor: ['tts'], designs: [design] };
  return { schemaVersion: 1, revision: 4, scenes: [main], designs: [design] };
}
const browser = await chromium.launch({ args: ['--no-sandbox'] });
const errors = [];
async function until(predicate, label, tries = 240) { for (let i = 0; i < tries; i++) { if (await predicate().catch(() => false)) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + label); }
async function fixture({ width = 1280, height = 900, dark = false, touch = false, lang = 'en' } = {}) {
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch });
  await context.addInitScript(({ user, app, dark, lang }) => {
    localStorage.setItem('dimasite.session.v1', JSON.stringify({ version: 2, token: 'fixture-only', createdAt: new Date().toISOString(), expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: user, appUser: app, permissions: {} }));
    localStorage.setItem('userLanguage', lang); localStorage.setItem('theme', dark ? 'dark' : 'light');
  }, { user, app: { ...app, language: lang }, dark, lang });
  await context.routeWebSocket('**/*', ws => ws.close());
  const ctx = { state: initialState(), bodies: [], previews: [] };
  await context.route('**/*', route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin === new URL(base).origin) return route.continue();
    if (url.origin !== api) return route.abort();
    let data = {}; const body = req.headers()['content-type']?.includes('application/json') ? req.postDataJSON() : undefined;
    if (url.pathname === `/asset-library/${user.id}`) data = { assets: [], usedBytes: 0, quotaBytes: 5000000000, maxFileBytes: 50000000, planTier: 'pro' };
    else if (url.pathname === '/auth/session') data = { twitch: user, app: { ...app, language: lang } };
    else if (url.pathname.endsWith('/access') || url.pathname.startsWith('/auth/access/')) data = { allowed: true, role: 'owner', planTier: 'pro' };
    else if (url.pathname.endsWith('/preview')) { ctx.previews.push(body); data = body.texts.map(t => t.replaceAll('$(user)', body.user).replaceAll('$(twitch.streak)', String(body.amount))); }
    else if (url.pathname.endsWith('/queue')) data = { state: { revision: 0, all: false, platforms: {} }, connected: 1, needsRefresh: 0, events: [] };
    else if (url.pathname.endsWith('/connections')) data = { checkedAt: Date.now(), pollingFailed: false, scenes: ctx.state.scenes.map(s => ({ id: s.id, published: true, revision: s.revision, width: 1920, height: 1080, receives: ['tts', ...EVENTS], sources: [] })) };
    else if (url.pathname === `/overlay-studio/${user.id}`) {
      if (req.method() === 'PUT') { ctx.bodies.push(structuredClone(body)); const { writer: _w, build: _b, ...saved } = body; ctx.state = { ...ctx.state, ...saved, revision: ctx.state.revision + 1, scenes: saved.scenes.map(s => ({ ...ctx.state.scenes.find(p => p.id === s.id), ...s })) }; }
      data = { ...ctx.state, live: { main: false } };
    } else if (url.pathname.startsWith('/triggers/') || url.pathname.startsWith('/bits-rules/')) data = url.pathname.startsWith('/bits-rules/') ? { rules: [] } : [];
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
const T = es => es ? {
  streak: 'Rachas', mod: 'Aniversarios de mod', streakLooks: 'Variantes de racha', modLooks: 'Variantes de aniversario de mod', add: 'Agregar variante', atLeast: 'Al menos', exactly: 'Exactamente', between: 'Entre',
  count: 'Streams seguidos', from: 'Desde', to: 'Hasta', least10: 'Se reproduce con 10 o más streams seguidos.', exactly10: 'Se reproduce con exactamente 10 streams seguidos.', range: 'Se reproduce con entre 25 y 40 streams seguidos.',
  newVariant: 'Nueva variante', receive: 'Recibir estos eventos'
} : {
  streak: 'Watch streaks', mod: 'Mod anniversaries', streakLooks: 'Watch streak variants', modLooks: 'Mod anniversary variants', add: 'Add variant', atLeast: 'At least', exactly: 'Exactly', between: 'Between',
  count: 'Streams in a row', from: 'From', to: 'To', least10: 'Plays for 10 or more streams in a row.', exactly10: 'Plays for exactly 10 streams in a row.', range: 'Plays for 25 to 40 streams in a row.',
  newVariant: 'New variant', receive: 'Receive these events'
};

try {
  if (shots) await mkdir(shots, { recursive: true });
  for (const options of [{ width: 1280, dark: true }, { width: 1280 }, { width: 390, dark: true, touch: true }, { width: 320, lang: 'es', touch: true }]) {
    const { context, page, ctx } = await fixture(options), t = T(options.lang === 'es'), tag = `${options.width}-${options.dark ? 'dark' : 'light'}-${options.lang ?? 'en'}`;
    // The alert layer lists all six events, with the new ones ticked.
    await openStudio(page, 'layers'); await page.locator('.layer-row[data-layer-id="alert-1"] button.layer').click();
    await openStudio(page, 'layer');
    const pills = page.locator('fieldset.pill-group').filter({ hasText: t.receive });
    await pills.waitFor();
    assert.equal(await pills.locator('input[type=checkbox]').count(), 6, 'six events on the layer');
    assert.equal(await pills.getByLabel(t.streak, { exact: true }).isChecked(), true);
    await pills.getByLabel(t.mod, { exact: true }).uncheck();
    await page.locator('.save-button').click(); await until(async () => ctx.bodies.length === 1, 'save layer events');
    assert.equal(ctx.bodies[0].writer, 3, 'saved as the current editor');
    assert.deepEqual(ctx.bodies[0].scenes[0].widgets.find(w => w.id === 'alert-1').events, ['sub', 'bits', 'follow', 'raid', 'streak'], 'the unticked event is left out');

    // Six event tabs; on phones the strip scrolls and keeps the open tab in view.
    await openStudio(page, 'designs'); await page.locator('.design-row__actions button').first().click();
    const tabs = page.locator('.design-event-tabs button');
    await until(async () => (await tabs.count()) === 6, 'six tabs');
    await page.locator('.design-event-tabs').getByRole('button', { name: t.streak, exact: true }).click();
    await until(async () => (await page.locator('.design-event-tabs button.active').innerText()).trim() === t.streak, 'streak tab active');
    const inView = await page.locator('.design-event-tabs').evaluate(strip => { const b = strip.getBoundingClientRect(), a = strip.querySelector('button.active').getBoundingClientRect(); return a.left >= b.left - 1 && a.right <= b.right + 1; });
    assert.ok(inView, 'the open tab is visible in the strip');
    const clipped = await tabs.evaluateAll(buttons => buttons.filter(b => b.scrollWidth > b.clientWidth + 1).map(b => b.textContent));
    assert.deepEqual(clipped, [], 'tab names are not cut short');

    // Count looks: at least → exactly → between (stays between while editing).
    const variants = page.locator('app-overlay-variants'); await variants.waitFor();
    await variants.getByRole('heading', { name: t.streakLooks, exact: true }).waitFor();
    await variants.getByRole('button', { name: t.add, exact: true }).click();
    const seg = name => variants.locator('.v-seg').getByRole('button', { name, exact: true });
    await until(async () => (await seg(t.atLeast).getAttribute('aria-pressed')) === 'true', 'at least by default');
    assert.equal(await variants.getByLabel(t.count, { exact: true }).inputValue(), '10');
    await until(async () => (await variants.locator('.v-summary').innerText()) === t.least10, 'at least summary');
    await seg(t.exactly).click();
    await until(async () => (await variants.locator('.v-summary').innerText()) === t.exactly10, 'exactly summary');
    await seg(t.between).click();
    assert.equal(await variants.getByLabel(t.to, { exact: true }).inputValue(), '20');
    await variants.getByLabel(t.from, { exact: true }).fill('25'); await variants.getByLabel(t.from, { exact: true }).press('Tab');
    await until(async () => (await variants.getByLabel(t.to, { exact: true }).inputValue()) === '25', 'To follows From up');
    assert.equal(await seg(t.between).getAttribute('aria-pressed'), 'true', 'Between stays open while the ends meet');
    await variants.getByLabel(t.to, { exact: true }).fill('40'); await variants.getByLabel(t.to, { exact: true }).press('Tab');
    await until(async () => (await variants.locator('.v-summary').innerText()) === t.range, 'range summary');
    assert.match(await variants.locator('.v-row[aria-pressed=true]').innerText(), /25–40/, 'the row shows the rule');
    assert.equal(await overflow(page), false, 'no sideways scroll ' + tag);
    await axe(page, 'variants ' + tag);
    if (shots) await page.screenshot({ path: `${shots}/alert-kinds-variants-${tag}.png` });

    // The sample count picks the look; the preview renders the streak count.
    await openStudio(page, 'test');
    await page.getByLabel(options.lang === 'es' ? 'Cantidad de ejemplo' : 'Sample amount', { exact: true }).fill('30');
    await until(async () => (await page.locator('.variant-match').innerText()).includes(t.newVariant), 'sample 30 matches the look');
    await page.locator('.save-button').click(); await until(async () => ctx.bodies.length === 2, 'save look');
    assert.deepEqual(ctx.bodies[1].designs[0].variants.streak.map(v => [v.min, v.max, v.enabled]), [[25, 40, true]]);

    // Mod anniversaries have their own looks list (the Test panel covers it: back to the layer panel first).
    await openStudio(page, 'layer');
    await page.locator('.design-event-tabs').getByRole('button', { name: t.mod, exact: true }).click();
    await variants.getByRole('heading', { name: t.modLooks, exact: true }).waitFor();
    // Mod anniversaries were turned off on the layer above: the notice and its long button stay inside their column.
    const notice = page.locator('.event-disabled'); await notice.waitFor();
    assert.equal(await notice.evaluate(n => {
      // Desktop: the side column ends where the canvas starts; phones: the screen edge.
      const center = document.querySelector('.studio-center'), limit = innerWidth >= 960 && center ? center.getBoundingClientRect().left : innerWidth;
      return [n, ...n.querySelectorAll('*')].every(e => e.getBoundingClientRect().right <= limit + 1);
    }), true, 'the notice fits its column');
    if (shots) await page.screenshot({ path: `${shots}/alert-kinds-mod-${tag}.png` });
    await context.close();
  }
  assert.deepEqual(errors, [], 'page errors');
  console.log('PASS alert kinds browser: layer lists six events (untick saves without it, writer 3), six tabs scroll with the open one in view and no cut names, watch streak looks at least/exactly/between with summaries and row rule, between stays open, sample picks the look, mod anniversary looks; en + es, 1280 dark/light, 390 dark, 320 es; axe + no sideways scroll');
} finally { await browser.close(); }
