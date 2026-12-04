import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { OverlayError, object } from './store.js';
import { kokoroTtsService } from '../server/services/tts/kokoro_tts.service.js';
import { getChannelTtsSettings } from '../schemas/channel_tts_settings.schema.js';
import { getChannelClips } from '../functions/clips/get_clips.clip.js';
import { TriggerSchema } from '../schemas/trigger.schema.js';
import { resolveTriggerPlaybackAsset } from '../functions/triggers/resolve_trigger_file.trigger.js';
import { getDragonflyClient } from '../utils/databases/dragonfly.database.js';
import type { LiveMedia } from './live/index.js';
import { MAX_MEDIA_BYTES } from './delivery-store.js';
import { recordActivity } from '../utils/activity_log.js';
import { resolveLook, sampleViewer, type PlaybackLook } from './trigger-look.js';
const run = promisify(execFile);
interface TestFile { channel: string; path: string; mime: string; expiresAt: number; clean: () => Promise<void> }
const files = new Map<string, TestFile>();
export function testFile(ticket: string): TestFile | undefined {
  const file = files.get(ticket); return file && file.expiresAt > Date.now() ? file : undefined;
}
export interface PreparedTest { media?: LiveMedia; triggerId?: string; hasLook?: boolean; look?: PlaybackLook; raw?: Record<string, unknown>; text?: string; file?: string; mime?: string; cleanup: () => Promise<void> }
/** Reads module content without joining legacy namespaces or enqueueing a real module action. */
export async function prepareTest(channel: string, kind: string, input: unknown): Promise<PreparedTest> {
  const body = object(input);
  if (kind === 'trigger') {
    const ids = body.triggerIds, picked = body.triggerId;
    if (ids !== undefined && (!Array.isArray(ids) || ids.length > 1000 || ids.some(id => typeof id !== 'string' || !/^[a-f0-9]{24}$/.test(id)))) throw new OverlayError('Invalid trigger selection');
    if (picked !== undefined && (typeof picked !== 'string' || !/^[a-f0-9]{24}$/.test(picked))) throw new OverlayError('Invalid trigger selection');
    // An explicit trigger must still pass the overlay's trigger filter.
    if (picked !== undefined && ids !== undefined && !ids.includes(picked)) throw new OverlayError('No matching trigger is available for this overlay', 404);
    const trigger = await TriggerSchema.findOne({ channelID: channel, ...(picked !== undefined ? { _id: picked } : ids ? { _id: { $in: ids } } : {}) }).lean();
    if (!trigger) throw new OverlayError('No matching trigger is available for this overlay', 404);
    // Same file as a real send (library item first, then the trigger's asset), as a signed /media link so players can
    // pick an optimized copy (MEDIA_OPTIMIZE.md → Players). Legacy triggers without an asset keep their stored file.
    const file = await resolveTriggerPlaybackAsset({ channelID: channel, assetID: trigger.assetID, libraryItemID: trigger.libraryItemID });
    const url = file?.fileUrl || trigger.file, mime = file?.fileType || trigger.mediaType;
    const type = mime.startsWith('video') ? 'video' : mime.startsWith('audio') ? 'audio' : mime.startsWith('image') || mime === 'gif' ? 'image' : null;
    if (!type || !/^https?:\/\//i.test(url)) throw new OverlayError('Trigger media is unavailable', 404);
    // Previews get the resolved look; OBS tests carry the marker and resolve it like real sends. Both use a sample viewer.
    const viewer = sampleViewer(body.user);
    const look = trigger.look && body.destination === 'preview' ? await resolveLook(trigger, viewer).catch(() => null) : null;
    return { triggerId: String(trigger._id), hasLook: !!trigger.look, ...(trigger.look ? { raw: viewer } : {}), ...(look ? { look } : {}), media: { type, url, title: trigger.name, volume: Math.max(0, Math.min(1, (trigger.volume ?? 100) / 100)) }, cleanup: async () => {} };
  }
  if (kind === 'tts') {
    const language = body.language === 'es' ? 'es' : 'en';
    const text = language === 'es' ? 'Esta es una prueba de voz de tu overlay. El audio funciona.' : 'This is a voice test for your overlay. Audio playback is working.';
    // The channel's own Standard voice, so the test sounds like its speech.
    const speechID = `overlay-test-${randomUUID()}`, voice = (await getChannelTtsSettings(channel)).voices[language], startedAt = Date.now();
    const result = await kokoroTtsService.synthesize({ channelID: channel, speechID, provider: 'kokoro', mode: 'speak', language, text, voice, outputPath: '' });
    const failed = result.error || !result.outputPath;
    // A free test voice with no usage receipt: the owner's activity log is its only trace.
    recordActivity({ kind: 'voice', name: 'kokoro', channelID: channel, outcome: failed ? 'failed' : 'ok', reason: failed ? 'synthesis_failed' : null,
      ref: speechID, durationMs: Date.now() - startedAt,
      data: { source: 'overlay_test', chars: Array.from(text).length, voice, backend: result.backend, fallbackReason: result.fallbackReason, error: failed ? result.message : undefined } });
    if (failed) throw new OverlayError('Speech test is temporarily unavailable', 502);
    return { text, file: result.outputPath, mime: result.mimeType || 'audio/mpeg', media: { type: 'audio', title: text, volume: 1 }, cleanup: () => rm(result.outputPath!, { force: true }) };
  }
  if (kind === 'clip') {
    const result = await getChannelClips(channel);
    const clip = result.data?.[0];
    if (result.error || !clip) throw new OverlayError('No channel clip is available to test', 404);
    const url = new URL(clip.url);
    if (url.protocol !== 'https:' || !['clips.twitch.tv', 'www.twitch.tv', 'twitch.tv'].includes(url.hostname) || url.username || url.password) throw new OverlayError('Clip unavailable', 404);
    const dir = await mkdtemp(path.join(tmpdir(), 'overlay-test-'));
    const file = path.join(dir, 'clip.mp4');
    try {
      await run('yt-dlp', ['--no-playlist', '--no-progress', '--max-filesize', '100M', '-S', 'res:480', '-o', file, '--', url.href], { timeout: 60000, maxBuffer: 1024 * 1024 });
      if ((await stat(file)).size > MAX_MEDIA_BYTES) throw new OverlayError('Clip exceeds the playback limit');
      return { file, mime: 'video/mp4', media: { type: 'video', title: 'Clip preview', volume: 1, duration: Math.min(30, Math.max(1, Number(clip.duration) || 30)) }, cleanup: () => rm(dir, { recursive: true, force: true }) };
    } catch (error) { await rm(dir, { recursive: true, force: true }); throw new OverlayError('The clip could not be prepared. Try again.', 502); }
  }
  return { cleanup: async () => {} };
}
export async function previewMedia(channel: string, prepared: PreparedTest) {
  if (!prepared.file) return prepared.media;
  // At most three retained previews per owner (one per media source type).
  const previous = [...files.entries()].filter(([, file]) => file.channel === channel);
  while (previous.length >= 3) { const [id, file] = previous.shift()!; files.delete(id); await file.clean(); }
  const ticket = randomBytes(24).toString('hex');
  files.set(ticket, { channel, path: prepared.file, mime: prepared.mime!, expiresAt: Date.now() + 5 * 60 * 1000, clean: prepared.cleanup });
  setTimeout(() => { files.delete(ticket); void prepared.cleanup().catch(() => {}); }, 5 * 60 * 1000).unref();
  return { ...prepared.media!, url: `/overlay-studio/test-media/${ticket}` };
}
export async function withTestLock<T>(channel: string, fn: () => Promise<T>): Promise<T> {
  const cache = await getDragonflyClient('overlay-test');
  const key = `overlay:test:${channel}`, owner = randomUUID();
  if (await cache.set(key, owner, { NX: true, EX: 120 }) !== 'OK') throw new OverlayError('A test is already being prepared. Please wait.', 429);
  try { return await fn(); }
  finally { await cache.eval("if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], 3) end return 0", { keys: [key], arguments: [owner] }); }
}
