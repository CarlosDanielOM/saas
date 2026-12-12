// @vitest-environment jsdom
import '@angular/compiler';
import { HttpClient } from '@angular/common/http';
import { signal } from '@angular/core';
import { getTestBed, TestBed } from '@angular/core/testing';
import { BrowserTestingModule, platformBrowserTesting } from '@angular/platform-browser/testing';
import { NavigationCancel, NavigationError, NavigationStart, Router } from '@angular/router';
import { Subject } from 'rxjs';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { LinksService } from './links.service';
import { PrimaryRouteReads } from './primary-route-reads.service';
import { SessionAuthService } from './session-auth.service';

if (!getTestBed().platform) TestBed.initTestEnvironment(BrowserTestingModule, platformBrowserTesting());

function setup() {
  const events = new Subject<unknown>();
  const session = signal({ token: 'first', createdAt: '1', appUser: { twitch_user_id: '42' } });
  const requests: Subject<unknown>[] = [];
  const get = vi.fn(() => {
    const request = new Subject<unknown>();
    requests.push(request);
    return request;
  });
  const currentNavigation = signal({ id: 1 });
  TestBed.configureTestingModule({ providers: [
    { provide: Router, useValue: { events, currentNavigation } },
    { provide: HttpClient, useValue: { get } },
    { provide: LinksService, useValue: { getApiUrl: () => 'https://api.test' } },
    { provide: SessionAuthService, useValue: { session } }
  ] });
  const reads = TestBed.inject(PrimaryRouteReads);
  TestBed.tick();
  events.next(new NavigationStart(1, '/test/dashboard'));
  reads.start('/data');
  return { events, session, reads, requests, get };
}

describe('primary route reads', () => {
  afterEach(() => TestBed.resetTestingModule());

  it.each([
    new NavigationCancel(1, '/test/dashboard', 'cancelled'),
    new NavigationError(1, '/test/dashboard', new Error('failed')),
    new NavigationStart(2, '/test/modules')
  ])('cancels the unclaimed request on %s', event => {
    const { events, requests } = setup();
    expect(requests[0].observed).toBe(true);
    events.next(event);
    expect(requests[0].observed).toBe(false);
  });

  it('replays a response only once, including after a permission metadata update', () => {
    const { session, reads, requests, get } = setup();
    session.update(user => ({ ...user }));
    TestBed.tick();
    requests[0].next('ready');
    requests[0].complete();
    const next = vi.fn();
    reads.get('/data').subscribe(next);
    expect(next).toHaveBeenCalledWith('ready');
    expect(get).toHaveBeenCalledOnce();
    reads.get('/data').subscribe().unsubscribe();
    expect(get).toHaveBeenCalledTimes(2);
  });

  it('rejects late data before the logout effect runs and cancels other reads', () => {
    const { session, reads, requests } = setup();
    const next = vi.fn();
    reads.get('/data').subscribe(next);
    reads.get('/other').subscribe(next);
    session.update(user => ({ ...user, token: 'second' }));
    requests[0].next('private');
    TestBed.tick();
    expect(next).not.toHaveBeenCalled();
    expect(requests[1].observed).toBe(false);
  });
});
