import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { appendFileSync, writeFileSync } from 'node:fs';

assert.equal(process.env.MONGO_URI, 'mongodb://mongo:27017/clip_worker_test');
assert.equal(process.env.DRAGONFLY_HOST, 'redis');
const root = '/tmp/saas-fixtures/';
globalThis.clipLog = entry => appendFileSync(root + 'events', JSON.stringify(entry) + '\n');
function stub(source) {
    return { url: 'data:text/javascript,' + encodeURIComponent(source), shortCircuit: true };
}

// Limit the supervised runtime to the real clip worker. Replace only external effects.
registerHooks({
    resolve(name, context, next) {
        const parent = context.parentURL || '';
        if (parent.endsWith('/workers/cron.index.js') && name === 'node:child_process') {
            return stub(`
                import { spawn as actual } from 'node:child_process';
                import { EventEmitter } from 'node:events';
                export function spawn(cmd, args, opts) {
                    if (args[0].endsWith('/vod_clip_recommender.worker.js')) return actual(cmd, args, opts);
                    return Object.assign(new EventEmitter(), {pid:0, exitCode:null, signalCode:null, kill:()=>true});
                }`);
        }
        if (parent.endsWith('/vod_clip_recommendation_runner.js')) {
            if (name === 'node:child_process') return stub(`
                import { spawn as actual } from 'node:child_process';
                export function spawn(cmd, args, opts) {
                    if (cmd !== 'yt-dlp') return actual(cmd, args, opts);
                    return actual('cp', ['/tmp/saas-fixtures/source.mp4', args[args.indexOf('-o')+1]], opts);
                }`);
            if (name.endsWith('/polarsh.js')) return stub(`
                export async function ingestPolarSHEvent({channelID,cost,externalId}) {
                    globalThis.clipLog({type:'charge',channelID,cost,externalId});
                    return {error:false};
                }`);
        }
        if (parent.includes('/clip_recommendations/') && name.endsWith('/s3.js')) return stub(`
            import {writeFileSync} from 'node:fs';
            export const BUCKET='fixture', getS3PublicObjectUrl=k=>'https://fixture.invalid/'+k;
            export const s3Client={send:async ({input})=>{
                if (input.Key) {
                    globalThis.clipLog({type:'upload',key:input.Key});
                    writeFileSync('/tmp/saas-fixtures/'+input.Key.split('/')[1]+'.mp4', input.Body);
                }
                return {};
            }};`);
        return next(name, context);
    }
});

let transientFailures = 0;
globalThis.fetch = async (url, opts) => {
    assert.equal(url, 'https://openrouter.ai/api/v1/chat/completions');
    const body = JSON.parse(opts.body);
    const channelID = body.user;
    const es = channelID === '7102';
    const [prompt, media] = body.messages[0].content;
    const audio = media.type === 'input_audio';
    const provider = audio ? 'Alibaba' : 'Meta';
    assert.deepEqual(body.provider, {only:[provider.toLowerCase()], allow_fallbacks:false, data_collection:'deny'});
    assert.equal(body.model, audio ? 'qwen/qwen3.8-omni-flash' : 'meta/muse-ember-1.1');
    assert.match(prompt.text, es ? /descriptions in Spanish/ : /descriptions in English/);
    const first = prompt.text.includes('[0,300)');
    globalThis.clipLog({type:audio?'audio':'video',channelID,first});
    const reply = result => Response.json({
        provider, model:body.model, choices:[{finish_reason:'stop',message:{content:JSON.stringify(result)}}]
    });
    if (audio) {
        assert.equal(media.input_audio.format, 'mp3');
        assert.ok(media.input_audio.data.length > 10000);
        if (channelID === '7103') return reply({moments:[]});
        if (channelID === '7104') return Response.json({error:'fixture'}, {status:403});
        if (channelID === '7105') {
            if (first) return reply({moments:[
                {start:284,payoff:291,end:301,decision:'keep',score:98,title:'Setup'},
                {start:285,payoff:293,end:302,decision:'keep',score:95,title:'Duplicate setup'}
            ]});
            if (!prompt.text.includes('Duration 330s')) return reply({moments:[]});
            return reply({moments:[{start:13,payoff:18,end:26,decision:'keep',score:90,title:'Reaction'}]});
        }
        if (first) return reply({moments:[{start:295,payoff:303,end:308,decision:'keep',score:99,title:'Outside core'}]});
        assert.match(prompt.text, /\[15,36/);
        return reply({moments:[
            {start:13,payoff:18,end:26,decision:'keep',score:90,title:es?'Un chiste':'A joke'},
            {start:12,payoff:19,end:25,decision:'keep',score:60,title:'Duplicate'}
        ]});
    }
    assert.equal(media.type, 'video_url');
    if (channelID === '7105') {
        if (prompt.text.includes('"remate":15,')) {
            return reply({start:19,payoff:24,end:31,decision:'keep',reason:'First view'});
        }
        // Exhaust the client's two attempts on the second review. The queue must retry.
        if (transientFailures++ < 2) return new Response(null,{status:503});
    }
    assert.match(prompt.text, /"inicio":8,"remate":13,"fin":21/);
    assert.match(prompt.text, /Corte breve sugerido: \[8,20\]/);
    writeFileSync(root+'model.mp4', Buffer.from(media.video_url.url.split(',')[1], 'base64'));
    if (es) return reply({decision:'reject',reason:'Falta el remate.'});
    return reply({start:7,payoff:15,end:19,decision:'keep',title:'Better title',
        reason:'Complete punchline and reaction.'});
};
