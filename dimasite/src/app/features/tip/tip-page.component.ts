import {
  ChangeDetectionStrategy,
  Component,
  computed,
  effect,
  inject,
  signal,
  untracked
} from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import {
  ArrowRight,
  ChevronDown,
  Coins,
  Crown,
  Heart,
  LucideAngularModule,
  MessageSquare,
  Moon,
  Sparkles,
  Sun,
  Trophy,
  User,
  Wallet
} from 'lucide-angular';
import { map } from 'rxjs';

import { AnalyticsService } from '../../services/analytics.service';
import { BrandLogoComponent } from '../../shared/brand-logo/brand-logo.component';
import { LanguageService } from '../../services/language.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { ThemeService } from '../../services/theme.service';
import { twitchAvatarUrl } from '../../shared/utils/twitch-avatar.util';

interface TipLeaderboardEntry {
  rank: number;
  donor: string;
  amount: number;
  note: string;
}

interface TipPageMockConfig {
  streamerName?: string;
  currency?: string;
  messageLimit?: number;
}

const DEFAULT_CURRENCY = 'USD';
const DEFAULT_MESSAGE_LIMIT = 350;
const SUPPORTED_CURRENCIES = ['USD', 'EUR', 'GBP', 'CAD', 'AUD', 'MXN'] as const;
/** Public Twitch profile lookup — always production so tip works under ng serve too. */
const PROFILE_API = 'https://api.domdimabot.com';

function normalizeCurrency(value: string | undefined): string {
  if (!value) {
    return DEFAULT_CURRENCY;
  }

  const normalized = value.trim().toUpperCase();
  return SUPPORTED_CURRENCIES.includes(normalized as (typeof SUPPORTED_CURRENCIES)[number])
    ? normalized
    : DEFAULT_CURRENCY;
}

function normalizeMessageLimit(value: number | undefined): number {
  if (!Number.isFinite(value)) {
    return DEFAULT_MESSAGE_LIMIT;
  }

  const normalized = Math.floor(Number(value));
  return normalized > 0 ? normalized : DEFAULT_MESSAGE_LIMIT;
}

@Component({
  selector: 'app-tip-page',
  imports: [RouterLink, LucideAngularModule, BrandLogoComponent],
  templateUrl: './tip-page.component.html',
  styleUrl: './tip-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class TipPageComponent {
  private readonly route = inject(ActivatedRoute);
  private readonly analytics = inject(AnalyticsService);
  private readonly languageService = inject(LanguageService);
  private readonly themeService = inject(ThemeService);
  private readonly sessionAuth = inject(SessionAuthService);

  readonly userIcon = User;
  readonly walletIcon = Wallet;
  readonly messageIcon = MessageSquare;
  readonly trophyIcon = Trophy;
  readonly sparklesIcon = Sparkles;
  readonly heartIcon = Heart;
  readonly arrowRightIcon = ArrowRight;
  readonly moonIcon = Moon;
  readonly sunIcon = Sun;
  readonly chevronDownIcon = ChevronDown;
  readonly crownIcon = Crown;
  readonly coinsIcon = Coins;

  readonly presetAmounts = signal([5, 10, 20, 50, 100]);

  private readonly mockConfig = signal<TipPageMockConfig>({
    currency: undefined,
    messageLimit: undefined
  });

  private readonly userCurrency = signal<string | null>(null);
  private readonly twitchDisplayName = signal<string | null>(null);
  readonly profileImageUrl = signal<string | null>(null);
  readonly avatarBroken = signal(false);

  readonly routeStreamer = toSignal(
    this.route.paramMap.pipe(map((params) => params.get('streamer') ?? 'domdima')),
    { initialValue: this.route.snapshot.paramMap.get('streamer') ?? 'domdima' }
  );

  readonly streamerName = computed(() => {
    const configuredName = this.mockConfig().streamerName?.trim();
    if (configuredName) {
      return configuredName;
    }

    const fromTwitch = this.twitchDisplayName()?.trim();
    if (fromTwitch) {
      return fromTwitch;
    }

    const rawStreamer = decodeURIComponent(this.routeStreamer()).trim();
    if (!rawStreamer) {
      return 'DomDima';
    }

    return rawStreamer
      .split(/[-_\s]+/)
      .filter(Boolean)
      .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
      .join(' ');
  });

  readonly avatarLetter = computed(() => {
    const name = this.streamerName().trim();
    return name ? name.charAt(0).toUpperCase() : '?';
  });

  constructor() {
    effect(() => {
      const next = this.t('common.sliceAccessibility.defaultMessage');
      untracked(() => {
        if (this.message() === this.previousDefaultMessage) this.message.set(next);
        this.previousDefaultMessage = next;
      });
    });
    effect(() => {
      const login = this.routeStreamer();
      untracked(() => {
        void this.loadStreamerProfile(login);
      });
    });
  }

  readonly selectedCurrency = computed(() => {
    const userSelected = this.userCurrency();
    if (userSelected) {
      return normalizeCurrency(userSelected);
    }
    return normalizeCurrency(this.mockConfig().currency);
  });

  readonly messageLimit = computed(() => normalizeMessageLimit(this.mockConfig().messageLimit));

  readonly donorName = signal('');
  readonly donationAmount = signal('25.00');
  private previousDefaultMessage = this.t('common.sliceAccessibility.defaultMessage');
  readonly message = signal(this.previousDefaultMessage);

  readonly monthlyLeaderboard = computed<TipLeaderboardEntry[]>(() => {
    this.languageService.currentLanguage();
    return [
      { rank: 1, donor: 'PixelPulse', amount: 250, note: this.t('tip.mockNotes.one') },
      { rank: 2, donor: 'LunaByte', amount: 180, note: this.t('tip.mockNotes.two') },
      { rank: 3, donor: 'NoxWave', amount: 140, note: this.t('tip.mockNotes.three') },
      { rank: 4, donor: 'Cafiend', amount: 95, note: this.t('tip.mockNotes.four') },
      { rank: 5, donor: 'RetroNova', amount: 60, note: this.t('tip.mockNotes.five') }
    ];
  });

  readonly remainingCharacters = computed(() => this.messageLimit() - this.message().length);
  readonly donationPreview = computed(() => {
    const parsed = Number(this.donationAmount());
    return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
  });
  readonly monthlyTotal = computed(() =>
    this.monthlyLeaderboard().reduce((total, entry) => total + entry.amount, 0)
  );

  readonly allCurrencies = SUPPORTED_CURRENCIES;

  readonly isDarkMode = computed(() => this.themeService.isDarkMode());
  readonly languageLabel = computed(() =>
    this.languageService.currentLanguage() === 'en' ? 'EN' : 'ES'
  );

  t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  toggleTheme(): void {
    this.themeService.setTheme(this.themeService.isDarkMode() ? 'light' : 'dark');
  }

  toggleLanguage(): void {
    this.languageService.toggleLanguage();
  }

  loginWithTwitch(): void {
    this.analytics.capture('tip_login_clicked', {
      source: 'tip_page',
      target_streamer: this.routeStreamer()
    });
    this.analytics.capture('auth_started', {
      source: 'tip_page',
      target_streamer: this.routeStreamer()
    });
    this.sessionAuth.startTwitchLogin();
  }

  onAvatarError(): void {
    this.avatarBroken.set(true);
  }

  private async loadStreamerProfile(rawLogin: string): Promise<void> {
    const login = decodeURIComponent(rawLogin || '').trim().toLowerCase();
    this.twitchDisplayName.set(null);
    this.profileImageUrl.set(null);
    this.avatarBroken.set(false);

    if (!login) {
      return;
    }

    try {
      const response = await fetch(
        `${PROFILE_API}/users?username=${encodeURIComponent(login)}`
      );
      if (!response.ok) {
        return;
      }

      const body = (await response.json()) as {
        data?: {
          display_name?: string;
          profile_image_url?: string;
          username?: string;
        };
      };

      const data = body.data;
      if (!data) {
        return;
      }

      const displayName = data.display_name?.trim() || data.username?.trim() || null;
      if (displayName) {
        this.twitchDisplayName.set(displayName);
      }

      const imageUrl = data.profile_image_url?.trim();
      if (imageUrl) {
        // Drawn at 64 px: a 150×150 picture instead of Twitch's 300×300 original.
        this.profileImageUrl.set(twitchAvatarUrl(imageUrl, 64));
      }
    } catch {
      // keep letter fallback
    }
  }

  selectPreset(amount: number): void {
    this.donationAmount.set(amount.toFixed(2));
  }

  isPresetActive(amount: number): boolean {
    const current = this.donationAmount();
    return current === amount.toFixed(2) || current === String(amount);
  }

  updateCurrency(event: Event): void {
    const value = (event.target as HTMLSelectElement).value;
    this.userCurrency.set(normalizeCurrency(value));
  }

  updateDonorName(event: Event): void {
    this.donorName.set((event.target as HTMLInputElement).value);
  }

  updateDonationAmount(event: Event): void {
    const input = event.target as HTMLInputElement;
    let value = input.value.replace(/[^\d.]/g, '');

    const parts = value.split('.');
    if (parts.length > 2) {
      value = parts[0] + '.' + parts.slice(1).join('');
    }

    this.donationAmount.set(value);

    if (input.value !== value) {
      input.value = value;
    }
  }

  updateMessage(event: Event): void {
    const nextValue = (event.target as HTMLTextAreaElement).value;
    this.message.set(nextValue.slice(0, this.messageLimit()));
  }

  formatAmount(amount: number, currency = this.selectedCurrency()): string {
    try {
      return new Intl.NumberFormat(undefined, {
        style: 'currency',
        currency,
        maximumFractionDigits: 2
      }).format(amount);
    } catch {
      return new Intl.NumberFormat(undefined, {
        style: 'currency',
        currency: DEFAULT_CURRENCY,
        maximumFractionDigits: 2
      }).format(amount);
    }
  }
}
