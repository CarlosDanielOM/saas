import { HttpClient } from '@angular/common/http';
import { inject } from '@angular/core';
import { CanActivateFn, CanMatchFn, Router, UrlSegment } from '@angular/router';
import { catchError, map, of } from 'rxjs';

import { LinksService } from '../services/links.service';
import { SessionAuthService } from '../services/session-auth.service';
import { errorPageForRequest } from './error-route';

interface ApiEnvelope<T> {
  error: boolean;
  data?: T;
}

const KNOWN_STREAMER_CHILDREN = new Set([
  'dashboard',
  'usage',
  'credits',
  'commands',
  'modules',
  'settings',
  'admin-hub',
  'profile',
  // Embedded 403 inside the app shell (permissionGuard / channelOwnerGuard redirect here).
  '403'
]);
const MODULE_CHILDREN = new Map<string, ReadonlySet<string> | null>([
  ['app', null],
  ['roulette', null],
  ['widgets', new Set(['dbd', 'duel'])],
  ['chat-sound', null],
  ['overlays', null],
  ['clips', null],
  ['chat-events', null],
  ['triggers', null],
  ['dimafx', null],
  ['ai-personality', null],
  ['pet', null],
  ['memories', null],
  ['referrals', null],
  ['redemptions', null],
  ['tts', null],
  ['follow-defense', null],
  ['moderation', null],
  ['stream-summaries', null],
  ['clip-recommendations', null],
  ['library', null],
  ['analytics', new Set(['follows', 'timeline'])]
]);

function hasKnownStreamerPathShape(segments: UrlSegment[]): boolean {
  if (segments.length === 1) {
    return true;
  }

  const section = segments[1]?.path;
  if (!section || !KNOWN_STREAMER_CHILDREN.has(section)) {
    return false;
  }

  if (section !== 'modules') {
    return segments.length === 2;
  }

  if (segments.length === 2) {
    return true;
  }

  const moduleSection = segments[2]?.path;
  if (!moduleSection) {
    return false;
  }

  const nestedChildren = MODULE_CHILDREN.get(moduleSection);
  if (nestedChildren === undefined) {
    return false;
  }

  if (nestedChildren === null) {
    return segments.length === 3;
  }

  if (segments.length === 3) {
    return true;
  }

  const nestedSection = segments[3]?.path;
  return Boolean(nestedSection && nestedChildren.has(nestedSection) && segments.length === 4);
}

export const streamerRouteShapeGuard: CanMatchFn = (_route, segments) => {
  if (segments.length === 0) {
    return false;
  }

  return hasKnownStreamerPathShape(segments);
};

export const validStreamerGuard: CanActivateFn = (route, state) => {
  const http = inject(HttpClient);
  const router = inject(Router);
  const linksService = inject(LinksService);
  const sessionAuth = inject(SessionAuthService);
  const streamer = route.paramMap.get('streamer')?.trim().toLowerCase() ?? '';

  if (!streamer) {
    return router.createUrlTree(['/404']);
  }

  // A Twitch channel ID, e.g. the DimaFX extension's config page linking /<channel ID>/modules/dimafx.
  if (/^\d+$/.test(streamer)) {
    // A channel the signed-in user owns or manages opens under its login name, so every link on the page reads normally.
    const login = sessionAuth.toRouteStreamer(streamer);
    if (login && login !== streamer && !/^\d+$/.test(login)) {
      return router.parseUrl(state.url.replace(/^\/[^/?#]+/, `/${encodeURIComponent(login)}`));
    }
    // Signed out: sign-in comes first (authenticatedGuard remembers this page), so a streamer who has no DomDimaBot
    // account yet signs up and lands here instead of on a 404. Access is still checked by dashboardAccessGuard.
    if (!sessionAuth.hasValidSession()) {
      return true;
    }
    return http
      // GET /users/:channelID answers { error, streamer }, not the usual { data } envelope.
      .get<ApiEnvelope<unknown> & { streamer?: unknown }>(`${linksService.getApiUrl()}/users/${encodeURIComponent(streamer)}`)
      .pipe(
        map((response) =>
          !response.error && (response.streamer || response.data)
            ? true
            : router.createUrlTree(['/404'])
        ),
        catchError((error: unknown) => of(errorPageForRequest(router, error, state.url) ?? router.createUrlTree(['/404'])))
      );
  }

  return sessionAuth.resolveChannelID(streamer).pipe(
    map((channelID) => (channelID ? true : router.createUrlTree(['/404']))),
    catchError((error: unknown) => of(errorPageForRequest(router, error, state.url) ?? router.createUrlTree(['/404'])))
  );
};
