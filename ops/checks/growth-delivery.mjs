// Disposable Mongo and Redis only. Interrupt the isolated worker between attempts.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import {setTimeout as sleep} from 'node:timers/promises';
import {getMongoDBConnection} from '/app/dist/utils/databases/mongodb.database.js';
import {createGrowthIds} from '/app/dist/utils/growth/events.js';
import {saveEvent,queues} from '/app/dist/utils/growth/delivery.js';
import {recordChannel} from '/app/dist/utils/growth/enrollment.js';
import {ttsGrowthDetails} from '/app/dist/utils/growth_producers.js';
import Users from '/app/dist/schemas/users.schema.js';

assert.equal(process.env.SAAS_TARGET,'cron');
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/growth_delivery_test');
const dir='/tmp/saas-fixtures/';
const lines=file=>fs.existsSync(dir+file)?fs.readFileSync(dir+file,'utf8').trim().split('\n'):[];
const until=async (fn,what)=>{
    for(let i=0;i<240;i++){if(await fn())return;await sleep(100);}
    assert.fail(what);
};
await getMongoDBConnection('growth-check');
const {runtime}=await queues();
await until(async()=>await runtime.indexExists('expires_at_ttl').catch(()=>false),'TTL index');
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
const user=await Users.create({name:'fixture',accounts:[{id:'785',type:'twitch',actived:true,has_permissions:true}]});
process.env.CRON_SUPERVISOR='true';
delete process.env.GROWTH_URL;
delete process.env.GROWTH_INGEST_KEY;
await recordChannel('785',{type:'module_used',module:'timers',receipt:'scheduled'});
const ref=ids.creatorRef(String(user._id));
await until(async()=>await runtime.findOne({creator_ref:ref,attempts:1,lease:null}),'failed row was not retained');
const [pid]=lines('starts');
assert.match(fs.readFileSync('/proc/'+pid+'/cmdline','utf8'),/growth_delivery\.worker\.js/);
process.kill(Number(pid),'SIGTERM');
await until(()=>lines('starts').length===2,'supervisor did not restart delivery');
fs.writeFileSync(dir+'ready','1');
await until(async()=>!await runtime.findOne({creator_ref:ref}),'restart did not deliver');
const [first,retry]=lines('requests').map(x=>JSON.parse(x));
assert.deepEqual(first,retry);
assert.equal(first[0].scope,'authorized');
assert.equal(first[0].module,'timers');
assert.equal(first[0].creator_ref,ref);
await recordChannel('785',{type:'module_used',module:'tts',receipt:'speech-quality',
    ...ttsGrowthDetails({provider:'minimax',text:'hello 👋',source:'chat-command',credits:2})});
const speech=()=>lines('requests').flatMap(row=>JSON.parse(row)).find(e=>e.module==='tts');
await until(()=>speech(),'Quality TTS delivery');
assert.deepEqual([speech().voice_tier,speech().tts_characters,speech().credits_spent],['quality',7,2]);
for(const value of [400,401,402]) assert.ok(await saveEvent({
    event_id:ids.eventId({type:'module_metric',receipt:String(value)}),type:'module_metric',
    creator_ref:ref,channel_ref:ids.channelRef('twitch','785'),occurred_at:new Date(),
    platform:'twitch',scope:'authorized',module:'ai',metric:'tokens',value,
}));
await until(async()=>await runtime.countDocuments()===1&&await runtime.findOne({dead:'rejected'}),'bad event isolation');
assert.equal(JSON.parse((await runtime.findOne()).body).value,401);
const defense=await import('/app/dist/utils/follow_defense_actions.js');
const {FollowDefenseSettingsSchema}=await import('/app/dist/schemas/follow_defense_settings.schema.js');
await FollowDefenseSettingsSchema.create({channelID:'785',attackThreshold:500});
for(const eventID of ['repeat','applied']) {
    await defense.enqueueFollowDefenseBan({eventID,channelID:'785',channelLogin:'fixture',channelName:'fixture',
        followerID:eventID,followerName:'Viewer',followerLogin:'viewer',followedAt:new Date().toISOString(),receivedAt:Date.now()},
        'DimaBot follow defense attack mode');
    const outcome=eventID==='repeat'?{error:true,status:400,message:'The user specified in the user_id field is already banned.'}:{error:false,message:'ok'};
    await until(()=>defense.processFollowDefenseAction(async()=>outcome),'defense result');
}
const decisions=()=>lines('requests').flatMap(row=>JSON.parse(row)).filter(e=>e.module==='moderation');
await until(()=>decisions().length>0,'applied ban delivery');
assert.equal(decisions().length,1);
assert.deepEqual([decisions()[0].action,decisions()[0].reason,decisions()[0].outcome],['ban','follow_bot','applied']);
console.log('Verified only applied follow defense actions count');
console.log('Verified isolated growth worker, role keys, TTL, Mongo durability across 503 and SIGTERM, stable retry and rejected event isolation');
const {growthHealth}=await import('/app/dist/utils/growth/health.js');
await until(async()=>{
    const h=await growthHealth();
    const q=h.queues.find(q=>q.name==='runtime');
    return q?.accepted>=4 && q.rejected===1 && q.dead===1 && h.producers.some(p=>p.name==='cron' && Date.parse(p.last_seen_at)>0);
},'delivery counters and cron heartbeat');
console.log('Verified runtime acknowledgements, rejection and queue diagnostics');
process.exit(0);
