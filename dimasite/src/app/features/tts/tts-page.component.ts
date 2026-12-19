import { Command } from '../../models/command.model';
import { CommandsApiService } from '../../services/commands-api.service';
import { CommandModalComponent, CommandModalSavePayload } from '../commands/command-modal.component';
import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { toObservable, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { FormControl, ReactiveFormsModule, Validators } from '@angular/forms';
import { catchError, distinctUntilChanged, firstValueFrom, map, of, shareReplay, startWith, switchMap } from 'rxjs';

import {
  EXPRESSIVE_TTS_TAGS,
  EXPRESSIVE_TTS_TAG_GROUPS,
  type ExpressiveTtsTag,
  type FishVoice,
  type FishVoiceFavorite,
  type QualityVoiceDefinition,
  type StandardGender,
  type TtsProvider,
  type TtsRole,
  type TtsSettings,
  type TtsStatus,
  DEFAULT_QUALITY_BRAND,
  DEFAULT_QUALITY_GENDER,
  DEFAULT_STANDARD_GENDER,
  FEATURED_QUALITY_VOICES,
  FEATURED_STANDARD_VOICES,
  qualityVoiceFor,
  qualityVoiceName,
  standardVoiceFor,
  standardVoiceName
} from '../../models/tts-settings.model';
import { BotAccessService } from '../../services/bot-access.service';
import { LanguageService } from '../../services/language.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { ToastService } from '../../services/toast.service';
import { TtsSettingsApiService } from '../../services/tts-settings-api.service';
import { TtsVoicePreviewComponent } from './tts-voice-preview.component';
import { FishVoiceBrowserComponent } from './fish-voice-browser.component';
import { getRouteParam } from '../../shared/utils/route-param.util';
import { LfIconComponent } from '../../shared/lf-icon/lf-icon.component';

interface ChannelResolutionState {
  streamer: string;
  channelID: string | null;
  status: 'idle' | 'loading' | 'resolved';
}

interface VoiceOption {
  value: string;
  label: string;
  isSavedValue?: boolean;
}

type TtsLanguage = 'en' | 'es';
type TtsFilterKey = 'skipEmotes' | 'stripLinks' | 'normalizeWhitespace';

const FISH_VOICE_OPTIONS: VoiceOption[] = [
  { value: 'carlos_bodoque', label: 'Carlos Bodoque' },
  { value: 'gojo', label: 'Gojo' },
  { value: 'rias_gremory', label: 'Rias Gremory' },
  { value: 'toji_fushiguro', label: 'Toji Fushiguro' }
];

function mergeCurrentOption(options: VoiceOption[], currentValue: string | null | undefined, label: string): VoiceOption[] {
  const normalizedValue = typeof currentValue === 'string' ? currentValue.trim() : '';
  if (!normalizedValue || options.some((option) => option.value === normalizedValue)) {
    return options;
  }

  return [{ value: normalizedValue, label, isSavedValue: true }, ...options];
}

@Component({
  selector: 'app-tts-page',
  imports: [CommandModalComponent, RouterLink, ReactiveFormsModule, FishVoiceBrowserComponent, TtsVoicePreviewComponent, LfIconComponent],
  templateUrl: './tts-page.component.html',
  styleUrl: './tts-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class TtsPageComponent {
  private readonly route = inject(ActivatedRoute);
  private readonly languageService = inject(LanguageService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly ttsSettingsApi = inject(TtsSettingsApiService);
  private readonly toastService = inject(ToastService);

  private readonly commandsApi = inject(CommandsApiService);
  private readonly botAccess = inject(BotAccessService);
  readonly commands = signal<Command[]>([]);
  readonly speechCommand = computed(() => this.commands().find(command => ['speach', 'speech'].includes(command.func)) ?? null);
  /**
   * The owner hasn't given full access, so the built-in TTS command doesn't exist yet. TTS still works with
   * their own command (bot in chat + speech link in OBS), so point them there instead of "no command found".
   */
  readonly ttsSetupMode = computed(() => this.botAccess.needsFullAccess(this.channelID()));
  /** A command they made themselves that speaks, e.g. `!tts` with `$(tts $(user) says: &t)`. */
  readonly ownTtsCommand = computed(() => this.commands().find(command => /\$\(tts[\s.)]/.test(command.message || '')) ?? null);
  readonly showMakeTtsCommand = computed(() =>
    this.ttsSetupMode() && !this.speechCommand() && !this.ownTtsCommand() && this.canManageSpeechCommand());
  /** Opens a ready-to-save `!tts` draft on the Commands page (nothing is saved until they save). */
  readonly ttsCommandPrefill = computed(() => {
    this.languageService.currentLanguage();
    return {
      new: 'command',
      cmd: 'tts',
      name: this.t('featureAccess.ttsCommand.name'),
      message: this.t('featureAccess.ttsCommand.message'),
      description: this.t('featureAccess.ttsCommand.description')
    };
  });
  readonly commandEditorOpen = signal(false);
  readonly commandSaving = signal(false);
  readonly commandsPath = computed(() => ['/', this.streamer(), 'commands']);

  async openCommandEditor(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || !this.canManageSpeechCommand()) return;
    await this.loadSpeechCommand(channelID);
    if (this.speechCommand()) this.commandEditorOpen.set(true);
  }

  private async loadSpeechCommand(channelID: string): Promise<void> {
    const commands: Command[] = [];
    for (let skip = 0; ; skip += 100) {
      const page = await firstValueFrom(this.commandsApi.getCommands(channelID, { skip, limit: 100, skipCache: true }));
      commands.push(...page);
      if (page.length < 100) break;
    }
    if (this.channelID() === channelID) this.commands.set(commands);
  }

  async saveSpeechCommand(payload: CommandModalSavePayload): Promise<void> {
    const command = this.speechCommand();
    const channelID = this.channelID();
    if (!command || !channelID || !this.canManageSpeechCommand() || this.commandSaving()) return;
    this.commandSaving.set(true);
    try {
      const { name, cmd, message, description, cooldown, userLevel, userLevelName, enabled } = payload.command;
      const saved = await firstValueFrom(this.commandsApi.updateCommand(channelID, command._id || command.id,
        { name, cmd, message, description, cooldown, userLevel, userLevelName, enabled }));
      if (!saved) throw new Error(this.t('commands.toast.saveErrorMessage'));
      if (this.channelID() !== channelID) return;
      this.commands.update(commands => commands.map(item => (item._id || item.id) === (command._id || command.id) ? saved : item));
      this.commandEditorOpen.set(false);
      this.toastService.success(this.t('commands.toast.savedTitle'), this.t('commands.toast.savedMessage'));
    } catch (error) {
      this.toastService.error(this.t('commands.toast.saveErrorTitle'), error instanceof Error ? error.message : this.t('commands.toast.saveErrorMessage'));
    } finally {
      this.commandSaving.set(false);
    }
  }

  readonly urlCopied = signal(false);
  readonly voiceBrowserOpen = signal(false);
  readonly fishFavorites = signal<FishVoiceFavorite[]>([]);
  readonly favoriteSavingId = signal<string | null>(null);
  readonly editingFavoriteId = signal<string | null>(null);
  readonly favoriteAliasError = signal<string | null>(null);
  readonly favoriteAliasControl = new FormControl('', {
    nonNullable: true,
    validators: [Validators.required, Validators.pattern(/^[a-z][a-z0-9_]{0,39}$/i)]
  });
  private readonly discoveredVoiceNames = signal<Record<string, string>>({});
  readonly expressiveTags = EXPRESSIVE_TTS_TAGS;
  readonly expressiveTagGroups = Object.entries(EXPRESSIVE_TTS_TAG_GROUPS).map(([key, tags]) => ({ key, tags: tags as readonly ExpressiveTtsTag[] }));
  readonly expressiveTagsEnabledCount = computed(() =>
    this.expressiveTags.filter(tag => this.ttsSettings()?.filters.expressiveTags[tag]).length
  );
  readonly ttsSettings = signal<TtsSettings | null>(null);
  readonly initialTtsSettings = signal<TtsSettings | null>(null);
  readonly ttsRole = signal<TtsRole>('none');
  readonly ttsLoading = signal(false);
  /** Where the speech URL is open right now (refreshed every 10 s while this page is visible). */
  readonly ttsStatus = signal<TtsStatus | null>(null);
  readonly ttsStatusFailed = signal(false);
  /** Plain-language answer to "will TTS play?", plus what to fix. */
  readonly outputReport = computed(() => {
    this.languageService.currentLanguage();
    const outputs = this.ttsStatus()?.outputs;
    if (!outputs) return null;
    const count = (key: string, value: number) => this.t(`modules.tts.outputs.${key}${value === 1 ? 'One' : 'Many'}`, { count: value });
    const problems: string[] = [];
    if (outputs.hidden) problems.push(count('hidden', outputs.hidden));
    if (outputs.blocked) problems.push(count('blocked', outputs.blocked));
    if (outputs.failing) problems.push(count('failing', outputs.failing) + (outputs.total === 1 ? ` ${this.t('modules.tts.outputs.refreshHint')}` : ''));
    const notes: string[] = [];
    if (outputs.unknown) notes.push(count('unknown', outputs.unknown));
    if (outputs.total > 1 && outputs.mode === 'one') notes.push(this.t('modules.tts.outputs.duplicateHint'));
    const headline = !outputs.total ? this.t('modules.tts.outputs.none')
      : outputs.total === 1 ? this.t(outputs.playable ? 'modules.tts.outputs.oneReady' : 'modules.tts.outputs.oneProblem')
      : !outputs.playable ? this.t('modules.tts.outputs.manyNone', { count: outputs.total })
      : this.t(outputs.mode === 'all' ? 'modules.tts.outputs.manyAll' : 'modules.tts.outputs.manyOne', { count: outputs.total, playable: outputs.playable });
    return { tone: !outputs.total || !outputs.playable ? 'warn' : problems.length ? 'mixed' : 'ok', headline, problems, notes };
  });
  readonly ttsSaving = signal(false);
  readonly ttsErrorMessage = signal<string | null>(null);

  private readonly streamerParam$ = this.route.paramMap.pipe(
    map(() => (getRouteParam(this.route, 'streamer') ?? '').trim().toLowerCase()),
    distinctUntilChanged(),
    shareReplay({ bufferSize: 1, refCount: true })
  );

  private readonly channelID$ = this.streamerParam$.pipe(
    switchMap((streamer) => {
      if (!streamer) {
        return of<ChannelResolutionState>({ streamer, channelID: null, status: 'idle' });
      }

      return this.sessionAuth.resolveChannelID(streamer).pipe(
        map((channelID) => ({ streamer, channelID, status: 'resolved' as const })),
        startWith({ streamer, channelID: null, status: 'loading' as const })
      );
    }),
    shareReplay({ bufferSize: 1, refCount: true })
  );

  readonly streamer = toSignal(this.streamerParam$, {
    initialValue: (getRouteParam(this.route, 'streamer') ?? '').trim().toLowerCase()
  });
  readonly channelResolution = toSignal(this.channelID$, {
    initialValue: {
      streamer: (getRouteParam(this.route, 'streamer') ?? '').trim().toLowerCase(),
      channelID: null,
      status: 'loading'
    } satisfies ChannelResolutionState
  });

  readonly channelID = computed(() => this.channelResolution().channelID);
  private readonly commandManageAccess = toSignal(toObservable(this.channelID).pipe(
    switchMap((channelID) => channelID
      ? this.sessionAuth.checkPermission(channelID, 'commands:manage').pipe(
          map((allowed) => ({ channelID, allowed })),
          catchError(() => of({ channelID, allowed: false }))
        )
      : of({ channelID: null, allowed: false }))
  ), { initialValue: { channelID: null as string | null, allowed: false } });
  readonly canManageSpeechCommand = computed(() => this.commandManageAccess().channelID === this.channelID() && this.commandManageAccess().allowed);
  private readonly commandViewAccess = toSignal(toObservable(this.channelID).pipe(
    switchMap((channelID) => channelID
      ? this.sessionAuth.checkPermission(channelID, 'commands:view').pipe(
          map((allowed) => ({ channelID, allowed })),
          catchError(() => of({ channelID, allowed: false }))
        )
      : of({ channelID: null, allowed: false }))
  ), { initialValue: { channelID: null as string | null, allowed: false } });
  readonly canViewSpeechCommand = computed(() => this.commandViewAccess().channelID === this.channelID() && this.commandViewAccess().allowed);
  readonly modulePath = computed(() => {
    const streamer = this.streamer();
    return streamer ? ['/', streamer, 'modules'] : ['/'];
  });
  readonly session = this.sessionAuth.session;
  readonly ownerChannelID = computed(() => this.session()?.appUser.twitch_user_id ?? '');
  readonly ownerLogin = computed(() => (this.session()?.twitchUser.login || '').trim().toLowerCase());
  readonly isOwnerView = computed(() => {
    const streamer = this.streamer();
    const channelID = this.channelID();

    return Boolean(streamer && this.ownerLogin() === streamer) || Boolean(channelID && channelID === this.ownerChannelID());
  });
  readonly hasTtsSettings = computed(() => this.ttsSettings() !== null);
  readonly ttsReadOnly = computed(() => this.ttsRole() !== 'owner' && this.ttsRole() !== 'manager');
  readonly ttsDirty = computed(
    () => this.serializeTtsSettings(this.ttsSettings()) !== this.serializeTtsSettings(this.initialTtsSettings())
  );
  readonly speechApiUrl = computed(() => {
    const channelID = this.channelID();
    return channelID ? `https://api.domdimabot.com/speech/${channelID}` : '';
  });
  readonly planTier = computed(() => this.sessionAuth.getPlanTierForStreamer(this.streamer()));
  readonly isPremiumOrPro = computed(() => {
    const planTier = this.planTier();
    return planTier === 'premium' || planTier === 'pro';
  });

  readonly isPro = computed(() => {
    const planTier = this.planTier();
    return planTier === 'pro';
  });


  /** Every Standard voice id (from the API) and the Female / Male pick per language. */
  readonly kokoroVoiceOptions = signal<string[]>([]);
  readonly featuredVoices = signal(FEATURED_STANDARD_VOICES);
  /** Quality voice catalog, featured picks, and current brand (from the API). */
  readonly qualityBrand = signal<string>(DEFAULT_QUALITY_BRAND);
  readonly qualityVoiceOptions = signal<QualityVoiceDefinition[]>([]);
  readonly featuredQualityVoices = signal(FEATURED_QUALITY_VOICES);
  /** The Standard voice each language speaks with right now (also before saving). */
  readonly standardVoices = computed(() => {
    const settings = this.ttsSettings();
    const gender = settings?.voices.gender ?? DEFAULT_STANDARD_GENDER;
    const override = settings?.voices.override ?? null;
    const language = settings?.defaultLanguage ?? 'es';
    return {
      en: standardVoiceFor('en', gender, override, language, this.featuredVoices()),
      es: standardVoiceFor('es', gender, override, language, this.featuredVoices())
    };
  });
  /** The Quality voice each language speaks with right now (also before saving). */
  readonly qualityVoices = computed(() => {
    const settings = this.ttsSettings();
    const gender = settings?.voices.qualityGender ?? DEFAULT_QUALITY_GENDER;
    const override = settings?.voices.qualityOverride ?? null;
    const language = settings?.defaultLanguage ?? 'es';
    return {
      en: qualityVoiceFor('en', gender, override, language, this.featuredQualityVoices(), this.qualityVoiceOptions()),
      es: qualityVoiceFor('es', gender, override, language, this.featuredQualityVoices(), this.qualityVoiceOptions())
    };
  });
  /** Female / Male choices with the voice each one is in the channel's default language. */
  readonly genderOptions = computed(() => {
    const language = this.ttsSettings()?.defaultLanguage ?? 'es';
    return (['female', 'male'] as const).map(gender => ({
      gender, label: this.t(`modules.tts.standard.${gender}`), voice: standardVoiceName(this.featuredVoices()[language][gender])
    }));
  });
  /** Female / Male choices for Quality voices in the channel's default language. */
  readonly qualityGenderOptions = computed(() => {
    const language = this.ttsSettings()?.defaultLanguage ?? 'es';
    const catalog = this.qualityVoiceOptions();
    return (['female', 'male'] as const).map(gender => ({
      gender, label: this.t(`modules.tts.standard.${gender}`), voice: qualityVoiceName(this.featuredQualityVoices()[language][gender], catalog)
    }));
  });
  readonly showCloneSettings = computed(() => this.ttsSettings()?.provider === 'fish');
  readonly cloneDefaultVoiceOptions = computed(() => {
    const current = this.ttsSettings()?.voices.cloneDefault;
    const favorites = this.fishFavorites().filter(favorite => !FISH_VOICE_OPTIONS.some(option => option.value === favorite.id))
      .map(favorite => ({ value: favorite.id, label: `★ ${favorite.name}` }));
    return mergeCurrentOption([...FISH_VOICE_OPTIONS, ...favorites], current,
      this.discoveredVoiceNames()[current ?? ''] || this.t('modules.tts.fields.savedValueOption', { value: current ?? '' }));
  });
  readonly currentCloneDefaultVoiceLabel = computed(() => {
    const settings = this.ttsSettings();
    const voiceName = settings?.voices.cloneDefault;
    if (!voiceName) return 'Gojo';
    const found = FISH_VOICE_OPTIONS.find((v) => v.value === voiceName);
    const favorite = this.fishFavorites().find(item => item.id === voiceName || item.alias === voiceName);
    return found?.label ?? favorite?.name ?? this.discoveredVoiceNames()[voiceName] ?? voiceName;
  });
  /** Standard voice ids encode language + gender (e.g. ef_dora = Spanish, female); group them so streamers pick by language. */
  readonly kokoroVoiceGroups = computed(() => {
    const current = this.ttsSettings()?.voices.override;
    const ids = !current || this.kokoroVoiceOptions().includes(current) ? this.kokoroVoiceOptions() : [current, ...this.kokoroVoiceOptions()];
    const preferred = this.ttsSettings()?.defaultLanguage === 'en' ? ['a', 'b', 'e'] : ['e', 'a', 'b'];
    const order = [...preferred, 'f', 'i', 'p', 'h', 'j', 'z'];
    const groups = new Map<string, { id: string; label: string }[]>();
    for (const id of ids) {
      const code = order.includes(id[0]) && id[2] === '_' ? id[0] : '?';
      groups.set(code, [...(groups.get(code) ?? []), { id, label: this.kokoroVoiceLabel(id) }]);
    }
    return [...groups.entries()]
      .sort(([a], [b]) => (order.indexOf(a) + 100) % 100 - (order.indexOf(b) + 100) % 100)
      .map(([code, voices]) => ({ code, label: this.t(`modules.tts.kokoro.languages.${code}`), voices }));
  });
  readonly qualityVoiceGroups = computed(() => {
    const catalog = this.qualityVoiceOptions();
    const current = this.ttsSettings()?.voices.qualityOverride;
    const items = current && !catalog.some(v => v.id === current)
      ? [{ id: current, name: qualityVoiceName(current), language: '?', gender: 'male' as const }, ...catalog]
      : catalog;
    const preferred = this.ttsSettings()?.defaultLanguage === 'en' ? ['en', 'es'] : ['es', 'en'];
    const order = [...preferred, 'pt', 'fr', 'it', 'de', 'ja', 'ko'];
    const groups = new Map<string, { id: string; label: string }[]>();
    for (const voice of items) {
      const code = order.includes(voice.language) ? voice.language : '?';
      groups.set(code, [...(groups.get(code) ?? []), { id: voice.id, label: this.qualityVoiceLabel(voice.id) }]);
    }
    return [...groups.entries()]
      .sort(([a], [b]) => (order.indexOf(a) + 100) % 100 - (order.indexOf(b) + 100) % 100)
      .map(([code, voices]) => ({ code, label: this.t(`modules.tts.quality.languages.${code}`), voices }));
  });
  readonly voiceSummary = computed(() => {
    const settings = this.ttsSettings();
    const language = settings?.defaultLanguage ?? 'es';
    if (settings?.provider === 'fish') {
      return `${this.currentCloneDefaultVoiceLabel()} · ${this.t('modules.tts.tiers.ai')}`;
    }
    if (settings?.provider === 'minimax') {
      return `${this.qualityVoiceNameFor(this.qualityVoices()[language])} · ${this.t('modules.tts.tiers.quality')}`;
    }
    return `${this.kokoroVoiceName(this.standardVoices()[language])} · ${this.t('modules.tts.tiers.standard')}`;
  });
  readonly tagGroupStats = computed(() => {
    const enabled = this.ttsSettings()?.filters.expressiveTags;
    return this.expressiveTagGroups.map(group => {
      const off = group.tags.filter(tag => !enabled?.[tag]);
      return { ...group, off, on: group.tags.length - off.length };
    });
  });
  readonly usagePath = computed(() => ['/', this.streamer(), 'usage']);

  private lastLoadedChannelID = '';

  constructor() {
    // Poll the live status while the page is visible; nothing here changes any setting.
    effect((onCleanup) => {
      const channelID = this.channelID();
      if (!channelID || typeof document === 'undefined') return;
      let stopped = false;
      let timer: ReturnType<typeof setTimeout> | undefined;
      const tick = async () => {
        if (document.visibilityState === 'visible') await this.refreshTtsStatus(channelID);
        if (!stopped) timer = setTimeout(() => void tick(), 10_000);
      };
      this.ttsStatus.set(null);
      this.ttsStatusFailed.set(false);
      void tick();
      onCleanup(() => { stopped = true; clearTimeout(timer); });
    });
    effect(() => {
      const resolution = this.channelResolution();

      if (resolution.status === 'idle') {
        this.resetPageState(this.t('modules.tts.errors.channelNotResolved'));
        return;
      }

      if (resolution.status === 'loading') {
        this.ttsLoading.set(true);
        return;
      }

      if (!resolution.channelID) {
        this.resetPageState(this.t('modules.tts.errors.channelNotResolved'));
        return;
      }

      if (this.lastLoadedChannelID === resolution.channelID) {
        return;
      }

      this.voiceBrowserOpen.set(false);
      this.commandEditorOpen.set(false);
      this.commands.set([]);
      void this.loadSpeechCommand(resolution.channelID);
      this.lastLoadedChannelID = resolution.channelID;
      void this.loadTtsSettings(resolution.channelID);
    });
  }

  t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  scrollToFishFavorites(): void {
    const section = document.getElementById('fish-voice-favorites');
    section?.scrollIntoView({ behavior: 'smooth', block: 'start' });
    section?.focus({ preventScroll: true });
  }

  async copySpeechUrl(): Promise<void> {
    const url = this.speechApiUrl();
    if (!url) {
      return;
    }

    try {
      await navigator.clipboard.writeText(url);
      this.urlCopied.set(true);
      this.toastService.success(this.t('modules.tts.toasts.copiedTitle'), this.t('modules.tts.toasts.copiedMessage'));
      setTimeout(() => this.urlCopied.set(false), 2000);
    } catch {
      this.toastService.error(this.t('modules.tts.toasts.errorTitle'), this.t('modules.tts.errors.copyFailed'));
    }
  }

  async retryLoad(): Promise<void> {
    const channelID = this.channelID();
    if (channelID) {
      await this.loadTtsSettings(channelID);
    }
  }

  updateTtsEnabled(enabled: boolean): void {
    this.patchTtsSettings((settings) => ({ ...settings, enabled }));
  }

  updateTtsDefaultLanguage(language: TtsLanguage): void {
    this.patchTtsSettings((settings) => this.withDerivedVoices({ ...settings, defaultLanguage: language }));
  }

  updateTtsProvider(provider: TtsProvider): void {
    this.voiceBrowserOpen.set(false);
    this.patchTtsSettings((settings) => ({ ...settings, provider }));
  }

  kokoroVoiceName(id: string): string {
    return standardVoiceName(id);
  }

  kokoroVoiceLabel(id: string): string {
    const gender = id[1] === 'f' || id[1] === 'm' ? ` (${this.t(`modules.tts.kokoro.genders.${id[1]}`)})` : '';
    return `${this.kokoroVoiceName(id)}${gender}`;
  }

  qualityVoiceNameFor(id: string): string {
    return qualityVoiceName(id, this.qualityVoiceOptions());
  }

  qualityVoiceLabel(id: string): string {
    const found = this.qualityVoiceOptions().find(v => v.id === id);
    const genderKey = found?.gender === 'female' ? 'f' : found?.gender === 'male' ? 'm' : '';
    const gender = genderKey ? ` (${this.t(`modules.tts.kokoro.genders.${genderKey}`)})` : '';
    return `${this.qualityVoiceNameFor(id)}${gender}`;
  }

  /** Female / Male covers both languages; the stored English and Spanish voices follow it. */
  updateTtsGender(gender: StandardGender): void {
    this.patchTtsSettings(settings => this.withDerivedVoices({ ...settings, voices: { ...settings.voices, gender } }));
  }

  /** '' = no other voice (back to Female / Male). */
  updateTtsOverride(voice: string): void {
    this.patchTtsSettings(settings => this.withDerivedVoices({ ...settings, voices: { ...settings.voices, override: voice || null } }));
  }

  updateTtsQualityGender(qualityGender: StandardGender): void {
    this.patchTtsSettings(settings => this.withDerivedVoices({ ...settings, voices: { ...settings.voices, qualityGender } }));
  }

  updateTtsQualityOverride(voice: string): void {
    this.patchTtsSettings(settings => this.withDerivedVoices({ ...settings, voices: { ...settings.voices, qualityOverride: voice || null } }));
  }

  private withDerivedVoices(settings: TtsSettings): TtsSettings {
    const { gender, override } = settings.voices;
    const qualityGender = settings.voices.qualityGender ?? DEFAULT_QUALITY_GENDER;
    const qualityOverride = settings.voices.qualityOverride ?? null;
    return {
      ...settings,
      voices: {
        ...settings.voices,
        en: standardVoiceFor('en', gender, override, settings.defaultLanguage, this.featuredVoices()),
        es: standardVoiceFor('es', gender, override, settings.defaultLanguage, this.featuredVoices()),
        qualityGender,
        qualityOverride,
        qualityEn: qualityVoiceFor('en', qualityGender, qualityOverride, settings.defaultLanguage, this.featuredQualityVoices(), this.qualityVoiceOptions()),
        qualityEs: qualityVoiceFor('es', qualityGender, qualityOverride, settings.defaultLanguage, this.featuredQualityVoices(), this.qualityVoiceOptions())
      }
    };
  }

  chooseFishVoice(voice: FishVoice): void {
    if (this.ttsReadOnly() || this.ttsSaving()) return;
    this.discoveredVoiceNames.update(names => ({ ...names, [voice.id]: voice.name }));
    this.patchTtsSettings(settings => ({
      ...settings,
      provider: 'fish',
      voices: { ...settings.voices, cloneDefault: voice.id }
    }));
    this.voiceBrowserOpen.set(false);
  }

  async toggleFishFavorite(voice: FishVoice): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.ttsReadOnly() || this.favoriteSavingId()) return;
    this.favoriteSavingId.set(voice.id);
    try {
      const existing = this.fishFavorites().find(favorite => favorite.id === voice.id);
      if (existing) {
        this.fishFavorites.set(await firstValueFrom(this.ttsSettingsApi.removeFavorite(channelID, voice.id)));
      } else {
        const favorite = await firstValueFrom(this.ttsSettingsApi.addFavorite(channelID, voice.id));
        this.fishFavorites.update(favorites => [...favorites, favorite]);
      }
    } catch (error) {
      this.toastService.error(this.t('modules.tts.toasts.errorTitle'),
        error instanceof Error ? error.message : this.t('modules.tts.favorites.saveError'));
    } finally {
      this.favoriteSavingId.set(null);
    }
  }

  async removeFishFavorite(favorite: FishVoiceFavorite): Promise<void> {
    await this.toggleFishFavorite({ id: favorite.id, name: favorite.name, languages: [], gender: null, licensed: null });
  }

  editFavoriteAlias(favorite: FishVoiceFavorite): void {
    if (this.ttsReadOnly() || this.ttsSaving() || this.favoriteSavingId()) return;
    this.editingFavoriteId.set(favorite.id);
    this.favoriteAliasControl.setValue(favorite.alias);
    this.favoriteAliasError.set(null);
  }

  cancelFavoriteAliasEdit(): void {
    this.editingFavoriteId.set(null);
    this.favoriteAliasError.set(null);
  }

  async saveFavoriteAlias(favorite: FishVoiceFavorite): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.ttsReadOnly() || this.ttsSaving() || this.favoriteSavingId()) return;
    const alias = this.favoriteAliasControl.value.trim().toLowerCase();
    this.favoriteAliasControl.setValue(alias);
    if (this.favoriteAliasControl.invalid) {
      this.favoriteAliasError.set(this.t('modules.tts.favorites.nicknameInvalid'));
      return;
    }
    this.favoriteAliasError.set(null);
    this.favoriteSavingId.set(favorite.id);
    try {
      const updated = await firstValueFrom(this.ttsSettingsApi.renameFavorite(channelID, favorite.id, alias));
      this.fishFavorites.update(favorites => favorites.map(item => item.id === updated.id ? updated : item));
      // A previous set.voice may have stored the old alias as the selected value.
      const pinDefault = (settings: TtsSettings | null) => settings?.voices.cloneDefault === favorite.alias
        ? { ...settings, voices: { ...settings.voices, cloneDefault: favorite.id } }
        : settings;
      this.ttsSettings.update(pinDefault);
      this.initialTtsSettings.update(pinDefault);
      this.cancelFavoriteAliasEdit();
    } catch (error) {
      const code = error && typeof error === 'object' && 'code' in error ? error.code : null;
      const messageKey = code === 'alias_taken' ? 'nicknameTaken'
        : code === 'invalid_alias' ? 'nicknameInvalid'
        : code === 'favorite_not_found' ? 'nicknameMissing' : null;
      this.favoriteAliasError.set(messageKey
        ? this.t(`modules.tts.favorites.${messageKey}`)
        : error instanceof Error ? error.message : this.t('modules.tts.favorites.saveError'));
    } finally {
      this.favoriteSavingId.set(null);
    }
  }

  updateTtsCloneDefault(voiceValue: string): void {
    this.patchTtsSettings((settings) => ({
      ...settings,
      voices: {
        ...settings.voices,
        cloneDefault: voiceValue
      }
    }));
  }

  updateTtsFilter(filter: TtsFilterKey, enabled: boolean): void {
    this.patchTtsSettings((settings) => ({
      ...settings,
      filters: {
        ...settings.filters,
        [filter]: enabled
      }
    }));
  }

  toggleExpressiveTag(tag: ExpressiveTtsTag): void {
    this.patchTtsSettings(settings => ({
      ...settings,
      filters: {
        ...settings.filters,
        expressiveTags: { ...settings.filters.expressiveTags, [tag]: !settings.filters.expressiveTags[tag] }
      }
    }));
  }

  setTagGroup(tags: readonly ExpressiveTtsTag[], enabled: boolean): void {
    this.patchTtsSettings(settings => ({
      ...settings,
      filters: {
        ...settings.filters,
        expressiveTags: { ...settings.filters.expressiveTags, ...Object.fromEntries(tags.map(tag => [tag, enabled])) }
      }
    }));
  }

  updateFreeformTags(enabled: boolean): void {
    this.patchTtsSettings(settings => ({ ...settings, filters: { ...settings.filters, freeformTags: enabled } }));
  }

  private normalizeExpressiveTags(input?: Partial<Record<ExpressiveTtsTag, boolean>>): Record<ExpressiveTtsTag, boolean> {
    return Object.fromEntries(this.expressiveTags.map(tag => [tag, input?.[tag] !== false])) as Record<ExpressiveTtsTag, boolean>;
  }

  updateTtsMaxLength(event: Event): void {
    const target = event.target;
    if (!(target instanceof HTMLInputElement)) {
      return;
    }

    const parsed = Number.parseInt(target.value || '', 10);
    const maxLength = Number.isFinite(parsed) ? Math.max(30, Math.min(500, parsed)) : 280;

    this.patchTtsSettings((settings) => ({
      ...settings,
      filters: {
        ...settings.filters,
        maxLength
      }
    }));
  }

  updatePlayEverywhere(enabled: boolean): void {
    this.patchTtsSettings((settings) => ({ ...settings, playback: { ...settings.playback, allOutputs: enabled } }));
  }

  private async refreshTtsStatus(channelID: string): Promise<void> {
    try {
      const status = await firstValueFrom(this.ttsSettingsApi.getStatus(channelID));
      if (this.channelID() !== channelID) return;
      this.ttsStatus.set(status);
      this.ttsStatusFailed.set(false);
    } catch {
      // Keep the last answer on screen; say it may be out of date.
      if (this.channelID() === channelID) this.ttsStatusFailed.set(true);
    }
  }

  updateQueueMaxItems(event: Event): void {
    const target = event.target;
    if (!(target instanceof HTMLInputElement)) {
      return;
    }

    const parsed = Number.parseInt(target.value || '', 10);
    const maxItems = Number.isFinite(parsed) ? Math.max(1, Math.min(20, parsed)) : 5;

    this.patchTtsSettings((settings) => ({
      ...settings,
      queue: {
        ...settings.queue,
        maxItems
      }
    }));
  }


  async saveTtsSettings(): Promise<void> {
    const channelID = this.channelID();
    const settings = this.ttsSettings();

    if (!channelID || !settings || this.ttsReadOnly() || this.ttsSaving() || !this.ttsDirty()) {
      return;
    }

    this.ttsSaving.set(true);
    this.ttsErrorMessage.set(null);

    try {
      const response = await firstValueFrom(this.ttsSettingsApi.updateSettings(channelID, settings));
      this.ttsRole.set(response.role);
      this.kokoroVoiceOptions.set(response.kokoroVoices ?? this.kokoroVoiceOptions());
      if (response.featuredVoices) this.featuredVoices.set(response.featuredVoices);
      if (response.qualityBrand) this.qualityBrand.set(response.qualityBrand);
      if (response.qualityVoices) this.qualityVoiceOptions.set(response.qualityVoices);
      if (response.featuredQualityVoices) this.featuredQualityVoices.set(response.featuredQualityVoices);
      const normalized = this.normalizeTtsSettings(response.settings);
      this.ttsSettings.set(normalized);
      this.initialTtsSettings.set(this.cloneTtsSettings(normalized));

      this.toastService.success(this.t('modules.tts.toasts.savedTitle'), this.t('modules.tts.toasts.savedMessage'));
    } catch (error) {
      console.error('Failed to save TTS settings:', {
        channelID,
        settings,
        error: error instanceof Error ? error.message : String(error),
        timestamp: new Date().toISOString()
      });

      const message = error instanceof Error ? error.message : this.t('modules.tts.errors.saveFailed');
      this.ttsErrorMessage.set(message);
      this.toastService.error(this.t('modules.tts.toasts.errorTitle'), message);
    } finally {
      this.ttsSaving.set(false);
    }
  }

  private async loadTtsSettings(channelID: string): Promise<void> {
    this.ttsLoading.set(true);
    this.ttsErrorMessage.set(null);

    try {
      const response = await firstValueFrom(this.ttsSettingsApi.getSettings(channelID));
      this.ttsRole.set(response.role);
      this.kokoroVoiceOptions.set(response.kokoroVoices ?? this.kokoroVoiceOptions());
      if (response.featuredVoices) this.featuredVoices.set(response.featuredVoices);
      if (response.qualityBrand) this.qualityBrand.set(response.qualityBrand);
      if (response.qualityVoices) this.qualityVoiceOptions.set(response.qualityVoices);
      if (response.featuredQualityVoices) this.featuredQualityVoices.set(response.featuredQualityVoices);
      const settings = this.normalizeTtsSettings(response.settings);
      this.ttsSettings.set(settings);
      this.initialTtsSettings.set(this.deepCloneSettings(settings));
      try {
        this.fishFavorites.set(await firstValueFrom(this.ttsSettingsApi.getFavorites(channelID)));
      } catch {
        this.fishFavorites.set([]);
        this.toastService.error(this.t('modules.tts.toasts.errorTitle'), this.t('modules.tts.favorites.loadError'));
      }
    } catch (error) {
      console.error('Failed to load TTS settings:', {
        channelID,
        error: error instanceof Error ? error.message : String(error),
        timestamp: new Date().toISOString()
      });

      this.ttsRole.set('none');
      this.ttsSettings.set(null);
      this.initialTtsSettings.set(null);
      this.ttsErrorMessage.set(error instanceof Error ? error.message : this.t('modules.tts.errors.loadFailed'));
    } finally {
      this.ttsLoading.set(false);
    }
  }

  private patchTtsSettings(updater: (settings: TtsSettings) => TtsSettings): void {
    if (this.ttsReadOnly() || this.ttsSaving()) {
      return;
    }

    this.ttsSettings.update((settings) => (settings ? updater(settings) : settings));
  }

  private resetPageState(message: string): void {
    this.fishFavorites.set([]);
    this.cancelFavoriteAliasEdit();
    this.ttsLoading.set(false);
    this.ttsErrorMessage.set(message);
    this.ttsSettings.set(null);
    this.initialTtsSettings.set(null);
    this.lastLoadedChannelID = '';
  }


  private normalizeTtsSettings(settings: TtsSettings): TtsSettings {
    const defaults = this.createDefaultTtsSettings(settings.channelID, settings.channel);
    const provider: TtsProvider = settings.provider === 'fish'
      ? 'fish'
      : settings.provider === 'minimax'
        ? 'minimax'
        : 'kokoro';
    const gender: StandardGender = settings.voices.gender === 'female' || settings.voices.gender === 'male' ? settings.voices.gender : DEFAULT_STANDARD_GENDER;
    const qualityGender: StandardGender = settings.voices.qualityGender === 'female' || settings.voices.qualityGender === 'male' ? settings.voices.qualityGender : DEFAULT_QUALITY_GENDER;

    return this.withDerivedVoices({
      ...defaults,
      ...settings,
      provider,
      defaultLanguage: settings.defaultLanguage === 'en' ? 'en' : 'es',
      voices: {
        en: settings.voices.en,
        es: settings.voices.es,
        gender,
        override: settings.voices.override || null,
        qualityEn: settings.voices.qualityEn,
        qualityEs: settings.voices.qualityEs,
        qualityGender,
        qualityOverride: settings.voices.qualityOverride || null,
        cloneDefault: settings.voices.cloneDefault ?? defaults.voices.cloneDefault ?? 'gojo'
      },
      filters: {
        skipEmotes: settings.filters.skipEmotes ?? defaults.filters.skipEmotes,
        stripLinks: settings.filters.stripLinks ?? defaults.filters.stripLinks,
        normalizeWhitespace: settings.filters.normalizeWhitespace ?? defaults.filters.normalizeWhitespace,
        maxLength: Number.isFinite(settings.filters.maxLength) ? Math.max(30, Math.min(500, settings.filters.maxLength)) : 280,
        expressiveTags: this.normalizeExpressiveTags(settings.filters.expressiveTags),
        freeformTags: settings.filters.freeformTags === true
      },
      queue: {
        maxItems: Number.isFinite(settings.queue.maxItems) ? Math.max(1, Math.min(20, settings.queue.maxItems)) : 5
      },
      playback: {
        allOutputs: settings.playback?.allOutputs === true
      }
    });
  }

  private createDefaultTtsSettings(channelID: string, channel: string): TtsSettings {
    return {
      channelID,
      channel,
      enabled: true,
      provider: 'kokoro',
      defaultLanguage: 'es',
      voices: {
        en: FEATURED_STANDARD_VOICES.en[DEFAULT_STANDARD_GENDER],
        es: FEATURED_STANDARD_VOICES.es[DEFAULT_STANDARD_GENDER],
        gender: DEFAULT_STANDARD_GENDER,
        override: null,
        qualityEn: FEATURED_QUALITY_VOICES.en[DEFAULT_QUALITY_GENDER],
        qualityEs: FEATURED_QUALITY_VOICES.es[DEFAULT_QUALITY_GENDER],
        qualityGender: DEFAULT_QUALITY_GENDER,
        qualityOverride: null,
        cloneDefault: 'gojo'
      },
      filters: {
        skipEmotes: true,
        stripLinks: true,
        normalizeWhitespace: true,
        maxLength: 280,
        expressiveTags: this.normalizeExpressiveTags(),
        freeformTags: false
      },
      queue: {
        maxItems: 5
      },
      playback: {
        allOutputs: false
      }
    };
  }

  private deepCloneSettings(settings: TtsSettings): TtsSettings {
    return {
      ...settings,
      voices: { ...settings.voices },
      filters: { ...settings.filters, expressiveTags: { ...settings.filters.expressiveTags } },
      queue: { ...settings.queue },
      playback: { ...settings.playback }
    };
  }

  private cloneTtsSettings(settings: TtsSettings): TtsSettings {
    return this.deepCloneSettings(this.normalizeTtsSettings(settings));
  }

  private serializeTtsSettings(settings: TtsSettings | null): string {
    return settings ? JSON.stringify(settings) : '';
  }
}
