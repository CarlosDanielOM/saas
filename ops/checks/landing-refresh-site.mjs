// Landing live board and native skip target on the Angular preview and prerendered site.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/landing-refresh-site.mjs
import assert from 'node:assert/strict';
import { AxeBuilder, axe, layouts, noOverflow, open, reply, shot, withBrowser } from './lib/browser-kit.mjs';

const endpoint = '/config/site/analytics';
const avatar = 'data:image/svg+xml,<svg xmlns="http://www.w3.org/2000/svg" width="72" height="72"/>';
const snapshot = (channel) => ({
  registeredUsers: 250, authorizedAccounts: 120, totalMessages: 30000, totalCommands: 500,
  liveUsers: 1, totalLiveViewers: 42, liveChannels: [
    { channelID: '999991', channel, viewers: 42, botPlatforms: ['twitch'], planTier: 'premium', profileImageUrl: avatar },
  ],
});

await withBrowser(async browser => {
  for (const layout of layouts({ widths: [320, 390, 1280] })) {
    const es = layout.width === 390;
    const path = es ? '/es' : '/';
    const label = path + ' ' + layout.label;
    const recover = es && layout.theme === 'dark';
    let reads = 0;
    const view = await open(browser, { ...layout, api({ method, path }) {
      if (method === 'POST' && path === '/growth/acquisition') return reply(202, {});
      if (method === 'GET' && path === endpoint) {
        reads++;
        if (recover && reads === 1) return reply(503, { error: true });
        return snapshot('fixture_' + reads);
      }
    } });
    const { page } = view;
    try {
      const [, response] = await Promise.all([
        page.waitForResponse(r => r.url().endsWith(endpoint)),
        view.goto(path),
      ]);
      await page.locator('html[data-theme="' + layout.theme + '"] .lf-feed').waitFor();
      assert.ok(!view.calls.includes('GET ' + endpoint + '/stream'), label + ' opened SSE');
      if (recover) {
        await page.locator('.lf-feed[data-lf-status="reconnecting"]').waitFor();
        await page.locator('#live').getByText('fixture_2', { exact: true }).waitFor({ timeout: 16000 });
      } else {
        await page.locator('#live').getByText('fixture_1', { exact: true }).waitFor();
      }
      await page.locator('.lf-feed[data-lf-status="connected"]').waitFor();
      assert.equal(reads, recover ? 2 : 1, label + ' initial snapshot and retries');
      const target = await page.evaluate(({ html, path }) => {
        const doc = html ? new DOMParser().parseFromString(html, 'text/html') : document;
        const link = doc.querySelector('a.skip-link');
        const main = doc.querySelector('main');
        return !!main?.id && link?.getAttribute('href') === (path === '/' ? '' : path) + '#' + main.id &&
          doc.getElementById(main.id) === main &&
          main.getAttribute('tabindex') === '-1' && !!doc.getElementById('home');
      }, { html: process.env.SAAS_TARGET === 'site' ? await response.text() : null, path });
      assert.ok(target, label + ' missing native skip or home target');
      const before = page.url();
      await page.keyboard.press('Tab');
      await page.locator('a.skip-link:focus').waitFor({ timeout: 3000 });
      assert.equal((await page.locator('a.skip-link').textContent()).trim(),
        es ? 'Saltar al contenido principal' : 'Skip to main content', label + ' skip link name');
      await shot(page, 'skip-' + label);
      await page.keyboard.press('Enter');
      await page.locator('main:focus').waitFor({ timeout: 3000 });
      assert.equal(page.url(), before, label + ' skip changed URL');
      await page.keyboard.press('Tab');
      await page.locator('main :focus').waitFor({ timeout: 3000 });
      await noOverflow(page, label);
      await axe(page, { label });
      const result = await new AxeBuilder({ page }).withRules(['skip-link']).analyze();
      assert.deepEqual(result.violations.map(v => v.id), [], label + ' skip-link');
      // axe only selects hrefs starting with # or /#. Check /es#home directly in both render paths.
      if (es) {
        assert.equal(await page.getByRole('main').getAttribute('id'), 'home', label + ' accessible target');
      } else {
        assert.ok(result.passes.some(rule => rule.id === 'skip-link'), label + ' skip-link rule did not run');
      }
      if (layout.width === 320 && layout.theme === 'dark') {
        await page.locator('#live').getByText('fixture_2', { exact: true }).waitFor({ timeout: 12500 });
        assert.equal(reads, 2, label + ' periodic refresh');
        await page.evaluate(() => {
          Object.defineProperty(document, 'hidden', { configurable: true, value: true });
          Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' });
          document.dispatchEvent(new Event('visibilitychange'));
        });
        // Stay hidden past the next scheduled refresh, then resume with stale data.
        await page.waitForTimeout(10500);
        assert.equal(reads, 2, label + ' requested a snapshot in a hidden tab');
        await page.evaluate(() => {
          delete document.hidden;
          delete document.visibilityState;
          document.dispatchEvent(new Event('visibilitychange'));
        });
        await page.locator('#live').getByText('fixture_3', { exact: true }).waitFor({ timeout: 3000 });
        assert.equal(reads, 3, label + ' refresh on return');
      }
      assert.ok(!view.calls.includes('GET ' + endpoint + '/stream'), label + ' switched to SSE');
      view.assertClean({ label });
      console.log('PASS', label, 'native target, keyboard, WCAG, board requests', reads);
    } finally {
      await view.close();
    }
  }
  // A returning Spanish reader on the English URL loads Angular instead of the static runtime.
  if (process.env.SAAS_TARGET === 'site') {
    const view = await open(browser, { lang: 'es', path: '/?source=local', api({ path }) {
      if (path === endpoint) return snapshot('fallback');
      if (path === '/growth/acquisition') return reply(202, {});
    } });
    try {
      const { page } = view;
      await page.locator('html[lang="es-MX"] #live').getByText('fallback', { exact: true }).waitFor();
      const before = page.url();
      await page.keyboard.press('Tab');
      await page.keyboard.press('Enter');
      await page.locator('main:focus').waitFor({ timeout: 3000 });
      assert.equal(page.url(), before);
      assert.ok(!view.calls.includes('GET ' + endpoint + '/stream'));
      view.assertClean();
      console.log('PASS Spanish Angular fallback on / with query string');
    } finally {
      await view.close();
    }
  }
});
