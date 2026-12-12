import { environment } from '../../environments/environment';

export type PendingPaidPlan = 'premium' | 'pro';

export const PENDING_PLAN_KEY = 'billing.pendingPlan';
export const PENDING_PLAN_AT_KEY = 'billing.pendingPlanAt';
export const OAUTH_STATE_KEY = 'dimasite.oauth.state';

/** The /login callback reads these same keys after the Twitch round trip. */
export function writePendingPlan(plan: PendingPaidPlan | null): void {
  if (plan) {
    sessionStorage.setItem(PENDING_PLAN_KEY, plan);
    sessionStorage.setItem(PENDING_PLAN_AT_KEY, String(Date.now()));
  } else {
    sessionStorage.removeItem(PENDING_PLAN_KEY);
    sessionStorage.removeItem(PENDING_PLAN_AT_KEY);
  }
}

export function storeOAuthState(state = `${Date.now().toString(36)}-${crypto.randomUUID()}`): string {
  localStorage.setItem(OAUTH_STATE_KEY, state);
  return state;
}

export function getTwitchAuthUrl(state?: string): string {
  const baseUrl = window.location.hostname === 'localhost' ? 'http://localhost:4200' : 'https://domdimabot.com';
  const redirectUri = encodeURIComponent(`${baseUrl}/login`);
  // `channel:bot` lets the bot join the streamer's chat (EventSub chat + replies with the
  // app token) without the long full-access approval. The bot only joins when they add it.
  const scope = encodeURIComponent('user:read:email channel:bot');
  const requestState = encodeURIComponent(state || 'domdimabot-login');

  return `https://id.twitch.tv/oauth2/authorize?response_type=code&force_verify=false&client_id=${environment.CLIENT_ID}&redirect_uri=${redirectUri}&scope=${scope}&state=${requestState}`;
}
