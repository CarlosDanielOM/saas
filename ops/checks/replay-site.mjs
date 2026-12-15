// Disposable signed-in profile and controls. No real services or accounts.
import assert from 'node:assert/strict';
import {mkdtempSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {withBrowser,open,layouts,previewUrl,siteSession,reply,shot,noOverflow,axe} from './lib/browser-kit.mjs';
import { setTimeout as wait } from 'node:timers/promises';

if(!process.env.SAAS_SCREENSHOTS){
  process.env.SAAS_SCREENSHOTS=mkdtempSync(join(tmpdir(),'saas-site-replay-'));
  console.log('Replay fixture screenshots',process.env.SAAS_SCREENSHOTS);
}
const prefs={version:0,product_analytics:true,wrapped:true,personalization:false,same_product_offers:false,cross_product_offers:false};
const orderedKeys=(v,s)=>assert.deepEqual(Object.keys(v).sort(),s.split(' ').sort());
function validate(batches){
  assert.ok(batches.length);
  const frames=batches.flatMap(b=>b.frames);
  for(const batch of batches){
    orderedKeys(batch,'version session frames');
    assert.match(batch.session,/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
    assert.ok(batch.version>0&&batch.frames.length>0&&batch.frames.length<=12);
    assert.ok(JSON.stringify(batch).length<=49152);
    assert.doesNotMatch(JSON.stringify(batch),/fixture-only|do-not-record|@example|999991|https?:|aria-|\?token=|password|\.com/i);
  }
  for(const f of frames){
    orderedKeys(f,'seq ms kind page width height x y scroll boxes');
    assert.ok(['commands','modules'].includes(f.page));
    assert.match(f.kind,/^(open|move|click|change|submit|scroll|invalid|error)$/);
    assert.ok(f.boxes.length<=32);
    for(const box of f.boxes){
      orderedKeys(box,'role x y w h');
      assert.match(box.role,/^(nav|heading|panel|button|link|toggle|tab|field|select|dialog|save|add|edit|delete|cancel|back|help|search|filter|play|menu|next)$/);
      assert.ok(box.w>0 && box.h>0 && box.x>=0 && box.y>=0 && box.x+box.w<=1000 && box.y+box.h<=1000);
    }
  }
  assert.ok(frames.some(f=>f.boxes.length&&f.kind==='click'),'expected an actual press and masked controls');
}
await withBrowser(async browser=>{
  for(const layout of layouts({widths:[320,390,1280]})){
    const lang=layout.width===320?'es':'en';
    const storage=siteSession({language:lang,up_to_date_permissions:layout.width!==320});
    const {appUser:app,twitchUser:twitch}=storage['dimasite.session.v1'];
    const uploads=[],choices=[],auth=[];
    let choice={version:0,enabled:false},failStop=layout.width===320,failEnable=layout.width===1280;
    const view=await open(browser,{...layout,lang,storage,api:async ({path,method,request,body})=>{
      if(path==='/auth/session')return {app,twitch};
      if(path==='/users')return {id:twitch.id,username:twitch.login,display_name:twitch.display_name};
      if(path.includes('/access'))return {allowed:true,role:'owner',planTier:'premium'};
      if(path.startsWith('/timers/'))return [];
      if(path.startsWith('/commands/'))return {commands:[]};
      if(path.includes('/live-status'))return {isLive:false,currentViewers:0};
      if(path==='/growth/preferences')return reply(200,prefs);
      if(path.startsWith('/growth/replay'))auth.push(request.headers());
      if(path==='/growth/replay/preference'){
        if(method==='PUT'){
          await wait(100);
          if(failEnable&&body.enabled){failEnable=false;return reply(503,{error:true});}
          choices.push(body);
          if(!body.enabled&&failStop){failStop=false;return reply(503,{error:true});}
          if(choice.version!==body.version)return reply(409,{error:true});
          choice={version:choice.version+1,enabled:body.enabled};
        }
        return reply(200,choice);
      }
      if(path==='/growth/replay'&&method==='POST'){
        uploads.push(body);
        return reply(204);
      }
      if(method==='GET')return {};
    }});
    const {page,context}=view;
    // The production recorder requires HTTPS on a non-loopback origin. Serve
    // the local build there in this context only, without contacting DNS.
    const prod=process.env.SAAS_TARGET==='site';
    const base=previewUrl();
    const goto=p=>prod?page.goto('https://replay.test'+p):view.goto(p);
    if(prod)await context.route('https://replay.test/**',async route=>{
      const url=new URL(route.request().url());
      try{
        const response=await context.request.get(base+url.pathname+url.search,{maxRedirects:0});
        if(response.status()>=300&&response.status()<400)return route.abort();
        await route.fulfill({response});
      }catch{await route.abort().catch(()=>{});}
    });
    await context.addInitScript(()=>Object.defineProperty(navigator,'webdriver',{get:()=>false}));
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(9000);
    const el=s=>page.locator(s).first();
    const see=s=>el(s).waitFor({state:'visible'});
    async function inspect(name){
      await noOverflow(page,layout.label);
      await shot(page,'site-replay-'+name+'-'+layout.theme+'-'+layout.width,{fullPage:false});
      await axe(page,{label:layout.label+' '+name});
    }
    const switchSel='[data-replay-choice]';
    const indicator='[data-replay-indicator]';
    async function commands(){
      await goto('/test/commands?ignored=do-not-record#private');
      await see('.lf-search');
    }
    try{
      if(layout.width===390){
        await commands();
        await el('.lf-filter-tab').click();
        await wait(4400);
        assert.equal(uploads.length,0);
      }
      await goto('/test/profile');
      await see(switchSel);
      await el(switchSel).scrollIntoViewIfNeeded();
      await inspect('off');
      assert.equal(choices.length,0);
      await see(switchSel+':enabled');
      if(layout.width===390){
        // A second tab announces a preference change while Profile is open.
        const loaded=page.waitForResponse(r=>r.url().endsWith('/growth/replay/preference')&&r.request().method()==='GET');
        await page.evaluate(()=>{
          const tab=new BroadcastChannel('dimasite.replay.v1');
          tab.postMessage({type:'changed'});
          tab.close();
        });
        await loaded;
        await see(switchSel+':enabled');
      }
      await el(switchSel).focus();
      if(failEnable){
        await page.keyboard.press('Space');
        await see('[data-replay-section] [role=alert]');
        assert.ok(await el(switchSel).evaluate(el=>el===document.activeElement&&!el.checked));
      }
      await Promise.all([
        page.waitForResponse(r=>r.url().endsWith('/growth/replay/preference')&&r.request().method()==='PUT'),
        page.keyboard.press('Space')
      ]);
      await see(switchSel+':checked');
      assert.ok(await el(switchSel).evaluate(el=>el===document.activeElement));
      assert.deepEqual(choices,[{enabled:true,version:0}]);
      assert.equal(uploads.length,0);
      await commands();
      if(!prod){
        await see('.lf-search');
        assert.equal(await page.locator(indicator).count(),0);
        assert.equal(uploads.length,0);
        view.assertClean({label:layout.label});
        console.log('PASS',layout.label,lang,'profile consent and dormant on preview host');
        continue;
      }
      await see(indicator);
      await inspect('recording');
      if(layout.width===320)assert.ok(await el('.auth-navbar__cta-btn').evaluate(b=>b.scrollWidth<=b.clientWidth+1),'permission label must fit');
      await el(indicator).press('Enter');
      await see('[data-replay-popover]');
      await inspect('popover');
      await page.keyboard.press('Escape');
      await el('[data-replay-popover]').waitFor({state:'hidden'});
      await el('input.lf-search').fill('do-not-record');
      await el('input.lf-search').fill('');
      for(let n=0;n<3;n++)await el('.lf-filter-tab').click();
      await el('[data-assistant-anchor="commands.create"]').click();
      await see('[role=dialog]');
      await page.keyboard.press('Escape');
      for(let i=0;i<80&&!uploads.some(b=>b.frames.some(f=>f.kind==='click'));i++)await wait(100);
      if(layout.width===1280){
        const session=uploads[0]?.session;
        await el('a[href="/test/modules"]:visible').click();
        await page.waitForURL(/\/test\/modules$/);
        for(let i=0;i<80&&!uploads.some(b=>b.frames.some(f=>f.page==='modules'));i++)await wait(100);
        assert.ok(uploads.some(b=>b.session===session&&b.frames.some(f=>f.page==='modules')),'safe navigation spans one session');
      }
      validate(uploads);
      const before=uploads.length;
      await el(indicator).click();
      if(layout.width===320){
        await el('[data-replay-stop]').click();
        await see('[data-replay-stop-error]');
        await el('[data-replay-stop]').click();
        await el(indicator).waitFor({state:'hidden'});
      }else{
        await el('[data-replay-settings]').click();
        await see(switchSel+':checked');
        assert.equal(await page.locator(indicator).count(),0);
        await el(switchSel).press('Space');
      }
      for(let i=0;i<30&&choice.enabled;i++)await wait(100);
      assert.deepEqual(choices.at(-1),{enabled:false,version:1});
      assert.equal(uploads.length,before);
      if(layout.width===390){
        choice={enabled:true,version:3};
        await context.addInitScript(()=>Object.defineProperty(navigator,'globalPrivacyControl',{get:()=>true}));
        await commands();
        await el('.lf-filter-tab').click();
        await wait(4300);
        assert.equal(await page.locator(indicator).count(),0);
        assert.equal(uploads.length,before);
      }
      assert.ok(auth.every(h=>h.authorization==='Bearer fixture-only'&&!h.referer&&!h.cookie));
      assert.ok(view.writes.every(w=>w.path.startsWith('/growth/replay')));
      view.assertClean({label:layout.label});
      console.log('PASS',layout.label,lang,'off by default, explicit consent, masked interaction, revoke, axe');
    }catch(error){
      console.error(page.url(),view.errors,view.calls.slice(-10),choices);
      await shot(page,'site-replay-failure',{fullPage:false});
      throw error;
    }finally{await view.close();}
  }
});
