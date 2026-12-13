// Fabricated aggregate reports only. This check never enrolls a creator in an experiment.
import assert from 'node:assert/strict';
import { withBrowser, open, noOverflow, layouts, axe, reply, shot, adminSession } from './lib/browser-kit.mjs';
import { insights, health, experiments } from './lib/admin-insights-data.mjs';

await withBrowser(async browser => {
  for (const layout of layouts({widths:[320,390,1280]})) {
    const { label, width, theme } = layout;
    const calls = [];
    let fault = null, empty = false, enabled = false, small = false;
    const view = await open(browser, {
      ...layout, storage:adminSession(),
      apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],
      api: ({path,method,query,request}) => {
        if (method !== 'GET') return;
        if (!path.startsWith('/admin-site/growth/')) return {};
        const report = path.split('/').pop();
        calls.push({report,query:query.toString(),authorized:request.headers().authorization==='Bearer fixture-only'});
        if (fault === report) return reply(503,{error:true,message:'Fixture outage'});
        if (report==='health') return health();
        if (report==='experiments') return experiments(enabled);
        if (report==='insights') {
          const reportData = insights(Number(query.get('days') || 30),empty || small);
          if (small) {
            reportData.signups=19;
            reportData.journeys=[{first:'tts',second:'none',creators:19}];
            reportData.activity.weekly={eligible:19,converted:0,rate:0};
            const stage=reportData.stages.find(s=>s.stage==='activation');
            stage.base=19;
            stage.completed=1;
            stage.median_seconds=52;
            stage.p90_seconds=52;
            for(const metric of ['h1','h24','d7']) stage[metric]={eligible:19,converted:1,rate:1/19};
          }
          return reportData;
        }
      },
    });
    const {page,context}=view;
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(7500);
    const see = selector => page.locator(selector).first().waitFor({state:'visible'});
    const has = async selector => assert.ok(await page.locator(selector).count(),label+' missing '+selector);
    const choose = selector => page.locator(selector).locator('..').click();
    try {
      await view.goto('/insights');
      await see('[data-ins-answer]');
      await see('[data-ins-problems]');
      const skip=page.getByRole('link',{name:'Skip to content'});
      await skip.focus();
      await page.keyboard.press('Enter');
      await page.waitForFunction(()=>document.activeElement?.id==='main-content');
      await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
      assert.equal(new URL(page.url()).pathname,'/insights','skip link must stay on the report');
      await has('[data-ins-days="30"]');
      await see('[data-ins-highlights]');
      await page.locator('[data-ins-experiment]').first().waitFor({state:'attached'});
      assert.equal(await page.locator('main').count(),1);
      assert.equal(await page.locator('main h1').count(),1);
      assert.equal(await page.locator('app-report-tabs a').count(),4);
      await has('app-report-tabs a[href="/insights"][aria-current="page"]');
      await has('[data-ins-health][data-state="problem"]');
      await has('[data-ins-highlight] [data-ins-sample]');
      await has('[data-ins-queue="runtime"][data-status="backlog"]');
      await has('[data-ins-queue="product"][data-status="dead"]');
      await has('[data-ins-producer="bot"][data-status="silent"]');
      await has('[data-ins-feed="enrollment"][data-status="stale"]');
      await has('[data-ins-commercial="usage"][data-status="halted"]');
      await has('[data-ins-commercial="polar"][data-status="behind"]');
      await has('[data-ins-experiment][data-ready="false"]');
      await has('[data-ins-stage="activation"]');
      await has('[data-ins-activity-stat="weekly"]');
      await has('[data-ins-journey="commands>tts"]');
      assert.equal(await page.locator('[data-ins-journey$=">none"]').count(),0,'one module alone is not expansion');
      await has('[data-ins-feature="tts"]');
      await has('[data-ins-cell="d90"][data-state="waiting"]');
      await has('[data-ins-cell="d7"][data-state="measured"]');
      await has('[data-ins-cell="d14"][data-state="partial"]');
      await has('[data-ins-module="clips"]');
      assert.doesNotMatch(await page.locator('main').innerText(),/NaN|Infinity|undefined|\[object Object\]|creator_ref|fixture-only/);
      await page.evaluate(async () => {await document.activeViewTransition?.finished;});
      await noOverflow(page,label+' insights');
      await shot(page,'insights-fold-'+theme+'-'+width,{fullPage:false});
      await shot(page,'insights-'+theme+'-'+width,{fullPage:true});
      await axe(page,{label:label+' insights'});
      await page.locator('[data-ins-modules] summary').click();
      assert.match(await page.locator('[data-ins-module="clips"]').innerText(),/usage not tracked/i);
      await noOverflow(page,label+' coverage');
      if (width===320) {
        const more=page.locator('[data-ins-highlights-more]');
        if (await more.isVisible()) await more.click();
        await page.locator('[data-ins-highlight="never-used"] [data-ins-evidence]').click();
        await page.waitForFunction(()=>document.activeElement?.id==='ins-feature-triggers');
        assert.doesNotMatch(await page.locator('[data-ins-highlight="breadth"]').innerText(),/No module|3 groups/i);
      }
      const link=page.locator('[data-ins-jump="ins-retention"]');
      await link.focus();
      await page.keyboard.press('Enter');
      await page.waitForFunction(()=>document.activeElement?.id==='ins-retention'||document.getElementById('ins-retention')?.contains(document.activeElement));
      for(const [group,key] of [['first_modules','tts'],['plans','free'],['breadth','2']]) {
        await choose('[data-ins-cohort="'+group+'"]');
        await page.waitForURL(new RegExp('by='+group));
        await has('[data-ins-cohort-row="'+key+'"]');
        await noOverflow(page,label+' '+group);
      }
      const fixed=()=>calls.filter(c=>c.report!=='insights').length;
      const before=fixed();
      const response=page.waitForResponse(r=>r.url().includes('growth/insights?days=90'));
      await choose('[data-ins-days="90"]');
      await page.waitForURL(/days=90/);
      await response;
      assert.ok(calls.some(c=>c.report==='insights'&&c.query==='days=90'));
      assert.equal(fixed(),before);
      const restored=page.waitForResponse(r=>new URL(r.url()).pathname==='/admin-site/growth/insights'&&
        (new URL(r.url()).searchParams.get('days')||'30')==='30');
      await page.goBack();
      await restored;
      assert.ok(await page.locator('[data-ins-days="30"]').isChecked());
      await page.waitForURL(u=>!u.searchParams.has('days'));
      if (width===390) {
        fault='insights';
        await page.reload();
        await see('[data-ins-error="insights"]');
        await see('[data-ins-health]');
        fault=null;
        empty=true;
        await page.locator('[data-ins-retry="insights"]').click();
        await see('[data-ins-highlights-empty]');
        await see('[data-ins-retention-empty]');
        await noOverflow(page,label+' empty');
        empty=false;
        small=true;
        await page.reload();
        await see('[data-ins-highlights-empty]');
        assert.equal(await page.locator('[data-ins-highlight]').count(),0);
        await see('[data-ins-health]');
        small=false;
        fault='health';
        enabled=true;
        await page.locator('[data-ins-refresh]').click();
        await see('[data-ins-stale="health"]');
        await see('[data-ins-highlights]');
        await has('[data-ins-arm="treatment"]');
        await has('[data-ins-experiment][data-ready="false"]');
        fault=null;
        await page.locator('[data-ins-retry="health"]').click();
        await page.locator('[data-ins-stale="health"]').waitFor({state:'hidden'});
      }
      assert.ok(calls.every(c=>c.authorized && (c.report==='insights'||!c.query)));
      assert.deepEqual(view.writes,[]);
      view.assertClean({label});
      console.log('PASS',label,'insights, cohorts, delivery and experiments');
    }catch(error){
      console.error(label,page.url(),view.errors,view.blocked,calls.slice(-8));
      await shot(page,'insights-failure',{fullPage:true});
      throw error;
    }finally{await view.close();}
  }
});
