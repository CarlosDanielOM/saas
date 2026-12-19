import { ApiEnvelope } from './admin.model';

export type TtsRole = 'owner' | 'manager' | 'admin' | 'none';
/** Internal ids of the voice tiers: `kokoro` = Standard, `minimax` = Quality, `fish` = AI Voices (never shown to streamers). */
export type TtsProvider = 'fish' | 'kokoro' | 'minimax';
export type StandardGender = 'female' | 'male';

export interface QualityVoiceDefinition {
  id: string;
  name: string;
  language: string;
  gender: StandardGender;
}

export const EXPRESSIVE_TTS_TAG_GROUPS = {
  emotions: [
    'happy', 'sad', 'angry', 'excited', 'calm', 'nervous',
    'confident', 'surprised', 'scared', 'worried', 'disappointed', 'curious',
    'sarcastic', 'satisfied', 'delighted', 'upset', 'frustrated', 'depressed',
    'empathetic', 'embarrassed', 'disgusted', 'moved', 'proud', 'relaxed',
    'grateful', 'disdainful', 'unhappy', 'anxious', 'hysterical', 'indifferent',
    'uncertain', 'doubtful', 'confused', 'regretful', 'guilty', 'ashamed',
    'jealous', 'envious', 'hopeful', 'optimistic', 'pessimistic', 'nostalgic',
    'lonely', 'bored', 'contemptuous', 'sympathetic', 'compassionate', 'determined',
    'resigned',
  ],
  delivery: [
    'whisper', 'shouting', 'soft', 'singing', 'slow', 'fast',
    'emphasis', 'screaming',
  ],
  sounds: [
    'laugh', 'chuckle', 'giggle', 'cry', 'sigh', 'gasp',
    'inhale', 'exhale', 'sobbing', 'groaning', 'panting', 'yawning',
    'snoring', 'clear throat',
  ],
  effects: [
    'pause', 'long-pause', 'audience laughing', 'background laughter',
  ],
} as const;

export const EXPRESSIVE_TTS_TAGS = Object.values(EXPRESSIVE_TTS_TAG_GROUPS).flat();
export type ExpressiveTtsTag = typeof EXPRESSIVE_TTS_TAGS[number];

export interface TtsSettings {
  channelID: string;
  channel: string;
  enabled: boolean;
  provider: TtsProvider;
  defaultLanguage: 'en' | 'es';
  voices: {
    /** Standard voice for English / Spanish messages: derived from `gender` and `override` (see `standardVoiceFor`). */
    en: string;
    es: string;
    /** The streamer's Female / Male choice for the Standard voice. */
    gender: StandardGender;
    /** "Other voice": a Standard voice id that replaces the Female / Male voice, or null. */
    override: string | null;
    /** Quality voice for English / Spanish messages: derived from `qualityGender` and `qualityOverride`. */
    qualityEn?: string;
    qualityEs?: string;
    /** The streamer's Female / Male choice for the Quality voice. */
    qualityGender?: StandardGender;
    /** "Other voice": a Quality voice id that replaces the Female / Male Quality voice, or null. */
    qualityOverride?: string | null;
    cloneDefault?: string;
  };
  filters: {
    skipEmotes: boolean;
    stripLinks: boolean;
    normalizeWhitespace: boolean;
    maxLength: number;
    expressiveTags: Record<ExpressiveTtsTag, boolean>;
    /** "Allow any tag": Fish also reads cues outside the list, like [sad in a nervous voice]. Off by default. */
    freeformTags: boolean;
  };
  queue: {
    maxItems: number;
  };
  playback: {
    /** Every open speech URL plays every message (off: one copy that can play it). */
    allOutputs: boolean;
  };
}

/** Open copies of the speech URL (OBS browser sources, browser tabs) and what is wrong with them. */
export interface TtsOutputsSummary {
  total: number;
  playable: number;
  hidden: number;
  blocked: number;
  failing: number;
  /** Copies from before the API could report problems (they need a refresh). */
  unknown: number;
  mode: 'one' | 'all';
}

export interface TtsStatus {
  connected: boolean;
  playing: boolean;
  preparing: boolean;
  queueLength: number;
  outputs?: TtsOutputsSummary;
}

export interface TtsSettingsResponseData {
  role: TtsRole;
  settings: TtsSettings;
  /** Every Standard voice id. */
  kokoroVoices?: string[];
  featuredVoices?: Record<'en' | 'es', Record<StandardGender, string>>;
  /** Company currently powering the Quality tier (e.g. "MiniMax"). */
  qualityBrand?: string;
  /** Curated Quality voices. */
  qualityVoices?: QualityVoiceDefinition[];
  featuredQualityVoices?: Record<'en' | 'es', Record<StandardGender, string>>;
}

export type TtsSettingsResponse = ApiEnvelope<TtsSettingsResponseData>;

export interface FishVoice {
  id: string;
  name: string;
  languages: string[];
  gender: 'female' | 'male' | null;
  licensed: boolean | null;
  description?: string;
  tags?: string[];
  coverUrl?: string | null;
  /** Fish's own sample clip: free to play, no credits. */
  sample?: { url: string; text: string } | null;
  uses?: number | null;
}
export interface FishVoiceFavorite { id: string; name: string; alias: string; }
export interface FishVoiceResults { items: FishVoice[]; page: number; hasMore: boolean; }
export interface FishVoiceFilters {
  name: string;
  gender: string;
  language: string;
  license: string;
  page: number;
}
export interface VoicePreview {
  provider?: TtsProvider;
  voiceId: string;
  text: string;
  credits: number;
  mimeType: string;
  audio: string;
}

export type FishPreview = VoicePreview;

/** The Female / Male pick per language (mirrors the API's FEATURED_VOICES). */
export const FEATURED_STANDARD_VOICES: Record<'en' | 'es', Record<StandardGender, string>> = {
  en: { female: 'af_heart', male: 'am_michael' },
  es: { female: 'ef_dora', male: 'em_alex' }
};
export const DEFAULT_STANDARD_GENDER: StandardGender = 'male';

/** a/b voices speak English, e voices Spanish; the others (French, Hindi, …) neither. */
export function standardVoiceLanguage(id: string): 'en' | 'es' | null {
  return /^[ab]/.test(id) ? 'en' : id.startsWith('e') ? 'es' : null;
}

/**
 * Which Standard voice a message in `language` uses (mirrors the API's `standardVoiceFor`): the other voice
 * for its own language (a voice outside English and Spanish: the default language only), else the
 * featured voice of the chosen gender.
 */
export function standardVoiceFor(language: 'en' | 'es', gender: StandardGender, override: string | null | undefined, defaultLanguage: 'en' | 'es',
  featured = FEATURED_STANDARD_VOICES): string {
  if (override) {
    const own = standardVoiceLanguage(override);
    if (own === language || (own === null && language === defaultLanguage)) return override;
  }
  return featured[language][gender];
}

/** "af_heart" → "Heart". */
export function standardVoiceName(id: string): string {
  const name = id.includes('_') ? id.slice(id.indexOf('_') + 1) : id;
  return name.charAt(0).toUpperCase() + name.slice(1);
}

export const DEFAULT_QUALITY_BRAND = 'MiniMax';
export const DEFAULT_QUALITY_GENDER: StandardGender = 'male';
export const FEATURED_QUALITY_VOICES: Record<'en' | 'es', Record<StandardGender, string>> = {
  en: { female: 'English_SereneWoman', male: 'English_Trustworth_Man' },
  es: { female: 'Spanish_SereneWoman', male: 'Spanish_ThoughtfulMan' }
};

export function qualityVoiceLanguage(id: string, catalog: readonly QualityVoiceDefinition[] = []): 'en' | 'es' | null {
  const found = catalog.find(v => v.id === id);
  if (found) return found.language === 'en' || found.language === 'es' ? found.language : null;
  if (id.startsWith('English_')) return 'en';
  if (id.startsWith('Spanish_')) return 'es';
  return null;
}

export function qualityVoiceFor(
  language: 'en' | 'es',
  gender: StandardGender,
  override: string | null | undefined,
  defaultLanguage: 'en' | 'es',
  featured = FEATURED_QUALITY_VOICES,
  catalog: readonly QualityVoiceDefinition[] = []
): string {
  if (override) {
    const own = qualityVoiceLanguage(override, catalog);
    if (own === language || (own === null && language === defaultLanguage)) return override;
  }
  return featured[language][gender];
}

export function qualityVoiceName(id: string, catalog: readonly QualityVoiceDefinition[] = []): string {
  const found = catalog.find(v => v.id === id);
  if (found) return found.name;
  const part = id.includes('_') ? id.slice(id.indexOf('_') + 1) : id;
  return part.replace(/[_-]+/g, ' ').replace(/([a-z])([A-Z])/g, '$1 $2').trim() || id;
}
