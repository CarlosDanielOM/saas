/**
 * DimaFX AI Voices (Fish) in the queue: the streamer's item voice decides the provider; an AI Voice is checked for
 * credits before it is queued and again before it speaks, never falls back to another voice, and is charged once per
 * play. Providers, billing and storage are stand-ins; nothing reaches a real service.
 */
import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32); // imported services read it at load; nothing is encrypted here

const FISH_ID = 'f'.repeat(32);
type Synthesis = { error: boolean; message: string; outputPath?: string; publicPath?: string; mimeType?: string; providerCost?: { backend: string; bytes: number; generationId?: string } };
let fishResult: Synthesis = { error: false, message: 'ok' };
const kokoroCalls: { voice: string; provider: string }[] = [];
const fishCalls: { voice: string; provider: string; text: string }[] = [];
mock.module('../server/services/tts/kokoro_tts.service.js', { namedExports: {
  kokoroTtsService: { synthesize: async (request: { voice: string; provider: string }) => { kokoroCalls.push(request); return { error: false, message: 'ok', outputPath: '/tmp/dimafx-voices-test/k.mp3', publicPath: '/k.mp3' }; } },
} });
const fishModule = await import('../server/services/tts/fish_tts.service.js');
mock.module('../server/services/tts/fish_tts.service.js', { namedExports: {
  ...fishModule,
  fishTtsService: { synthesize: async (request: { voice: string; provider: string; text: string }) => { fishCalls.push(request); return fishResult; } },
} });

type Billing = { ok: true; streamer: { polar_sh_customer_id: string } } | { ok: false; reason: 'no_billing_account' | 'no_credits' | 'credit_check_failed' };
let billingResults: Billing[] = [];
let billingChecks = 0;
const charges: Record<string, unknown>[] = [];
let chargeError: Error | null = null;
const voicesModule = await import('../server/services/dimafx-voices.service.js');
mock.module('../server/services/dimafx-voices.service.js', { namedExports: {
  ...voicesModule,
  checkDimafxFishBilling: async () => { billingChecks++; return billingResults.shift() ?? { ok: true, streamer: { polar_sh_customer_id: 'cust_1' } }; },
  chargeDimafxFishSpeech: async (input: Record<string, unknown>) => { charges.push(input); if (chargeError) throw chargeError; return { characters: 1, creditsConsumed: 2, polarshCost: 0, costUsd: 0 }; },
  prepareDimafxFishText: async (_channel: string, _name: string, text: string) => text.replace(/\[[^\]]*\]/g, '').trim(),
} });
const settingsModule = await import('../schemas/channel_tts_settings.schema.js');
mock.module('../schemas/channel_tts_settings.schema.js', { namedExports: {
  ...settingsModule, getChannelTtsSettings: async () => ({ voices: { en: 'af_heart', es: 'ef_dora' } }),
} });
// Admission storage: an empty gate; the handler's own storage helpers are stubbed per test below.
mock.module('../schemas/dimafx_playback.schema.js', { namedExports: {
  DimafxPlaybackSchema: { findOne: () => ({ lean: async () => null }), countDocuments: () => ({ exec: async () => 0 }), updateOne: async () => ({ matchedCount: 0, modifiedCount: 0 }) },
  DimafxQueueGateSchema: { findById: () => ({ lean: async () => ({ _id: '42', slots: [] }) }), updateOne: async () => ({ matchedCount: 0, modifiedCount: 0 }) },
} });

const { DimafxQueueHandler } = await import('./dimafx_queue.handler.js');
const { setActivityLogSinkForTests, pendingActivityRowsForTests } = await import('../utils/activity_log.js');
setActivityLogSinkForTests(async () => {});

type Payload = Record<string, unknown> & { tts?: { text: string; voice: string; language: string; provider?: string } };
function makeHandler() {
  const handler = new DimafxQueueHandler() as unknown as {
    dispatch(channel: string, item: Record<string, unknown>, stop?: AbortSignal): Promise<void>;
    enqueue: InstanceType<typeof DimafxQueueHandler>['enqueue'];
    isOverlayConnected(channel: string): Promise<boolean>;
    readySockets(channel: string, captions?: boolean): unknown[];
    existing(channel: string, trigger: string): Promise<unknown>;
    admit(channel: string, payload: Payload): Promise<{ modifiedCount: number }>;
    persistReservation(channel: string, payload: Payload): Promise<void>;
    processNext(channel: string): Promise<void>;
    scheduleTtsFileCleanup(channel: string, trigger: string): void;
    queued: Payload[];
  };
  handler.queued = [];
  handler.existing = async () => null;
  handler.readySockets = () => [{ connected: true }];
  handler.admit = async (_channel, payload) => { handler.queued.push(payload); return { modifiedCount: 1 }; };
  handler.persistReservation = async () => {};
  handler.processNext = async () => {};
  handler.scheduleTtsFileCleanup = () => {};
  return handler;
}
const item = (tts: Record<string, unknown>) => ({ _id: 'item-1', channelName: 'chan', name: 'Hello', category: 'tts', volume: 100, durationMs: 0,
  tts: { mode: 'fixed', text: 'Hello there [laugh]', voice: '', language: 'en', ...tts } }) as never;
const job = (extra: Record<string, unknown> = {}) => ({ triggerID: 'bits-1', channelID: '42', itemID: 'item-1', name: 'Hello', category: 'tts', volume: 100,
  durationMs: 0, source: 'bits_purchase', ttsMode: 'fixed', enqueuedAt: 0, tts: { text: 'Hello there', voice: FISH_ID, language: 'en', provider: 'fish' },
  refundOnFailure: { userID: '77', priceBits: 100 }, ...extra });

test('enqueue: the item voice picks the provider; viewers cannot change it', async () => {
  billingResults = [];
  const handler = makeHandler();
  const standard = await handler.enqueue({ channelID: '42', triggerID: 't-standard', item: item({ voice: 'female' }), asset: null, source: 'test' });
  assert.equal(standard.ok, true);
  assert.deepEqual(handler.queued.at(-1)!.tts, { text: 'Hello there [laugh]', voice: 'af_heart', language: 'en' });
  assert.equal(billingChecks, 0, 'Standard voices never touch credits');

  const fish = await handler.enqueue({ channelID: '42', triggerID: 't-fish', item: item({ voice: `fish:${FISH_ID}` }), asset: null, source: 'test' });
  assert.equal(fish.ok, true);
  // Tags the channel does not allow are gone before the AI Voice (and the player caption) sees the text.
  assert.deepEqual(handler.queued.at(-1)!.tts, { text: 'Hello there', voice: FISH_ID, language: 'en', provider: 'fish' });
  assert.equal(billingChecks, 1);

  const broken = await handler.enqueue({ channelID: '42', triggerID: 't-broken', item: item({ voice: 'fish:not-an-id' }), asset: null, source: 'test' });
  assert.deepEqual(broken, { ok: false, status: 400, message: 'This item has an invalid voice' });

  const onlyTags = await handler.enqueue({ channelID: '42', triggerID: 't-tags', item: item({ voice: `fish:${FISH_ID}`, text: '[laugh]' }), asset: null, source: 'test' });
  assert.deepEqual(onlyTags, { ok: false, status: 400, message: 'TTS text is required for this item' });
});

test('enqueue: an AI Voice without verified credits or a billing account is refused before it is queued', async () => {
  const handler = makeHandler();
  const cases: [Billing, number][] = [
    [{ ok: false, reason: 'no_credits' }, 402], [{ ok: false, reason: 'no_billing_account' }, 402], [{ ok: false, reason: 'credit_check_failed' }, 503],
  ];
  for (const [result, status] of cases) {
    billingResults = [result];
    const refused = await handler.enqueue({ channelID: '42', triggerID: `t-${status}-${handler.queued.length}`, item: item({ voice: `fish:${FISH_ID}` }), asset: null, source: 'bits_purchase' });
    assert.equal(refused.ok, false);
    assert.equal((refused as { status: number }).status, status);
    assert.equal((refused as { message: string }).message, voicesModule.DIMAFX_FISH_UNAVAILABLE[(result as { reason: keyof typeof voicesModule.DIMAFX_FISH_UNAVAILABLE }).reason]);
  }
  assert.equal(handler.queued.length, 0);
});

test('dispatch: an AI Voice speaks with Fish and is charged once for the play', async () => {
  billingResults = [];
  charges.length = 0; fishCalls.length = 0; kokoroCalls.length = 0; chargeError = null;
  fishResult = { error: false, message: 'ok', outputPath: '/tmp/dimafx-voices-test/f.mp3', publicPath: '/f.mp3', mimeType: 'audio/mpeg',
    providerCost: { backend: 'fish-audio/drama-3', bytes: 11, generationId: 'gen-1' } };
  const handler = makeHandler();
  // The overlay "disconnects" right after speech, so dispatch stops before any socket work.
  handler.isOverlayConnected = async () => false;
  await assert.rejects(handler.dispatch('42', job({ widget: { bits: 100, credits: null, buyerId: '77', message: null } })), /disconnected/);
  assert.deepEqual(fishCalls.map(call => [call.provider, call.voice, call.text]), [['fish', FISH_ID, 'Hello there']]);
  assert.equal(kokoroCalls.length, 0);
  assert.equal(charges.length, 1);
  assert.deepEqual(charges[0], { channelID: '42', streamer: { polar_sh_customer_id: 'cust_1' }, triggerID: 'bits-1', text: 'Hello there', voice: FISH_ID,
    providerCost: fishResult.providerCost, actorID: '77' });
  const row = pendingActivityRowsForTests().at(-1)!;
  assert.deepEqual([row.name, row.outcome, row.data.backend, row.data.voice], ['fish', 'ok', 'fish-audio/drama-3', FISH_ID]);

  // The same play recovered after a restart speaks again but reuses its trigger ID, the one usage entry it is charged under.
  await assert.rejects(handler.dispatch('42', job()), /disconnected/);
  assert.deepEqual(charges.map(charge => charge.triggerID), ['bits-1', 'bits-1']);
});

test('dispatch: an AI Voice never falls back to another voice and is not charged when it cannot speak', async () => {
  const handler = makeHandler();
  handler.isOverlayConnected = async () => false;
  charges.length = 0; fishCalls.length = 0; kokoroCalls.length = 0; chargeError = null;

  // Credits ran out while the play waited: refused before any provider call.
  billingResults = [{ ok: false, reason: 'no_credits' }];
  await assert.rejects(handler.dispatch('42', job({ triggerID: 'bits-2' })), new RegExp(voicesModule.DIMAFX_FISH_UNAVAILABLE.no_credits));
  assert.equal(fishCalls.length, 0);
  assert.equal(pendingActivityRowsForTests().at(-1)!.reason, 'no_credits');

  // Fish fails: the play fails (the queue makes the viewer good), no Standard voice, no charge.
  billingResults = [];
  fishResult = { error: true, message: 'Fish Audio TTS failed on all enabled backends' };
  await assert.rejects(handler.dispatch('42', job({ triggerID: 'bits-3' })), /Fish Audio TTS failed/);
  assert.equal(fishCalls.length, 1);
  assert.equal(kokoroCalls.length, 0);
  assert.equal(charges.length, 0);

  // Usage that cannot be recorded durably fails the play instead of playing it unbilled.
  fishResult = { error: false, message: 'ok', outputPath: '/tmp/dimafx-voices-test/g.mp3', publicPath: '/g.mp3', providerCost: { backend: 's2.1-pro', bytes: 11 } };
  chargeError = new Error('TTS usage recording unavailable');
  let connectedChecks = 0;
  handler.isOverlayConnected = async () => { connectedChecks++; return true; };
  await assert.rejects(handler.dispatch('42', job({ triggerID: 'bits-4' })), /usage recording unavailable/);
  assert.equal(connectedChecks, 0, 'nothing is delivered');
  assert.equal(kokoroCalls.length, 0);
  chargeError = null;
});

test('dispatch: a skip during the credit check stops the play before any provider call', async () => {
  const handler = makeHandler();
  handler.isOverlayConnected = async () => false;
  fishCalls.length = 0; charges.length = 0;
  const stop = new AbortController();
  stop.abort();
  billingResults = [];
  await handler.dispatch('42', job({ triggerID: 'bits-5' }), stop.signal);
  assert.equal(fishCalls.length, 0);
  assert.equal(charges.length, 0);
});

test('dispatch: jobs stored without a provider keep speaking with the Standard voice for free', async () => {
  const handler = makeHandler();
  handler.isOverlayConnected = async () => false;
  fishCalls.length = 0; kokoroCalls.length = 0; charges.length = 0;
  const before = billingChecks;
  await assert.rejects(handler.dispatch('42', job({ triggerID: 'bits-6', tts: { text: 'Hi', voice: 'af_bella', language: 'en' } })), /disconnected/);
  assert.deepEqual(kokoroCalls.map(call => [call.provider, call.voice]), [['kokoro', 'af_bella']]);
  assert.equal(fishCalls.length, 0);
  assert.equal(charges.length, 0);
  assert.equal(billingChecks, before);
});

test('only Bits and saved Bits cover Fish, using the original amount at enqueue and dispatch', async () => {
  billingResults = [];
  chargeError = null;
  fishResult = { error:false, message:'ok', outputPath:'/tmp/dimafx-voices-test/f.mp3', publicPath:'/f.mp3' };
  const handler = makeHandler();
  for (const source of ['bits_purchase','redeem_saved','test','credit_purchase'] as const) {
    handler.isOverlayConnected = async () => true;
    const queued = await handler.enqueue({ channelID:'42', triggerID:source, source, fundedBits:5,
      item:item({voice:'fish:'+FISH_ID,text:'x'.repeat(500)}), asset:null });
    assert.ok(queued.ok);
    const covered = source === 'bits_purchase' || source === 'redeem_saved';
    const payload = handler.queued.at(-1)!;
    assert.deepEqual(payload.speechCoverage,{fundedBits:covered?5:0,grossCredits:750,coveredCredits:covered?750:0,
      netCredits:covered?0:750,estimatedDeveloperRevenueUsd:covered?0.01:0});
    handler.isOverlayConnected = async () => false;
    await assert.rejects(handler.dispatch('42',payload),/disconnected/);
    assert.equal(charges.at(-1)?.fundedBits,covered?5:undefined);
  }
});
