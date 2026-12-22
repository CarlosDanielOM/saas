import { isPlatformBrowser } from '@angular/common';
import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, PLATFORM_ID, computed, effect, inject, signal, viewChild } from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { Subscription, firstValueFrom } from 'rxjs';

import { AccountApiService } from '../../services/account-api.service';
import { BillingService, RenewalReminderDays } from '../../services/billing.service';
import { forgetGrowthVisitor, setGrowthOptOut } from '../../services/growth-signals';
import {
  GrowthChoice,
  GrowthPreferences,
  GrowthPreferencesApiService,
  OPTIONAL_CHOICES,
  applyGrowthChoice,
  choicesLostWithoutAnalytics,
  isGrowthConflict,
  sameGrowthChoices
} from '../../services/growth-preferences';

import { LanguageService, SupportedLanguage } from '../../services/language.service';
import { ReplayConsentService } from '../../services/replay/replay-consent.service';
import { replayPrivacySignalOn } from '../../services/replay/replay-environment';
import { SessionAuthService } from '../../services/session-auth.service';
import { ThemePreference, ThemeService } from '../../services/theme.service';
import { ToastService } from '../../services/toast.service';
import { UpgradeService } from '../../services/upgrade.service';
import { LfIconComponent, LfIconName } from '../../shared/lf-icon/lf-icon.component';
import { getRouteParam, watchRouteParam } from '../../shared/utils/route-param.util';

interface ProfileShortcut {
  key: string;
  icon: LfIconName;
  path: string;
}

/** Danger zone actions. Both act on the signed-in account, never on a channel the user only helps on. */
export type DangerAction = 'reset' | 'delete';

type DataPrefsLoad = 'idle' | 'loading' | 'ready' | 'error';
type DataPrefsSaveIssue = 'conflict' | 'failed' | null;
type ReplayIssue = 'conflict' | 'failed' | 'offFailed' | null;

const SHORTCUTS: readonly ProfileShortcut[] = [
  { key: 'settings', icon: 'users', path: 'settings' },
  { key: 'usage', icon: 'trend', path: 'usage' },
  { key: 'credits', icon: 'zap', path: 'credits' },
  { key: 'modules', icon: 'grid', path: 'modules' }
];

@Component({
  selector: 'app-profile-page',
  templateUrl: './profile-page.component.html',
  styleUrl: './profile-page.component.css',
  imports: [RouterLink, LfIconComponent],
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: {
    '(document:keydown.escape)': 'closeDanger()'
  }
})
export class ProfilePageComponent {
  private readonly languageService = inject(LanguageService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly upgradeService = inject(UpgradeService);
  private readonly billingService = inject(BillingService);
  private readonly themeService = inject(ThemeService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly accountApi = inject(AccountApiService);
  private readonly toast = inject(ToastService);
  private readonly dangerDialog = viewChild<ElementRef<HTMLElement>>('dangerDialog');
  private readonly replayBlock = viewChild<ElementRef<HTMLElement>>('replayBlock');
  private readonly replayConsent = inject(ReplayConsentService);
  private dangerTrigger: HTMLElement | null = null;
  private readonly growthApi = inject(GrowthPreferencesApiService);
  private readonly destroyRef = inject(DestroyRef);
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));
  private dataOwner = '';
  private replayOwner = '';
  private dataPrefsRequest: Subscription | null = null;

  readonly shortcuts = SHORTCUTS;
  readonly language = this.languageService.currentLanguage;
  readonly theme = this.themeService.theme;
  readonly backPath = computed(() => ['/', (getRouteParam(this.route, 'streamer') ?? this.login()).trim().toLowerCase(), 'dashboard']);

  readonly isLoading = computed(() => this.sessionAuth.session() === null);
  readonly planTier = computed(() => {
    const tier = this.sessionAuth.session()?.appUser.plan_tier ?? 'free';
    if (tier === 'premium' || tier === 'pro') {
      return tier;
    }
    return 'free';
  });
  readonly showUpgradeCta = computed(() => this.planTier() !== 'pro');
  private readonly routeFragment = toSignal(this.route.fragment, { initialValue: this.route.snapshot.fragment });
  /** Also on Free when a billing email sent them here: after a failed payment the plan is Free until the card is fixed. */
  readonly canManageSubscription = computed(() => this.planTier() !== 'free' || this.routeFragment() === 'plan');
  readonly portalOpening = signal(false);
  readonly portalError = signal(false);
  readonly emailVisible = signal(false);

  readonly dangerAction = signal<DangerAction | null>(null);
  readonly dangerConfirmText = signal('');
  readonly dangerBusy = signal(false);
  readonly dangerError = signal(false);
  readonly dangerSubmitAttempted = signal(false);
  /** The user must type their own Twitch login (any case) before the final button works. */
  readonly dangerConfirmMatches = computed(
    () => !!this.login() && this.dangerConfirmText().trim().replace(/^@/, '').toLowerCase() === this.login()
  );

  readonly login = computed(() => (this.sessionAuth.session()?.twitchUser.login || '').trim().toLowerCase());

  // ----- Data preferences (owner's own account only; hidden on a channel the user only helps on)
  readonly optionalChoices = OPTIONAL_CHOICES;
  private readonly routeStreamer = toSignal(watchRouteParam(this.route, 'streamer'), {
    initialValue: getRouteParam(this.route, 'streamer')
  });
  /** True on the signed-in user's own channel URL, false in a delegated channel view. */
  readonly isOwnAccountView = computed(() => {
    const session = this.sessionAuth.session();
    if (!session) return false;
    const param = (this.routeStreamer() ?? '').trim().toLowerCase();
    if (!param) return true;
    const ownId = (session.appUser.twitch_user_id || session.twitchUser.id || '').trim().toLowerCase();
    return param === this.login() || (!!ownId && param === ownId);
  });
  readonly dataPrefsLoad = signal<DataPrefsLoad>('idle');
  readonly dataPrefsSaved = signal<GrowthPreferences | null>(null);
  readonly dataPrefsDraft = signal<GrowthPreferences | null>(null);
  readonly dataPrefsSaving = signal(false);
  readonly dataPrefsIssue = signal<DataPrefsSaveIssue>(null);
  /** Shown after a successful save until the next change. */
  readonly dataPrefsJustSaved = signal(false);
  readonly dataPrefsDirty = computed(() => {
    const saved = this.dataPrefsSaved();
    const draft = this.dataPrefsDraft();
    return !!saved && !!draft && !sameGrowthChoices(saved, draft);
  });
  /** The draft turns product statistics off while the saved choices still have dependents on. */
  readonly dataPrefsTurningOff = computed(() => {
    const saved = this.dataPrefsSaved();
    const draft = this.dataPrefsDraft();
    return (
      !!saved &&
      !!draft &&
      saved.product_analytics &&
      !draft.product_analytics &&
      (choicesLostWithoutAnalytics(saved).length > 0 || this.replayOn())
    );
  });
  /** Names of the saved choices (and replay) that turning product statistics off will switch off. */
  readonly dataPrefsLostNames = computed(() => {
    const saved = this.dataPrefsSaved();
    if (!saved) return '';
    const names = choicesLostWithoutAnalytics(saved).map((key) => this.t(`profile.data.choices.${key}.name`));
    if (this.replayOn()) names.push(this.t('profile.data.replay.name'));
    return names.join(', ');
  });

  // ----- Interaction replay (its own choice and version; saves as soon as it is switched)
  readonly replayState = this.replayConsent.state;
  /** What the server last said; off while unknown. */
  readonly replayOn = computed(() => this.replayState().pref?.enabled === true);
  readonly replayIssue = signal<ReplayIssue>(null);
  readonly replayPrivacySignal = signal(this.isBrowser && replayPrivacySignalOn());
  /** Turning on needs saved product statistics and no Do Not Track / GPC. Turning off always works. */
  readonly replayLockReason = computed<'analytics' | 'privacy' | null>(() => {
    if (this.replayOn()) return null;
    if (this.replayPrivacySignal()) return 'privacy';
    return this.dataPrefsSaved()?.product_analytics ? null : 'analytics';
  });
  readonly replaySwitchDisabled = computed(() => {
    const state = this.replayState();
    if (state.status !== 'ready') return true;
    return this.replayLockReason() !== null;
  });
  readonly replayStatus = computed(() => {
    const state = this.replayState();
    if (state.saving) return this.t('profile.data.saving');
    if (state.status === 'idle' || state.status === 'loading') return this.t('profile.data.replay.loading');
    if (state.status === 'error') return '';
    return this.t(this.replayOn() ? 'profile.data.replay.on' : 'profile.data.replay.off');
  });
  private scrolledTo: string | null = null;

  // ----- Renewal reminder email (saves as soon as a choice is made)
  private readonly planBlock = viewChild<ElementRef<HTMLElement>>('planBlock');
  private readonly reminderBlock = viewChild<ElementRef<HTMLElement>>('reminderBlock');
  readonly reminderOptions: readonly RenewalReminderDays[] = [3, 2, 1];
  readonly reminderDays = signal<RenewalReminderDays | null>(null);
  readonly reminderSaving = signal(false);
  readonly reminderSaved = signal(false);
  readonly reminderIssue = signal<'loadError' | 'saveError' | null>(null);
  readonly reminderLoading = computed(() => this.reminderDays() === null && !this.reminderIssue());
  readonly showReminderChoice = computed(() => this.isOwnAccountView() && this.planTier() !== 'free');
  private reminderOwner = '';
  readonly dataPrefsSummary = computed(() => {
    const saved = this.dataPrefsSaved();
    if (!saved) return '';
    if (!saved.product_analytics) return this.t('profile.data.summaryOff');
    const optionalOn = OPTIONAL_CHOICES.filter((key) => saved[key]).length;
    return this.t(saved.wrapped ? 'profile.data.summaryOnRecap' : 'profile.data.summaryOn', {
      count: optionalOn,
      total: OPTIONAL_CHOICES.length
    });
  });
  readonly displayName = computed(() => {
    const session = this.sessionAuth.session();
    return (
      session?.twitchUser.display_name ||
      session?.appUser.name ||
      session?.twitchUser.login ||
      '—'
    );
  });
  readonly email = computed(
    () => this.sessionAuth.session()?.twitchUser.email || this.sessionAuth.session()?.appUser.email || ''
  );
  readonly maskedEmail = computed(() => {
    const value = this.email().trim();
    if (!value) {
      return '';
    }
    const at = value.indexOf('@');
    if (at <= 0) {
      return '••••••••';
    }
    const local = value.slice(0, at);
    const domain = value.slice(at + 1);
    const localMask = local.length <= 2 ? '••' : `${local[0]}${'•'.repeat(Math.min(local.length - 1, 8))}`;
    const domainParts = domain.split('.');
    const domainMask = domainParts
      .map((part, index) => {
        if (!part) return part;
        if (index === domainParts.length - 1) return part;
        return `${part[0] ?? ''}•••`;
      })
      .join('.');
    return `${localMask}@${domainMask}`;
  });
  readonly emailDisplay = computed(() => {
    if (!this.email()) {
      return this.t('common.notAvailable');
    }
    return this.emailVisible() ? this.email() : this.maskedEmail();
  });
  readonly avatarUrl = computed(() => this.sessionAuth.session()?.twitchUser.profile_image_url || null);
  readonly initials = computed(() => {
    const name = this.displayName().trim();
    if (!name || name === '—') {
      return '?';
    }
    return name.slice(0, 1).toUpperCase();
  });

  constructor() {
    effect(() => {
      const dialog = this.dangerDialog();
      if (dialog) queueMicrotask(() => dialog.nativeElement.focus());
    });
    // Load the owner's data preferences once their own account page is showing.
    effect(() => {
      const owner = this.sessionAuth.session()?.twitchUser.id ?? '';
      if (owner !== this.dataOwner) {
        // A sign-in in another tab can replace the account without unmounting this page.
        this.dataOwner = owner;
        this.dataPrefsRequest?.unsubscribe();
        this.dataPrefsSaved.set(null);
        this.dataPrefsDraft.set(null);
        this.dataPrefsJustSaved.set(false);
        this.dataPrefsSaving.set(false);
        this.dataPrefsLoad.set('idle');
      }
      if (this.isBrowser && this.isOwnAccountView() && this.dataPrefsLoad() === 'idle') {
        queueMicrotask(() => this.loadDataPrefs());
      }
    });
    // The replay choice is cached per account for the whole tab; this asks only if it is unknown.
    effect(() => {
      const owner = this.sessionAuth.session()?.twitchUser.id ?? '';
      if (owner !== this.replayOwner) {
        this.replayOwner = owner;
        this.replayIssue.set(null);
      }
      const replay = this.replayState();
      if (this.isBrowser && owner && this.isOwnAccountView() && (replay.status === 'idle' || replay.owner !== owner)) {
        queueMicrotask(() => {
          if (!this.destroyRef.destroyed && owner === this.replayConsent.currentOwner()) this.replayConsent.ensure(owner.trim());
        });
      }
    });
    effect(() => {
      const owner = this.sessionAuth.session()?.twitchUser.id ?? '';
      if (!this.isBrowser || !owner || !this.showReminderChoice() || owner === this.reminderOwner) return;
      this.reminderOwner = owner;
      queueMicrotask(() => void this.loadReminder());
    });
    // Links from billing emails and the navbar's "Replay settings" land on their block.
    effect(() => {
      const fragment = this.routeFragment();
      const block =
        fragment === 'replay-preference' ? this.replayBlock()
        : fragment === 'renewal-reminder' ? this.reminderBlock()
        : fragment === 'plan' ? this.planBlock()
        : undefined;
      if (!block || this.scrolledTo === fragment) return;
      this.scrolledTo = fragment;
      queueMicrotask(() => block.nativeElement.scrollIntoView({ block: 'start' }));
    });
    this.destroyRef.onDestroy(() => this.dataPrefsRequest?.unsubscribe());
  }

  async loadReminder(): Promise<void> {
    const owner = this.reminderOwner;
    this.reminderIssue.set(null);
    this.reminderDays.set(null);
    this.reminderSaved.set(false);
    try {
      const { data } = await firstValueFrom(this.billingService.getEmailPreferences());
      if (!data) throw new Error('Missing preferences');
      if (owner === this.reminderOwner) this.reminderDays.set(data.renewalReminderDays);
    } catch {
      if (owner === this.reminderOwner) this.reminderIssue.set('loadError');
    }
  }

  /** The newest choice wins: one save runs at a time and picks up a change made meanwhile. */
  async setReminderDays(days: RenewalReminderDays): Promise<void> {
    const before = this.reminderDays();
    this.reminderDays.set(days);
    this.reminderSaved.set(false);
    this.reminderIssue.set(null);
    if (this.reminderSaving()) return;
    const owner = this.reminderOwner;
    let stored = before;
    this.reminderSaving.set(true);
    try {
      while (owner === this.reminderOwner && stored !== this.reminderDays()) {
        const wanted = this.reminderDays()!;
        await firstValueFrom(this.billingService.saveEmailPreferences({ renewalReminderDays: wanted }));
        stored = wanted;
      }
      if (owner === this.reminderOwner) this.reminderSaved.set(true);
    } catch {
      if (owner === this.reminderOwner) {
        this.reminderDays.set(stored);
        this.reminderIssue.set('saveError');
        // Keyboard focus goes back with the choice.
        const radios = [...(this.reminderBlock()?.nativeElement.querySelectorAll('input') ?? [])];
        if (radios.some((radio) => radio.matches(':focus'))) radios[this.reminderOptions.indexOf(stored!)]?.focus();
      }
    } finally {
      this.reminderSaving.set(false);
    }
  }

  loadDataPrefs(): void {
    if (!this.isOwnAccountView() || this.dataPrefsLoad() === 'loading') return;
    this.dataPrefsRequest?.unsubscribe();
    this.dataPrefsIssue.set(null);
    this.dataPrefsLoad.set('loading');
    this.dataPrefsRequest = this.growthApi
      .get()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (prefs) => {
          this.acceptDataPrefs(prefs);
          this.dataPrefsLoad.set('ready');
        },
        error: () => this.dataPrefsLoad.set('error')
      });
  }

  /** Whether a dependent switch is locked because product statistics are off in the draft. */
  dataChoiceLocked(choice: GrowthChoice): boolean {
    return choice !== 'product_analytics' && !this.dataPrefsDraft()?.product_analytics;
  }

  onDataChoice(choice: GrowthChoice, event: Event): void {
    const draft = this.dataPrefsDraft();
    const input = event.target as HTMLInputElement;
    if (!draft || this.dataPrefsSaving()) {
      if (draft) input.checked = draft[choice];
      return;
    }
    const next = applyGrowthChoice(draft, choice, input.checked);
    // A locked dependent cannot turn on: keep the control in step with the draft.
    input.checked = next[choice];
    this.dataPrefsDraft.set(next);
    this.dataPrefsJustSaved.set(false);
    if (this.dataPrefsIssue() === 'failed') this.dataPrefsIssue.set(null);
  }

  discardDataPrefs(): void {
    const saved = this.dataPrefsSaved();
    if (!saved || this.dataPrefsSaving()) return;
    this.dataPrefsDraft.set({ ...saved });
    this.dataPrefsIssue.set(null);
  }

  async saveDataPrefs(): Promise<void> {
    const draft = this.dataPrefsDraft();
    const owner = this.dataOwner;
    const stillOwner = () => owner === this.sessionAuth.session()?.twitchUser.id && !this.destroyRef.destroyed;
    if (!draft || !stillOwner() || !this.isOwnAccountView() || this.dataPrefsSaving() || !this.dataPrefsDirty()) return;
    this.dataPrefsSaving.set(true);
    this.dataPrefsIssue.set(null);
    this.dataPrefsJustSaved.set(false);
    // Product statistics off also turns replay off on the server (and deletes its recordings):
    // stop recording in every tab first, then reload the replay choice once it is saved.
    const analyticsOff = !!this.dataPrefsSaved()?.product_analytics && !draft.product_analytics;
    if (analyticsOff) this.replayConsent.stopLocally();
    try {
      const saved = await firstValueFrom(this.growthApi.put(draft));
      if (!stillOwner()) return;
      this.acceptDataPrefs(saved);
      this.dataPrefsJustSaved.set(true);
      if (analyticsOff && !saved.product_analytics) this.replayConsent.serverChanged();
    } catch (error) {
      if (!stillOwner()) return;
      if (isGrowthConflict(error)) {
        // Someone saved first (another tab or device): show their choices, never overwrite them.
        this.dataPrefsIssue.set('conflict');
        try {
          const latest = await firstValueFrom(this.growthApi.get());
          if (stillOwner()) this.acceptDataPrefs(latest);
        } catch {
          if (stillOwner()) this.dataPrefsLoad.set('error');
        }
      } else {
        this.dataPrefsIssue.set('failed');
      }
    } finally {
      if (stillOwner()) this.dataPrefsSaving.set(false);
    }
  }

  loadReplay(): void {
    this.replayIssue.set(null);
    this.replayConsent.load();
  }

  async onReplayChoice(event: Event): Promise<void> {
    const input = event.target as HTMLInputElement;
    const wanted = input.checked;
    const state = this.replayState();
    // Keep the control on what the server said until it answers.
    input.checked = this.replayOn();
    if (state.saving || state.status !== 'ready' || !this.isOwnAccountView() || wanted === this.replayOn()) return;
    if (wanted && this.replayLockReason() !== null) return;
    this.replayIssue.set(null);
    const result = await this.replayConsent.setEnabled(wanted);
    if (result === 'conflict') this.replayIssue.set('conflict');
    else if (result === 'failed') this.replayIssue.set(wanted ? 'failed' : 'offFailed');
    input.checked = this.replayOn();
  }

  private acceptDataPrefs(prefs: GrowthPreferences): void {
    this.dataPrefsSaved.set(prefs);
    this.dataPrefsDraft.set({ ...prefs });
    // Keep this browser's anonymous signals in step with the owner's choice (growth only).
    setGrowthOptOut(!prefs.product_analytics);
  }

  t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  planTierLabel(): string {
    const tier = this.planTier();
    if (tier === 'pro') {
      return this.t('navbar.planPro');
    }
    if (tier === 'premium') {
      return this.t('navbar.planPremium');
    }
    return this.t('navbar.planFree');
  }

  upgradeCtaLabel(): string {
    return this.planTier() === 'free'
      ? this.t('profile.subscription.upgradeCta')
      : this.t('profile.subscription.upgradeToProCta');
  }

  planUntilLabel(): string | null {
    const until = this.sessionAuth.session()?.appUser.plan_tier_until;
    if (!until) {
      return null;
    }
    const date = new Date(until);
    if (Number.isNaN(date.getTime())) {
      return null;
    }
    return this.t('profile.meta.planUntil', {
      date: date.toLocaleDateString(this.languageService.currentLanguage() === 'es' ? 'es' : 'en', {
        year: 'numeric',
        month: 'short',
        day: 'numeric'
      })
    });
  }

  toggleEmailVisibility(): void {
    if (!this.email()) {
      return;
    }
    this.emailVisible.update((visible) => !visible);
  }

  shortcutPath(shortcut: ProfileShortcut): string[] {
    return ['/', this.login(), shortcut.path];
  }

  setLanguage(language: SupportedLanguage): void {
    this.languageService.setLanguage(language);
  }

  setTheme(theme: ThemePreference): void {
    this.themeService.setTheme(theme);
  }

  onUpgradeClick(): void {
    void this.upgradeService.promptUpgradeForAnyPlan('profile_page');
  }

  async openBillingPortal(): Promise<void> {
    if (this.portalOpening()) {
      return;
    }
    this.portalOpening.set(true);
    this.portalError.set(false);
    try {
      const response = await firstValueFrom(
        this.billingService.createPortalSession({
          returnUrl: `${window.location.origin}${window.location.pathname}`
        })
      );
      if (response.error || !response.data?.url) {
        throw new Error(response.message || 'Missing portal URL');
      }
      window.location.assign(response.data.url);
    } catch {
      this.portalError.set(true);
      this.portalOpening.set(false);
    }
  }

  openDanger(action: DangerAction, event: Event): void {
    this.dangerTrigger = event.currentTarget instanceof HTMLElement ? event.currentTarget : null;
    this.dangerConfirmText.set('');
    this.dangerError.set(false);
    this.dangerSubmitAttempted.set(false);
    this.dangerAction.set(action);
  }

  closeDanger(): void {
    if (!this.dangerAction() || this.dangerBusy()) {
      return;
    }
    this.dangerAction.set(null);
    const trigger = this.dangerTrigger;
    this.dangerTrigger = null;
    if (trigger) queueMicrotask(() => trigger.focus());
  }

  onDangerInput(event: Event): void {
    this.dangerConfirmText.set((event.target as HTMLInputElement).value);
    this.dangerError.set(false);
  }

  async confirmDanger(): Promise<void> {
    const action = this.dangerAction();
    if (!action || this.dangerBusy()) {
      return;
    }
    this.dangerSubmitAttempted.set(true);
    if (!this.dangerConfirmMatches()) {
      return;
    }

    this.dangerBusy.set(true);
    this.dangerError.set(false);
    try {
      const request = action === 'reset' ? this.accountApi.factoryReset() : this.accountApi.deleteAccount();
      const response = await firstValueFrom(request);
      if (response.error) {
        throw new Error(response.message || 'Account action failed');
      }
    } catch {
      this.dangerBusy.set(false);
      this.dangerError.set(true);
      return;
    }

    this.dangerBusy.set(false);
    if (action === 'reset') {
      this.dangerAction.set(null);
      this.dangerTrigger = null;
      this.toast.success(this.t('profile.danger.reset.doneTitle'), this.t('profile.danger.reset.doneCopy'));
      return;
    }

    this.dangerAction.set(null);
    this.dangerTrigger = null;
    this.sessionAuth.clearSession();
    forgetGrowthVisitor();
    this.toast.success(this.t('profile.danger.delete.doneTitle'), this.t('profile.danger.delete.doneCopy'));
    // The login page is the only signed-out page that shows toasts.
    void this.router.navigateByUrl('/login');
  }
}
