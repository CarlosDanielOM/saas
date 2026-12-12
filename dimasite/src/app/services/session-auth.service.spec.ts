import '@angular/compiler';
import { HttpClient } from '@angular/common/http';
import { Injector, PLATFORM_ID, runInInjectionContext } from '@angular/core';
import { firstValueFrom, of } from 'rxjs';
import { describe, expect, it, vi } from 'vitest';

import { AnalyticsFlushService } from './analytics-flush.service';
import { CheckoutIntentService } from './checkout-intent.service';
import { LanguageService } from './language.service';
import { LinksService } from './links.service';
import { SessionAuthService, type StoredSession } from './session-auth.service';

describe('permission checks during navigation', () => {
  it('revalidates every time, only publishing changed answers to session consumers', async () => {
    const get = vi.fn()
      .mockReturnValueOnce(of({ data: { allowed: true } }))
      .mockReturnValueOnce(of({ data: { permissions: { view: true, edit: false } } }))
      .mockReturnValueOnce(of({ data: { allowed: false } }))
      .mockReturnValueOnce(of({ data: { permissions: { view: false, edit: true } } }));
    const injector = Injector.create({ providers: [
      { provide: PLATFORM_ID, useValue: 'server' },
      { provide: HttpClient, useValue: { get } },
      { provide: AnalyticsFlushService, useValue: {} },
      { provide: CheckoutIntentService, useValue: {} },
      { provide: LanguageService, useValue: {} },
      { provide: LinksService, useValue: { getApiUrl: () => 'https://api.test' } }
    ] });
    const auth = runInInjectionContext(injector, () => new SessionAuthService());
    const session = { permissions: { '42:view': true, '42:edit': false } } as unknown as StoredSession;
    auth.session.set(session);
    const setItem = vi.fn();
    vi.stubGlobal('localStorage', { setItem });
    try {
      expect(await firstValueFrom(auth.checkPermission('42', 'view'))).toBe(true);
      await firstValueFrom(auth.checkPermissions('42', ['view', 'edit']));
      expect(auth.session()).toBe(session);
      expect(setItem).not.toHaveBeenCalled();
      expect(await firstValueFrom(auth.checkPermission('42', 'view'))).toBe(false);
      await firstValueFrom(auth.checkPermissions('42', ['view', 'edit']));
      expect(auth.session()?.permissions).toEqual({ '42:view': false, '42:edit': true });
      expect(get).toHaveBeenCalledTimes(4);
      expect(setItem).toHaveBeenCalledTimes(2);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
