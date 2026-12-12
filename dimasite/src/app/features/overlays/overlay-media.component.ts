import type { ClipMetadata } from '../clips/clips.model';
import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, afterNextRender, afterRenderEffect, computed, effect, inject, input, linkedSignal, output, untracked, viewChild } from '@angular/core';
import { DOCUMENT } from '@angular/common';
import { LinksService } from '../../services/links.service';
import { ShowingMeter, SourcesPrefetch, StallTracker, StallWatch, candidateKind, currentCandidate, hardwareDecode, knownHardwareDecode, leavesStuckCopy, markBlocked, mediaAssetId, resolvePlaybackSources, resolvedAttempt, startAttempt, stepDown, stopMedia, type DeadlineToken, type PlayableKind, newFrames, type CountedFrames } from './media-sources';
import { MediaCopyReports } from './overlay-copy-reports';
import { ReleaseImageDirective } from '../../shared/directives/release-image.directive';
export interface TestMedia { triggerId?: string; clip?: ClipMetadata; url: string; type: 'video' | 'audio' | 'image'; title: string; volume: number; duration?: number }
export interface OverlaySpeechPlayback { phase: 'loading' | 'playing' | 'progress' | 'recovering'; position: number }

/**
 * Plays an event's own file (trigger media, TTS audio, a clip). A trigger file may have lighter copies for OBS: the
 * player tries them best first and steps down one copy per failure or missed start deadline (START_BUDGET_MS; a
 * video starts on `playing`, a picture on `load`); `failed` is reported only after the original fails or misses its
 * own deadline. A given-up copy's element is stopped for good first (stopMedia), and each copy gets its own element,
 * so a failed element is never reused. A copy whose download stops while it plays (StallTracker) gives way to the next
 * one at the same position (leavesStuckCopy); the last copy is never given up for a stall. A clip layer reuses one
 * player for several files: `started` and the resume position belong to the current file, the tap-to-play button to
 * the current copy.
 */
@Component({
  selector: 'app-overlay-media', imports: [ReleaseImageDirective],
  template: `
    @if (source(); as src) { @for (s of [src]; track s) {
      @if (media().type === 'image') {
        <img appReleaseImage [src]="s" [style.object-fit]="fit()" alt="" (load)="imageLoaded(s)" (error)="sourceFailed(s)" />
      } @else {
        <video #player [src]="s" [style.object-fit]="fit()" playsinline preload="auto" [muted]="muted()" [volume]="muted() ? 0 : level()"
          (loadeddata)="onLoaded(s)" (canplay)="!blocked() && play()" (playing)="onPlaying(s)" (waiting)="onWaiting(s)" (stalled)="recovering()" (ended)="onEnded(s)" (error)="sourceFailed(s)"></video>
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
  /** The event this file belongs to, named in the OBS page's copy report. */
  readonly eventId = input<string | number | null>(null);
  readonly speechPlayback = output<OverlaySpeechPlayback>();
  private readonly player = viewChild<ElementRef<HTMLVideoElement>>('player');
  private readonly apiBase = inject(LinksService).getApiUrl();
  /** Only on the OBS page (overlay-copy-reports.ts): how each showing of a trigger file went. */
  private readonly copyReports = inject(MediaCopyReports, { optional: true });
  /** Only on the OBS page (overlay-runtime.component.ts): `/sources` asked together with this event's details. */
  private readonly prefetch = inject(SourcesPrefetch, { optional: true });
  /** The trigger file being measured (one showing per file; a clip player can be reused for several files). */
  private showing: { request: object; eventId: string | null; assetId: string; meter: ShowingMeter; untrack: () => void } | null = null;
  /**
   * Elements whose frames were counted: each copy's element is read once, before it is reset, and never again (an
   * element reset after its showing ended must not count in the next one).
   */
  /** Each element's frame totals when last counted (newFrames): a reused element adds only its new frames. */
  private readonly counted = new WeakMap<object, CountedFrames>();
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
  /** The current copy's real stalls (the report's) and a stopped download (stuck: the next copy takes over). */
  private readonly stalls = new StallTracker({ begin: () => this.showing?.meter.waiting(), end: () => this.showing?.meter.stop(), stuck: () => this.stuck() });
  /** The element whose play() is pending (each copy has its own element). */
  private attempting: HTMLVideoElement | null = null;
  private telemetryTimer?: ReturnType<typeof setInterval>;
  private telemetryPhase: 'progress' | 'recovering' = 'progress';

  constructor() {
    afterNextRender(() => { this.report('loading'); this.play(); });
    effect(onCleanup => {
      const element = this.player()?.nativeElement;
      onCleanup(() => { clearInterval(this.telemetryTimer); this.telemetryTimer = undefined; this.sampleFrames(element); element?.pause(); element?.removeAttribute('src'); element?.load(); });
    });
    // A video copy is asked to play as soon as its element is there (it starts when it can), not only at `canplay`
    // (audio, speech included, keeps waiting for `canplay`: its early `waiting` would read as recovering); a new copy has
    // not played or stalled yet.
    afterRenderEffect(() => { this.source(); untracked(() => { this.stalls.reset(); if (this.media().type === 'video') this.play(); }); });
    // Each copy of a trigger file gets one hard start deadline once mounted (stalls raise no error event).
    afterRenderEffect(cleanup => {
      const attempt = this.attempt();
      if (!attempt.budget || !currentCandidate(attempt)) return;
      const url = currentCandidate(attempt)!;
      untracked(() => this.stall.watch(this.request(), attempt.index, attempt.candidates.length, url));
      cleanup(() => this.stall.stop());
    });
    // Teardown stops the element for good too (a late file must never start once the player is gone); the showing's
    // report is taken first, while the element still has its frame counts.
    inject(DestroyRef).onDestroy(() => { this.stall.stop(); this.stalls.reset(); this.endShowing(false); stopMedia(this.mediaElement()); });
    // Seeks, pauses and downloaded bytes only feed the stall tracker: listened to here, they cause no change detection.
    const tracked = (event: Event) => { if (event.target === this.player()?.nativeElement && event.target instanceof HTMLMediaElement && event.target.getAttribute('src') === this.source()) this.stalls.event(event.type); };
    const types = ['seeking', 'seeked', 'pause', 'progress', 'emptied'];
    const doc = inject(DOCUMENT), hidden = () => this.stalls.visibility(this.player()?.nativeElement);
    for (const type of types) this.host.addEventListener(type, tracked, true);
    doc.addEventListener('visibilitychange', hidden);
    inject(DestroyRef).onDestroy(() => { for (const type of types) this.host.removeEventListener(type, tracked, true); doc.removeEventListener('visibilitychange', hidden); });
    // The OBS page measures each showing of a trigger file from here (the play request) to its end; the same file in
    // another event is another showing.
    if (this.copyReports) effect(() => { const request = this.request(), eventId = this.eventId(); untracked(() => this.beginShowing(request, eventId)); });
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
      const early = this.prefetch?.take(untracked(this.eventId), attempt.url);
      void resolvePlaybackSources(attempt.url, attempt.kind, this.apiBase, controller.signal, early).then(candidates => {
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
   * A copy failed (element error, play() refusal), missed its start deadline or got `stuck`: its element is stopped for
   * good and its deadline cancelled at once, then the next copy plays (resuming where a playing copy stopped, with a
   * deadline of its own; none for the last after a stuck copy), or after the last the playback is reported as failed.
   * A repeated or stale report changes nothing.
   */
  sourceFailed(url: string, stuck = false): void {
    const element = this.mediaElement();
    const position = this.startedOnce && element instanceof HTMLVideoElement && Number.isFinite(element.currentTime) ? element.currentTime : undefined;
    const next = stepDown(this.attempt(), url, position, this.stall.skipElapsed());
    if (!next) return;
    // The failing copy's frames are read before its element is reset.
    if (next.failed) this.endShowing(true); else { this.sampleFrames(element); this.showing?.meter.stepDown(); }
    stopMedia(element);
    // A copy that had played gets replaced with a fixed deadline of its own (StallWatch.restart).
    this.stall.restart(stuck);
    this.stalls.reset();
    this.attempt.set(next);
    if (next.failed) this.failed.emit();
  }
  /** The playing copy's download stopped (StallTracker): the next copy takes over where it is (leavesStuckCopy). */
  private stuck(): void {
    const url = this.source();
    if (url && !this.blocked() && leavesStuckCopy(this.attempt(), this.player()?.nativeElement)) this.sourceFailed(url, true);
  }
  /** A deadline passed: only for the copy it was set for (same file, index and URL). */
  private deadlinePassed(token: DeadlineToken): void {
    const attempt = this.attempt();
    if (token.key !== untracked(this.request) || token.index !== attempt.index || token.url !== currentCandidate(attempt)) return;
    this.sourceFailed(token.url);
  }
  imageLoaded(url: string): void {
    if (url === this.source()) { this.stall.event('load'); this.showing?.meter.ready(); this.copyStarted(); }
    if (this.startedOnce) return;
    this.startedFor = this.request(); this.started.emit(undefined);
  }
  onPlaying(url: string): void {
    // A replaced copy's late event never touches the showing's numbers.
    if (url === this.source()) { this.stall.event('playing'); this.copyStarted(); this.stalls.event('playing'); }
    if (!this.startedOnce) { this.startedFor = this.request(); this.started.emit(this.player()?.nativeElement.duration); }
    this.setBlocked(url, false);
    this.telemetryPhase = 'progress'; this.report('playing');
    if (this.reportSpeech() && !this.telemetryTimer) this.telemetryTimer = setInterval(() => this.report(this.telemetryPhase), 250);
  }
  /** The current copy's first frame: the showing's load time. */
  onLoaded(url: string): void { if (url === this.source()) this.showing?.meter.ready(); }
  onWaiting(url: string): void { if (url === this.source() && !this.player()?.nativeElement.paused) this.stalls.event('waiting'); this.recovering(); }
  onEnded(url: string): void {
    // A replaced copy's late `ended` does not close the current copy's showing (playback flow unchanged).
    if (url === this.source()) { this.stalls.event('ended'); this.endShowing(false); }
    this.ended.emit();
  }
  /** A new file or event (trigger media only): the previous showing ends, this one is measured from now (the play request). */
  private beginShowing(request: { url: string; kind: PlayableKind }, eventId: string | number | null): void {
    const id = eventId === null ? null : String(eventId);
    if (this.showing?.request === request && this.showing.eventId === id) return;
    this.endShowing(false);
    this.stalls.reset();
    const assetId = request.kind === 'audio' ? null : mediaAssetId(request.url, this.apiBase);
    if (!assetId || !this.copyReports) return;
    const untrack = this.copyReports.track(() => this.endShowing(false));
    this.showing = { request, eventId: id, assetId, meter: new ShowingMeter(), untrack };
  }
  /**
   * The current copy of the measured file started: its kind, and the hardware decode of that format (at once when the
   * check has answered). A copy replacing one that failed while playing switches the showing's kind and hardware.
   */
  private copyStarted(): void {
    const showing = this.showing;
    if (!showing || showing.request !== untracked(this.request) || !showing.meter.awaitingStart) return;
    const attempt = untracked(this.attempt), kind = candidateKind(attempt), alpha = attempt.alpha === true;
    const copy = showing.meter.started(kind);
    const known = knownHardwareDecode(kind, alpha);
    if (known !== undefined) showing.meter.hardware(known, copy);
    else void hardwareDecode(kind, alpha).then(value => showing.meter.hardware(value, copy));
  }
  /** Adds an element's frame counts to the showing once, before the element is reset or replaced. */
  private sampleFrames(element: Element | null | undefined): void {
    if (!element || !this.showing) return;
    this.showing.meter.quality(newFrames(this.counted, element));
  }
  /** The showing ended (played out, failed for good, replaced, torn down, page closing): its one report. */
  private endShowing(failed: boolean): void {
    const showing = this.showing;
    if (!showing) return;
    this.sampleFrames(this.mediaElement());
    this.showing = null; showing.untrack();
    const summary = showing.meter.finish(failed);
    if (summary) this.copyReports?.report(showing.assetId, summary, showing.eventId);
  }
  recovering(): void { this.telemetryPhase = 'recovering'; this.report('recovering'); }
  private report(phase: OverlaySpeechPlayback['phase']): void {
    const element = this.player()?.nativeElement;
    if (this.reportSpeech() && element && !element.ended && Number.isFinite(element.currentTime)) this.speechPlayback.emit({ phase, position: Math.max(0, element.currentTime) });
  }
}
