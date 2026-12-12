import type { StoredSession } from './session-auth.service';

export const SESSION_KEY = 'dimasite.session.v1';
export const SESSION_TTL_MS = 230 * 60 * 1000;

/** Both entry points accept and upgrade the same legacy sessions without extending their lifetime. */
export function readStoredSession(): StoredSession | null {
  let raw: string | null;
  try {
    raw = localStorage.getItem(SESSION_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;

  let parsed: Partial<StoredSession>;
  let session: StoredSession | null;
  try {
    parsed = JSON.parse(raw);
    session = normalizeStoredSession(parsed);
  } catch {
    parsed = {};
    session = null;
  }

  try {
    if (!session) {
      localStorage.removeItem(SESSION_KEY);
    } else if (parsed.version !== session.version || parsed.expiresAt !== session.expiresAt) {
      localStorage.setItem(SESSION_KEY, JSON.stringify(session));
    }
  } catch { /* Read-only storage can still hold a valid session. */ }
  return session;
}

function normalizeStoredSession(session: Partial<StoredSession>): StoredSession | null {
  if (!session.token || !session.createdAt || !session.twitchUser || !session.appUser) {
    return null;
  }

  const createdAtMs = Date.parse(session.createdAt);
  if (!Number.isFinite(createdAtMs)) {
    return null;
  }

  const expiresAtMs = session.expiresAt ? Date.parse(session.expiresAt) : createdAtMs + SESSION_TTL_MS;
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
