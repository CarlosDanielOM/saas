import assert from 'node:assert/strict';
import test from 'node:test';

import type { AiCreditStatus } from '../utils/billing.js';
import type { TtsQueueItem } from './tts_queue.handler.js';
import { resolveTtsForCreditStatus } from '../utils/tts/tts_credit_fallback.util.js';

function fishItem(mode: TtsQueueItem['mode'] = 'clone'): TtsQueueItem {
  return {
    channelID: 'channel-1',
    source: 'ast',
    mode,
    provider: 'fish',
    model: 'fish-model',
    text: 'Hello world',
    language: 'en',
    voice: 'fish-reference-id',
    cloneName: 'gojo',
    standardFallbackVoice: 'af_heart',
    speechID: 'speech-1',
    timestamp: 1,
  };
}

// AI Voices (Fish) need available credits; without them, on every plan, the Standard voice speaks.
for (const plan of ['free', 'premium', 'pro', undefined, 'unknown']) {
  for (const status of ['exhausted', 'unavailable'] as AiCreditStatus[]) {
    test(`${plan} ${status} AI Voices requests fall back to the channel's Standard voice`, () => {
      const item = { ...fishItem(), text: '[happy] Hello [laugh]' };
      const resolved = resolveTtsForCreditStatus(item, status, plan);
      assert.equal(resolved.provider, 'kokoro');
      assert.equal(resolved.mode, 'speak');
      assert.equal(resolved.voice, 'af_heart');
      assert.equal(resolved.text, 'Hello');
      assert.equal(resolved.cloneName, undefined);
      assert.equal(resolved.model, undefined);
      assert.equal(item.provider, 'fish');
    });
  }
}

test('AI Voices remain selected while credits are available', () => {
  assert.deepEqual(resolveTtsForCreditStatus(fishItem(), 'available'), fishItem());
});

test('Quality (MiniMax) stays selected while credits are available and falls back to Standard when exhausted or unavailable', () => {
  const qualityItem: TtsQueueItem = {
    ...fishItem('speak'),
    provider: 'minimax',
    model: undefined,
    cloneName: undefined,
    voice: 'English_Trustworth_Man',
  };
  assert.deepEqual(resolveTtsForCreditStatus(qualityItem, 'available'), qualityItem);
  for (const status of ['exhausted', 'unavailable'] as AiCreditStatus[]) {
    const resolved = resolveTtsForCreditStatus(qualityItem, status, 'pro');
    assert.equal(resolved.provider, 'kokoro');
    assert.equal(resolved.mode, 'speak');
    assert.equal(resolved.voice, 'af_heart');
  }
});

test('Standard requests are unchanged whatever the credit status: they speak below zero', () => {
  const item = { ...fishItem('speak'), provider: 'kokoro' as const, voice: 'em_santa' };
  for (const status of ['exhausted', 'unavailable', 'available'] as AiCreditStatus[]) {
    for (const plan of ['free', 'premium', 'pro']) assert.deepEqual(resolveTtsForCreditStatus(item, status, plan), item);
  }
});

test('a synthesis failure fallback of a fallback stays on the Standard voice', () => {
  const exhausted = resolveTtsForCreditStatus(fishItem(), 'exhausted', 'pro');
  assert.deepEqual(resolveTtsForCreditStatus(exhausted, 'unavailable'), exhausted);
});

test('items queued before 2026-11-24 map their Piper fallback voice to the Standard voice that replaced it', () => {
  const legacy = { ...fishItem(), standardFallbackVoice: undefined, piperFallbackVoice: 'en_US-ryan-medium', kokoroFallbackVoice: 'ef_dora' };
  assert.equal(resolveTtsForCreditStatus(legacy, 'exhausted').voice, 'am_michael');
  assert.equal(resolveTtsForCreditStatus({ ...legacy, language: 'es', piperFallbackVoice: 'es_MX-ald-medium' }, 'exhausted').voice, 'em_alex');
});

for (const [language, voice] of [['en', 'am_michael'], ['es', 'em_alex']] as const) {
  test(`missing or invalid fallback voices use the ${language} default (male) Standard voice`, () => {
    const item = { ...fishItem(), language, standardFallbackVoice: undefined };
    assert.equal(resolveTtsForCreditStatus(item, 'exhausted', 'pro').voice, voice);
    assert.equal(resolveTtsForCreditStatus({ ...item, standardFallbackVoice: 'fish-id' }, 'exhausted', 'pro').voice, voice);
  });
}
