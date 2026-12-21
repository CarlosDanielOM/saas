// Run with the browser cap. No live site, services or outgoing requests.
import assert from 'node:assert/strict';
import { withBrowser, noOverflow, axe } from '../checks/lib/browser-kit.mjs';
import { maintenancePage } from '../mongo-maintenance/src/page.mjs';

await withBrowser(async browser => {
  for (const width of [320, 1280]) for (const colorScheme of ['dark', 'light']) {
    const label = width + ' ' + colorScheme;
    const context = await browser.newContext({ viewport: { width, height: 640 }, colorScheme, serviceWorkers: 'block' });
    const page = await context.newPage();
    const url = 'http://127.0.0.1:19876/return?keep=1';
    let recovered = false;
    const escaped = [];
    await context.route('**/*', route => {
      if (route.request().url() !== url) {
        escaped.push(route.request().resourceType());
        return route.abort();
      }
      return route.fulfill({ status: recovered ? 200 : 503, contentType: 'text/html',
        body: recovered ? '<h1>Recovered</h1>' : maintenancePage() });
    });
    for (const [tab, name] of ['Try again', 'Intentar de nuevo'].entries()) {
      recovered = false;
      assert.equal((await page.goto(url)).status(), 503);
      await noOverflow(page, label);
      if (!tab) await axe(page, { label });
      for (let i = 0; i <= tab; i++) await page.keyboard.press('Tab');
      const link = page.getByRole('link', { name, exact: true });
      assert(await link.evaluate(el => el === document.activeElement && getComputedStyle(el).outlineStyle !== 'none'));
      recovered = true;
      const response = page.waitForResponse(r => r.url() === url && r.status() === 200, { timeout: 3000 });
      await page.keyboard.press('Enter');
      await response;
      await page.getByRole('heading', { name: 'Recovered' }).waitFor({ timeout: 3000 });
      assert.equal(page.url(), url);
    }
    assert.deepEqual(escaped, []);
    await context.close();
    console.log(label, 'axe, overflow, English and Spanish keyboard retry passed');
  }
});
