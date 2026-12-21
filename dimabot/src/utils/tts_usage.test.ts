import assert from 'node:assert/strict';
import { mock, test } from 'node:test';

const ingest = mock.fn(async (_options: unknown) => ({ error: false } as { error: boolean; queued?: boolean }));
const debit = mock.fn(async (_channelID: string, _credits: number, _entryId?: string) => true);
const create = mock.fn(async (_row: Record<string, unknown>) => ({}));
const counted: Array<[string, number]> = [];
let banner: string | null | Error = null;
const bannerReads: string[] = [];
const cache = {
  hIncrBy: async (_key: string, field: string, by: number) => { counted.push([field, by]); return 1; },
  expire: async () => true,
  get: async (key: string) => { bannerReads.push(key); if (banner instanceof Error) throw banner; return banner; },
};
mock.module('./databases/dragonfly.database.js', { namedExports: { getDragonflyClient: async () => cache } });
mock.module('./polarsh.js', { namedExports: { ingestPolarSHEvent: ingest } });
mock.module('./billing.js', { namedExports: { recordAiCreditUsage: debit } });
mock.module('../schemas/tts_usage_pending.schema.js', { defaultExport: { create } });
mock.module('./logger.js', { namedExports: { error: async () => {} } });
const { trackTtsUsage, calculateTtsUsage, sendTtsUsageEvent } = await import('./tts_usage.js');

const reset = (key: string | null | Error = null) => { ingest.mock.resetCalls(); debit.mock.resetCalls(); create.mock.resetCalls(); banner = key; bannerReads.length = 0; counted.length = 0; };
type Sent = { cost: number; providerCost?: number; credits: number; reason: string; mode: string; externalId: string; characters: number;
  discount: { mode: string; listCredits?: number };
  usage: { receipt?: Record<string, unknown>; provider?: string; quantity?: number } };
const sent = (index = 0) => ingest.mock.calls[index].arguments[0] as Sent;
const streamer = { polar_sh_customer_id: 'customer' };

test('Standard speech from our own server keeps its credit rate, costs nothing and parks no OpenRouter lookup', async () => {
  reset();
  const usage = await trackTtsUsage({ channelID: 'test', streamer, provider: 'kokoro', characters: 100, text: 'Hello',
    providerCost: { backend: 'kokoro-82m/self-hosted', bytes: 5 }, usage: { entryId: 'self-hosted-entry' } });
  assert.equal(usage.creditsConsumed, 7);
  assert.equal(ingest.mock.callCount(), 1);
  assert.equal(create.mock.callCount(), 0, 'a self-hosted line never waits for an OpenRouter charge');
  const event = sent();
  assert.equal(event.reason, 'tts_kokoro');
  // Our own server charges nothing: cost (USD) and the receipt cost are 0; the fixed credits stay.
  assert.equal(event.cost, 0);
  assert.equal(event.credits, 7);
  assert.equal(event.mode, 'batch');
  assert.equal(event.externalId, 'self-hosted-entry');
  assert.equal(event.usage.receipt?.costUsd, 0);
  assert.equal(event.usage.receipt?.model, 'kokoro-82m/self-hosted');
});

test('a legacy Piper provider is billed as the Standard voice', async () => {
  reset();
  const usage = await trackTtsUsage({ channelID: 'test', streamer, provider: 'piper' as 'kokoro', characters: 16, text: 'Hello',
    providerCost: { backend: 'kokoro-82m/self-hosted', bytes: 5 } });
  assert.equal(usage.creditsConsumed, 2);
  assert.equal(sent().reason, 'tts_kokoro');
  assert.equal(sent().cost, 0);
});

test('Quality (MiniMax) speech bills 1 credit per 5 characters rounded up with $60/1M char cost and zero _cost on Token Plan', async () => {
  reset();
  assert.equal(calculateTtsUsage('minimax', 1).creditsConsumed, 1);
  assert.equal(calculateTtsUsage('minimax', 5).creditsConsumed, 1);
  assert.equal(calculateTtsUsage('minimax', 6).creditsConsumed, 2);
  // Multi-byte UTF-8 characters confirm `cost` uses character count ($60/1M chars), not bytes.
  const usage = await trackTtsUsage({
    channelID: 'test', streamer, provider: 'minimax', characters: 26, text: '¡Hola chat from MiniMax! 😀',
    providerCost: { backend: 'minimax/speech-2.8-turbo', bytes: 30 },
    usage: { entryId: 'minimax-entry', source: 'chat-command', resourceType: 'speech', resourceId: 'sp-mm' },
  });
  assert.equal(usage.creditsConsumed, 6);
  assert.equal(create.mock.callCount(), 0, 'Token Plan MiniMax never parks an OpenRouter lookup');
  assert.equal(ingest.mock.callCount(), 1);
  const event = sent();
  assert.equal(event.reason, 'tts_minimax');
  assert.equal(event.cost, 0.00156);
  assert.equal(event.providerCost, 0);
  assert.equal(event.credits, 6);
  assert.equal(event.characters, 26);
  assert.equal(event.usage.provider, 'minimax');
  assert.equal(event.usage.receipt?.model, 'minimax/speech-2.8-turbo');
  assert.equal(event.usage.receipt?.costUsd, 0);
});

test('Fish speech keeps its credit rate and, without an OpenRouter generation, sends the list price at once', async () => {
  reset();
  const usage = await trackTtsUsage({
    channelID: 'test', streamer, provider: 'fish', characters: 100, text: 'Hello',
    providerCost: { backend: 's2.1-pro', bytes: 5 },
    usage: { entryId: 'entry-1', requestId: 'request-1', source: 'chat-command', resourceType: 'speech', resourceId: 'speech-1' },
  });
  assert.equal(usage.creditsConsumed, 150);
  assert.equal(create.mock.callCount(), 0);
  assert.equal(ingest.mock.callCount(), 1);
  assert.deepEqual(ingest.mock.calls[0].arguments[0], {
    customerId: 'customer',
    channelID: 'test',
    // Fish's own API: 5 bytes at $15 per million.
    cost: 0.000075,
    credits: 150,
    characters: 100,
    reason: 'tts_fish',
    mode: 'batch',
    externalId: 'entry-1',
    usage: {
      requestId: 'request-1',
      source: 'chat-command',
      provider: 'fish',
      quantity: 100,
      unit: 'characters',
      resourceType: 'speech',
      resourceId: 'speech-1',
      receipt: { model: 's2.1-pro', costUsd: 0.000075 },
    },
    // Voice credits are always final when they reach billing; here they are the list price.
    discount: { mode: 'preapplied', listCredits: 150 },
  });
});

test('an OpenRouter line waits for its real charge: parked in MongoDB, credits taken locally, nothing sent yet', async () => {
  reset();
  const usage = await trackTtsUsage({
    channelID: 'test', streamer, provider: 'fish', characters: 32, text: '¡Olé ñandú! 😀 ¿Qué tal, mañana?', requireDurableUsage: true,
    providerCost: { backend: 'fish-audio/drama-3', bytes: 41, generationId: 'gen-tts-1' },
    usage: { entryId: 'entry-2', requestId: 'request-2', source: 'pet', receipt: { voice: 'fish-voice' } },
  });
  assert.equal(usage.creditsConsumed, 48);
  assert.equal(ingest.mock.callCount(), 0);
  assert.equal(create.mock.callCount(), 1);
  const row = create.mock.calls[0].arguments[0];
  assert.equal(row.entryId, 'entry-2');
  assert.equal(row.generationId, 'gen-tts-1');
  assert.equal(row.backend, 'fish-audio/drama-3');
  assert.equal(row.bytes, 41);
  assert.equal(row.credits, 48);
  assert.equal(row.customerId, 'customer');
  assert.deepEqual((row.usage as { receipt: unknown }).receipt, { voice: 'fish-voice', model: 'fish-audio/drama-3' });
  assert.ok((row.nextAttemptAt as Date).getTime() > (row.occurredAt as Date).getTime());
  assert.deepEqual(debit.mock.calls[0].arguments, ['test', 48, 'entry-2']);
});

test('a retried request that is already parked is not parked or charged twice', async () => {
  reset();
  create.mock.mockImplementationOnce(async () => { throw Object.assign(new Error('duplicate key'), { code: 11000 }); });
  await trackTtsUsage({ channelID: 'test', streamer, provider: 'fish', characters: 10, text: 'Hello chat',
    providerCost: { backend: 'fish-audio/drama-3', bytes: 10, generationId: 'gen-tts-2' }, usage: { entryId: 'entry-3' } });
  assert.equal(ingest.mock.callCount(), 0);
  // The local debit is idempotent per entry, so repeating it is harmless.
  assert.deepEqual(debit.mock.calls[0].arguments, ['test', 15, 'entry-3']);
});

test('when MongoDB cannot park the line it is sent at once with the list price, so no credits are lost', async () => {
  reset();
  create.mock.mockImplementationOnce(async () => { throw new Error('mongo down'); });
  await trackTtsUsage({ channelID: 'test', streamer, provider: 'fish', characters: 10, text: 'Hello chat', requireDurableUsage: true,
    providerCost: { backend: 'fish-audio/drama-3', bytes: 10, generationId: 'gen-tts-3' }, usage: { entryId: 'entry-4' } });
  assert.equal(debit.mock.callCount(), 0);
  assert.equal(ingest.mock.callCount(), 1);
  assert.equal(sent().cost, 0.0001);
  assert.equal(sent().credits, 15);
  assert.equal(sent().externalId, 'entry-4');
});

test('durable callers fail when the usage could not be recorded at all', async () => {
  reset();
  ingest.mock.mockImplementationOnce(async () => ({ error: true }));
  await assert.rejects(trackTtsUsage({ channelID: 'test', streamer, provider: 'kokoro', characters: 16, text: '0123456789abcdef',
    requireDurableUsage: true, providerCost: { backend: 'hexgrad/kokoro-82m', bytes: 16 } }), /TTS usage recording unavailable/);
});

test('Kokoro charges one credit per 15 characters, always rounding up', async () => {
  reset();
  for (const [characters, expected] of [[0, 0], [1, 1], [15, 1], [16, 2], [30, 2], [31, 3], [45, 3], [46, 4], [500, 34]]) {
    assert.equal(calculateTtsUsage('kokoro', characters).creditsConsumed, expected);
  }
  const usage = await trackTtsUsage({ channelID: 'test', streamer, provider: 'kokoro', characters: 16, text: '0123456789abcdef',
    usage: { entryId: 'kokoro-entry' } });
  assert.equal(usage.creditsConsumed, 2);
  const event = sent();
  assert.equal(event.reason, 'tts_kokoro');
  assert.equal(event.credits, 2);
  assert.equal(event.externalId, 'kokoro-entry');
  // No provider report: 16 bytes at Kokoro's list price.
  assert.equal(event.cost, 0.00000992);
});

test('the requester and voice go to the receipt details without changing the charge', async () => {
  reset();
  const receipt = { actor: { id: '42', login: 'viewer', name: 'Viewer' }, voice: 'fish-id', model: 'queue-model' };
  const usage = await trackTtsUsage({ channelID: 'test', streamer, provider: 'fish', characters: 100, text: 'Hello',
    usage: { entryId: 'entry-r', receipt } });
  assert.equal(usage.creditsConsumed, 150);
  assert.equal(sent().credits, 150);
  // Without a synthesis report the caller's model stays.
  assert.deepEqual(sent().usage.receipt, { ...receipt, costUsd: 0.000075 });
});

test('a channel without a Polar customer is counted locally only', async () => {
  reset();
  await trackTtsUsage({ channelID: 'test', streamer: {}, provider: 'fish', characters: 10, text: 'Hello chat',
    providerCost: { backend: 'fish-audio/drama-3', bytes: 10, generationId: 'gen-tts-4' } });
  assert.equal(ingest.mock.callCount() + create.mock.callCount() + debit.mock.callCount(), 0);
});

test('a DimaFX Fish event already queued for retry is durable even if the Polar flush failed', async () => {
  reset();
  ingest.mock.mockImplementationOnce(async () => ({ error: true, queued: true }));
  const result = await trackTtsUsage({ channelID: 'test', streamer, provider: 'fish', characters: 10, text: 'Hello chat',
    requireDurableUsage: true, providerCost: { backend: 's2.1-pro', bytes: 10 }, usage: { entryId: 'fx-test', source: 'dimafx' } });
  assert.equal(result.creditsConsumed, 15);
  assert.equal(ingest.mock.callCount(), 1);
});

test('covered Fish records the entire provider cost and zero credits, with no reimbursement or carryover', async () => {
  reset();
  const base = { channelID: 'test', streamer, provider: 'fish' as const, characters: 200, text: 'a'.repeat(200),
    dimafxBits: 5, requireDurableUsage: true, usage: { source: 'dimafx', entryId: 'fx-covered' } };
  const usage = await trackTtsUsage({ ...base, providerCost: { backend: 's2.1-pro', bytes: 400 } });
  assert.equal(usage.creditsConsumed, 0);
  assert.equal(usage.costUsd, 0);
  assert.equal(sent().credits, 0);
  assert.equal(sent().cost, 0.006);
  assert.equal(sent().usage.receipt?.costUsd, 0.006);
  assert.equal(ingest.mock.callCount(), 1);
  reset();
  await trackTtsUsage({ ...base, providerCost: { backend: 'fish-audio/drama-3', bytes: 400, generationId: 'gen-zero' } });
  assert.equal(create.mock.calls[0].arguments[0].credits, 0);
  assert.equal(create.mock.calls[0].arguments[0].bytes, 400);
  assert.equal(debit.mock.callCount(), 0);
  assert.equal(ingest.mock.callCount(), 0);
  await trackTtsUsage({ ...base, usage: { source: 'reward' } });
  assert.equal(sent().credits, 300, 'coverage cannot leak to unrelated speech');
});

test('each complete group of five Bits covers at most 800 credits on this line', async () => {
  const {dimafxFishCoverage} = await import('./tts_usage.js');
  assert.deepEqual(dimafxFishCoverage(500,5),{fundedBits:5,grossCredits:750,coveredCredits:750,netCredits:0,estimatedDeveloperRevenueUsd:0.01});
  assert.equal(dimafxFishCoverage(600,5).netCredits,100);
  assert.equal(dimafxFishCoverage(600,10).netCredits,0);
  for (const invalid of [0,4,-5,Infinity,NaN,5.5]) assert.equal(dimafxFishCoverage(200, invalid).netCredits,300);
});

const VERIFIED = '{"since":1766300000000,"sceneId":"scene","design":"01"}';

test('a line spoken with the logo banner live is parked and debited at the discounted price, with its list price', async () => {
  reset(VERIFIED);
  const line = { channelID: 'test', streamer, provider: 'fish' as const, characters: 32, text: 'a'.repeat(32),
    providerCost: { backend: 'fish-audio/drama-3', bytes: 41, generationId: 'gen-banner' }, usage: { entryId: 'banner-1' } };
  const usage = await trackTtsUsage(line);
  assert.deepEqual(bannerReads, ['twitch:test:brand-banner:verified'], 'one read, when the line is spoken');
  // Growth and the voice counters keep the list price.
  assert.equal(usage.creditsConsumed, 48);
  assert.ok(counted.some(([field, by]) => field === 'fish_credits' && by === 48));
  const row = create.mock.calls[0].arguments[0];
  assert.equal(row.credits, 44);
  assert.equal(row.listCredits, 48);
  assert.deepEqual(debit.mock.calls[0].arguments, ['test', 44, 'banner-1']);
  assert.equal(ingest.mock.callCount(), 0);

  // Not eligible, an unreadable key: list price and no listCredits on the row.
  for (const key of [null, '', new Error('valkey down')]) {
    reset(key);
    await trackTtsUsage(line);
    assert.equal(create.mock.calls[0].arguments[0].credits, 48);
    assert.ok(!('listCredits' in create.mock.calls[0].arguments[0]));
    assert.deepEqual(debit.mock.calls[0].arguments, ['test', 48, 'banner-1']);
  }
});

test('when parking fails the discounted line is sent at once, preapplied', async () => {
  reset(VERIFIED);
  create.mock.mockImplementationOnce(async () => { throw new Error('mongo down'); });
  await trackTtsUsage({ channelID: 'test', streamer, provider: 'fish', characters: 32, text: 'a'.repeat(32), requireDurableUsage: true,
    providerCost: { backend: 'fish-audio/drama-3', bytes: 41, generationId: 'gen-banner-2' }, usage: { entryId: 'banner-2' } });
  assert.equal(debit.mock.callCount(), 0);
  assert.equal(sent().credits, 44);
  assert.deepEqual(sent().discount, { mode: 'preapplied', listCredits: 48 });
  assert.equal(sent().cost, 0.00041);
});

test('voices sent at once carry the discount too; the provider cost never moves', async () => {
  for (const [provider, backend, characters, list, paid] of [
    ['fish', 's2.1-pro', 100, 150, 135], ['kokoro', 'kokoro-82m/self-hosted', 300, 20, 18], ['minimax', 'minimax/speech-2.8-turbo', 250, 50, 45],
  ] as const) {
    const line = { channelID: 'test', streamer, provider, characters, text: 'Hello', providerCost: { backend, bytes: 5 } };
    reset();
    await trackTtsUsage(line);
    const before = sent();
    assert.equal(before.credits, list);
    reset(VERIFIED);
    await trackTtsUsage(line);
    assert.equal(sent().credits, paid);
    assert.deepEqual(sent().discount, { mode: 'preapplied', listCredits: list });
    assert.deepEqual([sent().cost, sent().providerCost, sent().usage.receipt?.costUsd], [before.cost, before.providerCost, before.usage.receipt?.costUsd]);
  }
});

test('a line too small to save a credit, or covered by Bits, is not looked up and carries no discount', async () => {
  reset(VERIFIED);
  await trackTtsUsage({ channelID: 'test', streamer, provider: 'kokoro', characters: 100, text: 'Hello', providerCost: { backend: 'kokoro-82m/self-hosted', bytes: 5 } });
  assert.equal(sent().credits, 7);
  assert.deepEqual(sent().discount, { mode: 'preapplied', listCredits: 7 });
  reset(VERIFIED);
  const fx = { channelID: 'test', streamer, provider: 'fish' as const, dimafxBits: 5, usage: { source: 'dimafx' }, providerCost: { backend: 's2.1-pro', bytes: 5 } };
  await trackTtsUsage({ ...fx, characters: 200, text: 'Hello' });
  assert.equal(sent().credits, 0);
  assert.deepEqual(bannerReads, []);
  // Only what the Bits did not cover is discounted: 900 list − 800 covered = 100 → 90.
  reset(VERIFIED);
  await trackTtsUsage({ ...fx, characters: 600, text: 'Hello' });
  assert.equal(sent().credits, 90);
  assert.deepEqual(sent().discount, { mode: 'preapplied', listCredits: 100 });
});

test('the worker sends a parked line with the price that was debited', async () => {
  reset(VERIFIED);
  const row = { customerId: 'customer', channelID: 'test', entryId: 'parked', provider: 'fish' as const, characters: 32, usage: {} };
  await sendTtsUsageEvent({ ...row, credits: 44, listCredits: 48 }, 0.00041);
  // A line parked before the discount existed, or without it.
  await sendTtsUsageEvent({ ...row, credits: 48 }, 0.00041);
  assert.deepEqual([sent(0).credits, sent(0).discount], [44, { mode: 'preapplied', listCredits: 48 }]);
  assert.deepEqual([sent(1).credits, sent(1).discount], [48, { mode: 'preapplied', listCredits: 48 }]);
  assert.deepEqual(bannerReads, [], 'eligibility is never read again');
});
