import { DOCUMENT, isPlatformBrowser } from '@angular/common';
import { DestroyRef, PLATFORM_ID, inject } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { NavigationEnd, NavigationStart, ResolveFn, Router } from '@angular/router';

import { CommandListCache, commandListPath } from './command-list-cache.service';
import { LanguageService } from './language.service';
import { PrimaryRouteReads, bootstrapPath } from './primary-route-reads.service';
import { SessionAuthService } from './session-auth.service';

// Same imports as loadComponent. Warming code never instantiates a page or runs its data loaders.
export const primaryLoaders = {
  dashboard: () => import('../features/dashboard/dashboard.component').then((m) => m.DashboardComponent),
  commands: () => import('../features/commands/commands-page.component').then((m) => m.CommandsPageComponent),
  modules: () => import('../features/modules/modules-page.component').then((m) => m.ModulesPageComponent)
};
type Section = keyof typeof primaryLoaders;

declare global {
  interface Window {
    __DIMA_ROUTE_CHUNKS__?: Partial<Record<Section | 'layout', string[]>>;
  }
}

// Public routes such as /commands/dashboard and /overlays/modules also have two segments.
const PRIMARY_PATH = /^\/(?!(?:commands|overlays|pet|tip|r|mock|mocks)\/)\w+\/(dashboard|commands|modules)\/?(?:[?#]|$)/;

export function startPrimaryRouteLoading(): void {
  if (!isPlatformBrowser(inject(PLATFORM_ID))) return;
  const document = inject(DOCUMENT);
  // Observe the session at NavigationStart, before any guard can be in flight.
  inject(PrimaryRouteReads);
  const auth = inject(SessionAuthService);
  const warmed = new Set<Section>();
  const preloaded = new Set<string>();

  const connection = (navigator as Navigator & {
    connection?: { saveData?: boolean; effectiveType?: string }
  }).connection;

  function preload(section: Section, idle = false): void {
    // Production can name the static import graph up front, saving several discovery round trips.
    const manifest = window.__DIMA_ROUTE_CHUNKS__;
    // On a deep link the authenticated layout is itself a lazy route. On subsequent
    // switches it is already in the browser module map.
    for (const chunks of [manifest?.layout, manifest?.[section]]) {
      if (!Array.isArray(chunks)) continue;
      for (const chunk of chunks) {
        if (typeof chunk !== 'string' || !/^\/?chunk-[A-Z0-9]{8}\.js$/.test(chunk)) continue;
        const path = chunk.startsWith('/') ? chunk : '/' + chunk;
        if (preloaded.has(path)) continue;
        preloaded.add(path);
        const link = document.createElement('link');
        link.rel = 'modulepreload';
        if (idle) link.fetchPriority = 'low';
        link.href = window.location.origin + path;
        document.head.appendChild(link);
      }
    }
  }

  function warm(url: string): void {
    const section = PRIMARY_PATH.exec(url)?.[1] as Section | undefined;
    if (!section || warmed.has(section) || !auth.isAuthenticated() || connection?.saveData) return;
    warmed.add(section);
    preload(section);
    void primaryLoaders[section]().catch(() => warmed.delete(section));
  }

  // At the signed-in Modules hub, use idle time on 4G to fetch the two other
  // primary pages' public code (~65 KB gzip combined). No evaluation or API calls.
  let idleHandle: number | undefined;
  function cancelIdle(): void {
    if (idleHandle !== undefined) window.cancelIdleCallback(idleHandle);
    idleHandle = undefined;
  }
  inject(DestroyRef).onDestroy(cancelIdle);
  inject(Router).events.pipe(takeUntilDestroyed()).subscribe((event) => {
    if (event instanceof NavigationStart) {
      cancelIdle();
      warm(event.url);
    } else if (event instanceof NavigationEnd && PRIMARY_PATH.exec(event.urlAfterRedirects)?.[1] === 'modules'
        && window.__DIMA_ROUTE_CHUNKS__ && typeof window.requestIdleCallback === 'function') {
      idleHandle = window.requestIdleCallback(() => {
        idleHandle = undefined;
        if (document.hidden || !auth.isAuthenticated() || connection?.saveData || connection?.effectiveType !== '4g') return;
        preload('commands', true);
        preload('dashboard', true);
      });
    }
  });

  const listeners = new AbortController();
  inject(DestroyRef).onDestroy(() => listeners.abort());
  const onIntent = (event: Event) => {
    if (!(event.target instanceof Element)) return;
    const link = event.target.closest<HTMLAnchorElement>('app-authenticated-layout .auth-navbar a[href]');
    if (link?.origin === window.location.origin) warm(link.pathname);
  };
  for (const name of ['pointerover', 'focusin', 'touchstart']) {
    document.addEventListener(name, onIntent, { passive: true, signal: listeners.signal });
  }
}

// Runs only after all guards succeed. Return immediately so route loading never waits for the GET.
export const startPrimaryRead: ResolveFn<void> = (route) => {
  // Unknown names stay on the ordinary path, avoiding a speculative /users lookup.
  const channelID = inject(SessionAuthService).knownChannelID(route.paramMap.get('streamer') ?? '');
  if (!channelID) return;
  const reads = inject(PrimaryRouteReads);
  if (route.routeConfig?.path === 'dashboard') {
    reads.start(bootstrapPath(channelID));
  } else if (route.routeConfig?.path === 'commands') {
    const language = inject(LanguageService).getCurrentLanguage();
    const path = commandListPath(channelID, language, { activation: 'all', limit: 1000 });
    if (!inject(CommandListCache).get(path)) reads.start(path);
  }
};
