import { afterEach, describe, expect, it, vi } from 'vitest';

import { environment } from '../../environments/environment';
import { GROWTH_OPT_OUT_KEY, GROWTH_VISITOR_KEY } from './growth-signals';
import { createLandingActions } from './landing-actions';
import { OAUTH_STATE_KEY, PENDING_PLAN_KEY } from './login-intent';
import { readStoredSession, SESSION_KEY, SESSION_TTL_MS } from './stored-session';

const sdk = vi.hoisted(() => ({ init: vi.fn(), capture: vi.fn(), identify: vi.fn(), reset: vi.fn() }));
vi.mock('posthog-js', () => ({ default: sdk }));

const wasProduction = environment.production;
function setup() {
  environment.production = true;
  vi.stubGlobal('navigator', { webdriver: false });
  vi.useFakeTimers();
  const values = new Map<string, string>();
  const storage = {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
    removeItem: (key: string) => values.delete(key)
  };
  vi.stubGlobal('localStorage', storage);
  vi.stubGlobal('sessionStorage', storage);
  const assign = vi.fn();
  const page = Object.assign(new EventTarget(), {
    location: { pathname: '/', hostname: 'example.test', href: 'https://example.test/?code=sensitive#private', assign }
  });
  vi.stubGlobal('window', page);
  vi.stubGlobal('document', { title: 'Home', referrer: 'https://www.google.com/search?q=private' });
  // Growth acquisition signals: never reach the network from tests.
  const fetch = vi.fn(() => Promise.resolve({ ok: true }));
  vi.stubGlobal('fetch', fetch);
  return { values, assign, page, fetch };
}

describe('prerendered landing actions', () => {
  afterEach(() => {
    environment.production = wasProduction;
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.clearAllMocks();
  });

  it('keeps the first selection and callback state when two plans are pressed before analytics loads', async () => {
    const { values, assign } = setup();
    const actions = createLandingActions();
    actions.choosePlan('pro');
    const state = values.get(OAUTH_STATE_KEY);
    actions.choosePlan('free');
    await vi.dynamicImportSettled();
    expect(state).toBeTruthy();
    expect(values.get(PENDING_PLAN_KEY)).toBe('pro');
    expect(values.get(OAUTH_STATE_KEY)).toBe(state);
    expect(assign).toHaveBeenCalledOnce();
    expect(new URL(assign.mock.calls[0][0]).searchParams.get('state')).toBe(state);
    expect(sdk.capture.mock.calls.map(([name]) => name)).toEqual([
      '$pageview', 'checkout_intent_selected', 'auth_started'
    ]);
    const beforeSend = sdk.init.mock.calls[0][1].before_send;
    const event = beforeSend({ properties: sdk.capture.mock.calls[0][1],
      $set_once: { referrer: encodeURIComponent('https://example.test/overlays/private-source-key') } });
    expect(JSON.stringify(event)).not.toMatch(/sensitive|#private|private-source-key/);
  });

  it('drops a pending redirect on pagehide, allowing a new choice after Back', async () => {
    const { assign, page } = setup();
    const actions = createLandingActions();
    actions.choosePlan('premium');
    page.dispatchEvent(new Event('pagehide'));
    await vi.dynamicImportSettled();
    expect(assign).not.toHaveBeenCalled();
    page.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }));
    actions.login();
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(800);
    expect(assign).toHaveBeenCalledOnce();
  });

  it('takes an existing session straight to the app with its pending plan', async () => {
    const { values, assign } = setup();
    values.set(SESSION_KEY, JSON.stringify({
      token: 'test', createdAt: new Date().toISOString(), appUser: { twitch_user_id: '42' }, twitchUser: { id: '42' }
    }));
    createLandingActions().choosePlan('premium');
    await vi.dynamicImportSettled();
    expect(assign).toHaveBeenCalledExactlyOnceWith('/login');
    expect(values.get(PENDING_PLAN_KEY)).toBe('premium');
    expect(values.has(OAUTH_STATE_KEY)).toBe(false);
  });

  it('upgrades a legacy session once, preserving its original expiry', () => {
    const { values } = setup();
    const createdAt = new Date(Date.now() - 15000).toISOString();
    values.set(SESSION_KEY, JSON.stringify({ token: 'test', createdAt, appUser: {}, twitchUser: {} }));
    const upgraded = readStoredSession();
    expect(upgraded?.version).toBe(2);
    expect(upgraded?.expiresAt).toBe(new Date(Date.parse(createdAt) + SESSION_TTL_MS).toISOString());
    vi.advanceTimersByTime(SESSION_TTL_MS - 15000);
    expect(readStoredSession()).toBeNull();
    expect(values.has(SESSION_KEY)).toBe(false);
  });

  it('sends one anonymous visit and a registration start, without credentials or URLs', async () => {
    const { values, fetch } = setup();
    const actions = createLandingActions();
    createLandingActions();
    actions.login();
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(800);
    const bodies = fetch.mock.calls.map((call) => JSON.parse((call as unknown as [string, RequestInit])[1].body as string));
    const visitor = JSON.parse(values.get(GROWTH_VISITOR_KEY) ?? '{}').id;
    expect(visitor).toMatch(/^[0-9a-f]{32}$/);
    expect(bodies).toEqual([
      { event: 'visit', visitor, source: 'search' },
      { event: 'registration_started', visitor }
    ]);
    for (const call of fetch.mock.calls) {
      const [url, init] = call as unknown as [string, RequestInit];
      expect(url).toMatch(/\/growth\/acquisition$/);
      expect(init).toMatchObject({ method: 'POST', keepalive: true, credentials: 'omit', referrerPolicy: 'no-referrer' });
      expect(JSON.stringify(init)).not.toMatch(/google|private|Authorization|token/);
    }
  });

  it('sends nothing for a signed-in browser or after the local opt-out', async () => {
    const first = setup();
    first.values.set(SESSION_KEY, JSON.stringify({
      token: 'test', createdAt: new Date().toISOString(), appUser: { twitch_user_id: '42' }, twitchUser: { id: '42' }
    }));
    createLandingActions().login();
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(800);
    expect(first.fetch).not.toHaveBeenCalled();
    vi.unstubAllGlobals();

    const second = setup();
    second.values.set(GROWTH_OPT_OUT_KEY, '1');
    createLandingActions().login();
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(800);
    expect(second.fetch).not.toHaveBeenCalled();
    expect(second.values.has(GROWTH_VISITOR_KEY)).toBe(false);
  });
});
