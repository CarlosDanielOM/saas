import '@angular/compiler';
import { HttpClient } from '@angular/common/http';
import { Injector, runInInjectionContext, signal } from '@angular/core';
import { Subject } from 'rxjs';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { DashboardApiService } from './dashboard-api.service';
import { LanguageService } from './language.service';
import { LinksService } from './links.service';
import { PrimaryRouteReads } from './primary-route-reads.service';
import { WebsocketService } from './websocket.service';

function setup() {
  vi.useFakeTimers();
  const requests: Subject<unknown>[] = [];
  const get = vi.fn((_url: string) => {
    const response = new Subject<unknown>();
    requests.push(response);
    return response;
  });
  const injector = Injector.create({
    providers: [
      { provide: HttpClient, useValue: { get } },
      { provide: LanguageService, useValue: {} },
      { provide: LinksService, useValue: { getApiUrl: () => 'https://api.test' } },
      { provide: PrimaryRouteReads, useValue: { forLogin: (init: () => unknown) => signal(init()) } },
      { provide: WebsocketService, useValue: { on: () => () => {}, disconnect: vi.fn() } }
    ]
  });
  return { service: runInInjectionContext(injector, () => new DashboardApiService()), get, requests };
}

describe('Dashboard polling after bootstrap', () => {
  afterEach(() => vi.useRealTimers());

  it('refreshes the initial status, recovers from network loss and cancels refresh on exit', () => {
    const { service, get, requests } = setup();
    service.startLiveStatusPolling('42', 1000);
    expect(get).toHaveBeenCalledWith('https://api.test/dashboard/42/live-status');
    requests[0].error(new Error('offline'));
    vi.advanceTimersByTime(1000);
    requests[1].next({ data: { isLive: true } });
    expect(service.liveStatus()?.data?.isLive).toBe(true);
    vi.advanceTimersByTime(1000);
    requests[2].next({ data: { isLive: false } });
    expect(get).toHaveBeenLastCalledWith('https://api.test/dashboard/42/bootstrap');
    service.stopLiveStatusPolling();
    expect(requests[3].observed).toBe(false);
  });

  it('cancels the initial credit read and future polls when changing channel', () => {
    const { service, get, requests } = setup();
    service.startAiCreditsPolling('42', 1000);
    expect(requests[0].observed).toBe(true);
    service.resetState();
    expect(requests[0].observed).toBe(false);
    vi.advanceTimersByTime(2000);
    expect(get).toHaveBeenCalledTimes(1);
  });
});
