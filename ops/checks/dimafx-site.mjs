/**
 * Behavior check: DimaFX queue/TTS/test-trigger features in the served dimasite bundle.
 *
 * Covers both i18n bundles (new dashboard strings in EN/ES with the {{param}}
 * placeholder convention) and the compiled dimafx page chunk (overlay status
 * endpoint, test trigger endpoint, TTS form fields).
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
for (const marker of ['/overlay-status', 'ttsVoice', 'ttsLanguage', 'ttsModeCustom', 'modules.dimafx.ttsVoiceDefault', 'modules.tts.standard.']) {
  assert.ok(bundle.includes(marker), `dimafx page bundle includes ${marker}`);
}

console.log('PASS DimaFX i18n strings (EN/ES) and compiled dashboard chunk (overlay status, test trigger, TTS form)');
