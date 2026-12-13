// Read-only after adding the growth environment to the API, bot or cron.
import assert from 'node:assert/strict';
assert.ok(['api','bot','cron'].includes(process.env.SAAS_TARGET));
const api = process.env.SAAS_TARGET === 'api';
const {GROWTH_URL:url,GROWTH_INGEST_KEY:ingest,GROWTH_HMAC_KEY:hmac}=process.env;
assert.ok(url==='http://dima-growth:3212' && ingest?.length>=32 && hmac?.length>=32 && hmac!==ingest);
for (const name of ['READ','BUSINESS','SIGNALS']) assert.ok(!process.env['GROWTH_'+name+'_KEY']);
for (const name of ['PRODUCT','ERASE','PREFERENCES']) assert.ok(api ? process.env['GROWTH_'+name+'_KEY']?.length>=32 : !process.env['GROWTH_'+name+'_KEY']);
const get=(path,key)=>fetch(url+path,{headers:key?{authorization:'Bearer '+key,'X-Creator-Ref':'0'.repeat(64)}:{},
    signal:AbortSignal.timeout(4000),redirect:'error'});
assert.equal((await get('/health')).status,200);
assert.equal((await get('/v1/preferences',ingest)).status,401);
if (api) assert.equal((await get('/v1/preferences',process.env.GROWTH_PREFERENCES_KEY)).status,200);
console.log('Growth health, role separation and private network verified for '+process.env.SAAS_TARGET);
