/**
 * Behavior check: site speed, block B (2026-11-30).
 *
 *  - three.js is not in the static bundle of the login page, the app shell or the
 *    dashboard, and a plain /login visit never downloads it.
 *  - The dashboard registers only the ECharts parts it uses (no full ECharts build).
 *  - Public commands page: no layout shift when the list arrives after the first paint
 *    (API answers delayed by 1 s), and the streamer avatar is the 150×150 picture.
 *  - Tip page avatar is the 150×150 picture.
 *
 * Serve a local channel fixture with a delayed response to force late data.
 */
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';

const tools = process.env.SAAS_BROWSER_TOOLS || '/opt/saas-browser-tools';
const require = createRequire(`${tools}/package.json`);
const { chromium } = require('playwright');

const base = process.env.SAAS_PREVIEW_URL;
assert.ok(base, 'SAAS_PREVIEW_URL is required');
const STREAMER = 'test';

const get = async (path) => {
  const res = await fetch(`${base}${path}`);
  assert.equal(res.status, 200, `${path} must be served`);
  return res.text();
};
const chunks = new Map();
const chunk = async (file) => {
  if (!chunks.has(file)) chunks.set(file, await get(`/${file}`));
  return chunks.get(file);
};
const staticImports = (code) =>
  [...code.matchAll(/(?:import|export)\s*(?:[^"'();]*?from\s*)?["']\.\/([\w.-]+\.js)["']/g)].map((m) => m[1]);
const dynamicImports = (code) => [...code.matchAll(/import\(\s*["']\.\/([\w.-]+\.js)["']\s*\)/g)].map((m) => m[1]);
async function closure(roots) {
  const seen = new Set();
  const todo = [...roots];
  while (todo.length) {
    const file = todo.pop();
    if (seen.has(file)) continue;
    seen.add(file);
    todo.push(...staticImports(await chunk(file)));
  }
  return seen;
}
const codeOf = async (files) => (await Promise.all([...files].map(chunk))).join('\n');

// ---------------------------------------------------------------------------------------
// 1. Static bundles. Find each lazy page chunk by its component selector, then follow its
// static imports (what the browser must download before that page can render).
const shell = await get('/login');
const main = shell.match(/<script src="(main-[A-Z0-9]+\.js)"/)?.[1];
assert.ok(main, 'client-rendered shell must reference main-*.js');
const lazy = new Set();
for (const file of await closure([main])) for (const d of dynamicImports(await chunk(file))) lazy.add(d);
// Route chunks can import further lazy chunks (e.g. the authenticated layout's children).
for (let round = 0; round < 3; round++) {
  for (const file of [...lazy]) for (const d of dynamicImports(await chunk(file))) lazy.add(d);
}
const withSelector = async (selector) => {
  const hits = [];
  for (const file of lazy) if ((await chunk(file)).includes(`selectors:[["${selector}"]]`)) hits.push(file);
  assert.ok(hits.length, `no chunk defines ${selector}`);
  return hits;
};
const pages = {
  login: await withSelector('app-login-page'),
  layout: await withSelector('app-authenticated-layout'),
  dashboard: await withSelector('app-dashboard'),
  history: await withSelector('app-dashboard-history-chart')
};
for (const [name, roots] of Object.entries(pages)) {
  // The page chunk plus the shared startup bundle (main), so moving a library into main fails too.
  const code = await codeOf(await closure([main, ...roots]));
  assert.ok(!code.includes('THREE.WebGLRenderer:'), `${name}: three.js must not be in the page's static bundle`);
  if (name === 'dashboard') {
    assert.ok(!code.includes('series.line') && !code.includes('engine.io'), 'chart and live transport must be lazy');
  }
  if (name === 'history') {
    // ECharts registers each series class as type="series.<name>"; the full build ships many
    // (scatter, treemap, gauge…), the dashboard needs only line. (Words like "sankey" also sit
    // in ECharts' built-in locale strings, so they are no marker.)
    const series = [...new Set([...code.matchAll(/type="series\.([a-zA-Z]+)"/g)].map((m) => m[1]))].sort();
    assert.deepEqual(series, ['line'], `dashboard: only the line series may be registered, found ${series}`);
  }
  console.log(`${name}: ${(Buffer.byteLength(code) / 1024).toFixed(0)} KB unpacked static JS`);
}

// ---------------------------------------------------------------------------------------
// Browser.
const TWITCH_300 = 'https://static-cdn.jtvnw.net/jtv_user_pictures/speedcheck-profile_image-300x300.png';
const PNG_1PX = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');
const unexpectedAnalytics = [];
const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
async function open(path, { delayMs = 0, width = 390 } = {}) {
  const context = await browser.newContext({ viewport: { width, height: 844 } });
  const requests = [];
  const errors = [];
  await context.route(/^https:\/\/(?:tadd\.domdimabot\.com|[^/]*\.posthog\.com)\//, route => { unexpectedAnalytics.push(route.request().url()); return route.abort(); });
  await context.route(/^https:\/\/api\.domdimabot\.com\//, async (route) => {
    const cors = { 'access-control-allow-origin': '*', 'access-control-allow-headers': '*', 'access-control-allow-methods': 'GET' };
    if (route.request().method() === 'OPTIONS') return route.fulfill({ status: 204, headers: cors });
    if (route.request().method() !== 'GET') return route.abort();
    const path = new URL(route.request().url()).pathname;
    const user = { id: '999991', username: STREAMER, display_name: 'Test', profile_image_url: TWITCH_300 };
    const commands = [{ _id: '1', name: 'Schedule', cmd: 'schedule', message: 'Weekdays', enabled: true,
      func: 'custom', activation: 'command', userLevel: 1, channelID: user.id }];
    const data = path === '/users' ? user : path === '/commands/' + user.id ? { commands } : {};
    if (delayMs) await new Promise((resolve) => setTimeout(resolve, delayMs));
    return route.fulfill({ json: { status: 200, error: false, data }, headers: cors });
  });
  await context.route(/^https:\/\/static-cdn\.jtvnw\.net\//, (route) => route.fulfill({ status: 200, contentType: 'image/png', body: PNG_1PX }));
  await context.addInitScript(() => {
    window.__cls = 0;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) if (!entry.hadRecentInput) window.__cls += entry.value;
    }).observe({ type: 'layout-shift', buffered: true });
  });
  const page = await context.newPage();
  page.on('request', (request) => requests.push(request.url()));
  page.on('pageerror', (error) => errors.push(String(error)));
  await page.goto(`${base}${path}`, { waitUntil: 'load' });
  return { context, page, requests, errors };
}
const threeRequested = async (requests) => {
  for (const url of requests.filter((u) => u.startsWith(base) && u.endsWith('.js'))) {
    if ((await chunk(new URL(url).pathname.slice(1))).includes('THREE.WebGLRenderer:')) return true;
  }
  return false;
};

try {
  // 2. /login never downloads three.js.
  {
    const { context, page, requests, errors } = await open('/login');
    await page.locator('app-login-page').waitFor({ state: 'attached' });
    await page.waitForTimeout(3000);
    assert.equal(await threeRequested(requests), false, '/login must not download three.js');
    assert.deepEqual(errors, []);
    await context.close();
  }

  // 2b. ...but a 3D effect still gets it: the "session expired" warning is a 3D toast card.
  {
    const { context, page, requests, errors } = await open('/login?debug=session_invalid', { width: 1280 });
    await page.locator('app-toast-3d-card').first().waitFor({ timeout: 15000 });
    const start = Date.now();
    while (!(await threeRequested(requests)) && Date.now() - start < 8000) await page.waitForTimeout(250);
    assert.ok(await threeRequested(requests), 'a 3D toast must load three.js on demand');
    await page.waitForTimeout(500);
    assert.deepEqual(errors, [], 'three.js must start without page errors');
    await context.close();
  }

  // 3. Public commands page: late data, no layout shift, sized avatar.
  for (const width of [390, 1280]) {
    const { context, page, errors } = await open(`/commands/${STREAMER}`, { delayMs: 1000, width });
    await page.locator('.lf-item-list').first().waitFor({ timeout: 30000 });
    await page.locator('.lf-cta').waitFor();
    await page.waitForTimeout(500);
    const cls = await page.evaluate(() => window.__cls);
    assert.ok(cls < 0.05, `commands page layout shift at ${width}px is ${cls.toFixed(3)}, expected < 0.05`);
    const avatar = await page.locator('.lf-avatar img').getAttribute('src');
    assert.equal(avatar, TWITCH_300.replace('300x300', '150x150'), 'commands avatar must be the 150x150 picture');
    assert.deepEqual(errors, []);
    console.log(`commands page ${width}px: CLS ${cls.toFixed(3)}`);
    await context.close();
  }

  // 4. Tip page avatar.
  {
    const { context, page, errors } = await open(`/tip/${STREAMER}`);
    const img = page.locator('img.lf-streamer__avatar--img');
    await img.waitFor({ state: 'attached', timeout: 30000 });
    const src = await img.getAttribute('src');
    assert.equal(src, TWITCH_300.replace('300x300', '150x150'), 'tip avatar must be the 150x150 picture');
    assert.deepEqual(errors, []);
    await context.close();
  }

  console.log('PASS SITE SPEED B: no three.js in login/layout/dashboard bundles or on /login, dashboard uses ECharts core, 3D toast still loads three.js on demand, commands page without layout shift on late data, 150x150 avatars on commands and tip pages');
  assert.deepEqual(unexpectedAnalytics, []);
} finally {
  await browser.close();
}
