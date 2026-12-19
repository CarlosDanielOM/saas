/** Kokoro preset voice ids (OpenRouter's catalog; our server has every prefix but j and z). No voice cloning. */
export const KOKORO_VOICES = [
    "af_alloy",
    "af_aoede",
    "af_bella",
    "af_heart",
    "af_jessica",
    "af_kore",
    "af_nicole",
    "af_nova",
    "af_river",
    "af_sarah",
    "af_sky",
    "am_adam",
    "am_echo",
    "am_eric",
    "am_fenrir",
    "am_liam",
    "am_michael",
    "am_onyx",
    "am_puck",
    "am_santa",
    "bf_alice",
    "bf_emma",
    "bf_isabella",
    "bf_lily",
    "bm_daniel",
    "bm_fable",
    "bm_george",
    "bm_lewis",
    "ef_dora",
    "em_alex",
    "em_santa",
    "ff_siwis",
    "hf_alpha",
    "hf_beta",
    "hm_omega",
    "hm_psi",
    "if_sara",
    "im_nicola",
    "jf_alpha",
    "jf_gongitsune",
    "jf_nezumi",
    "jf_tebukuro",
    "jm_kumo",
    "pf_dora",
    "pm_alex",
    "pm_santa",
    "zf_xiaobei",
    "zf_xiaoni",
    "zf_xiaoxiao",
    "zf_xiaoyi",
    "zm_yunjian",
    "zm_yunxi",
    "zm_yunxia",
    "zm_yunyang"
] as const;
export type KokoroVoice = typeof KOKORO_VOICES[number];
export type StandardLanguage = 'en' | 'es';
export type StandardGender = 'female' | 'male';

/** The standard voice's two featured voices per language: what Female / Male pick. */
export const FEATURED_VOICES: Readonly<Record<StandardLanguage, Readonly<Record<StandardGender, KokoroVoice>>>> = {
    en: { female: 'af_heart', male: 'am_michael' },
    es: { female: 'ef_dora', male: 'em_alex' }
};
/**
 * The voice gender a channel (or pet) gets until the streamer picks one. Male keeps how the former
 * Piper defaults (Ryan, Ald) sounded; the orchestrator's default, kept in this single constant.
 */
export const DEFAULT_STANDARD_GENDER: StandardGender = 'male';
/** @deprecated The language defaults of the default gender; prefer `FEATURED_VOICES`. */
export const DEFAULT_KOKORO_VOICES = {
    en: FEATURED_VOICES.en[DEFAULT_STANDARD_GENDER],
    es: FEATURED_VOICES.es[DEFAULT_STANDARD_GENDER]
} as const;

/**
 * Voice prefixes installed on our own Kokoro server (Smally2). Japanese (j) and Chinese (z) are not
 * installed there: those voices always use OpenRouter (DeepInfra).
 */
export const SELF_HOSTED_KOKORO_PREFIXES = ['a', 'b', 'e', 'f', 'h', 'i', 'p'] as const;

/** Former Piper voices, mapped to the Kokoro voice that replaces them. */
const PIPER_VOICE_MAP: Readonly<Record<string, KokoroVoice>> = {
    'en_us-ryan-medium': 'am_michael',
    'es_mx-ald-medium': 'em_alex'
};

export function resolveKokoroVoice(value: unknown): string | null {
    const voice = typeof value === 'string' ? value.trim().toLowerCase() : '';
    return (KOKORO_VOICES as readonly string[]).includes(voice) ? voice : null;
}

/** The language a Kokoro voice speaks among ours (a/b English, e Spanish), or null for the others. */
export function kokoroVoiceLanguage(voice: string): StandardLanguage | null {
    return /^[ab]/.test(voice) ? 'en' : voice.startsWith('e') ? 'es' : null;
}

/** 'female' | 'male' from a Kokoro id (second letter f/m). */
export function kokoroVoiceGender(voice: string): StandardGender | null {
    return voice[1] === 'f' ? 'female' : voice[1] === 'm' ? 'male' : null;
}

export function isSelfHostedKokoroVoice(voice: string): boolean {
    return (SELF_HOSTED_KOKORO_PREFIXES as readonly string[]).includes(voice[0] ?? '');
}

export function isStandardGender(value: unknown): value is StandardGender {
    return value === 'female' || value === 'male';
}

/** The featured voice that matches a Kokoro id exactly (language + gender), if it is one. */
export function featuredVoiceChoice(voice: string): { language: StandardLanguage; gender: StandardGender } | null {
    for (const language of ['en', 'es'] as const) {
        for (const gender of ['female', 'male'] as const) {
            if (FEATURED_VOICES[language][gender] === voice) return { language, gender };
        }
    }
    return null;
}

/**
 * The voice a message in `language` speaks with: the "other voice" override when it speaks that language
 * (a/b English, e Spanish); an override outside English and Spanish (French, Hindi, …) speaks the
 * channel's default language only. Every other message uses the featured voice of the chosen gender in
 * its own language, so a message in the other language still sounds right.
 */
export function standardVoiceFor(language: StandardLanguage, gender: StandardGender, override?: string | null, defaultLanguage?: StandardLanguage): KokoroVoice {
    const other = override ? resolveKokoroVoice(override) : null;
    if (other) {
        const otherLanguage = kokoroVoiceLanguage(other);
        if (otherLanguage === language || (otherLanguage === null && language === (defaultLanguage ?? language))) return other as KokoroVoice;
    }
    return FEATURED_VOICES[language][gender];
}

/** A former Piper voice id (Ryan, Ald) as the Standard voice that replaced it; null for anything else. */
export function mapPiperVoice(value: unknown): KokoroVoice | null {
    return typeof value === 'string' ? PIPER_VOICE_MAP[value.trim().toLowerCase()] ?? null : null;
}

/**
 * Any stored or requested voice as a Kokoro id: a Kokoro id stays, a former Piper voice maps to its
 * replacement, anything else becomes the default-gender featured voice of the language.
 */
export function resolveStandardVoice(value: unknown, language: StandardLanguage): KokoroVoice {
    const kokoro = resolveKokoroVoice(value);
    if (kokoro) return kokoro as KokoroVoice;
    const piper = typeof value === 'string' ? PIPER_VOICE_MAP[value.trim().toLowerCase()] : undefined;
    return piper ?? FEATURED_VOICES[language][DEFAULT_STANDARD_GENDER];
}

export type StandardTtsProvider = 'kokoro' | 'minimax' | 'fish';

/** Provider ids from settings, tool and request inputs: Piper and its old aliases now mean the standard voice. */
export function normalizeTtsProvider(value: unknown): StandardTtsProvider | null {
    if (value === 'fish') return 'fish';
    if (value === 'minimax' || value === 'quality') return 'minimax';
    if (value === 'kokoro' || value === 'piper' || value === 'xai' || value === 'openrouter') return 'kokoro';
    return null;
}
