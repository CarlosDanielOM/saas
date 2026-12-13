// Run only growth-commercial under the real supervisor in disposable verification.
import fs from 'node:fs';
import {registerHooks} from 'node:module';
import assert from 'node:assert/strict';
assert.equal(process.env.MONGO_URI,'mongodb://mongo:27017/growth_commercial_test');
const UNDER_TEST = ['growth_commercial'];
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
        return nextResolve(specifier, context);
    },
});

if (process.env.CRON_WORKER_NAME==='growth-commercial') {
    assert.equal(process.env.GROWTH_INGEST_KEY,undefined);
    assert.ok(process.env.GROWTH_HMAC_KEY && process.env.GROWTH_BUSINESS_KEY);
    const dir='/tmp/saas-fixtures/';
    fs.appendFileSync(dir+'starts',process.pid+'\n');
    globalThis.fetch=async (url,options)=>{
        const headers=new Headers(options.headers);
        if(String(url)!=='http://dima-growth:3212/v1/commercial/events' || options.method!=='POST' ||
            headers.get('authorization')!=='Bearer '+process.env.GROWTH_BUSINESS_KEY) {
            fs.writeFileSync(dir+'unexpected','1');
            throw new Error('Rejected unexpected fixture request');
        }
        const {events}=JSON.parse(options.body);
        fs.appendFileSync(dir+'requests',JSON.stringify(events)+'\n');
        if(!fs.existsSync(dir+'ready')) return new Response(null,{status:503});
        if(events.some(e=>e.credits===440404)) return new Response(null,{status:409});
        fs.appendFileSync(dir+'accepted',JSON.stringify(events)+'\n');
        return Response.json({accepted:events.length,deduplicated:0});
    };
}
