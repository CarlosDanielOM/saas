import type { QdrantClient, Schemas } from '@qdrant/qdrant-js';

/**
 * Combined meaning (dense cosine) and keyword (BM25) search over one channel.
 *
 * A fused Query API call would return only the fused score, but callers need each item's cosine
 * score for their thresholds, ordering and metrics. So one batch request carries:
 *   1. the meaning search, cut at `minScore`;
 *   2. one BM25 search per text field, with BM25 statistics computed over the channel only;
 *   3. the same BM25 hits re-scored by the query vector, which gives the cosine of keyword-only hits.
 * The results are merged here with Reciprocal Rank Fusion. Every returned candidate has a cosine
 * score of at least `minScore`: a keyword hit below it is dropped, as before this search existed.
 */

export type QdrantFilter = Schemas['Filter'];
type QueryRequest = Schemas['QueryRequest'];
type ScoredPoint = Schemas['ScoredPoint'];

/** The usual RRF constant; a rank-1 hit in one list scores 1/61, in both lists 2/61. */
export const RRF_K = 60;

export interface IHybridSearchParams {
    collection: string;
    embedding: number[];
    /** Raw query text; tokenized by each field's text index. */
    text: string;
    /** Payload fields with a BM25-scored text index. Their rankings count as one keyword list. */
    textFields: string[];
    /** Retrieval filter, applied to every search (must include the channel). */
    filter: QdrantFilter;
    /** Population for BM25 document frequencies and average length, e.g. the whole channel. */
    idfCorpus: QdrantFilter;
    /** Results per search. */
    limit: number;
    /** Minimum cosine score for any returned candidate. */
    minScore: number;
}

export interface IHybridCandidate {
    id: string;
    payload: Record<string, unknown>;
    /** Cosine score against the query vector. */
    cosine: number;
    /** 1-based rank in the meaning search, when the point was in it. */
    denseRank?: number;
    /** Best 1-based rank among the BM25 searches, when the point matched a keyword. */
    keywordRank?: number;
    /** RRF of the meaning and keyword ranks; only for ordering, never compared with cosine thresholds. */
    fusedScore: number;
}

export interface IHybridSearchResult {
    /** Sorted by fused score, then cosine. */
    candidates: IHybridCandidate[];
    denseMatches: number;
    keywordMatches: number;
}

/** True when the text has something a tokenizer can index (letters or digits). */
export function hasSearchableText(text: string): boolean {
    return /[\p{L}\p{N}]/u.test(text);
}

export function buildHybridSearches(params: IHybridSearchParams): QueryRequest[] {
    const dense: QueryRequest = {
        query: params.embedding,
        filter: params.filter,
        limit: params.limit,
        score_threshold: params.minScore,
        with_payload: true,
        with_vector: false,
    };
    const text = params.text.trim();
    if (!hasSearchableText(text) || params.textFields.length === 0) return [dense];

    const keyword = (field: string): Schemas['Prefetch'] => ({
        query: { text },
        using: field,
        filter: params.filter,
        params: { idf: { corpus: params.idfCorpus } },
        limit: params.limit,
    });
    const rescored: QueryRequest = {
        prefetch: params.textFields.map(keyword),
        query: params.embedding,
        filter: params.filter,
        limit: params.limit * params.textFields.length,
        score_threshold: params.minScore,
        with_payload: false,
        with_vector: false,
    };
    return [dense, ...params.textFields.map((field): QueryRequest => ({ ...keyword(field), with_payload: true, with_vector: false })), rescored];
}

function pointKey(point: ScoredPoint): string {
    return String(point.id);
}

/** Merges batch results (in `buildHybridSearches` order) into candidates. Exported for tests. */
export function mergeHybridResults(
    responses: Array<{ points?: ScoredPoint[] } | undefined>,
    textFieldCount: number,
    minScore: number
): IHybridSearchResult {
    const densePoints = responses[0]?.points ?? [];
    const keywordLists = textFieldCount > 0 && responses.length === textFieldCount + 2
        ? responses.slice(1, 1 + textFieldCount).map((response) => response?.points ?? [])
        : [];
    const rescoredPoints = keywordLists.length ? responses[responses.length - 1]?.points ?? [] : [];

    const byID = new Map<string, Omit<IHybridCandidate, 'fusedScore' | 'cosine'> & { cosine?: number }>();
    densePoints.forEach((point, index) => {
        const id = pointKey(point);
        if (byID.has(id)) return;
        byID.set(id, { id, payload: (point.payload ?? {}) as Record<string, unknown>, cosine: point.score, denseRank: index + 1 });
    });

    const keywordIDs = new Set<string>();
    for (const list of keywordLists) {
        list.forEach((point, index) => {
            const id = pointKey(point);
            keywordIDs.add(id);
            const existing = byID.get(id);
            if (existing) {
                existing.keywordRank = Math.min(existing.keywordRank ?? Infinity, index + 1);
                if (!Object.keys(existing.payload).length && point.payload) existing.payload = point.payload as Record<string, unknown>;
            } else {
                byID.set(id, { id, payload: (point.payload ?? {}) as Record<string, unknown>, keywordRank: index + 1 });
            }
        });
    }
    for (const point of rescoredPoints) {
        const existing = byID.get(pointKey(point));
        // The meaning search's own score wins; the re-score only fills keyword-only hits.
        if (existing && existing.cosine === undefined) existing.cosine = point.score;
    }

    const candidates: IHybridCandidate[] = [];
    for (const item of byID.values()) {
        if (typeof item.cosine !== 'number' || !Number.isFinite(item.cosine) || item.cosine < minScore) continue;
        const fusedScore = (item.denseRank ? 1 / (RRF_K + item.denseRank) : 0)
            + (item.keywordRank ? 1 / (RRF_K + item.keywordRank) : 0);
        candidates.push({ ...item, cosine: item.cosine, fusedScore });
    }
    candidates.sort((a, b) => b.fusedScore - a.fusedScore || b.cosine - a.cosine);
    return { candidates, denseMatches: densePoints.length, keywordMatches: keywordIDs.size };
}

export async function hybridSearch(client: Pick<QdrantClient, 'queryBatch'>, params: IHybridSearchParams): Promise<IHybridSearchResult> {
    const searches = buildHybridSearches(params);
    const responses = await client.queryBatch(params.collection, { searches });
    if (!Array.isArray(responses) || responses.length !== searches.length) {
        throw new Error(`Qdrant returned ${Array.isArray(responses) ? responses.length : 'no'} results for ${searches.length} searches`);
    }
    const textFieldCount = searches.length > 1 ? params.textFields.length : 0;
    return mergeHybridResults(responses, textFieldCount, params.minScore);
}
