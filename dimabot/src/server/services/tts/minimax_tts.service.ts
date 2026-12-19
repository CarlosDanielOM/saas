import fs from 'node:fs/promises';
import path from 'node:path';

import { observe } from '../../../utils/observability/telemetry.js';
import { QUALITY_TTS_BACKEND, QUALITY_TTS_MODEL, resolveQualityVoice } from '../../../utils/tts/minimax_voices.util.js';
import { buildPublicPath, ensureSpeechOutputDir } from './speech_output.js';
import type { TtsProvider, TtsSynthesisRequest, TtsSynthesisResult } from './tts_provider.interface.js';

/**
 * Quality voice tier: MiniMax Speech 2.8 Turbo via MiniMax's synchronous t2a_v2 endpoint,
 * authenticated with MINI_TOKEN_PLAN_API_KEY (Token Plan).
 */
export const MINIMAX_TTS_MODEL = QUALITY_TTS_MODEL;
export const MINIMAX_TTS_BACKEND = QUALITY_TTS_BACKEND;
const DEFAULT_MINIMAX_TTS_BASE_URL = 'https://api.minimax.io';
const ATTEMPT_TIMEOUT_MS = 20_000;
const HEX_RE = /^[0-9a-f]+$/i;

function baseUrl(): string {
    return (process.env.MINIMAX_TTS_URL?.trim() || DEFAULT_MINIMAX_TTS_BASE_URL).replace(/\/+$/, '');
}

function combine(signal: AbortSignal | undefined, own: AbortSignal): AbortSignal {
    return signal ? AbortSignal.any([signal, own]) : own;
}

function record(startedAt: number, outcome: string, channelID: string): void {
    try {
        observe('tts_backend', 'minimax.token_plan', Date.now() - startedAt, outcome, channelID);
    } catch {
        // Metrics never interrupt speech.
    }
}

interface MinimaxT2aResponse {
    data?: {
        audio?: unknown;
        status?: unknown;
    };
    base_resp?: {
        status_code?: unknown;
        status_msg?: unknown;
    };
}

class MinimaxTtsService implements TtsProvider {
    readonly name = 'minimax';

    async synthesize(request: TtsSynthesisRequest): Promise<TtsSynthesisResult> {
        const voice = resolveQualityVoice(request.voice);
        if (!voice) return { error: true, message: 'Invalid Quality voice' };
        if (!request.text.trim()) return { error: true, message: 'No text provided' };

        const apiKey = process.env.MINI_TOKEN_PLAN_API_KEY?.trim();
        if (!apiKey) return { error: true, message: 'MiniMax API key is not configured' };

        const startedAt = Date.now();
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), ATTEMPT_TIMEOUT_MS);
        const signal = combine(request.signal, controller.signal);

        try {
            request.signal?.throwIfAborted();
            const response = await fetch(`${baseUrl()}/v1/t2a_v2`, {
                method: 'POST',
                headers: {
                    Authorization: `Bearer ${apiKey}`,
                    'Content-Type': 'application/json'
                },
                body: JSON.stringify({
                    model: MINIMAX_TTS_MODEL,
                    text: request.text,
                    stream: false,
                    voice_setting: {
                        voice_id: voice,
                        speed: 1.0,
                        vol: 1.0,
                        pitch: 0
                    },
                    audio_setting: {
                        sample_rate: 32000,
                        bitrate: 128000,
                        format: 'mp3',
                        channel: 1
                    }
                }),
                signal
            });

            if (response.status !== 200) {
                await response.body?.cancel().catch(() => {});
                record(startedAt, `http_${response.status}`, request.channelID);
                return { error: true, message: `MiniMax TTS synthesis failed (HTTP ${response.status})` };
            }

            const payload = await response.json() as MinimaxT2aResponse;
            const statusCode = payload?.base_resp?.status_code;
            if (statusCode !== 0) {
                const statusMsg = typeof payload?.base_resp?.status_msg === 'string' && payload.base_resp.status_msg.trim()
                    ? payload.base_resp.status_msg.trim()
                    : `status ${String(statusCode ?? 'unknown')}`;
                record(startedAt, 'api_error', request.channelID);
                return { error: true, message: `MiniMax TTS failed: ${statusMsg}` };
            }

            const audioHex = typeof payload?.data?.audio === 'string' ? payload.data.audio.trim() : '';
            if (!audioHex || audioHex.length % 2 !== 0 || !HEX_RE.test(audioHex)) {
                record(startedAt, 'bad_audio', request.channelID);
                return { error: true, message: 'MiniMax TTS returned invalid audio data' };
            }

            const byteLength = audioHex.length / 2;
            if (request.maxAudioBytes && byteLength > request.maxAudioBytes) {
                record(startedAt, 'audio_too_large', request.channelID);
                return { error: true, message: 'MiniMax TTS audio exceeded maximum size' };
            }

            const audio = Buffer.from(audioHex, 'hex');
            if (!audio.length) {
                record(startedAt, 'bad_audio', request.channelID);
                return { error: true, message: 'MiniMax TTS returned empty audio' };
            }

            const outputDir = request.privateOutput ? path.dirname(request.outputPath) : await ensureSpeechOutputDir(request.channelID);
            await fs.mkdir(outputDir, { recursive: true });
            const outputPath = request.privateOutput ? request.outputPath : path.join(outputDir, `${request.speechID}.mp3`);
            await fs.writeFile(outputPath, audio);

            record(startedAt, 'ok', request.channelID);
            const bytes = Buffer.byteLength(request.text, 'utf8');
            return {
                error: false,
                message: `Speech synthesized with MiniMax (${MINIMAX_TTS_MODEL})`,
                outputPath,
                publicPath: request.privateOutput ? undefined : buildPublicPath(request.channelID, request.speechID),
                mimeType: 'audio/mpeg',
                providerCost: {
                    backend: MINIMAX_TTS_BACKEND,
                    bytes
                }
            };
        } catch (error) {
            const outcome = request.signal?.aborted ? 'cancelled' : controller.signal.aborted ? 'timeout' : 'error';
            record(startedAt, outcome, request.channelID);
            return {
                error: true,
                message: error instanceof Error ? error.message : String(error)
            };
        } finally {
            clearTimeout(timer);
        }
    }
}

export const minimaxTtsService = new MinimaxTtsService();
