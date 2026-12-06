import assert from 'node:assert/strict';
import { after, mock, test } from 'node:test';

const data = new Map<string, string>();
const queues = new Map<string, string[]>();
const events: { channel: string; event: string; payload: any }[] = [];
let refreshes = 0;
let synthesize: (input: any) => Promise<any> = async () => ({ error: false, outputPath: file, publicPath: '/audio/test', mimeType: 'audio/wav' });
const synthesized: string[] = [];
let usage = 0;
let studioConnected = true, graceConnected = true, petReady = true, playbackTimeoutMs = 60000;
const turns = new Map<string, string>(), protections: number[] = [];
let afterRequeueWrite: (() => Promise<void>) | undefined, onReserve: (() => void) | undefined;
let publisher: ((input: any) => Promise<'emitted' | 'unavailable' | 'cancelled'>) | undefined;
let readRoute: 'pet' | 'overlay' | null = 'pet';
let lastInput: any;
const readDeliveries: any[] = [], released: string[] = [];
const legacySockets = new Map<string, any>();
const legacyNamespaces = new Map<string, any>();
const studioChannels = new Map<string, boolean>();
for (const id of ['legacy-a', 'legacy-b']) legacySockets.set(id, { id, connected: true, data: { ttsReady: true }, conn: { close: () => {} }, emit: (event: string, payload: any) => events.push({ channel: id, event, payload }) });
let beforeProcessingRead: (() => Promise<void>) | undefined;
let onStudioPlayback: ((channel: string, speech: string) => void) | undefined;
let afterPayloadRead: (() => Promise<void>) | undefined, afterSessionWrite: (() => Promise<void>) | undefined;
let afterDel: ((key: string) => Promise<void>) | undefined;
const cache = {
  eval: async (script: string, {keys, arguments: args}: { keys:string[];arguments:string[] }):Promise<unknown> => {
    if(script.includes('DIMA032_POP')) {
      const value=queues.get(keys[0])?.[0];if(!value)return [];
      if(value!==args[0])return ['retry'];queues.get(keys[0])!.shift();
      const payload=data.get(keys[2])??'',session=data.get(keys[1])??'';
      if(afterPayloadRead){const barrier=afterPayloadRead;afterPayloadRead=undefined;await barrier();}
      return [value,payload,session];
    }
    if(script.includes('DIMA032_ENQUEUE')) {
      const item=JSON.parse(args[0]);item.queueSession=data.get(keys[2])??null;data.set(keys[1],JSON.stringify(item));
      const ids=queues.get(keys[0])??[];ids.push(args[2]);queues.set(keys[0],ids);return item.queueSession??'';
    }
    if(script.includes('DIMA032_RESET')) {
      const waiting=[...(queues.get(keys[1])??[])],processing=data.get(keys[2]),previous=data.get(keys[0])??'';
      data.set(keys[0],args[0]);for(const key of keys.slice(1)){data.delete(key);queues.delete(key);}
      if(processing)waiting.push(processing);
      if(afterSessionWrite){const barrier=afterSessionWrite;afterSessionWrite=undefined;await barrier();}
      return [previous,...waiting];
    }
    if(script.includes('DIMA032_CLEAN_OLD')) {
      for(const key of keys){const raw=data.get(key);if(!raw)continue;let item;try{item=JSON.parse(raw);}catch{} if(!item?.queueSession||item.queueSession===args[0])data.delete(key);}
      return 1;
    }
    throw new Error('Unexpected Redis script');
  },
  get: async (key: string) => {if(key.endsWith(':tts:processing')&&beforeProcessingRead)await beforeProcessingRead(); const value=data.get(key)??null; if(key.includes(':queue:data:')&&afterPayloadRead){const barrier=afterPayloadRead;afterPayloadRead=undefined;await barrier();}return value; },
  set: async (key: string, value: string) => { data.set(key, value); if(key.endsWith(':tts:processing') && afterProcessingSet){const hook=afterProcessingSet;afterProcessingSet=undefined;await hook();} if(key.endsWith(':tts:session')&&afterSessionWrite){const barrier=afterSessionWrite;afterSessionWrite=undefined;await barrier();} },
  del: async (key: string) => { data.delete(key); queues.delete(key); if (afterDel) await afterDel(key); },
  zPopMin: async (key: string) => { const value = queues.get(key)?.shift(); return value ? { value } : null; },
  zAdd: async (key: string, entry: any) => { const ids = queues.get(key) ?? []; if (!ids.includes(entry.value)) ids.push(entry.value); const score=(id:string)=>id===entry.value?entry.score:JSON.parse(data.get(`${key}:data:${id}`)??'{}').timestamp??entry.score+1;ids.sort((a,b)=>score(a)-score(b)||a.localeCompare(b)); queues.set(key, ids); if (afterRequeueWrite) { const barrier = afterRequeueWrite; afterRequeueWrite = undefined; await barrier(); } },
  zRem: async (key: string, id: string) => { queues.set(key, (queues.get(key) ?? []).filter(item => item !== id)); },
  zCard: async (key: string) => queues.get(key)?.length ?? 0,
  zRange: async (key: string) => [...queues.get(key) ?? []],
  keys: async () => [],
  multi: () => {
    const commands: (() => void)[] = [];
    const transaction = {
      zRem(key: string, ids: string[]) { commands.push(() => queues.set(key, (queues.get(key) ?? []).filter(id => !ids.includes(id)))); return transaction; },
      del(key: string) { commands.push(() => { data.delete(key); }); return transaction; },
      async exec() { commands.forEach(command => command()); }
    };
    return transaction;
  }
};
mock.module('../utils/databases/dragonfly.database.js', { namedExports: { getDragonflyClient: async () => cache } });
mock.module('../desktop_ai/activity.js', { namedExports: {
  prepareSpeechActivity: async (value: object) => ({ ...value, fence: 'test' }), startSpeechActivity: async () => true,
  finishSpeechActivity: async () => {}, extendSpeechActivity: async () => true,
  retireMatchingSpeechActivity: async () => true, confirmRetiredSpeechActivity: async () => false,
} });
mock.module('../server/websocket.js', { namedExports: { getIO: () => ({ _nsps: legacyNamespaces, of: (channel: string) => ({
  sockets: legacySockets,
  emit: (event: string, payload: any) => events.push({ channel, event, payload })
}) }) } });
mock.module('../classes/twitch_streamers.class.js', { defaultExport: { getTwitchAccountById: async () => ({ plan_tier: 'free' }) } });
mock.module('../utils/billing.js', { namedExports: { isAiCreditsExhausted: async () => false, getAiCredits: async () => ({ status: 'available' }) } });
mock.module('../utils/tts_usage.js', { namedExports: { trackTtsUsage: async () => { usage++; } } });
mock.module('../utils/posthog_events.js', { namedExports: { trackAiOperation: () => {} } });
mock.module('../utils/tts/tts_playback_timeout.util.js', { namedExports: { getTtsPlaybackTimeoutMs: async () => playbackTimeoutMs } });
mock.module('../server/services/tts/speech_output.js', { namedExports: { PUBLIC_SPEECH_DIR: '/tmp/tts-controls', buildPublicPath: (channel: string, speech: string) => `/speech/audio/${channel}/${speech}`, ensureSpeechOutputDir: async () => '/tmp/tts-controls' } });
for (const provider of ['fish', 'kokoro']) mock.module(`../server/services/tts/${provider}_tts.service.js`, { namedExports: {
  [`${provider}TtsService`]: { synthesize: (input: any) => { synthesized.push(input.speechID); return synthesize(input); } },
} });
import fs from 'node:fs/promises';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { registerReadTtsBridge, releaseReadTts, readTtsTerminal, resumeReadTts, invalidateReadTts, observeReadTtsRuntime } from '../pets/tts_bridge.js';

let configurationReads = 0, renewalWrites = 0, advanceProbeTime = false, virtualNow = 0;
const owner = '012345678901234567890123', channel = '123456';
let runtime: any, config: any, rows: Map<string, any>, petEvents: any[], endings: string[];
let ticketFails = false, attemptedFails = false;
let afterPrivateCreate: (() => Promise<void>) | undefined, afterPrivateLink: (() => Promise<void>) | undefined, afterAttempted: (() => Promise<void>) | undefined;
let afterConfigurationRead: (() => Promise<void>) | undefined;
let afterClaim: (() => Promise<void>) | undefined;
let afterProcessingSet: (() => Promise<void>) | undefined;
let beforeReservationClear: (() => Promise<void>) | undefined;
let beforeStudioEnd: (() => Promise<void>) | undefined;
let beforeStudioControl: ((channel: string, action: string) => Promise<void>) | undefined;
let beforePrivateRead: ((id: string) => Promise<void>) | undefined;
let afterFinishStatus: (() => Promise<void>) | undefined;
let failedClaims = 0;
const resumed: string[] = [];
const fileDir = await mkdtemp(path.join(tmpdir(), 'dima032-unit-'));
const file = path.join(fileDir, 'normal.wav'); await writeFile(file, 'normal TTS bytes');
const peer: any = { id: 'png-peer', ownerId: owner, channelId: channel, kind: 'browser', renderReady: true, audioReady: true,
    revalidate: async () => {}, socket: { connected: true, emit: (event: string, data: any) => petEvents.push({ event, data }) } };
const peers = new Map([[peer.id, peer]]);
const get = (row: any, key: string) => key.split('.').reduce((value, part) => value?.[part], row);
function matches(row: any, filter: any) {
    return Object.entries(filter).every(([key, value]: any) => {
        const current = get(row, key);
        if (value?.$not) return !current || current <= value.$not.$gt;
        if (value?.$gt) return current > value.$gt;
        if (value?.$lte) return current <= value.$lte;
        return current === value;
    });
}
function apply(row: any, update: any) { for (const [key, value] of Object.entries(update.$set ?? {})) {
    const parts = key.split('.'); let target = row;
    for (const part of parts.slice(0, -1)) target = target[part] ??= {};
    target[parts.at(-1)!] = structuredClone(value);
} for (const [key, value] of Object.entries(update.$max ?? {})) { if (!get(row, key) || get(row, key) < (value as Date)) apply(row, { $set: { [key]: value } }); } }
const query = (read: () => any) => ({ lean: async () => structuredClone(await read()) });
mock.module('../schemas/users.schema.js', { defaultExport: { findOne: () => ({ select: () => query(() => ({ _id: owner })) }) } });
mock.module('../server/services/pet_settings.service.js', { namedExports: { getPetConfiguration: async () => { configurationReads++; if (advanceProbeTime) virtualNow += 50_001; const snapshot = structuredClone(config); const barrier = afterConfigurationRead; afterConfigurationRead = undefined; if (barrier) await barrier(); return snapshot; } } });
mock.module('../pets/peers.js', { namedExports: { petPeers: peers, selectedVtsController: async () => null } });
mock.module('../pets/tokens.js', { namedExports: { issueAudioTicket: async () => { if (ticketFails) throw new Error('ticket rejected before delivery'); return 'private-ticket'; } } });
mock.module('../pets/tts_envelope.js', { namedExports: { inspectTtsAudio: async () => 500, ttsEnvelope: async () => ({ stepMs: 40, values: [0, 0.7, 0.2] }) } });
mock.module('../schemas/pet_runtime.schema.js', { namedExports: {
    PET_TERMINAL: ['completed','cancelled','failed','expired'],
    PetRuntime: {
        findById: () => query(() => runtime),
        find: () => ({ limit: () => query(() => runtime.ttsReservation?.token ? [runtime] : []) }),
        findOneAndUpdate: (filter: any, update: any) => query(async () => { if (!matches(runtime, filter)) { failedClaims++; return null; } apply(runtime, update); const claimed = structuredClone(runtime); const barrier = afterClaim; afterClaim = undefined; if (barrier) await barrier(); return claimed; }),
        updateOne: async (filter: any, update: any) => { if(update.$set?.ttsReservation === null && beforeReservationClear){const hook=beforeReservationClear;beforeReservationClear=undefined;await hook();} const match = matches(runtime, filter); if (match) apply(runtime, update); if (update.$max?.['ttsReservation.expiresAt']) renewalWrites++; const barrier = update.$set?.activeRequestId ? afterPrivateLink : undefined; if (barrier) { afterPrivateLink = undefined; await barrier(); } return { modifiedCount: +match, matchedCount: +match }; }
    },
    PetRequest: {
        create: async (value: any) => { if ([...rows.values()].some(row => row.ownerId === value.ownerId && row.origin.id === value.origin.id && row.actionKey === value.actionKey)) throw Object.assign(new Error('unique origin/action'), { code:11000 }); rows.set(value._id, structuredClone(value)); const barrier = afterPrivateCreate; afterPrivateCreate = undefined; if (barrier) await barrier(); return { ...value, toObject: () => structuredClone(value) }; },
        findById: (id: string) => query(async () => {if(beforePrivateRead)await beforePrivateRead(id);return rows.get(id) ?? null;}),
        updateOne: async (filter: any, update: any) => { const row = rows.get(filter._id); const match = row && matches(row, filter) && !attemptedFails; if (match) apply(row, update); const barrier = update.$set?.deliveryAttempted ? afterAttempted : undefined; if (barrier) { afterAttempted = undefined; await barrier(); } return { modifiedCount: +!!match, matchedCount: +!!match }; }
    }
} });
async function finish(id: string, status: string, _code?: string, expected?: {ownerId:string;generation:number}) {
    const row = rows.get(id); if (!row || ['completed', 'cancelled', 'failed', 'expired'].includes(row.status)) return;
    if(expected&&(row.ownerId!==expected.ownerId||row.generation!==expected.generation))return;
    row.status = status;if(afterFinishStatus){const hook=afterFinishStatus;afterFinishStatus=undefined;await hook();}
    if (runtime.activeRequestId === id && (!expected || runtime._id===expected.ownerId&&runtime.generation===expected.generation)) runtime.activeRequestId = null;
    await readTtsTerminal(row); return row;
}
mock.module('../pets/state.js', { namedExports: { runtimeFor: async () => structuredClone(runtime), notifyPet: async () => {}, finishRequest: finish,
    invalidatePet: async (_owner: string, _reason: string, expected: any) => {
        assert.equal(expected.generation, runtime.generation); assert.equal(expected.requestId, runtime.activeRequestId);
        if (runtime.lease) { assert.equal(expected.leaseId, runtime.lease.leaseId); assert.deepEqual(expected.leaseExpiresAt, runtime.lease.expiresAt); }
        runtime.notBefore = new Date(Math.max(runtime.notBefore.getTime(), runtime.lease?.expiresAt.getTime() ?? 0));
        runtime.generation++; if (runtime.activeRequestId) await finish(runtime.activeRequestId, 'cancelled');
        runtime.lease = null; runtime.activeRequestId = null; return true;
    },
    requestView: (row: any) => ({ requestId: row._id, operation: row.operation, status: row.status, version: row.version, text: row.outputText }) } });
const { startReadTts, reconcileReadTtsStartup } = await import('../pets/read_tts.js');
let close = startReadTts();
async function reset() {
    await close(); close = startReadTts();
    runtime = { _id: owner, generation: 4, activeRequestId: null, ttsReservation: null, notBefore: new Date(0),
        lease: { leaseId: 'lease', holderPeerId: peer.id, expiresAt: new Date(Date.now() + 15000) } };
    config = { revision: 1, settings: { enabled: true, sources: { independent: false, readTts: true }, ttsAudio: 'pet',
        tts: { enabled: false }, personality: { source: 'profile', profileId: 'missing' }, appearance: { kind: 'png' }, playback: { target: 'browser' } }, runtime: { enabled: false, readTtsEnabled: true } };
    rows = new Map(); petEvents = []; endings = []; afterClaim = afterConfigurationRead = afterPrivateCreate = afterPrivateLink = afterAttempted = undefined; resumed.length = 0; ticketFails = attemptedFails = false; peer.socket.connected = peer.audioReady = peer.renderReady = true;
}
function input(speechId = 'speech') { return { channelId: channel, speechId, file, mime: 'audio/wav', text: 'Existing normal TTS', cancelled: () => false,
    ended: async (reason: string) => { endings.push(reason); await releaseReadTts(channel, speechId); } }; }
mock.module('../utils/logger.js', { namedExports: { error: async () => {}, info: async () => {} } });
mock.module('../classes/pubsub_manager.class.js', { namedExports: { pubSubManager: { publish: async (_topic: string, value: any) => { await handler.handleSessionEnded(value.channelID, value.session); } } } });
const { ttsQueueHandler: handler } = await import('./tts_queue.handler.js');
const { registerStudioBridge } = await import('../overlays/bridge.js');
const blockedStudioChannels = new Set<string>();
let publishAttempts = 0;
registerStudioBridge({ queueChannels: function* () {
  const entries=studioChannels.entries();
  for(let remaining=studioChannels.size;remaining>0;remaining--){const entry=entries.next();if(entry.done)return;yield entry.value[1]?entry.value[0]:undefined;}
}, hasSource: channel => graceConnected && !blockedStudioChannels.has(channel), hasLiveSource: channel => studioConnected && !blockedStudioChannels.has(channel), media: async () => {}, trigger: async () => {}, controlTts: async (channel,action) => {if(beforeStudioControl)await beforeStudioControl(channel,action);}, endReadTts: async () => {const hook=beforeStudioEnd;beforeStudioEnd=undefined;if(hook)await hook();}, readTts: async (_channel, input) => {
  publishAttempts++; if (!studioConnected) return 'unavailable'; if(input.beforeEmit?.()===false)return 'cancelled';
  if (!input.legacy && input.file) input.onOwner?.('studio:fixture'); onStudioPlayback?.(_channel,input.speechID);return 'emitted';
} });
function barrier() { let resolve!: () => void; const promise = new Promise<void>(done => { resolve = done; }); return { promise, resolve }; }
// Observe the real scheduled callback, including a scan that correctly skips
// every busy channel rather than calling processNext against its dispatch gate.
async function executeCapacityWake(internals:any,hints=1) {
  const immediate=setImmediate;let scheduled=0,executed=0;
  const spy=mock.method(globalThis,'setImmediate',((callback:(...args:any[])=>void,...args:any[])=>{
    scheduled++;return immediate(()=>{executed++;callback(...args);});
  }) as typeof setImmediate);
  try {for(let i=0;i<hints;i++)internals.wakeCapacityWaiters();} finally {spy.mock.restore();}
  await new Promise<void>(done=>setImmediate(done));
  assert.equal(scheduled,1,'capacity hints coalesce into one scheduled scan');assert.equal(executed,1,'the scheduled capacity scan must actually run');
}
function seedChannel(target:string,...ids:string[]) {
  queues.set(`twitch:${target}:tts:queue`,ids);
  for(const [i,speechID] of ids.entries())data.set(`twitch:${target}:tts:queue:data:${speechID}`,JSON.stringify({channelID:target,speechID,provider:'kokoro',mode:'speak',language:'en',voice:'test',text:speechID,timestamp:Date.now()-10000+i}));
}
async function until(condition: () => boolean) {
  for (let i=0; i<200; i++) { if (condition()) return; await new Promise(resolve => setTimeout(resolve, 5)); }
  assert.fail('reproduction barrier timed out');
}
async function directoryRemoved(directory: string) {
  for(let i=0;i<200;i++) {if(await fs.access(directory).then(()=>false,()=>true))return;await new Promise(resolve=>setTimeout(resolve,5));}
  assert.fail(`private directory still exists: ${directory}`);
}
function seed(id: string, ...later: string[]) {
  queues.set(`twitch:${channel}:tts:queue`, [id, ...later]);
  for (const speechID of later) data.set(`twitch:${channel}:tts:queue:data:${speechID}`, JSON.stringify({ channelID:channel, speechID, provider:'kokoro', mode:'speak', language:'en', voice:'test', text:speechID }));
  data.set(`twitch:${channel}:tts:queue:data:${id}`, JSON.stringify({ channelID:channel, speechID:id, provider:'kokoro', mode:'speak', language:'en', voice:'test', text:id }));
}
async function setup() {
  studioConnected=graceConnected=false;peer.audioReady=false;for(const socket of legacySockets.values())socket.data.ttsReady=false;
  await handler.control(channel,'clear');await handler.cleanupChannel(channel);
  await new Promise<void>(done=>setImmediate(done));
  await until(()=>!(handler as any).processingChannels.has(channel)&&!(handler as any).dispatches.has(channel)&&!(handler as any).controls.has(channel)
    &&(handler as any).activePumps===0&&(handler as any).headWakes.size===0&&!(handler as any).pumpScheduled&&!(handler as any).capacityWakeScheduled);
  await new Promise<void>(done=>setImmediate(done));
  await handler.cleanupChannel(channel); await reset(); await writeFile(file, 'normal TTS bytes');
  data.clear(); queues.clear(); events.length=0; synthesized.length=0; usage=0; publishAttempts=0;
  configurationReads=renewalWrites=0; advanceProbeTime=false; afterDel=afterPayloadRead=afterSessionWrite=afterProcessingSet=beforeReservationClear=beforeStudioEnd=undefined;beforePrivateRead=afterFinishStatus=undefined;beforeStudioControl=undefined;beforeProcessingRead=undefined;onStudioPlayback=undefined;failedClaims=0;
  studioChannels.clear();legacyNamespaces.clear();peers.clear();peers.set(peer.id,peer);(handler as any).outputCursors=[];
  blockedStudioChannels.clear();studioConnected=true; graceConnected=true; peer.audioReady=false;
  for (const socket of legacySockets.values()) socket.data.ttsReady=false;
}
async function stop(processing?: Promise<void>) {
  advanceProbeTime=false; afterDel=undefined; studioConnected=graceConnected=false; peer.audioReady=false;
  for(const socket of legacySockets.values())socket.data.ttsReady=false;
  await handler.control(channel,'clear'); await processing; await handler.cleanupChannel(channel);
}
after(async () => { await close(); registerReadTtsBridge(); await rm(fileDir,{recursive:true,force:true}); });

test('session lifecycle regression 1: skip crossing final processing DEL removes captured requeued identity', async () => {
  await setup(); const entered=barrier(), resume=barrier();
  afterClaim=async () => { studioConnected=false; };
  afterDel=async key => { if(key===`twitch:${channel}:tts:processing`) { afterDel=undefined; entered.resolve(); await resume.promise; } };
  seed('late-skip'); const processing=handler.processNext(channel); await entered.promise;
  const skip=handler.control(channel,'skip'); assert.equal((handler as any).controls.has(channel),true);
  resume.resolve();
  try {
    await Promise.all([processing,skip]);
    console.log('R3-EVIDENCE-1', JSON.stringify({queue:queues.get(`twitch:${channel}:tts:queue`), active:(handler as any).activeSpeechIds.get(channel)??null, syntheses:synthesized.length, usage}));
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`), [], 'skip must remove the exact unheard item even across final DEL');
  } finally { await stop(processing); }
});
test('session lifecycle regression 2: selected pet reconnect routes generated same file without another provider/debit', async () => {
  await setup(); const entered=barrier(), resume=barrier(); const original=synthesize;
  synthesize=async input => { entered.resolve(); await resume.promise; return original(input); };
  seed('pet-reconnect'); const processing=handler.processNext(channel); await entered.promise;
  studioConnected=false; resume.resolve();
  try {
    await processing; assert.equal((handler as any).readHeads.get(channel)?.phase, 'parked');
    peer.audioReady=true; await resumeReadTts(channel);
    await until(()=>petEvents.some(event=>event.event==='pet:play'));
    const plays=petEvents.filter(event=>event.event==='pet:play').length;
    console.log('R3-EVIDENCE-2', JSON.stringify({plays,studioAttempts:publishAttempts,syntheses:synthesized.length,usage,active:(handler as any).activeSpeechIds.get(channel)}));
    assert.equal(synthesized.length,1); assert.equal(usage,1);
    assert.equal(plays,1,'ready selected pet must receive generated unheard audio after reconnect');
  } finally { synthesize=original; await stop(processing); }
});
test('session lifecycle regression 3: no-output generated head parks rather than renewing/polling for ten virtual minutes', async () => {
  await setup(); const entered=barrier(), resume=barrier(); const original=synthesize, realNow=Date.now;
  synthesize=async input => { entered.resolve(); await resume.promise; return original(input); };
  seed('no-output'); const processing=handler.processNext(channel); await entered.promise;
  studioConnected=false; resume.resolve();
  try {
    await processing; assert.equal((handler as any).readHeads.get(channel)?.phase, 'parked');
    const reads = configurationReads, renewals = renewalWrites, base=realNow(); virtualNow=base+650013; Date.now=()=>virtualNow;
    await new Promise(resolve => setTimeout(resolve,250));
    console.log('R3-EVIDENCE-3', JSON.stringify({virtualWaitMs:virtualNow-base,configurationReads,renewalWrites,processing:(handler as any).processingChannels.has(channel),watchdog:(handler as any).currentTimeouts.has(`${channel}:no-output`),fileHeld:(handler as any).currentFiles.has(`${channel}:no-output`),reservation:!!runtime.ttsReservation,syntheses:synthesized.length,usage}));
    assert.equal(configurationReads, reads); assert.equal(renewalWrites,renewals);
    assert.equal(runtime.ttsReservation,null); assert.equal((handler as any).currentFiles.has(`${channel}:no-output`),true);
    assert.equal((handler as any).processingChannels.has(channel),false,'generated head must leave bounded active wait without discarding file');
  } finally { Date.now=realNow; advanceProbeTime=false; synthesize=original; await stop(processing); }
});

test('parked generated head preserves FIFO and count; next item cannot synthesize before its terminal', async () => {
  await setup(); const entered=barrier(), resume=barrier(), original=synthesize;
  synthesize=async input => { entered.resolve(); await resume.promise; return original(input); };
  seed('fifo-head','fifo-next'); const processing=handler.processNext(channel); await entered.promise;
  studioConnected=false; resume.resolve(); await processing;
  try {
    assert.equal((handler as any).readHeads.get(channel).item.speechID,'fifo-head');
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),['fifo-next']);
    await handler.processNext(channel); await new Promise<void>(done=>setImmediate(done));
    assert.equal(usage,1); assert.equal(synthesized.length,1);
    studioConnected=true; await handler.resumeIfIdle(channel); await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted');
    assert.equal(usage,1); await handler.handleOverlayEnded(channel,'fifo-head','ended','studio:fixture');
    await until(()=>synthesized.includes('fifo-next')); assert.equal(usage,2);
  } finally { synthesize=original; await stop(); }
});
for (const action of ['skip','clear'] as const) test(`parked ${action} cancels stable head without replay or early file cleanup`, async () => {
  await setup(); const entered=barrier(), resume=barrier(), original=synthesize;
  synthesize=async input => { entered.resolve(); await resume.promise; return original(input); };
  seed(`parked-${action}`,'waiting'); const processing=handler.processNext(channel); await entered.promise;
  studioConnected=false; resume.resolve(); await processing;
  try {
    assert.equal((handler as any).fileCleanupTimeouts.has(`${channel}:parked-${action}`),false);
    await handler.control(channel,action);
    assert.equal((handler as any).readHeads.has(channel),false); assert.equal(runtime.ttsReservation,null);
    assert.equal((handler as any).fileCleanupTimeouts.has(`${channel}:parked-${action}`),true);
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),action==='clear'?[]:['waiting']); assert.equal(usage,1);
  } finally { synthesize=original; await stop(); }
});
test('readiness crossing final parked DEL is latched and resumes once after release', async () => {
  await setup(); const entered=barrier(), resume=barrier(), synthEntered=barrier(), synthResume=barrier(), original=synthesize;
  synthesize=async input => { synthEntered.resolve(); await synthResume.promise; return original(input); };
  seed('lost-wake'); const processing=handler.processNext(channel); await synthEntered.promise;
  studioConnected=false;
  afterDel=async key=>{ if(key===`twitch:${channel}:tts:processing`) { afterDel=undefined; entered.resolve(); await resume.promise; } };
  synthResume.resolve(); await entered.promise; studioConnected=true; await handler.resumeIfIdle(channel); resume.resolve(); await processing;
  try { await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted'); assert.equal(publishAttempts,1); assert.equal(usage,1); assert.equal(synthesized.length,1); }
  finally { synthesize=original; await stop(); }
});
test('fresh safe private attempts preserve speech origin and use unique action identity; old terminal cannot end new play', async () => {
  await setup(); peer.audioReady=true; studioConnected=false; ticketFails=true;
  seed('private-retry'); await handler.processNext(channel);
  try {
    assert.equal((handler as any).readHeads.get(channel)?.phase,'parked'); assert.equal(rows.size,1); assert.equal(petEvents.filter(e=>e.event==='pet:play').length,0);
    const old=[...rows.values()][0]; ticketFails=false; await resumeReadTts(channel);
    await until(()=>petEvents.some(e=>e.event==='pet:play'));
    assert.equal(rows.size,2); const current=[...rows.values()].at(-1);
    assert.equal(current.origin.id,old.origin.id); assert.notEqual(current.actionKey,old.actionKey);
    assert.equal(synthesized.length,1); assert.equal(usage,1);
    await readTtsTerminal(old); assert.equal((handler as any).readHeads.get(channel)?.phase,'emitted');
    await resumeReadTts(channel); await new Promise<void>(done=>setImmediate(done)); assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1);
  } finally { await stop(); }
});
test('actual stream-operations consumer clears the API parked head via cross-process boundary without a new provider', async () => {
  await setup(); const entered=barrier(), resume=barrier(), original=synthesize;
  synthesize=async input=>{ entered.resolve(); await resume.promise; return original(input); };
  seed('stream-head'); const processing=handler.processNext(channel); await entered.promise; studioConnected=false; resume.resolve(); await processing;
  const access=mock.method(fs,'access',async()=>{}), remove=mock.method(fs,'rm',async()=>{}), list=mock.method(fs,'readdir',async()=>[] as any),dir=mock.method(fs,'rmdir',async()=>{});
  try {
    const { clearSpeechFiles }=await import('../utils/speech.js');
    const { applyStreamOperationsDomainEvent }=await import('../domain_events/stream_operations_events.js');
    const noop=async()=>{};
    await applyStreamOperationsDomainEvent({type:'stream.ended',source:'twitch-eventsub',channelID:channel,payload:{event:{}}} as any, {
      hasNewerLifecycleEvent:async()=>false, readProgress:async()=>({}),writeProgress:noop,getAuthSkipReason:async()=>null,unloadChannelTimersFromCache:noop,resetRedemptionCost:async()=>({}),resetSumimetro:noop,clearChannelCache:noop,clearSpeechFiles,clearHistory:noop,getChannelEditors:async()=>({}),loadChannelAdminsIntoCache:noop,
    } as any);
    assert.equal((handler as any).readHeads.has(channel),false); assert.equal(runtime.ttsReservation,null);
    assert.equal((handler as any).fileCleanupTimeouts.has(`${channel}:stream-head`),true);
    studioConnected=true; peer.audioReady=true; await resumeReadTts(channel); await new Promise<void>(done=>setImmediate(done));
    assert.equal(synthesized.length,1); assert.equal(usage,1); assert.equal(petEvents.some(e=>e.event==='pet:play'),false);
  } finally { access.mock.restore(); remove.mock.restore(); list.mock.restore();dir.mock.restore(); synthesize=original; await stop(); }
});
test('lost stream-end hint is repaired by bounded existing recovery and cannot resume stale generated work', async () => {
  await setup(); const entered=barrier(), resume=barrier(), original=synthesize;
  synthesize=async input=>{ entered.resolve(); await resume.promise; return original(input); };
  seed('lost-session-hint'); const processing=handler.processNext(channel); await entered.promise; studioConnected=false; resume.resolve(); await processing;
  try {
    data.set(`twitch:${channel}:tts:session`,'new-session'); await handler.reconcileReadTtsSessions();
    assert.equal((handler as any).readHeads.has(channel),false); studioConnected=true; await handler.resumeIfIdle(channel);
    await new Promise<void>(done=>setImmediate(done)); assert.equal(synthesized.length,1); assert.equal(usage,1);
  } finally { synthesize=original; await stop(); }
});

for (const setting of ['readTts','master'] as const) test(`parked normal audio survives ${setting} disable and elects one live overlay without pet animation`, async () => {
  await setup(); const entered=barrier(), resume=barrier(), original=synthesize;
  synthesize=async input=>{entered.resolve(); await resume.promise; return original(input);};
  seed(`disabled-${setting}`); const processing=handler.processNext(channel); await entered.promise; studioConnected=false; resume.resolve(); await processing;
  try {
    if(setting==='readTts') config.settings.sources.readTts=false; else config.settings.enabled=false;
    config.runtime.readTtsEnabled=false; config.revision++; runtime.generation++; peer.audioReady=true;
    await invalidateReadTts(owner,'settings_changed');
    await new Promise<void>(done=>setImmediate(done)); await until(()=>(handler as any).readHeads.get(channel)?.phase==='parked');
    assert.equal(petEvents.some(e=>e.event==='pet:play'),false); assert.equal(publishAttempts,0);
    for(const socket of legacySockets.values()) socket.data.ttsReady=true;
    studioConnected=true; await handler.resumeIfIdle(channel); await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted');
    assert.equal(synthesized.length,1); assert.equal(usage,1); assert.ok(runtime.ttsReservation);
    const audio=events.filter(e=>e.event==='speech'&&e.payload.speechID===`disabled-${setting}`); assert.equal(audio.length,1);
    handler.handleSpeechPlayback(channel,{speechID:`disabled-${setting}`,phase:'playing',position:0},'legacy:legacy-a');
    await new Promise<void>(done=>setImmediate(done)); assert.equal(petEvents.some(e=>e.event==='pet:follow'||e.event==='pet:play'),false);
  } finally { synthesize=original; await stop(); }
});

test('stream end crossing private preparation cancels old callbacks before final emission', async () => {
  await setup(); studioConnected=false; peer.audioReady=true; const entered=barrier(),resume=barrier();
  afterPrivateCreate=async()=>{entered.resolve(); await resume.promise;}; seed('ending-private'); const processing=handler.processNext(channel); await entered.promise;
  data.set(`twitch:${channel}:tts:session`,'ended-during-private'); const ending=handler.handleSessionEnded(channel,'ended-during-private'); resume.resolve();
  try {await Promise.all([processing,ending]); assert.equal((handler as any).readHeads.has(channel),false); assert.equal(petEvents.some(e=>e.event==='pet:play'),false); assert.equal(runtime.ttsReservation,null);}
  finally {await stop();}
});
test('stream end stops possibly active private audio and schedules original-file terminal cleanup', async () => {
  await setup(); studioConnected=false; peer.audioReady=true; seed('ending-audio'); await handler.processNext(channel);
  try {
    assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1); data.set(`twitch:${channel}:tts:session`,'ended-active'); await handler.handleSessionEnded(channel,'ended-active');
    assert.equal((handler as any).readHeads.has(channel),false); assert.equal(runtime.ttsReservation,null); assert.ok(petEvents.some(e=>e.event==='pet:stop'));
    assert.equal((handler as any).fileCleanupTimeouts.has(`${channel}:ending-audio`),true);
    await resumeReadTts(channel); await new Promise<void>(done=>setImmediate(done)); assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1);
  } finally {await stop();}
});

async function bounded<T>(operation: Promise<T>, label: string) { let timer:NodeJS.Timeout|undefined; try{return await Promise.race([operation,new Promise<never>((_,reject)=>{timer=setTimeout(()=>reject(new Error(label)),250);})]);} finally{clearTimeout(timer);} }
async function clearActualStream() {
  const remove=mock.method(fs,'rm',async()=>{}), access=mock.method(fs,'access',async()=>{}), list=mock.method(fs,'readdir',async()=>[] as any), dir=mock.method(fs,'rmdir',async()=>{});
  try {const {clearSpeechFiles}=await import('../utils/speech.js');await clearSpeechFiles(channel);} finally {remove.mock.restore();access.mock.restore();list.mock.restore();dir.mock.restore();}
}
test('R4 payload snapshot cannot adopt a completed newer stream boundary before head creation', async () => {
  await setup(); const entered=barrier(),resume=barrier(); seed('before-boundary');
  afterPayloadRead=async()=>{entered.resolve();await resume.promise;}; const processing=handler.processNext(channel);await entered.promise;
  await clearActualStream(); resume.resolve();
  try {await processing;assert.equal(synthesized.length,0,'old dequeued payload must not adopt the new marker');assert.equal((handler as any).readHeads.has(channel),false);}
  finally {resume.resolve();await stop(processing);}
});
test('R4 stream marker publication is atomic with old queue removal; post-boundary enqueue survives cleanup', async () => {
  await setup();const entered=barrier(),resume=barrier();seed('old-at-marker');
  afterSessionWrite=async()=>{entered.resolve();await resume.promise;};const clearing=clearActualStream();await entered.promise;
  try {
    assert.equal((queues.get(`twitch:${channel}:tts:queue`)??[]).length,0,'new marker cannot coexist with the old queued payload');
    const result=await handler.queueRequest({channelID:channel,source:'chat-command',mode:'speak',provider:'kokoro',language:'en',voice:'test',text:'new session'} as any,{queue:{maxItems:20},voices:{en:'test',es:'test',gender:'male'}} as any);
    assert.equal(result.error,false);resume.resolve();await clearing;
    await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted');assert.equal(synthesized.length,1);
    assert.equal((handler as any).readHeads.get(channel).item.speechID,result.data!.speechID);
  } finally {resume.resolve();await clearing;await stop();}
});
for(const action of ['skip','clear'] as const) for(const setting of ['readTts','master'] as const) test(`R4 ${action} retires elected owner before following ordinary speech after ${setting} disable`, async()=>{
  await setup();for(const socket of legacySockets.values())socket.data.ttsReady=true;seed('old-owned');await handler.processNext(channel);
  await handler.control(channel,action);
  if(setting==='readTts')config.settings.sources.readTts=false;else config.settings.enabled=false;
  config.runtime.readTtsEnabled=false;config.revision++;runtime.generation++;await invalidateReadTts(owner,'settings_changed');
  seed('ordinary-after');await handler.processNext(channel);
  try {
    assert.equal((handler as any).readTtsOwners.get(channel)?.speechId,'ordinary-after', 'new ordinary audio owns a fresh correlated slot');
    assert.equal((handler as any).readTtsOwners.get(channel)?.source,'legacy:legacy-a');
    handler.handleSpeechPlayback(channel,{speechID:'ordinary-after',phase:'playing',position:0.5},'legacy:legacy-a');
    // The page is a tracked speech page, so its progress is kept on its own row of the delivery.
    assert.equal((handler as any).deliveryFor(channel,'ordinary-after')?.members.get('legacy:legacy-a')?.position,0.5);
    await handler.handleOverlayEnded(channel,'ordinary-after','ended','legacy:legacy-a');
    assert.equal(data.get(`twitch:${channel}:tts:processing`),undefined);
  } finally {await stop();}
});
for(const stage of ['reserve','independent'] as const) for(const action of ['skip','clear','stream-end'] as const) test(`R4 ${action} immediately cancels ${stage} wait without touching independent audio`,async()=>{
  await setup();const lease=structuredClone(runtime.lease);
  runtime.activeRequestId='independent-audio';rows.set('independent-audio',{_id:'independent-audio',status:'playing',phaseDeadline:new Date(Date.now()+120000)});
  if(stage==='reserve')runtime.notBefore=new Date(Date.now()+120000);
  // Distinct requests use distinct IDs; a retired cancellation identity must not
  // accidentally become the next fixture's new request.
  const speechID=`cancel-${stage}-${action}`;seed(speechID);const processing=handler.processNext(channel);let cancelling:Promise<void>|undefined;
  try {
    await until(()=>(handler as any).readHeads.has(channel)&&(stage==='reserve'?configurationReads>0:(handler as any).activePumps===1&&!!runtime.ttsReservation));
    await new Promise<void>(done=>setImmediate(done));
    cancelling=action==='stream-end'?handler.handleSessionEnded(channel,'ended-cancel'):handler.control(channel,action);
    await bounded(Promise.all([processing,cancelling]),'cancel waited for independent deadline');
    assert.equal((handler as any).activePumps,0);assert.equal((handler as any).readHeads.has(channel),false);
    assert.equal(runtime.activeRequestId,'independent-audio');assert.deepEqual(runtime.lease,lease);assert.equal(rows.get('independent-audio').status,'playing');
    if(stage==='reserve'&&action==='skip') {
      // Intentionally retry the cancelled ID within this case. Keep its tombstone:
      // it must fence duplicate work without another provider or play.
      assert.equal((handler as any).interruptedSpeechIds.get(channel),speechID);
      const providers=synthesized.length,plays=petEvents.filter(e=>e.event==='pet:play').length;
      seed(speechID);await handler.processNext(channel);
      assert.equal((handler as any).readHeads.has(channel),false);assert.equal(synthesized.length,providers);
      assert.equal(petEvents.filter(e=>e.event==='pet:play').length,plays);
      assert.equal(runtime.activeRequestId,'independent-audio');assert.deepEqual(runtime.lease,lease);
    }
  } finally {runtime.activeRequestId=null;runtime.notBefore=new Date(0);observeReadTtsRuntime(runtime);await Promise.allSettled([processing,cancelling]);await stop();}
});
test('R4 cancelling one owner wait does not strand another channel waiting on the same independent turn',async()=>{
  await setup();const other='123457';runtime.activeRequestId='shared-independent';rows.set('shared-independent',{_id:'shared-independent',status:'playing',phaseDeadline:new Date(Date.now()+120000)});
  seed('first-shared');const first=handler.processNext(channel);await until(()=>(handler as any).activePumps===1&&!!runtime.ttsReservation);await new Promise<void>(done=>setImmediate(done));
  queues.set(`twitch:${other}:tts:queue`,['second-shared']);data.set(`twitch:${other}:tts:queue:data:second-shared`,JSON.stringify({channelID:other,speechID:'second-shared',provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'second'}));
  const second=handler.processNext(other);await new Promise<void>(done=>setImmediate(done));
  try {
    await bounded(Promise.all([first,handler.control(channel,'skip')]),'first owner wait did not abort');
    await until(()=>runtime.ttsReservation?.speechId==='second-shared');assert.equal(runtime.activeRequestId,'shared-independent');
    runtime.activeRequestId=null;observeReadTtsRuntime(runtime);await bounded(second,'remaining owner wait was stranded');
    assert.equal((handler as any).readHeads.get(other)?.phase,'emitted');assert.equal((handler as any).activePumps,0);
  } finally {runtime.activeRequestId=null;runtime.notBefore=new Date(0);observeReadTtsRuntime(runtime);await handler.control(other,'clear');await Promise.allSettled([first,second]);await handler.cleanupChannel(other);await stop();}
});

for (const setting of ['readTts', 'master'] as const) test(`R6 ${setting} disable before first reservation preserves the created head and one same-file overlay`, async () => {
  await setup(); const entered=barrier(), resume=barrier();
  for(const socket of legacySockets.values()) socket.data.ttsReady=true;
  afterProcessingSet=async()=>{entered.resolve();await resume.promise;};
  const speech=`before-reserve-${setting}`; seed(speech); const processing=handler.processNext(channel); await entered.promise;
  try {
    assert.equal((handler as any).readHeads.get(channel)?.item.speechID,speech);assert.equal(runtime.ttsReservation,null);
    if(setting==='readTts') config.settings.sources.readTts=false; else config.settings.enabled=false;
    config.runtime.readTtsEnabled=false;config.revision++;runtime.generation++;
    await invalidateReadTts(owner,'settings_changed');resume.resolve();await processing;
    assert.equal((handler as any).readHeads.get(channel)?.phase,'emitted');
    assert.equal(events.filter(e=>e.event==='speech'&&e.payload.speechID===speech).length,1);
    assert.equal((handler as any).currentFiles.get(`${channel}:${speech}`),file);
    assert.equal(synthesized.length,1);assert.equal(usage,1);assert.ok(runtime.ttsReservation);
    await handler.resumeIfIdle(channel);await new Promise<void>(done=>setImmediate(done));
    assert.equal(events.filter(e=>e.event==='speech'&&e.payload.speechID===speech).length,1);
    assert.equal(petEvents.some(e=>e.event==='pet:play'||e.event==='pet:follow'),false);
  } finally {resume.resolve();await processing;await stop();}
});
test('R6 reservation release wakes a ready other-channel contender only after authoritative clear',async()=>{
  await setup();seed('release-first');await handler.processNext(channel);
  const other='123458',entered=barrier(),resume=barrier();
  queues.set(`twitch:${other}:tts:queue`,['release-second']);data.set(`twitch:${other}:tts:queue:data:release-second`,JSON.stringify({channelID:other,speechID:'release-second',provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'second'}));
  const second=handler.processNext(other);await until(()=>failedClaims>0);await new Promise<void>(done=>setImmediate(done));
  beforeReservationClear=async()=>{entered.resolve();await resume.promise;};
  const ending=handler.handleSpeechEnded(channel,'release-first');await entered.promise;
  try {
    const claims=failedClaims;await new Promise<void>(done=>setImmediate(done));
    assert.equal(failedClaims,claims,'no release notification before Mongo clear');
    resume.resolve();await ending;
    await bounded(second,'ready contender slept after reservation clear');
    assert.equal((handler as any).readHeads.get(other)?.phase,'emitted');assert.equal(runtime.ttsReservation?.speechId,'release-second');
  } finally {resume.resolve();await ending;await handler.control(other,'clear');await second;await handler.cleanupChannel(other);await stop();}
});
for(const stage of ['reservation','studio'] as const) test(`R6 natural end and skip share ${stage} terminal cleanup; old A cannot unlock ordinary B and C`,async()=>{
  await setup();for(const socket of legacySockets.values())socket.data.ttsReady=true;
  seed(`terminal-A-${stage}`);await handler.processNext(channel);
  const entered=barrier(),resume=barrier();const pause=async()=>{entered.resolve();await resume.promise;};
  if(stage==='reservation')beforeReservationClear=pause;else beforeStudioEnd=pause;
  const ending=handler.handleSpeechEnded(channel,`terminal-A-${stage}`);await entered.promise;
  let skipped=false;const skipping=handler.control(channel,'skip').then(()=>{skipped=true;});
  try {
    config.settings.sources.readTts=false;config.runtime.readTtsEnabled=false;config.revision++;runtime.generation++;
    await invalidateReadTts(owner,'settings_changed');seed(`ordinary-B-${stage}`,`queued-C-${stage}`);
    await new Promise<void>(done=>setImmediate(done));await new Promise<void>(done=>setImmediate(done));
    assert.equal(skipped,false,'skip must join already-running terminal cleanup');
    assert.equal(synthesized.includes(`ordinary-B-${stage}`),false);
    resume.resolve();await Promise.all([ending,skipping]);await until(()=>synthesized.includes(`ordinary-B-${stage}`));
    await new Promise<void>(done=>setImmediate(done));
    assert.equal(data.get(`twitch:${channel}:tts:processing`),`ordinary-B-${stage}`);
    assert.equal((handler as any).processingChannels.has(channel),true);
    await handler.processNext(channel);await handler.handleSpeechEnded(channel,`terminal-A-${stage}`);
    assert.equal(synthesized.includes(`queued-C-${stage}`),false);
    await handler.handleSpeechEnded(channel,`ordinary-B-${stage}`);await until(()=>synthesized.includes(`queued-C-${stage}`));
  } finally {resume.resolve();await Promise.allSettled([ending,skipping]);await stop();}
});

test('R6 reservation-only recovery transition resumes a ready queue without lease or generation changes',async()=>{
  await setup();runtime.ttsReservation={speechId:'external-old',token:'external-token',expiresAt:new Date(Date.now()+120000)};
  seed('recovery-only-token');const processing=handler.processNext(channel);await until(()=>failedClaims>0);await new Promise<void>(done=>setImmediate(done));
  try {
    runtime.ttsReservation=null;observeReadTtsRuntime(runtime);
    await bounded(processing,'reservation-only recovery did not wake the ready head');
    assert.equal((handler as any).readHeads.get(channel)?.phase,'emitted');assert.equal(synthesized.length,1);assert.equal(usage,1);
  } finally {await handler.control(channel,'clear');await processing;await stop();}
});
for(const failure of ['rejected','replaced-token'] as const) test(`R6 ${failure} reservation clear cannot advertise availability or clear its successor`,async()=>{
  await setup();seed(`clear-${failure}`);await handler.processNext(channel);
  const other='123459',entered=barrier(),resume=barrier();
  queues.set(`twitch:${other}:tts:queue`,[`wait-${failure}`]);data.set(`twitch:${other}:tts:queue:data:wait-${failure}`,JSON.stringify({channelID:other,speechID:`wait-${failure}`,provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'second'}));
  const second=handler.processNext(other);await until(()=>failedClaims>0);await new Promise<void>(done=>setImmediate(done));
  beforeReservationClear=async()=>{entered.resolve();await resume.promise;if(failure==='rejected')throw new Error('fixture Mongo clear rejected');};
  const ending=handler.handleSpeechEnded(channel,`clear-${failure}`);const outcome=ending.then(()=>null,error=>error);await entered.promise;
  try {
    if(failure==='replaced-token')runtime.ttsReservation={speechId:'newer-owner',token:'newer-token',expiresAt:new Date(Date.now()+120000)};
    const held=structuredClone(runtime.ttsReservation),claims=failedClaims;resume.resolve();
    const error=await outcome;assert.equal(!!error,failure==='rejected');
    await new Promise<void>(done=>setImmediate(done));assert.equal(failedClaims,claims);
    assert.deepEqual(runtime.ttsReservation,held,'failed old-token cleanup must preserve authoritative ownership');
    assert.equal(synthesized.length,1,'contender cannot synthesize before actual release');
    runtime.ttsReservation=null;observeReadTtsRuntime(runtime);
    await bounded(second,'authoritative recovery could not release the contender');
    assert.equal((handler as any).readHeads.get(other)?.phase,'emitted');
  } finally {resume.resolve();await outcome;await handler.control(other,'clear');await second;await handler.cleanupChannel(other);await stop();}
});

test('R7 enabling read-TTS during the first processing write routes the same file through the pet', async () => {
  await setup(); config.settings.sources.readTts=false; config.runtime.readTtsEnabled=false; await invalidateReadTts(owner,'settings_changed');
  const entered=barrier(), resume=barrier();
  afterProcessingSet=async()=>{entered.resolve();await resume.promise;};
  seed('enable-mid-write'); const processing=handler.processNext(channel); await entered.promise;
  try {
    assert.equal((handler as any).readHeads.has(channel),false,'queue planned the ordinary path before the switch');
    config.settings.sources.readTts=true; config.runtime.readTtsEnabled=true; config.revision++; peer.audioReady=true;
    await invalidateReadTts(owner,'settings_changed'); resume.resolve(); await processing;
    await until(()=>petEvents.some(e=>e.event==='pet:play'));
    assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1);
    assert.equal((handler as any).readHeads.get(channel)?.phase,'emitted');
    assert.equal(events.some(e=>e.event==='speech'&&e.payload.speechID==='enable-mid-write'),false,'no ordinary overlay dispatch');
    assert.equal(synthesized.length,1); assert.equal(usage,1);
  } finally {resume.resolve();await processing;await stop();}
});
test('R7 failed Studio teardown during terminal cleanup still frees the head for the next item', async () => {
  await setup(); seed('strand-A','strand-B'); await handler.processNext(channel);
  assert.equal((handler as any).readHeads.get(channel)?.phase,'emitted');
  beforeStudioEnd=async()=>{throw new Error('fixture Studio teardown rejected');};
  const error=await handler.handleSpeechEnded(channel,'strand-A').then(()=>null,e=>e);
  try {
    assert.ok(error,'the failure is still reported');
    await until(()=>synthesized.includes('strand-B'));
    assert.equal((handler as any).readHeads.get(channel)?.item.speechID,'strand-B');
    assert.equal(synthesized.filter(id=>id==='strand-A').length,1);
  } finally {await stop();}
});
test('R7 rejected reservation clear retries the same token so the next item can reserve', async () => {
  await setup(); seed('retry-A','retry-B'); await handler.processNext(channel);
  assert.equal(runtime.ttsReservation?.speechId,'retry-A');
  beforeReservationClear=async()=>{throw new Error('fixture Mongo clear rejected');};
  const error=await handler.handleSpeechEnded(channel,'retry-A').then(()=>null,e=>e);
  try {
    assert.ok(error,'the failure is still reported');
    assert.equal((handler as any).readHeads.get(channel)?.item.speechID==='retry-A',false,'failed head does not hold the channel');
    await until(()=>runtime.ttsReservation?.speechId==='retry-B');
    await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted');
    assert.equal(synthesized.filter(id=>id==='retry-A').length,1); assert.equal(synthesized.filter(id=>id==='retry-B').length,1);
  } finally {await stop();}
});

for(const stage of ['pop','processing'] as const)test(`R8 full head capacity at ${stage} backpressures an off-to-on item before provider or billing`,async()=>{
  await setup();config.settings.sources.readTts=false;config.runtime.readTtsEnabled=false;await invalidateReadTts(owner,'settings_changed');
  const internals=handler as any,entered=barrier(),resume=barrier();
  for(let i=0;i<128;i++)internals.headClaims.add(`capacity-${i}`);
  const pause=async()=>{entered.resolve();await resume.promise;};if(stage==='pop')afterPayloadRead=pause;else afterProcessingSet=pause;
  const speech=`capacity-enable-${stage}`;seed(speech,`capacity-later-${stage}`);
  for(const [i,id] of [speech,`capacity-later-${stage}`].entries()){const key=`twitch:${channel}:tts:queue:data:${id}`,item=JSON.parse(data.get(key)!);data.set(key,JSON.stringify({...item,timestamp:Date.now()-10000+i,usageRequestID:`request-${id}`,usageEntryID:`entry-${id}`}));}
  const processing=handler.processNext(channel);await entered.promise;
  const original=JSON.parse(data.get(`twitch:${channel}:tts:queue:data:${speech}`)!);
  try {
    config.settings.sources.readTts=true;config.runtime.readTtsEnabled=true;config.revision++;peer.audioReady=true;studioConnected=graceConnected=false;
    await invalidateReadTts(owner,'settings_changed');resume.resolve();await processing;await new Promise<void>(done=>setImmediate(done));
    assert.equal(synthesized.length,0,'capacity cannot fall through to synthesis');assert.equal(usage,0);
    assert.equal(internals.readHeads.has(channel),false);assert.equal(internals.headClaims.size,128);assert.equal(runtime.ttsReservation,null);
    assert.equal(queues.get(`twitch:${channel}:tts:queue`)?.includes(speech),true);
    const retained=JSON.parse(data.get(`twitch:${channel}:tts:queue:data:${speech}`)!);
    assert.deepEqual(retained,{...original,queueSession:null});assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),[speech,`capacity-later-${stage}`]);
    assert.ok(internals.capacityWaiters.has(channel));
    internals.headClaims.clear();internals.wakeCapacityWaiters();
    await until(()=>petEvents.some(e=>e.event==='pet:play'));
    assert.deepEqual(synthesized,[speech]);assert.equal(usage,1);
    assert.equal(internals.readHeads.get(channel)?.item.speechID,speech);
  } finally {resume.resolve();internals.headClaims.clear();internals.capacityWaiters.clear();await processing;await stop();}
});
for(const action of ['skip','clear'] as const)test(`R8 active private ${action} stops before a failed request lookup and retries only its cleanup`,async()=>{
  await setup();peer.audioReady=true;studioConnected=graceConnected=false;seed(`lookup-failure-${action}`);await handler.processNext(channel);
  const id=runtime.activeRequestId,lease=structuredClone(runtime.lease),generation=runtime.generation;
  let lookups=0;
  beforePrivateRead=async request=>{if(request===id&&++lookups===1)throw new Error('fixture request lookup rejected');};
  const failure=await handler.control(channel,action).then(()=>null,error=>error);
  try {
    assert.ok(failure,'request cleanup error remains observable');
    assert.ok(petEvents.some(e=>e.event==='pet:stop'&&e.data.requestId===id&&e.data.generation===generation),'known private identity must stop despite lookup failure');
    assert.equal((handler as any).readHeads.has(channel),false);assert.equal(runtime.ttsReservation,null);
    await until(()=>rows.get(id)?.status==='cancelled');
    assert.equal(runtime.activeRequestId,null);assert.deepEqual(runtime.lease,lease);assert.equal(runtime.generation,generation);
    await until(()=>lookups>1);await directoryRemoved(rows.get(id).privateDir);
    assert.equal(synthesized.length,1);assert.equal(usage,1);assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1);
  } finally {beforePrivateRead=undefined;await stop();}
});

test('R8 an existing capacity claim converts to one head at the exact 128 bound',async()=>{
  await setup();const internals=handler as any;for(let i=0;i<127;i++)internals.headClaims.add(`claimed-${i}`);
  peer.audioReady=true;studioConnected=graceConnected=false;seed('claimed-at-bound');
  try {await handler.processNext(channel);assert.equal(internals.headClaims.size+internals.readHeads.size,128);assert.equal(internals.headClaims.has(channel),false);assert.equal(petEvents.filter(e=>e.event==='pet:play').length,1);assert.equal(usage,1);}
  finally {internals.headClaims.clear();await stop();}
});
for(const action of ['skip','clear','stream-end'] as const)test(`R8 ${action} crossing capacity requeue retires only the old ungenerated item`,async()=>{
  await setup();config.settings.sources.readTts=false;config.runtime.readTtsEnabled=false;await invalidateReadTts(owner,'settings_changed');
  const internals=handler as any,entered=barrier(),resume=barrier(),requeued=barrier(),finishRequeue=barrier();
  for(let i=0;i<128;i++)internals.headClaims.add(`blocked-${i}`);
  afterProcessingSet=async()=>{entered.resolve();await resume.promise;};
  const speech=`blocked-${action}`;seed(speech,'still-waiting');const processing=handler.processNext(channel);await entered.promise;
  let controlling:Promise<void>|undefined;
  try {
    config.settings.sources.readTts=true;config.runtime.readTtsEnabled=true;config.revision++;peer.audioReady=true;studioConnected=graceConnected=false;
    await invalidateReadTts(owner,'settings_changed');
    afterDel=async key=>{if(key.endsWith(':tts:processing')){afterDel=undefined;requeued.resolve();await finishRequeue.promise;}};
    resume.resolve();await requeued.promise;
    if(action==='stream-end') {
      await clearActualStream();
      const {enqueueTtsSession}=await import('../utils/tts/tts_session.util.js');
      await enqueueTtsSession(cache as any,channel,'after-capacity-boundary',Date.now(),JSON.stringify({channelID:channel,speechID:'after-capacity-boundary',provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'new session'}));
    } else controlling=handler.control(channel,action);
    finishRequeue.resolve();await Promise.all([processing,controlling]);
    assert.equal(synthesized.length,0);assert.equal(usage,0);assert.equal(data.has(`twitch:${channel}:tts:queue:data:${speech}`),false);
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`)??[],action==='skip'?['still-waiting']:action==='clear'?[]:['after-capacity-boundary']);
    internals.headClaims.clear();internals.wakeCapacityWaiters();
    if(action==='stream-end'){await until(()=>petEvents.some(e=>e.event==='pet:play'));assert.deepEqual(synthesized,['after-capacity-boundary']);}
  } finally {resume.resolve();finishRequeue.resolve();internals.headClaims.clear();internals.capacityWaiters.clear();await Promise.allSettled([processing,controlling]);await stop();}
});
for(const successor of ['private','independent'] as const)test(`R8 delayed old private cleanup preserves ${successor} successor identity, lease and files`,async()=>{
  await setup();peer.audioReady=true;studioConnected=graceConnected=false;seed(`cleanup-old-${successor}`);await handler.processNext(channel);
  const oldId=runtime.activeRequestId,oldDir=rows.get(oldId).privateDir,entered=barrier(),resume=barrier();let reads=0;
  beforePrivateRead=async id=>{if(id!==oldId)return;if(++reads===1)throw new Error('fixture transient lookup failure');entered.resolve();await resume.promise;};
  await assert.rejects(handler.control(channel,'skip'));await entered.promise;
  let nextId:string;
  try {
    runtime.activeRequestId=null;
    if(successor==='private') {seed('cleanup-new-private');await handler.processNext(channel);nextId=runtime.activeRequestId;assert.notEqual(nextId,oldId);}
    else {nextId='independent-successor';runtime.activeRequestId=nextId;runtime.generation++;rows.set(nextId,{_id:nextId,ownerId:owner,generation:runtime.generation,status:'playing',operation:'speech'});}
    const current=structuredClone(runtime),stops=petEvents.filter(e=>e.event==='pet:stop').length;
    resume.resolve();await until(()=>rows.get(oldId).status==='cancelled');await until(()=>runtime.activeRequestId===nextId);
    await new Promise<void>(done=>setImmediate(done));
    assert.deepEqual(runtime,current);assert.equal(petEvents.filter(e=>e.event==='pet:stop').length,stops);assert.notEqual(rows.get(nextId).status,'cancelled');
    await directoryRemoved(oldDir);if(successor==='private')await fs.access(rows.get(nextId).privateDir);
    assert.equal(petEvents.filter(e=>e.event==='pet:play'&&e.data.requestId===oldId).length,1);
  } finally {resume.resolve();beforePrivateRead=undefined;if(successor==='independent')runtime.activeRequestId=null;await stop();}
});
test('R8 cleanup retry repairs exact runtime link after request terminal status persisted before failure',async()=>{
  await setup();peer.audioReady=true;studioConnected=graceConnected=false;seed('partial-terminal');await handler.processNext(channel);
  const id=runtime.activeRequestId,lease=structuredClone(runtime.lease);afterFinishStatus=async()=>{throw new Error('fixture failure after terminal CAS');};
  try {
    await assert.rejects(handler.control(channel,'clear'));assert.equal(rows.get(id).status,'cancelled');assert.equal(runtime.activeRequestId,id);
    assert.ok(petEvents.some(e=>e.event==='pet:stop'&&e.data.requestId===id));
    await until(()=>runtime.activeRequestId===null);assert.deepEqual(runtime.lease,lease);await directoryRemoved(rows.get(id).privateDir);
    assert.equal(usage,1);assert.equal(synthesized.length,1);
  } finally {afterFinishStatus=undefined;await stop();}
});

test('R8 exact private stop precedes a held lookup; successor waits for cleanup and survives stale end',async()=>{
  await setup();peer.audioReady=true;studioConnected=graceConnected=false;seed('held-cleanup-old','held-cleanup-next');await handler.processNext(channel);
  const id=runtime.activeRequestId,generation=runtime.generation,entered=barrier(),resume=barrier();let reads=0;
  beforePrivateRead=async request=>{if(request===id&&++reads===1){entered.resolve();await resume.promise;throw new Error('fixture held lookup rejected');}};
  const control=handler.control(channel,'skip').then(()=>null,error=>error);await entered.promise;
  try {
    assert.ok(petEvents.some(e=>e.event==='pet:stop'&&e.data.requestId===id&&e.data.generation===generation));
    assert.equal(runtime.activeRequestId,id);assert.deepEqual(synthesized,['held-cleanup-old']);assert.equal(rows.size,1);
    resume.resolve();assert.ok(await control);await until(()=>petEvents.filter(e=>e.event==='pet:play').length===2);
    const current=structuredClone(runtime),nextId=runtime.activeRequestId,stops=petEvents.filter(e=>e.event==='pet:stop').length;
    assert.notEqual(nextId,id);assert.equal(rows.get(id).status,'cancelled');
    await handler.handleSpeechEnded(channel,'held-cleanup-old');await readTtsTerminal(rows.get(id));
    assert.deepEqual(runtime,current);assert.equal(petEvents.filter(e=>e.event==='pet:stop').length,stops);
    assert.deepEqual(synthesized,['held-cleanup-old','held-cleanup-next']);assert.equal(usage,2);
  } finally {resume.resolve();await control;beforePrivateRead=undefined;await stop();}
});
for(const mode of ['exhaustion','close'] as const)test(`R8 private cleanup retries are coalesced and bounded through ${mode}`,async()=>{
  await setup();peer.audioReady=true;studioConnected=graceConnected=false;const speech=`retry-bound-${mode}`;mock.timers.enable({apis:['setTimeout']});seed(speech);await handler.processNext(channel);
  const id=runtime.activeRequestId,dir=rows.get(id).privateDir;let reads=0;
  beforePrivateRead=async request=>{if(request===id){reads++;throw new Error('fixture persistent lookup failure');}};
  const drain=async()=>{for(let i=0;i<8;i++)await new Promise<void>(done=>setImmediate(done));};
  try {
    await assert.rejects(handler.control(channel,'clear'));await releaseReadTts(channel,speech);assert.equal(reads,1);
    if(mode==='close')await close();
    for(const delay of [250,1000,4000,15000,60000]){mock.timers.tick(delay);await drain();}
    assert.equal(reads,mode==='close'?1:6);mock.timers.tick(120000);await drain();assert.equal(reads,mode==='close'?1:6);
    assert.equal(petEvents.filter(e=>e.event==='pet:stop'&&e.data.requestId===id).length,1);assert.equal(synthesized.length,1);assert.equal(usage,1);
  } finally {mock.timers.reset();beforePrivateRead=undefined;await stop();await rm(dir,{recursive:true,force:true});}
});

for(const stage of ['pop','processing'] as const)test(`R9 capacity wake during held final requeue at ${stage} resumes exact FIFO work once`,async()=>{
  await setup();config.settings.sources.readTts=false;config.runtime.readTtsEnabled=false;await invalidateReadTts(owner,'settings_changed');
  const internals=handler as any,entered=barrier(),resume=barrier(),requeued=barrier(),finishRequeue=barrier();
  const speech=`early-capacity-${stage}`,later=`early-capacity-later-${stage}`;
  for(let i=0;i<128;i++)internals.headClaims.add(`early-claim-${i}`);
  const pause=async()=>{entered.resolve();await resume.promise;};if(stage==='pop')afterPayloadRead=pause;else afterProcessingSet=pause;
  seed(speech,later);
  for(const [i,id] of [speech,later].entries()){const key=`twitch:${channel}:tts:queue:data:${id}`,item=JSON.parse(data.get(key)!);data.set(key,JSON.stringify({...item,timestamp:Date.now()-10000+i,usageRequestID:`request-${id}`,usageEntryID:`entry-${id}`}));}
  const original=JSON.parse(data.get(`twitch:${channel}:tts:queue:data:${speech}`)!);
  const processing=handler.processNext(channel);await entered.promise;
  let earlyCalls=0;const processNext=handler.processNext.bind(handler);
  const spy=mock.method(handler,'processNext',async(id:string)=>{if(id===channel&&internals.dispatches.has(id))earlyCalls++;return processNext(id);});
  try {
    config.settings.sources.readTts=true;config.runtime.readTtsEnabled=true;config.revision++;peer.audioReady=true;studioConnected=graceConnected=false;
    await invalidateReadTts(owner,'settings_changed');
    afterDel=async key=>{if(key.endsWith(':tts:processing')){afterDel=undefined;requeued.resolve();await finishRequeue.promise;}};
    resume.resolve();await requeued.promise;assert.ok(internals.capacityWaiters.has(channel));
    internals.headClaims.clear();await executeCapacityWake(internals);
    assert.equal(earlyCalls,0,'the executed scan skips the held dispatch');
    for(let i=0;i<5;i++)await new Promise<void>(done=>setImmediate(done));
    assert.equal(earlyCalls,0,'blocked wake must not reschedule itself');assert.equal(synthesized.length,0);assert.equal(usage,0);
    assert.deepEqual(JSON.parse(data.get(`twitch:${channel}:tts:queue:data:${speech}`)!),{...original,queueSession:null});
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),[speech,later]);assert.ok(internals.capacityWaiters.size<=128);
    finishRequeue.resolve();await processing;
    await until(()=>petEvents.some(e=>e.event==='pet:play'));
    assert.deepEqual(synthesized,[speech]);assert.equal(usage,1);assert.equal(internals.capacityWaiters.has(channel),false);
    await handler.handleSpeechEnded(channel,speech);await until(()=>petEvents.filter(e=>e.event==='pet:play').length===2);
    assert.deepEqual(synthesized,[speech,later]);assert.equal(usage,2);assert.equal(internals.capacityWaiters.size,0);
  } finally {spy.mock.restore();resume.resolve();finishRequeue.resolve();internals.headClaims.clear();internals.capacityWaiters.clear();await processing;await stop();}
});
for(const action of ['skip','clear','stream-end'] as const)test(`R9 ${action} still fences an early capacity wake through the final requeue response`,async()=>{
  await setup();config.settings.sources.readTts=false;config.runtime.readTtsEnabled=false;await invalidateReadTts(owner,'settings_changed');
  const internals=handler as any,entered=barrier(),resume=barrier(),requeued=barrier(),finishRequeue=barrier();
  const speech=`early-control-${action}`,later=`early-control-later-${action}`,next=`early-new-session-${action}`;
  for(let i=0;i<128;i++)internals.headClaims.add(`control-claim-${i}`);
  afterProcessingSet=async()=>{entered.resolve();await resume.promise;};
  seed(speech,later);const processing=handler.processNext(channel);await entered.promise;
  let controlling:Promise<void>|undefined,earlyCalls=0;const processNext=handler.processNext.bind(handler);
  const spy=mock.method(handler,'processNext',async(id:string)=>{if(id===channel&&internals.dispatches.has(id))earlyCalls++;return processNext(id);});
  try {
    config.settings.sources.readTts=true;config.runtime.readTtsEnabled=true;config.revision++;peer.audioReady=true;studioConnected=graceConnected=false;
    await invalidateReadTts(owner,'settings_changed');
    afterDel=async key=>{if(key.endsWith(':tts:processing')){afterDel=undefined;requeued.resolve();await finishRequeue.promise;}};
    resume.resolve();await requeued.promise;internals.headClaims.clear();await executeCapacityWake(internals);
    assert.equal(earlyCalls,0);assert.ok(internals.capacityWaiters.has(channel));
    if(action==='stream-end') {
      await clearActualStream();
      const {enqueueTtsSession}=await import('../utils/tts/tts_session.util.js');
      await enqueueTtsSession(cache as any,channel,next,Date.now(),JSON.stringify({channelID:channel,speechID:next,provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'new session'}));
    } else controlling=handler.control(channel,action);
    assert.equal(synthesized.length,0);assert.equal(usage,0);
    finishRequeue.resolve();await Promise.all([processing,controlling]);
    if(action!=='clear')await until(()=>petEvents.some(e=>e.event==='pet:play'));
    await until(()=>internals.capacityWaiters.size===0);
    assert.deepEqual(synthesized,action==='clear'?[]:[action==='skip'?later:next]);assert.equal(usage,action==='clear'?0:1);
    assert.equal(data.has(`twitch:${channel}:tts:queue:data:${speech}`),false);
    for(let i=0;i<5;i++)await new Promise<void>(done=>setImmediate(done));
    assert.equal(earlyCalls,0,'settled controls cannot create a blocked wake loop');
  } finally {spy.mock.restore();resume.resolve();finishRequeue.resolve();internals.headClaims.clear();internals.capacityWaiters.clear();await Promise.allSettled([processing,controlling]);await stop();}
});


test('R10 held clear of first capacity waiter cannot starve a second ready channel',async()=>{
  await setup();const internals=handler as any,other='123460',entered=barrier(),resume=barrier();
  for(let i=0;i<128;i++)internals.headClaims.add(`fair-claim-${i}`);
  seed('fair-clear-A');queues.set(`twitch:${other}:tts:queue`,['fair-ready-B']);
  data.set(`twitch:${other}:tts:queue:data:fair-ready-B`,JSON.stringify({channelID:other,speechID:'fair-ready-B',provider:'kokoro',mode:'speak',language:'en',voice:'test',text:'ready B'}));
  await handler.processNext(channel);await handler.processNext(other);assert.deepEqual([...internals.capacityWaiters],[channel,other]);
  beforeStudioControl=async(id,action)=>{if(id===channel&&action==='clear'){beforeStudioControl=undefined;entered.resolve();await resume.promise;}};
  const clearing=handler.control(channel,'clear');await entered.promise;
  const processNext=handler.processNext.bind(handler),calls:string[]=[];
  const spy=mock.method(handler,'processNext',async(id:string)=>{calls.push(id);return processNext(id);});
  try {
    internals.headClaims.delete('fair-claim-0');await executeCapacityWake(internals,20);
    assert.deepEqual(calls,[other],'busy A cannot spend the one free slot');
    await until(()=>synthesized.includes('fair-ready-B'));
    assert.equal(synthesized.includes('fair-clear-A'),false);
    resume.resolve();await clearing;
    await until(()=>synthesized.includes('fair-ready-B'));
    assert.deepEqual(synthesized,['fair-ready-B']);assert.equal(usage,1);assert.equal(internals.capacityWaiters.has(channel),false);
    assert.equal(internals.readHeads.size+internals.headClaims.size,128);
  } finally {resume.resolve();spy.mock.restore();beforeStudioControl=undefined;await clearing;internals.headClaims.clear();internals.capacityWaiters.clear();await handler.control(other,'clear');await handler.cleanupChannel(other);await stop();}
});

for(const action of ['clear','skip'] as const)test(`R10 ${action} beginning after wake scheduling cannot hide B and A backlog resumes in order`,async()=>{
  await setup();const internals=handler as any,other='123461',entered=barrier(),resume=barrier();
  const a=`scheduled-${action}-A`,later=`scheduled-${action}-later`,b=`scheduled-${action}-B`;
  for(let i=0;i<128;i++)internals.headClaims.add(`scheduled-claim-${i}`);
  seedChannel(channel,a,later);seedChannel(other,b);await handler.processNext(channel);await handler.processNext(other);
  beforeStudioControl=async(id,kind)=>{if(id===channel&&kind===action){beforeStudioControl=undefined;entered.resolve();await resume.promise;}};
  internals.headClaims.delete('scheduled-claim-0');const wake=executeCapacityWake(internals,20);
  const controlling=handler.control(channel,action);await entered.promise;
  try {
    await wake;await until(()=>internals.readHeads.get(other)?.phase==='emitted');assert.deepEqual(synthesized,[b]);assert.equal(usage,1);
    resume.resolve();await controlling;
    if(action==='skip')await until(()=>internals.capacityWaiters.has(channel));
    else assert.equal(internals.capacityWaiters.has(channel),false);
    await handler.handleSpeechEnded(other,b);
    if(action==='skip') {
      await until(()=>internals.readHeads.get(channel)?.phase==='emitted');assert.deepEqual(synthesized,[b,a]);
      await handler.handleSpeechEnded(channel,a);await until(()=>internals.readHeads.get(channel)?.phase==='emitted'&&internals.readHeads.get(channel)?.item.speechID===later);assert.deepEqual(synthesized,[b,a,later]);assert.equal(usage,3);
    } else {for(let i=0;i<5;i++)await new Promise<void>(done=>setImmediate(done));assert.deepEqual(synthesized,[b]);assert.equal(usage,1);}
    assert.equal(internals.capacityWaiters.size,0);assert.ok(internals.readHeads.size+internals.headClaims.size<=128);
  } finally {resume.resolve();beforeStudioControl=undefined;await controlling;internals.headClaims.clear();internals.capacityWaiters.clear();await handler.control(other,'clear');await handler.cleanupChannel(other);await stop();}
});
for(const retire of ['empty-resume','channel-cleanup','stream-end'] as const)test(`R10 ${retire} retires an empty capacity waiter even when no slot is free`,async()=>{
  await setup();const internals=handler as any;for(let i=0;i<128;i++)internals.headClaims.add(`retire-claim-${i}`);
  seed(`retire-${retire}`);await handler.processNext(channel);assert.ok(internals.capacityWaiters.has(channel));
  try {
    if(retire==='empty-resume'){queues.set(`twitch:${channel}:tts:queue`,[]);await handler.resumeIfIdle(channel);}else if(retire==='stream-end')await clearActualStream();else await handler.cleanupChannel(channel);
    assert.equal(internals.capacityWaiters.size,0);assert.equal(synthesized.length,0);assert.equal(usage,0);
  } finally {internals.headClaims.clear();internals.capacityWaiters.clear();await stop();}
});
test('R10 output disappearing on first waiter advances B without polling and A resumes through reconnect',async()=>{
  await setup();const internals=handler as any,other='123462';
  for(let i=0;i<128;i++)internals.headClaims.add(`offline-claim-${i}`);
  seedChannel(channel,'offline-A');seedChannel(other,'online-B');await handler.processNext(channel);await handler.processNext(other);
  blockedStudioChannels.add(channel);internals.headClaims.delete('offline-claim-0');
  let attempts=0;const processNext=handler.processNext.bind(handler),spy=mock.method(handler,'processNext',async(id:string)=>{if(id===channel)attempts++;return processNext(id);});
  try {
    await executeCapacityWake(internals,20);await until(()=>internals.readHeads.get(other)?.phase==='emitted');
    assert.deepEqual(synthesized,['online-B']);assert.equal(attempts,1);assert.equal(internals.capacityWaiters.has(channel),false);
    await handler.handleSpeechEnded(other,'online-B');for(let i=0;i<5;i++)await new Promise<void>(done=>setImmediate(done));
    assert.equal(attempts,1,'an offline channel waits for existing output readiness, never a capacity poll');
    assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),['offline-A']);
    blockedStudioChannels.delete(channel);await handler.resumeIfIdle(channel);await until(()=>internals.readHeads.get(channel)?.phase==='emitted');
    assert.deepEqual(synthesized,['online-B','offline-A']);assert.equal(usage,2);assert.equal(internals.capacityWaiters.size,0);
  } finally {spy.mock.restore();blockedStudioChannels.clear();internals.headClaims.clear();internals.capacityWaiters.clear();await handler.control(other,'clear');await handler.cleanupChannel(other);await stop();}
});


test('R11 every accepted channel survives finite waiter overflow without another readiness event',async()=>{
  await setup();const internals=handler as any,admitted=barrier(),followersAdmitted=barrier(),releaseAdmission=barrier();
  const channels=Array.from({length:257},(_,i)=>String(700000+i));let reads=0;
  for(const id of channels)studioChannels.set(id,true);
  beforeProcessingRead=async()=>{reads++;if(reads===channels.length)admitted.resolve();if(reads===channels.length*2)followersAdmitted.resolve();await releaseAdmission.promise;};
  const settings={queue:{maxItems:3},voices:{en:'test',gender:'male'}} as any;
  const requests=channels.map(channelID=>handler.queueRequest({channelID,provider:'kokoro',mode:'speak',language:'en',voice:'test',text:`accepted ${channelID}`} as any,settings));
  await admitted.promise;
  const followers=channels.map(channelID=>handler.queueRequest({channelID,provider:'kokoro',mode:'speak',language:'en',voice:'test',text:`follower ${channelID}`} as any,settings));
  await followersAdmitted.promise;beforeProcessingRead=undefined;releaseAdmission.resolve();
  const responses=await Promise.all([...requests,...followers]);const accepted=responses.map(response=>{assert.equal(response.status,200);assert.equal(response.error,false);return response.data!.speechID;});
  const completionErrors:unknown[]=[];
  const complete=(id:string,speech:string)=>setImmediate(()=>{void handler.handleSpeechEnded(id,speech).catch(error=>completionErrors.push(error));});
  try {
    await until(()=>internals.readHeads.size+internals.headClaims.size===128&&internals.capacityWaiters.size===128);
    assert.ok(channels.some(id=>!internals.readHeads.has(id)&&!internals.headClaims.has(id)&&!internals.capacityWaiters.has(id)&&queues.get(`twitch:${id}:tts:queue`)?.length),'reproduction contains accepted work outside every local scheduling descriptor');
    await until(()=>channels.some(id=>internals.readHeads.get(id)?.phase==='emitted'));
    const first=channels.find(id=>internals.readHeads.get(id)?.phase==='emitted');assert.ok(first);
    // The only subsequent events are normal completions, never new enqueue,
    // readiness, manual processNext, deadline advance, or a synthetic recovery.
    onStudioPlayback=complete;complete(first,internals.readHeads.get(first).item.speechID);
    for(let i=0;i<4000&&synthesized.length<accepted.length;i++)await new Promise(resolve=>setTimeout(resolve,5));
    assert.equal(completionErrors.length,0);assert.equal(synthesized.length,accepted.length,'every accepted queue must retain an automatic path to execution');
    assert.equal(new Set(synthesized).size,accepted.length);assert.equal(usage,accepted.length);
    assert.deepEqual(new Set(synthesized),new Set(accepted));
    for(let i=0;i<channels.length;i++)assert.ok(synthesized.indexOf(accepted[i])<synthesized.indexOf(accepted[i+channels.length]),'each channel keeps its accepted FIFO order');
    assert.ok(internals.readHeads.size+internals.headClaims.size<=128);assert.ok(internals.capacityWaiters.size<=128);
  } finally {
    beforeProcessingRead=undefined;onStudioPlayback=undefined;releaseAdmission.resolve();studioChannels.clear();
    for(const id of channels)await handler.control(id,'clear').catch(()=>{});
    for(const id of channels)await handler.cleanupChannel(id);
    internals.capacityWaiters.clear();await stop();
  }
});

for(const source of ['studio-disabled','legacy-disabled','pet-off-on'] as const)test(`R11 registry recovery discovers accepted FIFO backlog without local ownership: ${source}`,async()=>{
  await setup();const internals=handler as any;
  config.settings.sources.readTts=false;await invalidateReadTts(owner);
  seedChannel(channel,`registry-${source}-A`,`registry-${source}-B`);
  // Redis is already accepted work: no enqueue, head, claim, waiter or readiness
  // notification is needed for the existing recovery tick to find it.
  if(source==='studio-disabled')studioChannels.set(channel,true);
  if(source==='legacy-disabled'){
    studioConnected=graceConnected=false;
    for(const socket of legacySockets.values())socket.data.ttsReady=true;
    legacyNamespaces.set(`/speech/${channel}`,{name:`/speech/${channel}`,sockets:legacySockets});
  }
  if(source==='pet-off-on'){
    studioConnected=graceConnected=false;peer.audioReady=true;
    config.settings.sources.readTts=true;await invalidateReadTts(owner);
  }
  try {
    assert.equal(internals.capacityWaiters.size,0);assert.equal(internals.readHeads.size,0);
    await handler.recoverQueuedTts();
    const emitted=()=>source==='pet-off-on'?internals.readHeads.get(channel)?.phase==='emitted':internals.dispatchedSpeechIds.has(channel);
    // Studio and legacy both keep the output slot until the elected player ends.
    await until(()=>usage===1&&emitted());
    assert.deepEqual(synthesized,[`registry-${source}-A`]);
    await handler.handleSpeechEnded(channel,`registry-${source}-A`);
    await until(()=>usage===2&&emitted());
    assert.deepEqual(synthesized,[`registry-${source}-A`,`registry-${source}-B`]);
    await handler.handleSpeechEnded(channel,`registry-${source}-B`);
    await handler.recoverQueuedTts();await new Promise<void>(done=>setImmediate(done));
    assert.equal(usage,2,'popped/generated payloads cannot be rediscovered or replayed');
  } finally {studioChannels.clear();legacyNamespaces.clear();await stop();}
});

test('R11 discovery bounds registry steps and queue probes, rotates duplicates/churn, and does not spin on empty/offline work',async()=>{
  await setup();const internals=handler as any;
  studioConnected=graceConnected=false;peer.audioReady=false;
  peers.clear();
  for(let i=0;i<100;i++){
    peers.set(`duplicate-${i}`,{...peer,id:`duplicate-${i}`,channelId:'empty-pet',socket:{connected:true}});
    studioChannels.set(`empty-studio-${i}`,i%2===0);
    legacyNamespaces.set(`/speech/empty-legacy-${i}`,{name:`/speech/empty-legacy-${i}`,sockets:legacySockets});
  }
  const visited=new Set<string>();let steps=0,probes=0;
  const makeCursor=internals.queueOutputCursor.bind(internals);
  const cursorSpy=mock.method(internals,'queueOutputCursor',(registry:number)=>{
    const cursor=makeCursor(registry);return cursor&&{next:()=>{steps++;return cursor.next();}};
  });
  const card=cache.zCard;
  const cardSpy=mock.method(cache,'zCard',async(key:string)=>{probes++;visited.add(key);return card(key);});
  try {
    for(let pass=0;pass<60;pass++){
      steps=probes=0;await handler.recoverQueuedTts();
      assert.ok(steps<=64,`registry steps ${steps}`);assert.ok(probes<=8,`queue probes ${probes}`);
      // New entries cannot extend an iterator's current sweep indefinitely.
      peers.set(`churn-${pass}`,{...peer,id:`churn-${pass}`,channelId:`churn-${pass}`,socket:{connected:true}});
      studioChannels.delete(`empty-studio-${pass}`);studioChannels.set(`new-studio-${pass}`,true);
      const before=probes;for(let i=0;i<2;i++)await new Promise<void>(done=>setImmediate(done));assert.equal(probes,before,'empty probes never schedule another pass');
    }
    assert.ok(visited.has('twitch:empty-pet:tts:queue'));
    assert.ok(visited.has('twitch:empty-studio-98:tts:queue'));
    assert.ok(visited.has('twitch:empty-legacy-99:tts:queue'));
    assert.ok(visited.has('twitch:new-studio-0:tts:queue'));
    assert.equal(synthesized.length,0);assert.equal(usage,0);
    assert.ok(internals.outputCursors.length<=3);assert.equal(internals.capacityWaiters.size,0);
  } finally {cursorSpy.mock.restore();cardSpy.mock.restore();studioChannels.clear();legacyNamespaces.clear();peers.clear();peers.set(peer.id,peer);internals.outputCursors=[];await stop();}
});

for(const action of ['clear','stream-end'] as const)test(`R11 recovery probe crossing ${action} cannot resurrect accepted work`,async()=>{
  await setup();const entered=barrier(),release=barrier();studioChannels.set(channel,true);seed(`recovery-${action}`);
  const card=cache.zCard;let once=true;
  const spy=mock.method(cache,'zCard',async(key:string)=>{const result=await card(key);if(once&&key===`twitch:${channel}:tts:queue`){once=false;entered.resolve();await release.promise;}return result;});
  const recovery=handler.recoverQueuedTts();await entered.promise;
  try {
    if(action==='clear')await handler.control(channel,'clear');else await clearActualStream();
    release.resolve();await recovery;await until(()=>!(handler as any).processingChannels.has(channel));
    assert.equal(synthesized.length,0);assert.equal(usage,0);assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`)??[],[]);
  } finally {release.resolve();await recovery;spy.mock.restore();studioChannels.clear();await stop();}
});

test('R11 offline accepted backlog and orphan payloads do not cause recursive recovery or replay',async()=>{
  await setup();studioChannels.set(channel,true);studioConnected=graceConnected=false;peer.audioReady=false;
  seed('offline-recovery');data.set(`twitch:${channel}:tts:queue:data:already-popped`,JSON.stringify({speechID:'already-popped'}));
  const card=cache.zCard;let probes=0;
  const spy=mock.method(cache,'zCard',async(key:string)=>{probes++;return card(key);});
  try {
    await handler.recoverQueuedTts();const before=probes;
    for(let i=0;i<5;i++)await new Promise<void>(done=>setImmediate(done));
    assert.equal(probes,before);assert.equal(synthesized.length,0);assert.deepEqual(queues.get(`twitch:${channel}:tts:queue`),['offline-recovery']);
    studioConnected=graceConnected=true;await handler.resumeIfIdle(channel);
    await until(()=>(handler as any).readHeads.get(channel)?.phase==='emitted');
    assert.deepEqual(synthesized,['offline-recovery']);assert.equal(usage,1);
    await handler.handleSpeechEnded(channel,'offline-recovery');await handler.recoverQueuedTts();
    assert.deepEqual(synthesized,['offline-recovery']);
  } finally {spy.mock.restore();studioChannels.clear();await stop();}
});
