import { isPlatformBrowser } from '@angular/common';
import { DestroyRef, Injectable, PLATFORM_ID, computed, effect, inject, signal, untracked } from '@angular/core';
import { NavigationCancel, NavigationEnd, NavigationError, NavigationSkipped, NavigationStart, Router } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { SessionAuthService } from '../session-auth.service';
import { replayPageFor, type ReplayBatch, type ReplayPage } from './replay-contract';
import type { ReplayCapture, ReplayStopReason } from './replay-capture';
import { ReplayConsentService, ReplayPreferenceApiService } from './replay-consent.service';
import { GROWTH_OPT_OUT_KEY, SESSION_KEY, replayEnvironmentAllowed, storedSessionOwner } from './replay-environment';
import { ReplayErrorSignal } from './replay-error-signal';

type CaptureModule = typeof import('./replay-capture');

/**
 * Runs the opt-in replay recorder on the signed-in creator's own safe dashboard pages.
 *
 * Dormant unless everything allows it: this browser (see replayEnvironmentAllowed), an own,
 * allowlisted page, and a saved replay preference that is on. While dormant it holds no DOM
 * listeners, and the recorder code itself is not even downloaded.
 *
 * Fails closed: an account change (here or in another tab), sign-out, a stop here or in another
 * tab, the growth opt-out, or any failed request stops recording at once and drops what was not
 * sent. Leaving the safe pages ends the session and sends what it holds.
 */
@Injectable({ providedIn: 'root' })
export class ReplayRecorderService {
  private readonly router = inject(Router);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly consent = inject(ReplayConsentService);
  private readonly api = inject(ReplayPreferenceApiService);
  private readonly errors = inject(ReplayErrorSignal);
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));

  private readonly active = signal(false);
  /** Id of the navigation in progress; a newer one supersedes it. */
  private navigation: number | null = null;
  private capture: ReplayCapture | null = null;
  private captureOwner = '';
  private captureVersion = 0;
  private creating = '';
  private generation = 0;
  private stopListening: (() => void) | null = null;
  private module: Promise<CaptureModule> | null = null;
  /** Owners whose recording failed in this page load: no new attempt until a reload. */
  private readonly failedOwners = new Set<string>();

  /** True while this tab is recording: the navbar shows the indicator. */
  readonly recording = this.active.asReadonly();
  /** The creator's own login, for the indicator's settings link. */
  readonly ownLogin = computed(() => (this.sessionAuth.session()?.twitchUser.login ?? '').trim().toLowerCase());

  private readonly onStorage = (event: StorageEvent): void => {
    // Another tab signed in, out or as someone else, or opted out: stop before this tab catches up.
    if ((event.key === null || event.key === SESSION_KEY) && this.capture && storedSessionOwner() !== this.captureOwner) {
      this.dispose();
    }
    if ((event.key === null || event.key === GROWTH_OPT_OUT_KEY) && !replayEnvironmentAllowed()) this.dispose();
  };

  constructor() {
    if (!this.isBrowser) return;
    const events = this.router.events.subscribe((event) => {
      if (event instanceof NavigationStart) {
        // The next page may render before the URL settles: record nothing until it does.
        this.navigation = event.id;
        this.capture?.pause();
      } else if (
        event instanceof NavigationEnd ||
        event instanceof NavigationCancel ||
        event instanceof NavigationError ||
        event instanceof NavigationSkipped
      ) {
        // A superseded navigation ends too, while the newer one is still running.
        if (this.navigation !== null && event.id !== this.navigation) return;
        this.navigation = null;
        this.sync();
      }
    });
    window.addEventListener('storage', this.onStorage);
    inject(DestroyRef).onDestroy(() => {
      events.unsubscribe();
      window.removeEventListener('storage', this.onStorage);
      this.dispose();
    });
    // Account and consent changes (sign-out, another tab, Profile) go through sync() too.
    effect(() => {
      this.sessionAuth.session();
      this.consent.state();
      untracked(() => this.sync());
    });
  }

  /** Stops recording now, then turns replay off (which deletes the recordings). */
  async stopAndTurnOff(): Promise<boolean> {
    this.dispose();
    const result = await this.consent.setEnabled(false);
    return result === 'saved';
  }

  private pageForUrl(url: string): ReplayPage | null {
    const session = this.sessionAuth.getSessionSnapshot();
    if (!session) return null;
    try {
      const tree = this.router.parseUrl(url);
      const segments = tree.root.children['primary']?.segments.map((segment) => segment.path) ?? [];
      return replayPageFor(segments, {
        login: session.twitchUser.login ?? '',
        id: session.appUser.twitch_user_id || session.twitchUser.id || ''
      });
    } catch {
      return null;
    }
  }

  private sync(): void {
    const owner = this.consent.currentOwner();
    if (!owner || storedSessionOwner() !== owner || this.failedOwners.has(owner) || !replayEnvironmentAllowed()) {
      this.dispose();
      return;
    }
    if (this.capture && owner !== this.captureOwner) this.dispose();
    if (this.navigation !== null) {
      // Mid-navigation: stay paused in the same session. NavigationEnd decides whether it goes on
      // (another safe page) or ends (anywhere else). Consent and account changes still drop it.
      if (this.capture && !this.consent.allowsRecording(owner, this.captureVersion)) this.dispose();
      else this.capture?.pause();
      return;
    }
    const page = this.pageForUrl(this.router.url);
    // Ask the server only when an own safe page is showing (Profile loads it by itself).
    if (page) this.consent.ensure(owner);
    const pref = this.consent.recordingPreference(owner);
    if (!pref) {
      // Off, unknown, stopped or changed elsewhere: drop everything, even a queue still sending.
      this.dispose();
      return;
    }
    if (this.capture && this.captureVersion !== pref.version) this.dispose();
    if (!page) {
      this.capture?.leave();
      this.active.set(false);
      return;
    }
    if (!this.capture) {
      this.create(owner, pref.version);
      return;
    }
    this.capture.show(page);
    this.active.set(true);
  }

  private dispose(): void {
    this.generation++;
    this.creating = '';
    this.capture?.dispose();
    this.capture = null;
    this.captureOwner = '';
    this.captureVersion = 0;
    this.stopListening?.();
    this.stopListening = null;
    this.active.set(false);
  }

  private create(owner: string, version: number): void {
    const key = `${owner}:${version}`;
    if (this.creating === key) return;
    this.creating = key;
    const generation = ++this.generation;
    this.module ??= import('./replay-capture');
    this.module.then(
      (module) => {
        if (generation !== this.generation || this.capture) return;
        this.creating = '';
        if (!this.allowed(owner, version)) {
          this.sync();
          return;
        }
        this.capture = new module.ReplayCapture({
          win: window,
          version,
          send: (batch) => this.send(batch),
          allowed: () => this.allowed(owner, version),
          onStop: (reason) => this.onCaptureStop(owner, reason),
          newSessionId: () => module.browserReplaySessionId(window)
        });
        this.captureOwner = owner;
        this.captureVersion = version;
        this.stopListening = this.errors.listen(() => this.capture?.noteError());
        this.sync();
      },
      () => {
        // The recorder could not load: stay off for this page load.
        if (generation === this.generation) this.creating = '';
        this.failedOwners.add(owner);
      }
    );
  }

  private allowed(owner: string, version: number): boolean {
    return (
      replayEnvironmentAllowed() &&
      storedSessionOwner() === owner &&
      this.consent.currentOwner() === owner &&
      this.consent.allowsRecording(owner, version)
    );
  }

  private async send(batch: ReplayBatch): Promise<boolean> {
    try {
      return await firstValueFrom(this.api.record(batch));
    } catch {
      return false;
    }
  }

  private onCaptureStop(owner: string, reason: ReplayStopReason): void {
    if (reason !== 'blocked') this.failedOwners.add(owner);
    this.dispose();
    this.sync();
  }
}
