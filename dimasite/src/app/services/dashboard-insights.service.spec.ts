import '@angular/compiler';
import { HttpClient } from '@angular/common/http';
import { computed, Injector, runInInjectionContext, signal } from '@angular/core';
import { defer, firstValueFrom, Subject } from 'rxjs';
import { describe, expect, it, vi } from 'vitest';

import { DashboardInsightsService } from './dashboard-insights.service';
import { LinksService } from './links.service';
import { SessionAuthService } from './session-auth.service';

function setup() {
  const session = signal<{ token: string; createdAt: string } | null>({ token: 'a', createdAt: '1' });
  const requests: Subject<{ error: boolean; data: number }>[] = [];
  const get = vi.fn((_url: string) => defer(() => {
    const response = new Subject<{ error: boolean; data: number }>();
    requests.push(response);
    return response;
  }));
  const injector = Injector.create({
    providers: [
      { provide: HttpClient, useValue: { get } },
      { provide: LinksService, useValue: { getApiUrl: () => 'https://api.test' } },
      { provide: SessionAuthService, useValue: { getSessionSnapshot: session } }
    ]
  });
  const service = runInInjectionContext(injector, () => new DashboardInsightsService());
  return { service, session, get, requests };
}

describe('DashboardInsightsService', () => {
  it('shares overlapping card reads and always starts a fresh poll after a response', async () => {
    const { service, requests } = setup();
    const games = service.get<number>('123', 30, true);
    expect(requests).toHaveLength(0);
    const first = firstValueFrom(games);
    const second = firstValueFrom(service.get<number>('123', 30, true));
    expect(requests).toHaveLength(1);
    const response = { error: false, data: 7 };
    requests[0].next(response);
    expect(await Promise.all([first, second])).toEqual([response, response]);
    const poll = firstValueFrom(games);
    expect(requests).toHaveLength(2);
    requests[1].error(new Error('offline'));
    await expect(poll).rejects.toThrow('offline');
    games.subscribe().unsubscribe();
    expect(requests).toHaveLength(3);
  });

  it('shares activity across cards while respecting emote scope', () => {
    const { service, requests } = setup();
    const commands = service.activity('123', 7, 'streamer').subscribe();
    const emotes = service.activity('123', 7, 'streamer').subscribe();
    const all = service.activity('123', 7, 'all').subscribe();
    expect(requests).toHaveLength(2);
    commands.unsubscribe();
    emotes.unsubscribe();
    all.unsubscribe();
  });

  it('keeps queries separate and cancels only when the last subscriber leaves', () => {
    const { service, get, requests } = setup();
    const query = service.get('123', 30, true);
    const games = query.subscribe();
    const days = query.subscribe();
    games.unsubscribe();
    expect(requests[0].observed).toBe(true);
    const others = [
      service.get('456', 30, true).subscribe(),
      service.get('123', 7, true).subscribe(),
      service.get('123', 30, false).subscribe()
    ];
    expect(get.mock.calls.flat()).toEqual([
      'https://api.test/dashboard/123/insights?days=30&raids=exclude',
      'https://api.test/dashboard/456/insights?days=30&raids=exclude',
      'https://api.test/dashboard/123/insights?days=7&raids=exclude',
      'https://api.test/dashboard/123/insights?days=30&raids=include'
    ]);
    days.unsubscribe();
    expect(requests[0].observed).toBe(false);
    query.subscribe().unsubscribe();
    expect(get).toHaveBeenCalledTimes(5);
    others.forEach(subscription => subscription.unsubscribe());
  });

  it('accepts a metadata refresh but never reuses a settled API error, even inside next', () => {
    const { service, session, requests } = setup();
    const query = service.get('123', 30, true);
    const retry = vi.fn(() => query.subscribe());
    query.subscribe(retry);
    session.set({ token: 'a', createdAt: '1' });
    requests[0].next({ error: true, data: 0 });
    expect(retry).toHaveBeenCalledOnce();
    expect(requests).toHaveLength(2);
    requests[0].complete();
    query.subscribe().unsubscribe();
    expect(requests).toHaveLength(2);
    requests[1].complete();
  });

  it('ignores a previous login’s response without removing the new request or tracking session changes', () => {
    const { service, session, requests } = setup();
    const query = service.get('123', 30, true);
    const receive = vi.fn();
    const card = computed(() => query.subscribe(receive));
    const original = card();
    session.set({ token: 'b', createdAt: '2' });
    expect(card()).toBe(original);
    const current = query.subscribe(receive);
    expect(requests).toHaveLength(2);
    requests[0].next({ error: false, data: 1 });
    requests[0].complete();
    query.subscribe().unsubscribe();
    expect(requests).toHaveLength(2);
    session.set(null);
    requests[1].next({ error: false, data: 2 });
    expect(receive).not.toHaveBeenCalled();
    current.unsubscribe();
  });
});
