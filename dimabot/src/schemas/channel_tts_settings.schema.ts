import { Schema, model, type HydratedDocument, type Model, Types } from 'mongoose';
import {
    DEFAULT_STANDARD_GENDER,
    featuredVoiceChoice,
    isStandardGender,
    normalizeTtsProvider,
    resolveKokoroVoice,
    standardVoiceFor,
    type StandardGender
} from '../utils/tts/kokoro_voices.util.js';
import {
    DEFAULT_QUALITY_GENDER,
    qualityVoiceFor,
    resolveQualityVoice
} from '../utils/tts/minimax_voices.util.js';
import { EXPRESSIVE_TTS_TAGS, normalizeExpressiveTtsTags, type ExpressiveTtsTagSettings } from '../utils/tts/expressive_tts_tags.util.js';

export type TtsLanguage = 'en' | 'es';
export type TtsMode = 'speak' | 'ai' | 'clone';
/** `kokoro` = Standard voice, `minimax` = Quality voice (MiniMax Speech 2.8 Turbo), `fish` = AI Voices. */
export type TtsProvider = 'fish' | 'kokoro' | 'minimax';

export interface ChannelTtsSettingsData {
    channelID: string;
    channel: string;
    enabled: boolean;
    provider: TtsProvider;
    defaultLanguage: TtsLanguage;
    voices: {
        /** Standard voice for English messages; always derived from `gender` + `override`. */
        en: string;
        /** Standard voice for Spanish messages; always derived from `gender` + `override`. */
        es: string;
        /** The streamer's Female / Male choice for the standard voice (both languages). */
        gender: StandardGender;
        /** "Other voice": a Kokoro id that replaces the Female / Male pick (see `standardVoiceFor`); null = none. */
        override: string | null;
        /** Quality voice for English messages; derived from `qualityGender` + `qualityOverride`. */
        qualityEn: string;
        /** Quality voice for Spanish messages; derived from `qualityGender` + `qualityOverride`. */
        qualityEs: string;
        /** The streamer's Female / Male choice for the Quality voice (both languages). */
        qualityGender: StandardGender;
        /** "Other voice": a curated Quality voice id that replaces the Female / Male pick; null = none. */
        qualityOverride: string | null;
        cloneDefault?: string;
        /** Retired 2026-11-24: kept in stored documents for rollback, never read for speech. */
        kokoroDefault?: string;
    };
    filters: {
        skipEmotes: boolean;
        stripLinks: boolean;
        normalizeWhitespace: boolean;
        maxLength: number;
        expressiveTags: ExpressiveTtsTagSettings;
        /** "Allow any tag": Fish also reads square-bracket cues outside the tag list (off by default). */
        freeformTags: boolean;
    };
    queue: {
        maxItems: number;
    };
    playback: {
        /** Play each message on every open speech page at once (off: one page that can play it). */
        allOutputs: boolean;
    };
}

export interface IChannelTtsSettings extends ChannelTtsSettingsData {
    _id: Types.ObjectId;
    createdAt: Date;
    updatedAt: Date;
}

export type ChannelTtsSettingsDocument = HydratedDocument<IChannelTtsSettings>;

export const DEFAULT_TTS_SETTINGS: Omit<ChannelTtsSettingsData, 'channelID' | 'channel'> = {
    enabled: true,
    provider: 'kokoro',
    defaultLanguage: 'es',
    voices: {
        en: standardVoiceFor('en', DEFAULT_STANDARD_GENDER),
        es: standardVoiceFor('es', DEFAULT_STANDARD_GENDER),
        gender: DEFAULT_STANDARD_GENDER,
        override: null,
        qualityEn: qualityVoiceFor('en', DEFAULT_QUALITY_GENDER),
        qualityEs: qualityVoiceFor('es', DEFAULT_QUALITY_GENDER),
        qualityGender: DEFAULT_QUALITY_GENDER,
        qualityOverride: null,
        cloneDefault: 'gojo'
    },
    filters: {
        skipEmotes: true,
        stripLinks: true,
        normalizeWhitespace: true,
        maxLength: 280,
        expressiveTags: normalizeExpressiveTtsTags(),
        freeformTags: false
    },
    queue: {
        maxItems: 5
    },
    playback: {
        allOutputs: false
    }
};

function sanitizeProvider(value: unknown, fallback: TtsProvider): TtsProvider {
    // Piper and its old aliases (xai, openrouter) are read as the standard voice.
    return normalizeTtsProvider(value) ?? fallback;
}

/**
 * The Female / Male choice and "other voice" of a settings document or body. A document saved before
 * 2026-11-24 has no `voices.gender`: it gets exactly what the migration (`migrate_standard_tts.script.ts`)
 * stores. A Kokoro channel keeps its Kokoro voice (a featured one as its gender, any other as the
 * override on male); everyone else (Piper Ryan/Ald, Fish whose fallback was Piper) becomes male.
 */
export function standardVoiceChoice(input: Partial<ChannelTtsSettingsData> | null | undefined): { gender: StandardGender; override: string | null } {
    const voices = input?.voices as Partial<ChannelTtsSettingsData['voices']> | undefined;
    if (voices && isStandardGender(voices.gender)) {
        return { gender: voices.gender, override: resolveKokoroVoice(voices.override) };
    }
    const legacy = input?.provider === 'kokoro' ? resolveKokoroVoice(voices?.kokoroDefault) : null;
    if (!legacy) return { gender: DEFAULT_STANDARD_GENDER, override: null };
    const featured = featuredVoiceChoice(legacy);
    return featured ? { gender: featured.gender, override: null } : { gender: DEFAULT_STANDARD_GENDER, override: legacy };
}

function sanitizeMaxLength(value: unknown, fallback: number): number {
    const parsed = Number(value);
    if (!Number.isFinite(parsed)) {
        return fallback;
    }

    return Math.max(30, Math.min(500, Math.trunc(parsed)));
}

function sanitizeMaxItems(value: unknown, fallback: number): number {
    const parsed = Number(value);
    if (!Number.isFinite(parsed)) {
        return fallback;
    }

    return Math.max(1, Math.min(20, Math.trunc(parsed)));
}

export function createDefaultChannelTtsSettings(channelID: string, channel: string = ''): ChannelTtsSettingsData {
    return {
        channelID,
        channel,
        enabled: DEFAULT_TTS_SETTINGS.enabled,
        provider: DEFAULT_TTS_SETTINGS.provider,
        defaultLanguage: DEFAULT_TTS_SETTINGS.defaultLanguage,
        voices: { ...DEFAULT_TTS_SETTINGS.voices },
        filters: { ...DEFAULT_TTS_SETTINGS.filters, expressiveTags: normalizeExpressiveTtsTags() },
        queue: { ...DEFAULT_TTS_SETTINGS.queue },
        playback: { ...DEFAULT_TTS_SETTINGS.playback }
    };
}

export function normalizeChannelTtsSettings(
    input: Partial<ChannelTtsSettingsData> | null | undefined,
    channelID: string,
    channel: string = ''
): ChannelTtsSettingsData {
    const defaults = createDefaultChannelTtsSettings(channelID, channel);
    const provider = sanitizeProvider(input?.provider, defaults.provider);
    const { gender, override } = standardVoiceChoice(input);
    const qualityGender: StandardGender = isStandardGender(input?.voices?.qualityGender) ? input.voices.qualityGender : DEFAULT_QUALITY_GENDER;
    const qualityOverride = resolveQualityVoice(input?.voices?.qualityOverride);
    const defaultLanguage: TtsLanguage = input?.defaultLanguage === 'en' ? 'en' : defaults.defaultLanguage;
    const storedKokoroDefault = input?.voices?.kokoroDefault;

    return {
        channelID,
        channel: String(input?.channel || channel || defaults.channel).trim(),
        enabled: input?.enabled ?? defaults.enabled,
        provider,
        defaultLanguage,
        voices: {
            en: standardVoiceFor('en', gender, override, defaultLanguage),
            es: standardVoiceFor('es', gender, override, defaultLanguage),
            gender,
            override,
            qualityEn: qualityVoiceFor('en', qualityGender, qualityOverride, defaultLanguage),
            qualityEs: qualityVoiceFor('es', qualityGender, qualityOverride, defaultLanguage),
            qualityGender,
            qualityOverride,
            cloneDefault: typeof input?.voices?.cloneDefault === 'string' && input.voices.cloneDefault.trim() !== ''
                ? input.voices.cloneDefault.trim()
                : defaults.voices.cloneDefault ?? 'gojo',
            // Not read any more; passed through so saving a document never drops it (rollback copy).
            ...(typeof storedKokoroDefault === 'string' ? { kokoroDefault: storedKokoroDefault } : {})
        },
        filters: {
            skipEmotes: input?.filters?.skipEmotes ?? defaults.filters.skipEmotes,
            stripLinks: input?.filters?.stripLinks ?? defaults.filters.stripLinks,
            normalizeWhitespace: input?.filters?.normalizeWhitespace ?? defaults.filters.normalizeWhitespace,
            maxLength: sanitizeMaxLength(input?.filters?.maxLength, defaults.filters.maxLength),
            expressiveTags: normalizeExpressiveTtsTags(input?.filters?.expressiveTags),
            freeformTags: input?.filters?.freeformTags === true
        },
        queue: {
            maxItems: sanitizeMaxItems(input?.queue?.maxItems, defaults.queue.maxItems)
        },
        playback: {
            allOutputs: input?.playback?.allOutputs === true
        }
    };
}

const channelTtsSettingsSchema = new Schema<IChannelTtsSettings>({
    channelID: { type: String, required: true, unique: true },
    channel: { type: String, default: '' },
    enabled: { type: Boolean, default: DEFAULT_TTS_SETTINGS.enabled },
    // 'piper' only so documents stored before 2026-11-24 stay valid; it is read (and saved again) as 'kokoro'.
    provider: { type: String, enum: ['fish', 'kokoro', 'minimax', 'piper'], default: DEFAULT_TTS_SETTINGS.provider },
    defaultLanguage: { type: String, enum: ['en', 'es'], default: DEFAULT_TTS_SETTINGS.defaultLanguage },
    voices: {
        en: { type: String, default: DEFAULT_TTS_SETTINGS.voices.en },
        es: { type: String, default: DEFAULT_TTS_SETTINGS.voices.es },
        gender: { type: String, enum: ['female', 'male'] },
        override: { type: String, default: null },
        qualityEn: { type: String, default: DEFAULT_TTS_SETTINGS.voices.qualityEn },
        qualityEs: { type: String, default: DEFAULT_TTS_SETTINGS.voices.qualityEs },
        qualityGender: { type: String, enum: ['female', 'male'] },
        qualityOverride: { type: String, default: null },
        cloneDefault: { type: String, default: 'gojo' },
        // Retired: no default, so new documents never get one; stored values stay for rollback.
        kokoroDefault: { type: String }
    },
    filters: {
        skipEmotes: { type: Boolean, default: DEFAULT_TTS_SETTINGS.filters.skipEmotes },
        stripLinks: { type: Boolean, default: DEFAULT_TTS_SETTINGS.filters.stripLinks },
        normalizeWhitespace: { type: Boolean, default: DEFAULT_TTS_SETTINGS.filters.normalizeWhitespace },
        maxLength: { type: Number, default: DEFAULT_TTS_SETTINGS.filters.maxLength },
        expressiveTags: Object.fromEntries(EXPRESSIVE_TTS_TAGS.map(tag => [tag, { type: Boolean, default: true }])),
        freeformTags: { type: Boolean, default: false }
    },
    queue: {
        maxItems: { type: Number, default: DEFAULT_TTS_SETTINGS.queue.maxItems }
    },
    playback: {
        allOutputs: { type: Boolean, default: DEFAULT_TTS_SETTINGS.playback.allOutputs }
    }
}, {
    timestamps: true
});

export const ChannelTtsSettingsSchema = model<IChannelTtsSettings>('channel_tts_settings', channelTtsSettingsSchema);

export async function getChannelTtsSettings(channelID: string, channel: string = ''): Promise<ChannelTtsSettingsData> {
    const doc = await ChannelTtsSettingsSchema.findOne({ channelID }).lean<ChannelTtsSettingsData | null>();
    // Without a settings document every channel gets the standard voice (Kokoro, default gender).
    return normalizeChannelTtsSettings(doc, channelID, channel);
}

export async function upsertChannelTtsSettings(
    channelID: string,
    input: Partial<ChannelTtsSettingsData>,
    channel: string = ''
): Promise<ChannelTtsSettingsData> {
    const normalized = normalizeChannelTtsSettings(input, channelID, channel);
    const existingDoc = await ChannelTtsSettingsSchema.findOne({ channelID }).exec();

    if (existingDoc) {
        // The retired kokoroDefault stays in the document (rollback copy) even when the body no longer sends it.
        const stored = (existingDoc as { voices?: { kokoroDefault?: unknown } }).voices?.kokoroDefault;
        if (normalized.voices.kokoroDefault === undefined && typeof stored === 'string') {
            normalized.voices.kokoroDefault = stored;
        }
        existingDoc.set(normalized);
        await existingDoc.save();
    } else {
        const nextDoc = new ChannelTtsSettingsSchema(normalized);
        await nextDoc.save();
    }

    return await getChannelTtsSettings(channelID, channel);
}

/** Change only the Fish default so concurrent edits to other TTS settings survive. */
export async function setChannelFishVoice(channelID: string, voice: string, channel: string = ''): Promise<void> {
    // A document from before 2026-11-24 keeps the Standard voice its old fields gave it once the tier changes.
    const stored = await ChannelTtsSettingsSchema.findOne({ channelID }).lean<Partial<ChannelTtsSettingsData> | null>();
    if (stored && !isStandardGender(stored.voices?.gender)) {
        const { gender, override } = standardVoiceChoice(stored);
        const kept = await ChannelTtsSettingsSchema.updateOne(
            { channelID, 'voices.gender': { $exists: false }, provider: stored.provider ?? null, 'voices.kokoroDefault': stored.voices?.kokoroDefault ?? null },
            { $set: { provider: 'fish', 'voices.cloneDefault': voice, 'voices.gender': gender, 'voices.override': override } }
        );
        if (kept.matchedCount) return;
    }
    await ChannelTtsSettingsSchema.updateOne(
        { channelID },
        {
            $set: { provider: 'fish', 'voices.cloneDefault': voice },
            $setOnInsert: { channelID, channel }
        },
        { upsert: true }
    );
}

export function getChannelTtsSettingsModel(): Model<IChannelTtsSettings> {
    return ChannelTtsSettingsSchema;
}
