// Shared setup for browser checks, so a check holds only what is special about it.
//
//   import { withBrowser, open, siteSession, noOverflow, axe, layouts } from './lib/browser-kit.mjs';
//
//   await withBrowser(async (browser) => {
//     for (const layout of layouts()) {                       // phone + desktop, dark first
//       const view = await open(browser, {
//         ...layout,
//         storage: siteSession(),                             // logged in as the fixture streamer
//         api: ({ method, path }) => path === '/commands/999991' ? { commands: [] } : undefined,
//         path: '/test/commands',
//       });
//       await view.page.locator('app-commands-page h1').waitFor();
//       await noOverflow(view.page, layout.label);
//       await axe(view.page, { include: ['app-commands-page'], label: layout.label });
//       view.assertClean();
//       await view.close();
//     }
//   });
//
// Nothing here reaches production: the site under test must be on this machine
// (127.0.0.1 or localhost), the API is answered by the check, and every other
// request is blocked and recorded. One gap is detected rather than prevented: a
// redirect from the candidate to another host is not routed by the browser, so it
// is listed in `escaped` and fails `assertClean`.
// `saas-ops verify` copies this folder beside the saved check, so the relative
// import above works there and when the check is run directly. Example and
// self-test: ops/checks/browser-kit.mjs.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';

/** Where Playwright and axe are installed (ops/browser-tools/install.sh). */
export const toolsDir = process.env.SAAS_BROWSER_TOOLS || '/opt/saas-browser-tools';

let chromium;
let AxeBuilder;
try {
  const require = createRequire(path.join(toolsDir, 'package.json'));
  ({ chromium } = require('playwright'));
  ({ default: AxeBuilder } = require('@axe-core/playwright'));
} catch (error) {
  throw new Error(`Browser tools are missing at ${toolsDir}. Install them with: sh ops/browser-tools/install.sh`, { cause: error });
}
export { chromium, AxeBuilder };

/** The site under test. `saas-ops verify` and `preview` set SAAS_PREVIEW_URL. */
export function previewUrl() {
  const url = process.env.SAAS_PREVIEW_URL;
  assert.ok(url, 'SAAS_PREVIEW_URL is required (set by saas-ops verify, or point it at a saas-ops preview)');
  const host = new URL(url).hostname;
  assert.ok(['127.0.0.1', 'localhost', '[::1]'].includes(host), `SAAS_PREVIEW_URL must be on this machine, not ${host}: the kit lets every request to that origin through`);
  return url.replace(/\/+$/, '');
}

/** The channel every fixture below belongs to. Fictional. */
export const CHANNEL_ID = '999991';

const session = (twitchUser, appUser) => ({
  version: 2,
  token: 'fixture-only',
  createdAt: new Date().toISOString(),
  expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
  twitchUser,
  appUser,
  permissions: {},
});

/** localStorage entries for a logged-in streamer on dimasite. `appUser` overrides fields such as `plan_tier`. */
export function siteSession(appUser = {}, twitchUser = {}) {
  const user = { id: CHANNEL_ID, login: 'test', display_name: 'Test', ...twitchUser };
  return {
    'dimasite.session.v1': session(user, {
      name: user.display_name, email: 'test@example.invalid', language: 'en', plan_tier: 'premium', actived: true,
      chat_enabled: true, twitch_user_id: user.id, has_permissions: true, up_to_date_permissions: true, administrating: [],
      ...appUser,
    }),
  };
}

/** localStorage entries for a logged-in operator on the admin site. */
export function adminSession(appUser = {}, twitchUser = {}) {
  const user = { id: '533538623', login: 'admin_fixture', display_name: 'Alex', email: 'alex@example.invalid', ...twitchUser };
  return { 'dima-admin.session.v1': session(user, { twitch_user_id: user.id, name: user.login, plan_tier: 'free', ...appUser }) };
}

/**
 * A raw answer from an `api` handler, for failures and unusual bodies:
 *   api: ({ path }) => path === '/timers/999991' ? reply(500, { error: true, message: 'boom' }) : undefined
 * An object or `null` is sent as JSON, a string as it is (set `contentType` for CSV or event streams), and
 * leaving the body out sends none, as a 204 needs: `reply(204)`.
 */
export function reply(status, body, { contentType, headers = {} } = {}) {
  return { [RAW]: true, status, body, contentType, headers };
}
const RAW = Symbol('raw reply');

/** Phone and desktop in both themes, dark first (the reference look). */
export function layouts({ widths = [390, 1280], themes = ['dark', 'light'] } = {}) {
  return themes.flatMap((theme) => widths.map((width) => ({
    width, height: width < 768 ? 844 : 900, theme, label: `${theme} ${width}px`,
  })));
}

/** Starts one browser, runs `fn(browser)` and always closes it. */
export async function withBrowser(fn, { autoplay = false, args = [] } = {}) {
  const browser = await chromium.launch({
    args: ['--no-sandbox', ...(autoplay ? ['--autoplay-policy=no-user-gesture-required'] : []), ...args],
    executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });
  try {
    return await fn(browser);
  } finally {
    await browser.close();
  }
}

const CORS = { 'Access-Control-Allow-Origin': '*', 'Access-Control-Allow-Headers': '*', 'Access-Control-Allow-Methods': '*' };

/**
 * Opens one isolated page on the candidate.
 *
 * Options:
 *   path           where to go first; leave out to navigate yourself with `view.goto(path)`
 *   width, height  viewport (default 390 × 844; `layouts()` gives the usual set)
 *   theme, lang    'dark' | 'light' and 'en' | 'es', stored the way dimasite, admin and docs read them
 *   storage        extra localStorage entries, e.g. `siteSession()`; objects are stored as JSON
 *   api            `({ method, path, query, body, url, request }) => data`. The returned data is wrapped as
 *                  `{ error: false, status: 200, data }`; return `reply(status, body)` for anything else, or
 *                  `undefined` to leave the call unanswered. An unanswered read gets empty data; an unanswered
 *                  write (anything but GET) gets a 501, so a save the check forgot can never look successful.
 *                  Both are listed in `unmocked`
 *   apiHosts       hosts answered by `api` (default api.domdimabot.com); they are never let onto the network
 *   allowHosts     other hosts allowed onto the network; everything else is blocked and listed in `blocked`
 *   touch          phone-style touch input (default: width under 768)
 *   reducedMotion  default true, so animations do not make timing flaky
 *
 * Stored entries are written once, on the first page a tab loads, so what the page changes or removes later
 * (a theme switch, a logout) survives reloads and navigation. Websockets are closed at once. Returns
 * `{ context, page, goto, close, assertClean, errors, consoleErrors, writes, calls, unmocked, blocked, escaped }`;
 * `writes` holds every non-GET API call as `{ method, path, body }`.
 */
export async function open(browser, {
  path: startPath, width = 390, height = 844, theme = 'dark', lang = 'en', storage = {}, api,
  apiHosts = ['api.domdimabot.com'], allowHosts = [], touch = width < 768, reducedMotion = true,
} = {}) {
  const base = previewUrl();
  const origin = new URL(base).origin;
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, colorScheme: theme,
    reducedMotion: reducedMotion ? 'reduce' : 'no-preference', serviceWorkers: 'block',
  });
  const entries = Object.entries({
    theme, 'dima-admin.mode.v1': theme, 'starlight-theme': theme, userLanguage: lang, 'dimasite.language': lang, ...storage,
  }).map(([key, value]) => [key, typeof value === 'string' ? value : JSON.stringify(value)]);
  await context.addInitScript((items) => {
    // Sandboxed frames (the assistant's UI frame, custom widgets) have no storage: reading it throws there.
    try {
      if (sessionStorage.getItem('browser-kit.seeded')) return;
      sessionStorage.setItem('browser-kit.seeded', '1');
      for (const [key, value] of items) if (localStorage.getItem(key) === null) localStorage.setItem(key, value);
    } catch { /* no storage in this frame */ }
  }, entries);
  await context.routeWebSocket(/.*/, (socket) => socket.close());

  const view = { context, errors: [], consoleErrors: [], writes: [], calls: [], unmocked: [], blocked: [], escaped: [] };
  // A redirect is followed by the browser without passing through the route below: record where it went.
  context.on('request', (request) => {
    if (!request.redirectedFrom()) return;
    const url = new URL(request.url());
    if (url.origin !== origin && !['data:', 'blob:'].includes(url.protocol) && !allowHosts.includes(url.hostname)) view.escaped.push(`${request.method()} ${url.origin}${url.pathname} (redirected from ${request.redirectedFrom().url()})`);
  });
  await context.route('**/*', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin === origin || url.protocol === 'data:' || url.protocol === 'blob:') return route.continue();
    const method = request.method();
    if (!apiHosts.includes(url.hostname)) {
      if (allowHosts.includes(url.hostname)) return route.continue();
      view.blocked.push(`${method} ${url.origin}${url.pathname}`);
      return route.abort();
    }
    if (method === 'OPTIONS') return route.fulfill({ status: 204, headers: CORS });
    let body = null;
    try { body = request.postDataJSON(); } catch { body = request.postData(); }
    const call = { method, path: url.pathname, query: url.searchParams, body, url, request };
    view.calls.push(`${method} ${url.pathname}`);
    if (method !== 'GET') view.writes.push({ method, path: url.pathname, body });
    const answer = api ? await api(call) : undefined;
    if (answer?.[RAW]) {
      const text = typeof answer.body === 'string';
      return route.fulfill({
        status: answer.status, headers: { ...CORS, ...answer.headers },
        ...(answer.body === undefined ? {} : { contentType: answer.contentType || (text ? 'text/plain' : 'application/json'), body: text ? answer.body : JSON.stringify(answer.body) }),
      });
    }
    if (answer === undefined) {
      view.unmocked.push(`${method} ${url.pathname}`);
      if (method !== 'GET') {
        return route.fulfill({ status: 501, headers: CORS, contentType: 'application/json',
          body: JSON.stringify({ error: true, status: 501, message: `The check did not answer ${method} ${url.pathname}` }) });
      }
    }
    return route.fulfill({ headers: CORS, json: { error: false, status: 200, data: answer === undefined ? {} : answer } });
  });

  const page = await context.newPage();
  page.on('pageerror', (error) => {
    // Playwright's own service-worker blocker (serviceWorkers: 'block') throws this inside sandboxed frames,
    // such as the assistant's UI frame and custom widgets. It is not an error of the page.
    if (/Failed to read the 'serviceWorker' property from 'Navigator'.*sandboxed/.test(error.message)) return;
    view.errors.push(error.message);
  });
  page.on('console', (message) => { if (message.type() === 'error') view.consoleErrors.push(message.text()); });
  view.page = page;
  view.goto = (to, options) => page.goto(new URL(to, `${base}/`).href, options);
  view.close = () => context.close();
  /**
   * No uncaught page errors, no request that left through a redirect, and no write the check did not answer.
   * Pass `{ unmocked: true }` to require that every API call, reads included, was answered by the check.
   */
  view.assertClean = ({ unmocked = false, label = '' } = {}) => {
    assert.deepEqual(view.errors, [], `${label} page errors`.trim());
    assert.deepEqual(view.escaped, [], `${label} requests that left the candidate through a redirect`.trim());
    assert.deepEqual(view.unmocked.filter((call) => unmocked || !call.startsWith('GET ')), [], `${label} API calls the check did not answer`.trim());
  };
  if (startPath) await view.goto(startPath);
  return view;
}

/**
 * Fails when content is wider than the page on the right, and names the widest elements. It does not see
 * content pushed off the left edge (an off-canvas drawer looks the same as a cut-off heading there).
 * It reads the body's width too: dimasite sets `overflow-x: clip` on html and body, so the usual
 * `document.documentElement.scrollWidth > innerWidth` test stays false there while content is cut off.
 */
export async function noOverflow(page, label = '') {
  const size = await page.evaluate(() => {
    const inner = document.documentElement.clientWidth;
    const scroll = Math.max(document.documentElement.scrollWidth, document.body.scrollWidth);
    if (scroll <= inner + 1) return { scroll, inner, widest: [] };
    const clipped = (element) => {
      for (let parent = element.parentElement; parent && parent !== document.body; parent = parent.parentElement) {
        if (getComputedStyle(parent).overflowX !== 'visible') return true;
      }
      return false;
    };
    const name = (element) => element.tagName.toLowerCase() + (element.id ? `#${element.id}` : '')
      + [...element.classList].slice(0, 2).map((value) => `.${value}`).join('');
    const widest = [...document.body.querySelectorAll('*')]
      .map((element) => ({ element, right: Math.round(element.getBoundingClientRect().right) }))
      .filter((entry) => entry.right > inner + 1 && !clipped(entry.element))
      .sort((a, b) => b.right - a.right).slice(0, 3)
      .map((entry) => `${name(entry.element)} ends at ${entry.right}px`);
    return { scroll, inner, widest };
  });
  assert.ok(size.scroll <= size.inner + 1,
    `${label} horizontal overflow: content ${size.scroll}px in a ${size.inner}px page (${size.widest.join('; ') || 'no single element found'})`.trim());
}

/** The rules of WCAG 2.2 AA that axe tests: 2.0, 2.1 and 2.2 at levels A and AA (2.2 added no level-A rule axe tests). */
export const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'];

/** Fails on WCAG 2.2 A/AA violations. `include` and `exclude` take CSS selectors; leave both out for the whole page. */
export async function axe(page, { include = [], exclude = [], tags = AXE_TAGS, label = '' } = {}) {
  let builder = new AxeBuilder({ page }).withTags(tags);
  for (const selector of include) builder = builder.include(selector);
  for (const selector of exclude) builder = builder.exclude(selector);
  const { violations } = await builder.analyze();
  const found = violations.map((violation) => ({ id: violation.id, help: violation.help, targets: violation.nodes.map((node) => node.target.join(' ')) }));
  assert.deepEqual(found, [], `${label} accessibility`.trim());
}

/** Saves a screenshot when SAAS_SCREENSHOT_DIR is set; does nothing otherwise. Returns the file path or null. */
export async function shot(page, name, options = {}) {
  const dir = process.env.SAAS_SCREENSHOT_DIR || process.env.SAAS_SCREENSHOTS;
  if (!dir) return null;
  fs.mkdirSync(dir, { recursive: true });
  const file = path.join(dir, `${name.replace(/[^a-z0-9._-]+/gi, '-')}.png`);
  await page.screenshot({ path: file, ...options });
  return file;
}
