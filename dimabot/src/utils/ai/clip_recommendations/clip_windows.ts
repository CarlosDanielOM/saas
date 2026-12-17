import type { AudioCandidate } from './openrouter_clip_recommendations.client.js';

const CORE_SECONDS = 300;
const CONTEXT_SECONDS = 15;

/** Padded audio is local to each request. Exactly one core owns each payoff. */
export function audioWindows(duration: number) {
    if (!Number.isFinite(duration) || duration <= 0) throw new Error('Invalid VOD duration');
    const windows = [];
    for (let core = 0; core < duration; core += CORE_SECONDS) {
        const start = Math.max(0, core - CONTEXT_SECONDS);
        const end = Math.min(duration, core + CORE_SECONDS + CONTEXT_SECONDS);
        windows.push({
            start,
            durationSeconds: end - start,
            coreStartSeconds: core - start,
            coreEndSeconds: Math.min(duration, core + CORE_SECONDS) - start
        });
    }
    return windows;
}

export function shiftCandidate(candidate: AudioCandidate, offset: number): AudioCandidate {
    return {
        ...candidate,
        startSeconds: candidate.startSeconds + offset,
        payoffSeconds: candidate.payoffSeconds + offset,
        endSeconds: candidate.endSeconds + offset
    };
}

type Range = Pick<AudioCandidate, 'startSeconds' | 'endSeconds'>;

export function duplicateCut(a: Range, b: Range): boolean {
    const overlap = Math.min(a.endSeconds, b.endSeconds) - Math.max(a.startSeconds, b.startSeconds);
    return overlap > Math.min(a.endSeconds - a.startSeconds, b.endSeconds - b.startSeconds) / 2;
}

export function shortlist(candidates: AudioCandidate[], duration: number): AudioCandidate[] {
    const selected: AudioCandidate[] = [];
    const limit = Math.ceil(duration / 900);
    for (const candidate of [...candidates].sort((a, b) => b.confidence - a.confidence || a.startSeconds - b.startSeconds)) {
        if (selected.some(other => Math.abs(candidate.payoffSeconds - other.payoffSeconds) < 8 || duplicateCut(candidate, other))) continue;
        selected.push(candidate);
        if (selected.length >= limit) break;
    }
    return selected;
}

/** Leave eight seconds on either side for the setup, a delayed reaction or an alternate joke. */
export function reviewWindow(candidate: AudioCandidate, duration: number) {
    const start = Math.max(0, Math.floor(candidate.startSeconds - 8));
    const end = Math.min(duration, Math.ceil(candidate.endSeconds + 8));
    return { start, durationSeconds: end - start, candidate: shiftCandidate(candidate, -start) };
}
