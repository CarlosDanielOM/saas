import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { RouterLink } from '@angular/router';
import { Check, CircleAlert, LucideAngularModule, Mail, Moon, Sun } from 'lucide-angular';

import { LanguageService } from '../../services/language.service';
import { ThemeService } from '../../services/theme.service';
import { BrandLogoComponent } from '../../shared/brand-logo/brand-logo.component';

/** Number of items in each list; the copy lives in en.json / es.json under `accessibility`. */
const DONE_ITEMS = 6;
const LIMIT_ITEMS = 4;

/**
 * Public accessibility statement (/accessibility). Plain copy only: keep it honest
 * (we claim partial WCAG 2.2 AA conformance) and update `accessibility.updated`
 * whenever the facts change.
 */
@Component({
  selector: 'app-accessibility-page',
  imports: [RouterLink, LucideAngularModule, BrandLogoComponent],
  templateUrl: './accessibility-page.component.html',
  styleUrl: './accessibility-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class AccessibilityPageComponent {
  private readonly languageService = inject(LanguageService);
  private readonly themeService = inject(ThemeService);

  readonly icons = { Check, CircleAlert, Mail, Moon, Sun };
  readonly doneItems = Array.from({ length: DONE_ITEMS }, (_, i) => `accessibility.done.items.${i + 1}`);
  readonly limitItems = Array.from({ length: LIMIT_ITEMS }, (_, i) => `accessibility.limits.items.${i + 1}`);
  readonly supportEmail = 'support@domdimabot.com';

  t(key: string, params?: Record<string, string | number>): string {
    this.languageService.currentLanguage();
    return this.languageService.translate(key, params);
  }

  mailto(): string {
    return `mailto:${this.supportEmail}?subject=${encodeURIComponent(this.t('accessibility.contact.subject'))}`;
  }

  languageLabel(): string {
    return this.languageService.currentLanguage() === 'en' ? 'English · ES' : 'Español · EN';
  }

  isDarkMode(): boolean {
    return this.themeService.isDarkMode();
  }

  toggleTheme(): void {
    this.themeService.toggleTheme();
  }

  toggleLanguage(): void {
    this.languageService.toggleLanguage();
  }
}
