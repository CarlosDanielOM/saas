import { DOCUMENT, isPlatformBrowser } from '@angular/common';
import {
  ChangeDetectionStrategy,
  Component,
  Injector,
  PLATFORM_ID,
  afterNextRender,
  inject
} from '@angular/core';
import { NavigationEnd, NavigationError, Router, RouterOutlet } from '@angular/router';
import { filter, take } from 'rxjs';

import { AnalyticsService } from './services/analytics.service';
import { ThemeService } from './services/theme.service';

@Component({
  selector: 'app-root',
  imports: [RouterOutlet],
  templateUrl: './app.html',
  styleUrl: './app.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class App {
  private readonly analyticsService = inject(AnalyticsService);
  private readonly themeService = inject(ThemeService);
  private readonly document = inject(DOCUMENT);
  private readonly injector = inject(Injector);
  private readonly router = inject(Router);

  constructor() {
    this.analyticsService.initialize();
    void this.themeService;
    this.dismissBootSplash();
  }

  /**
   * index.html shows #boot-splash while the scripts of a client-rendered page load.
   * Prerendered pages drop it at build time; in the browser it fades out once the
   * first page has rendered (guards and lazy page chunks included).
   */
  private dismissBootSplash(): void {
    const splash = this.document.getElementById('boot-splash');
    if (!splash) {
      return;
    }
    if (!isPlatformBrowser(this.injector.get(PLATFORM_ID))) {
      splash.remove();
      this.document.getElementById('boot-splash-guard')?.remove();
      this.document.getElementById('boot-splash-style')?.remove();
      return;
    }

    let dismissed = false;
    const dismiss = () => {
      if (dismissed) {
        return;
      }
      dismissed = true;
      // Hold the current (animated) opacity, then fade from there: removing the
      // fade-in animation alone would snap it to the hidden base style.
      const opacity = getComputedStyle(splash).opacity;
      splash.style.animation = 'none';
      splash.style.opacity = opacity;
      void splash.offsetWidth;
      splash.style.opacity = '0';
      setTimeout(() => splash.remove(), 250);
    };
    // A redirect cancels the first navigation and starts another, so wait for the
    // first navigation that ends (or fails) rather than the first that stops.
    this.router.events
      .pipe(
        filter((event) => event instanceof NavigationEnd || event instanceof NavigationError),
        take(1)
      )
      .subscribe(() => afterNextRender(dismiss, { injector: this.injector }));
    // Never leave it covering the page if navigation stalls.
    setTimeout(dismiss, 20000);
    this.prefetchErrorPage();
  }

  /**
   * Error pages are a lazy chunk; inside the app (the client-rendered pages, which are
   * the ones showing this splash) fetch it while idle after the first page, so /503
   * still renders if the connection drops later. Not on OBS sources (no splash there).
   */
  private prefetchErrorPage(): void {
    this.router.events
      .pipe(
        filter((event) => event instanceof NavigationEnd),
        take(1)
      )
      .subscribe(() => {
        const prefetch = () => void import('./features/errors/error-page.component').catch(() => undefined);
        if (typeof window.requestIdleCallback === 'function') {
          window.requestIdleCallback(prefetch, { timeout: 5000 });
        } else {
          setTimeout(prefetch, 2000);
        }
      });
  }
}
