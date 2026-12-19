import '/tmp/saas-fixtures/private-s3.mjs';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { writeFile, unlink } from 'node:fs/promises';
const require = createRequire('/app/package.json');
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { getDragonflyClient } = await import('/app/dist/utils/databases/dragonfly.database.js');
const mongo = await getMongoDBConnection('overlay-test'), redis = await getDragonflyClient('overlay-test');
const { default: Users } = await import('/app/dist/schemas/users.schema.js');
const store = await import('/app/dist/overlays/store.js');
const ast = await import('/app/dist/overlays/ast.js');
const live = await import('/app/dist/overlays/live/index.js');
let channel = '990091'; const ownerToken = 'overlay-owner-fixture';
await store.Studio.init();
await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: channel }], plan_tier: 'free' });
// Studios created before 2026-11-15 start with this plain design (new ones get the Dima default alerts); this check edits it.
{ const { Studio, token: publicToken } = await import('/app/dist/overlays/store.js'), { makeScene } = await import('/app/dist/overlays/model.js'), { legacyStarterDesign } = await import('/app/dist/overlays/default-alerts-migration.js');
  const scene = makeScene('main', 'My overlay', 'starter'); scene.publicId = publicToken(); await Studio.create({ _id: channel, schemaVersion: 1, revision: 0, scenes: [scene], designs: [legacyStarterDesign()] }); }
await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: '990092' }], plan_tier: 'free' });
await redis.hSet(`token:${ownerToken}`, { id: channel, login: 'fixture', display_name: 'Fixture' });
await redis.hSet('token:overlay-other-fixture', { id: '990092', login: 'other', display_name: 'Other' });
let base = 'http://127.0.0.1:3000';
async function request(method, path, body, status = 200, token = ownerToken) {
  const res = await fetch(base + '/overlay-studio/' + path, { method, headers: { 'Content-Type': 'application/json', ...(token ? { Authorization: `Bearer ${token}` } : {}) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
  const data = await res.json(); assert.equal(res.status, status, JSON.stringify(data)); return data.data;
}
await request('GET', channel, undefined, 401, '');
await request('GET', channel+'/connections', undefined, 401, '');
await request('GET', channel+'/connections', undefined, 403, 'overlay-other-fixture');
await request('GET', '990092/connections', undefined, 200, 'overlay-other-fixture');
await request('GET', channel, undefined, 403, 'overlay-other-fixture');
await request('GET', '990092', undefined, 200, 'overlay-other-fixture');
let state = await request('GET', channel);
const id = state.scenes[0].id, publicId = state.scenes[0].publicId;
assert.match(publicId, /^[a-f0-9]{48}$/);
assert.deepEqual(state.scenes[0].widgets.find(w=>w.kind==='alert').events, ['sub','bits','follow','raid','streak','modiversary'], 'new overlays receive all alert types');
let diagnostics=await request('GET', channel+'/connections');
assert.equal(diagnostics.scenes[0].published,false);assert.deepEqual(diagnostics.scenes[0].sources,[]);
await request('GET', `public/${publicId}`, undefined, 404, '');
state.scenes[0].widgets.find(w=>w.kind==='clip').clipDesign='slash';
const original = structuredClone(state.scenes[0].widgets);
state.scenes[0].name = 'Stream test'; state.scenes[0].width = 800;
state.designs[0].events.bits.widgets[1].text = '$(user) sent $(cheer.amount) bits';
state = await request('PUT', channel, state); assert.deepEqual(state.scenes[0].widgets, original);
await request('PUT', channel, { ...state, revision: 0 }, 409);
for(const clipDesign of ['classic','third','tile','cinema','orbit','pill','hud','slash']) { const candidate=structuredClone(state);candidate.scenes[0].widgets.find(w=>w.kind==='clip').clipDesign=clipDesign;state=await request('PUT',channel,candidate);assert.equal(state.scenes[0].widgets.find(w=>w.kind==='clip').clipDesign,clipDesign); }
for(const invalid of ['unknown',12,null]) {const candidate=structuredClone(state);candidate.scenes[0].widgets.find(w=>w.kind==='clip').clipDesign=invalid;await request('PUT',channel,candidate,400);}
const misplaced=structuredClone(state);misplaced.scenes[0].widgets.find(w=>w.kind==='tts').clipDesign='classic';await request('PUT',channel,misplaced,400);

const malicious = structuredClone(state); malicious.designs[0].events.follow.widgets[1].text = '$(upper $(ban someone))';
await request('PUT', channel, malicious, 400);
assert.equal(await ast.renderTemplate('$(user): $(cheer.amount) / $(upper hello)', channel, { user_name: '<img onerror=bad>', bits: 250 }), '<img onerror=bad> : 250 / HELLO');
assert.equal(await ast.renderTemplate('$(user): $(cheer.amount)', channel, { is_anonymous: true, bits: 10 }), 'Anonymous : 10');
for (const text of ['$(amount)', '$(tts hello)', '$(ban someone)', '$(set #count 2)', '$(upper $(ban someone))']) assert.throws(() => ast.parseTemplate(text));
assert.deepEqual(await request('POST', channel + '/preview', { texts: ['$(user) / $(cheer.amount)'], kind: 'bits', user: 'Luna', amount: 150 }), ['Luna / 150']);
state = await request('POST', `${channel}/scenes/${id}/publish`, { revision: state.revision });
let published = await request('GET', `public/${publicId}`, undefined, 200, ''); assert.equal(published.channel, undefined); assert.equal(published.snapshot.width, 800);
assert.equal(published.snapshot.widgets.find(w=>w.kind==='clip').clipDesign,'slash');
const frozen = structuredClone(published.snapshot);
state.scenes[0].widgets.find(w=>w.kind==='clip').clipDesign='third';
state.designs[0].events.bits.widgets[1].text = 'New $(user) / $(cheer.amount)'; state.scenes[0].width = 1920;
state = await request('PUT', channel, state);
assert.deepEqual((await request('GET', `public/${publicId}`, undefined, 200, '')).snapshot, frozen);
async function connect(publicId, clientId = crypto.randomUUID()) {
  const ws = new WebSocket(base.replace('http:', 'ws:') + '/socket.io/?EIO=4&transport=websocket'); const messages = [], ns = `/overlay-studio/${publicId}`;
  ws.addEventListener('message', event => { const m = String(event.data); if (m.startsWith('0')) ws.send(`40${ns},${JSON.stringify({ clientId })}`); else if (m === '2') ws.send('3'); else messages.push(m); });
  const wait = async predicate => { for (let i=0;i<120;i++) { const found = messages.find(predicate); if(found)return found; await new Promise(r=>setTimeout(r,50)); } throw new Error('Socket timeout: '+JSON.stringify(messages)); };
  const events = () => messages.filter(m=>m.startsWith(`42${ns},`)).map(m=>JSON.parse(m.slice(m.indexOf(',')+1)));
  // The namespace connect ack carries the socket id: a TTS owner proves itself with clientId + socketId.
  const socketId = () => { const m = messages.find(m => m.startsWith(`40${ns},`)); return m ? JSON.parse(m.slice(m.indexOf(',') + 1)).sid : null; };
  return { ws, wait, events, clientId, socketId, health: body=>ws.send(`42${ns},${JSON.stringify(['overlay-health',body])}`), ack: id=>ws.send(`42${ns},${JSON.stringify(['overlay-ended',id])}`) };
}
const a = await connect(publicId), b = await connect(publicId);
await a.wait(m=>m.includes('overlay-state')); await b.wait(m=>m.includes('overlay-state'));
async function waitDiagnostics(predicate) { for(let i=0;i<140;i++){const result=await request('GET',channel+'/connections');if(predicate(result))return result;await new Promise(r=>setTimeout(r,50));}throw new Error('Diagnostic state timeout'); }
const sources=result=>result.scenes.find(s=>s.id===id).sources;
diagnostics=await waitDiagnostics(d=>sources(d).length===2);assert(sources(diagnostics).every(s=>s.connected&&s.status==='loading'));
a.health({revision:state.scenes[0].revision,issue:null});b.health({revision:state.scenes[0].revision,issue:null});
diagnostics=await waitDiagnostics(d=>sources(d).every(s=>s.status==='ready'));
assert.deepEqual(diagnostics.scenes[0].receives,['tts','trigger','clip','sub','bits','follow','raid','streak','modiversary']);
assert(!JSON.stringify(diagnostics).includes(publicId));assert(!JSON.stringify(diagnostics).includes(a.clientId));
a.health({revision:state.scenes[0].revision,issue:'media'});
await waitDiagnostics(d=>sources(d).some(s=>s.issue==='media'));
a.health({revision:state.scenes[0].revision+100,issue:null});a.health({revision:0,issue:['media']});
await new Promise(r=>setTimeout(r,100));assert.equal(sources(await request('GET',channel+'/connections'))[0].issue,'media','invalid reports cannot replace health');
a.health({revision:state.scenes[0].revision,issue:null});await waitDiagnostics(d=>sources(d).every(s=>s.issue===null));
console.log('PASS owner-only diagnostics: unpublished state, independent sources, valid health reports, issue clearing and no URL/client-ID disclosure.');

state = await request('POST', `${channel}/scenes/${id}/publish`, { revision: state.revision }); await a.wait(m=>m.includes('overlay-updated'));
await waitDiagnostics(d=>sources(d).every(s=>s.status==='updating'));
a.health({revision:state.scenes[0].revision,issue:null});b.health({revision:state.scenes[0].revision,issue:null});await waitDiagnostics(d=>sources(d).every(s=>s.status==='ready'));

await request('POST', channel+'/test-alert', { kind:'bits' });
await a.wait(m=>m.includes('overlay-event')); await b.wait(m=>m.includes('overlay-event'));
const eventId = a.events().find(e=>e[0]==='overlay-event')[1].id;
assert.equal(b.events().find(e=>e[0]==='overlay-event')[1].id,eventId);
const alert = await request('GET', `public/${publicId}/events/${eventId}`,undefined,200,'');
assert.equal(alert.layouts.starter.widgets[1].text, 'New Luna / 100');
a.ack(eventId); await new Promise(r=>setTimeout(r,50)); await request('GET',`public/${publicId}/events/${eventId}`,undefined,200,'');
b.ack(eventId); await new Promise(r=>setTimeout(r,50)); await request('GET',`public/${publicId}/events/${eventId}`,undefined,404,'');
// Real journal ingestion path, not the test route.
const { DomainEventSchema } = await import('/app/dist/schemas/domain_event.schema.js');
await DomainEventSchema.create({ eventKey:'overlay-cheer-fixture', source:'twitch-eventsub',sourceEventId:'overlay-cheer-fixture',type:'channel.bits.received',topic:'channel',channelID:channel,schemaVersion:1,occurredAt:new Date(),journaledAt:new Date(),expiresAt:new Date(Date.now()+600000),payload:{event:{user_name:'Journal viewer',bits:321}},metadata:{} });
await a.wait(m=>m.includes('overlay-event') && !m.includes(eventId));
const journalId=a.events().filter(e=>e[0]==='overlay-event').at(-1)[1].id;
const journal = await request('GET',`public/${publicId}/events/${journalId}`,undefined,200,''); assert.equal(journal.layouts.starter.widgets[1].text,'New Journal viewer / 321');
// Follows use the same durable EventSub journal as real stream activity.
await DomainEventSchema.create({ eventKey:'overlay-follow-fixture', source:'twitch-eventsub',sourceEventId:'overlay-follow-fixture',type:'channel.follow.received',topic:'channel',channelID:channel,schemaVersion:1,occurredAt:new Date(),journaledAt:new Date(),expiresAt:new Date(Date.now()+600000),payload:{event:{user_name:'New follower'}},metadata:{} });
await a.wait(m=>m.includes('overlay-event') && m.includes('follow'));
const followId=a.events().filter(e=>e[0]==='overlay-event' && e[1].kind==='follow').at(-1)[1].id;
const follow=await request('GET',`public/${publicId}/events/${followId}`,undefined,200,'');
assert.equal(follow.layouts.starter.widgets[1].text,'New follower');
console.log('PASS new overlay defaults and real journal follower delivery/rendering.');
// Journal arrivals during a disconnect retain only the original subscriber lease.
b.ws.close(); await waitDiagnostics(d=>sources(d).some(s=>!s.connected));
const offlineFollow=await DomainEventSchema.create({ eventKey:'overlay-offline-follow',source:'twitch-eventsub',sourceEventId:'overlay-offline-follow',type:'channel.follow.received',topic:'channel',channelID:channel,schemaVersion:1,occurredAt:new Date(),journaledAt:new Date(),expiresAt:new Date(Date.now()+600000),payload:{event:{user_name:'Offline follower'}},metadata:{} });
const offlineId=`alert-${offlineFollow._id}`;
await a.wait(m=>m.includes(offlineId)); a.ack(offlineId); await new Promise(r=>setTimeout(r,100));
await request('GET',`public/${publicId}/events/${offlineId}`,undefined,200,'');
const newcomer=await connect(publicId); await newcomer.wait(m=>m.includes('overlay-state'));
assert(!newcomer.events().some(e=>e[1]?.id===offlineId),'new sources do not receive historical alerts');
const recovered=await connect(publicId,b.clientId); await recovered.wait(m=>m.includes(offlineId));
assert.equal(recovered.events().filter(e=>e[1]?.id===offlineId).length,1);
const recoveredEvent=await request('GET',`public/${publicId}/events/${offlineId}`,undefined,200,'');
assert.equal(recoveredEvent.layouts.starter.widgets[1].text,'Offline follower');
recovered.ack(offlineId); await new Promise(r=>setTimeout(r,100));
await request('GET',`public/${publicId}/events/${offlineId}`,undefined,404,'');
recovered.ws.close(); newcomer.ws.close();
console.log('PASS real journal alerts survive a source disconnect, retain independent receipts and exclude new subscribers.');
// URL rotation immediately revokes old HTTP and socket access, including recovery.
state = await request('POST',`${channel}/scenes/${id}/rotate`,{revision:state.revision});
await request('GET',`public/${publicId}`,undefined,404,'');
assert.deepEqual(sources(await request('GET',channel+'/connections')),[],'rotated URLs vanish from owner diagnostics immediately'); await a.wait(m=>m.includes('overlay-revoked')); a.ws.close();b.ws.close();
const invalid=await connect(publicId);await invalid.wait(m=>m.startsWith('44'));invalid.ws.close();
// Media leasing uses the same route/socket implementation in an isolated in-process host.
const express = require('express'); const app=express();app.use('/overlay-studio',express.json({limit:'5mb'}));app.use(express.json()); // the same body limits as server.ts
app.use('/overlay-studio',(await import('/app/dist/server/routes/overlay-studio.route.js')).overlayStudioRoute);
const { websocket, getIO } = await import('/app/dist/server/websocket.js');
const { clipQueueHandler } = await import('/app/dist/handlers/clip_queue.handler.js');
const { ttsQueueHandler } = await import('/app/dist/handlers/tts_queue.handler.js');
await clipQueueHandler.init(); await ttsQueueHandler.init();
const {pubSubManager}=await import('/app/dist/classes/pubsub_manager.class.js');await pubSubManager.init();
const wave=Buffer.alloc(44+16000);wave.write('RIFF',0);wave.writeUInt32LE(wave.length-8,4);wave.write('WAVEfmt ',8);wave.writeUInt32LE(16,16);wave.writeUInt16LE(1,20);wave.writeUInt16LE(1,22);wave.writeUInt32LE(8000,24);wave.writeUInt32LE(16000,28);wave.writeUInt16LE(2,32);wave.writeUInt16LE(16,34);wave.write('data',36);wave.writeUInt32LE(16000,40);
// Our Kokoro server (the Standard voice): WAV bytes probe fine, labeled as its MP3.
app.post('/kokoro-fixture/v1/audio/speech',(_req,res)=>res.type('audio/mpeg').send(wave));
const server=await websocket(app);const io=getIO();
await new Promise(r=>server.listen(3210,'127.0.0.1',r));base='http://127.0.0.1:3210';
// The actual API and this controlled in-process host have independent clip
// subscribers. Use a separate channel so their downloader/file cleanup cannot
// compete for a shared fixture path or PubSub request.
channel = '990194';
await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: channel }], plan_tier: 'pro' });
await redis.hSet(`token:${ownerToken}`, { id: channel, login: 'fixture', display_name: 'Fixture' });
state = await request('GET', channel);
const sourceWidgets=structuredClone(state.scenes[0].widgets);
state.scenes[0].widgets=sourceWidgets.filter(w=>!['tts','clip'].includes(w.kind));
state=await request('PUT',channel,state);state=await request('POST',`${channel}/scenes/${id}/publish`,{revision:state.revision});
let clipActivations=0,ttsActivations=0;
const subscribe=clipQueueHandler.subscribeToChannel.bind(clipQueueHandler),resume=ttsQueueHandler.resumeIfIdle.bind(ttsQueueHandler);
clipQueueHandler.subscribeToChannel=async(...args)=>{clipActivations++;return subscribe(...args);};
ttsQueueHandler.resumeIfIdle=async(...args)=>{ttsActivations++;return resume(...args);};
const nextId=state.scenes[0].publicId; const c=await connect(nextId),d=await connect(nextId);await c.wait(m=>m.includes('overlay-state'));await d.wait(m=>m.includes('overlay-state'));
c.health({revision:state.scenes[0].revision,issue:null});d.health({revision:state.scenes[0].revision,issue:null});
await waitDiagnostics(d=>sources(d).every(s=>s.status==='ready'));
const realNow=Date.now;try{Date.now=()=>realNow()+46000;assert(live.studioConnections(channel,state.scenes).scenes[0].sources.every(s=>s.status==='unresponsive'));}finally{Date.now=realNow;}
// Reports are scoped by the subscribed scene and channel, even if another owner can query their own diagnostics.
await Users.collection.insertOne({accounts:[{type:'twitch',id:'990093'}],plan_tier:'pro'});
await redis.hSet('token:overlay-isolation-fixture',{id:'990093',login:'separate',display_name:'Separate'});
const separate=await request('GET','990093/connections',undefined,200,'overlay-isolation-fixture');assert(separate.scenes.every(s=>s.sources.length===0));
// Recoverable database/journal failures become diagnostic warnings without revoking active sources.
const findOne=store.Studio.findOne;store.Studio.findOne=function(...args){if(args[0]?.['scenes.publicId'])throw new Error('Disposable state outage');return findOne.apply(this,args);};
try{await waitDiagnostics(d=>sources(d).every(s=>s.stateFailed));}finally{store.Studio.findOne=findOne;}
await waitDiagnostics(d=>sources(d).every(s=>!s.stateFailed));
const journalFind=DomainEventSchema.find;DomainEventSchema.find=()=>{throw new Error('Disposable journal outage');};
try{await waitDiagnostics(d=>d.pollingFailed);}finally{DomainEventSchema.find=journalFind;}
await waitDiagnostics(d=>!d.pollingFailed);
let failActivation=true;
ttsQueueHandler.resumeIfIdle=async(...args)=>{ttsActivations++;if(failActivation)throw new Error('Disposable activation outage');return resume(...args);};

await new Promise(r=>setTimeout(r,100));assert.equal(clipActivations,0);assert.equal(ttsActivations,0);
state.scenes[0].widgets=sourceWidgets;state=await request('PUT',channel,state);
state=await request('POST',`${channel}/scenes/${id}/publish`,{revision:state.revision});
await c.wait(m=>m.includes('overlay-updated'));
await waitDiagnostics(d=>sources(d).some(s=>s.activationFailed));failActivation=false;
await waitDiagnostics(d=>sources(d).every(s=>!s.activationFailed));
c.health({revision:state.scenes[0].revision,issue:null});d.health({revision:state.scenes[0].revision,issue:'autoplay'});
await waitDiagnostics(d=>sources(d).some(s=>s.issue==='autoplay'));d.health({revision:state.scenes[0].revision,issue:null});
console.log('PASS diagnostics: updated layouts, stale reports, channel isolation and automatic producer recovery.');

for(let i=0;i<60&&(!clipActivations||!ttsActivations);i++)await new Promise(r=>setTimeout(r,50));
assert(clipActivations>0,'publishing a new clip placement subscribes its producer without reconnecting');
assert(ttsActivations>0,'publishing TTS resumes its producer without reconnecting');
await writeFile('/tmp/source-media-fixture','original');
await live.publishStudioMedia(channel,'clip',{type:'video',title:'Immutable',volume:1,duration:5},'/tmp/source-media-fixture','video/mp4');
await c.wait(m=>m.includes('overlay-event'));const mediaId=c.events().find(e=>e[0]==='overlay-event')[1].id;
await writeFile('/tmp/source-media-fixture','overwritten');
const mediaPath=`public/${nextId}/media/${mediaId}`;
assert.equal(await (await fetch(base+'/overlay-studio/'+mediaPath)).text(),'original');
c.ack(mediaId);await new Promise(r=>setTimeout(r,50));assert.equal((await fetch(base+'/overlay-studio/'+mediaPath)).status,200);
const clientId=d.clientId;d.ws.close();
await waitDiagnostics(d=>sources(d).some(s=>s.status==='reconnecting'&&!s.connected&&s.disconnectedAt));
const reconnect=await connect(nextId,clientId);await reconnect.wait(m=>m.includes(mediaId));
reconnect.health({revision:state.scenes[0].revision,issue:null});
await waitDiagnostics(d=>sources(d).length===2&&sources(d).every(s=>s.connected&&s.status==='ready'));

reconnect.ack(mediaId);await new Promise(r=>setTimeout(r,50));assert.equal((await fetch(base+'/overlay-studio/'+mediaPath)).status,404);
// Exercise actual TTS producer -> private retained media -> per-client release.
process.env.KOKORO_TTS_URL=base+'/kokoro-fixture';process.env.KOKORO_TTS_TOKEN='fixture-token';
// A queue item from before 2026-11-24 (provider piper, an unknown voice): spoken with the Standard voice.
await redis.set(`twitch:${channel}:tts:queue:data:studio-tts`,JSON.stringify({channelID:channel,speechID:'studio-tts',timestamp:Date.now(),source:'ast',mode:'speak',provider:'piper',text:'Queue bridge fixture',language:'en',voice:'fixture-voice'}));
await redis.zAdd(`twitch:${channel}:tts:queue`,{score:Date.now(),value:'studio-tts'});
await ttsQueueHandler.processNext(channel);
// One connected source owns each speech (plays its audio); the others only get captions (dima032 ownership).
await c.wait(m=>m.includes('overlay-event')&&m.includes('tts'));await reconnect.wait(m=>m.includes('overlay-event')&&m.includes('tts'));
const speechOf=x=>x.events().find(e=>e[0]==='overlay-event'&&e[1].kind==='tts')[1];
const owner=[c,reconnect].find(x=>speechOf(x).tts?.ownerClientId===x.clientId),listener=[c,reconnect].find(x=>x!==owner);
assert(owner&&listener,'exactly one source owns the speech');assert.equal(speechOf(listener).tts.ownerClientId,null);assert.equal(speechOf(listener).media,undefined);
const speech=speechOf(owner),asSource=x=>`?${new URLSearchParams({clientId:x.clientId,socketId:x.socketId()})}`;
const speechMedia=await request('GET',`public/${nextId}/events/${speech.id}${asSource(owner)}`,undefined,200,'');
assert.equal((await fetch(base+speechMedia.media.url)).status,200);
await request('GET',`public/${nextId}/events/${speech.id}`,undefined,404,'');
const captionOnly=await request('GET',`public/${nextId}/events/${speech.id}${asSource(listener)}`,undefined,200,'');assert.equal(captionOnly.media,undefined,'a caption-only source never gets the audio');
// Turns follow real playback (DIMA-032): the queue waits for the owner's end report, then moves on.
await new Promise(r=>setTimeout(r,100));assert.equal(await redis.get(`twitch:${channel}:tts:processing`),'studio-tts','the queue waits while the owner plays');
owner.ws.send(`42/overlay-studio/${nextId},${JSON.stringify(['overlay-speech-ended',{eventId:speech.id,speechID:'studio-tts',reason:'ended'}])}`);
for(let i=0;i<150&&await redis.get(`twitch:${channel}:tts:processing`)!==null;i++)await new Promise(r=>setTimeout(r,20));
assert.equal(await redis.get(`twitch:${channel}:tts:processing`),null,"the owner's end report lets the queue move on");
// Stub only the external downloader process; the real clip queue, bridge and serving path execute.
const child=require('node:child_process'),originalExec=child.exec;const {syncBuiltinESMExports}=await import('node:module');const {EventEmitter}=await import('node:events');
let downloads=0;child.exec=(command)=>{downloads++;assert(command.includes('https://fixture.invalid/clip'));const proc=new EventEmitter();proc.stdout=new EventEmitter();proc.stderr=new EventEmitter();proc.kill=()=>{};setImmediate(async()=>{const file=command.match(/-o "([^"]+)"/)[1];await writeFile(file,'clip-fixture-bytes');proc.emit('exit',0);});return proc;};syncBuiltinESMExports();
try {await pubSubManager.publishClipRequest(channel,{clipID:'clip-producer-fixture',clipUrl:'https://fixture.invalid/clip',duration:2,title:'Producer fixture',streamerLogin:'fixture',streamer:'Fixture streamer',game:'Fixture game',description:'Fixture caption',profileImage:'https://fixture.invalid/avatar.png',streamerColor:'#22c55e'});await c.wait(m=>m.includes('Producer fixture'));await new Promise(r=>setTimeout(r,100));assert.equal(downloads,1,'multiple clients and publications must not duplicate clip subscriptions');}
finally{child.exec=originalExec;syncBuiltinESMExports();}
await c.wait(m=>m.includes('Producer fixture'));
const produced=c.events().find(e=>e[0]==='overlay-event'&&e[1].media?.title==='Producer fixture')[1];
const producedMedia=await request('GET',`public/${nextId}/events/${produced.id}`,undefined,200,'');assert.deepEqual(producedMedia.media.clip,{streamer:'Fixture streamer',game:'Fixture game',description:'Fixture caption',profileImage:'https://fixture.invalid/avatar.png',streamerColor:'#22c55e'});assert.equal(await(await fetch(base+producedMedia.media.url)).text(),'clip-fixture-bytes');
await clipQueueHandler.handleClipEnded(channel,'clip-producer-fixture');assert.equal(await redis.get(`twitch:${channel}:clip:processing`),null);
// Lease expiry is also enforced on reconnect before the next polling sweep.
const leaseChannel='990195'; await Users.collection.insertOne({accounts:[{type:'twitch',id:leaseChannel}],plan_tier:'free'});
await redis.hSet('token:overlay-lease-fixture',{id:leaseChannel,login:'lease',display_name:'Lease'});
let leaseState=await request('GET',leaseChannel,undefined,200,'overlay-lease-fixture'); leaseState.scenes[0].widgets=leaseState.scenes[0].widgets.filter(w=>w.kind==='alert');
leaseState=await request('PUT',leaseChannel,leaseState,200,'overlay-lease-fixture'); leaseState=await request('POST',`${leaseChannel}/scenes/${leaseState.scenes[0].id}/publish`,{revision:leaseState.revision},200,'overlay-lease-fixture');
const leasePublic=leaseState.scenes[0].publicId;
const leaseClient=await connect(leasePublic); await leaseClient.wait(m=>m.includes('overlay-state')); leaseClient.ws.close();
for(let i=0;i<100&&live.studioConnections(leaseChannel,leaseState.scenes).scenes[0].sources.some(s=>s.connected);i++)await new Promise(r=>setTimeout(r,20));
assert.equal(await live.publishStudioAlert(leaseChannel,'follow',{},'manual-offline'),0,'manual test requires a connected source');
assert.equal(await live.publishStudioAlert(leaseChannel,'follow',{},'retained-offline',Date.now(),'twitch',true),1,'journal delivery retains an offline-only source');
assert(await live.eventFor(leasePublic,'alert-retained-offline'));
const leaseNow=Date.now;
try {
  Date.now=()=>leaseNow()+120001;
  assert.equal(await live.publishStudioAlert(leaseChannel,'follow',{},'expired-offline',Date.now(),'twitch',true),0);
  const expired=await connect(leasePublic,leaseClient.clientId); await expired.wait(m=>m.includes('overlay-state'));
  assert(!expired.events().some(e=>e[1]?.id==='alert-retained-offline'));
  assert.equal(await live.eventFor(leasePublic,'alert-retained-offline'),null);
  expired.ws.close();
} finally { Date.now=leaseNow; }
console.log('PASS disconnected-only alert retention, manual-test semantics and reconnect lease expiration.');
for (const tier of ['premium', 'pro', 'free']) {
  await Users.updateOne({'accounts.id':channel},{$set:{plan_tier:tier}});
  await request('GET',channel+'/connections');
  await request('GET',channel); await request('GET',`public/${nextId}`,undefined,200,'');
}
assert(!c.events().some(event=>event[0]==='overlay-revoked'),'moving between plans preserves the published overlay');
await Users.deleteOne({'accounts.id':channel});
await request('GET',channel+'/connections',undefined,403);
await request('GET',channel,undefined,403);await request('GET',`public/${nextId}`,undefined,403,'');await c.wait(m=>m.includes('overlay-revoked'));
c.ws.close();reconnect.ws.close();io.close();await unlink('/tmp/source-media-fixture');
console.log('PASS Overlay Studio API: Free owner editing/publication/playback, owner isolation, CAS, strict schema/AST, immutable publish, live journal alerts, independent clients, diagnostics, media retention, reconnect, URL rotation, all plans/downgrade and missing-account rejection.');
process.exit(0);
