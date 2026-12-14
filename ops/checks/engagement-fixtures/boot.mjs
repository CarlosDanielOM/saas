// Run the stream snapshot and stream transition workers under the real supervisor in disposable verification.
import fs from 'node:fs';
import {registerHooks} from 'node:module';
import assert from 'node:assert/strict';
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/saas_stream_engagement_test');
const UNDER_TEST = ['stream_analytics','domain_events'];
globalThis.__cronCheckUnderTest = UNDER_TEST;
const source = `
import { spawn as actual } from 'node:child_process';
import { EventEmitter } from 'node:events';
const real = new RegExp('/(' + globalThis.__cronCheckUnderTest.join('|') + ')\\\\.worker\\\\.(js|ts)$');
export const spawn = (command, args, options) => {
    if (real.test(String(args?.[0] ?? ''))) return actual(command, args, options);
    const child = new EventEmitter();
    Object.assign(child, { pid: 0, exitCode: null, signalCode: null, kill: () => true });
    return child;
};`;
registerHooks({
    resolve(specifier, context, nextResolve) {
        if (specifier === 'node:child_process' && /\/workers\/cron\.index\.(js|ts)$/.test(context.parentURL ?? '')) {
            return { url: `data:text/javascript,${encodeURIComponent(source)}`, shortCircuit: true };
        }
        // Keep the real dispatcher, lease and child IPC. Only the stream analytics
        // consumer is under test; do not start unrelated jobs or external effects.
        if (specifier.endsWith('/domain_events/domain_event_consumers.js') && context.parentURL?.endsWith('/workers/domain_events.worker.js')) {
            const subset = "import {DOMAIN_EVENT_CONSUMERS as all} from 'file:///app/dist/domain_events/domain_event_consumers.js'; export const DOMAIN_EVENT_CONSUMERS=all.filter(d=>d.consumer==='stream-analytics-v1');";
            return { url: 'data:text/javascript,'+encodeURIComponent(subset), shortCircuit:true };
        }
        return nextResolve(specifier, context);
    },
});

// Startup sees quiet live streamers, without a creator visiting the dashboard.
// No real tokens or external requests. The candidate runs its normal session and outbox code.
const dir='/tmp/saas-fixtures/';
const channels=['84601','84602','84603','84604'];
const start=new Date(Date.now()-120000).toISOString();
globalThis.fetch=async input=>{
    const url=new URL(input.url??input);
    if(url.hostname==='id.twitch.tv' && url.pathname==='/oauth2/token')return Response.json({access_token:'fixture',expires_in:3600});
    if(url.hostname==='api.twitch.tv' && url.pathname==='/helix/streams'){
        const ids=url.searchParams.getAll('user_id').filter(id=>channels.includes(id));
        fs.appendFileSync(dir+'requests',JSON.stringify(ids)+'\n');
        return Response.json({data:ids.map(id=>({id:'975'+id,user_id:id,user_login:'private-fixture-'+id,
            user_name:'Private fixture',title:'Private title',type:'live',viewer_count:19,started_at:start,game_name:'Fixture'})),pagination:{}});
    }
    throw new Error('Unmocked upstream in stream engagement check');
};
if(process.env.CRON_WORKER_NAME==='stream-analytics') {
    assert.ok(process.env.GROWTH_HMAC_KEY);
    assert.equal(process.env.GROWTH_INGEST_KEY,undefined);
    assert.equal(process.env.GROWTH_BUSINESS_KEY,undefined);
    const {createRequire}=await import('node:module');
    const {MongoClient}=createRequire('/app/package.json')('mongodb');
    const client=new MongoClient(process.env.MONGO_URI);
    try {
        await client.connect();
        for(const [i,id] of channels.entries()){
            const account={type:'twitch',id,name:'user'+id,account_role:i===3?'bot':'broadcaster',
                chat_enabled:i===1,actived:i===0,has_permissions:i===0};
            await client.db().collection('users').updateOne({'accounts.id':id},{$setOnInsert:{name:'fixture'+id,plan_tier:'free',accounts:[account]}},{upsert:true});
            await client.db().collection('streamsessions').updateOne({channelID:id,stream_id:'975'+id},{$setOnInsert:{
                started_at:new Date(start),ended_at:null,status:'live',channel:account.name,sample_count:0,consecutive_offline_checks:0
            }},{upsert:true});
        }
    } finally {await client.close();}
    fs.appendFileSync(dir+'starts',process.pid+'\n');
}
