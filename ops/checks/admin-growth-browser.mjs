// Isolated admin preview or candidate. No production session or API traffic.
import assert from 'node:assert/strict';
import { withBrowser, open, noOverflow, layouts, axe, reply, shot, adminSession } from './lib/browser-kit.mjs';
import { reportData } from './lib/admin-growth-data.mjs';

await withBrowser(async browser => {
  for (const layout of layouts({widths:[320,390,1280]})) {
    const {label,width,theme}=layout;
    let state='full';
    const observations=[];
    const view=await open(browser,{...layout,storage:adminSession(),
      apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],
      api:({path,method,query,request})=>{
        if(method!=='GET')return;
        if(!path.startsWith('/admin-site/growth/'))return {};
        observations.push({path,days:query.get('days'),auth:request.headers().authorization});
        if(state==='fail')return reply(503,{error:true,message:'Fixture outage'});
        const data=reportData(path,query);
        if(data && state==='empty' && path.endsWith('commercial')){
          return {...data,events:0,first_event_at:null,daily:[],features:[]};
        }
        return data;
      },
    });
    const {page,context}=view;
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(7500);
    const see=selector=>page.locator(selector).first().waitFor({state:'visible'});
    async function checkLayout(name) {
      assert.equal(await page.locator('main').count(),1,label);
      assert.equal(await page.evaluate(()=>document.documentElement.classList.contains('dark')),theme==='dark');
      assert.doesNotMatch(await page.locator('main').innerText(),/NaN|Infinity|undefined|\[object Object\]/);
      await page.evaluate(async () => {await document.activeViewTransition?.finished;});
      await noOverflow(page,label+' '+name);
      await shot(page,name+"-fold-"+theme+"-"+width,{fullPage:false});
      await shot(page,name+'-'+theme+'-'+width,{fullPage:true});
      await axe(page,{label:label+' '+name});
      const tabs=page.locator('app-report-tabs a');
      assert.equal(await tabs.count(),3);
      for(const tab of await tabs.all()){
        const rect=await tab.boundingBox();
        assert.ok(rect && rect.height>=43.9 && rect.width>=43.9,label+' report tab targets');
      }
    }
    try {
      await view.goto('/growth');
      await see('[data-growth-goal-active]');
      await see('[data-growth-acquisition]');
      assert.match(await page.locator('[data-growth-goal-active]').innerText(),/128/);
      assert.match(await page.locator('[data-growth-acquisition]').innerText(),/512/);
      await checkLayout('growth');
      for (const [days, short, long] of [[7,'7d','7 days'],[30,'30d','30 days'],[90,'90d','90 days'],[365,'1y','1 year']]) {
        const radio = page.getByRole('radio', {name: short + ', last ' + long, exact: true});
        assert.equal(await radio.getAttribute('data-growth-days'), String(days));
      }
      if(width===390) {
        const fixed=observations.filter(r=>r.path.endsWith('ecosystem')).length;
        await page.locator('[data-growth-days="90"]').locator('..').click();
        await page.waitForURL(/days=90/);
        await see('[data-growth-acquisition]');
        assert.ok(observations.some(r=>r.path.endsWith('summary')&&r.days==='90'));
        assert.equal(observations.filter(r=>r.path.endsWith('ecosystem')).length,fixed);
        await page.locator('[data-growth-days="30"]').locator('..').click();
        await see('[data-growth-acquisition]');
      }
      await page.locator('app-report-tabs a[href="/commercial"]').focus();
      await page.keyboard.press('Enter');
      await see('[data-cm-mrr]');
      assert.match(await page.locator('[data-cm-mrr]').innerText(),/219\.5/);
      assert.match(await page.locator('[data-cm-feature="commands"]').innerText(),/Activity only/);
      assert.doesNotMatch(await page.locator('[data-cm-feature="commands"]').innerText(),/incomplete/);
      await checkLayout('commercial');
      if(width===320) {
        for(const button of await page.locator('.cm-jump button, .cmt-metrics button').all()) {
          await button.focus();
          const rect=await button.boundingBox();
          assert.ok(rect && rect.x>=0 && rect.x+rect.width<=width+1,label+' clipped keyboard focus');
        }
      }
      const metric=page.locator('[data-cm-trend-metric="credits"]');
      await metric.click();
      await see('[data-cm-trend-metric="credits"][aria-pressed="true"]');
      assert.equal(await metric.getAttribute('aria-pressed'),'true');
      await page.locator('[data-cm-feature="tts"] summary').click();
      await noOverflow(page,label+' feature details');
      await page.locator('[data-cm-days="90"]').locator('..').click();
      await page.waitForURL(/days=90/);
      await see('[data-cm-partial]');
      assert.ok(observations.some(r=>r.path.endsWith('/commercial')&&r.days==='90'));
      await page.goBack();
      await page.locator('[data-cm-partial]').waitFor({state:'hidden'});
      await see('[data-cm-refresh][aria-busy="false"]');
      await see('[data-cm-mrr]');
      if(width===390) {
        state='fail';
        await page.locator('[data-cm-refresh]').click();
        await see('[data-cm-stale]');
        await see('[data-cm-mrr]');
        await page.reload();
        await see('[data-cm-error]');
        state='empty';
        await page.locator('[data-cm-retry]').click();
        await see('[data-cm-answer]');
        assert.equal(await page.locator('[data-cm-mrr]').count(),0);
        await noOverflow(page,label+' empty');
        await shot(page,'empty-'+theme,{fullPage:true});
        await axe(page,{label:label+' empty'});
        state='full';
        await page.locator('[data-cm-refresh]').click();
        await see('[data-cm-mrr]');
        await page.locator('[data-cm-days="365"]').locator('..').click();
        await page.waitForURL(/days=365/);
        await see('[data-cm-mrr]');
        await noOverflow(page,label+' annual');
      }
      assert.ok(observations.length>=4 && observations.every(r=>r.auth==='Bearer fixture-only'));
      assert.deepEqual(view.writes,[]);
      view.assertClean({label});
      console.log('PASS',label,'reports and navigation');
    }catch(error){
      console.error(label,page.url(),view.errors,view.blocked,observations.map(r=>r.path));
      await shot(page,'failure',{fullPage:true});
      throw error;
    }finally{await view.close();}
  }
});
