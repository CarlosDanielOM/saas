// Behavior check: the 10% logo discount on a channel's AI credit usage in the admin site (/channels/<id>/usage).
//   - "N saved by the logo discount" belongs to the dates on screen: it follows a custom range instead of the current
//     period, and it is absent when nothing was saved or an older API does not send `savedCredits`.
//   - A discounted charge shows the full price struck through, the charged price and "10% logo discount"; other charges,
//     grants and debits are unchanged.
//   - The Logo banner panel says whether the discount applies now (or the first thing missing) and lists the latest times
//     on stream; a channel that never used it gets one line; a failed load can be retried.
//   - WCAG 2.2 AA (browser-kit axe default) and no horizontal overflow at 320, 390 and 1280 px in dark and light.
// All APIs are answered here; nothing reaches production and no write is sent.
// verify: scripts/saas-ops verify admin-<run> --check ops/checks/admin-logo-discount-browser.mjs
import assert from 'node:assert/strict';
import { withBrowser, open, adminSession, layouts, noOverflow, axe, shot } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'admin', 'admin', 'this check runs against the admin target');

const ID = '9001';
const summary = (savedCredits) => ({
  planTier: 'pro',
  credits: { version: 1, used: 37_500, limit: 260_000, balance: 222_500, meterId: 'm', updatedAt: '2026-10-01T00:00:00Z', available: true },
  billingPeriod: { source: 'subscription', from: '2026-09-20', to: '2026-10-20', totalDayCount: 30, elapsedDayCount: 13 },
  ledger: { status: 'ready', coverageStart: '2026-09-20T00:00:00.000Z', lastSyncedAt: '2026-10-02T10:15:00.000Z' },
  pacing: { status: 'within_pace', averageDailyCredits: 2900, projectedPeriodCredits: 87_000, remainingPeriodDays: 17,
    expectedToExhaustWithinPeriod: false, estimatedDaysUntilExhaustion: null },
  ...(savedCredits === undefined ? {} : { savedCredits }),
  analytics: { itemizationStartedAt: '2026-09-18T19:30:00.000Z', totalSpentCredits: 37_500, averageDailySpentCredits: 2900, grantedCredits: 0,
    netConsumedCredits: 37_500, transactionCount: 5, adjustments: [],
    daily: [{ date: '2026-10-01', credits: 20_000, transactionCount: 3 }, { date: '2026-10-02', credits: 17_500, transactionCount: 2 }],
    categories: [{ category: 'tts', credits: 37_500, transactionCount: 5, percentage: 100 }] },
});
const row = (id, operation, fields) => ({ id, occurredAt: '2026-10-02T12:00:00.000Z', entryKind: 'usage', category: 'tts', operation,
  provider: 'fixture', model: null, quantity: null, unit: null, credits: 0, discount: null, listCredits: null, ...fields });
const cut = (listCredits, credits) => ({ discount: 'brand_banner', listCredits, credits });
const ITEMS = [
  row('a', 'speech_with_logo', cut(30, 27)),
  row('b', 'clip_picks', { category: 'clip_recommendation', model: 'fixture-model', ...cut(123_456, 111_111) }),
  row('c', 'speech_full_price', { credits: 300 }),
  row('d', 'nothing_saved', cut(7, 7)),
  row('e', 'correction', { entryKind: 'adjustment', category: 'credit_adjustment', adjustmentType: 'correction', credits: 1200 }),
];

const session = (design, minutesAgo, minutes, endReason) => ({ design, startedAt: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
  endedAt: endReason ? new Date(Date.now() - (minutesAgo - minutes) * 60_000).toISOString() : null, endReason });
const SHOWING = { verified: true, since: Date.now() - 125 * 60_000, design: '03', reason: null, live: true,
  sessions: [session('03', 125, 0, null), session('08', 3000, 40, 'source-hidden'), session('10', 6000, 0, 'restart')] };
const STOPPED = { ...SHOWING, verified: false, since: null, design: null, reason: 'stream-offline', live: false };
const NEVER = { verified: false, since: null, design: null, reason: 'no-banner', live: false, sessions: [] };

const clean = (text) => text.replace(/\s+/g, ' ').trim();
const text = async (locator) => clean(await locator.textContent());
async function until(read, expected, label) {
  const end = Date.now() + 7500;
  let last;
  do {
    last = await read();
    if (last === expected) return;
    await new Promise((resolve) => setTimeout(resolve, 50));
  } while (Date.now() < end);
  assert.equal(last, expected, label);
}

await withBrowser(async (browser) => {
  for (const layout of layouts({ widths: [320, 390, 1280] })) {
    let current = 4_190, banner = SHOWING;
    const view = await open(browser, { ...layout, storage: adminSession(), apiHosts: ['api.domdimabot.com', 'localhost', '127.0.0.1'],
      path: `/channels/${ID}/usage`,
      api: ({ method, path, query }) => {
        if (method !== 'GET') return undefined;
        if (path === '/admin-site/users') return { rows: [{ channel: 'pixelpilot', channelID: ID, plan_tier: 'pro' }], pagination: { page: 1, limit: 100, total: 1, totalPages: 1 } };
        if (path === '/admin-site/feed/summary') return { from: '2026-10-01T00:00:00Z', to: '2026-10-02T00:00:00Z', kinds: [], partial: [] };
        if (path === `/admin-site/users/${ID}/ai-usage/summary`) return summary(query.get('from') ? 312 : current);
        if (path === `/admin-site/users/${ID}/ai-usage/transactions`) return { items: structuredClone(ITEMS), nextCursor: null };
        if (path === `/admin-site/users/${ID}/brand-banner`) return banner;
        return {};
      } });
    const { page } = view;
    const saved = page.locator('[data-usage-saved]');
    const savedText = async () => { const [shown] = await saved.allTextContents(); return shown === undefined ? null : clean(shown); };
    const loads = () => view.calls.filter((call) => call.endsWith('/ai-usage/transactions')).length;
    const rowOf = (operation) => page.locator('.usage-transactions > li', { hasText: operation });
    try {
      await page.locator('.usage-transactions > li').first().waitFor({ timeout: 9500 });
      assert.equal(await savedText(), '4,190 saved by the logo discount', `${layout.label}: saved this period`);

      for (const [operation, full, charged] of [['speech_with_logo', '30', '27'], ['clip_picks', '123,456', '111,111']]) {
        const found = rowOf(operation);
        assert.equal(await text(found.locator('.us-prices')), `Full price: ${full} Charged: −${charged}`, `${layout.label}: ${operation} prices`);
        assert.equal(await found.locator('s').evaluate((node) => getComputedStyle(node).textDecorationLine), 'line-through', `${layout.label}: ${operation} struck through`);
        assert.equal(await text(found.locator('[data-usage-discount]')), '10% logo discount', `${layout.label}: ${operation} label`);
      }
      for (const [operation, amount] of [['speech_full_price', '−300'], ['nothing_saved', '−7'], ['correction', '−1,200']]) {
        assert.equal(await rowOf(operation).locator('s, [data-usage-discount]').count(), 0, `${layout.label}: ${operation} has no discount`);
        assert.equal(await text(rowOf(operation).locator('.us-amount')), amount, `${layout.label}: ${operation} amount`);
      }
      const panel = page.locator('[data-logo-banner]'), state = panel.locator('[data-logo-banner-state]'), now = panel.locator('[data-logo-banner-now]');
      await now.waitFor({ timeout: 5000 });
      assert.equal(await text(state), '10% off now', `${layout.label}: the discount applies`);
      assert.match(await text(now), /^Showing "Signal pill" on the live stream since .+\.$/, `${layout.label}: what shows since when`);
      await panel.locator('summary').click();
      const times = (await panel.locator('li.lf-row').allTextContents()).map(clean);
      assert.equal(await panel.locator('a[href="/logo-banners"]').count(), 1, `${layout.label}: link to every channel`);
      assert.equal(times.length, 3); assert.match(times[0], /^Signal pill.* · Showing now ?2 h 5 min$/); assert.match(times[1], /^Mascot on duty.* · OBS switched scene ?40 min$/); assert.match(times[2], /^Circuit flow.* · Our server restarted ?<1 min$/);
      await noOverflow(page, layout.label);
      await axe(page, { label: layout.label });
      await shot(page, `admin-logo-discount-${layout.theme}-${layout.width}`, { fullPage: true });

      // Other dates: the saving is the one of the chosen window, not of the current period.
      await page.getByText('Look at different dates').click();
      await page.getByLabel('From').fill('2026-09-25');
      await page.getByLabel('To', { exact: true }).fill('2026-09-28');
      await page.getByRole('button', { name: 'Show these dates' }).click();
      await until(savedText, '312 saved by the logo discount', `${layout.label}: saved in the chosen dates`);

      for (const nothing of [0, undefined]) {
        current = nothing;
        const before = loads();
        const back = page.getByRole('button', { name: 'Back to current period' });
        await ((await back.count()) ? back : page.getByRole('button', { name: 'Refresh' })).click();
        await until(async () => loads() > before && (await page.locator('.usage-transactions > li').count()) === ITEMS.length, true, `${layout.label}: reloaded`);
        assert.equal(await savedText(), null, `${layout.label}: saved ${nothing} is not shown`);
      }
      for (const [report, said] of [[STOPPED, 'OBS shows the banner, but the channel is offline.'], [NEVER, 'No overlay open in OBS has the banner.']]) {
        banner = report;
        await page.getByRole('button', { name: 'Refresh' }).click();
        await until(async () => ((await now.count()) ? text(now) : null), said, `${layout.label}: ${said}`);
        assert.equal(await text(state), 'No discount now');
        assert.equal(await panel.locator('details').count(), report.sessions.length ? 1 : 0, `${layout.label}: no empty list`);
      }
      assert.deepEqual(view.writes, [], `${layout.label}: no writes`);
      view.assertClean({ label: layout.label });
    } finally {
      await view.close();
    }
  }
});

console.log('admin-logo-discount-browser: savings follow the dates on screen, struck list prices, WCAG 2.2 AA at 320/390/1280 dark+light: OK');
