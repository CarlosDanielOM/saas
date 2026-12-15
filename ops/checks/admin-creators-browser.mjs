// Named, fictional creators. Never connect to the live API.
import assert from 'node:assert/strict';
import {withBrowser,open,noOverflow,layouts,axe,reply,shot,adminSession} from './lib/browser-kit.mjs';
import {engagement} from './lib/admin-engagement-data.mjs';
import {reportData} from './lib/admin-growth-data.mjs';

function creators(days) {
  const end=Date.UTC(2027,3,14,17);
  const at=d=>new Date(end-d*86400000).toISOString();
  const rows=Array.from({length:53},(_,i)=>{
    const channelID=String(7000+i),name=i?'caster_'+i:'rainydays';
    const used=i===0||i>4;
    const accounts=[{name,channelID,platform:'twitch'}];
    if(!i) accounts.push({platform:'kick',channelID:'226',name:'cloudysky'});
    return {name,channelID,platform:'twitch',accounts,plan:i?'free':'pro',active:used||i===1,
      enabled_only:i===1,previous:i===0||i===2,last_active_at:i===2?at(days+2):i===3||i===4?null:at(i/100),
      streams:i===2?0:i===0?4:1,used:used?i===0?4:1:0,quiet_enabled:+(i===1),disabled:+(i===3),unknown:+(i===4),
      seconds:used?3600:0,longest_streak:used?1:0,uses:used?i===0?201:1:0,
      modules:!used?{}:i===0?{tts:200,commands:1}:{commands:1},live_modules:!used?{}:i===0?{tts:200}:{commands:1},
      credits:i?0:100000,cost_usd:i?null:0.125,missing_costs:i?0:1};
  });
  return {window:{days,from:at(days),to:at(0)},unresolved:1,truncated:false,creators:rows};
}

await withBrowser(async browser=>{
  for(const layout of layouts({widths:[320,390,1280]})){
    let status=200;
    const requests=[];
    const view=await open(browser,{...layout,storage:adminSession(),
      apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],api:({path,method,query,request})=>{
        if(method!=='GET')return;
        if(path==='/admin-site/growth/creators'){
          requests.push([request.headers().authorization,query.toString()]);
          return status===200?creators(Number(query.get('days'))):reply(status,{error:true,status});
        }
        if(path.startsWith('/admin-site/growth/engagement/'))return {...engagement(30,'creator'),name:'rainydays'};
        return reportData(path,query)??{};
      }});
    const {page,context}=view;
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(7500);
    const el=s=>page.locator(s).first();
    const see=s=>el(s).waitFor({state:'visible'});
    async function inspect(name){
      await noOverflow(page,layout.label);
      await shot(page,'creators-'+name+'-'+layout.theme+'-'+layout.width,{fullPage:false});
      await axe(page,{label:layout.label+' '+name});
      assert.doesNotMatch(await page.locator('main').innerText(),/creator_ref|NaN|undefined|Infinity|\[object Object\]/);
    }
    try{
      await view.goto('/growth');
      const active=el('[data-creators-link="active"]');
      await active.focus();
      await page.keyboard.press('Enter');
      await page.waitForURL(/\/creators.*filter=active/);
      await see('[data-creator-key="twitch:7000"]');
      assert.equal(await el('[data-creators-health-link]').getAttribute('href'),'/creator-health');
      await see('[data-creators-unresolved]');
      assert.equal(await page.locator('[data-creator-key="twitch:7002"]').count(),0);
      await inspect('list');
      await el('[data-creator-key="twitch:7000"] [data-creator-toggle]').press('Enter');
      await page.waitForFunction(()=>document.activeElement?.matches('[data-creator-toggle][aria-expanded=true]'));
      await see('[data-creator-detail]');
      await see('[data-creator-module="tts"]');
      await see('[data-creator-metric="cost"]');
      await see('[data-creator-account="kick:226"]');
      await el('[data-creator-detail]').evaluate(el=>el.scrollIntoView({block:'start'}));
      await inspect('detail');
      assert.match(await el('[data-creator-replays]').getAttribute('href'),/replays.*7000/);
      assert.equal(await el('[data-creator-timeline]').getAttribute('href'),'/creator-timeline/twitch/7000');
      await el('[data-creator-engagement]').click();
      await see('[data-eng-creator-name]');
      assert.match(await el('[data-eng-creator-name]').innerText(),/rainydays/i);
      await view.goto('/creators');
      await see('[data-creator-row]');
      await el('[data-creators-show-more]').click();
      await page.waitForFunction(()=>document.querySelectorAll('[data-creator-row]').length===53);
      await el('[data-creators-search]').fill('cloudysky');
      await page.waitForFunction(()=>document.querySelectorAll('[data-creator-row]').length===1);
      await see('[data-creator-key="twitch:7000"]');
      await el('[data-creators-search-clear]').click();
      await el('[data-creators-filter="enabled_only"]').click();
      await see('[data-creator-key="twitch:7001"]');
      await el('[data-creators-more]').click();
      await see('[data-creators-sheet]');
      await inspect('filters');
      const size=await el('[data-creators-band="exploring"]').boundingBox();
      assert.ok(size && size.width>=44 && size.height>=44,'module chip touch size');
      await page.keyboard.press('Escape');
      await el('[data-creators-days="90"]').locator('..').click();
      await page.waitForURL(/days=90/);
      await see('[data-creator-key="twitch:7001"]');
      if(layout.width===390){
        status=503;
        await el('[data-creators-refresh]').click();
        await see('[data-creators-stale]');
        await view.goto('/creators');
        await see('[data-creators-error]');
        status=200;
        await el('[data-creators-retry]').click();
        await see('[data-creator-row]');
      }
      assert.ok(requests.some(r=>r[1]==='days=90'));
      assert.ok(requests.every(([token,q])=>token==='Bearer fixture-only'&&/^days=(30|90)$/.test(q)));
      assert.deepEqual(view.writes,[]);
      view.assertClean({label:layout.label});
      console.log('PASS',layout.label,'named creators, filters, account, keyboard and accessibility');
    }catch(error){
      console.error(page.url(),view.errors,requests);
      await shot(page,'creator-failure',{fullPage:false});
      throw error;
    }finally{await view.close();}
  }
});
