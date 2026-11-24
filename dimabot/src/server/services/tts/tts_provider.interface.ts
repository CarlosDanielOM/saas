import type { TtsLanguage, TtsMode, TtsProvider as ConfiguredTtsProvider } from '../../../schemas/channel_tts_settings.schema.js';

export type RuntimeTtsProvider = ConfiguredTtsProvider | 'fish';

export interface TtsSynthesisRequest {
    channelID: string;
    speechID: string;
    mode: TtsMode;
    provider: RuntimeTtsProvider;
    model?: string;
    text: string;
    language: TtsLanguage;
    voice: string;
    outputPath: string;
    cloneName?: string;
    /** Private callers own outputPath; defaults preserve normal overlay delivery. */
    privateOutput?: boolean;
    signal?: AbortSignal;
    /** When the caller stops waiting (epoch ms); lets the Standard voice keep OpenRouter's full window. */
    deadlineAt?: number;
    maxAudioBytes?: number;
    singleAttempt?: boolean;
}

/** What the provider will charge us for one successful call; our own Kokoro server (`kokoro-82m/self-hosted`) costs nothing. */
export interface TtsProviderCost {
    /** The model or backend that produced the audio, e.g. `fish-audio/drama-3` or `s2.1-pro`. */
    backend: string;
    /** UTF-8 bytes of the text the provider received; Fish and OpenRouter bill per byte. */
    bytes: number;
    /** OpenRouter's `x-generation-id`; the real charge is looked up with it once OpenRouter records it. */
    generationId?: string;
}

export interface TtsSynthesisResult {
    error: boolean;
    message: string;
    outputPath?: string;
    publicPath?: string;
    mimeType?: 'audio/wav' | 'audio/mpeg';
    providerCost?: TtsProviderCost;
    /** Kokoro only: which server spoke the line, and why our own server did not when it fell back. */
    backend?: 'self-hosted' | 'openrouter';
    fallbackReason?: string;
}

export interface TtsProvider {
    name: string;
    synthesize(request: TtsSynthesisRequest): Promise<TtsSynthesisResult>;
}
