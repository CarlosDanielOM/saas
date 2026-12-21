// Behavior check: the 10% logo discount on the credit usage page (/<streamer>/usage).
//   - Every plan (free, premium, pro) sees "N credits saved this period" once something was saved, in English and es-MX,
//     and nothing while nothing was saved or an older API does not send `savedCredits`.
//   - Pro itemized rows show the full price struck through, the charged price and "10% logo discount", exact numbers. Rows
//     charged in full, grants and rows whose list price saves nothing are unchanged.
//   - DimaFX speech partly paid with Bits keeps its price breakdown, with the discount as its own line.
//   - WCAG 2.2 AA (browser-kit axe default) and no horizontal overflow at 320, 390 and 1280 px in dark and light.
// All APIs are answered here; nothing reaches production and no write is sent.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/logo-discount-usage-browser.mjs
import assert from 'node:assert/strict';
import { withBrowser, open, siteSession, layouts, reply, noOverflow, axe, shot, CHANNEL_ID } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');

const STREAMER = 'test';
const now = new Date();
const minutesAgo = (minutes) => new Date(now.getTime() - minutes * 60_000).toISOString();
const dayStart = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)).toISOString();
const dayEnd = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1)).toISOString();
const billingPeriod = { source: 'subscription', startsAt: dayStart, endsAt: dayEnd, endExclusive: true, from: dayStart.slice(0, 10),
  to: dayEnd.slice(0, 10), totalDayCount: 30, elapsedDayCount: 10 };
const period = { from: dayStart.slice(0, 10), to: dayEnd.slice(0, 10), timeZone: 'UTC', dayCount: 30 };
const capabilities = (plan) => ({ balance: true, pacing: true, dailySpend: plan !== 'free', categoryBreakdown: plan !== 'free', transactions: plan === 'pro' });
const summary = (plan, savedCredits) => ({ planTier: plan, capabilities: capabilities(plan), billingPeriod, analytics: null,
  pacing: { status: 'within_pace', forecastBasis: 'current_billing_period', quotaUsedPercent: 1, averageDailyCredits: 1200, projectedPeriodCredits: 36_000,
    projectedQuotaUsedPercent: 4, projectedOverageCredits: 0, remainingPeriodDays: 20, dailyCreditsToLastPeriod: 49_000,
    expectedToExhaustWithinPeriod: false, estimatedDaysUntilExhaustion: null, estimatedExhaustionAt: null },
  credits: { used: 12_000, limit: 1_000_000, balance: 988_000, meterId: 'fixture', updatedAt: minutesAgo(1), available: true, status: 'available' },
  ...(savedCredits === undefined ? {} : { savedCredits }) });

const row = (id, minutes, fields) => ({ id, requestId: null, occurredAt: minutesAgo(minutes), entryKind: 'usage', category: 'tts',
  operation: 'Speech', provider: 'fish', model: null, quantity: null, unit: null, resourceType: 'speech', resourceId: null,
  itemized: true, discount: null, listCredits: null, ...fields });
const cut = (listCredits, credits) => ({ discount: 'brand_banner', listCredits, credits });
const ITEMS = [
  row('speech', 5, { operation: 'Speech with logo', model: 'Drama 3', quantity: 200, unit: 'characters', ...cut(30, 27) }),
  // Exact numbers: "1K" and "936" would hide what was saved.
  row('close', 6, { operation: 'Long reply', category: 'ai_chat', ...cut(1040, 936) }),
  row('large', 7, { operation: 'Clip picks', category: 'clip_recommendation', quantity: 240, unit: 'minutes', ...cut(123_456, 111_111) }),
  row('bits', 8, { operation: 'DimaFX with logo', ...cut(100, 90), dimafxCoverage: { fundedBits: 5, grossCredits: 900, coveredCredits: 800 } }),
  row('plain', 9, { operation: 'Full price speech', credits: 300 }),
  row('none', 10, { operation: 'Nothing saved', ...cut(7, 7) }),
  row('grant', 11, { entryKind: 'adjustment', category: 'credit_adjustment', operation: 'Credit pack', provider: 'polar', resourceType: null, credits: -5000 }),
];

const api = (plan, saved, lang = 'en') => ({ method, path }) => {
  if (path === '/auth/session') return { twitch: { id: CHANNEL_ID, login: STREAMER, display_name: 'Test' },
    app: siteSession({ language: lang, plan_tier: plan })['dimasite.session.v1'].appUser };
  if (path === `/dashboard/${CHANNEL_ID}/access` || path === `/auth/access/${CHANNEL_ID}`) return { allowed: true, role: 'owner', planTier: plan };
  if (path === `/users/${CHANNEL_ID}`) return reply(200, { error: false, streamer: { id: CHANNEL_ID, name: STREAMER, actived: true, chat_enabled: true } });
  if (method !== 'GET') return reply(501, { error: true, message: `unexpected ${method} ${path}` });
  if (path === '/billing/ai-usage/summary') return summary(plan, saved);
  if (path === '/billing/ai-usage/transactions') {
    assert.equal(plan, 'pro', 'only Pro asks for itemized rows');
    return { planTier: plan, capabilities: capabilities(plan), period, billingPeriod, category: null, items: structuredClone(ITEMS), nextCursor: null };
  }
  if (path === '/billing/credit-packs') return { planTier: plan, hasActivePaidSubscription: true, rechargeExpiresAt: null, rechargeExpiryDays: null, offers: [] };
  if (path === '/users') return { id: CHANNEL_ID, username: STREAMER };
  return {}; // every other read (layout, navbar) gets empty data, answered here rather than by the kit
};

const visit = (browser, { plan, saved, lang = 'en', ...layout }) => open(browser, { ...layout, lang,
  storage: siteSession({ plan_tier: plan, language: lang }, { login: STREAMER, display_name: 'Test' }),
  api: api(plan, saved, lang), path: `/${STREAMER}/usage` });
const clean = (text) => text.replace(/\s+/g, ' ').trim();
const text = async (locator) => clean(await locator.textContent());
const savings = (page) => page.locator('[data-testid="logo-savings"]');
const balance = (page) => page.locator('.lf-hero__value').waitFor({ timeout: 9500 });

async function rowOf(page, operation) {
  const found = page.locator('.lf-tx__row', { hasText: operation });
  await found.waitFor({ timeout: 9500 });
  return found;
}
async function assertDiscounted(page, operation, full, charged, label) {
  const found = await rowOf(page, operation);
  // What a screen reader reads: which number is the old price and which one was charged.
  assert.equal(await text(found.locator('.lf-tx__prices')), `Full price: ${full} Charged: ${charged}`, `${label}: ${operation} prices`);
  assert.equal(await found.locator('s').evaluate((node) => getComputedStyle(node).textDecorationLine), 'line-through', `${label}: ${operation} full price struck through`);
  assert.equal(await text(found.locator('[data-testid="logo-discount"]')), '10% logo discount', `${label}: ${operation} label`);
  return found;
}

await withBrowser(async (browser) => {
  for (const layout of layouts({ widths: [320, 390, 1280] })) {
    const view = await visit(browser, { ...layout, plan: 'pro', saved: 12_462 });
    const { page } = view;
    try {
      await savings(page).waitFor({ timeout: 9500 });
      assert.equal(await text(savings(page)), '12,462 credits saved this period with the 10% logo discount', `${layout.label}: savings line`);
      await assertDiscounted(page, 'Speech with logo', '30', '27', layout.label);
      await assertDiscounted(page, 'Long reply', '1,040', '936', layout.label);
      await assertDiscounted(page, 'Clip picks', '123,456', '111,111', layout.label);
      const bits = await assertDiscounted(page, 'DimaFX with logo', '100', '90', layout.label);
      const lines = await bits.locator('.lf-tx__receipt-line').evaluateAll((nodes) =>
        nodes.map((node) => [node.querySelector('dt').textContent.trim(), node.querySelector('dd').textContent.trim()]));
      assert.deepEqual(lines, [['Full price', '900 credits'], ['Included with 5 Bits', '−800 credits'],
        ['10% logo discount', '−10 credits'], ['Charged', '90 credits']], `${layout.label}: Bits breakdown`);
      for (const [operation, amount] of [['Full price speech', '300'], ['Nothing saved', '7'], ['Credit pack', '+5K']]) {
        const other = await rowOf(page, operation);
        assert.equal(await other.locator('s, [data-testid="logo-discount"]').count(), 0, `${layout.label}: ${operation} has no discount`);
        assert.equal(await text(other.locator('.lf-tx__amount')), amount, `${layout.label}: ${operation} amount`);
      }
      await noOverflow(page, layout.label);
      await axe(page, { label: layout.label });
      await shot(page, `logo-discount-usage-${layout.theme}-${layout.width}`, { fullPage: true });
      assert.deepEqual(view.writes, [], `${layout.label}: no writes`);
      view.assertClean({ unmocked: true, label: layout.label });
    } finally {
      await view.close();
    }
  }

  // The savings line belongs to every plan; itemized rows stay Pro only.
  for (const [plan, saved, expected] of [
    ['free', 1, '1 credit saved this period with the 10% logo discount'],
    ['premium', 480, '480 credits saved this period with the 10% logo discount'],
    ['free', 0, null],
    ['pro', undefined, null],
  ]) {
    const label = `${plan}, saved ${saved}`;
    const view = await visit(browser, { width: 390, height: 844, theme: 'dark', plan, saved });
    try {
      await balance(view.page);
      if (expected) {
        await savings(view.page).waitFor({ timeout: 9500 });
        assert.equal(await text(savings(view.page)), expected, label);
        assert.equal(await view.page.locator('.lf-tx__row').count(), 0, `${label}: no itemized rows`);
        await noOverflow(view.page, label);
        await axe(view.page, { label });
      } else {
        assert.equal(await savings(view.page).count(), 0, `${label}: no savings line`);
      }
      view.assertClean({ unmocked: true, label });
    } finally {
      await view.close();
    }
  }

  for (const layout of [{ width: 320, height: 700, theme: 'dark' }, { width: 1280, height: 900, theme: 'light' }]) {
    const label = `es ${layout.width}`;
    const view = await visit(browser, { ...layout, lang: 'es', plan: 'pro', saved: 1234 });
    try {
      await savings(view.page).waitFor({ timeout: 9500 });
      assert.equal(await text(savings(view.page)), '1,234 créditos ahorrados en este periodo con el 10% de descuento por el logo', `${label}: savings line`);
      const speech = await rowOf(view.page, 'Long reply');
      assert.equal(await text(speech.locator('.lf-tx__prices')), 'Precio completo: 1,040 Cobrado: 936', `${label}: prices`);
      assert.equal(await text(speech.locator('[data-testid="logo-discount"]')), '10% de descuento por el logo', `${label}: label`);
      await noOverflow(view.page, label);
      await axe(view.page, { label });
      await shot(view.page, `logo-discount-usage-es-${layout.theme}-${layout.width}`, { fullPage: true });
      assert.deepEqual(view.writes, [], `${label}: no writes`);
      view.assertClean({ unmocked: true, label });
    } finally {
      await view.close();
    }
  }
});

console.log('logo-discount-usage-browser: savings on every plan, struck list prices, Bits breakdown, es-MX, WCAG 2.2 AA at 320/390/1280 dark+light: OK');
