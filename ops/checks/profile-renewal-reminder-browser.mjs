// Profile → Subscription: when the renewal reminder email arrives, and the links our billing emails open.
//
// - Paid plans choose 3 days (default), 2 days or 1 day; it saves at once, by mouse or arrow keys, in en and es.
// - Quick changes end on the last choice; a failed save returns to the stored one and says so; a failed load has Retry.
// - Hidden on Free and on a channel the user only helps on.
// - #plan and #renewal-reminder scroll to their block. #plan offers "Manage subscription" on Free too: after a failed
//   payment the plan is Free until the card is fixed.
//
// Run: scripts/saas-ops verify site-<run-id> --check ops/checks/profile-renewal-reminder-browser.mjs
import assert from 'node:assert/strict';
import { axe, layouts, noOverflow, open, reply, shot, siteSession, withBrowser } from './lib/browser-kit.mjs';

const PATH = '/billing/email-preferences';
const TEXT = {
  en: { group: 'Email me before my plan renews', days: ['3 days', '2 days', '1 day'], saved: 'Saved', manage: 'Manage subscription' },
  es: { group: 'Avísame por correo antes de que se renueve mi plan', days: ['3 días', '2 días', '1 día'], saved: 'Guardado', manage: 'Administrar suscripción' },
};

await withBrowser(async (browser) => {
  const visit = async ({ tier = 'premium', lang = 'en', fragment = '', channel = 'test', server = {}, layout = {} } = {}) => {
    Object.assign(server, { days: 3, fail: false, wait: 0, ...server });
    const storage = siteSession({ plan_tier: tier, language: lang, administrating: [{ channelID: '777001', channelName: 'otherstreamer' }] });
    const { twitchUser: twitch, appUser: app } = storage['dimasite.session.v1'];
    const view = await open(browser, {
      width: 390, height: 844, ...layout, lang, storage, path: `/${channel}/profile${fragment}`,
      api: async ({ method, path, body }) => {
        if (path === '/auth/session') return { twitch, app };
        if (path.includes('/access')) return { allowed: true, role: 'owner', planTier: tier };
        if (path !== PATH) return method === 'GET' ? {} : undefined;
        await new Promise((resolve) => setTimeout(resolve, server.wait));
        if (server.fail) return reply(500, { error: true, status: 500 });
        if (method === 'PUT') server.days = body.renewalReminderDays;
        return { renewalReminderDays: server.days };
      },
    });
    await view.page.locator('app-profile-page section.lf-plan').waitFor();
    return { ...view, server, group: view.page.getByRole('radiogroup', { name: TEXT[lang].group }) };
  };
  const chosen = (group) => group.locator('input:checked').evaluate((input) => Number(input.value));

  for (const [index, layout] of layouts({ widths: [320, 390, 1280] }).entries()) {
    const lang = index % 2 ? 'es' : 'en';
    const T = TEXT[lang];
    const { page, group, server, writes, assertClean, close } = await visit({ lang, layout, fragment: '#renewal-reminder' });
    await group.waitFor();
    assert.equal(await chosen(group), 3, `${layout.label}: three days by default`);
    await page.waitForFunction(() => {
      const box = document.querySelector('#renewal-reminder').getBoundingClientRect();
      return box.top >= 0 && box.bottom <= innerHeight;
    }, null, { timeout: 5000 });
    await group.getByRole('radio', { name: T.days[1] }).check({ force: true });
    await page.locator('#renewal-reminder').getByText(T.saved, { exact: true }).waitFor();
    assert.equal(server.days, 2);
    await page.keyboard.press('ArrowRight');
    await page.waitForFunction(() => document.querySelector('#renewal-reminder [role=status]').textContent.trim() !== '');
    assert.equal(server.days, 1, `${layout.label}: arrow keys choose too`);
    assert.deepEqual(writes.filter((write) => write.path === PATH).map((write) => [write.method, write.path, write.body]), [2, 1].map((renewalReminderDays) => ['PUT', PATH, { renewalReminderDays }]));
    for (const option of await group.locator('label').all()) {
      const box = await option.boundingBox();
      assert.ok(box.height >= 40 && box.width >= 44, `${layout.label}: option size ${JSON.stringify(box)}`);
    }
    assert.ok(await group.evaluate((el) => el.offsetWidth >= el.parentElement.clientWidth - 1), `${layout.label}: the choice fills the card`);
    await noOverflow(page, layout.label);
    await axe(page, { include: ['app-profile-page'], label: layout.label });
    await shot(page, `renewal-reminder-${lang}-${layout.label}`);
    await page.emulateMedia({ forcedColors: 'active' });
    const backgrounds = await group.locator('label span').evaluateAll((spans) => spans.map((span) => getComputedStyle(span).backgroundColor));
    assert.ok(backgrounds[2] !== backgrounds[0] && backgrounds[0] === backgrounds[1], `${layout.label}: chosen option in high-contrast mode ${backgrounds}`);
    await page.emulateMedia({ forcedColors: 'none' });
    if (layout.width === 320) {
      await page.addStyleTag({ content: 'html { font-size: 200% !important }' });
      const cut = await page.locator('#renewal-reminder, #renewal-reminder *').evaluateAll((all) => all.filter((el) => el.getBoundingClientRect().right > innerWidth || el.scrollWidth > el.clientWidth + 1 && el.clientWidth).map((el) => `${el.tagName}.${el.className} ${Math.round(el.getBoundingClientRect().right)}`));
      assert.deepEqual(cut, [], `${layout.label}: nothing cut off with 200% text`);
      await shot(page, `renewal-reminder-large-text-${lang}-${layout.label}`);
    }
    assertClean({ label: layout.label });
    await close();
  }
  console.log('PASS choice: default 3, saves 2 and 1 by mouse and keyboard, link scrolls to it, en/es, 320/390/1280, dark/light, axe clean');

  {
    const { page, group, server, writes, close } = await visit({ server: { wait: 600 } });
    await page.locator('#renewal-reminder[aria-busy=true]').getByText('Loading...').waitFor();
    await group.waitFor();
    assert.equal(await page.locator('#renewal-reminder').getAttribute('aria-busy'), 'false');
    server.wait = 250;
    for (const name of ['2 days', '1 day', '2 days', '1 day']) await group.getByRole('radio', { name }).check({ force: true });
    await page.locator('#renewal-reminder').getByText('Saved', { exact: true }).waitFor();
    assert.equal(server.days, 1);
    assert.equal(await chosen(group), 1);
    const saves = writes.filter((write) => write.path === PATH).length;
    assert.ok(saves <= 3, `quick changes are not one save each, got ${saves}`);
    server.fail = true;
    await group.getByRole('radio', { name: '3 days' }).check({ force: true });
    await page.locator('#renewal-reminder').getByRole('alert').getByText('earlier choice is still active').waitFor();
    assert.equal(await chosen(group), 1, 'a failed save shows the stored choice');
    assert.equal(await page.evaluate(() => document.activeElement.value), '1', 'focus returns with it');
    await close();
  }
  {
    const { page, group, server, close } = await visit({ server: { fail: true } });
    const block = page.locator('#renewal-reminder');
    await block.getByRole('alert').waitFor();
    assert.equal(await group.count(), 0, 'no made-up choice while unknown');
    server.fail = false;
    await block.getByRole('button', { name: 'Try again' }).click();
    await group.waitFor();
    await close();
  }
  console.log('PASS failures: last choice wins, failed save rolls back with a message, failed load retries');

  for (const [options, manage] of [[{ tier: 'free' }, 0], [{ tier: 'free', fragment: '#plan' }, 1], [{ tier: 'pro', fragment: '#plan', lang: 'es' }, 1]]) {
    const { page, group, calls, close } = await visit(options);
    const label = JSON.stringify(options);
    if (options.tier === 'free') {
      await page.waitForTimeout(300);
      assert.equal(await group.count(), 0, `${label}: nothing renews on Free`);
      assert.ok(!calls.includes(`GET ${PATH}`), `${label}: not even asked`);
    } else await group.waitFor();
    assert.equal(await page.getByRole('button', { name: TEXT[options.lang ?? 'en'].manage }).count(), manage, `${label}: manage button`);
    if (options.fragment) await page.waitForFunction(() => {
      const top = document.querySelector('#plan').getBoundingClientRect().top;
      return top >= 0 && top < innerHeight / 2;
    }, null, { timeout: 5000 });
    await close();
  }
  {
    const { page, group, calls, close } = await visit({ channel: 'otherstreamer' });
    await page.waitForTimeout(300);
    assert.equal(await group.count(), 0, 'not shown on a channel the user only helps on');
    assert.ok(!calls.includes(`GET ${PATH}`));
    await close();
  }
  console.log('PASS email links: #plan opens the subscription card, with Manage subscription on Free as well; Free and other channels have no reminder choice');
});
