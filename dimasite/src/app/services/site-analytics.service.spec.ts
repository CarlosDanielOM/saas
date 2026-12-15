import '@angular/compiler';
import { Injector, PLATFORM_ID, runInInjectionContext } from '@angular/core';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { connectSiteAnalytics, type SiteAnalyticsStatus } from '../shared/utils/site-analytics-stream';
import { compareLiveChannels } from './live-channel-order';
import { SiteAnalyticsService, type LiveChannelBoardEntry } from './site-analytics.service';

function channel(channel: string, viewers: number, botPlatforms: LiveChannelBoardEntry['botPlatforms']): LiveChannelBoardEntry {
  return { channelID: channel, channel, viewers, profileImageUrl: '', botPlatforms, planTier: 'free' };
}

describe('landing live channel order', () => {
  it('features active bot channels before inactive channels, then sorts each group by viewers', () => {
    const channels = [
      channel('inactive-large', 500, []),
      channel('active-small', 10, ['twitch']),
      channel('inactive-medium', 300, []),
      channel('active-large', 100, ['kick']),
      channel('inactive-small', 20, [])
    ];

    expect(channels.sort(compareLiveChannels).map((entry) => entry.channel)).toEqual([
      'active-large',
      'active-small',
      'inactive-large',
      'inactive-medium',
      'inactive-small'
    ]);
  });
});

/** One fetch() call the test answers by hand. Aborting it rejects, as a real fetch does. */
interface Request {
  signal: AbortSignal;
  answer(body: unknown, ok?: boolean): void;
  /** Answers headers now and the body when the returned function is called. */
  answerSlowBody(body: unknown): () => void;
  fail(): void;
}

function fakeFetch() {
  const requests: Request[] = [];
  const fetch = vi.fn((_url: string, init?: RequestInit) =>
    new Promise((resolve, reject) => {
      const signal = init?.signal as AbortSignal;
      signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
      requests.push({
        signal,
        answer: (body, ok = true) => resolve({ ok, status: ok ? 200 : 503, json: () => Promise.resolve(body) }),
        answerSlowBody: (body) => {
          let finish = () => {};
          resolve({ ok: true, status: 200, json: () => new Promise((done) => (finish = () => done(body))) });
          return () => finish();
        },
        fail: () => reject(new TypeError('Failed to fetch'))
      });
    })
  );
  return { fetch, requests };
}

const payload = (liveUsers: number) => ({ data: { liveUsers, liveChannels: [] } });

describe('site analytics polling', () => {
  let visibility: DocumentVisibilityState = 'visible';
  let fetchMock: ReturnType<typeof fakeFetch>;
  const statuses = () => listener.status.mock.calls.map(([status]) => status as SiteAnalyticsStatus);
  const listener = { snapshot: vi.fn(), status: vi.fn() };
  const setVisibility = (state: DocumentVisibilityState) => {
    visibility = state;
    document.dispatchEvent(new Event('visibilitychange'));
  };

  beforeEach(() => {
    vi.useFakeTimers();
    visibility = 'visible';
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility });
    fetchMock = fakeFetch();
    vi.stubGlobal('fetch', fetchMock.fetch);
    listener.snapshot.mockReset();
    listener.status.mockReset();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    delete (document as unknown as Record<string, unknown>)['visibilityState'];
    vi.useRealTimers();
  });

  it('loads at once, then 10 s after each answer, one request at a time, reporting only changes', async () => {
    const stop = connectSiteAnalytics(listener);
    try {
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      expect(fetchMock.fetch.mock.calls[0][0]).toBe('https://api.domdimabot.com/config/site/analytics');
      // A slow answer is never overlapped by the next request, even when the page reports
      // being shown again meanwhile.
      await vi.advanceTimersByTimeAsync(3000);
      setVisibility('visible');
      window.dispatchEvent(new Event('pageshow'));
      await vi.advanceTimersByTimeAsync(4000);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      expect(fetchMock.requests[0].signal.aborted).toBe(false);
      const board = (fetchedAt: string) => ({
        data: { liveUsers: 2, liveChannels: [{ ...channel('active', 42, ['twitch']), fetchedAt }] }
      });
      fetchMock.requests[0].answer(board('2026-12-15T00:00:00Z'));
      await vi.advanceTimersByTimeAsync(0);
      expect(listener.snapshot).toHaveBeenCalledOnce();
      expect(listener.snapshot.mock.calls[0][0].stats.liveUsers).toBe(2);
      expect(statuses()).toEqual(['reconnecting', 'connected']);

      // The next request waits 10 s from the answer, not from the start of the request.
      await vi.advanceTimersByTimeAsync(9999);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      await vi.advanceTimersByTimeAsync(1);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(2);

      // A newer timestamp with identical board data must not trigger a render.
      fetchMock.requests[1].answer(board('2026-12-15T00:00:15Z'));
      await vi.advanceTimersByTimeAsync(10_000);
      expect(listener.snapshot).toHaveBeenCalledOnce();
      expect(statuses()).toEqual(['reconnecting', 'connected']);

      fetchMock.requests[2].answer(payload(3));
      await vi.advanceTimersByTimeAsync(0);
      expect(listener.snapshot).toHaveBeenCalledTimes(2);
      expect(listener.snapshot.mock.calls[1][0].stats.liveUsers).toBe(3);
    } finally {
      stop();
    }
  });

  it('cuts a request off after 8 s, reports failures, then recovers on the next answer', async () => {
    const stop = connectSiteAnalytics(listener);
    try {
      await vi.advanceTimersByTimeAsync(0);
      // 1: no answer at all.
      await vi.advanceTimersByTimeAsync(7999);
      expect(fetchMock.requests[0].signal.aborted).toBe(false);
      await vi.advanceTimersByTimeAsync(1);
      expect(fetchMock.requests[0].signal.aborted).toBe(true);
      expect(statuses()).toEqual(['reconnecting']);

      // 2: network error, 3: HTTP 503, 4: an answer without data.
      await vi.advanceTimersByTimeAsync(10_000);
      fetchMock.requests[1].fail();
      await vi.advanceTimersByTimeAsync(10_000);
      fetchMock.requests[2].answer({ error: true }, false);
      await vi.advanceTimersByTimeAsync(10_000);
      expect(statuses()).toEqual(['reconnecting']);
      fetchMock.requests[3].answer({ error: true });
      await vi.advanceTimersByTimeAsync(0);
      expect(statuses()).toEqual(['reconnecting', 'disconnected']);
      expect(listener.snapshot).not.toHaveBeenCalled();

      // Polling goes on at the same pace and the board comes back.
      await vi.advanceTimersByTimeAsync(9999);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(4);
      await vi.advanceTimersByTimeAsync(1);
      fetchMock.requests[4].answer(payload(1));
      await vi.advanceTimersByTimeAsync(0);
      expect(statuses()).toEqual(['reconnecting', 'disconnected', 'connected']);
      expect(listener.snapshot).toHaveBeenCalledOnce();
    } finally {
      stop();
    }
  });

  it('waits while the tab is hidden, drops the request in flight and resumes promptly', async () => {
    visibility = 'hidden';
    const stop = connectSiteAnalytics(listener);
    try {
      await vi.advanceTimersByTimeAsync(60_000);
      expect(fetchMock.fetch).not.toHaveBeenCalled();
      setVisibility('visible');
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      fetchMock.requests[0].answer(payload(1));
      await vi.advanceTimersByTimeAsync(4000);

      setVisibility('hidden');
      await vi.advanceTimersByTimeAsync(60_000);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      // Back after more than 10 s: load at once.
      setVisibility('visible');
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(2);

      // Hidden mid-request: the request is dropped and is not a failure.
      setVisibility('hidden');
      expect(fetchMock.requests[1].signal.aborted).toBe(true);
      await vi.advanceTimersByTimeAsync(0);
      expect(statuses()).toEqual(['reconnecting', 'connected']);
      setVisibility('visible');
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(3);
      fetchMock.requests[2].answer(payload(1));
      await vi.advanceTimersByTimeAsync(2000);

      // Hidden briefly: the next load keeps its original time.
      setVisibility('hidden');
      setVisibility('visible');
      await vi.advanceTimersByTimeAsync(7999);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(3);
      await vi.advanceTimersByTimeAsync(1);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(4);
    } finally {
      stop();
    }
  });

  it('pauses for the back/forward cache and resumes on pageshow', async () => {
    const stop = connectSiteAnalytics(listener);
    try {
      await vi.advanceTimersByTimeAsync(0);
      window.dispatchEvent(new Event('pagehide'));
      expect(fetchMock.requests[0].signal.aborted).toBe(true);
      await vi.advanceTimersByTimeAsync(60_000);
      expect(fetchMock.fetch).toHaveBeenCalledOnce();
      expect(statuses()).toEqual(['reconnecting']);
      window.dispatchEvent(new Event('pageshow'));
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock.fetch).toHaveBeenCalledTimes(2);
    } finally {
      stop();
    }
  });

  it('drops late answers after stop() and never loads again', async () => {
    const stop = connectSiteAnalytics(listener);
    await vi.advanceTimersByTimeAsync(0);
    const finishBody = fetchMock.requests[0].answerSlowBody(payload(5));
    await vi.advanceTimersByTimeAsync(0);
    stop();
    finishBody();
    await vi.advanceTimersByTimeAsync(0);
    expect(listener.snapshot).not.toHaveBeenCalled();
    expect(statuses()).toEqual(['reconnecting']);
    setVisibility('hidden');
    setVisibility('visible');
    window.dispatchEvent(new Event('pageshow'));
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock.fetch).toHaveBeenCalledOnce();
  });

  it('does nothing without a document (server)', async () => {
    vi.stubGlobal('document', undefined);
    const stop = connectSiteAnalytics(listener);
    await vi.advanceTimersByTimeAsync(60_000);
    stop();
    expect(fetchMock.fetch).not.toHaveBeenCalled();
  });

  it('SiteAnalyticsService fetches nothing during prerender', async () => {
    const injector = Injector.create({ providers: [{ provide: PLATFORM_ID, useValue: 'server' }] });
    const service = runInInjectionContext(injector, () => new SiteAnalyticsService());
    service.start()();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock.fetch).not.toHaveBeenCalled();
    expect(service.connectionStatus()).toBe('disconnected');
  });

  it('SiteAnalyticsService shares one poller and stops it when the last consumer releases it', async () => {
    const injector = Injector.create({ providers: [{ provide: PLATFORM_ID, useValue: 'browser' }] });
    const service = runInInjectionContext(injector, () => new SiteAnalyticsService());
    const releaseLanding = service.start();
    const releaseOther = service.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchMock.fetch).toHaveBeenCalledOnce();
    fetchMock.requests[0].answer(payload(4));
    await vi.advanceTimersByTimeAsync(0);
    expect(service.siteStats().liveUsers).toBe(4);
    expect(service.connectionStatus()).toBe('connected');

    releaseLanding();
    releaseLanding();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(fetchMock.fetch).toHaveBeenCalledTimes(2);
    releaseOther();
    expect(fetchMock.requests[1].signal.aborted).toBe(true);
    expect(service.connectionStatus()).toBe('disconnected');
    // The last data stays for the next visit.
    expect(service.siteStats().liveUsers).toBe(4);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock.fetch).toHaveBeenCalledTimes(2);
  });
});
