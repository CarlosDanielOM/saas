import assert from 'node:assert/strict';
import { chromium } from './lib/browser-kit.mjs';
const base = process.env.SAAS_PREVIEW_URL; assert(base);
const origin = 'https://domdimabot.com', capability = 'p'.repeat(43), overlay = 'q'.repeat(48);
const browser = await chromium.launch({ args: ['--no-sandbox'] });
const errors = [];
async function open(path, { referrer, owner = false, tokenMode = 'readable' } = {}) {
  const context = await browser.newContext();
  const network = [];
  await context.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }));
  const user = { id: '991505', login: 'pet_owner', display_name: 'Pet Owner' };
  const app = { name: 'Pet Owner', email: 'fixture@example.invalid', language: 'en', plan_tier: 'premium', actived: true, chat_enabled: true,
    twitch_user_id: user.id, has_permissions: true, up_to_date_permissions: true, administrating: [] };
  if (owner) await context.addInitScript(({ user, app }) => localStorage.setItem('dimasite.session.v1', JSON.stringify({
    version: 2, token: 'fixture-only', createdAt: new Date().toISOString(), expiresAt: new Date(Date.now() + 3600000).toISOString(), twitchUser: user, appUser: app, permissions: {}
  })), { user, app });
  await context.routeWebSocket('**/*', ws => ws.close());
  await context.route('**/*', async route => {
    const request = route.request(), url = new URL(request.url());
    if (url.origin === origin) {
      const asset = /\.(?:js|css|svg|png|jpg|webp|woff2?|ico|json|map)$/.test(url.pathname);
      const response = await route.fetch({ url: base + (asset ? url.pathname + url.search : '/index.csr.html') });
      return route.fulfill({ response });
    }
    network.push(url.origin + url.pathname);
    if (url.origin !== 'https://api.domdimabot.com') {
      if ([capability, overlay].some(secret => [request.url(), request.postData(), request.headers().referer].join(' ').includes(secret))) {
        errors.push('private source capability exposed to outside host');
      }
    }
    if (url.origin === 'https://api.domdimabot.com') {
      let data = {};
      if (url.pathname === '/auth/session') data = { twitch: user, app };
      else if (url.pathname.endsWith('/access')) data = { allowed: true, role: 'owner', planTier: 'premium' };
      else if (url.pathname.startsWith('/auth/access/')) data = { allowed: true };
      else if (url.pathname.endsWith('/runtime')) data = { v: 1, generation: 1, active: null, sessions: [] };
      else if (url.pathname.endsWith('/overlay-token')) data = { token: tokenMode === 'readable' ? capability : null, exists: true, version: 'a'.repeat(64) };
      else if (url.pathname === `/pets/${user.id}/settings`) data = { schemaVersion: 2, revision: 0, updatedAt: null,
        settings: { enabled: false, name: 'Dima', appearance: { kind: 'png', idleAssetId: null, talkingAssetId: null },
          playback: { target: 'browser', desktopSessionId: null, vtsSessionId: null }, tts: { enabled: true, provider: 'kokoro', language: 'es', voice: 'em_alex' },
          personality: { source: 'custom', profileId: '', prompt: 'Friendly companion.' }, rules: [],
          behavior: { respondToChat: true, respondToEvents: true, cooldownSeconds: 15, maxReplyLength: 280 } }, profiles: [],
        voices: [{ provider: 'kokoro', id: 'em_alex', name: 'Alex', language: 'es', gender: 'male', featured: true }, { provider: 'kokoro', id: 'ef_dora', name: 'Dora', language: 'es', gender: 'female', featured: true }], runtime: { enabled: false, issues: [], playbackAvailable: true } };
      return route.fulfill({ json: { error: false, data } });
    }
    // Everything else, including analytics script/config/ingestion hosts, is
    // blocked. These fixture requests never leave the Playwright interceptor.
    return route.abort();
  });
  const page = await context.newPage(); page.setDefaultTimeout(12000);
  page.on('pageerror', error => errors.push(error.message));
  await page.goto(origin + path, referrer ? { referer: referrer } : {});
  await page.locator('app-root > router-outlet + *').waitFor({ state: 'attached' });
  await page.waitForTimeout(300);
  return { context, page, network };
}

function assertPrivate(network) {
  assert.deepEqual(network.filter(url => /posthog|tadd\.domdimabot|\/growth\//.test(url)), []);
}
try {
  for (const path of [`/pet/${capability}`, `/%70et/${capability}`, `/overlays/${overlay}`, `/overlays/roulette/fixture#${capability}`]) {
    const { context, page, network } = await open(path);
    assertPrivate(network);
    assert.equal(await page.evaluate(() => localStorage.getItem('dimasite.growth.visitor.v1')), null);
    await context.close();
  }
  for (const tokenMode of ['readable','hashOnly']) {
    const { context, page, network } = await open('/pet_owner/modules/pet', {owner:true, tokenMode});
    const readable = tokenMode === 'readable';
    const input = page.getByRole('textbox',{name: readable ? 'Private pet browser-source URL' : 'Existing OBS pet URL',exact:true});
    await input.waitFor();
    if (!readable) await input.fill(origin+'/pet/'+capability);
    await page.getByRole('button',{name:readable ? 'Copy URL' : 'Recover existing URL',exact:true}).waitFor();
    assertPrivate(network);
    await context.close();
  }
  assert.deepEqual(errors, []);
  console.log('Verified private sources, pet URL and recovery controls send no analytics');
} finally { await browser.close(); }
