// Profile settings on the isolated dimasite preview or candidate. No real account calls.
import assert from 'node:assert/strict';
import { withBrowser, open, siteSession, reply, previewUrl, noOverflow, axe, layouts } from './lib/browser-kit.mjs';

await withBrowser(async browser => {
  // Test the production landing bundle under a fictional origin. All page and
  // asset bodies come from the loopback candidate. OAuth and SDK traffic stop here.
  if (process.env.SAAS_TARGET === 'site') for (const path of ['/', '/es/']) {
    const calls = [];
    let closing = false;
    const context = await browser.newContext({serviceWorkers:'block',locale:path==='/'?'en-US':'es-MX'});
    try {
      await context.addInitScript(() => Object.defineProperty(navigator,'webdriver',{get:()=>false}));
      await context.route('**/*',async route=>{
        const req=route.request(), url=new URL(req.url());
        if (url.origin === 'https://growth.test') {
          try {
            const response=await context.request.get(previewUrl()+url.pathname+url.search,{maxRedirects:0});
            if (!closing) await route.fulfill({response});
          } catch (error) {
            if (!closing) throw error;
          }
          return;
        }
        if (url.hostname==='api.domdimabot.com' && url.pathname==='/growth/acquisition') {
          const headers={'access-control-allow-origin':'*','access-control-allow-methods':'POST','access-control-allow-headers':'content-type'};
          if (req.method()==='POST') {
            assert.ok(!req.headers().authorization && !req.headers().referer && !req.headers().cookie);
            calls.push(req.postDataJSON());
          }
          return route.fulfill({status:204,headers});
        }
        return route.abort();
      });
      const page=await context.newPage();
      const landed=()=>page.goto('https://growth.test'+path+'?utm_source=twitch&ignore=private',{waitUntil:'domcontentloaded'});
      await landed();
      const first=page.locator('[data-lf=login]:visible').first();
      await first.waitFor();
      await first.click();
      for(let i=0;i<60 && calls.length<2;i++) await new Promise(resolve=>setTimeout(resolve,50));
      assert.equal(calls.length,2);
      const visitor=calls[0].visitor;
      assert.match(visitor,/^[0-9a-f]{32}$/);
      assert.deepEqual(calls,[{event:'visit',source:'twitch',visitor},{event:'registration_started',visitor}]);
      console.log('Verified prerendered landing and sign-in start',path);
    } finally { closing = true; await context.close(); }
  }
  for (const layout of layouts({ widths: [320, 1280] })) {
    const lang = layout.width === 320 ? 'es' : 'en';
    const storage = siteSession({ language: lang });
    const { twitchUser: twitch, appUser: app } = storage['dimasite.session.v1'];
    let choices = {version: 0, product_analytics: true, wrapped: true, personalization: false,
      same_product_offers: false, cross_product_offers: false};
    let conflict = false, fail = true;
    const writes = [];
    const view = await open(browser, { ...layout, lang, storage, path: '/test/profile',
      api: ({ path, method, request, body }) => {
        if (path === '/auth/session') return { twitch, app };
        if (path.includes('/access')) return {allowed: true, role: 'owner', planTier: 'premium'};
        if (path === '/growth/replay/preference' && method === 'GET') return reply(200,{enabled:false,version:0});
        if (path !== '/growth/preferences') return undefined;
        assert.equal(request.headers().authorization, 'Bearer fixture-only');
        if (method === 'PUT') {
          if (fail) { fail=false; return reply(503, {error:true}); }
          writes.push(body);
          if (conflict) return reply(409, {error:true});
          choices = {...body, version: choices.version+1};
        }
        return reply(200, choices);
      } });
    try {
      const {page} = view;
      page.setDefaultTimeout(12000);
      const card = page.locator('#data-preferences');
      const toggle = key => card.locator('[data-growth-choice="'+key+'"]');
      const save = card.locator('[data-growth-save]');
      await save.waitFor();
      assert.equal(await card.locator('[data-growth-choice]').count(), 5);
      assert.equal(await card.locator('[data-replay-choice]').count(),1);
      assert.equal(await card.getByRole('switch').count(), 6);
      assert.ok(await save.isDisabled());
      const offers = toggle('same_product_offers');
      await offers.press('Space');
      assert.ok(await offers.isChecked());
      await card.locator("[data-growth-save]:enabled").waitFor();
      await save.press('Enter');
      await card.locator('[role=alert]').first().waitFor();
      assert.ok(await save.evaluate(el=>document.activeElement===el), 'keyboard focus on retry');
      await save.press('Enter');
      await card.locator('[role=status] .lf-note--ok').waitFor();
      assert.equal(writes.length, 1);
      assert.deepEqual(writes[0], {...choices, version:0, same_product_offers:true});
      await toggle('product_analytics').press('Space');
      await card.locator("[data-growth-choice=wrapped]:disabled").waitFor();
      for (const key of ['wrapped','personalization','same_product_offers','cross_product_offers']) {
        assert.ok(await toggle(key).isDisabled());
        assert.equal(await toggle(key).isChecked(), false);
      }
      await noOverflow(page, layout.label);
      await axe(page, {include:['#data-preferences'],label:layout.label});
      if (process.env.GROWTH_SCREENSHOTS) await card.screenshot({path:process.env.GROWTH_SCREENSHOTS+'/'+layout.theme+layout.width+'.png'});
      await save.click();
      await card.locator('[role=status] .lf-note--ok').waitFor();
      await page.waitForFunction(() => localStorage.getItem('dimasite.growth.optout.v1')==='1');
      await card.locator('[data-replay-choice]:disabled').waitFor();
      assert.equal(writes[1].version, 1);
      assert.equal(writes[1].product_analytics, false);
      conflict = true;
      await toggle('product_analytics').press('Space');
      await save.click();
      await card.locator('[role=alert]').first().waitFor();
      await page.waitForFunction(() => document.querySelector('[data-growth-choice=product_analytics]')?.checked===false);
      assert.equal(writes.length, 3);
      assert.equal(choices.version, 2);
      // A replacement session in another tab must not expose settings on this delegated channel.
      await page.evaluate(() => {
        const key = 'dimasite.session.v1';
        const session = JSON.parse(localStorage.getItem(key));
        session.twitchUser = {...session.twitchUser, id:'999992', login:'other'};
        session.appUser = {...session.appUser, twitch_user_id:'999992'};
        localStorage.setItem(key,JSON.stringify(session));
        window.dispatchEvent(new StorageEvent('storage',{key}));
      });
      await card.waitFor({state:'hidden'});
      view.assertClean();
      console.log('Verified owner preferences, opt-out, stale update recovery, layout and axe',layout.label,lang);
    } finally { await view.close(); }
  }
});
