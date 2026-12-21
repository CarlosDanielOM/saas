import { isPlatformBrowser } from '@angular/common';
import { DestroyRef, Directive, OnInit, PLATFORM_ID, computed, inject, signal } from '@angular/core';
import { Router } from '@angular/router';
import { Activity, Check, MessageCircle, Moon, Sun, Users, Zap } from 'lucide-angular';

import { formatViewers } from '../../landing/landing-view';
import { CheckoutIntentService } from '../../../services/checkout-intent.service';
import { LanguageService } from '../../../services/language.service';
import { LinksService } from '../../../services/links.service';
import { SessionAuthService } from '../../../services/session-auth.service';
import { SiteAnalyticsService } from '../../../services/site-analytics.service';
import { ThemeService } from '../../../services/theme.service';

type PlanKey = 'free' | 'premium' | 'pro';

interface PricingTier {
  key: PlanKey;
  label: string;
  monthlyPriceLabel: string;
  description: string;
  ctaLabel: string;
}

interface PricingRow {
  label: string;
  free: string;
  premium: string;
  pro: string;
  note?: string;
}

/** Plan matrix rows shown before "Show more features". */
const PRICING_PREVIEW_ROWS = { capabilities: 6, limits: 4 } as const;

/**
 * State and actions of the landing page that was live until 2026-12-21, kept for the
 * design mock that extends it (landing-next-mock). Its styles are landing-classic.css.
 */
@Directive()
export abstract class LandingClassic implements OnInit {
  private readonly router = inject(Router);
  private readonly siteAnalytics = inject(SiteAnalyticsService);
  private readonly destroyRef = inject(DestroyRef);
  private readonly linksService = inject(LinksService);
  private readonly languageService = inject(LanguageService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly checkoutIntent = inject(CheckoutIntentService);
  private readonly themeService = inject(ThemeService);
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));

  /** Live production site metrics + channels (polled from api.domdimabot.com every 10 s). */
  readonly siteStats = this.siteAnalytics.siteStats;
  readonly liveChannels = this.siteAnalytics.liveChannels;

  readonly isDarkMode = computed(() => this.themeService.isDarkMode());
  readonly navScrolled = signal(false);

  readonly activityIcon = Activity;
  readonly usersIcon = Users;
  readonly messageCircleIcon = MessageCircle;
  readonly zapIcon = Zap;
  readonly checkIcon = Check;
  readonly moonIcon = Moon;
  readonly sunIcon = Sun;

  readonly activePricingTier = signal<PlanKey>('premium');
  readonly showAllPricingRows = signal(false);

  readonly pricingTiers = computed<PricingTier[]>(() => [
    {
      key: 'free',
      label: this.t('landing.pricingMatrix.item1'),
      monthlyPriceLabel: '$0',
      description: this.t('landing.pricingMatrix.item2'),
      ctaLabel: this.t('landing.pricingMatrix.item3')
    },
    {
      key: 'premium',
      label: 'Premium',
      monthlyPriceLabel: '$6',
      description: this.t('landing.pricingMatrix.item4'),
      ctaLabel: this.t('landing.pricingMatrix.item5')
    },
    {
      key: 'pro',
      label: 'Pro',
      monthlyPriceLabel: '$15',
      description: this.t('landing.pricingMatrix.item6'),
      ctaLabel: this.t('landing.pricingMatrix.item7')
    }
  ]);

  readonly pricingCapabilities = computed<PricingRow[]>(() => [
    { label: this.t('landing.pricingMatrix.item8'), free: this.t('landing.pricingMatrix.item9'), premium: this.t('landing.pricingMatrix.item10'), pro: this.t('landing.pricingMatrix.aiShort') },
    { label: this.t('landing.pricingMatrix.item11'), free: this.t('landing.pricingMatrix.item12'), premium: this.t('landing.pricingMatrix.item13'), pro: this.t('landing.pricingMatrix.item14') },
    { label: this.t('landing.pricingMatrix.item15'), free: this.t('landing.pricingMatrix.item16'), premium: this.t('landing.pricingMatrix.item16'), pro: this.t('landing.pricingMatrix.item16') },
    {
      label: this.t('landing.pricingMatrix.item17'),
      free: this.t('landing.pricingMatrix.item9'),
      premium: this.t('landing.pricingMatrix.item18'),
      pro: this.t('landing.pricingMatrix.item18'),
      note: this.t('landing.pricingMatrix.item20')
    },
    { label: this.t('landing.pricingMatrix.item21'), free: 'X', premium: 'Check', pro: 'Check' },
    {
      label: this.t('landing.pricingMatrix.item22'),
      free: this.t('landing.pricingMatrix.variablesFree'),
      premium: this.t('landing.pricingMatrix.variablesPaid'),
      pro: this.t('landing.pricingMatrix.variablesPaid'),
      note: this.t('landing.pricingMatrix.variablesNote')
    },
    { label: 'TTS', free: this.t('landing.pricingMatrix.item23'), premium: this.t('landing.pricingMatrix.item23'), pro: this.t('landing.pricingMatrix.item23') },
    { label: this.t('landing.pricingMatrix.item24'), free: '1', premium: '2', pro: '3' },
    {
      label: this.t('landing.pricingMatrix.item25'),
      free: this.t('landing.pricingMatrix.item26'),
      premium: 'Tune*',
      pro: 'Tune*',
      note: this.t('landing.pricingMatrix.item27')
    },
    {
      label: this.t('landing.pricingMatrix.item28'),
      free: this.t('landing.pricingMatrix.item12'),
      premium: this.t('landing.pricingMatrix.item18'),
      pro: this.t('landing.pricingMatrix.item19'),
      note: this.t('landing.pricingMatrix.item29')
    },
    {
      label: this.t('landing.pricingMatrix.item30'),
      free: this.t('landing.pricingMatrix.item31'),
      premium: this.t('landing.pricingMatrix.item32'),
      pro: this.t('landing.pricingMatrix.item33')
    },
    {
      label: this.t('landing.pricingMatrix.item34'),
      free: this.t('landing.pricingMatrix.item35'),
      premium: this.t('landing.pricingMatrix.item36'),
      pro: this.t('landing.pricingMatrix.item36')
    },
    { label: this.t('landing.pricingMatrix.item37'), free: this.t('landing.pricingMatrix.item38'), premium: this.t('landing.pricingMatrix.item39'), pro: this.t('landing.pricingMatrix.item39') }
  ]);

  readonly pricingLimits = computed<PricingRow[]>(() => [
    {
      label: this.t('landing.pricingMatrix.item40'),
      free: '25,000',
      premium: '200,000',
      pro: '800,000',
      note: this.t('landing.pricingMatrix.item41')
    },
    { label: this.t('landing.pricingMatrix.item42'), free: '5MB', premium: '25MB', pro: '100MB' },
    { label: this.t('landing.pricingMatrix.item43'), free: this.t('landing.pricingMatrix.item31'), premium: '250MB', pro: '1GB' },
    {
      label: this.t('landing.pricingMatrix.item44'),
      free: '10GB',
      premium: '1TB',
      pro: this.t('landing.pricingMatrix.item45'),
      note: this.t('landing.pricingMatrix.item46')
    },
    {
      label: this.t('landing.pricingMatrix.item47'),
      free: '5s',
      premium: '3s',
      pro: '1s',
      note: this.t('landing.pricingMatrix.item48')
    },
    { label: this.t('landing.pricingMatrix.item49'), free: '30d', premium: '180d', pro: '365d' },
    { label: this.t('landing.pricingMatrix.item50'), free: '15d', premium: '45d', pro: '120d' }
  ]);

  readonly visibleCapabilities = computed(() =>
    this.showAllPricingRows()
      ? this.pricingCapabilities()
      : this.pricingCapabilities().slice(0, PRICING_PREVIEW_ROWS.capabilities)
  );

  readonly visibleLimits = computed(() =>
    this.showAllPricingRows() ? this.pricingLimits() : this.pricingLimits().slice(0, PRICING_PREVIEW_ROWS.limits)
  );

  ngOnInit(): void {
    // start() is browser-only internally: no snapshot fetch, no timer and no live
    // telemetry is serialized during prerender. The live board hydrates in its
    // deterministic empty state and updates once the browser loads the snapshot.
    // Leaving the page stops the polling.
    this.destroyRef.onDestroy(this.siteAnalytics.start());

    if (this.isBrowser) this.onWindowScroll();
  }

  t(key: string): string {
    return this.languageService.translate(key);
  }

  loginWithTwitch(): void {
    this.checkoutIntent.clearPendingPlan();
    this.beginAuthFlow();
  }

  choosePlan(plan: PlanKey): void {
    if (plan === 'premium' || plan === 'pro') {
      this.checkoutIntent.setPendingPlan(plan);
    } else {
      this.checkoutIntent.clearPendingPlan();
    }

    this.beginAuthFlow();
  }

  openDiscord(): void {
    window.open(this.linksService.getDiscordUrl(), '_blank', 'noopener,noreferrer');
  }

  readonly languageLabel = computed(() =>
    this.languageService.currentLanguage() === 'en' ? 'EN' : 'ES'
  );

  toggleLanguage(): void {
    this.languageService.toggleLanguage();
  }

  toggleTheme(): void {
    this.themeService.setTheme(this.themeService.isDarkMode() ? 'light' : 'dark');
  }

  setActivePricingTier(tier: PlanKey): void {
    this.activePricingTier.set(tier);
  }

  pricingValue(row: PricingRow, tier: PlanKey): string {
    return row[tier];
  }

  isCheckValue(value: string): boolean {
    return value.toLowerCase() === 'check';
  }

  togglePricingRows(): void {
    this.showAllPricingRows.update((value) => !value);
  }

  scrollTo(id: string): void {
    document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  formatViewers(n: number): string {
    return formatViewers(n);
  }

  onWindowScroll(): void {
    const scrollY = window.scrollY || window.pageYOffset;
    this.navScrolled.set(scrollY > 8);
  }

  private beginAuthFlow(): void {
    if (this.sessionAuth.hasValidSession()) {
      void this.router.navigate(['/login']);
      return;
    }

    this.sessionAuth.startTwitchLogin();
  }
}
