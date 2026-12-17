import { FEATURED_STANDARD_VOICES, FishVoice, FishVoiceFavorite, standardVoiceName } from '../../models/tts-settings.model';
import { TtsSettingsApiService } from '../../services/tts-settings-api.service';
import { FishVoiceBrowserComponent } from '../tts/fish-voice-browser.component';
import { afterNextRender, ChangeDetectionStrategy, Component, computed, effect, ElementRef, inject, Injector, OnInit, OnDestroy, signal, untracked } from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import { toObservable, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { catchError, firstValueFrom, forkJoin, map, of, switchMap } from 'rxjs';

import { LanguageService } from '../../services/language.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { ToastService } from '../../services/toast.service';
import { getRouteParam } from '../../shared/utils/route-param.util';
import { MediaAsset } from '../triggers/triggers.model';
import { TriggersService } from '../triggers/triggers.service';
import { LazyVideoFrameDirective } from '../triggers/lazy-video-frame.directive';
import {
  ChannelExtensionItem, DEFAULT_DIMAFX_COOLDOWNS, DIMAFX_FISH_VOICE_PREFIX, DIMAFX_MAX_COOLDOWN_SECONDS, DimafxCategory, DimafxCooldownSettings,
  DimafxQueue, DimafxQueueEntry, DimafxTtsLanguage, DimafxTtsMode, DIMAFX_AI_CREDITS_PER_5_BITS, DIMAFX_TTS_LEGACY_MAX_CHARS, DIMAFX_TTS_MAX_CHARS_LIMIT
} from './dimafx.model';
import { DimafxService } from './dimafx.service';
import { LfIconComponent } from '../../shared/lf-icon/lf-icon.component';

interface AssetOption {
  id: string;
  label: string;
  mediaType: string;
  playbackUrl: string;
  source: 'library' | 'public';
  owner: string;
}

type ItemKind = 'media' | 'tts';
/** Standard = the free Kokoro voices; fish = AI Voices, paid from the channel's AI credits. */
type VoiceTier = 'standard' | 'fish';
type CooldownKey = keyof DimafxCooldownSettings;
type MediaFilter = 'all' | 'audio' | 'video' | 'image';
type DialogName = 'editor' | 'delete' | 'preview';

/**
 * Twitch offers DimaFX 186 Bits amounts (5–100 in 5s, then 25s, 50s and 100s up to 10,000). The price list groups them
 * by size so a streamer finds the right amount quickly; each group's label shows its real lowest and highest amount.
 * Upper limits of the groups, after Free.
 */
const PRICE_BANDS: { key: 'small' | 'medium' | 'large' | 'top'; upTo: number }[] = [
  { key: 'small', upTo: 100 },
  { key: 'medium', upTo: 1000 },
  { key: 'large', upTo: 5000 },
  { key: 'top', upTo: Number.POSITIVE_INFINITY }
];

interface PriceGroup {
  label: string;
  prices: number[];
}

/** Item voices: '' = the channel's Standard voice, or the female / male Standard voice of the item language. */
const STANDARD_VOICE_CHOICES = ['female', 'male'] as const;
/** Former voices an item may still store, kept as they are and shown by the Standard voice that replaced them. */
const LEGACY_VOICE_NAMES: Record<string, string> = { 'en_us-ryan-medium': 'am_michael', 'es_mx-ald-medium': 'em_alex' };

/** AI Voices price (mirrors TTS_CREDITS_PER_CHARACTER.fish in dimabot/src/utils/tts_usage.ts): credits per character, rounded up. */
const FISH_CREDITS_PER_CHARACTER = 1.5;
/** "Test on stream" reads this fixed phrase for a "viewer writes it" item (POST /items/:id/test in dimabot/src/server/routes/dimafx.route.ts). */
const TEST_PHRASE = 'This is a DimaFX test trigger.';
/** Standard voice ids start with their language code (a/b English, e Spanish, …). Item language first, then the rest. */
const KOKORO_LANGUAGE_ORDER: Record<DimafxTtsLanguage, string[]> = {
  en: ['a', 'b', 'e', 'f', 'i', 'p', 'h', 'j', 'z'],
  es: ['e', 'a', 'b', 'f', 'i', 'p', 'h', 'j', 'z']
};

function fishCredits(characters: number): number {
  return Math.ceil(Math.max(0, characters) * FISH_CREDITS_PER_CHARACTER);
}

/** AI credits a Bits play covers: 800 for every 5 verified Bits (0 for a free item). */
function bitsCoverage(bitsPrice: number): number {
  return Math.floor(Math.max(0, Number(bitsPrice) || 0) / 5) * DIMAFX_AI_CREDITS_PER_5_BITS;
}

/** A whole number of characters from 1 to 500, or null. */
function parseMaxChars(raw: string): number | null {
  const text = raw.trim();
  if (!/^\d{1,3}$/.test(text)) return null;
  const value = Number(text);
  return value >= 1 && value <= DIMAFX_TTS_MAX_CHARS_LIMIT ? value : null;
}

/** The longest viewer message an item allows (items saved before the field existed: 280). */
function itemMaxChars(item: ChannelExtensionItem): number {
  const value = item.tts?.maxChars;
  return Number.isInteger(value) && value! >= 1 && value! <= DIMAFX_TTS_MAX_CHARS_LIMIT ? value! : DIMAFX_TTS_LEGACY_MAX_CHARS;
}

/** The Fish voice ID inside `tts.voice` ('' for any Standard choice). */
function fishVoiceIdOf(voice: string | null | undefined): string {
  const value = (voice || '').trim();
  return value.toLowerCase().startsWith(DIMAFX_FISH_VOICE_PREFIX) ? value.slice(DIMAFX_FISH_VOICE_PREFIX.length) : '';
}

/** Whole seconds in the API range, or null when the field is empty or not a whole number in range. */
function parseSeconds(raw: string): number | null | 'invalid' {
  const text = raw.trim();
  if (!text) return null;
  if (!/^\d{1,5}$/.test(text)) return 'invalid';
  const value = Number(text);
  return value <= DIMAFX_MAX_COOLDOWN_SECONDS ? value : 'invalid';
}

/** The extension panel filters and renders thumbnails by category, so it follows the media type. */
function categoryForMedia(mediaType: string): DimafxCategory {
  if (mediaType === 'audio') return 'audio';
  if (mediaType === 'video') return 'video';
  return 'gif';
}

@Component({
  selector: 'app-dimafx-page',
  imports: [RouterLink, LfIconComponent, LazyVideoFrameDirective, NgTemplateOutlet, FishVoiceBrowserComponent],
  templateUrl: './dimafx-page.component.html',
  styleUrl: './dimafx-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: {
    '(document:keydown.escape)': 'handleEscape()'
  }
})
export class DimafxPageComponent implements OnInit, OnDestroy {
  private readonly route = inject(ActivatedRoute);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly dimafxService = inject(DimafxService);
  private readonly triggersService = inject(TriggersService);
  private readonly ttsApi = inject(TtsSettingsApiService);
  private readonly toastService = inject(ToastService);
  private readonly languageService = inject(LanguageService);
  private readonly injector = inject(Injector);
  private readonly host: ElementRef<HTMLElement> = inject(ElementRef);
  /** The control that opened each dialog: keyboard focus goes back to it on close (WCAG 2.4.3). */
  private readonly dialogOpeners = new Map<DialogName, HTMLElement | null>();

  readonly loading = signal(true);
  readonly saving = signal(false);
  readonly error = signal<string | null>(null);
  readonly items = signal<ChannelExtensionItem[]>([]);
  readonly allowedBitPrices = signal<number[]>([5, 10, 25, 50, 100]);
  readonly assetOptions = signal<AssetOption[]>([]);

  // Editor dialog
  readonly editorOpen = signal(false);
  readonly selectedItemId = signal<string | null>(null);
  readonly submitAttempted = signal(false);
  readonly kind = signal<ItemKind>('media');
  readonly mediaSearchQuery = signal('');
  readonly mediaFilter = signal<MediaFilter>('all');
  readonly filterOptions: MediaFilter[] = ['all', 'audio', 'video', 'image'];
  readonly maxCharsLimit = DIMAFX_TTS_MAX_CHARS_LIMIT;

  readonly selectedAssetID = signal('');
  readonly name = signal('');
  readonly description = signal('');
  readonly category = signal<DimafxCategory>('video');
  readonly durationMs = signal(0);
  readonly bitsPrice = signal(5);
  readonly volume = signal(100);
  readonly isEnabled = signal(true);
  readonly sortOrder = signal(0);
  readonly ttsMode = signal<DimafxTtsMode>('custom');
  readonly ttsText = signal('');
  readonly ttsVoice = signal('');
  readonly ttsLanguage = signal<DimafxTtsLanguage>('en');
  /** "Longest viewer message" as typed (text, so a half-typed value is never wiped). */
  readonly ttsMaxCharsText = signal(String(DIMAFX_TTS_MAX_CHARS_LIMIT));
  readonly ttsMaxChars = computed(() => parseMaxChars(this.ttsMaxCharsText()));
  /** Standard choice ('' channel voice, female/male, a Standard id or a former voice); used while the tier is Standard. */
  readonly voiceTier = signal<VoiceTier>('standard');
  readonly fishVoiceId = signal('');
  /** The streamer ticked "uses my channel's AI credits" for the AI voice chosen in this edit. */
  readonly paidConsent = signal(false);
  /** Item cooldown field as typed (text, so a half-typed value is never wiped); empty = only the channel timers. */
  readonly itemCooldownText = signal('');
  readonly itemCooldown = computed(() => parseSeconds(this.itemCooldownText()));
  private autoName = '';

  // Voice catalog: every Standard voice and the AI voices the channel starred (from Text to Speech), loaded once.
  readonly kokoroVoices = signal<string[]>([]);
  readonly featuredVoices = signal(FEATURED_STANDARD_VOICES);
  readonly fishFavorites = signal<FishVoiceFavorite[]>([]);
  readonly favoriteSavingId = signal<string | null>(null);
  readonly voiceBrowserOpen = signal(false);
  /** Names of AI voices picked in the browser this visit (items store only the ID). */
  private readonly fishNames = signal<Record<string, string>>({});
  private voiceCatalogChannel = '';

  // Channel-wide cooldowns
  readonly cooldownSettings = signal<DimafxCooldownSettings>(DEFAULT_DIMAFX_COOLDOWNS);
  /** The two fields as typed. */
  readonly cooldownText = signal<Record<CooldownKey, string>>({ globalSeconds: '0', userSeconds: '10' });
  readonly cooldownSaving = signal(false);
  private readonly cooldownParsed = computed(() => ({
    globalSeconds: parseSeconds(this.cooldownText().globalSeconds),
    userSeconds: parseSeconds(this.cooldownText().userSeconds)
  }));
  /** Each field needs a whole number from 0 to 21600 (empty is not 0 here, so a cleared field never turns a timer off by accident). */
  readonly cooldownErrors = computed(() => {
    const parsed = this.cooldownParsed();
    return { globalSeconds: typeof parsed.globalSeconds !== 'number', userSeconds: typeof parsed.userSeconds !== 'number' };
  });
  readonly cooldownsDirty = computed(() => {
    const parsed = this.cooldownParsed(), saved = this.cooldownSettings();
    return parsed.globalSeconds !== saved.globalSeconds || parsed.userSeconds !== saved.userSeconds;
  });

  /** Two-tap test for items with an AI voice: the first tap shows what the test costs. */
  readonly confirmTestId = signal<string | null>(null);
  private confirmTestTimer?: ReturnType<typeof setTimeout>;

  // Delete dialog
  readonly pendingDelete = signal<ChannelExtensionItem | null>(null);
  readonly deleting = signal(false);

  readonly overlayConnected = signal<boolean | null>(null);
  readonly overlayUrl = signal('');
  readonly overlayCopied = signal(false);
  private overlayStatusTimer?: ReturnType<typeof setInterval>;
  /** Live queue (Twitch rule 7.4: the streamer can remove viewer plays). Null until loaded or when not permitted. */
  readonly queue = signal<DimafxQueue | null>(null);
  readonly queueBusy = signal<string | null>(null);
  readonly confirmClear = signal(false);
  private confirmClearTimer?: ReturnType<typeof setTimeout>;
  readonly queueCount = computed(() => (this.queue()?.queued.length ?? 0) + (this.queue()?.playing ? 1 : 0));
  // Edit access resolves after the first load; show the queue as soon as it does instead of on the next poll.
  private readonly queueOnAccess = effect(() => {
    if (this.canEdit()) untracked(() => void this.refreshQueue());
  });
  private destroyed = false;
  readonly testingItemId = signal<string | null>(null);
  readonly togglingItemId = signal<string | null>(null);

  readonly streamer = computed(() => getRouteParam(this.route, 'streamer') || this.sessionAuth.session()?.appUser.name || '');
  readonly channelID = signal('');
  private readonly mutationAccess = toSignal(toObservable(this.channelID).pipe(
    switchMap((channelID) => channelID
      ? forkJoin({
          edit: this.sessionAuth.checkPermission(channelID, 'dimafx:edit').pipe(catchError(() => of(false))),
          delete: this.sessionAuth.checkPermission(channelID, 'dimafx:delete').pipe(catchError(() => of(false))),
          // AI voices spend the channel's AI credits, so they also need Text to Speech manage access.
          ttsManage: this.sessionAuth.checkPermission(channelID, 'tts:manage').pipe(catchError(() => of(false)))
        }).pipe(map((grants) => ({ channelID, ...grants })))
      : of({ channelID, edit: false, delete: false, ttsManage: false }))
  ), { initialValue: { channelID: '', edit: false, delete: false, ttsManage: false } });
  readonly canEdit = computed(() => Boolean(this.channelID()) && this.mutationAccess().channelID === this.channelID() && this.mutationAccess().edit);
  /** Choosing an AI voice, editing or re-enabling an item that has one, and testing it: DimaFX edit + Text to Speech manage. */
  readonly canUsePaidVoice = computed(() => this.canEdit() && this.mutationAccess().ttsManage);
  readonly canDelete = computed(() => Boolean(this.channelID()) && this.mutationAccess().channelID === this.channelID() && this.mutationAccess().delete);
  readonly isEditing = computed(() => Boolean(this.selectedItemId()));
  readonly isTtsCategory = computed(() => this.kind() === 'tts');
  /** The price the edited item has now; kept selectable even if Twitch no longer offers it, and not re-sent unless changed. */
  private readonly savedBitsPrice = computed(() => this.editingItem()?.bitsPrice ?? null);
  readonly bitsPriceGroups = computed<PriceGroup[]>(() => {
    this.languageService.currentLanguage();
    const allowed = [...new Set(this.allowedBitPrices())].sort((a, b) => a - b);
    const groups: PriceGroup[] = [];
    const saved = this.savedBitsPrice();
    if (saved !== null && !allowed.includes(saved)) {
      groups.push({ label: this.t('modules.dimafx.priceBands.current'), prices: [saved] });
    }
    if (allowed.includes(0)) groups.push({ label: this.t('modules.dimafx.priceBands.free'), prices: [0] });
    let lower = 0;
    for (const band of PRICE_BANDS) {
      const prices = allowed.filter((price) => price > lower && price <= band.upTo);
      lower = band.upTo;
      if (!prices.length) continue;
      const name = this.t(`modules.dimafx.priceBands.${band.key}`);
      const from = this.formatNumber(prices[0]);
      const to = this.formatNumber(prices[prices.length - 1]);
      const steps = prices.slice(1).map((price, index) => price - prices[index]);
      const step = steps.length && steps.every((value) => value === steps[0]) ? steps[0] : 0;
      groups.push({
        label: prices.length === 1
          ? this.t('modules.dimafx.priceBands.single', { name, from })
          : step
            ? this.t('modules.dimafx.priceBands.range', { name, from, to, step: this.formatNumber(step) })
            : this.t('modules.dimafx.priceBands.rangeMixed', { name, from, to }),
        prices
      });
    }
    return groups;
  });
  readonly priceNoLongerOffered = computed(() => {
    const saved = this.savedBitsPrice();
    return saved !== null && this.bitsPrice() === saved && !this.allowedBitPrices().includes(saved);
  });
  readonly enabledCount = computed(() => this.items().filter((item) => item.isEnabled).length);

  readonly selectedAsset = computed(() => this.assetOptions().find((asset) => asset.id === this.selectedAssetID()) ?? null);
  readonly editingItem = computed(() => this.items().find((item) => item.id === this.selectedItemId()) ?? null);

  /** What `tts.voice` will be saved as. */
  readonly voiceValue = computed(() => this.voiceTier() === 'fish'
    ? (this.fishVoiceId() ? `${DIMAFX_FISH_VOICE_PREFIX}${this.fishVoiceId()}` : '')
    : this.ttsVoice());
  /** The voice the edited item has now ('' for a new item). */
  private readonly savedVoice = computed(() => (this.editingItem()?.tts?.voice || '').trim().toLowerCase());
  /** A newly chosen AI voice needs an explicit "uses credits" opt-in; an item that already speaks with it does not. */
  readonly paidConsentNeeded = computed(() => this.isTtsCategory() && this.voiceTier() === 'fish' && Boolean(this.fishVoiceId())
    && this.voiceValue().toLowerCase() !== this.savedVoice());
  /** The edited item speaks with an AI voice, or one is chosen, but this account can't manage Text to Speech. */
  readonly paidVoiceLocked = computed(() => this.isTtsCategory() && !this.canUsePaidVoice()
    && (this.voiceTier() === 'fish' || Boolean(fishVoiceIdOf(this.savedVoice()))));
  /** The viewer-message limit the cost uses (the API limit while the field holds no valid number). */
  readonly costMaxChars = computed(() => this.ttsMaxChars() ?? DIMAFX_TTS_MAX_CHARS_LIMIT);
  /** Standard AI credit charge of one play: the fixed message, or the longest viewer message. */
  readonly fishPlayCredits = computed(() => fishCredits(this.ttsMode() === 'fixed' ? this.normalizedText(this.ttsText()).length : this.costMaxChars()));
  /** What a Bits play covers (also paid with saved Bits), never more than the charge; the rest comes from the channel's AI credits. */
  readonly bitsCovered = computed(() => Math.min(bitsCoverage(this.bitsPrice()), this.fishPlayCredits()));
  readonly bitsShortfall = computed(() => Math.max(0, this.fishPlayCredits() - bitsCoverage(this.bitsPrice())));
  readonly fishTestCredits = computed(() => fishCredits(this.ttsMode() === 'fixed' ? this.normalizedText(this.ttsText()).length : TEST_PHRASE.length));
  readonly fishVoiceName = computed(() => this.fishVoiceLabel(this.fishVoiceId()));

  readonly formErrors = computed(() => ({
    name: !this.name().trim(),
    media: !this.isTtsCategory() && !this.selectedAssetID(),
    ttsText: this.isTtsCategory() && this.ttsMode() === 'fixed' && !this.ttsText().trim(),
    maxChars: this.isTtsCategory() && this.ttsMode() === 'custom' && this.ttsMaxChars() === null,
    fishVoice: this.isTtsCategory() && this.voiceTier() === 'fish' && !this.fishVoiceId(),
    paidConsent: this.paidConsentNeeded() && !this.paidConsent(),
    paidAccess: this.paidVoiceLocked(),
    cooldown: this.itemCooldown() === 'invalid'
  }));
  readonly canSubmit = computed(() => Boolean(this.channelID()) && this.bitsPrice() >= 0 && !Object.values(this.formErrors()).some(Boolean));

  /**
   * Standard voices for the item: Female / Male of its language first, then every Standard voice grouped by language
   * (the item language's group first). A voice the item already has stays selectable, even a former one.
   */
  readonly standardVoiceGroups = computed(() => {
    this.languageService.currentLanguage();
    const language = this.ttsLanguage();
    const quick: { value: string; label: string }[] = STANDARD_VOICE_CHOICES.map(gender => ({
      value: gender, label: `${this.t(`modules.tts.standard.${gender}`)} · ${standardVoiceName(this.featuredVoices()[language][gender])}`
    }));
    const catalog = this.kokoroVoices();
    const saved = this.ttsVoice();
    if (saved && !STANDARD_VOICE_CHOICES.includes(saved as typeof STANDARD_VOICE_CHOICES[number]) && !catalog.includes(saved)) {
      // An item saved with a specific voice keeps it (an unrelated edit never changes how it sounds), shown by name.
      quick.push({ value: saved, label: standardVoiceName(LEGACY_VOICE_NAMES[saved.toLowerCase()] ?? saved) });
    }
    const order = KOKORO_LANGUAGE_ORDER[language];
    const byLanguage = new Map<string, { value: string; label: string }[]>();
    for (const id of catalog) {
      const code = order.includes(id[0]) && id[2] === '_' ? id[0] : '?';
      byLanguage.set(code, [...(byLanguage.get(code) ?? []), { value: id, label: this.kokoroVoiceLabel(id) }]);
    }
    const rank = (code: string) => (order.indexOf(code) + 100) % 100;
    return [
      { code: 'quick', label: this.t('modules.dimafx.voice.quickGroup'), voices: quick },
      ...[...byLanguage.entries()].sort(([a], [b]) => rank(a) - rank(b))
        .map(([code, voices]) => ({ code, label: this.t(`modules.tts.kokoro.languages.${code}`), voices }))
    ];
  });
  /** Starred AI voices, plus the item's current one when it is not starred. */
  readonly fishVoiceOptions = computed(() => {
    const options = this.fishFavorites().map((favorite) => ({ value: favorite.id, label: favorite.name }));
    const current = this.fishVoiceId();
    if (current && !options.some((option) => option.value === current)) options.unshift({ value: current, label: this.fishVoiceLabel(current) });
    return options;
  });

  /** Image/GIF only — how long it stays on screen. Video/audio length comes from the file. */
  readonly showVisibilityDuration = computed(() => {
    if (this.isTtsCategory()) return false;
    const mediaType = this.selectedAsset()?.mediaType ?? this.editingItem()?.mediaType ?? '';
    if (mediaType === 'image' || mediaType === 'gif') return true;
    if (mediaType === 'video' || mediaType === 'audio') return false;
    return this.category() === 'gif';
  });

  readonly filteredAssetOptions = computed(() => {
    const query = this.mediaSearchQuery().toLowerCase().trim();
    const filter = this.mediaFilter();
    return this.assetOptions().filter((asset) => {
      const matchesSearch = !query || asset.label.toLowerCase().includes(query) || asset.owner.toLowerCase().includes(query);
      const matchesFilter = filter === 'all' || asset.mediaType === filter || (filter === 'image' && asset.mediaType === 'gif');
      return matchesSearch && matchesFilter;
    });
  });

  readonly playingAssetId = signal<string | null>(null);
  private audioPlayer: HTMLAudioElement | null = null;
  readonly activePreviewAsset = signal<{ label: string; mediaType: string; playbackUrl: string } | null>(null);

  async ngOnInit(): Promise<void> {
    await this.resolveChannel();
    await this.load();
    if (!this.destroyed) this.overlayStatusTimer = setInterval(() => { void this.refreshOverlayStatus(); }, 5000);
  }

  ngOnDestroy(): void {
    this.destroyed = true;
    clearInterval(this.overlayStatusTimer);
    clearTimeout(this.confirmClearTimer);
    clearTimeout(this.confirmTestTimer);
    this.stopAudio();
  }

  protected t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  handleEscape(): void {
    // The AI voice browser is a native dialog that closes itself on Escape; the editor under it stays open.
    if (this.voiceBrowserOpen()) return;
    if (this.activePreviewAsset()) return this.closePreviewModal();
    if (this.pendingDelete()) return this.closeDelete();
    if (this.editorOpen()) this.closeEditor();
  }

  // ---- Keyboard focus (WCAG 2.4.3 / 2.1.2: dialogs) ------------------------

  /** Moves keyboard and screen-reader focus into the dialog that just opened, remembering what opened it. */
  private focusDialog(name: DialogName): void {
    const active = document.activeElement;
    this.dialogOpeners.set(name, active instanceof HTMLElement && active !== document.body ? active : null);
    afterNextRender(() => this.host.nativeElement.querySelector<HTMLElement>(`[data-dialog="${name}"]`)?.focus({ preventScroll: true }), { injector: this.injector });
  }

  /** Focus goes back to the control that opened the dialog, or to the item list when that control is gone (a deleted row). */
  private restoreFocus(name: DialogName): void {
    const opener = this.dialogOpeners.get(name);
    this.dialogOpeners.delete(name);
    afterNextRender(() => {
      if (opener?.isConnected && !(opener as HTMLButtonElement).disabled) opener.focus({ preventScroll: true });
      else this.host.nativeElement.querySelector<HTMLElement>('#dimafx-items-title')?.focus({ preventScroll: true });
    }, { injector: this.injector });
  }

  /** Tab and Shift+Tab cycle inside the open dialog. */
  trapFocus(event: KeyboardEvent): void {
    const dialog = event.currentTarget as HTMLElement | null;
    if (event.key !== 'Tab' || !dialog) return;
    const focusable = [...dialog.querySelectorAll<HTMLElement>(
      'a[href], button, input:not([type="hidden"]), select, textarea, summary, [tabindex]'
    )].filter((element) => element.tabIndex >= 0 && !(element as HTMLButtonElement).disabled && element.getClientRects().length
      && getComputedStyle(element).visibility !== 'hidden');
    const first = focusable[0];
    const last = focusable.at(-1);
    if (!first || !last) {
      event.preventDefault();
      return;
    }
    const active = document.activeElement;
    if (event.shiftKey && (active === first || active === dialog)) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && active === last) {
      event.preventDefault();
      first.focus();
    }
  }

  // ---- Media previews -----------------------------------------------------

  /** Audio plays inline (tap again to stop); video and images open the preview dialog. */
  previewMedia(event: MouseEvent, id: string, media: { label: string; mediaType: string; playbackUrl: string | null }): void {
    event.stopPropagation();
    if (!media.playbackUrl) return;
    if (media.mediaType !== 'audio') {
      this.stopAudio();
      this.activePreviewAsset.set({ label: media.label, mediaType: media.mediaType, playbackUrl: media.playbackUrl });
      this.focusDialog('preview');
      return;
    }
    const wasPlaying = this.playingAssetId() === id;
    this.stopAudio();
    if (wasPlaying) return;
    const audio = new Audio(media.playbackUrl);
    audio.volume = 0.5;
    const stop = () => {
      if (this.audioPlayer === audio) {
        this.audioPlayer = null;
        this.playingAssetId.set(null);
      }
    };
    audio.addEventListener('ended', stop);
    audio.addEventListener('error', () => {
      stop();
      this.toastService.error(this.t('modules.dimafx.toasts.playErrorTitle'), this.t('modules.dimafx.toasts.playError'));
    });
    this.audioPlayer = audio;
    this.playingAssetId.set(id);
    audio.play().catch(stop);
  }

  closePreviewModal(): void {
    if (!this.activePreviewAsset()) return;
    this.activePreviewAsset.set(null);
    this.restoreFocus('preview');
  }

  private stopAudio(): void {
    this.audioPlayer?.pause();
    this.audioPlayer = null;
    this.playingAssetId.set(null);
  }

  // ---- Overlay ------------------------------------------------------------

  private async refreshOverlayStatus(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID) return;
    try {
      const status = await firstValueFrom(this.dimafxService.getOverlayStatus(channelID));
      if (this.destroyed || channelID !== this.channelID()) return;
      this.overlayConnected.set(status.connected);
      this.overlayUrl.set(status.overlayUrl);
    } catch { if (!this.destroyed) this.overlayConnected.set(null); }
    await this.refreshQueue();
  }

  // ---- Live queue (skip / remove viewer plays) -----------------------------

  async refreshQueue(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || !this.canEdit()) return;
    try {
      const queue = await firstValueFrom(this.dimafxService.getQueue(channelID));
      if (!this.destroyed && channelID === this.channelID()) this.queue.set(queue);
    } catch {
      // Keep the last known queue; the next poll retries.
    }
  }

  async skipEntry(entry: DimafxQueueEntry): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.queueBusy()) return;
    const fromQueue = this.focusInQueue();
    this.queueBusy.set(entry.id);
    try {
      await firstValueFrom(this.dimafxService.skipQueueEntry(channelID, entry.id));
      this.toastService.success(this.t('modules.dimafx.queue.toasts.skipped'), this.t('modules.dimafx.queue.toasts.skippedDesc', { name: entry.itemName }));
    } catch (error) {
      this.toastService.error(this.t('modules.dimafx.queue.toasts.failed'), error instanceof Error ? error.message : '');
    } finally {
      this.queueBusy.set(null);
      await this.refreshQueue();
      if (fromQueue) this.keepQueueFocus();
    }
  }

  /** Clearing several plays asks once more ("Clear 3?"); a single skip acts immediately because speed matters live. */
  async clearQueue(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.queueBusy()) return;
    if (!this.confirmClear()) {
      this.confirmClear.set(true);
      clearTimeout(this.confirmClearTimer);
      this.confirmClearTimer = setTimeout(() => this.confirmClear.set(false), 4000);
      return;
    }
    this.confirmClear.set(false);
    clearTimeout(this.confirmClearTimer);
    const fromQueue = this.focusInQueue();
    this.queueBusy.set('clear');
    try {
      const result = await firstValueFrom(this.dimafxService.clearQueue(channelID));
      this.toastService.success(this.t('modules.dimafx.queue.toasts.cleared'), this.t('modules.dimafx.queue.toasts.clearedDesc', { count: result.removed }));
    } catch (error) {
      this.toastService.error(this.t('modules.dimafx.queue.toasts.failed'), error instanceof Error ? error.message : '');
    } finally {
      this.queueBusy.set(null);
      await this.refreshQueue();
      if (fromQueue) this.keepQueueFocus();
    }
  }

  private focusInQueue(): boolean {
    return Boolean(document.activeElement?.closest('.lf-queue'));
  }

  /** A skipped row (and its button) disappears: keyboard focus moves to the next queue button, or the queue title. */
  private keepQueueFocus(): void {
    afterNextRender(() => {
      const tile = this.host.nativeElement.querySelector<HTMLElement>('.lf-queue');
      if (!tile || tile.contains(document.activeElement)) return;
      const next = tile.querySelector<HTMLElement>('.lf-queue__list button:not(:disabled)') ?? tile.querySelector<HTMLElement>('#dimafx-queue-title');
      next?.focus({ preventScroll: true });
    }, { injector: this.injector });
  }

  queueSourceLabel(entry: DimafxQueueEntry): string {
    return this.t(`modules.dimafx.queue.sources.${entry.source}`);
  }

  async copyOverlayUrl(): Promise<void> {
    try {
      await navigator.clipboard.writeText(this.overlayUrl());
      this.overlayCopied.set(true);
      setTimeout(() => this.overlayCopied.set(false), 1800);
      this.toastService.success(this.t('modules.dimafx.overlayLinkCopied'), '');
    } catch {
      this.toastService.error(this.t('modules.dimafx.overlayCopyFailed'), '');
    }
  }

  // ---- Loading ------------------------------------------------------------

  async load(): Promise<void> {
    if (!this.channelID()) return;
    this.loading.set(true);
    this.error.set(null);
    try {
      const [itemsResponse, library, publicAssets, overlayStatus] = await Promise.all([
        firstValueFrom(this.dimafxService.getItems(this.channelID())),
        firstValueFrom(this.triggersService.getLibrary(this.channelID())).catch(() => null),
        firstValueFrom(this.triggersService.getPublicAssets()),
        firstValueFrom(this.dimafxService.getOverlayStatus(this.channelID())).catch(() => null)
      ]);
      this.items.set(itemsResponse.items);
      this.allowedBitPrices.set(itemsResponse.allowedBitPrices);
      // A refresh never throws away cooldowns the streamer is still typing.
      if (!this.cooldownsDirty()) this.resetCooldownDraft(itemsResponse.cooldownSettings);
      this.cooldownSettings.set(itemsResponse.cooldownSettings);
      if (!itemsResponse.allowedBitPrices.includes(this.bitsPrice())) {
        this.bitsPrice.set(this.defaultPrice());
      }
      this.overlayConnected.set(overlayStatus?.connected ?? null);
      this.overlayUrl.set(overlayStatus?.overlayUrl ?? '');
      void this.refreshQueue();
      this.assetOptions.set(this.buildAssetOptions(
        (library?.items ?? []).map((item) => item.asset).filter((asset): asset is MediaAsset => Boolean(asset)),
        publicAssets
      ));
    } catch (error) {
      const message = error instanceof Error ? error.message : this.t('modules.dimafx.toasts.loadFailed');
      this.error.set(message);
      this.toastService.error(this.t('modules.dimafx.toasts.loadFailedTitle'), message);
    } finally {
      this.loading.set(false);
    }
  }

  // ---- Editor -------------------------------------------------------------

  openCreate(): void {
    if (!this.canEdit()) return;
    this.selectedItemId.set(null);
    this.kind.set('media');
    this.selectedAssetID.set('');
    this.name.set('');
    this.autoName = '';
    this.description.set('');
    this.category.set('video');
    this.durationMs.set(0);
    this.bitsPrice.set(this.defaultPrice());
    this.volume.set(100);
    this.isEnabled.set(true);
    this.sortOrder.set(this.items().reduce((max, item) => Math.max(max, item.sortOrder), 0) + 1);
    this.ttsMode.set('custom');
    this.ttsText.set('');
    this.ttsVoice.set('');
    this.ttsLanguage.set('en');
    this.ttsMaxCharsText.set(String(DIMAFX_TTS_MAX_CHARS_LIMIT));
    this.voiceTier.set('standard');
    this.fishVoiceId.set('');
    this.itemCooldownText.set('');
    this.openEditor();
  }

  selectItem(item: ChannelExtensionItem): void {
    if (!this.canEdit()) return;
    this.selectedItemId.set(item.id);
    this.kind.set(item.category === 'tts' ? 'tts' : 'media');
    this.selectedAssetID.set(item.assetID || '');
    this.name.set(item.name);
    this.autoName = '';
    this.description.set(item.description || '');
    this.category.set(item.category);
    this.durationMs.set(item.durationMs || 0);
    this.bitsPrice.set(item.bitsPrice);
    this.volume.set(item.volume);
    this.isEnabled.set(item.isEnabled);
    this.sortOrder.set(item.sortOrder);
    this.ttsMode.set(item.tts?.mode === 'fixed' ? 'fixed' : 'custom');
    this.ttsText.set(item.tts?.text || '');
    const fishId = fishVoiceIdOf(item.tts?.voice);
    this.voiceTier.set(fishId ? 'fish' : 'standard');
    this.fishVoiceId.set(fishId);
    this.ttsVoice.set(fishId ? '' : item.tts?.voice || '');
    this.ttsLanguage.set(item.tts?.language === 'es' ? 'es' : 'en');
    this.ttsMaxCharsText.set(String(itemMaxChars(item)));
    this.itemCooldownText.set(item.cooldownSeconds > 0 ? String(item.cooldownSeconds) : '');
    this.openEditor();
  }

  private openEditor(): void {
    this.submitAttempted.set(false);
    this.paidConsent.set(false);
    this.voiceBrowserOpen.set(false);
    void this.loadVoiceCatalog();
    this.mediaSearchQuery.set('');
    this.mediaFilter.set('all');
    this.editorOpen.set(true);
    this.focusDialog('editor');
  }

  closeEditor(): void {
    if (this.saving() || !this.editorOpen()) return;
    this.stopAudio();
    this.voiceBrowserOpen.set(false);
    this.editorOpen.set(false);
    this.selectedItemId.set(null);
    this.restoreFocus('editor');
  }

  setKind(kind: ItemKind): void {
    // The server can't switch an existing item between TTS and media.
    if (this.isEditing()) return;
    this.kind.set(kind);
    this.category.set(kind === 'tts' ? 'tts' : categoryForMedia(this.selectedAsset()?.mediaType ?? 'video'));
  }

  selectAsset(asset: AssetOption): void {
    if (!this.canEdit() || this.isEditing()) return;
    this.selectedAssetID.set(asset.id);
    this.category.set(categoryForMedia(asset.mediaType));
    // The name follows the picked media until the streamer types their own.
    if (!this.name().trim() || this.name() === this.autoName) {
      this.autoName = asset.label;
      this.name.set(asset.label);
    }
    this.durationMs.set(asset.mediaType === 'image' || asset.mediaType === 'gif' ? 3000 : 0);
    if (asset.mediaType === 'audio' || asset.mediaType === 'video') this.readMediaDuration(asset);
  }

  private readMediaDuration(asset: AssetOption): void {
    const element = asset.mediaType === 'audio' ? new Audio() : document.createElement('video');
    element.preload = 'metadata';
    element.addEventListener('loadedmetadata', () => {
      if (this.selectedAssetID() === asset.id && Number.isFinite(element.duration) && element.duration > 0) {
        this.durationMs.set(Math.round(element.duration * 1000));
      }
    });
    element.src = asset.playbackUrl;
  }

  async save(): Promise<void> {
    if (!this.canEdit() || this.saving()) return;
    this.submitAttempted.set(true);
    if (!this.canSubmit()) {
      this.focusFirstError();
      return;
    }
    this.saving.set(true);
    try {
      const isTts = this.isTtsCategory();
      const typedCooldown = this.itemCooldown();
      const cooldown = typeof typedCooldown === 'number' ? typedCooldown : 0;
      const payload = {
        ...(isTts ? {} : { assetID: this.selectedAssetID() }),
        channelName: this.streamer(),
        name: this.name().trim(),
        description: this.description().trim(),
        category: this.category(),
        durationMs: isTts ? 0 : Number(this.durationMs() || 0),
        bitsPrice: Number(this.bitsPrice()),
        volume: Number(this.volume()),
        isEnabled: this.isEnabled(),
        sortOrder: Number(this.sortOrder() || 0),
        // Empty means 0: only the channel timers apply.
        cooldownSeconds: cooldown,
        // The streamer ticked the credit box for this new or changed AI voice.
        ...(this.paidConsentNeeded() && this.paidConsent() ? { confirmVoiceCost: true as const } : {}),
        ...(isTts
          ? {
              tts: {
                mode: this.ttsMode(),
                text: this.ttsMode() === 'fixed' ? this.ttsText().trim() : '',
                voice: this.voiceValue(),
                language: this.ttsLanguage(),
                // Only "viewer writes it" items have a message limit (validated 1–500 above).
                ...(this.ttsMode() === 'custom' ? { maxChars: this.ttsMaxChars()! } : {})
              }
            }
          : {})
      };

      if (this.selectedItemId()) {
        // An unchanged price is not re-sent, so an item whose amount Twitch no longer offers still saves its other edits.
        const { bitsPrice, ...rest } = payload;
        const changes = bitsPrice === this.savedBitsPrice() ? rest : payload;
        const updated = await firstValueFrom(this.dimafxService.updateItem(this.channelID(), this.selectedItemId()!, changes));
        this.items.update((items) => this.sortItems(items.map((item) => (item.id === updated.id ? updated : item))));
        this.toastService.success(this.t('modules.dimafx.toasts.updated'), updated.name);
      } else {
        const created = await firstValueFrom(this.dimafxService.createItem(this.channelID(), payload));
        this.items.update((items) => this.sortItems([...items, created]));
        this.toastService.success(this.t('modules.dimafx.toasts.created'), created.name);
      }
      this.saving.set(false);
      this.closeEditor();
    } catch (error) {
      const message = error instanceof Error ? error.message : this.t('modules.dimafx.toasts.saveFailed');
      this.toastService.error(this.t('modules.dimafx.toasts.saveFailedTitle'), message);
    } finally {
      this.saving.set(false);
    }
  }

  // ---- Row actions --------------------------------------------------------

  async toggleEnabled(item: ChannelExtensionItem): Promise<void> {
    if (!this.canEdit() || this.togglingItemId() || this.toggleLocked(item)) return;
    const next = !item.isEnabled;
    this.togglingItemId.set(item.id);
    this.items.update((items) => items.map((entry) => entry.id === item.id ? { ...entry, isEnabled: next } : entry));
    try {
      const updated = await firstValueFrom(this.dimafxService.updateItem(this.channelID(), item.id, { isEnabled: next }));
      this.items.update((items) => items.map((entry) => entry.id === item.id ? updated : entry));
    } catch (error) {
      this.items.update((items) => items.map((entry) => entry.id === item.id ? { ...entry, isEnabled: item.isEnabled } : entry));
      const message = error instanceof Error ? error.message : this.t('modules.dimafx.toasts.saveFailed');
      this.toastService.error(this.t('modules.dimafx.toasts.saveFailedTitle'), message);
    } finally {
      this.togglingItemId.set(null);
    }
  }

  /** Whether testing this item uses AI credits (it speaks with an AI voice). */
  usesAiVoice(item: ChannelExtensionItem): boolean {
    return item.category === 'tts' && Boolean(fishVoiceIdOf(item.tts?.voice));
  }

  /**
   * Row tag of an AI voice item: free items use the channel's AI credits on every play; Bits items say whether the
   * Bits cover the whole standard charge of a play (fixed message, or the longest viewer message) or only part of it.
   */
  aiRowTag(item: ChannelExtensionItem): string {
    if (item.bitsPrice <= 0) return this.t('modules.dimafx.voice.aiRowTag');
    const charge = fishCredits(item.tts?.mode === 'fixed' ? this.normalizedText(item.tts.text).length : itemMaxChars(item));
    return this.t(bitsCoverage(item.bitsPrice) >= charge ? 'modules.dimafx.voice.aiRowCovered' : 'modules.dimafx.voice.aiRowPartial');
  }

  /** AI credits one test of the item uses: its fixed message, or the fixed test phrase. */
  testCredits(item: ChannelExtensionItem): number {
    return fishCredits(item.tts?.mode === 'fixed' ? this.normalizedText(item.tts.text).length : TEST_PHRASE.length);
  }

  /** Turning an item with an AI voice back on needs Text to Speech manage access too (turning it off never does). */
  toggleLocked(item: ChannelExtensionItem): boolean {
    return this.usesAiVoice(item) && !item.isEnabled && !this.canUsePaidVoice();
  }

  async testItem(item: ChannelExtensionItem): Promise<void> {
    if (!this.canEdit() || this.testingItemId()) return;
    if (this.usesAiVoice(item) && !this.canUsePaidVoice()) return;
    // A paid test asks once more and says what it costs; the second tap within 4 seconds runs it.
    if (this.usesAiVoice(item) && this.confirmTestId() !== item.id) {
      this.confirmTestId.set(item.id);
      clearTimeout(this.confirmTestTimer);
      this.confirmTestTimer = setTimeout(() => this.confirmTestId.set(null), 4000);
      return;
    }
    this.confirmTestId.set(null);
    clearTimeout(this.confirmTestTimer);
    this.testingItemId.set(item.id);
    try {
      const paid = this.usesAiVoice(item) ? { expectedVoice: item.tts?.voice ?? '', confirmVoiceCost: true as const } : undefined;
      const result = await firstValueFrom(this.dimafxService.testItem(this.channelID(), item.id, paid));
      this.overlayConnected.set(true);
      this.toastService.success(
        this.t('modules.dimafx.testQueued'),
        this.t('modules.dimafx.testQueuedDesc', { name: item.name, position: result.queueLength })
      );
    } catch (error) {
      const message = error instanceof Error ? error.message : this.t('modules.dimafx.testFailed');
      if (message.toLowerCase().includes('overlay')) {
        this.overlayConnected.set(false);
      }
      this.toastService.error(this.t('modules.dimafx.testFailed'), message);
    } finally {
      this.testingItemId.set(null);
    }
  }

  askDelete(item: ChannelExtensionItem): void {
    if (!this.canDelete()) return;
    this.pendingDelete.set(item);
    this.focusDialog('delete');
  }

  closeDelete(): void {
    if (this.deleting() || !this.pendingDelete()) return;
    this.pendingDelete.set(null);
    this.restoreFocus('delete');
  }

  async confirmDelete(refundSaved: boolean): Promise<void> {
    const item = this.pendingDelete();
    if (!item || !this.canDelete() || this.deleting()) return;
    this.deleting.set(true);
    try {
      await firstValueFrom(this.dimafxService.deleteItem(this.channelID(), item.id, refundSaved));
      this.items.update((items) => items.filter((candidate) => candidate.id !== item.id));
      this.toastService.success(
        this.t('modules.dimafx.toasts.deleted'),
        refundSaved ? this.t('modules.dimafx.toasts.deletedRefunded') : item.name
      );
      this.deleting.set(false);
      this.pendingDelete.set(null);
      this.restoreFocus('delete');
    } catch (error) {
      const message = error instanceof Error ? error.message : this.t('modules.dimafx.toasts.deleteFailed');
      this.toastService.error(this.t('modules.dimafx.toasts.deleteFailedTitle'), message);
    } finally {
      this.deleting.set(false);
    }
  }

  // ---- Form setters -------------------------------------------------------

  setName(value: string): void { this.name.set(value); }
  setDescription(value: string): void { this.description.set(value); }
  setDurationMs(value: number): void { this.durationMs.set(value); }
  setBitsPrice(value: number): void { this.bitsPrice.set(value); }
  setVolume(value: number): void { this.volume.set(Math.max(0, Math.min(100, value))); }
  setSortOrder(value: number): void { this.sortOrder.set(value); }
  setCategory(value: string): void {
    if (value === 'video' || value === 'gif' || value === 'audio') this.category.set(value);
  }
  setTtsMode(value: string): void { this.ttsMode.set(value === 'fixed' ? 'fixed' : 'custom'); }
  setTtsText(value: string): void { this.ttsText.set(value); }
  setTtsMaxChars(value: string): void { this.ttsMaxCharsText.set(value); }
  setTtsVoice(value: string): void { this.ttsVoice.set(value); }
  setVoiceTier(value: VoiceTier): void {
    if (value === 'fish' && !this.canUsePaidVoice()) return;
    this.voiceTier.set(value);
  }
  setFishVoice(id: string): void {
    this.fishVoiceId.set(id);
    this.paidConsent.set(false);
  }
  setItemCooldown(raw: string): void { this.itemCooldownText.set(raw); }
  setCooldownText(key: CooldownKey, raw: string): void {
    this.cooldownText.update((text) => ({ ...text, [key]: raw }));
  }
  setTtsLanguage(value: string): void { this.ttsLanguage.set(value === 'es' ? 'es' : 'en'); }

  // ---- Voices -------------------------------------------------------------

  /** Loads every Standard voice and the starred AI voices once per channel; without Text to Speech access the list keeps Female / Male. */
  private async loadVoiceCatalog(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.voiceCatalogChannel === channelID) return;
    this.voiceCatalogChannel = channelID;
    const [settings, favorites] = await Promise.all([
      firstValueFrom(this.ttsApi.getSettings(channelID)).catch(() => null),
      firstValueFrom(this.ttsApi.getFavorites(channelID)).catch(() => [] as FishVoiceFavorite[])
    ]);
    if (this.destroyed || channelID !== this.channelID()) return;
    if (!settings) this.voiceCatalogChannel = '';
    this.kokoroVoices.set(settings?.kokoroVoices ?? []);
    if (settings?.featuredVoices) this.featuredVoices.set(settings.featuredVoices);
    this.fishFavorites.set(favorites);
  }

  openVoiceBrowser(): void {
    if (!this.canUsePaidVoice()) return;
    this.voiceBrowserOpen.set(true);
  }

  chooseFishVoice(voice: FishVoice): void {
    if (!this.canUsePaidVoice()) return;
    this.fishNames.update((names) => ({ ...names, [voice.id]: voice.name }));
    this.voiceTier.set('fish');
    this.setFishVoice(voice.id);
    this.voiceBrowserOpen.set(false);
  }

  /** Stars or unstars an AI voice in the channel's Text to Speech favorites (the API checks Text to Speech access). */
  async toggleFishFavorite(voice: FishVoice): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || this.favoriteSavingId()) return;
    this.favoriteSavingId.set(voice.id);
    try {
      if (this.fishFavorites().some((favorite) => favorite.id === voice.id)) {
        this.fishFavorites.set(await firstValueFrom(this.ttsApi.removeFavorite(channelID, voice.id)));
      } else {
        const favorite = await firstValueFrom(this.ttsApi.addFavorite(channelID, voice.id));
        this.fishFavorites.update((favorites) => [...favorites, favorite]);
      }
    } catch (error) {
      this.toastService.error(this.t('modules.tts.toasts.errorTitle'), error instanceof Error ? error.message : this.t('modules.tts.favorites.saveError'));
    } finally {
      this.favoriteSavingId.set(null);
    }
  }

  fishVoiceLabel(id: string): string {
    if (!id) return '';
    return this.fishFavorites().find((favorite) => favorite.id === id)?.name ?? this.fishNames()[id] ?? this.t('modules.dimafx.voice.unnamedAi', { id: id.slice(0, 8) });
  }

  kokoroVoiceLabel(id: string): string {
    const gender = id[1] === 'f' || id[1] === 'm' ? ` (${this.t(`modules.tts.kokoro.genders.${id[1]}`)})` : '';
    return `${standardVoiceName(id)}${gender}`;
  }

  /** The API stores messages trimmed with single spaces; credits count those characters. */
  private normalizedText(text: string): string {
    return (text || '').trim().replace(/\s+/g, ' ');
  }

  /** After a failed save, keyboard and screen-reader focus goes to the first field that needs attention. */
  private focusFirstError(): void {
    afterNextRender(() => this.host.nativeElement.querySelector<HTMLElement>('[data-dialog="editor"] :is([aria-invalid="true"], [data-invalid="true"])')?.focus(), { injector: this.injector });
  }

  // ---- Cooldowns ----------------------------------------------------------

  private resetCooldownDraft(settings: DimafxCooldownSettings): void {
    this.cooldownText.set({ globalSeconds: String(settings.globalSeconds), userSeconds: String(settings.userSeconds) });
  }

  async saveCooldowns(): Promise<void> {
    const channelID = this.channelID();
    if (!channelID || !this.canEdit() || this.cooldownSaving()) return;
    const { globalSeconds, userSeconds } = this.cooldownParsed();
    if (typeof globalSeconds !== 'number' || typeof userSeconds !== 'number') {
      afterNextRender(() => this.host.nativeElement.querySelector<HTMLElement>('.lf-cooldowns [aria-invalid="true"]')?.focus(), { injector: this.injector });
      return;
    }
    this.cooldownSaving.set(true);
    try {
      const saved = await firstValueFrom(this.dimafxService.updateCooldowns(channelID, { globalSeconds, userSeconds }));
      if (this.destroyed || channelID !== this.channelID()) return;
      this.cooldownSettings.set(saved);
      this.resetCooldownDraft(saved);
      this.toastService.success(this.t('modules.dimafx.cooldowns.saved'), this.cooldownSummary(saved));
    } catch (error) {
      this.toastService.error(this.t('modules.dimafx.cooldowns.saveFailed'), error instanceof Error ? error.message : '');
    } finally {
      this.cooldownSaving.set(false);
    }
  }

  /** "Everyone: off · Each viewer: 10 s". */
  cooldownSummary(settings: DimafxCooldownSettings = this.cooldownSettings()): string {
    return this.t('modules.dimafx.cooldowns.summary', {
      global: settings.globalSeconds ? this.formatSeconds(settings.globalSeconds) : this.t('modules.dimafx.cooldowns.off'),
      user: settings.userSeconds ? this.formatSeconds(settings.userSeconds) : this.t('modules.dimafx.cooldowns.off')
    });
  }

  /** 45 → "45 s", 90 → "1 min 30 s", 3600 → "1 h". */
  formatSeconds(total: number): string {
    const hours = Math.floor(total / 3600), minutes = Math.floor((total % 3600) / 60), seconds = total % 60;
    const parts = [
      hours ? this.t('modules.dimafx.cooldowns.hours', { n: hours }) : '',
      minutes ? this.t('modules.dimafx.cooldowns.minutes', { n: minutes }) : '',
      seconds || total === 0 ? this.t('modules.dimafx.cooldowns.seconds', { n: seconds }) : ''
    ];
    return parts.filter(Boolean).join(' ');
  }

  formatBitsPrice(price: number): string {
    if (Number(price) === 0) {
      return this.t('modules.dimafx.bitsPriceFree');
    }
    return this.t('modules.dimafx.bitsPriceBits', { price: this.formatNumber(price) });
  }

  /** 1,050 (both en and es-MX group thousands with a comma). */
  private formatNumber(value: number): string {
    return new Intl.NumberFormat(this.languageService.currentLanguage() === 'es' ? 'es-MX' : 'en-US').format(value);
  }

  categoryLabel(category: string): string {
    return this.t(`modules.dimafx.categories.${category}`);
  }

  itemSummary(item: ChannelExtensionItem): string {
    if (item.category === 'tts') {
      return item.tts?.mode === 'fixed' ? `“${item.tts.text}”` : this.t('modules.dimafx.ttsCustomRow', { max: itemMaxChars(item) });
    }
    return item.description || '';
  }

  private defaultPrice(): number {
    const prices = this.allowedBitPrices();
    return prices.find((price) => price > 0) ?? prices[0] ?? 5;
  }

  private sortItems(items: ChannelExtensionItem[]): ChannelExtensionItem[] {
    return [...items].sort((a, b) => a.sortOrder - b.sortOrder);
  }

  private async resolveChannel(): Promise<void> {
    const streamer = this.streamer();
    if (/^\d+$/.test(streamer)) {
      this.channelID.set(streamer);
      return;
    }
    const channelID = await firstValueFrom(this.sessionAuth.resolveChannelID(streamer));
    this.channelID.set(channelID || this.sessionAuth.session()?.appUser.twitch_user_id || '');
  }

  private buildAssetOptions(libraryAssets: MediaAsset[], publicAssets: MediaAsset[]): AssetOption[] {
    const libraryIds = new Set(libraryAssets.map((asset) => asset._id));
    const seen = new Set<string>();
    const options: AssetOption[] = [];
    for (const asset of [...libraryAssets, ...publicAssets]) {
      if (seen.has(asset._id)) continue;
      seen.add(asset._id);
      options.push({
        id: asset._id,
        label: (asset.displayName || asset.fileName || '').replace(/_+/g, ' ').trim(),
        mediaType: asset.mediaType,
        playbackUrl: asset.playbackUrl,
        source: libraryIds.has(asset._id) ? 'library' : 'public',
        owner: asset.ownerChannelName || ''
      });
    }
    // Your own media first, then the public library.
    return options.sort((a, b) => (a.source === b.source ? a.label.localeCompare(b.label) : a.source === 'library' ? -1 : 1));
  }
}
