import { ApplicationConfig, inject, provideAppInitializer, provideBrowserGlobalErrorListeners } from '@angular/core';
import { provideHttpClient, withInterceptors } from '@angular/common/http';
import { provideClientHydration, withEventReplay } from '@angular/platform-browser';
import { provideRouter, TitleStrategy, withRouterConfig } from '@angular/router';

import { authHeaderInterceptor } from './interceptors/auth-header.interceptor';
import { replayErrorInterceptor } from './interceptors/replay-error.interceptor';
import { routes } from './app.routes';
import { LanguageService } from './services/language.service';
import { LocalizedTitleStrategy } from './services/localized-title.strategy';
import { startPrimaryRouteLoading } from './services/primary-route-loading';
import { SeoService } from './services/seo.service';

export const appConfig: ApplicationConfig = {
  providers: [
    { provide: TitleStrategy, useClass: LocalizedTitleStrategy },
    provideBrowserGlobalErrorListeners(),
    provideAppInitializer(() => inject(LanguageService).preloadInitialLanguage()),
    provideAppInitializer(() => inject(SeoService).start()),
    provideAppInitializer(startPrimaryRouteLoading),
    provideClientHydration(withEventReplay()),
    provideHttpClient(withInterceptors([authHeaderInterceptor, replayErrorInterceptor])),
    provideRouter(routes, withRouterConfig({ paramsInheritanceStrategy: 'always' }))
  ]
};
