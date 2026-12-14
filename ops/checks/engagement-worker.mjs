import assert from 'node:assert/strict';
import fs from 'node:fs';
import {createRequire} from 'node:module';
import {setTimeout as wait} from 'node:timers/promises';
import {createGrowthIds} from '/app/dist/utils/growth/events.js';

assert.equal(process.env.SAAS_TARGET,'cron');
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/saas_stream_engagement_test');
const {MongoClient}=createRequire('/app/package.json')('mongodb');
const mongo=new MongoClient(process.env.MONGO_URI);
const dir='/tmp/saas-fixtures/';
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
try {
  await mongo.connect();
  const db=mongo.db();
  const read=async()=> (await db.collection('growth_outbox').find({}).toArray()).map(x=>JSON.parse(x.body));
  const deadline=Date.now()+30000;
  let events=[];
  while(Date.now()<deadline) {
    events=await read();
    if(events.length>=3&&await db.collection('streamsessions').countDocuments({sample_count:{$gt:0}})===4) break;
    await wait(250);
  }
  assert.equal(await db.collection('streamsessions').countDocuments({sample_count:{$gt:0}}),4,'worker did not sample all fixture streams');
  assert.equal(fs.readFileSync(dir+'starts','utf8').trim().split('\n').length,1,'unexpected worker restart');
  assert.ok(fs.existsSync(dir+'requests'));
  events=await read();
  assert.ok(events.length>=3,'missing quiet observations');
  assert.ok(events.every(e=>e.type==='stream_observed' && e.platform==='twitch' && !e.module && !e.count));
  for (const [i,id] of ['84601','84602','84603','84604'].entries()){
    const owner=await db.collection('users').findOne({'accounts.id':id});
    const rows=events.filter(e=>e.creator_ref===ids.creatorRef(String(owner._id)));
    if(i===3){assert.equal(rows.length,0,'bot identity counted as creator');continue;}
    assert.ok(rows.length>0,'missing broadcaster '+i);
    for(const e of rows) {
      assert.equal(e.bot_state,i===2?'disabled':'enabled');
      assert.equal(e.channel_ref,ids.channelRef('twitch',id));
      assert.equal(e.stream_ref,ids.streamRef('twitch',id,'975'+id));
      assert.doesNotMatch(JSON.stringify(e),/private|title|viewer|user_id|login|game_name/i);
    }
  }
  assert.equal(new Set(events.map(e=>e.stream_ref)).size,3);
  // Start a different stream via the real journal after the initial snapshot.
  // A stale event and a test delivery must never become live evidence.
  const owner=await db.collection('users').findOne({'accounts.id':'84601'});
  const now=Date.now();
  for(const [id,source,age] of [['85901','twitch-eventsub',1000],['85902','twitch-eventsub',3600000],['85903','twitch-eventsub-test',1000]]) {
    await db.collection('users').insertOne({name:'fixture'+id,accounts:[{type:'twitch',id,actived:true,has_permissions:true}]});
    const occurredAt=new Date(now-age),streamID='321'+id;
    const eventKey=[source,id,'stream.started'].join(':');
    await db.collection('domain_events').insertOne({source,sourceEventId:id,eventKey,streamID,
       schemaVersion:1,dispatchPending:true,topic:'channel',type:'stream.started',channelID:id,subject:{provider:'twitch',kind:'streaming-account',id},
       metadata:{originalEventType:'stream.online',messageTimestamp:occurredAt.toISOString()},
       occurredAt,journaledAt:new Date(),expiresAt:new Date(now+86400000),
       payload:{subscription:{type:'stream.online'},event:{id:streamID,broadcaster_user_id:id,broadcaster_user_login:'fixture'+id,started_at:occurredAt.toISOString()}}});
  }
  const transitions={channelID:{$in:['85901','85902','85903']}};
  const succeeded=()=>db.collection('domain_event_deliveries').countDocuments({consumer:'stream-analytics-v1',status:'succeeded'});
  const until=Date.now()+35000;
  while(Date.now()<until) {
    if(await succeeded()===3 && (await read()).length>events.length)break;
    await wait(250);
  }
  assert.equal(await succeeded(),3,'all three transitions processed');
  assert.equal(await db.collection('streamsessions').countDocuments(transitions),2,'test transitions ignored');
  const observed=(await read()).filter(e=>!events.some(prev=>prev.event_id===e.event_id));
  assert.equal(observed.length,1,'only the fresh provider event counts');
  assert.equal(observed[0].bot_state,'enabled');
  assert.equal(observed[0].stream_ref,ids.streamRef('twitch','85901','32185901'));
  assert.notEqual(observed[0].creator_ref,ids.creatorRef(String(owner._id)));
  console.log('Verified fresh stream.online and excluded test and stale observations through the deployed consumer');
  console.log('Verified real stream worker with fresh mocked Twitch samples, quiet full/chat-only channels, disabled account and custom-bot exclusion');
} finally {await mongo.close();}
