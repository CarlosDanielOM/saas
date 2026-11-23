import { detectLanguage } from "../../../ai/openrouter/embeddings.ai.js";
import { generateEmbedding } from "../../../ai/lfm2_embeddings/index.js";
import { getQdrantConnection } from "../../../databases/qdrant.database.js";
import { debug, error } from "../../../logger.js";
import { recordSemanticMemoryMetric } from "../../../observability/bot_runtime_metrics.js";
import { hybridSearch, type IHybridCandidate } from "../hybrid_search.qdrant.js";

const COLLECTION_NAME = "twitch_chat_logs";
const DEFAULT_PRIMARY_MIN_SCORE = 0.75;
const DEFAULT_FALLBACK_MIN_SCORE = 0.69;

export interface ISemanticChatContextParams {
  channelID: string;
  query: string;
  limit: number;
  primaryMinScore?: number;
  fallbackMinScore?: number;
}

export interface ISemanticChatItem {
  /** Cosine score of the meaning search; thresholds and metrics use it. */
  score: number;
  /** Reciprocal Rank Fusion of meaning and keyword ranks; ordering only. */
  fused_score?: number;
  /** The message also matched the query's words (BM25). */
  keyword_match?: boolean;
  channel_id: string;
  username: string;
  user_id: string;
  message: string;
  timestamp: number;
  language?: string;
}

export interface ISemanticPassResult {
  pass: "high" | "fallback";
  threshold: number;
  rawMatches: number;
  keptMatches: number;
}

export interface ISemanticChatContextResult {
  error: boolean;
  message?: string;
  items: ISemanticChatItem[];
  selectedPass: "high" | "fallback" | "none";
  passResults: ISemanticPassResult[];
}

export function getSemanticMemoryLimitForTier(planTier: string): number {
  if (planTier === "pro") return 15;
  if (planTier === "premium") return 6;
  return 3;
}

function parseSemanticMemory(candidate: IHybridCandidate): ISemanticChatItem | null {
  const payload = candidate.payload || {};
  const message = String(payload.message || "").trim();
  const channelId = String(payload.channel_id || "").trim();

  if (!message || !channelId) {
    return null;
  }

  return {
    score: candidate.cosine,
    fused_score: candidate.fusedScore,
    keyword_match: candidate.keywordRank !== undefined,
    channel_id: channelId,
    username: String(payload.username || "unknown"),
    user_id: String(payload.user_id || "unknown"),
    message,
    timestamp: Number(payload.timestamp || 0),
    language: payload.language ? String(payload.language) : undefined,
  };
}

/**
 * One pass: candidates whose cosine reaches the threshold, in fused (RRF) order, one per message
 * text, at most `limit`. Ties keep the newer message.
 */
export function selectChatPass(
  channelID: string,
  candidates: IHybridCandidate[],
  threshold: number,
  limit: number,
): { raw: number; items: ISemanticChatItem[] } {
  const parsed = candidates
    .filter((candidate) => candidate.cosine >= threshold)
    .map(parseSemanticMemory)
    .filter((item): item is ISemanticChatItem => item !== null && item.channel_id === channelID)
    .sort((a, b) =>
      (b.fused_score ?? 0) - (a.fused_score ?? 0) ||
      b.score - a.score ||
      b.timestamp - a.timestamp);

  const uniqueByMessage = new Map<string, ISemanticChatItem>();
  for (const item of parsed) {
    if (item.message.length < 3) continue;
    if (!uniqueByMessage.has(item.message)) {
      uniqueByMessage.set(item.message, item);
    }
  }

  return { raw: parsed.length, items: Array.from(uniqueByMessage.values()).slice(0, limit) };
}

export async function retrieveSemanticChatContext(
  params: ISemanticChatContextParams,
): Promise<ISemanticChatContextResult> {
  const startedAt = Date.now();

  try {
    if (!params.channelID || !params.query || !params.limit) {
      void recordSemanticMemoryMetric({
        channelID: params.channelID,
        requested: params.limit,
        retrieved: 0,
        avgScore: 0,
        latencyMs: Date.now() - startedAt,
        failed: true,
        pass: "none",
      });

      return {
        error: true,
        message: "Missing required parameters",
        items: [],
        selectedPass: "none",
        passResults: [],
      };
    }

    const queryText = String(params.query || "").trim();
    const language = detectLanguage(queryText, 0.1);
    const embeddingResult = await generateEmbedding(queryText, 'lfm2.5-embedding-350m', 'query');

    if (embeddingResult.error || !embeddingResult.embedding) {
      void recordSemanticMemoryMetric({
        channelID: params.channelID,
        requested: params.limit,
        retrieved: 0,
        avgScore: 0,
        latencyMs: Date.now() - startedAt,
        failed: true,
        pass: "none",
      });

      return {
        error: true,
        message: embeddingResult.message || "Failed to generate embedding",
        items: [],
        selectedPass: "none",
        passResults: [],
      };
    }

    const qdrantClient = await getQdrantConnection(
      "retrieveSemanticChatContext",
    );
    const primaryMinScore = params.primaryMinScore ?? DEFAULT_PRIMARY_MIN_SCORE;
    const fallbackMinScore =
      params.fallbackMinScore ?? DEFAULT_FALLBACK_MIN_SCORE;
    const passResults: ISemanticPassResult[] = [];
    const channelFilter = {
      must: [{ key: "channel_id", match: { value: params.channelID } }],
    };

    // One request serves both passes: the meaning results above the fallback threshold include,
    // in the same order, every result above the primary one.
    const hybrid = await hybridSearch(qdrantClient, {
      collection: COLLECTION_NAME,
      embedding: embeddingResult.embedding,
      text: queryText,
      textFields: ["message"],
      filter: channelFilter,
      idfCorpus: channelFilter,
      limit: params.limit * 3,
      minScore: Math.min(primaryMinScore, fallbackMinScore),
    });

    const firstPass = selectChatPass(params.channelID, hybrid.candidates, primaryMinScore, params.limit);
    passResults.push({
      pass: "high",
      threshold: primaryMinScore,
      rawMatches: firstPass.raw,
      keptMatches: firstPass.items.length,
    });

    let items = firstPass.items;
    let selectedPass: "high" | "fallback" | "none" =
      firstPass.items.length > 0 ? "high" : "none";

    if (items.length === 0) {
      const secondPass = selectChatPass(params.channelID, hybrid.candidates, fallbackMinScore, params.limit);
      passResults.push({
        pass: "fallback",
        threshold: fallbackMinScore,
        rawMatches: secondPass.raw,
        keptMatches: secondPass.items.length,
      });

      if (secondPass.items.length > 0) {
        items = secondPass.items;
        selectedPass = "fallback";
      }
    }

    const avgScore =
      items.length > 0
        ? items.reduce((acc, item) => acc + item.score, 0) / items.length
        : 0;

    void recordSemanticMemoryMetric({
      channelID: params.channelID,
      requested: params.limit,
      retrieved: items.length,
      avgScore,
      latencyMs: Date.now() - startedAt,
      failed: false,
      pass: selectedPass,
    });

    void debug(
      {
        message: "Semantic memory retrieved",
        channel_id: params.channelID,
        requestedLimit: params.limit,
        retrieved: items.length,
        keywordMatches: items.filter((item) => item.keyword_match).length,
        selectedPass,
        passResults,
      },
      { destination: "cache" },
    );

    return {
      error: false,
      items,
      selectedPass,
      passResults,
    };
  } catch (err) {
    void recordSemanticMemoryMetric({
      channelID: params.channelID,
      requested: params.limit,
      retrieved: 0,
      avgScore: 0,
      latencyMs: Date.now() - startedAt,
      failed: true,
      pass: "none",
    });

    await error(
      {
        function: "retrieveSemanticChatContext",
        error: err instanceof Error ? err.message : String(err),
      },
      { channelId: params.channelID, destination: "both" },
    );

    return {
      error: true,
      message: "Failed to retrieve semantic memory",
      items: [],
      selectedPass: "none",
      passResults: [],
    };
  }
}
