import {
    ChannelTtsSettingsSchema,
    getChannelTtsSettings,
    normalizeChannelTtsSettings,
    upsertChannelTtsSettings,
    type ChannelTtsSettingsData
} from '../../schemas/channel_tts_settings.schema.js';
import { isStandardGender, resolveKokoroVoice } from '../../utils/tts/kokoro_voices.util.js';
import { resolveQualityVoice } from '../../utils/tts/minimax_voices.util.js';
import { FISH_VOICES } from './tts/fish_tts.service.js';
import { resolveFishVoice, getFishVoice } from './tts/fish_voice_catalog.service.js';

/**
 * Channel TTS settings save shared by `PUT /speech/settings/:channelID` and the site assistant
 * (`site_agent/tools/write/settings/tts.ts`). Callers check `tts:manage` first.
 */

export type TtsSettingsSaveResult =
    | { ok: true; settings: ChannelTtsSettingsData }
    | { ok: false; status: number; body: Record<string, unknown> };

/** Checks a new Fish voice like the full save: it must resolve and, unless built in, exist in the catalog. */
async function checkFishVoice(selected: string, previous: string | undefined): Promise<TtsSettingsSaveResult | null> {
    if (selected === previous) return null;
    const voiceId = resolveFishVoice(selected);
    if (!voiceId) return { ok: false, status: 400, body: { error: true, status: 400, code: 'invalid_voice', message: 'Invalid AI voice' } };
    if (!Object.hasOwn(FISH_VOICES, selected)) await getFishVoice(voiceId);
    return null;
}

const invalidStandardVoice = { ok: false as const, status: 400, body: { error: true, message: 'Invalid standard voice', status: 400, code: 'invalid_voice' } };
const invalidQualityVoice = { ok: false as const, status: 400, body: { error: true, message: 'Invalid quality voice', status: 400, code: 'invalid_voice' } };

/** The standard voice choice in a body: gender must be female|male, the other voice a Kokoro id or null. */
function standardVoiceProblem(gender: unknown, override: unknown): TtsSettingsSaveResult | null {
    if (gender !== undefined && !isStandardGender(gender)) return invalidStandardVoice;
    if (override !== undefined && override !== null && override !== '' && !resolveKokoroVoice(override)) return invalidStandardVoice;
    return null;
}

/** The quality voice choice in a body: qualityGender must be female|male, qualityOverride a curated Quality id or null. */
function qualityVoiceProblem(gender: unknown, override: unknown): TtsSettingsSaveResult | null {
    if (gender !== undefined && !isStandardGender(gender)) return invalidQualityVoice;
    if (override !== undefined && override !== null && override !== '' && !resolveQualityVoice(override)) return invalidQualityVoice;
    return null;
}

/**
 * Saves a full settings body (normalized like the page sends it). A new Fish voice must resolve and,
 * unless it is a built-in voice, exist in the Fish catalog (`getFishVoice` throws VoiceRequestError).
 */
export async function saveChannelTtsSettings(channelID: string, channelName: string, body: Partial<ChannelTtsSettingsData> | null | undefined): Promise<TtsSettingsSaveResult> {
    const problem = standardVoiceProblem(body?.voices?.gender, body?.voices?.override)
        ?? qualityVoiceProblem(body?.voices?.qualityGender, body?.voices?.qualityOverride);
    if (problem) return problem;
    const previous = await getChannelTtsSettings(channelID, channelName);
    // A page loaded before a setting existed sends a body without it: keep the stored value.
    let complete = body;
    if (body && typeof body === 'object') {
        if (body.playback === undefined) complete = { ...complete, playback: previous.playback };
        // A page from before the Female / Male choice (2026-11-24) sends Piper ids and `kokoroDefault`: keep the stored voice.
        if (!body.voices || typeof body.voices !== 'object' || body.voices.gender === undefined) {
            // That page's voice picker wrote the retired `kokoroDefault`; a change there cannot be applied safely.
            const shown = previous.voices.kokoroDefault ?? 'ef_dora';
            if (typeof body.voices?.kokoroDefault === 'string' && body.voices.kokoroDefault !== shown) {
                return { ok: false, status: 409, body: { error: true, status: 409, code: 'page_outdated', message: 'This page is out of date. Reload it to choose the voice.' } };
            }
            complete = { ...complete, voices: { ...(body.voices ?? previous.voices), gender: previous.voices.gender, override: previous.voices.override } };
        } else if (body.voices.override === undefined) {
            complete = { ...complete, voices: { ...body.voices, override: previous.voices.override } };
        }
        // Preserve Quality voice fields when an older page saves without them.
        const currentVoices = (complete?.voices ?? previous.voices) as Partial<ChannelTtsSettingsData['voices']>;
        const qualityGender = currentVoices.qualityGender === undefined ? previous.voices.qualityGender : currentVoices.qualityGender;
        const qualityOverride = currentVoices.qualityOverride === undefined ? previous.voices.qualityOverride : currentVoices.qualityOverride;
        // The retired kokoroDefault is a rollback copy: only the stored value is ever kept, never a sent one.
        const { kokoroDefault: _sent, ...voices } = currentVoices as ChannelTtsSettingsData['voices'];
        complete = {
            ...complete,
            voices: {
                ...voices,
                qualityGender,
                qualityOverride,
                ...(previous.voices.kokoroDefault !== undefined ? { kokoroDefault: previous.voices.kokoroDefault } : {})
            }
        };
        if (body.filters && typeof body.filters === 'object' && body.filters.freeformTags === undefined) {
            complete = { ...complete, filters: { ...body.filters, freeformTags: previous.filters.freeformTags } };
        }
    }
    const nextSettings = normalizeChannelTtsSettings(complete, channelID, channelName);
    const voiceProblem = await checkFishVoice(nextSettings.voices.cloneDefault!, previous.voices.cloneDefault);
    if (voiceProblem) return voiceProblem;
    return { ok: true, settings: await upsertChannelTtsSettings(channelID, nextSettings, channelName) };
}

type Values = Record<string, unknown>;

/** Stored fields the Standard voice is derived from (see `standardVoiceChoice` / `standardVoiceFor`). */
const STANDARD_VOICE_INPUTS = ['provider', 'defaultLanguage', 'voices.gender', 'voices.override', 'voices.qualityGender', 'voices.qualityOverride', 'voices.kokoroDefault'];

function readPath(source: unknown, path: string): unknown {
    let value: unknown = source;
    for (const key of path.split('.')) {
        if (!value || typeof value !== 'object') return undefined;
        value = (value as Values)[key];
    }
    return value;
}

function writePath(target: Values, path: string, value: unknown): void {
    const keys = path.split('.');
    let node = target;
    for (const key of keys.slice(0, -1)) {
        if (!node[key] || typeof node[key] !== 'object') node[key] = {};
        node = node[key] as Values;
    }
    node[keys[keys.length - 1]] = value;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);

export type TtsSettingsConditionalResult =
    | TtsSettingsSaveResult
    /** A path in `expected` reads differently now (`current` = the settings as they are). Nothing was written. */
    | { ok: false; conflict: true; current: ChannelTtsSettingsData };

/**
 * Compare-and-set save for the site assistant: writes only `values` (dotted path → value, e.g.
 * `filters.maxLength`) and only while every `expected` path still reads the same as the page shows it.
 * The check is part of the write filter (the stored values of the expected paths), so an edit that
 * lands in between makes it write nothing; other settings are never rewritten. Values go through the
 * same normalization and voice checks as the full save. A channel without a settings document gets
 * one only if it still has none.
 */
export async function updateChannelTtsSettingsIfUnchanged(channelID: string, channelName: string, expected: Values, values: Values): Promise<TtsSettingsConditionalResult> {
    const problem = standardVoiceProblem(values['voices.gender'], values['voices.override'])
        ?? qualityVoiceProblem(values['voices.qualityGender'], values['voices.qualityOverride']);
    if (problem) return problem;
    for (let attempt = 0; attempt < 3; attempt++) {
        const stored = await ChannelTtsSettingsSchema.findOne({ channelID }).lean<Values | null>();
        const current = stored
            ? normalizeChannelTtsSettings(stored as Partial<ChannelTtsSettingsData>, channelID, channelName)
            : await getChannelTtsSettings(channelID, channelName);
        if (Object.keys(expected).some((path) => !same(readPath(current, path), expected[path]))) return { ok: false, conflict: true, current };

        const merged = structuredClone(current) as unknown as Values;
        for (const [path, value] of Object.entries(values)) writePath(merged, path, value);
        const next = normalizeChannelTtsSettings(merged as Partial<ChannelTtsSettingsData>, channelID, channelName);
        const voiceProblem = await checkFishVoice(next.voices.cloneDefault!, current.voices.cloneDefault);
        if (voiceProblem) return voiceProblem;

        if (!stored) {
            try {
                await ChannelTtsSettingsSchema.create(next);
            } catch (error) {
                if ((error as { code?: number }).code === 11000) continue; // created meanwhile: check it again
                throw error;
            }
        } else {
            // The Standard voice is derived from these stored fields: they are part of the guard, and every write
            // stores the choice and both derived voices (also persisting a pre-2026-11-24 document's inherited voice).
            const guard = Object.fromEntries([...new Set([...Object.keys(expected), ...STANDARD_VOICE_INPUTS])].map((path) => [path, readPath(stored, path) ?? null]));
            const paths = [...new Set([...Object.keys(values), 'voices.gender', 'voices.override', 'voices.en', 'voices.es', 'voices.qualityGender', 'voices.qualityOverride', 'voices.qualityEn', 'voices.qualityEs'])];
            const $set = Object.fromEntries(paths.map((path) => [path, readPath(next, path)]));
            const result = await ChannelTtsSettingsSchema.updateOne({ channelID, ...guard }, { $set });
            if (!result.matchedCount) continue; // changed between the read and the write: check it again
        }
        return { ok: true, settings: await getChannelTtsSettings(channelID, channelName) };
    }
    return { ok: false, conflict: true, current: await getChannelTtsSettings(channelID, channelName) };
}
