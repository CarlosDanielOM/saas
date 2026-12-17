// Client tests use a loopback copy, mocked Twitch checkout and mocked API only.
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import path from 'node:path';
import { chromium, axe as kitAxe } from './lib/browser-kit.mjs';
const base = process.env.SAAS_DIMAFX_PREVIEW_URL;
assert.ok(base, 'SAAS_DIMAFX_PREVIEW_URL required');
assert.ok(['127.0.0.1', 'localhost', '[::1]'].includes(new URL(base).hostname), 'SAAS_DIMAFX_PREVIEW_URL must be a loopback copy');
const escapedRequests = [];
const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
const day = 86400000;
// Twitch's hosted-extension CSP (dev.twitch.tv/docs/extensions/life-cycle, "CSP for Reference") with this check's
// allowlists: 'self' stands in for <client-id>.ext-twitch.tv and the URL-fetching allowlist (the loopback /api proxy),
// fixture.test for the image and media allowlists (api.domdimabot.com and its storage origin in production).
const TWITCH_CSP = [
  "default-src 'self'", "script-src 'self' https://extension-files.twitch.tv", "style-src 'self' 'unsafe-inline' https://fonts.googleapis.com",
  "font-src 'self' https://fonts.googleapis.com https://fonts.gstatic.com", "img-src 'self' data: blob: https://fixture.test https://static-cdn.jtvnw.net",
  "media-src 'self' data: blob: https://fixture.test", "connect-src 'self' https://api.twitch.tv wss://pubsub-edge.twitch.tv",
].join('; ');
// Unsigned JWT-shaped values: the panel only reads which account a token or receipt names; the server verifies them.
const b64 = (value) => Buffer.from(JSON.stringify(value)).toString('base64url');
const jwt = (payload) => `${b64({ alg: 'HS256', typ: 'JWT' })}.${b64(payload)}.fixture-signature`;
const viewerToken = (userId, opaque = `U-${userId}`) => jwt({ channel_id: '999983', opaque_user_id: opaque, ...(userId ? { user_id: userId } : {}), role: 'viewer' });
// WCAG 2.2 A/AA (browser-kit's tags). axe-core/playwright evaluates in the page, which the Twitch CSP allows.
async function axe(page, label) {
  // axe tries to fetch cross-origin stylesheets as XHR. This font stylesheet is an empty mock.
  await page.locator('link[rel=stylesheet][href^="https://fonts.googleapis.com/"]').evaluateAll(links => links.forEach(link => link.remove()));
  await kitAxe(page, { label });
}
async function noOverflow(page, label) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, `no viewport overflow: ${label}`);
}
async function openStore({ file, viewport, query = '', theme = 'dark', shared = true, config = { quickPurchasePriority: 'bits_first', quickPurchaseAction: 'use_now' }, balance = 10, items, owned = [], bits = true, catalog = null, userId = 'U-fixture-viewer', token = 'fixture', setup = null, setupArg, itemsRev = null, reducedMotion = null }) {
  const context = await browser.newContext({ viewport, serviceWorkers: 'block', ...(reducedMotion ? { reducedMotion } : {}) });
  // state.meta[endpoint] adds top-level meta (cooldowns) to that endpoint's answers; state.itemsRev is the item list
  // revision (overlay-status data.itemsRev, /items meta.itemsRev); state.items can change while the page is open.
  const state = { connected: false, shared, requests: [], purchaseStatus: 200, meta: {}, items, itemsRev };
  const inventory = { balance, items: owned, config };
  if (setup) await context.addInitScript(setup, setupArg);
  await context.addInitScript(({ theme, bits, catalog }) => {
    window.bitsCalls = 0;
    window.idShareCalls = 0;
    window.cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.cspViolations.push(`${e.violatedDirective} ${e.blockedURI} ${e.sourceFile}:${e.lineNumber}`));
    window.Twitch = { ext: { actions: { requestIdShare() { window.idShareCalls++; } }, onAuthorized(fn) { window.authorize = fn; },
      onContext(fn) { window.setContext = fn; setTimeout(() => fn({ theme }, ['theme'])); }, onVisibilityChanged(fn) { window.setVisible = fn; },
      features: { isBitsEnabled: bits, onChanged(fn) { window.featuresChanged = fn; } }, bits: {
      useBits(sku) { window.bitsCalls++; window.lastSku = sku; }, onTransactionComplete(fn) { window.completeTransaction = fn; }, onTransactionCancelled(fn) { window.cancelTransaction = fn; },
      ...(catalog ? { getProducts: () => Promise.resolve(catalog) } : {}),
    } } };
    // A Twitch transaction for the current viewer, with the receipt the server verifies.
    window.tx = (id, extra = {}) => ({ transactionID: id, transactionReceipt: `receipt.${id}.sig`, initiator: 'current_user', ...extra });
    // The same with a receipt that names its buyer the way Twitch's signed receipt does (data.userId).
    const enc = (value) => btoa(JSON.stringify(value)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    window.paidTx = (id, userId, extra = {}) => ({
      transactionID: id, initiator: 'current_user', product: { sku: 'bits5', displayName: '5 Bits', cost: { amount: '5', type: 'bits' } },
      transactionReceipt: `${enc({ alg: 'HS256' })}.${enc({ topic: 'bits_transaction_receipt', data: { transactionId: id, userId, product: { sku: 'bits5', cost: { amount: 5, type: 'bits' } } } })}.sig`,
      ...extra,
    });
  }, { theme, bits, catalog });
  await context.route('**/*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname.startsWith('/api/v1/')) {
      state.requests.push({ path: url.pathname, method: route.request().method(), body: route.request().postData(), auth: route.request().headers().authorization });
      // state.reply['use-credit'] = { status, data, code, meta } answers one endpoint the way a test needs.
      const endpoint = url.pathname.split('/').pop();
      // A function stands for the server's own clock (pauses reported with what is left of them).
      const endpointMeta = typeof state.meta[endpoint] === 'function' ? state.meta[endpoint]() : state.meta[endpoint];
      const meta = { ...(endpointMeta || {}), ...(endpoint === 'items' && state.itemsRev ? { itemsRev: state.itemsRev } : {}) };
      const withMeta = (body, extra = meta) => (Object.keys(extra).length ? { ...body, meta: extra } : body);
      const override = state.reply?.[endpoint];
      if (override) {
        const status = override.status || 200;
        // override.extra adds top-level fields to an error answer (e.g. maxChars with code TTS_TOO_LONG).
        return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(withMeta(status >= 400 ? { error: true, status, message: 'Fixture failure', ...(override.code ? { code: override.code } : {}), ...(override.extra || {}) } : { error: false, status, data: override.data }, override.meta || meta)) });
      }
      let data = {};
      if (url.pathname.endsWith('/overlay-status')) data = { connected: state.connected, ...(state.itemsRev ? { itemsRev: state.itemsRev } : {}) };
      else if (url.pathname.endsWith('/tts-check')) data = state.ttsVerdict || { allowed: true };
      else if (url.pathname.endsWith('/me')) data = state.shared ? { identityShared: true, inventory } : { identityShared: false, inventory: null };
      else if (url.pathname.endsWith('/items')) data = state.items;
      else if (url.pathname.endsWith('/purchase') && state.purchaseStatus !== 200) {
        return route.fulfill({ status: state.purchaseStatus, contentType: 'application/json', body: JSON.stringify(withMeta({ error: true, status: state.purchaseStatus, message: 'Fixture failure' })) });
      } else if (url.pathname.endsWith('/purchase') || url.pathname.endsWith('/use-credit') || url.pathname.endsWith('/redeem')) data = (url.pathname.endsWith('/purchase') && state.purchaseData) || { queued: true };
      // A paid answer held while the account changes; it still carries the pause it was issued with.
      if (endpoint === 'purchase' && state.holdNextPurchase) {
        state.holdNextPurchase = false;
        await new Promise(resolve => { state.releasePurchase = resolve; });
      }
      if (url.pathname.endsWith('/me') && state.holdNextMe) {
        state.holdNextMe = false;
        await new Promise(resolve => { state.releaseMe = resolve; });
      }
      // Held with the list and revision it read, like a slow server.
      if (endpoint === 'items' && state.holdNextItems) {
        state.holdNextItems = false;
        await new Promise(resolve => { state.releaseItems = resolve; });
      }
      // state.hold[endpoint] = true holds that endpoint's next answer (its meta already read, like a server that
      // answered from what it knew then) until state.release[endpoint]() is called.
      if (state.hold?.[endpoint]) {
        delete state.hold[endpoint];
        await new Promise(resolve => { state.release = { ...(state.release || {}), [endpoint]: resolve }; });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(withMeta({ error: false, data })) });
    }
    if (url.origin === new URL(base).origin && !url.pathname.startsWith('/assets/')) {
      const response = await route.fetch();
      return route.fulfill({ response, headers: { ...response.headers(), 'content-security-policy': TWITCH_CSP } });
    }
    // The production extension backend and site must never be reached from a check.
    if (/(^|\.)domdimabot\.com$/.test(url.hostname)) escapedRequests.push(url.href);
    if (url.pathname.endsWith('.png')) return route.fulfill({ status: 200, contentType: 'image/png', body: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9ZQmcAAAAASUVORK5CYII=', 'base64') });
    return route.fulfill({ status: 200, contentType: 'text/javascript', body: '' });
  });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  await page.goto(`${base}/${file}${query}`);
  await page.waitForFunction(() => typeof window.authorize === 'function');
  await page.evaluate(({ userId, token }) => window.authorize({ token, channelId: '999983', userId }), { userId, token });
  await page.locator('.price-btn, #empty-state:not([hidden])').first().waitFor();
  await page.waitForFunction(() => overlayChecked);
  const setConnected = async (value) => { state.connected = value; await page.evaluate(() => refreshOverlayStatus()); };
  const setShared = async (value) => { state.shared = value; await page.evaluate(() => refreshMe()); };
  return { context, page, state, errors, setConnected, setShared };
}
const fixtureItems = [
  { id: 'item-1', name: 'Fixture audio', category: 'audio', bitsPrice: 5, sku: 'bits5', description: 'Test purchase', mediaType: 'audio', durationMs: 1000, channelName: 'FixtureChannel', createdAt: new Date(Date.now() - day).toISOString() },
  { id: 'item-2', name: 'Fixture voice', category: 'tts', bitsPrice: 20, sku: 'bits20', description: 'Say anything', mediaType: 'audio', tts: { mode: 'custom' }, channelName: 'FixtureChannel' },
  { id: 'item-3', name: 'Fixture image', category: 'gif', bitsPrice: 0, sku: 'dimafx_free', description: 'Free one', mediaType: 'gif', thumbnailUrl: 'https://fixture.test/thumb.png', mediaUrl: 'https://fixture.test/thumb.png', channelName: 'FixtureChannel' },
];
// Per-item custom voice message limit (tts.maxChars, whole number 1–500; absent or invalid: the old 280). Run alone with
// DIMAFX_CLIENT_ONLY=tts-limit (same SAAS_DIMAFX_PREVIEW_URL loopback copy); the full run includes it.
async function ttsLimitCases() {
  const voice = (id, maxChars, extra = {}) => ({ ...fixtureItems[1], id, name: `Voice ${id}`, tts: { mode: 'custom', ...(maxChars === undefined ? {} : { maxChars }) }, ...extra });
  const sheetState = (page) => page.evaluate(() => {
    const input = document.getElementById('tts-text-input');
    const hint = document.getElementById('tts-limit-hint');
    return {
      max: input.maxLength, value: input.value, invalid: input.getAttribute('aria-invalid'),
      visible: document.querySelector('#tts-char-count [aria-hidden="true"]').textContent,
      spoken: document.querySelector('#tts-char-count .fx-sr').textContent,
      hint: hint.hidden ? '' : hint.textContent, warnCount: document.getElementById('tts-char-count').classList.contains('fx-hint--warn'),
      bits: document.querySelector('.drawer-buy-btn.bits')?.disabled, credits: document.querySelector('.drawer-buy-btn.credits')?.disabled,
      actions: document.querySelector('.drawer-actions').innerText, live: document.getElementById('fx-bits-live').textContent,
    };
  });
  const describedBy = (page) => page.evaluate(() => document.getElementById('tts-text-input').getAttribute('aria-describedby'));
  const waitFor = async (page, test) => { for (let i = 0; i < 150 && !test(); i++) await page.waitForTimeout(20); assert.ok(test()); };

  // Legacy and invalid limits fall back to 280; valid ones set maxlength and the counter (visible and spoken).
  {
    const items = [voice('legacy', undefined), voice('zero', 0), voice('big', 501), voice('frac', 12.5), voice('text', '50'), voice('one', 1), voice('cap', 500)];
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items, balance: 50 });
    await setConnected(true);
    for (const [id, max] of [['legacy', 280], ['zero', 280], ['big', 280], ['frac', 280], ['text', 280], ['one', 1], ['cap', 500]]) {
      await page.evaluate((itemID) => openDrawerById(itemID), id);
      const sheet = await sheetState(page);
      assert.equal(sheet.max, max, `${id}: maxlength ${max}`);
      assert.equal(sheet.visible, `0 / ${max}`, `${id}: counter`);
      assert.equal(sheet.spoken, max === 1 ? '0 of 1 character' : `0 of ${max} characters`, `${id}: spoken counter`);
      await page.evaluate(() => closeDrawer());
    }
    assert.deepEqual(errors, [], `limit fallback errors: ${errors}`);
    await context.close();
  }

  // A limit edited while the sheet is open: the box follows it, an over-long draft is never cut, is marked and blocks
  // every way to use it before any check, Bits window, credits or free play; shortening or a higher limit frees it.
  for (const theme of ['dark', 'light']) {
    for (const [file, viewport] of [['panel.html', { width: 318, height: 500 }], ['mobile.html', { width: 390, height: 844 }]]) {
      const label = `${file}@${viewport.width} ${theme}`;
      const items = [voice('v40', 40), voice('vfree', 40, { bitsPrice: 0, sku: 'dimafx_free' })];
      const { context, page, state, errors, setConnected } = await openStore({ file, viewport, theme, items, balance: 50, itemsRev: 'l1' });
      const change = async (rev, update) => { state.items = update(state.items); state.itemsRev = rev; await setConnected(true); };
      await setConnected(true);
      await page.evaluate(() => openDrawerById('v40'));
      assert.deepEqual((await describedBy(page)).split(' '), ['tts-char-count', 'tts-limit-hint'], `${label}: counter and warning describe the box`);
      const typed = 'x'.repeat(30);
      // Typing past the limit stops at it (maxlength), as before.
      await page.locator('#tts-text-input').fill(typed);
      await page.locator('#tts-text-input').press('End');
      await page.keyboard.type('y'.repeat(15));
      let sheet = await sheetState(page);
      assert.equal(sheet.value.length, 40, `${label}: typing stops at 40`);
      assert.equal(sheet.visible, '40 / 40');
      assert.equal(sheet.invalid, null);
      await page.locator('#tts-text-input').fill(typed);
      await change('l2', list => list.map(item => ({ ...item, tts: { ...item.tts, maxChars: 10 } })));
      await page.waitForFunction(() => document.getElementById('tts-text-input').maxLength === 10);
      await page.waitForFunction(() => /up to 10 characters/.test(document.getElementById('fx-bits-live').textContent));
      sheet = await sheetState(page);
      assert.equal(sheet.value, typed, `${label}: draft never cut when the limit goes down`);
      assert.equal(sheet.invalid, 'true', `${label}: over-long box marked invalid`);
      assert.equal(sheet.visible, '30 / 10');
      assert.equal(sheet.warnCount, true, `${label}: counter in warning color`);
      assert.equal(sheet.hint, 'Your message is 20 characters too long. This item takes up to 10.', `${label}: says how much to cut`);
      assert.match(sheet.live, /This item now takes messages up to 10 characters\. Your message is 20 characters too long/, `${label}: limit change announced`);
      assert.equal(sheet.bits, true, `${label}: Bits off while too long`);
      assert.equal(sheet.credits, true, `${label}: credits off while too long`);
      assert.match(sheet.actions, /Shorten your message above to play it\./);
      await noOverflow(page, `${label} too long`);
      await axe(page, `${label} message too long`);
      // Direct calls (a stale button, the tap-again continuation) are refused before any request.
      const before = state.requests.length;
      await page.evaluate(() => buyWithBits(selectedItem, 'use_now'));
      await page.evaluate(() => buyWithCredits(selectedItem, 'use_now'));
      await page.evaluate(() => { bitsContinuation = { item: selectedItem, action: 'use_now', ttsText: getTtsInputText(), channelID, version: authorizationVersion, at: Date.now() }; });
      assert.equal(await page.evaluate(() => continuationFor(selectedItem, 'use_now')), false, `${label}: no tap-again offer for a too-long message`);
      await page.evaluate(() => { bitsContinuation = null; });
      assert.equal(state.requests.slice(before).filter(r => /tts-check|use-credit|purchase/.test(r.path)).length, 0, `${label}: nothing sent for a too-long message`);
      assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${label}: no Bits window`);
      assert.equal(await page.locator('#toast-desc').innerText(), 'Your message is 20 characters too long. This item takes up to 10.');
      assert.equal(await page.locator('#tts-text-input').inputValue(), typed, `${label}: draft kept after the refusal`);
      // Shortening frees it.
      await page.locator('#tts-text-input').fill('hi chat');
      sheet = await sheetState(page);
      assert.equal(sheet.invalid, null);
      assert.equal(sheet.hint, '');
      assert.equal(sheet.bits, false, `${label}: Bits back once it fits`);
      // A higher limit while open is announced too, and maxlength follows it.
      await page.locator('#tts-text-input').fill('x'.repeat(10));
      await change('l3', list => list.map(item => ({ ...item, tts: { ...item.tts, maxChars: 120 } })));
      await page.waitForFunction(() => /up to 120 characters/.test(document.getElementById('fx-bits-live').textContent));
      sheet = await sheetState(page);
      assert.equal(sheet.max, 120);
      assert.equal(sheet.visible, '10 / 120');
      await page.locator('.drawer-buy-btn.bits').click();
      await page.waitForFunction(() => window.bitsCalls === 1);
      assert.equal(JSON.parse(state.requests.find(r => r.path.endsWith('/items/v40/tts-check')).body).ttsText, 'x'.repeat(10), `${label}: a fitting message goes to the check`);
      await page.evaluate(() => window.cancelTransaction());
      await page.waitForFunction(() => !pendingBitsPurchase);
      // Free voice item: the limit goes down during the message check, so the play stops before /purchase.
      await page.evaluate(() => closeDrawer());
      await page.evaluate(() => openDrawerById('vfree'));
      await page.locator('#tts-text-input').fill('free message 20 char');
      state.hold = { 'tts-check': true };
      const freeTap = page.evaluate(() => triggerFreeItem(selectedItem, 'use_now'));
      await waitFor(page, () => Boolean(state.release?.['tts-check']));
      state.items = state.items.map(item => ({ ...item, tts: { ...item.tts, maxChars: 8 } }));
      state.itemsRev = 'l4';
      await page.evaluate(() => noteItemsRev('l4'));
      await page.waitForFunction(() => document.getElementById('tts-text-input').maxLength === 8);
      state.release['tts-check']();
      await freeTap;
      await page.waitForFunction(() => !actionInFlight);
      assert.equal(state.requests.filter(r => r.path.endsWith('/items/vfree/purchase')).length, 0, `${label}: a limit lowered during the check stops the free play`);
      assert.equal(await page.locator('#tts-text-input').inputValue(), 'free message 20 char', `${label}: free draft kept`);
      assert.deepEqual(errors, [], `${label}: errors ${errors}`);
      assert.deepEqual(await page.evaluate(() => window.cspViolations), [], `${label}: Twitch CSP violations`);
      await context.close();
    }
  }

  // A draft stashed while the box is hidden comes back whole even when the limit went down meanwhile.
  {
    const { context, page, state, errors, setConnected, setShared } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: [voice('v40', 40)], balance: 50, itemsRev: 's1' });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('v40'));
    await page.locator('#tts-text-input').fill('a stashed message of 31 chars..');
    await page.evaluate(() => { identityShared = false; syncTtsInput(false); });
    assert.equal(await page.evaluate(() => draftStash?.text), 'a stashed message of 31 chars..', 'draft stashed');
    state.items = state.items.map(item => ({ ...item, tts: { ...item.tts, maxChars: 12 } }));
    state.itemsRev = 's2';
    await page.evaluate(() => noteItemsRev('s2'));
    await page.waitForFunction(() => products[0].tts.maxChars === 12);
    await setShared(true);
    await page.waitForFunction(() => identityShared && document.getElementById('tts-text-input').value.length > 0);
    const sheet = await sheetState(page);
    assert.equal(sheet.value, 'a stashed message of 31 chars..', 'restored draft not cut');
    assert.equal(sheet.max, 12);
    assert.equal(sheet.invalid, 'true');
    assert.equal(sheet.hint, 'Your message is 19 characters too long. This item takes up to 12.');
    assert.equal(sheet.bits, true, 'restored over-long draft cannot be used');
    assert.deepEqual(errors, [], `stash errors: ${errors}`);
    await context.close();
  }

  // Stale list: the server answers 400 TTS_TOO_LONG (with or without maxChars). Nothing is used, the draft stays, the
  // list is read again, and a named limit applies at once until a new list changes that item's limit. EN and es-MX.
  for (const lang of ['en', 'es']) {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, query: `?language=${lang}`, items: [voice('v120', 120)], balance: 50, itemsRev: 't1' });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('v120'));
    await page.locator('#tts-text-input').fill('this message has 30 characters');
    state.reply = { 'tts-check': { status: 400, code: 'TTS_TOO_LONG', extra: { maxChars: 20 } } };
    const reads = () => state.requests.filter(r => r.path.endsWith('/items')).length;
    const readsBefore = reads();
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${lang}: stale limit never opens checkout`);
    assert.equal(await page.locator('#toast-desc').innerText(), lang === 'en'
      ? 'This item now takes messages up to 20 characters. Shorten yours and try again.'
      : 'Este artículo ahora acepta mensajes de hasta 20 caracteres. Acorta el tuyo e intenta de nuevo.', `${lang}: localized stale answer`);
    await waitFor(page, () => reads() > readsBefore);
    let sheet = await sheetState(page);
    assert.equal(sheet.value, 'this message has 30 characters', `${lang}: draft kept`);
    assert.equal(sheet.max, 20, `${lang}: named limit used at once`);
    assert.equal(sheet.invalid, 'true');
    assert.equal(sheet.spoken, lang === 'en' ? '30 of 20 characters' : '30 de 20 caracteres');
    assert.equal(sheet.hint, lang === 'en' ? 'Your message is 10 characters too long. This item takes up to 20.' : 'A tu mensaje le sobran 10 caracteres. Este artículo acepta hasta 20.');
    assert.equal(sheet.credits, true, `${lang}: credits off`);
    await axe(page, `${lang} stale limit`);
    // The streamer reverted the lower limit while the first refresh was in flight.
    state.itemsRev = 'reverted';
    await page.evaluate(() => noteItemsRev('reverted'));
    await page.waitForFunction(() => document.getElementById('tts-text-input').maxLength === 120);
    // A new list that changes the item's limit replaces the server's answer.
    state.reply = null;
    state.items = state.items.map(item => ({ ...item, tts: { ...item.tts, maxChars: 200 } }));
    state.itemsRev = 't2';
    await page.evaluate(() => noteItemsRev('t2'));
    await page.waitForFunction(() => document.getElementById('tts-text-input').maxLength === 200);
    assert.equal(await page.evaluate(() => serverTtsLimits.size), 0, `${lang}: answered limit dropped once the list changes it`);
    sheet = await sheetState(page);
    assert.equal(sheet.invalid, null, `${lang}: fits again`);
    // Without maxChars (credits): the generic wording, still nothing used and the list read again.
    state.reply = { 'use-credit': { status: 400, code: 'TTS_TOO_LONG' } };
    const readsBeforeCredits = reads();
    await page.locator('.drawer-buy-btn.credits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.locator('#toast-desc').innerText(), lang === 'en'
      ? 'Your message is longer than this item takes now. Shorten it and try again.'
      : 'Tu mensaje es más largo de lo que este artículo acepta ahora. Acórtalo e intenta de nuevo.', `${lang}: generic stale wording`);
    await waitFor(page, () => reads() > readsBeforeCredits);
    assert.equal(await page.locator('#tts-text-input').inputValue(), 'this message has 30 characters', `${lang}: draft kept after use-credit`);
    assert.equal(await page.evaluate(() => document.getElementById('preview-drawer').classList.contains('open')), true, `${lang}: sheet stays open`);
    assert.deepEqual(errors, [], `${lang}: errors ${errors}`);
    await context.close();
  }
}
const ONLY = process.env.DIMAFX_CLIENT_ONLY || '';
assert.ok(['', 'tts-limit'].includes(ONLY), 'DIMAFX_CLIENT_ONLY must be empty or tts-limit');
try {
  if (ONLY === 'tts-limit') {
    await ttsLimitCases();
    assert.deepEqual(escapedRequests, [], 'no request reached domdimabot.com');
    console.log('PASS (tts-limit only): per-item tts.maxChars (legacy/invalid 280, 1 and 500), dynamic maxlength + visible/spoken counter, limit edits while the sheet is open (announced, draft never cut, aria-invalid + how much to cut, Bits/credits/free/continuation refused before any request, shortening or a higher limit frees it), limit lowered during the message check, stashed draft restored whole, stale 400 TTS_TOO_LONG with and without maxChars (nothing used, draft kept, list re-read, named limit until the list changes it) in en/es-MX, axe + overflow in dark/light at 318/390');
  } else {
  // Purchase gating and checkout preflight on both entry points (the original contract).
  for (const [file, viewport] of [['panel.html', { width: 318, height: 500 }], ['mobile.html', { width: 390, height: 844 }]]) {
    const { context, page, state, errors, setConnected } = await openStore({ file, viewport, items: fixtureItems.slice(0, 1) });
    assert.equal(await page.locator('.price-btn').isDisabled(), true, 'offline card purchase disabled');
    assert.match(await page.locator('#dimafx-connection-status').innerText(), /paused.*FixtureChannel.*no bits will be used/i, 'offline status explains consequence');
    await page.locator('.card-title').click();
    assert.equal(await page.locator('.drawer-buy-btn.bits').isDisabled(), true, 'offline drawer purchase disabled');
    assert.equal(await page.locator('.drawer-buy-btn.credits').isDisabled(), true, 'offline credit purchase disabled');
    await setConnected(true);
    assert.equal(await page.locator('#fx-live-label').innerText(), 'On stream');
    assert.equal(await page.locator('.drawer-buy-btn.bits').isEnabled(), true);
    // Lose connectivity after rendering the enabled button, before checkout.
    state.connected = false;
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, 'fresh preflight prevents Twitch charge');
    await setConnected(true);
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    // Another viewer's broadcast transaction must not complete this viewer's checkout.
    await page.evaluate(() => window.completeTransaction(window.tx('someone-else', { initiator: 'other' })));
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase')).length, 0, 'other viewer transaction ignored');
    await page.evaluate(() => window.completeTransaction(window.tx('fixture-tx')));
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase')).length, 1, 'online purchase completes once');
    const paid = JSON.parse(state.requests.find(r => r.path.endsWith('/purchase')).body);
    assert.equal(paid.transactionID, 'fixture-tx', 'Twitch transactionID passed through');
    assert.equal(paid.transactionReceipt, 'receipt.fixture-tx.sig', 'signed receipt passed through');
    assert.equal(await page.evaluate(() => window.idShareCalls), 0, 'no identity prompt without a tap');
    await noOverflow(page, file);
    await page.screenshot({ path: `/tmp/dimafx-${file}.png` });
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Store browsing, credits double-tap, custom voice message, saved items, a11y and themes.
  for (const theme of ['dark', 'light']) {
    for (const [file, viewport] of [['panel.html', { width: 318, height: 500 }], ['mobile.html', { width: 320, height: 640 }], ['mobile.html', { width: 390, height: 844 }]]) {
      const label = `${file}@${viewport.width} ${theme}`;
      const { context, page, state, errors, setConnected } = await openStore({
        file, viewport, theme, items: fixtureItems, balance: 50,
        config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' },
        owned: [{ channelExtensionItemID: 'item-1', quantity: 2 }],
      });
      await setConnected(true);
      await page.waitForFunction((dark) => document.documentElement.classList.contains('dark') === dark, theme === 'dark');
      assert.equal(await page.locator('.fx-filter').count(), 4, `${label}: type chips with All`);
      await page.locator('.fx-filter', { hasText: 'Voice' }).click();
      assert.equal(await page.locator('.fx-tile').count(), 1, `${label}: filter narrows list`);
      await page.locator('.fx-filter', { hasText: 'All' }).click();
      assert.equal(await page.locator('.fx-tile').count(), 3);
      assert.equal(await page.locator('#fx-saved-count').innerText(), '2', `${label}: saved badge`);
      await noOverflow(page, label);
      await axe(page, `${label} store`);

      // One tap never spends credits: the first tap asks, the second pays.
      const creditsBtn = page.locator('.fx-tile[data-id="item-1"] .price-btn');
      assert.match(await creditsBtn.innerText(), /5 credits/);
      await creditsBtn.click();
      assert.match(await creditsBtn.innerText(), /Use 5\?/, `${label}: credits confirm step`);
      assert.equal(state.requests.filter(r => r.path.endsWith('/use-credit')).length, 0, `${label}: first tap spends nothing`);
      await creditsBtn.click();
      await page.waitForFunction(() => !actionInFlight);
      assert.equal(state.requests.filter(r => r.path.endsWith('/use-credit')).length, 1, `${label}: second tap pays with credits`);

      // Custom voice message: tile opens the sheet, Bits disabled until text, no save option.
      await page.locator('.fx-tile[data-id="item-2"] .price-btn').click();
      await page.locator('#preview-drawer.open').waitFor();
      assert.equal(await page.locator('.drawer-actions input[value="save"]').count(), 0, `${label}: custom voice can't be saved`);
      assert.equal(await page.locator('.drawer-buy-btn.bits').isDisabled(), true, `${label}: needs message`);
      await page.locator('#tts-text-input').fill('hello chat');
      assert.equal(await page.locator('.drawer-buy-btn.bits').isEnabled(), true);
      await noOverflow(page, `${label} sheet`);
      await axe(page, `${label} sheet`);
      await page.locator('.drawer-buy-btn.bits').click();
      await page.waitForFunction(() => window.bitsCalls === 1);
      await page.evaluate(() => window.completeTransaction(window.tx('tts-tx')));
      await page.waitForFunction(() => !actionInFlight);
      const ttsPurchase = state.requests.find(r => r.path.endsWith('/items/item-2/purchase'));
      assert.equal(JSON.parse(ttsPurchase.body).ttsText, 'hello chat', `${label}: message passed through`);
      await page.waitForFunction(() => !document.querySelector('#preview-drawer').classList.contains('open'));

      // Escape closes the sheet.
      await page.locator('.fx-tile[data-id="item-3"] .card-title').click();
      await page.locator('#preview-drawer.open').waitFor();
      await page.keyboard.press('Escape');
      await page.waitForFunction(() => !document.querySelector('#preview-drawer').classList.contains('open'));

      // Saved tab plays an owned item.
      await page.locator('.nav-tab').nth(1).click();
      await page.locator('.btn-use-item').click();
      await page.waitForFunction(() => !actionInFlight);
      assert.equal(state.requests.filter(r => r.path.endsWith('/items/item-1/redeem')).length, 1, `${label}: redeem saved`);
      await axe(page, `${label} saved`);
      await page.locator('.nav-tab').nth(2).click();
      await axe(page, `${label} settings`);
      await noOverflow(page, `${label} settings`);
      assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
      await context.close();
    }
  }

  // Without a shared Twitch ID: no saving, a clear way to share, Spanish copy from Twitch's ?language.
  {
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, query: '?language=es', shared: false, items: fixtureItems });
    await setConnected(true);
    assert.equal(await page.locator('.nav-tab').first().innerText(), 'Efectos', 'Spanish nav');
    assert.equal(await page.locator('.nav-tab').nth(2).innerText(), 'Configuración', 'es-MX settings label');
    assert.match(await page.locator('#fx-store-title').innerText(), /stream de FixtureChannel/);
    await page.locator('.fx-tile[data-id="item-1"] .card-title').click();
    assert.equal(await page.locator('.drawer-actions input[value="save"]').isDisabled(), true, 'save needs identity');
    assert.equal(await page.locator('.drawer-buy-btn.credits').count(), 0, 'no credits without identity');
    await page.locator('.drawer-actions .fx-link').click();
    assert.ok(await page.evaluate(() => window.idShareCalls >= 1), 'share link requests identity');
    await axe(page, 'es no-id sheet');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Custom content requires identity; normal and streamer-written voice items stay available.
  for (const theme of ['dark', 'light']) {
    for (const [file, viewport] of [['panel.html', { width: 318, height: 500 }], ['mobile.html', { width: 320, height: 640 }], ['mobile.html', { width: 390, height: 844 }]]) {
      const label = `${file}@${viewport.width} ${theme} no-id custom`;
      const fixed = { ...fixtureItems[1], id: 'fixed-voice', name: 'Streamer message', tts: { mode: 'fixed', text: 'Chosen by the streamer' } };
      const freeCustom = { ...fixtureItems[1], id: 'custom-free', bitsPrice: 0, sku: 'dimafx_free' };
      const missingMode = { ...fixtureItems[1], id: 'legacy-voice', tts: null };
      const { context, page, state, errors, setConnected, setShared } = await openStore({
        file, viewport, theme, shared: false, query: '?language=es', items: [...fixtureItems, fixed, freeCustom, missingMode],
      });
      await setConnected(true);
      await page.locator('.fx-tile[data-id="item-2"] .price-btn').click();
      await page.locator('#preview-drawer.open').waitFor();
      assert.equal(await page.locator('#tts-input-wrap').isHidden(), true, `${label}: custom input hidden`);
      assert.equal(await page.locator('#tts-text-input').isDisabled(), true, `${label}: custom input disabled`);
      assert.equal(await page.locator('.drawer-buy-btn').count(), 0, `${label}: no custom payment button`);
      assert.match(await page.locator('.drawer-actions').innerText(), /Comparte tu ID.*contenido propio/, `${label}: localized restriction`);
      await page.locator('.drawer-actions button').click();
      assert.ok(await page.evaluate(() => window.idShareCalls >= 1), `${label}: share prompt works`);
      await noOverflow(page, label);
      await axe(page, label);
      await page.screenshot({ path: `/tmp/dimafx-identity-${file}-${viewport.width}-${theme}.png` });

      // Direct callers and stale payment callbacks must not bypass the sheet.
      await page.evaluate(async () => {
        const item = products.find(item => item.id === 'item-2');
        document.getElementById('tts-text-input').value = 'unshared input';
        await buyWithBits(item, 'use_now');
        await buyWithCredits(item, 'use_now');
        await triggerFreeItem(products.find(item => item.id === 'custom-free'));
        await redeemSaved(item.id);
        await completeBitsPurchase(item, 'use_now', window.tx('stale-callback'), 'unshared input');
      });
      assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${label}: no Twitch checkout`);
      // A completion callback means Bits were already used: its receipt is still sent (the server makes it good),
      // but the unshared viewer's text never leaves the device.
      const directPosts = state.requests.filter(r => r.method === 'POST' && !r.path.endsWith('/tts-check'));
      assert.equal(directPosts.length, 1, `${label}: only the paid completion is sent`);
      assert.equal(JSON.parse(directPosts[0].body).ttsText, undefined, `${label}: no unshared text`);
      assert.equal(JSON.parse(directPosts[0].body).transactionReceipt, 'receipt.stale-callback.sig', `${label}: receipt kept`);
      state.requests.length = 0;
      assert.equal(await page.evaluate(() => actionInFlight), false, `${label}: rejected callback releases action`);

      // An identity opt-in updates an already open sheet and permits custom TTS.
      // (The paid completion above closed the sheet, as any successful completion does; reopen it.)
      await page.waitForFunction(() => document.querySelector('#preview-drawer').hidden);
      await page.evaluate(() => openDrawerById('item-2'));
      await page.locator('#preview-drawer.open').waitFor();
      await setShared(true);
      assert.equal(await page.locator('#tts-input-wrap').isVisible(), true, `${label}: opt-in unlocks current sheet`);
      await page.locator('#tts-text-input').fill('shared message');
      await page.locator('.drawer-buy-btn.bits').click();
      await page.waitForFunction(() => window.bitsCalls === 1);
      // Revoke identity during Twitch checkout; completion cannot submit the captured message.
      await setShared(false);
      assert.equal(await page.locator('#tts-input-wrap').isHidden(), true, `${label}: revocation hides input`);
      assert.equal(await page.locator('#tts-text-input').inputValue(), '', `${label}: revocation clears draft`);
      await page.evaluate(() => window.completeTransaction(window.tx('revoked-checkout')));
      await page.waitForFunction(() => !actionInFlight);
      const revoked = state.requests.filter(r => r.method === 'POST' && r.path.endsWith('/purchase'));
      assert.equal(revoked.length, 1, `${label}: paid receipt is never dropped`);
      assert.equal(JSON.parse(revoked[0].body).ttsText, undefined, `${label}: revoked identity sends no text`);
      state.requests.length = 0;

      await page.evaluate(() => closeDrawer());
      for (const id of ['custom-free', 'legacy-voice']) {
        await page.evaluate(id => openDrawerById(id), id);
        assert.equal(await page.locator('#tts-input-wrap').isHidden(), true, `${label}: ${id} no input`);
        assert.equal(await page.locator('.drawer-buy-btn').count(), 0, `${label}: ${id} no checkout`);
      }
      await page.evaluate(() => closeDrawer());
      // Fixed TTS can be purchased without identity, and carries no viewer text.
      await page.evaluate(() => openDrawerById('fixed-voice'));
      assert.equal(await page.locator('#tts-input-wrap').isHidden(), true, `${label}: fixed voice has no editor`);
      assert.equal(await page.locator('.drawer-buy-btn.bits').isEnabled(), true, `${label}: fixed voice allowed`);
      await page.locator('.drawer-buy-btn.bits').click();
      await page.waitForFunction(() => window.bitsCalls === 2);
      await page.evaluate(() => window.completeTransaction(window.tx('fixed-voice')));
      await page.waitForFunction(() => !actionInFlight);
      const fixedPurchase = state.requests.find(r => r.path.endsWith('/fixed-voice/purchase'));
      assert.ok(fixedPurchase, `${label}: fixed voice fulfilled`);
      assert.equal(JSON.parse(fixedPurchase.body).ttsText, undefined, `${label}: no text override on fixed TTS`);
      await page.evaluate(() => triggerFreeItem(products.find(item => item.id === 'item-3')));
      assert.ok(state.requests.find(r => r.path.endsWith('/item-3/purchase')), `${label}: normal free item allowed`);
      assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
      await context.close();
    }
  }

  // A response issued under an older Twitch authorization cannot restore revoked identity.
  {
    const { context, page, state, errors, setConnected } = await openStore({
      file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems, shared: true,
    });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('old identity draft');
    for (const request of ['refreshMe', 'loadStore']) {
      state.shared = true;
      await page.evaluate(() => refreshMe());
      state.holdNextMe = true;
      await page.evaluate(request => { window.oldIdentityRequest = window[request](); }, request);
      // The mock holds exactly the first /me response after it captured shared=true.
      for (let attempts = 0; !state.releaseMe && attempts < 100; attempts++) await new Promise(resolve => setTimeout(resolve, 10));
      assert.equal(typeof state.releaseMe, 'function', `${request}: fixture captured the old response`);
      state.shared = false;
      await page.evaluate(request => window.authorize({ token: `revoked-${request}`, channelId: '999983' }), request);
      state.releaseMe();
      state.releaseMe = null;
      await page.evaluate(() => window.oldIdentityRequest);
      assert.equal(await page.evaluate(() => identityShared), false, `${request}: old response cannot restore identity`);
      assert.equal(await page.locator('#tts-input-wrap').isHidden(), true, `${request}: custom input stays hidden`);
      assert.equal(await page.locator('.drawer-buy-btn').count(), 0, `${request}: custom checkout stays blocked`);
    }
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Twitch re-authorizes the same viewer around a Bits checkout: no shimmer and no redraw (the same tile nodes), and the
  // filter, scroll, focus, typed message and running checkout stay while the new token's /me is read; actions wait for
  // it. The paid answer's meta.cooldowns pause this viewer. A revocation for the same viewer clears private data; another
  // account starts from a cleared, fail-closed state (shimmer, no identity, no draft) and never gets another viewer's
  // pause, even from an answer that arrives after the switch; a reload gets the pause back from /me, for its viewer only.
  {
    const items = [...fixtureItems, ...Array.from({ length: 10 }, (_, i) => ({ ...fixtureItems[0], id: `extra-${i}`, name: `Extra ${i}` }))];
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items, balance: 0, itemsRev: 'r1' });
    const pause = (scope, remainingMs) => ({ cooldowns: [{ scope, durationMs: remainingMs, remainingMs }] });
    const authorize = (token, userId) => page.evaluate(({ token, userId }) => { window.authorize({ token, channelId: '999983', userId }); }, { token, userId });
    const settled = () => page.evaluate(async () => { await waitForIdentity(); });
    const held = async (name) => {
      for (let i = 0; !state[name] && i < 150; i++) await page.waitForTimeout(10);
      assert.equal(typeof state[name], 'function', `${name}: request held`);
      return () => { state[name](); state[name] = null; };
    };
    const cooling = (id) => page.locator(`.fx-tile[data-id="${id}"] .price-btn.is-cooling`).count();
    await setConnected(true);
    await page.evaluate(() => {
      window.shimmerSeen = false;
      const loader = document.getElementById('skeleton-loader');
      new MutationObserver(() => { if (loader.classList.contains('active')) window.shimmerSeen = true; }).observe(loader, { attributes: true });
    });
    await page.locator('.fx-filter', { hasText: 'Sounds' }).click();
    const scrollTop = await page.evaluate(() => { const view = document.getElementById('media-grid').closest('.fx-view'); view.scrollTop = 160; return view.scrollTop; });
    assert.ok(scrollTop > 0, 'the store scrolls');
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('checkout draft');
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => { window.probeTile = document.querySelector('.fx-tile[data-id="item-1"]'); window.probeFocus = document.activeElement; });
    const snapshot = () => page.evaluate(() => ({
      shimmer: window.shimmerSeen,
      sameTile: document.querySelector('.fx-tile[data-id="item-1"]') === window.probeTile,
      sameFocus: document.activeElement === window.probeFocus,
      scrollTop: document.getElementById('media-grid').closest('.fx-view').scrollTop,
      filter: document.querySelector('.fx-filter[aria-pressed="true"]')?.dataset.kind,
      draft: document.getElementById('tts-text-input').value,
      draftShown: !document.getElementById('tts-input-wrap').hidden,
      open: document.getElementById('preview-drawer').classList.contains('open'),
      checkout: pendingBitsPurchase?.item.id || null,
    }));
    const expected = { shimmer: false, sameTile: true, sameFocus: true, scrollTop, filter: 'audio', draft: 'checkout draft', draftShown: true, open: true, checkout: 'item-2' };
    const meFrom = state.requests.filter(r => r.path.endsWith('/me')).length;
    state.holdNextMe = true;
    await authorize('refreshed-checkout', 'U-fixture-viewer');
    const releaseMe = await held('releaseMe');
    assert.deepEqual(await snapshot(), expected, 'same-viewer reauth: nothing moves while /me is read again');
    // The opaque ID survives a revocation, so identity is cleared (fail closed) while the page still shows it.
    assert.deepEqual(await page.evaluate(() => ({ shared: identityShared, inventory, pending: identityPending })), { shared: false, inventory: null, pending: true }, 'identity fails closed while /me is pending');
    await page.evaluate(() => { window.gate = 'waiting'; requireOverlayConnected().then(() => { window.gate = 'done'; }, () => { window.gate = 'failed'; }); });
    await page.waitForTimeout(100);
    assert.equal(await page.evaluate(() => window.gate), 'waiting', "actions wait for the new token's identity");
    releaseMe();
    await page.waitForFunction(() => window.gate === 'done');
    await settled();
    assert.deepEqual(await snapshot(), expected, 'same-viewer reauth: nothing moves after /me answers');
    assert.equal(await page.evaluate(() => identityShared && inventory !== null), true, 'verified identity is back');
    assert.equal(state.requests.filter(r => r.path.endsWith('/me'))[meFrom]?.auth, 'Bearer refreshed-checkout', '/me read again with the new token');
    // The paid answer carries the viewer's pause (the server's standard meta.cooldowns).
    state.meta.purchase = pause('viewer', 9000);
    await page.evaluate(() => window.completeTransaction(window.tx('reauth-tx')));
    await page.waitForFunction(() => !actionInFlight);
    delete state.meta.purchase;
    const paid = state.requests.find(r => r.path.endsWith('/items/item-2/purchase'));
    assert.equal(paid.auth, 'Bearer refreshed-checkout', 'paid completion uses the new token');
    assert.equal(JSON.parse(paid.body).ttsText, 'checkout draft', 'paid message kept through the reauth');
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    // Something drawn from the cleared state while /me is pending is drawn again from the same answer.
    state.holdNextMe = true;
    await authorize('redraw', 'U-fixture-viewer');
    const releaseRedraw = await held('releaseMe');
    await page.evaluate(() => renderInventory());
    assert.equal(await page.locator('#inventory-list [data-action="share"]').count(), 1, 'a redraw while pending shows the cleared state');
    releaseRedraw();
    await settled();
    assert.equal(await page.locator('#inventory-list [data-action="share"]').count(), 0, 'verified identity drawn again');
    // Revoked for the same viewer: private data goes, still without a shimmer.
    state.shared = false;
    await authorize('revoked-same', 'U-fixture-viewer');
    await settled();
    assert.equal(await page.evaluate(() => identityShared || inventory !== null), false, 'revocation clears identity and inventory');
    assert.equal(await page.locator('#inventory-list [data-action="share"]').count(), 1, 'saved tab asks to share again');
    assert.equal(await page.evaluate(() => window.shimmerSeen), false, 'revocation needs no shimmer');
    assert.equal(await cooling('item-1'), 1, "the viewer's own pause stays");
    // Another account: cleared at once, shimmer while it loads, no draft carried over, no pause of the first viewer.
    state.shared = true;
    await page.evaluate(() => refreshMe());
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('private draft');
    state.holdNextMe = true;
    await authorize('other', 'U-other-viewer');
    const releaseOther = await held('releaseMe');
    assert.deepEqual(await page.evaluate(() => ({ shared: identityShared, inventory, draft: document.getElementById('tts-text-input').value, stash: draftStash, shimmer: document.getElementById('skeleton-loader').classList.contains('active') })),
      { shared: false, inventory: null, draft: '', stash: null, shimmer: true }, 'account switch fails closed before /me answers');
    releaseOther();
    await settled();
    assert.equal(await page.evaluate(() => identityShared), true);
    assert.equal(await page.locator('#tts-text-input').inputValue(), '', "another account never gets the typed message");
    assert.equal(await cooling('item-1'), 0, "another account is not paused by the first viewer's paid answer");
    // A paid answer that arrives after the switch keeps the pause with the account it was issued for.
    await page.evaluate(() => openDrawerById('item-1'));
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 2);
    state.meta.purchase = pause('viewer', 9000);
    state.holdNextPurchase = true;
    await page.evaluate(() => window.completeTransaction(window.tx('switch-tx')));
    const releasePurchase = await held('releasePurchase');
    await authorize('third', 'U-third-viewer');
    await settled();
    releasePurchase();
    await page.waitForFunction(() => !actionInFlight);
    delete state.meta.purchase;
    await page.waitForTimeout(50);
    assert.equal(await cooling('item-1'), 0, 'a late paid answer never pauses the account that switched in');
    await authorize('other', 'U-other-viewer');
    await settled();
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    // A reload with no saved pause gets it back from /me, for that viewer only.
    await page.evaluate(() => sessionStorage.clear());
    state.meta.me = pause('viewer', 8000);
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    await authorize('fixture', 'U-fixture-viewer');
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    delete state.meta.me;
    await authorize('other', 'U-other-viewer');
    await settled();
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').waitFor();
    assert.equal(await cooling('item-1'), 0, "a reloaded pause belongs to its viewer");
    await authorize('fixture', 'U-fixture-viewer');
    await settled();
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // The account can revoke ID sharing without changing its opaque ID. A pending
  // Save must not open a charge, and two pending clicks cannot confirm credits.
  {
    const { context, page, state, errors, setConnected } = await openStore({
      file: 'mobile.html', viewport: { width: 390, height: 844 }, items: fixtureItems,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' },
    });
    await setConnected(true);
    const holdAuth = async (token) => {
      state.holdNextMe = true;
      await page.evaluate(token => { window.authorize({ token, channelId: '999983', userId: 'U-fixture-viewer' }); }, token);
      for (let i = 0; !state.releaseMe && i < 100; i++) await page.waitForTimeout(10);
      assert.equal(typeof state.releaseMe, 'function');
      return async () => {
        state.releaseMe(); state.releaseMe = null;
        await page.evaluate(() => waitForIdentity());
      };
    };
    const finish = await holdAuth('fresh');
    await page.evaluate(() => { window.taps = Promise.all([quickPurchase('item-1'), quickPurchase('item-1')]); });
    await finish();
    await page.evaluate(() => window.taps);
    assert.equal(await page.evaluate(() => confirmingCreditsFor), 'item-1');
    assert.equal(state.requests.some(r => r.path.endsWith('/use-credit')), false);
    await page.evaluate(() => { openDrawerById('item-1'); setDrawerAction('save'); });
    state.shared = false;
    const revoke = await holdAuth('revoked');
    await page.locator('.drawer-buy-btn.bits').click();
    await revoke();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.locator('.drawer-buy-btn.bits').isDisabled(), true);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0);
    assert.deepEqual(errors, []);
    await context.close();
  }

  // Empty store says so in plain words.
  {
    const { context, page, errors } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, items: [] });
    assert.equal(await page.locator('#fx-empty-title').innerText(), 'Nothing here yet');
    assert.equal(await page.locator('.fx-tile').count(), 0);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }


  // Bits turned off for the channel (Twitch: checking isBitsEnabled is mandatory): free items and credits only.
  for (const [file, viewport] of [['panel.html', { width: 318, height: 500 }], ['mobile.html', { width: 390, height: 844 }]]) {
    const { context, page, state, errors, setConnected } = await openStore({ file, viewport, bits: false, items: fixtureItems, balance: 0 });
    await setConnected(true);
    assert.match(await page.locator('#dimafx-connection-status').innerText(), /Bits aren't turned on/, `${file}: explains Bits are off`);
    const paidBtn = page.locator('.fx-tile[data-id="item-1"] .price-btn');
    assert.equal(await paidBtn.isDisabled(), true, `${file}: paid item can't start checkout`);
    assert.match(await paidBtn.innerText(), /Bits off/);
    await page.locator('.fx-tile[data-id="item-1"] .card-title').click();
    assert.equal(await page.locator('.drawer-buy-btn.bits').count(), 0, `${file}: no Bits button in sheet`);
    assert.match(await page.locator('.drawer-actions').innerText(), /Bits aren't available/);
    await page.evaluate(() => closeDrawer());
    await page.locator('.fx-tile[data-id="item-3"] .price-btn').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.ok(state.requests.find(r => r.path.endsWith('/item-3/purchase')), `${file}: free item still plays`);
    // Twitch can turn Bits on while the panel is open.
    await page.evaluate(() => { window.Twitch.ext.features.isBitsEnabled = true; window.featuresChanged(['isBitsEnabled']); });
    assert.equal(await paidBtn.isEnabled(), true, `${file}: Bits re-enabled live`);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0);
    await axe(page, `${file} bits off`);
    await noOverflow(page, `${file} bits off`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Twitch's catalog decides: an item whose SKU is missing or costs a different amount can't start checkout.
  {
    // bits5 is a Twitch test product, which may report 0 Bits; bits20 is live but priced differently from the item.
    const catalog = [{ sku: 'bits5', cost: { amount: 0, type: 'bits' }, inDevelopment: true }, { sku: 'bits20', cost: { amount: 25, type: 'bits' } }];
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems, catalog, balance: 0 });
    await setConnected(true);
    await page.waitForFunction(() => bitsCatalog instanceof Map);
    assert.equal(await page.locator('.fx-tile[data-id="item-1"] .price-btn').isEnabled(), true, 'test product with 0-Bit cost still matches its SKU tier');
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('hello');
    assert.equal(await page.locator('.drawer-buy-btn.bits').count(), 0, 'cost mismatch hides Bits checkout');
    await page.evaluate(() => buyWithBits(products.find(item => item.id === 'item-2'), 'use_now'));
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, 'direct call cannot charge a mismatched SKU');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // A catalog Twitch can't load hides Bits checkout (and retries) instead of offering an unverified SKU.
  {
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1), balance: 0,
      setup: () => { window.catalogCalls = 0; Object.defineProperty(window, 'Twitch', { configurable: true, set(value) { value.ext.bits.getProducts = () => { window.catalogCalls++; return Promise.reject(new Error('rig')); }; Object.defineProperty(window, 'Twitch', { value, configurable: true, writable: true }); } }); } });
    await setConnected(true);
    await page.waitForFunction(() => window.catalogCalls >= 1 && bitsCatalog instanceof Map);
    assert.equal(await page.locator('.fx-tile[data-id="item-1"] .price-btn').isDisabled(), true, 'unknown catalog hides Bits');
    assert.match(await page.locator('.fx-tile[data-id="item-1"] .price-btn').innerText(), /Bits off/);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Twitch sends feature flags after the first onAuthorized (no onChanged here), and getProducts can stay pending or
  // answer an empty list when asked early: the tile says it is checking, then retries until the real catalog arrives;
  // a late empty answer or a failed refresh never drops a catalog already known. The open sheet announces the change.
  {
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1), balance: 0, bits: false,
      setup: () => {
        window.catalogCalls = [];
        Object.defineProperty(window, 'Twitch', { configurable: true, set(value) {
          const onAuthorized = value.ext.onAuthorized;
          value.ext.onAuthorized = (fn) => onAuthorized((auth) => { value.ext.features.isBitsEnabled = true; fn(auth); });
          value.ext.bits.getProducts = () => new Promise((resolve, reject) => window.catalogCalls.push({ resolve, reject }));
          Object.defineProperty(window, 'Twitch', { value, configurable: true, writable: true });
        } });
      } });
    const tile = page.locator('.fx-tile[data-id="item-1"] .price-btn');
    await setConnected(true);
    assert.equal(await page.evaluate(() => bitsEnabled), true, 'flag read in onAuthorized without onChanged');
    assert.equal(await page.evaluate(() => window.catalogCalls.length), 1, 'catalog asked after authorization');
    assert.match(await tile.innerText(), /Checking/, 'pending catalog shows checking, not Bits off');
    assert.equal(await tile.isDisabled(), true, 'no checkout before Twitch confirms the SKU');
    assert.match(await tile.getAttribute('aria-label'), /Checking Bits with Twitch/);
    await page.evaluate(() => openDrawerById('item-1'));
    assert.equal(await page.locator('.drawer-buy-btn.bits').count(), 0, 'sheet waits for the catalog too');
    assert.match(await page.locator('.drawer-actions').innerText(), /Checking Bits with Twitch/);
    // No answer: after the timeout it counts as failed and is asked again on its own.
    await page.waitForFunction(() => bitsCatalogState === 'failed', null, { timeout: 12000 });
    assert.match(await tile.innerText(), /Bits off/);
    await page.waitForFunction(() => window.catalogCalls.length === 2, null, { timeout: 6000 });
    await page.evaluate(() => window.catalogCalls[1].resolve([]));
    await page.waitForFunction(() => bitsCatalogState === 'failed' && !catalogWaiting);
    // Showing the panel again asks at once; the real catalog turns Bits checkout on and is announced.
    await page.evaluate(() => window.setVisible(true));
    await page.waitForFunction(() => window.catalogCalls.length === 3);
    await page.evaluate(() => window.catalogCalls[2].resolve([{ sku: 'bits5', cost: { amount: '5', type: 'bits' }, inDevelopment: 'false' }]));
    await page.waitForFunction(() => bitsCatalogState === 'ready');
    assert.equal(await page.locator('.drawer-buy-btn.bits').isEnabled(), true, 'catalog answer enables the sheet checkout');
    assert.equal(await page.locator('#fx-bits-live').innerText(), 'Bits are ready for this item.', 'catalog change announced');
    await page.evaluate(() => closeDrawer());
    assert.match(await tile.innerText(), /5 Bits/);
    assert.equal(await tile.isEnabled(), true);
    // The first, late call answers empty; a token refresh's call is rejected: the known catalog stays.
    await page.evaluate(() => window.catalogCalls[0].resolve([]));
    await page.evaluate(() => window.authorize({ token: 'refreshed', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.waitForFunction(() => window.catalogCalls.length === 4);
    await page.evaluate(() => window.catalogCalls[3].reject(new Error('later')));
    await page.waitForTimeout(50);
    assert.equal(await page.evaluate(() => bitsCatalogState), 'ready', 'late empty or failed answers keep the catalog');
    assert.equal(await tile.isEnabled(), true);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Twitch ignores useBits (no complete, no cancel): the panel stops waiting once, keeps keyboard focus, never says to
  // try again, and never calls useBits by itself. A late answer plays only its own checkout's item; with another
  // same-tier item (or message) waiting, the receipt goes out without an item, still tied to its signed buyer.
  {
    const items = [fixtureItems[0], { ...fixtureItems[0], id: 'item-twin', name: 'Twin audio' }];
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, items, token: viewerToken('777'), userId: 'U-777' });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('item-1'));
    await page.locator('.drawer-buy-btn.bits').focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => window.bitsCalls === 1);
    assert.equal(await page.evaluate(() => document.activeElement?.dataset.action), 'buy-bits', 'focus stays on the Bits button');
    assert.equal(await page.evaluate(() => actionInFlight), true);
    assert.match(await page.locator('.drawer-actions').innerText(), /Waiting for Twitch…/, 'handoff told under the button');
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 20000 });
    // Started from the sheet: told under that item's button, with no promise that nothing was used.
    const quiet = await page.locator('.drawer-actions').innerText();
    assert.match(quiet, /No answer from Twitch yet\. If Twitch's Bits window is open, finish there\. If Twitch confirms later, your item still goes through\. If this keeps happening, check for a Twitch app update\./);
    assert.doesNotMatch(quiet, /no Bits were used/i, 'a silent timeout promises nothing about Bits');
    assert.doesNotMatch(quiet, /try again|tap again/i, 'unknown outcome never invites another try');
    assert.equal(await page.evaluate(() => document.activeElement?.dataset.action), 'buy-bits', 'focus not lost to the body');
    await page.waitForTimeout(500);
    assert.equal(await page.evaluate(() => window.bitsCalls), 1, 'no automatic useBits retry');
    // Late answer for the same checkout: its own item plays, the open sheet is left alone.
    await page.evaluate(() => window.completeTransaction(window.paidTx('late-tx', '777')));
    for (let i = 0; i < 100 && !state.requests.some(r => r.path.endsWith('/items/item-1/purchase')); i++) await page.waitForTimeout(20);
    assert.equal(JSON.parse(state.requests.find(r => r.path.endsWith('/items/item-1/purchase')).body).transactionID, 'late-tx', 'late answer plays its own item');
    assert.equal(await page.locator('#preview-drawer').evaluate(el => el.classList.contains('open')), true, 'late answer leaves the sheet open');
    // Another item at the same Bits amount after a released checkout: whose answer it is can't be told, so no play.
    await page.evaluate(() => { releasedCheckouts = [{ item: products[0], action: 'use_now', releasedAt: Date.now() }]; openDrawerById('item-twin'); });
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 2);
    await page.evaluate(() => window.cancelTransaction());
    assert.equal(await page.evaluate(() => pendingBitsPurchase?.item.id), 'item-twin', 'a late cancel cannot discard the newer checkout');
    await page.evaluate(() => window.completeTransaction(window.paidTx('ambiguous-tx', '777')));
    await page.waitForFunction(() => !actionInFlight);
    for (let i = 0; i < 100 && !state.requests.some(r => r.path.endsWith('/items/unmatched/purchase')); i++) await page.waitForTimeout(20);
    assert.equal(state.requests.filter(r => r.path.endsWith('/items/item-twin/purchase')).length, 0, 'never plays the other same-tier item');
    assert.equal(JSON.parse(state.requests.find(r => r.path.endsWith('/items/unmatched/purchase')).body).transactionID, 'ambiguous-tx', 'sent without an item at once');
    // Same item, different custom message: also ambiguous.
    const ambiguous = await page.evaluate(() => {
      const voice = { ...products[0], category: 'tts', tts: { mode: 'custom' } };
      releasedCheckouts = [{ item: voice, action: 'use_now', ttsText: 'first', releasedAt: Date.now() }];
      pendingBitsPurchase = { item: voice, action: 'use_now', ttsText: 'second' };
      window.completeTransaction(window.paidTx('message-tx', '777'));
      return readPendingBits().find(entry => entry.body.transactionID === 'message-tx');
    });
    assert.equal(ambiguous?.itemID, 'unmatched', 'a late answer never plays a different message');
    assert.equal(ambiguous?.buyer, '777', 'signed buyer kept');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // The tap's user activation ran out during the checks: no useBits without it; the sheet asks for one more tap, which
  // opens Twitch's window with no checks in between. The offer ends on close, other item, SKU change, offline overlay,
  // identity change and new authorization.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, items: fixtureItems.slice(0, 1) });
    await setConnected(true);
    const lose = () => page.evaluate(() => Object.defineProperty(navigator, 'userActivation', { value: { isActive: false }, configurable: true }));
    const regain = () => page.evaluate(() => { delete navigator.userActivation; });
    const offer = async () => { await lose(); await page.evaluate(() => buyWithBits(products[0], 'use_now')); await regain(); };
    await offer();
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, 'no useBits without a live tap');
    await page.locator('#preview-drawer.open').waitFor();
    assert.match(await page.locator('.drawer-actions').innerText(), /Tap the Bits button again/);
    assert.equal(await page.evaluate(() => document.activeElement?.dataset.action), 'buy-bits', 'focus on the Bits button');
    assert.equal(await page.locator('.drawer-buy-btn.bits').getAttribute('aria-describedby'), 'fx-bits-continue');
    await axe(page, 'bits continuation');
    const checksBefore = state.requests.filter(r => r.path.endsWith('/overlay-status')).length;
    await page.locator('.drawer-buy-btn.bits').click();
    assert.equal(await page.evaluate(() => window.bitsCalls), 1, 'the fresh tap opens Twitch at once');
    assert.ok(state.requests.filter(r => r.path.endsWith('/overlay-status')).length - checksBefore <= 1, 'no second preflight');
    assert.equal(await page.evaluate(() => bitsContinuation), null, 'offer used once');
    await page.evaluate(() => window.cancelTransaction());
    await page.waitForFunction(() => !actionInFlight);
    for (const [label, end] of [
      ['close', () => page.evaluate(() => closeDrawer())],
      ['other item', () => page.evaluate(() => openDrawer({ ...products[0], id: 'other' }))],
      ['SKU change', () => page.evaluate(() => { products[0] = { ...products[0], sku: 'bits10', priceValue: 10 }; })],
      ['offline overlay', async () => { await setConnected(false); assert.equal(await page.evaluate(() => bitsContinuation), null, 'offline clears the offer'); }],
    ]) {
      await page.evaluate(() => { products[0] = { ...products[0], sku: 'bits5', priceValue: 5 }; });
      await setConnected(true);
      await offer();
      assert.equal(await page.evaluate(() => continuationFor(products[0], 'use_now')), true, `${label}: offer made`);
      await end();
      assert.equal(await page.evaluate(() => continuationFor(products[0], 'use_now')), false, `${label}: offer ended`);
    }
    await page.evaluate(() => { products[0] = { ...products[0], sku: 'bits5', priceValue: 5 }; });
    await setConnected(true);
    await offer();
    await page.evaluate(() => window.authorize({ token: 'other', channelId: '999983', userId: 'U-fixture-viewer' }));
    assert.equal(await page.evaluate(() => bitsContinuation), null, 'new authorization ends the offer');
    await setConnected(true);
    await offer();
    state.shared = false;
    await page.evaluate(() => refreshMe());
    assert.equal(await page.evaluate(() => bitsContinuation), null, 'identity change ends the offer');
    assert.equal(await page.evaluate(() => window.bitsCalls), 1, 'no automatic useBits');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Twitch's mobile apps (platform=mobile) open the Bits window from the first tap while it still counts; a tap whose
  // activation ran out still gets the tap-again offer (above). An instant cancel, a Twitch helper error and a silent
  // Twitch are told for that item only: under the sheet button, and in a toast for a tile tap. No automatic useBits.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', query: '?platform=mobile', viewport: { width: 390, height: 844 }, items: fixtureItems.slice(0, 1),
      setup: () => {
        Object.defineProperty(window, 'Twitch', { configurable: true, set(value) {
          value.ext.onError = (fn) => { window.twitchError = fn; };
          Object.defineProperty(window, 'Twitch', { value, configurable: true, writable: true });
        } });
      } });
    await setConnected(true);
    await page.locator('.price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    assert.equal(await page.locator('#fx-bits-continue').count(), 0, 'no mandatory second tap');
    // Tile tap, instant cancel: a toast says so.
    await page.evaluate(() => window.cancelTransaction());
    assert.match(await page.locator('#toast-desc').innerText(), /Twitch cancelled the request\. If no window appeared, try the panel on desktop\./);
    assert.equal(await page.evaluate(() => actionInFlight), false);
    // Sheet tap: waiting, then a Twitch helper error, told under the button without Twitch's own text.
    await page.evaluate(() => openDrawerById('item-1'));
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 2);
    assert.match(await page.locator('.drawer-actions').innerText(), /Waiting for Twitch…/);
    assert.equal(await page.evaluate(() => typeof window.twitchError), 'function', 'panel listens to Twitch.ext.onError');
    await page.evaluate(() => window.twitchError(new Error('raw helper failure 0xdead')));
    const told = await page.locator('.drawer-actions').innerText();
    assert.match(told, /Twitch reported a problem with the Bits window/, 'helper error told under the button');
    assert.doesNotMatch(told, /0xdead|raw helper/, 'raw error text never shown');
    assert.equal(await page.evaluate(() => actionInFlight), false, 'the panel stops waiting');
    // A late answer for that checkout still plays its item.
    await page.evaluate(() => window.completeTransaction(window.tx('after-error')));
    for (let i = 0; i < 100 && !state.requests.some(r => r.path.endsWith('/items/item-1/purchase')); i++) await page.waitForTimeout(20);
    assert.equal(JSON.parse(state.requests.find(r => r.path.endsWith('/items/item-1/purchase')).body).transactionID, 'after-error', 'late receipt kept');
    // A silent Twitch while the panel is reported hidden: still told, and useBits is never called again.
    await page.waitForFunction(() => !actionInFlight);
    await page.evaluate(() => { closeDrawer(); window.setVisible(false); });
    await page.locator('.price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 3);
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 20000 });
    assert.match(await page.locator('#toast-desc').innerText(), /If Twitch confirms later, your item still goes through/, 'tile flow: toast on silence');
    assert.equal(await page.evaluate(() => window.bitsCalls), 3, 'no automatic useBits');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // The server can't verify Twitch's receipt (HTTP 400, code INVALID_BITS_RECEIPT): said as such, never "unavailable".
  // The payer is read from the receipt the way the server reads it.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1) });
    await setConnected(true);
    state.reply = { purchase: { status: 400, code: 'INVALID_BITS_RECEIPT' } };
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.tx('bad-receipt')));
    await page.waitForFunction(() => !actionInFlight);
    const desc = await page.locator('#toast-desc').innerText();
    assert.match(desc, /DimaFX couldn't verify Twitch's confirmation\. If your Bits balance changed, contact Twitch Support\./);
    assert.doesNotMatch(desc, /isn't available/, 'not called unavailable');
    const buyers = await page.evaluate((receipts) => receipts.map(receiptBuyer), [
      jwt({ data: JSON.stringify({ userID: 123 }) }), jwt({ data: { userId: '456' } }), jwt({ data: { userID: -5 } }),
      jwt({ data: { userId: 1.5 } }), jwt({ data: '{bad' }), jwt({ data: { userId: '  ' } }),
    ]);
    assert.deepEqual(buyers, ['123', '456', '', '', '', ''], 'receipt buyer read like the server');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // A paid completion that can't reach the server is kept and resumed; the viewer is told the Bits went through.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1) });
    await setConnected(true);
    state.purchaseStatus = 503;
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.tx('flaky-tx')));
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 15000 });
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase')).length, 3, 'retries a server failure');
    assert.match(await page.locator('.toast-title').innerText(), /Still confirming/);
    assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem('dimafx-pending-bits'))[0].body.transactionID), 'flaky-tx', 'kept on this device');
    state.purchaseStatus = 200;
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.waitForFunction(() => JSON.parse(localStorage.getItem('dimafx-pending-bits') || '[]').length === 0);
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase')).length, 4, 'resumed once after reopening');
    // A final server answer (4xx) is not retried forever.
    state.purchaseStatus = 409;
    await page.evaluate(() => { pendingBitsPurchase = null; });
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.tx('duplicate-tx')));
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem('dimafx-pending-bits') || '[]').length), 0, 'final answer clears the entry');
    assert.match(await page.locator('#toast-desc').innerText(), /isn't available right now/, 'localized server reason, not English internals');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Logged-out viewers (opaque ID "A…"): told to log in, Bits checkout still possible (Twitch prompts login), no share prompts.
  for (const theme of ['dark', 'light']) {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 320, height: 640 }, theme, shared: false, userId: 'A-anonymous', items: fixtureItems });
    await setConnected(true);
    assert.match(await page.locator('#dimafx-connection-status').innerText(), /Log in to Twitch/);
    assert.equal(await page.locator('.fx-tile[data-id="item-3"] .price-btn').isDisabled(), true, 'free item needs login');
    assert.match(await page.locator('.fx-tile[data-id="item-3"] .price-btn').innerText(), /Log in/);
    assert.equal(await page.locator('.fx-tile[data-id="item-1"] .price-btn').isEnabled(), true, 'Bits checkout available');
    await page.evaluate(() => triggerFreeItem(products.find(item => item.id === 'item-3')));
    assert.equal(state.requests.filter(r => r.method === 'POST' && !r.path.endsWith('/tts-check')).length, 0, 'no anonymous free plays');
    await page.locator('.nav-tab').nth(1).click();
    assert.equal(await page.locator('#inventory-list [data-action="share"]').count(), 0, 'no share button for logged-out viewers');
    await axe(page, `logged out ${theme}`);
    await noOverflow(page, `logged out ${theme}`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Broadcaster config view: works under the Twitch CSP, es-MX copy, off-site link is labelled and opens the DimaFX page.
  for (const [language, theme] of [['en', 'dark'], ['es', 'light']]) {
    const { context, page, errors } = await openStore({
      file: 'panel.html', viewport: { width: 390, height: 844 }, theme, items: [],
      setup: () => { window.opened = []; window.open = (...args) => { window.opened.push(args); return null; }; },
    });
    await page.goto(`${base}/config.html?language=${language}`);
    await page.waitForFunction(() => typeof window.authorize === 'function');
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-streamer' }));
    await page.waitForFunction((theme) => document.documentElement.classList.contains('dark') === (theme === 'dark'), theme);
    const text = await page.locator('body').innerText();
    if (language === 'es') {
      assert.match(text, /Transmite en vivo/);
      assert.match(text, /espectadores/);
      assert.doesNotMatch(text, /directo|Añade|vídeo/i, 'no Spain Spanish');
    }
    assert.doesNotMatch(text, /\b(buy|purchase|spend|sell|price)\b/i, 'Twitch Bits wording');
    assert.match(await page.locator('#configure-note').innerText(), /domdimabot\.com/, 'off-site indicator');
    await page.locator('#configure-btn').click();
    assert.equal(await page.evaluate(() => window.opened[0][0]), 'https://domdimabot.com/999983/modules/dimafx');
    await axe(page, `config ${language}`);
    await noOverflow(page, `config ${language}`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Viewer copy avoids the words Twitch bans for Bits (guideline 6.5), in both languages.
  {
    const strings = await (async () => {
      const { context, page } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: [] });
      const value = await page.evaluate(() => STRINGS);
      await context.close();
      return value;
    })();
    // Placeholders such as {price} are variable names, not copy.
    const copy = (value) => value.replace(/\{\w+\}/g, '');
    for (const [key, value] of Object.entries(strings.en)) assert.doesNotMatch(copy(value), /\b(buy|buying|purchases?|spend|sell|sale|price|cost|pay)\b/i, `en ${key}`);
    for (const [key, value] of Object.entries(strings.es)) {
      assert.doesNotMatch(copy(value), /\b(compr\w*|gast\w*|vend\w*|precio|pag(a|ar|o|aste|ues))\b/i, `es ${key}`);
      assert.doesNotMatch(copy(value), /\b(vídeo|directo|añad\w*|ajustes|ordenador|móvil)\b/i, `es-MX ${key}`);
    }
  }


  // Preview sound is off until the viewer turns it on (guideline 2.4), and the choice is remembered.
  {
    const items = [{ ...fixtureItems[0], mediaUrl: 'https://fixture.test/airhorn.mp3' }];
    const { context, page, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, items });
    await setConnected(true);
    assert.equal(await page.locator('#preview-volume').inputValue(), '0', 'preview volume starts off');
    await page.locator('.fx-tile[data-id="item-1"] .card-title').click();
    assert.equal(await page.locator('#player-sound').getAttribute('aria-pressed'), 'false', 'speaker shows muted');
    await page.locator('#player-play').click();
    assert.equal(await page.evaluate(() => previewPlayer.muted), true, 'muted preview plays silently');
    await page.locator('#player-sound').click();
    assert.equal(await page.locator('#player-sound').getAttribute('aria-pressed'), 'true');
    assert.equal(await page.evaluate(() => previewPlayer.muted), false, 'speaker unmutes the playing preview');
    assert.equal(await page.evaluate(() => localStorage.getItem('dimafx-preview-volume')), '60');
    await axe(page, 'preview sound');
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    assert.equal(await page.locator('#preview-volume').inputValue(), '60', 'choice remembered');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Phones: the custom-voice box stays above the keyboard; a token refresh keeps the draft; make-goods are explained.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, items: fixtureItems, balance: 0 });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('keep this message');
    await page.evaluate(() => {
      Object.defineProperty(window, 'visualViewport', { configurable: true, value: { height: 500, offsetTop: 0, addEventListener() {} } });
      syncKeyboardInset();
    });
    await page.waitForTimeout(350);
    const box = await page.locator('#tts-text-input').boundingBox();
    assert.ok(box && box.y >= 0 && box.y + box.height <= 500, `message box above keyboard: ${JSON.stringify(box)}`);
    assert.ok(await page.locator('.drawer-buy-btn.bits').boundingBox().then(b => b && b.y + b.height <= 500), 'pay button above keyboard');
    await page.evaluate(() => { delete window.visualViewport; document.documentElement.style.removeProperty('--kb'); document.body.classList.remove('fx--kb'); });
    // Twitch refreshes the token every few minutes; the same viewer's draft survives it.
    await page.evaluate(() => window.authorize({ token: 'refreshed', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.waitForFunction(() => identityShared && document.getElementById('tts-text-input').value === 'keep this message');
    // A paid play the server couldn't deliver is made good, and the viewer is told how.
    state.purchaseData = { madeGood: { credits: 20 } };
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.tx('made-good-tx')));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await page.locator('#toast-desc').innerText(), /couldn't play, so you got 20 credits back/);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }


  // Viewer-typed voice messages are checked before any Bits or credits are used (GPT-6 Luna Decisions on the server).
  for (const [lang, file, viewport] of [['en', 'panel.html', { width: 318, height: 500 }], ['es', 'mobile.html', { width: 390, height: 844 }]]) {
    const { context, page, state, errors, setConnected } = await openStore({ file, viewport, query: `?language=${lang}`, items: fixtureItems, balance: 50,
      config: { quickPurchasePriority: 'bits_first', quickPurchaseAction: 'use_now' } });
    await setConnected(true);
    await page.evaluate(() => openDrawerById('item-2'));
    assert.match(await page.locator('.drawer-actions').innerText(), lang === 'en' ? /your Twitch name is shown on stream/ : /tu nombre de Twitch aparece en el stream/, `${lang}: attribution disclosed`);
    await page.locator('#tts-text-input').fill('something rude');
    state.ttsVerdict = { allowed: false, reason: 'blocked' };
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${lang}: refused text never opens checkout`);
    assert.equal(await page.locator('#tts-text-input').inputValue(), 'something rude', `${lang}: draft kept to edit`);
    assert.match(await page.locator('.drawer-actions [role="alert"]').innerText(), lang === 'en' ? /can't be played on stream/ : /no se puede reproducir en el stream/);
    const check = state.requests.find(r => r.path.endsWith('/items/item-2/tts-check'));
    assert.equal(JSON.parse(check.body).ttsText, 'something rude', `${lang}: text sent for the check`);
    await page.locator('.drawer-buy-btn.credits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(state.requests.filter(r => r.path.endsWith('/use-credit')).length, 0, `${lang}: refused text spends no credits`);
    // Editing clears the warning; a moderation outage fails closed without charging.
    await page.locator('#tts-text-input').fill('hello chat');
    assert.equal(await page.locator('.drawer-actions [role="alert"]').count(), 0, `${lang}: warning clears on edit`);
    state.ttsVerdict = { allowed: false, reason: 'unavailable' };
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${lang}: outage fails closed`);
    state.ttsVerdict = { allowed: true };
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    // The server can still refuse after payment (cache miss or policy change): the viewer is told and made good.
    state.purchaseData = { blocked: true, madeGood: { credits: 20 } };
    await page.evaluate(() => window.completeTransaction(window.tx('blocked-after-pay')));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await page.locator('#toast-desc').innerText(), lang === 'en' ? /couldn't be played on stream, so you got 20 credits back/ : /recuperaste 20 créditos/);
    await axe(page, `${lang} moderation`);
    await noOverflow(page, `${lang} moderation`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Hosted views call the production extension backend (dimafx-server's /v1, no /api); only a loopback copy proxies.
  {
    const { context, page, errors } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: [] });
    const bases = await page.evaluate(() => ({
      hosted: apiBaseFor(new URL('https://abc123.ext-twitch.tv/abc123/1.0.0/hash/panel.html')),
      ownHost: apiBaseFor(new URL('https://dimafx.domdimabot.com/panel.html')),
      lookalike: apiBaseFor(new URL('https://127.0.0.1.example.test/panel.html')),
      here: API_BASE,
    }));
    assert.equal(bases.hosted, 'https://dimafx.domdimabot.com/v1', 'Twitch-hosted API address');
    assert.equal(bases.ownHost, 'https://dimafx.domdimabot.com/v1', 'non-loopback copies use the same backend');
    assert.equal(bases.lookalike, 'https://dimafx.domdimabot.com/v1', 'loopback check is exact');
    assert.equal(bases.here, `${new URL(base).origin}/api/v1`, 'loopback copy keeps its /api proxy');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Twitch's getProducts documents cost.amount and inDevelopment as strings; both forms match, other cost types don't.
  {
    const items = [fixtureItems[0], { ...fixtureItems[0], id: 'item-20', name: 'Fixture twenty', bitsPrice: 20, sku: 'bits20' }, { ...fixtureItems[0], id: 'item-50', name: 'Fixture fifty', bitsPrice: 50, sku: 'bits50' }];
    const catalog = [
      { sku: 'bits5', displayName: '5 Bits', cost: { amount: '5', type: 'bits' }, inDevelopment: 'false' },
      { sku: 'bits20', displayName: '20 Bits', cost: { amount: '0', type: 'bits' }, inDevelopment: 'true' },
      { sku: 'bits50', displayName: '50 Bits', cost: { amount: '50', type: 'other' }, inDevelopment: 'false' },
    ];
    const { context, page, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items, catalog, balance: 0 });
    await setConnected(true);
    await page.waitForFunction(() => bitsCatalog instanceof Map);
    assert.equal(await page.locator('.fx-tile[data-id="item-1"] .price-btn').isEnabled(), true, 'string Bits amount matches');
    assert.equal(await page.locator('.fx-tile[data-id="item-20"] .price-btn').isEnabled(), true, 'string inDevelopment test product matches its tier');
    assert.equal(await page.locator('.fx-tile[data-id="item-50"] .price-btn').isDisabled(), true, 'non-Bits cost never matches');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Credits and saved copies the server gives back are told as such, never as "On its way!"; unclear answers don't
  // invite a second try; outcomes are localized.
  for (const lang of ['en', 'es']) {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, query: `?language=${lang}`, items: fixtureItems.map(item => item.id === 'item-2' ? { ...item, bitsPrice: 0, sku: 'free' } : item), balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, owned: [{ channelExtensionItemID: 'item-1', quantity: 2 }] });
    await setConnected(true);
    const toast = async () => `${await page.locator('.toast-title').innerText()} | ${await page.locator('#toast-desc').innerText()}`;
    const useCredits = async () => {
      await page.evaluate(() => buyWithCredits(products.find(item => item.id === 'item-1'), 'use_now'));
      await page.waitForFunction(() => !actionInFlight);
    };
    state.reply = { 'use-credit': { data: { madeGood: { credits: 5 }, inventory: { balance: 50, items: [], config: {} } } } };
    await useCredits();
    assert.match(await toast(), lang === 'en' ? /Couldn't play it \| Fixture audio couldn't play, so your 5 credits are back/ : /No se pudo reproducir \| Fixture audio no se pudo reproducir, así que tus 5 créditos regresaron/, `${lang}: credits made good`);
    state.reply = { 'use-credit': { status: 503 } };
    await useCredits();
    assert.match(await toast(), lang === 'en' ? /Not confirmed yet \| .*credits come back on their own/ : /Todavía sin confirmar \| .*créditos regresan solos/, `${lang}: unclear credits answer`);
    state.reply = { 'use-credit': { status: 402 } };
    await useCredits();
    assert.match(await toast(), lang === 'en' ? /enough credits/ : /suficientes créditos/, `${lang}: not enough credits`);
    state.reply = { redeem: { data: { restored: true } } };
    await page.evaluate(() => redeemSaved('item-1'));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await toast(), lang === 'en' ? /couldn't play, so it's back in your Saved tab/ : /regresó a tu pestaña Guardados/, `${lang}: saved copy restored`);
    state.reply = { redeem: { status: 500 } };
    await page.evaluate(() => redeemSaved('item-1'));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await toast(), lang === 'en' ? /goes back to your Saved tab on its own/ : /regresa solo a tu pestaña Guardados/, `${lang}: unclear redeem answer`);
    state.reply = { redeem: { data: { queued: true } } };
    await page.evaluate(() => redeemSaved('item-1'));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await toast(), lang === 'en' ? /On its way!/ : /¡En camino!/, `${lang}: real success still says so`);
    // A free voice message the checker couldn't reach: "try soon", and the draft isn't marked as refused.
    state.reply = { purchase: { data: { blocked: true, reason: 'unavailable' } } };
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('hello');
    await page.evaluate(() => triggerFreeItem(products.find(item => item.id === 'item-2')));
    await page.waitForFunction(() => !actionInFlight);
    assert.match(await toast(), lang === 'en' ? /Voice messages are paused/ : /están en pausa/, `${lang}: checker outage`);
    assert.equal(await page.evaluate(() => blockedTtsText), null, `${lang}: outage doesn't mark the text as refused`);
    assert.equal(await page.locator('#preview-drawer').evaluate(el => el.classList.contains('open')), true, `${lang}: sheet stays open to retry`);
    await axe(page, `${lang} outcomes`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Pending receipts belong to the account that used the Bits: never sent under another shared account, kept for it.
  {
    const other = { channelID: '999983', viewer: 'U-someone-else', buyer: '222', itemID: 'item-1', name: 'Other account item', action: 'use_now', at: Date.now(), body: { sku: 'bits5', transactionID: 'other-account-tx', transactionReceipt: 'r.o.s', action: 'use_now' } };
    const mine = { ...other, viewer: 'U-old-session', buyer: '111', name: 'My item', body: { ...other.body, transactionID: 'my-account-tx' } };
    const { context, page, state, errors } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1), token: viewerToken('111'), userId: 'U-111',
      setup: (list) => { if (!sessionStorage.getItem('seeded')) { localStorage.setItem('dimafx-pending-bits', JSON.stringify(list)); sessionStorage.setItem('seeded', '1'); } }, setupArg: [other, mine] });
    await page.waitForFunction(() => JSON.parse(localStorage.getItem('dimafx-pending-bits') || '[]').length === 1);
    const sent = state.requests.filter(r => r.path.endsWith('/purchase')).map(r => JSON.parse(r.body).transactionID);
    assert.deepEqual(sent, ['my-account-tx'], 'only the shared account\'s own receipt is sent');
    assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem('dimafx-pending-bits'))[0].body.transactionID), 'other-account-tx', 'the other account\'s receipt is kept for it');
    // A completion whose receipt names another account than the shared one waits instead of being refused and dropped.
    await page.evaluate(() => { beginAction(); pendingBitsPurchase = { item: products[0], action: 'use_now' }; window.completeTransaction(window.paidTx('switched-tx', '333')); });
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase') && JSON.parse(r.body).transactionID === 'switched-tx').length, 0, 'mismatched receipt not sent');
    assert.ok(await page.evaluate(() => readPendingBits().some(entry => entry.body.transactionID === 'switched-tx' && entry.buyer === '333')), 'mismatched receipt kept with its buyer');
    assert.match(await page.locator('.toast-title').innerText(), /Still confirming/);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Logged out → logged in on the same page: a receipt completed while logged out goes out under the new login, once.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1), shared: false, userId: 'A-anonymous', token: viewerToken('', 'A-anonymous') });
    await setConnected(true);
    state.reply = { purchase: { status: 503 } };
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.paidTx('anon-tx', '444')));
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 15000 });
    assert.equal(await page.evaluate(() => readPendingBits()[0].viewer), 'A-anonymous', 'kept for the logged-out session');
    state.reply = {};
    const before = state.requests.length;
    await page.evaluate((token) => window.authorize({ token, channelId: '999983', userId: 'U-444' }), viewerToken('', 'U-444'));
    await page.waitForFunction(() => readPendingBits().length === 0);
    const resent = state.requests.slice(before).filter(r => r.path.endsWith('/purchase'));
    assert.equal(resent.length, 1, 'sent once after logging in');
    assert.equal(resent[0].auth, `Bearer ${viewerToken('', 'U-444')}`, 'under the new authorization');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Bits used in another open copy of DimaFX (no checkout here): kept, and sent without an item if that copy never does.
  {
    const { context, page, state, errors } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1), token: viewerToken('555'), userId: 'U-555' });
    await page.evaluate(() => window.completeTransaction(window.paidTx('elsewhere-tx', '555')));
    await page.evaluate(() => window.completeTransaction(window.paidTx('someone-else-tx', '666', { initiator: 'other' })));
    const kept = await page.evaluate(() => readPendingBits());
    assert.deepEqual(kept.map(entry => entry.body.transactionID), ['elsewhere-tx'], 'own unmatched receipt kept, broadcasts ignored');
    assert.ok(kept[0].notBefore > Date.now() + 30000, 'waits for the copy that started it');
    assert.equal(state.requests.filter(r => r.path.endsWith('/purchase')).length, 0, 'not sent right away');
    await page.evaluate(() => { const list = readPendingBits(); list[0].notBefore = 0; writePendingBits(list); return resumePendingBitsPurchases(); });
    const unmatched = state.requests.filter(r => r.path.endsWith('/items/unmatched/purchase'));
    assert.equal(unmatched.length, 1, 'sent without an item once due');
    assert.equal(JSON.parse(unmatched[0].body).transactionID, 'elsewhere-tx');
    assert.equal(await page.evaluate(() => readPendingBits().length), 0);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Storage blocked: an unanswered receipt stays in memory and goes out on the next try; a final answer is shown.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.slice(0, 1),
      setup: () => { Storage.prototype.setItem = () => { throw new DOMException('blocked', 'SecurityError'); }; } });
    await setConnected(true);
    state.reply = { purchase: { status: 503 } };
    await page.locator('.fx-tile[data-id="item-1"] .price-btn').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await page.evaluate(() => window.completeTransaction(window.tx('memory-tx')));
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 15000 });
    assert.equal(await page.evaluate(() => readPendingBits().length), 1, 'kept in memory');
    state.reply = { purchase: { data: { queued: true } } };
    await page.evaluate(() => resumePendingBitsPurchases());
    assert.equal(await page.evaluate(() => readPendingBits().length), 0, 'sent from memory');
    assert.match(await page.locator('.toast-title').innerText(), /On its way!/);
    await page.evaluate(() => { writePendingBits([{ channelID: '999983', viewer: 'U-fixture-viewer', itemID: 'item-1', name: 'Refused item', action: 'use_now', at: Date.now(), body: { sku: 'bits5', transactionID: 'refused-tx', transactionReceipt: 'r.x.s', action: 'use_now' } }]); });
    state.reply = { purchase: { status: 409 } };
    await page.evaluate(() => resumePendingBitsPurchases());
    assert.match(await page.locator('#toast-desc').innerText(), /Refused item: This item isn't available right now/, 'final answer on a resumed receipt is shown');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Server pauses (meta.cooldowns on any answer, 429 included): every play button turns gray with the exact seconds
  // left and a fill, stays focusable (aria-disabled) but ignores taps and direct calls, keeps focus through re-renders,
  // only ever grows, survives a reload of the tab, belongs to its channel/account, and works again once full. Untimed
  // 429s and capacity answers (QUEUE_FULL, FREE_SAVED_LIMIT) get no made-up countdown. Credits send the amount seen.
  for (const [file, viewport, theme, query] of [['panel.html', { width: 318, height: 500 }, 'dark', ''], ['mobile.html', { width: 390, height: 844 }, 'light', '?language=es']]) {
    const es = query.includes('es');
    const label = `${file} ${theme} ${es ? 'es' : 'en'} cooldown`;
    const { context, page, state, errors, setConnected } = await openStore({ file, viewport, theme, query, items: fixtureItems, balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, owned: [{ channelExtensionItemID: 'item-1', quantity: 1 }] });
    await setConnected(true);
    const tile = page.locator('.fx-tile[data-id="item-1"] .price-btn');
    const pause = (scope, remainingMs, durationMs = remainingMs) => ({ cooldowns: [{ scope, durationMs, remainingMs }] });
    const posts = () => state.requests.filter(r => r.method === 'POST' && !r.path.endsWith('/tts-check')).length;
    const left = () => page.evaluate(() => Math.round((playCooldown()?.end ?? performance.now()) - performance.now()));
    const cleared = (timeout) => page.waitForFunction(() => !document.querySelector('.is-cooling'), null, { timeout });
    // A free play answers with a viewer pause: the whole panel waits; the tapped tile keeps keyboard focus.
    state.meta.purchase = pause('viewer', 8000);
    await page.locator('.fx-tile[data-id="item-3"] .price-btn').focus();
    await page.keyboard.press('Enter');
    await page.locator('.fx-tile[data-id="item-3"] .price-btn.is-cooling').waitFor();
    delete state.meta.purchase;
    assert.equal(await tile.getAttribute('aria-disabled'), 'true', `${label}: other tiles wait too`);
    assert.match(await tile.innerText(), es ? /^Espera [78] s$/ : /^Wait [78]s$/, `${label}: exact seconds on the tile`);
    assert.match(await tile.getAttribute('aria-label'), es ? /^Espera [78] segundos\. / : /^Wait [78] seconds\. /, `${label}: screen-reader name`);
    assert.equal(await page.evaluate(() => document.activeElement?.closest('.fx-tile')?.dataset.id), 'item-3', `${label}: focus kept`);
    const fill = await tile.evaluate(el => ({ from: Number(el.style.getPropertyValue('--cd-from')), anim: getComputedStyle(el, '::before').animationName }));
    assert.ok(fill.from >= 0 && fill.from < 0.5, `${label}: fill starts where the pause stands`);
    assert.equal(fill.anim, 'fx-cd-fill', `${label}: fill animates`);
    await page.waitForFunction(() => /Wait|Espera/.test(document.getElementById('fx-page-live').textContent));
    // Taps and direct calls do nothing while paused.
    const before = posts();
    await page.evaluate(async () => {
      document.querySelector('.fx-tile[data-id="item-1"] .price-btn').click();
      await buyWithCredits(products[0], 'use_now');
      await triggerFreeItem(products[2]);
      await buyWithBits(products[0], 'use_now');
      await redeemSaved('item-1');
    });
    assert.equal(posts(), before, `${label}: nothing sent while paused`);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${label}: no Twitch window while paused`);
    // Sheet and Saved tab wait too.
    await page.evaluate(() => openDrawerById('item-1'));
    await page.locator('#preview-drawer.open').waitFor();
    for (const selector of ['.drawer-buy-btn.bits', '.drawer-buy-btn.credits']) {
      assert.equal(await page.locator(selector).getAttribute('aria-disabled'), 'true', `${label}: ${selector} waits`);
      assert.match(await page.locator(`${selector} .fx-cd__n`).innerText(), /^\d+ ?s$/, `${label}: ${selector} seconds`);
    }
    assert.match(await page.locator('.drawer-actions').innerText(), es ? /Pausa corta antes de tu siguiente reproducción/ : /Short pause before your next play/);
    await noOverflow(page, `${label} sheet`);
    await axe(page, `${label} sheet`);
    await page.evaluate(() => closeDrawer());
    await page.locator('.nav-tab').nth(1).click();
    assert.equal(await page.locator('.btn-use-item').getAttribute('aria-disabled'), 'true', `${label}: saved play waits`);
    await axe(page, `${label} saved`);
    await page.locator('.nav-tab').first().click();
    // A shorter answer never ends a pause early; a longer channel pause wins and shows its own seconds.
    const was = await left();
    state.meta.me = pause('viewer', 200, 3000);
    await page.evaluate(() => refreshMe());
    assert.ok(await left() > was - 600, `${label}: never ended early`);
    state.meta.me = pause('channel', was + 1500);
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    assert.ok(await left() > was + 800, `${label}: the longer pause counts`);
    await page.waitForFunction(() => {
      const shown = Number(document.querySelector('.fx-tile[data-id="item-1"] .price-btn').textContent.match(/\d+/)?.[0]);
      return Math.abs(shown - Math.ceil((playCooldown().end - performance.now()) / 1000)) <= 1 && playCooldown().scope === 'channel';
    });
    // A reload of the tab within the pause keeps it.
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.locator('.price-btn').first().waitFor();
    await page.waitForFunction(() => overlayChecked && overlayConnected);
    assert.equal(await tile.getAttribute('aria-disabled'), 'true', `${label}: pause survives a reload`);
    await page.screenshot({ path: `/tmp/dimafx-cooldown-${file}-${theme}.png` });
    await cleared(12000);
    assert.equal(await tile.getAttribute('aria-disabled'), null, `${label}: works again when full`);
    assert.equal(await tile.isEnabled(), true);
    // A timed 429: the countdown and "wait until it fills"; trying again by hand after it gets a new countdown.
    for (let attempt = 0; attempt < 2; attempt++) {
      state.reply = { 'use-credit': { status: 429, meta: pause('viewer', 1200) } };
      await page.evaluate(() => buyWithCredits(products[0], 'use_now'));
      assert.match(await page.locator('#toast-desc').innerText(), es ? /Espera a que se llene el botón/ : /Wait until the button fills up/, `${label}: timed 429 ${attempt}`);
      await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
      await cleared(4000);
      await page.waitForFunction(() => /You can play|Ya puedes/.test(document.getElementById('fx-page-live').textContent));
    }
    // Untimed 429s and capacity limits: their own words, no countdown.
    for (const [code, text] of [[null, es ? /Demasiados intentos/ : /Too many tries/], ['QUEUE_FULL', es ? /fila del stream está llena/ : /queue is full/], ['FREE_SAVED_LIMIT', es ? /Ya guardaste todos los artículos gratis/ : /saved as many free items/]]) {
      state.reply = { 'use-credit': { status: 429, ...(code ? { code } : {}) } };
      await page.evaluate(() => buyWithCredits(products[0], 'use_now'));
      assert.match(await page.locator('#toast-desc').innerText(), text, `${label}: ${code || 'untimed 429'}`);
      await page.waitForTimeout(50);
      assert.equal(await page.locator('.is-cooling').count(), 0, `${label}: ${code || 'untimed 429'} has no countdown`);
    }
    state.reply = null;
    await page.evaluate(() => buyWithCredits(products[0], 'use_now'));
    assert.equal(JSON.parse(state.requests.filter(r => r.path.endsWith('/use-credit')).pop().body).expectedPrice, 5, `${label}: credits send the amount seen`);
    // A viewer pause belongs to its account; a channel pause to everyone on the channel.
    state.meta.me = pause('viewer', 4000);
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    await page.evaluate(() => window.authorize({ token: 'other', channelId: '999983', userId: 'U-other-viewer' }));
    await cleared(2000);
    assert.equal(await tile.getAttribute('aria-disabled'), null, `${label}: another account is not paused`);
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // A "tts" pause only stops the check of a new custom voice message. The message that just passed opens Twitch's
  // window (its own answer's pause never blocks it) and can be used again during the pause with no second check;
  // another message waits with a countdown; other items and the voice tile keep working.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems, balance: 0 });
    await setConnected(true);
    const checks = () => state.requests.filter(r => r.path.endsWith('/tts-check')).length;
    const bitsBtn = page.locator('.drawer-buy-btn.bits');
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('hello chat');
    state.meta['tts-check'] = { cooldowns: [{ scope: 'tts', durationMs: 3000, remainingMs: 3000 }] };
    await bitsBtn.click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    delete state.meta['tts-check'];
    await page.evaluate(() => window.cancelTransaction());
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await bitsBtn.getAttribute('aria-disabled'), null, 'the passed message still works');
    await page.locator('#tts-text-input').fill('another message');
    assert.equal(await bitsBtn.getAttribute('aria-disabled'), 'true', 'a new message waits');
    assert.match(await page.locator('.drawer-buy-btn.bits .fx-cd__n').innerText(), /^\ds$/);
    assert.match(await page.locator('.drawer-actions').innerText(), /another voice message/);
    await page.locator('#tts-text-input').fill('hello chat');
    await bitsBtn.click();
    await page.waitForFunction(() => window.bitsCalls === 2);
    assert.equal(checks(), 1, 'the passed message is not checked again during the pause');
    await page.evaluate(() => window.cancelTransaction());
    await page.waitForFunction(() => !actionInFlight);
    await page.evaluate(() => closeDrawer());
    assert.equal(await page.locator('.fx-tile[data-id="item-1"] .price-btn').getAttribute('aria-disabled'), null, 'other items unaffected');
    assert.equal(await page.locator('.fx-tile[data-id="item-2"] .price-btn').getAttribute('aria-disabled'), null, 'the voice tile still opens the sheet');
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('another message');
    await page.waitForFunction(() => !document.querySelector('.drawer-buy-btn.bits.is-cooling'), null, { timeout: 5000 });
    await bitsBtn.click();
    await page.waitForFunction(() => window.bitsCalls === 3);
    assert.equal(checks(), 2, 'after the pause a new message is checked');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Reduced motion: the fill does not animate, it steps with the seconds.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 320, height: 640 }, theme: 'light', items: fixtureItems, reducedMotion: 'reduce' });
    await setConnected(true);
    state.meta.me = { cooldowns: [{ scope: 'channel', durationMs: 4000, remainingMs: 3000 }] };
    await page.evaluate(() => refreshMe());
    const tile = page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling');
    await tile.waitFor();
    const read = () => tile.evaluate(el => ({ anim: getComputedStyle(el, '::before').animationName, p: Number(el.style.getPropertyValue('--cd-p')) }));
    const first = await read();
    assert.equal(first.anim, 'none', 'no fill animation with reduced motion');
    assert.ok(first.p >= 0.2 && first.p < 0.6, `fill starts a quarter in (${first.p})`);
    await page.waitForTimeout(1100);
    assert.ok((await read()).p > first.p, 'fill steps forward');
    // An item pause steps the same way, with its own fill.
    state.meta.me = { cooldowns: [{ scope: 'item', itemID: 'item-3', durationMs: 8000, remainingMs: 6000 }] };
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    const item = page.locator('.fx-tile[data-id="item-3"] .price-btn.is-cooling[data-cd-scope="item"]');
    await item.waitFor();
    const readItem = () => item.evaluate(el => ({ anim: getComputedStyle(el, '::before').animationName, p: Number(el.style.getPropertyValue('--cd-p')) }));
    const itemFirst = await readItem();
    assert.equal(itemFirst.anim, 'none', 'no item fill animation with reduced motion');
    assert.ok(itemFirst.p >= 0.2 && itemFirst.p < 0.5, `item fill starts a quarter in (${itemFirst.p})`);
    await page.waitForTimeout(1100);
    assert.ok((await readItem()).p > itemFirst.p, 'item fill steps forward');
    await noOverflow(page, 'reduced motion cooldown');
    await axe(page, 'reduced motion cooldown');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // Item pauses (meta.cooldowns scope "item" + itemID, per channel, account and item): one play starts the pause for
  // everything (10 s) and the played item's own (60 s) together. That item shows its 60 s from the start on its tile,
  // sheet and Saved row with its own fill; every other button opens again after 10 s while the item runs on with about
  // 50 s; both are announced once (EN/es); focus stays through the redraw; taps and direct calls are ignored; it
  // survives a reload and belongs to its account.
  for (const [file, viewport, theme, query] of [['panel.html', { width: 318, height: 500 }, 'dark', ''], ['mobile.html', { width: 390, height: 844 }, 'light', '?language=es']]) {
    const es = query.includes('es');
    const label = `${file} ${theme} ${es ? 'es' : 'en'} item pause`;
    const { context, page, state, errors, setConnected } = await openStore({ file, viewport, theme, query, items: fixtureItems, balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, owned: [{ channelExtensionItemID: 'item-1', quantity: 2 }] });
    await setConnected(true);
    const tileOf = (id) => page.locator(`.fx-tile[data-id="${id}"] .price-btn`);
    const seconds = async (locator) => Number((await locator.innerText()).match(/\d+/)?.[0]);
    const posts = () => state.requests.filter(r => r.method === 'POST' && !r.path.endsWith('/tts-check')).length;
    const focusedTile = () => page.evaluate(() => document.activeElement?.closest('.fx-tile')?.dataset.id);
    const live = (pattern) => page.waitForFunction(({ source, flags }) => new RegExp(source, flags).test(document.getElementById('fx-page-live').textContent), { source: pattern.source, flags: pattern.flags });
    // A credits play by keyboard (two taps: credits are confirmed) answers with both pauses, like the server.
    state.meta['use-credit'] = { cooldowns: [{ scope: 'viewer', durationMs: 10000, remainingMs: 10000 }, { scope: 'item', itemID: 'item-1', durationMs: 60000, remainingMs: 60000 }] };
    await tileOf('item-1').focus();
    await page.keyboard.press('Enter');
    await page.keyboard.press('Enter');
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling').waitFor();
    delete state.meta['use-credit'];
    assert.equal(state.requests.filter(r => r.path.endsWith('/items/item-1/use-credit')).length, 1, `${label}: one play sent`);
    assert.equal(await tileOf('item-1').getAttribute('data-cd-scope'), 'item', `${label}: the played item shows its own pause`);
    assert.match(await tileOf('item-1').innerText(), es ? /^Espera (59|60) s$/ : /^Wait (59|60)s$/, `${label}: 60 s from the start`);
    assert.match(await tileOf('item-1').getAttribute('aria-label'), es ? /^Espera (59|60) segundos\. / : /^Wait (59|60) seconds\. /, `${label}: item screen-reader name`);
    for (const id of ['item-2', 'item-3']) {
      assert.equal(await tileOf(id).getAttribute('data-cd-scope'), 'viewer', `${label}: ${id} waits for the short pause`);
      assert.ok([9, 10].includes(await seconds(tileOf(id))), `${label}: ${id} shows 10 s`);
    }
    assert.equal(await focusedTile(), 'item-1', `${label}: focus kept`);
    const fill = await tileOf('item-1').evaluate(el => ({ from: Number(el.style.getPropertyValue('--cd-from')), ms: parseInt(el.style.getPropertyValue('--cd-ms'), 10), anim: getComputedStyle(el, '::before').animationName }));
    assert.ok(fill.from < 0.05 && fill.ms > 58000 && fill.anim === 'fx-cd-fill', `${label}: the item's fill animates over its own 60 s (${JSON.stringify(fill)})`);
    await live(es ? /otra cosa\. Espera \d+ segundos antes de reproducir Fixture audio otra vez\./ : /anything else\. Wait \d+ seconds before playing Fixture audio again\./);
    // Another item's sheet waits for the short pause only (checked first: it lasts 10 s).
    await page.evaluate(() => openDrawerById('item-3'));
    await page.locator('#preview-drawer.open').waitFor();
    assert.equal(await page.locator('.drawer-buy-btn.free').getAttribute('data-cd-scope'), 'viewer', `${label}: another item's sheet waits for the short pause only`);
    assert.match(await page.locator('.drawer-actions').innerText(), es ? /Pausa corta antes de tu siguiente reproducción/ : /Short pause before your next play/);
    await page.evaluate(() => closeDrawer());
    await tileOf('item-1').focus();
    await noOverflow(page, label);
    await axe(page, label);
    // Taps and direct calls on the item do nothing; no Twitch window opens.
    const before = posts();
    await page.evaluate(async () => {
      const audio = products.find(p => String(p.id) === 'item-1');
      document.querySelector('.fx-tile[data-id="item-1"] .price-btn').click();
      await buyWithCredits(audio, 'use_now');
      await buyWithCredits(audio, 'save');
      await buyWithBits(audio, 'use_now');
      await redeemSaved('item-1');
    });
    assert.equal(posts(), before, `${label}: nothing sent for the waiting item`);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, `${label}: no Twitch window for the waiting item`);
    // The item's sheet waits for its own pause and says so.
    await page.evaluate(() => openDrawerById('item-1'));
    await page.locator('#preview-drawer.open').waitFor();
    for (const selector of ['.drawer-buy-btn.bits', '.drawer-buy-btn.credits']) {
      assert.equal(await page.locator(selector).getAttribute('aria-disabled'), 'true', `${label}: ${selector} waits`);
      assert.equal(await page.locator(selector).getAttribute('data-cd-scope'), 'item', `${label}: ${selector} shows the item pause`);
      assert.ok(await seconds(page.locator(`${selector} .fx-cd__n`)) >= 50, `${label}: ${selector} item seconds`);
    }
    assert.match(await page.locator('.drawer-actions').innerText(), es ? /Pausa corta antes de que Fixture audio se pueda reproducir otra vez/ : /Short pause before Fixture audio can play again/, `${label}: sheet says why`);
    await noOverflow(page, `${label} sheet`);
    await axe(page, `${label} sheet`);
    await page.evaluate(() => closeDrawer());
    // The saved copy of the item waits for the item.
    await page.locator('.nav-tab').nth(1).click();
    const saved = page.locator('.btn-use-item[data-id="item-1"]');
    assert.equal(await saved.getAttribute('aria-disabled'), 'true', `${label}: saved copy waits`);
    assert.equal(await saved.getAttribute('data-cd-scope'), 'item', `${label}: saved copy shows the item pause`);
    await axe(page, `${label} saved`);
    await page.locator('.nav-tab').first().click();
    // After 10 s everything else opens; the item runs on with about 50 s, keeps focus and continues its fill.
    await tileOf('item-1').focus();
    await page.waitForFunction(() => !document.querySelector('.fx-tile[data-id="item-3"] .price-btn.is-cooling'), null, { timeout: 12000 });
    for (const id of ['item-2', 'item-3']) {
      assert.equal(await tileOf(id).getAttribute('aria-disabled'), null, `${label}: ${id} opens after the short pause`);
      assert.equal(await tileOf(id).isEnabled(), true);
    }
    assert.equal(await tileOf('item-1').getAttribute('data-cd-scope'), 'item', `${label}: the played item keeps waiting`);
    const rest = await seconds(tileOf('item-1'));
    assert.ok(rest >= 45 && rest <= 51, `${label}: about 50 s left on the item (${rest})`);
    assert.equal(await focusedTile(), 'item-1', `${label}: focus stays on the item through the redraw`);
    const after = await tileOf('item-1').evaluate(el => Number(el.style.getPropertyValue('--cd-from')));
    assert.ok(after > 0.1 && after < 0.3, `${label}: the redrawn fill continues where it was (${after})`);
    await live(es ? /Ya puedes reproducir otros artículos\./ : /You can play other items again\./);
    assert.equal(await page.locator('.btn-use-item[data-id="item-1"]').getAttribute('data-cd-scope'), 'item', `${label}: saved copy still waits`);
    const sent = posts();
    await page.evaluate(() => triggerFreeItem(products.find(p => String(p.id) === 'item-3')));
    assert.equal(posts(), sent + 1, `${label}: other items play while the item waits`);
    // A reload of the tab keeps the item pause; another account on the channel never has it.
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.locator('.price-btn').first().waitFor();
    await page.waitForFunction(() => overlayChecked && overlayConnected);
    assert.equal(await tileOf('item-1').getAttribute('data-cd-scope'), 'item', `${label}: item pause survives a reload`);
    assert.equal(await tileOf('item-3').getAttribute('aria-disabled'), null, `${label}: other items stay open after a reload`);
    const ready = (id, cooling) => page.waitForFunction(({ id, cooling }) => {
      const button = document.querySelector(`.fx-tile[data-id="${id}"] .price-btn`);
      return Boolean(button) && button.classList.contains('is-cooling') === cooling;
    }, { id, cooling });
    await page.evaluate(() => window.authorize({ token: 'other', channelId: '999983', userId: 'U-other-viewer' }));
    await ready('item-1', false);
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await ready('item-1', true);
    assert.equal(await tileOf('item-1').getAttribute('data-cd-scope'), 'item', `${label}: the item pause is back for its account`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Item pauses reported by the 5-second status check and other answers, several at once with different ends: each
  // item counts down and opens on its own, in order; a repeated report never stretches or redraws a pause; a pause the
  // status check or the message check reports during a tap's own checks stops the play before Twitch's window, credits
  // or a saved copy are used; a receipt Twitch already completed is still sent; malformed entries change nothing.
  {
    const items = [...fixtureItems,
      { ...fixtureItems[2], id: 'item-4', name: 'Fixture sticker' },
      { ...fixtureItems[0], id: 'item-5', name: 'Fixture horn', bitsPrice: 10, sku: 'bits10' },
      { ...fixtureItems[0], id: 'item-6', name: 'Fixture drum', bitsPrice: 10, sku: 'bits10' }];
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items, balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, owned: [{ channelExtensionItemID: 'item-3', quantity: 1 }] });
    await setConnected(true);
    const tileOf = (id) => page.locator(`.fx-tile[data-id="${id}"] .price-btn`);
    const scopeOf = (id) => tileOf(id).getAttribute('data-cd-scope');
    const seconds = async (locator) => Number((await locator.innerText()).match(/\d+/)?.[0]);
    const opened = (id, timeout) => page.waitForFunction((id) => !document.querySelector(`.fx-tile[data-id="${id}"] .price-btn.is-cooling`), id, { timeout });
    const count = (suffix) => state.requests.filter(r => r.path.endsWith(suffix)).length;
    // Malformed entries (no item, wrong type, too long, already over) pause nothing.
    state.meta.me = { cooldowns: [{ scope: 'item', durationMs: 5000, remainingMs: 5000 }, { scope: 'item', itemID: { id: 'item-1' }, durationMs: 5000, remainingMs: 5000 },
      { scope: 'item', itemID: 'x'.repeat(200), durationMs: 5000, remainingMs: 5000 }, { scope: 'item', itemID: 'item-4', durationMs: 5000, remainingMs: -1 }] };
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    await page.waitForTimeout(50);
    assert.equal(await page.locator('.is-cooling').count(), 0, 'malformed item pauses change nothing');
    // The server's clock: each status answer reports what is left of every running pause, like the real overlay check.
    const ends = {};
    const start = (key, span, left = span) => { ends[key] = { end: Date.now() + left, span }; };
    state.meta['overlay-status'] = () => ({ cooldowns: Object.entries(ends).map(([key, { end, span }]) => {
      const [scope, itemID] = key.split(':');
      return { scope, ...(itemID ? { itemID } : {}), durationMs: span, remainingMs: end - Date.now() };
    }).filter(entry => entry.remainingMs > 0) });
    // Another copy of the panel played two items: the panel's own next status check shows both, with their own ends.
    start('item:item-1', 10000, 8000);
    start('item:item-3', 14000, 12000);
    await page.locator('.fx-tile[data-id="item-3"] .price-btn.is-cooling').waitFor({ timeout: 7000 });
    assert.equal(await scopeOf('item-1'), 'item', 'polled item pause shown');
    assert.equal(await scopeOf('item-3'), 'item', 'second polled item pause shown');
    for (const id of ['item-2', 'item-4', 'item-5']) assert.equal(await tileOf(id).getAttribute('aria-disabled'), null, `${id} is not paused`);
    const [s1, s3] = [await seconds(tileOf('item-1')), await seconds(tileOf('item-3'))];
    assert.ok(s3 - s1 >= 3 && s3 - s1 <= 5, `each item shows its own seconds (${s1}, ${s3})`);
    const fills = await page.evaluate(() => ['item-1', 'item-3'].map(id => Number(document.querySelector(`.fx-tile[data-id="${id}"] .price-btn`).style.getPropertyValue('--cd-from'))));
    assert.ok(fills[0] >= 0.2 && fills[1] >= 0.14 && fills[0] > fills[1], `each fill starts where its own pause stands (${fills})`);
    // The same pauses reported again keep their ends and their buttons (no redraw, no flicker).
    const endsBefore = await page.evaluate(() => { window.probeTile = document.querySelector('.fx-tile[data-id="item-3"] .price-btn'); return ['item-1', 'item-3'].map(id => activeCooldown('item', id).end); });
    await page.evaluate(() => refreshOverlayStatus());
    await page.evaluate(() => refreshOverlayStatus());
    await page.waitForTimeout(50);
    const endsAfter = await page.evaluate(() => ['item-1', 'item-3'].map(id => activeCooldown('item', id).end));
    endsAfter.forEach((end, i) => assert.ok(Math.abs(end - endsBefore[i]) < 500, `a repeated report keeps the end (${end - endsBefore[i]} ms)`));
    assert.equal(await page.evaluate(() => document.querySelector('.fx-tile[data-id="item-3"] .price-btn') === window.probeTile), true, 'a repeated report does not redraw');
    // The earlier item opens first; the later one keeps waiting.
    await opened('item-1', 10000);
    assert.equal(await scopeOf('item-3'), 'item', 'the later item still waits');
    // This viewer plays the free sticker meanwhile: a short pause for everything and the sticker's own pause start.
    state.meta.purchase = { cooldowns: [{ scope: 'viewer', durationMs: 1500, remainingMs: 1500 }, { scope: 'item', itemID: 'item-4', durationMs: 9000, remainingMs: 9000 }] };
    await page.evaluate(() => triggerFreeItem(products.find(p => String(p.id) === 'item-4')));
    delete state.meta.purchase;
    // The server keeps both, so the following status checks report them too.
    start('viewer', 1500);
    start('item:item-4', 9000);
    await page.locator('.fx-tile[data-id="item-4"] .price-btn.is-cooling').waitFor();
    assert.equal(await scopeOf('item-1'), 'viewer', 'the short pause covers the other items');
    assert.equal(await scopeOf('item-3'), 'item', 'the polled item keeps its own pause');
    assert.equal(await scopeOf('item-4'), 'item', 'the played item shows its own pause');
    // Three different ends, in order: the short pause, then the polled item, then the played one.
    await opened('item-1', 4000);
    assert.equal(await scopeOf('item-3'), 'item');
    assert.equal(await scopeOf('item-4'), 'item');
    await opened('item-3', 8000);
    assert.equal(await scopeOf('item-4'), 'item', 'the played item opens last');
    await opened('item-4', 10000);
    assert.equal(await page.locator('.is-cooling').count(), 0, 'every pause is over');
    // From here a tap's own status check is the only one (the 5-second check pauses while the panel is hidden).
    await page.evaluate(() => { panelVisible = false; });
    const unseen = (id) => page.evaluate((id) => !activeCooldown('item', id), id);
    // A completed receipt is still sent while its item waits.
    await page.evaluate(() => openDrawerById('item-6'));
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    start('item:item-6', 6000);
    await page.evaluate(() => refreshOverlayStatus());
    await page.locator('.drawer-buy-btn.bits.is-cooling[data-cd-scope="item"]').waitFor();
    await page.evaluate(() => window.completeTransaction(window.tx('during-item-pause')));
    await page.waitForFunction(() => !actionInFlight);
    const paid = state.requests.find(r => r.path.endsWith('/items/item-6/purchase'));
    assert.equal(paid && JSON.parse(paid.body).transactionID, 'during-item-pause', 'a completed receipt is never held back by its item pause');
    await page.evaluate(() => closeDrawer());
    // Credits: the status check inside the tap reports the item's pause; nothing is used.
    start('item:item-1', 5000);
    assert.equal(await unseen('item-1'), true, 'the panel has not seen the credits pause yet');
    const credits = count('/use-credit');
    await page.evaluate(() => buyWithCredits(products.find(p => String(p.id) === 'item-1'), 'use_now'));
    assert.equal(count('/use-credit'), credits, 'a pause from the tap\'s status check stops the credits');
    assert.match(await page.locator('#toast-desc').innerText(), /Wait until the button fills up/);
    await page.locator('.fx-tile[data-id="item-1"] .price-btn.is-cooling[data-cd-scope="item"]').waitFor();
    // Bits: the same check stops Twitch's window.
    start('item:item-5', 5000);
    assert.equal(await unseen('item-5'), true, 'the panel has not seen the Bits pause yet');
    await page.evaluate(() => openDrawerById('item-5'));
    await page.locator('.drawer-buy-btn.bits:not(.is-cooling)').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 1, 'a pause from the tap\'s status check stops the Twitch window');
    await page.locator('.drawer-buy-btn.bits.is-cooling[data-cd-scope="item"]').waitFor();
    await page.evaluate(() => closeDrawer());
    // Voice message: the message check itself answers with the item's pause; it is checked again after that await.
    state.meta['tts-check'] = { cooldowns: [{ scope: 'item', itemID: 'item-2', durationMs: 5000, remainingMs: 5000 }] };
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('hello item pause');
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => !actionInFlight);
    delete state.meta['tts-check'];
    assert.equal(count('/items/item-2/tts-check'), 1, 'the message was checked');
    assert.equal(await page.evaluate(() => window.bitsCalls), 1, 'a pause from the message check stops the Twitch window');
    await page.locator('.drawer-buy-btn.bits.is-cooling[data-cd-scope="item"]').waitFor();
    assert.match(await page.locator('.drawer-actions').innerText(), /Short pause before Fixture voice can play again/);
    assert.equal(await page.locator('#tts-text-input').inputValue(), 'hello item pause', 'the message is kept');
    await page.evaluate(() => closeDrawer());
    // Saved copy: the tap's status check reports the item's pause; the copy stays saved.
    start('item:item-3', 5000);
    assert.equal(await unseen('item-3'), true, 'the panel has not seen the saved pause yet');
    const redeems = count('/redeem');
    await page.evaluate(() => redeemSaved('item-3'));
    assert.equal(count('/redeem'), redeems, 'a pause from the tap\'s status check keeps the saved copy');
    assert.match(await page.locator('#toast-desc').innerText(), /Wait until the button fills up/);
    await page.locator('.btn-use-item[data-id="item-3"].is-cooling[data-cd-scope="item"]').waitFor({ state: 'attached' });
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Complete status answers and the free pace. The overlay check's answer marked meta.cooldownsComplete lists every
  // running play pause of this channel and account (channel, viewer, freeOnly viewer, items; [] when none): pauses it
  // leaves out end and shorter ones are shortened, within 500 ms nothing moves; any other answer only makes pauses
  // longer. A channel pause that overtakes the viewer pause holds every button until it ends, and an item is announced
  // as open only when nothing else stops it. A complete answer older than a newer play answer or a re-authorization
  // never removes what came after it. A pause the tap's own status check reports stops credits and free plays before
  // the message check; a message edited (or a re-authorization) during the check stops the play. freeOnly viewer
  // pauses stop only free items and saved copies that cost nothing. Saved pauses with a non-finite span are dropped,
  // and an account switch never announces the earlier account's pause as over. Time is moved forward on the panel's
  // pauses and the fixture server's clock together, so no test waits out 60 s.
  {
    const items = [...fixtureItems, { ...fixtureItems[1], id: 'item-7', name: 'Fixture free voice', bitsPrice: 0, sku: 'dimafx_free' }];
    const owned = [{ channelExtensionItemID: 'item-1', quantity: 1, purchasePriceBits: 0, acquiredAt: new Date(Date.now() - day).toISOString() }];
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items, balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, owned });
    await setConnected(true);
    // Only the status checks this test asks for (the 5-second check pauses while the panel is hidden).
    await page.evaluate(() => { panelVisible = false; });
    const tileOf = (id) => page.locator(`.fx-tile[data-id="${id}"] .price-btn`);
    const scopeOf = (id) => tileOf(id).getAttribute('data-cd-scope');
    const seconds = async (locator) => Number((await locator.innerText()).match(/\d+/)?.[0]);
    const count = (suffix) => state.requests.filter(r => r.path.endsWith(suffix)).length;
    const plays = () => count('/use-credit') + count('/purchase') + count('/redeem');
    const cooling = (id, value = true) => page.waitForFunction(({ id, value }) => {
      const button = document.querySelector(`.fx-tile[data-id="${id}"] .price-btn`);
      return Boolean(button) && button.classList.contains('is-cooling') === value;
    }, { id, value });
    const shows = (id, scope) => page.waitForFunction(({ id, scope }) => document.querySelector(`.fx-tile[data-id="${id}"] .price-btn`)?.dataset.cdScope === scope, { id, scope });
    const liveText = () => page.evaluate(() => document.getElementById('fx-page-live').textContent);
    const clearLive = () => page.evaluate(() => { document.getElementById('fx-page-live').textContent = ''; });
    const live = (pattern) => page.waitForFunction(({ source, flags }) => new RegExp(source, flags).test(document.getElementById('fx-page-live').textContent), { source: pattern.source, flags: pattern.flags });
    const quiet = async (label) => { await page.waitForTimeout(450); assert.equal(await liveText(), '', label); };
    const held = async (endpoint) => {
      for (let i = 0; i < 500 && !state.release?.[endpoint]; i++) await new Promise(resolve => setTimeout(resolve, 10));
      assert.ok(state.release?.[endpoint], `${endpoint} answer held`);
    };
    const release = (endpoint) => { const resolve = state.release[endpoint]; delete state.release[endpoint]; resolve(); };
    const play = (id, via = 'credits') => page.evaluate(({ id, via }) => {
      const item = products.find(p => String(p.id) === id);
      return via === 'free' ? triggerFreeItem(item) : buyWithCredits(item, 'use_now');
    }, { id, via });
    // The fixture server's clock and timers: each complete status answer reports what is left of every running one.
    let skew = 0;
    const serverNow = () => Date.now() + skew;
    const timers = {};
    const run = (name, entry, span, left = span) => { timers[name] = { ...entry, span, end: serverNow() + left }; };
    const stopAll = () => { for (const name of Object.keys(timers)) delete timers[name]; };
    state.meta['overlay-status'] = () => ({ cooldownsComplete: true, cooldowns: Object.values(timers).filter(timer => timer.end > serverNow())
      .map(({ span, end, ...entry }) => ({ ...entry, durationMs: span, remainingMs: end - serverNow() })) });
    const poll = () => page.evaluate(() => refreshOverlayStatus());
    const advance = async (ms) => {
      skew += ms;
      await page.evaluate((ms) => { for (const entry of cooldowns.values()) { entry.start -= ms; entry.end -= ms; } tickCooldowns(); }, ms);
    };

    // t0: one credits play starts channel 3 s, viewer 10 s and item 60 s together (a partial answer, like the server).
    state.meta['use-credit'] = { cooldowns: [{ scope: 'channel', durationMs: 3000, remainingMs: 3000 }, { scope: 'viewer', durationMs: 10000, remainingMs: 10000 },
      { scope: 'item', itemID: 'item-1', durationMs: 60000, remainingMs: 60000 }] };
    await play('item-1');
    delete state.meta['use-credit'];
    run('channel', { scope: 'channel' }, 3000);
    run('viewer', { scope: 'viewer' }, 10000);
    run('item-1', { scope: 'item', itemID: 'item-1' }, 60000);
    await cooling('item-1');
    assert.equal(await scopeOf('item-1'), 'item', 'concurrent: the played item shows its own pause');
    assert.ok(await seconds(tileOf('item-1')) >= 59, 'concurrent: 60 s on the played item');
    assert.equal(await scopeOf('item-3'), 'viewer', 'concurrent: other items wait for the longest pause for everything (viewer 10 s)');
    assert.ok([9, 10].includes(await seconds(tileOf('item-3'))), 'concurrent: 10 s on other items');
    await live(/^Wait \d+ seconds before playing anything else\. Wait \d+ seconds before playing Fixture audio again\.$/);
    // t3: the channel pause ends under the viewer pause: nothing changes, nothing is said.
    await clearLive();
    await advance(3000);
    assert.equal(await scopeOf('item-3'), 'viewer', 'concurrent: the viewer pause runs on at t3');
    await quiet('concurrent: the channel pause ending under the viewer pause says nothing');
    // t9: someone else plays on the channel: a channel pause until t12 overtakes the viewer pause (ends t10).
    await advance(6000);
    run('channel', { scope: 'channel' }, 3000);
    await poll();
    await shows('item-3', 'channel');
    assert.ok([2, 3].includes(await seconds(tileOf('item-3'))), 'concurrent: the channel pause shows its 3 s');
    assert.equal(await scopeOf('item-1'), 'item', 'concurrent: the played item keeps its own pause at t9');
    await live(/^Wait 3 seconds before playing anything else\.$/);
    // t10: the viewer pause ends while the channel pause runs on: still paused, nothing announced as open.
    await clearLive();
    await advance(1000);
    assert.equal(await scopeOf('item-3'), 'channel', 'concurrent: the channel pause holds the buttons at t10');
    await quiet('concurrent: no "you can play" while the channel pause runs on');
    // t12: the channel pause ends: other items open; the played item runs on with about 48 s.
    await advance(2000);
    await cooling('item-3', false);
    await live(/^You can play other items again\.$/);
    const rest = await seconds(tileOf('item-1'));
    assert.ok(rest >= 47 && rest <= 49, `concurrent: about 48 s left on the played item at t12 (${rest})`);
    // A partial answer never shortens a pause.
    state.meta.me = { cooldowns: [{ scope: 'item', itemID: 'item-1', durationMs: 60000, remainingMs: 2000 }] };
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    await page.waitForTimeout(50);
    assert.ok(await seconds(tileOf('item-1')) >= 46, 'a partial answer does not shorten the item pause');
    // The streamer shortens the item timer to 14 s on the dashboard: the complete answer shortens it to 2 s left.
    await clearLive();
    run('item-1', { scope: 'item', itemID: 'item-1' }, 14000, 2000);
    await poll();
    await page.waitForFunction(() => Number(document.querySelector('.fx-tile[data-id="item-1"] .price-btn .fx-cd__n')?.textContent.match(/\d+/)?.[0]) <= 2);
    const shortFill = await tileOf('item-1').evaluate(el => Number(el.style.getPropertyValue('--cd-from')));
    assert.ok(shortFill > 0.8, `the shortened pause continues its own fill (${shortFill})`);
    assert.equal(await liveText(), '', 'a shortened pause is not announced as starting');
    await advance(2000);
    await cooling('item-1', false);
    await live(/^You can play Fixture audio again\.$/);

    // An item's own pause ends while the pause for everything runs on: no early "you can play" for the item.
    stopAll();
    state.meta['use-credit'] = { cooldowns: [{ scope: 'viewer', durationMs: 3000, remainingMs: 3000 }, { scope: 'item', itemID: 'item-1', durationMs: 6000, remainingMs: 6000 }] };
    await play('item-1');
    delete state.meta['use-credit'];
    run('viewer', { scope: 'viewer' }, 3000);
    run('item-1', { scope: 'item', itemID: 'item-1' }, 6000);
    await cooling('item-1');
    await live(/Wait \d+ seconds before playing Fixture audio again\./);
    await advance(2000);
    run('channel', { scope: 'channel' }, 7000);
    await poll();
    await shows('item-1', 'channel');
    await live(/^Wait \d+ seconds before playing anything else\.$/);
    await clearLive();
    await advance(4000);
    assert.equal(await scopeOf('item-1'), 'channel', 'the item still waits for the channel pause at t6');
    await quiet('no "you can play Fixture audio" while the channel pause runs on');
    await advance(3000);
    await cooling('item-1', false);
    await live(/^You can play items again\.$/);

    // Repeated within 500 ms nothing moves or redraws; a complete answer with [] ends every pause.
    stopAll();
    state.meta.me = { cooldowns: [{ scope: 'viewer', durationMs: 30000, remainingMs: 30000 }, { scope: 'item', itemID: 'item-3', durationMs: 30000, remainingMs: 30000 }] };
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    run('viewer', { scope: 'viewer' }, 30000, 29700);
    run('item-3', { scope: 'item', itemID: 'item-3' }, 30000);
    await cooling('item-3');
    const jitterBefore = await page.evaluate(() => { window.probeTile = document.querySelector('.fx-tile[data-id="item-3"] .price-btn'); return activeCooldown('viewer').end; });
    await poll();
    await page.waitForTimeout(50);
    const jitterAfter = await page.evaluate(() => activeCooldown('viewer').end);
    assert.ok(Math.abs(jitterAfter - jitterBefore) < 50, `300 ms less in a complete answer keeps the end (${jitterAfter - jitterBefore} ms)`);
    assert.equal(await page.evaluate(() => document.querySelector('.fx-tile[data-id="item-3"] .price-btn') === window.probeTile), true, 'jitter does not redraw');
    stopAll();
    await clearLive();
    await poll();
    await page.waitForFunction(() => !document.querySelector('.is-cooling'));
    await live(/^You can play items again\.$/);

    // An older complete answer never removes what a newer play answer started: the play was sent first, the status
    // check after it, the play answered first and the status check (read before the play counted) last.
    state.meta['use-credit'] = { cooldowns: [{ scope: 'viewer', durationMs: 10000, remainingMs: 10000 }, { scope: 'item', itemID: 'item-1', durationMs: 60000, remainingMs: 60000 }] };
    state.hold = { 'use-credit': true };
    const heldPlay = play('item-1');
    await held('use-credit');
    delete state.meta['use-credit'];
    state.hold = { 'overlay-status': true };
    const heldStatus = poll();
    await held('overlay-status');
    release('use-credit');
    await heldPlay;
    await cooling('item-1');
    release('overlay-status');
    await heldStatus;
    await page.waitForTimeout(100);
    assert.equal(await scopeOf('item-1'), 'item', 'an older complete answer keeps the newer item pause');
    assert.equal(await scopeOf('item-3'), 'viewer', 'an older complete answer keeps the newer viewer pause');
    run('viewer', { scope: 'viewer' }, 10000, 9800);
    run('item-1', { scope: 'item', itemID: 'item-1' }, 60000, 59800);
    await poll();
    assert.equal(await scopeOf('item-1'), 'item', 'the next complete answer names it and keeps it');
    // A complete answer asked for before a re-authorization only adds; the next one decides.
    stopAll();
    state.hold = { 'overlay-status': true };
    const beforeAuth = poll();
    await held('overlay-status');
    await page.evaluate(() => window.authorize({ token: 'fixture-again', channelId: '999983', userId: 'U-fixture-viewer' }));
    release('overlay-status');
    await beforeAuth;
    await page.waitForTimeout(100);
    assert.equal(await scopeOf('item-1'), 'item', 'a complete answer from before the re-authorization removes nothing');
    await poll();
    await page.waitForFunction(() => !document.querySelector('.is-cooling'));

    // A pause the tap's own status check reports stops credits and free plays before the message check.
    for (const [id, via] of [['item-2', 'credits'], ['item-7', 'free']]) {
      run(id, { scope: 'item', itemID: id }, 5000);
      await page.evaluate((id) => openDrawerById(id), id);
      await page.locator('#preview-drawer.open').waitFor();
      await page.locator('#tts-text-input').fill(`hello ${id}`);
      const checks = count(`/items/${id}/tts-check`);
      const sent = plays();
      await play(id, via);
      assert.equal(count(`/items/${id}/tts-check`), checks, `${via}: a paused item uses no message check`);
      assert.equal(plays(), sent, `${via}: a paused item sends no play`);
      assert.match(await page.locator('#toast-desc').innerText(), /Wait until the button fills up/, `${via}: says to wait`);
      delete timers[id];
      await poll();
      // A message edited while it is checked stops the play; the edited text waits for its own tap.
      state.hold = { 'tts-check': true };
      const tap = play(id, via);
      await held('tts-check');
      await page.evaluate(() => { document.getElementById('tts-text-input').value = 'edited while checked'; });
      release('tts-check');
      await tap;
      assert.equal(count(`/items/${id}/tts-check`), checks + 1, `${via}: the first message was checked`);
      assert.equal(plays(), sent, `${via}: an edited message is not played under the old check`);
      await page.evaluate(() => closeDrawer());
    }
    // A re-authorization during the message check stops a credits play too.
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#preview-drawer.open').waitFor();
    await page.locator('#tts-text-input').fill('hello again');
    const beforeReauth = plays();
    state.hold = { 'tts-check': true };
    const reauthTap = play('item-2');
    await held('tts-check');
    await page.evaluate(() => window.authorize({ token: 'fixture-third', channelId: '999983', userId: 'U-fixture-viewer' }));
    release('tts-check');
    await reauthTap;
    assert.equal(plays(), beforeReauth, 'a re-authorization during the message check stops the credits play');
    await page.evaluate(() => closeDrawer());
    await page.waitForFunction(() => !identityPending && !actionInFlight);

    // freeOnly: a free play answers with the plain viewer pause (3 s) and the free pace (10 s) together.
    stopAll();
    await clearLive();
    state.meta.purchase = { cooldowns: [{ scope: 'viewer', durationMs: 3000, remainingMs: 3000 }, { scope: 'viewer', freeOnly: true, durationMs: 10000, remainingMs: 10000 }] };
    await play('item-3', 'free');
    delete state.meta.purchase;
    run('viewer', { scope: 'viewer' }, 3000);
    run('free', { scope: 'viewer', freeOnly: true }, 10000);
    await shows('item-3', 'free');
    assert.equal(await scopeOf('item-1'), 'viewer', 'free pace: a paid item waits only for the plain viewer pause');
    assert.ok([2, 3].includes(await seconds(tileOf('item-1'))), 'free pace: 3 s on the paid item');
    assert.ok([9, 10].includes(await seconds(tileOf('item-3'))), 'free pace: 10 s on the free item');
    await live(/^Wait \d+ seconds before playing anything else\. Wait \d+ seconds before playing another free item\.$/);
    await page.locator('.nav-tab').nth(1).click();
    assert.equal(await page.locator('.btn-use-item[data-id="item-1"]').getAttribute('data-cd-scope'), 'free', 'free pace: a saved copy that cost nothing waits for it');
    await page.locator('.nav-tab').first().click();
    await advance(3000);
    await cooling('item-1', false);
    assert.equal(await scopeOf('item-3'), 'free', 'free pace: the free item runs on after the viewer pause');
    await live(/^You can play other items again\.$/);
    await page.evaluate(() => openDrawerById('item-3'));
    await page.locator('#preview-drawer.open').waitFor();
    assert.match(await page.locator('.drawer-actions').innerText(), /Short pause between free plays/, 'free pace: the sheet says why');
    await page.evaluate(() => closeDrawer());
    const freeSent = plays();
    await play('item-3', 'free');
    assert.equal(plays(), freeSent, 'free pace: a free play waits');
    await play('item-1');
    assert.equal(plays(), freeSent + 1, 'free pace: a paid play goes through');
    // A saved copy that cost Bits does not wait for the free pace.
    owned[0].purchasePriceBits = 5;
    await page.evaluate(() => refreshMe());
    await page.locator('.nav-tab').nth(1).click();
    assert.equal(await page.locator('.btn-use-item[data-id="item-1"]').getAttribute('aria-disabled'), null, 'free pace: a paid saved copy plays');
    await page.locator('.nav-tab').first().click();
    // The free pace cleared on the server (a complete answer without it) ends here too.
    await clearLive();
    delete timers.free;
    await poll();
    await cooling('item-3', false);
    await live(/^You can play free items again\.$/);

    // Saved pauses with a non-finite span are dropped on reload; valid ones come back with finite numbers.
    await page.evaluate((now) => sessionStorage.setItem('dimafx-cooldowns', JSON.stringify([
      { key: 'viewer|999983|U-fixture-viewer', end: now + 8000, span: 'Infinity' },
      { key: 'item|999983|U-fixture-viewer|item-3', end: now + 8000, span: 10000 },
    ])), Date.now());
    await page.reload();
    await page.waitForFunction(() => typeof window.authorize === 'function');
    const restored = await page.evaluate(() => [...cooldowns].map(([key, entry]) => ({ key, finite: Number.isFinite(entry.start) && Number.isFinite(entry.end) })));
    assert.deepEqual(restored, [{ key: 'item|999983|U-fixture-viewer|item-3', finite: true }], 'a non-finite saved span is dropped');
    await page.evaluate(() => window.authorize({ token: 'fixture', channelId: '999983', userId: 'U-fixture-viewer' }));
    await page.locator('.price-btn').first().waitFor();
    await page.waitForFunction(() => overlayChecked && overlayConnected);
    await page.evaluate(() => { panelVisible = false; });

    // An account switch never announces the earlier account's pause as over.
    state.meta.me = { cooldowns: [{ scope: 'viewer', durationMs: 5000, remainingMs: 5000 }] };
    await page.evaluate(() => refreshMe());
    delete state.meta.me;
    await live(/^Wait \d+ seconds before playing anything else\.$/);
    await clearLive();
    await page.evaluate(() => window.authorize({ token: 'other', channelId: '999983', userId: 'U-other-viewer' }));
    await cooling('item-3', false);
    await quiet('another account hears nothing about the earlier account\'s pause');
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // Item changes reach an open panel through the 5-second overlay check (itemsRev): read once per new revision, no
  // shimmer; filters, focus, typed message and a running checkout stay; a changed amount cancels a waiting credits
  // confirmation and is shown and announced in the open sheet; a removed item's sheet closes with focus kept on the
  // page and /me read again; a failed read keeps the list and retries; reads are deduped; a late answer for an older
  // authorization is dropped; PRICE_CHANGED on credits says so and reads the list again.
  {
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, items: fixtureItems.map(item => ({ ...item })), balance: 50,
      config: { quickPurchasePriority: 'credits_first', quickPurchaseAction: 'use_now' }, itemsRev: 'r1' });
    const reads = () => state.requests.filter(r => r.path.endsWith('/items')).length;
    const until = async (test) => { for (let i = 0; i < 150 && !test(); i++) await page.waitForTimeout(20); assert.ok(test()); };
    const change = async (rev, update) => { state.items = update(state.items); state.itemsRev = rev; await setConnected(true); };
    await setConnected(true);
    assert.equal(reads(), 1, 'same revision is not read again');
    // Credits confirmation on the tile, then the amount changes.
    const tile = page.locator('.fx-tile[data-id="item-1"] .price-btn');
    await tile.click();
    assert.match(await tile.innerText(), /Use 5\?/);
    await change('r2', items => items.map(item => (item.id === 'item-1' ? { ...item, bitsPrice: 10, sku: 'bits10' } : item)));
    await page.waitForFunction(() => products.find(item => item.id === 'item-1').priceValue === 10);
    assert.equal(reads(), 2, 'new revision read once');
    assert.match(await tile.innerText(), /10 credits/, 'stale confirmation cancelled');
    assert.equal(await page.evaluate(() => document.activeElement?.closest('.fx-tile')?.dataset.id), 'item-1', 'focus kept on the tile');
    assert.equal(await page.locator('#skeleton-loader.active').count(), 0, 'no shimmer');
    // Open sheet with a typed message and a filter: the new amount is shown and announced, nothing else moves.
    await page.locator('.fx-filter', { hasText: 'Voice' }).click();
    await page.evaluate(() => openDrawerById('item-2'));
    await page.locator('#tts-text-input').fill('my draft');
    await change('r3', items => items.map(item => (item.id === 'item-2' ? { ...item, bitsPrice: 25, sku: 'bits25' } : item)));
    await page.waitForFunction(() => selectedItem.priceValue === 25);
    assert.equal(await page.locator('#tts-text-input').inputValue(), 'my draft', 'typed message kept');
    assert.equal(await page.evaluate(() => document.activeElement?.id), 'tts-text-input', 'focus kept in the message box');
    assert.match(await page.locator('#drawer-subtitle').innerText(), /25 Bits/);
    assert.match(await page.locator('.drawer-buy-btn.bits').innerText(), /25 Bits/);
    assert.match(await page.locator('.drawer-actions').innerText(), /The amount changed\. Check it before you play\./);
    await page.waitForFunction(() => /now 25 Bits/.test(document.getElementById('fx-bits-live').textContent));
    assert.equal(await page.locator('.fx-filter[aria-pressed="true"]').innerText().then(text => text.startsWith('Voice')), true, 'filter kept');
    await axe(page, 'amount changed sheet');
    // A running Bits checkout keeps the item it started with.
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 1);
    await change('r4', items => items.map(item => (item.id === 'item-2' ? { ...item, bitsPrice: 30, sku: 'bits30' } : item)));
    await page.waitForFunction(() => products.find(item => item.id === 'item-2').priceValue === 30);
    assert.equal(await page.evaluate(() => pendingBitsPurchase?.item.sku), 'bits25', 'running checkout kept');
    await page.evaluate(() => window.completeTransaction(window.tx('refresh-tx')));
    await page.waitForFunction(() => !actionInFlight);
    const paid = JSON.parse(state.requests.find(r => r.path.endsWith('/items/item-2/purchase')).body);
    assert.equal(paid.sku, 'bits25', 'checkout sends its own SKU');
    assert.equal(paid.ttsText, 'my draft');
    // Removed while its sheet is open: the sheet closes, focus stays on the page, /me is read again.
    await page.locator('.fx-filter', { hasText: 'All' }).click();
    await page.locator('.fx-tile[data-id="item-1"] .fx-tile__open').click();
    await page.locator('#preview-drawer.open').waitFor();
    const meReads = state.requests.filter(r => r.path.endsWith('/me')).length;
    await change('r5', items => items.filter(item => item.id !== 'item-1'));
    await page.waitForFunction(() => !document.querySelector('#preview-drawer').classList.contains('open'));
    assert.match(await page.locator('#toast-desc').innerText(), /Fixture audio isn't available anymore\./);
    assert.equal(await page.evaluate(() => Boolean(document.activeElement && document.querySelector('.fx-app').contains(document.activeElement))), true, 'focus falls back inside the page');
    await until(() => state.requests.filter(r => r.path.endsWith('/me')).length > meReads);
    assert.equal(await page.locator('.fx-tile[data-id="item-1"]').count(), 0);
    await page.evaluate(() => buyWithCredits({ id: 'item-1', name: 'Fixture audio', priceValue: 5, sku: 'bits5', category: 'audio' }, 'use_now'));
    assert.equal(state.requests.filter(r => r.path.endsWith('/item-1/use-credit')).length, 0, 'a removed item cannot act');
    // A failed read keeps the list; the next check tries again.
    const count = await page.locator('.fx-tile').count();
    state.reply = { items: { status: 500 } };
    const failedFrom = reads();
    await change('r6', items => [...items, { ...fixtureItems[0], id: 'item-new', name: 'New one' }]);
    await until(() => reads() > failedFrom);
    await page.waitForTimeout(50);
    assert.equal(await page.locator('.fx-tile').count(), count, 'old list kept on failure');
    state.reply = null;
    await setConnected(true);
    await page.waitForFunction(() => products.some(item => item.id === 'item-new'));
    // Several reports of one new revision read it once.
    const dedupeFrom = reads();
    state.itemsRev = 'r7';
    state.items = state.items.map(item => (item.id === 'item-new' ? { ...item, name: 'Newer one' } : item));
    await page.evaluate(() => Promise.all([noteItemsRev('r7'), noteItemsRev('r7'), refreshItems()]));
    assert.equal(reads(), dedupeFrom + 1, 'one read per revision');
    // A late answer for an older authorization never replaces the list that authorization's own load read.
    state.holdNextItems = true;
    const kept = state.items;
    state.items = [...kept, { ...fixtureItems[0], id: 'stale-only', name: 'Stale' }];
    state.itemsRev = 'r8';
    await page.evaluate(() => { window.staleRead = noteItemsRev('r8'); });
    await until(() => typeof state.releaseItems === 'function');
    state.items = kept;
    await page.evaluate(() => window.authorize({ token: 'refreshed', channelId: '999983', userId: 'U-fixture-viewer' }));
    state.releaseItems();
    await page.evaluate(() => window.staleRead);
    assert.equal(await page.evaluate(() => products.some(item => item.id === 'stale-only')), false, 'stale answer dropped');
    // The server refuses credits at a changed amount: said so, and the list is read again.
    state.reply = { 'use-credit': { status: 409, code: 'PRICE_CHANGED' } };
    const priceFrom = reads();
    await page.evaluate(() => buyWithCredits(products.find(item => item.id === 'item-new'), 'use_now'));
    assert.match(await page.locator('#toast-desc').innerText(), /The amount changed\. Check it again\./);
    await until(() => reads() > priceFrom);
    assert.equal(JSON.parse(state.requests.filter(r => r.path.endsWith('/use-credit')).pop().body).expectedPrice, 5);
    state.reply = null;
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    assert.deepEqual(await page.evaluate(() => window.cspViolations), [], 'Twitch CSP violations');
    await context.close();
  }

  // The tap can be the first time we learn the dashboard changed the amount.
  // Never send the old SKU, even if the new list is slow or can't be read yet.
  {
    const { context, page, state, errors, setConnected } = await openStore({
      file: 'mobile.html', query: '?platform=mobile', viewport: { width: 360, height: 600 },
      items: fixtureItems.slice(0, 1), itemsRev: 'r1', balance: 0,
    });
    await setConnected(true);
    state.items = [{ ...fixtureItems[0], bitsPrice: 25, sku: 'bits25' }];
    state.itemsRev = 'r2';
    state.holdNextItems = true;
    await page.locator('.price-btn').click();
    for (let i = 0; i < 100 && !state.releaseItems; i++) await page.waitForTimeout(20);
    assert.ok(state.releaseItems, 'tap fetched a changed catalog');
    assert.equal(await page.evaluate(() => window.bitsCalls), 0);
    state.releaseItems();
    await page.waitForFunction(() => !actionInFlight && products[0].sku === 'bits25');
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, 'old amount never sent');
    assert.match(await page.locator('#toast-desc').innerText(), /amount changed/i);
    state.itemsRev = 'r3';
    state.reply = { items: { status: 503 } };
    await page.locator('.price-btn').click();
    await page.waitForFunction(() => !actionInFlight);
    assert.equal(await page.evaluate(() => window.bitsCalls), 0, 'failed refresh cannot start stale checkout');
    state.reply = null;
    await page.locator('.price-btn').click();
    await page.waitForFunction(() => window.lastSku === 'bits25');
    await page.locator('.card-title').click();
    await page.evaluate(() => window.cancelTransaction());
    assert.match(await page.locator('.drawer-actions').innerText(), /Twitch cancelled/);
    await page.locator('.drawer-buy-btn.bits').click();
    await page.waitForFunction(() => window.bitsCalls === 2);
    state.reply = { purchase: { status: 400, code: 'INVALID_BITS_RECEIPT' } };
    await page.evaluate(() => window.completeTransaction(window.tx('invalid')));
    await page.waitForFunction(() => !actionInFlight);
    assert.doesNotMatch(await page.locator('.drawer-actions').innerText(), /Waiting for Twitch/);
    assert.deepEqual(errors, []);
    await context.close();
  }

  // The sheet is modal for keyboards: the page behind it is inert, and closing returns focus to the tile.
  for (const theme of ['dark', 'light']) {
    const { context, page, errors, setConnected } = await openStore({ file: 'mobile.html', viewport: { width: 390, height: 844 }, theme, items: fixtureItems });
    await setConnected(true);
    await page.locator('.fx-tile[data-id="item-1"] .fx-tile__open').focus();
    await page.keyboard.press('Enter');
    await page.locator('#preview-drawer.open').waitFor();
    assert.equal(await page.locator('.fx-app').getAttribute('inert'), '', `${theme}: page behind the sheet is inert`);
    for (let i = 0; i < 12; i++) {
      await page.keyboard.press('Tab');
      assert.equal(await page.evaluate(() => !document.activeElement || document.activeElement === document.body || !document.querySelector('.fx-app').contains(document.activeElement)), true, `${theme}: Tab stays out of the page behind`);
    }
    await page.evaluate(() => renderLibrary());
    await page.keyboard.press('Escape');
    await page.waitForFunction(() => !document.querySelector('#preview-drawer').classList.contains('open'));
    assert.equal(await page.locator('.fx-app').getAttribute('inert'), null, `${theme}: inert removed`);
    assert.equal(await page.evaluate(() => document.activeElement?.closest('.fx-tile')?.dataset.id), 'item-1', `${theme}: focus back on the tile after a re-render`);
    await axe(page, `${theme} sheet closed`);
    assert.deepEqual(errors, [], `client errors: ${errors}`);
    await context.close();
  }

  // The actual OBS player with a mock socket and local image media. dimafx.html loads media-sources.js (the copy
  // chooser) before dimafx-player.js, so the player runs with it when the file exists and also without it (its
  // plain-link fallback). Only behaviour both player versions share is asserted; a status on the ack is optional.
  const publicDir = path.resolve('dimabot/src/server/routes/public');
  const source = await fs.readFile(path.join(publicDir, 'dimafx-player.js'), 'utf8');
  assert.doesNotMatch(source, /^(<<<<<<<|=======|>>>>>>>)( |$)/m, 'OBS player has unresolved merge conflict markers');
  const copyChooser = await fs.readFile(path.join(publicDir, 'media-sources.js'), 'utf8').catch(() => null);
  const png = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9ZQmcAAAAASUVORK5CYII=';
  for (const withChooser of copyChooser ? [true, false] : [false]) {
    const label = withChooser ? 'OBS player with media-sources.js' : 'OBS player without media-sources.js';
    const context = await browser.newContext();
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    await context.route('**/*', route => route.fulfill({ status: 200, contentType: 'text/html', body: '<div id="dimafx-player"></div>' }));
    const boot = async () => {
      await page.evaluate(() => {
        window.handlers = {}; window.emitted = [];
        window.io = (namespace, options) => {
          window.overlayNamespace = namespace; window.overlayAuth = options.auth;
          return { connected: true, on(name, fn) { window.handlers[name] = fn; }, emit(name, payload) { window.emitted.push({ name, payload }); } };
        };
      });
      if (withChooser) await page.addScriptTag({ content: copyChooser });
      await page.addScriptTag({ content: source });
    };
    await page.goto('http://127.0.0.1:4284/overlays/dimafx/999983?token=fixture');
    await boot();
    if (withChooser) assert.equal(await page.evaluate(() => typeof window.DimaMediaSources?.play), 'function', `${label}: copy chooser loaded`);
    await page.evaluate(() => window.handlers.connect());
    assert.equal(await page.evaluate(() => window.overlayNamespace), '/overlays/dimafx/999983', label);
    assert.equal(await page.evaluate(() => window.overlayAuth.token), 'fixture', label);
    assert.ok(await page.evaluate(() => window.emitted.some(e => e.name === 'dimafx-ready')), `${label}: ready on connect`);
    const acks = (id) => page.evaluate(id => window.emitted.filter(e => e.name === 'dimafx-ended' && e.payload?.triggerID === id).map(e => e.payload), id);
    const job = { triggerID: 'same-purchase', mediaType: 'image/png', volume: 100, url: png };
    await page.evaluate(job => { window.handlers['dimafx-play'](job); window.handlers['dimafx-play'](job); }, job);
    assert.equal(await page.locator('#dimafx-player img').count(), 1, `${label}: active job redelivery creates only one player`);
    await page.waitForFunction(() => window.emitted.some(e => e.name === 'dimafx-ended' && e.payload?.triggerID === 'same-purchase'), null, { timeout: 8000 });
    const [played] = await acks('same-purchase');
    if (played.status !== undefined) assert.equal(played.status, 'completed', `${label}: played job acknowledged as completed`);
    await page.evaluate(job => window.handlers['dimafx-play'](job), job);
    assert.equal(await page.locator('#dimafx-player img').count(), 0, `${label}: completed delivery is acknowledged without replay`);
    // Media that can't load is acknowledged too (never left hanging), and never as a completed play when a status is sent.
    const broken = { triggerID: 'broken-media', mediaType: 'image/png', volume: 100, url: 'data:image/png;base64,AAAA' };
    await page.evaluate(job => window.handlers['dimafx-play'](job), broken);
    await page.waitForFunction(() => window.emitted.some(e => e.name === 'dimafx-ended' && e.payload?.triggerID === 'broken-media'), null, { timeout: 15000 });
    const [failed] = await acks('broken-media');
    if (failed.status !== undefined) assert.equal(failed.status, 'failed', `${label}: broken media acknowledged as failed`);
    assert.equal(await page.locator('#dimafx-player img').count(), 0, `${label}: broken media removed`);
    await page.reload();
    await boot();
    await page.evaluate(job => window.handlers['dimafx-play'](job), job);
    assert.equal(await page.locator('#dimafx-player img').count(), 0, `${label}: completed receipt survives player reload`);
    assert.equal(await page.evaluate(() => window.emitted.find(e => e.name === 'dimafx-ended')?.payload?.triggerID), 'same-purchase', `${label}: reload re-acknowledges`);
    assert.deepEqual(errors, [], `${label}: errors ${errors}`);
    await context.close();
  }
  await ttsLimitCases();
  assert.deepEqual(escapedRequests, [], 'no request reached domdimabot.com');
  console.log('PASS: per-item custom voice message limits (tts.maxChars: maxlength/counter, limit edits while open, no silent cut, refused before checkout, stale TTS_TOO_LONG, en/es; alone: DIMAFX_CLIENT_ONLY=tts-limit), same-viewer reauth during Bits checkout (no shimmer or redraw, filter/scroll/focus/draft/checkout kept, actions wait for the new /me, same-viewer revocation clears identity, account switch fails closed with no draft carried), paid meta.cooldowns from the Bits answer, /me after reload and per-account isolation incl. late answers, server cooldowns (viewer/channel/tts, item pauses: 10 s for everything + 60 s for the played item from one play, own seconds/fill/announcements in en/es on tiles, sheet and Saved, focus through the redraw, reload, per account, polled pauses with different ends opening in order, repeated reports neither stretch nor redraw, pauses from the tap status or message check stop credits/Bits/saved before use, completed receipts never held back, malformed entries ignored, reduced motion; complete status answers (meta.cooldownsComplete) end and shorten pauses with 500 ms tolerance while partial answers only extend, concurrent channel 3 s/viewer 10 s/item 60 s with a channel pause overtaking at t9 until t12, no early item announcement while another pause runs, older complete answers never undo a newer play or re-authorization, paused credits/free plays use no message check, edited message or re-authorization during the check stops the play, freeOnly viewer pace for free items and zero-amount saved copies only, non-finite saved spans dropped, no stale announcement after an account switch; exact seconds + fill, aria-disabled focus kept, taps and direct calls ignored, never shortened, reload, per account, timed vs untimed 429, QUEUE_FULL/FREE_SAVED_LIMIT, reduced motion, last passed voice message), item refresh via itemsRev (once per revision, no shimmer, focus/filter/draft/checkout kept, amount change cancels credits confirm + shown/announced in sheet, removal closes sheet + /me, failure retry, dedupe, stale auth, PRICE_CHANGED + expectedPrice), one-tap mobile Bits with waiting/cancel/onError/silent feedback, late Bits flag + pending/empty/stale catalog (checking, retries, kept catalog, announced), ignored useBits watchdog (once, focus kept, no retry advice, own-item late answer, same-tier/message ambiguity to credits), lost-activation continuation (one fresh tap, ends on close/item/SKU/offline/identity/auth), INVALID_BITS_RECEIPT wording, receipt buyer parsing like the server, hosted API address (dimafx.domdimabot.com/v1, loopback /api only), Twitch product string fields, credits/saved make-good + unclear-answer + localized outcomes, pending receipts bound to their account (shared ID, logged-out to login, other open copies, blocked storage, final answers shown), modal sheet inert + focus return, WCAG 2.2 axe tags, viewer-text moderation before checkout (Bits + credits, blocked/outage/after-pay), preview sound off by default + remembered speaker toggle, keyboard-safe sheet, draft kept across token refresh, make-good toast, Twitch CSP on every view, isBitsEnabled off/on, Twitch catalog SKU/cost match, receipt + transactionID passthrough, other-viewer transactions ignored, retry/resume of paid completions, logged-out viewers, config view (CSP, es-MX, off-site link), Bits wording in en/es, panel/mobile offline gating, checkout preflight race, online purchase, filters, credits double-tap, custom voice message, saved redeem, identity/Spanish, no-ID custom blocking and opt-in/revocation, fixed voice, empty store, axe + overflow at 318/320/390 in dark and light, and the OBS player (with and without media-sources.js) deduplicating during playback/completion/reload and acknowledging broken media');
  }
} finally { await browser.close(); }
