import { readAudioStream } from '../../../utils/tts/tts_deadline.util.js';
import fs from 'node:fs/promises';
import path from 'node:path';
import { OPENROUTER_APP_HEADERS } from '../../../utils/ai/openrouter/app_attribution.util.js';
import { isSelfHostedKokoroVoice, resolveKokoroVoice } from '../../../utils/tts/kokoro_voices.util.js';
import { observe } from '../../../utils/observability/telemetry.js';
import { PUBLIC_SPEECH_DIR, buildPublicPath } from './speech_output.js';
import type { TtsProvider, TtsSynthesisRequest, TtsSynthesisResult } from './tts_provider.interface.js';

/**
 * The standard voice: Kokoro-82M on our own server first (Smally2, private network), OpenRouter →
 * DeepInfra as the fallback with the same voice id, so a fallback line sounds the same.
 *
 * Our server runs one synthesis at a time with a queue of 8. Every request carries `X-Deadline-Ms`: when
 * its queue cannot finish in time it answers 503 within milliseconds, and OpenRouter still has its full
 * window. 15 s fits one 500-character message (≈ 13 s measured) on an idle server or several medium ones
 * (120 characters ≈ 2.4–3.6 s) queued ahead. 15 s + transfer grace + OpenRouter's 20 s stays inside the
 * TTS queue's 45 s synthesis budget.
 */
export const KOKORO_MODEL = 'hexgrad/kokoro-82m';
/** `providerCost.backend` of a line our own server spoke: list price 0, no OpenRouter cost lookup. */
export const KOKORO_SELF_HOSTED_BACKEND = 'kokoro-82m/self-hosted';
export const SELF_HOSTED_DEADLINE_MS = 15_000;
/** Headers arrive once synthesis is done; the MP3 body (~55 kbps) then takes milliseconds on the private network. */
const SELF_HOSTED_TRANSFER_GRACE_MS = 1_500;
/** The server refuses longer input. */
const SELF_HOSTED_MAX_CHARACTERS = 1000;
const ATTEMPT_TIMEOUT_MS = 20_000;
/** Below this our server can't finish even a short line; it then answers 503 at once and OpenRouter speaks. */
const MIN_SELF_HOSTED_DEADLINE_MS = 2_000;

export type KokoroBackend = 'self-hosted' | 'openrouter';

/** Our own server, when both settings are present (`KOKORO_TTS_URL`, `KOKORO_TTS_TOKEN`; API container only). */
function selfHostedConfig(): { url: string; token: string } | null {
    const url = process.env.KOKORO_TTS_URL?.trim().replace(/\/+$/, '');
    const token = process.env.KOKORO_TTS_TOKEN?.trim();
    return url && token ? { url, token } : null;
}

/** Why the self-hosted server did not speak a line; recorded with every fallback. */
class SelfHostedFailure extends Error {
    constructor(readonly reason: string, message: string) { super(message); }
}

function combine(signal: AbortSignal | undefined, own: AbortSignal): AbortSignal {
    return signal ? AbortSignal.any([signal, own]) : own;
}

/**
 * The self-hosted deadline for this request: 15 s, shortened when the caller's own deadline (`deadlineAt`)
 * would otherwise leave OpenRouter less than its full window (a pet that already waited for AI Voices).
 */
function selfHostedDeadlineMs(request: TtsSynthesisRequest): number {
    if (!request.deadlineAt) return SELF_HOSTED_DEADLINE_MS;
    const spare = request.deadlineAt - Date.now() - ATTEMPT_TIMEOUT_MS - SELF_HOSTED_TRANSFER_GRACE_MS;
    return Math.max(MIN_SELF_HOSTED_DEADLINE_MS, Math.min(SELF_HOSTED_DEADLINE_MS, Math.floor(spare)));
}

async function synthesizeSelfHosted(config: { url: string; token: string }, request: TtsSynthesisRequest, voice: string): Promise<Buffer> {
    const deadlineMs = selfHostedDeadlineMs(request);
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), deadlineMs + SELF_HOSTED_TRANSFER_GRACE_MS);
    const signal = combine(request.signal, controller.signal);
    try {
        let response: Response;
        try {
            response = await fetch(`${config.url}/v1/audio/speech`, {
                method: 'POST',
                headers: { Authorization: `Bearer ${config.token}`, 'Content-Type': 'application/json', 'X-Deadline-Ms': String(deadlineMs) },
                body: JSON.stringify({ input: request.text, voice, response_format: 'mp3' }),
                signal
            });
        } catch (error) {
            request.signal?.throwIfAborted();
            throw new SelfHostedFailure(controller.signal.aborted ? 'timeout' : 'connection', error instanceof Error ? error.message : String(error));
        }
        // Only a complete 200 is a line (a 206 or other 2xx is not what the server sends for speech).
        if (response.status !== 200) {
            await response.body?.cancel().catch(() => {});
            throw new SelfHostedFailure(response.status === 503 ? 'busy' : `http_${response.status}`, `Self-hosted Kokoro answered HTTP ${response.status}`);
        }
        if (!response.headers.get('content-type')?.toLowerCase().startsWith('audio/mpeg') || !response.body) {
            await response.body?.cancel().catch(() => {});
            throw new SelfHostedFailure('bad_audio', 'Self-hosted Kokoro returned an unexpected audio format');
        }
        let audio: Buffer;
        try {
            audio = await readAudioStream(response.body, signal, request.maxAudioBytes);
        } catch (error) {
            request.signal?.throwIfAborted();
            throw new SelfHostedFailure(controller.signal.aborted ? 'timeout' : 'bad_audio', error instanceof Error ? error.message : String(error));
        }
        if (!audio.length) throw new SelfHostedFailure('bad_audio', 'Self-hosted Kokoro returned empty audio');
        return audio;
    } finally {
        clearTimeout(timer);
    }
}

async function synthesizeOpenRouter(request: TtsSynthesisRequest, voice: string): Promise<{ audio: Buffer; generationId?: string }> {
    const apiKey = process.env.OPENROUTER_API_KEY?.trim();
    if (!apiKey) throw new Error('OpenRouter API key is not configured');
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), ATTEMPT_TIMEOUT_MS);
    const signal = combine(request.signal, controller.signal);
    try {
        const response = await fetch('https://openrouter.ai/api/v1/audio/speech', {
            method: 'POST',
            headers: { Authorization: `Bearer ${apiKey}`, 'Content-Type': 'application/json', ...OPENROUTER_APP_HEADERS },
            body: JSON.stringify({
                model: KOKORO_MODEL, input: request.text, voice, response_format: 'mp3', user: request.channelID,
                // An outage must never route to Together's more expensive endpoint.
                provider: { only: ['deepinfra'], order: ['deepinfra'], allow_fallbacks: false }
            }),
            signal
        });
        if (!response.ok) {
            await response.body?.cancel();
            throw new Error(`Kokoro DeepInfra synthesis failed (HTTP ${response.status})`);
        }
        if (!response.headers.get('content-type')?.toLowerCase().startsWith('audio/mpeg')) {
            await response.body?.cancel();
            throw new Error('Kokoro returned an unexpected audio format');
        }
        // The same deadline covers headers and the complete audio body.
        const audio = response.body ? await readAudioStream(response.body, signal, request.maxAudioBytes) : Buffer.alloc(0);
        if (!audio.length) throw new Error('Kokoro returned empty audio');
        const generationId = response.headers.get('x-generation-id')?.trim();
        return { audio, ...(generationId ? { generationId } : {}) };
    } finally {
        clearTimeout(timer);
    }
}

function record(backend: KokoroBackend, startedAt: number, outcome: string, channelID: string): void {
    try {
        observe('tts_backend', backend === 'self-hosted' ? 'kokoro.self_hosted' : 'kokoro.openrouter', Date.now() - startedAt, outcome, channelID);
    } catch {
        // Metrics never interrupt speech.
    }
}

class KokoroTtsService implements TtsProvider {
    readonly name = 'kokoro';

    async synthesize(request: TtsSynthesisRequest): Promise<TtsSynthesisResult> {
        const voice = resolveKokoroVoice(request.voice);
        if (!voice) return { error: true, message: 'Invalid Kokoro preset voice' };
        if (!request.text.trim()) return { error: true, message: 'No text provided' };
        try {
            request.signal?.throwIfAborted();
            let audio: Buffer | undefined;
            let backend: KokoroBackend = 'self-hosted';
            let generationId: string | undefined;
            let fallbackReason: string | undefined;
            const config = selfHostedConfig();
            fallbackReason = !config ? 'not_configured' : !isSelfHostedKokoroVoice(voice) ? 'voice_not_installed'
                : Array.from(request.text).length > SELF_HOSTED_MAX_CHARACTERS ? 'text_too_long' : undefined;
            if (config && !fallbackReason) {
                const startedAt = Date.now();
                try {
                    audio = await synthesizeSelfHosted(config, request, voice);
                    record('self-hosted', startedAt, 'ok', request.channelID);
                } catch (error) {
                    if (!(error instanceof SelfHostedFailure)) throw error; // the caller cancelled: never retry
                    fallbackReason = error.reason;
                    record('self-hosted', startedAt, error.reason, request.channelID);
                    console.warn('Self-hosted Kokoro did not speak a line; using OpenRouter', {
                        channelID: request.channelID, speechID: request.speechID, reason: error.reason, error: error.message });
                }
            }
            if (!audio) {
                request.signal?.throwIfAborted(); // a cancellation during the self-hosted attempt is never retried
                backend = 'openrouter';
                const startedAt = Date.now();
                try {
                    ({ audio, generationId } = await synthesizeOpenRouter(request, voice));
                    record('openrouter', startedAt, 'ok', request.channelID);
                } catch (error) {
                    record('openrouter', startedAt, request.signal?.aborted ? 'cancelled' : 'error', request.channelID);
                    throw error;
                }
            }
            const outputDir = request.privateOutput ? path.dirname(request.outputPath) : path.join(PUBLIC_SPEECH_DIR, request.channelID);
            await fs.mkdir(outputDir, { recursive: true });
            const outputPath = request.privateOutput ? request.outputPath : path.join(outputDir, `${request.speechID}.mp3`);
            await fs.writeFile(outputPath, audio);
            const bytes = Buffer.byteLength(request.text, 'utf8');
            return {
                error: false,
                message: backend === 'self-hosted' ? 'Speech synthesized with Kokoro (self-hosted)' : 'Speech synthesized with Kokoro (DeepInfra)',
                outputPath,
                publicPath: request.privateOutput ? undefined : buildPublicPath(request.channelID, request.speechID),
                mimeType: 'audio/mpeg',
                backend,
                ...(fallbackReason ? { fallbackReason } : {}),
                providerCost: backend === 'self-hosted'
                    ? { backend: KOKORO_SELF_HOSTED_BACKEND, bytes }
                    : { backend: KOKORO_MODEL, bytes, ...(generationId ? { generationId } : {}) }
            };
        } catch (error) {
            return { error: true, message: error instanceof Error ? error.message : String(error) };
        }
    }
}
export const kokoroTtsService = new KokoroTtsService();
