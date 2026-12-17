// Behavior check: the DimaFX review sandbox (dimafx/server/review: entry.html/css/js and portal.html/js/css).
//   - Serves those files itself on 127.0.0.1 under the same CSP and headers as dimafx/server/src/review.ts, and
//     answers the session routes here (GET /review/session 204/401, POST /review/exchange, POST /review/logout).
//     No server build, no Twitch, no API: anything else the page asks for fails the check.
//   - Entry: a valid invite fragment is exchanged and leads to /review/portal; a bad one shows the failure text.
//   - Portal: free play with the three cooldowns (channel 3 s, viewer 10 s, item 60 s, longest wins), simulated Bits
//     confirm and cancel, save for later and play the saved copy, local moderation before Bits (blocked word, link),
//     the real queue (Test, pause, Skip, Remove, two-step Clear), item create/validate/edit/hide/delete, reload keeps
//     the demo, Reset, local-only voices (localService) with captions fallback, no voice picker for the viewer,
//     es-MX, keyboard (skip link, dialog Escape returns focus, tab arrows), expiry by poll, by return to the tab
//     and by the 2 h cap (demo wiped), sign-out (POST then /review/).
//   - WCAG 2.2 AA (browser-kit axe) with dialogs open, no horizontal overflow at 320/390/1280 in dark and light,
//     no CSP violations, no request outside /review/.
// Run: node ops/checks/dimafx-review-browser.mjs   (DIMAFX_REVIEW_SOURCE=<dir> to test another copy of the files;
// SAAS_SCREENSHOT_DIR=<dir> saves screenshots). It overrides SAAS_PREVIEW_URL with its own loopback server.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const SOURCE = path.resolve(process.env.DIMAFX_REVIEW_SOURCE || path.join(here, '../../dimafx/server/review'));
for (const name of ['portal.html', 'portal.js', 'portal.css', 'entry.html', 'entry.css']) {
  assert.ok(fs.existsSync(path.join(SOURCE, name)), `missing ${name} in ${SOURCE} (set DIMAFX_REVIEW_SOURCE)`);
}
const HAS_ENTRY_SCRIPT = fs.existsSync(path.join(SOURCE, 'entry.js'));

// Same policy and headers as dimafx/server/src/review.ts (keep in step).
const POLICY = [
  "default-src 'none'", "script-src 'self'", "style-src 'self'", "img-src 'self' data:",
  "media-src 'self' blob:", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'",
].join('; ');
const HEADERS = {
  'Cache-Control': 'private, no-store', 'Content-Security-Policy': POLICY, 'Referrer-Policy': 'no-referrer',
  'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY', 'Cross-Origin-Resource-Policy': 'same-origin',
};
const FILES = {
  '/review/': ['entry.html', 'text/html'], '/review/entry-style': ['entry.css', 'text/css'], '/review/entry-script': ['entry.js', 'text/javascript'],
  '/review/portal': ['portal.html', 'text/html'], '/review/script': ['portal.js', 'text/javascript'], '/review/style': ['portal.css', 'text/css'],
};
const KEY = 'a'.repeat(64);

// What the mocked server answers; each test sets what it needs.
const server = { session: 204, exchange: 204, requests: [], exchanged: [], logouts: 0, origins: [] };
const httpServer = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://127.0.0.1');
  server.requests.push(`${req.method} ${url.pathname}`);
  const send = (status, body = '', type) => {
    res.writeHead(status, { ...HEADERS, ...(type ? { 'Content-Type': `${type}; charset=utf-8` } : {}) });
    res.end(body);
  };
  if (url.pathname === '/favicon.ico') return send(204);
  if (req.method === 'GET' && FILES[url.pathname]) {
    const [file, type] = FILES[url.pathname];
    const full = path.join(SOURCE, file);
    return fs.existsSync(full) ? send(200, fs.readFileSync(full), type) : send(404);
  }
  if (req.method === 'GET' && url.pathname === '/review/session') return send(server.session);
  if (req.method === 'POST' && url.pathname === '/review/exchange') {
    let body = '';
    req.on('data', (chunk) => { body += chunk; });
    req.on('end', () => { server.exchanged.push(body); server.origins.push(req.headers.origin || ''); send(server.exchange); });
    return undefined;
  }
  if (req.method === 'POST' && url.pathname === '/review/logout') {
    server.logouts += 1;
    server.origins.push(req.headers.origin || '');
    server.session = 401;
    return send(204);
  }
  return send(404);
});
await new Promise((resolve) => httpServer.listen(0, '127.0.0.1', resolve));
const BASE = `http://127.0.0.1:${httpServer.address().port}`;
process.env.SAAS_PREVIEW_URL = BASE;

const { withBrowser, open, layouts, noOverflow, axe, shot } = await import('./lib/browser-kit.mjs');

const STATE_KEY = 'dimafx-review-demo-v1';
const ALLOWED_REQUESTS = new Set([
  'GET /review/', 'GET /review/entry-style', 'GET /review/entry-script', 'POST /review/exchange', 'GET /review/portal',
  'GET /review/script', 'GET /review/style', 'GET /review/session', 'POST /review/logout', 'GET /favicon.ico',
]);
// Viewer copy follows Twitch guideline 6.5 (no buy/purchase/spend/price/cost/pay), also in Spanish.
const BANNED = { en: /\b(buy|bought|purchas\w*|spend\w*|spent|price\w*|cost\w*|pay\w*)\b/i, es: /\b(compr\w*|gast\w*|precio\w*|cost\w*|pag[oóa]\w*|pagar)\b/i };

async function until(check, label, timeout = 8000) {
  const start = Date.now();
  let last;
  while (Date.now() - start < timeout) {
    try { last = await check(); if (last) return last; } catch (error) { last = error; }
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  throw new Error(`timed out: ${label}${last instanceof Error ? ` (${last.message})` : ''}`);
}

/** Opens a page with CSP-violation capture; `clock` installs Playwright's fake clock first; `voices` stubs local voices. */
async function openPage(browser, { width = 390, height = 844, theme = 'dark', clock = false, voices = null, lang = 'en', path: to = '/review/portal' } = {}) {
  const view = await open(browser, { width, height, theme, apiHosts: [] });
  await view.context.addInitScript(({ voices, lang }) => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (event) => window.__csp.push(`${event.violatedDirective} ${event.blockedURI}`));
    Object.defineProperty(navigator, 'language', { get: () => (lang === 'es' ? 'es-MX' : 'en-US'), configurable: true });
    if (!voices) return;
    window.__spoken = [];
    const list = voices.map((voice) => ({ default: false, ...voice }));
    let current = null;
    window.SpeechSynthesisUtterance = class { constructor(text) { this.text = text; } };
    Object.defineProperty(window, 'speechSynthesis', {
      configurable: true,
      value: {
        getVoices: () => list,
        speak(utterance) {
          current = utterance;
          window.__spoken.push({ text: utterance.text, voice: utterance.voice && utterance.voice.voiceURI, lang: utterance.lang });
          setTimeout(() => { if (current === utterance) { current = null; utterance.onend?.(); } }, 300);
        },
        cancel() { current = null; },
        addEventListener() {},
      },
    });
  }, { voices, lang });
  if (clock) await view.page.clock.install({ time: new Date('2026-12-17T12:00:00Z') });
  view.page.setDefaultTimeout(5000);
  await view.goto(to);
  return view;
}

async function clean(view, label, { allow401 = false } = {}) {
  const { page } = view;
  assert.deepEqual(await page.evaluate(() => window.__csp || []), [], `${label}: CSP violations`);
  view.assertClean({ label });
  assert.deepEqual(view.blocked, [], `${label}: requests outside the loopback copy`);
  const errors = view.consoleErrors.filter((text) => !(allow401 && (label === 'entry failure' ? /status of 403/: /status of 401/).test(text)));
  assert.deepEqual(errors, [], `${label}: console errors`);
}

const isOpen = (page, id) => page.evaluate((dialogId) => document.getElementById(dialogId).open, id);
const sessionState = (page) => page.evaluate((key) => sessionStorage.getItem(key), STATE_KEY);
const text = (page, selector) => page.locator(selector).innerText();
async function showPanel(page, name) {
  const tab = page.locator(`#tab-${name}`);
  if (await tab.isVisible()) await tab.click();
}
async function playTile(page, id) {
  await showPanel(page, 'viewer');
  await page.locator(`#vp-grid [data-id="${id}"]`).click();
  await until(() => isOpen(page, 'detail-dlg'), `detail sheet for ${id}`);
}

await withBrowser(async (browser) => {
  // ---------------------------------------------------------------- entry page
  if (HAS_ENTRY_SCRIPT) {
    server.session = 204; server.exchange = 204;
    let view = await openPage(browser, { path: `/review/#${KEY}` });
    await until(() => view.page.url().endsWith('/review/portal'), 'valid invite opens the portal');
    assert.deepEqual(server.exchanged, [KEY], 'the invite key is sent once as the body');
    assert.equal(server.origins[0], BASE, 'exchange carries the page origin');
    await view.page.locator('#intro-title').waitFor();
    await clean(view, 'entry → portal');
    await view.close();

    server.exchange = 403;
    view = await openPage(browser, { path: `/review/#${'b'.repeat(64)}` });
    await until(async () => /could not verify/i.test(await text(view.page, '#status')), 'refused invite shows the failure text');
    assert.ok(!view.page.url().includes('#'), 'the invite fragment is dropped from the address');
    for (const layout of layouts({ widths: [320, 390] })) {
      await view.page.setViewportSize({ width: layout.width, height: layout.height });
      await view.page.emulateMedia({ colorScheme: layout.theme });
      await noOverflow(view.page, `entry ${layout.label}`);
      await axe(view.page, { label: `entry ${layout.label}` });
    }
    await clean(view, 'entry failure', { allow401: true });
    await view.close();
    server.exchange = 204;
  } else {
    console.log('entry.js not present: entry flow not checked');
  }

  // ---------------------------------------------------------------- layout, theme, accessibility (real time)
  server.session = 204;
  for (const layout of [...layouts({ widths: [320, 390, 1280] })]) {
    const view = await openPage(browser, layout);
    const { page } = view;
    await page.locator('#intro-title').waitFor();
    assert.equal(await page.locator('html').getAttribute('class'), layout.theme === 'dark' ? 'dark' : '', `${layout.label}: theme follows the system`);
    await noOverflow(page, layout.label);
    await axe(page, { label: layout.label });
    if (layout.width >= 1024) {
      for (const id of ['panel-viewer', 'panel-overlay', 'panel-streamer']) assert.ok(await page.locator(`#${id}`).isVisible(), `${layout.label}: ${id} visible together`);
      assert.equal(await page.locator('#ws-tabs').isVisible(), false, `${layout.label}: no view tabs on desktop`);
    } else {
      assert.ok(await page.locator('#ws-tabs').isVisible(), `${layout.label}: view tabs on phones`);
      assert.equal(await page.locator('#panel-overlay').isVisible(), false, `${layout.label}: one view at a time`);
    }
    await shot(page, `review-portal-${layout.theme}-${layout.width}`, { fullPage: true });

    // Dialogs: item detail (voice message), simulated Bits, item editor, confirm.
    await playTile(page, 's-say');
    assert.equal(await page.locator('#detail-dlg select, #panel-viewer select').count(), 0, `${layout.label}: no voice picker for the viewer`);
    await page.locator('#detail-msg').fill('Hello from the review sandbox');
    await page.locator('#detail-play').click();
    await until(() => isOpen(page, 'bits-dlg'), 'bits confirmation');
    await noOverflow(page, `${layout.label} bits dialog`);
    await axe(page, { label: `${layout.label} bits dialog` });
    await page.keyboard.press('Escape');
    await until(async () => !(await isOpen(page, 'bits-dlg')) && await isOpen(page, 'detail-dlg'), 'Escape closes only the top dialog');
    await axe(page, { label: `${layout.label} detail dialog` });
    await page.keyboard.press('Escape');
    await showPanel(page, 'streamer');
    await page.locator('#new-item-btn').click();
    await until(() => isOpen(page, 'item-dlg'), 'item editor');
    await page.locator('#item-save').click();
    await until(async () => (await page.locator('#f-name').getAttribute('aria-invalid')) === 'true', 'empty name is flagged');
    await noOverflow(page, `${layout.label} editor`);
    await axe(page, { label: `${layout.label} editor with an error` });
    await page.keyboard.press('Escape');
    await page.locator('#reset-btn').click();
    await until(() => isOpen(page, 'confirm-dlg'), 'reset confirm');
    await axe(page, { label: `${layout.label} confirm dialog` });
    await page.keyboard.press('Escape');
    if (layout.width === 390) {
      await page.locator('#lang-es').click();
      await until(async () => (await text(page, '#intro-title')) === 'Prueba DimaFX sin transmitir', 'Spanish');
      assert.equal(await page.locator('html').getAttribute('lang'), 'es-MX');
      await noOverflow(page, `${layout.label} es-MX`);
      await axe(page, { label: `${layout.label} es-MX` });
      await page.locator('#lang-en').click();
    }
    await clean(view, layout.label);
    await view.close();
  }

  // ---------------------------------------------------------------- viewer flows, cooldowns, queue, items (fake clock)
  {
    server.session = 204;
    const view = await openPage(browser, { clock: true });
    const { page } = view;
    await page.locator('#intro-title').waitFor();
    assert.equal(await text(page, '#walk-progress'), '0 of 6 done');
    assert.match(await text(page, '#vp-title'), /SampleStreamer/);

    await page.clock.pauseAt(new Date('2026-12-17T12:00:15Z'));
    // Free play: one tap in the sheet, plays on the overlay, starts all three timers.
    await playTile(page, 's-wave');
    assert.match(await text(page, '#detail-play'), /Free/);
    await page.locator('#detail-play').click();
    await until(async () => !(await isOpen(page, 'detail-dlg')), 'sheet closes after a free play');
    await until(async () => /SampleViewer/.test(await text(page, '#stage-layer')), 'alert on the overlay');
    assert.match(await page.locator('#stage-live').textContent(), /SampleViewer played Wave Hello/);
    assert.match(await page.locator('#queue-list').textContent(), /Wave Hello.*Playing/s);
    const secs = (id) => page.locator(`#vp-grid [data-id="${id}"] .tile-btn__secs`).textContent();
    assert.equal(await secs('s-confetti'), '10s', 'viewer cooldown (10 s) beats the channel one (3 s)');
    assert.equal(await secs('s-wave'), '60s', 'the item timer (60 s) runs at the same time');
    assert.match(await text(page, '#vp-wait'), /10s/);
    await playTile(page, 's-confetti');
    assert.match(await text(page, '#detail-wait'), /Channel cooldown 3s.*Your cooldown 10s/);
    assert.equal(await page.locator('#detail-play').getAttribute('aria-disabled'), 'true');
    await page.locator('#detail-play').press('Enter');
    assert.ok(await isOpen(page, 'detail-dlg'), 'a cooling play does nothing but explain');
    await page.keyboard.press('Escape');
    // The display ticks twice per second. Advance through the first tick past 3 seconds.
    await page.clock.runFor(3500);
    assert.equal(await secs('s-confetti'), '7s');
    await playTile(page, 's-confetti');
    assert.doesNotMatch(await text(page, '#detail-wait'), /Channel/, 'channel timer over after 3 s');
    await page.keyboard.press('Escape');
    await page.clock.runFor(7000);
    assert.equal(await secs('s-confetti'), '', 'ready after the viewer cooldown');
    assert.equal(await secs('s-wave'), '50s', 'item timer still running');
    assert.equal(await page.locator('#vp-wait').isVisible(), false);
    await page.clock.runFor(50_000);
    assert.equal(await secs('s-wave'), '');
    assert.match(await text(page, '#stats'), /Alerts played\s*1/, 'the alert finished on its own');

    // Voice message: checked locally before the (simulated) Bits confirmation.
    await playTile(page, 's-say');
    const play = async (message) => { await page.locator('#detail-msg').fill(message); await page.locator('#detail-play').click(); };
    await play('');
    assert.match(await text(page, '#detail-msg-error'), /Type a message/);
    await play('this has a Spoiler in it');
    assert.match(await text(page, '#detail-msg-error'), /blocked word/);
    await play('visit www.example.com now');
    assert.match(await text(page, '#detail-msg-error'), /links/);
    assert.equal(await isOpen(page, 'bits-dlg'), false, 'refused messages never reach the Bits step');
    await play('Hello from the review sandbox');
    await until(() => isOpen(page, 'bits-dlg'), 'simulated Bits confirmation');
    assert.match(await text(page, '#bits-dlg'), /uses no Bits/);
    assert.equal(await text(page, '#bits-confirm'), 'Use 100 Bits (simulated)');
    await page.locator('#bits-dlg [data-close]').click();
    assert.ok(await isOpen(page, 'detail-dlg'), 'cancel keeps the sheet');
    assert.doesNotMatch(await page.locator('#queue-list').textContent(), /review sandbox/, 'cancel plays nothing');
    await page.locator('#detail-play').click();
    await page.locator('#bits-confirm').click();
    await until(async () => !(await isOpen(page, 'detail-dlg')), 'both dialogs close');
    assert.match(await page.locator('#queue-list').textContent(), /“Hello from the review sandbox”/);
    assert.match(await page.locator('#queue-list').textContent(), /100 simulated Bits/);
    assert.match(await text(page, '#stats'), /Simulated Bits\s*100/);
    await showPanel(page, 'streamer');
    await page.locator('#st-tab-mod').click();
    const log = await text(page, '#mod-log');
    assert.match(log, /Allowed/); assert.match(log, /Refused: blocked word “spoiler”/i); assert.match(log, /Refused: link/);
    const enCopy = await page.locator('#panel-viewer').textContent();
    assert.ok(!BANNED.en.test(enCopy), `viewer copy avoids buy/spend/price words: ${enCopy.match(BANNED.en)?.[0]}`);

    // Save for later, then play the saved copy once the cooldown ends.
    await playTile(page, 's-confetti');
    await page.locator('#detail-save').click();
    await until(() => isOpen(page, 'bits-dlg'), 'save confirmation');
    assert.match(await text(page, '#bits-desc'), /Save “Confetti Burst”/);
    await page.locator('#bits-confirm').click();
    await until(async () => (await text(page, '#vp-saved-count')) === '1', 'saved count');
    await page.locator('#vp-tab-saved').click();
    const savedPlay = page.getByRole('button', { name: 'Play saved Confetti Burst' });
    assert.equal(await savedPlay.getAttribute('aria-disabled'), 'true', 'saved copies respect cooldowns');
    await page.clock.runFor(10_500);
    assert.equal(await savedPlay.getAttribute('aria-disabled'), 'false');
    await savedPlay.click();
    await until(async () => (await text(page, '#vp-saved-count')) === '0', 'saved copy used');
    assert.match(await page.locator('#queue-list').textContent(), /Saved copy/);
    await page.locator('#vp-tab-items').click();

    // Queue: streamer tests skip every cooldown; pause, remove, skip, clear.
    await showPanel(page, 'overlay');
    await page.locator('#pause-btn').click();
    assert.equal(await page.locator('#pause-btn').getAttribute('aria-pressed'), 'true');
    await showPanel(page, 'streamer');
    await page.locator('#st-tab-items').click();
    for (const name of ['Neon Glow', 'Big Shake', 'Victory Fanfare']) await page.getByRole('button', { name: `Test ${name} on the overlay` }).click();
    await showPanel(page, 'overlay');
    await page.clock.runFor(25_000);
    assert.match(await text(page, '#queue-summary'), /Nothing playing\. 3 waiting\. Overlay paused\./, 'paused overlay holds the queue');
    assert.ok(await page.locator('#stage-paused').isVisible());
    await page.getByRole('button', { name: 'Remove Big Shake from the queue' }).click();
    assert.doesNotMatch(await page.locator('#queue-list').textContent(), /Big Shake/);
    assert.ok(await page.evaluate(() => document.getElementById('panel-overlay').contains(document.activeElement)), 'focus stays in the queue after Remove');
    await page.locator('#pause-btn').click();
    await until(async () => /Playing “Neon Glow”/.test(await text(page, '#queue-summary')), 'resume plays the next');
    await page.getByRole('button', { name: 'Skip Neon Glow' }).click();
    await until(async () => /Playing “Victory Fanfare”/.test(await text(page, '#queue-summary')), 'skip moves on');
    await showPanel(page, 'streamer');
    for (const name of ['Neon Glow', 'Big Shake']) await page.getByRole('button', { name: `Test ${name} on the overlay` }).click();
    await showPanel(page, 'overlay');
    await page.locator('#clear-btn').click();
    await until(() => isOpen(page, 'confirm-dlg'), 'clear asks first');
    assert.match(await text(page, '#confirm-desc'), /Removes 2 waiting alerts/);
    await page.locator('#confirm-ok').click();
    await until(async () => /Playing “Victory Fanfare”\.$/.test(await text(page, '#queue-summary')), 'clear keeps only the playing alert');
    assert.equal(await page.locator('#queue-list > li').count(), 1);

    // Items: validate, create, show to viewers, edit, hide, reload keeps it, delete.
    await showPanel(page, 'streamer');
    await page.locator('#new-item-btn').click();
    await page.locator('#item-save').click();
    assert.match(await text(page, '#f-name-error'), /Give the item a name/);
    assert.equal(await page.evaluate(() => document.activeElement.id), 'f-name', 'focus moves to the first error');
    await page.locator('#f-name').fill('Review Rocket');
    await page.locator('#kind-choices input[value="sound"]').check();
    await page.locator('#f-bits').selectOption('500');
    await page.locator('#f-cd').fill('5000');
    await page.locator('#item-save').click();
    assert.match(await text(page, '#f-cd-error'), /0 to 3600/);
    await page.locator('#f-cd').fill('30');
    await page.locator('#item-save').click();
    await until(async () => !(await isOpen(page, 'item-dlg')), 'editor closes on save');
    assert.match(await text(page, '#items-list'), /Review Rocket/);
    const rocketTile = page.locator('#vp-grid button', { hasText: 'Review Rocket' });
    assert.equal(await rocketTile.count(), 1, 'new item reaches the viewer panel');
    assert.match(await rocketTile.getAttribute('aria-label'), /500 Bits/);
    await page.getByRole('button', { name: 'Edit Review Rocket' }).click();
    assert.equal(await page.locator('#f-name').inputValue(), 'Review Rocket');
    await page.locator('#f-bits').selectOption('0');
    await page.locator('#item-save').click();
    await until(async () => /Free/.test(await rocketTile.getAttribute('aria-label')), 'edit shows in the viewer panel');
    await page.reload();
    await page.locator('#intro-title').waitFor();
    await showPanel(page, 'streamer');
    assert.match(await text(page, '#items-list'), /Review Rocket/, 'reload keeps the demo (this tab)');
    await page.getByRole('switch', { name: 'Review Rocket on offer' }).click();
    await until(async () => (await page.locator('#vp-grid button', { hasText: 'Review Rocket' }).count()) === 0, 'hidden items leave the viewer panel');
    await page.getByRole('button', { name: 'Delete Review Rocket' }).click();
    await until(() => isOpen(page, 'confirm-dlg'), 'delete asks first');
    await page.locator('#confirm-ok').click();
    await until(async () => !/Review Rocket/.test(await text(page, '#items-list')), 'item deleted');
    assert.notEqual(await page.evaluate(() => document.activeElement?.tagName), 'BODY', 'focus is kept after a delete');

    // Reset brings the samples back and clears the rest.
    await page.locator('#reset-btn').click();
    await page.locator('#confirm-ok').click();
    await until(async () => (await text(page, '#stats')).match(/Alerts played\s*0/), 'reset clears stats');
    assert.equal(await page.locator('#items-list > li').count(), 6);
    assert.equal(await page.locator('#queue-list > li').count(), 0);
    assert.equal(await text(page, '#walk-progress'), '0 of 6 done');

    // Spanish copy in the viewer panel avoids the same words.
    await page.locator('#lang-es').click();
    await playTile(page, 's-say');
    const esCopy = `${await page.locator('#panel-viewer').textContent()} ${await page.locator('#detail-dlg').textContent()}`;
    assert.ok(!BANNED.es.test(esCopy), `Spanish viewer copy avoids compra/gasto/precio words: ${esCopy.match(BANNED.es)?.[0]}`);
    await page.keyboard.press('Escape');
    await page.locator('#lang-en').click();

    // Expiry by the periodic poll: the demo is wiped and the end screen shows.
    server.session = 401;
    await page.clock.runFor(60_000);
    await until(() => page.locator('#ended').isVisible(), 'poll ends the session');
    assert.equal(await sessionState(page), null, 'demo data wiped on expiry');
    assert.equal(await page.locator('#app').innerHTML(), '', 'no sample data left in the page');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'ended-title');
    await page.clock.resume();
    await axe(page, { label: 'session ended' });
    await clean(view, 'flows', { allow401: true });
    await view.close();
  }

  // ---------------------------------------------------------------- local voices, keyboard, return-to-tab expiry
  {
    server.session = 204;
    const view = await openPage(browser, {
      width: 1280, height: 900, clock: true, voices: [
        { name: 'Local English', lang: 'en-US', voiceURI: 'local-en', localService: true, default: true },
        { name: 'Local Español', lang: 'es-MX', voiceURI: 'local-es', localService: true },
        { name: 'Cloud Voice', lang: 'en-US', voiceURI: 'cloud-en', localService: false },
      ],
    });
    const { page } = view;
    await page.locator('#intro-title').waitFor();
    // First Tab on a fresh page reaches the skip link, which moves focus to <main>.
    await page.keyboard.press('Tab');
    assert.equal(await page.evaluate(() => document.activeElement.className), 'skip');
    await page.keyboard.press('Enter');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'main');
    await page.locator('#st-tab-set').click();
    const options = await page.locator('#voice-select option').allTextContents();
    assert.deepEqual(options, ['Automatic: Local English', 'Local English', 'Local Español', 'Captions only (no voice)'], 'only local voices');
    assert.match(await text(page, '#voice-status'), /2 voices run on this device/);
    assert.match(await text(page, '#voice-note'), /Sound is off/, 'sound starts off');
    await page.locator('#sound-btn').click();
    assert.match(await text(page, '#voice-note'), /Local English/, 'automatic = a real local voice');
    await page.locator('#voice-select').selectOption('local-es');
    await page.locator('#st-tab-items').click();
    await page.getByRole('button', { name: 'Test Say It on Stream on the overlay' }).click();
    await page.clock.runFor(100);
    assert.deepEqual(await page.evaluate(() => window.__spoken.at(-1)), { text: 'This is a test message from the streamer.', voice: 'local-es', lang: 'es-MX' });
    assert.match(await page.locator('#stage-layer').textContent(), /“This is a test message from the streamer\.”/, 'captions show with the voice');
    await page.clock.runFor(1500);
    assert.match(await text(page, '#queue-summary'), /Nothing playing/, 'alert ends when the voice ends');
    await page.locator('#st-tab-set').click();
    await page.locator('#voice-select').selectOption('none');
    await page.locator('#st-tab-items').click();
    const before = await page.evaluate(() => window.__spoken.length);
    await page.getByRole('button', { name: 'Test Say It on Stream on the overlay' }).click();
    await page.clock.runFor(100);
    assert.equal(await page.evaluate(() => window.__spoken.length), before, 'captions only speaks nothing');

    // Keyboard: open a tile with Enter, Escape returns focus, tab arrows.
    await page.locator('#vp-grid [data-id="s-confetti"]').focus();
    await page.keyboard.press('Enter');
    await until(() => isOpen(page, 'detail-dlg'), 'Enter opens the sheet');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'detail-play');
    await page.keyboard.press('Escape');
    await until(async () => (await page.evaluate(() => document.activeElement.dataset.id)) === 's-confetti', 'focus returns to the tile');
    await page.locator('#st-tab-items').focus();
    await page.keyboard.press('ArrowRight');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'st-tab-mod');
    assert.ok(await page.locator('#st-mod-panel').isVisible());
    await page.keyboard.press('End');
    assert.ok(await page.locator('#st-set-panel').isVisible());

    // Coming back to the tab checks the session at once.
    server.session = 401;
    await page.clock.runFor(5000);
    assert.equal(await page.locator('#ended').isVisible(), false);
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await until(() => page.locator('#ended').isVisible(), 'return to the tab ends an expired session');
    assert.equal(await sessionState(page), null);
    await page.locator('#lang-es').click();
    assert.equal(await text(page, '#ended-title'), 'Tu sesión de revisión terminó', 'language still switches on the end screen');
    await clean(view, 'voices + keyboard', { allow401: true });
    await view.close();
  }

  // ---------------------------------------------------------------- 2 h cap, then sign-out
  {
    server.session = 204;
    let view = await openPage(browser, { clock: true });
    await view.page.locator('#intro-title').waitFor();
    await view.page.clock.fastForward(2 * 60 * 60 * 1000);
    await until(() => view.page.locator('#ended').isVisible(), 'the tab never outlives 2 hours');
    assert.equal(await sessionState(view.page), null);
    await clean(view, '2 h cap');
    await view.close();

    server.session = 204;
    server.logouts = 0;
    view = await openPage(browser, {});
    const { page } = view;
    await page.locator('#intro-title').waitFor();
    assert.ok(await sessionState(page), 'demo stored in this tab');
    await page.locator('#logout-btn').click();
    await until(() => page.url().endsWith('/review/'), 'sign-out goes to /review/');
    assert.equal(server.logouts, 1, 'one POST /review/logout');
    assert.equal(server.origins.at(-1), BASE, 'logout carries the page origin');
    assert.equal(await sessionState(page), null, 'demo wiped on sign-out');
    await clean(view, 'sign-out', { allow401: true });
    await view.close();
  }
});

httpServer.close();
const unexpected = [...new Set(server.requests)].filter((request) => !ALLOWED_REQUESTS.has(request));
assert.deepEqual(unexpected, [], 'requests outside the review routes');
console.log('dimafx-review-browser: all checks passed');
