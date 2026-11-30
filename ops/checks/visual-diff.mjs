/**
 * Visual regression check between two built dimasite bundles (A = before, B = after).
 *
 *   VISUAL_A=/path/to/old/browser VISUAL_B=/path/to/new/browser node ops/checks/visual-diff.mjs
 *
 * Serves each bundle folder on its own 127.0.0.1 port (`/` → index.html, existing files as-is,
 * every other path → index.csr.html), opens the same routes in both with one Chromium, and compares
 * the screenshots pixel by pixel inside the browser (canvas getImageData). Exits non-zero when a
 * route's changed-pixel share is above the threshold, when B's global stylesheet has a rule A's
 * doesn't, when the page-only sheets aren't placed right after the global stylesheet, or when B throws
 * page errors A doesn't.
 *
 * Nothing leaves the machine: api.domdimabot.com and tadd.domdimabot.com (PostHog) are answered by
 * fixtures (the dashboard reuses dashboard-activity-site.mjs), every other outside request is
 * aborted and every WebSocket is closed before it connects.
 *
 * Determinism: fixed clock, seeded Math.random, reduced motion, CSS animations/transitions zeroed,
 * canvas/video/iframe masked (their boxes still count), A and B captured back to back per route,
 * and a failing comparison is captured once more before it counts.
 *
 * Env:
 *   VISUAL_A, VISUAL_B      bundle folders (required; each holds index.html and index.csr.html)
 *   VISUAL_OUT              output folder (default <repo>/tmp/visual-diff): summary.json, summary.txt,
 *                           and A/B/diff PNGs for every comparison that changed
 *   VISUAL_THRESHOLD        allowed changed-pixel share per screenshot (default 0.0005 = 0.05%)
 *   VISUAL_TOLERANCE        per-channel difference ignored as anti-aliasing noise (default 8 of 255)
 *   VISUAL_ROUTES           regex on route names to run a subset (e.g. "^mock-|dashboard")
 *   VISUAL_VIEWPORTS        default "390x900,1280x900"
 *   VISUAL_THEMES           default "dark,light" (dark first)
 *   VISUAL_MAX_HEIGHT       full-page screenshots are cut at this height (default 6000)
 *   VISUAL_SETTLE_MS        wait after the page is idle (default 700)
 *   VISUAL_SAVE_ALL=1       also save PNGs of unchanged comparisons
 *   SAAS_BROWSER_TOOLS      Playwright install (default /tmp/saas-cooldown-browser)
 *
 * Run it in a capped scope (one browser, pages sequential):
 *   systemd-run --user --scope --quiet -p MemoryMax=2G -p CPUQuota=200% nice -n 10 node ops/checks/visual-diff.mjs
 */
import assert from 'node:assert/strict';
import { createReadStream, existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const tools = process.env.SAAS_BROWSER_TOOLS || '/tmp/saas-cooldown-browser';
const require = createRequire(`${tools}/package.json`);
const { chromium } = require('playwright');

const here = path.dirname(fileURLToPath(import.meta.url));
const DIR_A = process.env.VISUAL_A;
const DIR_B = process.env.VISUAL_B;
assert.ok(DIR_A && DIR_B, 'VISUAL_A and VISUAL_B (built bundle folders) are required');
for (const dir of [DIR_A, DIR_B]) {
  assert.ok(existsSync(path.join(dir, 'index.html')) && existsSync(path.join(dir, 'index.csr.html')), `${dir}: not a built dimasite browser folder`);
}
const OUT = process.env.VISUAL_OUT || path.resolve(here, '../../tmp/visual-diff');
mkdirSync(OUT, { recursive: true });
const THRESHOLD = Number(process.env.VISUAL_THRESHOLD ?? 0.0005);
const TOLERANCE = Number(process.env.VISUAL_TOLERANCE ?? 8);
const MAX_HEIGHT = Number(process.env.VISUAL_MAX_HEIGHT ?? 6000);
const SETTLE_MS = Number(process.env.VISUAL_SETTLE_MS ?? 700);
const ROUTE_FILTER = process.env.VISUAL_ROUTES ? new RegExp(process.env.VISUAL_ROUTES) : null;
const VIEWPORTS = (process.env.VISUAL_VIEWPORTS || '390x900,1280x900').split(',').map((v) => {
  const [width, height] = v.split('x').map(Number);
  return { width, height };
});
const THEMES = (process.env.VISUAL_THEMES || 'dark,light').split(',');
const SAVE_ALL = process.env.VISUAL_SAVE_ALL === '1';
// Same instant for every page and both bundles, so dates and "x ago" texts match.
const FIXED_TIME = new Date(Math.floor(Date.now() / 3_600_000) * 3_600_000);

// ---------- static servers ----------
const TYPES = {
  '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8', '.json': 'application/json', '.svg': 'image/svg+xml', '.png': 'image/png',
  '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.webp': 'image/webp', '.gif': 'image/gif', '.ico': 'image/x-icon',
  '.woff': 'font/woff', '.woff2': 'font/woff2', '.ttf': 'font/ttf', '.txt': 'text/plain; charset=utf-8',
  '.wasm': 'application/wasm', '.mp3': 'audio/mpeg', '.wav': 'audio/wav', '.ogg': 'audio/ogg', '.mp4': 'video/mp4',
  '.webm': 'video/webm', '.xml': 'application/xml', '.glb': 'model/gltf-binary', '.gltf': 'model/gltf+json',
};
function serve(root) {
  const realRoot = path.resolve(root);
  const server = createServer((req, res) => {
    let pathname;
    try { pathname = decodeURIComponent(new URL(req.url, 'http://x').pathname); } catch { res.writeHead(400).end(); return; }
    let file = pathname === '/' ? path.join(realRoot, 'index.html') : path.resolve(realRoot, '.' + pathname);
    if (!file.startsWith(realRoot + path.sep) || !existsSync(file) || !statSync(file).isFile()) {
      file = path.join(realRoot, 'index.csr.html');
    }
    res.writeHead(200, { 'content-type': TYPES[path.extname(file).toLowerCase()] || 'application/octet-stream', 'cache-control': 'no-store' });
    createReadStream(file).pipe(res);
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve({ server, base: `http://127.0.0.1:${server.address().port}` })));
}

// ---------- fixtures ----------
const CHANNEL_ID = '123456789';
const TWITCH = { id: CHANNEL_ID, login: 'test', display_name: 'Test Streamer', profile_image_url: '' };
const APP = {
  name: 'Test Streamer', email: 'test@example.invalid', language: 'en', plan_tier: 'premium', actived: true,
  chat_enabled: true, twitch_user_id: CHANNEL_ID, has_permissions: true, up_to_date_permissions: true, administrating: [],
};
const envelope = (data) => ({ error: false, status: 200, message: 'ok', data });

/** Generic API answers for pages without their own fixture (same answers for A and B). */
async function apiRoute(route) {
  const req = route.request();
  const url = new URL(req.url());
  const p = url.pathname;
  if ((req.headers().accept || '').includes('text/event-stream')) return route.fulfill({ status: 204, body: '' });
  if (p.startsWith('/socket.io/')) return route.abort();
  if (p === '/auth/session') return route.fulfill({ json: envelope({ twitch: TWITCH, app: APP }) });
  if (/^\/auth\/access\//.test(p)) return route.fulfill({ json: envelope({ allowed: true, role: 'owner' }) });
  const dash = p.match(/^\/dashboard\/([^/]+)\/access$/);
  if (dash) return route.fulfill({ json: envelope({ allowed: true, role: 'owner', channelID: CHANNEL_ID, channelName: 'Test Streamer', planTier: 'premium' }) });
  if (p === '/users') return route.fulfill({ json: envelope({ id: CHANNEL_ID, username: url.searchParams.get('username') || 'test', profile_image_url: '' }) });
  return route.fulfill({ json: envelope({}) });
}

const FREEZE_CSS = '*,*::before,*::after{animation-duration:0s!important;animation-delay:0s!important;transition-duration:0s!important;transition-delay:0s!important;caret-color:transparent!important}';

/** Everything a context needs before its first navigation; also used inside the dashboard fixture. */
async function prepareContext(context, { theme, session }) {
  await context.clock.setFixedTime(FIXED_TIME);
  await context.routeWebSocket(/.*/, (ws) => ws.close());
  await context.addInitScript(({ css, theme, session, twitch, app }) => {
    let seed = 0x2f6b1d3;
    Math.random = () => {
      seed = (seed + 0x6d2b79f5) | 0;
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
    // Storage first: at document start <html> may not exist yet, and a throw here
    // would skip the session seed (pages would then all end on /login).
    const addStyle = () => {
      const style = document.createElement('style');
      style.setAttribute('data-visual-diff', '');
      style.textContent = css;
      (document.head || document.documentElement).appendChild(style);
    };
    if (document.documentElement) addStyle();
    else document.addEventListener('DOMContentLoaded', addStyle, { once: true });
    try {
      localStorage.setItem('theme', theme);
      localStorage.setItem('dimasite.referral_promo.dismissed_at', String(Date.now()));
      if (session && !localStorage.getItem('dimasite.session.v1')) {
        localStorage.setItem('dimasite.session.v1', JSON.stringify({
          version: 2, token: 'test-only', createdAt: new Date().toISOString(),
          expiresAt: new Date(Date.now() + 3_600_000).toISOString(), twitchUser: twitch, appUser: app, permissions: {},
        }));
      }
    } catch { /* storage blocked: page renders signed out */ }
  }, { css: FREEZE_CSS, theme, session, twitch: TWITCH, app: APP });
}

const contextOptions = (viewport, theme) => ({
  viewport, deviceScaleFactor: 1, timezoneId: 'UTC', locale: 'en-US', colorScheme: theme, reducedMotion: 'reduce',
});

async function genericPage(browser, base, viewport, theme, route) {
  const context = await browser.newContext(contextOptions(viewport, theme));
  await prepareContext(context, { theme, session: !!route.session });
  const origin = new URL(base).origin;
  await context.route('**/*', (r) => {
    const url = new URL(r.request().url());
    if (url.origin === origin) return r.continue();
    if (url.hostname === 'api.domdimabot.com') return apiRoute(r);
    if (url.hostname === 'tadd.domdimabot.com') return r.fulfill({ json: {} });
    return r.abort();
  });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.goto(base + route.path, { waitUntil: 'load', timeout: 45_000 });
  return { context, page, errors };
}

// dashboard-activity-site.mjs reads SAAS_PREVIEW_URL once at import, so it is imported once per bundle.
const dashboardModules = new Map();
async function dashboardPage(browser, base, viewport, theme) {
  if (!dashboardModules.has(base)) {
    process.env.SAAS_PREVIEW_URL = base;
    process.env.SAAS_DASHBOARD_FIXTURE_ONLY = 'true';
    dashboardModules.set(base, await import(`./dashboard-activity-site.mjs?base=${encodeURIComponent(base)}`));
  }
  const { newPage } = dashboardModules.get(base);
  // The fixture opens its own context; hand it one that is already prepared (clock, WebSockets, freeze CSS).
  const wrapped = {
    newContext: async (opts) => {
      const context = await browser.newContext({ ...opts, locale: 'en-US', reducedMotion: 'reduce' });
      await prepareContext(context, { theme, session: false }); // the fixture seeds its own session
      return context;
    },
  };
  const { context, page, errors } = await newPage(wrapped, viewport, { chatEnabled: true, automodOn: true, theme });
  return { context, page, errors };
}

// ---------- routes ----------
// `mockSheet`: the route renders a component that loads landing-mocks-styles via usePageStyles.
const ROUTES = [
  { name: 'landing', path: '/' },
  { name: 'login', path: '/login' },
  { name: 'tip', path: '/tip/test' },
  { name: 'public-commands', path: '/commands/test' },
  { name: 'error-401', path: '/401' },
  { name: 'error-403', path: '/403?permission=settings:view&from=%2Ftest%2Fsettings' },
  { name: 'error-404', path: '/404' },
  { name: 'error-500', path: '/500' },
  { name: 'error-503', path: '/503' },
  { name: 'dashboard', path: '/test/dashboard', fixture: 'dashboard' },
  { name: 'usage', path: '/test/usage', session: true },
  { name: 'credits', path: '/test/credits', session: true },
  { name: 'commands', path: '/test/commands', session: true },
  { name: 'modules', path: '/test/modules', session: true },
  { name: 'triggers', path: '/test/modules/triggers', session: true },
  { name: 'chat-events', path: '/test/modules/chat-events', session: true },
  { name: 'clips', path: '/test/modules/clips', session: true },
  { name: 'redemptions', path: '/test/modules/redemptions', session: true },
  { name: 'referrals', path: '/test/modules/referrals', session: true },
  { name: 'follow-defense', path: '/test/modules/follow-defense', session: true },
  { name: 'analytics', path: '/test/modules/analytics', session: true },
  { name: 'analytics-follows', path: '/test/modules/analytics/follows', session: true },
  { name: 'tts', path: '/test/modules/tts', session: true },
  { name: 'library', path: '/test/modules/library', session: true },
  { name: 'overlay-studio', path: '/test/modules/overlays', session: true },
  { name: 'settings', path: '/test/settings', session: true },
  { name: 'profile', path: '/test/profile', session: true },
  { name: 'admin-hub', path: '/test/admin-hub', session: true },
  { name: 'obs-roulette', path: `/overlays/roulette/${CHANNEL_ID}` },
  { name: 'obs-widgets', path: `/overlays/widgets/${CHANNEL_ID}` },
  ...[1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24]
    .map((n) => ({ name: `mock-${n}`, path: `/mock/${n}`, mockSheet: true })),
  { name: 'mock-dashboard-23', path: '/mock/dashboard-23', mockSheet: true },
  { name: 'mock-dev-overlay-editor', path: '/mocks/dev/overlay-editor', mockSheet: true },
  { name: 'mock-dev-roulette-astra', path: '/mocks/dev/roulette-astra', mockSheet: true },
  { name: 'mock-dev-roulette', path: '/mocks/dev/roulette', mockSheet: true },
].filter((r) => !ROUTE_FILTER || ROUTE_FILTER.test(r.name));

// ---------- capture ----------
async function settle(page) {
  await page.waitForLoadState('networkidle', { timeout: 15_000 }).catch(() => {});
  await page.evaluate(() => document.fonts?.ready).catch(() => {});
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))).catch(() => {});
  await page.waitForTimeout(SETTLE_MS);
}

/** Where the page-only sheets sit; they must follow the global stylesheet <link> directly. */
function sheetPlacement(page) {
  return page.evaluate(() => {
    const link = document.head.querySelector('link[rel="stylesheet"][href^="styles"]');
    const sheets = [...document.querySelectorAll('[data-page-styles]')];
    let ok = !!link;
    let at = link;
    for (const sheet of sheets) {
      if (!at || at.nextElementSibling !== sheet) ok = false;
      at = sheet;
    }
    return { count: sheets.length, rightAfterGlobal: sheets.length > 0 && ok, url: location.pathname };
  });
}

async function capture(browser, base, route, viewport, theme) {
  const { context, page, errors } = route.fixture === 'dashboard'
    ? await dashboardPage(browser, base, viewport, theme)
    : await genericPage(browser, base, viewport, theme, route);
  try {
    await settle(page);
    const placement = await sheetPlacement(page);
    const height = await page.evaluate(() => Math.max(document.documentElement.scrollHeight, document.body?.scrollHeight || 0));
    const png = await page.screenshot({
      fullPage: true,
      clip: { x: 0, y: 0, width: viewport.width, height: Math.max(1, Math.min(height, MAX_HEIGHT)) },
      animations: 'disabled',
      caret: 'hide',
      mask: [page.locator('canvas, video, iframe')],
      maskColor: '#ff00ff',
    });
    // A and B differ only in port; strip the origin so messages compare equal.
    return { png, errors: errors.map((e) => e.replaceAll(base, '')), placement, height, finalUrl: page.url().replace(base, '') };
  } finally {
    await context.close();
  }
}

// ---------- in-browser pixel comparison ----------
let comparePage;
async function compare(a, b) {
  return comparePage.evaluate(async ({ a, b, tolerance }) => {
    const decode = async (b64) => createImageBitmap(new Blob([Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))], { type: 'image/png' }));
    const [ia, ib] = await Promise.all([decode(a), decode(b)]);
    const width = Math.max(ia.width, ib.width);
    const height = Math.max(ia.height, ib.height);
    const pixels = (img) => {
      const c = new OffscreenCanvas(width, height);
      const ctx = c.getContext('2d', { willReadFrequently: true });
      ctx.drawImage(img, 0, 0);
      return ctx.getImageData(0, 0, width, height).data;
    };
    const pa = pixels(ia);
    const pb = pixels(ib);
    const out = new OffscreenCanvas(width, height);
    const octx = out.getContext('2d');
    const diff = octx.createImageData(width, height);
    const d = diff.data;
    let changed = 0;
    for (let y = 0; y < height; y++) {
      for (let x = 0; x < width; x++) {
        const i = (y * width + x) * 4;
        const outside = x >= ia.width || y >= ia.height || x >= ib.width || y >= ib.height;
        const delta = Math.max(Math.abs(pa[i] - pb[i]), Math.abs(pa[i + 1] - pb[i + 1]), Math.abs(pa[i + 2] - pb[i + 2]), Math.abs(pa[i + 3] - pb[i + 3]));
        if (outside || delta > tolerance) {
          changed++;
          d[i] = 255; d[i + 1] = 0; d[i + 2] = 0; d[i + 3] = 255;
        } else {
          const g = (pa[i] * 0.3 + pa[i + 1] * 0.59 + pa[i + 2] * 0.11) | 0;
          d[i] = g; d[i + 1] = g; d[i + 2] = g; d[i + 3] = 64;
        }
      }
    }
    let diffPng = null;
    if (changed) {
      octx.putImageData(diff, 0, 0);
      const blob = await out.convertToBlob({ type: 'image/png' });
      const bytes = new Uint8Array(await blob.arrayBuffer());
      let s = '';
      for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
      diffPng = btoa(s);
    }
    return { changed, total: width * height, share: changed / (width * height), sizeA: [ia.width, ia.height], sizeB: [ib.width, ib.height], diffPng };
  }, { a: a.toString('base64'), b: b.toString('base64'), tolerance: TOLERANCE });
}

// ---------- global stylesheet: B must not add rules ----------
function globalCssHref(dir) {
  const html = readFileSync(path.join(dir, 'index.csr.html'), 'utf8');
  const m = html.match(/<link[^>]+rel="stylesheet"[^>]+href="(styles[^"]*\.css)"/) || html.match(/href="(styles[^"]*\.css)"/);
  assert.ok(m, `${dir}: no global stylesheet link in index.csr.html`);
  return m[1];
}
async function compareGlobalCss() {
  const read = (dir) => readFileSync(path.join(dir, globalCssHref(dir)), 'utf8');
  const a = read(DIR_A);
  const b = read(DIR_B);
  const result = await comparePage.evaluate(({ a, b }) => {
    const flatten = (text) => {
      const sheet = new CSSStyleSheet();
      sheet.replaceSync(text);
      const out = [];
      const walk = (rules, prefix) => {
        for (const rule of rules) {
          if (rule.cssRules && !(rule instanceof CSSStyleRule) && !(rule instanceof CSSKeyframesRule)) {
            const head = rule.cssText.slice(0, rule.cssText.indexOf('{')).trim();
            walk(rule.cssRules, `${prefix}${head} > `);
          } else if (rule instanceof CSSStyleRule) {
            // One entry per selector, so trimming dead selectors out of a list is not an addition.
            const selectors = [];
            let depth = 0, start = 0;
            for (let i = 0; i < rule.selectorText.length; i++) {
              const c = rule.selectorText[i];
              if (c === '(' || c === '[') depth++;
              else if (c === ')' || c === ']') depth--;
              else if (c === ',' && depth === 0) { selectors.push(rule.selectorText.slice(start, i).trim()); start = i + 1; }
            }
            selectors.push(rule.selectorText.slice(start).trim());
            for (const selector of selectors) out.push(`${prefix}${selector} { ${rule.style.cssText} }`);
          } else out.push(prefix + rule.cssText);
        }
      };
      walk(sheet.cssRules, '');
      return out;
    };
    const ra = flatten(a);
    const rb = flatten(b);
    const sa = new Set(ra);
    const sb = new Set(rb);
    return { rulesA: ra.length, rulesB: rb.length, removed: ra.filter((r) => !sb.has(r)).length, added: rb.filter((r) => !sa.has(r)) };
  }, { a, b });
  return { bytesA: Buffer.byteLength(a), bytesB: Buffer.byteLength(b), ...result };
}

// ---------- run ----------
const servers = [];
const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
const results = [];
const problems = [];
try {
  const A = await serve(DIR_A);
  const B = await serve(DIR_B);
  servers.push(A.server, B.server);
  const cmpContext = await browser.newContext();
  comparePage = await cmpContext.newPage();

  const css = await compareGlobalCss();
  console.log(`global stylesheet: A ${css.bytesA} B, ${css.rulesA} rules → B ${css.bytesB} B, ${css.rulesB} rules (${css.removed} removed, ${css.added.length} added)`);
  if (css.added.length) problems.push(`global stylesheet B adds ${css.added.length} rule(s) A doesn't have, e.g. ${css.added.slice(0, 3).join(' | ')}`);

  for (const route of ROUTES) {
    for (const theme of THEMES) {
      for (const viewport of VIEWPORTS) {
        const label = `${route.name} ${viewport.width}x${viewport.height} ${theme}`;
        let attempt = 0;
        let row;
        while (attempt < 2) {
          attempt++;
          let a, b;
          try {
            a = await capture(browser, A.base, route, viewport, theme);
            b = await capture(browser, B.base, route, viewport, theme);
          } catch (error) {
            if (attempt < 2) continue;
            row = null;
            problems.push(`${label}: capture failed: ${String(error.message || error).split('\n')[0]}`);
            break;
          }
          const cmp = await compare(a.png, b.png);
          row = { route: route.name, path: route.path, viewport: `${viewport.width}x${viewport.height}`, theme, attempt,
            share: cmp.share, changed: cmp.changed, sizeA: cmp.sizeA, sizeB: cmp.sizeB, heightA: a.height, heightB: b.height,
            finalUrlA: a.finalUrl, finalUrlB: b.finalUrl, errorsA: a.errors, errorsB: b.errors, placementB: b.placement, placementA: a.placement };
          if (cmp.share <= THRESHOLD || attempt === 2) {
            const slug = `${route.name}-${viewport.width}-${theme}`;
            if (cmp.changed || SAVE_ALL) {
              writeFileSync(path.join(OUT, `${slug}-A.png`), a.png);
              writeFileSync(path.join(OUT, `${slug}-B.png`), b.png);
              if (cmp.diffPng) writeFileSync(path.join(OUT, `${slug}-diff.png`), Buffer.from(cmp.diffPng, 'base64'));
            }
            break;
          }
        }
        if (!row) { console.log(`FAIL ${label}: capture failed`); continue; }
        results.push(row);
        const pct = (row.share * 100).toFixed(3);
        const flags = [];
        if (row.share > THRESHOLD) { flags.push('CHANGED'); problems.push(`${label}: ${pct}% pixels changed (sizes A ${row.sizeA} / B ${row.sizeB})`); }
        else if (row.attempt === 2) flags.push('flaky-first-try');
        const landed = (row.finalUrlB || '').split('?')[0];
        if ((route.session || route.fixture) && /^\/(?:login|401|403|404|500|503)(?:\/|$)/.test(landed)) {
          flags.push('not-rendered'); problems.push(`${label}: signed-in page did not render (ended on ${row.finalUrlB})`);
        }
        if (row.finalUrlA !== row.finalUrlB) { flags.push('url-differs'); problems.push(`${label}: ended on ${row.finalUrlA} in A but ${row.finalUrlB} in B`); }
        const newErrors = row.errorsB.filter((e) => !row.errorsA.includes(e));
        if (newErrors.length) { flags.push('new-errors'); problems.push(`${label}: page errors only in B: ${newErrors.slice(0, 3).join(' | ')}`); }
        if (route.mockSheet && !row.placementB.rightAfterGlobal) { flags.push('sheet-misplaced'); problems.push(`${label}: page-only sheet missing or not right after the global stylesheet (${JSON.stringify(row.placementB)})`); }
        console.log(`${row.share > THRESHOLD ? 'FAIL' : 'ok  '} ${label}: ${pct}%  ${row.finalUrlB}${row.placementB.count ? `  sheets:${row.placementB.count}` : ''}${flags.length ? '  [' + flags.join(', ') + ']' : ''}`);
      }
    }
  }
} finally {
  await browser.close();
  for (const s of servers) s.close();
}

const summary = { a: DIR_A, b: DIR_B, threshold: THRESHOLD, tolerance: TOLERANCE, fixedTime: FIXED_TIME.toISOString(), problems, results };
writeFileSync(path.join(OUT, 'summary.json'), JSON.stringify(summary, null, 1));
writeFileSync(path.join(OUT, 'summary.txt'), [
  `A: ${DIR_A}`, `B: ${DIR_B}`, `threshold ${THRESHOLD}, tolerance ${TOLERANCE}, ${results.length} comparisons`, '',
  ...results.map((r) => `${r.share > THRESHOLD ? 'FAIL' : 'ok  '} ${r.route} ${r.viewport} ${r.theme} ${(r.share * 100).toFixed(3)}% (A ${r.heightA}px, B ${r.heightB}px)`),
  '', problems.length ? `PROBLEMS:\n${problems.join('\n')}` : 'No problems.',
].join('\n'));
console.log(`\n${results.length} comparisons, output in ${OUT}`);
if (problems.length) {
  console.error(`FAIL VISUAL DIFF:\n${problems.join('\n')}`);
  process.exit(1);
}
console.log('PASS VISUAL DIFF: no route changed beyond the threshold, no new global rules, page-only sheets in place');
