import { ChangeDetectionStrategy, Component, afterNextRender, computed, inject } from '@angular/core';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { ExternalLink, LucideAngularModule, Moon, Sun } from 'lucide-angular';

import { AnalyticsService } from '../../services/analytics.service';
import { CheckoutIntentService } from '../../services/checkout-intent.service';
import { LanguageService } from '../../services/language.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { ThemeService } from '../../services/theme.service';
import { BrandLogoComponent } from '../../shared/brand-logo/brand-logo.component';
import { COMPARE_CHECKED, COMPARE_ROWS, COMPARE_UPDATED, COMPETITORS, NOT_CONFIRMED, PICK_ITEMS, compareFaq, competitorBySlug } from './compare-data';

/**
 * Public "DomDimaBot vs …" pages: the hub (/vs) and one page per competitor
 * (/vs/<slug>), each also under /es. The question each page answers: "which bot
 * fits my channel, and why?" — so it leads with a short answer, then the table,
 * then who should pick which, with the sources of every outside fact.
 */
@Component({
  selector: 'app-compare-page',
  imports: [RouterLink, LucideAngularModule, BrandLogoComponent],
  templateUrl: './compare-page.component.html',
  styleUrl: './compare-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class ComparePageComponent {
  private readonly languageService = inject(LanguageService);
  private readonly themeService = inject(ThemeService);
  private readonly router = inject(Router);
  private readonly analytics = inject(AnalyticsService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly checkoutIntent = inject(CheckoutIntentService);

  readonly icons = { ExternalLink, Moon, Sun };
  /** The competitor of this page; undefined on the hub. */
  readonly competitor = competitorBySlug(inject(ActivatedRoute).snapshot.data['competitor']);
  readonly others = COMPETITORS.filter((competitor) => competitor !== this.competitor);
  readonly all = COMPETITORS;
  readonly pickItems = Array.from({ length: PICK_ITEMS }, (_, i) => i + 1);

  readonly spanish = computed(() => this.languageService.currentLanguage() === 'es');
  /** URL prefix of the page language: '' or '/es'. */
  readonly prefix = computed(() => (this.spanish() ? '/es' : ''));
  readonly selfPath = computed(() => `/vs${this.competitor ? `/${this.competitor.slug}` : ''}`);
  readonly otherLanguagePath = computed(() => (this.spanish() ? '' : '/es') + this.selfPath());
  readonly homePath = computed(() => this.prefix() || '/');
  readonly docsBase = computed(() => `https://docs.domdimabot.com${this.prefix()}`);
  /** When the competitor facts were last checked (COMPARE_CHECKED) and the page last changed (COMPARE_UPDATED). */
  readonly checkedDate = computed(() => this.formatDate(COMPARE_CHECKED));
  readonly updatedDate = computed(() => this.formatDate(COMPARE_UPDATED));
  readonly updatedIso = COMPARE_UPDATED;

  readonly rows = computed(() => {
    const competitor = this.competitor;
    if (!competitor) return [];
    return COMPARE_ROWS.map((row) => {
      const theirs = this.t(`compare.${competitor.slug}.rows.${row}`);
      const confirmed = theirs !== NOT_CONFIRMED;
      return {
        id: row,
        label: this.t(`compare.rows.${row}`),
        ours: this.t(`compare.us.${row}`),
        theirs: confirmed ? theirs : this.t('compare.notConfirmed'),
        confirmed
      };
    });
  });

  readonly faq = computed(() => (this.competitor ? compareFaq(this.competitor.slug) : []));

  constructor() {
    // The app keeps the scroll position between pages; a comparison opened from a footer or
    // from "Other comparisons" starts at its heading instead (first loads keep the browser's own).
    if (this.router.navigated) afterNextRender(() => window.scrollTo(0, 0));
  }

  t(key: string, params?: Record<string, string | number>): string {
    this.languageService.currentLanguage();
    return this.languageService.translate(key, params);
  }

  /** Competitor-specific copy: `compare.<slug>.<key>`. */
  c(key: string): string {
    return this.competitor ? this.t(`compare.${this.competitor.slug}.${key}`) : '';
  }

  /** "Report a correction" email with the page in the subject. */
  correctionMailto(name: string): string {
    return `mailto:support@domdimabot.com?subject=${encodeURIComponent(this.t('compare.correctionSubject', { name }))}`;
  }

  private formatDate(iso: string): string {
    const locale = this.spanish() ? 'es-MX' : 'en-US';
    return new Intl.DateTimeFormat(locale, { dateStyle: 'long', timeZone: 'UTC' }).format(new Date(`${iso}T00:00:00Z`));
  }

  languageLabel(): string {
    return this.spanish() ? 'ES' : 'EN';
  }

  isDarkMode(): boolean {
    return this.themeService.isDarkMode();
  }

  toggleTheme(): void {
    this.themeService.toggleTheme();
  }

  /**
   * The language link moves between the English and Spanish URL of this page and
   * keeps the choice; modified clicks (new tab, new window) keep the browser default.
   */
  switchLanguage(event: MouseEvent): void {
    if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    const path = this.otherLanguagePath();
    this.languageService.setLanguage(this.spanish() ? 'en' : 'es');
    void this.router.navigateByUrl(path);
  }

  loginWithTwitch(): void {
    this.checkoutIntent.clearPendingPlan();
    this.analytics.capture('landing_cta_clicked', { action: 'login', source: 'compare', competitor: this.competitor?.slug ?? 'hub' });
    this.analytics.capture('auth_started', { source: 'compare' });
    if (this.sessionAuth.hasValidSession()) {
      void this.router.navigate(['/login']);
      return;
    }
    this.sessionAuth.startTwitchLogin();
  }
}
