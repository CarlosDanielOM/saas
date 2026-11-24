import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

// Extension voice is free and has no usage receipt; the owner's activity log is its only trace.
process.env.SECRET_KEY ??= 'a'.repeat(32); // imported services read it at load; nothing is encrypted here
let synthesis: { error: boolean; message: string; outputPath?: string; publicPath?: string; backend?: string; fallbackReason?: string } = { error: false, message: 'ok' };
const voices: string[] = [];
mock.module('../server/services/tts/kokoro_tts.service.js', { namedExports: {
  kokoroTtsService: { synthesize: async (request: { voice: string }) => { voices.push(request.voice); return synthesis; } },
} });
// The channel's Standard voices; everything else in the schema module stays real.
const settingsModule = await import('../schemas/channel_tts_settings.schema.js');
mock.module('../schemas/channel_tts_settings.schema.js', { namedExports: {
  ...settingsModule, getChannelTtsSettings: async () => ({ voices: { en: 'af_heart', es: 'ef_dora' } }),
} });
const { DimafxQueueHandler } = await import('./dimafx_queue.handler.js');
const { setActivityLogSinkForTests, pendingActivityRowsForTests } = await import('../utils/activity_log.js');
setActivityLogSinkForTests(async () => {});

const handler = new DimafxQueueHandler() as unknown as {
  dispatch(channel: string, item: Record<string, unknown>): Promise<void>;
  isOverlayConnected(channel: string): Promise<boolean>;
  scheduleTtsFileCleanup(channel: string, trigger: string): void;
};
// The overlay "disconnects" right after synthesis, so dispatch stops before any socket work.
handler.isOverlayConnected = async () => false;
handler.scheduleTtsFileCleanup = () => {};
const item = (extra: Record<string, unknown> = {}) => ({ triggerID: 'trigger-1', channelID: '42', itemID: 'i1', name: 'Hello', category: 'tts',
  volume: 1, durationMs: 1, source: 'bits_purchase', enqueuedAt: 0, tts: { text: 'Hola 👋', voice: 'es_MX-ald-medium', language: 'es' }, ...extra });

test('DimaFX speech leaves an ok row with the buyer, its length and the server that spoke, and a failed row when the Standard voice fails', async () => {
  synthesis = { error: false, message: 'ok', outputPath: '/tmp/dimafx-test/a.mp3', publicPath: '/a.mp3', backend: 'self-hosted' };
  await assert.rejects(handler.dispatch('42', item({ widget: { bits: 100, credits: null, buyerId: '77', message: null } })), /disconnected/);
  const ok = pendingActivityRowsForTests().at(-1)!;
  assert.deepEqual({ kind: ok.kind, name: ok.name, outcome: ok.outcome, channelID: ok.channelID, actorID: ok.actorID, ref: ok.ref },
    { kind: 'voice', name: 'kokoro', outcome: 'ok', channelID: '42', actorID: '77', ref: 'trigger-1' });
  // A job stored with the former Piper voice (Ald) speaks with the Standard voice that replaced it.
  assert.deepEqual(ok.data, { source: 'dimafx', chars: 6, voice: 'em_alex', backend: 'self-hosted' });
  assert.equal(voices.at(-1), 'em_alex');

  synthesis = { error: true, message: 'standard down' };
  await assert.rejects(handler.dispatch('42', item({ triggerID: 'trigger-2' })), /standard down/);
  const failed = pendingActivityRowsForTests().at(-1)!;
  assert.deepEqual({ outcome: failed.outcome, reason: failed.reason, actorID: failed.actorID, error: failed.data.error },
    { outcome: 'failed', reason: 'synthesis_failed', actorID: '', error: 'standard down' });
});

test('overlay test speech leaves an ok row and charges nothing', async () => {
  const { prepareTest } = await import('../overlays/test-playback.js');
  synthesis = { error: false, message: 'ok', outputPath: '/tmp/dimafx-test/b.mp3', backend: 'openrouter', fallbackReason: 'busy' };
  const prepared = await prepareTest('42', 'tts', { language: 'en' });
  const row = pendingActivityRowsForTests().at(-1)!;
  assert.equal(row.name, 'kokoro');
  // The channel's own Standard voice, and why the fallback spoke it.
  assert.equal(voices.at(-1), 'af_heart');
  assert.deepEqual([row.data.backend, row.data.fallbackReason], ['openrouter', 'busy']);
  assert.equal(prepared.mime, 'audio/mpeg');
  assert.equal(row.outcome, 'ok');
  assert.equal(row.data.source, 'overlay_test');
  assert.equal(row.data.chars, prepared.text!.length);
  synthesis = { error: true, message: 'down' };
  await assert.rejects(prepareTest('42', 'tts', { language: 'es' }), /temporarily unavailable/);
  assert.equal(pendingActivityRowsForTests().at(-1)!.outcome, 'failed');
});
