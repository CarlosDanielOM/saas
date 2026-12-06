import { DOCUMENT, isPlatformBrowser } from '@angular/common';
import {
  ChangeDetectionStrategy,
  Component,
  Injector,
  PLATFORM_ID,
  afterNextRender,
  inject
} from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { NavigationEnd, NavigationError, Router, RouterOutlet } from '@angular/router';
import { filter, map, take } from 'rxjs';

import { AnalyticsService } from './services/analytics.service';
import { LanguageService } from './services/language.service';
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
  protected readonly language = inject(LanguageService);

  /**
   * The skip link is for people. Routes marked `data: { skipLink: false }` (OBS browser
   * sources, the demo-video recorder) have no reader and no keyboard, so they don't get one.
   */
  protected readonly showSkipLink = toSignal(
    this.router.events.pipe(
      filter((event) => event instanceof NavigationEnd),
      map(() => {
        for (let route = this.router.routerState.snapshot.root; route; route = route.firstChild!) {
          if (route.data['skipLink'] === false) return false;
          if (!route.firstChild) break;
        }
        return true;
      })
    ),
    { initialValue: true }
  );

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
   * Moves keyboard and screen-reader focus to the page's main region. A plain
   * `href="#…"` can't do it here: with `<base href="/">` it would go to the home page.
   */
  protected skipToMain(event: Event): void {
    event.preventDefault();
    const main = this.document.querySelector<HTMLElement>('main, [role="main"]');
    if (!main) {
      return;
    }
    if (!main.hasAttribute('tabindex')) {
      main.setAttribute('tabindex', '-1');
      main.setAttribute('data-skip-target', '');
    }
    main.focus({ preventScroll: true });
    main.scrollIntoView({ block: 'start' });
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
