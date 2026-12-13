// Run only against the disposable cron candidate with growth-commercial-fixtures.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import {setTimeout as sleep} from 'node:timers/promises';
import {getMongoDBConnection} from '/app/dist/utils/databases/mongodb.database.js';
import {createGrowthIds} from '/app/dist/utils/growth/events.js';
import {vetoKey} from '/app/dist/utils/growth/commercial_store.js';
import Users from '/app/dist/schemas/users.schema.js';
import {DomainEventSchema as Journal} from '/app/dist/schemas/domain_event.schema.js';
import Receipts from '/app/dist/schemas/ai_usage_receipt.schema.js';
import {PRODUCT_IDS} from '/app/dist/utils/referral.js';
import {CREDIT_PACK_DEFINITIONS} from '/app/dist/utils/credit_packs.js';
import {normalizePolarDomainEvent} from '/app/dist/domain_events/polar_events.js';

assert.equal(process.env.SAAS_TARGET,'cron');
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/growth_commercial_test');
const root='/tmp/saas-fixtures/';
const lines=file=>fs.existsSync(root+file)?fs.readFileSync(root+file,'utf8').trim().split('\n'):[];
const events=file=>lines(file).flatMap(line=>JSON.parse(line));
const until=async (check,label,timeout=30000)=>{
  const deadline=Date.now()+timeout;
  do{if(await check())return;await sleep(250)}while(Date.now()<deadline);
  assert.fail('Timed out waiting for '+label);
};
const mongo=await getMongoDBConnection('commercial-check');
const db=mongo.connection.db;
const cursors=db.collection('growth_commercial_state');
await until(async()=>await cursors.countDocuments()===2,'first cutoff');
const sources=await cursors.find({}).toArray();
await sleep(1500);
const channelID='885551',customerId='customer-private',name='private-fixture';
const user=await Users.create({name,accounts:[{id:channelID,type:'twitch',name},{id:'885553',type:'twitch',account_role:'bot'}],plan_tier:'premium',polar_sh_customer_id:customerId});
const veto=await Users.create({name:'other',accounts:[{id:'885552',type:'twitch',name:'other'}],polar_sh_customer_id:'veto-private'});
const ids=createGrowthIds(process.env.GROWTH_HMAC_KEY);
const creator=ids.creatorRef(String(user._id));
await db.collection('growth_delivery_preferences').insertOne({_id:vetoKey(ids.creatorRef(String(veto._id))),version:1,blocked:true});
const now=new Date(),expiry=new Date(+now+86400000);
let serial=0;
async function journal(type,data){
  const webhookId='delivery-private-'+ ++serial;
  const event=normalizePolarDomainEvent({webhookId,event:{type,timestamp:now,data}});
  await Journal.create({...event,eventKey:'polar:'+webhookId,ownerUserId:String(user._id),expiresAt:expiry});
}
const subscription={id:'subscription-private',customerId,productId:PRODUCT_IDS.PREMIUM,
  status:'active',currentPeriodEnd:expiry,recurringInterval:'month',amount:900,currency:'usd',cancelAtPeriodEnd:true,endsAt:expiry};
const order={id:'order-private',customerId,productId:PRODUCT_IDS.PREMIUM,paid:true,totalAmount:900,currency:'usd',status:'paid',
    subscriptionId:subscription.id,subscription};
await journal('order.paid',order);
await journal('order.paid',{...order,id:'trial-private',totalAmount:0});
await journal('subscription.updated',subscription);
await journal('order.paid',{...order,id:'pack-private',productId:CREDIT_PACK_DEFINITIONS[0].id,totalAmount:500,subscriptionId:null,subscription:null});
const receipt={channelID,customerId,occurredAt:now,entryKind:'usage',category:'tts',operation:'synthesize',credits:15,
    costUsd:0.000123456,actorLogin:name,provider:'fish',itemized:true,retentionTier:'premium',expiresAt:expiry};
await Receipts.insertMany([{}, {credits:440404}, {entryKind:'adjustment',credits:-8000,adjustmentType:'purchased_pack'},
  {category:'ai_chat',credits:27,costUsd:null},{credits:33,occurredAt:new Date(+now-86400000)}, {credits:77,channelID:'885553'},
  {channelID:'885552',customerId:'veto-private',credits:90}
].map((row,i)=>({...receipt,entryId:'private-receipt-'+i,...row})));
await until(()=>lines('requests').length,'delivery after settlement delay',105000);
const failed=events('requests');
assert.ok(failed.length);
const [pid]=lines('starts');
assert.match(fs.readFileSync('/proc/'+pid+'/cmdline','utf8'),/growth_commercial\.worker\.js/);
process.kill(Number(pid),'SIGTERM');
await until(()=>lines('starts').length===2,'isolated worker restart');
fs.writeFileSync(root+'ready','1');
await until(()=>events('accepted').length>=6,'recovery and poison split',50000);
const acknowledged=events('accepted');
assert.equal(acknowledged.length,6);
assert.ok(acknowledged.every(e=>e.creator_ref===creator));
assert.ok(acknowledged.some(e=>failed.some(f=>e.event_id===f.event_id)));
assert.ok(!fs.existsSync(root+'unexpected'));
assert.doesNotMatch(JSON.stringify(acknowledged),/private|88555|actorLogin|customerId|entryId|eventKey/);
const of=type=>acknowledged.filter(e=>e.type===type);
assert.equal(of('subscription_paid').length,1);
assert.equal(of('subscription_paid')[0].amount_cents,900);
assert.equal(of('subscription_state')[0].status,'canceling');
assert.equal(of('subscription_state')[0].subscription_ref,of('subscription_paid')[0].subscription_ref);
assert.equal(of('pack_paid')[0].amount_cents,500);
assert.deepEqual(of('usage').map(e=>e.credits).sort((a,b)=>a-b),[15,27]);
assert.equal(of('usage').find(e=>e.feature==='tts').cost_nanos,123456);
assert.equal(of('usage').find(e=>e.feature==='ai').cost_nanos,undefined);
assert.equal(of('grant')[0].credits,8000);
assert.equal(of('grant')[0].kind,'pack');
for(const row of sources) {
  const end=await cursors.findOne({_id:row._id});
  assert.equal(+end.cutoff_at,+row.cutoff_at);
  assert.ok(end.cursor>row.cursor);
}
assert.equal(await Journal.countDocuments(),4);
assert.equal(await Receipts.countDocuments(),7);
console.log('Verified commercial cursor durability, signed-event normalization, credit and cost units, owner attribution, veto, zero orders, no backfill and isolated rejection.');
const {growthHealth}=await import('/app/dist/utils/growth/health.js');
await until(async()=>{
    const {commercial}=await growthHealth();
    return commercial.length===2 && commercial.every(r=>Date.parse(r.last_scan_at)>0 && typeof r.lag_seconds==='number' && r.lag_seconds>=0 && !r.halted)
        && commercial.reduce((sum,r)=>sum+r.accepted,0)>=6 && commercial.some(r=>r.rejected>0);
},'commercial ACKs, rejected row and scan timestamps',20000);
console.log('Verified both commercial source health rows');
await mongo.disconnect();
process.exit(0);
