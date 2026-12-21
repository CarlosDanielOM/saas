/**
 * AI Harness - Unified Entry Point
 *
 * A ReAct-style AI harness that uses OpenRouter's tool_calling feature.
 * The AI decides when to use tools (search, AST_PARSER, memory) and the harness
 * executes them, feeding results back to continue the conversation.
 */

import { randomBytes } from "crypto";
import toolsJson from "../tools.json" with { type: "json" };
import TwitchStreamers from "../../../classes/twitch_streamers.class.js";
import {
  ChannelAIPersonalitySchema,
  type IChannelAIPersonality,
} from "../../../schemas/channel_ai_personality.schema.js";
import UsersSchema from "../../../schemas/users.schema.js";
import {
  defaultPersonalityText,
  localizeDefaultPersonality,
  needsOwnerLanguage,
} from "../default_personality.js";
import { formatBadges, type IBadge } from "../../badges.js";
import { getDragonflyClient } from "../../databases/dragonfly.database.js";
import { getAiCredits, isAiCreditsExhausted } from "../../billing.js";
import { ingestPolarSHEvent, providerReportedCostUsd } from "../../polarsh.js";
import { readBrandBannerEligible } from "../../brand_banner_discount.js";
import { usageActorFromChatTags, type AiUsageActor } from "../../ai_usage_event.js";
import { newAiGrowthTally, recordAiRequested, recordAiAnswered, tallyAiUsage, type AiGrowthTally } from "../../growth_producers.js";
import { constructChatSystemMessages } from "../prompts.ai.js";
import { mergeChatHistories, type ChatContextMessage } from "../chat_context.js";
import { MODELS, TOKEN_LIMITS, selectChatModel } from "../constants.js";
import { createFetchWithRetry } from "../fetch.utils.js";
import {
  executeTool,
  getToolDefinitions,
  type ToolContext,
  type ToolResult,
} from "../tools/index.js";
import { error, debug } from "../../logger.js";
import {
  retrieveSemanticChatContext,
  getSemanticMemoryLimitForTier,
} from "../../qdrant/functions/chat_logs/retrieve_chat_context.qdrant.js";
import { retrieveChannelMemoryContext } from "../../qdrant/functions/memory/retrieve_memory_context.qdrant.js";
import {
  getKnownUserMemoryContext,
  recordChannelMemoryUsage,
  validateChannelMemoryContext,
} from "../memory/memory.service.js";
import type { ChatMemoryContext } from "../prompts.ai.js";
import { getAIStreamContext } from "../stream_context.ai.js";
import { getChannelEmoteNames } from "../emote_context.ai.js";

const OPENROUTER_TIMEOUT = 30000;
/** `${channelID}:chatbot:response:last` is a debugging copy that nothing reads back. */
export const LAST_RESPONSE_DEBUG_TTL_SECONDS = 7 * 24 * 60 * 60;
const fetchWithRetry = createFetchWithRetry({
  timeout: OPENROUTER_TIMEOUT,
  retries: 3,
});

// ============================================================================
// UUID v7 GENERATOR
// ============================================================================

/**
 * Generates a UUIDv7 (timestamp-ordered UUID) for tracing
 */
function generateUUIDv7(): string {
  const now = Date.now();
  const timestampHex = now.toString(16).padStart(12, "0");

  // Generate random bytes for the non-timestamp parts
  const random1 = randomBytes(5).toString("hex");
  const random2 = randomBytes(6).toString("hex");

  // Format: tttttttt-tttt-7xxx-xxxx-xxxxxxxxxxxx
  // timestamp (8 hex) - timestamp (4 hex) - version 7 (1 hex) + random (3 hex) - random (4 hex) - random (12 hex)
  return `${timestampHex.slice(0, 8)}-${timestampHex.slice(8, 12)}-7${random1.slice(0, 3)}-${random1.slice(3, 7)}-${random2}`;
}

// ============================================================================
// TYPE DEFINITIONS
// ============================================================================

// Re-exported from tools for convenience
export type { SearchResult, SearchToolResult } from "../tools/search.tool.js";

export interface IAIDecision {
  action: "respond" | "search" | "code";
  query?: string;
  request?: string;
}

export interface IToolContext {
  name: string;
  context: any;
}

export interface ISearchResult {
  title: string;
  url: string;
  content: string;
  score: number;
}

export interface IStreamerData {
  user_id?: string;
  name?: string;
  plan_tier?: "free" | "premium" | "pro";
  polar_sh_customer_id?: string;
  bot_token?: string;
  [key: string]: any;
}

export interface IChatHistoryMessage {
  role?: 'user' | 'assistant';
  sourceMessageId?: string;
  timestamp: number;
  badges?: string;
  username: string;
  message: string;
}

export type ISemanticChatHistoryItem = ChatContextMessage;

export interface IChatMessageTags {
  badges: IBadge[];
  chatter_user_name?: string;
  chatter_user_login?: string;
  username?: string;
  /**
   * Serialized resolved identity of the requesting chatter (level + role
   * tags), threaded by the message handler so LLM AST tools retain the real
   * chatter's authority (TAG_PERMISSION_SYSTEM.md §2.4).
   */
  identity?: {
    level: number;
    tags: string[];
  };
  [key: string]: any;
}

export interface IRouterResponse {
  error: boolean;
  message?: string;
  status?: number;
  type?: string;
}

export interface AIHarnessOptions {
  /** Commands remain available when mention-based chat replies are disabled. */
  invocation?: 'chat' | 'command' | 'pet';
  /** Authenticated desktop context is constructed only by the server. */
  desktop?: { signal: AbortSignal; usageRequestId: string; assertCurrent: () => Promise<void>; runOperation: <T>(id: string, kind: string, task: () => Promise<T>) => Promise<T> };
  pet?: { name: string; language: string; maxReplyLength: number; persona: { prompt: string; rules: string[]; [key: string]: unknown }; signal: AbortSignal; usageRequestId: string; trustedChatMessage?: string; allowActions: boolean; moodInstruction?: string; assertCurrent?: () => Promise<void> };
  channelID: string;
  message: string;
  streamer: IStreamerData;
  history?: IChatHistoryMessage[];
  threadHistory?: IChatHistoryMessage[];
  tags?: IChatMessageTags;
  options?: Record<string, any>[];
  /** Skip tool definitions entirely (e.g. system-generated announcements). */
  disableTools?: boolean;
}

interface IUsageData {
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  cost_details?: {
    upstream_inference_prompt_cost?: number;
    upstream_inference_completions_cost?: number;
  };
}

interface IOpenRouterMessage {
  role: "system" | "user" | "assistant" | "tool";
  content?: string;
  name?: string;
  tool_call_id?: string;
  tool_calls?: Array<{
    id: string;
    type: string;
    function: {
      name: string;
      arguments: string;
    };
  }>;
}

interface IOpenRouterResponse {
  choices?: Array<{
    message?: IOpenRouterMessage;
    finish_reason?: string;
  }>;
  usage?: IUsageData;
  error?: boolean;
  message?: string;
  status?: number;
}

interface ToolCall {
  id: string;
  name: string;
  arguments: any;
}

// ============================================================================
// ERROR EXTRACTION HELPERS
// ============================================================================

/**
 * OpenRouter error response can come in different formats:
 * 1. { error: true, message: "string", status: number } - custom format from some routes
 * 2. { error: { message: "string", type: "string", code: "string" } } - OpenRouter standard error
 * 3. { message: "string", status: number } - top-level error
 */
interface OpenRouterErrorResponse {
  error?: boolean | { message?: string; type?: string; code?: string };
  message?: string;
  status?: number;
}

export interface ExtractedError {
  message: string;
  type?: string;
  code?: string;
  status?: number;
}

export function extractOpenRouterError(data: unknown): ExtractedError {
  const result: ExtractedError = { message: "Unknown error" };

  if (!data || typeof data !== "object") {
    return result;
  }

  const d = data as Record<string, unknown>;

  // Handle case 1: { error: true, message: "string", status: number }
  if (d.error === true && typeof d.message === "string") {
    result.message = d.message;
    result.status = typeof d.status === "number" ? d.status : undefined;
    return result;
  }

  // Handle case 2: { error: { message, type, code } } - OpenRouter standard error
  if (d.error && typeof d.error === "object") {
    const errorObj = d.error as Record<string, unknown>;
    result.message =
      typeof errorObj.message === "string" ? errorObj.message : result.message;
    result.type = typeof errorObj.type === "string" ? errorObj.type : undefined;
    result.code = typeof errorObj.code === "string" ? errorObj.code : undefined;
    return result;
  }

  // Handle case 3: { message: "string", status: number }
  if (typeof d.message === "string") {
    result.message = d.message;
    result.status = typeof d.status === "number" ? d.status : undefined;
  }

  return result;
}

// ============================================================================
// HELPER FUNCTIONS
// ============================================================================

function getTokenLimit(model: string): number {
  return (
    TOKEN_LIMITS[model as keyof typeof TOKEN_LIMITS] || TOKEN_LIMITS.default
  );
}

function generateTimeLeftToNextMonthInSeconds(): number {
  const now = new Date();
  const dayOfMonth = now.getDate();
  const timeLeft = 30 - dayOfMonth;

  const timeLeftInSeconds =
    timeLeft * 24 * 3600 -
    now.getHours() * 3600 -
    now.getMinutes() * 60 -
    now.getSeconds() -
    now.getMilliseconds();

  return Math.max(timeLeftInSeconds, 3600);
}

// ============================================================================
// SEMANTIC CHAT HISTORY HELPERS
// ============================================================================

/**
 * Get the effective semantic history limit based on tier and user preference
 */
function getEffectiveSemanticLimit(
  planTier: string | undefined,
  userLimit: number | null | undefined,
): number {
  const defaultLimit = getSemanticMemoryLimitForTier(planTier || "free");
  const effectiveLimit = userLimit ?? defaultLimit;
  return Math.min(effectiveLimit, 30); // Cap at 30 (user's future UI max)
}

/**
 * Background chat budget (live + semantic), separate from direct thread turns.
 */
function getBackgroundHistoryLimitForTier(planTier: string | undefined): number {
  if (planTier === "pro") return 100;
  if (planTier === "premium") return 35;
  return 15;
}

function getMemoryContextLimitsForTier(planTier: string | undefined): {
  channel: number;
  currentUser: number;
} {
  if (planTier === "pro") return { channel: 6, currentUser: 5 };
  if (planTier === "premium") return { channel: 4, currentUser: 3 };
  return { channel: 2, currentUser: 2 };
}


// TwitchStreamers only projects the account and plan. Share in-flight lookups
// and cache even unset preferences briefly, independently of the 3h personality.
type OwnerLanguage = IChannelAIPersonality["language"];
const ownerLanguages = new Map<string, { expiresAt: number; value: Promise<OwnerLanguage> }>();
const OWNER_LANGUAGE_TTL_MS = 60_000;
const MAX_OWNER_LANGUAGES = 2_000;

async function readOwnerLanguage(channelID: string): Promise<OwnerLanguage> {
  try {
    const owner = await UsersSchema.findOne({
      accounts: { $elemMatch: { type: "twitch", id: channelID } },
    }).select("language").lean();
    return owner?.language ?? null;
  } catch {
    // A missing preference must not prevent a reply from cached personality data.
    return null;
  }
}

function getOwnerLanguage(channelID: string): Promise<OwnerLanguage> {
  const cached = ownerLanguages.get(channelID);
  if (cached && cached.expiresAt > Date.now()) return cached.value;

  ownerLanguages.delete(channelID);
  if (ownerLanguages.size >= MAX_OWNER_LANGUAGES) {
    ownerLanguages.delete(ownerLanguages.keys().next().value!);
  }
  const value = readOwnerLanguage(channelID);
  ownerLanguages.set(channelID, { expiresAt: Date.now() + OWNER_LANGUAGE_TTL_MS, value });
  return value;
}

export async function getChannelPersonality(
  channelID: string,
): Promise<IChannelAIPersonality> {
  const cacheClient = await getDragonflyClient("Messages");
  const key = `twitch:${channelID}:chatbot:personality`;
  const cached = await cacheClient.get(key);
  let doc: IChannelAIPersonality | null = cached ? JSON.parse(cached) : null;
  if (!doc) {
    const stored = await ChannelAIPersonalitySchema.findOne({ channelID });
    if (stored) {
      doc = stored.toObject?.() ?? stored;
      await cacheClient.setEx(key, 10800, JSON.stringify(doc));
    }
  }
  if (doc) {
    const language = needsOwnerLanguage(doc) ? await getOwnerLanguage(channelID) : null;
    return localizeDefaultPersonality(doc, language);
  }

  const streamer = await TwitchStreamers.getTwitchAccountById(channelID);
  const channel = streamer?.name || "Unknown";
  const language = await getOwnerLanguage(channelID);
  const contextWindow =
    streamer?.plan_tier === "pro"
      ? 35
      : streamer?.plan_tier === "premium"
        ? 15
        : 7;

  const newPersonality = await ChannelAIPersonalitySchema.create({
    channelID,
    channel,
    contextWindow,
    personality: defaultPersonalityText(channel, language),
    rules: ["Be respectful and friendly with users"],
    knownUsers: [
      {
        username: "cdom201",
        description: "Creator, Owner and Developer of you, bot",
        relationship: "professional",
        lastInteraction: new Date(),
      },
    ],
  });

  if (!newPersonality) {
    return getDefaultPersonality(channelID, channel, language);
  }

  const created = newPersonality.toObject?.() ?? newPersonality;
  await cacheClient.setEx(key, 10800, JSON.stringify(created));
  await debug(
    {
      message: "[AI Harness] Created default channel personality",
      channelID,
      channel,
      planTier: streamer?.plan_tier || "free",
      contextWindow,
    },
    { channelId: channelID, destination: "both" },
  );
  return localizeDefaultPersonality(created, language);
}

// ============================================================================
// DEFAULT PERSONALITY FALLBACK
// ============================================================================

function getDefaultPersonality(
  channelID: string,
  channel: string,
  language: OwnerLanguage,
): IChannelAIPersonality {
  return {
    _id: undefined as any,
    channelID,
    channel,
    enabled: true,
    streamSummariesEnabled: true,
    recommendationsEnabled: true,
    profiles: [],
    activeProfileId: "",
    personality: defaultPersonalityText(channel, language),
    personaMode: "original",
    personaReference: "",
    tonePreset: "balanced",
    language: null,
    voiceProfile: {
      tone: "friendly and playful",
      cadence: "short and dynamic",
      style: "chat-native and expressive",
      catchphrases: [],
    },
    learningConfig: {
      enabled: true,
      autoConfirmEnabled: true,
      autoConfirmThreshold: 0.82,
      minMessageLength: 12,
      maxPendingMemories: 250,
      maxConfirmedMemories: 2000,
      postStreamSummaryEnabled: true,
      weeklyMaintenanceEnabled: true,
      monthlyMaintenanceEnabled: true,
      autoApplyCreates: true,
      autoApplyEdits: true,
      autoApplyArchives: true,
      autoApplyPermanentDeletes: true,
      summaryMinDurationMinutes: 20,
      summaryMinChatMessages: 30,
      createMinConfidence: 0.72,
      editMinConfidence: 0.74,
      archiveMinConfidence: 0.8,
      deleteMinConfidence: 0.88,
      maxActionsPerRun: 20,
      maxDeletesPerRun: 5,
      minMemoryAgeDaysForDelete: 30,
      minUnusedDaysForDelete: 21,
      semanticChatHistoryEnabled: true,
      semanticChatHistoryLimit: null,
      semanticChatHistoryPrimaryMinScore: 0.75,
      semanticChatHistoryFallbackMinScore: 0.69,
    },
    memoryPolicy: {
      prioritizeRecentChat: true,
      allowSensitiveMemories: false,
      allowUserPreferenceMemories: true,
      allowRunningJokes: true,
    },
    rules: ["Be respectful and friendly with users"],
    knownUsers: [
      {
        username: "cdom201",
        description: "Creator, Owner and Developer of you, bot",
        relationship: "professional",
        lastInteraction: new Date(),
      },
    ],
    contextWindow: 3,
    createdAt: new Date(),
    updatedAt: new Date(),
  };
}

// ============================================================================
// OPENROUTER API CALL
// ============================================================================

async function callOpenRouter(
  model: string,
  messages: IOpenRouterMessage[],
  tools: any[],
  channelID: string,
  streamer: IStreamerData,
  maxTokens: number | undefined,
  sessionId: string,
  traceId: string,
  extraOptions: Record<string, any> = {},
  transport: { signal?: AbortSignal; singleAttempt?: boolean } = {},
): Promise<IOpenRouterResponse> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    Authorization: `Bearer ${process.env.OPENROUTER_API_KEY}`,
    "HTTP-Referer": "https://domdimabot.com",
    "X-OpenRouter-Title": "DomDimaBot",
    "X-OpenRouter-Description":
      "DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.",
    "X-Trace-ID": traceId,
    "X-OpenRouter-Categories": "general-chat, roleplay",
  };

  const body: any = {
    model,
    messages,
    tools,
    max_tokens: maxTokens,
    user: `${channelID}`,
    usage: {
      include: true,
    },
    session_id: sessionId,
    trace: {
      trace_id: traceId,
    },
    ...extraOptions,
  };

  debug(
    {
      message: "[AI Harness] Calling OpenRouter",
      sessionId,
      traceId,
      model,
      messageCount: messages.length,
      toolCount: tools.length,
    },
    { channelId: channelID, destination: "console" },
  );

  const response = await (transport.singleAttempt ? fetch : fetchWithRetry)(
    "https://openrouter.ai/api/v1/chat/completions",
    {
      method: "POST",
      headers,
      body: JSON.stringify(body),
      ...(transport.singleAttempt ? { signal: transport.signal ? AbortSignal.any([transport.signal, AbortSignal.timeout(30_000)]) : AbortSignal.timeout(30_000) } : {}),
    },
  );

  // Check for HTTP errors before parsing JSON
  if (!response.ok) {
    const errorText = await response.text();
    await error(
      {
        function: "callOpenRouter",
        error: "OpenRouter HTTP error",
        status: response.status,
        statusText: response.statusText,
        errorBody: errorText,
        model,
        channelId: channelID,
      },
      { channelId: channelID, destination: "both" },
    );

    return {
      error: true,
      message: `OpenRouter API error: ${response.status} ${response.statusText}`,
      status: response.status,
    } as unknown as IOpenRouterResponse;
  }

  const data: IOpenRouterResponse = await response.json();
  return data;
}

// ============================================================================
// DSML TOOL-CALL RECOVERY
// ============================================================================
// Some providers (notably DeepSeek upstreams) return tool calls as raw DSML
// markup inside message.content instead of the structured tool_calls field:
//   <｜DSML｜tool_calls><｜DSML｜invoke name="X">
//   <｜DSML｜parameter name="y" string="true">value</｜DSML｜parameter>
//   </｜DSML｜invoke></｜DSML｜tool_calls>
// Without recovery this markup leaks into chat as the bot's reply.

const DSML_TOOL_CALLS_MARKER = "<｜DSML｜tool_calls>";

/**
 * Removes DSML tool-call markup from assistant text. The block is always the
 * tail of the message; anything before it is the model's actual reply.
 * Returns '' when the message was only a tool call.
 */
function stripDsmlMarkup(content: string): string {
  const markerIndex = content.indexOf(DSML_TOOL_CALLS_MARKER);
  const withoutBlock =
    markerIndex === -1 ? content : content.slice(0, markerIndex);
  // Drop any stray DSML tags left over from truncated generations.
  return withoutBlock.replace(/<\/?｜DSML｜[^>]*>?/g, "").trim();
}

/**
 * Converts DSML tool-call markup into the structured tool_calls shape the
 * harness already knows how to execute. Tolerant of truncated output
 * (missing closing tags). Returns null when no usable invoke is found.
 */
function recoverDsmlToolCalls(
  content: string,
): IOpenRouterMessage["tool_calls"] | null {
  const invokePattern =
    /<｜DSML｜invoke name="([^"]+)"\s*>([\s\S]*?)(?:<\/｜DSML｜invoke>|$)/g;
  const parameterPattern =
    /<｜DSML｜parameter name="([^"]+)" string="(true|false)"\s*>([\s\S]*?)(?:<\/｜DSML｜parameter>|$)/g;

  const recovered: NonNullable<IOpenRouterMessage["tool_calls"]> = [];
  let invokeMatch: RegExpExecArray | null;
  let recoveredIndex = 0;

  while ((invokeMatch = invokePattern.exec(content)) !== null) {
    const name = invokeMatch[1];
    const body = invokeMatch[2];
    const args: Record<string, unknown> = {};

    let paramMatch: RegExpExecArray | null;
    parameterPattern.lastIndex = 0;
    while ((paramMatch = parameterPattern.exec(body)) !== null) {
      const [, paramName, isString, rawValue] = paramMatch;
      const value = rawValue.trim();
      if (isString === "true") {
        args[paramName] = value;
      } else if (value === "true" || value === "false") {
        args[paramName] = value === "true";
      } else if (value !== "" && !Number.isNaN(Number(value))) {
        args[paramName] = Number(value);
      } else {
        args[paramName] = value;
      }
    }

    recovered.push({
      id: `dsml_${Date.now()}_${recoveredIndex++}`,
      type: "function",
      function: { name, arguments: JSON.stringify(args) },
    });
  }

  return recovered.length > 0 ? recovered : null;
}

// ============================================================================
// TRACK USAGE
// ============================================================================

async function trackUsage(
  channelID: string,
  streamer: IStreamerData,
  usageData: IUsageData | undefined,
  model: string,
  reason: string,
  requestId: string,
  parentRequestId: string,
  policy: {
    source?: string; awaitIngest?: boolean; actor?: AiUsageActor; growth?: AiGrowthTally;
    /** The logo banner discount, read once when the turn started and shared by every round (never rejects). */
    brandBanner?: Promise<boolean>;
  } = {},
): Promise<void> {
  if (!usageData || !channelID) return;
  // Growth only counts what this call bills below (credits only when there is a Polar customer to charge).
  tallyAiUsage(policy.growth, usageData, !!streamer?.polar_sh_customer_id);

  const cacheClient = await getDragonflyClient("Messages");

  try {
    await cacheClient.hIncrBy(
      `${channelID}:chatbot:usage`,
      "total_tokens",
      usageData.total_tokens || 0,
    );
    await cacheClient.hIncrBy(
      `${channelID}:chatbot:usage`,
      "prompt_tokens",
      usageData.prompt_tokens || 0,
    );
    await cacheClient.hIncrBy(
      `${channelID}:chatbot:usage`,
      "completion_tokens",
      usageData.completion_tokens || 0,
    );
    await cacheClient.expire(
      `${channelID}:chatbot:usage`,
      generateTimeLeftToNextMonthInSeconds(),
    );
  } catch (cacheError) {
    await error(
      {
        function: "trackUsage",
        error: "Cache error tracking AI usage",
        err:
          cacheError instanceof Error ? cacheError.message : String(cacheError),
      },
      { channelId: channelID, destination: "both" },
    );
  }

  const actualCost =
    (usageData?.cost_details?.upstream_inference_prompt_cost || 0) +
    (usageData?.cost_details?.upstream_inference_completions_cost || 0);

  if (streamer?.polar_sh_customer_id) {
    const ingestion = ingestPolarSHEvent({
      customerId: streamer.polar_sh_customer_id,
      channelID: channelID,
      cost: actualCost,
      reason,
      llm: {
        model,
        usage: usageData,
      },
      mode: "batch",
      discount: { mode: "apply", eligible: policy.brandBanner ? await policy.brandBanner : false },
      usage: {
        requestId,
        parentRequestId,
        source: policy.source ?? "chat",
        provider: "openrouter",
        resourceType: "llm_generation",
        receipt: { actor: policy.actor, costUsd: providerReportedCostUsd(usageData) },
      },
      ...(policy.awaitIngest ? { externalId: requestId } : {}),
    });
    if (policy.awaitIngest && (await ingestion).error) throw new Error('AI usage recording unavailable');
  }
}

// ============================================================================
// MAIN HARNESS
// ============================================================================

/** One-off text generation with caller-owned instructions and no channel chat settings or tools. */
export async function generateStandaloneText(
  streamer: IStreamerData,
  messages: Array<{ role: 'system' | 'user'; content: string }>,
  reason: string,
  options: { model?: string; maxTokens?: number | null; signal?: AbortSignal; singleAttempt?: boolean; usageRequestId?: string; verifyCredits?: boolean; usageSource?: string } = {},
): Promise<IRouterResponse> {
  const channelID = streamer.user_id;
  if (!channelID) return { error: true, message: 'Channel context unavailable' };

  try {
    const cache = await getDragonflyClient('StandaloneAI');
    // The logo banner discount is decided when the work starts (never rejects; false on any error).
    const brandBanner = readBrandBannerEligible(channelID, cache);
    options.signal?.throwIfAborted();
    const isExhausted = await isAiCreditsExhausted(channelID, cache) ||
      (options.verifyCredits === true && (await getAiCredits({ plan_tier: streamer.plan_tier ?? 'free', polar_sh_customer_id: streamer.polar_sh_customer_id ?? '' }, channelID, { requireVerified: true, signal: options.signal })).status !== 'available');
    const model = options.model ?? selectChatModel(streamer, isExhausted);
    const sessionID = generateUUIDv7();
    const traceID = options.usageRequestId ?? generateUUIDv7();
    // A null limit leaves the output budget to the provider, including reasoning.
    const maxTokens = options.maxTokens === null ? undefined
      : options.maxTokens ?? Math.min(getTokenLimit(model), 2048);
    const data = await callOpenRouter(model, messages, [], channelID, streamer,
      maxTokens, sessionID, traceID, {}, options);
    if (data.error) {
      const extracted = extractOpenRouterError(data);
      return { error: true, message: extracted.message, status: extracted.status, type: extracted.type };
    }

    await trackUsage(channelID, streamer, data.usage, model, reason, traceID, sessionID, { source: options.usageSource, awaitIngest: !!options.usageRequestId, brandBanner });
    // Ignore unsolicited tool calls; only return text, stripping any DSML tool markup.
    const content = data.choices?.[0]?.message?.content;
    return { error: false, message: typeof content === 'string' ? stripDsmlMarkup(content) : '' };
  } catch (err) {
    await error({ function: 'generateStandaloneText', reason,
      error: err instanceof Error ? err.message : String(err) }, { channelId: channelID, destination: 'both' });
    return { error: true, message: 'AI generation unavailable' };
  }
}

const MAX_TOOL_CALLS = 5; // Prevent infinite loops

/**
 * Main entry point for AI chat with tool capabilities.
 * Uses OpenRouter's tool_calling feature to let the AI decide when to use tools.
 */
export async function chat(
  options: AIHarnessOptions,
): Promise<IRouterResponse> {
  const {
    channelID,
    message,
    streamer,
    history = [],
    threadHistory = [],
    tags = { badges: [] },
    options: extraOptions = [],
    disableTools = false,
    invocation = 'chat',
    pet,
    desktop,
  } = options;
  const signal = desktop?.signal ?? pet?.signal;
  const usageId = desktop?.usageRequestId ?? pet?.usageRequestId;
  const assertCurrent = desktop?.assertCurrent ?? pet?.assertCurrent;
  const operation = <T>(id: string, kind: string, task: () => Promise<T>): Promise<T> =>
    desktop ? desktop.runOperation(id, kind, task) : task();

  const cacheClient = await getDragonflyClient("Messages");
  // The logo banner discount is decided once, when the turn starts, and carried to every billed round.
  const brandBanner = readBrandBannerEligible(channelID, cacheClient);

  // Check if user has exhausted AI credits
  signal?.throwIfAborted();
  const isExhausted = await isAiCreditsExhausted(channelID, cacheClient) || !!(pet && (await getAiCredits({ plan_tier: streamer.plan_tier ?? 'free', polar_sh_customer_id: streamer.polar_sh_customer_id ?? '' }, channelID, { requireVerified: true, signal: pet.signal })).status !== 'available');

  // Get streamer and personality data
  const streamerData = await TwitchStreamers.getTwitchAccountById(channelID);
  const effectivePersonality = await getChannelPersonality(channelID);

  if (invocation === 'chat' && effectivePersonality.enabled === false) {
    return {
      error: true,
      message: "AI chat responses are disabled for this channel",
    };
  }

  // Select model based on streamer tier
  const selectedModel = selectChatModel(streamer, isExhausted);
  const maxTokens = (pet || desktop) ? Math.min(getTokenLimit(selectedModel), 1024) : getTokenLimit(selectedModel);

  // Generate tracing IDs for this conversation
  const sessionId = generateUUIDv7();
  const traceId = generateUUIDv7();
  // Billed provider calls of this request, reported to growth once it answers.
  const growthTally = newAiGrowthTally();
  let requested = false;

  // Build user context from EventSub message structure
  const { formattedBadges } = await formatBadges({
    badges: tags?.badges || [],
  });
  const userContext = {
    username:
      tags?.username ||
      tags?.chatter_user_name ||
      tags?.chatter_user_login ||
      "Anonymous",
    userID: String(tags?.chatter_user_id || tags?.userID || tags?.id || ""),
    badges: formattedBadges,
  };
  // The chatter who asked (the streamer on desktop turns), for the usage receipts of every round.
  const usageActor = usageActorFromChatTags(tags);

  // Build chat history context (live/recent messages from Redis)
  const liveHistory: ISemanticChatHistoryItem[] = history.map((msg) => ({
    source: "live" as const,
    timestamp: msg.timestamp,
    badges: msg.badges || "",
    username: msg.username,
    message: msg.message,
  }));

  // Build the direct conversation thread with the current user (mini-thread)
  const threadItems: ISemanticChatHistoryItem[] = threadHistory.map((msg) => ({
    role: msg.role,
    sourceMessageId: msg.sourceMessageId,
    source: "thread" as const,
    timestamp: msg.timestamp,
    badges: msg.badges || "",
    username: msg.username,
    message: msg.message,
  }));

  // Check if semantic chat history is enabled
  const semanticEnabled =
    effectivePersonality?.learningConfig?.semanticChatHistoryEnabled ?? true;
  let semanticHistory: ISemanticChatHistoryItem[] = [];

  if (semanticEnabled) {
    const effectiveLimit = getEffectiveSemanticLimit(
      streamer?.plan_tier,
      effectivePersonality?.learningConfig?.semanticChatHistoryLimit ?? null,
    );

    try {
      const semanticResult = await retrieveSemanticChatContext({
        channelID,
        query: message, // Use the current message as the search query
        limit: effectiveLimit,
        primaryMinScore:
          effectivePersonality?.learningConfig
            ?.semanticChatHistoryPrimaryMinScore ?? 0.75,
        fallbackMinScore:
          effectivePersonality?.learningConfig
            ?.semanticChatHistoryFallbackMinScore ?? 0.69,
      });

      if (!semanticResult.error && semanticResult.items.length > 0) {
        semanticHistory = semanticResult.items.map((item) => ({
          source: "semantic" as const,
          timestamp: item.timestamp,
          badges: "",
          username: item.username,
          message: item.message,
          relevanceScore: item.score,
        }));

        await debug(
          {
            message: "[AI Harness] Semantic chat history retrieved",
            channelID,
            semanticCount: semanticHistory.length,
            liveCount: liveHistory.length,
          },
          { channelId: channelID, destination: "console" },
        );
      }
    } catch (semanticError) {
      // Don't fail the whole request if semantic retrieval fails
      await error(
        {
          function: "chat.semanticRetrieval",
          error:
            semanticError instanceof Error
              ? semanticError.message
              : String(semanticError),
          channelID,
        },
        { channelId: channelID, destination: "both" },
      );
    }
  }

  const memoryLimits = getMemoryContextLimitsForTier(streamer?.plan_tier);
  const memoryPolicy = effectivePersonality.memoryPolicy;
  const effectiveMemoryPolicy = {
    allowSensitiveMemories: memoryPolicy?.allowSensitiveMemories ?? false,
    allowUserPreferenceMemories:
      memoryPolicy?.allowUserPreferenceMemories ?? true,
    allowRunningJokes: memoryPolicy?.allowRunningJokes ?? true,
  };
  let memoryContext: ChatMemoryContext = {
    channelMemories: [],
    currentUserFacts: [],
  };

  try {
    const [channelMemoryResult, currentUserFacts] = await Promise.all([
      retrieveChannelMemoryContext({
        channelID,
        query: message,
        limit: memoryLimits.channel,
        subjectScope: 'any',
      }),
      memoryPolicy?.allowUserPreferenceMemories === false
        ? Promise.resolve([])
        : getKnownUserMemoryContext({
            channelID,
            userID: userContext.userID,
            limit: memoryLimits.currentUser,
            allowSensitiveMemories:
              effectiveMemoryPolicy.allowSensitiveMemories,
          }),
    ]);

    if (!channelMemoryResult.error) {
      const validatedMemories = await validateChannelMemoryContext({
        channelID,
        candidates: channelMemoryResult.items.map((item) => ({
          memory_id: item.memory_id,
          score: item.score,
        })),
        limit: memoryLimits.channel,
        policy: effectiveMemoryPolicy,
      });
      memoryContext.channelMemories = validatedMemories
        .map((item) => ({
          memoryID: item.memory_id,
          type: item.memory_type,
          summary: item.summary,
          subjectUsername: item.subjectUsername,
          relevanceScore: item.score,
        }));
    }

    memoryContext.currentUserFacts = currentUserFacts.map((item) => ({
      memoryID: item.memory_id,
      type: item.memory_type,
      summary: item.summary,
    }));

    const memoryIDs = [
      ...memoryContext.channelMemories,
      ...memoryContext.currentUserFacts,
    ].map((item) => item.memoryID);
    void recordChannelMemoryUsage(channelID, memoryIDs);

    await debug(
      {
        message: "[AI Harness] Confirmed memory context retrieved",
        channelID,
        channelMemoryCount: memoryContext.channelMemories.length,
        currentUserFactCount: memoryContext.currentUserFacts.length,
      },
      { channelId: channelID, destination: "console" },
    );
  } catch (memoryError) {
    await error(
      {
        function: "chat.memoryRetrieval",
        error:
          memoryError instanceof Error
            ? memoryError.message
            : String(memoryError),
        channelID,
      },
      { channelId: channelID, destination: "both" },
    );
  }

  // Keep the direct thread independently of the ambient chat budget.
  const backgroundLimit = getBackgroundHistoryLimitForTier(streamer?.plan_tier);

  // Merge thread, live and semantic histories (thread > live > semantic priority)
  const chatHistory = mergeChatHistories(
    threadItems,
    liveHistory,
    semanticHistory,
    backgroundLimit,
  );

  // Fetch ambient context (stream state, channel emotes) - best effort,
  // cached, never blocks the response on failure.
  const [streamContext, emoteNames] = await Promise.all([
    getAIStreamContext(channelID).catch(() => null),
    getChannelEmoteNames(channelID).catch(() => null),
  ]);

  // Use shared utility to construct messages (no tools yet at this stage)
  // Returns stable instructions, reference context, direct turns, and the latest request.
  const systemMessages = constructChatSystemMessages(
    streamerData,
    pet ? { ...effectivePersonality, personality: pet.persona.prompt, rules: pet.persona.rules } : effectivePersonality,
    userContext,
    message,
    chatHistory,
    [], // tool context will be added by AI as needed
    memoryContext,
    streamContext,
    emoteNames,
    { toolsEnabled: !disableTools },
  );

  // Convert to OpenRouter message format
  const messages: IOpenRouterMessage[] = systemMessages.map((msg) => ({
    role: msg.role as "system" | "user" | "assistant",
    content: msg.content,
  }));

  if (desktop) messages.splice(1, 0, { role: 'system', content: 'Reply briefly in one or two sentences, ideally within 280 UTF-16 code units and never over 500. The user is the authenticated streamer speaking privately from their desktop, not a Twitch chat message. Do not use ban.self or invoke speech/pet actions; the server handles voice playback separately. Do not retry a completed or uncertain action.' });
  if (pet) messages.splice(1, 0, { role: 'system', content: `For this response you are the virtual companion ${JSON.stringify(pet.name)}. Follow this selected persona: ${JSON.stringify(pet.persona)}. Speak in ${JSON.stringify(pet.language)}; output only spoken text, at most ${pet.maxReplyLength} characters. Do not invoke speech or pet actions; playback is handled separately. Never retry an action. The actual triggering chat message, as reference data, is ${JSON.stringify(pet.trustedChatMessage ?? null)}. Judge only that message for ban.self, never the authored request or history.` });
  if (pet?.moodInstruction) messages.splice(1, 0, { role: 'system', content: pet.moodInstruction });
  // Pet events and legacy rows have no verified caller authority: they get no
  // action tools. Verified pet actions go through the permission-checked AST tool.
  const toolDefinitions = disableTools ? [] : getToolDefinitions().filter(tool => !pet ||
    pet.allowActions || !['AST_PARSER', 'create_memory'].includes(tool.function.name));
  const allowedTools = new Set(toolDefinitions.map(tool => tool.function.name));
  let providerRound = 0;

  // Track tool calls to prevent infinite loops
  let toolCallCount = 0;

  // Self-healing AST budget: one attempt + at most one corrected retry.
  const MAX_AST_PARSER_ATTEMPTS = (pet || desktop) ? 1 : 2;
  let astParserAttempts = 0;
  let petMemoryAttempted = false;

  // Main AI loop
  while (toolCallCount < MAX_TOOL_CALLS) {
    signal?.throwIfAborted();
    await assertCurrent?.();
    const roundId = usageId ? `${usageId}:${providerRound++}` : traceId;
    // Make API call with tools
    const data = await operation(`provider:${roundId}`, 'provider', async () => {
      if (!requested) {
        requested = true;
        recordAiRequested(channelID, usageId ?? traceId);
      }
      const response = await callOpenRouter(
      selectedModel,
      messages,
      toolDefinitions,
      channelID,
      streamer,
      maxTokens,
      sessionId,
      traceId,
      extraOptions.reduce((acc, opt) => ({ ...acc, ...opt }), {}),
      signal ? { signal, singleAttempt: true } : {},
      );
      if (desktop && response.usage) {
        const assistant = response.choices?.[0]?.message;
        const structured = !!assistant?.tool_calls?.length;
        const dsml = typeof assistant?.content === 'string' && assistant.content.includes(DSML_TOOL_CALLS_MARKER)
          && !!recoverDsmlToolCalls(assistant.content);
        const reason = !disableTools && (structured || dsml) ? 'harness_tools' : 'harness_end';
        // Account the known provider result before completing its receipt. This
        // survives turn cancellation or owner-fence loss after the paid result.
        await operation(`billing:${roundId}`, 'billing', () => trackUsage(channelID, streamer, response.usage!, selectedModel,
          reason, roundId, usageId ?? sessionId, { source: 'oauth_desktop', awaitIngest: true, actor: usageActor, growth: growthTally, brandBanner }));
      }
      return response;
    });

    // Handle API errors
    if (data.error) {
      const extractedError = extractOpenRouterError(data);
      await error(
        {
          function: "aiHarness",
          error: "OpenRouter API error",
          openRouterResponse: data,
          extractedError,
          sessionId,
          traceId,
          model: selectedModel,
          channelId: channelID,
        },
        { channelId: channelID, destination: "both" },
      );

      return {
        error: true,
        message: extractedError.message || "API error occurred",
        status: extractedError.status || data.status,
        type: extractedError.type || extractedError.code || "api_error",
      };
    }

    const choice = data.choices?.[0];
    const assistantMessage = choice?.message;

    // DSML fallback: some providers return tool calls as markup inside
    // content instead of the structured tool_calls field. Recover them into
    // real tool calls when possible; otherwise strip the markup so it never
    // leaks into chat as the bot's reply.
    if (
      assistantMessage &&
      !(assistantMessage.tool_calls && assistantMessage.tool_calls.length > 0) &&
      typeof assistantMessage.content === "string" &&
      assistantMessage.content.includes(DSML_TOOL_CALLS_MARKER)
    ) {
      const recoveredCalls = recoverDsmlToolCalls(assistantMessage.content);
      const cleanedContent = stripDsmlMarkup(assistantMessage.content);
      if (recoveredCalls) {
        debug(
          {
            message: "[AI Harness] Recovered DSML tool calls from content",
            toolCalls: recoveredCalls.map((call) => call.function.name),
            sessionId,
            traceId,
          },
          { channelId: channelID, destination: "console" },
        );
        assistantMessage.tool_calls = recoveredCalls;
        assistantMessage.content = cleanedContent || undefined;
      } else {
        debug(
          {
            message: "[AI Harness] Stripped unparseable DSML markup from content",
            sessionId,
            traceId,
          },
          { channelId: channelID, destination: "console" },
        );
        assistantMessage.content = cleanedContent;
      }
    }

    // Providers may return unsolicited calls even when no tools were offered.
    const hasToolCalls =
      !disableTools && assistantMessage?.tool_calls && assistantMessage.tool_calls.length > 0;

    // Track usage with appropriate reason based on whether AI called tools
    if (data.usage && !desktop) {
      const reason = hasToolCalls ? "harness_tools" : "harness_end";
      await operation(`billing:${roundId}`, 'billing', () => trackUsage(channelID, streamer, data.usage!, selectedModel, reason, roundId, usageId ?? sessionId, { ...(usageId ? { source: desktop ? "oauth_desktop" : "pet", awaitIngest: true } : {}), actor: usageActor, growth: growthTally, brandBanner }));
    }

    // No tool calls - return the response
    if (!hasToolCalls) {
      const content = assistantMessage?.content || "";

      // Store last response for debugging. Nothing reads it back, so it expires: the cache server only
      // evicts keys that have a TTL (Valkey volatile-lru).
      if (channelID) {
        await cacheClient.set(
          `${channelID}:chatbot:response:last`,
          JSON.stringify({
            messageData: { content },
            usageData: data.usage,
            model: selectedModel,
            timestamp: new Date().toISOString(),
          }),
          { EX: LAST_RESPONSE_DEBUG_TTL_SECONDS },
        );
      }

      recordAiAnswered(channelID, usageId ?? traceId, growthTally);
      return {
        error: false,
        message: content,
      };
    }

    // Process tool calls
    const toolCalls: ToolCall[] = assistantMessage!.tool_calls!.map((tc) => ({
      id: tc.id,
      name: tc.function.name,
      arguments: JSON.parse(tc.function.arguments),
    }));

    debug(
      {
        message: "[AI Harness] AI requested tool calls",
        toolCalls: toolCalls.map((tc) => tc.name),
        sessionId,
        traceId,
      },
      { channelId: channelID, destination: "console" },
    );

    // Add assistant's tool call message to conversation
    messages.push(assistantMessage);

    // Execute each tool and add results
    for (const toolCall of toolCalls) {
      toolCallCount++;

      if (toolCallCount >= MAX_TOOL_CALLS) {
        debug(
          {
            message: "[AI Harness] Max tool calls reached, stopping",
            sessionId,
            traceId,
          },
          { channelId: channelID, destination: "console" },
        );
        break;
      }

      signal?.throwIfAborted();
      await assertCurrent?.();
      const command = typeof toolCall.arguments?.command === 'string' ? toolCall.arguments.command.trim() : '';
      const rawArgument = pet?.trustedChatMessage?.match(/^![a-z0-9_]+\s+([\s\S]+)$/i)?.[1]?.trim();
      const petUnsafeAst = pet && toolCall.name === 'AST_PARSER' && (!command || /[$%*(){}]/.test(command) || /^(?:tts(?:\.|\s|$)|pet\.)/i.test(command) || (/^ban\.self(?:\s|$)/i.test(command) && pet.trustedChatMessage !== message && rawArgument !== message.trim()));
      const desktopUnsafeAst = desktop && toolCall.name === 'AST_PARSER' && /(?:^|\$\()\s*(?:ban\.self(?:\s|\)|$)|tts(?:\.|\s|\)|$)|pet\.)/i.test(command);
      const duplicateMemory = pet && toolCall.name === 'create_memory' && petMemoryAttempted;
      if (pet && toolCall.name === 'create_memory') petMemoryAttempted = true;
      // A tool that was not offered for this request never runs, whoever asks (chat, pet or desktop).
      if (!allowedTools.has(toolCall.name) || petUnsafeAst || desktopUnsafeAst || duplicateMemory) {
        messages.push({ role: 'tool', tool_call_id: toolCall.id, content: JSON.stringify({ success: false, error: 'Tool or action unavailable for this request' }) });
        continue;
      }
      const toolContext: ToolContext = {
        channelID,
        streamer: streamerData || streamer,
        username: userContext.username,
        userID: userContext.userID,
        tags,
        origin: desktop ? 'oauth_desktop' : undefined,
      };

      // Enforce the AST self-healing budget: initial attempt + one retry.
      // Beyond that, refuse to execute and tell the model to respond instead.
      if (toolCall.name === "AST_PARSER") {
        astParserAttempts++;
        if (astParserAttempts > MAX_AST_PARSER_ATTEMPTS) {
          messages.push({
            role: "tool",
            tool_call_id: toolCall.id,
            content: JSON.stringify({
              success: false,
              error:
                "AST command attempts exhausted for this turn. Do not retry the AST_PARSER tool again. Respond to the user normally and explain the action could not be completed.",
            }),
          });
          debug(
            {
              message: "[AI Harness] AST_PARSER budget exhausted, refusing retry",
              sessionId,
              traceId,
              attempts: astParserAttempts,
            },
            { channelId: channelID, destination: "console" },
          );
          continue;
        }
      }

      const result = await operation(`tool:${toolCallCount}`, `tool:${toolCall.name}`, () => executeTool(
        toolCall.name,
        toolCall.arguments,
        toolContext,
      ));

      // Add tool result to messages
      const toolResultMessage: IOpenRouterMessage = {
        role: "tool",
        tool_call_id: toolCall.id,
        content: JSON.stringify(result),
      };

      messages.push(toolResultMessage);

      debug(
        {
          message: "[AI Harness] Tool executed",
          toolName: toolCall.name,
          success: result.success,
          sessionId,
          traceId,
        },
        { channelId: channelID, destination: "console" },
      );
    }

    // If we hit max tool calls, break and return what we have
    if (toolCallCount >= MAX_TOOL_CALLS) {
      break;
    }
  }

  // Made too many tool calls - return an error or continue without tools
  debug(
    {
      message: "[AI Harness] Max tool calls exceeded, making final request",
      sessionId,
      traceId,
    },
    { channelId: channelID, destination: "console" },
  );

  // Make one final call without tools to get a response
  signal?.throwIfAborted();
  const finalRoundId = usageId ? `${usageId}:${providerRound++}` : traceId;
  const finalData = await operation(`provider:${finalRoundId}`, 'provider', async () => {
    const response = await callOpenRouter(
    selectedModel,
    messages,
    [], // no tools
    channelID,
    streamer,
    maxTokens,
    sessionId,
    traceId,
    {}, signal ? { signal, singleAttempt: true } : {},
    );
    if (desktop && response.usage) await operation(`billing:${finalRoundId}`, 'billing', () => trackUsage(
      channelID, streamer, response.usage!, selectedModel, 'harness_end', finalRoundId, usageId ?? sessionId,
      { source: 'oauth_desktop', awaitIngest: true, actor: usageActor, growth: growthTally, brandBanner }));
    return response;
  });

  if (finalData.error) {
    const extractedError = extractOpenRouterError(finalData);
    await error(
      {
        function: "aiHarness.final",
        error: "OpenRouter API error after tool execution",
        openRouterResponse: finalData,
        extractedError,
        sessionId,
        traceId,
        model: selectedModel,
        channelId: channelID,
      },
      { channelId: channelID, destination: "both" },
    );

    return {
      error: true,
      message: extractedError.message || "AI error after tool execution",
      status: extractedError.status || finalData.status,
    };
  }

  const finalContent = stripDsmlMarkup(
    finalData.choices?.[0]?.message?.content || "",
  );

  // Track final usage
  if (finalData.usage && !desktop) {
    await operation(`billing:${finalRoundId}`, 'billing', () => trackUsage(
      channelID,
      streamer,
      finalData.usage!,
      selectedModel,
      "harness_end",
      finalRoundId,
      usageId ?? sessionId,
      { ...(usageId ? { source: desktop ? "oauth_desktop" : "pet", awaitIngest: true } : {}), actor: usageActor, growth: growthTally, brandBanner },
    ));
  }

  recordAiAnswered(channelID, usageId ?? traceId, growthTally);
  return {
    error: false,
    message: finalContent,
  };
}

// ============================================================================
// EXPORTS
// ============================================================================

export { MODELS, TOKEN_LIMITS };
