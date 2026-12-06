// Self-test and worked example for ops/checks/lib/browser-kit.mjs.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/browser-kit.mjs
// Run it after changing the kit. Every API call is mocked; nothing reaches production.
// Covers: stored theme and language reach the page, a stored session logs the streamer in, the check's API
// answers are served (data, raw failures, recorded writes), an unanswered read gets empty data while an
// unanswered write fails with 501 and fails assertClean, requests to other hosts are blocked and listed even
// when allowHosts names the API, values the page changes or removes survive a reload, a site that is not on
// this machine is refused, overflow and accessibility helpers pass on a real page and fail on a broken one,
// and screenshots are written only when a folder is given.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { withBrowser, open, siteSession, reply, layouts, noOverflow, axe, shot, CHANNEL_ID, previewUrl } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');
assert.deepEqual(layouts().map((layout) => layout.label), ['dark 390px', 'dark 1280px', 'light 390px', 'light 1280px'], 'dark comes first');

const user = { id: CHANNEL_ID, login: 'test', display_name: 'Test' };
const api = ({ method, path: route, query }) => {
  if (route === '/users') return { id: CHANNEL_ID, username: 'test', display_name: 'Test' };
  if (route === '/auth/session') return { twitch: user, app: siteSession()['dimasite.session.v1'].appUser };
  if (route.startsWith('/auth/access/')) {
    const asked = (query.get('permissions') || '').split(',').filter(Boolean);
    return { allowed: true, permissions: Object.fromEntries(asked.map((permission) => [permission, true])) };
  }
  if (route.endsWith('/access')) return { allowed: true, role: 'owner', planTier: 'premium' };
  if (route.startsWith('/commands/')) return method === 'GET' ? { commands: [] } : reply(500, { error: true, message: 'boom' });
  if (route.startsWith('/timers/')) return [];
  if (route === '/kit/empty') return reply(204);
  if (route === '/kit/csv') return reply(200, 'a,b\n1,2\n', { contentType: 'text/csv', headers: { 'X-Kit': 'yes' } });
  if (route === '/kit/null') return reply(200, null);
  return undefined;
};

await withBrowser(async (browser) => {
  // Logged out: the landing page in every layout, with nothing answered by a check.
  for (const layout of layouts()) {
    const view = await open(browser, { ...layout, path: '/' });
    await view.page.locator('h1').first().waitFor();
    assert.equal(await view.page.evaluate(() => localStorage.getItem('theme')), layout.theme, `${layout.label} stored theme`);
    assert.equal(await view.page.evaluate(() => document.documentElement.classList.contains('dark')
      || document.documentElement.dataset.theme === 'dark' || document.body.classList.contains('dark')), layout.theme === 'dark', `${layout.label} theme applied`);
    await noOverflow(view.page, layout.label);
    view.assertClean({ label: layout.label });
    await view.close();
  }

  // Spanish is read from storage.
  {
    const view = await open(browser, { lang: 'es', path: '/' });
    await view.page.locator('h1').first().waitFor();
    assert.match(await view.page.evaluate(() => document.documentElement.lang), /^es\b/, 'stored language applied');
    await view.close();
  }

  // Logged in: the session is accepted, API answers arrive, and the helpers pass on a real page.
  {
    const view = await open(browser, { width: 1280, height: 900, storage: siteSession(), api, allowHosts: ['api.domdimabot.com'], path: '/test/commands' });
    await view.page.locator('app-commands-page h1').waitFor();
    assert.ok(view.calls.some((call) => call.startsWith('GET /commands/')), `commands were requested: ${view.calls.join(', ')}`);
    assert.deepEqual(view.blocked.filter((entry) => entry.includes('api.domdimabot.com')), [], 'API calls are answered, never blocked');
    await noOverflow(view.page, 'commands');
    await axe(view.page, { include: ['app-commands-page h1'], label: 'commands heading' });
    view.assertClean({ label: 'commands' });

    // A value the page changes survives a reload: the kit seeds storage only when the key is missing.
    await view.page.evaluate(() => localStorage.setItem('theme', 'light'));
    await view.page.reload();
    await view.page.locator('app-commands-page h1').waitFor();
    assert.equal(await view.page.evaluate(() => localStorage.getItem('theme')), 'light', 'reload keeps the changed theme');
    view.assertClean({ label: 'before the unanswered calls' });

    // Writes are recorded with their body; raw replies carry the status; other hosts are blocked and listed.
    const result = await view.page.evaluate(async () => {
      const write = await fetch('https://api.domdimabot.com/commands/999991', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'hi' }) });
      const unknown = await (await fetch('https://api.domdimabot.com/not-mocked')).json();
      const outside = await fetch('https://example.invalid/pixel').then(() => 'reached', () => 'blocked');
      return { status: write.status, failure: await write.json(), unknown, outside };
    });
    assert.deepEqual(result, { status: 500, failure: { error: true, message: 'boom' }, unknown: { error: false, status: 200, data: {} }, outside: 'blocked' });
    assert.deepEqual(view.writes.at(-1), { method: 'POST', path: '/commands/999991', body: { name: 'hi' } });
    assert.ok(view.unmocked.includes('GET /not-mocked'), 'unanswered calls are listed');
    assert.ok(view.blocked.includes('GET https://example.invalid/pixel'), 'outside requests are listed');
    view.assertClean({ label: 'an unanswered read is allowed by default' });
    assert.throws(() => view.assertClean({ unmocked: true }), /did not answer/, 'strict mode fails on unanswered reads');
    // Raw replies: no body for a 204, text as it is with its own type and headers, and null stays null.
    const raw = await view.page.evaluate(async () => {
      const empty = await fetch('https://api.domdimabot.com/kit/empty');
      const csv = await fetch('https://api.domdimabot.com/kit/csv');
      return { empty: [empty.status, await empty.text()], csv: [csv.headers.get('content-type'), await csv.text()], nothing: await (await fetch('https://api.domdimabot.com/kit/null')).json() };
    });
    assert.deepEqual(raw, { empty: [204, ''], csv: ['text/csv', 'a,b\n1,2\n'], nothing: null });
    // A sandboxed frame has no storage: the kit's seeding must not raise a page error there.
    await view.page.evaluate(() => new Promise((resolve) => {
      const frame = document.createElement('iframe');
      frame.setAttribute('sandbox', 'allow-scripts');
      frame.srcdoc = '<script>parent.postMessage("kit-frame-ready", "*")</script>';
      addEventListener('message', (event) => { if (event.data === 'kit-frame-ready') resolve(); });
      document.body.append(frame);
    }));
    view.assertClean({ label: 'sandboxed frame' });
    // A save the check forgot to answer must not look successful.
    const forgotten = await view.page.evaluate(async () => (await fetch('https://api.domdimabot.com/not-mocked', { method: 'PUT', body: '{}' })).status);
    assert.equal(forgotten, 501);
    assert.throws(() => view.assertClean(), /did not answer/, 'an unanswered write fails the default assertClean');

    // What the page removes stays removed: a logout is not undone by the next page load.
    await view.page.evaluate(() => localStorage.removeItem('dimasite.session.v1'));
    await view.page.reload();
    await view.page.waitForURL((url) => !url.pathname.startsWith('/test/commands'), { timeout: 15_000 });
    assert.equal(await view.page.evaluate(() => localStorage.getItem('dimasite.session.v1')), null, 'the removed session is not seeded again');
    await view.goto('/test/commands');
    await view.page.waitForURL((url) => !url.pathname.startsWith('/test/commands'), { timeout: 15_000 });

    // The helpers fail on a broken page.
    await view.goto('/');
    await view.page.locator('h1').first().waitFor();
    await view.page.evaluate(() => {
      const wide = document.createElement('div');
      wide.style.cssText = 'width:3000px;height:10px';
      wide.innerHTML = '<img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" id="kit-no-alt">';
      document.body.append(wide);
    });
    await assert.rejects(noOverflow(view.page, 'broken'), /horizontal overflow/);
    await assert.rejects(axe(view.page, { include: ['#kit-no-alt'], label: 'broken' }), /accessibility/);

    // Screenshots: nothing without a folder, a file with one.
    const before = { a: process.env.SAAS_SCREENSHOT_DIR, b: process.env.SAAS_SCREENSHOTS };
    delete process.env.SAAS_SCREENSHOT_DIR;
    delete process.env.SAAS_SCREENSHOTS;
    assert.equal(await shot(view.page, 'none'), null);
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'browser-kit-'));
    try {
      process.env.SAAS_SCREENSHOT_DIR = dir;
      const file = await shot(view.page, 'commands dark/1280');
      assert.equal(file, path.join(dir, 'commands-dark-1280.png'));
      assert.ok(fs.statSync(file).size > 1000, 'screenshot written');
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
      if (before.a === undefined) delete process.env.SAAS_SCREENSHOT_DIR; else process.env.SAAS_SCREENSHOT_DIR = before.a;
      if (before.b !== undefined) process.env.SAAS_SCREENSHOTS = before.b;
    }
    await view.close();
  }

  // A logged-out visitor is not let into a streamer page.
  {
    const view = await open(browser, { api, path: '/test/commands' });
    await view.page.waitForURL((url) => !url.pathname.startsWith('/test/commands'), { timeout: 15_000 });
    await view.close();
  }
});

// A site that is not on this machine is refused before any browser starts.
{
  const real = process.env.SAAS_PREVIEW_URL;
  process.env.SAAS_PREVIEW_URL = 'https://domdimabot.com';
  assert.throws(() => previewUrl(), /must be on this machine/);
  process.env.SAAS_PREVIEW_URL = real;
}
console.log(`browser-kit ok (${previewUrl()})`);
