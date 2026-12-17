/**
 * DimaFX item voices. The streamer picks one voice per TTS item on the dashboard; viewers never choose it.
 * `item.tts.voice` stores one of:
 *
 * - `''`: the channel's Standard voice for the item language (free).
 * - `'female'` / `'male'`: that featured Standard voice in the item language (free).
 * - a Standard (Kokoro) voice id such as `af_bella`; a former Piper id still reads as its replacement (free).
 * - `'fish:<id>'`: an AI Voice (Fish), `<id>` being the 32-hex reference id (a built-in name such as `gojo` is
 *   accepted and read as its id). Verified Bits cover up to 800 credits per 5 Bits. The streamer pays any remainder.
 *
 * Standard voices keep the extension's existing free behaviour (no usage event). An AI Voice never falls back to
 * another voice: when its credits, billing account or provider are unavailable the play fails and the viewer is made
 * good, like any other failed play.
 */
import { getFishVoice, VoiceRequestError } from './tts/fish_voice_catalog.service.js';
import { AdminSchema } from '../../schemas/admin.schema.js';
import { hasGlobalChannelOwnerAccess } from '../../middleware/admin.middleware.js';
import { FISH_VOICES } from './tts/fish_tts.service.js';
import { isValidDimafxTtsVoice, resolveDimafxVoice } from './dimafx.service.js';
import { getChannelTtsSettings } from '../../schemas/channel_tts_settings.schema.js';
import { getFishVoiceFavorites } from '../../schemas/channel_fish_voice_favorites.schema.js';
import TwitchStreamers from '../../classes/twitch_streamers.class.js';
import { getAiCredits, isAiCreditsExhausted } from '../../utils/billing.js';
import { filterExpressiveTtsTags } from '../../utils/tts/expressive_tts_tags.util.js';
import type { StandardLanguage } from '../../utils/tts/kokoro_voices.util.js';
import { trackTtsUsage, type TtsUsageResult } from '../../utils/tts_usage.js';
import type { TtsProviderCost } from './tts/tts_provider.interface.js';

export type DimafxVoiceProvider = 'kokoro' | 'fish';

/** Prefix of an AI Voice (Fish) in `item.tts.voice`. */
export const DIMAFX_FISH_VOICE_PREFIX = 'fish:';

const FISH_ID = /^[a-f\d]{32}$/i;

/**
 * What a stored item voice means. `voice: null` (Standard only) = the channel's own Standard voice for the item
 * language. Returns null for a value that is not a DimaFX voice.
 */
export type DimafxVoiceChoice =
  | { provider: 'kokoro'; voice: string | null }
  | { provider: 'fish'; voice: string };

/** The Fish reference id of `fish:<id>` (lower-case hex), or null when it is not one. */
function fishReference(value: string): string | null {
  if (value.slice(0, DIMAFX_FISH_VOICE_PREFIX.length).toLowerCase() !== DIMAFX_FISH_VOICE_PREFIX) return null;
  const id = value.slice(DIMAFX_FISH_VOICE_PREFIX.length).trim();
  if (Object.hasOwn(FISH_VOICES, id.toLowerCase())) return FISH_VOICES[id.toLowerCase()]!;
  return FISH_ID.test(id) ? id.toLowerCase() : null;
}

/** True when the stored voice is an AI Voice (Fish): plays cost the streamer AI credits. */
export function isDimafxPaidVoice(value: unknown): boolean {
  return typeof value === 'string' && fishReference(value.trim()) !== null;
}

/** Reads a stored item voice; null when the value is not a DimaFX voice. */
export function parseDimafxVoice(value: unknown, language: StandardLanguage): DimafxVoiceChoice | null {
  if (value !== undefined && value !== null && typeof value !== 'string') return null;
  const raw = (value ?? '').trim();
  if (!raw) return { provider: 'kokoro', voice: null };
  const fish = fishReference(raw);
  if (fish) return { provider: 'fish', voice: fish };
  if (raw.toLowerCase().startsWith(DIMAFX_FISH_VOICE_PREFIX)) return null;
  if (!isValidDimafxTtsVoice(raw)) return null;
  return { provider: 'kokoro', voice: resolveDimafxVoice(raw, language) };
}

/**
 * The AI Voices this channel can pick for an item: the built-in voices, the channel's favorite voices and the AI
 * Voice currently set in its TTS settings. Lower-case 32-hex ids.
 */
export async function accessibleDimafxFishVoices(channelID: string): Promise<Set<string>> {
  const ids = new Set<string>(Object.values(FISH_VOICES).map(id => id.toLowerCase()));
  const [favorites, settings] = await Promise.all([getFishVoiceFavorites(channelID), getChannelTtsSettings(channelID)]);
  for (const favorite of favorites) if (typeof favorite.id === 'string' && FISH_ID.test(favorite.id)) ids.add(favorite.id.toLowerCase());
  const current = settings.voices.cloneDefault?.trim() ?? '';
  if (Object.hasOwn(FISH_VOICES, current)) ids.add(FISH_VOICES[current]!);
  else if (FISH_ID.test(current)) ids.add(current.toLowerCase());
  else {
    // An older set.voice stored a favorite's alias as the default.
    const byAlias = favorites.find(favorite => favorite.alias === current.toLowerCase());
    if (byAlias && FISH_ID.test(byAlias.id)) ids.add(byAlias.id.toLowerCase());
  }
  return ids;
}

/** DimaFX editors also need the channel's existing TTS management permission for credit-bearing actions. */
export async function mayManageDimafxSpeech(requesterID: string, channelID: string) {
  if (requesterID === channelID || await hasGlobalChannelOwnerAccess(requesterID, channelID)) return true;
  return !!await AdminSchema.exists({ channelID, adminID: requesterID, actived: true, permissions: { $in: ['*','tts:manage'] } });
}

/** Allow all existing Standard voices, channel Fish selections and validated public catalog picks. */
export async function validateDimafxVoice(channelID: string, voice: string, language: 'en' | 'es'): Promise<boolean> {
  if (!channelID || typeof voice !== 'string' || (language !== 'en' && language !== 'es')) return false;
  const choice = parseDimafxVoice(voice, language);
  if (!choice) return false;
  if (choice.provider === 'kokoro') return true;
  if ((await accessibleDimafxFishVoices(channelID)).has(choice.voice)) return true;
  try {
    return (await getFishVoice(choice.voice)).id.toLowerCase() === choice.voice;
  } catch (error) {
    if (error instanceof VoiceRequestError && error.status === 404) return false;
    throw error;
  }
}

export type DimafxSpeechVoice = { provider: DimafxVoiceProvider; voice: string };

/**
 * The voice a queued play speaks with. A Standard value keeps the extension's former reading (an unknown value is
 * the default Standard voice, as before); a malformed `fish:` value returns null and the play is refused.
 */
export async function resolveDimafxSpeechVoice(channelID: string, channelName: string, value: unknown, language: StandardLanguage): Promise<DimafxSpeechVoice | null> {
  const raw = typeof value === 'string' ? value.trim() : '';
  if (raw.toLowerCase().startsWith(DIMAFX_FISH_VOICE_PREFIX)) {
    const fish = fishReference(raw);
    return fish ? { provider: 'fish', voice: fish } : null;
  }
  return { provider: 'kokoro', voice: resolveDimafxVoice(raw, language) ?? (await getChannelTtsSettings(channelID, channelName)).voices[language] };
}

export type DimafxFishBillingAccount = { polar_sh_customer_id: string; plan_tier?: string };
export type DimafxFishBillingCheck =
  | { ok: true; streamer: DimafxFishBillingAccount }
  | { ok: false; reason: 'no_billing_account' | 'no_credits' | 'credit_check_failed' };

export const DIMAFX_FISH_UNAVAILABLE: Record<Exclude<DimafxFishBillingCheck, { ok: true }>['reason'], string> = {
  no_billing_account: 'This AI Voice needs a billing account on the channel',
  no_credits: 'This AI Voice needs AI credits; the channel has none left',
  credit_check_failed: 'This AI Voice is unavailable right now (AI credits could not be verified)',
};

export interface DimafxFishBillingDependencies {
  getAccount: (channelID: string) => Promise<{ polar_sh_customer_id?: string; plan_tier?: string } | null>;
  isExhausted: (channelID: string) => Promise<boolean>;
  creditStatus: (account: { polar_sh_customer_id?: string; plan_tier?: string }, channelID: string, signal?: AbortSignal) => Promise<string>;
}

const fishBillingDependencies: DimafxFishBillingDependencies = {
  getAccount: channelID => TwitchStreamers.getTwitchAccountById(channelID),
  isExhausted: channelID => isAiCreditsExhausted(channelID),
  creditStatus: async (account, channelID, signal) =>
    (await getAiCredits(account as Parameters<typeof getAiCredits>[0], channelID, { requireVerified: true, signal })).status,
};

/**
 * Every AI play needs an accounting destination. Only uncovered usage needs a positive balance.
 */
export async function checkDimafxFishBilling(channelID: string, signal?: AbortSignal, injected: Partial<DimafxFishBillingDependencies> = {}, fullyCovered = false): Promise<DimafxFishBillingCheck> {
  const deps = { ...fishBillingDependencies, ...injected };
  try {
    const account = await deps.getAccount(channelID);
    if (!account) return { ok: false, reason: 'credit_check_failed' };
    const customerId = typeof account.polar_sh_customer_id === 'string' ? account.polar_sh_customer_id.trim() : '';
    if (!customerId) return { ok: false, reason: 'no_billing_account' };
    // Even a zero-credit event needs a billing destination for the provider expense.
    if (fullyCovered) return { ok: true, streamer: { polar_sh_customer_id: customerId, plan_tier: account.plan_tier } };
    if (await deps.isExhausted(channelID)) return { ok: false, reason: 'no_credits' };
    const status = await deps.creditStatus(account, channelID, signal);
    if (status === 'exhausted') return { ok: false, reason: 'no_credits' };
    if (status !== 'available') return { ok: false, reason: 'credit_check_failed' };
    return { ok: true, streamer: { polar_sh_customer_id: customerId, plan_tier: account.plan_tier } };
  } catch {
    return { ok: false, reason: 'credit_check_failed' };
  }
}

/**
 * The text an AI Voice receives: expressive tags the channel turned on in its TTS settings stay, everything else in
 * brackets is removed. Free cues ("Allow any tag") apply only to the streamer's own fixed text, never viewer text.
 */
export async function prepareDimafxFishText(channelID: string, channelName: string, text: string, mode: 'fixed' | 'custom', maxChars = 500): Promise<string> {
  const settings = await getChannelTtsSettings(channelID, channelName);
  const prepared = filterExpressiveTtsTags(text, { provider: 'fish', enabledTags: settings.filters.expressiveTags,
    freeformTags: mode === 'fixed' && settings.filters.freeformTags === true });
  // Alias expansion (e.g. [loud] to [shouting]) must never raise the advertised maximum.
  // When expansion would do that, omit cues and preserve the spoken words.
  return prepared.length > maxChars ? filterExpressiveTtsTags(text) : prepared;
}

/** One usage entry per play: a retried or recovered job is charged once (local debit, receipt and Polar dedupe by it). */
export function dimafxFishUsageEntryId(triggerID: string): string {
  return `dimafx_tts_${triggerID}`;
}

/**
 * Charges the streamer for one AI Voice play through the normal voice billing (fixed AI Voices price per UTF-16
 * character as `credits`; the provider's real charge in `cost`/`_cost`). Throws when the usage cannot be recorded
 * durably; the caller then fails the play.
 */
export async function chargeDimafxFishSpeech(input: {
  channelID: string;
  streamer: DimafxFishBillingAccount;
  triggerID: string;
  text: string;
  voice: string;
  providerCost?: TtsProviderCost;
  actorID?: string | null;
  fundedBits?: number;
}, track: typeof trackTtsUsage = trackTtsUsage): Promise<TtsUsageResult> {
  const entryId = dimafxFishUsageEntryId(input.triggerID);
  return track({
    channelID: input.channelID,
    streamer: input.streamer,
    provider: 'fish',
    characters: input.text.length,
    text: input.text,
    requireDurableUsage: true,
    ...(input.fundedBits ? { dimafxBits: input.fundedBits } : {}),
    providerCost: input.providerCost,
    usage: {
      entryId, requestId: entryId, source: 'dimafx', resourceType: 'speech', resourceId: input.triggerID,
      receipt: { actor: input.actorID ? { id: input.actorID } : null, voice: `${DIMAFX_FISH_VOICE_PREFIX}${input.voice}`, source: 'dimafx' },
    },
  });
}
