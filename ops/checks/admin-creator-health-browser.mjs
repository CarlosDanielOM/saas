// Owner views use fictional streamers and local intercepted requests only.
import assert from 'node:assert/strict';
import {withBrowser,open,noOverflow,layouts,axe,reply,shot,adminSession} from './lib/browser-kit.mjs';

const session='aaaaaaaa-bbbb-4222-8999-000000000000';
const period=(used=0,quiet_enabled=0,disabled=0,unknown=0,modules=used?{commands:used*3}:{})=>({
  streams:used+quiet_enabled+disabled+unknown,used,quiet_enabled,disabled,unknown,modules,
  uses:Object.values(modules).reduce((a,b)=>a+b,0),active:used+quiet_enabled>0
});
function fixture(days,early){
  const end=early?Date.UTC(2026,11,16):Date.UTC(2027,4,20);
  const at=d=>new Date(end-86400000*d).toISOString();
  const window={days,from:at(days),to:at(0)};
  const before=period(4,0,0,0,{tts:8,commands:9});
  const creators=[];
  function add(name,current,props={}){
    const channelID=String(8000+creators.length);
    creators.push({name,platform:'twitch',channelID,accounts:[{name,channelID,platform:'twitch'}],plan:'premium',
      current,previous:period(),last_active_at:current.active?at(.2):null,setup_at:null,setup_module:null,signup_at:null,
      first_stream_at:null,first_stream:'no_setup',setup_used:false,lost_modules:[],
      paid_at:null,before_paid:null,cancel_at:null,cancel_status:null,before_cancel:null,...props});
  }
  const setup={setup_at:at(1.5),setup_module:'commands',first_stream_at:at(1)};
  add('nightowl',period(0,2),{...setup,first_stream:'quiet_enabled',signup_at:at(1.7)});
  add('waverider',period(5),{...setup,first_stream:'used',setup_used:true,paid_at:at(.5),before_paid:before});
  add('fern',period(1,2),{previous:before,lost_modules:['tts'],cancel_at:at(.3),cancel_status:'canceling',before_cancel:period(1,2)});
  add('luma',period(),{...setup,first_stream_at:null,first_stream:'waiting'});
  add('unknownstream',period(0,0,0,5),{...setup,first_stream:'unknown'});
  add('remember',period(),{previous:before,last_active_at:at(days+2)});
  add('firsttimer',period(),{signup_at:at(.8)});
  add('onair',period(1,0,0,0,{tts:2}),{...setup,first_stream:'used'});
  add('disabled',period(0,0,1),{...setup,first_stream:'disabled'});
  add('deskuser',{...period(),active:true},{signup_at:at(.1)});
  add('pendingstream',period(0,1),{...setup,first_stream:'pending'});
  const events=[
    {at:at(.1),kind:'replay',session,errors:1,repeats:2},
    {at:at(.2),kind:'stream',platform:'twitch',state:'quiet_enabled',count:0,modules:{},ended_at:at(.15)},
    {at:at(.4),kind:'product_action',action:'editor_limit_reached'},
    {at:at(.7),kind:'offline_use',module:'alerts',count:5,platform:'twitch'},
    {at:at(.8),kind:'subscription_state',plan:'premium',status:'canceling'},
    {at:at(.9),kind:'pack_paid',plan:'premium'},
    {at:at(1),kind:'subscription_paid',plan:'premium',amount_cents:900},
    {at:at(1.2),kind:'stream',platform:'kick',state:'used',count:24,modules:{commands:20,tts:4}},
    {at:at(1.4),kind:'feature_configured',platform:'twitch',module:'commands'},
    {at:at(1.5),kind:'dashboard_return'},
    {at:at(1.6),kind:'account_authorized',platform:'twitch'},
    {at:at(1.7),kind:'signup'}
  ];
  return {window,creators,events};
}

await withBrowser(async browser=>{
  for(const layout of layouts({widths:[320,390,1280]})){
    let status=200,early=false,empty=false;
    const calls=[];
    const view=await open(browser,{...layout,storage:adminSession(),
      apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],api:({path,method,query,request})=>{
        if(method!=='GET'||!path.startsWith('/admin-site/growth/creator-'))return;
        calls.push([path,query.toString(),request.headers().authorization]);
        if(status!==200)return reply(status,{status,error:true,message:'Unavailable'});
        const {window,creators,events}=fixture(Number(query.get('days')),early);
        if(path==='/admin-site/growth/creator-health')return {window,creators:empty?[]:creators,unresolved:empty?0:1,truncated:!empty};
        if(path==='/admin-site/growth/creator-timeline/twitch/8000')return {window,name:'nightowl',events:empty?[]:events,truncated:!empty};
      }});
    const {page,context}=view;
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(7500);
    const el=s=>page.locator(s).first();
    const see=s=>el(s).waitFor({state:'visible'});
    async function inspect(name){
      await noOverflow(page,layout.label);
      await shot(page,'health-'+name+'-'+layout.theme+'-'+layout.width,{fullPage:false});
      await axe(page,{label:layout.label+' '+name});
      assert.doesNotMatch(await page.locator('main').innerText(),/creator_ref|NaN|undefined|Infinity|\[object Object\]/);
    }
    const row=id=>'[data-health-key="twitch:'+id+'"]';
    const filter=key=>'[data-health-filter="'+key+'"]';
    const timeline='/creator-timeline/twitch/8000';
    try{
      await view.goto('/creator-health');
      await see(row(8000));
      await see('[data-health-unresolved]');
      await see('[data-health-truncated]');
      for(const id of [8001,8003,8004,8009,8010])assert.equal(await page.locator(row(id)).count(),0);
      await inspect('list');
      assert.match(await el('[data-health-streams] .hs__lead').innerText(),/7 of 13 streams/);
      assert.match(await el('[data-health-first-lead]').innerText(),/1 of 4/);
      await el('[data-health-search]').fill('nightowl');
      await page.waitForFunction(()=>document.querySelectorAll('[data-health-row]').length===1);
      await el('[data-health-first-filter="worked"]').click();
      await see('[data-health-applied="first"]');
      await see(row(8001));
      assert.equal(await page.locator('[data-health-row]').count(),1);
      await el('[data-health-signs] summary').click();
      await el('[data-health-attention="declining"]').click();
      await el('[data-health-applied="first"]').waitFor({state:'hidden'});
      await see(row(8002));
      assert.equal(await page.locator('[data-health-row]').count(),1);
      await el(row(8002)+' [data-health-toggle]').press('Enter');
      await see('[data-health-lost]');
      await see('[data-health-before="cancel"]');
      await el(filter('paid')).click();
      await see(row(8001));
      await el(row(8001)+' [data-health-toggle]').press('Enter');
      await see('[data-health-before="paid"]');
      await el(filter('all')).click();
      await el('[data-health-search]').fill('nightowl');
      await page.waitForFunction(()=>document.querySelectorAll('[data-health-row]').length===1);
      await el(row(8000)+' [data-health-toggle]').press('Enter');
      await see('[data-health-detail]');
      await see('[data-health-first-stream]');
      await el('[data-health-detail]').evaluate(n=>n.scrollIntoView({block:'start'}));
      await inspect('expanded');
      assert.equal(calls.length,1);
      await el('[data-health-timeline]').press('Enter');
      await see('[data-timeline-event]');
      assert.equal(new URL(page.url()).pathname,timeline);
      assert.match(await el('[data-timeline-name]').innerText(),/nightowl/i);
      await see('[data-timeline-truncated]');
      const link=new URL(await el('[data-timeline-replay]').getAttribute('href'),page.url());
      assert.equal(link.pathname,'/replays');
      assert.equal(link.searchParams.get('session'),session);
      assert.equal(link.searchParams.get('channelID'),'8000');
      await inspect('timeline');
      await el('[data-timeline-filter="friction"]').click();
      await page.waitForFunction(()=>document.querySelectorAll('[data-timeline-event]').length===3);
      assert.equal(await page.locator('[data-timeline-kind="subscription_paid"]').count(),0);
      await see('[data-timeline-kind="replay"]');
      assert.equal(calls.length,2);
      await el('[data-timeline-days="7"]').locator('..').click();
      await page.waitForURL(/days=7/);
      await page.waitForFunction(()=>!!document.querySelector('[data-timeline-event]'));
      if(layout.width===320){
        status=503;
        await el('[data-timeline-refresh]').click();
        await see('[data-timeline-stale]');
        status=200;
        await el('[data-timeline-retry]').click();
        await el('[data-timeline-stale]').waitFor({state:'hidden'});
        status=403;
        await el('[data-timeline-refresh]').click();
        await see('[data-timeline-forbidden]');
        assert.equal(await page.locator('[data-timeline-event], [data-timeline-name]').count(),0);
        const before=calls.length;
        await view.goto('/creator-timeline/nope/0');
        await see('[data-timeline-invalid]');
        assert.equal(calls.length,before);
        for(const [code,reason] of [[404,'not-found'],[403,'forbidden'],[503,'error']]){
          status=code;
          await view.goto(timeline);
          await see('[data-timeline-'+reason+']');
          assert.equal(await page.locator('[data-timeline-event]').count(),0);
        }
        await view.goto('/creator-health');
        await see('[data-health-error]');
        status=200;early=true;
        await el('[data-health-retry]').click();
        await see('[data-health-compare]');
        assert.equal(await page.locator(filter('declining')).count(),0);
        await see(row(8000));
        await el('[data-health-days="7"]').locator('..').click();
        await page.waitForURL(/days=7/);
        await see(row(8000));
        await el(filter('paid')).click();
        await el(row(8001)+' [data-health-toggle]').press('Enter');
        await see('[data-health-lookback="incomplete"]');
        status=403;
        await el('[data-health-refresh]').click();
        await see('[data-health-forbidden]');
        assert.equal(await page.locator('[data-health-row]').count(),0);
        status=200;
        empty=true;
        await view.goto('/creator-health');
        await see('[data-health-empty]');
        await view.goto(timeline);
        await see('[data-timeline-empty]');
      }
      assert.ok(calls.every(([,query,auth])=>auth==='Bearer fixture-only'&&/^days=(30|7)$/.test(query)));
      assert.ok(calls.some(([path,query])=>path.endsWith('/8000')&&query==='days=7'));
      assert.deepEqual(view.writes,[]);
      view.assertClean({label:layout.label});
      console.log('PASS',layout.label,'health, comparisons, first stream, named history, privacy, navigation and axe');
    }catch(error){
      console.error(page.url(),view.errors,calls.map(([path,q])=>[path,q]));
      await shot(page,'health-failure',{fullPage:false});
      throw error;
    }finally{await view.close();}
  }
});
