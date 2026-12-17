/**
 * DimaFX item voices: what the streamer may save per item, how a stored voice is read, the AI Voice (Fish) credit
 * check that refuses on any doubt, and the once-per-play charge. No database, cache or provider is reached.
 */
import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32); // imported services read it at load; nothing is encrypted here

const FAVORITE = 'f'.repeat(32);
const OTHER = 'e'.repeat(32);
const SAVED_DEFAULT = 'd'.repeat(32);
let favorites: { id: string; name: string; alias: string }[] = [{ id: FAVORITE, name: 'Fav', alias: 'fav' }];
let cloneDefault: string | undefined = SAVED_DEFAULT;

const { EXPRESSIVE_TTS_TAGS } = await import('../../utils/tts/expressive_tts_tags.util.js');
const settingsModule = await import('../../schemas/channel_tts_settings.schema.js');
mock.module('../../schemas/channel_tts_settings.schema.js', { namedExports: {
  ...settingsModule,
  getChannelTtsSettings: async () => {
    return { voices: { en: 'af_heart', es: 'ef_dora', cloneDefault },
      filters: { expressiveTags: { ...Object.fromEntries(EXPRESSIVE_TTS_TAGS.map(tag => [tag, false])), laugh: true }, freeformTags: true } };
  },
} });
const favoritesModule = await import('../../schemas/channel_fish_voice_favorites.schema.js');
mock.module('../../schemas/channel_fish_voice_favorites.schema.js', { namedExports: {
  ...favoritesModule, getFishVoiceFavorites: async () => favorites,
} });

const catalog = await import('./tts/fish_voice_catalog.service.js');
const PUBLIC = 'c'.repeat(32);
mock.module('./tts/fish_voice_catalog.service.js', { namedExports: {
  ...catalog, getFishVoice: async (id: string) => {
    if (id === PUBLIC) return { id };
    throw new catalog.VoiceRequestError(404, 'voice_unavailable', 'unavailable');
  },
} });
const voices = await import('./dimafx-voices.service.js');
const { FISH_VOICES } = await import('./tts/fish_tts.service.js');

test('stored voices: Standard values keep their meaning, fish:<id> is an AI Voice, anything else is rejected', () => {
  assert.deepEqual(voices.parseDimafxVoice('', 'en'), { provider: 'kokoro', voice: null });
  assert.deepEqual(voices.parseDimafxVoice(undefined, 'es'), { provider: 'kokoro', voice: null });
  assert.deepEqual(voices.parseDimafxVoice('female', 'es'), { provider: 'kokoro', voice: 'ef_dora' });
  assert.deepEqual(voices.parseDimafxVoice('male', 'en'), { provider: 'kokoro', voice: 'am_michael' });
  assert.deepEqual(voices.parseDimafxVoice('AF_Bella', 'en'), { provider: 'kokoro', voice: 'af_bella' });
  assert.deepEqual(voices.parseDimafxVoice('es_mx-ald-medium', 'es'), { provider: 'kokoro', voice: 'em_alex' });
  assert.deepEqual(voices.parseDimafxVoice(`fish:${FAVORITE.toUpperCase()}`, 'en'), { provider: 'fish', voice: FAVORITE });
  assert.deepEqual(voices.parseDimafxVoice('fish:gojo', 'en'), { provider: 'fish', voice: FISH_VOICES.gojo });
  for (const bad of ['fish:', 'fish:abc', `fish:${'g'.repeat(32)}`, FAVORITE, 'robot', 'fish:../x', 42, {}]) {
    assert.equal(voices.parseDimafxVoice(bad, 'en'), null, String(bad));
  }
  assert.equal(voices.isDimafxPaidVoice(`fish:${FAVORITE}`), true);
  assert.equal(voices.isDimafxPaidVoice('fish:nope'), false);
  assert.equal(voices.isDimafxPaidVoice('female'), false);
  assert.equal(voices.isDimafxPaidVoice(''), false);
});

test('validateDimafxVoice: full Standard catalog, accessible AI Voices and validated public picks', async () => {
  assert.equal(await voices.validateDimafxVoice('42', '', 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'male', 'es'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'bf_emma', 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'ef_dora', 'es'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'es_mx-ald-medium', 'es'), true);
  // A Standard voice of another language, a voice only OpenRouter has, or a former Piper voice of the other language.
  assert.equal(await voices.validateDimafxVoice('42', 'ef_dora', 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'jf_alpha', 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'en_us-ryan-medium', 'es'), true);
  // An unstarred public pick is validated through the catalog.
  assert.equal(await voices.validateDimafxVoice('42', `fish:${PUBLIC}`, 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', `fish:${FISH_VOICES.carlos_bodoque}`, 'es'), true);
  assert.equal(await voices.validateDimafxVoice('42', 'fish:rias_gremory', 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', `fish:${FAVORITE}`, 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', `fish:${SAVED_DEFAULT}`, 'en'), true);
  assert.equal(await voices.validateDimafxVoice('42', `fish:${OTHER}`, 'en'), false);
  // An older default stored as a favorite's alias.
  cloneDefault = 'fav';
  favorites = [{ id: OTHER, name: 'Other', alias: 'fav' }];
  assert.equal(await voices.validateDimafxVoice('42', `fish:${OTHER}`, 'en'), true);
  favorites = [];
  assert.equal(await voices.validateDimafxVoice('42', `fish:${OTHER}`, 'en'), false);
  cloneDefault = SAVED_DEFAULT;
  favorites = [{ id: FAVORITE, name: 'Fav', alias: 'fav' }];
  // Malformed input.
  assert.equal(await voices.validateDimafxVoice('42', 'fish:', 'en'), false);
  assert.equal(await voices.validateDimafxVoice('', '', 'en'), false);
  assert.equal(await voices.validateDimafxVoice('42', '', 'fr' as 'en'), false);
  assert.equal(await voices.validateDimafxVoice('42', null as unknown as string, 'en'), false);
});

test('resolveDimafxSpeechVoice: the channel voice for empty, a concrete AI Voice, and a refusal for a broken fish value', async () => {
  assert.deepEqual(await voices.resolveDimafxSpeechVoice('42', 'chan', '', 'es'), { provider: 'kokoro', voice: 'ef_dora' });
  assert.deepEqual(await voices.resolveDimafxSpeechVoice('42', 'chan', 'male', 'en'), { provider: 'kokoro', voice: 'am_michael' });
  assert.deepEqual(await voices.resolveDimafxSpeechVoice('42', 'chan', `fish:${FAVORITE}`, 'en'), { provider: 'fish', voice: FAVORITE });
  assert.equal(await voices.resolveDimafxSpeechVoice('42', 'chan', 'fish:nope', 'en'), null);
  // Unknown Standard values keep the extension's former reading (the default Standard voice).
  assert.deepEqual(await voices.resolveDimafxSpeechVoice('42', 'chan', 'robot', 'en'), { provider: 'kokoro', voice: 'am_michael' });
});

test('checkDimafxFishBilling refuses on any doubt and never charges a channel without a billing account', async () => {
  const account = { polar_sh_customer_id: 'cust_1', plan_tier: 'pro' };
  const ok = await voices.checkDimafxFishBilling('42', undefined, { getAccount: async () => account, isExhausted: async () => false, creditStatus: async () => 'available' });
  assert.deepEqual(ok, { ok: true, streamer: { polar_sh_customer_id: 'cust_1', plan_tier: 'pro' } });
  const reason = async (deps: Partial<Parameters<typeof voices.checkDimafxFishBilling>[2]>) => {
    const result = await voices.checkDimafxFishBilling('42', undefined, { getAccount: async () => account, isExhausted: async () => false, creditStatus: async () => 'available', ...deps });
    return result.ok ? 'ok' : result.reason;
  };
  assert.equal(await reason({ getAccount: async () => null }), 'credit_check_failed');
  assert.equal(await reason({ getAccount: async () => ({ plan_tier: 'pro' }) }), 'no_billing_account');
  assert.equal(await reason({ getAccount: async () => ({ polar_sh_customer_id: '  ' }) }), 'no_billing_account');
  assert.equal(await reason({ isExhausted: async () => true }), 'no_credits');
  assert.equal(await reason({ creditStatus: async () => 'exhausted' }), 'no_credits');
  assert.equal(await reason({ creditStatus: async () => 'unavailable' }), 'credit_check_failed');
  assert.equal(await reason({ creditStatus: async () => { throw new Error('polar down'); } }), 'credit_check_failed');
  assert.equal(await reason({ isExhausted: async () => { throw new Error('cache down'); } }), 'credit_check_failed');
});

test('AI Voice text keeps only the tags the channel allows; free cues only in the streamer\'s fixed text', async () => {
  const text = 'hi [laughing] [whispers softly] <shouting>there</shouting>';
  assert.equal(await voices.prepareDimafxFishText('42', 'chan', text, 'custom'), 'hi [laugh] there');
  assert.equal(await voices.prepareDimafxFishText('42', 'chan', text, 'fixed'), 'hi [laugh] [whispers softly] there');
});

test('chargeDimafxFishSpeech: one AI Voices usage entry per play, durable, at the fixed per-character price', async () => {
  const calls: Parameters<typeof import('../../utils/tts_usage.js').trackTtsUsage>[0][] = [];
  const track = async (options: (typeof calls)[number]) => { calls.push(options); return { characters: options.characters, creditsConsumed: Math.ceil(options.characters * 1.5), polarshCost: 0, costUsd: 0 }; };
  const input = { channelID: '42', streamer: { polar_sh_customer_id: 'cust_1' }, triggerID: 'bits-abc', text: 'Hola 👋', voice: FAVORITE,
    providerCost: { backend: 'fish-audio/drama-3', bytes: 9, generationId: 'gen-1' }, actorID: '77' };
  await voices.chargeDimafxFishSpeech(input, track as never);
  // A retried or recovered play reuses the same entry: the local debit, the receipt and Polar dedupe by it.
  await voices.chargeDimafxFishSpeech(input, track as never);
  assert.equal(calls.length, 2);
  assert.equal(calls[0]!.usage!.entryId, calls[1]!.usage!.entryId);
  assert.equal(calls[0]!.usage!.entryId, voices.dimafxFishUsageEntryId('bits-abc'));
  assert.deepEqual({ ...calls[0], usage: undefined }, { channelID: '42', streamer: { polar_sh_customer_id: 'cust_1' }, provider: 'fish',
    characters: 'Hola 👋'.length, text: 'Hola 👋', requireDurableUsage: true, providerCost: input.providerCost, usage: undefined });
  assert.deepEqual(calls[0]!.usage, { entryId: 'dimafx_tts_bits-abc', requestId: 'dimafx_tts_bits-abc', source: 'dimafx', resourceType: 'speech',
    resourceId: 'bits-abc', receipt: { actor: { id: '77' }, voice: `fish:${FAVORITE}`, source: 'dimafx' } });
  const failing = async () => { throw new Error('TTS usage recording unavailable'); };
  await assert.rejects(voices.chargeDimafxFishSpeech(input, failing as never), /usage recording unavailable/);
});

test('a covered play still needs the provider accounting destination, never a positive balance', async () => {
  const deps = {getAccount: async () => ({polar_sh_customer_id:'cust_1'}), isExhausted: async () => true};
  assert.equal((await voices.checkDimafxFishBilling('42', undefined, deps, true)).ok, true);
  assert.equal((await voices.checkDimafxFishBilling('42', undefined, deps)).ok, false);
  assert.equal((await voices.checkDimafxFishBilling('42', undefined, {...deps,getAccount:async()=>null}, true)).ok, false);
});
