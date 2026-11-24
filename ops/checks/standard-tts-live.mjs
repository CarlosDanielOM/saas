// Production smoke test of the Standard voice inside the running API container (live code, live config):
// the overlay test voice (Overlay Studio "Test" → TTS) for the owner's test channel, English and Spanish,
// one request at a time. No chat message, no queue item, no credits and no Polar event: the test voice is
// free and only leaves the owner's activity row. Prints the server that spoke and the timings.
//   docker exec -i dima-server node --input-type=module - < ops/checks/standard-tts-live.mjs
import assert from 'node:assert/strict';
import { stat } from 'node:fs/promises';

const channel = process.env.STANDARD_TTS_CHANNEL || '533538623'; // cdom201, the owner's own test channel
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
await getMongoDBConnection('standard-tts-live');
const { prepareTest } = await import('/app/dist/overlays/test-playback.js');
const { getChannelTtsSettings } = await import('/app/dist/schemas/channel_tts_settings.schema.js');
const { flushActivityLog } = await import('/app/dist/utils/activity_log.js');
const { ActivityLog } = await import('/app/dist/schemas/activity_log.schema.js');
const settings = await getChannelTtsSettings(channel);
const results = [];
for (const language of ['es', 'en']) {
  const started = Date.now();
  const prepared = await prepareTest(channel, 'tts', { language });
  try {
    assert.equal(prepared.mime, 'audio/mpeg');
    const bytes = (await stat(prepared.file)).size;
    assert.ok(bytes > 1000, 'MP3 audio');
    results.push({ language, voice: settings.voices[language], ms: Date.now() - started, bytes });
  } finally {
    await prepared.cleanup();
  }
}
await flushActivityLog();
const rows = await ActivityLog.find({ channelID: channel, kind: 'voice', name: 'kokoro', 'data.source': 'overlay_test' })
  .sort({ at: -1 }).limit(2).lean();
console.log(JSON.stringify({ channel, provider: settings.provider, gender: settings.voices.gender, override: settings.voices.override, results,
  rows: rows.map(row => ({ outcome: row.outcome, backend: row.data?.backend, fallbackReason: row.data?.fallbackReason ?? null, durationMs: row.durationMs, voice: row.data?.voice })) }));
process.exit(0);
