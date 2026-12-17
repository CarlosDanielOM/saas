// Offline touch/keyboard regression using a local copy of the official Twitch helper.
// Set TWITCH_HELPER_FILE to a freshly downloaded helper/v1/twitch-ext.min.js.
// All pages, SDK, API and checkout responses are intercepted; no real checkout.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { chromium } from './lib/browser-kit.mjs';
const assets = fileURLToPath(new URL('../../dimafx/server/diagnostic/', import.meta.url));
const helper = fs.readFileSync(process.env.TWITCH_HELPER_FILE, 'utf8');
const host='https://supervisor.ext-twitch.tv/', origin='https://diagnostic.test';
const browser=await chromium.launch({args:['--no-sandbox']});
try {
  for (const mobile of [true,false]) {
    const view=mobile?'mobile':'panel';
    const ctx=await browser.newContext({hasTouch:true,isMobile:mobile,viewport:mobile?{width:390,height:700}:{width:318,height:500},serviceWorkers:'block'});
    const page=await ctx.newPage();
    page.setDefaultTimeout(5000);
    const errors=[], rows=[], requests=[];
    let linked=false, throttle=false;
    page.on('pageerror', e=>errors.push(e.message));
    await ctx.route('**/*',async r=>{
      const req=r.request(),url=new URL(req.url()),path=url.pathname;
      if(url.href===host)return r.fulfill({ contentType:'text/html', body:`<meta name="viewport" content="width=device-width, initial-scale=1"><style>body{margin:0}iframe{width:100%;height:100%;border:0}</style><script>window.msg=[];addEventListener('message',e=>{if(e.origin==='${origin}')msg.push({action:e.data.action,sku:e.data.sku})})</script><iframe src="${origin}/${view}.html?state=testing&mode=viewer&platform=${mobile?'mobile':'web'}&language=${mobile?'en':'es'}"></iframe>` });
      if(url.href==='https://extension-files.twitch.tv/helper/v1/twitch-ext.min.js')return r.fulfill({contentType:'text/javascript',body:helper});
      if(url.origin===origin){
        if(path==='/'+view+'.html')return r.fulfill({ path:assets+'index.html', headers:{'content-security-policy':"default-src 'none'; script-src 'self' https://extension-files.twitch.tv; style-src 'self'; connect-src 'self' https://api.twitch.tv wss://pubsub-edge.twitch.tv; frame-ancestors https://*.twitch.tv https://*.ext-twitch.tv"} });
        if(['/diagnostic/probe.js','/diagnostic/view.js','/diagnostic/style.css'].includes(path))return r.fulfill({path:assets+path.split('/').pop()});
        if(path==='/v1/diagnostic'){
          assert.match(req.headers().authorization,/^Bearer /);
          const {run,batch}=req.postDataJSON();
          assert.match(run,/^[a-f0-9]{12}$/);
          assert.ok(batch.length>0&&batch.length<=12);
          rows.push(...batch);
          return r.fulfill({status:throttle?429:204});
        }
        if(path.endsWith('/purchase')){
          requests.push(req.postDataJSON());
          assert.equal(path,'/v1/channels/111/items/one/purchase');
          if(requests.length===1)return r.fulfill({status:503,json:{error:true}});
          return r.fulfill({json:{error:false,data:{queued:true}}});
        }
        if(path==='/v1/me'||path.endsWith('/items')||path.endsWith('/overlay-status')){
          const data=path.endsWith('/me')?{identityShared:linked}:path.endsWith('/items')?[{id:'one',name:'Demo',sku:'bits25',bitsPrice:25,mediaType:'video',category:'video'}]:{connected:true};
          return r.fulfill({json:{error:false,data}});
        }
      }
      errors.push(path);return r.abort();
    });
    await page.goto(host);
    await page.waitForFunction(()=>msg.some(m=>m.action==='twitch-ext-loaded'));
    const send=data=>page.evaluate(d=>document.querySelector('iframe').contentWindow.postMessage(d,'*'),data);
    const auth=()=>({userId:'Uhidden-identity',channelId:'111',token:'a.'+Buffer.from(JSON.stringify({channel_id:'111',role:'viewer',opaque_user_id:'Uhidden-identity',...(linked?{user_id:'private-user'}:{})})).toString('base64')+'.fake-secret'});
    await send({action:'twitch-ext-bootstrap',auth:auth(),features:{isBitsEnabled:true},configuration:{}});
    await send({action:'twitch-ext-bits-products',products:[{sku:'bits25',cost:{amount:25,type:'bits'},inDevelopment:false}]});
    const frame=page.frames()[1];
    await frame.locator('#bits:enabled').waitFor();
    assert.equal(await frame.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);
    const press=async id=>mobile ? frame.locator('#'+id).tap() : frame.locator('#'+id).press('Enter');
    const seen=name=>frame.locator('[data-event="'+name+'"]').first().waitFor({state:'attached'});
    await press('share');
    await page.waitForFunction(()=>msg.some(m=>m.action==='twitch-ext-id-share-request'));
    if(mobile) {
      await frame.locator('[data-event="share.silent"]').waitFor({state:'attached',timeout:11000});
      await press('share');
    }
    linked=true;
    await send({action:'twitch-ext-auth',auth:auth()});
    await seen('share.granted');
    await press('catalog');
    await frame.locator('#bits:enabled').waitFor();
    await press('bits');
    await page.waitForFunction(()=>msg.some(m=>m.action==='twitch-ext-use-bits'));
    await send({action:'twitch-ext-use-bits-complete',didConfirm:false,didUseBits:false,token:'fake-secret'});
    await seen('bits.cancel');
    const sent=await page.evaluate(()=>msg.filter(m=>/id-share|use-bits/.test(m.action)));
    assert.deepEqual(sent.map(x=>x.action),[...Array(mobile ? 2 : 1).fill('twitch-ext-id-share-request'),'twitch-ext-use-bits']);
    assert.equal(sent.at(-1).sku,'bits25');
    assert.equal(requests.length,0);
    await send({action:'twitch-ext-error',message:'private-failure'});
    await seen('sdk.error');
    await press('share');
    await page.waitForFunction(n=>msg.filter(m=>m.action==='twitch-ext-id-share-request').length===n, mobile ? 3 : 2);
    await frame.waitForFunction(()=>/already shared|ya está compartida/.test(document.getElementById('notice').textContent));
    assert.equal(await frame.locator('[data-event="share.granted"]').count(),1);
    if(mobile){
      await press('bits');
      await page.waitForFunction(()=>msg.filter(m=>m.action==='twitch-ext-use-bits').length===2);
      const tx={action:'twitch-ext-bits-transaction-complete',product:{sku:'bits25'},initiator:'current_user',transactionId:'private-id',transactionReceipt:'private-receipt'};
      await send({...tx,initiator:'other'}); await seen('receipt.ignored');
      assert.equal(requests.length,0);
      await page.waitForTimeout(500);
      throttle=true;
      await send({action:'twitch-ext-auth',auth:auth()});
      await frame.waitForFunction(()=>document.querySelector('#status-telemetry').textContent==='Local only');
      await send(tx);
      await seen('receipt.pending');
      await seen('receipt.error');
      assert.equal(await frame.evaluate(()=>JSON.parse(localStorage.getItem('dimafx-pending-bits')).length),1);
      await seen('receipt.result');
      assert.equal(requests.length,2,'a rate-limited diagnostic endpoint must not block a real receipt');
      throttle=false;
      await send({action:'twitch-ext-auth',auth:auth()});
      assert.deepEqual(requests[0],requests[1]);
      assert.equal(await frame.evaluate(()=>JSON.parse(localStorage.getItem('dimafx-pending-bits')).length),0);
    }
    if(!mobile) {
      await send({action:'twitch-ext-bits-transaction-complete',product:{sku:'bits25'},initiator:'current_user',transactionId:'private-id',transactionReceipt:'private-receipt'});
      await seen('receipt.pending');
      assert.ok(await frame.evaluate(()=>JSON.parse(localStorage.getItem('dimafx-pending-bits')).some(x=>x.itemID==='unmatched'&&x.notBefore>Date.now())));
      assert.equal(requests.length,0);
    }
    await page.waitForTimeout(500);
    const report=await frame.locator('#report').inputValue();
    const flags=rows.find(x=>x.event==='host.bits')?.info;
    assert.equal(flags?.didUseBits,false);
    assert.equal(flags?.didConfirm,false);
    assert.match(report,/bits.cancel/);
    assert.doesNotMatch(JSON.stringify(rows)+report,/private-|Uhidden|fake-secret/);
    assert.deepEqual(errors,[]);
    if(process.env.DIAGNOSTIC_TEST_OUTPUT){
      fs.writeFileSync(process.env.DIAGNOSTIC_TEST_OUTPUT+'/'+view+'.json',JSON.stringify(rows));
      await frame.locator('#bits').scrollIntoViewIfNeeded();
      await page.screenshot({path:process.env.DIAGNOSTIC_TEST_OUTPUT+'/'+view+'.png'});
    }
    console.log('PASS',view,'official helper, one request per tap, cancellation, sanitized events',rows.length);
    await ctx.close();
  }
} finally { await browser.close(); }
