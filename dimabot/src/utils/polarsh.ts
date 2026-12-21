import { Polar } from "@polar-sh/sdk";
import { randomUUID } from "node:crypto";
import { getDragonflyClient } from "./databases/dragonfly.database.js";
import { error, info } from "./logger.js";
import { recordAiCreditUsage } from "./billing.js";
import {
  createAiUsageContext,
  enrichPolarUsageMetadata,
  type AiUsageContext,
  type AiUsageContextInput,
  type PolarUsageMetadataShape,
} from "./ai_usage_event.js";
import { buildQueuedAiUsageReceipt, enqueueAiUsageReceipt } from "./ai_usage_ledger.js";
import {
  brandBannerDiscountMetadata,
  resolveBrandBannerDiscount,
  type BrandBannerDiscountInput,
} from "./brand_banner_discount.js";

const INGEST_LOCK_PREFIX = "locks:polar-ingest:";
const INGEST_LOCK_TTL_MS = 8000;
const INGEST_LOCK_MAX_WAIT_MS = 2500;
const INGEST_LOCK_RETRY_MS = 350;

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

let polarshClient: Polar | null = null;

export async function getPolarShClient(caller: string): Promise<Polar> {
  if (polarshClient) return polarshClient;

  if (!process.env.POLARSH_OAT) {
    throw new Error("POLARSH_OAT is not set");
  }

  polarshClient = new Polar({
    accessToken: process.env.POLARSH_OAT,
  });

  info(
    { message: `PolarSH client initialized for ${caller}` },
    { destination: "console" },
  );

  return polarshClient;
}

/**
 * The readable `cost` metadata field is USD. A provider cost is stored exactly as the provider reported it;
 * a price that arrives in cents (generic branch) is converted, rounded to 1e-10 against float noise.
 */
const centsToUsd = (cents: number) => Math.round(cents * 1e8) / 1e10;

interface LLMMetadata {
  model: string;
  usage: {
    prompt_tokens: number;
    completion_tokens: number;
    total_tokens: number;
  };
}

interface IngestPolarSHEventOptions {
  customerId: string;
  channelID?: string;
  /** Stable caller-provided ID used by Polar to deduplicate retries. */
  externalId?: string;
  /**
   * LLM and TTS (`llm` or `credits` set): what the provider charged us in USD, as OpenRouter reports it;
   * the event stores it as is in `cost` (USD) and ×100 as cents in `_cost`. Otherwise a price in cents
   * (credits = cost × 1000), stored in `cost` as USD.
   */
  cost: number;
  /**
   * Optional override for `_cost.amount` (in USD, converted to cents) on TTS (`credits` set) events
   * when the real per-call provider charge differs from `cost` (for example a Token Plan subscription
   * where `_cost.amount` stays 0 while `cost` records the reference USD rate). Defaults to `cost`.
   */
  providerCost?: number;
  reason: string;
  llm?: LLMMetadata;
  /**
   * Fixed-price usage (TTS): the credits charged, which do not follow the provider cost. Without it,
   * credits are the cost: cents × 1000.
   */
  credits?: number;
  /** For TTS/audio services - number of characters processed */
  characters?: number;
  mode?: "immediate" | "batch" | "cache";
  /**
   * `false` reports the cost with zero credits: the AI-credits meter (sum of `credits`) and the
   * local balance are untouched, while the USD cost stays on the event for tracking. Default true.
   */
  chargeCredits?: boolean;
  /**
   * The logo banner discount (`utils/brand_banner_discount.ts`). Required so every caller decides:
   * `{ mode: 'apply', eligible }` when billing computes the credits here (eligibility read when the work
   * happened), `{ mode: 'preapplied', listCredits }` when `credits` is already discounted (parked voice lines),
   * `NO_BRAND_BANNER_DISCOUNT` for charges that never get it. `_cost`, LLM and voice `cost` never change; on the
   * generic branch `cost` is our price, so it follows the discounted credits.
   */
  discount: BrandBannerDiscountInput;
  /** Descriptive receipt metadata. It does not affect pricing or credits. */
  usage?: AiUsageContextInput;
  /**
   * Batch/cache modes: called once the event is in the durable queue and the local balance shows the charge
   * (recordAiCreditUsage confirmed the debit), before Polar is called. Not called when the local debit did not
   * happen. Errors it throws are ignored.
   */
  onProjected?: () => Promise<void> | void;
}

async function runProjectedHook(hook: IngestPolarSHEventOptions["onProjected"]): Promise<void> {
  if (!hook) return;
  try {
    await hook();
  } catch {
    // The caller's bookkeeping must never fail or delay billing.
  }
}

interface IngestPolarSHEventResponse {
  error: boolean;
  message?: string;
  details?: any;
  /**
   * Batch/cache modes: the event is in the durable queue and projected locally, so a later flush sends it
   * even when this call reports an error (e.g. Polar was down). Absent when nothing was queued.
   */
  queued?: boolean;
}

interface GrantPolarAiCreditsOptions {
  customerId: string;
  channelID?: string;
  credits: number;
  reason: string;
  adminLogin?: string;
  externalId?: string;
  source?: string;
}

interface AccountingMetadata extends Record<string, any> {
  cost: number;
  currency: string;
  credits: number;
  reason: string;
  characters?: number;
  _cost?: {
    amount: number;
    currency: string;
  };
  _llm?: {
    vendor: string;
    model: string;
    inputTokens: number;
    outputTokens: number;
    totalTokens: number;
  };
  /** Present only when the logo banner discount saved at least one credit. */
  discount?: "brand_banner";
  discount_bps?: number;
  /** The credits before the discount. */
  credits_list?: number;
}

interface EventData {
  name: string;
  customerId: string;
  externalId: string;
  metadata: AccountingMetadata & PolarUsageMetadataShape;
}

/**
 * What the provider reported it charged for one OpenRouter call, in USD, for the usage receipt: the
 * prompt and completion split, else the single upstream figure, else `usage.cost`. Null when it reported
 * none, so a missing cost never reads as free. Credits are still computed by each caller as before.
 */
export function providerReportedCostUsd(usage: unknown): number | null {
  const record = (value: unknown) => value && typeof value === "object" ? value as Record<string, unknown> : {};
  const amount = (value: unknown) => typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
  const reported = record(usage), details = record(reported.cost_details);
  const prompt = amount(details.upstream_inference_prompt_cost);
  const completion = amount(details.upstream_inference_completions_cost);
  if (prompt !== null || completion !== null) return Math.round(((prompt ?? 0) + (completion ?? 0)) * 1e12) / 1e12;
  return amount(details.upstream_inference_cost) ?? amount(reported.cost);
}

/**
 * The provider cost stored on the usage receipt, in USD. Callers that hold the provider's usage pass it
 * as `explicit` (see `providerReportedCostUsd`); null there means unknown. Otherwise the Polar `cost`
 * field (USD) of an LLM event is the provider cost; voice events pass theirs explicitly
 * (`sendTtsUsageEvent`), and on the generic branch `cost` is our price, not a provider cost. A zero LLM
 * cost is how a missing provider figure looks, so it is stored as unknown.
 */
export function receiptCostUsd(metadata: Pick<AccountingMetadata, "cost" | "_llm">, explicit?: number | null): number | null {
  if (explicit !== undefined) {
    return typeof explicit === "number" && Number.isFinite(explicit) && explicit >= 0 ? explicit : null;
  }
  if (!metadata._llm) return null;
  const usd = Number(metadata.cost);
  return Number.isFinite(usd) && usd > 0 ? usd : null;
}

async function projectAcceptedUsage(
  cache: DragonflyClient,
  eventData: EventData,
  context: AiUsageContext,
  channelID?: string,
): Promise<boolean> {
  const debited = await recordAiCreditUsage(channelID || "", eventData.metadata.credits, eventData.externalId, cache);
  if (channelID) {
    try {
      await enqueueAiUsageReceipt(cache, buildQueuedAiUsageReceipt({
        channelID,
        customerId: eventData.customerId,
        context,
        credits: eventData.metadata.credits,
        ...(eventData.metadata.discount ? { discount: eventData.metadata.discount, listCredits: eventData.metadata.credits_list } : {}),
        costUsd: receiptCostUsd(eventData.metadata, context.receipt?.costUsd),
      }));
    } catch (err) {
      await error({
        function: "projectAcceptedUsage",
        error: err instanceof Error ? err.message : String(err),
      }, { channelId: channelID, destination: "both" });
    }
  }
  return debited;
}

/**
 * The ingest response is { inserted, duplicates } — there is no `error` field
 * (HTTP failures throw instead). An ingest is only complete when every event
 * we sent was actually stored (or deduplicated because it was already stored).
 */
function isIngestComplete(result: unknown, expectedCount: number): boolean {
  const r = result as { inserted?: unknown; duplicates?: unknown } | null | undefined;
  const inserted = typeof r?.inserted === "number" ? r.inserted : 0;
  const duplicates = typeof r?.duplicates === "number" ? r.duplicates : 0;
  return inserted + duplicates >= expectedCount;
}

type DragonflyClient = Awaited<ReturnType<typeof getDragonflyClient>>;

async function acquireIngestLock(cache: DragonflyClient, lockKey: string): Promise<string | null> {
  const lockValue = randomUUID();
  const deadline = Date.now() + INGEST_LOCK_MAX_WAIT_MS;

  do {
    const result = await cache.set(lockKey, lockValue, { NX: true, PX: INGEST_LOCK_TTL_MS });
    if (result === "OK") return lockValue;
    await sleep(INGEST_LOCK_RETRY_MS);
  } while (Date.now() < deadline);

  return null;
}

async function releaseIngestLock(cache: DragonflyClient, lockKey: string, lockValue: string): Promise<void> {
  try {
    const current = await cache.get(lockKey);
    if (current === lockValue) {
      await cache.del(lockKey);
    }
  } catch {
    // Lock expires on its own (PX TTL); nothing else to do.
  }
}

/**
 * Pending events used to be stored as a single JSON-array string. The queue is
 * now a Redis list (atomic RPUSH/LTRIM, no read-modify-write races), so migrate
 * the legacy format on first access.
 */
async function migrateLegacyQueueIfNeeded(cache: DragonflyClient, cacheKey: string): Promise<void> {
  const keyType = await cache.type(cacheKey);
  if (keyType !== "string") return;

  const stored = await cache.get(cacheKey);
  let legacy: EventData[] = [];
  try {
    legacy = stored ? (JSON.parse(stored) as EventData[]) : [];
  } catch {
    legacy = [];
  }

  await cache.del(cacheKey);
  if (legacy.length > 0) {
    await cache.rPush(cacheKey, legacy.map((event) => JSON.stringify(event)));
  }
}

async function queueEvent(cache: DragonflyClient, cacheKey: string, eventData: EventData): Promise<void> {
  await migrateLegacyQueueIfNeeded(cache, cacheKey);
  await cache.rPush(cacheKey, JSON.stringify(eventData));
}

/**
 * Sends everything in a channel's durable queue in one ingest. The caller holds the channel's ingest lock.
 * HTTP failures throw; an incomplete ingest leaves the queue intact so a later flush re-sends it.
 */
async function flushQueuedEvents(
  cacheClient: DragonflyClient,
  cacheKey: string,
  channelID: string | undefined,
): Promise<IngestPolarSHEventResponse> {
  const pendingRaw = await cacheClient.lRange(cacheKey, 0, -1);
  if (pendingRaw.length === 0) {
    return { error: false };
  }

  const events: EventData[] = [];
  for (const raw of pendingRaw) {
    try {
      events.push(JSON.parse(raw) as EventData);
    } catch {
      // Skip malformed queue entries; they are removed by the trim below.
    }
  }

  if (events.length === 0) {
    await cacheClient.del(cacheKey);
    return { error: false };
  }

  const polarshClientInstance = await getPolarShClient(
    "ingestPolarSHEvent batch/cache mode",
  );

  const ingestResult = (await polarshClientInstance.events.ingest({
    events,
  })) as any;

  if (!isIngestComplete(ingestResult, events.length)) {
    // Queue is left intact so a later event re-sends everything.
    await error(
      {
        function: "ingestPolarSHEvent",
        error: "PolarSH ingest incomplete",
        expected: events.length,
        ingestResult,
      },
      { channelId: channelID, destination: "both" },
    );
    return {
      error: true,
      message: "PolarSH ingest incomplete",
      details: ingestResult,
    };
  }

  // Remove exactly the events we sent; events queued during the ingest survive.
  await cacheClient.lTrim(cacheKey, pendingRaw.length, -1);
  return { error: false };
}

/**
 * Sends a channel's durably queued events now. Normally the channel's next usage event flushes them; a
 * caller that must not wait for one (the `tts-usage` worker after a Polar outage) calls this. `error: false`
 * means every event that was queued when it started is in Polar.
 */
export async function flushPolarSHEventQueue(channelID: string): Promise<IngestPolarSHEventResponse> {
  try {
    const cacheClient = await getDragonflyClient("PolarSH");
    const lockKey = `${INGEST_LOCK_PREFIX}${channelID}`;
    const lockValue = await acquireIngestLock(cacheClient, lockKey);
    if (!lockValue) return { error: true, message: "Polar flush already in progress" };
    try {
      const cacheKey = `twitch:${channelID}:ai:polarshevent`;
      await migrateLegacyQueueIfNeeded(cacheClient, cacheKey);
      return await flushQueuedEvents(cacheClient, cacheKey, channelID);
    } finally {
      await releaseIngestLock(cacheClient, lockKey, lockValue);
    }
  } catch (err) {
    return { error: true, message: err instanceof Error ? err.message : String(err) };
  }
}

export async function ingestPolarSHEvent(
  options: IngestPolarSHEventOptions,
): Promise<IngestPolarSHEventResponse> {
  const {
    customerId,
    channelID,
    externalId,
    cost,
    providerCost,
    reason,
    llm,
    credits: fixedCredits,
    characters,
    mode = "batch",
    chargeCredits = true,
    discount,
    usage,
    onProjected,
  } = options;

  if (!customerId) {
    return { error: true, message: "customerId is required" };
  }

  if ((mode === "batch" || mode === "cache") && !channelID) {
    return {
      error: true,
      message: "channelID is required for batch/cache modes",
    };
  }

  let queued = false;
  try {
    const cacheClient = await getDragonflyClient("PolarSH");
    const cacheKey = `twitch:${channelID}:ai:polarshevent`;

    const usageContext = createAiUsageContext(reason, {
      ...usage,
      entryId: externalId || usage?.entryId,
      channelID: usage?.channelID || channelID,
      model: usage?.model || llm?.model,
      quantity: usage?.quantity ?? characters ?? llm?.usage?.total_tokens,
      unit: usage?.unit ?? (characters !== undefined ? "characters" : llm ? "tokens" : undefined),
    });
    const resolvedExternalId = usageContext.entryId;

    // Generic branch: `cost` arrives as a price in cents; the event's readable `cost` is USD.
    let accountingMetadata: AccountingMetadata = {
      cost: centsToUsd(cost),
      currency: "usd",
      credits: Math.ceil(cost * 1000),
      reason: reason,
    };

    const eventData: EventData = {
      name: "ai_usage",
      customerId: customerId,
      externalId: resolvedExternalId,
      metadata: enrichPolarUsageMetadata(accountingMetadata, usageContext),
    };

    if (llm) {
      let amountValue = Math.round(cost * 100 * 1e10) / 1e10;
      let amountStr = amountValue.toString();
      if (amountStr.length > 17) {
        amountStr = amountStr.substring(0, 17);
        amountValue = parseFloat(amountStr);
      }

      // Credits = cents × 1000, from the same rounded cents as always.
      let creditCents = Math.round(cost * 100 * 1e8) / 1e8;
      let creditCentsStr = creditCents.toString();
      if (creditCentsStr.length > 12) {
        creditCentsStr = creditCentsStr.substring(0, 12);
        creditCents = parseFloat(creditCentsStr);
      }

      let vendor = "unknown";
      let modelName = llm.model || "unknown";
      if (llm.model) {
        const parts = llm.model.split("/");
        vendor = parts[0] || "unknown";
        const actualModel = parts[1] || llm.model;
        modelName = actualModel.split(":")[0];
      }

      accountingMetadata = {
        _cost: {
          amount: amountValue,
          currency: "usd",
        },
        _llm: {
          vendor: vendor,
          model: modelName,
          inputTokens: llm.usage?.prompt_tokens || 0,
          outputTokens: llm.usage?.completion_tokens || 0,
          totalTokens: llm.usage?.total_tokens || 0,
        },
        cost: cost,
        credits: Math.ceil(creditCents * 1000),
        currency: "usd",
        reason: reason,
      };
    } else if (fixedCredits !== undefined) {
      // TTS: `_cost` is the real provider charge in cents (what Polar's cost dashboards read), `cost`
      // is the USD usage figure; the credits are our fixed price per character.
      const providerCostUsd = providerCost !== undefined && Number.isFinite(providerCost) ? providerCost : cost;
      const cents = Math.round(providerCostUsd * 100 * 1e8) / 1e8;
      accountingMetadata = {
        _cost: {
          amount: cents,
          currency: "usd",
        },
        cost: cost,
        credits: Math.max(0, Math.ceil(fixedCredits)),
        currency: "usd",
        reason: reason,
        characters: characters,
      };
    }

    if (!chargeCredits) accountingMetadata.credits = 0;
    // One place decides the discount; the Polar event, the local debit and the receipt all read these credits.
    const discounted = resolveBrandBannerDiscount(accountingMetadata.credits, discount);
    if (discounted.listCredits !== undefined) {
      accountingMetadata.credits = discounted.credits;
      // Generic branch: `cost` is our price (USD), so it follows the discounted credits (1 credit = $0.00001).
      if (!llm && fixedCredits === undefined) accountingMetadata.cost = centsToUsd(discounted.credits / 1000);
      Object.assign(accountingMetadata, brandBannerDiscountMetadata(discounted));
    }
    eventData.metadata = enrichPolarUsageMetadata(accountingMetadata, usageContext);

    if (mode === "immediate") {
      const polarshClientInstance = await getPolarShClient(
        "ingestPolarSHEvent immediate mode",
      );
      const ingestResult = (await polarshClientInstance.events.ingest({
        events: [eventData],
      })) as any;

      if (!isIngestComplete(ingestResult, 1)) {
        return {
          error: true,
          message: "PolarSH ingest incomplete",
          details: ingestResult,
        };
      }

      await projectAcceptedUsage(cacheClient, eventData, usageContext, channelID);

      return { error: false };
    }

    // Serialize queue mutations + flush per channel. Only one process/container
    // flushes a channel's queue at a time; concurrent callers just queue their
    // event durably and let the next flush carry it.
    const lockKey = `${INGEST_LOCK_PREFIX}${channelID}`;
    const lockValue = await acquireIngestLock(cacheClient, lockKey);

    if (!lockValue) {
      try {
        await queueEvent(cacheClient, cacheKey, eventData);
        queued = true;
        if (await projectAcceptedUsage(cacheClient, eventData, usageContext, channelID)) await runProjectedHook(onProjected);
      } catch (queueErr) {
        await error(
          {
            function: "ingestPolarSHEvent",
            error: "Failed to queue AI event while flush in progress",
            err: queueErr instanceof Error ? queueErr.message : String(queueErr),
          },
          { channelId: channelID, destination: "both" },
        );
        return { error: true, message: "Failed to queue AI event", ...(queued ? { queued } : {}) };
      }
      return { error: false, message: "queued (flush in progress)" };
    }

    try {
      // Durably queue the event BEFORE any network call — a failed or
      // interrupted ingest must never lose it.
      await queueEvent(cacheClient, cacheKey, eventData);
      queued = true;
      if (await projectAcceptedUsage(cacheClient, eventData, usageContext, channelID)) await runProjectedHook(onProjected);

      if (mode === "cache") {
        return { error: false };
      }

      const flushed = await flushQueuedEvents(cacheClient, cacheKey, channelID);
      return flushed.error ? { ...flushed, queued } : flushed;
    } finally {
      await releaseIngestLock(cacheClient, lockKey, lockValue);
    }
  } catch (err) {
    await error(
      {
        function: "ingestPolarSHEvent",
        error: err instanceof Error ? err.message : String(err),
      },
      { channelId: channelID, destination: "both" },
    );
    return {
      error: true,
      message: err instanceof Error ? err.message : String(err),
      ...(queued ? { queued } : {}),
    };
  }
}

export async function grantPolarAiCredits(
  options: GrantPolarAiCreditsOptions,
): Promise<IngestPolarSHEventResponse> {
  const credits = Math.floor(Number(options.credits));

  if (!options.customerId) {
    return { error: true, message: "customerId is required" };
  }

  if (!Number.isFinite(credits) || credits <= 0) {
    return { error: true, message: "credits must be a positive number" };
  }

  try {
    const polarshClientInstance = await getPolarShClient(
      "grantPolarAiCredits",
    );
    const grantSource = String(options.source || "admin_credit_grant").trim().slice(0, 96) || "admin_credit_grant";
    const usageContext = createAiUsageContext(options.reason, {
      entryId: options.externalId,
      requestId: options.externalId,
      entryKind: "adjustment",
      category: "credit_adjustment",
      operation: "grant",
      source: grantSource,
      provider: "polar",
    });
    const metadata: Record<string, any> = enrichPolarUsageMetadata({
      credits: -credits,
      cost: 0,
      currency: "usd",
      reason: options.reason,
      source: grantSource,
      adminLogin: options.adminLogin || "unknown",
    }, usageContext);

    const ingestResult = (await polarshClientInstance.events.ingest({
      events: [
        {
          name: "ai_usage",
          customerId: options.customerId,
          externalId: usageContext.entryId,
          metadata,
        },
      ],
    })) as any;

    if (!isIngestComplete(ingestResult, 1)) {
      return {
        error: true,
        message: "PolarSH grant credits ingest incomplete",
        details: ingestResult,
      };
    }

    if (options.channelID) {
      try {
        const cache = await getDragonflyClient("grantPolarAiCredits");
        await enqueueAiUsageReceipt(cache, buildQueuedAiUsageReceipt({
          channelID: options.channelID,
          customerId: options.customerId,
          context: usageContext,
          credits: -credits,
        }));
      } catch (queueError) {
        await error({
          function: "grantPolarAiCredits.receipt",
          error: queueError instanceof Error ? queueError.message : String(queueError),
        }, { channelId: options.channelID, destination: "both" });
      }
    }

    return { error: false };
  } catch (err) {
    await error(
      {
        function: "grantPolarAiCredits",
        customerId: options.customerId,
        credits,
        error: err instanceof Error ? err.message : String(err),
      },
      { destination: "both" },
    );

    return {
      error: true,
      message: err instanceof Error ? err.message : String(err),
    };
  }
}

export interface PolarNamedEvent {
  /** Any event name except `ai_usage` (that one is the AI-credits meter). */
  name: string;
  customerId: string;
  /** Stable ID; Polar skips duplicates, so retries are safe. */
  externalId: string;
  metadata: Record<string, string | number | boolean>;
}

/**
 * Sends events under their own name, e.g. the site assistant's free `ai_assistant` usage.
 * Unlike `ingestPolarSHEvent` there are no credits, no local credit projection and no usage
 * receipts, so meters that count `ai_usage` never see these events. Throws if Polar fails.
 */
export async function ingestPolarNamedEvents(
  events: PolarNamedEvent[],
): Promise<{ inserted: number; duplicates: number }> {
  if (events.length === 0) return { inserted: 0, duplicates: 0 };
  for (const event of events) {
    if (event.name === "ai_usage" || "credits" in event.metadata) {
      throw new Error("ingestPolarNamedEvents must not send AI credit usage");
    }
    if (!event.name || !event.customerId || !event.externalId) {
      throw new Error("name, customerId and externalId are required");
    }
  }
  const client = await getPolarShClient("ingestPolarNamedEvents");
  const result = (await client.events.ingest({ events })) as { inserted?: number; duplicates?: number };
  if (!isIngestComplete(result, events.length)) {
    throw new Error(`PolarSH ingest incomplete (${result?.inserted ?? 0} inserted, ${result?.duplicates ?? 0} duplicates of ${events.length})`);
  }
  return { inserted: result.inserted ?? 0, duplicates: result.duplicates ?? 0 };
}
