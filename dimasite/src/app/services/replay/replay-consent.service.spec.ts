import '@angular/compiler';
import { HttpErrorResponse } from '@angular/common/http';
import { EnvironmentInjector, createEnvironmentInjector } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { Observable, of, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';

import { SessionAuthService } from '../session-auth.service';
import type { ReplayPreference } from './replay-contract';
import { ReplayConsentService, ReplayPreferenceApiService } from './replay-consent.service';

const OWNER = '999991';
const conflict = () => throwError(() => new HttpErrorResponse({ status: 409 }));
const broken = () => throwError(() => new HttpErrorResponse({ status: 503 }));

interface ApiStub {
  get: Mock<() => Observable<ReplayPreference>>;
  put: Mock<(pref: ReplayPreference) => Observable<ReplayPreference>>;
}

let api: ApiStub;
let owner = OWNER;

function setup(): ReplayConsentService {
  TestBed.configureTestingModule({
    providers: [
      { provide: ReplayPreferenceApiService, useValue: api },
      { provide: SessionAuthService, useValue: { getSessionSnapshot: () => (owner ? { twitchUser: { id: owner } } : null) } }
    ]
  });
  return TestBed.inject(ReplayConsentService);
}

beforeEach(() => {
  owner = OWNER;
  api = { get: vi.fn<() => Observable<ReplayPreference>>(), put: vi.fn<(pref: ReplayPreference) => Observable<ReplayPreference>>() };
});

afterEach(() => {
  TestBed.resetTestingModule();
});

describe('replay consent', () => {
  it('asks the server once per account and treats failures as off', () => {
    api.get.mockReturnValue(of({ enabled: true, version: 2 }));
    const consent = setup();
    consent.ensure(OWNER);
    consent.ensure(OWNER);
    expect(api.get).toHaveBeenCalledTimes(1);
    expect(consent.recordingPreference(OWNER)).toEqual({ enabled: true, version: 2 });
    expect(consent.allowsRecording(OWNER, 2)).toBe(true);
    expect(consent.allowsRecording(OWNER, 1)).toBe(false);
    expect(consent.allowsRecording('someone-else', 2)).toBe(false);

    api.get.mockReturnValue(broken());
    owner = '42';
    consent.ensure('42');
    expect(api.get).toHaveBeenCalledTimes(2);
    expect(consent.state().status).toBe('error');
    expect(consent.recordingPreference('42')).toBeNull();
  });

  it('never records with version 0 or while stopped', () => {
    api.get.mockReturnValue(of({ enabled: true, version: 0 }));
    const consent = setup();
    consent.ensure(OWNER);
    expect(consent.recordingPreference(OWNER)).toBeNull();
    consent.load();
    api.get.mockReturnValue(of({ enabled: true, version: 5 }));
    consent.load();
    expect(consent.recordingPreference(OWNER)).not.toBeNull();
    consent.stopLocally();
    expect(consent.recordingPreference(OWNER)).toBeNull();
    expect(consent.allowsRecording(OWNER, 5)).toBe(false);
  });

  it('does not overwrite a newer choice when turning on', async () => {
    api.get.mockReturnValue(of({ enabled: false, version: 1 }));
    const consent = setup();
    consent.ensure(OWNER);
    api.put.mockReturnValue(conflict());
    api.get.mockReturnValue(of({ enabled: false, version: 4 }));
    expect(await consent.setEnabled(true)).toBe('conflict');
    expect(api.put).toHaveBeenCalledTimes(1);
    expect(api.put).toHaveBeenCalledWith({ enabled: true, version: 1 });
    expect(consent.state().pref).toEqual({ enabled: false, version: 4 });
    expect(consent.state().saving).toBe(false);
  });

  it('stops at once when turning off and retries a conflict on the newer version', async () => {
    api.get.mockReturnValue(of({ enabled: true, version: 3 }));
    const consent = setup();
    consent.ensure(OWNER);
    api.put.mockReturnValueOnce(conflict()).mockReturnValueOnce(of({ enabled: false, version: 5 }));
    api.get.mockReturnValue(of({ enabled: true, version: 4 }));
    const pending = consent.setEnabled(false);
    // Recording is already off before the server answers.
    expect(consent.recordingPreference(OWNER)).toBeNull();
    expect(await pending).toBe('saved');
    expect(api.put.mock.calls.map(([pref]) => pref)).toEqual([{ enabled: false, version: 3 }, { enabled: false, version: 4 }]);
    expect(consent.state().pref).toEqual({ enabled: false, version: 5 });
  });

  it('stays stopped in this tab when turning off fails', async () => {
    api.get.mockReturnValue(of({ enabled: true, version: 3 }));
    const consent = setup();
    consent.ensure(OWNER);
    api.put.mockReturnValue(broken());
    expect(await consent.setEnabled(false)).toBe('failed');
    expect(consent.state().pref).toEqual({ enabled: true, version: 3 });
    expect(consent.state().stopped).toBe(true);
    expect(consent.recordingPreference(OWNER)).toBeNull();
  });

  it('forgets the account it belonged to', () => {
    api.get.mockReturnValue(of({ enabled: true, version: 3 }));
    const consent = setup();
    consent.ensure(OWNER);
    owner = '';
    consent.ensure('');
    expect(consent.state().owner).toBe('');
    expect(consent.recordingPreference(OWNER)).toBeNull();
  });

  it.skipIf(typeof BroadcastChannel !== 'function')('tells other tabs to stop and to reload after a change', async () => {
    api.get.mockReturnValue(of({ enabled: true, version: 3 }));
    const first = setup();
    const child = createEnvironmentInjector([ReplayConsentService], TestBed.inject(EnvironmentInjector));
    const other = child.get(ReplayConsentService);
    expect(other).not.toBe(first);
    first.ensure(OWNER);
    other.ensure(OWNER);
    expect(other.recordingPreference(OWNER)).not.toBeNull();

    first.stopLocally();
    await vi.waitFor(() => expect(other.state().stopped).toBe(true));
    expect(other.recordingPreference(OWNER)).toBeNull();

    first.serverChanged();
    await vi.waitFor(() => expect(other.state().status).toBe('idle'));
    expect(other.state().stopped).toBe(false);
    child.destroy();
  });
});
