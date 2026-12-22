// Behavior check: `/logo-banners` in the admin, every channel getting 10% off for showing our logo now.
//   - Reached from the AI page (the channel panel's link: admin-logo-discount-browser.mjs); the AI tab stays lit.
//   - Says how many channels show it; each row has the design, how long, viewers, the channel page and its stream.
//   - Nobody showing it, a channel without a name, a failed first load and a failed refresh (the old list stays).
//   - Keyboard focus stays on Refresh; WCAG 2.2 AA and no overflow at 320, 390 and 1280 px in dark and light.
// All APIs are answered here; nothing reaches production.
// verify: scripts/saas-ops verify admin-<run> --check ops/checks/admin-logo-banners-browser.mjs
import assert from 'node:assert/strict';
import { withBrowser, open, reply, adminSession, layouts, noOverflow, axe, shot } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'admin', 'admin', 'this check runs against the admin target');
const ago = (minutes) => Date.now() - minutes * 60_000;
const CHANNELS = [
  { channelID: '9001', login: 'pixelpilot', design: '03', since: ago(125), viewers: 1234 },
  { channelID: '9002', login: 'a_twenty_five_letter_name', design: '08', since: ago(40), viewers: 7 },
  { channelID: '9003', login: null, design: '99', since: ago(0), viewers: null },
];
const clean = (text) => text.replace(/\s+/g, ' ').trim();
async function until(read, expected, label) {
  let last;
  for (let i = 0; i < 150; i++) { last = await read(); if (last === expected) return; await new Promise((resolve) => setTimeout(resolve, 50)); }
  assert.equal(last, expected, label);
}

await withBrowser(async (browser) => {
  for (const layout of layouts({ widths: [320, 390, 1280] })) {
    let answer = { channels: CHANNELS };
    const view = await open(browser, { ...layout, storage: adminSession(), apiHosts: ['api.domdimabot.com', 'localhost', '127.0.0.1'], path: '/logo-banners',
      api: ({ method, path }) => (method !== 'GET' ? undefined : path === '/admin-site/brand-banners' ? (answer ?? reply(500, { error: true, message: 'This could not be loaded right now' })) : reply(500, { error: true, message: 'Not part of this check' })) });
    const { page } = view, label = layout.label;
    const said = page.locator('[data-banners-answer] .lf-status__title'), rows = page.locator('[data-banner-channel]'), refresh = page.locator('[data-banners-refresh]');
    const saidText = async () => ((await said.count()) ? clean(await said.textContent()) : null);
    try {
      await until(saidText, '3 channels show our logo now', `${label}: the answer`);
      const metas = (await rows.locator('.lf-row__meta').allTextContents()).map(clean);
      assert.deepEqual(metas, ['Signal pill · showing for 2 h 5 min · 1,234 watching', 'Mascot on duty · showing for 40 min · 7 watching', 'Logo banner · showing for <1 min'], label);
      assert.deepEqual((await rows.locator('.lf-row__title').allTextContents()).map(clean), ['pixelpilot', 'a_twenty_five_letter_name', 'Channel 9003'], label);
      assert.equal(await rows.first().locator('a.lf-row__title').getAttribute('href'), '/channels/9001/usage', label);
      const watch = rows.first().getByRole('link', { name: 'Watch pixelpilot on Twitch (new tab)' });
      assert.deepEqual([await watch.getAttribute('href'), await watch.getAttribute('target'), await watch.getAttribute('rel')], ['https://twitch.tv/pixelpilot', '_blank', 'noopener'], label);
      assert.equal(await page.getByRole('link', { name: /^Watch / }).count(), 2, `${label}: no stream link without a name`);
      const lit = page.locator(layout.width >= 960 ? '.nav__links a[aria-current="page"]' : '.bottom-nav a[aria-current="page"]');
      assert.equal(clean(await lit.textContent()), 'AI', `${label}: lit tab`);
      await noOverflow(page, label);
      await axe(page, { label });
      await shot(page, `admin-logo-banners-${layout.theme}-${layout.width}`);

      // A failed refresh keeps the list and says so; the keyboard stays on Refresh.
      answer = null;
      await refresh.focus(); await page.keyboard.press('Enter');
      await until(async () => ((await page.locator('[data-banners-error]').count()) ? clean(await page.locator('[data-banners-error] span').textContent()) : null), "Couldn't refresh. This is the list from before.", label);
      assert.equal(await rows.count(), 3, `${label}: the old list stays`);
      assert.ok(await refresh.evaluate((node) => node === document.activeElement), `${label}: focus stays on Refresh`);
      answer = { channels: [CHANNELS[0]] };
      await page.keyboard.press('Enter');
      await until(saidText, '1 channel shows our logo now', `${label}: refreshed`);
      assert.equal(await page.locator('[data-banners-error]').count(), 0, label);
      // A long list by keyboard: each link in turn has a focus ring and is never under the top or bottom bar.
      answer = { channels: Array.from({ length: 14 }, (_, i) => ({ ...CHANNELS[0], channelID: String(9100 + i), login: `streamer_${i}` })) };
      await page.keyboard.press('Enter');
      await until(saidText, '14 channels show our logo now', `${label}: long list`);
      for (let i = 0; i < 28; i++) {
        await page.keyboard.press('Tab');
        const stop = await page.evaluate(() => { const node = document.activeElement, box = node.getBoundingClientRect(), at = (y) => node.contains(document.elementFromPoint(box.x + box.width / 2, y)); return { name: node.getAttribute('aria-label') || node.textContent.trim(), seen: at(box.top + 3) && at(box.bottom - 3), ring: getComputedStyle(node).outlineStyle !== 'none' }; });
        assert.deepEqual(stop, { name: i % 2 ? `Watch streamer_${(i - 1) / 2} on Twitch (new tab)` : `streamer_${i / 2}`, seen: true, ring: true }, `${label}: Tab ${i + 1}`);
      }
      await refresh.focus();
      answer = { channels: [] };
      await page.keyboard.press('Enter');
      await until(saidText, 'No channel shows our logo now', `${label}: nobody`);
      assert.equal(await page.locator('.lf-rows').count(), 0, `${label}: no empty list`);
      await axe(page, { label: `${label} empty` });

      // First load fails, then Retry. Reached from the AI page.
      answer = null;
      await page.locator('.lf-back').click();
      await page.locator('[data-area="logo-banners"] a').click();
      await page.getByText("The list didn't load.").waitFor();
      answer = { channels: CHANNELS };
      await page.getByRole('button', { name: 'Retry' }).click();
      await until(saidText, '3 channels show our logo now', `${label}: after Retry`);
      assert.deepEqual(view.writes, [], `${label}: no writes`);
      view.assertClean({ label });
    } finally {
      await view.close();
    }
  }
});
console.log('admin-logo-banners-browser: list, stream links, empty, failed loads, WCAG 2.2 AA at 320/390/1280 dark+light: OK');
