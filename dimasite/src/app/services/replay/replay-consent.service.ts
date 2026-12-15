import { HttpClient, HttpErrorResponse, provideHttpClient, withFetch, withInterceptors } from '@angular/common/http';
import { DestroyRef, EnvironmentInjector, Injectable, PLATFORM_ID, createEnvironmentInjector, inject, signal, untracked } from '@angular/core';
import { isPlatformBrowser } from '@angular/common';
import { Observable, Subscription, firstValueFrom, map } from 'rxjs';

import { authHeaderInterceptor } from '../../interceptors/auth-header.interceptor';
import { LinksService } from '../links.service';
import { SessionAuthService } from '../session-auth.service';
import { parseReplayPreference, replayPreferenceAllowsRecording, type ReplayBatch, type ReplayPreference } from './replay-contract';

/**
 * The signed-in creator's replay choice (`/growth/replay/preference`, separate from the growth
 * preferences and with its own version). The server only keeps it on while product statistics
 * are on; anything missing or unavailable counts as off.
 */
@Injectable({ providedIn: 'root' })
export class ReplayPreferenceApiService {
  private readonly injector = inject(EnvironmentInjector);
  private readonly links = inject(LinksService);
  private client: HttpClient | null = null;

  /**
   * The app's authenticated client (same session interceptor), on the Fetch backend so every
   * replay request can say: no Referer (the dashboard address never leaves), no cookies, no cache.
   */
  private http(): HttpClient {
    this.client ??= createEnvironmentInjector(
      [provideHttpClient(withFetch(), withInterceptors([authHeaderInterceptor]))],
      this.injector,
      'replay-http'
    ).get(HttpClient);
    return this.client;
  }

  private url(path: string): string {
    return `${this.links.getApiUrl()}/growth/replay${path}`;
  }

  get(): Observable<ReplayPreference> {
    return this.http()
      .get<unknown>(this.url('/preference'), PRIVATE_REQUEST)
      .pipe(map((body) => this.parse(body)));
  }

  /** Full choice with the version it was based on; 409 means it changed elsewhere. */
  put(pref: ReplayPreference): Observable<ReplayPreference> {
    const body: ReplayPreference = { enabled: pref.enabled, version: pref.version };
    return this.http()
      .put<unknown>(this.url('/preference'), body, PRIVATE_REQUEST)
      .pipe(map((response) => this.parse(response)));
  }

  /** One batch of frames; true only for a 2xx answer. keepalive lets the last batch finish on page hide. */
  record(batch: ReplayBatch): Observable<boolean> {
    return this.http()
      .post(this.url(''), batch, { ...PRIVATE_REQUEST, observe: 'response', responseType: 'text', keepalive: true })
      .pipe(map((response) => response.status >= 200 && response.status < 300));
  }

  private parse(body: unknown): ReplayPreference {
    const parsed = parseReplayPreference(body);
    if (!parsed) throw new Error('Unexpected replay preference response');
    return parsed;
  }
}

const PRIVATE_REQUEST = { referrerPolicy: 'no-referrer', credentials: 'omit', cache: 'no-store' } as const;

export function isReplayConflict(error: unknown): boolean {
  return error instanceof HttpErrorResponse && error.status === 409;
}

export type ReplayConsentStatus = 'idle' | 'loading' | 'ready' | 'error';

export interface ReplayConsentState {
  /** Twitch user id the state belongs to ('' when signed out). */
  owner: string;
  status: ReplayConsentStatus;
  /** Last answer from the server; null until loaded or after a failed load (= off). */
  pref: ReplayPreference | null;
  /** This tab was asked to stop (here or in another tab): no recording until the server confirms. */
  stopped: boolean;
  saving: boolean;
}

export type ReplaySaveResult = 'saved' | 'conflict' | 'failed' | 'stale';

type ReplayTabMessage = { type: 'off' } | { type: 'changed' };

const CHANNEL_NAME = 'dimasite.replay.v1';
const EMPTY: ReplayConsentState = { owner: '', status: 'idle', pref: null, stopped: false, saving: false };

/**
 * One cached replay choice per signed-in identity, in memory only. Loaded at most once per page
 * load (until a change here or in another tab), dropped when the account changes.
 *
 * Fail closed: stopping takes effect locally (and in other tabs) before the server answers, and a
 * failed stop keeps this tab stopped until the page reloads.
 */
@Injectable({ providedIn: 'root' })
export class ReplayConsentService {
  private readonly api = inject(ReplayPreferenceApiService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));
  private request: Subscription | null = null;
  private channel: BroadcastChannel | null = null;

  readonly state = signal<ReplayConsentState>(EMPTY);

  constructor() {
    if (this.isBrowser && typeof BroadcastChannel === 'function') {
      try {
        this.channel = new BroadcastChannel(CHANNEL_NAME);
        this.channel.onmessage = (event: MessageEvent<unknown>) => this.onTabMessage(event.data);
      } catch {
        this.channel = null;
      }
    }
    inject(DestroyRef).onDestroy(() => {
      this.request?.unsubscribe();
      this.channel?.close();
    });
  }

  /** The signed-in Twitch user id right now, without tracking it in a caller's effect. */
  currentOwner(): string {
    return untracked(() => this.sessionAuth.getSessionSnapshot()?.twitchUser.id ?? '').trim();
  }

  /** Starts the one GET for this identity if it has not run yet. Safe to call from effects. */
  ensure(owner: string): void {
    if (!this.isBrowser) return;
    const current = untracked(() => this.state());
    if (current.owner !== owner) this.reset(owner);
    if (!owner) return;
    if (untracked(() => this.state()).status === 'idle') this.load();
  }

  /** Loads again (Profile retry, or after a change elsewhere). */
  load(): void {
    const owner = this.currentOwner();
    if (!owner) return;
    if (untracked(() => this.state()).owner !== owner) this.reset(owner);
    this.request?.unsubscribe();
    this.patch(owner, { status: 'loading' });
    this.request = this.api.get().subscribe({
      next: (pref) => this.patch(owner, { status: 'ready', pref }),
      // Unavailable counts as off.
      error: () => this.patch(owner, { status: 'error', pref: null })
    });
  }

  /** Recording may run for this identity under exactly this preference version. */
  allowsRecording(owner: string, version: number): boolean {
    const state = untracked(() => this.state());
    return (
      !!owner &&
      state.owner === owner &&
      state.status === 'ready' &&
      !state.stopped &&
      replayPreferenceAllowsRecording(state.pref) &&
      state.pref.version === version
    );
  }

  /** The preference to record under, or null when recording must not run. */
  recordingPreference(owner: string): ReplayPreference | null {
    const state = this.state();
    if (!owner || state.owner !== owner || state.status !== 'ready' || state.stopped) return null;
    return replayPreferenceAllowsRecording(state.pref) ? state.pref : null;
  }

  /**
   * Turns replay on or off. Off always works: it stops this tab and the others first, then saves;
   * a version conflict reloads and retries once. On never overwrites a newer choice: a conflict
   * reloads and reports it.
   */
  async setEnabled(enabled: boolean): Promise<ReplaySaveResult> {
    // Stopping never waits for anything.
    if (!enabled) this.stopLocally();
    const owner = this.currentOwner();
    const start = untracked(() => this.state());
    if (!owner || start.owner !== owner || start.saving) return 'stale';
    this.patch(owner, { saving: true });
    const still = () => this.currentOwner() === owner && untracked(() => this.state()).owner === owner;
    try {
      let base = start.pref?.version ?? 0;
      for (let attempt = 0; attempt < 2; attempt++) {
        try {
          const saved = await firstValueFrom(this.api.put({ enabled, version: base }));
          if (!still()) return 'stale';
          this.patch(owner, { status: 'ready', pref: saved, stopped: false });
          this.post({ type: 'changed' });
          return 'saved';
        } catch (error) {
          if (!still()) return 'stale';
          if (!isReplayConflict(error)) return 'failed';
          const latest = await firstValueFrom(this.api.get()).catch(() => null);
          if (!still()) return 'stale';
          if (!latest) {
            this.patch(owner, { status: 'error', pref: null });
            return 'failed';
          }
          this.patch(owner, { status: 'ready', pref: latest });
          // Someone else saved first. Off is retried on top of their version; on is not.
          if (enabled || !latest.enabled) {
            if (!enabled) this.post({ type: 'changed' });
            return enabled ? 'conflict' : 'saved';
          }
          base = latest.version;
        }
      }
      return 'failed';
    } finally {
      if (still()) this.patch(owner, { saving: false });
    }
  }

  /**
   * Stops recording in this tab and every other open tab right now, before any request. Used before
   * turning replay or product statistics off.
   */
  stopLocally(): void {
    const owner = untracked(() => this.state()).owner;
    if (owner) this.patch(owner, { stopped: true });
    this.post({ type: 'off' });
  }

  /** The server changed the choice by itself (product statistics were saved off): reload it. */
  serverChanged(): void {
    this.post({ type: 'changed' });
    this.forget(false);
    const owner = this.currentOwner();
    if (owner) this.load();
  }

  private onTabMessage(data: unknown): void {
    const type = data && typeof data === 'object' ? (data as { type?: unknown }).type : null;
    if (type === 'off') {
      const owner = untracked(() => this.state()).owner;
      if (owner) this.patch(owner, { stopped: true });
    } else if (type === 'changed') {
      // Forget the cached answer; whoever needs it asks the server once more.
      this.forget(false);
    }
  }

  private forget(keepStopped: boolean): void {
    this.request?.unsubscribe();
    this.request = null;
    const current = untracked(() => this.state());
    this.state.set({ ...EMPTY, owner: current.owner, stopped: keepStopped && current.stopped });
  }

  private reset(owner: string): void {
    this.request?.unsubscribe();
    this.request = null;
    this.state.set({ ...EMPTY, owner });
  }

  private patch(owner: string, patch: Partial<ReplayConsentState>): void {
    const current = untracked(() => this.state());
    if (current.owner !== owner) return;
    this.state.set({ ...current, ...patch });
  }

  private post(message: ReplayTabMessage): void {
    try {
      this.channel?.postMessage(message);
    } catch {
      /* Other tabs still fail closed through the server's version check. */
    }
  }
}
