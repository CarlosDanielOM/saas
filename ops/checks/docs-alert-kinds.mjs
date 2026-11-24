// Overlay Studio watch streak and mod anniversary documentation, in English and es-MX.
// scripts/saas-ops verify docs-<run> --check ops/checks/docs-alert-kinds.mjs
import assert from 'node:assert/strict';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || '/tmp/saas-cooldown-browser/node_modules/playwright/index.mjs');
const base = process.env.SAAS_PREVIEW_URL; assert.ok(base, 'SAAS_PREVIEW_URL');
const pages = {
  '': { heading: 'Watch streaks and mod anniversaries', must: ['Watch streaks', 'Mod anniversaries', '$(twitch.streak)', '$(twitch.modiversary)', 'Receive these events', 'Shared Chat', 'Refresh this browser source in OBS first', 'Watch streak variants', 'Mod anniversary variants', 'At least', 'Exactly', 'Between', 'Raid viewers', 'Streams in a row', 'Months as a moderator', 'From', 'To', 'Sample amount', 'orange flame', 'green sword', 'Custom widgets'] },
  'es/': { heading: 'Rachas y aniversarios de mod', must: ['Rachas', 'Aniversarios de mod', '$(twitch.streak)', '$(twitch.modiversary)', 'Recibir estos eventos', 'Shared Chat', 'Variantes de racha', 'Variantes de aniversario de mod', 'Al menos', 'Exactamente', 'Entre', 'Espectadores del raid', 'Streams seguidos', 'Meses como moderador', 'Desde', 'Hasta', 'Cantidad de ejemplo', 'llama naranja', 'espada verde', 'widgets personalizados'] }
};
const browser = await chromium.launch({ args: ['--no-sandbox'] });
const errors = [];
try {
  for (const [prefix, { heading, must }] of Object.entries(pages)) for (const width of [320, 1280]) {
    const context = await browser.newContext({ viewport: { width, height: width < 640 ? 844 : 900 }, reducedMotion: 'reduce' });
    const page = await context.newPage(); page.on('pageerror', e => errors.push(e.message));
    await page.route('**/docs-assistant/**', route => route.abort());
    const response = await page.goto(`${base}/${prefix}overlay-studio/`);
    assert.equal(response.status(), 200, prefix + ' overlay-studio page');
    await page.getByRole('heading', { name: heading, exact: true }).waitFor();
    const text = (await page.locator('main').innerText()).replace(/[\u2018\u2019]/g, "'");
    for (const words of must) assert.ok(text.includes(words), `${prefix || 'en/'} missing: ${words}`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, `${prefix} no sideways scroll at ${width}`);
    await context.close();
  }
  assert.deepEqual(errors, []);
  console.log('docs alert kinds check passed');
} finally { await browser.close(); }
