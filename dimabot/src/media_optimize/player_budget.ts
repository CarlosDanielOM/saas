/**
 * OBS player start budget (MEDIA_OPTIMIZE.md → Players), counted from the start of the /media/:id/sources lookup.
 * The players' copy chooser (public/media-sources.js, a plain browser script) repeats these numbers and a unit test
 * checks they match; dimasite's overlays/media-sources.ts uses the same values.
 */
import { getApiUrl } from '../utils/dev.js';

export const START_BUDGET_MS = 8000;
/** Every candidate before the last (the original) is abandoned by START_BUDGET_MS - ORIGINAL_RESERVE_MS. */
export const ORIGINAL_RESERVE_MS = 2500;
/** Upper bound of one non-final candidate's hard start deadline (progress does not extend it). */
export const STALL_MS = 3500;
/** A non-final candidate whose deadline would be shorter than this is skipped without loading. */
export const MIN_CANDIDATE_MS = 750;

/** Exact `/media/<24 hex>` path, as in media-sources.js. */
const MEDIA_PATH = /^\/media\/[0-9a-f]{24}$/i;

function originOf(value: string): string | null {
    try { return new URL(value).origin; } catch { return null; }
}

/** media-sources.js's configured API origin, plus the origin this API serves the script from (its own links' origin). */
function apiOrigins(): string[] {
    const origins = ['https://api.domdimabot.com'];
    const own = originOf(getApiUrl());
    if (own && own !== 'null' && !origins.includes(own)) origins.push(own);
    return origins;
}

/**
 * Whether the OBS player looks this playback up at `/sources` and so runs it under the start budget: an exact API
 * `/media/<id>` link (no credentials) whose type is not audio. Same rule as media-sources.js `usesSources` (a unit test
 * checks both on the same table); audio, TTS, clips and other links play as given with no deadline.
 */
export function goesThroughSources(url: unknown, mediaType: unknown): boolean {
    if (typeof mediaType === 'string' && mediaType.toLowerCase().startsWith('audio')) return false;
    if (typeof url !== 'string' || !url) return false;
    let parsed: URL;
    try { parsed = new URL(url); } catch { return false; }
    return !parsed.username && !parsed.password && apiOrigins().includes(parsed.origin) && MEDIA_PATH.test(parsed.pathname);
}
