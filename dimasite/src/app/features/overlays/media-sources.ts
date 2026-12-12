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
/**
 * One URL to try and the copy it is (null: the plain link, which redirects to a copy the page can't name). `alpha`:
 * the file has transparency (every candidate keeps it; its VP9 copy decodes in software).
 */
export interface PlaybackSource { url: string; kind: MediaSourceKind | null; alpha?: true }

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

/** The asset id (24 hex, lower case) of a plain trigger media link (see mediaSourcesUrl), else null. Never a URL. */
export function mediaAssetId(url: string, apiBase: string): string | null {
  return mediaSourcesUrl(url, apiBase) === null ? null : parse(url)!.pathname.split('/')[2].toLowerCase();
}

/**
 * The URL with its media fragment set to start at `seconds` (resuming a copy that already played, never from zero).
 * An end time the link had (`#t=2,8`) stays while it is still ahead.
 */
export function withStartTime(url: string, seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return url;
  const [base, fragment = ''] = url.split('#');
  const start = Math.round(seconds * 1000) / 1000, end = Number(/(?:^|&)t=[\d.]*,(\d+(?:\.\d+)?)(?:$|&)/.exec(fragment)?.[1]);
  return `${base}#t=${start}${end > start ? `,${end}` : ''}`;
}

/** The start time (seconds) a `#t=` fragment gives a link, if any. */
function startTimeOf(url: string): number | undefined {
  const seconds = Number(/#t=(\d+(?:\.\d+)?)(?:$|[,&])/.exec(url)?.[1]);
  return Number.isFinite(seconds) && seconds > 0 ? seconds : undefined;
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
  return playbackSources(data, plainUrl, codecs).map(source => source.url);
}

/** playbackCandidates with the copy each URL is (`kind` null for the plain link). */
export function playbackSources(data: MediaSources | null, plainUrl: string, codecs: HardwareCodecs): PlaybackSource[] {
  const fragment = mediaFragment(plainUrl), alpha = data?.alpha === true;
  const out: PlaybackSource[] = [];
  const add = (url: string, kind: MediaSourceKind | null) => out.push(alpha ? { url, kind, alpha } : { url, kind });
  for (const source of data?.sources ?? []) {
    if (source.kind === 'vp9' && !codecs.vp9 && !alpha) continue;
    if (source.kind === 'hevc' && !codecs.hevc) continue;
    const url = fragment && !source.url.includes('#') ? source.url + fragment : source.url;
    if (!out.some(item => item.url === url)) add(url, source.kind);
  }
  if (!data?.sources.some(source => source.kind === 'original') && !out.some(item => item.url === plainUrl)) add(plainUrl, null);
  return out;
}

let capabilities: Promise<HardwareCodecs> | null = null;

/**
 * Which of VP9/HEVC this computer decodes in hardware, checked once per page within a 300 ms budget. A codec counts
 * when `supported && powerEfficient`; a browser without the API, a rejected or a slow check means neither. Built on
 * the per-format checks (hardwareDecode), so a page that warmed them up (prewarmHardwareDecode) asks the browser once.
 */
export function hardwareCodecs(): Promise<HardwareCodecs> {
  return capabilities ??= new Promise<HardwareCodecs>(resolve => {
    const api = typeof navigator === 'undefined' ? undefined : navigator.mediaCapabilities;
    if (!api?.decodingInfo) { resolve(NO_HARDWARE); return; }
    const timer = setTimeout(() => resolve(NO_HARDWARE), CAPABILITY_BUDGET_MS);
    void Promise.all([hardwareDecode('vp9'), hardwareDecode('hevc')]).then(([vp9, hevc]) => { clearTimeout(timer); resolve({ vp9: vp9 === true, hevc: hevc === true }); });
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
  return (await resolvePlaybackSources(url, kind, apiBase, signal)).map(source => source.url);
}

/**
 * resolvePlaybackCandidates with the copy each URL is: no lookup or no answer = the plain link, kind unknown (null).
 * `early`: this showing's own `/sources` answer, already asked (SourcesPrefetch); it replaces the lookup.
 */
export async function resolvePlaybackSources(url: string, kind: PlayableKind, apiBase: string, signal: AbortSignal, early?: Promise<MediaSources | null> | null): Promise<PlaybackSource[]> {
  const sources = kind === 'audio' ? null : mediaSourcesUrl(url, apiBase);
  if (!sources) return [{ url, kind: null }];
  const [codecs, data] = await Promise.all([kind === 'video' ? hardwareCodecs() : NO_HARDWARE, early ?? fetchMediaSources(sources, signal)]);
  return playbackSources(data, url, codecs);
}

/** How long after it was asked an early `/sources` answer may still start its event's players (else they ask again). */
export const EARLY_SOURCES_MAX_AGE_MS = SOURCES_TIMEOUT_MS;

/**
 * `/sources` asked early for one event: the OBS page asks a plain trigger's copies together with the event's details
 * (the file is already in the socket event) instead of after them, and its players take that answer once the details
 * confirmed the same file. Not a cache: one lookup per event, `/sources` stays `no-store`, an answer serves only its
 * own event's players and only within EARLY_SOURCES_MAX_AGE_MS of being asked, and the event's end (or a different
 * file in the details) drops and aborts it.
 */
export class SourcesPrefetch {
  private readonly lookups = new Map<string, { url: string; at: number; controller: AbortController; answer: Promise<MediaSources | null> }>();
  private readonly now: () => number;
  private readonly fetcher: (url: string, signal: AbortSignal) => Promise<MediaSources | null>;
  constructor(now: () => number = () => performance.now(), fetcher = fetchMediaSources) { this.now = now; this.fetcher = fetcher; }
  /** Asks the copies of `url` for event `key` now; nothing for audio or links without copies, nor twice. */
  start(key: string, url: string, kind: PlayableKind, apiBase: string): void {
    const sources = kind === 'audio' ? null : mediaSourcesUrl(url, apiBase);
    if (!sources || this.lookups.get(key)?.url === url) return;
    this.drop(key);
    // Only events in flight or playing hold one (each ends with drop); the bound is a safety net.
    if (this.lookups.size >= 64) this.drop(this.lookups.keys().next().value!);
    const controller = new AbortController();
    this.lookups.set(key, { url, at: this.now(), controller, answer: this.fetcher(sources, controller.signal) });
  }
  /** Event `key`'s early answer for exactly `url`, while fresh enough; else null (the player asks itself). */
  take(key: string | number | null, url: string): Promise<MediaSources | null> | null {
    const lookup = key === null ? undefined : this.lookups.get(String(key));
    return lookup && lookup.url === url && this.now() - lookup.at <= EARLY_SOURCES_MAX_AGE_MS ? lookup.answer : null;
  }
  /** The event ended, failed or turned out to play another file: its lookup is aborted and forgotten. */
  drop(key: string): void {
    const lookup = this.lookups.get(key);
    if (!lookup) return;
    this.lookups.delete(key);
    lookup.controller.abort();
  }
  clear(): void { for (const key of [...this.lookups.keys()]) this.drop(key); }
  get size(): number { return this.lookups.size; }
}

/**
 * One playback = one attempt: the URLs to try and which one plays now. `resolving` while `/sources` is asked;
 * `failed` once the last URL failed (reported once). `budget`: a trigger file asked `/sources`, so the start budget
 * and the per-copy start deadlines apply (other links play as before, without deadlines).
 */
export interface PlaybackAttempt {
  readonly url: string;
  readonly kind: PlayableKind;
  readonly candidates: readonly string[];
  readonly index: number;
  readonly resolving: boolean;
  readonly failed: boolean;
  readonly budget: boolean;
  /** Autoplay refused for the current candidate (tap-to-play shown); every other candidate starts unblocked. */
  readonly blocked: boolean;
  /** The copy each candidate is, by index (null = unknown); absent when the attempt was resolved from plain URLs. */
  readonly kinds?: readonly (MediaSourceKind | null)[];
  /** `/sources` said the file has transparency. */
  readonly alpha?: true;
}

/** A new attempt: links that can't have copies play at once, without waiting for anything. */
export function startAttempt(url: string, kind: PlayableKind, apiBase: string): PlaybackAttempt {
  const resolving = !!url && kind !== 'audio' && mediaSourcesUrl(url, apiBase) !== null;
  return { url, kind, candidates: url && !resolving ? [url] : [], index: 0, resolving, failed: false, budget: resolving, blocked: false };
}

/**
 * The attempt with its looked-up URLs (an empty list falls back to the plain link), `elapsedMs` into the start budget:
 * copies whose start window would be too short are skipped without loading.
 */
export function resolvedAttempt(attempt: PlaybackAttempt, candidates: readonly (string | PlaybackSource)[], elapsedMs?: number): PlaybackAttempt {
  const sources = candidates.map((item): PlaybackSource => typeof item === 'string' ? { url: item, kind: null } : item);
  const list = sources.length ? sources.map(source => source.url) : [attempt.url];
  const kinds = sources.length ? sources.map(source => source.kind) : [null];
  const alpha = sources.some(source => source.alpha) ? { alpha: true as const } : {};
  return { ...attempt, resolving: false, candidates: list, kinds, ...alpha, index: attempt.budget ? firstPlayable(list.length, 0, elapsedMs) : 0, blocked: false };
}

/** Which copy the current candidate is; null while resolving, after failing, or when unknown (the plain link). */
export function candidateKind(attempt: PlaybackAttempt): MediaSourceKind | null {
  return currentCandidate(attempt) === null ? null : attempt.kinds?.[attempt.index] ?? null;
}

// Copy reports (dimabot/MEDIA_OPTIMIZE.md → Copy reports): how one showing of a trigger file went, sent once when it
// ends. Same rules as the API's player script (createMeter in dimabot/src/server/routes/public/media-sources.js).

/** One showing's measurements. */
export interface ShowingSummary {
  /** The copy that played last; null when none started or the page can't name it (the plain link). */
  kind: MediaSourceKind | null;
  /** Copies given up: before one started, and after one failed while playing. */
  stepDowns: number;
  /** The last copy failed for good. */
  failed: boolean;
  /** From the showing's start (mount, the copies' lookup) to the first frame or picture ready: download and `/sources`. */
  loadMs: number | null;
  /**
   * From the play request (the reveal, or a timed video's scheduled play) to the first start; 0 when the copy was
   * already playing or loaded by then; null when it never started or was never asked to (removed while hidden).
   */
  startMs: number | null;
  /** `waiting` after the start (a second one before `playing` is the same stall), and their total time. */
  stalls: number;
  stallMs: number;
  /** getVideoPlaybackQuality summed over the copies that played, each read before its element was reset; null for pictures or when unsupported. */
  dropped: number | null;
  frames: number | null;
  /** Hardware decode of the last played copy's format (hardwareDecode); null when unknown. */
  hw: boolean | null;
  /** From the start to the end; null when it never started. */
  durationMs: number | null;
}
export interface QualitySample { dropped: number; frames: number }

/**
 * Measures one showing, from its creation (mount, or the lookup of the file's copies) to `finish`, once:
 * `ready` (first frame or picture: loadMs), `ask` (the play request: startMs counts from the first one; `asked: true`
 * when creating it is the request), `started` (a copy plays; after a step-down from a playing copy, the replacement's
 * start switches `kind`/`hw` and keeps the first start time), `stepDown`, `waiting`/`playing` (stalls), `stop` (an
 * intentional pause or end closes an open stall), `hardware`, `quality` (frames of a copy, read before its element is
 * reset; summed).
 */
export class ShowingMeter {
  private readonly now: () => number;
  private readonly createdAt: number;
  private askedAt: number | null;
  private readyAt: number | null = null;
  private startedAt: number | null = null;
  private kind: MediaSourceKind | null = null;
  /** Which played copy `kind`/`hw` describe (a late hardware answer for an earlier copy is ignored). */
  private copy = 0;
  /** A playing copy was given up: the next start is its replacement. */
  private switching = false;
  private stepDowns = 0;
  private stalls = 0;
  private stallMs = 0;
  private stalledAt: number | null = null;
  private hw: boolean | null = null;
  private frames = 0;
  private dropped = 0;
  private sampled = false;
  private done = false;
  constructor(now: () => number = () => performance.now(), options: { asked?: boolean } = {}) {
    this.now = now; this.createdAt = now(); this.askedAt = options.asked === false ? null : this.createdAt;
  }
  /** The play request; only the first one counts. */
  ask(): void { if (this.askedAt === null && !this.done) this.askedAt = this.now(); }
  get asked(): boolean { return this.askedAt !== null; }
  /** The first frame (or the picture) is ready; only the first one counts. */
  ready(): void { if (this.readyAt === null && !this.done) this.readyAt = this.now(); }
  /** Whether the summary was taken (the showing ended). */
  get finished(): boolean { return this.done; }
  get hasStarted(): boolean { return this.startedAt !== null; }
  /** Whether a start now means something: the first start, or a replacement after a playing copy failed. */
  get awaitingStart(): boolean { return !this.done && (this.startedAt === null || this.switching); }
  /** A copy started (`kind`, null = unknown); returns its number for `hardware`, or 0 when nothing changed. */
  started(kind: MediaSourceKind | null): number {
    if (!this.awaitingStart) return 0;
    if (this.startedAt === null) { this.startedAt = this.now(); this.readyAt ??= this.startedAt; }
    this.switching = false; this.kind = kind; this.hw = null; this.copy += 1;
    return this.copy;
  }
  stepDown(): void {
    if (this.done) return;
    this.stepDowns++;
    if (this.startedAt !== null) { this.switching = true; this.closeStall(); }
  }
  waiting(): void {
    if (this.startedAt === null || this.switching || this.stalledAt !== null || this.done) return;
    this.stalls++; this.stalledAt = this.now();
  }
  playing(): void { if (!this.done) this.closeStall(); }
  /** The page paused or ended the copy on purpose: an open stall ends here. */
  stop(): void { if (!this.done) this.closeStall(); }
  private closeStall(): void {
    if (this.stalledAt === null) return;
    this.stallMs += this.now() - this.stalledAt; this.stalledAt = null;
  }
  /** Hardware decode for copy number `copy` (started's result; omitted = the current one). */
  hardware(value: boolean | null, copy = this.copy): void {
    if (!this.done && copy === this.copy) this.hw = value === true || value === false ? value : null;
  }
  /** Frames of one copy's element, read before it is reset (summed over the copies). */
  quality(sample: QualitySample | null): void {
    if (this.done || !sample || !Number.isFinite(sample.frames)) return;
    const frames = Math.max(0, Math.round(sample.frames));
    this.frames += frames;
    this.dropped += Number.isFinite(sample.dropped) ? Math.min(frames, Math.max(0, Math.round(sample.dropped))) : 0;
    this.sampled = true;
  }
  /** The summary, once (null afterwards); `quality` is the current element's, if not given yet; an open stall counts until now. */
  finish(failed: boolean, quality: QualitySample | null = null): ShowingSummary | null {
    if (this.done) return null;
    this.quality(quality);
    this.closeStall();
    this.done = true;
    const end = this.now(), whole = (value: number) => Math.max(0, Math.round(value));
    const startMs = this.startedAt === null || this.askedAt === null ? null : whole(this.startedAt - this.askedAt);
    return {
      kind: this.kind, stepDowns: this.stepDowns, failed,
      loadMs: this.readyAt === null ? null : whole(this.readyAt - this.createdAt),
      startMs,
      stalls: this.stalls, stallMs: whole(this.stallMs),
      dropped: this.sampled ? this.dropped : null, frames: this.sampled ? this.frames : null,
      hw: this.kind === null ? null : this.hw,
      durationMs: startMs === null ? null : whole(end - Math.max(this.startedAt!, this.askedAt!))
    };
  }
}

/** `{ dropped, frames }` of a video element (getVideoPlaybackQuality), else null: pictures, unsupported, throws. */
export function playbackQuality(element: unknown): QualitySample | null {
  try {
    const video = element as { getVideoPlaybackQuality?: () => { droppedVideoFrames: number; totalVideoFrames: number } } | null;
    if (!video || typeof video.getVideoPlaybackQuality !== 'function') return null;
    const quality = video.getVideoPlaybackQuality();
    return quality ? { dropped: quality.droppedVideoFrames, frames: quality.totalVideoFrames } : null;
  } catch { return null; }
}

/** An element's frame totals when last counted, and the source they belonged to (see newFrames). */
export interface CountedFrames extends QualitySample { src: string | null }
/**
 * The frames an element showed since it was last counted (`counted` remembers each element's totals and source): an
 * element reused by a later showing (a replay of the same file) counts only its new frames; one that loaded another
 * source since (its counters start again), or whose counters went back, counts from zero.
 */
export function newFrames(counted: WeakMap<object, CountedFrames>, element: object | null | undefined): QualitySample | null {
  if (!element) return null;
  const now = playbackQuality(element);
  if (!now) return null;
  const src = (element as { currentSrc?: unknown }).currentSrc;
  const source = typeof src === 'string' ? src : null;
  const before = counted.get(element);
  counted.set(element, { ...now, src: source });
  if (!before || before.src !== source || now.frames < before.frames || now.dropped < before.dropped) return now;
  return { dropped: now.dropped - before.dropped, frames: now.frames - before.frames };
}

const DECODE_TYPES: Partial<Record<MediaSourceKind, string>> = { vp9: VP9_TYPE, hevc: HEVC_TYPE, h264: 'video/mp4; codecs="avc1.640028"' };
const decodeChecks = new Map<MediaSourceKind, Promise<boolean | null>>();
/** Settled answers of decodeChecks, so a started copy gets its `hw` at once. */
const decodeAnswers = new Map<MediaSourceKind, boolean | null>();

/**
 * What the browser says about hardware decode of a copy's format: true (supported and power efficient), false
 * (unsupported or software), null (no check for this kind: WebP, the original; or no API, a rejection, over 300 ms).
 * Checked once per page per kind; only for reports, never for choosing a copy. A VP9 copy with transparency (`alpha`)
 * is false: Chromium (OBS's browser too) decodes alpha VP9 in software only, whatever the check says about VP9.
 */
export function hardwareDecode(kind: MediaSourceKind | null, alpha = false): Promise<boolean | null> {
  if (alpha && kind === 'vp9') return Promise.resolve(false);
  const contentType = kind ? DECODE_TYPES[kind] : undefined;
  if (!kind || !contentType) return Promise.resolve(null);
  let check = decodeChecks.get(kind);
  if (!check) {
    check = new Promise<boolean | null>(resolve => {
      const api = typeof navigator === 'undefined' ? undefined : navigator.mediaCapabilities;
      if (!api?.decodingInfo) { resolve(null); return; }
      const timer = setTimeout(() => resolve(null), CAPABILITY_BUDGET_MS);
      try {
        void api.decodingInfo({ type: 'file', video: { contentType, width: 1920, height: 1080, bitrate: 4e6, framerate: 30 } })
          .then(info => info ? !!(info.supported && info.powerEfficient) : null, () => null).then(value => { clearTimeout(timer); resolve(value); });
      } catch { clearTimeout(timer); resolve(null); }
    });
    const kindChecked = kind;
    void check.then(value => decodeAnswers.set(kindChecked, value));
    decodeChecks.set(kind, check);
  }
  return check;
}

/** The settled hardwareDecode answer for `kind` (`alpha` as there): true/false/null, or undefined while not asked or pending. */
export function knownHardwareDecode(kind: MediaSourceKind | null, alpha = false): boolean | null | undefined {
  if (alpha && kind === 'vp9') return false;
  if (!kind || !DECODE_TYPES[kind]) return null;
  return decodeAnswers.has(kind) ? decodeAnswers.get(kind)! : undefined;
}

/** Asks the VP9/HEVC/H.264 checks now (the OBS page at load), so copy choice and reports don't wait for them later. */
export function prewarmHardwareDecode(): void {
  for (const kind of Object.keys(DECODE_TYPES) as MediaSourceKind[]) void hardwareDecode(kind);
}

/** The `media-played` socket payload (the API reads it in dimabot/src/media_optimize/copy_reports.ts); never a URL. */
export function copyReportPayload(assetId: string, summary: ShowingSummary, playId: string, eventId: string | null): Record<string, unknown> {
  return { assetId, playId, ...summary, ...(eventId && /^[A-Za-z0-9_:.-]{1,100}$/.test(eventId) ? { eventId } : {}) };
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
 * After `failedUrl` failed or missed its start deadline: the next attempt state, or null when this report is stale or
 * repeated (the element's `error` and a `play()` rejection report the same failure: one failure moves one step).
 * Before the playback started, pass `elapsedMs` (into the start budget): copies whose window would be too short are
 * skipped without loading, the original never. A copy that already played hands its position to the next one
 * (`resumeAt` seconds), so it never starts again from zero.
 */
export function stepDown(attempt: PlaybackAttempt, failedUrl: string, resumeAt?: number, elapsedMs?: number): PlaybackAttempt | null {
  if (currentCandidate(attempt) !== failedUrl) return null;
  if (!hasNextCandidate(attempt)) return { ...attempt, failed: true, blocked: false };
  const next = attempt.index + 1;
  const index = attempt.budget ? firstPlayable(attempt.candidates.length, next, elapsedMs) : next;
  const candidates = [...attempt.candidates];
  // A replacement that fails before its own seek (currentTime still 0) passes on the position it was given.
  const resume = resumeAt !== undefined && !(resumeAt > 0) ? startTimeOf(failedUrl) ?? resumeAt : resumeAt;
  if (resume !== undefined) candidates[index] = withStartTime(candidates[index], resume);
  return { ...attempt, candidates, index, blocked: false };
}

/**
 * The attempt with autoplay refused (or allowed again) for `url`, or null when `url` is no longer the current
 * candidate (a late answer from a replaced element) or nothing changes.
 */
export function markBlocked(attempt: PlaybackAttempt, url: string, blocked: boolean): PlaybackAttempt | null {
  return currentCandidate(attempt) === url && attempt.blocked !== blocked ? { ...attempt, blocked } : null;
}

/** What stopMedia needs of a video, audio or picture element (duck-typed so plain node tests can pass fakes). */
export interface StoppableMedia {
  autoplay?: boolean;
  pause?: () => void;
  load?: () => void;
  removeAttribute(name: string): void;
}
/**
 * Stops a given-up or torn-down element for good, before the player moves on or reports failure: no autoplay, paused,
 * source removed and reloaded empty, so a late-loading file can never start playing (or play sound) afterwards.
 * Pictures just lose their source.
 */
export function stopMedia(element: StoppableMedia | null | undefined): void {
  if (!element) return;
  if (typeof element.pause === 'function') {
    element.autoplay = false; element.removeAttribute('autoplay');
    element.pause(); element.removeAttribute('src'); element.load?.();
  } else element.removeAttribute('src');
}

// Player start budget (dimabot/MEDIA_OPTIMIZE.md "Players"; the API's player script uses the same numbers and rules).
/** A playback must start within this long, counted from the start of the `/sources` lookup. */
export const START_BUDGET_MS = 8000;
/** The longest any copy before the original may take to start. */
export const STALL_MS = 3500;
/** Kept for the original: every copy before it is given up by START_BUDGET_MS − ORIGINAL_RESERVE_MS (5.5 s). */
export const ORIGINAL_RESERVE_MS = 2500;
/** A copy whose start window would be shorter than this is skipped without loading it. */
export const MIN_CANDIDATE_MS = 750;
const COPIES_DEADLINE_MS = START_BUDGET_MS - ORIGINAL_RESERVE_MS;

/**
 * The one hard start deadline (ms) of candidate `index` of `count`, `elapsedMs` into the start budget. A copy before
 * the original gets min(STALL_MS, (5500 − elapsed) / the copies left including it); the original, always last,
 * gets max(ORIGINAL_RESERVE_MS, START_BUDGET_MS − elapsed). Progress events never move a deadline.
 */
export function startDeadline(index: number, count: number, elapsedMs: number): number {
  if (index >= count - 1) return Math.max(ORIGINAL_RESERVE_MS, START_BUDGET_MS - elapsedMs);
  return Math.max(0, Math.min(STALL_MS, (COPIES_DEADLINE_MS - elapsedMs) / (count - 1 - index)));
}

/**
 * The deadline (ms) for `playing` of candidate `index` of `count` once a timed video's controller asks it to play
 * (PlayWatch), `elapsedMs` into that showing's play budget: the same as startDeadline (a copy STALL_MS at most,
 * clamped to the copies' 5.5 s; the original max(ORIGINAL_RESERVE_MS, START_BUDGET_MS − elapsed)), so a slow but
 * working lone original still gets the whole budget before it is failed.
 */
export function playDeadline(index: number, count: number, elapsedMs: number): number {
  return startDeadline(index, count, elapsedMs);
}

/**
 * The deadline (ms) of a copy replacing one that had started (it played, then failed): STALL_MS, the original
 * ORIGINAL_RESERVE_MS, counted from when it is watched. The start budget is spent by then, so it has its own.
 */
export function replacementDeadline(index: number, count: number): number {
  return index >= count - 1 ? ORIGINAL_RESERVE_MS : STALL_MS;
}

/** The first candidate from `from` on whose deadline is at least MIN_CANDIDATE_MS (the original always qualifies). */
function firstPlayable(count: number, from: number, elapsedMs: number | undefined): number {
  if (elapsedMs === undefined) return from;
  let index = from;
  while (index < count - 1 && startDeadline(index, count, elapsedMs) < MIN_CANDIDATE_MS) index++;
  return index;
}

/**
 * Whether a just-mounted element had already started before its deadline was armed (a cached copy whose event came
 * first): a picture that loaded; a video that plays, or, held on its first frame, that has that frame.
 */
export function alreadyStarted(element: { readyState?: number; paused?: boolean; complete?: boolean; naturalWidth?: number } | null, heldOnFirstFrame: boolean): boolean {
  if (!element) return false;
  if (typeof element.readyState === 'number') {
    return heldOnFirstFrame && element.readyState >= 2 /* HAVE_CURRENT_DATA */ || element.paused === false && element.readyState >= 3 /* HAVE_FUTURE_DATA */;
  }
  return !!element.complete && (element.naturalWidth ?? 0) > 0;
}

/**
 * Whether a timed layer video's controller holds it paused at `clock` (seconds into the alert; null = no clock: the
 * still editing canvas or a resting example, paused on frame 0): before its start time (`delay`), while the timeline
 * is paused (or its tab hidden), and from its stop time on. It is not asking the video to play then, so `playing`
 * cannot come; between its start and stop times it is.
 */
export function timedVideoHeld(clock: { time: number; playing: boolean } | null, delay: number, stop: number): boolean {
  return !clock || !clock.playing || clock.time < delay || clock.time >= stop;
}

/**
 * Whether a timed video's controller holds an element: by its last word on it (`decision`: true = asked to play,
 * false = held), or, before it ruled on the element (a just-mounted copy, a cached one included), by the alert's clock
 * now (timedVideoHeld), never simply held.
 */
export function controllerHolds(decision: boolean | undefined, clock: { time: number; playing: boolean } | null, delay: number, stop: number): boolean {
  return decision === undefined ? timedVideoHeld(clock, delay, stop) : !decision;
}

/**
 * Whether a first frame (`loadeddata`, or readyState on arming) counts as a look layer's start: while the scene
 * renderer holds the layer on frame 0 (its alert waits to be revealed), or while the layer's own timed-video controller
 * holds it paused (timedVideoHeld). Once the controller is playing it, only `playing` counts.
 */
export function firstFrameHeld(state: { rendererHolds: boolean; timed: boolean; controllerHolds: boolean }): boolean {
  return state.rendererHolds || state.timed && state.controllerHolds;
}

/**
 * A timed layer video's refused sound (autoplay with sound needs a gesture outside OBS), owned by the element that was
 * refused: a replacement copy starts with sound allowed again, and the prompt and gesture listeners end with it.
 */
export class SoundRefusal<E> {
  private element: E | null = null;
  /** Sound was refused for `element`; true when this is a new refusal (show the prompt, listen for a gesture). */
  refuse(element: E): boolean {
    if (this.element === element) return false;
    this.element = element;
    return true;
  }
  /** Whether `element` must stay muted (its own sound was refused). */
  mutes(element: E): boolean { return this.element !== null && this.element === element; }
  /** The shown element is `current`: a refusal of another (replaced) element ends; true when one ended. */
  follow(current: E): boolean { return this.element !== null && this.element !== current && this.clear(); }
  /** A gesture allowed sound, or the refused copy was replaced; true when there was a refusal to end. */
  clear(): boolean {
    const had = this.element !== null;
    this.element = null;
    return had;
  }
}

/**
 * Whether a media event means the copy started: `playing` (video and audio) or `load` (pictures). `loadeddata`
 * counts only for an alert layer that the scene renderer holds paused on its first frame (`heldOnFirstFrame`).
 * Loading progress (`progress`, `loadstart`, `loadedmetadata`, `canplay`, …) never counts and never extends a deadline.
 */
export function startsPlayback(type: string, heldOnFirstFrame = false): boolean {
  return type === 'playing' || type === 'load' || heldOnFirstFrame && type === 'loadeddata';
}

/** Timers for StallWatch (the page's own by default; tests pass a fake). */
export interface StallClock { now(): number; setTimeout(run: () => void, ms: number): unknown; clearTimeout(timer: unknown): void }
const SYSTEM_CLOCK: StallClock = {
  now: () => performance.now(),
  setTimeout: (run, ms) => setTimeout(run, ms),
  clearTimeout: timer => clearTimeout(timer as ReturnType<typeof setTimeout>)
};

/** The candidate a deadline belongs to: the request (`key`), its index and URL. */
export interface DeadlineToken { readonly key: unknown; readonly index: number; readonly url: string }

/**
 * The start budget of one playback (one per player). `begin` starts it at the `/sources` lookup; `watch` gives the
 * candidate just mounted its one hard deadline (startDeadline), bound to that candidate's token, and `expired(token)`
 * runs when it passes: the player checks the token is still current, then moves to the next candidate, or after the
 * original reports the playback as failed. Only a start (`event`, see startsPlayback) settles it; nothing extends it.
 * A step-down calls `drop` first, which cancels the old deadline at once; a timer that fires for a token that is no
 * longer the watched one does nothing. Time spent waiting for a tap (`pause`/`resume`, autoplay refused) counts
 * neither against the candidate nor against the budget; the wait belongs to that candidate and ends with `drop`.
 */
export class StallWatch {
  private readonly expired: (token: DeadlineToken) => void;
  private readonly clock: StallClock;
  private readonly deadline: (index: number, count: number, elapsedMs: number) => number;
  private key: unknown = undefined;
  private begun = 0;
  private pausedFor = 0;
  private pausedAt: number | null = null;
  private hasStarted = false;
  /** A copy of the file had started and failed: each later copy gets a fixed deadline (replacementDeadline). */
  private fixed = false;
  /** That copy was given up because it got stuck (restart(true)): the last candidate then gets no deadline at all. */
  private patient = false;
  /** The candidate whose deadline is set for the current file, the budget time it passes at, and whether it passed. */
  private token: DeadlineToken | null = null;
  private deadlineAt = 0;
  private passed = false;
  private timer: unknown = null;

  /** `deadline` gives each candidate its deadline: startDeadline, or playDeadline for PlayWatch. */
  constructor(expired: (token: DeadlineToken) => void, clock: StallClock = SYSTEM_CLOCK, deadline = startDeadline) {
    this.expired = expired; this.clock = clock; this.deadline = deadline;
  }
  /** A new file (`key` = its request): the start budget begins now. The same key again changes nothing. */
  begin(key: unknown): void {
    if (key === this.key) return;
    this.cancel();
    this.key = key; this.begun = this.clock.now(); this.pausedFor = 0; this.pausedAt = null; this.hasStarted = false;
    this.token = null; this.passed = false; this.fixed = false; this.patient = false;
  }
  /** Whether the current file has started (no deadlines after that). */
  get started(): boolean { return this.hasStarted; }
  /** Whether a budget runs (begun, not reset), for `key` when given. */
  runs(key?: unknown): boolean { return this.key !== undefined && (key === undefined || this.key === key); }
  /** Forgets the file: no budget and no deadline until the next `begin` (a new showing starts over). */
  reset(): void {
    this.cancel();
    this.key = undefined; this.pausedFor = 0; this.pausedAt = null; this.hasStarted = false; this.token = null; this.passed = false;
    this.fixed = false; this.patient = false;
  }
  /** Budget used (ms) for skipping copies on a step-down: none once a copy started, or after one had (fixed deadlines). */
  skipElapsed(): number | undefined { return this.fixed || this.hasStarted ? undefined : this.elapsed(); }
  /** Milliseconds of the start budget used so far (tap waits excluded). */
  elapsed(): number {
    const now = this.clock.now();
    return now - this.begun - this.pausedFor - (this.pausedAt === null ? 0 : now - this.pausedAt);
  }
  /**
   * Candidate `index` of `count` (`url`) is mounted for `key`: its one deadline is set the first time; watching the
   * same candidate again (a re-render, after `stop`) keeps that deadline instead of starting a new one.
   */
  watch(key: unknown, index: number, count: number, url: string, fromRecovery = false): void {
    this.begin(key);
    if (this.hasStarted) { this.cancel(); return; }
    const token = this.token;
    if (!token || token.index !== index || token.url !== url) {
      this.cancel();
      const elapsed = this.elapsed();
      const recovering = this.patient || fromRecovery;
      const deadline = recovering && index >= count - 1 ? Infinity
        : recovering || this.fixed ? replacementDeadline(index, count) : this.deadline(index, count, elapsed);
      this.token = { key, index, url }; this.deadlineAt = elapsed + deadline; this.passed = false;
    }
    this.schedule();
  }
  /** The candidate being watched now, if any (tests). */
  get current(): DeadlineToken | null { return this.token; }
  /** A media event of the watched candidate; true when it counts as the start (see startsPlayback). */
  event(type: string, heldOnFirstFrame = false): boolean {
    if (!startsPlayback(type, heldOnFirstFrame)) return false;
    this.settle();
    return true;
  }
  /** The current file started: no deadline any more. */
  settle(): void { this.cancel(); this.hasStarted = true; }
  /** Waiting for a tap (autoplay refused): the deadline and the budget stand still. */
  pause(): void {
    if (this.pausedAt !== null) return;
    this.cancel();
    this.pausedAt = this.clock.now();
  }
  resume(): void {
    if (this.pausedAt === null) return;
    this.pausedFor += this.clock.now() - this.pausedAt; this.pausedAt = null;
    this.schedule();
  }
  /** pause() while `paused`, resume() otherwise. */
  hold(paused: boolean): void { if (paused) this.pause(); else this.resume(); }
  /** Teardown or a re-render: the timer stops; the candidate's deadline is kept, never restarted. */
  stop(): void { this.cancel(); }
  /**
   * The watched candidate is given up (error, refusal, missed deadline): its deadline is cancelled now and forgotten,
   * and a tap wait it had ends with it, so the next candidate's deadline runs.
   */
  drop(): void {
    this.cancel(); this.token = null; this.passed = false;
    this.resume();
  }
  /**
   * Like drop, for a copy that failed after the file had started (it played, then erred): the copy replacing it is
   * watched again, with a fixed deadline of its own (replacementDeadline), and so is each copy after it. `patient`: the
   * copy got stuck (no error): the last candidate is then never given up for being slow, only for an error.
   */
  restart(patient = false): void {
    this.drop();
    if (this.hasStarted) { this.hasStarted = false; this.fixed = true; this.patient = patient; }
  }
  /** The play phase of a held frame inherits the same recovery deadlines as its start. */
  get recovering(): boolean { return this.patient; }
  /** Whether a deadline timer runs now (tests). */
  get watching(): boolean { return this.timer !== null; }

  private schedule(): void {
    const token = this.token;
    if (!token || this.passed || this.hasStarted || this.pausedAt !== null || this.timer !== null || this.deadlineAt === Infinity) return;
    this.timer = this.clock.setTimeout(() => {
      // A timer that outlived its candidate (cancelled too late) must not move the player.
      if (this.token !== token) return;
      this.timer = null; this.passed = true; this.expired(token);
    }, Math.max(0, this.deadlineAt - this.elapsed()));
  }
  private cancel(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
  }
}

/** Whether the page is hidden (an OBS source out of view, a background tab): media is throttled, so no stall counts. */
export function pageHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden === true;
}

/**
 * Tells one copy's real stalls apart, for the copy reports and for stuck-copy recovery. A stall begins with a `waiting`
 * after the copy played (`playing`) while the page is visible and no seek runs (`seeking` … `seeked`: a loop's wrap, a
 * resume at a position and the timed controller's seeks fire `waiting` too, and a fast one finishes before its `waiting`
 * arrives, so the element's own `seeking` can't tell); it ends with `playing`, a pause, an end, `emptied`, a seek, the
 * page hiding (`hide`) or `reset` (another copy). `begin`/`end` follow it. While it lasts, `stuck` runs when no media
 * bytes arrived (`progress`) for STALL_MS: the download stopped. One that still moves, however slowly, never counts.
 */
export class StallTracker {
  private readonly on: { begin?: () => void; end?: () => void; stuck?: () => void };
  private readonly clock: StallClock;
  private played = false;
  private seeking = false;
  private stalled = false;
  private timer: unknown = null;
  constructor(on: { begin?: () => void; end?: () => void; stuck?: () => void }, clock: StallClock = SYSTEM_CLOCK) { this.on = on; this.clock = clock; }
  /** Whether a stall of the copy lasts now. */
  get stalledNow(): boolean { return this.stalled; }
  /** A media event of the copy; `hidden`: the page is hidden now. */
  event(type: string, hidden = pageHidden()): void {
    if (type === 'waiting') {
      if (!this.played || this.seeking || hidden || this.stalled) return;
      this.stalled = true;
      this.on.begin?.();
      this.arm();
    } else if (type === 'progress') {
      if (this.stalled) this.arm();
    } else if (type === 'seeked') {
      this.seeking = false;
    } else if (type === 'playing' || type === 'seeking' || type === 'pause' || type === 'ended' || type === 'emptied') {
      if (type === 'playing') this.played = true;
      if (type === 'seeking') this.seeking = true; else if (type !== 'pause' && type !== 'ended') this.seeking = false;
      this.close();
    }
  }
  /** A download can stay stuck across a hidden interval without a second waiting event. */
  visibility(element: Element | null | undefined): void {
    if (pageHidden()) this.hide();
    else if (element instanceof HTMLVideoElement && !element.paused && !element.seeking && element.readyState < 3) this.event('waiting');
  }
  /** The page hid: an open stall ends here (hidden time is not a stall). */
  hide(): void { this.close(); }
  /** Another copy (or none): nothing has played or stalled yet. */
  reset(): void { this.close(); this.played = false; this.seeking = false; }
  private arm(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = this.clock.setTimeout(() => { this.timer = null; if (this.stalled) this.on.stuck?.(); }, STALL_MS);
  }
  private close(): void {
    if (this.timer !== null) this.clock.clearTimeout(this.timer);
    this.timer = null;
    if (!this.stalled) return;
    this.stalled = false;
    this.on.end?.();
  }
}

/** Seconds buffered from the playhead on (0 when the playhead's range is missing or unknown). */
export function bufferedAhead(element: { currentTime?: number; buffered?: { length: number; start(index: number): number; end(index: number): number } } | null | undefined): number {
  const ranges = element?.buffered, time = element?.currentTime;
  if (!ranges || typeof time !== 'number' || !Number.isFinite(time)) return 0;
  for (let index = 0; index < ranges.length; index++) if (ranges.start(index) <= time + 0.05 && time < ranges.end(index)) return ranges.end(index) - time;
  return 0;
}

/** A stuck copy holding at least this much ahead of its playhead (seconds) waits for its decoder, not its download. */
export const STUCK_AHEAD_S = 0.5;

/**
 * Whether a stuck copy (StallTracker) gives way to the next copy, which resumes where it stopped: another candidate is
 * left (the last one is never given up for a stall), the file has no transparency (its only other copy is the heavy
 * alpha original, which a stuck download would not help and may not even decode), and the playhead ran out of data.
 */
export function leavesStuckCopy(attempt: PlaybackAttempt, element: (Parameters<typeof bufferedAhead>[0] & { paused?: boolean; seeking?: boolean }) | undefined): boolean {
  return !!element && !element.paused && !element.seeking && !pageHidden() && attempt.budget && !attempt.alpha && hasNextCandidate(attempt) && bufferedAhead(element) < STUCK_AHEAD_S;
}

/** A copy of a file as its deadlines know it: the request (`key`), its index of `count`, and its URL. */
export interface PlayCopy { readonly key: unknown; readonly index: number; readonly count: number; readonly url: string }

/**
 * A layer video's deadline for `playing`, kept apart from its start: a first frame counts as the start while the video
 * is held (before its start time, or while its alert waits hidden), and then nothing watched the play request. Once the
 * start counted, the first time the copy shown is asked to play (`request`: the timed controller at the start time, or
 * the renderer's reveal for an untimed video) begins the showing's play budget; that copy, and each copy replacing it,
 * must emit `playing` within playDeadline (replacementDeadline once a copy played this showing), or `expired(token)`
 * steps down like a start deadline.
 *
 * Only a real `playing` of the copy ends it (`playing`, not one a hold paused at once): play() clears `paused` at
 * once, so the element's state says nothing. It is recorded when it comes before the request too, and a copy that
 * played this showing is never watched again (a later buffering dip is not a stall). The deadline counts only while
 * the copy is asked to play: a hold (a paused timeline, before its start time) and a gesture wait (playback refused
 * even muted) each stop it, and a step-down ends the gesture wait (it belongs to the copy) but not the hold. `reset`
 * starts a new showing; a copy still playing then (by its events) counts as played in it.
 */
export class PlayWatch {
  private readonly watch: StallWatch;
  /** The copy whose real `playing` this showing saw, and the copy playing right now by its events. */
  private played: string | null = null;
  private running: string | null = null;
  /** `played` came from the previous showing (still playing at reset), not from a `playing` seen in this one. */
  private carried = false;
  private held = false;
  private waiting = false;
  constructor(expired: (token: DeadlineToken) => void, clock: StallClock = SYSTEM_CLOCK) {
    this.watch = new StallWatch(expired, clock, playDeadline);
  }
  /** The copy is asked to play (`play`), or held; `waiting` = for a gesture. */
  request(copy: PlayCopy, state: { play: boolean; waiting: boolean }, recovering = false): void {
    const watch = this.watch;
    if (!watch.runs(copy.key)) { if (!state.play) return; watch.begin(copy.key); }
    this.held = !state.play; this.waiting = state.waiting;
    if (this.played === copy.url) return;
    if (state.play) {
      // Another copy played this showing: this one replaces it with a fixed deadline.
      if (watch.started) watch.restart();
      watch.watch(copy.key, copy.index, copy.count, copy.url, recovering);
    }
    watch.hold(this.held || this.waiting);
  }
  /** A `playing` event of `url`; `paused` = paused at once by a hold (not a start). True when it counted. */
  playing(url: string, paused = false): boolean {
    if (paused) return false;
    this.played = this.running = url; this.carried = false;
    if (this.watch.current?.url === url) this.watch.settle();
    return true;
  }
  /** The copy `url` stopped playing (paused, buffering, emptied, ended). */
  stopped(url: string): void {
    if (this.running === url) this.running = null;
    // Carried over but stopped (e.g. the previous controller paused it after the reset): it must play again here.
    if (this.carried && this.played === url) { this.played = null; this.carried = false; }
  }
  /** Whether `url` is playing right now by its own events (a real `playing`, no pause, wait or end since). */
  playingNow(url: string): boolean { return this.running === url; }
  /** Whether the copy `url` is in its play phase: asked to play, its `playing` not seen yet. */
  armedFor(url: string): boolean { return this.watch.current?.url === url && !this.watch.started && this.played !== url; }
  /** Play budget used (ms) for skipping copies on a step-down from the play phase (none with fixed deadlines). */
  skipElapsed(): number | undefined { return this.watch.skipElapsed(); }
  /** Whether a showing's play budget runs for `key`. */
  runs(key: unknown): boolean { return this.watch.runs(key); }
  /** The copy is given up: its deadline and gesture wait go; a hold stays (the budget stands still while held). */
  drop(): void {
    this.waiting = false;
    this.watch.drop();
    this.watch.hold(this.held);
  }
  /** A new showing (or teardown): no budget, no deadline; a copy still playing counts as played in it. */
  reset(): void {
    this.watch.reset();
    this.played = this.running; this.carried = this.running !== null; this.held = false; this.waiting = false;
  }
  /** The copy watched now, and whether its timer runs (tests). */
  get current(): DeadlineToken | null { return this.watch.current; }
  get watching(): boolean { return this.watch.watching; }
}

/**
 * A layer video's copy is asked to play (`play`: the timed controller at its start time, or the renderer's reveal), or
 * held; `waiting` = for a gesture. Before the copy started: held with its first frame in, it counts as started (a
 * paused editor must not expire a working copy whose `loadeddata` came while it was asked to play); otherwise only a
 * gesture wait stops its start deadline. After a frame-0 start, the play deadline follows (PlayWatch). The element's
 * `paused` and `readyState` never stand for `playing`.
 */
export function askToPlay(watches: { start: StallWatch; play: PlayWatch }, copy: PlayCopy, element: { readyState: number }, state: { play: boolean; waiting: boolean }): void {
  if (!watches.start.started) {
    if (!state.play && element.readyState >= 2 /* HAVE_CURRENT_DATA */) { watches.start.settle(); return; }
    watches.start.hold(state.waiting);
    return;
  }
  watches.play.request(copy, state, watches.start.recovering);
}

/**
 * A layer copy failed (error, refusal, missed deadline): `elapsed` is the budget its step-down skips copies with, and
 * `stepped()` runs once it stepped down. A copy in its play phase (frame 0 shown, never played) passes the play deadline
 * on to the next copy; before any start the start budget goes on; after a start (it played, then failed) the next copy
 * gets a fixed deadline of its own (StallWatch.restart; `stuck`: patient with the last one).
 */
export function copyFailed(watches: { start: StallWatch; play: PlayWatch }, url: string, stuck = false): { elapsed: number | undefined; stepped: () => void } {
  const playPhase = watches.play.armedFor(url);
  return {
    elapsed: playPhase ? watches.play.skipElapsed() : watches.start.skipElapsed(),
    stepped: () => { if (playPhase) watches.start.drop(); else watches.start.restart(stuck); watches.play.drop(); }
  };
}

/**
 * What a timed video's controller does with a play() rejection: sound refused → go on muted and offer sound ('mute');
 * refused even muted (a muted placement, volume 0, a power-saving phone) → wait for a gesture ('wait'); no playable
 * source → the copy failed ('fail'); anything else (play() interrupted by a pause or a new source) → nothing.
 */
export function playRejected(name: string | undefined, muted: boolean): 'mute' | 'wait' | 'fail' | 'ignore' {
  if (name === 'NotAllowedError') return muted ? 'wait' : 'mute';
  return name === 'NotSupportedError' ? 'fail' : 'ignore';
}

/**
 * Whether the controller calls play() now: asked, paused, no play() pending, and not waiting for a gesture (the click
 * itself calls it, inside the gesture; a play() pending from a tick would make that click's call skip).
 */
export function callsPlay(state: { play: boolean; paused: boolean; pending: boolean; waiting: boolean }): boolean {
  return state.play && state.paused && !state.pending && !state.waiting;
}

/** Taken when play() is called: the attempt and the source it plays. */
export interface PlayTicket { readonly attempt: PlaybackAttempt; readonly url: string | null }
export function playTicket(attempt: PlaybackAttempt, url: string | null): PlayTicket { return { attempt, url }; }
/**
 * Whether a play() result still belongs to the copy shown: the same attempt (no step-down or retry since), the same
 * source, and for a trigger file that source is its current candidate. A result for a replaced copy changes nothing,
 * even while Angular has not removed its element yet.
 */
export function ticketCurrent(ticket: PlayTicket, attempt: PlaybackAttempt, url: string | null): boolean {
  if (ticket.attempt !== attempt || ticket.url !== url) return false;
  return !attempt.candidates.length || currentCandidate(attempt) === url;
}
