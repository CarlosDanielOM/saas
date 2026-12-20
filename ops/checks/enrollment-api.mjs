// Disposable API with account-deletion provider mocks plus enrollment-fixtures/enrollment.mjs.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import { createGrowthIds, serializeEvent } from '/app/dist/utils/growth/events.js';
import { initializeQueues, drain, queues, waitForWrites } from '/app/dist/utils/growth/delivery.js';
import { recordStreamOfflineEvent } from '/app/dist/utils/stream_analytics.js';
import { StreamSessionSchema } from '/app/dist/schemas/stream_session.schema.js';
import {createOverlayUsage,recordAlertDelivered} from '/app/dist/overlays/live/growth.live.js';
import {createPetUsage,recordPetInteraction} from '/app/dist/pets/usage.js';
import {recordAiRequested,recordAiAnswered,recordTtsCompleted,ttsGrowthDetails} from '/app/dist/utils/growth_producers.js';
import * as growth from '/app/dist/utils/growth/enrollment.js';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';

assert.equal(process.env.SAAS_TARGET,'api');
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/saas_ops_account_deletion_test');
const require=createRequire('/app/package.json');
assert.match(require('fs').readFileSync('/app/node_modules/@qdrant/qdrant-js/package.json','utf8'), /"version":\s*"1\.20\./);
const dir='/tmp/saas-fixtures';
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
const origin='https://domdimabot.com';
const visitor='c'.repeat(32);
const call=(path,method='GET',body,token,extra={})=>fetch('http://127.0.0.1:3000'+path,{method,headers:{
  origin,'content-type':'application/json',...(token?{authorization:'Bearer '+token}:{}),...extra},body:body?JSON.stringify(body):undefined});
const publicPost=(body,extra)=>call('/growth/acquisition','POST',body,null,extra);
const visit={visitor,event:'visit',source:'social'};
const preflight=await call('/growth/acquisition','OPTIONS',undefined,null,{'Access-Control-Request-Method':'POST'});
assert.equal(preflight.headers.get('access-control-allow-origin'),origin);
assert.equal((await publicPost(visit,{origin:'https://outside.invalid'})).status,403);
assert.equal((await publicPost({...visit,creator_ref:visitor})).status,400);
assert.equal((await publicPost({...visit,event:'signup'})).status,400);
assert.equal((await publicPost(visit,{dnt:'1'})).status,204);
assert.equal((await publicPost(visit)).status,202);
assert.equal((await publicPost({event:'registration_started',visitor})).status,202);
assert.equal((await call('/growth/preferences')).status,401);
await getMongoDBConnection('growth-test');
const cache=await getDragonflyClient('growth-test');
await cache.hSet('token:report-owner',{id:'533538623',login:'cdom201',display_name:'Owner'});
await cache.hSet('token:report-other',{id:'222',login:'someone',display_name:'Other'});
await cache.hSet('token:report-login',{id:'223',login:'cdom201',display_name:'Other'});
const adminOrigin='https://admin.domdimabot.com';
const report=(part,token)=>call('/admin-site/growth/'+part,'GET',undefined,token,{origin:adminOrigin});
for(const name of ['ecosystem','summary','commercial','engagement','insights','experiments','health']) {
  assert.equal((await report(name)).status,401);
  assert.equal((await report(name,'report-other')).status,403);
  assert.equal((await report(name,'report-login')).status,403);
  const response=await report(name,'report-owner');
  assert.equal(response.status,200);
  assert.equal(response.headers.get('cache-control'),'no-store');
  const {data}=await response.json();
  if(name==='health') {
    assert.ok(Date.parse(data.as_of)>0);
    assert.ok(Array.isArray(data.producers) && Array.isArray(data.commercial));
    assert.deepEqual(data.queues.map(q=>q.name).sort(),['product','runtime']);
    assert.doesNotMatch(JSON.stringify(data),/creator_ref|anon_ref|event_id|fixture-|Bearer|mongodb:/);
  } else assert.deepEqual(data,{window:{days:30},endpoint:'/v1/'+name});
  assert.equal((await report(name+'?creator_ref=x','report-owner')).status,400);
}
for(const name of ['ecosystem','experiments','health']) assert.equal((await report(name+'?days=30','report-owner')).status,400);
for(const query of ['7&days=365','90.0','-1','31','1e1','']) {
  for(const name of ['commercial','engagement','insights']) assert.equal((await report(name+'?days='+query,'report-owner')).status,400);
}
for (const days of [7,30,90,365]) for(const name of ['commercial','engagement','insights']) {
  const data=await (await report(name+'?days='+days,'report-owner')).json();
  assert.equal(data.data.window.days,days);
}
fs.writeFileSync(dir+'/report-down','');
assert.equal((await report('health','report-owner')).status,200);
for(const name of ['commercial','engagement','insights','experiments']) {
const down=await report(name,'report-owner');
assert.equal(down.status,503);
assert.doesNotMatch(await down.text(),/internal fixture detail|fixture-ADMIN/);
}
fs.unlinkSync(dir+'/report-down');
assert.equal((await report('commercial','report-owner')).status,200);
console.log('Verified private aggregate reports, owner checks, window validation, outage and retry');
const account=(type,id,role='broadcaster')=>({type,id,name:'owner'+id,account_role:role,actived:true,chat_enabled:true,has_permissions:true});
const owner=await Users.create({name:'fixture',accounts:[account('twitch','303','bot'),account('kick','101'),account('twitch','301'),account('twitch','302')]});
const other=await Users.create({name:'other',accounts:[account('twitch','101')]});
const ref=ids.creatorRef(String(owner._id));
fs.writeFileSync(dir+'/report-refs',JSON.stringify([ref,ids.creatorRef(String(other._id))]));
const specific=part=>report('engagement/'+part,'report-owner');
assert.equal((await report('engagement/twitch/301')).status,401);
assert.equal((await report('engagement/twitch/301','report-login')).status,403);
for (const part of ['twitch/303','twitch/9999','kick/301']) assert.equal((await specific(part)).status,404);
for (const part of ['unknown/301','twitch/301?creator_ref=x','twitch/3a','kick/0','kick/101?days=20']) {
  assert.equal((await specific(part)).status,400);
}
const perCreator=await Promise.all(['twitch/301','twitch/101','kick/101','twitch/302'].map(part=>specific(part+'?days=90')));
for(const [i,response] of perCreator.entries()) {
  assert.equal(response.status,200);
  assert.equal(response.headers.get('cache-control'),'no-store');
  assert.deepEqual((await response.json()).data,{window:{days:90},uses:i===1?2:1,name:['owner301','owner101','owner101','owner302'][i]});
}
const ambiguous=await Users.create({name:'second',accounts:[account('twitch','301')]});
assert.equal((await specific('twitch/301')).status,404);
await Users.deleteOne({_id:ambiguous._id});
console.log('Verified owner-only stream engagement, account resolution and concurrent creator isolation');
for(const id of ['301','302','303','101','401']) await cache.hSet('token:test-'+id,{id,login:'owner'+id,display_name:'fixture'});
// Named reports must resolve on the server, including collisions, without
// exposing other fields from an upstream response or Mongo.
const ownerRead = (path,token='report-owner',from=adminOrigin)=>call('/admin-site/'+path,'GET',null,token,{origin:from});
const sessionID='aaaaaaaa-bbbb-4222-8999-000000000000';
const named = async path=>{
  const r=await ownerRead(path);
  assert.equal(r.status,200,path);
  assert.equal(r.headers.get('cache-control'),'no-store');
  assert.equal(r.headers.get('access-control-allow-origin'),adminOrigin);
  const {data}=await r.json();
  assert.doesNotMatch(JSON.stringify(data),/secret|private detail|_ref|owner303|[0-9a-f]{64}/);
  return data;
};
for (const path of ['growth/creators','growth/creator-health','growth/creator-timeline/twitch/301','replays','replays/'+sessionID]){
  assert.equal((await ownerRead(path,null)).status,401);
  assert.equal((await ownerRead(path,'report-other')).status,403);
  assert.equal((await ownerRead(path,'report-login')).status,403);
  const denied=await ownerRead(path,'report-owner','https://outside.invalid');
  assert.equal(denied.status,403);
  assert.equal(denied.headers.get('access-control-allow-origin'),null);
  const pre=await call('/admin-site/'+path,'OPTIONS',null,null,{origin:adminOrigin,'access-control-request-method':'GET'});
  assert.equal(pre.status,204);
  assert.equal(pre.headers.get('access-control-allow-origin'),adminOrigin);
  assert.equal((await ownerRead(path+'?creator_ref=x')).status,400);
}
assert.equal((await ownerRead('growth/creators?days=14')).status,400);
assert.equal((await ownerRead('growth/creator-health?days=14')).status,400);
assert.equal((await ownerRead('growth/creator-timeline/kick/0')).status,400);
assert.equal((await ownerRead('growth/creator-timeline/twitch/303')).status,404);
const health=await named('growth/creator-health?days=30');
assert.equal(health.unresolved,1);
assert.deepEqual(health.creators.map(c=>[c.name,c.current.used,c.first_stream]),[['owner301',1,'used'],['owner101',1,'used']]);
const timelines=await Promise.all(['twitch/301','twitch/101','kick/101'].map(p=>named('growth/creator-timeline/'+p+'?days=7')));
assert.deepEqual(timelines.map(t=>[t.name,t.events[0].count,t.events[1].errors]),[['owner301',1,0],['owner101',2,1],['owner101',1,0]]);
fs.writeFileSync(dir+'/report-malformed','');
for (const path of ['growth/creator-health','growth/creator-timeline/twitch/301']){
  const invalid=await ownerRead(path);
  assert.equal(invalid.status,503);
  assert.doesNotMatch(await invalid.text(),/private detail/);
}
fs.unlinkSync(dir+'/report-malformed');
console.log('Verified private health counts, concurrent creator timelines, malformed responses and access checks');
const people=await named('growth/creators?days=7');
assert.equal(people.window.days,7);
assert.equal(people.unresolved,1);
assert.deepEqual(people.creators.map(c=>[c.name,c.credits,c.accounts.length]),[['owner301',7,3],['owner101',8,1]]);
assert.equal((await named('replays')).sessions.length,2);
assert.equal((await named('replays?platform=kick&channelID=101')).sessions[0].name,'owner301');
assert.equal((await named('replays?platform=twitch&channelID=101')).sessions[0].name,'owner101');
assert.equal((await ownerRead('replays?platform=twitch&channelID=303')).status,404);
assert.equal((await ownerRead('replays?channelID=101')).status,400);
assert.equal((await ownerRead('replays/abc')).status,400);
assert.equal((await ownerRead('replays/'+sessionID.slice(0,-1)+'7')).status,404);
const detail=await named('replays/'+sessionID);
assert.equal(detail.name,'owner301');
assert.equal(detail.frames[0].page,'commands');
console.log('Verified named creator and private replay list, details, owner isolation, exclusions and safe projection');

const choice='/growth/replay/preference', ingest='/growth/replay', yes={enabled:true,version:0};
const frame={seq:0,ms:0,page:'dashboard',kind:'open',width:390,height:844,x:0,y:0,scroll:0,
  boxes:[{role:'button',x:10,y:15,w:110,h:25}]};
const batch={session:sessionID,version:1,frames:Array.from({length:12},(_,seq)=>({...frame,seq,ms:seq*100}))};
const send=(batch,extra)=>call(ingest,'POST',batch,'test-301',extra);
assert.equal((await call(choice)).status,401);
assert.equal((await call(choice,'GET',null,'test-301',{origin:'https://outside.invalid'})).status,403);
assert.equal((await call(choice+'?id=301','GET',null,'test-301')).status,400);
assert.deepEqual(await (await call(choice,'GET',null,'test-302')).json(),{enabled:false,version:0});
assert.deepEqual(await (await call(choice,'GET',null,'test-101')).json(),{enabled:false,version:3});
assert.equal((await call(choice,'GET',null,'test-303')).status,403);
assert.deepEqual(await (await call(choice,'GET',null,'test-301')).json(),{enabled:false,version:0});
assert.equal((await call(choice,'PUT',yes,'test-301',{'sec-gpc':'1'})).status,403);
assert.equal((await call(choice,'PUT',{...yes,enabled:false},'test-301',{dnt:'1'})).status,200);
assert.deepEqual(await (await call(choice,'PUT',yes,'test-301')).json(),{enabled:true,version:1});
assert.equal((await call(ingest,'POST',batch)).status,401);
assert.equal((await send(batch,{origin:'https://outside.invalid'})).status,403);
assert.equal((await send(batch,{dnt:'1'})).status,403);
assert.equal((await send(batch,{'sec-gpc':'1'})).status,403);
assert.equal((await send({...batch,version:2})).status,409);
assert.equal((await send(batch)).status,204);
for(const body of [{...batch,creator_ref:ref},{...batch,frames:[{...frame,text:'hidden'}]},
    {...batch,frames:[{...frame,page:'/private?token=redacted'}]}, {...batch,frames:[{...frame,boxes:[{...frame.boxes[0],href:'private'}]}]},
    {...batch,frames:[{...frame,x:1100}]},{...batch,session:'private'},{...batch,frames:[...batch.frames,frame]}]){
    assert.equal((await send(body)).status,400);
}
assert.equal((await send({...batch,pad:'x'.repeat(49152)})).status,413);
fs.writeFileSync(dir+'/report-down','');
assert.equal((await send(batch)).status,503);
for (const path of ['growth/creators','growth/creator-health','growth/creator-timeline/twitch/301','replays','replays/'+sessionID]){
  const failed=await ownerRead(path);
  assert.equal(failed.status,503);
  assert.doesNotMatch(await failed.text(),/private detail/);
}
fs.unlinkSync(dir+'/report-down');
console.log('Verified separate consent, origin, auth, privacy signals, frame schema, upload limits and failure closure');
const pref=(id,body)=>call('/growth/preferences',body?'PUT':'GET',body,'test-'+id);
assert.equal((await pref('303')).status,403);
assert.equal((await call('/auth/login','POST',{},'test-303')).status,403);
assert.equal((await call('/growth/preferences?channelID=301','GET',null,'test-101')).status,400);
const defaults=await (await pref('301')).json();
assert.equal(defaults.version,0);
const changed={...defaults,same_product_offers:true};
assert.equal((await pref('302',changed)).status,200);
assert.equal((await pref('301',changed)).status,409);
assert.equal((await (await pref('301')).json()).same_product_offers,true);
assert.equal((await (await pref('101')).json()).same_product_offers,false);
const session=await (await call('/auth/session','GET',null,'test-302')).json();
assert.equal(session.data.app.twitch_user_id,'302');
const login=await call('/auth/login','POST',{growthVisitor:visitor,id:'101'},'test-302');
assert.equal(login.status,200);
assert.equal((await login.json()).data.twitch_user_id,'302');
growth.startGrowth('api');
const runtime = await initializeQueues('runtime');
const first = await call('/auth/login','POST',{growthVisitor:'d'.repeat(32),id:'303'},'test-401');
assert.equal(first.status,201);
const created = await Users.findOne({ accounts: { $elemMatch: { type:'twitch',id:'401' } } });
assert.ok(created);

growth.recordAuthorization(owner,'twitch','303');
growth.recordAuthorization(owner,'twitch','302');
growth.recordAuthorization(owner,'kick','101');
growth.recordChannel('302',{type:'feature_configured',module:'commands',ownerAction:true});
growth.recordChannel('302',{type:'feature_configured',module:'commands',ownerAction:false});
const sessionStart=Date.now()-60000;
await StreamSessionSchema.create({channelID:'302',stream_id:'fixture-stream',started_at:new Date(sessionStart)});
recordTtsCompleted('302','tts-1',ttsGrowthDetails({provider:'fish',text:'a🧪ñ',source:'redemption',credits:12}));
recordTtsCompleted('302','tts-2',ttsGrowthDetails({provider:'minimax',text:'a🧪ñ',source:'redemption',credits:1}));
recordTtsCompleted('302','tts-3',ttsGrowthDetails({provider:'kokoro',text:'a🧪ñ',source:'redemption',credits:0}));
recordAiRequested('302','ai-1');
recordAiRequested('302','ai-failed');
recordAiAnswered('302','ai-1',{calls:2,tokens:88,credits:3});
let t=sessionStart+100;
const overlay=createOverlayUsage(growth.recordChannel,()=>t);
const pet=createPetUsage(growth.recordChannel,()=>t);
overlay.connected({key:'fixture-secret-source',channel:'302',since:t,state:{snapshot:{widgets:[{visible:true},{visible:false}]}}});
pet.connected('owner','302');
t+=12_000;
overlay.endAll();pet.endAll();
recordPetInteraction({_id:'p1',channelId:'302',playbackStarted:true},'completed');
recordPetInteraction({_id:'p2',channelId:'302',playbackStarted:false},'completed');
recordAlertDelivered('302','alert1',new Date(t),2);
const offline={channelID:'302',endedAt:new Date(),eventKey:'fixture:offline'};
await recordStreamOfflineEvent(offline);
await recordStreamOfflineEvent(offline);
await waitForWrites();
const calls=()=>fs.readFileSync(dir+'/growth.jsonl','utf8').trim().split('\n').map(line=>JSON.parse(line));
const events=()=>calls().flatMap(c=>c.data.events??[]);
for(let i=0;i<60;i++) {
  await drain(runtime,'runtime');
  const delivered=events();
  if (['module_used','product_action','signup','link','module_metric','stream_ended'].every(t=>delivered.some(e=>e.type===t))
      && delivered.filter(e=>e.type==='link').length>=2 && delivered.filter(e=>e.type==='module_metric').length>=11
      && delivered.filter(e=>e.type==='module_used'&&e.module==='tts').length>=3) break;
  await new Promise(resolve=>setTimeout(resolve,100));
}
const sent=events();
const of=type=>sent.filter(e=>e.type===type);
assert.equal(of('account_authorized').length,2);
assert.equal(of('product_action').length,1);
assert.equal(of('feature_configured').length,2);
assert.equal(of('visit').length,1);
assert.equal(of('registration_started')[0].anon_ref,ids.anonRef(visitor));
assert.ok(of('link').some(e=>e.anon_ref===ids.anonRef(visitor)&&e.creator_ref===ref));
assert.equal(of('signup').length,1);
assert.equal(of('signup')[0].creator_ref,ids.creatorRef(String(created._id)));
assert.ok(of('link').some(e=>e.anon_ref===ids.anonRef('d'.repeat(32)) && e.creator_ref===of('signup')[0].creator_ref));
assert.equal(of('dashboard_return').length,1);
assert.equal(of('module_used')[0].creator_ref,ref);
assert.ok(!JSON.stringify(sent).includes('owner302'));
const speech=of('module_used').filter(e=>e.module==='tts');
for (const [id,tier,credits] of [['tts-1','ai',12],['tts-2','quality',1],['tts-3','standard',undefined]]) {
  const eventID=ids.eventId({type:'module_used',platform:'twitch',channelId:'302',receipt:'tts/'+id});
  const line=speech.find(e=>e.event_id===eventID);
  assert.ok(line,tier);
  assert.deepEqual([line.voice_tier,line.tts_characters,line.credits_spent,line.input_origin],[tier,3,credits,'twitch']);
}
assert.throws(()=>serializeEvent({...speech[0],voice_tier:'minimax'}),/voice_tier/);
assert.deepEqual(of('module_used').map(e=>e.module).sort(),['ai','alerts','overlays','pets','tts','tts','tts']);
const quantity=(module,metric)=>of('module_metric').filter(e=>e.module===module&&e.metric===metric).reduce((n,e)=>n+e.value,0);
assert.deepEqual(['requests','tokens','credits'].map(k=>quantity('ai',k)),[2,88,3]);
assert.equal(quantity('alerts','delivered'),2);
assert.equal(quantity('overlays','component'),1);
assert.equal(quantity('overlays','active_seconds'),12);
assert.equal(quantity('pets','active_seconds'),12);
assert.equal(quantity('pets','sessions'),1);
assert.equal(quantity('pets','interactions'),1);
assert.ok(!JSON.stringify(sent).includes('fixture-secret-source'));
assert.equal(of('stream_ended').length,1);
assert.equal(of('stream_ended')[0].stream_seconds,Math.round((+offline.endedAt-sessionStart)/1000));
for (const type of ['module_metric','module_used','stream_ended']) for(const e of of(type)) assert.equal(e.stream_ref,ids.streamRef('twitch','302','fixture-stream'));
assert.ok(calls().filter(c=>c.role==='PRODUCT').every(c=>c.data.events.every(e=>e.type==='product_action')));
assert.ok(calls().filter(c=>c.role==='INGEST').every(c=>c.data.events.every(e=>e.type!=='product_action')));
await growth.recordChannel('302',{type:'module_used',module:'ai',receipt:'before-optout'});
assert.ok(await runtime.findOne({creator_ref:ref}));
const disabled = {...defaults,version:1,product_analytics:false,wrapped:false};
assert.equal((await pref('301',disabled)).status,200);
await growth.recordChannel('302',{type:'module_used',module:'ai',receipt:'after-optout'});
assert.equal(await runtime.countDocuments({creator_ref:ref}),0);
assert.equal((await pref('301',{...defaults,version:2})).status,200);
await growth.recordChannel('302',{type:'module_used',module:'ai',receipt:'after-regrant'});
assert.equal(await runtime.countDocuments({creator_ref:ref}),1);
const unavailable=dir+'/unavailable';
fs.writeFileSync(unavailable,'');
assert.equal((await call('/auth/account','DELETE',null,'test-101')).status,500);
assert.ok(await Users.exists({_id:other._id}));
fs.unlinkSync(unavailable);
const otherRef=ids.creatorRef(String(other._id));
const linkedVisitor='a'.repeat(32);
await growth.collectAcquisition({...visit,visitor:linkedVisitor});
growth.recordLogin(String(other._id),linkedVisitor,false);
await waitForWrites();
assert.ok(await runtime.findOne({creator_ref:otherRef}));
assert.equal((await call('/auth/account','DELETE',null,'test-101')).status,200);
assert.equal(await Users.exists({_id:other._id}),null);
assert.equal(await runtime.countDocuments({creator_ref:otherRef}),0);
assert.equal(await runtime.countDocuments({anon_ref:ids.anonRef(linkedVisitor)}),0);
assert.equal(await runtime.countDocuments({creator_ref:ref}),1);
assert.equal(await (await queues()).product.countDocuments({creator_ref:otherRef}),0);
assert.ok(await Users.exists({_id:owner._id}));
assert.ok(calls().some(c=>c.role==='ERASE'&&c.ref===ids.creatorRef(String(other._id))));
console.log('Verified API acquisition, owner roles, multi-account login, grant, execution and failed/successful erasure');
// Kick has no native feed yet. Verify the common adapter with a supplied
// provider stream ID, including an observation repeated within the throttle.
const sighting={type:'stream_observed',streamId:'live-701',occurredAt:new Date(),receipt:'kick-sample-1'};
await growth.recordChannel('101',sighting,'kick');
await growth.recordChannel('101',{...sighting,receipt:'kick-sample-2'},'kick');
await growth.recordChannel('303',sighting,'twitch');
await growth.recordChannel('101',{type:'module_used',module:'commands',receipt:'same-message',streamId:sighting.streamId},'kick');
await growth.recordChannel('101',{type:'stream_ended',streamId:sighting.streamId,stream_seconds:300,occurredAt:new Date()},'kick');
await waitForWrites();
await drain(runtime,'runtime');
const kickRows=events().filter(e=>e.platform==='kick' && e.stream_ref);
assert.deepEqual(kickRows.map(e=>e.type).sort(),['module_used','stream_ended','stream_observed']);
assert.equal(kickRows.find(e=>e.type==='stream_observed').bot_state,'enabled');
assert.equal(events().filter(e=>e.type==='stream_observed').length,1);
for(const row of kickRows) {
  assert.equal(row.creator_ref,ref);
  assert.equal(row.channel_ref,ids.channelRef('kick','101'));
  assert.equal(row.stream_ref,ids.streamRef('kick','101',sighting.streamId));
}
console.log('Verified supplied Kick session, multi-account attribution, repeat suppression and bot exclusion');
const {healthCounters}=await import('/app/dist/utils/growth/health_counters.js');
await healthCounters().stop();
const deliveryStats=(await (await report('health','report-owner')).json()).data;
const producer=deliveryStats.producers.find(p=>p.name==='api');
assert.ok(producer?.queued>=1 && Date.parse(producer.last_event_at)>0 && Date.parse(producer.last_seen_at)>0);
assert.ok(deliveryStats.queues.some(q=>q.name==='runtime' && q.accepted>=1));
assert.doesNotMatch(JSON.stringify(deliveryStats),/creator_ref|anon_ref|event_id|fixture-|Bearer|mongodb:|private|customerId/);
console.log('Verified api producer counters and runtime acknowledgements');
process.exit(0);
