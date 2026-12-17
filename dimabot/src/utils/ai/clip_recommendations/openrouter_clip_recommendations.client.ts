import fs from 'node:fs/promises';
import { clipCheckpoint } from './clip_checkpoints.js';
import timers from 'node:timers/promises';
import { info as logInfo } from '../../logger.js';
import {
    buildAudioDiscoveryUserPrompt,
    buildVideoVerificationUserPrompt,
    CLIP_AUDIO_MODEL_ID,
    CLIP_VIDEO_MODEL_ID,
    type ClipRecommendationLanguage
} from './clip_recommendations_prompts.js';

const OPENROUTER_CHAT_URL = 'https://openrouter.ai/api/v1/chat/completions';
const ROUTES = {
    audio: { model: CLIP_AUDIO_MODEL_ID, provider: 'alibaba', reasoning: { enabled: false } },
    video: { model: CLIP_VIDEO_MODEL_ID, provider: 'meta', reasoning: { effort: 'low', exclude: true } }
} as const;

export interface AudioCandidate {
    startSeconds: number;
    payoffSeconds: number;
    endSeconds: number;
    reason: string;
    confidence: number;
}

export interface VideoVerificationResult {
    approved: boolean;
    why: string;
    title?: string;
    startSeconds: number;
    endSeconds: number;
}

interface ClipRequest {
    recommendationID?: string;
    channelID: string;
    durationSeconds: number;
    language: ClipRecommendationLanguage;
    assertActive?: () => Promise<void>;
}

interface AudioRequest extends ClipRequest {
    audioPath: string;
    coreStartSeconds: number;
    coreEndSeconds: number;
}

interface VideoRequest extends ClipRequest {
    videoPath: string;
    candidate: AudioCandidate;
}

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isNumber(value: unknown): value is number {
    return typeof value === 'number' && Number.isFinite(value);
}

function displayText(value: unknown): string {
    return typeof value === 'string' ? value.trim().replace(/\s+/g, ' ').slice(0, 500) : '';
}

function decision(value: unknown): 'keep' | 'reject' {
    const label = displayText(value).toLowerCase();
    if (label === 'keep') return 'keep';
    if (label === 'reject' || /^near[-_ ]miss$/.test(label)) return 'reject';
    throw new Error('Invalid clip decision');
}

function parseCut(item: Record<string, unknown>, duration: number, mode: keyof typeof ROUTES) {
    const { start, payoff } = item;
    // The last frame of a fractional window can be reported at the next whole second.
    const end = item.end === Math.ceil(duration) ? duration : item.end;
    // The scout can place the payoff less than a second before the cut.
    // The final video cut must leave at least one full second.
    if (!isNumber(start) || !isNumber(payoff) || !isNumber(end)
        || start < 0 || start > payoff || payoff >= end || end > duration
        || end - start < 5 || end - start > 60 || (mode === 'video' && payoff > end - 1)) {
        throw new Error('Invalid local clip range');
    }
    return { startSeconds: start, payoffSeconds: payoff, endSeconds: end };
}

function parseAudio(data: unknown, input: AudioRequest): AudioCandidate[] {
    if (!isRecord(data) || !Array.isArray(data.moments)) throw new Error('Missing audio moments');
    const candidates: AudioCandidate[] = [];
    for (const moment of data.moments) {
        if (!isRecord(moment)) throw new Error('Invalid audio moment');
        // A rejected near-miss need not have usable cut boundaries.
        if (decision(moment.decision) === 'reject') continue;
        // Ignore context owned by an adjacent core, even if its proposed cut is incomplete.
        if (isNumber(moment.payoff) && moment.payoff >= 0 && moment.payoff < input.durationSeconds
            && (moment.payoff < input.coreStartSeconds || moment.payoff >= input.coreEndSeconds)) continue;
        const cut = parseCut(moment, input.durationSeconds, 'audio');
        const reason = displayText(moment.title) || displayText(moment.reason);
        if (!reason || !isNumber(moment.score) || moment.score < 0 || moment.score > 100) {
            throw new Error('Invalid audio recommendation');
        }
        candidates.push({ ...cut, reason, confidence: moment.score / 100 });
    }
    return candidates;
}

function parseVideo(data: unknown, input: VideoRequest): VideoVerificationResult {
    if (!isRecord(data)) throw new Error('Missing video verdict');
    const approved = decision(data.decision) === 'keep';
    // A rejection needs an explanation, but has no new cut to validate.
    const { startSeconds, endSeconds } = approved ? parseCut(data, input.durationSeconds, 'video') : input.candidate;
    const why = displayText(data.reason);
    if (!why) throw new Error('Missing video explanation');
    const title = displayText(data.title);
    return { approved, why, startSeconds, endSeconds, ...(title ? { title } : {}) };
}

interface Completion {
    provider?: unknown;
    model?: unknown;
    error?: unknown;
    choices?: Array<{ error?: unknown; finish_reason?: unknown; message?: { content?: unknown } }>;
    usage?: { cost?: unknown; prompt_tokens?: unknown; completion_tokens?: unknown };
}

export class PermanentRequestError extends Error {}
class RateLimitError extends Error {}

async function requestCompletion(mode: keyof typeof ROUTES, request: RequestInit, input: ClipRequest): Promise<unknown> {
    const started = Date.now();
    const response = await fetch(OPENROUTER_CHAT_URL, { ...request, signal: AbortSignal.timeout(150_000) });
    if (!response.ok) {
        await response.body?.cancel().catch(() => {});
        const status = response.status;
        if (status === 429) throw new RateLimitError();
        if (status === 408 || status >= 500) throw new Error('Transient OpenRouter failure');
        throw new PermanentRequestError(`OpenRouter clip ${mode} request failed (HTTP ${status})`);
    }

    const payload = await response.json() as Completion;
    const { model, provider } = ROUTES[mode];
    const choice = payload?.choices?.[0];
    if (payload?.error || choice?.error) throw new Error('OpenRouter completion failed');
    if (typeof payload?.provider !== 'string' || payload.provider.toLowerCase() !== provider
        || (payload.model !== undefined && payload.model !== model)) {
        throw new PermanentRequestError(`OpenRouter clip ${mode} provider or model mismatch`);
    }

    const usage = payload.usage;
    if (usage) {
        await logInfo({
            worker: 'clip_recommendations', message: 'OpenRouter clip usage', model, provider,
            recommendationID: input.recommendationID, elapsedMs: Date.now() - started,
            costUsd: isNumber(usage.cost) ? usage.cost : undefined,
            promptTokens: isNumber(usage.prompt_tokens) ? usage.prompt_tokens : undefined,
            completionTokens: isNumber(usage.completion_tokens) ? usage.completion_tokens : undefined
        }, { channelId: input.channelID, destination: 'console' });
    }
    const content = choice?.message?.content;
    if (choice?.finish_reason !== 'stop' || typeof content !== 'string') throw new Error('Incomplete clip response');
    const trimmed = content.trim();
    const fenced = trimmed.match(/^```(?:json)?\s*([\s\S]*?)\s*```$/i);
    return JSON.parse(fenced ? fenced[1] : trimmed);
}

async function callOpenRouter<T>(
    input: ClipRequest, mode: keyof typeof ROUTES, path: string, prompt: string, parse: (data: unknown) => T
): Promise<T> {
    const apiKey = process.env.OPENROUTER_API_KEY;
    if (!apiKey) throw new PermanentRequestError('OPENROUTER_API_KEY is required for clip recommendations');
    const { model, provider, reasoning } = ROUTES[mode];
    const data = await fs.readFile(path, 'base64');
    if (data.length > 7_900_000) throw new PermanentRequestError('Clip media exceeds the upload limit');
    const media = mode === 'audio'
        ? { type: 'input_audio', input_audio: { data, format: 'mp3' } }
        : { type: 'video_url', video_url: { url: `data:video/mp4;base64,${data}` } };
    const request = {
        method: 'POST',
        headers: {
            'Content-Type': 'application/json',
            'Authorization': `Bearer ${apiKey}`,
            'HTTP-Referer': 'https://domdimabot.com',
            'X-Title': 'DomDimaBot'
        },
        body: JSON.stringify({
            model, reasoning, user: input.channelID,
            provider: { only: [provider], data_collection: 'deny', allow_fallbacks: false },
            messages: [{ role: 'user', content: [{ type: 'text', text: prompt }, media] }],
            response_format: { type: 'json_object' },
            max_tokens: 4500
        })
    };

    return clipCheckpoint(input.recommendationID, request.body, async () => {
        // One shared retry budget for transport, gateway and malformed model output.
        // Never retry a lost lease or expose a provider body, JSON excerpt or fetch error.
        for (let attempt = 0; ; attempt++) {
            await input.assertActive?.();
            try {
                return parse(await requestCompletion(mode, request, input));
            } catch (error) {
                if (error instanceof PermanentRequestError) throw error;
                if (attempt >= 1) throw new Error(`OpenRouter clip ${mode} request failed or returned invalid data after two attempts`);
                await timers.setTimeout(error instanceof RateLimitError ? 30_000 : 1000);
            }
        }
    }, input.assertActive);
}

export async function analyzeVodAudioForClipMoments(input: AudioRequest): Promise<AudioCandidate[]> {
    const { durationSeconds: duration, coreStartSeconds: lo, coreEndSeconds: hi } = input;
    if (![duration, lo, hi].every(Number.isFinite) || duration < 5 || lo < 0 || lo >= hi || hi > duration) {
        throw new Error('Invalid local audio core');
    }
    return callOpenRouter(input, 'audio', input.audioPath, buildAudioDiscoveryUserPrompt(input), data => parseAudio(data, input));
}

export async function verifyCandidateVideo(input: VideoRequest): Promise<VideoVerificationResult> {
    const { startSeconds: start, payoffSeconds: payoff, endSeconds: end } = input.candidate;
    const duration = input.durationSeconds;
    if (![start, payoff, end, duration].every(Number.isFinite)
        || duration < 5 || start < 0 || start > payoff || payoff > end || end > duration) {
        throw new Error('Invalid local video candidate');
    }
    return callOpenRouter(input, 'video', input.videoPath, buildVideoVerificationUserPrompt(input), data => parseVideo(data, input));
}
