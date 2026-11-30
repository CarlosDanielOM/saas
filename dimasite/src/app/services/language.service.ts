import { DOCUMENT, isPlatformBrowser } from '@angular/common';
import { Injectable, PLATFORM_ID, afterNextRender, effect, inject, signal } from '@angular/core';

import enDictionary from '../../assets/i18n/en.json';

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
