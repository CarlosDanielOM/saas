/**
 * Behavior check: site speed, block A (2026-11-30).
 *
 *  - The Angular shell holds English only. The prerendered landing has a small inline entry:
 *    no Spanish dictionary, PostHog, socket.io, AST Blocks editor or lucide icons, and
 *    stays under 1.1 MB unpacked.
 *  - Spanish loads on demand: a stored Spanish reader gets Spanish on /login and on the
 *    prerendered landing; the language link goes directly to the other prerender.
 *  - PostHog is not in the startup bundle and loads after the first render; calls made before
 *    then are replayed with sendBeacon: the first $pageview reaches the (mocked) PostHog host.
 *    OBS sources never contact PostHog. Nothing reaches the real one.
 *  - Loading screen: in the client-rendered shell, gone once the page renders, never in the
 *    prerendered landing, and never on OBS sources (/overlays, /pet) or the demo recorder.
 *  - Logo: only the copy the theme shows is downloaded. Avatars: Twitch 300×300 pictures
 *    are requested at 150×150 (72 px) and 70×70 (32 px).
 *  - The lazy commands and error pages still render.
 *
 * Every outside host is mocked or unresolvable: api.domdimabot.com and the PostHog hosts
 * resolve to nothing, Twitch avatars are answered with a 1×1 PNG.
 */
import assert from 'node:assert/strict';
import { mkdirSync } from 'node:fs';
import { createRequire } from 'node:module';
import { gunzipSync } from 'node:zlib';

const tools = process.env.SAAS_BROWSER_TOOLS || '/opt/saas-browser-tools';
const require = createRequire(`${tools}/package.json`);
const { chromium } = require('playwright');

const base = process.env.SAAS_PREVIEW_URL;
assert.ok(base, 'SAAS_PREVIEW_URL is required');
const previewUrl = new URL(base);
// A non-localhost name, so AnalyticsService does not opt out of capturing.
const siteHost = 'speedcheck.test';
const site = `http://${siteHost}:${previewUrl.port}`;
const shots = process.env.SAAS_SCREENSHOT_DIR || '/tmp/site-speed-shots';
mkdirSync(shots, { recursive: true });

const get = async (path) => {
  const res = await fetch(`${base}${path}`);
  assert.equal(res.status, 200, `${path} must be served`);
  return res.text();
};
const lookup = (dict, key) => key.split('.').reduce((acc, part) => acc?.[part], dict);
const en = JSON.parse(await get('/assets/i18n/en.json'));
const es = JSON.parse(await get('/assets/i18n/es.json'));
const T = {
  loginTitleEn: lookup(en, 'login.title'),
  loginTitleEs: lookup(es, 'login.title'),
  heroLoginEs: lookup(es, 'landing.hero.loginWith'),
  toggleEn: lookup(en, 'commands.public.languageToggle'),
  darkActiveEn: lookup(en, 'landing.theme.darkActive'),
  heroLoginEn: lookup(en, 'landing.hero.loginWith'),
  searchEn: lookup(en, 'commands.public.searchPlaceholder')
};
for (const [name, value] of Object.entries(T)) assert.equal(typeof value, 'string', `missing string ${name}`);

// ---------------------------------------------------------------------------------------
// 1. Startup bundle (static imports reachable from main, in both HTML entry points).
const chunkCache = new Map();
const chunk = async (file) => {
  if (!chunkCache.has(file)) chunkCache.set(file, await get(`/${file}`));
  return chunkCache.get(file);
};
const staticImports = (code) =>
  [...code.matchAll(/(?:import|export)\s*(?:[^"'();]*?from\s*)?["']\.\/([\w.-]+\.js)["']/g)].map((m) => m[1]);
async function startupClosure(html, { withPreloads = false } = {}) {
  const main = html.match(/<script src="(main-[A-Z0-9]+\.js)"/)?.[1];
  assert.ok(main, 'entry HTML must reference main-*.js');
  // The shared bundle is main and its static imports. With preloads, also everything the
  // HTML preloads up front (on the prerendered landing that includes the landing page's
  // own chunk, which legitimately uses lucide icons).
  const roots = withPreloads ? [...html.matchAll(/<link rel="modulepreload" href="([\w.-]+\.js)"/g)].map((m) => m[1]) : [];
  const seen = new Set();
  const todo = [main, ...roots];
  while (todo.length) {
    const file = todo.pop();
    if (seen.has(file)) continue;
    seen.add(file);
    todo.push(...staticImports(await chunk(file)));
  }
  return seen;
}
// Spanish-only sentences (long, absent from English) prove the Spanish dictionary is not in startup.
const spanishOnly = [];
(function collect(esNode, enNode) {
  for (const [key, value] of Object.entries(esNode)) {
    if (spanishOnly.length >= 25) return;
    if (value && typeof value === 'object') collect(value, enNode?.[key] ?? {});
    else if (typeof value === 'string' && value.length > 40 && !/[{}<"\\]/.test(value) && value !== enNode?.[key]) spanishOnly.push(value);
  }
})(es, en);
assert.ok(spanishOnly.length >= 10, 'expected Spanish-only sentences to look for');

const csrHtml = await get('/login');
const landingHtml = await get('/');
for (const path of ['/', '/es']) {
  const page = path === '/' ? landingHtml : await get(path);
  const inline = page.match(/<script type="module" id="landing-entry">([\s\S]*?)<\/script>/)?.[1];
  assert.ok(inline && Buffer.byteLength(inline) < 14_000, path + ' small inline landing entry');
  assert.doesNotMatch(page, /<script\b[^>]*\ssrc=|<link\b[^>]*\srel="modulepreload"/, path + ' no eagerly loaded scripts');
  assert.doesNotMatch(inline, /__posthog|THREE\.WebGLRenderer:|app-blocks-editor/);
}
{
  const label = 'client-rendered shell';
  const html = csrHtml;
  const files = await startupClosure(html);
  const code = (await Promise.all([...files].map(chunk))).join('\n');
  const bytes = Buffer.byteLength(code);
  assert.ok(bytes < 1_100_000, `${label}: startup JS is ${bytes} bytes, expected < 1.1 MB`);
  for (const [marker, what] of [['__posthog', 'PostHog'], ['engine.io', 'socket.io'], ['app-blocks-editor', 'AST Blocks editor'], ['lucide-angular', 'lucide icons'], ['THREE.WebGLRenderer:', 'three.js']]) {
    assert.ok(!code.includes(marker), `${label}: ${what} must not be in the startup bundle`);
  }
  const leaked = spanishOnly.filter((text) => code.includes(JSON.stringify(text).slice(1, -1)));
  assert.deepEqual(leaked, [], `${label}: Spanish dictionary text found in the startup bundle`);
  assert.ok(code.includes(T.loginTitleEn), `${label}: English dictionary must ship in the startup bundle`);
  const preloaded = await startupClosure(html, { withPreloads: true });
  const preloadedBytes = Buffer.byteLength((await Promise.all([...preloaded].map(chunk))).join('\n'));
  assert.ok(preloadedBytes < 1_500_000, `${label}: preloaded JS is ${preloadedBytes} bytes, expected < 1.5 MB`);
  const preloadedCode = (await Promise.all([...preloaded].map(chunk))).join('\n');
  for (const marker of ['__posthog', 'engine.io', 'THREE.WebGLRenderer:']) {
    assert.ok(!preloadedCode.includes(marker), `${label}: ${marker} must not be preloaded`);
  }
  console.log(`startup bundle (${label}): shared ${files.size} files ${(bytes / 1024).toFixed(0)} KB; with preloads ${preloaded.size} files ${(preloadedBytes / 1024).toFixed(0)} KB unpacked`);
}

// ---------------------------------------------------------------------------------------
// 2. Loading screen markup.
assert.ok(csrHtml.includes('id="boot-splash"'), 'client-rendered shell must contain the loading screen');
assert.ok(!landingHtml.includes('boot-splash'), 'prerendered landing must not contain the loading screen');

// ---------------------------------------------------------------------------------------
// Browser helpers.
const browser = await chromium.launch({
  headless: true,
  args: [
    '--no-sandbox',
    // PostHog drops events from automated browsers (navigator.webdriver, HeadlessChrome UA).
    '--disable-blink-features=AutomationControlled',
    `--host-resolver-rules=MAP ${siteHost} 127.0.0.1, MAP api.domdimabot.com ~NOTFOUND, MAP tadd.domdimabot.com ~NOTFOUND, MAP *.posthog.com ~NOTFOUND`
  ]
});
const DESKTOP_UA = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36';
const PNG_1PX = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');
const TWITCH_300 = (id) => `https://static-cdn.jtvnw.net/jtv_user_pictures/${id}-profile_image-300x300.png`;
const LIVE = {
  liveChannels: [
    { channelID: '1', channel: 'speedcheck_one', viewers: 120, profileImageUrl: TWITCH_300('aaa'), botPlatforms: ['twitch'], planTier: 'pro' },
    { channelID: '2', channel: 'speedcheck_two', viewers: 40, profileImageUrl: TWITCH_300('bbb'), botPlatforms: ['twitch'], planTier: 'free' }
  ]
};

async function open({ width = 390, theme = 'dark', language = null, path = '/', slow = false } = {}) {
  const context = await browser.newContext({ viewport: { width, height: 900 }, userAgent: DESKTOP_UA });
  // Production is HTTPS. The test origin is plain http, where crypto.randomUUID (used for
  // the OAuth state) does not exist, so provide it for the sign-in case.
  await context.addInitScript(() => {
    if (typeof crypto.randomUUID !== 'function') {
      crypto.randomUUID = () => '10000000-1000-4000-8000-100000000000'.replace(/[018]/g, (c) =>
        (Number(c) ^ (crypto.getRandomValues(new Uint8Array(1))[0] & (15 >> (Number(c) / 4)))).toString(16));
    }
  });
  await context.addInitScript(({ theme, language }) => {
    try {
      if (theme === 'light') localStorage.setItem('theme', 'light');
      if (language) localStorage.setItem('userLanguage', language);
    } catch { /* storage unavailable */ }
  }, { theme, language });
  const state = { requests: [], events: [], errors: [], dclAt: null, posthogHost: [], beacons: 0 };
  await context.route(/^https:\/\/(?:tadd\.domdimabot\.com|[^/]*\.posthog\.com)\//, async (route) => {
    const request = route.request();
    state.posthogHost.push(request.url());
    const body = request.postDataBuffer();
    if (body) state.events.push(decodeEvents(body));
    if (request.resourceType() === 'ping' || request.resourceType() === 'beacon') state.beacons += 1;
    const isScript = /\.js(?:\?|$)/.test(new URL(request.url()).pathname);
    await route.fulfill({ status: 200, contentType: isScript ? 'application/javascript' : 'application/json', body: isScript ? '' : '{}' });
  });
  await context.route(/^https:\/\/api\.domdimabot\.com\/config\/site\/analytics(?:\?|$)/, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ error: false, status: 200, data: LIVE }) }));
  await context.route(/^https:\/\/static-cdn\.jtvnw\.net\//, (route) => route.fulfill({ status: 200, contentType: 'image/png', body: PNG_1PX }));
  const page = await context.newPage();
  page.on('request', (request) => state.requests.push({ url: request.url(), afterDcl: state.dclAt !== null }));
  page.on('domcontentloaded', () => { state.dclAt ??= Date.now(); });
  page.on('pageerror', (error) => state.errors.push(String(error)));
  if (slow) {
    const cdp = await context.newCDPSession(page);
    await cdp.send('Network.enable');
    await cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 400, downloadThroughput: 60 * 1024, uploadThroughput: 60 * 1024 });
  }
  await page.goto(`${site}${path}`, { waitUntil: slow ? 'commit' : 'load' });
  return { context, page, state };
}

function decodeEvents(buffer) {
  let text = buffer.toString('utf8');
  try { if (buffer[0] === 0x1f && buffer[1] === 0x8b) text = gunzipSync(buffer).toString('utf8'); } catch { /* not gzip */ }
  if (text.startsWith('data=')) {
    const raw = decodeURIComponent(text.slice(5).split('&')[0]);
    try { text = Buffer.from(raw, 'base64').toString('utf8'); } catch { text = raw; }
  }
  return text;
}

const until = async (fn, label, timeout = 15000) => {
  const start = Date.now();
  for (;;) {
    const value = await fn();
    if (value) return value;
    if (Date.now() - start > timeout) throw new Error(`timed out: ${label}`);
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
};
const scriptBody = async (url) => (url.startsWith(site) ? chunk(new URL(url).pathname.slice(1)) : '');

try {
  // -------------------------------------------------------------------------------------
  // 3. Landing (English, dark, desktop): logo copies, avatars, PostHog after load, $pageview queued.
  {
    const { context, page, state } = await open({ width: 1280 });
    await page.getByRole('link', { name: T.toggleEn }).waitFor();
    await page.locator('#live .lf-spotlight__main img').waitFor();
    const brand = [...new Set(state.requests.map((r) => r.url).filter((u) => u.includes('/assets/brand/')).map((u) => u.split('/').pop()))].sort();
    assert.deepEqual(brand, ['mark-on-dark.png', 'wordmark-on-dark.png'], `dark desktop must fetch only the dark logo, got ${brand}`);
    const avatars = await page.locator('#live img').evaluateAll((imgs) => imgs.map((img) => img.getAttribute('src')));
    assert.ok(avatars.some((src) => src === TWITCH_300('aaa').replace('300x300', '150x150')), `72 px avatar must use 150x150: ${avatars}`);
    assert.ok(avatars.some((src) => src === TWITCH_300('bbb').replace('300x300', '70x70')), `32 px avatar must use 70x70: ${avatars}`);
    assert.ok(!state.requests.some((r) => r.url.includes('300x300')), 'no 300x300 avatar may be requested');

    await until(() => state.posthogHost.length > 0, 'PostHog loads');
    const scripts = state.requests.filter((r) => r.url.startsWith(site) && r.url.endsWith('.js'));
    const posthogChunks = [];
    for (const r of scripts) if ((await scriptBody(r.url)).includes('__posthog')) posthogChunks.push(r);
    assert.ok(posthogChunks.length >= 1, 'PostHog chunk must be requested');
    assert.ok(posthogChunks.every((r) => r.afterDcl), 'PostHog must be requested only after the page has started (after DOMContentLoaded)');
    const pageview = await until(() => state.events.find((text) => text.includes('"$pageview"')), 'queued $pageview delivered', 20000);
    assert.ok(state.beacons > 0, 'events captured before PostHog loaded must be replayed with sendBeacon');
    assert.match(pageview, /"page_category":\s*"landing"/, 'pageview must carry the properties captured before PostHog loaded');
    // Switching theme fetches the copy that becomes visible.
    await page.getByRole('button', { name: T.darkActiveEn }).click();
    await until(() => state.requests.some((r) => r.url.endsWith('/assets/brand/mark-on-light.png')), 'light logo loads after switching theme');
    assert.deepEqual(state.errors, []);
    await context.close();
  }
  // Light theme, desktop: only the light copies, before and after hydration.
  {
    const { context, page, state } = await open({ width: 1280, theme: 'light' });
    await page.getByRole('link', { name: T.toggleEn }).waitFor();
    await page.waitForTimeout(500);
    const brand = [...new Set(state.requests.map((r) => r.url).filter((u) => u.includes('/assets/brand/')).map((u) => u.split('/').pop()))].sort();
    assert.deepEqual(brand, ['mark-on-light.png', 'wordmark-on-light.png'], `light desktop must fetch only the light logo, got ${brand}`);
    await context.close();
  }
  // Sign-in clicked twice before PostHog is ready: the redirect carries the stored OAuth state.
  {
    const { context, page } = await open({ width: 1280 });
    const twitch = [];
    await context.route(/^https:\/\/id\.twitch\.tv\//, (route) => { twitch.push(route.request().url()); return route.fulfill({ status: 200, contentType: 'text/html', body: 'twitch' }); });
    const login = page.getByRole('button', { name: T.heroLoginEn }).first();
    await login.waitFor();
    await login.evaluate((button) => { button.click(); setTimeout(() => button.click(), 150); });
    await until(() => twitch.length > 0, 'redirect to Twitch');
    const stored = (await context.storageState()).origins.find((o) => o.origin.includes(siteHost))?.localStorage.find((item) => item.name === 'dimasite.oauth.state')?.value;
    const sent = new URL(twitch[0]).searchParams.get('state');
    assert.ok(stored && sent === stored, `redirect state ${sent} must match the stored state ${stored}`);
    await context.close();
  }
  // Light theme, phone: only the light mark (wordmark hidden under 400 px).
  {
    const { context, page, state } = await open({ width: 390, theme: 'light' });
    await page.getByRole('link', { name: T.toggleEn }).waitFor();
    await page.waitForTimeout(500);
    const brand = [...new Set(state.requests.map((r) => r.url).filter((u) => u.includes('/assets/brand/')).map((u) => u.split('/').pop()))].sort();
    assert.deepEqual(brand, ['mark-on-light.png'], `light phone must fetch only the light mark, got ${brand}`);
    await context.close();
  }

  // -------------------------------------------------------------------------------------
  // 4. Spanish on demand.
  const spanishChunk = async (state) => {
    for (const r of state.requests.filter((r) => r.url.startsWith(site) && r.url.endsWith('.js'))) {
      if ((await scriptBody(r.url)).includes(T.loginTitleEs)) return r;
    }
    return null;
  };
  {
    const { context, page, state } = await open({ path: '/' });
    await page.getByRole('link', { name: T.toggleEn }).waitFor();
    await page.waitForTimeout(800);
    assert.equal(await spanishChunk(state), null, 'English reader must not download Spanish before toggling');
    await page.getByRole('link', { name: T.toggleEn }).click();
    await page.getByText(T.heroLoginEs, { exact: true }).first().waitFor();
    assert.equal(new URL(page.url()).pathname.replace(/\/$/, ''), '/es');
    assert.equal(await page.evaluate(() => localStorage.getItem('userLanguage')), 'es');
    assert.equal(await spanishChunk(state), null, 'the Spanish prerender needs no app dictionary');
    assert.equal(await page.evaluate(() => document.documentElement.lang), 'es-MX');
    assert.deepEqual(state.errors, []);
    await context.close();
  }
  for (const path of ['/login', '/']) {
    const { context, page, state } = await open({ path, language: 'es' });
    const expected = path === '/login' ? T.loginTitleEs : T.heroLoginEs;
    await page.getByText(expected, { exact: true }).first().waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.lang), 'es-MX');
    assert.deepEqual(state.errors, []);
    await context.close();
  }

  // -------------------------------------------------------------------------------------
  // 5. Loading screen: shown on a slow client-rendered load, gone after render.
  for (const theme of ['dark', 'light']) {
    const { context, page, state } = await open({ path: '/login', theme, slow: true });
    await page.waitForSelector('#boot-splash', { state: 'attached' });
    await page.waitForTimeout(1200);
    const visible = await page.evaluate(() => {
      const el = document.getElementById('boot-splash');
      return el ? Number(getComputedStyle(el).opacity) : -1;
    });
    if (visible > 0.9) await page.screenshot({ path: `${shots}/boot-splash-${theme}-390.png` });
    assert.ok(visible > 0.9, `loading screen must be visible during a slow load (opacity ${visible})`);
    await page.getByText(T.loginTitleEn, { exact: true }).waitFor({ timeout: 120000 });
    await page.waitForSelector('#boot-splash', { state: 'detached', timeout: 5000 });
    assert.deepEqual(state.errors, []);
    await context.close();
  }
  // Fast load: never appears (fades in only after 0.4 s) and is removed.
  {
    const { context, page } = await open({ path: '/login' });
    await page.getByText(T.loginTitleEn, { exact: true }).waitFor();
    await page.waitForSelector('#boot-splash', { state: 'detached', timeout: 5000 });
    await context.close();
  }
  // OBS sources and the demo recorder: removed before first paint.
  // OBS sources and the demo recorder: removed before first paint, and no analytics at all.
  for (const path of ['/overlays/speedcheck-0000', '/overlays/duel/1', '/overlays;mode=obs/duel/1', '/pet/speedcheck', '/pet;x=1/speedcheck', '/mocks/dev/demo', '/%6Fverlays/speedcheck']) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 720 }, userAgent: DESKTOP_UA });
    const analytics = [];
    await context.route(/^https:\/\/(?:tadd\.domdimabot\.com|[^/]*\.posthog\.com)\//, (route) => { analytics.push(route.request().url()); return route.abort(); });
    const page = await context.newPage();
    const atParse = [];
    await page.exposeBinding('reportSplash', (_source, present) => atParse.push(present));
    await page.addInitScript(() => {
      document.addEventListener('DOMContentLoaded', () => window.reportSplash(Boolean(document.getElementById('boot-splash'))));
    });
    await page.goto(`${site}${path}`, { waitUntil: 'domcontentloaded' });
    await until(() => atParse.length > 0, `DOMContentLoaded report for ${path}`);
    assert.deepEqual(atParse, [false], `${path}: loading screen must be gone before first paint`);
    await page.waitForTimeout(path.includes(';') ? 3000 : 1500);
    assert.deepEqual(analytics, [], `${path}: must not contact PostHog`);
    await context.close();
  }

  // -------------------------------------------------------------------------------------
  // 6. Lazy pages still render.
  {
    const { context, page, state } = await open({ path: '/commands/speedcheck' });
    await page.locator('app-public-commands-page').waitFor({ state: 'attached' });
    await until(async () => (await page.locator('app-public-commands-page').innerText()).length > 0, 'commands page renders');
    assert.ok(!state.requests.some((r) => r.url.includes('/socket.io/')), 'commands page must not open socket.io');
    await context.close();
  }
  {
    const { context, page, state } = await open({ path: '/404' });
    await page.locator('.lf[data-code="404"]').waitFor();
    assert.deepEqual(state.errors, []);
    await context.close();
  }

  console.log('PASS SITE SPEED A: English-only startup bundle, Spanish on demand (toggle, stored, prerendered), PostHog after first render with queued $pageview (beacon), OAuth state on double click, theme-switch logo, loading screen (slow/fast/OBS/demo), single logo copy, sized avatars, lazy commands + error pages');
} finally {
  await browser.close();
}
