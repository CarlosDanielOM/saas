import {
  ChangeDetectionStrategy,
  Component,
  computed,
  effect,
  inject,
  signal,
  untracked,
  viewChild,
  type ElementRef,
  type OnDestroy,
  type OnInit
} from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import { toObservable, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import {
  ArrowLeft,
  Check,
  Copy,
  Gift,
  Globe,
  Image as ImageIcon,
  Info,
  LucideAngularModule,
  MonitorPlay,
  Music,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Sparkles,
  Trash2,
  TriangleAlert,
  Upload,
  Volume2,
  X,
  Zap,
  type LucideIconData
} from 'lucide-angular';
import { catchError, firstValueFrom, forkJoin, map, of, switchMap } from 'rxjs';

import { SafeUrlPipe } from '../../pipes/safe-url.pipe';
import { DisplayNamePipe } from '../../pipes/display-name.pipe';
import { ConfirmationModalComponent } from '../../shared/confirmation-modal/confirmation-modal.component';
import { RewardLimitNoteComponent } from '../../shared/reward-limit-note/reward-limit-note.component';
import { ThrottleClickDirective } from '../../shared/directives/throttle-click.directive';
import { getRouteParam } from '../../shared/utils/route-param.util';
import { TWITCH_REWARD_ERROR_TOAST_MS, TWITCH_REWARD_LIMIT, twitchRewardErrorKind } from '../../shared/utils/twitch-reward-error.util';
import { BotAccessService } from '../../services/bot-access.service';
import { LanguageService } from '../../services/language.service';
import { LinksService } from '../../services/links.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { ToastService } from '../../services/toast.service';
import { RedemptionsService } from '../redemptions/redemptions.service';
import { PublicLibraryModalComponent } from './components/public-library-modal.component';
import { LazyVideoFrameDirective } from './lazy-video-frame.directive';
import { TriggerLookDialogComponent } from './trigger-look-dialog.component';
import { needsObsVideoCopy } from './video-upload-check';
import {
  CreateTriggerRequest,
  TriggerRewardDraft,
  MediaAsset,
  MediaLibraryItem,
  MediaLibraryMeta,
  MediaLibraryMutationResult,
  MediaScope,
  MediaType,
  PlanTier,
  SUPPORTED_TRIGGER_MEDIA_TYPES,
  TriggerRecord,
  TriggerTestPayload,
  TriggerUploadRefusal,
  UpdateTriggerRequest,
  OPTIMIZE_POLL_MS,
  getTriggerUploadIssue,
  isMovUpload,
  isOptimizing,
  lookTargetFor,
  mergeOptimizeStates,
  optimizeBadge,
  triggerUploadMediaType,
  type OptimizeBadge,
  type TriggerLookClosed,
  type TriggerLookTarget
} from './triggers.model';
import { TriggersService } from './triggers.service';

type TriggerFormMode = 'create' | 'edit';
type DeleteTarget = 'trigger' | 'library-item';
type MediaFilter = 'all' | MediaType;

interface TriggerFormState {
  name: string;
  libraryItemID: string;
  volume: number;
  reward: TriggerRewardFormState;
}

interface TriggerRewardFormState {
  enabled: boolean;
  title: string;
  prompt: string;
  cost: number;
  message: string;
  cooldown: number;
  userInput: boolean;
  skipQueue: boolean;
  costChange: number;
  returnToOriginalCost: boolean;
  duration: number;
  backgroundColor: string;
}

interface UploadFormState {
  name: string;
  scope: MediaScope;
  file: File | null;
}

interface DeleteState {
  type: DeleteTarget;
  id: string;
  label: string;
}

const DEFAULT_LIBRARY_META: MediaLibraryMeta = {
  planTier: 'free',
  quotaBytesUsed: 0,
  quotaBytesLimit: 0
};

const TRIGGER_NAME_REGEX = /^[A-Za-z][A-Za-z0-9]*(_[A-Za-z0-9]+)*$/;
const SAFE_NAME_MAX_LENGTH = 60;

@Component({
  selector: 'app-triggers-page',
  imports: [
    RouterLink,
    SafeUrlPipe,
    DisplayNamePipe,
    ConfirmationModalComponent,
    PublicLibraryModalComponent,
    LucideAngularModule,
    LazyVideoFrameDirective,
    NgTemplateOutlet,
    RewardLimitNoteComponent,
    ThrottleClickDirective,
    TriggerLookDialogComponent
  ],
  styleUrl: './triggers-page.component.css',
  templateUrl: './triggers-page.component.html',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: {
    class: 'triggers-page-host',
    '(document:keydown.escape)': 'handleEscape()'
  }
})
export class TriggersPageComponent implements OnInit, OnDestroy {
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly languageService = inject(LanguageService);
  private readonly linksService = inject(LinksService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly triggersService = inject(TriggersService);
  private readonly toastService = inject(ToastService);
  private readonly redemptionsService = inject(RedemptionsService);
  private readonly botAccess = inject(BotAccessService);

  private cooldownTimer: number | null = null;
  private testPreviewReady = false;
  private pendingPreviewPayload: TriggerTestPayload | null = null;

  readonly fileInput = viewChild<ElementRef<HTMLInputElement>>('uploadFileInput');
  readonly testPreviewFrame = viewChild<ElementRef<HTMLIFrameElement>>('testPreviewFrame');

  readonly streamer = toSignal(this.route.paramMap.pipe(map(() => getRouteParam(this.route, 'streamer'))), {
    requireSync: true
  });
  readonly channelID = signal<string | null>(null);
  private readonly mutationAccess = toSignal(toObservable(this.channelID).pipe(
    switchMap((channelID) => channelID
      ? forkJoin({
          upload: this.sessionAuth.checkPermission(channelID, 'triggers:upload').pipe(catchError(() => of(false))),
          attach: this.sessionAuth.checkPermission(channelID, 'triggers:attach').pipe(catchError(() => of(false))),
          edit: this.sessionAuth.checkPermission(channelID, 'triggers:edit').pipe(catchError(() => of(false))),
          delete: this.sessionAuth.checkPermission(channelID, 'triggers:delete').pipe(catchError(() => of(false)))
        }).pipe(map((grants) => ({ channelID, ...grants })))
      : of({ channelID: null, upload: false, attach: false, edit: false, delete: false }))
  ), { initialValue: { channelID: null as string | null, upload: false, attach: false, edit: false, delete: false } });
  readonly canUpload = computed(() => this.mutationAccess().channelID === this.channelID() && this.mutationAccess().upload);
  readonly canAttach = computed(() => this.mutationAccess().channelID === this.channelID() && this.mutationAccess().attach);
  readonly canEdit = computed(() => this.mutationAccess().channelID === this.channelID() && this.mutationAccess().edit);
  readonly canDelete = computed(() => this.mutationAccess().channelID === this.channelID() && this.mutationAccess().delete);
  readonly canTest = computed(() => this.canAttach() || this.canEdit());
  readonly triggers = signal<TriggerRecord[]>([]);
  readonly libraryItems = signal<MediaLibraryItem[]>([]);
  readonly activePreviewAsset = signal<MediaAsset | null>(null);
  readonly isAudioPlaying = signal(false);
  private previewAudio: HTMLAudioElement | null = null;
  readonly libraryMeta = signal<MediaLibraryMeta>(DEFAULT_LIBRARY_META);

  readonly isLoadingTriggers = signal(true);
  readonly isLoadingLibrary = signal(true);
  readonly isSubmittingTrigger = signal(false);
  readonly isUploadingMedia = signal(false);
  readonly isSendingTest = signal(false);
  readonly pageError = signal<string | null>(null);
  /** Channel points rewards on Twitch from every app (Twitch caps a channel at 50); null = unknown. */
  readonly twitchRewardCount = signal<number | null>(null);
  private rewardCountRequest = 0;

  readonly refreshCooldown = signal(0);
  readonly copiedObsLink = signal(false);
  readonly mediaFilter = signal<MediaFilter>('all');
  readonly librarySearch = signal('');
  readonly isPublicLibraryModalOpen = signal(false);

  readonly isTriggerModalOpen = signal(false);
  readonly triggerFormMode = signal<TriggerFormMode>('create');
  readonly editingTriggerId = signal<string | null>(null);
  readonly triggerForm = signal<TriggerFormState>(this.createDefaultTriggerForm());
  readonly isRewardPanelOpen = signal(false);

  readonly isUploadModalOpen = signal(false);
  readonly isDraggingUpload = signal(false);
  readonly uploadFileIssue = signal<TriggerUploadRefusal | null>(null);
  readonly uploadForm = signal<UploadFormState>({
    name: '',
    scope: 'private',
    file: null
  });
  /** An iPhone video: it uploads after the streamer reads the warning and presses "Upload anyway". */
  readonly uploadIsMov = computed(() => {
    const file = this.uploadForm().file;
    return !!file && isMovUpload(file);
  });
  /** The picked video is bigger than OBS plays reliably (unknown = false): we'll make a 1080p/30 copy. */
  readonly uploadHeavyVideo = signal(false);
  private uploadCheck = 0;

  readonly isTestModalOpen = signal(false);
  readonly testingTrigger = signal<TriggerRecord | null>(null);
  readonly pendingDelete = signal<DeleteState | null>(null);
  /** The trigger whose look editor is open (full-screen dialog). */
  readonly lookTarget = signal<TriggerLookTarget | null>(null);
  /** A look asked for before the media library arrived: it opens once the library is known (the trigger's own file is its first content). */
  readonly lookPending = signal<string | null>(null);
  private readonly lookDialog = viewChild(TriggerLookDialogComponent);
  private readonly openPendingLook = effect(() => {
    const id = this.lookPending();
    if (!id || this.isLoadingLibrary()) return;
    untracked(() => {
      this.lookPending.set(null);
      const trigger = this.triggers().find((item) => item._id === id);
      if (trigger) this.openLookEditor(trigger);
    });
  });

  readonly planTier = computed<PlanTier>(() =>
    this.libraryMeta().planTier || this.sessionAuth.getPlanTierForStreamer(this.streamer())
  );
  readonly obsOverlayUrl = computed(() => {
    const channelId = this.channelID();
    return channelId ? `${this.linksService.getApiUrl()}/overlays/triggers/${channelId}` : '';
  });
  readonly testPreviewOverlayUrl = computed(() => {
    const channelId = this.channelID();
    return channelId ? `${this.linksService.getApiUrl()}/overlays/triggers/${channelId}?preview=1` : '';
  });
  readonly quotaPercent = computed(() => {
    const meta = this.libraryMeta();
    if (!meta.quotaBytesLimit) {
      return 0;
    }

    return Math.max(0, Math.min(100, Math.round((meta.quotaBytesUsed / meta.quotaBytesLimit) * 100)));
  });
  readonly libraryCount = computed(() => this.libraryItems().length);
  readonly libraryAssetIds = computed(() => this.libraryItems().map((item) => item.assetID));
  readonly triggerCapableLibraryItems = computed(() =>
    this.libraryItems().filter((item) => item.asset && SUPPORTED_TRIGGER_MEDIA_TYPES.has(item.asset.mediaType))
  );
  readonly selectedTriggerFormItem = computed(() => {
    const libraryItemId = this.triggerForm().libraryItemID;
    return this.libraryItems().find((item) => item._id === libraryItemId) || null;
  });
  readonly displayedLibraryItems = computed(() => {
    const query = this.librarySearch().trim().toLowerCase();
    const filter = this.mediaFilter();

    return this.libraryItems().filter((item) => {
      const asset = item.asset;
      if (!asset) {
        return false;
      }

      if (filter !== 'all' && asset.mediaType !== filter) {
        return false;
      }

      if (!query) {
        return true;
      }

      const haystack = [item.localAlias, asset.displayName, asset.ownerChannelName, asset.mediaType]
        .filter(Boolean)
        .map((value) => String(value).replace(/_+/g, ' ').trim())
        .join(' ')
        .toLowerCase();
      return haystack.includes(query);
    });
  });
  readonly triggerFormErrors = computed(() => {
    const form = this.triggerForm();
    const rewardOn = form.reward.enabled && !this.rewardBlocked();
    return {
      name: form.name.trim().length === 0,
      invalidName: form.name.trim().length > 0 && !TRIGGER_NAME_REGEX.test(form.name.trim()),
      libraryItemID: this.triggerFormMode() === 'create' && form.libraryItemID.trim().length === 0,
      volume: !Number.isFinite(form.volume) || form.volume < 0 || form.volume > 100,
      rewardTitle: rewardOn && form.reward.title.trim().length === 0,
      rewardCost: rewardOn && (!Number.isFinite(form.reward.cost) || form.reward.cost < 0),
      rewardCooldown: rewardOn && (!Number.isFinite(form.reward.cooldown) || form.reward.cooldown < 0),
      rewardDuration: rewardOn && (!Number.isFinite(form.reward.duration) || form.reward.duration < 0),
      rewardCostChange: rewardOn && !Number.isFinite(form.reward.costChange)
    };
  });
  /** Shown library files whose OBS copies are still being made: the list refreshes until they're done. */
  private readonly optimizingShown = computed(() => this.displayedLibraryItems().some((item) => isOptimizing(item)));
  private optimizePollBusy = false;
  private readonly optimizePoll = effect((onCleanup) => {
    const channelId = this.channelID();
    if (!channelId || !this.optimizingShown()) return;
    const timer = window.setInterval(() => this.refreshOptimizeStates(channelId), OPTIMIZE_POLL_MS);
    onCleanup(() => window.clearInterval(timer));
  });
  readonly uploadLimitLabel = computed(() => this.formatBytes(this.getUploadLimitBytes(this.planTier())));
  readonly isDeleteModalOpen = computed(() => this.pendingDelete() !== null);
  readonly filterOptions: MediaFilter[] = ['all', 'video', 'audio', 'image', 'gif'];
  readonly editingTrigger = computed(() => this.triggers().find((item) => item._id === this.editingTriggerId()) || null);
  readonly hasLinkedRewardInEditor = computed(() => Boolean(this.editingTrigger()?.reward?.rewardID));
  /**
   * Every Twitch reward slot is taken: a new reward can't be made, so the editor keeps the reward
   * off (the trigger still saves and plays from commands). A trigger that already has its reward keeps it.
   * The draft's reward settings stay in the form and come back if a slot frees up.
   */
  readonly rewardBlocked = computed(
    () => (this.twitchRewardCount() ?? 0) >= TWITCH_REWARD_LIMIT && !this.hasLinkedRewardInEditor()
  );
  readonly rewardOn = computed(() => this.triggerForm().reward.enabled && !this.rewardBlocked());
  readonly triggerSearch = signal('');
  readonly pickerSearch = signal('');
  readonly submitAttempted = signal(false);
  private readonly autoName = signal('');
  readonly enabledCount = computed(() => this.triggers().filter((trigger) => trigger.isEnabled).length);
  readonly displayedTriggers = computed(() => {
    const query = this.triggerSearch().trim().toLowerCase();
    if (!query) return this.triggers();
    return this.triggers().filter((trigger) =>
      [trigger.name, trigger.reward?.title].filter(Boolean).join(' ').toLowerCase().includes(query));
  });
  /** Per library item: how many distinct triggers use it, as their own file or inside their look. */
  private readonly libraryUsage = computed(() => {
    const usage = new Map<string, number>();
    const items = this.libraryItems();
    for (const trigger of this.triggers()) {
      const own = items.find((entry) => entry._id === trigger.libraryItemID) || items.find((entry) => entry.assetID === trigger.assetID);
      const used = new Set<string>(trigger.look?.mediaIds ?? []);
      if (own) used.add(own._id);
      for (const id of used) usage.set(id, (usage.get(id) ?? 0) + 1);
    }
    return usage;
  });
  readonly pickerItems = computed(() => {
    const query = this.pickerSearch().trim().toLowerCase();
    const items = this.triggerCapableLibraryItems();
    return query ? items.filter((item) => this.itemName(item).toLowerCase().includes(query)) : items;
  });
  readonly showNameError = computed(() => {
    const errors = this.triggerFormErrors();
    return errors.invalidName || (this.submitAttempted() && errors.name);
  });
  readonly waveformBars = Array.from({ length: 16 }, (_, index) => index + 1);

  async ngOnInit(): Promise<void> {
    const routeStreamer = this.streamer()?.trim() || '';
    if (!routeStreamer) {
      this.pageError.set(this.t('triggers.errors.missingStreamer'));
      this.toastService.error(this.t('triggers.errors.loadTitle'), this.t('triggers.errors.missingStreamer'));
      return;
    }

    const resolvedChannelId = await firstValueFrom(this.sessionAuth.resolveChannelID(routeStreamer));
    if (!resolvedChannelId) {
      this.pageError.set(this.t('triggers.errors.loadMessage'));
      this.toastService.error(this.t('triggers.errors.loadTitle'), this.t('triggers.errors.loadMessage'));
      return;
    }

    this.channelID.set(resolvedChannelId);
    this.loadAll();
    this.startCooldownTimer();
  }

  ngOnDestroy(): void {
    this.stopPreview();
    if (this.cooldownTimer !== null) {
      window.clearInterval(this.cooldownTimer);
      this.cooldownTimer = null;
    }
  }

  t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  getTriggerAsset(trigger: TriggerRecord): MediaAsset | null {
    const libraryItem = this.libraryItems().find((item) => item._id === trigger.libraryItemID)
      || this.libraryItems().find((item) => item.assetID === trigger.assetID);
    return libraryItem?.asset || null;
  }

  openPreviewModal(event: MouseEvent, asset: MediaAsset): void {
    event.stopPropagation();
    this.stopPreview();
    this.activePreviewAsset.set(asset);
    if (asset.mediaType === 'audio' && asset.playbackUrl) {
      this.playAudioPreview(asset.playbackUrl);
    }
  }

  closePreviewModal(): void {
    this.stopPreview();
    this.activePreviewAsset.set(null);
  }

  toggleAudioPlayPause(): void {
    if (!this.previewAudio) {
      const asset = this.activePreviewAsset();
      if (asset && asset.playbackUrl) {
        this.playAudioPreview(asset.playbackUrl);
      }
      return;
    }
    if (this.previewAudio.paused) {
      this.previewAudio.play();
    } else {
      this.previewAudio.pause();
    }
  }

  stopPreview(): void {
    if (this.previewAudio) {
      this.previewAudio.pause();
      this.previewAudio = null;
    }
    this.isAudioPlaying.set(false);
  }

  private playAudioPreview(url: string): void {
    try {
      this.previewAudio = new Audio(url);
      this.previewAudio.volume = 0.5;
      this.previewAudio.addEventListener('play', () => this.isAudioPlaying.set(true));
      this.previewAudio.addEventListener('pause', () => this.isAudioPlaying.set(false));
      this.previewAudio.addEventListener('ended', () => {
        this.isAudioPlaying.set(false);
        this.previewAudio = null;
      });
      this.previewAudio.addEventListener('error', () => {
        this.isAudioPlaying.set(false);
        this.previewAudio = null;
        this.toastService.error(this.t('triggers.marketplace.errorTitle'), 'Failed to play audio asset.');
      });
      this.previewAudio.play();
    } catch (err) {
      this.isAudioPlaying.set(false);
      this.toastService.error(this.t('triggers.marketplace.errorTitle'), 'Failed to play audio asset.');
    }
  }

  handleEscape(): void {
    // The look editor handles its own keys (and asks before closing with unsaved changes).
    if (this.lookTarget()) {
      return;
    }

    if (this.isTriggerModalOpen()) {
      this.closeTriggerModal();
      return;
    }

    if (this.isUploadModalOpen()) {
      this.closeUploadModal();
      return;
    }

    if (this.isTestModalOpen()) {
      this.closeTestModal();
      return;
    }

    // The public library handles its own Escape (preview first, then the dialog).
    if (this.isPublicLibraryModalOpen()) {
      return;
    }

    if (this.pendingDelete()) {
      this.pendingDelete.set(null);
    }
  }

  goBack(): void {
    const streamer = this.streamer();
    void this.router.navigate(streamer ? ['/', streamer, 'modules'] : ['/']);
  }

  loadAll(force = false): void {
    const channelId = this.channelID();
    if (!channelId) {
      return;
    }

    this.loadTriggers(channelId, force);
    this.loadLibrary(channelId, force);
    void this.loadRewardCount(channelId);
  }

  /**
   * How many Twitch reward slots are taken, for the "50 of 50" note. Optional: without full
   * access or reward permission Twitch/the API refuse, and the page simply shows no note.
   */
  private async loadRewardCount(channelId: string): Promise<void> {
    if (this.botAccess.needsFullAccess(channelId)) return;
    const request = ++this.rewardCountRequest;
    const canView = await firstValueFrom(this.sessionAuth.checkPermission(channelId, 'rewards:view').pipe(catchError(() => of(false))));
    if (!canView || request !== this.rewardCountRequest) return;
    this.redemptionsService.getTwitchRedemptions(channelId, true).subscribe({
      next: (rewards) => {
        // Only the newest request counts: an older reply must not undo a newer one.
        if (request === this.rewardCountRequest && this.channelID() === channelId) this.twitchRewardCount.set(rewards.length);
      },
      error: () => {}
    });
  }

  /** Server error toast; Twitch reward problems get plain words and stay up long enough to act on. */
  private showSaveError(titleKey: string, error: unknown, fallbackKey: string): void {
    const raw = this.resolveErrorMessage(error, '');
    const kind = twitchRewardErrorKind(raw);
    if (kind === 'tooMany') {
      this.rewardCountRequest++; // Twitch's refusal is newer than any count still on its way.
      this.twitchRewardCount.update((count) => Math.max(count ?? 0, TWITCH_REWARD_LIMIT));
      this.toastService.error(this.t('rewardLimit.toastTitle'), this.t('rewardLimit.toastTrigger'), TWITCH_REWARD_ERROR_TOAST_MS);
      return;
    }
    if (kind === 'duplicate') {
      this.toastService.error(this.t(titleKey), this.t('redemptions.errors.duplicateTitle'), TWITCH_REWARD_ERROR_TOAST_MS);
      return;
    }
    this.toastService.error(this.t(titleKey), raw || this.t(fallbackKey));
  }

  refreshAll(): void {
    if (this.refreshCooldown() > 0) {
      this.toastService.warning(
        this.t('triggers.cooldownTitle'),
        this.t('triggers.cooldownMessage', { seconds: this.refreshCooldown() })
      );
      return;
    }

    this.loadAll(true);
    this.refreshCooldown.set(20);
    this.toastService.success(this.t('triggers.refreshTitle'), this.t('triggers.refreshMessage'));
  }

  copyObsLink(): void {
    const url = this.obsOverlayUrl();
    if (!url) {
      return;
    }

    const onSuccess = () => {
      this.copiedObsLink.set(true);
      window.setTimeout(() => this.copiedObsLink.set(false), 1800);
      this.toastService.success(this.t('triggers.obsCopiedTitle'), this.t('triggers.obsCopiedMessage'));
    };

    if (navigator.clipboard?.writeText) {
      void navigator.clipboard.writeText(url).then(onSuccess).catch(() => this.fallbackCopy(url, onSuccess));
      return;
    }

    this.fallbackCopy(url, onSuccess);
  }

  openCreateModal(preselected?: MediaLibraryItem): void {
    if (!this.canAttach()) return;
    const firstLibraryItem = preselected ?? this.triggerCapableLibraryItems()[0];
    this.triggerFormMode.set('create');
    this.editingTriggerId.set(null);
    this.submitAttempted.set(false);
    this.pickerSearch.set('');
    this.autoName.set('');
    this.triggerForm.set({
      ...this.createDefaultTriggerForm(),
      libraryItemID: '',
      reward: this.createDefaultRewardForm('')
    });
    if (firstLibraryItem) this.selectTriggerMedia(firstLibraryItem);
    this.isRewardPanelOpen.set(false);
    this.isTriggerModalOpen.set(true);
  }

  openCreateModalFor(item: MediaLibraryItem): void {
    this.openCreateModal(item);
  }

  selectTriggerMedia(item: MediaLibraryItem): void {
    const suggested = this.sanitizeSafeName(item.localAlias || item.asset?.displayName || '');
    const current = this.triggerForm().name;
    this.updateTriggerForm('libraryItemID', item._id);
    // Name follows the picked media until the streamer types their own.
    if (this.triggerFormMode() === 'create' && suggested && (!current || current === this.autoName())) {
      this.updateTriggerForm('name', suggested);
      this.autoName.set(suggested);
    }
  }

  switchToUpload(): void {
    this.closeTriggerModal();
    this.openUploadModal();
  }

  previewTrigger(event: MouseEvent, trigger: TriggerRecord): void {
    const asset = this.getTriggerAsset(trigger);
    if (asset?.playbackUrl) this.openPreviewModal(event, asset);
  }

  usageFor(libraryItemId: string): number {
    return this.libraryUsage().get(libraryItemId) ?? 0;
  }

  itemName(item: MediaLibraryItem): string {
    return (item.localAlias || item.asset?.displayName || item.asset?.fileName || '').replace(/_+/g, ' ').trim();
  }

  commandFor(name: string): string {
    return `$(trigger.send ${name.trim()})`;
  }

  openEditModal(trigger: TriggerRecord): void {
    if (!this.canEdit()) return;
    this.triggerFormMode.set('edit');
    this.editingTriggerId.set(trigger._id);
    this.triggerForm.set({
      name: trigger.name,
      libraryItemID: trigger.libraryItemID || '',
      volume: trigger.volume,
      reward: trigger.reward
        ? {
            enabled: true,
            title: trigger.reward.title || trigger.name,
            prompt: trigger.reward.prompt || '',
            cost: trigger.reward.cost,
            message: trigger.reward.message || this.buildTriggerCommand(trigger.name),
            cooldown: trigger.reward.cooldown,
            userInput: false,
            skipQueue: false,
            costChange: trigger.reward.costChange,
            returnToOriginalCost: trigger.reward.returnToOriginalCost,
            duration: trigger.reward.duration,
            backgroundColor: trigger.reward.backgroundColor || ''
          }
        : this.createDefaultRewardForm(trigger.name)
    });
    this.isRewardPanelOpen.set(Boolean(trigger.reward));
    this.submitAttempted.set(false);
    this.isTriggerModalOpen.set(true);
  }

  closeTriggerModal(): void {
    if (this.isSubmittingTrigger()) {
      return;
    }

    this.isTriggerModalOpen.set(false);
    this.editingTriggerId.set(null);
    this.triggerFormMode.set('create');
    this.triggerForm.set(this.createDefaultTriggerForm());
    this.isRewardPanelOpen.set(false);
  }


  updateTriggerForm(field: keyof TriggerFormState, value: string): void {
    this.triggerForm.update((state) => {
      const previousName = state.name;
      const normalizedValue = field === 'name' ? this.sanitizeSafeName(value) : value;
      const nextState: TriggerFormState = {
        ...state,
        [field]: field === 'name' || field === 'libraryItemID' ? normalizedValue : Number(normalizedValue)
      } as TriggerFormState;

      if (field === 'name') {
        nextState.reward = {
          ...state.reward,
          message: this.syncRewardMessageWithTriggerName(state.reward.message, previousName, String(normalizedValue))
        };
      }

      return nextState;
    });
  }

  updateRewardForm<K extends keyof TriggerRewardFormState>(field: K, value: TriggerRewardFormState[K]): void {
    this.triggerForm.update((state) => ({
      ...state,
      reward: {
        ...state.reward,
        [field]: value
      }
    }));
  }

  parseNumberInput(value: string): number {
    return Number(value);
  }

  toggleRewardSection(enabled: boolean): void {
    if (this.hasLinkedRewardInEditor() || this.rewardBlocked()) {
      return;
    }

    this.triggerForm.update((state) => ({
      ...state,
      reward: {
        ...state.reward,
        enabled,
        title: state.reward.title || state.name.replace(/_+/g, ' ').trim(),
        message: state.reward.message || this.buildTriggerCommand(state.name)
      }
    }));
  }

  submitTriggerForm(): void {
    if (this.triggerFormMode() === 'create' ? !this.canAttach() : !this.canEdit()) return;
    const channelId = this.channelID();
    if (!channelId || this.isSubmittingTrigger()) {
      return;
    }

    this.submitAttempted.set(true);
    const errors = this.triggerFormErrors();
    if (errors.name || errors.invalidName || errors.libraryItemID || errors.volume || errors.rewardTitle || errors.rewardCost || errors.rewardCooldown || errors.rewardDuration || errors.rewardCostChange) {
      this.toastService.warning(
        this.t('triggers.validationTitle'),
        errors.invalidName ? this.t('triggers.validationNameMessage') : this.t('triggers.validationMessage')
      );
      return;
    }

    const form = this.triggerForm();
    this.isSubmittingTrigger.set(true);

    if (this.triggerFormMode() === 'create') {
      const payload: CreateTriggerRequest = {
        name: form.name.trim(),
        libraryItemID: form.libraryItemID,
        volume: Math.round(form.volume),
        reward: this.buildRewardPayload(form)
      };

      this.triggersService.createTrigger(channelId, payload).subscribe({
        next: (trigger) => {
          this.triggers.update((items) => [trigger, ...items]);
          this.isSubmittingTrigger.set(false);
          this.closeTriggerModal();
          this.toastService.success(this.t('triggers.createSuccessTitle'), this.t('triggers.createSuccessMessage'));
          this.loadTriggers(channelId, true);
          if (payload.reward?.create) void this.loadRewardCount(channelId);
        },
        error: (error) => {
          this.isSubmittingTrigger.set(false);
          this.showSaveError('triggers.errors.createTitle', error, 'triggers.errors.createMessage');
        }
      });
      return;
    }

    const triggerId = this.editingTriggerId();
    if (!triggerId) {
      this.isSubmittingTrigger.set(false);
      return;
    }

    const payload: UpdateTriggerRequest = {
      name: form.name.trim(),
      libraryItemID: form.libraryItemID,
      volume: Math.round(form.volume),
      reward: this.buildRewardPayload(form)
    };
    // Turning the reward on for a trigger that had none makes a new Twitch reward.
    const addsReward = Boolean(payload.reward) && !this.hasLinkedRewardInEditor();

    this.triggersService.updateTrigger(channelId, triggerId, payload).subscribe({
      next: (updatedTrigger) => {
        this.triggers.update((items) => items.map((item) => (item._id === triggerId ? updatedTrigger : item)));
        this.isSubmittingTrigger.set(false);
        this.closeTriggerModal();
        this.toastService.success(this.t('triggers.updateSuccessTitle'), this.t('triggers.updateSuccessMessage'));
        if (addsReward) void this.loadRewardCount(channelId);
      },
      error: (error) => {
        this.isSubmittingTrigger.set(false);
        this.showSaveError('triggers.errors.updateTitle', error, 'triggers.errors.updateMessage');
      }
    });
  }

  toggleTrigger(trigger: TriggerRecord): void {
    if (!this.canEdit()) return;
    const channelId = this.channelID();
    if (!channelId) {
      return;
    }

    const nextValue = !trigger.isEnabled;
    this.triggers.update((items) => items.map((item) => (item._id === trigger._id ? { ...item, isEnabled: nextValue } : item)));

    this.triggersService.updateTrigger(channelId, trigger._id, { isEnabled: nextValue }).subscribe({
      next: (updatedTrigger) => {
        this.triggers.update((items) => items.map((item) => (item._id === trigger._id ? updatedTrigger : item)));
        this.toastService.success(
          nextValue ? this.t('triggers.enabledTitle') : this.t('triggers.disabledTitle'),
          nextValue ? this.t('triggers.enabledMessage') : this.t('triggers.disabledMessage')
        );
      },
      error: (error) => {
        this.triggers.update((items) => items.map((item) => (item._id === trigger._id ? { ...item, isEnabled: trigger.isEnabled } : item)));
        this.toastService.error(this.t('triggers.errors.updateTitle'), this.resolveErrorMessage(error, this.t('triggers.errors.updateMessage')));
      }
    });
  }

  openDeleteTrigger(trigger: TriggerRecord): void {
    if (!this.canDelete()) return;
    this.pendingDelete.set({
      type: 'trigger',
      id: trigger._id,
      label: trigger.name
    });
  }

  openDeleteLibraryItem(item: MediaLibraryItem): void {
    if (!this.canDelete()) return;
    const raw = item.localAlias || item.asset?.displayName || item.asset?.fileName || item._id;
    const label = raw.replace(/_+/g, ' ').trim();
    this.pendingDelete.set({
      type: 'library-item',
      id: item._id,
      label
    });
  }

  confirmDelete(): void {
    if (!this.canDelete()) return;
    const channelId = this.channelID();
    const pending = this.pendingDelete();
    if (!channelId || !pending) {
      return;
    }

    if (pending.type === 'trigger') {
      const deleted = this.triggers().find((item) => item._id === pending.id);
      const hadReward = Boolean(deleted?.rewardID || deleted?.reward?.rewardID);
      this.triggersService.deleteTrigger(channelId, pending.id).subscribe({
        next: () => {
          this.triggers.update((items) => items.filter((item) => item._id !== pending.id));
          if (hadReward) void this.loadRewardCount(channelId);
          this.pendingDelete.set(null);
          this.toastService.success(this.t('triggers.deleteTriggerTitle'), this.t('triggers.deleteTriggerMessage'));
        },
        error: (error) => {
          this.pendingDelete.set(null);
          this.toastService.error(this.t('triggers.errors.deleteTitle'), this.resolveErrorMessage(error, this.t('triggers.errors.deleteTriggerMessage')));
        }
      });
      return;
    }

    this.triggersService.removeLibraryItem(channelId, pending.id).subscribe({
      next: () => {
        this.libraryItems.update((items) => items.filter((item) => item._id !== pending.id));
        this.pendingDelete.set(null);
        this.toastService.success(this.t('triggers.deleteMediaTitle'), this.t('triggers.deleteMediaMessage'));
        this.loadLibrary(channelId, true);
      },
      error: (error) => {
        this.pendingDelete.set(null);
        this.toastService.error(this.t('triggers.errors.deleteTitle'), this.resolveErrorMessage(error, this.t('triggers.errors.deleteMediaMessage')));
      }
    });
  }

  closeDeleteModal(): void {
    this.pendingDelete.set(null);
  }

  openUploadModal(): void {
    if (!this.canUpload()) return;
    this.isDraggingUpload.set(false);
    this.uploadFileIssue.set(null);
    this.resetUploadCheck();
    this.uploadForm.set({
      name: '',
      scope: this.planTier() === 'free' ? 'public' : 'private',
      file: null
    });
    this.resetFileInput();
    this.isUploadModalOpen.set(true);
  }

  closeUploadModal(): void {
    if (this.isUploadingMedia()) {
      return;
    }

    this.isUploadModalOpen.set(false);
    this.isDraggingUpload.set(false);
    this.uploadFileIssue.set(null);
    this.resetUploadCheck();
    this.uploadForm.set({
      name: '',
      scope: this.planTier() === 'free' ? 'public' : 'private',
      file: null
    });
    this.resetFileInput();
  }

  onUploadFileChange(event: Event): void {
    const input = event.target as HTMLInputElement;
    const file = input.files?.[0] ?? null;
    this.applyUploadFile(file);
  }

  handleUploadDragOver(event: DragEvent): void {
    event.preventDefault();
    this.isDraggingUpload.set(true);
  }

  handleUploadDragLeave(event: DragEvent): void {
    event.preventDefault();

    const currentTarget = event.currentTarget as HTMLElement | null;
    const relatedTarget = event.relatedTarget as Node | null;
    if (currentTarget && relatedTarget && currentTarget.contains(relatedTarget)) {
      return;
    }

    this.isDraggingUpload.set(false);
  }

  handleUploadDrop(event: DragEvent): void {
    event.preventDefault();
    this.isDraggingUpload.set(false);

    const file = event.dataTransfer?.files?.[0] ?? null;
    if (!file) {
      return;
    }

    this.applyUploadFile(file);
  }

  private applyUploadFile(file: File | null): void {
    // Refuse HEIC photos, SVG and other types OBS can't play before uploading anything; iPhone videos (MOV) are kept
    // and upload after their warning.
    const issue = file ? getTriggerUploadIssue(file) : null;
    const refusal = issue === 'mov' ? null : issue;
    this.uploadFileIssue.set(refusal);
    this.resetUploadCheck();
    if (refusal) {
      this.resetFileInput();
      this.uploadForm.update((state) => ({ ...state, file: null }));
      return;
    }

    this.uploadForm.update((state) => ({
      ...state,
      file,
      name: state.name || (file ? this.sanitizeSafeName(file.name.replace(/\.[^.]+$/, '')) : '')
    }));
    if (file && triggerUploadMediaType(file) === 'video') {
      const check = this.uploadCheck;
      void needsObsVideoCopy(file).then((heavy) => {
        if (check === this.uploadCheck && this.uploadForm().file === file) this.uploadHeavyVideo.set(heavy);
      });
    }
  }

  /** Forgets the last picked video's size check (a late answer for an older file is ignored). */
  private resetUploadCheck(): void {
    this.uploadCheck++;
    this.uploadHeavyVideo.set(false);
  }

  optimizeBadgeFor(item: MediaLibraryItem): OptimizeBadge | null {
    return optimizeBadge(item.asset?.optimize);
  }

  /** Quietly re-reads the library for optimize states only (a failed refresh waits for the next one). */
  private refreshOptimizeStates(channelId: string): void {
    if (this.optimizePollBusy || document.hidden) return;
    this.optimizePollBusy = true;
    this.triggersService.getLibrary(channelId).subscribe({
      next: (response) => {
        this.optimizePollBusy = false;
        if (this.channelID() !== channelId) return;
        const merged = mergeOptimizeStates(this.libraryItems(), response.items);
        if (merged) this.libraryItems.set(merged);
      },
      error: () => { this.optimizePollBusy = false; }
    });
  }

  updateUploadName(event: Event): void {
    const input = event.target as HTMLInputElement;
    this.uploadForm.update((state) => ({
      ...state,
      name: this.sanitizeSafeName(input.value)
    }));
  }

  updateUploadScope(scope: MediaScope): void {
    if (this.planTier() === 'free') {
      return;
    }

    this.uploadForm.update((state) => ({
      ...state,
      scope
    }));
  }

  submitUpload(): void {
    if (!this.canUpload()) return;
    const channelId = this.channelID();
    const form = this.uploadForm();
    if (!channelId || !form.file || !form.name.trim()) {
      this.toastService.warning(this.t('triggers.validationTitle'), this.t('triggers.upload.validationMessage'));
      return;
    }

    this.isUploadingMedia.set(true);
    this.triggersService.uploadMedia(channelId, {
      file: form.file,
      name: form.name.trim(),
      scope: this.planTier() === 'free' ? 'public' : form.scope
    }).subscribe({
      next: (item) => {
        this.isUploadingMedia.set(false);
        this.libraryItems.update((items) => [item, ...items]);
        this.closeUploadModal();
        this.toastService.success(this.t('triggers.upload.successTitle'), this.t('triggers.upload.successMessage'));
        this.loadLibrary(channelId, true);
      },
      error: (error) => {
        this.isUploadingMedia.set(false);
        this.toastService.error(this.t('triggers.upload.errorTitle'), this.resolveErrorMessage(error, this.t('triggers.upload.errorMessage')));
      }
    });
  }

  openPublicLibraryModal(): void {
    if (!this.canAttach()) return;
    this.isPublicLibraryModalOpen.set(true);
  }

  closePublicLibraryModal(): void {
    this.isPublicLibraryModalOpen.set(false);
  }

  handlePublicLibraryAssetAdded(result: MediaLibraryMutationResult): void {
    if (!this.canAttach()) return;
    this.libraryItems.update((items) => {
      if (items.some((item) => item._id === result.item._id || item.assetID === result.item.assetID)) {
        return items;
      }

      return [result.item, ...items];
    });
    if (result.meta) this.libraryMeta.set(result.meta);
  }

  createTriggerFromPublicAsset(assetId: string): void {
    const item = this.libraryItems().find((entry) => entry.assetID === assetId);
    if (!item) return;
    this.closePublicLibraryModal();
    this.openCreateModal(item);
  }

  openLookEditor(trigger: TriggerRecord): void {
    const channelId = this.channelID();
    if (!this.canEdit() || !channelId || this.lookTarget()) return;
    if (this.isLoadingLibrary()) { this.lookPending.set(trigger._id); return; }
    this.lookTarget.set(lookTargetFor(channelId, trigger, this.libraryItems()));
  }

  /** Route guard: only the open look dialog is consulted. */
  canLeave(): boolean {
    return !this.lookTarget() || (this.lookDialog()?.canLeave() ?? true);
  }

  closeLookEditor(result: TriggerLookClosed): void {
    this.lookTarget.set(null);
    if (!result.changed) return;
    this.triggers.update((all) => all.map((trigger) => trigger._id === result.triggerId ? { ...trigger, look: result.look } : trigger));
    const channelId = this.channelID();
    if (channelId) this.loadTriggers(channelId, true);
  }

  openTestModal(trigger: TriggerRecord): void {
    if (!this.canTest()) return;
    this.testPreviewReady = false;
    this.pendingPreviewPayload = null;
    this.testingTrigger.set(trigger);
    this.isTestModalOpen.set(true);
    window.setTimeout(() => this.fireTriggerTest(), 180);
  }

  closeTestModal(): void {
    if (this.isSendingTest()) {
      return;
    }

    this.isTestModalOpen.set(false);
    this.testingTrigger.set(null);
    this.testPreviewReady = false;
    this.pendingPreviewPayload = null;
  }

  handleTestPreviewLoad(): void {
    this.testPreviewReady = true;

    if (this.pendingPreviewPayload) {
      const payload = this.pendingPreviewPayload;
      this.pendingPreviewPayload = null;
      this.postPreviewTrigger(payload);
    }
  }

  fireTriggerTest(): void {
    if (!this.canTest()) return;
    const channelId = this.channelID();
    const trigger = this.testingTrigger();
    if (!channelId || !trigger) {
      return;
    }

    const libraryItem = this.libraryItems().find((item) => item._id === trigger.libraryItemID)
      || this.libraryItems().find((item) => item.assetID === trigger.assetID);
    const asset = libraryItem?.asset;
    if (!asset?.playbackUrl) {
      this.toastService.error(this.t('triggers.test.errorTitle'), this.t('triggers.test.missingAssetMessage'));
      return;
    }

    const payload: TriggerTestPayload = {
      triggerId: trigger._id,
      name: trigger.name,
      url: asset.playbackUrl,
      mediaType: asset.mimeType,
      volume: trigger.volume
    };

    // Who pressed Test: a look's `$(user)` shows them (the preview frame doesn't need it).
    const viewer = this.sessionAuth.session()?.twitchUser;
    const login = viewer?.login?.trim(), name = viewer?.display_name?.trim();
    const firedBy = login || name ? { firedBy: { ...(login ? { login } : {}), ...(name ? { name } : {}) } } : {};

    this.isSendingTest.set(true);
    this.triggersService.sendTrigger(channelId, { ...payload, ...firedBy }).subscribe({
      next: () => {
        this.isSendingTest.set(false);
        this.postPreviewTrigger(payload);
        this.toastService.success(this.t('triggers.test.successTitle'), this.t('triggers.test.successMessage'));
      },
      error: (error) => {
        this.isSendingTest.set(false);
        this.toastService.error(this.t('triggers.test.errorTitle'), this.resolveErrorMessage(error, this.t('triggers.test.errorMessage')));
      }
    });
  }

  updateLibrarySearch(event: Event): void {
    this.librarySearch.set((event.target as HTMLInputElement).value);
  }

  setMediaFilter(filter: MediaFilter): void {
    this.mediaFilter.set(filter);
  }

  canAttachItem(item: MediaLibraryItem): boolean {
    return Boolean(item.asset && SUPPORTED_TRIGGER_MEDIA_TYPES.has(item.asset.mediaType));
  }

  readonly backIcon = ArrowLeft;
  readonly refreshIcon = RefreshCw;
  readonly closeIcon = X;
  readonly checkIcon = Check;
  readonly zapIcon = Zap;
  readonly copyIcon = Copy;
  readonly giftIcon = Gift;
  readonly globeIcon = Globe;
  readonly monitorIcon = MonitorPlay;
  readonly pauseIcon = Pause;
  readonly playIcon = Play;
  readonly plusIcon = Plus;
  readonly trashIcon = Trash2;
  readonly uploadIcon = Upload;
  readonly volumeIcon = Volume2;
  readonly warnIcon = TriangleAlert;
  readonly infoIcon = Info;
  readonly lookIcon = Sparkles;

  private readonly mediaIcons: Record<string, LucideIconData> = {
    audio: Music,
    image: ImageIcon,
    gif: ImageIcon,
    video: Play
  };

  mediaIcon(type: MediaType | string): LucideIconData {
    return this.mediaIcons[type] ?? Play;
  }

  formatBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes <= 0) {
      return '0 B';
    }

    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const exponent = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
    const value = bytes / 1024 ** exponent;
    return `${value.toFixed(value >= 10 || exponent === 0 ? 0 : 1)} ${units[exponent]}`;
  }


  getDeleteMessage(): string {
    const pending = this.pendingDelete();
    if (!pending) {
      return '';
    }

    return pending.type === 'trigger'
      ? this.t('triggers.deleteTriggerConfirmation', { name: pending.label })
      : this.t('triggers.deleteMediaConfirmation', { name: pending.label });
  }

  private loadTriggers(channelId: string, _force = false): void {
    this.isLoadingTriggers.set(true);

    this.triggersService.getTriggers(channelId).subscribe({
      next: (triggers) => {
        this.triggers.set(triggers.sort((left, right) => left.name.localeCompare(right.name)));
        this.isLoadingTriggers.set(false);
        this.pageError.set(null);
      },
      error: (error) => {
        this.isLoadingTriggers.set(false);
        this.pageError.set(this.resolveErrorMessage(error, this.t('triggers.errors.loadMessage')));
        this.toastService.error(this.t('triggers.errors.loadTitle'), this.resolveErrorMessage(error, this.t('triggers.errors.loadMessage')));
      }
    });
  }

  private loadLibrary(channelId: string, _force = false): void {
    this.isLoadingLibrary.set(true);

    this.triggersService.getLibrary(channelId).subscribe({
      next: (response) => {
        this.libraryItems.set(response.items);
        this.libraryMeta.set(response.meta);
        this.isLoadingLibrary.set(false);
      },
      error: (error) => {
        this.isLoadingLibrary.set(false);
        this.toastService.error(this.t('triggers.errors.libraryTitle'), this.resolveErrorMessage(error, this.t('triggers.errors.libraryMessage')));
      }
    });
  }

  private startCooldownTimer(): void {
    if (this.cooldownTimer !== null) {
      window.clearInterval(this.cooldownTimer);
    }

    this.cooldownTimer = window.setInterval(() => {
      this.refreshCooldown.update((value) => Math.max(0, value - 1));
    }, 1000);
  }

  private fallbackCopy(text: string, onSuccess: () => void): void {
    const textArea = document.createElement('textarea');
    textArea.value = text;
    document.body.appendChild(textArea);
    textArea.select();
    try {
      document.execCommand('copy');
      onSuccess();
    } catch {
      this.toastService.error(this.t('triggers.errors.copyTitle'), this.t('triggers.errors.copyMessage'));
    } finally {
      document.body.removeChild(textArea);
    }
  }

  private createDefaultTriggerForm(): TriggerFormState {
    return {
      name: '',
      libraryItemID: '',
      volume: 100,
      reward: this.createDefaultRewardForm('')
    };
  }

  private createDefaultRewardForm(triggerName: string): TriggerRewardFormState {
    return {
      enabled: false,
      title: triggerName,
      prompt: '',
      cost: 100,
      message: triggerName ? this.buildTriggerCommand(triggerName) : '',
      cooldown: 0,
      userInput: false,
      skipQueue: false,
      costChange: 0,
      returnToOriginalCost: false,
      duration: 0,
      backgroundColor: ''
    };
  }

  private buildTriggerCommand(name: string): string {
    const trimmed = name.trim();
    return trimmed ? `$(trigger.send ${trimmed})` : '';
  }

  private syncRewardMessageWithTriggerName(message: string, oldName: string, newName: string): string {
    const previousCommand = this.buildTriggerCommand(oldName);
    const nextCommand = this.buildTriggerCommand(newName);

    if (!message.trim()) {
      return nextCommand;
    }

    if (previousCommand && message.includes(previousCommand)) {
      return message.replaceAll(previousCommand, nextCommand);
    }

    return message;
  }

  private buildRewardPayload(form: TriggerFormState): TriggerRewardDraft | null {
    if (!form.reward.enabled || this.rewardBlocked()) {
      return null;
    }

    return {
      create: true,
      title: form.reward.title.trim() || form.name.trim(),
      prompt: form.reward.prompt.trim(),
      cost: Math.round(form.reward.cost),
      message: form.reward.message.trim() || this.buildTriggerCommand(form.name),
      cooldown: Math.round(form.reward.cooldown),
      userInput: form.reward.userInput,
      skipQueue: form.reward.skipQueue,
      isEnabled: true,
      costChange: Math.round(form.reward.costChange),
      returnToOriginalCost: form.reward.returnToOriginalCost,
      duration: Math.round(form.reward.duration),
      backgroundColor: form.reward.backgroundColor.trim() || undefined
    };
  }

  private sanitizeSafeName(name: string): string {
    return name
      .replace(/[^A-Za-z0-9_]/g, '_')
      .replace(/_+/g, '_')
      .replace(/^_+|_+$/g, '')
      .replace(/^\d+/, '')
      .slice(0, SAFE_NAME_MAX_LENGTH);
  }

  private resetFileInput(): void {
    const input = this.fileInput()?.nativeElement;
    if (input) {
      input.value = '';
    }
  }

  private getUploadLimitBytes(planTier: PlanTier): number {
    switch (planTier) {
      case 'premium':
        return 25 * 1024 * 1024;
      case 'pro':
        return 100 * 1024 * 1024;
      case 'free':
      default:
        return 5 * 1024 * 1024;
    }
  }

  private resolveErrorMessage(error: unknown, fallback: string): string {
    if (typeof error === 'object' && error && 'error' in error) {
      const nested = (error as { error?: { message?: string } }).error?.message;
      if (nested) {
        return nested;
      }
    }

    if (error instanceof Error && error.message) {
      return error.message;
    }

    return fallback;
  }

  private postPreviewTrigger(payload: TriggerTestPayload): void {
    const previewWindow = this.testPreviewFrame()?.nativeElement.contentWindow;
    if (!previewWindow || !this.testPreviewReady) {
      this.pendingPreviewPayload = payload;
      return;
    }

    previewWindow.postMessage({
      type: 'trigger-preview',
      payload
    }, '*');
  }
}
