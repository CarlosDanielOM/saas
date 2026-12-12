import { HttpClient } from '@angular/common/http';
import { DestroyRef, Injectable, computed, effect, inject, linkedSignal, untracked } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { NavigationCancel, NavigationError, NavigationStart, Router } from '@angular/router';
import {
  EMPTY, Observable, ReplaySubject, Subject, Subscription,
  catchError, filter, finalize, takeUntil, takeWhile, throwError
} from 'rxjs';

import { LinksService } from './links.service';
import { SessionAuthService } from './session-auth.service';

export const bootstrapPath = (channelID: string) => `/dashboard/${channelID}/bootstrap`;

interface PendingRead {
  id: number;
  path: string;
  result: ReplaySubject<unknown>;
  request: Subscription;
}

/** One raw HTTP response for the activating page. Only the consuming API service updates
 * loading, error and cache state. Replay an early error too, without an automatic retry. */
@Injectable({ providedIn: 'root' })
export class PrimaryRouteReads {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);
  private readonly auth = inject(SessionAuthService);
  private readonly router = inject(Router);
  // SessionAuthService can replace the stored object on permission changes. Isolate logins
  // without treating those routine metadata updates as a sign-out.
  private readonly login = computed(() => {
    const session = this.auth.session();
    return session && { token: session.token, since: session.createdAt, user: session.appUser.twitch_user_id };
  }, { equal: (a, b) => a?.token === b?.token && a?.since === b?.since && a?.user === b?.user });
  private readonly loginChanged = new Subject<void>();
  private navigationLogin: ReturnType<typeof this.login> = null;
  private pending?: PendingRead;

  constructor() {
    this.router.events.pipe(takeUntilDestroyed()).subscribe((event) => {
      if (event instanceof NavigationStart) {
        this.discard();
        this.navigationLogin = untracked(this.login);
      } else if ((event instanceof NavigationCancel || event instanceof NavigationError) && event.id === this.pending?.id) {
        this.discard();
      }
    });
    effect(() => {
      if (this.login() !== this.navigationLogin) {
        this.navigationLogin = null;
        this.discard();
      }
      this.loginChanged.next();
    });
    inject(DestroyRef).onDestroy(() => this.discard());
  }

  /** Clear per-login state even when sign-out cancels the GET before next/error can run. */
  forLogin<T>(initial: () => T) {
    return linkedSignal({ source: this.login, computation: initial });
  }

  start(path: string): void {
    const id = this.router.currentNavigation()?.id;
    if (!id || !this.navigationLogin || this.login() !== this.navigationLogin) return;
    this.discard();
    const result = new ReplaySubject<unknown>(1);
    const request = this.http.get(this.links.getApiUrl() + path).subscribe(result);
    this.pending = { id, path, result, request };
  }

  get<T>(path: string, skipCache = false): Observable<T> {
    const login = untracked(this.login);
    const sameLogin = () => untracked(this.login) === login;
    // The effect aborts in-flight reads. Check at delivery too, in case the response or error
    // arrives between the session change and the next effect run.
    return this.claim<T>(path, skipCache).pipe(
      takeUntil(this.loginChanged.pipe(filter(() => !sameLogin()))),
      takeWhile(sameLogin),
      catchError((error: unknown) => sameLogin() ? throwError(() => error) : EMPTY)
    );
  }

  private claim<T>(path: string, skipCache: boolean): Observable<T> {
    const pending = this.pending;
    if (pending) {
      const navigation = untracked(this.router.currentNavigation) ?? untracked(this.router.lastSuccessfulNavigation);
      if (!skipCache && pending.path === path && navigation?.id === pending.id && untracked(this.login) === this.navigationLogin) {
        this.pending = undefined;
        return (pending.result as Observable<T>).pipe(finalize(() => pending.request.unsubscribe()));
      }
      // The first read wins. A language change or explicit refresh supersedes the earlier GET.
      this.discard();
    }
    return this.http.get<T>(this.links.getApiUrl() + path);
  }

  private discard(): void {
    this.pending?.request.unsubscribe();
    this.pending = undefined;
  }
}
