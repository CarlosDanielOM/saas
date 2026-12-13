import { environment } from '../../environments/environment';
import { getTwitchAuthUrl, type PendingPaidPlan, storeOAuthState, writePendingPlan } from './login-intent';
import { readStoredSession } from './stored-session';

/** Longest a sign-in waits for the optional growth chunk before it leaves the page anyway. */
const GROWTH_WAIT_MS = 800;

/** For a prerendered landing document only. All other pages use SessionAuthService and the router. */
export function createLandingActions() {
  const path = window.location.pathname;
  const onLanding = () => window.location.pathname === path && /^\/(?:es\/?)?$/.test(path);

  // Anonymous acquisition visit for our own growth statistics (signed-out, public landing only).
  // The landing still works if the optional chunk never loads. Start it now
  // so an immediate sign-in can share the same visitor as the initial visit.
  const acquisition = environment.production && !readStoredSession()
    ? import('./growth-acquisition').then(signals => {
        if (!onLanding() || readStoredSession()) return undefined;
        signals.sendLandingVisit(environment.DIMA_API);
        return signals;
      }).catch(() => undefined)
    : Promise.resolve(undefined);

  // Keep the entire first selection locked through navigation. If the document is
  // cached during the wait, a late growth chunk must not redirect it on Back.
  let leaving: symbol | null = null;
  window.addEventListener('pagehide', () => { leaving = null; });

  function beginLogin(plan?: 'free' | PendingPaidPlan): void {
    if (leaving || !onLanding()) return;
    const session = readStoredSession();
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
    // A canceled navigation may never fire pagehide. Allow an intentional retry.
    setTimeout(() => { if (leaving === attempt) leaving = null; }, 2500);
    // Only a real Twitch sign-in start counts. It goes out (keepalive) before the page
    // leaves; if the growth chunk is not ready within GROWTH_WAIT_MS, sign-in goes on without it.
    const registered = session ? Promise.resolve() : acquisition.then(signals => {
      if (leaving === attempt && onLanding()) signals?.sendRegistrationStarted(environment.DIMA_API);
    });
    void Promise.race([
      registered,
      new Promise<void>(resolve => setTimeout(resolve, GROWTH_WAIT_MS))
    ]).then(() => {
      if (leaving === attempt && onLanding()) window.location.assign(url);
    });
  }

  return {
    login: () => beginLogin(),
    choosePlan: (plan: 'free' | PendingPaidPlan) => beginLogin(plan),
    openDiscord(): void {
      window.open(environment.DISCORD_URL, '_blank', 'noopener,noreferrer');
    }
  };
}
