import { isPlatformBrowser } from '@angular/common';
import { DestroyRef, Injectable, Injector, PLATFORM_ID, afterNextRender, effect, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { Title } from '@angular/platform-browser';
import { ActivatedRouteSnapshot, NavigationCancel, NavigationEnd, NavigationError, NavigationStart, Router } from '@angular/router';
import type { PostHog } from 'posthog-js';
import { filter, take } from 'rxjs';

import { environment } from '../../environments/environment';
import {
  type AnalyticsPrimitive, type AnalyticsProperties, analyticsOptions, buildIdentifyProperties,
  isDevelopmentHost, sendAnalytics, sessionProperties, untrackedPath
} from './analytics-events';
import { AnalyticsFlushService } from './analytics-flush.service';
import { SessionAuthService, StoredSession } from './session-auth.service';

@Injectable({
  providedIn: 'root'
})
export class AnalyticsService {
  private readonly destroyRef = inject(DestroyRef);
  private readonly platformId = inject(PLATFORM_ID);
  private readonly router = inject(Router);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly title = inject(Title);
  private readonly injector = inject(Injector);
  private readonly flush = inject(AnalyticsFlushService);

  private readonly initialized = signal(false);
  private trackingStarted = false;
  private lastTrackedUrl: string | null = null;
  private hasIdentifiedUser = false;
  private privateNavigation = false;
  private recordingPaused = false;
  // PostHog (~240 KB of script) loads once the first page has rendered instead of in
  // the startup bundle. Calls made before then wait here, in order; `queued` tells a
  // call it is being replayed after the load.
  private posthog: PostHog | null = null;
  private loadStarted = false;
  private loadFailed = false;
  private readonly pendingCalls: Array<(posthog: PostHog, queued: boolean) => void> = [];
  private readonly loadWaiters: Array<() => void> = [];
  // True while queued calls replay: they were captured on a public page (capture()
  // refuses private pages), so before_send must not judge them by the current route.
  private replaying = false;

  constructor() {
    effect(() => {
      if (!this.initialized() || !this.isBrowser() || this.isPrivateOverlay()) {
        return;
      }

      const session = this.sessionAuth.session();
      if (!session) {
        if (this.hasIdentifiedUser) {
          this.withPosthog(posthog => posthog.reset());
          this.hasIdentifiedUser = false;
        }
        return;
      }

      const distinctId = session.appUser.twitch_user_id || session.twitchUser.id;
      if (!distinctId) {
        return;
      }

      const properties = buildIdentifyProperties(session);
      this.withPosthog(posthog => posthog.identify(distinctId, properties));
      this.hasIdentifiedUser = true;
    });
  }

  initialize(): void {
    if (!this.isBrowser() || this.initialized() || this.isPrivateOverlay()) {
      return;
    }

    this.initialized.set(true);
    this.flush.register(() => this.readyForLeaving());
    this.startRouteTracking();
    queueMicrotask(() => {
      this.capturePageView(this.router.url || window.location.pathname);
    });
    this.scheduleLoad();
  }

  /**
   * Starts loading PostHog right after the first page has rendered (prerendered
   * landing: after hydration), so it never competes with the scripts the page needs.
   */
  private scheduleLoad(): void {
    const load = () => void this.loadPosthog();
    this.router.events
      .pipe(filter(event => event instanceof NavigationEnd || event instanceof NavigationError), take(1))
      .subscribe(() => afterNextRender(load, { injector: this.injector }));
    // A navigation that never settles must not keep analytics off for good.
    setTimeout(load, 10000);
  }

  /**
   * Awaited before leaving the site (Twitch sign-in, Polar checkout): if events are
   * still queued because PostHog has not loaded yet, load it now and wait up to 0.8 s
   * so they are sent (replayed events use sendBeacon, which survives the redirect).
   */
  private readyForLeaving(): Promise<void> {
    if (this.posthog || this.loadFailed || this.pendingCalls.length === 0) {
      return Promise.resolve();
    }
    void this.loadPosthog();
    return new Promise(resolve => {
      const timer = setTimeout(resolve, 800);
      this.loadWaiters.push(() => { clearTimeout(timer); resolve(); });
    });
  }

  beforeLeaving(): Promise<void> {
    return this.readyForLeaving();
  }

  private async loadPosthog(): Promise<void> {
    if (this.loadStarted) {
      return;
    }
    this.loadStarted = true;

    let posthog: PostHog;
    try {
      posthog = (await import('posthog-js')).default;
    } catch (error) {
      this.loadFailed = true;
      this.pendingCalls.length = 0;
      for (const done of this.loadWaiters.splice(0)) done();
      console.warn('Analytics could not load', error);
      return;
    }

    posthog.init(environment.POSTHOG_KEY, analyticsOptions(environment, () => this.isPrivateOverlay() && !this.replaying));

    // Only development hosts opt out. Opting out is stored by PostHog, so it must never
    // depend on the route that happens to be open when the SDK finishes loading;
    // private routes are dropped per event in before_send instead.
    if (isDevelopmentHost()) {
      posthog.opt_out_capturing();
    }

    this.posthog = posthog;
    this.replaying = true;
    try {
      for (const call of this.pendingCalls.splice(0)) {
        call(posthog, true);
      }
    } finally {
      this.replaying = false;
    }
    for (const done of this.loadWaiters.splice(0)) done();
  }

  /** Runs `call` now if PostHog is loaded, otherwise right after it loads. */
  private withPosthog(call: (posthog: PostHog, queued: boolean) => void): void {
    if (this.posthog) {
      call(this.posthog, false);
    } else if (!this.loadFailed && this.pendingCalls.length < 200) {
      this.pendingCalls.push(call);
    }
  }

  capture(eventName: string, properties: AnalyticsProperties = {}): void {
    if (!this.canTrack()) {
      return;
    }

    // The page is fixed now: a replayed event would otherwise get the page PostHog
    // sees when it finally loads.
    const payload = {
      $current_url: window.location.href,
      $pathname: window.location.pathname,
      ...this.buildSharedProperties(),
      ...properties
    };
    const timestamp = new Date();
    this.withPosthog((posthog, queued) => sendAnalytics(posthog, queued, eventName, payload, timestamp));
  }

  private startRouteTracking(): void {
    if (this.trackingStarted) {
      return;
    }

    this.trackingStarted = true;
    this.router.events
      .pipe(
        filter(event => event instanceof NavigationStart || event instanceof NavigationEnd || event instanceof NavigationCancel || event instanceof NavigationError),
        takeUntilDestroyed(this.destroyRef)
      )
      .subscribe(event => {
        // Recording pause/resume runs in order with the other queued calls, so the
        // decision uses the recording state at the time PostHog applies it.
        if (event instanceof NavigationStart) {
          this.privateNavigation = untrackedPath(event.url);
          if (this.privateNavigation) {
            this.withPosthog(posthog => {
              if (!this.recordingPaused && posthog.config.disable_session_recording !== true) {
                this.recordingPaused = true; posthog.stopSessionRecording();
              }
            });
          }
          return;
        }
        this.privateNavigation = event instanceof NavigationEnd ? untrackedPath(event.urlAfterRedirects) : untrackedPath(window.location.pathname);
        if (!this.privateNavigation) {
          this.withPosthog(posthog => {
            if (this.recordingPaused) { this.recordingPaused = false; posthog.startSessionRecording(); }
          });
        }
        if (event instanceof NavigationEnd) this.capturePageView(event.urlAfterRedirects);
      });
  }

  private capturePageView(url: string): void {
    const normalizedUrl = this.normalizeUrl(url);

    if (!this.canTrack() || this.lastTrackedUrl === normalizedUrl) {
      return;
    }

    this.lastTrackedUrl = normalizedUrl;
    // Page fields PostHog would otherwise read when the call runs, which for a
    // replayed pageview can be a later page.
    const payload = {
      ...this.buildSharedProperties(normalizedUrl),
      $current_url: window.location.href,
      $pathname: window.location.pathname,
      title: document.title,
    };
    const timestamp = new Date();
    this.withPosthog((posthog, queued) => sendAnalytics(posthog, queued, '$pageview', payload, timestamp));
  }

  private buildSharedProperties(url = this.router.url): AnalyticsProperties {
    const session = this.sessionAuth.getSessionSnapshot();
    const snapshot = this.getDeepestSnapshot(this.router.routerState.snapshot.root);
    const streamer = this.findParam(this.router.routerState.snapshot.root, 'streamer');
    const refCode = this.findParam(this.router.routerState.snapshot.root, 'refCode');
    const authenticatedAccessRole = this.resolveAuthenticatedAccessRole(session, streamer, url);

    return {
      page_category: this.resolvePageCategory(url),
      route_path: snapshot.routeConfig?.path ?? '',
      route_title: this.title.getTitle() || undefined,
      current_path: url,
      streamer: streamer || undefined,
      referral_code: refCode || undefined,
      ...sessionProperties(session),
      authenticated_access_role: authenticatedAccessRole,
    };
  }

  private resolveAuthenticatedAccessRole(
    session: StoredSession | null,
    streamer: string | null,
    url: string
  ): AnalyticsPrimitive {
    if (!session) {
      return 'anonymous';
    }

    const normalizedStreamer = streamer?.trim().toLowerCase();
    const ownerLogin = session.twitchUser.login?.trim().toLowerCase();
    const ownerChannelID = session.appUser.twitch_user_id?.trim().toLowerCase();

    if (!normalizedStreamer) {
      return this.resolvePageCategory(url) === 'authenticated' ? 'authenticated' : undefined;
    }

    if (normalizedStreamer === ownerLogin || normalizedStreamer === ownerChannelID) {
      return 'owner';
    }

    return 'admin';
  }

  private getDeepestSnapshot(snapshot: ActivatedRouteSnapshot): ActivatedRouteSnapshot {
    let current = snapshot;
    while (current.firstChild) {
      current = current.firstChild;
    }

    return current;
  }

  private findParam(snapshot: ActivatedRouteSnapshot, key: string): string | null {
    let current: ActivatedRouteSnapshot | null = snapshot;
    while (current) {
      const value = current.paramMap.get(key);
      if (value) {
        return value;
      }
      current = current.firstChild;
    }

    return null;
  }

  private resolvePageCategory(url: string): string {
    if (!url || url === '/' || url === '/es' || url === '/es/') {
      return 'landing';
    }

    if (url.startsWith('/login')) {
      return 'login';
    }

    if (url.startsWith('/commands/')) {
      return 'public_commands';
    }

    if (url.startsWith('/tip/')) {
      return 'tip';
    }

    if (url.startsWith('/r/')) {
      return 'referral';
    }

    const errorPages: Record<string, string> = {
      '/401': 'unauthorized',
      '/500': 'server_error',
      '/503': 'unavailable'
    };
    const errorPage = errorPages[url.split('?')[0]];
    if (errorPage) {
      return errorPage;
    }

    if (url.startsWith('/403')) {
      return 'forbidden';
    }

    if (url.startsWith('/404')) {
      return 'not_found';
    }

    const segments = url.split('?')[0].split('/').filter(Boolean);
    return segments[1] || 'authenticated';
  }

  private normalizeUrl(url: string): string {
    return url.split('#')[0]?.split('?')[0] || '/';
  }

  private canTrack(): boolean {
    return this.initialized() && this.isBrowser() && !this.shouldDisableCapture();
  }

  private shouldDisableCapture(): boolean {
    if (!this.isBrowser()) {
      return true;
    }

    return this.isPrivateOverlay() || isDevelopmentHost();
  }

  private isPrivateOverlay(): boolean {
    return this.isBrowser() && (this.privateNavigation || untrackedPath(window.location.pathname));
  }

  private isBrowser(): boolean {
    return isPlatformBrowser(this.platformId);
  }
}
