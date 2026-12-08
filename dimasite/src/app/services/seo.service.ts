import { DOCUMENT } from '@angular/common';
import { Injectable, effect, inject, signal } from '@angular/core';
import { Meta } from '@angular/platform-browser';
import { ActivatedRouteSnapshot, NavigationEnd, Router } from '@angular/router';
import { filter } from 'rxjs';

import { LanguageService, SupportedLanguage } from './language.service';

const ORIGIN = 'https://domdimabot.com';
const OG_LOCALE: Record<SupportedLanguage, string> = { en: 'en_US', es: 'es_MX' };
/** Our X accounts: English and Spanish. */
const X_ACCOUNT: Record<SupportedLanguage, string> = { en: '@domdimabot', es: '@domdimabotes' };
const FAQ_SCRIPT_ID = 'ld-faq';
/** WebPage with dateModified, for pages that say when they were last updated. */
const PAGE_SCRIPT_ID = 'ld-page';
/** The product and its monthly prices (src/index.html holds Organization + WebSite). Landing pages only. */
const APP_SCRIPT_ID = 'ld-app';
const monthly = (name: string, price: string) => ({
  '@type': 'Offer', name, price, priceCurrency: 'USD',
  priceSpecification: { '@type': 'UnitPriceSpecification', price, priceCurrency: 'USD', unitCode: 'MON', unitText: 'month' }
});
const APP_DATA = {
  '@context': 'https://schema.org',
  '@type': 'SoftwareApplication',
  name: 'DomDimaBot',
  url: 'https://domdimabot.com/',
  applicationCategory: 'MultimediaApplication',
  operatingSystem: 'Web',
  inLanguage: ['en', 'es'],
  featureList: ["Custom chat commands and timers", "Text to speech for Twitch chat", "Alerts and overlays for OBS (Overlay Studio)", "Channel point rewards and redemptions", "AI chat moderation and follow-bot defense", "Stream analytics"],
  publisher: { '@id': 'https://domdimabot.com/#organization' },
  offers: [{ '@type': 'Offer', name: 'Free', price: '0', priceCurrency: 'USD' }, monthly('Premium', '6'), monthly('Pro', '15')]
};

export interface SeoFaqEntry {
  readonly questionKey: string;
  readonly answerKey: string;
}

/**
 * Route data that makes a page indexable. Pages without it are app, OBS, auth or
 * utility pages: they keep the `noindex` that `src/index.html` ships with.
 */
export interface SeoRouteData {
  /** Canonical path, e.g. '/' or '/es'. */
  readonly path: string;
  /** Language versions of the same page (hreflang). The `en` one is also x-default. */
  readonly alternates?: Partial<Record<SupportedLanguage, string>>;
  /** Translation key of the page description. Without it the index.html default stays. */
  readonly descriptionKey?: string;
  /** FAQPage structured data; the same entries must be visible on the page. */
  readonly faq?: readonly SeoFaqEntry[];
  /** Adds the SoftwareApplication + prices data (landing pages). */
  readonly product?: boolean;
  /** Last content change (YYYY-MM-DD); adds WebPage data with dateModified. Show the same date on the page. */
  readonly updated?: string;
}

/**
 * Keeps the document head right for crawlers and link previews: robots, canonical,
 * hreflang, description, Open Graph/Twitter copies and the FAQ structured data.
 * Runs during prerender (so the static HTML carries the tags) and in the browser
 * (so client navigation and language switches keep them in step).
 */
@Injectable({ providedIn: 'root' })
export class SeoService {
  private readonly document = inject(DOCUMENT);
  private readonly meta = inject(Meta);
  private readonly router = inject(Router);
  private readonly language = inject(LanguageService);
  private readonly current = signal<{ seo: SeoRouteData | null; titleKey: string | null } | null>(null);
  private started = false;

  start(): void {
    if (this.started) return;
    this.started = true;
    // Root service for the app's lifetime: the subscription never needs to end.
    this.router.events
      .pipe(filter((event): event is NavigationEnd => event instanceof NavigationEnd))
      .subscribe(() => this.current.set(this.readRoute(this.router.routerState.snapshot.root)));
  }

  constructor() {
    effect(() => {
      const current = this.current();
      const language = this.language.currentLanguage();
      if (current) this.apply(current.seo, current.titleKey, language);
    });
  }

  private readRoute(root: ActivatedRouteSnapshot): { seo: SeoRouteData | null; titleKey: string | null } {
    let route: ActivatedRouteSnapshot | null = root;
    let seo: SeoRouteData | null = null;
    let titleKey: string | null = null;
    while (route) {
      if (route.data['seo']) seo = route.data['seo'] as SeoRouteData;
      if (typeof route.title === 'string') titleKey = route.title;
      route = route.firstChild;
    }
    return { seo, titleKey };
  }

  private apply(seo: SeoRouteData | null, titleKey: string | null, language: SupportedLanguage): void {
    this.setRobots(seo ? 'index, follow' : 'noindex');
    this.setCanonical(seo ? ORIGIN + seo.path : null);
    this.setAlternates(seo?.alternates ?? null);
    this.setFaq(seo?.faq ?? null);
    this.setAppScript(seo?.product === true);
    const title = seo ? this.pageTitle(titleKey) : null;
    this.setJsonLd(PAGE_SCRIPT_ID, seo?.updated ? {
      '@context': 'https://schema.org',
      '@type': 'WebPage',
      url: ORIGIN + seo.path,
      name: title ?? undefined,
      inLanguage: language === 'es' ? 'es-MX' : 'en',
      dateModified: seo.updated,
      isPartOf: { '@id': 'https://domdimabot.com/#website' },
      publisher: { '@id': 'https://domdimabot.com/#organization' }
    } : null);
    if (!seo) return;

    const description = seo.descriptionKey ? this.language.translate(seo.descriptionKey) : null;
    this.meta.updateTag({ property: 'og:url', content: ORIGIN + seo.path });
    this.meta.updateTag({ property: 'og:locale', content: OG_LOCALE[language] });
    this.meta.updateTag({ name: 'twitter:site', content: X_ACCOUNT[language] });
    this.meta.updateTag({ property: 'og:locale:alternate', content: OG_LOCALE[language === 'en' ? 'es' : 'en'] });
    if (title) {
      this.meta.updateTag({ property: 'og:title', content: title });
      this.meta.updateTag({ name: 'twitter:title', content: title });
      this.meta.updateTag({ property: 'og:image:alt', content: title });
      this.meta.updateTag({ name: 'twitter:image:alt', content: title });
    }
    if (description) {
      this.meta.updateTag({ name: 'description', content: description });
      this.meta.updateTag({ property: 'og:description', content: description });
      this.meta.updateTag({ name: 'twitter:description', content: description });
    }
  }

  /** Mirrors LocalizedTitleStrategy so link previews use the same title as the tab. */
  private pageTitle(titleKey: string | null): string | null {
    if (!titleKey) return null;
    if (!titleKey.startsWith('pageTitles.')) return titleKey;
    const translated = this.language.translate(titleKey);
    return titleKey === 'pageTitles.landing' || translated.includes('DomDimaBot') ? translated : `${translated} | DomDimaBot`;
  }

  private setRobots(content: string): void {
    this.meta.updateTag({ name: 'robots', content });
  }

  private setCanonical(href: string | null): void {
    let link = this.document.head.querySelector<HTMLLinkElement>('link[rel="canonical"]');
    if (!href) {
      link?.remove();
      return;
    }
    if (!link) {
      link = this.document.createElement('link');
      link.setAttribute('rel', 'canonical');
      this.document.head.appendChild(link);
    }
    link.setAttribute('href', href);
  }

  private setAlternates(alternates: Partial<Record<SupportedLanguage, string>> | null): void {
    this.document.head.querySelectorAll('link[rel="alternate"][hreflang]').forEach((node) => node.remove());
    if (!alternates) return;
    const entries: [string, string][] = Object.entries(alternates).map(([lang, path]) => [
      lang === 'es' ? 'es' : 'en',
      ORIGIN + path
    ]);
    if (alternates.en) entries.push(['x-default', ORIGIN + alternates.en]);
    for (const [hreflang, href] of entries) {
      const link = this.document.createElement('link');
      link.setAttribute('rel', 'alternate');
      link.setAttribute('hreflang', hreflang);
      link.setAttribute('href', href);
      this.document.head.appendChild(link);
    }
  }

  private setAppScript(enabled: boolean): void {
    this.setJsonLd(APP_SCRIPT_ID, enabled ? { ...APP_DATA, description: this.language.translate('seo.landing') } : null);
  }

  /** Replaces (or removes, for null) one JSON-LD script in the head. */
  private setJsonLd(id: string, data: object | null): void {
    this.document.getElementById(id)?.remove();
    if (!data) return;
    const script = this.document.createElement('script');
    script.setAttribute('type', 'application/ld+json');
    script.id = id;
    // Escape "<" so no translated text can close the script element.
    script.textContent = JSON.stringify(data).replace(/</g, '\\u003c');
    this.document.head.appendChild(script);
  }

  private setFaq(entries: readonly SeoFaqEntry[] | null): void {
    this.setJsonLd(FAQ_SCRIPT_ID, entries?.length ? {
      '@context': 'https://schema.org',
      '@type': 'FAQPage',
      inLanguage: this.language.currentLanguage() === 'es' ? 'es-MX' : 'en',
      mainEntity: entries.map((item) => ({
        '@type': 'Question',
        name: this.language.translate(item.questionKey),
        acceptedAnswer: { '@type': 'Answer', text: this.language.translate(item.answerKey) }
      }))
    } : null);
  }

}
