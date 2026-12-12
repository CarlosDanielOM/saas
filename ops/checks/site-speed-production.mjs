// Production routes on a local preview or saas-ops candidate. Startup bundle sizes,
// analytics replay and the full command CRUD matrix have their own checks.
import assert from 'node:assert/strict';
import { CHANNEL_ID as id, layouts, noOverflow, open, reply, shot, siteSession, withBrowser } from './lib/browser-kit.mjs';

const sessionKey = 'dimasite.session.v1';
const owner = siteSession();
const dashboard = '/dashboard/' + id;
const access = '/auth/access/' + id;
const commands = '/commands/' + id;
const goals = '/goals/' + id;
const at = new Date(Date.now() - 86400000).toISOString();
const credits = { used: 50000, limit: 200000, balance: 150000, meterId: 'fixture', updatedAt: at, available: true };
const live = {
  registeredUsers: 250, authorizedAccounts: 120, totalMessages: 30000, totalCommands: 500, liveUsers: 1, totalLiveViewers: 42,
  liveChannels: [{ channelID: id, channel: 'live_fixture', viewers: 42, botPlatforms: ['twitch'], planTier: 'premium',
    profileImageUrl: 'data:image/svg+xml,<svg xmlns="http://www.w3.org/2000/svg" width="72" height="72"/>' }],
};
const reads = {
  '/config/site/analytics': live,
  '/config/site/analytics/stream': reply(200, `data: ${JSON.stringify(live)}\n\n`, { contentType: 'text/event-stream' }),
  '/users': { id, username: 'test', display_name: 'Test' },
  [commands]: reply(200, { error: false, status: 200, total: 1, fullAccess: true,
    commands: [{ _id: 'c1', channelID: id, channel: 'test', name: 'Schedule', cmd: 'schedule',
    message: 'Weekdays at noon', enabled: true, func: 'custom', activation: 'command', cooldown: 5, userLevel: 1,
    userLevelName: 'everyone', reserved: false, createdAt: at }] }),
  [commands + '/randomuser-settings']: reply(200, { error: false, blacklist: [] }),
  [`/timers/${id}`]: [],
  [dashboard + '/bootstrap']: {
    channel: { id, name: 'test', chatEnabled: true }, isLive: false, liveStream: null, liveSession: null,
    totalFollowers: 120, totalSubs: 4, trend: [],
    streamHistory: [{ date: at, viewers: 18, hours: 3, bits: 200, donations: 5, follows: 8, subs: 1 }],
    monthlyGoals: { followersGoal: 200, followersCurrent: 120, subsGoal: 10, subsCurrent: 4 },
    kpis: { activeViewers: 0, averageViewers: 18, monthlyAverageViewers: 18, averageHoursPerStream: 3,
      totalBits: 200, totalStreams: 1, totalDonations: 5, activeFollows: 120, activeSubs: 4, monthlyGoalSubs: 10, subsProgressPct: 40 },
  },
  [dashboard + '/live-status']: { isLive: false, stream: null, liveSession: null, checkedAt: at },
  [dashboard + '/raids']: { tracking: { incoming: true, outgoing: true }, updatedAt: at, pending: false, stale: false,
    summary: { days: 7, from: at, to: at, totals: [], incoming: [], outgoing: [], topIncoming: [], topOutgoing: [] } },
  [dashboard + '/insights']: { updatedAt: at, pending: false, stale: false,
    summary: { days: 30, timeZone: 'UTC', streams: 1, gameCount: 0, bestDay: null, bestGrowthGame: null, excludedStreams: 0, games: [], weekdays: [], hours: 3, limited: false } },
  [dashboard + '/activity']: { updatedAt: at, pending: false, stale: false,
    summary: { days: 7, commands: [], emotes: [], commandRuns: 0, emoteUses: 0, coverageStartedAt: at, pending: false } },
  [`/moderation/${id}/settings`]: { channelID: id, channel: 'test', enabled: true, settingsVersion: 2, rules: [] },
  [`/moderation/${id}/logs`]: { logs: [], total: 0, limit: 100, skip: 0 },
  '/site/events': [], [`/eventsubs/${id}`]: [],
  '/billing/ai-credits': credits,
  '/billing/ai-usage/summary': { planTier: 'premium', credits, pacing: null, analytics: null },
  [goals]: { plan: 'premium', limit: 3, metrics: ['follows', 'subs', 'bits'], revision: 1, goals: [], canManage: true },
};

function apiFor(storage, role = 'owner') {
  const { twitchUser: twitch, appUser: app } = storage[sessionKey];
  return ({ method, path, query }) => {
    if (method !== 'GET') return;
    if (path === '/auth/session') return { twitch, app };
    if (path === dashboard + '/access') return { allowed: true, role, channelID: id, planTier: 'premium' };
    if (path === dashboard + '/bootstrap') return { ...reads[path], role };
    if (path === access) {
      const asked = query.get('permissions')?.split(',') ?? [];
      return { allowed: true, role, channelID: id, permission: query.get('permission'),
        permissions: Object.fromEntries(asked.map(key => [key, true])) };
    }
    return reads[path];
  };
}

async function checkLanding(browser, layout, es) {
  const path = es ? '/es' : '/';
  const lang = es ? 'es-MX' : 'en';
  const prefix = es ? '/es' : '';
  const label = `landing ${lang} ${layout.label}`;
  const plans = [];
  const api = apiFor(owner);
  const { twitchUser, appUser, token } = owner[sessionKey];
  const view = await open(browser, { ...layout, api(call) {
    if (call.method === 'POST' && call.path === '/auth/exchange-code') {
      return { twitch_user: twitchUser, access_token: token, refresh_token: 'fixture', state: call.body.state };
    }
    if (call.method === 'POST' && call.path === '/auth/login') return appUser;
    if (call.method === 'GET' && call.path === '/billing/context') {
      plans.push(call.query.get('targetPlan'));
      return { planTier: 'premium', hasActiveSubscription: true, scenario: 'active_no_change' };
    }
    return api(call);
  } });
  const { page } = view;
  // Stored English on /es checks that the URL wins after hydration.
  const response = await view.goto(path);
  if (process.env.SAAS_TARGET === 'site' && layout.theme === 'dark' && layout.width === 390) {
    const raw = await page.evaluate(html => {
      const doc = new DOMParser().parseFromString(html, 'text/html');
      return [doc.documentElement.lang, doc.querySelector('link[rel=canonical]')?.href,
        doc.querySelector('meta[name=robots]')?.content, doc.querySelector('#faq summary')?.textContent.trim(),
        !!doc.querySelector('main h1')?.textContent.trim(), !!doc.querySelector('#live img')];
    }, await response.text());
    assert.deepEqual(raw, [lang, 'https://domdimabot.com' + path, 'index, follow',
      es ? '¿Qué es DomDimaBot?' : 'What is DomDimaBot?', true, false], label + ' prerender');
  }
  await page.locator('#live').getByText('live_fixture', { exact: true }).waitFor();
  await page.locator(`html[lang="${lang}"][data-theme="${layout.theme}"]`).waitFor();
  await page.keyboard.press('Tab');
  assert.ok(await page.locator('.skip-link:focus').count(), label + ' first Tab');
  await page.keyboard.press('Enter');
  await page.locator('main:focus-within').waitFor();
  await page.locator(`header a[hreflang][href="${es ? '/' : '/es'}"]`).waitFor();
  await page.locator(`footer a[href="https://docs.domdimabot.com${prefix}/commands/"]`).waitFor();
  await page.locator(`footer a[href="${prefix}/vs"]`).waitFor();
  await page.locator('main a[href="/download"]').waitFor();
  const pricing = page.locator('#pricing');
  // Below-fold plans use content-visibility. Read rendered prices once a visitor reaches them.
  await pricing.locator('.lf-bento--pricing').scrollIntoViewIfNeeded();
  await page.waitForFunction(() => document.querySelector('#pricing .lf-plan__price')?.innerText.trim());
  await pricing.getByText(es ? 'Gratis' : 'Free', { exact: true }).first().waitFor();
  const prices = await pricing.locator('.lf-plan__price').evaluateAll(nodes => nodes.map(n => n.innerText.replace(/\s/g, '')));
  assert.deepEqual(prices, ['$0', '$6', '$15'].map(price => price + (es ? '/mes' : '/mo')), label);
  if (layout.width < 768) {
    const tabs = pricing.getByRole('tab');
    await tabs.nth(1).focus();
    assert.ok(await tabs.nth(1).evaluate(tab => tab.dispatchEvent(new KeyboardEvent('keydown', {
      key: 'ArrowLeft', altKey: true, bubbles: true, cancelable: true
    }))), 'preserve browser shortcuts');
    for (const [key, index] of [['ArrowRight', 2], ['ArrowRight', 0], ['ArrowLeft', 2], ['Home', 0], ['End', 2], ['ArrowLeft', 1]]) {
      await page.keyboard.press(key);
      await pricing.locator('[role="tab"][aria-selected="true"][tabindex="0"]:focus').waitFor();
      assert.deepEqual(await tabs.evaluateAll(items => items.map(el =>
        [el === document.activeElement, el.getAttribute('aria-selected'), el.tabIndex])),
        [0, 1, 2].map(i => [i === index, String(i === index), i === index ? 0 : -1]), label + ' ' + key);
    }
    await pricing.getByRole('tab', { name: 'Pro', exact: true }).tap();
    await pricing.getByText('800,000', { exact: true }).waitFor();
    assert.equal(await pricing.getByText('200,000', { exact: true }).isVisible(), false);
  }
  await pricing.getByRole('button', { name: es ? 'Mostrar más funciones' : 'Show more features' }).press('Enter');
  await pricing.getByText(es ? 'Conservación de la memoria del chat' : 'Chat memory retention').waitFor();
  await noOverflow(page, label);
  await shot(page, label, { fullPage: true });
  if (layout.theme === 'dark' && layout.width === 390 && es) {
    await checkSignIn(view);
    assert.deepEqual(plans, ['premium']);
  } else {
    await page.locator('footer a[href="/accessibility"]').press('Enter');
    await page.waitForURL(/\/accessibility\/?$/);
    await page.getByRole('heading', { level: 1, name: 'Accessibility', exact: true }).waitFor();
    await page.goBack();
    await page.locator(`html[lang="${lang}"] #pricing`).waitFor();
  }
  assert.deepEqual(view.consoleErrors.filter(error => /NG05\d+|hydration mismatch/i.test(error)), [], label);
  view.assertClean({ label });
  await view.close();
}

async function checkSignIn(view) {
  const { page, context } = view;
  const redirects = [];
  await context.route('https://id.twitch.tv/**', route => {
    redirects.push(new URL(route.request().url()).searchParams.get('state'));
    return route.fulfill({ contentType: 'text/html', body: 'Mock Twitch' });
  });
  const choose = page.getByRole('button', { name: 'Elegir Premium', exact: true });
  await choose.evaluate(button => { button.click(); button.click(); });
  await page.waitForURL('https://id.twitch.tv/**');
  assert.ok(redirects[0]);
  assert.equal(redirects.length, 1);
  // Complete the intercepted callback locally. An existing Premium member needs no checkout.
  await view.goto('/login?code=fixture&state=' + encodeURIComponent(redirects[0]));
  await page.locator('#goals > summary').waitFor();
  assert.deepEqual(view.writes.map(w => w.method + ' ' + w.path), ['POST /auth/exchange-code', 'POST /auth/login']);
}

async function navigate(page, destination) {
  const menu = page.getByRole('button', { name: 'Open menu', exact: true });
  if (await menu.isVisible()) await menu.press('Enter');
  await page.locator(`header nav a[href="/test/${destination}"]:visible`).press('Enter');
}

async function checkSwitches(browser, layout) {
  const view = await open(browser, { ...layout, storage: owner, api: apiFor(owner), path: '/test/commands' });
  const { page } = view;
  const command = page.getByText('!schedule', { exact: true });
  const history = page.locator('details').filter({ has: page.locator('summary', { hasText: 'Stream history' }) });
  await command.waitFor();
  await page.locator(`html[data-theme="${layout.theme}"]`).waitFor();
  await noOverflow(page, 'Commands ' + layout.label);
  await shot(page, 'Commands ' + layout.label);
  const opener = page.getByRole('button', { name: 'New command', exact: true });
  assert.equal(await page.locator('app-blocks-editor').count(), 0, 'block editor mounted before opening command');
  await opener.press('Enter');
  const dialog = page.getByRole('dialog');
  await page.locator('[role="dialog"]:focus-within').waitFor();
  await page.keyboard.press('Shift+Tab');
  assert.ok(await dialog.evaluate(el => el.contains(document.activeElement)), 'focus stays in editor');
  await dialog.getByRole('tab', { name: 'Details' }).press('ArrowRight');
  await dialog.getByRole('button', { name: 'Start with empty blocks' }).press('Enter');
  await dialog.locator('app-blocks-editor').waitFor();
  await page.keyboard.press('Escape');
  await dialog.waitFor({ state: 'hidden' });
  assert.ok(await opener.evaluate(el => el === document.activeElement), 'Escape returns focus to opener');

  await navigate(page, 'dashboard');
  await history.waitFor();
  assert.deepEqual(view.consoleErrors.filter(error => /ERROR (?:Type|Range|Reference|Syntax)?Error/.test(error)), []);
  await noOverflow(page, 'Dashboard ' + layout.label);
  assert.equal(await history.locator('canvas').count(), 0, 'chart mounted before opening history');
  await history.locator('summary').press('Enter');
  await history.locator('canvas').first().waitFor();
  await shot(page, 'Dashboard history ' + layout.label);
  assert.ok(!view.calls.includes('GET ' + goals), 'goals fetched while folded');
  await page.locator('#goals > summary').press('Enter');
  await page.getByRole('button', { name: 'New goal', exact: true }).press('Enter');
  await page.locator('#goal-name').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('#goal-name').waitFor({ state: 'hidden' });
  assert.ok(view.calls.includes('GET ' + goals));
  await navigate(page, 'modules');
  await page.locator('app-modules-page a[href^="/test/modules/"]').first().waitFor();
  await noOverflow(page, 'Modules ' + layout.label);
  await page.goBack();
  await history.waitFor();
  await page.goBack();
  await command.waitFor();
  assert.equal(new URL(page.url()).pathname, '/test/commands');
  view.assertClean({ label: layout.label });
  await view.close();
}

async function checkIdlePreloads(browser, saveData) {
  const view = await open(browser, { width: 1280, storage: owner, api: apiFor(owner) });
  const { page } = view;
  await page.addInitScript(saveData => {
    Object.defineProperty(navigator, 'connection', { value: { effectiveType: '4g', saveData } });
  }, saveData);
  await view.goto('/test/modules');
  await page.locator('app-modules-page a[href^="/test/modules/"]').first().waitFor();
  await page.evaluate(() => new Promise(resolve => requestIdleCallback(() => resolve(true))));
  const warmed = await page.evaluate(() => {
    const chunks = window.__DIMA_ROUTE_CHUNKS__;
    return [chunks.commands[0], chunks.dashboard[0]].map(path =>
      !!document.querySelector('link[rel="modulepreload"][href$="' + path + '"]'));
  });
  assert.deepEqual(warmed, [!saveData, !saveData]);
  assert.ok(!view.calls.includes('GET ' + commands) && !view.calls.includes('GET ' + dashboard + '/bootstrap'));
  view.assertClean({ label: 'idle code preloading' });
  await view.close();
}

// Keep the route component on the wire while the guard and authorized read finish.
// This catches both eager private data on intent and a return to serial loading.
async function checkParallelRead(browser) {
  const view = await open(browser, { width: 1280, storage: owner, api: apiFor(owner) });
  const { page } = view;
  // Without 4G idle downloads the first focus should still warm the route on intent.
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', { value: { effectiveType: '3g' } });
  });
  await view.goto('/test/modules');
  await page.locator('app-modules-page a[href^="/test/modules/"]').first().waitFor();
  const chunk = await page.evaluate(() => window.__DIMA_ROUTE_CHUNKS__.commands[0]);
  assert.match(chunk, /^\/chunk-[A-Z2-7]{8}\.js$/);
  const gate = Promise.withResolvers();
  await page.route('**' + chunk, async route => {
    await gate.promise;
    await route.continue();
  });
  const link = page.locator('header nav a[href="/test/commands"]:visible');
  try {
    await Promise.all([page.waitForRequest('**' + chunk, { timeout: 5000 }), link.focus()]);
    assert.ok(!view.calls.includes('GET ' + commands), 'focus may warm code only');
    await Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === commands &&
        response.request().method() === 'GET', { timeout: 5000 }),
      link.press('Enter')
    ]);
    assert.equal(await page.locator('app-commands-page').count(), 0);
  } finally {
    gate.resolve();
  }
  await page.getByText('!schedule', { exact: true }).waitFor();
  assert.equal(view.calls.filter(call => call === 'GET ' + commands).length, 1, 'one list read per navigation');
  view.assertClean({ label: 'authorized parallel GET' });
  await view.close();
}

async function checkGoalsArrival(browser, width, lang) {
  const session = siteSession({ language: lang });
  const view = await open(browser, { width, lang, storage: session, api: apiFor(session), path: '/test/dashboard#goals' });
  const { page } = view;
  await page.locator('#goals[open]').getByRole('button', { name: lang === 'es' ? 'Nueva meta' : 'New goal', exact: true }).waitFor();
  assert.ok(view.calls.includes('GET ' + goals), 'direct #goals link opens the panel');
  // A scroll can succeed on the first frame and be displaced by the card responses.
  await page.waitForFunction(() => {
    const rect = document.querySelector('#goals > summary')?.getBoundingClientRect();
    return rect && rect.top >= 0 && rect.bottom < innerHeight;
  }, undefined, { timeout: 5000 });
  await page.waitForTimeout(800);
  const position = await page.locator('#goals > summary').evaluate(summary => {
    const { top, bottom, left, width } = summary.getBoundingClientRect();
    return { top, bottom, viewport: innerHeight,
      unobstructed: summary.contains(document.elementFromPoint(left + width / 2, (top + bottom) / 2)) };
  });
  assert.ok(position.top >= 0 && position.bottom < position.viewport && position.unobstructed,
    'Goals heading displaced after loading: ' + JSON.stringify(position));
  view.assertClean({ label: 'goals arrival' });
  await view.close();
}

async function checkDeferredFeatures(browser) {
  const view = await open(browser, { width: 390, storage: owner, api: apiFor(owner), path: '/test/commands' });
  const { page } = view;
  await page.getByText('!schedule', { exact: true }).waitFor();
  const failChunk = route => route.abort('failed');
  await page.route('**/chunk-*.js', failChunk);
  await page.getByRole('button', { name: 'New command', exact: true }).press('Enter');
  const alert = page.locator('.lf-defer-note[role="alert"]');
  await alert.getByRole('button', { name: 'Refresh' }).waitFor();
  await alert.getByRole('button', { name: 'Close' }).press('Enter');
  await alert.waitFor({ state: 'hidden' });
  await page.unroute('**/chunk-*.js', failChunk);
  await page.reload();
  await page.getByRole('button', { name: 'New command', exact: true }).press('Enter');
  await page.getByRole('dialog').waitFor();
  view.assertClean({ label: 'editor download failure' });
  await view.close();
}

// Sample every frame from the attempted navigation through the error page. A final
// DOM assertion alone misses an optimistic paint of the previously cached list.
function watchProtectedPage(selector) {
  const sample = () => {
    if (document.querySelector(selector)?.checkVisibility({ visibilityProperty: true, opacityProperty: true })) {
      window.protectedPageExposed = true;
    } else requestAnimationFrame(sample);
  };
  requestAnimationFrame(sample);
}

async function checkDenied(browser, role, attempt, status) {
  const label = `${role} ${attempt} ${status}`;
  const openingDashboard = attempt === 'switch';
  const permission = openingDashboard ? 'dashboard:view' : 'commands:view';
  const selector = openingDashboard ? 'app-dashboard main' : 'app-commands-page main';
  const storage = role === 'owner' ? siteSession() : siteSession(
    { administrating: [{ channelID: id, channelName: 'test' }] },
    { id: '999992', login: 'test_admin', display_name: 'Test Admin' },
  );
  storage[sessionKey].permissions[id + ':' + permission] = true;
  const api = apiFor(storage, role);
  const gate = Promise.withResolvers();
  let denied = attempt === 'entry';
  const matches = (path, query) => status === 401 && attempt === 'entry' ? path === '/auth/session'
    : path === access && (query.get('permission') ?? query.get('permissions') ?? '').split(',').includes(permission);
  const view = await open(browser, { width: 1280, storage, async api(call) {
    if (!denied || !matches(call.path, call.query)) return api(call);
    await gate.promise;
    if (status === 403 && call.query.has('permissions')) {
      const result = api(call);
      result.permissions[permission] = false;
      return { ...result, allowed: false };
    }
    return reply(status, { error: true, status, message: status === 401 ? 'Unauthorized' : 'Forbidden',
      data: { allowed: false, role, channelID: id, permission } });
  } });
  const { page } = view;
  if (attempt === 'entry') {
    await page.addInitScript(watchProtectedPage, selector);
  } else {
    await view.goto('/test/commands');
    await page.getByText('!schedule', { exact: true }).waitFor();
    if (attempt === 'back') {
      await navigate(page, 'dashboard');
      await page.locator('#goals > summary').waitFor();
    }
    await page.evaluate(watchProtectedPage, selector);
    denied = true;
  }
  const start = attempt === 'back' ? view.calls.length : 0;
  const attemptNavigation = () => {
    if (attempt === 'back') return page.goBack();
    if (openingDashboard) return navigate(page, 'dashboard');
    return view.goto('/test/commands');
  };
  try {
    await Promise.all([
      page.waitForRequest(request => {
        const url = new URL(request.url());
        return request.method() === 'GET' && matches(url.pathname, url.searchParams);
      }, { timeout: 10000 }),
      attemptNavigation(),
    ]);
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    assert.ok(!await page.evaluate(() => window.protectedPageExposed), label + ' exposed while pending');
  } finally {
    gate.resolve();
  }
  await page.locator(`[data-code="${status}"] h1`).waitFor();
  assert.equal(new URL(page.url()).pathname, status === 401 ? '/401' : '/test/403', label + ' redirect');
  assert.ok(!await page.evaluate(() => window.protectedPageExposed), label + ' exposed before redirect');
  const privateReads = openingDashboard ? /^GET \/dashboard\/\d+\/(?!access$)/ : /^GET \/(commands|timers)\//;
  assert.deepEqual(view.calls.slice(start).filter(call => privateReads.test(call)), [], label + ' private reads');
  // Session validation owns credential expiry. A permission denial must keep a valid login.
  if (status === 403 || attempt === 'entry') {
    const signedIn = await page.evaluate(key => !!localStorage.getItem(key), sessionKey);
    assert.equal(signedIn, status === 403, label + ' session state');
  }
  view.assertClean({ label });
  await view.close();
}

await withBrowser(async browser => {
  for (const layout of layouts()) {
    await checkLanding(browser, layout, false);
    await checkLanding(browser, layout, true);
    await checkSwitches(browser, layout);
    console.log('PASS landing, pricing, keyboard and page switches', layout.label);
  }
  await checkGoalsArrival(browser, 390, 'en');
  await checkGoalsArrival(browser, 320, 'es');
  await checkGoalsArrival(browser, 1280, 'en');
  if (process.env.SAAS_TARGET === 'site') {
    await checkIdlePreloads(browser, false);
    await checkIdlePreloads(browser, true);
    await checkParallelRead(browser);
    await checkDeferredFeatures(browser);
  }
  for (const role of ['owner', 'admin']) {
    await checkDenied(browser, role, 'entry', 403);
    await checkDenied(browser, role, 'back', 403);
  }
  await checkDenied(browser, 'owner', 'switch', 403);
  await checkDenied(browser, 'owner', 'entry', 401);
  await checkDenied(browser, 'owner', 'switch', 401);
  console.log('PASS owner and delegated access, cold and cached denials, expired sessions');
});
