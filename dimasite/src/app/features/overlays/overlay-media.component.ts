import type { ClipMetadata } from '../clips/clips.model';
import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, afterNextRender, afterRenderEffect, computed, effect, inject, input, linkedSignal, output, untracked, viewChild } from '@angular/core';
import { LinksService } from '../../services/links.service';
import { StallWatch, currentCandidate, markBlocked, resolvePlaybackCandidates, resolvedAttempt, startAttempt, stepDown, stopMedia, type DeadlineToken, type PlayableKind } from './media-sources';
export interface TestMedia { triggerId?: string; clip?: ClipMetadata; url: string; type: 'video' | 'audio' | 'image'; title: string; volume: number; duration?: number }
export interface OverlaySpeechPlayback { phase: 'loading' | 'playing' | 'progress' | 'recovering'; position: number }

/**
 * Plays an event's own file (trigger media, TTS audio, a clip). A trigger file may have lighter copies for OBS: the
 * player tries them best first and steps down one copy per failure or missed start deadline (START_BUDGET_MS; a
 * video starts on `playing`, a picture on `load`); `failed` is reported only after the original fails or misses its
 * own deadline. A given-up copy's element is stopped for good first (stopMedia), and each copy gets its own element,
 * so a failed element is never reused. A clip layer reuses one player for several files: `started` and the resume
 * position belong to the current file, the tap-to-play button to the current copy.
 */
@Component({
  selector: 'app-overlay-media',
  template: `
    @if (source(); as src) { @for (s of [src]; track s) {
      @if (media().type === 'image') {
        <img [src]="s" [style.object-fit]="fit()" alt="" (load)="imageLoaded(s)" (error)="sourceFailed(s)" />
      } @else {
        <video #player [src]="s" [style.object-fit]="fit()" playsinline preload="auto" [muted]="muted()" [volume]="muted() ? 0 : level()"
          (canplay)="play()" (playing)="onPlaying(s)" (waiting)="recovering()" (stalled)="recovering()" (ended)="ended.emit()" (error)="sourceFailed(s)"></video>
      }
    } }
    @if (media().type !== 'image' && blocked()) { <button type="button" (pointerdown)="$event.stopPropagation()" (click)="$event.stopPropagation(); play()">{{ playLabel() }}</button> }
  `,
  styles: `
    :host { position:absolute; inset:0; display:block; overflow:hidden; border-radius:inherit; background:transparent }
    video,img { width:100%; height:100%; object-fit:contain; display:block }
    button { position:absolute; z-index:1; inset:0; margin:auto; width:max-content; max-width:100%; height:44px; min-width:44px; padding:8px; border:1px solid #ddd; border-radius:8px; background:#22143f; color:#fff; cursor:pointer }
    button:focus-visible { outline:3px solid #c4b5fd }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class OverlayMediaComponent {
  readonly media = input.required<TestMedia>();
  readonly muted = input(false);
  /** The placement's own volume (a clip layer's setting), applied on top of the event's volume. */
  readonly gain = input(1);
  /** A video's volume must stay inside 0–1, or the browser throws. */
  readonly level = computed(() => { const value = this.media().volume * this.gain(); return Number.isFinite(value) ? Math.max(0, Math.min(1, value)) : 1; });
  readonly fit = input<'contain' | 'cover'>('contain');
  readonly playLabel = input.required<string>();
  readonly ended = output<void>();
  readonly failed = output<void>();
  readonly started = output<number | undefined>();
  readonly playbackBlocked = output<void>();
  readonly reportSpeech = input(false);
  readonly speechPlayback = output<OverlaySpeechPlayback>();
  private readonly player = viewChild<ElementRef<HTMLVideoElement>>('player');
  private readonly apiBase = inject(LinksService).getApiUrl();
  /** Audio plays in a <video> too; only pictures use <img>. */
  private readonly request = computed<{ url: string; kind: PlayableKind }>(() => ({ url: this.media().url, kind: this.media().type }), { equal: (a, b) => a.url === b.url && a.kind === b.kind });
  /** One playback = one attempt: a new file starts a new one. */
  private readonly attempt = linkedSignal(() => startAttempt(this.request().url, this.request().kind, this.apiBase));
  readonly source = computed(() => currentCandidate(this.attempt()));
  /** Autoplay refused for the current copy (tap-to-play shown); another copy or file starts unblocked. */
  readonly blocked = computed(() => this.attempt().blocked);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef).nativeElement;
  /** The file that has started (emitted `started`); `started` comes once per file, also when the player is reused. */
  private startedFor: object | null = null;
  private get startedOnce(): boolean { return this.startedFor === untracked(this.request); }
  private readonly stall = new StallWatch(token => this.deadlinePassed(token));
  /** The element whose play() is pending (each copy has its own element). */
  private attempting: HTMLVideoElement | null = null;
  private telemetryTimer?: ReturnType<typeof setInterval>;
  private telemetryPhase: 'progress' | 'recovering' = 'progress';

  constructor() {
    afterNextRender(() => { this.report('loading'); this.play(); });
    effect(onCleanup => {
      const element = this.player()?.nativeElement;
      onCleanup(() => { clearInterval(this.telemetryTimer); this.telemetryTimer = undefined; element?.pause(); element?.removeAttribute('src'); element?.load(); });
    });
    // Each copy of a trigger file gets one hard start deadline once mounted (stalls raise no error event).
    afterRenderEffect(cleanup => {
      const attempt = this.attempt();
      if (!attempt.budget || !currentCandidate(attempt)) return;
      const url = currentCandidate(attempt)!;
      untracked(() => this.stall.watch(this.request(), attempt.index, attempt.candidates.length, url));
      cleanup(() => this.stall.stop());
    });
    // Teardown stops the element for good too (a late file must never start once the player is gone).
    inject(DestroyRef).onDestroy(() => { this.stall.stop(); stopMedia(this.mediaElement()); });
    // Waiting for a tap is not a stall: the copy's window and the start budget stand still.
    effect(() => { if (this.blocked()) this.stall.pause(); else this.stall.resume(); });
    // Looks up the copies of a trigger file; teardown or a new file cancels the lookup.
    effect(onCleanup => {
      const attempt = this.attempt();
      if (!attempt.resolving) return;
      // The start budget for stalled copies counts from the lookup.
      untracked(() => this.stall.begin(this.request()));
      const controller = new AbortController();
      onCleanup(() => controller.abort());
      void resolvePlaybackCandidates(attempt.url, attempt.kind, this.apiBase, controller.signal).then(candidates => {
        if (!controller.signal.aborted && this.attempt() === attempt) this.attempt.set(resolvedAttempt(attempt, candidates, this.stall.elapsed()));
      });
    });
  }
  play(): void {
    const element = this.player()?.nativeElement;
    if (!element || this.attempting === element || !element.paused) return;
    const src = this.source();
    this.attempting = element;
    void element.play().then(() => { if (src) this.setBlocked(src, false); }).catch((error: unknown) => {
      const name = error instanceof DOMException ? error.name : '';
      // A refusal for a copy that was replaced meanwhile changes nothing.
      if (name === 'NotAllowedError') { if (src && this.setBlocked(src, true)) this.playbackBlocked.emit(); }
      // NotSupportedError is the same failure as the element's error event: the shared handler moves one step only.
      else if (name !== 'AbortError' && src) this.sourceFailed(src);
    }).finally(() => { if (this.attempting === element) this.attempting = null; });
  }
  /** Tap-to-play for the copy `url` (still current); true when the state changed. */
  private setBlocked(url: string, blocked: boolean): boolean {
    const next = markBlocked(this.attempt(), url, blocked);
    if (next) this.attempt.set(next);
    return !!next;
  }
  /** The element showing the current copy. */
  private mediaElement(): HTMLVideoElement | HTMLImageElement | null {
    return this.host.querySelector('video, img');
  }
  /**
   * A copy failed (element error, play() refusal) or missed its start deadline: its element is stopped for good and
   * its deadline cancelled at once, then the next copy plays (resuming where a playing copy stopped, with a deadline
   * of its own), or after the last the playback is reported as failed. A repeated or stale report changes nothing.
   */
  sourceFailed(url: string): void {
    const element = this.mediaElement();
    const position = this.startedOnce && element instanceof HTMLVideoElement && Number.isFinite(element.currentTime) ? element.currentTime : undefined;
    const next = stepDown(this.attempt(), url, position, this.stall.skipElapsed());
    if (!next) return;
    stopMedia(element);
    // A copy that had played gets replaced with a fixed deadline of its own (StallWatch.restart).
    this.stall.restart();
    this.attempt.set(next);
    if (next.failed) this.failed.emit();
  }
  /** A deadline passed: only for the copy it was set for (same file, index and URL). */
  private deadlinePassed(token: DeadlineToken): void {
    const attempt = this.attempt();
    if (token.key !== untracked(this.request) || token.index !== attempt.index || token.url !== currentCandidate(attempt)) return;
    this.sourceFailed(token.url);
  }
  imageLoaded(url: string): void {
    if (url === this.source()) this.stall.event('load');
    if (this.startedOnce) return;
    this.startedFor = this.request(); this.started.emit(undefined);
  }
  onPlaying(url: string): void {
    if (url === this.source()) this.stall.event('playing');
    if (!this.startedOnce) { this.startedFor = this.request(); this.started.emit(this.player()?.nativeElement.duration); }
    this.setBlocked(url, false);
    this.telemetryPhase = 'progress'; this.report('playing');
    if (this.reportSpeech() && !this.telemetryTimer) this.telemetryTimer = setInterval(() => this.report(this.telemetryPhase), 250);
  }
  recovering(): void { this.telemetryPhase = 'recovering'; this.report('recovering'); }
  private report(phase: OverlaySpeechPlayback['phase']): void {
    const element = this.player()?.nativeElement;
    if (this.reportSpeech() && element && !element.ended && Number.isFinite(element.currentTime)) this.speechPlayback.emit({ phase, position: Math.max(0, element.currentTime) });
  }
}
