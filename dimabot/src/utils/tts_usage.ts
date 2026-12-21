import { randomUUID } from "node:crypto";
import { getDragonflyClient } from "./databases/dragonfly.database.js";
import { ingestPolarSHEvent } from "./polarsh.js";
import { error } from "./logger.js";
import { recordAiCreditUsage } from "./billing.js";
import { brandBannerDiscountCanSave, readBrandBannerEligible, resolveBrandBannerDiscount } from "./brand_banner_discount.js";
import { listPriceCostUsd, parkTtsUsage, polarEventCostUsd } from "./tts/tts_provider_cost.js";
import TtsUsagePending from "../schemas/tts_usage_pending.schema.js";
import type { AiUsageContextInput, AiUsageReceiptDetails, AiUsageResourceType } from "./ai_usage_event.js";
import type { TtsProviderCost } from "../server/services/tts/tts_provider.interface.js";

/**
 * TTS character to credit conversion rates: the fixed price streamers pay, in AI credits (1 credit =
 * $0.00001). It deliberately does not follow the provider's price; the event's `_cost` carries what the
 * provider really charged (see `utils/tts/tts_provider_cost.ts`), so a promotion changes our cost, not
 * the streamer's price.
 */
const TTS_CREDITS_PER_CHARACTER: Record<string, number> = {
  kokoro: 15, // Standard voice: one credit per 15 characters, rounded up; keeps speaking after exhaustion
  minimax: 5, // Quality voice (MiniMax Speech 2.8 Turbo): one credit per 5 characters, rounded up
  fish: 1.5, // AI Voices: 1.5 credits per character
};

function generateTimeLeftToNextMonthInSeconds(): number {
  const now = new Date();
  const dayOfMonth = now.getDate();
  const timeLeft = 30 - dayOfMonth;
  return (
    timeLeft * 24 * 3600 -
    now.getHours() * 3600 -
    now.getMinutes() * 60 -
    now.getSeconds()
  );
}

export interface TtsUsageTrackOptions {
  channelID: string;
  streamer: {
    polar_sh_customer_id?: string;
    plan_tier?: string;
  };
  provider: "fish" | "kokoro" | "minimax";
  characters: number;
  text: string;
  requireDurableUsage?: boolean;
  /** Verified original Bits for one DimaFX play. Never comes from a viewer's request. */
  dimafxBits?: number;
  /** From the synthesis result: what the provider will charge us (`kokoro-82m/self-hosted`: nothing). */
  providerCost?: TtsProviderCost;
  usage?: {
    entryId?: string;
    requestId?: string;
    source?: string;
    resourceType?: AiUsageResourceType;
    resourceId?: string;
    /** Requester, voice and model for our own receipt; never sent to Polar. */
    receipt?: AiUsageReceiptDetails;
  };
}

export interface TtsUsageResult {
  characters: number;
  creditsConsumed: number;
  /** The credit price in cents. Our price, not the provider cost Polar's `_cost` carries. */
  polarshCost: number;
  /** The credit price in USD, for display. Our price, not the provider cost Polar's `_cost` carries. */
  costUsd: number;
}

/**
 * Calculate TTS usage based on character count
 * Returns the usage metrics for tracking
 */
export function calculateTtsUsage(
  provider: string,
  characters: number,
): TtsUsageResult {
  const ratio = TTS_CREDITS_PER_CHARACTER[provider] ?? 100;
  const creditsConsumed = ratio > 0
    ? provider === "fish"
      ? Math.ceil(characters * ratio)
      : Math.ceil(characters / ratio)
    : 0;

  // The credit price in cents: 1000 credits = 1 cent.
  const polarshCost = creditsConsumed / 1000;
  // The credit price in USD: 1 credit = $0.00001.
  const costUsd = creditsConsumed * 0.00001;

  return {
    characters,
    creditsConsumed,
    polarshCost: Math.round(polarshCost * 100000) / 100000,
    costUsd: Math.round(costUsd * 100000) / 100000,
  };
}

/** DimaFX covers only this speech line, never grants a wallet balance. */
export function dimafxFishCoverage(characters: number, bits = 0) {
  const fundedBits = Number.isSafeInteger(bits) && bits >= 5 && bits <= 10000 ? bits : 0;
  const grossCredits = calculateTtsUsage('fish', characters).creditsConsumed;
  const coveredCredits = Math.min(grossCredits, Math.floor(fundedBits / 5) * 800);
  return { fundedBits, grossCredits, coveredCredits, netCredits: grossCredits - coveredCredits,
    estimatedDeveloperRevenueUsd: fundedBits / 500 };
}

/**
 * Track TTS usage in Dragonfly cache and send to Polar.sh
 */
export async function trackTtsUsage(
  options: TtsUsageTrackOptions,
): Promise<TtsUsageResult> {
  const { channelID, streamer, characters, usage: usageContext } = options;
  // Callers normalize providers; anything else is the Standard voice (Piper's old lines included).
  const provider: TtsUsageTrackOptions["provider"] = options.provider === "fish"
    ? "fish"
    : options.provider === "minimax"
      ? "minimax"
      : "kokoro";

  const usage = calculateTtsUsage(provider, characters);
  const grossCredits = usage.creditsConsumed;
  if (provider === 'fish' && usageContext?.source === 'dimafx' && options.dimafxBits) {
    const { netCredits } = dimafxFishCoverage(characters, options.dimafxBits);
    usage.creditsConsumed = netCredits;
    usage.polarshCost = netCredits / 1000;
    usage.costUsd = netCredits / 100000;
  }

  const cacheClient = await getDragonflyClient("Messages");

  try {
    // Track in Dragonfly by provider
    await cacheClient.hIncrBy(
      `${channelID}:tts:usage`,
      `${provider}_characters`,
      characters,
    );
    await cacheClient.hIncrBy(
      `${channelID}:tts:usage`,
      `${provider}_credits`,
      usage.creditsConsumed,
    );
    await cacheClient.hIncrBy(
      `${channelID}:tts:usage`,
      `${provider}_cost`,
      Math.round(usage.costUsd * 100000),
    );
    await cacheClient.expire(
      `${channelID}:tts:usage`,
      generateTimeLeftToNextMonthInSeconds(),
    );

    // Track total as well
    await cacheClient.hIncrBy(
      `${channelID}:tts:usage`,
      "total_characters",
      characters,
    );
    await cacheClient.hIncrBy(
      `${channelID}:tts:usage`,
      "total_credits",
      usage.creditsConsumed,
    );
  } catch (err) {
    await error(
      {
        function: "trackTtsUsage",
        error: err instanceof Error ? err.message : String(err),
        channelID,
        provider,
        characters,
      },
      { channelId: channelID, destination: "both" },
    );
  }

  // Send to Polar.sh for billing
  if (streamer?.polar_sh_customer_id && grossCredits > 0) {
    const customerId = streamer.polar_sh_customer_id;
    // One id for the local debit, the Polar event and the receipt, also when the line waits for its cost.
    const entryId = usageContext?.entryId || `aiu_${randomUUID()}`;
    const cost = options.providerCost ?? { backend: provider, bytes: Buffer.byteLength(options.text, "utf8") };
    // The logo banner discount is decided now, when the line was spoken, on what the streamer pays after any
    // DimaFX coverage. The discounted credits are debited (now or when parked) and sent as preapplied, so the
    // worker that sends a parked line later never discounts it again. Growth keeps the list price
    // (`usage.creditsConsumed`). A price the rounded-up discount cannot lower needs no lookup.
    const eligible = brandBannerDiscountCanSave(usage.creditsConsumed) && await readBrandBannerEligible(channelID, cacheClient);
    const charge = resolveBrandBannerDiscount(usage.creditsConsumed, { mode: "apply", eligible });
    const event: TtsUsageEvent = {
      customerId,
      channelID,
      entryId,
      provider,
      credits: charge.credits,
      ...(charge.listCredits !== undefined ? { listCredits: charge.listCredits } : {}),
      characters,
      usage: {
        requestId: usageContext?.requestId,
        source: usageContext?.source,
        provider,
        quantity: characters,
        unit: "characters",
        resourceType: usageContext?.resourceType,
        resourceId: usageContext?.resourceId,
        // The receipt names the model that really spoke; Polar's event keeps its shape.
        receipt: { ...usageContext?.receipt, ...(options.providerCost ? { model: options.providerCost.backend } : {}) },
      },
    };

    // OpenRouter reports the charge only some seconds later: the line waits for it with its credits
    // already taken locally, and the `tts-usage` worker sends the event.
    // A line our own Kokoro server spoke has no generation id and costs nothing.
    if (cost.generationId) {
      try {
        await parkTtsUsage({
          insert: (row) => TtsUsagePending.create(row),
          debit: (id, credits, externalId) => credits > 0 ? recordAiCreditUsage(id, credits, externalId) : Promise.resolve(false),
        }, {
          entryId, channelID, customerId, provider, backend: cost.backend, generationId: cost.generationId,
          bytes: cost.bytes, characters, credits: event.credits, usage: event.usage,
          ...(event.listCredits !== undefined ? { listCredits: event.listCredits } : {}),
        });
        return usage;
      } catch (err) {
        // Sending it now is safe even if the row did get stored: Polar and the local debit dedupe by entry.
        await error({ function: "trackTtsUsage", error: "Could not park voice usage; sending it with the list price",
          err: err instanceof Error ? err.message : String(err), channelID, provider }, { channelId: channelID, destination: "both" });
      }
    }

    const providerCostUsd = listPriceCostUsd(provider, cost.backend, cost.bytes);
    const polarCostUsd = polarEventCostUsd(provider, cost.backend, characters, providerCostUsd);
    const ingestion = await sendTtsUsageEvent(event, providerCostUsd, polarCostUsd);
    // A DimaFX play paid for by a durable event must still play during a temporary Polar flush outage.
    const queuedPlay = options.usage?.source === 'dimafx' && ingestion.queued === true;
    if (options.requireDurableUsage && ingestion.error && !queuedPlay) throw new Error('TTS usage recording unavailable');
  }

  return usage;
}

export interface TtsUsageEvent {
  customerId: string;
  channelID: string;
  entryId: string;
  provider: TtsUsageTrackOptions["provider"];
  /** What the streamer pays: our fixed price per character, after the logo banner discount when it applied. */
  credits: number;
  /** The price before the logo banner discount; only on lines it lowered. */
  listCredits?: number;
  characters: number;
  usage: AiUsageContextInput;
}

/**
 * Sends one voice line's `ai_usage` event: `_cost` is the real provider charge in cents (what we
 * paid), `cost` is the USD usage figure (normally equal to `providerCostUsd`, or the reference USD
 * rate for Token Plan providers whose `_cost` stays 0), and `credits` is the fixed price the streamer
 * pays. The receipt gets the real provider cost.
 */
export function sendTtsUsageEvent(
  event: TtsUsageEvent,
  providerCostUsd: number,
  polarCostUsd = providerCostUsd,
) {
  return ingestPolarSHEvent({
    customerId: event.customerId,
    channelID: event.channelID,
    cost: polarCostUsd,
    ...(polarCostUsd !== providerCostUsd ? { providerCost: providerCostUsd } : {}),
    credits: event.credits,
    characters: event.characters,
    reason: `tts_${event.provider}`,
    // The durable path projects the idempotent debit locally before trying
    // Polar and retains the exact event for replay when Polar is unavailable.
    mode: "batch",
    // `credits` already carry any logo banner discount; billing only labels it, never discounts it again.
    discount: { mode: "preapplied", listCredits: event.listCredits ?? event.credits },
    externalId: event.entryId,
    usage: { ...event.usage, receipt: { ...event.usage.receipt, costUsd: providerCostUsd } },
  });
}
