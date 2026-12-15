import { environment } from '../../../environments/environment';
import { GROWTH_OPT_OUT_KEY, automatedOrEmbedded, browserPrivacyOptOut, developmentContext } from '../growth-acquisition';
import { SESSION_KEY } from '../stored-session';

/**
 * Whether this browser may record at all: the production build on an HTTPS site that is not a
 * development host, not automated (webdriver), not inside another page, without Do Not Track or
 * Global Privacy Control and without this browser's growth opt-out. Re-checked before every
 * session and every request.
 */
export function replayEnvironmentAllowed(): boolean {
  if (!environment.production || typeof window === 'undefined') return false;
  try {
    if (window.location.protocol !== 'https:') return false;
    if (developmentContext() || automatedOrEmbedded() || browserPrivacyOptOut()) return false;
    return localStorage.getItem(GROWTH_OPT_OUT_KEY) !== '1';
  } catch {
    return false;
  }
}

/** Do Not Track or Global Privacy Control is on: the API refuses to turn replay on. */
export function replayPrivacySignalOn(): boolean {
  if (typeof window === 'undefined') return false;
  return browserPrivacyOptOut();
}

/**
 * The Twitch user id in the stored session right now, read without side effects. Another tab can
 * replace the account before this tab's session signal updates, so frames are checked against
 * storage too before they leave.
 */
export function storedSessionOwner(): string {
  try {
    const raw = localStorage.getItem(SESSION_KEY);
    if (!raw) return '';
    const parsed = JSON.parse(raw) as { token?: unknown; twitchUser?: { id?: unknown } } | null;
    const id = parsed?.twitchUser?.id;
    return parsed?.token && typeof id === 'string' ? id.trim() : '';
  } catch {
    return '';
  }
}

export { GROWTH_OPT_OUT_KEY, SESSION_KEY };
