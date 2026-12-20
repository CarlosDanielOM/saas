// Disposable bot candidate, enrollment-fixtures/bot.json, enrollment + moderation provider stubs.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { CommandsSchema } from '/app/dist/schemas/commands.schema.js';
import { ChannelModerationSettingsSchema } from '/app/dist/schemas/channel_moderation_settings.schema.js';
import { messageHandler } from '/app/dist/handlers/message.handler.js';
import { initializeQueues, drain } from '/app/dist/utils/growth/delivery.js';
import { startGrowth, recordChannel } from '/app/dist/utils/growth/enrollment.js';
import { createGrowthIds } from '/app/dist/utils/growth/events.js';
import { recordTtsCompleted, ttsGrowthDetails } from '/app/dist/utils/growth_producers.js';

assert.equal(process.env.SAAS_TARGET,'bot');
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/saas_ops_moderation_test');
for (const key of ['PRODUCT','READ','ERASE','PREFERENCES','SIGNALS','BUSINESS']) assert.equal(process.env['GROWTH_'+key+'_KEY'],undefined);
await getMongoDBConnection('enrollment-bot');
const redis=await getDragonflyClient('enrollment-bot');
startGrowth('bot');
const channelID='998801', channel='enrollmentfixture';
const user=await Users.create({name:channel, accounts:[{type:'twitch',id:'998800',account_role:'bot'},
    {type:'kick',id:channelID},{type:'twitch',id:'998802'},{type:'twitch',id:channelID,account_role:'broadcaster',actived:true,has_permissions:true}]});
await redis.hSet('accounts:twitch:'+channelID+':data',{id:channelID,name:channel,plan_tier:'pro',actived:'true'});
await redis.set('app:twitch:token','dummy-app',{EX:3600});
await redis.hSet('accounts:twitch:698614112:data',{id:'698614112',access_token:'dummy',expires_at:String(Math.floor(Date.now()/1000)+3600)});
await ChannelModerationSettingsSchema.create({channelID,channel,enabled:false});
for (const cmd of ['check','unavailable']) await CommandsSchema.create({channelID,channel,cmd,name:cmd,func:'custom',
    message:'Fixture success',cooldown:0,enabled:cmd==='check',userLevel:1});
for (const cmd of ['unknown','unavailable','check']) await messageHandler(channelID,{chatter_user_id:'viewer-id',chatter_user_login:'viewer',
    chatter_user_name:'Viewer',badges:[],message_id:'fixture-'+cmd,message:{text:'!'+cmd+' private input',fragments:[]}});
recordChannel('998800',{type:'module_used',module:'commands',receipt:'bot'});
recordChannel('998899',{type:'module_used',module:'commands',receipt:'missing'});
const queue=await initializeQueues('runtime');
const file='/tmp/saas-fixtures/growth.jsonl';
for (let n=0;n<50&&!await queue.countDocuments();n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.equal((await drain(queue,'runtime')).sent,1);
for (let n=0;n<50&&!fs.existsSync(file);n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.ok(fs.existsSync(file),'expected successful offline command delivery');
const calls=fs.readFileSync(file,'utf8').trim().split('\n').map(line=>JSON.parse(line));
const events=calls.flatMap(c=>c.data.events);
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
assert.equal(events.length,1);
assert.deepEqual(events[0],{type:'module_used',module:'commands',command_kind:'custom',plan_at_use:'free',scope:'authorized',platform:'twitch',occurred_at:events[0].occurred_at,
    creator_ref:ids.creatorRef(String(user._id)),channel_ref:ids.channelRef('twitch',channelID),
    event_id:ids.eventId({type:'module_used',platform:'twitch',channelId:channelID,receipt:'commands/fixture-check'})});
console.log('Verified successful offline command only, with no text, viewer or bot identity');
const {StreamSessionSchema}=await import('/app/dist/schemas/stream_session.schema.js');
const streamID='79334522301';
await StreamSessionSchema.create({channelID,channel,stream_id:streamID,started_at:new Date(Date.now()-10000),last_seen_live_at:new Date()});
await messageHandler(channelID,{chatter_user_id:'viewer-id',chatter_user_login:'viewer',
    chatter_user_name:'Viewer',badges:[],message_id:'fixture-live',message:{text:'!check private input',fragments:[]}});
for (let n=0;n<50&&!await queue.countDocuments();n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.equal((await drain(queue,'runtime')).sent,1);
const live=fs.readFileSync(file,'utf8').trim().split('\n').flatMap(line=>JSON.parse(line).data.events).at(-1);
assert.deepEqual(live,{...events[0],occurred_at:live.occurred_at,stream_ref:ids.streamRef('twitch',channelID,streamID),
    event_id:ids.eventId({type:'module_used',platform:'twitch',channelId:channelID,receipt:'commands/fixture-live'})});
console.log('Verified the live command carries only a platform-qualified stream reference');
recordTtsCompleted(channelID,'speech-quality',ttsGrowthDetails({provider:'minimax',text:'hello 👋',source:'chat-command',credits:2}));
for (let n=0;n<50&&!await queue.countDocuments();n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.equal((await drain(queue,'runtime')).sent,1);
const speech=fs.readFileSync(file,'utf8').trim().split('\n').flatMap(line=>JSON.parse(line).data.events).at(-1);
assert.deepEqual(speech,{type:'module_used',module:'tts',plan_at_use:'free',scope:'authorized',platform:'twitch',occurred_at:speech.occurred_at,
    creator_ref:live.creator_ref,channel_ref:live.channel_ref,stream_ref:live.stream_ref,
    event_id:ids.eventId({type:'module_used',platform:'twitch',channelId:channelID,receipt:'tts/speech-quality'}),
    voice_tier:'quality',tts_characters:7,measured_by:'cdom',input_origin:'twitch',credits_spent:2});
console.log('Verified Quality TTS completion without spoken text or provider details');
const {executeModerationAction}=await import('/app/dist/functions/moderation/execute_action.moderation.js');
for(const action of ['delete','timeout','ban','warn']){
    const outcome=await executeModerationAction({channelID,userID:'76255',username:'fixture-viewer',messageID:'private-'+action,
        messageText:'private text',rule:{id:'rule-1',type:'emote_spam',reason:'private rule reason'},
        step:{action,timeoutSeconds:action==='timeout'?60:undefined},offenseNumber:1});
    assert.equal(outcome.error,false);
}
for (let n=0;n<50&&(await queue.countDocuments())<3;n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.equal((await drain(queue,'runtime')).sent,3);
const moderation=fs.readFileSync(file,'utf8').trim().split('\n').flatMap(line=>JSON.parse(line).data.events).filter(e=>e.module==='moderation');
assert.deepEqual(moderation.map(e=>e.action).sort(),['ban','message_deleted','timeout']);
assert.ok(moderation.every(e=>e.stream_ref===live.stream_ref && e.reason==='spam'&&e.outcome==='applied'&&e.initiator==='automatic'));
assert.doesNotMatch(JSON.stringify(moderation),/private|fixture-viewer|rule-1/);
console.log('Verified applied ban, timeout and delete categories without message contents, names or rule text');
const {healthCounters}=await import('/app/dist/utils/growth/health_counters.js');
await healthCounters().stop();
const deliveryStats=await (await import('/app/dist/utils/growth/health.js')).growthHealth();
const producer=deliveryStats.producers.find(p=>p.name==='bot');
assert.ok(producer?.queued>=1 && Date.parse(producer.last_event_at)>0 && Date.parse(producer.last_seen_at)>0);
assert.ok(deliveryStats.queues.some(q=>q.name==='runtime' && q.accepted>=1));
assert.doesNotMatch(JSON.stringify(deliveryStats),/creator_ref|anon_ref|event_id|fixture-|Bearer|mongodb:|private|customerId/);
console.log('Verified bot producer counters and runtime acknowledgements');
process.exit(0);
