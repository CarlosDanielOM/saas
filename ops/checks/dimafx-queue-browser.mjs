// Behavior check: the streamer's DimaFX page (dimasite /<streamer>/modules/dimafx).
//   - Live queue (Twitch extension rule 7.4): the playing entry with the viewer's name and text, Skip, Remove, two-tap
//     Clear, es-MX, and no queue without edit permission.
//   - Bits price list: Twitch's 186 amounts grouped by size (Free, 5–100, 125–1,000, 1,050–5,000, 5,100–10,000), numbers
//     with thousands separators, an item whose amount is no longer offered keeps it and saves without re-sending it.
//   - Standard (Kokoro) voices in the voice list, a legacy Piper voice kept as it is.
//   - Keyboard only: every action (new item, kind, price, save, edit, delete, skip, clear) works without a mouse, dialogs
//     take focus, keep Tab inside and give focus back to their opener; focus never drops to the page when a row goes away.
//   - The DimaFX config page's deep link /<channel ID>/modules/dimafx: opens under the login name when signed in, asks to
//     sign in (and comes back) when signed out, reaches the access check for other channels, 404 for unknown IDs.
//   - WCAG 2.2 AA (browser-kit axe default) and no horizontal overflow at 320/390/1280 in dark and light, dialogs open too.
// All APIs are answered here; nothing reaches production.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/dimafx-queue-browser.mjs
import assert from 'node:assert/strict';
import { withBrowser, open, siteSession, layouts, reply, noOverflow, axe, shot, CHANNEL_ID } from './lib/browser-kit.mjs';

const LOGIN = 'test';
const OTHER_CHANNEL = '123456';
const UNKNOWN_CHANNEL = '777000';
// Same bands as DIMAFX_BITS_TIER_BANDS in dimabot/src/server/services/dimafx.service.ts (186 amounts, plus Free).
const BANDS = [{ from: 5, to: 100, step: 5 }, { from: 125, to: 1000, step: 25 }, { from: 1050, to: 5000, step: 50 }, { from: 5100, to: 10000, step: 100 }];
const ALLOWED = [0, ...BANDS.flatMap(({ from, to, step }) => Array.from({ length: (to - from) / step + 1 }, (_, i) => from + i * step))];
assert.equal(ALLOWED.length, 187);

const at = '2026-12-10T18:00:00.000Z';
const item = (fields) => ({ _id: fields.id, channelID: CHANNEL_ID, channelName: LOGIN, assetID: null, description: '', mediaType: 'audio',
  thumbnailUrl: '', durationMs: 2000, sku: `bits${fields.bitsPrice}`, volume: 100, isEnabled: true, tts: null, mediaUrl: null, asset: null,
  createdAt: at, updatedAt: at, ...fields });
const seedItems = () => [
  item({ id: 'i1', name: 'Airhorn', category: 'audio', bitsPrice: 5, sortOrder: 1 }),
  // An older item: 7 Bits is no longer a Twitch amount, and it still uses a former Piper voice.
  item({ id: 'i2', name: 'Say anything', category: 'tts', mediaType: 'tts', bitsPrice: 7, sku: 'dimafx_bits_7', sortOrder: 2,
    tts: { mode: 'custom', text: '', voice: 'en_US-ryan-medium', language: 'en' } }),
];
const seedQueue = () => ({
  playing: { id: 'j1', itemID: 'i2', itemName: 'Say anything', category: 'tts', source: 'bits', viewerName: 'Viewer_One', text: 'hello chat, great stream', createdAt: at },
  queued: [
    { id: 'j2', itemID: 'i1', itemName: 'Airhorn', category: 'audio', source: 'credits', viewerName: null, text: null, createdAt: at },
    { id: 'j3', itemID: 'i2', itemName: 'Say anything', category: 'tts', source: 'bits', viewerName: 'Viewer_Two', text: 'a very long message '.repeat(12).trim(), createdAt: at },
  ],
});

/** Answers the page's API like production does (response shapes from dimabot/src/server/routes/dimafx.route.ts and user.route.ts). */
function api(state) {
  const prefix = `/extensions/dimafx/${CHANNEL_ID}`;
  return ({ method, path, query, body }) => {
    if (path === `/auth/access/${CHANNEL_ID}`) {
      const permission = query.get('permission') || '';
      const allowed = !permission.startsWith('dimafx:') || permission === 'dimafx:view' || state.edit;
      return allowed ? { allowed: true } : reply(403, { error: true, status: 403, data: { allowed: false } });
    }
    if (path === '/auth/session') return { twitch: { id: CHANNEL_ID, login: LOGIN, display_name: 'Test' }, app: siteSession({ language: state.lang, plan_tier: 'pro' })['dimasite.session.v1'].appUser };
    if (path === `/dashboard/${CHANNEL_ID}/access`) return { allowed: true, role: 'owner', planTier: 'pro' };
    if (path === `/dashboard/${OTHER_CHANNEL}/access`) return reply(403, { error: true, status: 403, message: 'Forbidden' });
    // GET /users/:channelID answers { error, streamer }, not the usual { data } envelope.
    if (path === `/users/${OTHER_CHANNEL}`) return reply(200, { error: false, streamer: { id: OTHER_CHANNEL, name: 'someone_else', actived: true, chat_enabled: true } });
    if (path === `/users/${UNKNOWN_CHANNEL}`) return reply(404, { error: true, message: 'Streamer not found' });
    if (path === `/users/${CHANNEL_ID}`) { state.calls.push('users'); return reply(200, { error: false, streamer: { id: CHANNEL_ID, name: LOGIN, actived: true, chat_enabled: true } }); }
    if (path === '/users') return { id: CHANNEL_ID, username: LOGIN };
    if (path === `${prefix}/items` && method === 'GET') return reply(200, { error: false, status: 200, data: state.items, meta: { allowedBitPrices: ALLOWED } });
    if (path === `${prefix}/items` && method === 'POST') {
      state.writes.push({ method, path, body });
      const created = item({ id: `n${state.items.length + 1}`, mediaType: body.category === 'tts' ? 'tts' : 'audio', ...body, sku: `bits${body.bitsPrice}` });
      state.items.push(created);
      return created;
    }
    const itemMatch = path.match(new RegExp(`^${prefix}/items/([^/]+)$`));
    if (itemMatch && method === 'PATCH') {
      state.writes.push({ method, path, body });
      const index = state.items.findIndex((entry) => entry.id === itemMatch[1]);
      state.items[index] = { ...state.items[index], ...body };
      return state.items[index];
    }
    if (itemMatch && method === 'DELETE') {
      state.writes.push({ method, path, refundSaved: query.get('refundSaved') });
      state.items = state.items.filter((entry) => entry.id !== itemMatch[1]);
      return { id: itemMatch[1] };
    }
    if (path === `${prefix}/overlay-status`) return { connected: true, overlayUrl: 'https://api.domdimabot.com/overlays/dimafx/fixture' };
    if (path === `${prefix}/queue`) { state.calls.push('get'); return state.queue; }
    if (path === `${prefix}/queue/skip` && method === 'POST') {
      state.calls.push(`skip:${body?.id}`);
      if (state.queue.playing?.id === body?.id) state.queue.playing = null;
      state.queue.queued = state.queue.queued.filter((entry) => entry.id !== body?.id);
      return { skipped: body?.id ?? null };
    }
    if (path === `${prefix}/queue/clear` && method === 'POST') {
      state.calls.push('clear');
      const removed = state.queue.queued.length;
      state.queue.queued = [];
      return { removed };
    }
    if (path === `/triggers/library/${CHANNEL_ID}` || path === '/triggers/assets/public') return [];
    return undefined;
  };
}

const until = async (fn, label, timeout = 6000) => {
  const end = Date.now() + timeout;
  while (Date.now() < end) { if (await fn()) return; await new Promise((resolve) => setTimeout(resolve, 50)); }
  assert.fail(`timed out: ${label}`);
};
/** What has keyboard focus: its accessible-ish name, and which dialog (if any) holds it. */
const focused = (page) => page.evaluate(() => {
  const element = document.activeElement;
  return {
    tag: element?.tagName.toLowerCase() ?? '',
    id: element?.id ?? '',
    name: element?.getAttribute('aria-label') || element?.textContent?.trim().replace(/\s+/g, ' ') || '',
    dialog: element?.closest('[data-dialog]')?.getAttribute('data-dialog') ?? null,
    isDialog: element?.hasAttribute('data-dialog') ?? false,
  };
});
/** Tabs forward until the element named `name` has focus (keyboard only, no clicks). */
async function tabTo(page, name, max = 60) {
  for (let i = 0; i < max; i += 1) {
    await page.keyboard.press('Tab');
    const now = await focused(page);
    if (now.name === name || (typeof name !== 'string' && name.test(now.name))) return;
  }
  assert.fail(`Tab never reached ${name}`);
}

async function openPage(browser, { layout = { width: 1280, height: 900, theme: 'dark', label: 'dark 1280px' }, edit = true, lang = 'en', path = `/${LOGIN}/modules/dimafx`, signedIn = true } = {}) {
  const state = { edit, lang, items: seedItems(), queue: seedQueue(), calls: [], writes: [] };
  const view = await open(browser, { ...layout, lang, storage: signedIn ? siteSession({ language: lang, plan_tier: 'pro' }) : {}, api: api(state) });
  view.page.setDefaultTimeout(12000);
  await view.goto(path);
  return { ...view, state };
}
const ready = (page) => page.locator('app-dimafx-page .lf-item-list').waitFor();
/** The text of a select's chosen option. */
const chosen = (select) => select.evaluate((element) => element.selectedOptions[0]?.textContent.trim() ?? '');

await withBrowser(async (browser) => {
  // 1. Every layout: queue, axe + overflow on the page and in each dialog, skip and two-tap clear.
  for (const layout of [...layouts(), { width: 320, height: 640, theme: 'dark', label: 'dark 320px' }]) {
    const { page, state, ...view } = await openPage(browser, { layout });
    const label = layout.label;
    await ready(page);
    const tile = page.locator('.lf-queue');
    await tile.waitFor();
    const playing = tile.locator('.lf-queue__row--playing');
    assert.match(await playing.innerText(), /Playing[\s\S]*Say anything[\s\S]*Bits[\s\S]*from Viewer_One[\s\S]*hello chat, great stream/, `${label}: playing entry names the viewer and their text`);
    assert.equal(await tile.locator('.lf-queue__row').count(), 3);
    assert.match(await page.locator('.lf-item', { hasText: 'Say anything' }).innerText(), /7 Bits/);
    await noOverflow(page, label);
    await axe(page, { include: ['app-dimafx-page'], label: `${label} page` });
    await shot(page, `dimafx-page-${label}`, { fullPage: true });

    // Editor dialog: open, scan, Escape gives focus back.
    await page.getByRole('button', { name: 'New item', exact: true }).focus();
    await page.keyboard.press('Enter');
    await until(async () => (await focused(page)).isDialog, `${label}: editor takes focus`);
    assert.equal((await focused(page)).dialog, 'editor');
    await noOverflow(page, `${label} editor`);
    await axe(page, { include: ['app-dimafx-page'], label: `${label} editor` });
    await shot(page, `dimafx-editor-${label}`);
    await page.keyboard.press('Escape');
    await until(async () => (await focused(page)).name === 'New item', `${label}: Escape returns focus to New item`);

    // Delete dialog (alertdialog with the refund choice).
    await page.getByRole('button', { name: 'Delete Airhorn', exact: true }).focus();
    await page.keyboard.press('Enter');
    await until(async () => (await focused(page)).dialog === 'delete', `${label}: delete dialog takes focus`);
    await axe(page, { include: ['app-dimafx-page'], label: `${label} delete dialog` });
    await page.keyboard.press('Escape');
    await until(async () => (await focused(page)).name === 'Delete Airhorn', `${label}: focus back on the delete button`);
    assert.equal(state.writes.length, 0, `${label}: opening and closing dialogs changes nothing`);

    // Skip by keyboard acts at once and moves focus to the next queue button (the row it was on is gone).
    await playing.getByRole('button', { name: 'Skip Say anything' }).focus();
    await page.keyboard.press('Enter');
    await until(() => tile.locator('.lf-queue__row--playing').count().then((n) => n === 0), `${label}: playing entry skipped`);
    assert.ok(state.calls.includes('skip:j1'));
    await until(async () => (await focused(page)).tag === 'button' && /Clear queue|Remove/.test((await focused(page)).name), `${label}: focus stays in the queue after a skip`);

    // Clearing several asks once more, also for screen readers, then focus lands on the queue title.
    await tile.getByRole('button', { name: 'Clear queue' }).focus();
    await page.keyboard.press('Enter');
    await until(() => tile.getByRole('button', { name: 'Clear 2?' }).count().then((n) => n === 1), `${label}: clear asks to confirm`);
    assert.match(await tile.getByRole('status').innerText(), /Press again within 4 seconds to remove all 2 waiting plays/);
    assert.equal(state.calls.includes('clear'), false, `${label}: first press clears nothing`);
    await page.keyboard.press('Enter');
    await until(() => tile.locator('.lf-queue__empty').count().then((n) => n === 1), `${label}: queue emptied`);
    assert.ok(state.calls.includes('clear'));
    await until(async () => (await focused(page)).id === 'dimafx-queue-title', `${label}: focus on the queue title after clearing`);
    view.assertClean({ label });
    await view.close();
  }

  // 2. Keyboard only: create a voice item at 1,050 Bits; the price list groups Twitch's amounts.
  {
    const { page, state, ...view } = await openPage(browser, { layout: { width: 390, height: 844, theme: 'dark' } });
    await ready(page);
    await page.locator('body').focus();
    await tabTo(page, 'New item');
    await page.keyboard.press('Enter');
    await until(async () => (await focused(page)).isDialog, 'editor takes focus');
    // Tab and Shift+Tab never leave the dialog.
    for (let i = 0; i < 30; i += 1) {
      await page.keyboard.press(i % 7 === 6 ? 'Shift+Tab' : 'Tab');
      assert.equal((await focused(page)).dialog, 'editor', `Tab ${i + 1} stays in the editor`);
    }
    const dialog = page.locator('[data-dialog="editor"]');
    // Kind: arrow keys move between the radio cards.
    await dialog.getByRole('radio', { name: /Play media/ }).focus();
    await page.keyboard.press('ArrowDown');
    assert.equal(await dialog.getByRole('radio', { name: /Read a message/ }).isChecked(), true, 'arrow key picks "Read a message"');
    // Standard voices of the item language.
    await dialog.getByRole('combobox', { name: 'Voice', exact: true }).waitFor();
    const voiceNames = () => dialog.getByRole('combobox', { name: 'Voice', exact: true }).locator('option').evaluateAll((nodes) => nodes.map((node) => node.textContent.trim()));
    assert.deepEqual(await voiceNames(), ['Channel voice (from Text to Speech)', 'Female · Heart', 'Male · Michael']);
    await dialog.getByRole('combobox', { name: 'Language', exact: true }).selectOption('es');
    assert.deepEqual((await voiceNames()).slice(1), ['Female · Dora', 'Male · Alex']);
    // Price groups.
    const price = dialog.getByLabel('Price', { exact: true }); // named by its label only; the hint is its description
    const groups = await price.locator('optgroup').evaluateAll((nodes) => nodes.map((node) => [node.label, node.children.length]));
    assert.deepEqual(groups, [
      ['Free', 1],
      ['Small · 5–100 Bits, steps of 5', 20],
      ['Medium · 125–1,000 Bits, steps of 25', 36],
      ['Large · 1,050–5,000 Bits, steps of 50', 80],
      ['Top · 5,100–10,000 Bits, steps of 100', 50],
    ]);
    assert.equal(await price.locator('option').count(), 187);
    assert.equal(await chosen(price), '5 Bits', 'a new item starts at the cheapest Bits amount');
    assert.match(await dialog.locator('#dimafx-price-hint').innerText(), /confirm the Bits in Twitch/);
    await price.focus();
    await price.selectOption('1050');
    assert.equal(await chosen(price), '1,050 Bits');
    await dialog.getByLabel('Name', { exact: true }).focus();
    await page.keyboard.type('Big shout');
    await page.keyboard.press('Enter'); // submits the form
    await until(() => Promise.resolve(state.writes.some((write) => write.method === 'POST')), 'item created');
    const created = state.writes.find((write) => write.method === 'POST').body;
    assert.equal(created.bitsPrice, 1050);
    assert.equal(created.category, 'tts');
    assert.deepEqual(created.tts, { mode: 'custom', text: '', voice: '', language: 'es' });
    await until(() => page.locator('[data-dialog="editor"]').count().then((n) => n === 0), 'editor closes after saving');
    await until(async () => (await focused(page)).name === 'New item', 'focus back on New item after saving');
    assert.match(await page.locator('.lf-item', { hasText: 'Big shout' }).innerText(), /1,050 Bits/);

    // Edit the older item: its 7 Bits and Piper voice stay, and a name change does not re-send the price.
    await page.getByRole('button', { name: 'Edit Say anything', exact: true }).focus();
    await page.keyboard.press('Enter');
    await until(async () => (await focused(page)).isDialog, 'edit dialog takes focus');
    const editPrice = dialog.getByLabel('Price', { exact: true });
    assert.equal(await editPrice.locator('optgroup').first().getAttribute('label'), 'Current amount');
    assert.equal(await chosen(editPrice), '7 Bits');
    assert.match(await dialog.locator('#dimafx-price-hint').innerText(), /no longer in the list/);
    assert.equal(await chosen(dialog.getByRole('combobox', { name: 'Voice', exact: true })), 'Michael', 'a former Piper voice shows as the Standard voice that replaced it');
    const name = dialog.getByLabel('Name', { exact: true });
    await name.focus();
    await page.keyboard.press('End');
    await page.keyboard.type('!');
    await page.keyboard.press('Enter');
    await until(() => Promise.resolve(state.writes.some((write) => write.method === 'PATCH')), 'item updated');
    const patch = state.writes.find((write) => write.method === 'PATCH');
    assert.equal(patch.body.name, 'Say anything!');
    assert.equal('bitsPrice' in patch.body, false, 'an unchanged price is not re-sent');
    assert.equal(patch.body.tts.voice, 'en_US-ryan-medium', 'the stored voice is kept');
    await until(async () => (await focused(page)).name === 'Edit Say anything!', 'focus back on the Edit button');

    // Delete without refund, keyboard only: focus lands on the list title, since the row is gone.
    await page.getByRole('button', { name: 'Delete Airhorn', exact: true }).focus();
    await page.keyboard.press('Enter');
    await until(async () => (await focused(page)).dialog === 'delete', 'delete dialog takes focus');
    await tabTo(page, /^Delete without refund/);
    await page.keyboard.press('Enter');
    await until(() => Promise.resolve(state.writes.some((write) => write.method === 'DELETE')), 'item deleted');
    assert.equal(state.writes.find((write) => write.method === 'DELETE').refundSaved, null, 'no refund requested');
    await until(async () => (await focused(page)).id === 'dimafx-items-title', 'focus on the item list after deleting');
    view.assertClean({ label: 'keyboard flow' });
    await view.close();
  }

  // 3. es-MX: removing one waiting play, Spanish price groups.
  {
    const { page, state, ...view } = await openPage(browser, { lang: 'es', layout: { width: 390, height: 844, theme: 'light' } });
    await ready(page);
    const tile = page.locator('.lf-queue');
    await tile.waitFor();
    assert.match(await tile.innerText(), /Reproduciendo ahora[\s\S]*de Viewer_One/);
    await tile.getByRole('button', { name: 'Quitar Airhorn de la cola' }).click();
    await until(() => Promise.resolve(state.calls.includes('skip:j2')), 'remove one queued play');
    await until(() => tile.locator('.lf-queue__row').count().then((n) => n === 2), 'queued row removed');
    await page.getByRole('button', { name: 'Nuevo artículo', exact: true }).click();
    const groups = await page.locator('#dimafx-bits-price optgroup').evaluateAll((nodes) => nodes.map((node) => node.label));
    assert.deepEqual(groups, ['Gratis', 'Pequeñas · 5–100 Bits, de 5 en 5', 'Medianas · 125–1,000 Bits, de 25 en 25',
      'Grandes · 1,050–5,000 Bits, de 50 en 50', 'Las más altas · 5,100–10,000 Bits, de 100 en 100']);
    await axe(page, { include: ['app-dimafx-page'], label: 'es-MX editor' });
    view.assertClean({ label: 'es-MX' });
    await view.close();
  }

  // 4. Without edit permission the queue controls are not shown or requested.
  {
    const { page, state, ...view } = await openPage(browser, { edit: false, layout: { width: 390, height: 844, theme: 'dark' } });
    await ready(page);
    await page.waitForTimeout(800);
    assert.equal(await page.locator('.lf-queue').count(), 0, 'no queue tile without permission');
    assert.equal(state.calls.filter((call) => call === 'get').length, 0, 'queue not requested without permission');
    view.assertClean({ label: 'no permission' });
    await view.close();
  }

  // 5. Deep link from the DimaFX config page (dimafx/config.js opens https://domdimabot.com/<channel ID>/modules/dimafx).
  {
    // Signed in as that channel: the page opens under the login name, without an extra lookup.
    const own = await openPage(browser, { path: `/${CHANNEL_ID}/modules/dimafx` });
    await until(() => Promise.resolve(new URL(own.page.url()).pathname === `/${LOGIN}/modules/dimafx`), 'channel ID link opens under the login name');
    await ready(own.page);
    assert.equal(own.state.calls.includes('users'), false, 'no /users lookup for the signed-in channel');
    own.assertClean({ label: 'deep link (own channel)' });
    await own.close();

    // Signed out: sign in first, and the page is remembered for after sign-in (a new streamer is not sent to a 404).
    const out = await openPage(browser, { path: `/${CHANNEL_ID}/modules/dimafx`, signedIn: false });
    await until(() => Promise.resolve(new URL(out.page.url()).pathname === '/login'), 'signed-out deep link asks to sign in');
    const remembered = await out.page.evaluate(() => JSON.parse(localStorage.getItem('dimasite.login-return.v1') || 'null')?.path);
    assert.equal(remembered, `/${CHANNEL_ID}/modules/dimafx`, 'the DimaFX page opens after sign-in');
    out.assertClean({ label: 'deep link (signed out)' });
    await out.close();

    // Someone else's channel: the real /users/:id answer passes the channel check, and the access check answers 403.
    const other = await openPage(browser, { path: `/${OTHER_CHANNEL}/modules/dimafx` });
    await until(() => Promise.resolve(new URL(other.page.url()).pathname.endsWith('/403')), 'another channel reaches the access check (403), not a 404');
    other.assertClean({ label: 'deep link (other channel)' });
    await other.close();

    // A channel ID DomDimaBot does not know (signed in): 404.
    const unknown = await openPage(browser, { path: `/${UNKNOWN_CHANNEL}/modules/dimafx` });
    await until(() => Promise.resolve(new URL(unknown.page.url()).pathname === '/404'), 'unknown channel ID is a 404');
    unknown.assertClean({ label: 'deep link (unknown channel)' });
    await unknown.close();
  }
});
console.log('PASS DimaFX streamer page: live queue (skip, remove, two-tap clear, es-MX, permission gate), grouped Bits prices with separators and a kept legacy amount, Standard voices + kept legacy voice, keyboard-only create/edit/delete/skip/clear with dialog focus, config deep link (own/signed-out/other/unknown), axe WCAG 2.2 + overflow at 320/390/1280 dark and light');
