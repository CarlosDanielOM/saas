import { isPlatformBrowser } from '@angular/common';
import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  OnInit,
  PLATFORM_ID,
  afterRenderEffect,
  computed,
  inject,
  viewChild
} from '@angular/core';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';

import { BrandLogoComponent } from '../../shared/brand-logo/brand-logo.component';
import { CheckoutIntentService } from '../../services/checkout-intent.service';
import { sendLandingVisit } from '../../services/growth-signals';
import { LanguageService } from '../../services/language.service';
import { LinksService } from '../../services/links.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { SiteAnalyticsService } from '../../services/site-analytics.service';
import { ThemeService } from '../../services/theme.service';
import {
  COMPARED_BOTS,
  COMPARE_ROWS,
  LEARN_LINKS,
  MORE_FEATURES,
  PLANS,
  SETUP_STEPS,
  SPIKE,
  VOICES
} from './landing-content';
import { LANDING_FAQ } from './landing-faq';
import { wireLanding } from './landing-interactions';
import {
  AVATAR_PX,
  FINDER_MAX,
  FINDER_START,
  LANDING_LABEL_KEYS,
  type PlanKey,
  finderFill,
  formatCount,
  formatViewers,
  liveHeadline,
  liveRows,
  planFinder,
  translateLandingLabels
} from './landing-view';

/**
 * Shown until the real total arrives (and to readers without scripts). Rounded down from the
 * total on 2026-12-21, so it stays true.
 */
const MESSAGES_FLOOR = '3,900,000+';

@Component({
  selector: 'app-landing-page',
  imports: [BrandLogoComponent, RouterLink],
  templateUrl: './landing-page.component.html',
  styleUrl: './landing-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class LandingPageComponent implements OnInit {
  private readonly router = inject(Router);
  private readonly siteAnalytics = inject(SiteAnalyticsService);
  private readonly destroyRef = inject(DestroyRef);
  private readonly linksService = inject(LinksService);
  private readonly languageService = inject(LanguageService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly checkoutIntent = inject(CheckoutIntentService);
  private readonly themeService = inject(ThemeService);
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));
  private readonly page = viewChild<ElementRef<HTMLElement>>('page');

  readonly language = this.languageService.currentLanguage;
  readonly isDarkMode = this.themeService.isDarkMode;

  readonly spike = SPIKE;
  readonly voices = VOICES;
  readonly moreFeatures = MORE_FEATURES;
  readonly setupSteps = SETUP_STEPS;
  readonly plans = PLANS;
  readonly compareRows = COMPARE_ROWS;
  readonly learnLinks = LEARN_LINKS;
  readonly comparedBots = COMPARED_BOTS;
  readonly finderStart = FINDER_START;
  readonly finderMax = FINDER_MAX;
  readonly finderStartFill = finderFill(FINDER_START.slider);
  readonly avatarPx = AVATAR_PX;
  readonly liveTagKeys = LANDING_LABEL_KEYS.tags;
  readonly formatViewers = formatViewers;

  // ----- Live board and totals (polled from api.domdimabot.com every 10 s)

  private readonly stats = this.siteAnalytics.siteStats;
  /** Totals are never 0 in a real answer, so 0 means none has arrived. */
  private readonly loaded = computed(() => this.stats().messagesReceived > 0);
  readonly connectionStatus = this.siteAnalytics.connectionStatus;
  /** Empty in the prerendered page: nothing has been asked yet. */
  readonly connectionText = computed(() =>
    this.isBrowser ? this.t(LANDING_LABEL_KEYS.status[this.connectionStatus()]) : ''
  );
  readonly liveRows = computed(() => liveRows(this.siteAnalytics.liveChannels()));
  readonly liveHeadline = computed(() =>
    this.loaded()
      ? liveHeadline(this.siteAnalytics.liveChannels().length, this.labels())
      : this.t('landing.onAir.liveNow')
  );
  readonly messagesTotal = computed(() => (this.loaded() ? formatCount(this.stats().messagesReceived) : MESSAGES_FLOOR));
  readonly channelsTotal = computed(() => this.total(this.stats().botActiveAccounts));
  readonly commandsTotal = computed(() => this.total(this.stats().totalCommands));

  /** Strings written after the first paint, in the page's language (see landing-interactions.ts). */
  private readonly labels = computed(() => translateLandingLabels((key) => this.t(key)));
  readonly labelsJson = computed(() => JSON.stringify(this.labels()));
  /** The plan finder as it first shows; wireLanding() updates it from there. */
  readonly finder = computed(() => planFinder(FINDER_START.slider, FINDER_START.voice, this.labels()));

  // ----- Links

  /** True on the Spanish landing URL (/es). */
  private readonly onSpanishUrl = inject(ActivatedRoute).snapshot.routeConfig?.path === 'es';
  readonly otherLanguage = computed(() => (this.language() === 'en' ? 'es' : 'en'));
  readonly otherLanguagePath = computed(() => (this.otherLanguage() === 'es' ? '/es' : '/'));
  /** Bot comparison pages in the reader's language. */
  readonly comparePath = computed(() => (this.language() === 'es' ? '/es/vs' : '/vs'));
  readonly faqItems = LANDING_FAQ;

  constructor() {
    // The template rebuilds the page when its language changes, so each copy is wired once.
    afterRenderEffect(() => {
      const page = this.page();
      if (page) wireLanding(page.nativeElement);
    });
  }

  ngOnInit(): void {
    // start() is browser-only internally: no snapshot fetch, no timer and no live
    // telemetry is serialized during prerender. The live board hydrates in its
    // deterministic empty state and updates once the browser loads the snapshot.
    // Leaving the page stops the polling.
    this.destroyRef.onDestroy(this.siteAnalytics.start());
    // Anonymous acquisition visit (checks path, sign-in and opt-outs itself).
    if (this.isBrowser) sendLandingVisit();
  }

  t(key: string): string {
    return this.languageService.translate(key);
  }

  /** An in-page link; stays on /es there (the document base is /). */
  anchor(id: string): string {
    return `${this.onSpanishUrl ? '/es' : ''}#${id}`;
  }

  /** Docs link in the reader's language. */
  docsUrl(path: string): string {
    return `https://docs.domdimabot.com${this.language() === 'es' ? '/es' : ''}${path}`;
  }

  compareCell(cell: string): string {
    return /^\d/.test(cell) ? cell : this.t(`landing.compare.${cell}`);
  }

  loginWithTwitch(): void {
    this.checkoutIntent.clearPendingPlan();
    this.beginAuthFlow();
  }

  choosePlan(plan: PlanKey): void {
    if (plan === 'free') this.checkoutIntent.clearPendingPlan();
    else this.checkoutIntent.setPendingPlan(plan);
    this.beginAuthFlow();
  }

  openDiscord(): void {
    window.open(this.linksService.getDiscordUrl(), '_blank', 'noopener,noreferrer');
  }

  /**
   * The language link moves between / and /es and keeps the choice for later visits.
   * A plain href (not routerLink) so the path is read before the language changes;
   * modified clicks (new tab, new window) keep the browser's default.
   */
  switchLanguage(event: MouseEvent): void {
    if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const path = this.otherLanguagePath();
    this.languageService.setLanguage(this.otherLanguage());
    void this.router.navigateByUrl(path);
  }

  toggleTheme(): void {
    this.themeService.setTheme(this.themeService.isDarkMode() ? 'light' : 'dark');
  }

  private total(value: number): string {
    return this.loaded() ? formatCount(value) : '–';
  }

  private beginAuthFlow(): void {
    if (this.sessionAuth.hasValidSession()) {
      void this.router.navigate(['/login']);
      return;
    }

    this.sessionAuth.startTwitchLogin();
  }
}
