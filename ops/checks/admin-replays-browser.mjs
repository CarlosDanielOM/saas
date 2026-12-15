// Fabricated dashboard interaction geometry only. Block all outside traffic.
import assert from 'node:assert/strict';
import {withBrowser,open,noOverflow,layouts,axe,reply,shot,adminSession} from './lib/browser-kit.mjs';
const id='aecae8df-902c-4c28-ae16-cdd98932b50a';
const channelID='7100', platform='twitch', name='moon_finch';
const boxes=[
  {x:20,y:10,w:940,h:60,role:'nav'},{x:45,y:100,w:530,h:50,role:'heading'},
  {x:40,y:180,w:900,h:620,role:'panel'},{x:70,y:265,w:620,h:70,role:'field'},
  {x:70,y:510,w:320,h:80,role:'save'},
];
const frames=['open','open','move','click','click','click','invalid','scroll','error','open','open'].map((kind,seq)=>({
  kind,seq,ms:seq*400+(seq===10?12000:0),width:390,height:844,scroll:seq>=7?40:0,
  page:seq===0?'dashboard':seq===9?'modules':'commands',x:200,y:540,boxes,
}));
const item={id,name,platform,channelID,accounts:[{name,platform,channelID},{name:'lunarbird',platform:'kick',channelID:'226'}],
  started_at:new Date(Date.now()-1000000).toISOString(),duration_ms:frames.at(-1).ms,frame_count:frames.length,
  clicks:3,errors:2,repeats:1,pages:['dashboard','commands','modules']};

await withBrowser(async browser=>{
  for(const layout of layouts({widths:[320,390,1280]})){
    let status=200,detail=200,empty=false,single=false;
    const calls=[];
    const view=await open(browser,{...layout,storage:adminSession(),
      apiHosts:['api.domdimabot.com','localhost','127.0.0.1'],api:({path,method,query,request})=>{
        if(method!=='GET')return;
        if(!path.startsWith('/admin-site/replays')){
          if(path==='/admin-site/feed')return {partial:[],nextCursor:null,items:[{
            id:'fixture:account:1',at:item.started_at,kind:'account',name:'signin',outcome:'ok',channelID,channel:name,
            reason:null,actor:{id:channelID,login:name,name},text:null,credits:null,providerUSD:null,durationMs:null,
            data:{signedUp:'2026-07-12',accountDays:150,plan:'free'},ref:{type:'activity',id:'acc1'}
          }]};
          if(path==='/admin-site/feed/summary')return {partial:[],kinds:[{kind:'account',total:1,problems:0,failed:0}]};
          if(path==='/admin-site/users')return {rows:[{channelID,channel:name}]};
          return {};
        }
        calls.push({path,query:query.toString(),token:request.headers().authorization});
        if(path==='/admin-site/replays')return status===200?{sessions:empty?[]:[item],truncated:false}:reply(status,{status,error:true});
        if(path==='/admin-site/replays/'+id)return detail===200?(single?{...item,frames:frames.slice(0,1),duration_ms:0,frame_count:1,errors:0,clicks:0,repeats:0}:{...item,frames}):reply(detail,{status:detail,error:true});
      }});
    const {page,context}=view;
    await context.route(/^https:\/\/fonts\.(googleapis|gstatic)\.com\//,r=>r.fulfill({contentType:'text/css',body:''}));
    page.setDefaultTimeout(7500);
    const el=s=>page.locator(s).first();
    const see=s=>el(s).waitFor({state:'visible'});
    async function inspect(name){
      await noOverflow(page,layout.label);
      await shot(page,'replays-'+name+'-'+layout.theme+'-'+layout.width,{fullPage:false});
      await axe(page,{label:layout.label+' '+name});
      assert.doesNotMatch(await page.locator('main').innerText(),/creator_ref|NaN|undefined|Infinity|\[object Object\]/);
    }
    try{
      await view.goto('/activity');
      await see('[data-activity-replays-link]');
      assert.equal(calls.length,0);
      await el('[data-feed-row][data-kind=account] summary').click();
      await see('[data-feed-replays-link]');
      assert.match(await el('[data-feed-replays-link]').getAttribute('href'),/replays.*7100/);
      await el(layout.width===320?'[data-feed-replays-link]':'[data-activity-replays-link]').focus();
      await page.keyboard.press('Enter');
      await see('[data-replays-row]');
      assert.match(await el('[data-replays-row]').innerText(),/moon_finch/);
      await inspect('list');
      await el('[data-replays-show="friction"]').click();
      await see('[data-replays-show="friction"][aria-pressed=true]');
      await el('[data-replays-row]').click();
      await see('[data-replay-stage]');
      await see('[data-replay-box][data-role=save]');
      await see('[data-replay-seek]');
      await page.waitForURL(/session=/);
      await el('[data-replay-stage]').scrollIntoViewIfNeeded();
      await inspect('player');
      await el('[data-replay-next]').click();
      await page.waitForFunction(()=>Number(document.querySelector('[data-replay-seek]').value)>0);
      await el('[data-replay-prev]').click();
      await page.waitForFunction(()=>Number(document.querySelector('[data-replay-seek]').value)===0);
      await el('[data-replay-play]').focus();
      await page.keyboard.press('Enter');
      await page.waitForFunction(()=>Number(document.querySelector('[data-replay-seek]').value)>100);
      await el('[data-replay-play]').click();
      await see('[data-replay-play][data-playing=false]');
      for(const type of ['repeat','invalid','error']){
        const jump=el('[data-replay-hotspot="'+type+'"]');
        await jump.click();
        await page.waitForFunction(()=>Number(document.querySelector('[data-replay-seek]').value)>=1000);
      }
      await el('[data-replay-seek]').focus();
      await page.keyboard.press('End');
      await page.waitForFunction(()=>Number(document.querySelector('[data-replay-seek]').value)>=16000);
      await el('[data-replay-close]').press('Enter');
      await page.waitForFunction(()=>document.activeElement?.hasAttribute('data-replays-row'));
      await see('[data-replays-row]');
      assert.equal(await page.locator('[data-replay-stage]').count(),0);
      if(layout.width===390){
        await view.goto('/replays?platform=twitch&channelID=7100');
        await see('[data-replays-row]');
        assert.match(calls.at(-1).query,/channelID=7100/);
        await view.goto('/replays?platform=twitch&channelID=9999&session='+id);
        await see('[data-replay-mismatch]');
        assert.equal(await page.locator('[data-replay-stage]').count(),0);
        await view.goto('/replays?platform=twitch&channelID=7100');
        await see('[data-replays-row]');
        await view.goto('/replays?platform=kick&channelID=226&session='+id);
        await see('[data-replay-stage]');
        assert.match(await el('[data-replays-title]').textContent(),/lunarbird/i);
        single=true;
        await view.goto('/replays?session='+id);
        await see('[data-replay-stage]');
        assert.equal(await el('[data-replay-play]').isDisabled(),true);
        assert.equal(await el('[data-replay-seek]').isDisabled(),true);
        single=false;
        await view.goto('/replays?platform=twitch&channelID=7100');
        await see('[data-replays-row]');
        detail=404;
        await el('[data-replays-row]').click();
        await see('[data-replay-gone]');
        assert.equal(await page.locator('[data-replay-stage]').count(),0);
        status=503;
        await view.goto('/replays');
        await see('[data-replays-error]');
        empty=true;
        status=200;
        await el('[data-replays-retry]').click();
        await see('[data-replays-empty]');
      }
      assert.ok(calls.every(c=>c.token==='Bearer fixture-only'&&!c.query.includes('ref')));
      assert.deepEqual(view.writes,[]);
      view.assertClean({label:layout.label});
      console.log('PASS',layout.label,'Activity to replay, playback, keyboard, friction and axe');
    }catch(error){
      console.error(page.url(),view.errors,calls.map(c=>c.path));
      await shot(page,'replay-failure',{fullPage:false});
      throw error;
    }finally{await view.close();}
  }
});
