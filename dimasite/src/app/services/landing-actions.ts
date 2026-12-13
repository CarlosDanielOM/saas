import type { PostHog } from 'posthog-js';

import { environment } from '../../environments/environment';
import type { AnalyticsProperties } from './analytics-events';
import { getTwitchAuthUrl, type PendingPaidPlan, storeOAuthState, writePendingPlan } from './login-intent';
import type { StoredSession } from './session-auth.service';
import { readStoredSession, SESSION_KEY } from './stored-session';

type AnalyticsCall = (posthog: PostHog, events: typeof import('./analytics-events'), queued: boolean) => void;

/** For a prerendered landing document only. All other pages use AnalyticsService and the router. */
export function createLandingActions() {
  const path = window.location.pathname;
  const onLanding = () => window.location.pathname === path && /^\/(?:es\/?)?$/.test(path);
  const pending: AnalyticsCall[] = [];
  let dispatch = (call: AnalyticsCall): void => {
    if (pending.length < 200) pending.push(call);
  };

  // Fetch the SDK and the shared privacy/identity helpers together, outside the startup path.
  let loading: Promise<void> | undefined;
  function loadAnalytics(): Promise<void> {
    if (!onLanding()) return Promise.resolve();
    return loading ??= Promise.all([import('posthog-js'), import('./analytics-events')])
      .then(([{ default: posthog }, events]) => {
        dispatch = () => {};
        if (!onLanding()) return;
        posthog.init(environment.POSTHOG_KEY, {
          ...events.analyticsOptions(environment, () => !onLanding()),
          disable_capture_url_hashes: true
        });
        if (events.isDevelopmentHost()) {
          posthog.opt_out_capturing();
          return;
        }

        dispatch = call => {
          // Third-party SDK failures must not break sign-in or Discord.
          try { if (onLanding()) call(posthog, events, false); } catch { /* best effort */ }
        };
        for (const call of pending) call(posthog, events, true);
      })
      .catch(error => {
        dispatch = () => {};
        console.warn('Analytics could not load', error);
      })
      .finally(() => { pending.length = 0; });
  }

  let session: StoredSession | null = null;
  function refreshSession(force = false): void {
    const previous = session;
    const current = readStoredSession();
    session = current;
    if (!force && previous?.token === current?.token) return;
    if (!current) {
      if (previous) dispatch(posthog => posthog.reset());
      return;
    }

    const id = current.appUser.twitch_user_id || current.twitchUser.id;
    if (id) dispatch((posthog, events) => posthog.identify(id, events.buildIdentifyProperties(current)));
  }

  function capture(name: string, properties: AnalyticsProperties): void {
    const viewer = session;
    const timestamp = new Date();
    const url = window.location.href.split('#')[0];
    const title = document.title;
    dispatch((posthog, events, queued) => events.sendAnalytics(posthog, queued, name, {
      $current_url: url,
      $pathname: path,
      page_category: 'landing',
      route_path: path.startsWith('/es') ? 'es' : '',
      route_title: title || undefined,
      current_path: path,
      ...events.sessionProperties(viewer),
      authenticated_access_role: viewer ? undefined : 'anonymous',
      ...properties
    }, timestamp));
  }

  refreshSession();
  capture('$pageview', { title: document.title });
  // Anonymous acquisition visit for our own growth statistics (signed-out, public landing only).
  // The landing still works if the optional chunk never loads. Start it now
  // so an immediate sign-in can share the same visitor as the initial visit.
  const acquisition = environment.production && !session
    ? import('./growth-acquisition').then(signals => {
        if (!onLanding() || readStoredSession()) return;
        signals.sendLandingVisit(environment.DIMA_API);
        return signals;
      }).catch(() => undefined)
    : Promise.resolve(undefined);
  setTimeout(loadAnalytics, 700);
  window.addEventListener('storage', event => {
    if (event.key === null || event.key === SESSION_KEY) refreshSession(true);
  });

  // Keep the entire first selection locked through navigation. If the document is
  // cached during the wait, a late SDK load must not redirect it on Back.
  let leaving: symbol | null = null;
  window.addEventListener('pagehide', () => { leaving = null; });
  window.addEventListener('pageshow', event => {
    if (event.persisted) refreshSession(true);
  });

  function beginLogin(plan?: 'free' | PendingPaidPlan): void {
    if (leaving || !onLanding()) return;
    refreshSession();
    let url: string;
    try {
      writePendingPlan(plan === 'premium' || plan === 'pro' ? plan : null);
      url = session ? '/login' : getTwitchAuthUrl(storeOAuthState());
    } catch {
      // Never send the visitor to Twitch without state that /login can verify.
      console.warn('Sign-in needs browser storage.');
      return;
    }

    const attempt = Symbol();
    leaving = attempt;
    // Only a real Twitch sign-in start counts; fire and forget (keepalive), never awaited.
    void acquisition.then(signals => {
      if (!session && leaving === attempt && onLanding()) signals?.sendRegistrationStarted(environment.DIMA_API);
    });
    if (plan) {
      const properties = { source: 'landing_pricing', target_plan: plan };
      capture('checkout_intent_selected', properties);
      capture('auth_started', properties);
    } else {
      capture('landing_cta_clicked', { source: 'landing', action: 'login' });
      capture('auth_started', { source: 'landing' });
    }

    // Same 800 ms ceiling as AnalyticsService.beforeLeaving(), including the
    // existing-session path, which navigates to a new document here.
    void Promise.race([
      loadAnalytics(),
      new Promise<void>(resolve => setTimeout(resolve, 800))
    ]).then(() => {
      if (leaving === attempt && onLanding()) window.location.assign(url);
    });
  }

  return {
    login: () => beginLogin(),
    choosePlan: (plan: 'free' | PendingPaidPlan) => beginLogin(plan),
    openDiscord(): void {
      refreshSession();
      capture('discord_opened', { source: 'landing' });
      window.open(environment.DISCORD_URL, '_blank', 'noopener,noreferrer');
    }
  };
}
