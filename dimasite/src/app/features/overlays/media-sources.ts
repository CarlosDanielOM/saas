// Picks which copy of a trigger file a player loads (design: dimabot/MEDIA_OPTIMIZE.md, "Choosing a copy" and "Players").
// The API keeps the original upload and may add lighter copies for OBS: VP9, HEVC and H.264 videos, WebP pictures.
// A player asks `GET <api>/media/<id>/sources` for them (best first, original last), drops the codecs this computer
// can't decode in hardware, and tries each remaining URL once; a failed copy steps down to the next one.
// No imports and erasable TypeScript only: the pure parts are unit-tested with plain node.

export type MediaSourceKind = 'vp9' | 'hevc' | 'h264' | 'webp' | 'original';
/** One `GET /media/:id/sources` item. */
export interface MediaSource { kind: MediaSourceKind; url: string; mimeType: string }
/** `GET /media/:id/sources` data: the copies in the order to try them, the original always last. */
export interface MediaSources { alpha: boolean; sources: MediaSource[] }
/** Codecs this computer decodes in hardware (a preference only: the step-down protects playback). */
export interface HardwareCodecs { vp9: boolean; hevc: boolean }
export type PlayableKind = 'video' | 'image' | 'audio';

const NO_HARDWARE: HardwareCodecs = { vp9: false, hevc: false };
const KINDS: ReadonlySet<string> = new Set(['vp9', 'hevc', 'h264', 'webp', 'original']);
const MEDIA_PATH = /^\/media\/[0-9a-f]{24}$/i;
export const CAPABILITY_BUDGET_MS = 300;
export const SOURCES_TIMEOUT_MS = 1500;
const VP9_TYPE = 'video/webm; codecs="vp09.00.40.08"';
const HEVC_TYPE = 'video/mp4; codecs="hvc1.1.6.L120.90"';

const parse = (url: string): URL | null => { try { return new URL(url); } catch { return null; } };

/**
 * The `/sources` URL for a plain trigger media link (`<api>/media/<24 hex>`, any query such as the `k` signature kept,
 * the fragment left for the copies), else null: every other link, and one carrying a user name or password, plays as
 * it is. Same rule as the API's player script (dimabot/src/server/routes/public/media-sources.js).
 */
export function mediaSourcesUrl(url: string, apiBase: string): string | null {
  const link = parse(url), api = parse(apiBase);
  if (!link || !api || link.username || link.password || link.origin !== api.origin || !MEDIA_PATH.test(link.pathname)) return null;
  return `${link.origin}${link.pathname}/sources${link.search}`;
}

/** The URL with its media fragment set to start at `seconds` (resuming a copy that already played, never from zero). */
export function withStartTime(url: string, seconds: number): string {
  const base = url.split('#')[0];
  return Number.isFinite(seconds) && seconds > 0 ? `${base}#t=${Math.round(seconds * 1000) / 1000}` : url;
}

/** The fragment of a link (such as `#t=0.1`), kept on every copy that has none of its own. */
function mediaFragment(url: string): string {
  return parse(url)?.hash ?? '';
}

/** Validates a `/sources` response body; anything unexpected counts as no answer. */
export function readMediaSources(body: unknown): MediaSources | null {
  const data = (body as { data?: unknown } | null)?.data as { alpha?: unknown; sources?: unknown } | undefined;
  if (!data || typeof data !== 'object' || !Array.isArray(data.sources)) return null;
  const sources = data.sources.filter((item): item is MediaSource => !!item && typeof item === 'object'
    && KINDS.has((item as MediaSource).kind) && typeof (item as MediaSource).url === 'string'
    && /^https?:$/.test(parse((item as MediaSource).url)?.protocol ?? ''))
    .map(item => ({ kind: item.kind, url: item.url, mimeType: typeof item.mimeType === 'string' ? item.mimeType : '' }));
  return { alpha: data.alpha === true, sources };
}

/**
 * The URLs to try, in order: VP9/HEVC only when decoded in hardware (an asset with transparency keeps VP9, its only
 * copy that keeps it), each distinct URL once. No usable answer = the plain link alone; the plain link also closes a
 * list that lacks the original (it redirects to the H.264/WebP copy or the original).
 */
export function playbackCandidates(data: MediaSources | null, plainUrl: string, codecs: HardwareCodecs): string[] {
  const fragment = mediaFragment(plainUrl);
  const urls: string[] = [];
  for (const source of data?.sources ?? []) {
    if (source.kind === 'vp9' && !codecs.vp9 && !data!.alpha) continue;
    if (source.kind === 'hevc' && !codecs.hevc) continue;
    const url = fragment && !source.url.includes('#') ? source.url + fragment : source.url;
    if (!urls.includes(url)) urls.push(url);
  }
  if (!data?.sources.some(source => source.kind === 'original') && !urls.includes(plainUrl)) urls.push(plainUrl);
  return urls;
}

let capabilities: Promise<HardwareCodecs> | null = null;

/**
 * Which of VP9/HEVC this computer decodes in hardware, checked once per page within a 300 ms budget. A codec counts
 * when `supported && powerEfficient`; a browser without the API, a rejected or a slow check means neither.
 */
export function hardwareCodecs(): Promise<HardwareCodecs> {
  return capabilities ??= new Promise<HardwareCodecs>(resolve => {
    const api = typeof navigator === 'undefined' ? undefined : navigator.mediaCapabilities;
    if (!api?.decodingInfo) { resolve(NO_HARDWARE); return; }
    const timer = setTimeout(() => resolve(NO_HARDWARE), CAPABILITY_BUDGET_MS);
    const check = (contentType: string): Promise<boolean> => {
      try {
        return api.decodingInfo({ type: 'file', video: { contentType, width: 1920, height: 1080, bitrate: 4e6, framerate: 30 } })
          .then(info => info.supported && info.powerEfficient, () => false);
      } catch { return Promise.resolve(false); }
    };
    void Promise.all([check(VP9_TYPE), check(HEVC_TYPE)]).then(([vp9, hevc]) => { clearTimeout(timer); resolve({ vp9, hevc }); });
  });
}

/** `/sources` within 1.5 s; null on any failure (the caller plays the plain link). */
export async function fetchMediaSources(url: string, signal: AbortSignal): Promise<MediaSources | null> {
  if (typeof fetch !== 'function') return null;
  const controller = new AbortController(), abort = () => controller.abort();
  const timer = setTimeout(abort, SOURCES_TIMEOUT_MS);
  signal.addEventListener('abort', abort, { once: true });
  try {
    const response = await fetch(url, { signal: controller.signal, cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer' });
    return response.ok ? readMediaSources(await response.json()) : null;
  } catch { return null; }
  finally { clearTimeout(timer); signal.removeEventListener('abort', abort); }
}

/** Every URL a player should try for `url`, best first. Audio and links that aren't trigger media play as they are. */
export async function resolvePlaybackCandidates(url: string, kind: PlayableKind, apiBase: string, signal: AbortSignal): Promise<string[]> {
  const sources = kind === 'audio' ? null : mediaSourcesUrl(url, apiBase);
  if (!sources) return [url];
  const [codecs, data] = await Promise.all([kind === 'video' ? hardwareCodecs() : NO_HARDWARE, fetchMediaSources(sources, signal)]);
  return playbackCandidates(data, url, codecs);
}

/**
 * One playback = one attempt: the URLs to try and which one plays now. `resolving` while `/sources` is asked;
 * `failed` once the last URL failed (reported once).
 */
export interface PlaybackAttempt {
  readonly url: string;
  readonly kind: PlayableKind;
  readonly candidates: readonly string[];
  readonly index: number;
  readonly resolving: boolean;
  readonly failed: boolean;
}

/** A new attempt: links that can't have copies play at once, without waiting for anything. */
export function startAttempt(url: string, kind: PlayableKind, apiBase: string): PlaybackAttempt {
  const resolving = !!url && kind !== 'audio' && mediaSourcesUrl(url, apiBase) !== null;
  return { url, kind, candidates: url && !resolving ? [url] : [], index: 0, resolving, failed: false };
}

/** The attempt with its looked-up URLs (an empty list falls back to the plain link). */
export function resolvedAttempt(attempt: PlaybackAttempt, candidates: readonly string[]): PlaybackAttempt {
  return { ...attempt, resolving: false, candidates: candidates.length ? [...candidates] : [attempt.url] };
}

/** The URL playing now, or null while looking up copies or after the last one failed. */
export function currentCandidate(attempt: PlaybackAttempt): string | null {
  return attempt.resolving || attempt.failed ? null : attempt.candidates[attempt.index] ?? null;
}

/** Whether another URL is left to try after the current one. */
export function hasNextCandidate(attempt: PlaybackAttempt): boolean {
  return !attempt.resolving && !attempt.failed && attempt.index + 1 < attempt.candidates.length;
}

/**
 * After `failedUrl` failed: the next attempt state, or null when this report is stale or repeated (the element's
 * `error` and a `play()` rejection report the same failure: one failure moves one step). A copy that already played
 * hands its position to the next one (`resumeAt` seconds), so it never starts again from zero.
 */
export function stepDown(attempt: PlaybackAttempt, failedUrl: string, resumeAt?: number): PlaybackAttempt | null {
  if (currentCandidate(attempt) !== failedUrl) return null;
  if (!hasNextCandidate(attempt)) return { ...attempt, failed: true };
  const index = attempt.index + 1, candidates = [...attempt.candidates];
  if (resumeAt !== undefined) candidates[index] = withStartTime(candidates[index], resumeAt);
  return { ...attempt, candidates, index };
}

export const STALL_TIMEOUT_MS = 3500;
/** The alert readiness budget (ALERT_READY_LIMIT_MS): a stalled copy is replaced only while it lasts. */
export const START_BUDGET_MS = 8000;
/** Timers for StallWatch (the page's own by default; tests pass a fake). */
export interface StallClock { now(): number; setTimeout(run: () => void, ms: number): unknown; clearTimeout(timer: unknown): void }
const SYSTEM_CLOCK: StallClock = {
  now: () => performance.now(),
  setTimeout: (run, ms) => setTimeout(run, ms),
  clearTimeout: timer => clearTimeout(timer as ReturnType<typeof setTimeout>)
};

/**
 * Replaces a copy that makes no progress without an error event (a stalled download, a decoder that never answers).
 * One per player: `begin` starts the 8 s start budget for a new file; `watch` gives the copy just mounted
 * STALL_TIMEOUT_MS to reach its first frame or start playing (`settle`), but only when that window still fits in the
 * budget, so a stalled copy is never replaced after the alert gave up waiting. Time spent waiting for a tap
 * (`pause`/`resume`, autoplay refused) counts neither against the copy nor against the budget.
 */
export class StallWatch {
  private readonly stalled: () => void;
  private readonly clock: StallClock;
  private key: unknown = undefined;
  private begun = 0;
  private pausedFor = 0;
  private pausedAt: number | null = null;
  /** Milliseconds left for the watched copy; null when no copy is watched. */
  private left: number | null = null;
  private armedAt = 0;
  private timer: unknown = null;

  constructor(stalled: () => void, clock: StallClock = SYSTEM_CLOCK) {
    this.stalled = stalled; this.clock = clock;
  }
  /** A new file (`key` = its request): the start budget begins now. The same key again changes nothing. */
  begin(key: unknown): void {
    if (key === this.key) return;
    this.stop();
    this.key = key; this.begun = this.clock.now(); this.pausedFor = 0; this.pausedAt = null;
  }
  /** The copy just mounted for `key` is watched, when a full window still fits in the budget. */
  watch(key: unknown): void {
    this.begin(key); this.stop();
    this.left = this.elapsed() + STALL_TIMEOUT_MS <= START_BUDGET_MS ? STALL_TIMEOUT_MS : null;
    this.schedule();
  }
  /** The watched copy reached its first frame or started playing. */
  settle(): void { this.stop(); }
  /** Waiting for a tap (autoplay refused): the copy's window and the budget stand still. */
  pause(): void {
    if (this.pausedAt !== null) return;
    this.consume();
    this.pausedAt = this.clock.now();
  }
  resume(): void {
    if (this.pausedAt === null) return;
    this.pausedFor += this.clock.now() - this.pausedAt; this.pausedAt = null;
    this.schedule();
  }
  /** Teardown or a new copy: no timer is left behind. */
  stop(): void { this.cancel(); this.left = null; }
  /** Whether a copy is watched now (tests). */
  get watching(): boolean { return this.left !== null; }

  private elapsed(): number {
    const now = this.clock.now();
    return now - this.begun - this.pausedFor - (this.pausedAt === null ? 0 : now - this.pausedAt);
  }
  private schedule(): void {
    if (this.left === null || this.pausedAt !== null || this.timer !== null) return;
    this.armedAt = this.clock.now();
    this.timer = this.clock.setTimeout(() => { this.timer = null; this.left = null; this.stalled(); }, this.left);
  }
  /** Stops a running timer, keeping what is left of the window. */
  private consume(): void {
    if (this.timer === null) return;
    this.cancel();
    if (this.left !== null) this.left = Math.max(0, this.left - (this.clock.now() - this.armedAt));
  }
  private cancel(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
  }
}
