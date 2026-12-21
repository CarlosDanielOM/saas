import { OverlaySceneRendererComponent } from './overlay-scene-renderer.component';
import { bannerState, type BannerState } from './overlay-brand-banner-report';
import { placementStartSeconds, placementMediaSeconds, placementMountSeconds, placementLayout, eventLook, absoluteLook, alertPlacementIds, type OverlayPlacementReport, type OverlayPlaybackId, type TriggerLook } from './overlay-playback';
import type { InteractionSnapshot } from './overlay-interaction.model';
import type { WidgetStates, WidgetStateSnapshot } from './overlay-widget-contract.generated';
import { acceptWidgetStates, WidgetStateTransport, type WidgetStateMessage } from './overlay-widget-state';
import { widgetModuleFor } from './overlay-widget-registry';
import { OverlayAssetCache, type PreparedAsset } from './overlay-asset-cache';
import type { QueueState, QueueCommand, OverlayPlatform } from './overlay-queue.model';
import { Component, ChangeDetectionStrategy, DestroyRef, ElementRef, inject, signal } from '@angular/core';
import { HttpErrorResponse } from '@angular/common/http';
import { TimeoutError } from 'rxjs';
import { DOCUMENT } from '@angular/common';
import { ActivatedRoute } from '@angular/router';
import { io } from 'socket.io-client';
import { OverlayApi, Snapshot } from './overlay-api.service';
import type { TestMedia, OverlaySpeechPlayback } from './overlay-media.component';
import { layoutSounds, matchesTrigger, type AlertEvent, type AlertLayout, type EventKind, type OverlayWidget } from './overlay-model.generated';
import { placeTrigger } from './overlay-trigger-placement';
import { libraryUrl } from './overlay-library.generated';
import { OVERLAY_PROTOCOL } from './overlay-protocol.generated';
import { siteBuild } from '../../shared/site-build';
import { LiveWidgetEnv } from './widget-runtime/live-env';
import { CUSTOM_WIDGET_ENV } from './widget-runtime/widget-env';
import { MediaCopyReports } from './overlay-copy-reports';
import { SourcesPrefetch } from './media-sources';
interface Event { platform?: OverlayPlatform; serialized?: boolean; id: string; kind: EventKind; triggerId?: string; hasLook?: true; media?: TestMedia; text?: string; tts?: { speechID: string; ownerClientId: string | null; durationMs: number }; layouts?: Record<string, AlertLayout>; look?: TriggerLook; snapshot?: Snapshot; revision?: number }
interface Retry { attempts: number; timer?: ReturnType<typeof setTimeout> }
/** Studio assets and Dima library pictures shown by the layouts (keyed by asset id or library id). */
const layoutAssets = (layouts: AlertLayout[]) => layouts.flatMap(layout => layout.widgets).filter(part => part.visible && (part.kind === 'image' || part.kind === 'video') && (part.assetId || part.kind === 'image' && part.library)).map(part => part.assetId || part.library!);
/** Every sound of every layout; sounds with only a server-resolved `url` (trigger looks) are not prepared. */
const soundAssets = (layouts: AlertLayout[]) => layouts.flatMap(layout => layoutSounds(layout).flatMap(sound => sound.assetId ?? sound.library ?? []));
const retryDelay = (attempt: number) => Math.min(1000 * 2 ** Math.min(attempt, 5), 30000);
const retryable = (error: unknown) => error instanceof TimeoutError || error instanceof HttpErrorResponse && (error.status === 0 || error.status === 408 || error.status === 429 || error.status >= 500);
interface Playing { assets: Map<string, PreparedAsset>; event: Event; widgets: OverlayWidget[]; snapshot: Snapshot; pending: Set<string>; timers: Map<string, ReturnType<typeof setTimeout>> }
@Component({
  selector: 'app-overlay-runtime', imports: [OverlaySceneRendererComponent], changeDetection: ChangeDetectionStrategy.OnPush,
  providers: [LiveWidgetEnv, { provide: CUSTOM_WIDGET_ENV, useExisting: LiveWidgetEnv }, MediaCopyReports, { provide: SourcesPrefetch, useFactory: () => new SourcesPrefetch() }],
  template: `@if (snapshot(); as scene) {
    <app-overlay-scene-renderer [scene]="scene" [jobs]="playing()" [publicId]="publicId" [audioOwner]="rendererClientId()" [viewport]="viewport()" [states]="widgetStates()" [clockOffset]="clockOffset()"
      (started)="renderedStarted($event)" (ready)="renderedReady($event)" (ended)="renderedEnded($event)" (failed)="renderedEnded($event,true)"
      (issue)="reportIssue($event)" (soundStarted)="soundStarted()" (speechPlayback)="renderedSpeech($event)" />
  }`,
  styles: `:host { position:relative; display:block; width:100vw; height:100vh; margin:0; padding:0; background:transparent; overflow:hidden }`
})
export class OverlayRuntimeComponent {
  readonly snapshot = signal<Snapshot | null>(null);
  readonly widgetStates = signal<WidgetStates>({});
  readonly clockOffset = signal(0);
  private readonly stateTransport = new WidgetStateTransport();
  delivery(widget: OverlayWidget) { return widgetModuleFor(widget, 'scene')?.definition.delivery; }
  private acceptState(data: WidgetStateMessage): void {
    const accepted = this.stateTransport.accept(data);
    if (accepted) this.acceptStateSnapshot(accepted.widgetStates, accepted.serverTime, accepted.failedSources);
  }
  private acceptStateSnapshot(states: WidgetStates, serverTime?: number, failedSources?: readonly string[]): void {
    if (serverTime !== undefined && Number.isFinite(serverTime)) {
      this.clockOffset.set(serverTime - Date.now());
    }
    this.widgetStates.set(acceptWidgetStates(this.widgetStates(), states, this.snapshot()?.widgets ?? [], failedSources));
  }
  private acceptInteractions(data?: InteractionSnapshot): void {
    if (data) this.acceptState({ interactions: data });
  }
  readonly playing = signal<Playing[]>([]);
  private readonly api = inject(OverlayApi);
  /** Plain trigger files: their copies are asked together with the event's details (SourcesPrefetch). */
  private readonly prefetch = inject(SourcesPrefetch);
  private readonly assetCache = new OverlayAssetCache();
  readonly publicId = inject(ActivatedRoute).snapshot.paramMap.get('publicId') || '';
  private readonly receiptKey = 'overlay-playback:' + this.publicId;
  private readonly receipts = this.readReceipts();
  private clientId = this.receipts.clientId;
  private releaseIdentity?: () => void;
  /** Protocol and build tell the API which page versions are in use (admin site: when old compatibility code can go). */
  private readonly socket = io(`${this.api.base}/overlay-studio/${this.publicId}`, { auth: this.sourceAuth(), transports: ['websocket'], autoConnect: false });
  private queue: Event[] = [];
  private inFlight = new Map<string, Event>();
  /** Alert widgets occupied by each started event: one alert per box at a time. */
  private boxes = new Map<string, string[]>();
  readonly viewport = signal({ width: 0, height: 0 });
  private fonts: Promise<unknown> = Promise.resolve();
  private eventRetries = new Map<string, Retry>();
  private queueState: QueueState = { revision: -1, all: false, platforms: {} };
  private commands = new Set<string>();
  private batching = false;
  private seen = new Set<string>();
  private completed = new Set<string>(this.receipts.completed);
  private active: string | null = null;
  private disposed = false;
  private revision = -1;
  private targetRevision = -1;
  private refreshing = false;
  private snapshotRetry: Retry = { attempts: 0 };
  private generation = 0;
  private connectionEpoch = 0;
  private readonly replayIds = new Set<string>();
  private issue: 'snapshot' | 'event' | 'media' | 'autoplay' | null = null;
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef).nativeElement;
  /** OBS's last word on this source (obsSourceActiveChanged / obsSourceVisibleChanged); null until it says something. */
  private obsActive: boolean | null = null;
  private obsShown: boolean | null = null;
  private bannerReport?: ReturnType<typeof setTimeout>;
  constructor() {
    // Showings still open when this page goes report before its socket does (overlay-copy-reports.ts).
    const copyReports = inject(MediaCopyReports);
    const doc = inject(DOCUMENT); const oldBody = doc.body.style.background, oldRoot = doc.documentElement.style.background;
    doc.body.style.background = 'transparent'; doc.documentElement.style.background = 'transparent';
    const referrer = doc.createElement('meta'); referrer.name = 'referrer'; referrer.content = 'no-referrer'; doc.head.append(referrer);
    // An empty page never requests its web font, so the first alert would swap fonts mid-animation.
    if (doc.fonts) this.fonts = Promise.all(['400', '700'].map(weight => doc.fonts.load(`${weight} 40px 'Plus Jakarta Sans'`))).catch(() => {});
    const view = doc.defaultView, measure = () => { this.viewport.set({ width: view?.innerWidth ?? 0, height: view?.innerHeight ?? 0 }); this.reportBannerSoon(); };
    measure(); view?.addEventListener('resize', measure);
    // The logo banner report (protocol 3): what OBS says about this source, the page's visibility and the banner frame
    // loading, each sent with the next health report. Nothing here is waited on.
    const active = (event: globalThis.Event) => { this.obsActive = !!(event as CustomEvent<{ active?: boolean }>).detail?.active; this.reportBannerSoon(); };
    const shown = (event: globalThis.Event) => { this.obsShown = !!(event as CustomEvent<{ visible?: boolean }>).detail?.visible; this.reportBannerSoon(); };
    const visibility = () => this.reportBannerSoon();
    const frameLoaded = (event: globalThis.Event) => { if (event.target instanceof HTMLIFrameElement && event.target.closest('[data-kind="brand-banner"]')) this.reportBannerSoon(); };
    view?.addEventListener('obsSourceActiveChanged', active); view?.addEventListener('obsSourceVisibleChanged', shown);
    doc.addEventListener('visibilitychange', visibility); this.host.addEventListener('load', frameLoaded, true);
    this.socket.on('overlay-state', state => {
      this.stateTransport.begin(state);
      this.batching = true;
      if (state.revision >= this.revision) { this.revision = state.revision; this.snapshot.set(state.snapshot); this.warmAssets(state.snapshot); this.snapshotRecovered(); }
      this.acceptState(state);
      if (Array.isArray(state.pendingIds)) {
        const retained = new Set<string>(state.pendingIds);
        // Replayed pending deliveries may show captions, but never restart TTS audio.
        for (const id of retained) this.replayIds.add(id);
        while (this.replayIds.size > 5000) this.replayIds.delete(this.replayIds.values().next().value!);
        for (const event of [...this.queue, ...this.inFlight.values()]) if (!retained.has(event.id)) this.finish(event.id);
      }
      this.applyQueueState(state.controls);
      for (const command of state.commands ?? []) this.applyControl(command);
      this.batching = false; this.next(); this.reportHealth(); this.reportBannerSoon();
    });
    // Custom widget data (chat, alerts, store, session) for this overlay's code layers.
    inject(LiveWidgetEnv).attach(this.publicId, this.socket);
    // Which copy of a trigger file this source played (players inject MediaCopyReports; only this page provides it).
    copyReports.attach(this.socket);
    this.socket.on('overlay-interactions', (state: InteractionSnapshot) => this.acceptInteractions(state));
    this.socket.on('overlay-widget-states', (state: WidgetStateSnapshot) => this.acceptState(state));
    this.socket.on('overlay-queue-state', (state: QueueState) => this.applyQueueState(state));
    this.socket.on('overlay-control', (command: QueueCommand) => this.applyControl(command));
    this.socket.on('overlay-updated', (state?: { revision: number }) => {
      this.targetRevision = Math.max(this.targetRevision, state?.revision ?? this.revision + 1);
      void this.refresh();
    });
    this.socket.on('overlay-event', (event: Event) => this.enqueue(event));
    this.socket.on('overlay-expired', (ids: string[]) => { for (const id of ids) this.finish(id); });
    this.socket.on('overlay-revoked', () => this.clear());
    this.socket.on('disconnect', reason => {
      this.connectionEpoch++;
      this.batching = true;
      for (const event of [...this.queue, ...this.inFlight.values(), ...this.playing().map(job => job.event)]) if (event.tts) this.finish(event.id, 'disconnected');
      this.batching = false;
      if (reason === 'io server disconnect') this.clear();
    });
    this.saveReceipts();
    const healthTimer = setInterval(() => { this.saveReceipts(); this.reportHealth(); this.reportPlayback(); }, 15000);
    if (/^[a-f0-9]{48}$/.test(this.publicId)) this.connectSource();
    inject(DestroyRef).onDestroy(() => { copyReports.flush(); this.disposed = true; this.releaseIdentity?.(); clearInterval(healthTimer); clearTimeout(this.bannerReport); view?.removeEventListener('resize', measure);
      view?.removeEventListener('obsSourceActiveChanged', active); view?.removeEventListener('obsSourceVisibleChanged', shown); doc.removeEventListener('visibilitychange', visibility); this.host.removeEventListener('load', frameLoaded, true); this.clear(); this.socket.disconnect(); doc.body.style.background = oldBody; doc.documentElement.style.background = oldRoot; referrer.remove(); });
  }
  private connectSource(): void {
    // Duplicated tabs inherit sessionStorage. A live tab holds its identity;
    // refreshing releases the lock, while a second source receives a fresh ID.
    if (!navigator.locks) { this.socket.connect(); return; }
    void navigator.locks.request('overlay-source:' + this.clientId, { ifAvailable: true }, async lock => {
      if (this.disposed) return;
      if (!lock) {
        this.clientId = crypto.randomUUID(); this.completed.clear(); this.seen.clear();
        this.socket.auth = this.sourceAuth(); this.saveReceipts(); this.connectSource(); return;
      }
      await new Promise<void>(resolve => { this.releaseIdentity = resolve; this.saveReceipts(); this.socket.connect(); });
    }).catch(() => { if (!this.disposed) this.socket.connect(); });
  }
  private sourceAuth() { return { clientId: this.clientId, protocol: OVERLAY_PROTOCOL, build: siteBuild() }; }
  private readReceipts(): { clientId: string; completed: string[] } {
    try {
      const value = JSON.parse(sessionStorage.getItem(this.receiptKey) || 'null');
      if (value && typeof value.clientId === 'string' && /^[a-f0-9-]{36}$/.test(value.clientId) && Array.isArray(value.completed)
        && Date.now() - value.at < 30 * 60 * 1000) return { clientId: value.clientId, completed: value.completed.filter((id: unknown) => typeof id === 'string').slice(-512) };
    } catch { /* Storage is optional; live reconnect still works. */ }
    return { clientId: crypto.randomUUID(), completed: [] };
  }
  private saveReceipts(): void {
    try { sessionStorage.setItem(this.receiptKey, JSON.stringify({ clientId: this.clientId, completed: [...this.completed], at: Date.now() })); } catch { /* Restricted browser storage. */ }
  }
  private reportHealth(): void {
    if (this.socket.connected && this.revision >= 0) this.socket.emit('overlay-health', { revision: this.revision, issue: this.issue, bannerState: this.bannerState() });
  }
  /** Several banner changes in a row (a resize, OBS events) become one report. */
  private reportBannerSoon(): void {
    clearTimeout(this.bannerReport);
    this.bannerReport = setTimeout(() => this.reportHealth(), 250);
  }
  private bannerState(): BannerState {
    return bannerState(this.host, this.snapshot(), this.viewport(), { active: this.obsActive, shown: this.obsShown });
  }
  reportIssue(issue: 'snapshot' | 'event' | 'media' | 'autoplay'): void { this.issue = issue; this.reportHealth(); }
  failedPlacement(id: string, widget: string): void { this.reportIssue('media'); this.finishPlacement(id, widget, 'error'); }
  speechPlayback(job: Playing, widget: string, report: OverlaySpeechPlayback): void {
    if (this.socket.connected && job.event.tts?.ownerClientId === this.clientId && job.widgets[0]?.id === widget) {
      this.socket.emit('overlay-speech-playback', { eventId: job.event.id, speechID: job.event.tts.speechID, ...report });
    }
  }
  rendererClientId(): string { return this.clientId; }
  renderedStarted(event: OverlayPlacementReport): void { if (typeof event.id === 'string') this.started(event.id,event.widgetId,event.duration); }
  renderedReady(event: { id: OverlayPlaybackId }): void {
    const job = this.playing().find(item => item.event.id === event.id); if (!job) return;
    for (const w of job.widgets) if (job.pending.has(w.id)) {
      clearTimeout(job.timers.get(w.id));
      job.timers.set(w.id, setTimeout(() => this.finishPlacement(job.event.id, w.id), placementStartSeconds(job.event,w) * 1000));
    }
  }
  renderedEnded(event: OverlayPlacementReport,failed = false): void {
    if (typeof event.id !== 'string') return;
    if (failed) this.failedPlacement(event.id,event.widgetId); else this.finishPlacement(event.id,event.widgetId,'ended');
  }
  renderedSpeech(event: OverlayPlacementReport & { report: OverlaySpeechPlayback }): void {
    const job = this.playing().find(item => item.event.id === event.id);
    if (job) this.speechPlayback(job,event.widgetId,event.report);
  }
  private snapshotRecovered(): void {
    if (this.revision < this.targetRevision) return;
    clearTimeout(this.snapshotRetry.timer);
    this.snapshotRetry = { attempts: 0 };
    if (this.issue === 'snapshot') this.issue = null;
  }
  private async refresh() {
    if (this.disposed || this.refreshing || this.revision >= this.targetRevision) return;
    clearTimeout(this.snapshotRetry.timer);
    this.refreshing = true;
    const generation = this.generation;
    let shouldRetry = true;
    try {
      const state = await this.api.request<{ revision: number; snapshot: Snapshot; interactions?: InteractionSnapshot } & Partial<WidgetStateSnapshot>>('GET', `public/${this.publicId}`);
      if (this.disposed || generation !== this.generation) return;
      if (state.revision >= this.revision) {
        this.revision = state.revision; this.snapshot.set(state.snapshot); this.warmAssets(state.snapshot);
        this.acceptState(state);
        // Once the new overlay is drawn: until then the page still shows the old banner, which must not be measured as the new one.
        this.snapshotRecovered(); this.reportBannerSoon();
      }
    } catch (error) {
      if (this.disposed || generation !== this.generation) return;
      if (this.revision < this.targetRevision) this.reportIssue('snapshot');
      shouldRetry = retryable(error);
    } finally {
      if (!this.disposed && generation === this.generation) {
        this.refreshing = false;
        // A newer publication can arrive while the previous request is still running.
        if (shouldRetry && this.revision < this.targetRevision) {
          this.snapshotRetry.timer = setTimeout(() => void this.refresh(), retryDelay(this.snapshotRetry.attempts++));
        }
      }
    }
  }
  private reportPlayback(): void {
    if (this.socket.connected) this.socket.emit('overlay-playback', { active: [...this.inFlight.keys(), ...this.playing().map(job => job.event.id)].slice(0, 5000), queued: this.queue.map(event => event.id).slice(0, 5000) });
  }
  private paused(event: Event): boolean { return this.queueState.platforms[event.platform ?? 'twitch'] ?? this.queueState.all; }
  private applyQueueState(state?: QueueState): void {
    if (state && state.revision >= this.queueState.revision) this.queueState = { ...state, all: state.all ?? false, platforms: state.platforms ?? {} };
    this.next();
  }
  private applyControl(command: QueueCommand): void {
    if (!command || !['skip', 'clear'].includes(command.action) || !Array.isArray(command.eventIds)) return;
    if (!this.commands.has(command.id)) {
      this.commands.add(command.id);
      if (this.commands.size > 512) this.commands.delete(this.commands.values().next().value!);
      const previous = this.batching; this.batching = true;
      const ids = new Set(command.eventIds);
      const active = new Set([...this.inFlight.keys(), ...this.playing().map(job => job.event.id)]);
      // Commands carry only IDs captured by the server for this source and platform.
      // A delayed/replayed clear must never discard a later arrival.
      const affected = command.action === 'skip' ? [...active].filter(id => ids.has(id)) : [...ids].filter(id => !active.has(id));
      for (const id of affected) this.finish(id);
      this.batching = previous;
      this.next();
    }
    this.socket.emit('overlay-control-ack', command.id);
  }
  private enqueue(event: Event) {
    if (this.completed.has(event.id)) { this.socket.emit('overlay-ended', event.id); return; }
    if (this.seen.has(event.id)) return; this.seen.add(event.id);
    this.queue.push({ ...event, platform: event.platform ?? 'twitch', serialized: this.snapshot()?.waitFor.includes(event.kind) ?? false });
    this.next();
  }
  /** Starts what may start, then reports playback. Callers rely on this report; inside a batch, the batch's own `next()` sends it. */
  private next() {
    if (this.batching || this.disposed || !this.socket.connected) return;
    // A paused platform does not block eligible events from another platform.
    let index: number;
    const busy = new Set([...this.boxes.values()].flat());
    while ((index = this.queue.findIndex(event => !this.paused(event) && (!event.serialized || !this.active) && !this.alertBoxes(event).some(id => busy.has(id)))) >= 0) {
      const [event] = this.queue.splice(index, 1);
      if (event.serialized) this.active = event.id;
      const boxes = this.alertBoxes(event);
      if (boxes.length) { this.boxes.set(event.id, boxes); boxes.forEach(id => busy.add(id)); }
      this.inFlight.set(event.id, event);
      void this.start(event);
    }
    this.reportPlayback();
  }
  /** Alerts of any category queue per alert widget, even when their category does not wait for others. */
  private alertBoxes(event: Event): string[] { return alertPlacementIds(this.snapshot()?.widgets ?? [],event.kind); }
  private async start(event: Event) {
    const generation = this.generation, connectionEpoch = this.connectionEpoch;
    // A plain trigger file (no look) that a layer of this page plays is known from the socket event: its copies are
    // asked now, alongside the details (a retry does not ask again). The player uses the answer only once the details,
    // which confirm this source may play the event, name the same file.
    const plays = event.kind === 'trigger' && !event.hasLook && !event.tts && !!this.snapshot()?.widgets.some(w => w.visible && w.kind === 'trigger' && matchesTrigger(w, event.triggerId));
    const media = plays ? event.media : undefined;
    if (media?.url && !this.eventRetries.has(event.id)) this.prefetch.start(event.id, media.url.startsWith('/') ? this.api.base + media.url : media.url, media.type, this.api.base);
    try {
      const identity = new URLSearchParams({ clientId: this.clientId, socketId: this.socket.id ?? '' });
      const full = await this.api.request<Event>('GET', `public/${this.publicId}/events/${event.id}?${identity}`);
      if (this.disposed || generation !== this.generation || this.completed.has(event.id)) return;
      full.tts ??= event.tts;
      if (full.tts) {
        const tts = full.tts;
        if (full.kind !== 'tts' || typeof tts.speechID !== 'string' || !tts.speechID || tts.speechID.length > 128 ||
          tts.ownerClientId !== null && typeof tts.ownerClientId !== 'string' || !Number.isFinite(tts.durationMs) || tts.durationMs <= 0 || tts.durationMs > 60_000 ||
          connectionEpoch !== this.connectionEpoch || !this.socket.connected) { this.finish(event.id, 'stale_delivery'); return; }
        if (this.replayIds.has(full.id)) full.tts = { ...tts, ownerClientId: null };
        if (full.tts.ownerClientId !== this.clientId) full.media = undefined;
      }
      this.cancelEventRetry(event.id);
      if (this.issue === 'event' && !this.eventRetries.size) { this.issue = null; this.reportHealth(); }
      const snapshot = full.snapshot ?? this.snapshot(); if (!snapshot) { this.finish(event.id); return; }
      const widgets = snapshot.widgets.filter(w => w.visible && this.delivery(w) === 'event' && (w.kind === event.kind && (event.kind !== 'trigger' || matchesTrigger(w, full.triggerId)) || w.kind === 'alert' && w.events?.includes(event.kind as AlertEvent)))
        .map(w => placeTrigger(w, snapshot, full.id));
      if (!widgets.length) { this.finish(event.id); return; }
      if (full.media?.url.startsWith('/')) full.media.url = this.api.base + full.media.url;
      const assets = new Map<string, PreparedAsset>();
      // A trigger look carries plain playback URLs (no Studio assets): nothing to download first, but its text waits for the font.
      const look = eventLook(full);
      if (look || this.prefetch.take(event.id, full.media?.url ?? '') === null) this.prefetch.drop(event.id);
      if (look) {
        full.look = absoluteLook(look, this.api.base);
        if (look.layout.widgets.some(part => part.visible && part.kind === 'text')) await Promise.race([this.fonts, new Promise(resolve => setTimeout(resolve, 1500))]);
      } else if (!full.media && !full.tts) {
        const layouts = widgets.flatMap(w => placementLayout(full, w)?.layout ?? []);
        const ids = new Set([...layoutAssets(layouts), ...soundAssets(layouts)]);
        await Promise.all([...[...ids].map(async id => {
          const asset = await this.assetCache.prepare(this.assetUrl(id));
          if (asset) assets.set(id, asset);
        }), layouts.some(layout => layout.widgets.some(part => part.visible && part.kind === 'text')) ? Promise.race([this.fonts, new Promise(resolve => setTimeout(resolve, 1500))]) : null]);
      }
      if (this.disposed || generation !== this.generation || this.completed.has(event.id) || full.tts && (connectionEpoch !== this.connectionEpoch || !this.socket.connected)) {
        assets.forEach(asset => asset.release()); return;
      }
      this.inFlight.delete(event.id);
      const job: Playing = { assets, event: full, snapshot, widgets, pending: new Set(widgets.map(w => w.id)), timers: new Map() };
      this.playing.update(all => [...all, job]); this.reportPlayback();
      // A designed alert's own clock starts when the renderer shows it (renderedReady).
      for (const w of widgets) job.timers.set(w.id, setTimeout(() => this.finishPlacement(event.id, w.id), placementMountSeconds(full,w) * 1000));
    } catch (error) {
      if (this.disposed || generation !== this.generation || this.completed.has(event.id)) return;
      this.prefetch.drop(event.id);
      this.reportIssue('event');
      if (event.tts) { this.finish(event.id, 'delivery_error'); return; }
      if (!retryable(error)) { this.finish(event.id); return; }
      // Keep the serial slot and server receipt until playback succeeds or the user skips it.
      const retry = this.eventRetries.get(event.id) ?? { attempts: 0 };
      this.eventRetries.set(event.id, retry);
      retry.timer = setTimeout(() => {
        if (generation === this.generation && this.inFlight.has(event.id)) void this.start(event);
      }, retryDelay(retry.attempts++));
    }
  }
  /** A Dima library file (served by this site) or a Studio asset through this overlay's public link. */
  private assetUrl(id: string): string {
    return libraryUrl(id) || `${this.api.base}/overlay-studio/public/${encodeURIComponent(this.publicId)}/assets/${encodeURIComponent(id)}`;
  }
  private warmAssets(snapshot: Snapshot): void {
    const layouts = snapshot.widgets.filter(w => w.visible && w.kind === 'alert').flatMap(w => {
      const design = snapshot.designs.find(d => d.id === w.designId);
      return design ? (w.events ?? []).flatMap(event => [design.events?.[event],
        ...(design.variants?.[event] ?? []).filter(v => v.enabled).map(v => v.layout)]) : [];
    }).filter((layout): layout is AlertLayout => !!layout);
    // Pictures first: they gate an alert's start, while sounds can begin a moment later.
    this.assetCache.warm([...new Set([...layoutAssets(layouts), ...soundAssets(layouts)])].map(id => this.assetUrl(id)));
  }
  private cancelEventRetry(id: string): void {
    clearTimeout(this.eventRetries.get(id)?.timer);
    this.eventRetries.delete(id);
  }
  started(id: string, widget: string, duration?: number) {
    const job = this.playing().find(p => p.event.id === id); if (!job) return;
    if (this.issue === 'media' || this.issue === 'autoplay') { this.issue = null; this.reportHealth(); }
    clearTimeout(job.timers.get(widget));
    // Read-TTS durationMs bounds captions only. Normal TTS fallback may exceed 60s.
    const seconds = placementMediaSeconds(job.event,duration);
    job.timers.set(widget, setTimeout(() => this.finishPlacement(id, widget), seconds * 1000));
  }
  soundStarted(): void { if (this.issue === 'media' || this.issue === 'autoplay') { this.issue = null; this.reportHealth(); } }
  finishPlacement(id: string, widget: string, reason = 'timeout') {
    const job = this.playing().find(p => p.event.id === id); if (!job) return;
    if (job.event.tts && job.widgets[0]?.id === widget && job.event.tts.ownerClientId === this.clientId) { this.finish(id, reason); return; }
    job.pending.delete(widget); clearTimeout(job.timers.get(widget));
    if (!job.pending.size) this.finish(id, reason);
    else this.playing.update(jobs => [...jobs]);
  }
  private finish(id: string, reason = 'cancelled') {
    if (this.completed.has(id)) return;
    const event = this.playing().find(p => p.event.id === id)?.event ?? this.inFlight.get(id) ?? this.queue.find(event => event.id === id);
    if (event?.tts?.ownerClientId === this.clientId && !this.replayIds.has(id) && this.socket.connected) this.socket.emit('overlay-speech-ended', { eventId: id, speechID: event.tts.speechID, reason });
    this.cancelEventRetry(id); this.prefetch.drop(id);
    this.seen.add(id); this.inFlight.delete(id); this.queue = this.queue.filter(event => event.id !== id);
    this.boxes.delete(id);
    const job = this.playing().find(p => p.event.id === id); job?.timers.forEach(clearTimeout); job?.assets.forEach(asset => asset.release());
    this.playing.update(all => all.filter(p => p.event.id !== id)); this.completed.add(id);
    while (this.completed.size > 512) { const oldest = this.completed.values().next().value!; this.completed.delete(oldest); this.seen.delete(oldest); }
    this.saveReceipts(); this.socket.emit('overlay-ended', id);
    // Retain receipts for this connection; reconnect replay must not play completed events twice.
    if (this.active === id) this.active = null;
    this.next();
  }
  private clear() { this.widgetStates.set({}); this.stateTransport.reset(); this.generation++; this.assetCache.clear(); this.prefetch.clear(); this.playing().forEach(p => p.assets.forEach(asset => asset.release())); clearTimeout(this.snapshotRetry.timer); this.snapshotRetry = { attempts: 0 }; this.targetRevision = -1; this.refreshing = false; this.eventRetries.forEach(retry => clearTimeout(retry.timer)); this.eventRetries.clear(); this.playing().forEach(p => p.timers.forEach(clearTimeout)); this.playing.set([]); this.queue = []; this.inFlight.clear(); this.boxes.clear(); this.active = null; this.snapshot.set(null); }
}
