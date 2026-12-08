import { isPlatformBrowser } from '@angular/common';
import { HttpClient, HttpErrorResponse } from '@angular/common/http';
import { Injectable, PLATFORM_ID, computed, inject, signal } from '@angular/core';
import { catchError, forkJoin, map, Observable, of, switchMap, tap, throwError } from 'rxjs';

import { environment } from '../../environments/environment';
import { AnalyticsFlushService } from './analytics-flush.service';
import { CheckoutIntentService } from './checkout-intent.service';
import { LinksService } from './links.service';
import { LanguageService, type SupportedLanguage } from './language.service';
import {
  resolveActiveChannelPlanTier,
  type ActiveChannelPlanTier
} from './active-channel-plan';

interface ApiEnvelope<T> {
  error: boolean;
  message?: string;
  status?: number;
  code?: string;
  type?: string;
  data?: T;
}

export class AuthLoginError extends Error {
  constructor(
    message: string,
    public readonly code?: string,
    public readonly errorType?: string,
    public readonly status?: number
  ) {
    super(message);
    this.name = 'AuthLoginError';
  }
}

interface TwitchUserProfile {
  id: string;
  login: string;
  display_name: string;
  profile_image_url?: string;
  email?: string;
}

interface AppLoginData {
  name: string;
  email: string;
  language?: SupportedLanguage | null;
  plan_tier: 'free' | 'premium' | 'pro';
  plan_tier_until?: string | null;
  actived: boolean;
  chat_enabled: boolean;
  twitch_user_id: string;
  has_permissions: boolean;
  up_to_date_permissions: boolean;
  administrating: Array<{ channelID: string; channelName: string }>;
}

interface AuthSessionResponse {
  twitch: TwitchUserProfile;
  app: AppLoginData;
}

interface ExchangeCodeData {
  access_token: string;
  refresh_token: string;
  twitch_user: TwitchUserProfile;
  state: string | null;
}

interface MockLoginData {
  access_token: string;
  refresh_token: string;
  twitch_user: TwitchUserProfile;
  app: AppLoginData;
}

interface StoredSessionRecord {
  version?: number;
  token?: string;
  createdAt?: string;
  expiresAt?: string;
  twitchUser?: TwitchUserProfile;
  appUser?: AppLoginData;
  permissions?: Record<string, boolean>;
}

export interface StoredSession {
  version: 2;
  token: string;
  createdAt: string;
  expiresAt: string;
  twitchUser: TwitchUserProfile;
  appUser: AppLoginData;
  permissions: Record<string, boolean>;
}

@Injectable({
  providedIn: 'root'
})
export class SessionAuthService {
  private readonly http = inject(HttpClient);
  private readonly checkoutIntent = inject(CheckoutIntentService);
  private readonly linksService = inject(LinksService);
  private readonly languageService = inject(LanguageService);
  private readonly analyticsFlush = inject(AnalyticsFlushService);
  private leaving = false;
  private readonly platformId = inject(PLATFORM_ID);
  private readonly isBrowser = isPlatformBrowser(this.platformId);
  private readonly storageKey = 'dimasite.session.v1';
  private readonly lastViewedStreamerKey = 'dimasite.last-viewed-streamer.v1';
  private readonly oauthStateKey = 'dimasite.oauth.state';
  private readonly sessionTtlMs = 230 * 60 * 1000;
  private readonly storageSyncHandler = (event: StorageEvent): void => {
    if (
      event.key !== null &&
      event.key !== this.storageKey &&
      event.key !== this.lastViewedStreamerKey
    ) {
      return;
    }

    // A channel preference is not an authentication update. Recreating the session
    // here used to restart every request effect in other open channel tabs.
    if (event.key === null || event.key === this.storageKey) {
      this.session.set(this.readSession());
    }
    if (event.key === null || event.key === this.lastViewedStreamerKey) {
      this.lastViewedStreamer.set(this.readLastViewedStreamer());
    }
  };

  readonly session = signal<StoredSession | null>(this.readSession());
  readonly lastViewedStreamer = signal<string | null>(this.readLastViewedStreamer());
  private readonly resolvedChannelPlanTiers = signal<Record<string, ActiveChannelPlanTier>>({});
  readonly token = computed(() => this.session()?.token ?? null);
  readonly isAuthenticated = computed(() => Boolean(this.session()?.token));

  getPlanTierForStreamer(streamer: string | null | undefined): ActiveChannelPlanTier {
    const current = this.session();
    if (!current) {
      return 'free';
    }

    return resolveActiveChannelPlanTier(
      {
        ownerChannelID: current.appUser.twitch_user_id,
        ownerLogin: current.twitchUser.login,
        ownerPlanTier: current.appUser.plan_tier,
        administrating: current.appUser.administrating
      },
      streamer,
      this.resolvedChannelPlanTiers()
    );
  }

  setPlanTierForStreamer(
    streamer: string | null | undefined,
    channelID: string | null | undefined,
    planTier: string | null | undefined
  ): void {
    const normalizedTier: ActiveChannelPlanTier =
      planTier === 'premium' || planTier === 'pro' ? planTier : 'free';
    const keys = [streamer, channelID]
      .map((value) => (value ?? '').trim().toLowerCase())
      .filter(Boolean);

    if (keys.length === 0) {
      return;
    }

    this.resolvedChannelPlanTiers.update((current) => {
      const next = { ...current };
      for (const key of keys) {
        next[key] = normalizedTier;
      }
      return next;
    });
  }

  constructor() {
    if (this.isBrowser) {
      window.addEventListener('storage', this.storageSyncHandler);
    }
  }

  isMockLoginEnabled(): boolean {
    return !environment.production && Boolean(environment.MOCK_LOGIN_TOKEN);
  }

  startTwitchLogin(): void {
    if (this.isMockLoginEnabled()) {
      this.runMockLoginFlow();
      return;
    }

    if (this.leaving) {
      return;
    }
    const state = this.createOAuthState();
    localStorage.setItem(this.oauthStateKey, state);
    this.leaveFor(this.linksService.getTwitchAuthUrl(state));
  }

  /**
   * Start Twitch login with a custom state (used for admin redirect flow)
   */
  startTwitchLoginWithState(state: string): void {
    if (this.isMockLoginEnabled()) {
      this.runMockLoginFlow(state);
      return;
    }
    if (this.leaving) {
      return;
    }

    localStorage.setItem(this.oauthStateKey, state);
    this.leaveFor(this.linksService.getTwitchAuthUrl(state));
  }

  /**
   * Lets analytics send sign-in events still queued from a cold page load (up to
   * 0.8 s), then leaves. Clicks during that wait are ignored: a second click would
   * store a new OAuth state while the first redirect still carries the old one.
   */
  private leaveFor(url: string): void {
    this.leaving = true;
    void this.analyticsFlush.beforeLeaving().then(() => {
      this.leaving = false;
      window.location.href = url;
    });
  }

  mockLogin(token = environment.MOCK_LOGIN_TOKEN): Observable<MockLoginData> {
    if (environment.production) {
      return throwError(() => new Error('Mock login is disabled in production'));
    }

    if (!token) {
      return throwError(() => new Error('Mock login token is not configured'));
    }

    return this.http
      .post<ApiEnvelope<MockLoginData>>(`${this.linksService.getApiUrl()}/auth/mock-login`, {
        token
      })
      .pipe(
        map((response) => {
          if (response.error || !response.data?.access_token || !response.data.twitch_user || !response.data.app) {
            throw new AuthLoginError(
              response.message || 'Mock login failed',
              response.code,
              response.type,
              response.status
            );
          }

          this.completeSession(
            response.data.access_token,
            response.data.twitch_user,
            response.data.app
          );

          return response.data;
        })
      );
  }

  consumeOAuthState(): string | null {
    const value = localStorage.getItem(this.oauthStateKey);
    localStorage.removeItem(this.oauthStateKey);
    return value;
  }

  exchangeCode(code: string, state: string | null): Observable<ApiEnvelope<ExchangeCodeData>> {
    return this.http.post<ApiEnvelope<ExchangeCodeData>>(`${this.linksService.getApiUrl()}/auth/exchange-code`, {
      code,
      state,
      redirectUri: `${window.location.origin}/login`
    });
  }

  /**
   * The API learns who is logging in from Twitch, through `accessToken` (the token Twitch just
   * issued), not from this request's body. The session is not stored yet at this point, so the
   * token is attached here and the interceptor leaves it alone.
   */
  loginWithTwitchUser(twitchUser: TwitchUserProfile, accessToken: string): Observable<ApiEnvelope<AppLoginData>> {
    const referralCode = this.checkoutIntent.getPendingReferralCode();
    const normalizedLogin = (twitchUser.login || '').trim().toLowerCase();

    return this.http.post<ApiEnvelope<AppLoginData>>(`${this.linksService.getApiUrl()}/auth/login`, {
      id: twitchUser.id,
      name: normalizedLogin,
      login: normalizedLogin,
      email: twitchUser.email,
      language: this.languageService.getCurrentLanguage(),
      referralCode: referralCode || undefined
    }, {
      headers: { Authorization: `Bearer ${accessToken}` }
    }).pipe(
      map((response) => {
        if (response.error || !response.data) {
          throw new AuthLoginError(
            response.message || this.languageService.translate('common.sliceAccessibility.loginFailed'),
            response.code,
            response.type,
            response.status
          );
        }
        return response;
      })
    );
  }

  fetchSessionFromServer(): Observable<ApiEnvelope<AuthSessionResponse>> {
    return this.http.get<ApiEnvelope<AuthSessionResponse>>(`${this.linksService.getApiUrl()}/auth/session`);
  }

  validateSession(): Observable<boolean> {
    const current = this.getSessionSnapshot();
    if (!current) {
      return of(false);
    }

    return this.fetchSessionFromServer().pipe(
      tap((response) => {
        if (response.error || !response.data) {
          return;
        }

        this.persistSession({
          ...current,
          appUser: response.data.app,
          twitchUser: response.data.twitch
        });
        this.syncLanguageFromSession(response.data.app.language);
      }),
      map((response) => !response.error && Boolean(response.data))
    );
  }

  checkPermission(channelID: string, permission: string): Observable<boolean> {
    const key = `${channelID}:${permission}`;
    return this.http
      .get<ApiEnvelope<{ allowed: boolean }>>(
        `${this.linksService.getApiUrl()}/auth/access/${channelID}?permission=${encodeURIComponent(permission)}`
      )
      .pipe(
        tap((response) => {
          const allowed = Boolean(response.data?.allowed) && !response.error;
          this.cachePermissionDecision(key, allowed);
        }),
        map((response) => Boolean(response.data?.allowed) && !response.error),
        catchError((error: unknown) => {
          if (error instanceof HttpErrorResponse && error.status === 403) {
            this.cachePermissionDecision(key, false);
            return of(false);
          }

          return throwError(() => error);
        })
      );
  }

  /**
   * Resolves several permissions for one channel in a single request
   * (`?permissions=a,b,c`) and caches every decision.
   */
  checkPermissions(channelID: string, permissions: string[]): Observable<Record<string, boolean>> {
    return this.http
      .get<ApiEnvelope<{ allowed: boolean; permissions?: Record<string, boolean> }>>(
        `${this.linksService.getApiUrl()}/auth/access/${channelID}?permissions=${encodeURIComponent(permissions.join(','))}`
      )
      .pipe(
        switchMap((response) => {
          const granted = response.data?.permissions;
          if (response.error || !granted) {
            // Older API without batch support: fall back to one check per permission.
            return forkJoin(permissions.map((permission) => this.checkPermission(channelID, permission))).pipe(
              map((results) => Object.fromEntries(permissions.map((permission, i) => [permission, results[i]])))
            );
          }
          const decisions = Object.fromEntries(
            permissions.map((permission) => [permission, granted[permission] === true])
          );
          this.cachePermissionDecisions(channelID, decisions);
          return of(decisions);
        })
      );
  }

  resolveChannelID(streamerParam: string): Observable<string | null> {
    const normalizedParam = streamerParam.trim().toLowerCase();
    if (!normalizedParam) {
      return of(null);
    }

    if (/^\d+$/.test(normalizedParam)) {
      return of(normalizedParam);
    }

    const current = this.getSessionSnapshot();
    if (current) {
      const ownLogin = (current.twitchUser.login || '').trim().toLowerCase();
      if (ownLogin && ownLogin === normalizedParam) {
        return of(current.appUser.twitch_user_id);
      }

      for (const adminChannel of current.appUser.administrating) {
        const byName = (adminChannel.channelName || '').trim().toLowerCase();
        const byId = (adminChannel.channelID || '').trim().toLowerCase();
        if (byName === normalizedParam || byId === normalizedParam) {
          return of(adminChannel.channelID);
        }
      }
    }

    return this.http
      .get<ApiEnvelope<{ id: string; username: string }>>(
        `${this.linksService.getApiUrl()}/users?username=${encodeURIComponent(normalizedParam)}`
      )
      .pipe(
        map((response) => response.data?.id ?? null),
        catchError(() => of(null))
      );
  }

  toRouteStreamer(channelID: string, fallbackName?: string): string {
    const current = this.getSessionSnapshot();
    if (!current) {
      return fallbackName?.trim().toLowerCase() || channelID;
    }

    if (current.appUser.twitch_user_id === channelID) {
      return (current.twitchUser.login || '').trim().toLowerCase() || channelID;
    }

    const adminChannel = current.appUser.administrating.find((entry) => entry.channelID === channelID);
    if (adminChannel) {
      return (adminChannel.channelName || '').trim().toLowerCase() || channelID;
    }

    return fallbackName?.trim().toLowerCase() || channelID;
  }

  completeSession(token: string, twitchUser: TwitchUserProfile, appUser: AppLoginData): void {
    this.persistSession({
      version: 2,
      token,
      createdAt: new Date().toISOString(),
      expiresAt: new Date(Date.now() + this.sessionTtlMs).toISOString(),
      twitchUser,
      appUser,
      permissions: {}
    });
    this.syncLanguageFromSession(appUser.language);
  }

  /** Updates the signed-in owner's own flags after an action changed them (e.g. bot joined chat). */
  patchAppUser(patch: Partial<Pick<AppLoginData, 'chat_enabled'>>): void {
    const current = this.getSessionSnapshot();
    if (!current) {
      return;
    }
    this.persistSession({ ...current, appUser: { ...current.appUser, ...patch } });
  }

  clearSession(): void {
    this.session.set(null);
    this.lastViewedStreamer.set(null);
    this.resolvedChannelPlanTiers.set({});
    localStorage.removeItem(this.storageKey);
    localStorage.removeItem(this.lastViewedStreamerKey);
  }

  setLastViewedStreamer(streamer: string): void {
    const normalizedStreamer = streamer.trim().toLowerCase();
    if (!normalizedStreamer || !this.getSessionSnapshot()) {
      return;
    }

    if (this.lastViewedStreamer() === normalizedStreamer) {
      return;
    }

    this.lastViewedStreamer.set(normalizedStreamer);
    localStorage.setItem(this.lastViewedStreamerKey, normalizedStreamer);
  }

  getLastViewedStreamerSnapshot(): string | null {
    return this.lastViewedStreamer();
  }

  hasValidSession(): boolean {
    return Boolean(this.getSessionSnapshot()?.token);
  }

  getSessionSnapshot(): StoredSession | null {
    const current = this.session();
    if (!current) {
      return null;
    }

    if (this.isSessionExpired(current)) {
      this.clearSession();
      return null;
    }

    return current;
  }

  getPrimaryChannelID(): string | null {
    const current = this.getSessionSnapshot();
    if (!current) {
      return null;
    }

    return current.appUser.twitch_user_id || current.twitchUser.id || null;
  }

  private runMockLoginFlow(state?: string): void {
    this.mockLogin().subscribe({
      next: (data) => {
        if (state?.startsWith('admin-')) {
          const returnTo = state.replace(/^admin-/, '') || 'https://admin.domdimabot.com';
          const sessionData = {
            token: data.access_token,
            twitchUser: data.twitch_user,
            appUser: data.app
          };
          const adminUrl = new URL('/login', returnTo);
          adminUrl.searchParams.set('token', btoa(JSON.stringify(sessionData)));
          window.location.href = adminUrl.toString();
          return;
        }

        window.location.assign('/login');
      },
      error: (error: unknown) => {
        console.error('[dev] mock login failed', error);
        window.location.assign('/login?debug=mock_login_failed');
      }
    });
  }

  private createOAuthState(): string {
    return `${Date.now().toString(36)}-${crypto.randomUUID()}`;
  }

  private readSession(): StoredSession | null {
    if (!this.isBrowser) {
      return null;
    }

    const raw = localStorage.getItem(this.storageKey);
    if (!raw) {
      return null;
    }

    try {
      const parsed = JSON.parse(raw) as StoredSessionRecord;
      const normalized = this.normalizeStoredSession(parsed);

      if (!normalized) {
        localStorage.removeItem(this.storageKey);
        return null;
      }

      if (parsed.version !== normalized.version || parsed.expiresAt !== normalized.expiresAt) {
        localStorage.setItem(this.storageKey, JSON.stringify(normalized));
      }

      return normalized;
    } catch {
      localStorage.removeItem(this.storageKey);
      return null;
    }
  }

  private persistSession(session: StoredSession): void {
    this.session.set(session);
    localStorage.setItem(this.storageKey, JSON.stringify(session));
  }

  private cachePermissionDecisions(channelID: string, decisions: Record<string, boolean>): void {
    const existing = this.session();
    if (!existing) {
      return;
    }

    const entries = Object.entries(decisions).map(([permission, allowed]) => [`${channelID}:${permission}`, allowed]);
    this.persistSession({
      ...existing,
      permissions: {
        ...existing.permissions,
        ...Object.fromEntries(entries)
      }
    });
  }

  private cachePermissionDecision(key: string, allowed: boolean): void {
    const existing = this.session();
    if (!existing) {
      return;
    }

    this.persistSession({
      ...existing,
      permissions: {
        ...existing.permissions,
        [key]: allowed
      }
    });
  }

  private readLastViewedStreamer(): string | null {
    if (!this.isBrowser) {
      return null;
    }

    const value = localStorage.getItem(this.lastViewedStreamerKey)?.trim().toLowerCase();
    return value || null;
  }

  private syncLanguageFromSession(language: SupportedLanguage | null | undefined): void {
    if (language === 'en' || language === 'es') {
      this.languageService.setLanguage(language);
    }
  }

  private normalizeStoredSession(session: StoredSessionRecord): StoredSession | null {
    if (!session.token || !session.createdAt || !session.twitchUser || !session.appUser) {
      return null;
    }

    const createdAtMs = Date.parse(session.createdAt);
    if (!Number.isFinite(createdAtMs)) {
      return null;
    }

    const expiresAtMs = session.expiresAt ? Date.parse(session.expiresAt) : createdAtMs + this.sessionTtlMs;
    if (!Number.isFinite(expiresAtMs) || expiresAtMs <= Date.now()) {
      return null;
    }

    return {
      version: 2,
      token: session.token,
      createdAt: session.createdAt,
      expiresAt: new Date(expiresAtMs).toISOString(),
      twitchUser: session.twitchUser,
      appUser: session.appUser,
      permissions: session.permissions ?? {}
    };
  }

  private isSessionExpired(session: Pick<StoredSession, 'expiresAt'>): boolean {
    return Date.parse(session.expiresAt) <= Date.now();
  }
}
