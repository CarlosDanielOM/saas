/**
 * The interaction recorder itself. It is loaded on demand (its own lazy chunk) only after the
 * signed-in creator has turned replay on, and it attaches its listeners only while one of their
 * own safe dashboard pages is showing.
 *
 * What it records: page opens, clicks and taps, mouse movement (sampled), page scroll, toggles and
 * selects changing (never their value), form submits, invalid forms and generic app errors, each
 * with the viewport size and a schematic of visible controls (see replay-schematic.ts).
 * What it never records: keystrokes, text, field values, URLs, attributes, ids, HTML or media.
 *
 * Network: batches go through `send` (the authenticated API client). Any failure stops the
 * recorder and drops whatever is still queued; it does not retry.
 */

import {
  REPLAY_LIMITS,
  clampInt,
  normalizePoint,
  replayBatchBytes,
  replaySessionIdFromBytes,
  scrollPercent,
  type ReplayBatch,
  type ReplayBox,
  type ReplayFrame,
  type ReplayKind,
  type ReplayPage
} from './replay-contract';
import { browserSchematicView, collectReplayBoxes, isInPrivateZone, isSensitiveField, replayControlOf, replayRoleOf } from './replay-schematic';

export type ReplayStopReason = 'failed' | 'blocked' | 'unsupported';

export interface ReplayCaptureOptions {
  win: Window;
  /** The saved replay preference version (>= 1) the frames are sent under. */
  version: number;
  /** Sends one batch; resolves false on any non-success. */
  send: (batch: ReplayBatch) => Promise<boolean>;
  /** Re-checked before every request and session: same identity, consent still on, no opt-out. */
  allowed: () => boolean;
  /** The recorder stopped itself (and already dropped its queue). */
  onStop: (reason: ReplayStopReason) => void;
  newSessionId: () => string | null;
  /** Monotonic clock in ms (performance.now). */
  now?: () => number;
  /** Override for tests. */
  boxes?: (extra: readonly Element[]) => ReplayBox[];
}

interface Session {
  id: string;
  startedAt: number;
  seq: number;
  lastMs: number;
}

interface QueuedBatch {
  batch: ReplayBatch;
  firstAt: number;
  closed: boolean;
}

const OPEN_DELAY_MS = 300;
const MOVE_GAP_MS = 2000;
const MOVE_MIN_DISTANCE = 40;
const SCROLL_SETTLE_MS = 300;
const SCROLL_GAP_MS = 1000;
const CLICKS_PER_SECOND = 8;
const LABEL_ECHO_MS = 60;
const CHANGE_GAP_MS = 250;
const INVALID_GAP_MS = 1000;
const ERROR_GAP_MS = 2000;
const INVALID_CHECK_MS = 350;
const BOX_CACHE_MS = 250;
/** Stop taking new frames while this many wait to be sent (the API or network is slow). */
const MAX_BACKLOG_FRAMES = 120;
const CHANGE_TYPES = new Set(['checkbox', 'radio', 'range', 'color']);

export class ReplayCapture {
  private readonly win: Window;
  private readonly doc: Document;
  private readonly now: () => number;
  private page: ReplayPage | null = null;
  private paused = true;
  private attached = false;
  private disposed = false;
  private session: Session | null = null;
  private queue: QueuedBatch[] = [];
  private inFlight = false;
  private lastPostAt = -Infinity;
  private sendTimer: number | null = null;
  private idleTimer: number | null = null;
  private openTimer: number | null = null;
  private invalidTimer: number | null = null;
  private scrollTimer: number | null = null;
  private moveTimer: number | null = null;
  private lastMoveAt = -Infinity;
  private lastMove: { x: number; y: number } | null = null;
  private pendingMove: { x: number; y: number } | null = null;
  private lastScrollAt = -Infinity;
  private recentClicks: number[] = [];
  private lastKindAt: Partial<Record<ReplayKind, number>> = {};
  private boxCache: { at: number; key: string; boxes: ReplayBox[] } | null = null;

  constructor(private readonly options: ReplayCaptureOptions) {
    this.win = options.win;
    this.doc = options.win.document;
    this.now = options.now ?? (() => this.win.performance.now());
  }

  /** A safe page is showing (first time, after navigation, or the same page again). */
  show(page: ReplayPage): void {
    if (this.disposed) return;
    this.attach();
    const changed = page !== this.page;
    this.page = page;
    this.paused = false;
    if (changed || !this.session) this.scheduleOpen();
  }

  /** A navigation started: drop events until the next page is known. */
  pause(): void {
    this.paused = true;
    this.clearPending();
  }

  private clearPending(): void {
    this.pendingMove = null;
    this.boxCache = null;
    this.clearTimer('openTimer');
    this.clearTimer('invalidTimer');
    this.clearTimer('moveTimer');
    this.clearTimer('scrollTimer');
  }

  /** Left the safe pages: end the session, stop listening, send what is queued. */
  leave(): void {
    if (this.disposed) return;
    this.pause();
    this.page = null;
    this.endSession();
    this.detach();
  }

  /** Stops everything at once and drops anything not sent yet. Idempotent. */
  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    this.paused = true;
    this.page = null;
    this.session = null;
    this.queue = [];
    this.detach();
    for (const timer of ['sendTimer', 'idleTimer', 'openTimer', 'invalidTimer', 'scrollTimer', 'moveTimer'] as const) {
      this.clearTimer(timer);
    }
  }

  get isDisposed(): boolean {
    return this.disposed;
  }

  /** The app showed or hit a generic error (failed request, error toast). No details are kept. */
  noteError(): void {
    if (!this.attached || this.paused || this.doc.visibilityState === 'hidden') return;
    this.emit('error', null, []);
  }

  // ---------------------------------------------------------------------------------------------
  // Listeners

  private readonly onClick = (event: MouseEvent): void => {
    const target = event.target instanceof Element ? event.target : null;
    if (!target || isInPrivateZone(target)) return;
    const at = this.now();
    this.recentClicks = this.recentClicks.filter((time) => at - time < 1000);
    // A label click also dispatches a click on its control: count that once.
    const previous = this.recentClicks[this.recentClicks.length - 1];
    if (previous !== undefined && at - previous < LABEL_ECHO_MS) return;
    if (this.recentClicks.length >= CLICKS_PER_SECOND) return;
    this.recentClicks.push(at);
    const control = replayControlOf(target);
    let point: { x: number; y: number } | null = { x: event.clientX, y: event.clientY };
    if (event.detail === 0 && event.clientX === 0 && event.clientY === 0) {
      // Keyboard activation: use the middle of the control it activated.
      const rect = (control ?? target).getBoundingClientRect();
      point = rect.width > 0 && rect.height > 0 ? { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 } : null;
    }
    this.emit('click', point, control ? [control] : [target]);
    if (control && replayRoleOf(control) === 'save') this.scheduleInvalidCheck();
  };

  private readonly onPointerMove = (event: PointerEvent): void => {
    if (event.pointerType !== 'mouse' && event.pointerType !== 'pen') return;
    if (this.paused) return;
    const target = event.target instanceof Element ? event.target : null;
    if (!target || isInPrivateZone(target)) return;
    this.pendingMove = { x: event.clientX, y: event.clientY };
    const wait = this.lastMoveAt + MOVE_GAP_MS - this.now();
    if (wait <= 0) this.flushMove();
    else if (this.moveTimer === null) this.moveTimer = this.win.setTimeout(() => this.flushMove(), wait);
  };

  private readonly onScroll = (): void => {
    if (this.paused) return;
    this.clearTimer('scrollTimer');
    this.scrollTimer = this.win.setTimeout(() => {
      this.scrollTimer = null;
      const wait = this.lastScrollAt + SCROLL_GAP_MS - this.now();
      if (wait > 0) {
        this.scrollTimer = this.win.setTimeout(() => this.onScroll(), wait);
        return;
      }
      this.lastScrollAt = this.now();
      this.emit('scroll', null, []);
    }, SCROLL_SETTLE_MS);
  };

  private readonly onChange = (event: Event): void => {
    const target = event.target instanceof Element ? event.target : null;
    if (!target || isInPrivateZone(target) || isSensitiveField(target)) return;
    const isToggle = target.tagName === 'INPUT' && CHANGE_TYPES.has((target as HTMLInputElement).type);
    if (!isToggle && target.tagName !== 'SELECT') return;
    if (!this.spaced('change', CHANGE_GAP_MS)) return;
    this.emit('change', null, [target]);
  };

  private readonly onSubmit = (event: Event): void => {
    const target = event.target instanceof Element ? event.target : null;
    if (!target || isInPrivateZone(target)) return;
    this.emit('submit', null, [target]);
    this.scheduleInvalidCheck();
  };

  private readonly onInvalid = (event: Event): void => {
    const target = event.target instanceof Element ? event.target : null;
    if (!target || isInPrivateZone(target)) return;
    if (!this.spaced('invalid', INVALID_GAP_MS)) return;
    this.emit('invalid', null, [target]);
  };

  private readonly onVisibility = (): void => {
    if (this.doc.visibilityState === 'hidden') {
      this.onPageHide();
      return;
    }
    if (this.page && !this.paused) this.scheduleOpen();
  };

  private readonly onPageHide = (): void => {
    this.clearPending();
    this.endSession();
    // The page is going away: send the next batch now (keepalive) instead of waiting out the gap.
    if (!this.disposed && !this.inFlight && this.queue.length) {
      this.clearTimer('sendTimer');
      void this.sendHead();
    }
  };

  private attach(): void {
    if (this.attached || this.disposed) return;
    this.attached = true;
    const passive = { capture: true, passive: true } as const;
    this.doc.addEventListener('click', this.onClick, passive);
    this.doc.addEventListener('pointermove', this.onPointerMove, passive);
    this.doc.addEventListener('change', this.onChange, passive);
    this.doc.addEventListener('submit', this.onSubmit, passive);
    this.doc.addEventListener('invalid', this.onInvalid, passive);
    this.doc.addEventListener('visibilitychange', this.onVisibility);
    this.win.addEventListener('scroll', this.onScroll, { passive: true });
    this.win.addEventListener('pagehide', this.onPageHide);
  }

  private detach(): void {
    if (!this.attached) return;
    this.attached = false;
    const capture = { capture: true } as const;
    this.doc.removeEventListener('click', this.onClick, capture);
    this.doc.removeEventListener('pointermove', this.onPointerMove, capture);
    this.doc.removeEventListener('change', this.onChange, capture);
    this.doc.removeEventListener('submit', this.onSubmit, capture);
    this.doc.removeEventListener('invalid', this.onInvalid, capture);
    this.doc.removeEventListener('visibilitychange', this.onVisibility);
    this.win.removeEventListener('scroll', this.onScroll);
    this.win.removeEventListener('pagehide', this.onPageHide);
  }

  // ---------------------------------------------------------------------------------------------
  // Frames and sessions

  private scheduleOpen(): void {
    this.clearTimer('openTimer');
    if (this.doc.visibilityState === 'hidden') return;
    this.openTimer = this.win.setTimeout(() => {
      this.openTimer = null;
      this.emit('open', null, []);
    }, OPEN_DELAY_MS);
  }

  private flushMove(): void {
    this.clearTimer('moveTimer');
    const move = this.pendingMove;
    this.pendingMove = null;
    if (!move || this.paused) return;
    const width = this.win.innerWidth;
    const height = this.win.innerHeight;
    const next = normalizePoint(move.x, move.y, width, height);
    const last = this.lastMove;
    if (last && Math.hypot(next.x - last.x, next.y - last.y) < MOVE_MIN_DISTANCE) return;
    this.lastMove = next;
    this.lastMoveAt = this.now();
    this.emit('move', move, []);
  }

  private scheduleInvalidCheck(): void {
    this.clearTimer('invalidTimer');
    this.invalidTimer = this.win.setTimeout(() => {
      this.invalidTimer = null;
      if (this.paused) return;
      const invalid = Array.from(this.doc.querySelectorAll('[aria-invalid="true"]')).find(
        (el) => el.getClientRects().length > 0 && !isInPrivateZone(el)
      );
      if (invalid && this.spaced('invalid', INVALID_GAP_MS)) this.emit('invalid', null, [invalid]);
    }, INVALID_CHECK_MS);
  }

  private spaced(kind: ReplayKind, gap: number): boolean {
    const at = this.now();
    const last = this.lastKindAt[kind];
    if (last !== undefined && at - last < gap) return false;
    this.lastKindAt[kind] = at;
    return true;
  }

  private emit(kind: ReplayKind, point: { x: number; y: number } | null, extra: readonly Element[]): void {
    const page = this.page;
    if (this.disposed || !this.attached || this.paused || !page || this.doc.visibilityState === 'hidden') return;
    if (kind === 'error' && !this.spaced('error', ERROR_GAP_MS)) return;
    if (this.backlog() >= MAX_BACKLOG_FRAMES) return;
    // A page that was just opened is recorded first, then this action.
    const pendingOpen = this.openTimer !== null;
    if (pendingOpen) this.clearTimer('openTimer');
    let needOpen = kind !== 'open' && pendingOpen;
    if (!this.session || !this.hasRoom(this.session, needOpen ? 2 : 1)) {
      // Every session starts with the page it is on (rotates at 600 frames or 30 minutes).
      if (!this.startSession()) return;
      needOpen = kind !== 'open';
    }
    if (needOpen) this.push(this.frame('open', page, null, []));
    this.push(this.frame(kind, page, point, extra));
  }

  private hasRoom(session: Session, frames: number): boolean {
    return session.seq + frames <= REPLAY_LIMITS.framesPerSession && this.now() - session.startedAt < REPLAY_LIMITS.sessionMs;
  }

  /** Ends the current session (if any) and starts a new one. False when none can start. */
  private startSession(): boolean {
    if (this.session) this.endSession();
    if (!this.options.allowed()) {
      this.stop('blocked');
      return false;
    }
    const id = this.options.newSessionId();
    if (!id) {
      this.stop('unsupported');
      return false;
    }
    this.session = { id, startedAt: this.now(), seq: 0, lastMs: 0 };
    return true;
  }

  private endSession(): void {
    const session = this.session;
    this.session = null;
    this.clearTimer('idleTimer');
    if (!session) return;
    for (const entry of this.queue) if (entry.batch.session === session.id) entry.closed = true;
    this.scheduleSend();
  }

  private frame(kind: ReplayKind, page: ReplayPage, point: { x: number; y: number } | null, extra: readonly Element[]): ReplayFrame {
    const session = this.session as Session;
    const width = clampInt(this.win.innerWidth, 1, 10000);
    const height = clampInt(this.win.innerHeight, 1, 10000);
    const ms = clampInt(this.now() - session.startedAt, session.lastMs, REPLAY_LIMITS.sessionMs);
    session.lastMs = ms;
    const pointer = point ? normalizePoint(point.x, point.y, this.win.innerWidth, this.win.innerHeight) : { x: 0, y: 0 };
    const root = this.doc.documentElement;
    return {
      seq: session.seq++,
      ms,
      page,
      kind,
      width,
      height,
      x: pointer.x,
      y: pointer.y,
      scroll: scrollPercent(this.win.scrollY, root ? root.scrollHeight : 0, this.win.innerHeight),
      boxes: this.boxes(extra)
    };
  }

  private boxes(extra: readonly Element[]): ReplayBox[] {
    if (this.options.boxes) return this.options.boxes(extra);
    const at = this.now();
    const key = `${this.win.innerWidth}x${this.win.innerHeight}@${Math.round(this.win.scrollY)}`;
    const cached = this.boxCache;
    if (cached && !extra.length && cached.key === key && at - cached.at < BOX_CACHE_MS) return cached.boxes;
    let boxes: ReplayBox[] = [];
    try {
      boxes = collectReplayBoxes(browserSchematicView(this.win), extra);
    } catch {
      boxes = [];
    }
    this.boxCache = { at, key, boxes };
    return boxes;
  }

  private push(frame: ReplayFrame): void {
    const session = this.session;
    if (!session) return;
    const last = this.queue[this.queue.length - 1];
    if (
      last &&
      !last.closed &&
      last.batch.session === session.id &&
      last.batch.frames.length < REPLAY_LIMITS.framesPerBatch &&
      replayBatchBytes({ ...last.batch, frames: [...last.batch.frames, frame] }) <= REPLAY_LIMITS.batchBytes
    ) {
      last.batch.frames.push(frame);
      if (last.batch.frames.length >= REPLAY_LIMITS.framesPerBatch) last.closed = true;
    } else {
      if (last && last.batch.session === session.id) last.closed = true;
      this.queue.push({ batch: { session: session.id, version: this.options.version, frames: [frame] }, firstAt: this.now(), closed: false });
    }
    this.clearTimer('idleTimer');
    this.idleTimer = this.win.setTimeout(() => {
      this.idleTimer = null;
      this.endSession();
    }, REPLAY_LIMITS.idleMs);
    this.scheduleSend();
  }

  private backlog(): number {
    return this.queue.reduce((total, entry) => total + entry.batch.frames.length, 0);
  }

  // ---------------------------------------------------------------------------------------------
  // Sending

  private scheduleSend(): void {
    if (this.disposed || this.inFlight) return;
    this.clearTimer('sendTimer');
    const head = this.queue[0];
    if (!head) return;
    const at = this.now();
    const due = Math.max(head.closed ? at : head.firstAt + REPLAY_LIMITS.flushDelayMs, this.lastPostAt + REPLAY_LIMITS.minPostGapMs);
    if (due <= at) {
      void this.sendHead();
      return;
    }
    this.sendTimer = this.win.setTimeout(() => {
      this.sendTimer = null;
      this.scheduleSend();
    }, due - at);
  }

  private async sendHead(): Promise<void> {
    const head = this.queue[0];
    if (!head || this.disposed || this.inFlight) return;
    if (!this.options.allowed()) {
      this.stop('blocked');
      return;
    }
    head.closed = true;
    this.inFlight = true;
    let ok = false;
    try {
      ok = await this.options.send(head.batch);
    } catch {
      ok = false;
    }
    this.inFlight = false;
    this.lastPostAt = this.now();
    if (this.disposed) return;
    if (!ok) {
      this.stop('failed');
      return;
    }
    if (this.queue[0] === head) this.queue.shift();
    this.scheduleSend();
  }

  private stop(reason: ReplayStopReason): void {
    if (this.disposed) return;
    this.dispose();
    this.options.onStop(reason);
  }

  private clearTimer(name: 'sendTimer' | 'idleTimer' | 'openTimer' | 'invalidTimer' | 'scrollTimer' | 'moveTimer'): void {
    const handle = this[name];
    if (handle !== null) this.win.clearTimeout(handle);
    this[name] = null;
  }
}

/** A random lowercase UUIDv4, or null when the browser has no secure random source. */
export function browserReplaySessionId(win: Window): string | null {
  try {
    const crypto = win.crypto;
    if (typeof crypto?.randomUUID === 'function') return crypto.randomUUID().toLowerCase();
    if (typeof crypto?.getRandomValues !== 'function') return null;
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return replaySessionIdFromBytes(bytes);
  } catch {
    return null;
  }
}
