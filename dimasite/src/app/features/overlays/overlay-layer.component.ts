import { OverlayKeyframePhaseComponent } from './overlay-keyframe-phase.component';
import { ReleaseImageDirective } from '../../shared/directives/release-image.directive';
import { sameJson } from './overlay-same-json';
import { Component, ChangeDetectionStrategy, DestroyRef, ElementRef, afterNextRender, afterRenderEffect, computed, effect, inject, input, linkedSignal, output, signal, untracked, viewChild } from '@angular/core';
import { defaultMotion, playObjectMotion } from './overlay-object-motion';
import { motionStop } from './overlay-motion-timing';
import { isTimedVideo, type OverlayWidget } from './overlay-model.generated';
import type { AlertTransport } from './overlay-sound.component';
import { LanguageService } from '../../services/language.service';
import { AssetPreviewComponent } from '../../shared/asset-library/asset-preview.component';
import { LinksService } from '../../services/links.service';
import { libraryUrl } from './overlay-library.generated';
import { MediaCopyReports } from './overlay-copy-reports';
import { PlayWatch, ShowingMeter, SoundRefusal, StallTracker, StallWatch, alreadyStarted, askToPlay, callsPlay, candidateKind, controllerHolds, copyFailed, currentCandidate, firstFrameHeld, hardwareDecode, hasNextCandidate, knownHardwareDecode, leavesStuckCopy, mediaAssetId, playRejected, playTicket, resolvePlaybackSources, resolvedAttempt, startAttempt, stepDown, stopMedia, ticketCurrent, timedVideoHeld, type DeadlineToken, type PlayCopy, type PlayTicket, type PlayableKind, newFrames, type CountedFrames } from './media-sources';
@Component({
  selector: 'app-overlay-layer', imports: [AssetPreviewComponent, OverlayKeyframePhaseComponent, ReleaseImageDirective], changeDetection: ChangeDetectionStrategy.OnPush,
  host: { '[attr.data-overlay-image]': "layer().kind === 'image' && (layer().assetId || pictureUrl()) ? '' : null", '[attr.data-overlay-video]': "layer().kind === 'video' && (layer().assetId || layer().mediaUrl) ? '' : null", '[attr.data-overlay-failed]': "broken() ? '' : null", '[attr.data-overlay-has-fallback]': "hasFallback() ? '' : null", '[attr.data-timed-video]': "videoTiming() ? '' : null" },
  template: `<div #entrance class="motion-shell"><app-overlay-keyframe-phase phase="enter" [keyframes]="animationKeyframes()" [motion]="resolvedMotion()" [duration]="duration()" [playbackKey]="playbackKey()" [seekTime]="seekTime()"><div #exit class="motion-shell"><app-overlay-keyframe-phase phase="exit" [keyframes]="animationKeyframes()" [motion]="resolvedMotion()" [duration]="duration()" [playbackKey]="playbackKey()" [seekTime]="seekTime()"><div #loop class="motion-shell"><app-overlay-keyframe-phase phase="loop" [keyframes]="animationKeyframes()" [motion]="resolvedMotion()" [duration]="duration()" [playbackKey]="playbackKey()" [seekTime]="seekTime()"><div class="layer-content" [style.width.px]="layer().width" [style.height.px]="layer().height" [style.transform]="scale()" [style.opacity]="layer().opacity ?? 1" [style.filter]="shadow()">@switch (layer().kind) {
    @case ('text') { <span #textElement [style.color]="layer().color || '#ffffff'" [style.font-family]="font()" [style.font-weight]="layer().fontWeight ?? 400" [style.font-style]="layer().italic ? 'italic' : 'normal'" [style.text-align]="layer().textAlign ?? 'center'">{{ text() ?? layer().text }}</span> }
    @case ('shape') { <div class="shape" [style.background]="layer().color ?? '#7c3aed'" [style.border-color]="layer().borderColor ?? '#ffffff'" [style.border-width.px]="layer().borderWidth ?? 0" [style.border-radius]="layer().shape === 'ellipse' ? '50%' : (layer().radius ?? 0) + 'px'"></div> }
    @case ('image') { @if (preparedSource(); as source) { <img appReleaseImage [src]="source" alt="" loading="eager" (error)="fail()" /> } @else if (layer().assetId; as id) { <app-asset-preview [assetId]="id" [owner]="owner()" [accessUrl]="publicAssetUrl()" [eager]="!!publicId() || !!owner()" (failed)="fail()" /> } @else if (mediaSource(); as url) { @for (s of [url]; track s) { <img appReleaseImage [src]="s" alt="" (load)="progressed(s, 'load')" (error)="sourceFailed(s)" /> } } }
    @case ('video') { @if (layer().assetId; as id) { <app-asset-preview [assetId]="id" [owner]="owner()" [accessUrl]="preparedSource() || publicAssetUrl()" kind="video" [managed]="!!videoTiming()" [silent]="designObject()" [seekTime]="videoTiming() ? null : seekTime()" (failed)="fail()" /> } @else if (mediaSource(); as url) { @for (s of [url]; track s) { @if (videoTiming()) { <video [src]="s" muted playsinline preload="auto" (loadeddata)="progressed(s, 'loadeddata')" (playing)="progressed(s, 'playing')" (error)="sourceFailed(s)"></video> } @else { <video [src]="s" [autoplay]="seekTime() === null" muted [muted]="designObject()" loop playsinline (loadedmetadata)="seekVideo()" (loadeddata)="progressed(s, 'loadeddata')" (playing)="progressed(s, 'playing')" (error)="sourceFailed(s)"></video> } } } }
    @case ('animation') { <span class="spark" [class.spark--custom]="!!layer().motion || !!layer().keyframes" [style.color]="layer().color || '#a78bfa'">✦</span> }
  }</div></app-overlay-keyframe-phase></div></app-overlay-keyframe-phase></div></app-overlay-keyframe-phase></div>@if (blocked()) { <button type="button" class="enable-sound" (click)="enableSound()">{{ language.translate('overlayStudio.enableSound') }}</button> }`,
  styles: `:host { position:relative; display:block; width:100%; height:100%; overflow:visible } .motion-shell { width:100%; height:100%; transform-origin:center } .spark.spark--custom { animation:none } .layer-content { position:absolute; top:0; left:0; display:flex; align-items:center; justify-content:center; transform-origin:top left; overflow:visible } img,video { width:100%; height:100%; object-fit:contain } span { width:100%; max-width:100%; white-space:pre-wrap; overflow-wrap:anywhere; text-align:center; font-family:inherit; font-weight:400; line-height:1.2 } .shape { width:100%; height:100%; box-sizing:border-box; border-style:solid } .spark { font-size:100px; animation:pulse 1s ease-in-out infinite alternate } @keyframes pulse { to { transform:scale(.7) rotate(20deg); opacity:.5 } } @media(prefers-reduced-motion:reduce){ .spark { animation:none } } .enable-sound { position:absolute; top:0; left:0; z-index:2; min-height:44px; padding:.6rem 1rem; border:1px solid #7c3aed; border-radius:1rem; background:#7c3aed; color:white; font:inherit; cursor:pointer; pointer-events:auto } .enable-sound:focus-visible { outline:3px solid #c4b5fd; outline-offset:2px }`
})
export class OverlayLayerComponent {
  readonly layer = input.required<OverlayWidget>();
  readonly text = input<string>();
  // Geometry/text updates must not restart an existing animation. Compare only
  // the animation program, rather than subscribing its player to the whole layer.
  readonly resolvedMotion = computed(() => this.layer().motion ?? defaultMotion(this.layer().kind), {equal:sameJson});
  readonly animationKeyframes = computed(() => this.layer().keyframes, {equal:sameJson});
  private readonly animationMotion = computed(() => this.layer().motion ?? (this.layer().keyframes ? defaultMotion(this.layer().kind) : undefined), {equal:sameJson});
  readonly font = computed(() => ({sans: "'Plus Jakarta Sans', sans-serif", serif: 'Georgia, serif', mono: "'Courier New', monospace"})[this.layer().fontFamily ?? 'sans']);
  readonly shadow = computed(() => { const s = this.layer().shadow; return s ? `drop-shadow(${s.x}px ${s.y}px ${s.blur}px ${s.color})` : 'none'; });
  readonly playbackKey = input<string | number>(0);
  /** The event this layer belongs to (a look's layers in the OBS renderer): its trigger file's copy report names it. */
  readonly eventId = input<string | number | null>(null);
  readonly duration = input(5);
  readonly seekTime = input<number | null>(null);
  /** The editor scrubs this layer (an untimed video is then paused at the timeline's time, not watched). */
  private readonly scrubbing = computed(() => this.seekTime() !== null);
  /** The Studio timeline's clock (design replays only); timed videos follow it like the sounds do. */
  readonly transport = input<AlertTransport | null>(null);
  /**
   * An object of an alert design. Its untimed videos are really muted: a static `muted` attribute only sets
   * defaultMuted on elements Angular creates, so they used to loop with their own sound. Overlay-level videos keep
   * their previous behaviour (they have no sound setting).
   */
  readonly designObject = input(false);
  /** Another placement of the same event plays this video's sound (audio is emitted once per event). */
  readonly muted = input(false);
  readonly playbackBlocked = output<void>();
  readonly soundStarted = output<void>();
  readonly blocked = signal(false);
  readonly language = inject(LanguageService);
  private resyncVideo?: () => void;
  /** Set by the timed-video controller: ends the current copy's sound refusal (prompt and gesture listeners). */
  private endRefusal?: () => void;
  /** Set by the timed-video controller: whether it keeps this element paused (it is not asking it to play). */
  private timedHold?: (element: HTMLVideoElement) => boolean;
  /** Set for a timed video (its own sound, or played once): it starts at its start time instead of looping from mount. */
  readonly videoTiming = computed(() => { const l = this.layer(); return isTimedVideo(l) ? { volume: l.volume, loop: l.loop !== false } : null; }, {equal:sameJson});
  private readonly timelineMode = computed(() => this.transport() !== null);
  private readonly host = inject(ElementRef<HTMLElement>);
  private legacySeek = false;
  private videoWasControlled = false;
  private motionPlayer?: ReturnType<typeof playObjectMotion>;
  private readonly entrance = viewChild<ElementRef<HTMLElement>>('entrance');
  private readonly exit = viewChild<ElementRef<HTMLElement>>('exit');
  private readonly loop = viewChild<ElementRef<HTMLElement>>('loop');
  readonly owner = input('');
  readonly publicId = input('');
  /** Local bytes prepared by the OBS renderer for image and video layers. */
  readonly preparedSource = input('');
  readonly failed = output<void>();
  // Marks this source as failed, so alert readiness stops waiting for it.
  private readonly failedSource = signal<string | null>(null);
  /** A picture's own URL: a typed link, or a Dima library item (OBS also receives its URL from the server). */
  readonly pictureUrl = computed(() => this.layer().mediaUrl || libraryUrl(this.layer().library));
  private readonly sourceKey = computed(() => [this.layer().assetId, this.pictureUrl(), this.preparedSource()].join('|'));
  readonly broken = computed(() => this.failedSource() === this.sourceKey());
  fail(): void { this.failedSource.set(this.sourceKey()); this.failed.emit(); }
  /** The trigger file a picture or video plays (Studio assets and prepared bytes have no copies): '' when none. */
  private readonly mediaRequest = computed<{ url: string; kind: PlayableKind }>(() => {
    const layer = this.layer();
    if (layer.assetId || layer.kind !== 'image' && layer.kind !== 'video') return { url: '', kind: 'image' };
    return layer.kind === 'image' ? { url: this.preparedSource() ? '' : this.pictureUrl() || '', kind: 'image' } : { url: layer.mediaUrl || '', kind: 'video' };
  }, { equal: (a, b) => a.url === b.url && a.kind === b.kind });
  /** One showing of a file = one attempt over its copies (best first); a new file starts a new one. */
  private readonly attempt = linkedSignal(() => startAttempt(this.mediaRequest().url, this.mediaRequest().kind, this.base));
  /** The copy shown now: null while its copies are looked up, or after the last one failed. */
  readonly mediaSource = computed(() => currentCandidate(this.attempt()));
  /** Another copy is left after this one: alert readiness does not count a failed element here as final. */
  readonly hasFallback = computed(() => hasNextCandidate(this.attempt()));
  private readonly stall = new StallWatch(token => this.deadlinePassed(token));
  /** A video's deadline for `playing` once it is asked to play after a frame-0 start (PlayWatch). */
  private readonly playWatch = new PlayWatch(token => this.deadlinePassed(token));
  private readonly watches = { start: this.stall, play: this.playWatch };
  /** The shown copy's real stalls (the report's) and a stopped download (stuck: the next copy takes over). */
  private readonly stalls = new StallTracker({ begin: () => this.showing?.meter.waiting(), end: () => this.showing?.meter.stop(), stuck: () => this.stuck() });
  /**
   * The scene renderer holds this layer's videos paused on their first frame: its alert (or design replay) is waiting
   * to be revealed. Set by the renderer; elsewhere (the editing canvas) a video that plays by itself waits for `playing`.
   */
  readonly heldOnFirstFrame = input(false);
  /**
   * Whether a first frame of `element` counts as its start (firstFrameHeld): while the renderer holds it, or while this
   * layer's timed-video controller really keeps it paused (before its start time, a paused timeline, a resting example);
   * an element it has not ruled on yet goes by the alert's clock (controllerHolds). Once the controller plays it, only
   * `playing` counts. The controller is set up before any deadline arms (effect order in the constructor).
   */
  private holdsFirstFrame(element: Element | null): boolean {
    const hold = this.timedHold, controllerHolds = !(element instanceof HTMLVideoElement) || !hold || hold(element);
    return firstFrameHeld({ rendererHolds: untracked(this.heldOnFirstFrame), timed: !!untracked(this.videoTiming), controllerHolds });
  }
  /** The element showing this layer's own trigger file (not a Studio asset preview). */
  private mediaElement(): HTMLVideoElement | HTMLImageElement | null {
    return this.host.nativeElement.querySelector('.layer-content > video, .layer-content > img');
  }
  /** A deadline passed: only for the copy it was set for (same file, index and URL). */
  private deadlinePassed(token: DeadlineToken): void {
    const attempt = untracked(this.attempt);
    if (token.key !== untracked(this.mediaRequest) || token.index !== attempt.index || token.url !== currentCandidate(attempt)) return;
    this.sourceFailed(token.url);
  }
  /**
   * A media event of a copy: `playing` or a picture's `load` is its start, and `loadeddata` too while the first frame
   * is held (see holdsFirstFrame); a video that is being played waits for `playing`.
   */
  progressed(url: string, type: string): void {
    if (url !== untracked(this.mediaSource)) return;
    const element = this.mediaElement();
    this.stall.event(type, this.holdsFirstFrame(element));
    // A real `playing` (not one the renderer's hold paused at once) ends the play deadline, also when it comes first.
    const realPlaying = type === 'playing' && !(element instanceof HTMLVideoElement && element.paused);
    if (type === 'playing') this.playWatch.playing(url, !realPlaying);
    // The first frame or the picture is there (the showing's load time, also while hidden).
    if (type === 'loadeddata' || type === 'load') this.showing?.meter.ready();
    // The copy really played (a video's real `playing`, a picture's load): the showing's start, and a stall's end.
    if (realPlaying || type === 'load') this.copyStarted();
  }
  /** Only on the OBS page (overlay-copy-reports.ts): how each showing of a trigger file went. */
  private readonly copyReports = inject(MediaCopyReports, { optional: true });
  /**
   * The showing being measured: one per event (eventId) and trigger file, from the layer's mount (hidden looks
   * included: their lookup, step-downs and failures count) to the next event or file, its final failure or teardown.
   * `revealed`: its playback key was set (the alert is shown).
   */
  private showing: { eventId: string; request: object; assetId: string; meter: ShowingMeter; untrack: () => void; revealed: boolean } | null = null;
  /** What the current showing was begun for, also after it ended (a file that failed while hidden is not measured again at the reveal). */
  private showingFor: { eventId: string | null; request: object; key: string | number } | null = null;
  /** Elements whose frames were counted (each copy's element is read once, before it is reset; never in a later showing). */
  /** Each element's frame totals when last counted (newFrames): a reused element adds only its new frames. */
  private readonly counted = new WeakMap<object, CountedFrames>();
  /**
   * The event, file or playback key changed: a new event or file, or a replay (another non-zero key after one was
   * shown), begins a new showing; the first non-zero key reveals the current one.
   */
  private followShowing(eventId: string | number | null, request: { url: string; kind: PlayableKind }, key: string | number): void {
    const id = eventId === null || eventId === '' ? null : String(eventId);
    const current = this.showingFor;
    if (!current || current.eventId !== id || current.request !== request || current.key && key && current.key !== key) {
      this.endShowing(false);
      this.stalls.reset();
      this.showingFor = { eventId: id, request, key };
      this.beginShowing(id, request);
    } else if (key) current.key = key;
    if (key) this.revealShowing();
  }
  private beginShowing(eventId: string | null, request: { url: string; kind: PlayableKind }): void {
    const assetId = eventId && request.url ? mediaAssetId(request.url, this.base) : null;
    if (!eventId || !assetId || !this.copyReports) return;
    const untrack = this.copyReports.track(() => this.endShowing(false));
    this.showing = { eventId, request, assetId, meter: new ShowingMeter(undefined, { asked: false }), untrack, revealed: false };
    this.checkStarted();
  }
  /**
   * The alert is shown: a picture or untimed video is asked to play now (a timed video when its controller plays it,
   * askToPlay). A copy that already loaded or plays by then counts as ready/started.
   */
  private revealShowing(): void {
    const showing = this.showing;
    if (!showing || showing.revealed) return;
    showing.revealed = true;
    if (!untracked(this.videoTiming)) showing.meter.ask();
    this.checkStarted();
  }
  /**
   * Events that came before the showing or its reveal: a loaded picture or first frame (ready), a playing video
   * (started). A video counts only by its own events (PlayWatch): the reveal calls play() first, which clears `paused`
   * before anything plays, so the element's state would count a copy that may never start.
   */
  private checkStarted(): void {
    const showing = this.showing, element = this.mediaElement();
    if (!showing || !element || element.getAttribute('src') !== untracked(this.mediaSource)) return;
    if (element instanceof HTMLVideoElement ? element.readyState >= 2 /* HAVE_CURRENT_DATA */ : alreadyStarted(element, false)) showing.meter.ready();
    // A timed video is paused, rewound and played again by its controller on every showing: only its next `playing` counts.
    const video = element instanceof HTMLVideoElement;
    if (video ? !untracked(this.videoTiming) && this.playWatch.playingNow(element.getAttribute('src') ?? '') : alreadyStarted(element, false)) this.copyStarted();
  }
  /**
   * The current copy of the measured file started: its kind, and the hardware decode of that format (at once when the
   * check has answered). A copy replacing one that failed while playing switches the showing's kind and hardware.
   */
  private copyStarted(): void {
    const showing = this.showing;
    if (!showing || showing.request !== untracked(this.mediaRequest) || !showing.meter.awaitingStart) return;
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
  /** The showing ended (next event, failed for good, torn down, page closing): its one report, frames read first. */
  private endShowing(failed: boolean): void {
    const showing = this.showing;
    if (!showing) return;
    this.sampleFrames(this.mediaElement());
    this.showing = null; showing.untrack();
    const summary = showing.meter.finish(failed);
    if (summary) this.copyReports?.report(showing.assetId, summary, showing.eventId);
  }
  /** The copy `element` shows, when it is this layer's current, budgeted trigger-file copy. */
  private shownCopy(element: Element | null): PlayCopy | null {
    const attempt = untracked(this.attempt), url = currentCandidate(attempt);
    if (!attempt.budget || !url || !(element instanceof HTMLVideoElement) || element.getAttribute('src') !== url) return null;
    return { key: untracked(this.mediaRequest), index: attempt.index, count: attempt.candidates.length, url };
  }
  /** This layer's own copy is asked to play (`play`) or held; `waiting` = for a gesture (askToPlay). */
  private askToPlay(element: HTMLVideoElement, play: boolean, waiting: boolean): void {
    // The play request (the reveal's, or a timed video's at its start time: its delay is not a slow start). Held or
    // paused on purpose: an open stall of the showing ends here.
    if (play) this.showing?.meter.ask(); else this.showing?.meter.stop();
    const copy = this.shownCopy(element);
    if (copy) askToPlay(this.watches, copy, element, { play, waiting });
  }
  /**
   * An untimed video the renderer held on frame 0 is played by its reveal: after a frame-0 start, that is its play
   * request (and a copy replacing it in its play phase is asked at once). Timed videos are asked by their controller.
   */
  private untimedPlay(play: boolean): void {
    const element = this.mediaElement();
    if (untracked(this.videoTiming) || untracked(this.scrubbing) || !(element instanceof HTMLVideoElement)) return;
    this.askToPlay(element, play, false);
  }
  /**
   * A copy failed (element error, play() refusal), missed its start deadline (the original included) or got `stuck`
   * while playing: its element is stopped for good and its deadline cancelled at once, then the next copy shows in a
   * new element (an untimed video resumes where it was), or after the last the failure is reported. The host is marked
   * retrying at once, before alert readiness can count the failed element. A timed video's refused sound ends with its
   * copy (the next one tries sound again on the same alert clock). The next copy's deadline: the play deadline goes on
   * from a copy in its play phase, the start budget from one that never started, and a copy that had played gets a fixed
   * one (copyFailed; none for the last after a stuck copy). A repeated or stale report changes nothing.
   */
  sourceFailed(url: string, stuck = false): void {
    const element = this.mediaElement();
    const resume = element instanceof HTMLVideoElement && !this.videoTiming() && untracked(this.seekTime) === null && Number.isFinite(element.currentTime) ? element.currentTime : undefined;
    const failure = copyFailed(this.watches, url, stuck);
    const next = stepDown(this.attempt(), url, resume, failure.elapsed);
    if (!next) return;
    // The failing copy's frames are read before its element is reset.
    if (next.failed) this.endShowing(true); else { this.sampleFrames(element); this.showing?.meter.stepDown(); }
    stopMedia(element);
    failure.stepped();
    this.stalls.reset();
    if (!next.failed) this.host.nativeElement.setAttribute('data-overlay-retrying', '');
    this.attempt.set(next);
    this.endRefusal?.();
    if (next.failed) this.fail();
  }
  /**
   * The shown copy's download stopped while it plays (StallTracker): the next copy takes over where it is
   * (leavesStuckCopy), unless the video waits for a gesture or the editor scrubs it.
   */
  private stuck(): void {
    const url = untracked(this.mediaSource), element = this.mediaElement();
    if (url && element instanceof HTMLVideoElement && element.getAttribute('src') === url && !this.holdsFirstFrame(element) && !untracked(this.scrubbing) && leavesStuckCopy(untracked(this.attempt), element)) this.sourceFailed(url, true);
  }
  private readonly textElement = viewChild<ElementRef<HTMLSpanElement>>('textElement');
  /** What the fitted font size depends on. Moving, recolouring or animating the layer keeps it, so no new fit. */
  private readonly textMetrics = computed(() => {
    const l = this.layer();
    return l.kind === 'text' ? { text: this.text() ?? l.text, width: l.width, height: l.height, fontSize: l.fontSize || 40, fontFamily: l.fontFamily, fontWeight: l.fontWeight, italic: l.italic } : null;
  }, { equal: sameJson });
  /** The text's box right after its last fit, so the resize that fit caused does not fit it again. */
  private fittedBox = '';
  private readonly size = signal({ width: 0, height: 0 });
  readonly scale = computed(() => `scale(${this.size().width / this.layer().width}, ${this.size().height / this.layer().height})`);
  private readonly base = inject(LinksService).getApiUrl();
  readonly publicAssetUrl = computed(() => this.publicId() && this.layer().assetId
    ? `${this.base}/overlay-studio/public/${encodeURIComponent(this.publicId())}/assets/${encodeURIComponent(this.layer().assetId!)}` : '');
  enableSound(): void { this.endRefusal?.(); this.blocked.set(false); this.resyncVideo?.(); }
  seekVideo(): void {
    if (this.videoTiming()) return;
    const time = this.seekTime(), video = this.host.nativeElement.querySelector('.layer-content > video');
    if (time === null) { if (this.videoWasControlled && video instanceof HTMLVideoElement) void video.play().catch(() => {}); this.videoWasControlled = false; return; }
    this.videoWasControlled = true;
    if (!(video instanceof HTMLVideoElement) || !Number.isFinite(video.duration) || !video.duration) return;
    video.pause(); video.currentTime = time % video.duration;
  }
  constructor() {
    const host = inject(ElementRef<HTMLElement>).nativeElement;
    const destroy = inject(DestroyRef);
    afterRenderEffect(cleanup => {
      const key = this.playbackKey(), motion = this.animationMotion() ?? (untracked(this.seekTime) !== null ? defaultMotion() : undefined), keyframes = this.animationKeyframes(), duration = this.duration();
      const entrance = this.entrance()?.nativeElement, exit = this.exit()?.nativeElement, loop = this.loop()?.nativeElement;
      if (!key || !motion || !entrance || !exit || !loop) return;
      const preference = window.matchMedia('(prefers-reduced-motion: reduce)');
      let player = playObjectMotion({ entrance, exit, loop }, motion, duration, preference.matches, keyframes);
      this.motionPlayer = player;
      const seek = () => { const time = untracked(this.seekTime); if (time !== null) player.seek(time); }; seek();
      const changed = () => { const time = untracked(this.seekTime), elapsed = time ?? player.time(); player.cancel(); player = playObjectMotion({ entrance, exit, loop }, motion, duration, preference.matches, keyframes); this.motionPlayer = player; player.seek(elapsed, time !== null); };
      preference.addEventListener('change', changed);
      cleanup(() => { player.cancel(); this.motionPlayer = undefined; preference.removeEventListener('change', changed); });
    });
    afterRenderEffect(() => {
      const time = this.seekTime();
      if (time !== null) this.motionPlayer?.seek(time);
      for (const animation of this.host.nativeElement.querySelector('.spark')?.getAnimations() ?? []) {
        if (time !== null) { animation.pause(); animation.currentTime = time * 1000; }
        else if (this.legacySeek) animation.play();
      }
      this.legacySeek = time !== null; this.seekVideo();
    });
    // Looks up the copies of a trigger file; teardown or a new file cancels the lookup.
    effect(onCleanup => {
      const attempt = this.attempt();
      if (!attempt.resolving) return;
      const controller = new AbortController();
      onCleanup(() => controller.abort());
      // The start budget for stalled copies counts from the lookup.
      untracked(() => this.stall.begin(this.mediaRequest()));
      void resolvePlaybackSources(attempt.url, attempt.kind, this.base, controller.signal).then(candidates => {
        if (!controller.signal.aborted && untracked(this.attempt) === attempt) this.attempt.set(resolvedAttempt(attempt, candidates, this.stall.elapsed()));
      });
    });
    // The OBS page measures each showing of a trigger file from the layer's mount (hidden looks too); the reveal (the
    // playback key is set) is the play request of pictures and untimed videos.
    if (this.copyReports) effect(() => { const eventId = this.eventId(), request = this.mediaRequest(), key = this.playbackKey(); untracked(() => this.followShowing(eventId, request, key)); });
    // Registered before the start deadline below, so its hold state (timedHold) is there when that one arms.
    afterRenderEffect(cleanup => this.timedVideo(cleanup));
    // Each copy of a trigger file gets one hard start deadline once mounted (startDeadline in media-sources.ts).
    // Editor scrubbing (an untimed video paused at the timeline's time, no preload) is not watched; the "Enable sound"
    // state keeps the video playing muted, so it is not a pause either; only a gesture wait (playback refused even
    // muted) pauses a deadline (askToPlay). After a frame-0 start, PlayWatch watches the play request. Timing and
    // scrubbing are tracked: a layer that starts or stops being scrubbed or timed is armed again.
    afterRenderEffect(cleanup => {
      const attempt = this.attempt(), url = currentCandidate(attempt), timed = !!this.videoTiming(), scrubbing = this.scrubbing();
      if (!attempt.budget || !url) return;
      if (attempt.kind === 'video' && !timed && scrubbing) return;
      untracked(() => {
        // Already started (a cached copy whose event came first): a picture that loaded, a playing video, or a first
        // frame while it is held.
        const element = this.mediaElement();
        if (alreadyStarted(element, this.holdsFirstFrame(element))) { this.stall.begin(this.mediaRequest()); this.stall.settle(); }
        else this.stall.watch(this.mediaRequest(), attempt.index, attempt.candidates.length, url);
        // An untimed copy replacing one in its play phase (after the reveal) is asked to play at once.
        if (!timed && !this.heldOnFirstFrame() && this.playWatch.runs(this.mediaRequest())) this.untimedPlay(true);
      });
      cleanup(() => this.stall.stop());
    });
    // The renderer's hold of an untimed video on frame 0: a new hold starts a new showing (askToPlay counts a first
    // frame already in), and its release (the reveal plays it) is the play request after a frame-0 start.
    let rendererHolds = false;
    afterRenderEffect(() => {
      const holds = this.heldOnFirstFrame();
      untracked(() => {
        if (holds === rendererHolds) return;
        rendererHolds = holds;
        if (this.videoTiming()) return;
        if (holds) { this.playWatch.reset(); this.stalls.reset(); }
        this.untimedPlay(!holds);
      });
    });
    // A copy that stops playing (paused, buffering, emptied, ended) is not carried into a new showing as playing. Its
    // stalls (StallTracker): a `waiting` after a real `playing` (not one a hold paused at once), outside seeks and while
    // the page is visible, until it plays again; a pause or end on purpose, a seek or the page hiding closes one.
    const tracked = (event: Event) => {
      const target = event.target;
      if (!(target instanceof HTMLVideoElement) || target !== this.mediaElement() || target.getAttribute('src') !== untracked(this.mediaSource)) return;
      if (stops.includes(event.type)) this.playWatch.stopped(target.getAttribute('src') ?? '');
      if (!target.paused || (event.type !== 'playing' && event.type !== 'waiting')) this.stalls.event(event.type);
    };
    const stops = ['pause', 'waiting', 'emptied', 'ended'], types = [...stops, 'playing', 'seeking', 'seeked', 'progress'];
    const hidden = () => this.stalls.visibility(this.mediaElement());
    for (const type of types) host.addEventListener(type, tracked, true);
    document.addEventListener('visibilitychange', hidden);
    destroy.onDestroy(() => { for (const type of types) host.removeEventListener(type, tracked, true); document.removeEventListener('visibilitychange', hidden); });
    // An explicit replay (a new playback key, e.g. Play after the timeline ended) of a file that failed for good gets a
    // fresh attempt: the failure marker goes and the copies are looked up again. Pausing and resuming keep the key.
    // Leaving key 0 is not a replay: hidden alert layers get 0 and their job's key on reveal, and a file that failed
    // while hidden was already reported for this showing (it must not be retried and reported again).
    let showing: string | number | undefined;
    effect(() => {
      const key = this.playbackKey();
      untracked(() => {
        const previous = showing; showing = key;
        if (previous === undefined || previous === 0 || previous === key || !this.attempt().failed) return;
        this.stall.reset(); this.playWatch.reset(); this.failedSource.set(null);
        this.attempt.set(startAttempt(this.mediaRequest().url, this.mediaRequest().kind, this.base));
      });
    });
    // Teardown stops this layer's own element for good (a late file must never start once the layer is gone), and so
    // does replacing it for another file: an element that left the page is stopped.
    destroy.onDestroy(() => { this.stall.stop(); this.playWatch.reset(); this.stalls.reset(); this.endShowing(false); stopMedia(this.mediaElement()); });
    afterRenderEffect(cleanup => {
      this.mediaSource();
      // A new copy has not played or stalled yet.
      untracked(() => this.stalls.reset());
      const element = this.mediaElement();
      cleanup(() => { if (element && !element.isConnected) { this.sampleFrames(element); stopMedia(element); } });
    });
    // Alert readiness counts this layer as neither ready nor failed while its copies are looked up or a failed copy is
    // being replaced; once the next element is in place, that element's own state counts.
    afterRenderEffect(() => { host.toggleAttribute('data-overlay-retrying', this.attempt().resolving); });
    // The timeline clock moves every frame; only the sync runs then, not a new controller.
    afterRenderEffect(() => { this.transport(); untracked(() => this.resyncVideo?.()); });
    afterRenderEffect(() => {
      const element = this.textElement()?.nativeElement, metrics = this.textMetrics();
      if (element && metrics) this.fitText(element, metrics);
    });
    afterRenderEffect(cleanup => {
      const element = this.textElement()?.nativeElement;
      if (!element) return;
      // Anything else that resizes the text fits it again; a web font that finished loading always does.
      const refit = (always: boolean) => {
        const metrics = untracked(this.textMetrics);
        if (metrics && (always || this.fittedBox !== `${element.offsetWidth}x${element.offsetHeight}`)) this.fitText(element, metrics);
      };
      const observer = new ResizeObserver(() => refit(false)), fonts = element.ownerDocument.fonts, loaded = () => refit(true);
      observer.observe(element); fonts?.addEventListener('loadingdone', loaded);
      cleanup(() => { observer.disconnect(); fonts?.removeEventListener('loadingdone', loaded); });
    });
    afterNextRender(() => {
      // Lay out text at design resolution, then scale the entire layer. This
      // preserves wrapping in thumbnails, the editor and resized OBS alerts.
      const observer = new ResizeObserver(([entry]) => this.size.set({ width: entry.contentRect.width, height: entry.contentRect.height }));
      observer.observe(host);
      destroy.onDestroy(() => observer.disconnect());
    });
  }

  /**
   * Timed videos play on the alert's clock: from their beginning at the object's start (`motion.delay`), paused at its
   * end (`motionStop`), holding the last frame when not looping. Three clocks: the Studio timeline (follows the transport:
   * scrubbing re-seeks, pausing or a hidden tab pauses), a playing alert or design replay (its own clock from the moment it
   * is shown) and the still editing canvas or a resting example (first frame, paused).
   */
  private timedVideo(cleanup: (fn: () => void) => void): void {
    // A new controller has no gesture wait: a start deadline the previous one paused runs again.
    const timing = this.videoTiming(); this.resyncVideo = undefined; this.endRefusal = undefined; this.timedHold = undefined; this.playWatch.reset(); this.stalls.reset(); this.stall.resume(); untracked(() => this.blocked.set(false));
    if (!timing) return;
    const key = this.playbackKey(), timeline = this.timelineMode(), motion = this.resolvedMotion(), duration = Math.max(.001, this.duration()), muted = this.muted();
    const host = this.host.nativeElement as HTMLElement, delay = Math.min(motion.delay, duration - .001), stop = motionStop(motion, duration);
    const video = () => host.querySelector('video');
    let disposed = false, started: HTMLVideoElement | null = null, lastSeek = -1, unblock: (() => void) | null = null;
    const pending = new WeakSet<HTMLVideoElement>();
    // The controller's last word per element: true = asked to play, false = held (see holdsFirstFrame).
    const decided = new WeakMap<HTMLVideoElement, boolean>();
    // Refused sound belongs to the copy (element) it was refused for: a replacement copy tries sound again, while this
    // controller and its clock carry on (no timeline restart).
    const refusal = new SoundRefusal<HTMLVideoElement>();
    // The copy whose playback was refused even muted: nothing plays until a gesture, so its deadlines wait.
    let gestureWait: HTMLVideoElement | null = null;
    const endRefusal = () => { refusal.clear(); gestureWait = null; unblock?.(); this.blocked.set(false); };
    /** The controller asks `element` to play, or holds it; its deadlines follow (askToPlay). */
    const want = (element: HTMLVideoElement, play: boolean) => {
      decided.set(element, play);
      this.askToPlay(element, play, gestureWait === element);
    };
    // A play() result belongs to the copy it was issued for: a step-down or retry (a new attempt), another element or
    // teardown since makes it stale, and then it changes nothing (no prompt, listeners or soundStarted for a dead copy).
    const issue = (element: HTMLVideoElement) => playTicket(untracked(this.attempt), element.getAttribute('src'));
    const stale = (element: HTMLVideoElement, ticket: PlayTicket) => disposed || element !== video() || !ticketCurrent(ticket, untracked(this.attempt), element.getAttribute('src'));
    const audible = (element: HTMLVideoElement) => typeof timing.volume === 'number' && timing.volume > 0 && !muted && !refusal.mutes(element);
    /** The "Enable sound" prompt and its gesture listeners, once per refused copy; a gesture (enableSound) or the copy's replacement removes both. */
    const prompt = (element: HTMLVideoElement) => {
      if (!refusal.refuse(element)) return;
      this.blocked.set(true); this.playbackBlocked.emit();
      unblock?.();
      const gesture = () => this.enableSound();
      const release = () => { document.removeEventListener('pointerdown', gesture, { capture: true }); document.removeEventListener('keydown', gesture, { capture: true }); if (unblock === release) unblock = null; };
      document.addEventListener('pointerdown', gesture, { capture: true }); document.addEventListener('keydown', gesture, { capture: true });
      unblock = release;
    };
    /** Nothing plays until a gesture: prompt, and the copy's deadlines wait; the click itself calls play(). */
    const waitForGesture = (element: HTMLVideoElement) => { gestureWait = element; prompt(element); want(element, decided.get(element) === true); };
    /** Sound refused: keep the video moving silently and offer its sound; refused even muted, wait for a gesture. */
    const mute = (element: HTMLVideoElement) => {
      element.muted = true; prompt(element);
      const ticket = issue(element);
      void element.play().catch(error => { if (!stale(element, ticket) && refusal.mutes(element) && playRejected(error?.name, true) === 'wait') waitForGesture(element); });
    };
    const run = (element: HTMLVideoElement, play: boolean) => {
      want(element, play);
      element.loop = timing.loop;
      const sound = audible(element);
      if (sound) element.volume = Math.max(0, Math.min(1, timing.volume!));
      const unmuted = sound && element.muted;
      if (element.muted === sound) element.muted = !sound;
      if (!play) { if (!element.paused) element.pause(); return; }
      // A fallback that kept playing muted is audible now ("Enable sound"): report the recovery like a fresh start.
      if (unmuted && !element.paused && !pending.has(element)) this.soundStarted.emit();
      if (!callsPlay({ play, paused: element.paused, pending: pending.has(element), waiting: gestureWait === element })) return;
      pending.add(element);
      const ticket = issue(element);
      void element.play().then(() => { pending.delete(element); if (stale(element, ticket)) { element.pause(); return; } if (sound && !element.muted) this.soundStarted.emit(); }).catch(error => {
        pending.delete(element); if (stale(element, ticket)) return;
        const action = playRejected(error?.name, element.muted);
        if (action === 'mute') mute(element);
        else if (action === 'wait') waitForGesture(element);
        // Same failure as the element's error event; the shared handler moves one copy at most.
        else if (action === 'fail') this.sourceFailed(element.getAttribute('src') ?? '');
      });
    };
    /** Seeks to where the video is at `t` seconds into the alert; false when a video played once has nothing left. */
    const place = (element: HTMLVideoElement, t: number, force: boolean): boolean => {
      const length = element.duration, position = Math.max(0, t - delay);
      // Some recordings (MediaRecorder WebM) don't state their length: seek without wrapping and let the element loop or end.
      if (!Number.isFinite(length) || length <= 0) {
        if (force && Math.abs(element.currentTime - position) > .05) { try { element.currentTime = position; } catch { /* not seekable yet */ } }
        return !element.ended;
      }
      const target = timing.loop ? position % length : Math.min(position, Math.max(0, length - .001));
      if (force || Math.abs(element.currentTime - target) > .25) { try { element.currentTime = target; } catch { /* not seekable yet */ } }
      return timing.loop || position < length;
    };
    // The alert's clock: seconds in and whether it runs (null: the still canvas or a resting example, on frame 0).
    let clock: () => { time: number; playing: boolean } | null = () => null;
    let step: (element: HTMLVideoElement) => void, interval: ReturnType<typeof setInterval> | undefined;
    if (timeline) {
      clock = () => { const transport = untracked(this.transport); return transport && { time: transport.time, playing: transport.playing && !document.hidden }; };
      step = element => {
        const transport = untracked(this.transport); if (!transport) return;
        const due = !timedVideoHeld(clock(), delay, stop);
        // Not loaded yet (a replacement copy): it is wanted playing as soon as it can.
        if (element.readyState < 1) { want(element, due); return; }
        const seeked = transport.seek !== lastSeek; lastSeek = transport.seek;
        const left = place(element, transport.time, seeked || !transport.playing);
        run(element, due && left);
      };
    } else if (key) {
      const began = performance.now(), seconds = () => (performance.now() - began) / 1000;
      clock = () => ({ time: seconds(), playing: true });
      step = element => {
        const t = seconds(), held = timedVideoHeld({ time: t, playing: true }, delay, stop);
        // Not loaded yet (a replacement copy after its start time): it is wanted playing as soon as it can.
        if (element.readyState < 1) { want(element, !held); return; }
        // Before its start time on frame 0, from its stop time on paused at the end.
        if (held) { run(element, false); if (t >= stop) clearInterval(interval); return; }
        if (started !== element) { started = element; run(element, place(element, t, true)); return; }
        // Once started it runs on its own; a video played once stays on its last frame.
        run(element, timing.loop || !element.ended);
      };
      interval = setInterval(() => sync(), 40);
    } else step = element => { run(element, false); if (element.readyState >= 1 && element.currentTime > 0) element.currentTime = 0; };
    const sync = () => {
      if (disposed) return;
      const element = video();
      // No video left (the last copy failed, or the file was cleared): no refusal or prompt can outlive it.
      if (!element) { endRefusal(); return; }
      // The shown element changed (its copy was replaced): the old copy's refusal and gesture wait end with it.
      if (refusal.follow(element)) endRefusal();
      step(element);
    };
    const loaded = (event: Event) => { if (event.target instanceof HTMLVideoElement) sync(); };
    const visibility = () => sync();
    host.addEventListener('loadedmetadata', loaded, true);
    document.addEventListener('visibilitychange', visibility);
    this.resyncVideo = () => sync();
    this.endRefusal = endRefusal;
    this.timedHold = element => controllerHolds(decided.get(element), clock(), delay, stop);
    untracked(sync);
    cleanup(() => {
      disposed = true; clearInterval(interval); unblock?.(); this.resyncVideo = undefined; this.endRefusal = undefined; this.timedHold = undefined; this.playWatch.reset();
      host.removeEventListener('loadedmetadata', loaded, true); document.removeEventListener('visibilitychange', visibility);
      const element = video(); if (element && !element.paused) element.pause();
    });
  }
  private fitText(element: HTMLSpanElement, { width, height, fontSize: requested }: { width: number; height: number; fontSize: number }): void {
    const fits = () => element.offsetHeight <= height && element.scrollWidth <= width;
    element.style.fontSize = `${requested}px`;
    if (!fits()) {
      // Event names vary in length. Treat the chosen size as a maximum and
      // fit at design resolution, before applying the placement scale.
      let low = 1, high = requested;
      while (high - low > .25) {
        const middle = (low + high) / 2;
        element.style.fontSize = `${middle}px`;
        if (fits()) low = middle; else high = middle;
      }
      element.style.fontSize = `${low}px`;
    }
    this.fittedBox = `${element.offsetWidth}x${element.offsetHeight}`;
  }
}
