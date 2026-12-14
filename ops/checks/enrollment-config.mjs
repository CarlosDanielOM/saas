// Read-only after adding the growth environment to the API, bot or cron.
import assert from 'node:assert/strict';
assert.ok(['api','bot','cron'].includes(process.env.SAAS_TARGET));
const api = process.env.SAAS_TARGET === 'api';
const {GROWTH_URL:url,GROWTH_INGEST_KEY:ingest,GROWTH_HMAC_KEY:hmac}=process.env;
assert.ok(url==='http://dima-growth:3212' && ingest?.length>=32 && hmac?.length>=32 && hmac!==ingest);
for (const name of ['READ','SIGNALS']) assert.ok(!process.env['GROWTH_'+name+'_KEY']);
assert.ok(process.env.SAAS_TARGET === 'cron' ? process.env.GROWTH_BUSINESS_KEY?.length>=32 : !process.env.GROWTH_BUSINESS_KEY);
for (const name of ['ADMIN_READ','PRODUCT','ERASE','PREFERENCES']) assert.ok(api ? process.env['GROWTH_'+name+'_KEY']?.length>=32 : !process.env['GROWTH_'+name+'_KEY']);
const get=(path,key)=>fetch(url+path,{headers:key?{authorization:'Bearer '+key,...(path.startsWith('/v1/preferences')?{'X-Creator-Ref':'0'.repeat(64)}:{})}:{},
    signal:AbortSignal.timeout(4000),redirect:'error'});
assert.equal((await get('/health')).status,200);
assert.equal((await get('/v1/preferences',ingest)).status,401);
if (api) assert.equal((await get('/v1/preferences',process.env.GROWTH_PREFERENCES_KEY)).status,200);
console.log('Growth health, role separation and private network verified for '+process.env.SAAS_TARGET);
if (api) {
    const response=await get('/v1/commercial?days=30',process.env.GROWTH_ADMIN_READ_KEY);
    assert.equal(response.status,200);
    assert.equal((await response.json()).window.days,30);
}
if (process.env.SAAS_TARGET==='cron') {
    for(const route of ['/v1/commercial','/v1/preferences']) assert.equal((await get(route,process.env.GROWTH_BUSINESS_KEY)).status,401);
}
if (api) {
    for(const path of ['/v1/insights?days=30','/v1/engagement?days=30','/v1/experiments']) {
        assert.equal((await get(path,ingest)).status,401);
        const response=await get(path,process.env.GROWTH_ADMIN_READ_KEY);
        assert.equal(response.status,200);
        const body=await response.json();
        if (path.startsWith('/v1/insights')) assert.equal(body.stages.length,6);
        else if (path.startsWith('/v1/engagement')) {
            const t=body.totals;
            assert.equal(body.active_creators,body.module_creators+body.enabled_only_creators);
            assert.equal(t.streams,t.used+t.quiet_enabled+t.disabled+t.unknown);
        } else assert.equal(typeof body.enabled,'boolean');
    }
}
