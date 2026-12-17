// Behavior check: DimaFX speech partly paid by a viewer's Bits on the Pro itemized usage page (/<streamer>/usage).
//   - A row with `dimafxCoverage` keeps its net charge as the amount and adds a receipt: full price, the share included
//     with the viewer's Bits (1 Bit singular), and the charged (net) credits, exact numbers, in English and es-MX.
//   - Every other row is unchanged: plain speech, an LLM row, a credit adjustment, and a row whose coverage is invalid
//     (nothing covered) show no receipt.
//   - WCAG 2.2 AA (browser-kit axe default) and no horizontal overflow at 320 and 1280 px in dark and light.
// All APIs are answered here; nothing reaches production and no write is sent.
// verify: scripts/saas-ops verify site-<run> --check ops/checks/dimafx-usage-browser.mjs
import assert from 'node:assert/strict';
import { withBrowser, open, siteSession, layouts, reply, noOverflow, axe, shot, CHANNEL_ID } from './lib/browser-kit.mjs';

assert.equal(process.env.SAAS_TARGET || 'site', 'site', 'this check runs against the site target');

const STREAMER = 'test';
const now = new Date();
const minutesAgo = (minutes) => new Date(now.getTime() - minutes * 60_000).toISOString();
const dayStart = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)).toISOString();
const dayEnd = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1)).toISOString();

const capabilities = { balance: true, pacing: true, dailySpend: true, categoryBreakdown: true, transactions: true };
const billingPeriod = { source: 'subscription', startsAt: dayStart, endsAt: dayEnd, endExclusive: true, from: dayStart.slice(0, 10),
  to: dayEnd.slice(0, 10), totalDayCount: 30, elapsedDayCount: 10 };
const period = { from: dayStart.slice(0, 10), to: dayEnd.slice(0, 10), timeZone: 'UTC', dayCount: 30 };
const SUMMARY = { planTier: 'pro', capabilities, billingPeriod, pacing: null, analytics: null,
  credits: { used: 12_000, limit: 1_000_000, balance: 988_000, meterId: 'fixture', updatedAt: minutesAgo(1), available: true, status: 'available' } };

const row = (id, minutes, fields) => ({ id, requestId: null, occurredAt: minutesAgo(minutes), entryKind: 'usage', category: 'tts',
  operation: 'Speech', provider: 'fish', model: null, quantity: null, unit: null, resourceType: 'speech', resourceId: null,
  itemized: true, ...fields });
const ITEMS = [
  row('covered', 5, { operation: 'DimaFX speech', model: 'Drama 3', quantity: 200, unit: 'characters', credits: 0,
    dimafxCoverage: { fundedBits: 5, grossCredits: 300, coveredCredits: 300 } }),
  row('one-bit', 6, { operation: 'DimaFX one bit', credits: 40, dimafxCoverage: { fundedBits: 1, grossCredits: 200, coveredCredits: 160 } }),
  row('plain', 10, { operation: 'Plain speech', credits: 300 }),
  row('invalid', 12, { operation: 'Odd coverage', credits: 90, dimafxCoverage: { fundedBits: 5, grossCredits: 90, coveredCredits: 0 } }),
  row('llm', 20, { category: 'ai_chat', operation: 'AI reply', provider: 'openrouter', model: 'luna', resourceType: 'llm_generation', credits: 50 }),
  row('grant', 30, { entryKind: 'adjustment', category: 'credit_adjustment', operation: 'Credit pack', provider: 'polar', resourceType: null, credits: -5000 }),
];

const api = (lang = 'en') => ({ method, path }) => {
  if (path === '/auth/session') return { twitch:{ id:CHANNEL_ID, login:STREAMER, display_name:'Test' },
    app:siteSession({language:lang,plan_tier:'pro'})['dimasite.session.v1'].appUser };
  if (path === `/dashboard/${CHANNEL_ID}/access` || path === `/auth/access/${CHANNEL_ID}`) return {allowed:true, role:'owner',planTier:'pro'};
  if (path === `/users/${CHANNEL_ID}`) return reply(200,{error:false,streamer:{id:CHANNEL_ID,name:STREAMER,actived:true,chat_enabled:true}});
  if (method !== 'GET') return reply(501, { error: true, message: `unexpected ${method} ${path}` });
  if (path === '/billing/ai-usage/summary') return structuredClone(SUMMARY);
  if (path === '/billing/ai-usage/transactions') {
    return { planTier: 'pro', capabilities, period, billingPeriod, category: null, items: structuredClone(ITEMS), nextCursor: null };
  }
  if (path === '/billing/credit-packs') return { planTier: 'pro', hasActivePaidSubscription: true, rechargeExpiresAt: null, rechargeExpiryDays: null, offers: [] };
  if (path === '/users') return { id: CHANNEL_ID, username: STREAMER };
  return {}; // every other read (layout, navbar) gets empty data, answered here rather than by the kit
};

const storage = siteSession({ plan_tier: 'pro' }, { login: STREAMER, display_name: 'Test' });
const text = (locator) => locator.evaluate((node) => node.innerText.replace(/\s+/g, ' ').trim());

async function receiptOf(page, operation) {
  const rowLocator = page.locator('.lf-tx__row', { hasText: operation });
  await rowLocator.waitFor({ timeout: 9500 });
  return { row: rowLocator, receipt: rowLocator.locator('[data-testid="dimafx-coverage"]') };
}

async function assertEnglish(page, label) {
  const covered = await receiptOf(page, 'DimaFX speech');
  assert.equal(await text(covered.row.locator('.lf-tx__amount')), '0', `${label}: amount stays the net charge`);
  assert.equal(await covered.receipt.count(), 1, `${label}: covered row has a receipt`);
  assert.equal(await covered.receipt.getAttribute('aria-label'), 'Price breakdown', `${label}: receipt group name`);
  const lines = await covered.receipt.locator('.lf-tx__receipt-line').evaluateAll((nodes) =>
    nodes.map((node) => [node.querySelector('dt').textContent.trim(), node.querySelector('dd').textContent.trim()]));
  assert.deepEqual(lines, [['Full price', '300 credits'], ['Included with 5 Bits', '−300 credits'], ['Charged', '0 credits']],
    `${label}: receipt lines`);
  const oneBit = await receiptOf(page, 'DimaFX one bit');
  assert.match(await text(oneBit.receipt), /Included with 1 Bit −160 credits/, `${label}: 1 Bit is singular`);
  for (const operation of ['Plain speech', 'Odd coverage', 'AI reply', 'Credit pack']) {
    const other = await receiptOf(page, operation);
    assert.equal(await other.receipt.count(), 0, `${label}: ${operation} has no receipt`);
  }
  assert.equal(await text((await receiptOf(page, 'Plain speech')).row.locator('.lf-tx__amount')), '300', `${label}: plain row unchanged`);
  assert.equal(await text((await receiptOf(page, 'Credit pack')).row.locator('.lf-tx__amount')), '+5K', `${label}: adjustment unchanged`);
  assert.equal(await page.locator('[data-testid="dimafx-coverage"]').count(), 2, `${label}: only covered rows get receipts`);
}

await withBrowser(async (browser) => {
  for (const layout of layouts({ widths: [320, 1280] })) {
    const view = await open(browser, { ...layout, storage, api: api(), path: `/${STREAMER}/usage` });
    try {
      await assertEnglish(view.page, layout.label);
      await noOverflow(view.page, layout.label);
      await axe(view.page, { label: layout.label });
      await shot(view.page, `dimafx-usage-${layout.theme}-${layout.width}`, { fullPage: true });
      assert.deepEqual(view.writes, [], `${layout.label}: no writes`);
      view.assertClean({ unmocked: true, label: layout.label });
    } finally {
      await view.close();
    }
  }

  const view = await open(browser, { width: 390, height: 844, theme: 'dark', lang: 'es',
    storage: siteSession({ plan_tier: 'pro', language: 'es' }, { login: STREAMER, display_name: 'Test' }), api: api('es'), path: `/${STREAMER}/usage` });
  try {
    const covered = await receiptOf(view.page, 'DimaFX speech');
    assert.equal(await covered.receipt.getAttribute('aria-label'), 'Desglose del precio', 'es: receipt group name');
    const lines = await covered.receipt.locator('dt').allTextContents();
    assert.deepEqual(lines.map((line) => line.trim()), ['Precio completo', 'Incluido con 5 Bits', 'Cobrado'], 'es: receipt labels');
    assert.match(await text(covered.receipt), /Precio completo 300 créditos .*−300 créditos Cobrado 0 créditos/, 'es: receipt numbers');
    assert.match(await text((await receiptOf(view.page, 'DimaFX one bit')).receipt), /Incluido con 1 Bit/, 'es: singular Bit');
    await axe(view.page, { label: 'es 390px' });
    await noOverflow(view.page, 'es 390px');
    assert.deepEqual(view.writes, [], 'es: no writes');
    view.assertClean({ unmocked: true, label: 'es' });
  } finally {
    await view.close();
  }
});

console.log('dimafx-usage-browser: receipt breakdown, unchanged rows, es-MX, WCAG 2.2 AA at 320/1280 dark+light: OK');
