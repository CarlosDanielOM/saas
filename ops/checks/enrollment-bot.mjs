// Disposable bot candidate, enrollment-fixtures/bot.json, enrollment + moderation provider stubs.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { CommandsSchema } from '/app/dist/schemas/commands.schema.js';
import { ChannelModerationSettingsSchema } from '/app/dist/schemas/channel_moderation_settings.schema.js';
import { messageHandler } from '/app/dist/handlers/message.handler.js';
import { startGrowth, recordChannel } from '/app/dist/utils/growth/enrollment.js';
import { createGrowthIds } from '/app/dist/utils/growth/events.js';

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
const file='/tmp/saas-fixtures/growth.jsonl';
for (let n=0;n<50&&!fs.existsSync(file);n++) await new Promise(resolve=>setTimeout(resolve,100));
assert.ok(fs.existsSync(file),'expected successful offline command delivery');
const calls=fs.readFileSync(file,'utf8').trim().split('\n').map(line=>JSON.parse(line));
const events=calls.flatMap(c=>c.data.events);
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
assert.equal(events.length,1);
assert.deepEqual(events[0],{type:'module_used',module:'commands',scope:'authorized',platform:'twitch',occurred_at:events[0].occurred_at,
    creator_ref:ids.creatorRef(String(user._id)),channel_ref:ids.channelRef('twitch',channelID),
    event_id:ids.eventId({type:'module_used',platform:'twitch',channelId:channelID,receipt:'commands/fixture-check'})});
console.log('Verified successful offline command only, with no text, viewer or bot identity');
process.exit(0);
