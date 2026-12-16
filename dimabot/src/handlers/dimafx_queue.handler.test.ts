/**
 * DimaFX queue controls and recovery: a skip stops a play wherever it is (speech being made, the last check before
 * delivery, redelivery, another API process), viewer text waits a bounded time for a player that shows the viewer's
 * name, and slots left by finished plays never fill the queue. Playback jobs and the admission gate live in memory
 * with the few Mongo filter/update forms the handler uses.
 */
import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32); // imported services read it at load; nothing is encrypted here

type Doc = Record<string, unknown> & { _id: string };

function valueMatches(value: unknown, condition: unknown): boolean {
  if (condition && typeof condition === 'object' && !(condition instanceof Date) && !Array.isArray(condition)) {
    return Object.entries(condition).every(([operator, operand]) => {
      if (operator === '$in') return (operand as unknown[]).includes(value);
      if (operator === '$nin') return !(operand as unknown[]).includes(value);
      if (operator === '$ne') return value !== operand;
      if (operator === '$lte') return value instanceof Date && operand instanceof Date && value.getTime() <= operand.getTime();
      if (operator === '$exists') return (value !== undefined) === operand;
      throw new Error(`fixture: unsupported operator ${operator}`);
    });
  }
  if (condition === null) return value === null || value === undefined;
  return value === condition;
}
function matches(doc: Doc, filter: Record<string, unknown>): boolean {
  return Object.entries(filter).every(([key, condition]) => {
    if (key === '$or') return (condition as Record<string, unknown>[]).some(part => matches(doc, part));
    const slots = (doc.slots as { triggerID: string }[] | undefined) || [];
    if (key === 'slots.triggerID') {
      if (condition && typeof condition === 'object') return !slots.some(slot => slot.triggerID === (condition as { $ne: string }).$ne);
      return slots.some(slot => slot.triggerID === condition);
    }
    const index = /^slots\.(\d+)$/.exec(key);
    if (index) return valueMatches(slots[Number(index[1])], condition);
    return valueMatches(doc[key], condition);
  });
}
let clock = 0;
function apply(doc: Doc, update: Record<string, Record<string, unknown>>, inserting: boolean): void {
  if (inserting) Object.assign(doc, update.$setOnInsert || {}, { createdAt: new Date(++clock) });
  Object.assign(doc, update.$set || {});
  for (const [key, value] of Object.entries(update.$push || {})) {
    const list = (doc[key] as unknown[] | undefined) || [];
    const each = value && typeof value === 'object' && '$each' in value ? (value as { $each: unknown[] }).$each : [value];
    doc[key] = [...list, ...structuredClone(each)];
  }
  for (const [key, value] of Object.entries(update.$pull || {})) {
    doc[key] = ((doc[key] as { triggerID: string }[] | undefined) || []).filter(entry => entry.triggerID !== (value as { triggerID: string }).triggerID);
  }
}
function collection() {
  const docs = new Map<string, Doc>();
  const sorted = () => [...docs.values()].sort((a, b) => (a.createdAt as Date).getTime() - (b.createdAt as Date).getTime() || a._id.localeCompare(b._id));
  interface Query { sort(): Query; lean(): Promise<Doc[] | Doc | null>; exec(): Promise<Doc[] | Doc | null> }
  const query = (pick: () => Doc[] | Doc | null): Query => {
    const result: Query = { sort: () => result, lean: async () => structuredClone(pick()), exec: async () => structuredClone(pick()) };
    return result;
  };
  return {
    docs,
    findOne: (filter: Record<string, unknown>) => query(() => sorted().find(doc => matches(doc, filter)) || null),
    findById: (id: string) => query(() => docs.get(id) || null),
    find: (filter: Record<string, unknown>) => query(() => sorted().filter(doc => matches(doc, filter))),
    countDocuments: (filter: Record<string, unknown>) => ({ exec: async () => sorted().filter(doc => matches(doc, filter)).length }),
    findOneAndUpdate: (filter: Record<string, unknown>, update: Record<string, Record<string, unknown>>) => query(() => {
      const doc = sorted().find(candidate => matches(candidate, filter));
      if (doc) apply(doc, update, false);
      return doc || null;
    }),
    updateOne: async (filter: Record<string, unknown>, update: Record<string, Record<string, unknown>>, options?: { upsert?: boolean }) => {
      const doc = sorted().find(candidate => matches(candidate, filter));
      if (doc) { apply(doc, update, false); return { matchedCount: 1, modifiedCount: 1 }; }
      if (!options?.upsert || typeof filter._id !== 'string') return { matchedCount: 0, modifiedCount: 0 };
      const inserted: Doc = { _id: filter._id };
      apply(inserted, update, true); docs.set(inserted._id, inserted);
      return { matchedCount: 0, modifiedCount: 0, upsertedCount: 1 };
    },
  };
}
const jobs = collection();
const gates = collection();
mock.module('../schemas/dimafx_playback.schema.js', { namedExports: {
  DimafxPlaybackSchema: jobs, DimafxQueueGateSchema: gates, DimafxFreePaceSchema: {}, DimafxModerationCacheSchema: {}, DimafxRequestLimitSchema: {},
} });

const madeGood: string[] = [];
mock.module('../server/services/dimafx-fulfillment.service.js', { namedExports: {
  makeGoodDimafx: async (channelID: string, userID: string, amount: number, receipt: string) => { madeGood.push(`${channelID}:${userID}:${amount}:${receipt}`); return { credits: amount }; },
} });
mock.module('../functions/users/get_user_by_id.users.js', { namedExports: { getTwitchUserById: async () => null } });
mock.module('../utils/tts/tts_playback_timeout.util.js', { namedExports: { getAudioFileDurationMs: async () => 50 } });

// Speech requests the test answers by hand; they ignore their abort signal, like a server that answers anyway.
const speech: { signal?: AbortSignal; release: () => void }[] = [];
mock.module('../server/services/tts/kokoro_tts.service.js', { namedExports: { kokoroTtsService: {
  synthesize: (request: { signal?: AbortSignal }) => new Promise(resolve => {
    speech.push({ signal: request.signal, release: () => resolve({ error: false, message: 'ok', outputPath: '/tmp/dimafx-fixture-nonexistent.mp3', publicPath: 'https://fixture.invalid/speech/a.mp3', mimeType: 'audio/mpeg' }) });
  }),
} } });

type Emitted = { triggerID: string; reason?: string };
interface FakeSocket { id: string; connected: boolean; data: { dimafxReady: boolean; dimafxCaptions: boolean }; emit(event: string, body: Emitted): void }
const players = new Map<string, FakeSocket[]>();
const emitted: { channelID: string; socket: string; event: string; body: Emitted }[] = [];
const player = (channelID: string, id: string, captions: boolean) => {
  const socket: FakeSocket = { id, connected: true, data: { dimafxReady: true, dimafxCaptions: captions },
    emit: (event, body) => { emitted.push({ channelID, socket: id, event, body }); } };
  players.set(channelID, [...(players.get(channelID) || []), socket]);
  return socket;
};
mock.module('../server/websocket.js', { namedExports: { getIO: () => ({ of: (namespace: string) => ({
  sockets: new Map((players.get(namespace.split('/').at(-1)!) || []).map(socket => [socket.id, socket] as const)),
}) }) } });

const { DimafxQueueHandler, CAPTION_PLAYER_WAIT_MS, CAPTION_PLAYER_FAILURE } = await import('./dimafx_queue.handler.js');
const { setActivityLogSinkForTests } = await import('../utils/activity_log.js');
setActivityLogSinkForTests(async () => {});
mock.method(console, 'log', () => {});
mock.method(console, 'warn', () => {});

const flush = async () => { for (let i = 0; i < 8; i += 1) await new Promise(resolve => setImmediate(resolve)); };
const plays = (channelID: string, triggerID: string) => emitted.filter(event => event.channelID === channelID && event.event === 'dimafx-play' && event.body.triggerID === triggerID);
const payload = (channelID: string, triggerID: string, extra: Record<string, unknown> = {}) => ({ triggerID, channelID, itemID: 'item', name: 'Fixture', category: 'video',
  mediaUrl: 'https://fixture.invalid/clip.mp4', mediaType: 'video/mp4', volume: 100, durationMs: 1_000, source: 'bits_purchase', enqueuedAt: 0, ...extra });
const job = (channelID: string, triggerID: string, state: string, extra: Record<string, unknown> = {}) => {
  jobs.docs.set(triggerID, { _id: triggerID, channelID, state, leaseOwner: '', leaseUntil: new Date(0), createdAt: new Date(++clock), payload: payload(channelID, triggerID, extra) });
};
const speechItem = { category: 'tts', mediaUrl: undefined, mediaType: 'audio/mpeg', durationMs: 0, ttsMode: 'fixed', tts: { text: 'Streamer words', voice: 'af_heart', language: 'en' } };
const viewerItem = { category: 'tts', mediaUrl: undefined, mediaType: 'audio/mpeg', durationMs: 0, ttsMode: 'custom',
  tts: { text: 'hello chat', voice: 'af_heart', language: 'en' }, viewer: { userID: 'viewer', name: 'Viewer', text: 'hello chat' }, refundOnFailure: { userID: 'viewer', priceBits: 5 } };
type Handler = InstanceType<typeof DimafxQueueHandler>;
const busy = (handler: Handler) => (handler as unknown as { processingChannels: Set<string> }).processingChannels;

test('a full gate first frees the slots of finished plays and recovers reserved ones; live slots still fill it', async () => {
  const handler = new DimafxQueueHandler();
  mock.method(handler, 'processNext', async () => {});
  player('full', 'obs', true);
  const slots = Array.from({ length: 24 }, (_, i) => payload('full', `done-${i}`));
  for (const slot of slots) job('full', slot.triggerID, 'completed');
  // Reserved before a crash, job never inserted: recovered as a queued job, never dropped.
  const orphan = payload('full', 'orphan');
  gates.docs.set('full', { _id: 'full', slots: [...slots, orphan], createdAt: new Date(++clock) });
  const item = { _id: 'item', name: 'Fixture', category: 'video', mediaType: 'video', volume: 100, durationMs: 1_000 } as never;
  const asset = { _id: '0123456789abcdef01234567', mimeType: 'video/mp4' } as never;
  const admitted = await handler.enqueue({ channelID: 'full', triggerID: 'new-play', item, asset, source: 'test' });
  assert.equal(admitted.ok, true, JSON.stringify(admitted));
  assert.deepEqual((gates.docs.get('full')!.slots as { triggerID: string }[]).map(slot => slot.triggerID), ['orphan', 'new-play']);
  assert.equal(jobs.docs.get('orphan')?.state, 'queued');

  const live = Array.from({ length: 25 }, (_, i) => payload('busy', `live-${i}`));
  for (const slot of live) job('busy', slot.triggerID, 'queued');
  gates.docs.set('busy', { _id: 'busy', slots: live, createdAt: new Date(++clock) });
  player('busy', 'obs', true);
  const rejected = await handler.enqueue({ channelID: 'busy', triggerID: 'one-too-many', item, asset, source: 'test' });
  assert.deepEqual(rejected, { ok: false, status: 429, message: 'DimaFX queue is full for this channel' });
  assert.equal((gates.docs.get('busy')!.slots as unknown[]).length, 25);
  assert.equal(jobs.docs.has('one-too-many'), false);
});

test('a skip while the speech is made aborts the request; its late result never plays and the queue moves on', async () => {
  const handler = new DimafxQueueHandler();
  player('speech', 'obs', true);
  job('speech', 'spoken', 'queued', speechItem);
  job('speech', 'behind', 'queued');
  const running = handler.processNext('speech');
  await flush();
  assert.equal(speech.length, 1, 'synthesis started');
  assert.equal(await handler.skip('speech'), 'spoken');
  assert.equal(speech[0].signal?.aborted, true, 'the speech request is stopped');
  await flush();
  assert.equal(plays('speech', 'behind').length, 1, 'the next play starts without waiting for the speech');
  speech[0].release();
  await flush();
  assert.equal(plays('speech', 'spoken').length, 0);
  await handler.handleTriggerEnded('speech', 'behind');
  await running;
  assert.equal(jobs.docs.get('spoken')?.state, 'removed_by_broadcaster');
  assert.equal(jobs.docs.get('behind')?.state, 'completed');
  assert.deepEqual(madeGood.filter(entry => entry.startsWith('speech:')), [], 'broadcaster removals are not made good');
});

test('a skip that lands after the last state check still stops the delivery', async () => {
  const handler = new DimafxQueueHandler();
  player('race', 'obs', true);
  job('race', 'raced', 'queued');
  // The dispatch reads "playing", then the broadcaster skips before it delivers.
  const read = handler.outcome.bind(handler);
  let armed = true;
  handler.outcome = async (channelID: string, triggerID: string) => {
    const found = await read(channelID, triggerID);
    if (armed && found?.state === 'playing') { armed = false; await handler.skip(channelID, triggerID); }
    return found;
  };
  await handler.processNext('race');
  assert.equal(plays('race', 'raced').length, 0, 'never delivered');
  assert.equal(jobs.docs.get('raced')?.state, 'removed_by_broadcaster');
  assert.equal(busy(handler).size, 0);
});

test('a skip during playback ends redelivery, also when another API process removed the play', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
  const handler = new DimafxQueueHandler();
  player('redeliver', 'obs', true);
  // Long plays: their 33 s deadline stays far beyond the 5 s redelivery ticks below.
  for (const id of ['first', 'second', 'third']) job('redeliver', id, 'queued', { durationMs: 30_000 });
  const running = handler.processNext('redeliver');
  await flush();
  t.mock.timers.tick(5_000); await flush();
  assert.equal(plays('redeliver', 'first').length, 2, 'delivered, then redelivered once');
  assert.equal(await handler.skip('redeliver'), 'first');
  assert.ok(emitted.some(event => event.channelID === 'redeliver' && event.event === 'dimafx-stop' && event.body.triggerID === 'first' && event.body.reason === 'removed_by_broadcaster'));
  await flush();
  t.mock.timers.tick(15_000); await flush();
  assert.equal(plays('redeliver', 'first').length, 2, 'no redelivery after the skip');
  assert.ok(plays('redeliver', 'second').length >= 1);

  // Removed through another process: this one's stop signal never fired, its redelivery check notices.
  jobs.docs.get('second')!.state = 'removed_by_broadcaster';
  const before = plays('redeliver', 'second').length;
  t.mock.timers.tick(5_000); await flush();
  assert.equal(plays('redeliver', 'second').length, before, 'not redelivered once removed');
  assert.ok(emitted.some(event => event.channelID === 'redeliver' && event.event === 'dimafx-stop' && event.body.triggerID === 'second' && event.body.reason === 'removed_by_broadcaster'));
  assert.equal(plays('redeliver', 'third').length, 1, 'the queue moved on');
  await handler.handleTriggerEnded('redeliver', 'third');
  await running;
  assert.deepEqual(['first', 'second', 'third'].map(id => jobs.docs.get(id)?.state), ['removed_by_broadcaster', 'removed_by_broadcaster', 'completed']);
});

test('viewer text waits a bounded time for a player that shows names, then is made good and the queue goes on', async (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout', 'setInterval'], now: 1_000_000 });
  const handler = new DimafxQueueHandler();
  player('captions', 'old-page', false);
  assert.equal(handler.playerUpdateNeeded('captions'), true, 'the dashboard can tell the streamer to refresh the source');
  job('captions', 'viewer-text', 'queued', viewerItem);
  job('captions', 'media-after', 'queued');
  // Each ready player polls every 2 s.
  const poll = async () => { t.mock.timers.tick(2_000); await handler.processNext('captions'); };
  await handler.processNext('captions');
  for (let waited = 2_000; waited < CAPTION_PLAYER_WAIT_MS; waited += 2_000) await poll();
  assert.equal(jobs.docs.get('viewer-text')?.state, 'queued', 'still waiting for an updated player');
  assert.equal(emitted.filter(event => event.channelID === 'captions').length, 0, 'nothing reaches the old page meanwhile');
  t.mock.timers.tick(2_000);
  const running = handler.processNext('captions');
  await flush();
  assert.equal(jobs.docs.get('viewer-text')?.state, 'refunded');
  assert.equal(jobs.docs.get('viewer-text')?.failure, CAPTION_PLAYER_FAILURE);
  assert.deepEqual(madeGood.filter(entry => entry.startsWith('captions:')), ['captions:viewer:5:refund:viewer-text']);
  assert.equal(plays('captions', 'viewer-text').length, 0, 'viewer text never played without the name');
  assert.equal(plays('captions', 'media-after').length, 1, 'the play behind it is no longer stuck');
  await handler.handleTriggerEnded('captions', 'media-after');
  await running;
});

test('the caption wait ends as soon as an updated player connects, and starts again after no player was there', async (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout', 'setInterval'], now: 2_000_000 });
  const handler = new DimafxQueueHandler();
  player('refresh', 'old-page', false);
  job('refresh', 'viewer-text', 'queued', viewerItem);
  const poll = async (times: number) => { for (let i = 0; i < times; i += 1) { t.mock.timers.tick(2_000); await handler.processNext('refresh'); } };
  await handler.processNext('refresh');
  await poll(10);
  // No player at all for a minute (OBS closed): the wait counts only while a player polls.
  players.set('refresh', []);
  t.mock.timers.tick(60_000); await handler.processNext('refresh');
  player('refresh', 'old-page-again', false);
  await handler.processNext('refresh');
  await poll(6);
  assert.equal(jobs.docs.get('viewer-text')?.state, 'queued', '20 s before the gap + 12 s after it: the wait started again');
  // The streamer refreshed the browser source: the new page shows names and gets the play, the old one never does.
  player('refresh', 'new-page', true);
  assert.equal(handler.playerUpdateNeeded('refresh'), false);
  const pendingVoice = speech.length;
  const running = handler.processNext('refresh');
  await flush();
  assert.equal(speech.length, pendingVoice + 1);
  speech[pendingVoice].release();
  await flush();
  assert.deepEqual(plays('refresh', 'viewer-text').map(event => event.socket), ['new-page']);
  await handler.handleTriggerEnded('refresh', 'viewer-text');
  await running;
  assert.equal(jobs.docs.get('viewer-text')?.state, 'completed');
  assert.deepEqual(madeGood.filter(entry => entry.startsWith('refresh:')), []);
});
