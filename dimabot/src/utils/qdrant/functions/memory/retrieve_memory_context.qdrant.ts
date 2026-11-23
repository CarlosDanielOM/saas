import { generateEmbedding } from '../../../ai/lfm2_embeddings/index.js';
import { getQdrantConnection } from '../../../databases/qdrant.database.js';
import { debug, error } from '../../../logger.js';
import { isPassiveMemoryRelevant, PASSIVE_CANDIDATE_SCORE } from '../../../ai/memory/memory_relevance.js';
import { hybridSearch, type IHybridCandidate, type QdrantFilter } from '../hybrid_search.qdrant.js';

const COLLECTION_NAME = 'twitch_channel_memories';
const EXPLICIT_MIN_SCORE = 0.55;

export interface IRetrievedMemoryItem {
    /** Cosine score of the meaning search; thresholds and callers use it. */
    score: number;
    /** Reciprocal Rank Fusion of meaning and keyword ranks; ordering only. */
    fused_score: number;
    /** The memory's summary or content matched the question's words (BM25). */
    keyword_match: boolean;
    qdrant_point_id: string;
    memory_id: string;
    channel_id: string;
    memory_type: string;
    status: string;
    risk: string;
    confidence: number;
    subject_scope: string;
    subject_username?: string;
    subject_user_id?: string;
    content: string;
    summary: string;
    updated_at: number;
}

export interface IRetrieveChannelMemoryContextParams {
    channelID: string;
    query: string;
    limit: number;
    minScore?: number;
    mode?: 'passive' | 'explicit';
    subjectScope?: 'channel' | 'any';
}

export interface IRetrieveChannelMemoryContextResult {
    error: boolean;
    message?: string;
    items: IRetrievedMemoryItem[];
}

interface IMemoryPayload {
    content?: string;
    channel_id?: string;
    memory_id?: string;
    memory_type?: string;
    status?: string;
    risk?: string;
    confidence?: number;
    subject_scope?: string;
    subject_username?: string;
    subject_user_id?: string;
    summary?: string;
    updated_at?: number;
}

function parseCandidate(candidate: IHybridCandidate): IRetrievedMemoryItem | null {
    const payload = (candidate.payload || {}) as IMemoryPayload;
    const content = String(payload.content || '').trim();
    const channelId = String(payload.channel_id || '').trim();
    const memoryId = String(payload.memory_id || candidate.id || '').trim();

    if (!content || !channelId || !memoryId) {
        return null;
    }

    return {
        score: candidate.cosine,
        fused_score: candidate.fusedScore,
        keyword_match: candidate.keywordRank !== undefined,
        qdrant_point_id: String(candidate.id ?? ''),
        memory_id: memoryId,
        channel_id: channelId,
        memory_type: String(payload.memory_type || 'channel_lore'),
        status: String(payload.status || 'confirmed'),
        risk: String(payload.risk || 'low'),
        confidence: Number(payload.confidence || 0),
        subject_scope: String(payload.subject_scope || 'channel'),
        subject_username: payload.subject_username ? String(payload.subject_username) : undefined,
        subject_user_id: payload.subject_user_id ? String(payload.subject_user_id) : undefined,
        content,
        summary: String(payload.summary || content),
        updated_at: Number(payload.updated_at || 0)
    };
}

/**
 * Filters, gates and orders merged candidates. Explicit recall and a caller-supplied minimum use
 * the cosine cut only; passive recall also applies `isPassiveMemoryRelevant`. Exported for tests.
 */
export function selectMemoryItems(
    candidates: IHybridCandidate[],
    params: { channelID: string; limit: number; minScore: number; passiveGate: boolean }
): IRetrievedMemoryItem[] {
    return candidates
        .map(parseCandidate)
        .filter((item): item is IRetrievedMemoryItem => item !== null)
        .filter((item) => item.channel_id === params.channelID && item.status === 'confirmed' && item.score >= params.minScore)
        .filter((item) => !params.passiveGate || isPassiveMemoryRelevant(item.score, item.keyword_match))
        .sort((a, b) => b.fused_score - a.fused_score || b.score - a.score || b.updated_at - a.updated_at)
        .slice(0, params.limit);
}

export async function retrieveChannelMemoryContext(
    params: IRetrieveChannelMemoryContextParams
): Promise<IRetrieveChannelMemoryContextResult> {
    try {
        if (!params.channelID || !params.query || !params.limit) {
            return {
                error: true,
                message: 'Missing required parameters',
                items: []
            };
        }

        const embeddingResult = await generateEmbedding(params.query, 'lfm2.5-embedding-350m', 'query');
        if (embeddingResult.error || !embeddingResult.embedding) {
            return {
                error: true,
                message: embeddingResult.message || 'Failed to generate embedding',
                items: []
            };
        }

        const mode = params.mode || 'passive';
        const minScore = params.minScore ?? (mode === 'explicit' ? EXPLICIT_MIN_SCORE : PASSIVE_CANDIDATE_SCORE);
        const qdrantClient = await getQdrantConnection('retrieveChannelMemoryContext');
        const channelCondition = { key: 'channel_id', match: { value: params.channelID } };
        const filter: QdrantFilter = {
            must: [
                channelCondition,
                { key: 'status', match: { value: 'confirmed' } },
                ...((params.subjectScope || 'channel') === 'channel'
                    ? [{ key: 'subject_scope', match: { value: 'channel' } }]
                    : [])
            ]
        };
        const hybrid = await hybridSearch(qdrantClient, {
            collection: COLLECTION_NAME,
            embedding: embeddingResult.embedding,
            text: params.query,
            textFields: ['summary', 'content'],
            filter,
            idfCorpus: { must: [channelCondition] },
            limit: params.limit * 8,
            minScore
        });

        const items = selectMemoryItems(hybrid.candidates, {
            channelID: params.channelID,
            limit: params.limit,
            minScore,
            passiveGate: mode !== 'explicit' && params.minScore === undefined
        });

        debug({
            message: 'Channel memory context retrieved',
            channelID: params.channelID,
            requestedLimit: params.limit,
            retrieved: items.length,
            keywordMatches: items.filter((item) => item.keyword_match).length,
            minScore,
            mode
        }, { destination: 'cache' });

        return {
            error: false,
            items
        };
    } catch (err) {
        await error({
            function: 'retrieveChannelMemoryContext',
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined
        }, { channelId: params.channelID, destination: 'both' });

        return {
            error: true,
            message: 'Failed to retrieve channel memory context',
            items: []
        };
    }
}
