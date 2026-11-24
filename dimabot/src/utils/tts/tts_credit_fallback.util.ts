import type { TtsLanguage, TtsMode } from '../../schemas/channel_tts_settings.schema.js';
import type { RuntimeTtsProvider } from '../../server/services/tts/tts_provider.interface.js';
import type { AiCreditStatus } from '../billing.js';
import { filterExpressiveTtsTags } from './expressive_tts_tags.util.js';
import { resolveStandardVoice } from './kokoro_voices.util.js';

export interface TtsCreditFallbackRequest {
  mode: TtsMode;
  text: string;
  provider: RuntimeTtsProvider;
  model?: string;
  language: TtsLanguage;
  voice: string;
  cloneName?: string;
  /** The channel's standard voice for this message's language (`settings.voices[language]`). */
  standardFallbackVoice?: string;
  /** Queue items stored before 2026-11-24 carry these instead; read through `resolveStandardVoice`. */
  piperFallbackVoice?: string;
  kokoroFallbackVoice?: string;
}

/** The standard voice a request falls back to: the channel's voice for the language, or the default-gender one. */
export function standardFallbackVoice(request: Pick<TtsCreditFallbackRequest, 'standardFallbackVoice' | 'piperFallbackVoice' | 'language'>): string {
  return resolveStandardVoice(request.standardFallbackVoice ?? request.piperFallbackVoice, request.language);
}

/**
 * The standard voice (Kokoro) speaks after credits run out: the balance may go below zero, as Piper did.
 * Fish needs available credits; when they ran out, or their status cannot be verified, the request is
 * spoken with the standard voice on every plan.
 */
export function resolveTtsForCreditStatus<T extends TtsCreditFallbackRequest>(
  request: T,
  creditStatus: AiCreditStatus,
  _planTier?: string,
): T {
  if (request.provider === 'kokoro' || creditStatus === 'available') {
    return request;
  }

  return {
    ...request,
    mode: request.mode === 'clone' ? 'speak' : request.mode,
    provider: 'kokoro',
    text: filterExpressiveTtsTags(request.text, { provider: 'kokoro' }),
    model: undefined,
    voice: standardFallbackVoice(request),
    cloneName: undefined,
  };
}
