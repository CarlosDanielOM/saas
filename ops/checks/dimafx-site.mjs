/**
 * Behavior check: DimaFX queue/TTS/test-trigger features in the served dimasite bundle.
 *
 * Covers both i18n bundles (new dashboard strings in EN/ES with the {{param}}
 * placeholder convention) and the compiled dimafx page chunk (overlay status
 * endpoint, TTS form fields with the Standard voices and AI voices, the live
 * queue controls, the grouped Bits price list and the cooldown settings). The page's behavior is in
 * ops/checks/dimafx-queue-browser.mjs.
 */
import assert from 'node:assert/strict';

const base = process.env.SAAS_PREVIEW_URL;
assert.ok(base, 'SAAS_PREVIEW_URL is required');

for (const [language, testLabel, voiceDefault] of [
  ['en', 'Test on stream', 'Channel voice (from Text to Speech)'],
  ['es', 'Probar en stream', 'Voz del canal (de Texto a voz)'],
]) {
  const response = await fetch(`${base}/assets/i18n/${language}.json`);
  assert.equal(response.status, 200, `${language} i18n bundle`);
  const messages = await response.json();
  const dimafx = messages.modules?.dimafx;
  assert.ok(dimafx, `${language} dimafx namespace`);
  assert.equal(dimafx.testOnStream, testLabel, `${language} testOnStream`);
  assert.equal(dimafx.ttsVoiceDefault, voiceDefault, `${language} ttsVoiceDefault`);
  for (const key of ['overlayConnected', 'overlayDisconnected', 'ttsModeCustom', 'ttsModeFixed', 'ttsTextLabel', 'ttsLanguageLabel', 'ttsCustomHint']) {
    assert.ok(dimafx[key], `${language} missing modules.dimafx.${key}`);
  }
  assert.ok(dimafx.testQueuedDesc.includes('{{name}}') && dimafx.testQueuedDesc.includes('{{position}}'), `${language} testQueuedDesc placeholders`);
  // Live queue (Twitch rule 7.4) and the grouped Bits price list.
  for (const key of ['title', 'hint', 'empty', 'playing', 'skip', 'remove', 'clear']) assert.ok(dimafx.queue?.[key], `${language} missing modules.dimafx.queue.${key}`);
  for (const source of ['bits', 'credits', 'saved', 'free', 'test']) assert.ok(dimafx.queue?.sources?.[source], `${language} missing queue source ${source}`);
  for (const key of ['skipAria', 'removeAria']) assert.ok(dimafx.queue[key].includes('{{name}}'), `${language} queue.${key} names the item`);
  for (const key of ['clearConfirm', 'clearConfirmHint']) assert.ok(dimafx.queue[key].includes('{{count}}'), `${language} queue.${key} says how many`);
  for (const key of ['current', 'free', 'small', 'medium', 'large', 'top']) assert.ok(dimafx.priceBands?.[key], `${language} missing modules.dimafx.priceBands.${key}`);
  for (const param of ['{{name}}', '{{from}}', '{{to}}', '{{step}}']) assert.ok(dimafx.priceBands.range.includes(param), `${language} priceBands.range has ${param}`);
  assert.ok(dimafx.priceHint && dimafx.priceNoLongerOffered, `${language} price hints`);
  // Per-item AI voices: cost before saving and testing, explicit opt-in, Text to Speech manage access.
  for (const key of ['tierLabel', 'standard', 'ai', 'freeTag', 'creditsTag', 'quickGroup', 'browse', 'aiRequired', 'costRate', 'consent', 'consentRequired',
    'accessNeeded', 'accessLocked', 'aiRowTag']) assert.ok(dimafx.voice?.[key], `${language} missing modules.dimafx.voice.${key}`);
  assert.ok(dimafx.voice.costFixed.includes('{{credits}}') && dimafx.voice.costTest.includes('{{credits}}'), `${language} voice costs name the credits`);
  assert.ok(dimafx.voice.costCustom.includes('{{credits}}') && dimafx.voice.costCustom.includes('{{max}}'), `${language} viewer-text cost`);
  // Bits coverage of AI voices (800 AI credits per 5 Bits, saved Bits too, no carryover) and the normal price elsewhere.
  for (const key of ['coverBits', 'coverPartial']) assert.ok(dimafx.voice[key]?.includes('{{credits}}'), `${language} voice.${key} names the credits`);
  for (const key of ['coverFull', 'coverFree', 'coverNormal', 'aiRowCovered', 'aiRowPartial']) assert.ok(dimafx.voice[key], `${language} missing modules.dimafx.voice.${key}`);
  assert.match(dimafx.voice.coverBits, /800[\s\S]*5 Bits/, `${language} coverage rate`);
  assert.match(dimafx.voice.coverFull, /\b0\b/, `${language} fully covered works at a zero AI credit balance`);
  // Per-item viewer message limit (tts.maxChars 1–500).
  for (const key of ['label', 'unit', 'hint', 'invalid']) assert.ok(dimafx.maxChars?.[key], `${language} missing modules.dimafx.maxChars.${key}`);
  for (const key of ['hint', 'invalid']) assert.ok(dimafx.maxChars[key].includes('{{max}}'), `${language} maxChars.${key} names the limit`);
  assert.ok(dimafx.ttsCustomRow?.includes('{{max}}'), `${language} ttsCustomRow shows the limit`);
  for (const key of ['testPaidNamed', 'testPaidConfirm', 'testPaidConfirmAria', 'testPaidHint']) assert.ok(dimafx[key].includes('{{credits}}'), `${language} ${key} says what it costs`);
  assert.ok(dimafx.testPaidConfirmAria.startsWith(dimafx.testPaidConfirm), `${language} paid test name starts with its visible text`);
  for (const key of ['testPaidLocked', 'onSalePaidLocked']) assert.ok(dimafx[key].includes('{{name}}'), `${language} ${key} names the item`);
  // Cooldowns: the item's own and the two channel timers.
  for (const key of ['label', 'hint', 'rowLabel']) assert.ok(dimafx.itemCooldown?.[key], `${language} missing modules.dimafx.itemCooldown.${key}`);
  for (const key of ['title', 'hint', 'globalLabel', 'globalHint', 'userLabel', 'userHint', 'rule', 'off', 'unit', 'invalid', 'save', 'saved', 'saveFailed']) {
    assert.ok(dimafx.cooldowns?.[key], `${language} missing modules.dimafx.cooldowns.${key}`);
  }
  assert.ok(dimafx.cooldowns.summary.includes('{{global}}') && dimafx.cooldowns.summary.includes('{{user}}'), `${language} cooldown summary`);
  assert.match(dimafx.cooldowns.rule, /10/, `${language} cooldown rule keeps the 10-second free anti-spam hint`);
}

// Find the compiled dimafx page chunk through the CSR shell's main bundle.
const csr = await (await fetch(`${base}/index.csr.html`)).text();
const mainSrc = csr.match(/src="(main-[A-Z0-9]+\.js)"/i);
assert.ok(mainSrc, 'CSR shell references a hashed main bundle');
const main = await (await fetch(`${base}/${mainSrc[1]}`)).text();
const chunkNames = [...new Set([...main.matchAll(/chunk-[A-Z0-9]+\.js/gi)].map((m) => m[0]))];
assert.ok(chunkNames.length > 0, 'main bundle lists lazy chunks');

// Lazy routes can sit behind other chunks: read every chunk reachable from main, then look for the page's markers.
const seen = new Set(chunkNames), queue = [...chunkNames], bodies = [];
while (queue.length) {
  const batch = queue.splice(0, 12);
  for (const body of await Promise.all(batch.map((name) => fetch(`${base}/${name}`).then((r) => (r.ok ? r.text() : ''))))) {
    bodies.push(body);
    for (const [name] of body.matchAll(/chunk-[A-Z0-9]+\.js/gi)) if (!seen.has(name)) { seen.add(name); queue.push(name); }
  }
}
const bundle = bodies.join('\n');
for (const marker of ['/overlay-status', 'ttsVoice', 'ttsLanguage', 'ttsModeCustom', 'modules.dimafx.ttsVoiceDefault', 'modules.tts.standard.',
  '/queue/skip', '/queue/clear', 'modules.dimafx.queue.', 'modules.dimafx.priceBands.',
  // AI voices (Fish) per item, the paid-test body and the cooldown settings.
  'fish:', 'confirmVoiceCost', 'expectedVoice', 'tts:manage', 'app-fish-voice-browser', 'modules.dimafx.voice.', '/cooldowns', 'cooldownSeconds',
  'modules.dimafx.cooldowns.',
  // Per-item viewer message limit and Bits coverage of AI voices.
  'maxChars', 'modules.dimafx.maxChars.', 'modules.dimafx.voice.cover', 'modules.dimafx.ttsCustomRow']) {
  assert.ok(bundle.includes(marker), `dimafx page bundle includes ${marker}`);
}

console.log('PASS DimaFX i18n strings (EN/ES) and compiled dashboard chunk (overlay status, TTS form with Standard + AI voices and credit opt-in, live queue, grouped Bits prices, cooldowns, viewer message limit, Bits coverage of AI voices)');
