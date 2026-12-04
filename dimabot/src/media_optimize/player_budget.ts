/**
 * OBS player start budget (MEDIA_OPTIMIZE.md → Players), counted from the start of the /media/:id/sources lookup.
 * The players' copy chooser (public/media-sources.js, a plain browser script) repeats these numbers and a unit test
 * checks they match; dimasite's overlays/media-sources.ts uses the same values.
 */
export const START_BUDGET_MS = 8000;
/** Every candidate before the last (the original) is abandoned by START_BUDGET_MS - ORIGINAL_RESERVE_MS. */
export const ORIGINAL_RESERVE_MS = 2500;
/** Upper bound of one non-final candidate's hard start deadline (progress does not extend it). */
export const STALL_MS = 3500;
/** A non-final candidate whose deadline would be shorter than this is skipped without loading. */
export const MIN_CANDIDATE_MS = 750;
