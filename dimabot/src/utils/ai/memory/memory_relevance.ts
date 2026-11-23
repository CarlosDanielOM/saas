/** A passive memory this close in meaning is relevant without any keyword match. */
export const PASSIVE_STRONG_SCORE = 0.72;
/** Minimum meaning score for a passive candidate; between this and the strong score it also needs a keyword match. */
export const PASSIVE_CANDIDATE_SCORE = 0.45;

/**
 * Passive (automatic) memory recall: keep a memory when its cosine score is at least 0.72, or at
 * least 0.45 when it also appeared in the keyword (BM25) results for the same question.
 */
export function isPassiveMemoryRelevant(score: number, keywordMatch: boolean): boolean {
    if (score >= PASSIVE_STRONG_SCORE) return true;
    return score >= PASSIVE_CANDIDATE_SCORE && keywordMatch;
}
