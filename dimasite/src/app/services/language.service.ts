import { DOCUMENT, PlatformLocation, isPlatformBrowser } from '@angular/common';
import { Injectable, PLATFORM_ID, afterNextRender, effect, inject, signal } from '@angular/core';

import enDictionary from '../../assets/i18n/en.json';
import { COMPETITORS } from '../features/compare/compare-data';

export type SupportedLanguage = 'en' | 'es';
type TranslationLeaf = string | number | boolean | readonly unknown[];
type TranslationRecord = {
  [key: string]: TranslationLeaf | TranslationRecord;
};

// English is the prerender language and the fallback for missing keys, so it ships
// with the app. Other dictionaries load on demand: each is a large chunk, and a
// visitor only needs the one they read.
const lazyDictionaries: Record<Exclude<SupportedLanguage, 'en'>, () => Promise<TranslationRecord>> = {
  es: () => import('../../assets/i18n/es.json').then((m) => m.default as unknown as TranslationRecord)
};

@Injectable({
  providedIn: 'root'
})
export class LanguageService {
  private readonly platformId = inject(PLATFORM_ID);
  private readonly document = inject(DOCUMENT);
  private readonly isBrowser = isPlatformBrowser(this.platformId);
  private readonly platformLocation = inject(PlatformLocation);
  /**
   * Set when the URL itself names the language (`/es`): that page renders in its
   * language on the server and in the browser, and the stored or detected language
   * does not override it after hydration.
   */
  private pinnedLanguage: SupportedLanguage | null = null;
  private readonly storageKey = 'userLanguage';
  private readonly defaultLanguage: SupportedLanguage = 'en';

  // The default language ('en') is used for prerender/SSR so the server DOM
  // always matches the initial client render. The stored/detected language is
  // applied after hydration via afterNextRender to avoid hydration mismatches.
  readonly currentLanguage = signal<SupportedLanguage>(this.defaultLanguage);
  private readonly dictionaries = signal<Partial<Record<SupportedLanguage, TranslationRecord>>>({
    en: enDictionary as unknown as TranslationRecord
  });
  private readonly dictionaryLoads = new Map<SupportedLanguage, Promise<void>>();
  private readonly dictionaryFailedAt = new Map<SupportedLanguage, number>();

  readonly availableLanguages = {
    en: { code: 'en', name: 'English', nativeName: 'English' },
    es: { code: 'es', name: 'Spanish', nativeName: 'Español' }
  } as const;

  constructor() {
    effect(() => {
      this.document.documentElement.lang = this.currentLanguage() === 'es' ? 'es-MX' : 'en';
    });
    afterNextRender(() => {
      if (this.pinnedLanguage) return;
      const initialLanguage = this.getStoredLanguage() ?? this.detectBrowserLanguage();
      void this.loadDictionary(initialLanguage);
      this.currentLanguage.set(initialLanguage);
    });
  }

  /**
   * Loads the visitor's dictionary before the first render (app initializer), so a
   * Spanish reader never sees English while the Spanish chunk downloads. The language
   * itself still switches after hydration, as before.
   */
  preloadInitialLanguage(): Promise<void> {
    const pathLanguage = this.languageFromPath(this.platformLocation.pathname);
    if (pathLanguage) {
      // Server and browser both render a language URL in its language from the first
      // render, so the prerendered HTML is Spanish and hydration matches it.
      return this.useRouteLanguage(pathLanguage).then(() => undefined);
    }
    if (!this.isBrowser) {
      return Promise.resolve();
    }
    const language = this.getStoredLanguage() ?? this.detectBrowserLanguage();
    if (language === 'en') {
      return Promise.resolve();
    }
    // Never block startup on a slow chunk: render (English fallback) after 4 s and
    // switch when the dictionary arrives.
    return new Promise<void>((resolve) => {
      const timer = setTimeout(resolve, 4000);
      void this.loadDictionary(language).then(() => {
        clearTimeout(timer);
        resolve();
      });
    });
  }

  /**
   * Shows a language URL (`/es`) in its language without saving it as the visitor's
   * choice. Used by the app initializer and by the route resolver for in-app navigation.
   */
  useRouteLanguage(language: SupportedLanguage): Promise<SupportedLanguage> {
    this.pinnedLanguage = language;
    const ready = this.loadDictionary(language);
    // Never block a browser start on a slow chunk (same 4 s rule as above); the server
    // always waits so the prerendered page is complete.
    let timer: ReturnType<typeof setTimeout> | undefined;
    const wait = this.isBrowser
      ? Promise.race([ready, new Promise<void>((resolve) => { timer = setTimeout(resolve, 4000); })])
      : ready;
    return wait.then(() => {
      clearTimeout(timer);
      // A newer navigation (Back while the dictionary loads) or an explicit choice owns the
      // language now: a late answer from this one must not overwrite it.
      if (this.pinnedLanguage === language) this.currentLanguage.set(language);
      return language;
    });
  }

  /**
   * Leaving a language URL for a page without one (Back from /es to /): show the
   * visitor's own language again, as on a fresh visit.
   */
  releaseRouteLanguage(): void {
    if (!this.pinnedLanguage) return;
    this.pinnedLanguage = null;
    if (!this.isBrowser) return;
    const language = this.getStoredLanguage() ?? this.detectBrowserLanguage();
    void this.loadDictionary(language);
    this.currentLanguage.set(language);
  }

  translate(key: string, params?: Record<string, string | number>, language?: SupportedLanguage): string {
    const dictionaries = this.dictionaries();
    const activeLanguage = language ?? this.currentLanguage();
    const activeDictionary = dictionaries[activeLanguage];
    if (!activeDictionary && this.isBrowser && Object.hasOwn(lazyDictionaries, activeLanguage)) {
      // Asked for a language that has not loaded (e.g. an OBS overlay in the channel's
      // language): show English now and re-render when it arrives. The dictionary signal
      // read above makes reactive callers update.
      void this.loadDictionary(activeLanguage);
    }
    const active = activeDictionary ? this.resolveKey(activeDictionary, key) : null;
    const fallback = this.resolveKey(dictionaries[this.defaultLanguage]!, key);
    const raw = active ?? fallback ?? key;

    if (!params || typeof raw !== 'string') {
      return String(raw);
    }

    return Object.entries(params).reduce(
      (value, [paramKey, paramValue]) =>
        value.replaceAll(`{{${paramKey}}}`, String(paramValue)),
      raw
    );
  }

  getCurrentLanguage(): SupportedLanguage {
    return this.currentLanguage();
  }

  setLanguage(language: SupportedLanguage): void {
    this.pinnedLanguage = null;
    void this.loadDictionary(language);
    this.currentLanguage.set(language);
    this.saveLanguage(language);
  }

  /** Resolves once the language's dictionary is available (English always is). */
  loadDictionary(language: SupportedLanguage): Promise<void> {
    // Unknown codes (e.g. a backend value like 'es-MX') have no loader: English it is.
    const loader = Object.hasOwn(lazyDictionaries, language)
      ? lazyDictionaries[language as keyof typeof lazyDictionaries]
      : undefined;
    if (!loader || this.dictionaries()[language]) {
      return Promise.resolve();
    }
    // translate() calls this on every render while a dictionary is missing; after a
    // failed download, wait 10 s before trying again.
    const failedAt = this.dictionaryFailedAt.get(language);
    if (failedAt !== undefined && Date.now() - failedAt < 10000) {
      return Promise.resolve();
    }
    let load = this.dictionaryLoads.get(language);
    if (!load) {
      load = loader()
        .then((dictionary) => this.dictionaries.update((current) => ({ ...current, [language]: dictionary })))
        .catch((error: unknown) => {
          // Keep English on screen; a later call retries.
          this.dictionaryLoads.delete(language);
          this.dictionaryFailedAt.set(language, Date.now());
          console.warn(`Could not load the ${language} dictionary`, error);
        });
      this.dictionaryLoads.set(language, load);
    }
    return load;
  }

  toggleLanguage(): void {
    this.setLanguage(this.currentLanguage() === 'en' ? 'es' : 'en');
  }

  getLanguageInfo(language: SupportedLanguage) {
    return this.availableLanguages[language];
  }

  getAvailableLanguages() {
    return Object.values(this.availableLanguages);
  }

  private resolveKey(dictionary: TranslationRecord, path: string): string | null {
    const value = path.split('.').reduce<unknown>((acc, part) => {
      if (acc && typeof acc === 'object' && part in acc) {
        return (acc as TranslationRecord)[part];
      }
      return undefined;
    }, dictionary);

    return typeof value === 'string' ? value : null;
  }

  private languageFromPath(pathname: string): SupportedLanguage | null {
    // Only the real language pages pin: /es, and the comparison pages /vs… (English) and /es/vs…
    // (Spanish). A mistyped URL under them ends on /404, which never releases a pin, so it must not
    // set one. Keep in step with pageLanguage() routes in app.routes.ts.
    const match = /^(\/es)?\/vs(?:\/([a-z-]+))?\/?$/.exec(pathname);
    if (match && (!match[2] || COMPETITORS.some(({ slug }) => slug === match[2]))) return match[1] ? 'es' : 'en';
    return pathname === '/es' || pathname === '/es/' ? 'es' : null;
  }

  private detectBrowserLanguage(): SupportedLanguage {
    if (!this.isBrowser) {
      return this.defaultLanguage;
    }

    const browser = navigator.language.toLowerCase();
    if (browser.startsWith('es')) {
      return 'es';
    }
    return 'en';
  }

  private getStoredLanguage(): SupportedLanguage | null {
    if (!this.isBrowser) {
      return null;
    }

    let value: string | null = null;
    try {
      value = localStorage.getItem(this.storageKey);
    } catch {
      // Storage blocked (privacy mode, sandboxed frame): use the browser language.
    }
    return value === 'en' || value === 'es' ? value : null;
  }

  private saveLanguage(language: SupportedLanguage): void {
    if (this.isBrowser) {
      try {
        localStorage.setItem(this.storageKey, language);
      } catch {
        // Storage blocked: the choice lasts for this page only.
      }
    }
  }
}
