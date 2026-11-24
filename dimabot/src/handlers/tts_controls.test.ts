import assert from 'node:assert/strict';
import { mock, test } from 'node:test';

const data = new Map<string, string>();
const queues = new Map<string, string[]>();
const events: { channel: string; event: string; payload: any }[] = [];
const finishedActivities: string[] = [];
const retiredSources = new Map<string, string>(), confirmedRetired: string[] = [];
let legacyReady = true;
let refreshes = 0;
let synthesize: (input: any) => Promise<any> = async () => ({ error: false, outputPath: '/tmp/tts-controls.wav', publicPath: '/audio/test' });
const synthesized: string[] = [];
const cache = {
  eval: async (_script: string, options: { keys: string[]; arguments: string[] }): Promise<unknown> => {
    const next = await cache.zPopMin(options.keys[0]);
    if (!next) return [];
    return [next.value, await cache.get(options.keys[2]) ?? '', await cache.get(options.keys[1]) ?? ''];
  },
  get: async (key: string) => data.get(key) ?? null,
  set: async (key: string, value: string) => { data.set(key, value); },
  del: async (key: string) => { data.delete(key); queues.delete(key); },
  zPopMin: async (key: string) => { const value = queues.get(key)?.shift(); return value ? { value } : null; },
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
  finishSpeechActivity: async (activity: { playbackId: string }) => { finishedActivities.push(activity.playbackId); }, extendSpeechActivity: async () => true,
  retireMatchingSpeechActivity: async (channel: string, speech: string, _generation: number, _deadline: number, proof: { source: string }) => { retiredSources.set(`${channel}:${speech}`, proof.source); return true; },
  confirmRetiredSpeechActivity: async (channel: string, proof: { source?: string }, speech: string) => {
    const key = `${channel}:${speech}`; if (!retiredSources.has(key) || retiredSources.get(key) !== proof.source) return false;
    retiredSources.delete(key); confirmedRetired.push(key); return true;
  },
} });
mock.module('../server/websocket.js', { namedExports: { getIO: () => ({ of: (channel: string) => ({
  sockets: new Map(legacyReady ? [['overlay', { id: 'overlay', connected: true, data: { ttsReady: true }, emit: (event: string, payload: any) => events.push({ channel, event, payload }), conn: { close: () => { refreshes++; } } }]] : []),
  emit: (event: string, payload: any) => events.push({ channel, event, payload })
}) }) } });
mock.module('../classes/twitch_streamers.class.js', { defaultExport: { getTwitchAccountById: async () => ({ plan_tier: 'free' }) } });
mock.module('../utils/billing.js', { namedExports: { isAiCreditsExhausted: async () => false, getAiCredits: async () => ({ status: 'available' }) } });
mock.module('../utils/tts_usage.js', { namedExports: { trackTtsUsage: async () => {} } });
mock.module('../utils/posthog_events.js', { namedExports: { trackAiOperation: () => {} } });
mock.module('../utils/tts/tts_playback_timeout.util.js', { namedExports: { getTtsPlaybackTimeoutMs: async () => 60000 } });
mock.module('../server/services/tts/speech_output.js', { namedExports: { PUBLIC_SPEECH_DIR: '/tmp/tts-controls', buildPublicPath: (channel: string, speech: string) => `/speech/audio/${channel}/${speech}`, ensureSpeechOutputDir: async () => '/tmp/tts-controls' } });
for (const provider of ['fish', 'kokoro']) mock.module(`../server/services/tts/${provider}_tts.service.js`, { namedExports: {
  [`${provider}TtsService`]: { synthesize: (input: any) => { synthesized.push(input.speechID); return synthesize(input); } },
} });
const { ttsQueueHandler: handler } = await import('./tts_queue.handler.js');
const { registerStudioBridge } = await import('../overlays/bridge.js');
const studio: string[] = [];
const widgetEvents: { channel: string; use: string; type: string; data: Record<string, unknown> }[] = [];
registerStudioBridge({ hasSource: () => false, media: async () => {}, trigger: async () => {}, controlTts: async (_channel, action) => { studio.push(action); },
  widgetEvent: (channel, use, type, data) => { widgetEvents.push({ channel, use, type, data: data as Record<string, unknown> }); return 1; } });

function seed(channel: string, ...ids: string[]) {
  queues.set(`twitch:${channel}:tts:queue`, ids);
  for (const speechID of ids) data.set(`twitch:${channel}:tts:queue:data:${speechID}`, JSON.stringify({ channelID: channel, speechID, provider: 'kokoro', mode: 'speak', language: 'en', voice: 'test', text: speechID }));
}
async function until(condition: () => boolean) {
  for (let i = 0; i < 200; i++) { if (condition()) return; await new Promise(resolve => setTimeout(resolve, 5)); }
  assert.fail('condition timed out');
}
const withoutOutputs = <T extends { outputs?: unknown }>({ outputs: _outputs, ...status }: T) => status;
const dispatched = (id: string) => events.some(e => e.event === 'speech' && e.payload.speechID === id);

test('skip advances exactly once and late completions cannot finish the next item', async () => {
  seed('skip', 'skip-a', 'skip-b');
  await handler.processNext('skip');
  await handler.control('skip', 'skip');
  await until(() => dispatched('skip-b'));
  assert.ok(events.some(e => e.channel === '/speech/skip' && e.event === 'speech-reset'));
  await handler.handleSpeechEnded('skip', 'skip-a');
  assert.equal(data.get('twitch:skip:tts:processing'), 'skip-b');
  await handler.handleSpeechEnded('skip', 'skip-b');
});

test('clear stops active playback and removes waiting payloads, without affecting another channel', async () => {
  seed('clear', 'clear-a', 'clear-b', 'clear-c'); seed('other', 'other-a');
  await handler.processNext('clear');
  await handler.control('clear', 'clear');
  assert.deepEqual(queues.get('twitch:clear:tts:queue'), []);
  assert.ok(!data.has('twitch:clear:tts:queue:data:clear-b'));
  assert.ok(!data.has('twitch:clear:tts:queue:data:clear-c'));
  assert.deepEqual(queues.get('twitch:other:tts:queue'), ['other-a']);
  assert.ok(!dispatched('clear-b'));
  assert.ok(events.some(e => e.channel === '/speech/clear' && e.event === 'speech-reset'));
});

for (const action of ['skip', 'clear', 'refresh'] as const) test(`${action} during synthesis discards its result and retains a single producer`, async () => {
  let resolve!: (value: any) => void;
  const original = synthesize;
  synthesize = input => input.speechID === `${action}-slow` ? new Promise(done => { resolve = done; }) : original(input);
  seed(`synth-${action}`, `${action}-slow`, `${action}-waiting`);
  const processing = handler.processNext(`synth-${action}`);
  await until(() => !!resolve);
  await handler.control(`synth-${action}`, action);
  assert.ok(!synthesized.includes(`${action}-waiting`));
  resolve(await original({}));
  await processing;
  await until(() => action === 'clear' || dispatched(`${action}-waiting`));
  assert.ok(!dispatched(`${action}-slow`));
  assert.equal(synthesized.filter(id => id === `${action}-waiting`).length, action === 'clear' ? 0 : 1);
  if (action !== 'clear') await handler.handleSpeechEnded(`synth-${action}`, `${action}-waiting`);
  synthesize = original;
});

test('refresh resets speech sources and forwards Studio recovery; empty controls are safe', async () => {
  for (const action of ['skip', 'clear', 'refresh'] as const) await handler.control('empty', action);
  assert.ok(refreshes > 0);
  assert.deepEqual(studio.slice(-3), ['skip', 'clear', 'refresh']);
});

test('control during the Studio handoff never delivers stale audio after the reset', async () => {
  let release!: () => void;
  registerStudioBridge({ hasSource: () => false, trigger: async () => {},
    media: async () => {}, readTts: () => new Promise<void>(done => { release = done; }),
    controlTts: async () => {} });
  seed('handoff', 'handoff-a');
  const processing = handler.processNext('handoff');
  await until(() => !!release);
  const control = handler.control('handoff', 'clear');
  release();
  await Promise.all([processing, control]);
  assert.ok(!dispatched('handoff-a'));
  assert.ok(events.some(e => e.channel === '/speech/handoff' && e.event === 'speech-reset'));
  assert.ok(!data.has('twitch:handoff:tts:processing'));
});

test('read-only status distinguishes preparing from playing, counts waiting speech and never advances the queue', async () => {
  registerStudioBridge({ hasSource: () => false, media: async () => {}, trigger: async () => {},
    ttsStatus: async () => ({ connected: true, playing: false, queueLength: 2 }) });
  seed('status', 'status-a', 'status-b');
  const before = synthesized.length;
  const status = await handler.getStatus('status');
  const { outputs, ...summary } = status;
  assert.deepEqual(summary, { connected: true, playing: false, preparing: false, queueLength: 4 });
  // One speech page that predates state reports: counted, playable as far as we know, mode "one page".
  assert.deepEqual(outputs, { total: 1, playable: 1, hidden: 0, blocked: 0, failing: 0, unknown: 1, mode: 'one' });
  assert.equal(synthesized.length, before);
  assert.deepEqual(queues.get('twitch:status:tts:queue'), ['status-a', 'status-b']);
  let release!: (value: any) => void;
  const original = synthesize;
  synthesize = () => new Promise(done => { release = done; });
  const processing = handler.processNext('status');
  await until(() => !!release);
  assert.deepEqual(withoutOutputs(await handler.getStatus('status')), { connected: true, playing: false, preparing: true, queueLength: 3 });
  synthesize = original;
  release(await original({}));
  await processing;
  assert.deepEqual(withoutOutputs(await handler.getStatus('status')), { connected: true, playing: true, preparing: false, queueLength: 3 });
  await handler.control('status', 'clear');
});

test('queue controls keep audible speech gated until a matching player stop is known', async () => {
  seed('pending-stop', 'pending-stop-a');
  await handler.processNext('pending-stop');
  assert.ok(dispatched('pending-stop-a'));
  await handler.control('pending-stop', 'skip');
  assert.equal(finishedActivities.includes('pending-stop-a'), false, 'skip only requests remote stop');
  seed('confirmed-stop', 'confirmed-stop-a');
  await handler.processNext('confirmed-stop');
  await handler.handleOverlayEnded('confirmed-stop', 'confirmed-stop-a', 'ended', 'legacy:overlay', true);
  assert.equal(finishedActivities.includes('confirmed-stop-a'), true, 'elected player end releases its gate');
});

test('Studio skip before first playback report retains the exact owner for late confirmation', async () => {
  legacyReady = false;
  registerStudioBridge({ hasSource: () => true, hasLiveSource: () => true, media: async () => {}, trigger: async () => {},
    readTts: async (_channel, input) => {
      if (input.beforeEmit?.() === false) return 'cancelled';
      input.onOwner?.('studio:elected-socket'); return 'emitted';
    }, controlTts: async () => {}, endReadTts: async () => {} });
  try {
    seed('studio-proof', 'studio-proof-a');
    await handler.processNext('studio-proof');
    assert.equal((handler as any).readTtsOwners.get('studio-proof')?.source, 'studio:elected-socket');
    await handler.handleOverlayEnded('studio-proof', 'studio-proof-a', 'ended', 'studio:other-socket', true);
    assert.equal(data.get('twitch:studio-proof:tts:processing'), 'studio-proof-a', 'a non-owner cannot finish live audio');
    await handler.control('studio-proof', 'skip');
    const key = 'studio-proof:studio-proof-a';
    assert.equal(retiredSources.get(key), 'studio:elected-socket');
    await handler.handleOverlayEnded('studio-proof', 'studio-proof-a', 'ended', 'studio:other-socket', true);
    assert.equal(confirmedRetired.includes(key), false, 'a non-owner cannot release the retired gate');
    await handler.handleOverlayEnded('studio-proof', 'studio-proof-a', 'ended', 'studio:elected-socket', true);
    assert.equal(confirmedRetired.includes(key), true, 'the original owner can release the retired gate');
  } finally { legacyReady = true; await handler.cleanupChannel('studio-proof'); }
});

test('custom widget tts events: one start when audio goes out, one end (with a public reason), only for played messages', async () => {
  // Earlier tests replace the bridge; this one captures widget events (legacy speech output, like the first tests).
  registerStudioBridge({ hasSource: () => false, media: async () => {}, trigger: async () => {}, controlTts: async () => {},
    widgetEvent: (channel, use, type, data) => { widgetEvents.push({ channel, use, type, data: data as Record<string, unknown> }); return 1; } });
  seed('widgets', 'w-a', 'w-b', 'w-c');
  data.set('twitch:widgets:tts:queue:data:w-a', JSON.stringify({ channelID: 'widgets', speechID: 'w-a', provider: 'kokoro', mode: 'speak', language: 'en', voice: 'test', text: 'Ada says: hello',
    requestedBy: { userID: '42', userLogin: 'ada', userName: 'Ada', userLevel: 7 }, meta: { originalText: 'RAW hello' } }));
  await handler.processNext('widgets');
  await until(() => dispatched('w-a'));
  await handler.handleSpeechEnded('widgets', 'w-a');
  await handler.handleSpeechEnded('widgets', 'w-a'); // a late duplicate report
  await until(() => dispatched('w-b'));
  await handler.control('widgets', 'skip');
  await until(() => dispatched('w-c'));
  await handler.control('widgets', 'clear');
  // A timeout, and a played message removed some other way (direct cleanup), still end exactly once.
  seed('widgets', 'w-d', 'w-e');
  await handler.processNext('widgets');
  await until(() => dispatched('w-d'));
  await handler.handleSpeechEnded('widgets', 'w-d', 'timeout');
  await until(() => dispatched('w-e'));
  await handler.cleanupSpeech('widgets', 'w-e');
  const seen = widgetEvents.filter(event => event.channel === 'widgets').map(event => [event.use, event.type, event.data.id, event.data.phase, event.data.reason]);
  assert.deepEqual(seen, [['tts', 'tts', 'w-a', 'start', null], ['tts', 'tts', 'w-a', 'end', 'ended'], ['tts', 'tts', 'w-b', 'start', null], ['tts', 'tts', 'w-b', 'end', 'skipped'],
    ['tts', 'tts', 'w-c', 'start', null], ['tts', 'tts', 'w-c', 'end', 'cleared'], ['tts', 'tts', 'w-d', 'start', null], ['tts', 'tts', 'w-d', 'end', 'interrupted'],
    ['tts', 'tts', 'w-e', 'start', null], ['tts', 'tts', 'w-e', 'end', 'interrupted']]);
  assert.equal((handler as unknown as { widgetTts: Map<string, unknown> }).widgetTts.size, 0, 'nothing left waiting for an end');
  const first = widgetEvents.find(event => event.data.id === 'w-a')!.data;
  assert.deepEqual([first.text, first.user, first.test], ['Ada says: hello', { id: '42', login: 'ada', name: 'Ada' }, false], 'filtered text and requester; never the original text or user level');
});
