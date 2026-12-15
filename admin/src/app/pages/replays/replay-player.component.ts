import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, computed, inject, input, signal, viewChild } from '@angular/core';

import { ReplayDetail, ReplayFrame } from '../../services/replays-api.service';
import { plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { ReplayLegendComponent } from './replay-legend.component';
import { ReplayTrailComponent } from './replay-trail.component';
import {
  Hotspot,
  ROLE_LABEL,
  TrailEvent,
  buildTrail,
  cleanFrames,
  clock,
  eventAt,
  findHotspots,
  frameAt,
  hasPointer,
  isContainer,
  pageLabel,
  screenLabel,
  span,
} from './replay-model';

const SPEEDS = [1, 2, 4, 8] as const;
type Speed = (typeof SPEEDS)[number];
/** Skip quiet parts: a gap longer than this between two frames is jumped over… */
const IDLE_GAP_MS = 3000;
/** …after the last frame has been on screen this long, landing this long before the next one. */
const IDLE_HOLD_MS = 900;
const IDLE_LEAD_MS = 350;
/** A press shows its ring this long while playing. */
const PRESS_MS = 700;
/** Pointer positions this recent are drawn as a fading trail. */
const GHOST_MS = 1200;
/** Watch a friction moment from a little before it. */
const LEAD_IN_MS = 1500;
/** Keyboard seeking on the timeline: arrows, Page Up/Down. The slider itself moves in whole milliseconds. */
const ARROW_STEP_MS = 1000;
const PAGE_STEP_MS = 10_000;

/**
 * Plays one recorded session as a masked wireframe: the recorded boxes of safe controls, the pointer and presses,
 * scrolling and page changes, in real time or faster. Below it: the moments that may show friction and the full
 * event trail; both seek the player. Everything drawn comes from the frames; no screen text exists to show.
 */
@Component({
  selector: 'app-replay-player',
  templateUrl: './replay-player.component.html',
  styleUrl: './replay-player.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, ReplayLegendComponent, ReplayTrailComponent],
})
export class ReplayPlayerComponent {
  readonly session = input.required<ReplayDetail>();

  readonly speeds = SPEEDS;
  readonly frames = computed(() => cleanFrames(this.session().frames));
  readonly duration = computed(() => {
    const frames = this.frames();
    return Math.max(this.session().duration_ms || 0, frames.length ? frames[frames.length - 1].ms : 0);
  });
  /** A single moment (one frame, or every frame at 0 ms) has nothing to play or seek through. */
  readonly still = computed(() => this.duration() <= 0);

  readonly clockMs = signal(0);
  /** A frame picked exactly (step, trail): several frames can share one time. */
  private readonly pinned = signal<number | null>(null);
  readonly playing = signal(false);
  readonly speed = signal<Speed>(1);
  readonly skipIdle = signal(true);
  readonly skipNote = signal<string | null>(null);
  readonly announce = signal('');

  readonly index = computed(() => this.pinned() ?? frameAt(this.frames(), this.clockMs()));
  readonly frame = computed<ReplayFrame | null>(() => this.frames()[this.index()] ?? null);
  readonly hotspots = computed(() => findHotspots(this.frames()));
  readonly trail = computed(() => buildTrail(this.frames(), this.hotspots()));
  readonly eventPos = computed(() => eventAt(this.trail(), this.index()));

  readonly aspect = computed(() => {
    const frame = this.frame();
    return frame ? frame.width / frame.height : 16 / 9;
  });
  readonly pageName = computed(() => pageLabel(this.frame()?.page ?? ''));
  readonly screen = computed(() => {
    const frame = this.frame();
    return frame ? screenLabel(frame.width, frame.height) : '';
  });
  readonly now = computed(() => this.trail()[this.eventPos()]?.text ?? (this.frames().length ? 'Nothing has happened yet' : ''));
  readonly timeText = computed(() => `${clock(this.clockMs())} / ${clock(this.duration())}`);
  readonly valueText = computed(() => `${span(this.clockMs())} of ${span(this.duration())}, ${this.pageName()}`);
  readonly pct = computed(() => (this.still() ? 0 : Math.min(1, this.clockMs() / this.duration())));

  /** Boxes in drawing order: containers under controls, a dialog over everything outside it. */
  readonly boxes = computed(() => {
    const frame = this.frame();
    if (!frame) return [];
    const dialogs = frame.boxes.filter((box) => box.role === 'dialog');
    const inside = (x: number, y: number) => dialogs.some((d) => x >= d.x && x <= d.x + d.w && y >= d.y && y <= d.y + d.h);
    return frame.boxes.map((box) => {
      const container = isContainer(box.role);
      const z = box.role === 'dialog' ? 3 : container ? 1 : dialogs.length && inside(box.x + box.w / 2, box.y + box.h / 2) ? 4 : 2;
      return {
        role: box.role,
        z,
        left: box.x / 10, top: box.y / 10, width: box.w / 10, height: box.h / 10,
        // Room for a word: at least ~11% wide and ~3% tall.
        label: box.w >= 110 && box.h >= 30 ? ROLE_LABEL[box.role].short : null,
      };
    });
  });

  readonly pointer = computed(() => {
    const frames = this.frames();
    const i = this.index();
    const current = frames[i];
    if (!current) return null;
    for (let k = i; k >= 0 && i - k < 240; k--) {
      const frame = frames[k];
      if (frame.page !== current.page) return null;
      if (hasPointer(frame)) return { x: frame.x / 10, y: frame.y / 10, stale: current.ms - frame.ms > 4000 };
    }
    return null;
  });
  /** Where the pointer just was: a short fading trail. */
  readonly ghosts = computed(() => {
    const frames = this.frames();
    const i = this.index();
    const current = frames[i];
    const dots: Array<{ x: number; y: number; fade: number }> = [];
    if (!current) return dots;
    for (let k = i - 1; k >= 0 && dots.length < 6; k--) {
      const frame = frames[k];
      if (frame.page !== current.page || current.ms - frame.ms > GHOST_MS) break;
      if (hasPointer(frame)) dots.push({ x: frame.x / 10, y: frame.y / 10, fade: 1 - (current.ms - frame.ms) / GHOST_MS });
    }
    return dots;
  });
  /** The press on screen now: animated while playing, a still ring when paused on it. */
  readonly pressNow = computed(() => {
    const frame = this.frame();
    if (!frame || frame.kind !== 'click' || !hasPointer(frame)) return null;
    if (this.playing() && this.clockMs() - frame.ms > PRESS_MS) return null;
    return { key: this.index(), x: frame.x / 10, y: frame.y / 10 };
  });
  /** Repeated presses being replayed: one ring per press. */
  readonly repeatRings = computed(() => {
    const frame = this.frame();
    const ms = this.clockMs();
    const spot = this.hotspots().find((s) => s.type === 'repeat' && s.page === frame?.page && ms >= s.ms - 100 && ms <= s.endMs + 1500);
    return spot ? spot.points.map((point) => ({ x: point.x / 10, y: point.y / 10 })) : [];
  });
  /** An error or refused input shown as a banner on the screen for a moment. */
  readonly flag = computed(() => {
    const frames = this.frames();
    const ms = this.clockMs();
    const current = frames[this.index()];
    if (!current) return null;
    for (let k = this.index(); k >= 0; k--) {
      const frame = frames[k];
      // Only on the page it happened on: a new page starts clean.
      if (ms - frame.ms > 2500 || frame.page !== current.page) break;
      if (frame.kind === 'error') return { tone: 'danger', text: 'Error shown' };
      if (frame.kind === 'invalid') return { tone: 'warn', text: 'Input refused' };
    }
    return null;
  });
  readonly scroll = computed(() => this.frame()?.scroll ?? 0);

  readonly stageLabel = computed(() => {
    const frame = this.frame();
    if (!frame) return 'No frames';
    const controls = frame.boxes.filter((box) => !isContainer(box.role)).length;
    return `Masked wireframe at ${clock(frame.ms)}: ${this.pageName()}, ${this.screen()}, ${plural(controls, 'recorded control')}, scrolled to ${frame.scroll}%. ${this.now()}.`;
  });

  /** Page visits as bands under the timeline, and friction moments as ticks. */
  readonly bands = computed(() => {
    const total = this.duration();
    const visits: Array<{ page: string; ms: number }> = [];
    for (const frame of this.frames()) {
      if (!visits.length || visits[visits.length - 1].page !== frame.page) visits.push({ page: frame.page, ms: frame.ms });
    }
    return visits.map((visit, i) => {
      // A recording with no length: the page it ends on fills the bar.
      if (total <= 0) return { left: 0, width: i === visits.length - 1 ? 100 : 0, page: pageLabel(visit.page), odd: i % 2 === 1 };
      const end = visits[i + 1]?.ms ?? total;
      return { left: (visit.ms / total) * 100, width: Math.max(0, ((end - visit.ms) / total) * 100), page: pageLabel(visit.page), odd: i % 2 === 1 };
    });
  });
  readonly ticks = computed(() => {
    const total = this.duration();
    return this.hotspots().map((spot) => ({ left: total > 0 ? (spot.ms / total) * 100 : 0, type: spot.type }));
  });

  private readonly view = viewChild<ElementRef<HTMLElement>>('view');

  private raf = 0;
  private last = 0;
  private noteTimer: ReturnType<typeof setTimeout> | undefined;
  /** While watching a friction moment, quiet parts are not skipped before it starts (the lead-in plays). */
  private leadUntil = -1;

  constructor() {
    const destroyRef = inject(DestroyRef);
    destroyRef.onDestroy(() => {
      cancelAnimationFrame(this.raf);
      clearTimeout(this.noteTimer);
    });
  }

  // ---------- Playback ----------

  toggle(): void {
    if (this.playing()) this.pause();
    else this.play();
  }

  play(): void {
    if (!this.frames().length || this.still()) return;
    if (this.clockMs() >= this.duration()) this.seek(0);
    this.pinned.set(null);
    this.playing.set(true);
    this.last = performance.now();
    cancelAnimationFrame(this.raf);
    this.raf = requestAnimationFrame((now) => this.tick(now));
  }

  pause(): void {
    this.playing.set(false);
    cancelAnimationFrame(this.raf);
  }

  private tick(now: number): void {
    if (!this.playing()) return;
    // A hidden tab pauses animation frames: never jump ahead by the time it was hidden.
    const elapsed = Math.min(now - this.last, 250);
    this.last = now;
    let next = this.clockMs() + elapsed * this.speed();
    if (this.skipIdle() && this.clockMs() >= this.leadUntil) {
      const frames = this.frames();
      const i = frameAt(frames, this.clockMs());
      // Before the first frame, the quiet part starts at 0.
      const started = frames[i].ms <= this.clockMs();
      const fromMs = started ? frames[i].ms : 0;
      const after = started ? frames[i + 1] : frames[i];
      const target = after ? after.ms : this.duration();
      const held = started ? this.clockMs() >= fromMs + IDLE_HOLD_MS : true;
      if (target - fromMs > IDLE_GAP_MS && held && next < target - IDLE_LEAD_MS) {
        const land = after ? target - IDLE_LEAD_MS : target;
        this.note(`Skipped ${span(land - this.clockMs())} with nothing recorded`);
        next = land;
      }
    }
    if (next >= this.duration()) {
      this.clockMs.set(this.duration());
      this.pause();
      this.announce.set('End of the recording.');
      return;
    }
    this.clockMs.set(next);
    this.raf = requestAnimationFrame((time) => this.tick(time));
  }

  seek(ms: number): void {
    this.pinned.set(null);
    this.leadUntil = -1;
    this.clockMs.set(Math.min(this.duration(), Math.max(0, Math.round(ms))));
    this.last = performance.now();
  }

  onSeek(event: Event): void {
    this.seek(Number((event.target as HTMLInputElement).value));
  }

  /** The slider moves in milliseconds, so keys get useful steps: arrows 1 s, Page Up/Down 10 s, Home/End. */
  onSeekKey(event: KeyboardEvent): void {
    if (event.altKey || event.ctrlKey || event.metaKey || this.still()) return;
    const steps: Record<string, number> = { ArrowRight: ARROW_STEP_MS, ArrowUp: ARROW_STEP_MS, ArrowLeft: -ARROW_STEP_MS, ArrowDown: -ARROW_STEP_MS, PageUp: PAGE_STEP_MS, PageDown: -PAGE_STEP_MS };
    const key = event.key;
    if (key !== 'Home' && key !== 'End' && !(key in steps)) return;
    event.preventDefault();
    this.seek(key === 'Home' ? 0 : key === 'End' ? this.duration() : this.clockMs() + steps[key]);
  }

  setSpeed(speed: Speed): void {
    this.speed.set(speed);
  }

  toggleIdle(): void {
    this.skipIdle.update((on) => !on);
  }

  /**
   * Go to one event exactly and stop there. Several scrolls folded into one event land on its last frame, where the
   * page is at the position the event names.
   */
  jump(event: TrailEvent): void {
    this.pause();
    const ms = this.landMs(event);
    this.leadUntil = -1;
    this.clockMs.set(ms);
    this.pinned.set(event.endIndex);
    this.say(ms, event.text, event.page);
  }

  private landMs(event: TrailEvent): number {
    return this.frames()[event.endIndex]?.ms ?? event.ms;
  }

  next(): void {
    const trail = this.trail();
    const target = trail[this.eventPos() + 1];
    if (target) this.jump(target);
    else if (trail.length) {
      this.pause();
      this.seek(this.duration());
      this.announce.set('End of the recording.');
    }
  }

  previous(): void {
    const trail = this.trail();
    const pos = this.eventPos();
    const current = trail[pos];
    // Mid-way through or past an event: back to it first, like a music player.
    if (current && (this.index() !== current.endIndex || this.clockMs() > this.landMs(current) + 600)) this.jump(current);
    else if (pos > 0) this.jump(trail[pos - 1]);
    else {
      this.pause();
      this.seek(0);
      this.announce.set('Start of the recording.');
    }
  }

  /** Watch a friction moment from a little before it. */
  watch(spot: Hotspot): void {
    this.seek(Math.max(0, spot.ms - LEAD_IN_MS));
    this.leadUntil = spot.ms;
    this.announce.set(`Playing from ${clock(this.clockMs())}: ${spot.title}.`);
    this.reveal();
    this.play();
  }

  /** The moments list sits below the player: on phones bring the screen back into view before it plays. */
  private reveal(): void {
    const view = this.view()?.nativeElement;
    if (!view || typeof window === 'undefined') return;
    const page = getComputedStyle(document.documentElement);
    const top = parseFloat(page.scrollPaddingTop) || 0;
    const bottom = parseFloat(page.scrollPaddingBottom) || 0;
    const box = view.getBoundingClientRect();
    if (box.top < top || box.bottom > window.innerHeight - bottom) view.scrollIntoView({ block: 'start' });
  }

  private say(ms: number, text: string, page: string): void {
    this.announce.set(`${clock(ms)}, ${text}, ${pageLabel(page)}.`);
  }

  private note(text: string): void {
    this.skipNote.set(text);
    clearTimeout(this.noteTimer);
    this.noteTimer = setTimeout(() => this.skipNote.set(null), 1600);
  }
}
