// Verify the product logos in both themes, including phone layouts and email image fallbacks.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/brand-logos.mjs
// Also runs on admin and docs candidates.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { adminSession, axe, layouts, noOverflow, open, previewUrl, shot, withBrowser } from './lib/browser-kit.mjs';

const target = process.env.SAAS_TARGET;
const surfaces = {
  site: { path: '/', brand: '.lf-nav .lf-brand' },
  admin: { path: '/login', brand: '.auth__brand' },
  docs: { path: '/commands/', brand: '.site-title' },
};
const { path, brand } = surfaces[target];
const base = previewUrl();

async function asset(url, type) {
  const response = await fetch(base + url);
  assert.equal(response.status, 200, url);
  assert.match(response.headers.get('content-type') || '', type, url);
  return Buffer.from(await response.arrayBuffer());
}

const favicon = await asset('/favicon.png', /image\/png/);
assert.equal(favicon.readUInt32BE(0), 0x89504e47);
assert.equal(favicon.readUInt32BE(16), favicon.readUInt32BE(20));
assert.equal(createHash('sha256').update(favicon).digest('hex'),
  '05e905ca993526020f82f7a5ef2508379dcaba8c256e3078036b1a7e5963411a', 'expected approved robot favicon');
if (target === 'site') {
  await asset('/apple-touch-icon.png', /image\/png/);
  for (const theme of ['dark', 'light']) {
    for (const part of ['mark', 'wordmark']) {
      const png = await asset(`/assets/brand/${part}-on-${theme}.png`, /image\/png/);
      assert.equal(png.readUInt32BE(0), 0x89504e47);
      const ratio = png.readUInt32BE(16) / png.readUInt32BE(20);
      assert.ok(Math.abs(ratio - (part === 'mark' ? 30 / 32 : 94 / 28)) < 0.1, 'email proportions');
    }
  }
}

await withBrowser(async browser => {
  for (const layout of layouts({ widths: [320, 390, 400, 560, 768, 1280] })) {
    const view = await open(browser, { ...layout, path });
    const { page } = view;
    const label = target + ' ' + layout.label;
    const logo = page.locator(brand).first();
    await logo.waitFor({ state: 'visible' });
    const images = logo.locator('img:visible');
    await images.first().waitFor();
    if (target === 'site') {
      const expected = ['mark.svg'];
      if (layout.width >= 560) expected.push(`wordmark-on-${layout.theme}.svg`);
      assert.deepEqual(await images.evaluateAll(nodes => nodes.map(img => new URL(img.src).pathname.split('/').pop())),
        expected, label + ' responsive logo');
      if (layout.width === 400 || layout.width === 560) {
        const mark = await images.first().boundingBox();
        const actions = await page.locator('.lf-nav [data-lf="login"]').boundingBox();
        assert.ok(mark.y + mark.height > actions.y && actions.y + actions.height > mark.y,
          label + ' brand and controls share a row');
      }
    } else if (target === 'admin') {
      assert.equal(await images.first().getAttribute('src'), '/assets/brand/mark.svg');
    } else {
      assert.match(await images.first().getAttribute('src'), new RegExp('logo-' + layout.theme + '[./]'));
    }
    for (const image of await images.all()) {
      const info = await image.evaluate(async el => {
        await el.decode();
        const rect = el.getBoundingClientRect();
        return {
          src: el.currentSrc, width: rect.width, height: rect.height,
          intrinsic: el.naturalWidth / el.naturalHeight, fit: getComputedStyle(el).objectFit,
        };
      });
      assert.ok(info.width >= 16 && info.height >= 12, JSON.stringify(info));
      if (info.fit === 'fill') {
        assert.ok(Math.abs(info.width / info.height / info.intrinsic - 1) < 0.05, JSON.stringify(info));
      }
    }
    if (target !== 'admin') {
      assert.ok(await logo.getAttribute('aria-label') || await images.first().getAttribute('alt'), label + ' named link');
      assert.ok(await logo.getAttribute('href'), label + ' home link');
    }
    if (target === 'docs') {
      const launcher = page.locator('docs-mascot .da-launcher');
      const figure = launcher.locator('svg.dm-figure');
      assert.equal(await figure.getAttribute('viewBox'), '0 0 685 602');
      assert.equal(await figure.getAttribute('aria-hidden'), 'true');
      await launcher.click();
      await page.locator('docs-assistant dialog[open]').waitFor();
      await page.keyboard.press('Escape');
      await page.locator('docs-assistant dialog[open]').waitFor({ state: 'hidden' });
      await launcher.waitFor();
    }
    await noOverflow(page, label);
    await axe(page, { include: [brand], label });
    await shot(page, label, { clip: { x: 0, y: 0, width: Math.min(layout.width, 500), height: 110 } });
    view.assertClean({ label });
    await view.close();
    if (target === 'admin') {
      const signedIn = await open(browser, { ...layout, storage: adminSession(), path: '/settings' });
      const home = signedIn.page.getByRole('link', { name: 'Dima Admin overview' });
      await home.waitFor({ timeout: 10000 });
      assert.equal(await home.getAttribute('href'), '/dashboard');
      const mark = home.locator('.brand__mark img');
      assert.equal(await mark.getAttribute('src'), '/assets/brand/mark.svg');
      assert.equal(await mark.getAttribute('alt'), '');
      await mark.evaluate(img => img.decode());
      assert.equal(await mark.evaluate(img => getComputedStyle(img.parentElement).backgroundColor), 'rgba(0, 0, 0, 0)');
      await noOverflow(signedIn.page, label + ' navbar');
      await axe(signedIn.page, { include: ['.nav .brand'], label });
      signedIn.assertClean({ label });
      await signedIn.close();
    }
    console.log('PASS', label);
  }
});
