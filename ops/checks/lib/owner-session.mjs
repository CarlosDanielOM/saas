// The owner's real session, for looking at a preview or a candidate as a logged-in streamer or operator.
//
// It replaces the old "Continue with mock login" button, whose token was public. The session is fetched
// from inside the API container (`dima-server`): /auth/mock-login answers only to a caller on that machine
// that presents MOCK_LOGIN_TOKEN, and the token never leaves the container. Needs Docker access on this host.
//
//   import { ownerStorage, ownerStorageState } from '/root/saas/ops/checks/lib/owner-session.mjs';
//   const context = await browser.newContext({ storageState: await ownerStorageState('http://127.0.0.1:4201') });
//   // with browser-kit, and the real API let through instead of mocked:
//   const view = await open(browser, { path: '/dashboard', storage: await ownerStorage('site'), apiHosts: [], allowHosts: ['api.domdimabot.com'] });
//
// Rules: this is the owner's live account on the live API. Look, do not write: mock or block anything that
// saves, sends or charges. Never print the session, log it or put it in a file inside the repository;
// `scripts/owner-session.mjs` writes it only under tmp/ with mode 600. A session lasts under four hours.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';

const CONTAINER = 'dima-server';
const KEYS = { site: 'dimasite.session.v1', admin: 'dima-admin.session.v1' };
// Runs inside the container: the token stays there, and the refresh token is never returned.
const FETCH_SESSION = `
const token = process.env.MOCK_LOGIN_TOKEN;
if (!token) { console.log(JSON.stringify({ failed: 'MOCK_LOGIN_TOKEN is not set in the API container' })); process.exit(0); }
fetch('http://127.0.0.1:' + (process.env.PORT || 3000) + '/auth/mock-login', {
  method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ token }), signal: AbortSignal.timeout(20000)
}).then(async (response) => {
  const body = await response.json().catch(() => ({}));
  const data = body.data || {};
  console.log(JSON.stringify(response.status === 200 && data.access_token && data.twitch_user && data.app
    ? { token: data.access_token, twitchUser: data.twitch_user, appUser: data.app }
    : { failed: 'mock login answered ' + response.status + (body.message ? ': ' + body.message : '') }));
}).catch((error) => { console.log(JSON.stringify({ failed: 'mock login request failed: ' + error.message })); });
`;

const loopback = (origin) => {
  const url = new URL(origin);
  assert.ok(['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname),
    `the owner's session is only for a page served from this machine, not ${url.hostname}`);
  return url.origin;
};

/** `{ token, twitchUser, appUser }` of the owner, straight from the live API. Throws with the reason when it cannot. */
export function ownerSession() {
  return new Promise((resolve, reject) => {
    execFile('docker', ['exec', CONTAINER, 'node', '-e', FETCH_SESSION], { timeout: 30_000, maxBuffer: 1 << 20 }, (error, stdout) => {
      if (error) return reject(new Error(`could not reach ${CONTAINER}: ${error.code ?? error.message}`));
      let result;
      try { result = JSON.parse(stdout.trim().split('\n').pop()); } catch { return reject(new Error('unreadable answer from the API container')); }
      if (result.failed) return reject(new Error(result.failed));
      resolve(result);
    });
  });
}

/** localStorage entries that log the owner in on `site` (dimasite) or `admin`; the shape both sites store. */
export async function ownerStorage(site = 'site') {
  assert.ok(KEYS[site], `site must be one of ${Object.keys(KEYS).join(', ')}`);
  const { token, twitchUser, appUser } = await ownerSession();
  const now = Date.now();
  return {
    [KEYS[site]]: {
      version: 2, token, createdAt: new Date(now).toISOString(), expiresAt: new Date(now + 230 * 60 * 1000).toISOString(),
      twitchUser, appUser, permissions: {},
    },
  };
}

/** A Playwright `storageState` that logs the owner in on a page served from this machine at `origin`. */
export async function ownerStorageState(origin, site = 'site') {
  const storage = await ownerStorage(site);
  return {
    cookies: [],
    origins: [{ origin: loopback(origin), localStorage: Object.entries(storage).map(([name, value]) => ({ name, value: JSON.stringify(value) })) }],
  };
}
