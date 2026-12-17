// Behavior check: the streamer's DimaFX page (dimasite /<streamer>/modules/dimafx).
//   - Live queue (Twitch extension rule 7.4): the playing entry with the viewer's name and text, Skip, Remove, two-tap
//     Clear, es-MX, and no queue without edit permission.
//   - Bits price list: Twitch's 186 amounts grouped by size (Free, 5–100, 125–1,000, 1,050–5,000, 5,100–10,000), numbers
//     with thousands separators, an item whose amount is no longer offered keeps it and saves without re-sending it.
//   - Standard (Kokoro) voices in the voice list (Female / Male of the item language, then every Standard voice grouped
//     by language), a legacy Piper voice kept as it is.
//   - AI (Fish) voices per item: never pre-selected, cost shown before saving (fixed text and viewer text), explicit
//     credit opt-in sent as confirmVoiceCost, the shared AI voice browser (pick, Escape keeps the editor), a paid test that
//     asks first and sends expectedVoice + confirmVoiceCost, and without tts:manage no AI voice pick, save, test or re-enable.
//   - Bits coverage of AI voices (800 AI credits per 5 Bits, saved Bits too, up to the standard charge): fully covered
//     rows and cost box, free items and channel-credit plays and tests at the normal price.
//   - "Viewer writes it" items: tts.maxChars (1–500, new items 500, items without it 280) validated, saved and shown.
//   - Cooldowns: per-item cooldownSeconds (empty = 0, out of range refused), channel timers (everyone / each viewer) saved
//     with PATCH /cooldowns, read-only without edit permission.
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
// Fish voice IDs (32 hex characters): a starred one, and one only the voice browser finds.
const FAVORITE_FISH = '8ef4a238714b45718ce04243307c57a7';
const BROWSER_FISH = 'f00dcafe0000400080000000000000aa';
const KOKORO_VOICES = ['af_heart', 'af_bella', 'am_michael', 'bf_emma', 'bm_george', 'ef_dora', 'em_alex', 'ff_siwis'];
const item = (fields) => ({ _id: fields.id, channelID: CHANNEL_ID, channelName: LOGIN, assetID: null, description: '', mediaType: 'audio',
  thumbnailUrl: '', durationMs: 2000, sku: `bits${fields.bitsPrice}`, volume: 100, isEnabled: true, cooldownSeconds: 0, tts: null, mediaUrl: null, asset: null,
  createdAt: at, updatedAt: at, ...fields });
const seedItems = () => [
  item({ id: 'i1', name: 'Airhorn', category: 'audio', bitsPrice: 5, sortOrder: 1 }),
  // An older item: 7 Bits is no longer a Twitch amount, and it still uses a former Piper voice.
  item({ id: 'i2', name: 'Say anything', category: 'tts', mediaType: 'tts', bitsPrice: 7, sku: 'dimafx_bits_7', sortOrder: 2,
    tts: { mode: 'custom', text: '', voice: 'en_US-ryan-medium', language: 'en' } }),
  // An AI voice item with its own 30-second cooldown: 'Hello chat' is 10 characters, 15 credits per play or test.
  item({ id: 'i3', name: 'Gojo greets', category: 'tts', mediaType: 'tts', bitsPrice: 50, sortOrder: 3, cooldownSeconds: 30,
    tts: { mode: 'fixed', text: 'Hello chat', voice: `fish:${FAVORITE_FISH}`, language: 'en' } }),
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
      if (permission === 'tts:manage') return state.ttsManage ? { allowed: true } : reply(403, { error: true, status: 403, data: { allowed: false } });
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
    if (path === `${prefix}/items` && method === 'GET') return reply(200, { error: false, status: 200, data: state.items, meta: { allowedBitPrices: ALLOWED, cooldownSettings: state.cooldowns } });
    if (path === `${prefix}/cooldowns` && method === 'PATCH') {
      state.writes.push({ method, path, body });
      state.cooldowns = { globalSeconds: body.globalSeconds, userSeconds: body.userSeconds };
      return state.cooldowns;
    }
    const testMatch = path.match(new RegExp(`^${prefix}/items/([^/]+)/test$`));
    if (testMatch && method === 'POST') {
      state.writes.push({ method, path, body });
      return { queued: true, queueLength: 1, triggerID: `test-${testMatch[1]}` };
    }
    // Text to Speech catalog the editor reuses (dimabot/src/server/routes/speech.route.ts).
    if (path === `/speech/settings/${CHANNEL_ID}`) {
      return state.ttsManage
        ? { role: 'owner', settings: {}, kokoroVoices: KOKORO_VOICES, featuredVoices: { en: { female: 'af_heart', male: 'am_michael' }, es: { female: 'ef_dora', male: 'em_alex' } } }
        : reply(403, { error: true, status: 403, message: 'Forbidden' });
    }
    if (path === `/speech/favorites/${CHANNEL_ID}`) return state.ttsManage ? [{ id: FAVORITE_FISH, name: 'Gojo', alias: 'gojo' }] : reply(403, { error: true, status: 403, message: 'Forbidden' });
    if (path === `/speech/voices/${CHANNEL_ID}`) {
      return { items: [{ id: BROWSER_FISH, name: 'Narrator', languages: ['en'], gender: 'male', licensed: true, description: 'Calm storyteller', sample: null }], page: 1, hasMore: false };
    }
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

async function openPage(browser, { layout = { width: 1280, height: 900, theme: 'dark', label: 'dark 1280px' }, edit = true, ttsManage = true, lang = 'en',
  path = `/${LOGIN}/modules/dimafx`, signedIn = true, items = seedItems() } = {}) {
  const state = { edit, ttsManage, lang, items, queue: seedQueue(), cooldowns: { globalSeconds: 0, userSeconds: 10 }, calls: [], writes: [] };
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
    // Standard voices: Female / Male of the item language, then every Standard voice by language (item language first).
    // The Standard voice is chosen and the AI voice is not (a paid option is never pre-selected).
    assert.equal(await dialog.getByRole('radio', { name: /Standard voice/ }).isChecked(), true, 'Standard voice is the default');
    assert.equal(await dialog.getByRole('radio', { name: /AI voice/ }).isChecked(), false, 'AI voice is not pre-selected');
    const voice = dialog.getByRole('combobox', { name: 'Voice', exact: true });
    await voice.waitFor();
    const voiceGroups = () => voice.locator('optgroup').evaluateAll((nodes) => nodes.map((node) => [node.label, [...node.children].map((child) => child.textContent.trim())]));
    await until(async () => (await voiceGroups()).length > 1, 'the full Standard catalog loads');
    assert.equal(await voice.locator(':scope > option').first().innerText(), 'Channel voice (from Text to Speech)');
    assert.deepEqual(await voiceGroups(), [
      ['Item language', ['Female · Heart', 'Male · Michael']],
      ['English (US)', ['Heart (female)', 'Bella (female)', 'Michael (male)']],
      ['English (UK)', ['Emma (female)', 'George (male)']],
      ['Spanish', ['Dora (female)', 'Alex (male)']],
      ['French', ['Siwis (female)']],
    ]);
    await dialog.getByRole('combobox', { name: 'Language', exact: true }).selectOption('es');
    const spanish = await voiceGroups();
    assert.deepEqual(spanish[0], ['Item language', ['Female · Dora', 'Male · Alex']]);
    assert.deepEqual(spanish.map(([label]) => label), ['Item language', 'Spanish', 'English (US)', 'English (UK)', 'French'], 'item language group first');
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
    assert.deepEqual(created.tts, { mode: 'custom', text: '', voice: '', language: 'es', maxChars: 500 }, 'a new viewer-text item allows 500 characters');
    assert.equal(created.cooldownSeconds, 0, 'an empty item cooldown saves as 0 (only the channel timers)');
    assert.equal('confirmVoiceCost' in created, false, 'no credit opt-in for a Standard voice');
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
    assert.equal(await dialog.getByLabel('Longest viewer message', { exact: true }).inputValue(), '280', 'an item saved before the limit existed reads 280');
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
    assert.equal(patch.body.tts.maxChars, 280, 'the 280-character limit is kept');
    assert.equal(patch.body.cooldownSeconds, 0);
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
    const esDialog = page.locator('[data-dialog="editor"]');
    await esDialog.getByRole('radio', { name: /Leer un mensaje/ }).check();
    await esDialog.getByRole('radio', { name: /Voz de IA/ }).check();
    assert.match(await esDialog.locator('.lf-cost').innerText(),
      /hasta 750 créditos de IA \(mensajes de espectadores de hasta 500 caracteres\)[\s\S]*1\.5 créditos por carácter[\s\S]*Bits guardados, cubre hasta 750[\s\S]*800 por cada 5 Bits[\s\S]*no se acumula[\s\S]*Cubierto por completo[\s\S]*0 créditos de IA[\s\S]*créditos del canal y las pruebas[\s\S]*precio normal/);
    assert.equal(await esDialog.getByLabel('Mensaje más largo del espectador', { exact: true }).inputValue(), '500');
    assert.match(await esDialog.locator('#dimafx-item-cooldown-hint').innerText(), /Vacío o 0: solo aplican los tiempos del canal/);
    await page.keyboard.press('Escape');
    const esCooldowns = page.locator('.lf-cooldowns');
    assert.match(await esCooldowns.innerText(), /Tiempos de espera[\s\S]*Todos: apagado · Cada espectador: 10 s[\s\S]*10 segundos/);
    assert.match(await page.locator('.lf-item', { hasText: 'Gojo greets' }).innerText(), /Voz de IA · cubierta por Bits[\s\S]*30 s/);
    assert.match(await page.locator('.lf-item', { hasText: 'Say anything' }).innerText(), /El espectador escribe el mensaje · hasta 280 caracteres/);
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
    const cooldowns = page.locator('.lf-cooldowns');
    assert.equal(await cooldowns.getByRole('textbox', { name: 'Everyone waits' }).isDisabled(), true, 'cooldowns read-only without edit permission');
    assert.equal(await cooldowns.getByRole('button', { name: 'Save cooldowns' }).count(), 0, 'no Save without edit permission');
    view.assertClean({ label: 'no permission' });
    await view.close();
  }

  // 4b. AI voices: cost before saving, explicit opt-in, the shared voice browser, and cooldowns on the item.
  {
    const { page, state, ...view } = await openPage(browser, { layout: { width: 390, height: 844, theme: 'dark' } });
    await ready(page);
    const row = page.locator('.lf-item', { hasText: 'Gojo greets' });
    assert.match(await row.innerText(), /AI voice · covered by Bits[\s\S]*30 s/, 'a 50-Bits AI voice row says Bits cover it and shows its cooldown');
    assert.match(await page.locator('.lf-item', { hasText: 'Say anything' }).innerText(), /Viewer writes the message · up to 280 characters/, 'viewer-text rows show their limit');
    await page.getByRole('button', { name: 'New item', exact: true }).click();
    const dialog = page.locator('[data-dialog="editor"]');
    await dialog.getByRole('radio', { name: /Read a message/ }).check();
    await dialog.getByRole('radio', { name: /AI voice/ }).check();
    // Viewer text: the cost is for the longest message (500 characters × 1.5); 5 Bits cover 800, so it is fully covered.
    const cost = () => dialog.locator('.lf-cost').innerText();
    assert.match(await cost(), /up to 750 AI credits \(viewer messages up to 500 characters\)[\s\S]*1\.5 credits per character[\s\S]*also with saved Bits, covers up to 750 of these AI credits: 800 for every 5 Bits\. Unused coverage doesn't carry over\.[\s\S]*Fully covered: Bits plays work even when your channel has 0 AI credits\.[\s\S]*Plays paid with channel credits and tests from this dashboard use your channel's AI credits at the normal price\.[\s\S]*Test on stream uses about 45 credits and asks first/);
    // The limit: whole numbers from 1 to 500 only; the cost follows it.
    const maxChars = dialog.getByLabel('Longest viewer message', { exact: true });
    for (const bad of ['0', '501', '12.5', 'abc', '']) {
      await maxChars.fill(bad);
      assert.equal(await maxChars.getAttribute('aria-invalid'), 'true', `max characters "${bad}" refused`);
    }
    assert.equal(await dialog.getByText('Enter a whole number of characters from 1 to 500.').count(), 1);
    await maxChars.fill('120');
    assert.equal(await maxChars.getAttribute('aria-invalid'), 'false');
    assert.match(await cost(), /up to 180 AI credits \(viewer messages up to 120 characters\)[\s\S]*covers up to 180 of these/);
    // A free item: every play uses the channel's AI credits.
    await dialog.getByLabel('Price', { exact: true }).selectOption('0');
    assert.match(await cost(), /Free item: every play uses your channel's AI credits\.[\s\S]*at the normal price/);
    assert.doesNotMatch(await cost(), /Fully covered/);
    await dialog.getByLabel('Price', { exact: true }).selectOption('5');
    // Fixed text: 'Hello there chat' is 16 characters, 24 credits.
    await dialog.getByRole('radio', { name: 'Fixed message', exact: true }).check();
    await dialog.getByLabel('Message text', { exact: true }).fill('Hello   there chat ');
    assert.match(await dialog.locator('.lf-cost').innerText(), /Each play uses 24 AI credits\.[\s\S]*about 24 credits/);
    await dialog.getByLabel('Name', { exact: true }).fill('AI hello');
    // Without a voice the item can't be saved.
    await page.getByRole('button', { name: 'Add to extension', exact: true }).click();
    await until(() => dialog.getByText('Choose an AI voice, or switch back to the Standard voice.').count().then((n) => n === 1), 'asks for an AI voice');
    const aiVoice = dialog.getByRole('combobox', { name: 'AI voice', exact: true });
    await aiVoice.selectOption(FAVORITE_FISH);
    assert.equal(await chosen(aiVoice), 'Gojo', 'starred AI voices are listed by name');
    // Item cooldown: out of range is refused, then 45 seconds.
    const cooldown = dialog.getByLabel('Cooldown for this item', { exact: true });
    await cooldown.fill('21601');
    assert.equal(await cooldown.getAttribute('aria-invalid'), 'true');
    await cooldown.fill('45');
    assert.equal(await cooldown.getAttribute('aria-invalid'), 'false');
    // The credit box must be ticked: saving without it sends nothing and moves focus to the box.
    const consent = dialog.getByRole('checkbox', { name: /uses my channel's AI credits/ });
    assert.equal(await consent.isChecked(), false, 'the credit opt-in is never pre-ticked');
    await page.getByRole('button', { name: 'Add to extension', exact: true }).click();
    await until(() => dialog.getByText(/Tick the box to confirm the credit use/).count().then((n) => n === 1), 'asks for the credit opt-in');
    assert.equal(state.writes.some((write) => write.method === 'POST'), false, 'nothing saved without the opt-in');
    await until(async () => (await page.evaluate(() => document.activeElement?.id)) === 'dimafx-ai-consent', 'focus moves to the credit box');
    await axe(page, { include: ['app-dimafx-page'], label: 'AI voice editor' });
    await noOverflow(page, 'AI voice editor 390px');
    await consent.check();
    await page.getByRole('button', { name: 'Add to extension', exact: true }).click();
    await until(() => Promise.resolve(state.writes.some((write) => write.method === 'POST')), 'AI voice item created');
    const created = state.writes.find((write) => write.method === 'POST').body;
    assert.equal(created.confirmVoiceCost, true, 'the opt-in is sent with the new AI voice');
    assert.deepEqual(created.tts, { mode: 'fixed', text: 'Hello   there chat', voice: `fish:${FAVORITE_FISH}`, language: 'en' });
    assert.equal(created.cooldownSeconds, 45);

    // The shared AI voice browser: Escape closes only the browser, a pick replaces the voice and asks for the opt-in again.
    await page.getByRole('button', { name: 'Edit Gojo greets', exact: true }).click();
    assert.equal(await dialog.getByRole('radio', { name: /AI voice/ }).isChecked(), true, 'a saved AI voice opens on the AI voice tier');
    assert.equal(await chosen(dialog.getByRole('combobox', { name: 'AI voice', exact: true })), 'Gojo');
    assert.equal(await dialog.getByLabel('Cooldown for this item', { exact: true }).inputValue(), '30');
    assert.equal(await dialog.getByRole('checkbox', { name: /uses my channel's AI credits/ }).count(), 0, 'no new opt-in while the voice is unchanged');
    await dialog.getByRole('button', { name: 'Browse AI voices', exact: true }).click();
    const browserDialog = page.getByRole('dialog', { name: 'Find a voice' });
    await browserDialog.waitFor();
    await page.keyboard.press('Escape');
    await until(() => browserDialog.count().then((n) => n === 0), 'Escape closes the voice browser');
    assert.equal(await page.locator('[data-dialog="editor"]').count(), 1, 'the editor stays open under the browser');
    await dialog.getByRole('button', { name: 'Browse AI voices', exact: true }).click();
    await browserDialog.getByRole('button', { name: 'Use Narrator for this item', exact: true }).click();
    await until(() => browserDialog.count().then((n) => n === 0), 'picking a voice closes the browser');
    assert.equal(await chosen(dialog.getByRole('combobox', { name: 'AI voice', exact: true })), 'Narrator');
    await dialog.getByRole('checkbox', { name: /uses my channel's AI credits/ }).check();
    await page.getByRole('button', { name: 'Save changes', exact: true }).click();
    await until(() => Promise.resolve(state.writes.some((write) => write.method === 'PATCH')), 'AI voice changed');
    const changed = state.writes.find((write) => write.method === 'PATCH').body;
    assert.equal(changed.tts.voice, `fish:${BROWSER_FISH}`);
    assert.equal(changed.confirmVoiceCost, true, 'a changed AI voice sends the opt-in');

    // A name-only edit of an AI voice item sends no new opt-in.
    await page.getByRole('button', { name: 'Edit Gojo greets', exact: true }).click();
    await dialog.getByLabel('Name', { exact: true }).fill('Gojo greets you');
    await page.getByRole('button', { name: 'Save changes', exact: true }).click();
    await until(() => Promise.resolve(state.writes.filter((write) => write.method === 'PATCH').length === 2), 'name saved');
    const renamed = state.writes.filter((write) => write.method === 'PATCH')[1].body;
    assert.equal('confirmVoiceCost' in renamed, false);
    assert.equal(renamed.tts.voice, `fish:${BROWSER_FISH}`, 'the AI voice is kept');

    // Paid test: the first tap names the cost (also for screen readers), the second sends the voice and the OK.
    const testButton = page.getByRole('button', { name: /^Test Gojo greets you on stream \(uses about 15 AI credits\)$/ });
    await testButton.click();
    assert.equal(state.writes.some((write) => write.path.endsWith('/test')), false, 'the first tap tests nothing');
    // The visible "Test · 15 credits?" starts the button's name (WCAG 2.5.3 label in name).
    const confirmTest = page.getByRole('button', { name: /^Test · 15 credits\? Press again to test Gojo greets you on stream/ });
    await until(() => confirmTest.count().then((n) => n === 1), 'the test asks with its cost');
    assert.match(await confirmTest.innerText(), /^\s*Test · 15 credits\?\s*$/);
    assert.match(await page.locator('.lf-panel > .lf-sr[role="status"]').innerText(), /uses about 15 AI credits/);
    await confirmTest.click();
    await until(() => Promise.resolve(state.writes.some((write) => write.path.endsWith('/items/i3/test'))), 'paid test sent');
    assert.deepEqual(state.writes.find((write) => write.path.endsWith('/items/i3/test')).body, { expectedVoice: `fish:${BROWSER_FISH}`, confirmVoiceCost: true });
    await page.getByRole('button', { name: 'Test Airhorn on stream', exact: true }).click();
    await until(() => Promise.resolve(state.writes.some((write) => write.path.endsWith('/items/i1/test'))), 'free test sent at once');
    assert.deepEqual(state.writes.find((write) => write.path.endsWith('/items/i1/test')).body, {}, 'a Standard or media test sends no voice OK');
    view.assertClean({ label: 'AI voices' });
    await view.close();
  }

  // 4c. Channel cooldowns: everyone / each viewer, refused input, saved with PATCH /cooldowns.
  {
    const { page, state, ...view } = await openPage(browser, { layout: { width: 320, height: 640, theme: 'light' } });
    await ready(page);
    const tile = page.locator('.lf-cooldowns');
    assert.match(await tile.innerText(), /Everyone: off · Each viewer: 10 s[\s\S]*Free items always keep a 10-second gap per viewer/);
    const everyone = tile.getByRole('textbox', { name: 'Everyone waits' });
    const each = tile.getByRole('textbox', { name: 'Each viewer waits' });
    assert.equal(await everyone.inputValue(), '0');
    assert.equal(await each.inputValue(), '10');
    const save = tile.getByRole('button', { name: 'Save cooldowns' });
    assert.equal(await save.isDisabled(), true, 'nothing to save yet');
    await everyone.fill('1.5');
    await until(() => tile.getByRole('alert').count().then((n) => n === 1), 'a half second is refused');
    assert.equal(await everyone.inputValue(), '1.5', 'the typed value stays in the field');
    await everyone.fill('90');
    await each.fill('');
    await save.click();
    assert.equal(state.writes.some((write) => write.path.endsWith('/cooldowns')), false, 'an empty field never saves');
    await each.fill('0');
    await noOverflow(page, 'cooldowns 320px');
    await axe(page, { include: ['app-dimafx-page'], label: 'cooldowns light 320px' });
    await save.click();
    await until(() => Promise.resolve(state.writes.some((write) => write.path.endsWith('/cooldowns'))), 'cooldowns saved');
    assert.deepEqual(state.writes.find((write) => write.path.endsWith('/cooldowns')), { method: 'PATCH', path: `/extensions/dimafx/${CHANNEL_ID}/cooldowns`, body: { globalSeconds: 90, userSeconds: 0 } });
    await until(() => tile.innerText().then((text) => /Everyone: 1 min 30 s · Each viewer: off/.test(text)), 'summary shows the saved timers');
    assert.equal(await save.isDisabled(), true, 'saved: nothing left to save');
    view.assertClean({ label: 'cooldowns' });
    await view.close();
  }

  // 4d. Without tts:manage (Text to Speech manage access): no AI voice pick, no edit, test or re-enable of an AI voice item.
  {
    const items = seedItems().map((entry) => entry.id === 'i3' ? { ...entry, isEnabled: false } : entry);
    const { page, state, ...view } = await openPage(browser, { ttsManage: false, items, layout: { width: 390, height: 844, theme: 'dark' } });
    await ready(page);
    assert.equal(await page.getByRole('button', { name: /^Testing Gojo greets uses AI credits/ }).isDisabled(), true, 'paid test locked');
    assert.equal(await page.getByRole('checkbox', { name: /^Show Gojo greets in the extension \(turning it on needs/ }).isDisabled(), true, 'turning an AI voice item back on is locked');
    assert.equal(await page.getByRole('checkbox', { name: 'Show Airhorn in the extension', exact: true }).isDisabled(), false, 'other items still toggle');
    await page.getByRole('button', { name: 'New item', exact: true }).click();
    const dialog = page.locator('[data-dialog="editor"]');
    await dialog.getByRole('radio', { name: /Read a message/ }).check();
    assert.equal(await dialog.getByRole('radio', { name: /AI voice/ }).isDisabled(), true, 'AI voice cannot be chosen');
    assert.match(await dialog.locator('#dimafx-ai-access').innerText(), /also needs Text to Speech manage access/);
    // Female / Male stay available when the Standard catalog can't be read.
    assert.deepEqual(await dialog.getByRole('combobox', { name: 'Voice', exact: true }).locator('optgroup').evaluateAll((nodes) => nodes.map((node) => node.label)), ['Item language']);
    await page.keyboard.press('Escape');
    await page.getByRole('button', { name: 'Edit Gojo greets', exact: true }).click();
    assert.match(await dialog.locator('#dimafx-ai-access').innerText(), /Saving changes to it needs Text to Speech manage access/);
    await dialog.getByLabel('Name', { exact: true }).fill('Renamed');
    await page.getByRole('button', { name: 'Save changes', exact: true }).click();
    await until(() => dialog.locator('#dimafx-ai-access[role="alert"]').count().then((n) => n === 1), 'the lock is announced on save');
    assert.equal(state.writes.length, 0, 'nothing saved, tested or re-enabled without tts:manage');
    view.assertClean({ label: 'no tts:manage' });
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
console.log('PASS DimaFX streamer page: live queue (skip, remove, two-tap clear, es-MX, permission gate), grouped Bits prices with separators and a kept legacy amount, full Standard catalog + kept legacy voice, AI voices (cost, opt-in, browser, paid test, tts:manage lock), item + channel cooldowns, keyboard-only create/edit/delete/skip/clear with dialog focus, config deep link (own/signed-out/other/unknown), axe WCAG 2.2 + overflow at 320/390/1280 dark and light');
