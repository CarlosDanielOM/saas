// Isolated preview/candidate with synthetic reports and a fake owner login.
import assert from 'node:assert/strict';
import {withBrowser,open,noOverflow,layouts,axe,reply,shot,adminSession} from './lib/browser-kit.mjs';
import {engagement} from './lib/admin-engagement-data.mjs';
import {reportData} from './lib/admin-growth-data.mjs';

await withBrowser(async browser=>{
 for(const layout of layouts({widths:[320,390,1280]})){
  const {label,width,theme}=layout;
  let mode='normal',failure=0;
  const calls=[];
  const view=await open(browser,{...layout,storage:adminSession(),
    apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],
    api:({path,method,query,request})=>{
      if(method!=='GET')return;
      if(!path.startsWith('/admin-site/growth/engagement'))return reportData(path,query)??{};
      calls.push({path,query:query.toString(),owner:request.headers().authorization==='Bearer fixture-only'});
      if(failure)return reply(failure,{error:true,status:failure,message:'fixture outage'});
      return engagement(Number(query.get('days')||30),path.endsWith('engagement')?'all':'creator',mode);
    },
  });
  const {page,context}=view;
  await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
  page.setDefaultTimeout(7500);
  const el=sel=>page.locator(sel).first();
  const see=sel=>el(sel).waitFor({state:'visible'});
  const has=async sel=>assert.ok(await page.locator(sel).count(),label+' missing '+sel);
  async function check(name) {
    await see('[data-eng-answer]');
    assert.equal(await page.locator('main h1').count(),1);
    assert.doesNotMatch(await page.locator('main').innerText(),/NaN|undefined|Infinity|\[object Object\]|creator_ref|fixture-only/);
    await page.evaluate(async()=>{await document.activeViewTransition?.finished;});
    await noOverflow(page,label+' '+name);
    await shot(page,'eng-'+name+'-'+theme+'-'+width,{fullPage:false});
    await axe(page,{label:label+' '+name});
  }
  try{
    await view.goto('/growth');
    const link=el('[data-growth-engagement-link]');
    await link.focus();
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/engagement$/);
    await check('all');
    await has('[data-eng-page][data-eng-scope="all"]');
    assert.match(await el('[data-eng-kpi="coverage"]').innerText(),/80%/);
    assert.match(await el('[data-eng-kpi="per_hour"]').innerText(),/18/);
    assert.match(await el('[data-eng-daily-total]').innerText(),/10 streams[\s\S]*6 used Dima/);
    const period=await el('[data-eng-days="30"]').locator('..');
    assert.equal(await period.locator('.eg-seg__short').isVisible(),width<420);
    for(const state of ['used','quiet_enabled','disabled','unknown'])await has('[data-eng-state="'+state+'"]');
    for(const part of ['tts','moderation','depth','daily','limits'])await has('[data-eng-'+part+']');
    await has('[data-eng-platform="kick"]');
    await el('[data-eng-daily-metric="uses"]').click();
    await see('[data-eng-daily-metric="uses"][aria-pressed=true]');
    const bar=el('button[data-eng-bar][tabindex="0"]');
    await bar.focus();
    await page.keyboard.press('Home');
    await page.keyboard.press('ArrowRight');
    await page.waitForFunction(()=>document.activeElement===document.querySelectorAll('button[data-eng-bar]')[1]);
    await el('[data-eng-days="90"]').locator('..').click();
    await page.waitForURL(/days=90/);
    await see('[data-eng-refresh][aria-busy="false"]');
    assert.ok(calls.some(c=>c.query==='days=90'));
    await view.goto('/engagement/twitch/84601');
    await check('creator');
    await has('[data-eng-page][data-eng-scope="creator"]');
    await has('[data-eng-workspace-link][href="/channels/84601"]');
    await has('[data-eng-timeline-link][href="/creator-timeline/twitch/84601"]');
    assert.ok(calls.at(-1).path.endsWith('/twitch/84601'));
    if(width===390) {
      failure=503;
      await el('[data-eng-refresh]').click();
      await see('[data-eng-stale]');
      await has('[data-eng-kpi="coverage"]');
      mode='quiet';
      failure=0;
      await el('[data-eng-retry="stale"]').click();
      await see('[data-eng-kick-none]');
      await check('quiet');
      await view.goto('/engagement/kick/84601?days=365');
      await see('[data-eng-creator-source]');
      await has('[data-eng-timeline-link][href="/creator-timeline/kick/84601?days=365"]');
      assert.ok(calls.at(-1).path.endsWith('/kick/84601')&&calls.at(-1).query==='days=365');
      mode='empty';
      await el('[data-eng-all-link]').click();
      await see('[data-eng-empty]');
      await check('empty');
      for(const [code,selector] of [[404,'missing'],[403,'forbidden'],[503,'error']]){
        failure=code;
        await view.goto('/engagement/twitch/123');
        await see('[data-eng-'+selector+']');
        assert.equal(await page.locator('[data-eng-kpi]').count(),0);
      }
      failure=0;
      const before=calls.length;
      await view.goto('/engagement/bad/1');
      await see('[data-eng-invalid]');
      assert.equal(calls.length,before);
    }
    assert.ok(calls.length>=3&&calls.every(c=>c.owner&&!c.query.includes('ref')));
    assert.deepEqual(view.writes,[]);
    view.assertClean({label});
    console.log('PASS',label,'aggregate, creator isolation, quiet streams, usage, navigation and accessibility');
  }catch(error){
    console.error(label,page.url(),view.errors,view.blocked,calls.slice(-6));
    await shot(page,'eng-failure',{fullPage:false});
    throw error;
  }finally{await view.close();}
 }
});
