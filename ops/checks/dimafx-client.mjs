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
async function openStore({ file, viewport, query = '', theme = 'dark', shared = true, config = { quickPurchasePriority: 'bits_first', quickPurchaseAction: 'use_now' }, balance = 10, items, owned = [], bits = true, catalog = null, userId = 'U-fixture-viewer', token = 'fixture', setup = null, setupArg }) {
  const context = await browser.newContext({ viewport, serviceWorkers: 'block' });
  const state = { connected: false, shared, requests: [], purchaseStatus: 200 };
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
      // state.reply['use-credit'] = { status, data } answers one endpoint the way a test needs.
      const override = state.reply?.[url.pathname.split('/').pop()];
      if (override) {
        const status = override.status || 200;
        return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(status >= 400 ? { error: true, status, message: 'Fixture failure', ...(override.code ? { code: override.code } : {}) } : { error: false, status, data: override.data }) });
      }
      let data = {};
      if (url.pathname.endsWith('/overlay-status')) data = { connected: state.connected };
      else if (url.pathname.endsWith('/tts-check')) data = state.ttsVerdict || { allowed: true };
      else if (url.pathname.endsWith('/me')) data = state.shared ? { identityShared: true, inventory } : { identityShared: false, inventory: null };
      else if (url.pathname.endsWith('/items')) data = items;
      else if (url.pathname.endsWith('/purchase') && state.purchaseStatus !== 200) {
        return route.fulfill({ status: state.purchaseStatus, contentType: 'application/json', body: JSON.stringify({ error: true, status: state.purchaseStatus, message: 'Fixture failure' }) });
      } else if (url.pathname.endsWith('/purchase') || url.pathname.endsWith('/use-credit') || url.pathname.endsWith('/redeem')) data = (url.pathname.endsWith('/purchase') && state.purchaseData) || { queued: true };
      if (url.pathname.endsWith('/me') && state.holdNextMe) {
        state.holdNextMe = false;
        await new Promise(resolve => { state.releaseMe = resolve; });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ error: false, data }) });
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
try {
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
    await page.waitForFunction(() => !actionInFlight, null, { timeout: 20000 });
    const quiet = `${await page.locator('.toast-title').innerText()} | ${await page.locator('#toast-desc').innerText()}`;
    assert.match(quiet, /No answer from Twitch yet \| If Twitch's Bits window is open, finish there\. If it never opened, no Bits were used\. If this keeps happening, check for a Twitch app update\./);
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

  // Mobile WebViews must receive useBits directly from the second tap, even on a fast connection.
  {
    const { context, page, setConnected } = await openStore({ file: 'mobile.html', query: '?platform=mobile', viewport: { width: 390, height: 844 }, items: fixtureItems.slice(0, 1) });
    await setConnected(true);
    await page.locator('.price-btn').click();
    await page.locator('#fx-bits-continue').waitFor();
    assert.equal(await page.evaluate(() => window.bitsCalls), 0);
    await page.locator('.drawer-buy-btn.bits').click();
    assert.equal(await page.evaluate(() => window.bitsCalls), 1);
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
    const { context, page, state, errors, setConnected } = await openStore({ file: 'panel.html', viewport: { width: 318, height: 500 }, query: `?language=${lang}`, items: fixtureItems, balance: 50,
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
    await page.evaluate(() => triggerFreeItem({ ...products.find(item => item.id === 'item-2'), priceValue: 0 }));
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
  assert.deepEqual(escapedRequests, [], 'no request reached domdimabot.com');
  console.log('PASS: late Bits flag + pending/empty/stale catalog (checking, retries, kept catalog, announced), ignored useBits watchdog (once, focus kept, no retry advice, own-item late answer, same-tier/message ambiguity to credits), lost-activation continuation (one fresh tap, ends on close/item/SKU/offline/identity/auth), INVALID_BITS_RECEIPT wording, receipt buyer parsing like the server, hosted API address (dimafx.domdimabot.com/v1, loopback /api only), Twitch product string fields, credits/saved make-good + unclear-answer + localized outcomes, pending receipts bound to their account (shared ID, logged-out to login, other open copies, blocked storage, final answers shown), modal sheet inert + focus return, WCAG 2.2 axe tags, viewer-text moderation before checkout (Bits + credits, blocked/outage/after-pay), preview sound off by default + remembered speaker toggle, keyboard-safe sheet, draft kept across token refresh, make-good toast, Twitch CSP on every view, isBitsEnabled off/on, Twitch catalog SKU/cost match, receipt + transactionID passthrough, other-viewer transactions ignored, retry/resume of paid completions, logged-out viewers, config view (CSP, es-MX, off-site link), Bits wording in en/es, panel/mobile offline gating, checkout preflight race, online purchase, filters, credits double-tap, custom voice message, saved redeem, identity/Spanish, no-ID custom blocking and opt-in/revocation, fixed voice, empty store, axe + overflow at 318/320/390 in dark and light, and the OBS player (with and without media-sources.js) deduplicating during playback/completion/reload and acknowledging broken media');
} finally { await browser.close(); }
