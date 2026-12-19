import type { StandardGender, StandardLanguage } from './kokoro_voices.util.js';

/** Brand currently powering the Quality voice tier (shown in UI; models may change to offer the best quality at this price). */
export const QUALITY_PROVIDER_BRAND = 'MiniMax';
export const QUALITY_TTS_MODEL = 'speech-2.8-turbo';
export const QUALITY_TTS_BACKEND = `minimax/${QUALITY_TTS_MODEL}`;

export type QualityVoiceLanguage = 'en' | 'es' | 'pt' | 'fr' | 'it' | 'de' | 'ja' | 'ko';

export interface QualityVoiceDefinition {
    readonly id: string;
    readonly name: string;
    readonly language: QualityVoiceLanguage;
    readonly gender: StandardGender;
}

/**
 * Curated MiniMax Speech 2.8 Turbo system voices (all space-free so `$(tts.quality <voice_id> ...)` parses cleanly).
 */
export const QUALITY_VOICE_CATALOG: readonly QualityVoiceDefinition[] = [
    // English
    { id: 'English_SereneWoman', name: 'Serene Woman', language: 'en', gender: 'female' },
    { id: 'English_Trustworth_Man', name: 'Trustworthy Man', language: 'en', gender: 'male' },
    { id: 'English_radiant_girl', name: 'Radiant Girl', language: 'en', gender: 'female' },
    { id: 'English_Upbeat_Woman', name: 'Upbeat Woman', language: 'en', gender: 'female' },
    { id: 'English_CalmWoman', name: 'Calm Woman', language: 'en', gender: 'female' },
    { id: 'English_ConfidentWoman', name: 'Confident Woman', language: 'en', gender: 'female' },
    { id: 'English_compelling_lady1', name: 'Compelling Lady', language: 'en', gender: 'female' },
    { id: 'English_Graceful_Lady', name: 'Graceful Lady', language: 'en', gender: 'female' },
    { id: 'English_PlayfulGirl', name: 'Playful Girl', language: 'en', gender: 'female' },
    { id: 'English_FriendlyPerson', name: 'Friendly Guy', language: 'en', gender: 'male' },
    { id: 'English_expressive_narrator', name: 'Expressive Narrator', language: 'en', gender: 'male' },
    { id: 'English_magnetic_voiced_man', name: 'Magnetic-voiced Male', language: 'en', gender: 'male' },
    { id: 'English_Aussie_Bloke', name: 'Aussie Bloke', language: 'en', gender: 'male' },
    { id: 'English_Gentle-voiced_man', name: 'Gentle-voiced Man', language: 'en', gender: 'male' },
    { id: 'English_ManWithDeepVoice', name: 'Man With Deep Voice', language: 'en', gender: 'male' },
    { id: 'English_Deep-VoicedGentleman', name: 'Deep-voiced Gentleman', language: 'en', gender: 'male' },
    { id: 'English_WiseScholar', name: 'Wise Scholar', language: 'en', gender: 'male' },
    { id: 'English_Comedian', name: 'Comedian', language: 'en', gender: 'male' },
    // Spanish
    { id: 'Spanish_SereneWoman', name: 'Serene Woman', language: 'es', gender: 'female' },
    { id: 'Spanish_ThoughtfulMan', name: 'Thoughtful Man', language: 'es', gender: 'male' },
    { id: 'Spanish_Kind-heartedGirl', name: 'Kind-hearted Girl', language: 'es', gender: 'female' },
    { id: 'Spanish_ConfidentWoman', name: 'Confident Woman', language: 'es', gender: 'female' },
    { id: 'Spanish_Narrator', name: 'Narrator', language: 'es', gender: 'female' },
    { id: 'Spanish_SophisticatedLady', name: 'Sophisticated Lady', language: 'es', gender: 'female' },
    { id: 'Spanish_AnimeCharacter', name: 'Anime Character', language: 'es', gender: 'female' },
    { id: 'Spanish_CompellingGirl', name: 'Compelling Girl', language: 'es', gender: 'female' },
    { id: 'Spanish_MaturePartner', name: 'Mature Partner', language: 'es', gender: 'male' },
    { id: 'Spanish_CaptivatingStoryteller', name: 'Captivating Storyteller', language: 'es', gender: 'male' },
    { id: 'Spanish_WiseScholar', name: 'Wise Scholar', language: 'es', gender: 'male' },
    { id: 'Spanish_Deep-tonedMan', name: 'Deep-toned Man', language: 'es', gender: 'male' },
    { id: 'Spanish_Comedian', name: 'Comedian', language: 'es', gender: 'male' },
    { id: 'Spanish_RationalMan', name: 'Rational Man', language: 'es', gender: 'male' },
    // Portuguese
    { id: 'Portuguese_SentimentalLady', name: 'Sentimental Lady', language: 'pt', gender: 'female' },
    { id: 'Portuguese_Wiselady', name: 'Wise Lady', language: 'pt', gender: 'female' },
    { id: 'Portuguese_Deep-VoicedGentleman', name: 'Deep-voiced Gentleman', language: 'pt', gender: 'male' },
    { id: 'Portuguese_Strong-WilledBoy', name: 'Strong-willed Boy', language: 'pt', gender: 'male' },
    // French
    { id: 'French_FemaleAnchor', name: 'Female Anchor', language: 'fr', gender: 'female' },
    { id: 'French_MovieLeadFemale', name: 'Movie Lead Female', language: 'fr', gender: 'female' },
    { id: 'French_MaleNarrator', name: 'Male Narrator', language: 'fr', gender: 'male' },
    { id: 'French_CasualMan', name: 'Casual Man', language: 'fr', gender: 'male' },
    // Italian
    { id: 'Italian_BraveHeroine', name: 'Brave Heroine', language: 'it', gender: 'female' },
    { id: 'Italian_Narrator', name: 'Narrator', language: 'it', gender: 'male' },
    // German
    { id: 'German_SweetLady', name: 'Sweet Lady', language: 'de', gender: 'female' },
    { id: 'German_FriendlyMan', name: 'Friendly Man', language: 'de', gender: 'male' },
    // Japanese
    { id: 'Japanese_DecisivePrincess', name: 'Decisive Princess', language: 'ja', gender: 'female' },
    { id: 'Japanese_LoyalKnight', name: 'Loyal Knight', language: 'ja', gender: 'male' },
    // Korean
    { id: 'Korean_BraveAdventurer', name: 'Brave Adventurer', language: 'ko', gender: 'female' },
    { id: 'Korean_AthleticStudent', name: 'Athletic Student', language: 'ko', gender: 'male' }
] as const;

export const QUALITY_VOICES = QUALITY_VOICE_CATALOG.map(v => v.id) as readonly string[];

const QUALITY_BY_LOWER = new Map<string, QualityVoiceDefinition>(
    QUALITY_VOICE_CATALOG.map(voice => [voice.id.toLowerCase(), voice])
);

/** The Quality tier's two featured voices per language: what Female / Male pick. */
export const FEATURED_QUALITY_VOICES: Readonly<Record<StandardLanguage, Readonly<Record<StandardGender, string>>>> = {
    en: { female: 'English_SereneWoman', male: 'English_Trustworth_Man' },
    es: { female: 'Spanish_SereneWoman', male: 'Spanish_ThoughtfulMan' }
};

export const DEFAULT_QUALITY_GENDER: StandardGender = 'male';

/** Resolves a curated Quality voice ID case-insensitively, returning its canonical ID or null. */
export function resolveQualityVoice(value: unknown): string | null {
    const raw = typeof value === 'string' ? value.trim().toLowerCase() : '';
    return raw ? (QUALITY_BY_LOWER.get(raw)?.id ?? null) : null;
}

export function qualityVoiceInfo(value: unknown): QualityVoiceDefinition | null {
    const raw = typeof value === 'string' ? value.trim().toLowerCase() : '';
    return raw ? (QUALITY_BY_LOWER.get(raw) ?? null) : null;
}

/** 'en' | 'es' if the Quality voice speaks English or Spanish; null for other languages. */
export function qualityVoiceLanguage(voice: string): StandardLanguage | null {
    const info = qualityVoiceInfo(voice);
    return info?.language === 'en' || info?.language === 'es' ? info.language : null;
}

export function qualityVoiceGender(voice: string): StandardGender | null {
    return qualityVoiceInfo(voice)?.gender ?? null;
}

export function featuredQualityVoiceChoice(voice: string): { language: StandardLanguage; gender: StandardGender } | null {
    for (const language of ['en', 'es'] as const) {
        for (const gender of ['female', 'male'] as const) {
            if (FEATURED_QUALITY_VOICES[language][gender] === voice) return { language, gender };
        }
    }
    return null;
}

/**
 * Which Quality voice a message in `language` speaks with: the "other voice" override when it speaks
 * that language (en/es); an override in another language speaks the channel's default language only.
 * Every other message uses the featured Quality voice of the chosen gender in its own language.
 */
export function qualityVoiceFor(
    language: StandardLanguage,
    gender: StandardGender,
    override?: string | null,
    defaultLanguage?: StandardLanguage
): string {
    const other = override ? resolveQualityVoice(override) : null;
    if (other) {
        const otherLanguage = qualityVoiceLanguage(other);
        if (otherLanguage === language || (otherLanguage === null && language === (defaultLanguage ?? language))) {
            return other;
        }
    }
    return FEATURED_QUALITY_VOICES[language][gender];
}
