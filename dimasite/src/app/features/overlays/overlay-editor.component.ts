import { OverlaySceneRendererComponent } from './overlay-scene-renderer.component';
import { OverlayAssetCache, type PreparedAsset } from './overlay-asset-cache';
import { AssetLibraryService } from '../../shared/asset-library/asset-library.service';
import { ALERT_READY_LIMIT_MS, absoluteLook, alertPlacementIds, eventLook, placementStartSeconds, placementMediaSeconds, placementMountSeconds, type TriggerLook, type OverlayRenderJob, type OverlayPlacementReport, type OverlayPlaybackId } from './overlay-playback';
import { OverlayWidgetSettingsComponent } from './overlay-widget-settings.component';
import { CustomWidgetsService, message as apiMessage, type CustomWidgetView } from './custom-widgets.service';
import { OverlayCustomWidgetImportComponent } from './overlay-custom-widget-import.component';
import { OverlayCustomWidgetCodeComponent } from './overlay-custom-widget-code.component';
import { groupFields } from './custom-widget-format.generated';
import { EditorWidgetEnv } from './widget-runtime/editor-env';
import { CUSTOM_WIDGET_ENV } from './widget-runtime/widget-env';
import { ALERT_TESTS, BOT_TEST_USES, CHAT_TESTS, botTestEvents, isStateTest, testAlert, testState, type AlertTest, type BotTestKind, type ChatTest } from './widget-runtime/test-events';
import type { DimaEvent } from './widget-runtime/dima-events';
import { createWidget, getWidgetModule, widgetModuleFor, widgetPalette } from './overlay-widget-registry';
import { OverlayInteractionSetupComponent } from './overlay-interaction-setup.component';
import { OverlayKeyframeEditorComponent } from './overlay-keyframe-editor.component';
import { OverlayAppearanceComponent } from './overlay-appearance.component';
import { OverlayVariantsComponent } from './overlay-variants.component';
import { OverlayBitsLooksComponent } from './overlay-bits-looks.component';
import { matchingVariant, selectAlertLayout, type AlertLayout, type AlertVariant } from './overlay-model.generated';
import { withDesignSoundLists, withoutLegacyBitsLooks } from './overlay-editor-sounds';
import { makeDefaultDesign } from './overlay-default-alerts.generated';
import { STUDIO_WRITER } from './overlay-protocol.generated';
import { siteBuild } from '../../shared/site-build';
import { libraryUrl } from './overlay-library.generated';
import { BitsRulesService } from '../bits-rules/bits-rules.service';
import { amountText, matchBitsRule } from '../bits-rules/bits-rules.model';
import { OverlayTimelineComponent, type TimelineEdit } from './overlay-timeline.component';
import type { AlertTransport } from './overlay-sound.component';
import { MAX_ALERT_SOUNDS, layoutSounds, type AlertSound } from './overlay-model.generated';
import { OverlaySoundsComponent, type SoundEdit } from './overlay-sounds.component';
import { OverlayVideoPlaybackComponent } from './overlay-video-playback.component';
import { OverlayClipVolumeComponent } from './overlay-clip-volume.component';
import { SOUND_ROW } from './overlay-timeline.component';
import { OverlayBrandBannerOfferComponent } from './overlay-brand-banner-offer.component';
import { bannerSpec, bannerWidths, dragBannerWidth, isBrandBanner, pinBrandBanner, placeBrandBanner } from './overlay-brand-banner-layout';
import { brandBannerHeight } from './overlay-widget-contract.generated';
import { defaultMotion } from './overlay-object-motion';
import { ALERT_TRANSITIONS, ALERT_LOOPS } from './overlay-model.generated';
import { OverlayHistory, type OverlayEditSnapshot } from './overlay-history';
import { sameJson } from './overlay-same-json';
import { followPointer, snapAxis, snapTargets, type SnapTargets } from './overlay-drag';
import { OverlayQueueComponent } from './overlay-queue.component';
import { TriggerLookSession, type TriggerLookClosed, type TriggerLookTarget } from './trigger-look-session';
import { TriggerLooksService } from '../triggers/trigger-looks.service';
import type { MediaLibraryItem } from '../triggers/triggers.model';
import { OverlayTriggerMediaPickerComponent, type TriggerMediaKind } from './overlay-trigger-media-picker.component';
import { OverlayTriggerLooksComponent } from './overlay-trigger-looks.component';
import { OverlayLookPromptComponent } from './overlay-look-prompt.component';
import { TriangleAlert } from 'lucide-angular';
import { OverlayLookUserTokenComponent } from './overlay-look-user-token.component';
import { ChangeDetectionStrategy, Component, DestroyRef, ElementRef, Injector, afterNextRender, computed, effect, inject, input, output, signal, untracked, viewChild } from '@angular/core';
import { ThemeService } from '../../services/theme.service';
import { LayoutFocusService } from '../../services/layout-focus.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { OverlayTestMediaService, type TestChannel, type TestMedia } from '../landing-mocks/dev/overlay-test-media.service';
import type { TriggerRecord } from '../triggers/triggers.model';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { OverlayTriggerFilterComponent } from './overlay-trigger-filter.component';
import { placeTrigger, triggerPlacementMargin } from './overlay-trigger-placement';
import { ClipsService } from '../clips/clips.service';
import { CLIP_DESIGN_VARIANTS, type ClipDesignVariant } from '../clips/clips.model';
import { OverlayLayerComponent } from './overlay-layer.component';
import { AssetLibraryDialogComponent } from '../../shared/asset-library/asset-library-dialog.component';
import type { DesignAsset } from '../../shared/asset-library/asset-library.service';
import { OverlayConnectionsComponent, type ConnectionState } from './overlay-connections.component';
import { OverlayApi, StudioState, Snapshot } from './overlay-api.service';
import { OverlayDraftStorage, type DraftScene, type LocalOverlayDraft, type OverlayRecovery } from './overlay-draft-storage.service';
import { getRouteParam } from '../../shared/utils/route-param.util';
import { firstValueFrom } from 'rxjs';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { AlignCenterHorizontal, AlignCenterVertical, ArrowDown, ArrowLeft, ArrowRight, ArrowUp, Bell, Check, ChevronDown, Clapperboard, Code2, Copy, CopyPlus, Ellipsis, ExternalLink, Eye, EyeOff, FileUp, FlaskConical, Image, Keyboard, Languages, Link2, Moon, PanelsTopLeft, Pin, Scan, Sun, Undo2, Redo2, Layers3, LockKeyhole, LockOpen, Magnet, Monitor, Play, Plus, Puzzle, Radio, Settings2, Sparkles, Trash2, Type, Volume2, X, Zap, ZoomIn, ZoomOut, LucideAngularModule } from 'lucide-angular';
import { LanguageService } from '../../services/language.service';
import { ALERT_EVENTS, EVENT_KINDS, AlertDesign, AlertEvent, EventKind, OverlayScene, OverlayWidget, WidgetKind, clone, isAddedAlertEvent, makeDesign, makeScene, matchesTrigger } from './overlay-model.generated';

type Dimension = 'x' | 'y' | 'width' | 'height';
interface DraftDocument { scenes: DraftScene[]; designs: Omit<AlertDesign, 'revision'>[] }
/** One canvas drag: its pointer, the overlay or design it started in, and how to remove its window listeners. */
interface PointerSession { id: string; scope: string; action: 'move' | 'resize'; startX: number; startY: number; original: OverlayWidget; canvas: DOMRect; unbind: () => void }
interface MockEvent { look?: TriggerLook; serialized?: boolean; originalTargets?: string[]; text?: string; layouts?: Record<string, AlertLayout>; snapshot?: Snapshot; assets?: Map<string, PreparedAsset>; texts?: Record<string, string>; preparing?: boolean; id: number; kind: EventKind; channel?: TestChannel; targets?: string[]; media?: TestMedia; placements?: OverlayWidget[] }
type StudioPop = 'scenes' | 'obs' | 'menu';
/** The API keeps at most this many alert designs (validateState in dimabot/src/overlays/store.ts). */
const MAX_ALERT_DESIGNS = 50;
type MobileTab = 'layers' | 'add' | 'edit' | 'test' | 'more';
type StudioPane = 'variants' | 'add' | 'layers' | 'designs' | 'timeline' | 'tester' | 'layer' | 'overlay';
type LookPickTarget = { mode: 'object' } | { mode: 'add' } | { mode: 'replace'; id: string };
/** Where a new amount look starts: 100 Bits, 10 raid viewers or streams in a row, a year as a moderator. */
const FIRST_LOOK_AMOUNT: Partial<Record<AlertEvent, number>> = { bits: 100, raid: 10, streak: 10, modiversary: 12 };
/** Smallest object on a canvas (thin lines, small sparkles); the API accepts the same minimum. */
const MIN_OBJECT_SIZE = 5;
/** JSON with sorted object keys, so equal documents compare equal whatever order their fields were written in. */
const OFF_CANVAS_KEY = 'dimasite.overlayStudio.offCanvasIgnored.';
const canonicalJson = (value: unknown): string => JSON.stringify(value, (_key, v: unknown) => v && typeof v === 'object' && !Array.isArray(v)
  ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) : v);
/** Zoom steps for the canvas (1 = true pixels). "Fit" picks the largest scale that shows the whole canvas. */
const ZOOM_STEPS = [0.1, 0.15, 0.2, 0.25, 0.33, 0.5, 0.67, 0.75, 1, 1.25, 1.5, 2];
/** Add palette groups, by what the streamer wants to show. Kinds not listed land in `media`. */
const PALETTE_GROUPS: { id: 'events' | 'interact' | 'media' | 'offer'; kinds: WidgetKind[] }[] = [
  { id: 'events', kinds: ['alert', 'trigger', 'tts', 'clip'] },
  { id: 'interact', kinds: ['poll', 'prediction'] },
  { id: 'media', kinds: [] },
  { id: 'offer', kinds: ['brand-banner'] }
];
interface MediaJob { cancel?: () => void; timers: Map<string, ReturnType<typeof setTimeout>>; pending: Set<string>; started: Set<string> }

/** Sets one timing field; `end: undefined` deletes the key (the API rejects `end: null`, and absent = follows the alert). */
function withTime<T extends object>(target: T, field: string, value: number | undefined): T {
  const next = { ...target, [field]: value } as Record<string, unknown>;
  if (value === undefined) delete next[field];
  return next as T;
}
const tenthsUp = (n: number) => Math.ceil(n * 10 - 1e-6) / 10;
const NO_SOUNDS: readonly AlertSound[] = [];
const tenthsDown = (n: number) => Math.floor(n * 10 + 1e-6) / 10;
@Component({
  selector: 'app-overlay-editor', imports: [OverlaySceneRendererComponent, OverlayWidgetSettingsComponent, OverlayInteractionSetupComponent, OverlayKeyframeEditorComponent, OverlayAppearanceComponent, OverlayVariantsComponent, OverlayBitsLooksComponent, OverlayTimelineComponent,  OverlayQueueComponent, RouterLink, LucideAngularModule,  OverlayLayerComponent, AssetLibraryDialogComponent, OverlayConnectionsComponent,  OverlayTriggerFilterComponent, OverlayCustomWidgetImportComponent, OverlayCustomWidgetCodeComponent, OverlaySoundsComponent, OverlayVideoPlaybackComponent, OverlayClipVolumeComponent, OverlayTriggerMediaPickerComponent, OverlayTriggerLooksComponent, OverlayLookPromptComponent, OverlayLookUserTokenComponent, OverlayBrandBannerOfferComponent], providers: [OverlayTestMediaService, OverlayDraftStorage, EditorWidgetEnv, { provide: CUSTOM_WIDGET_ENV, useExisting: EditorWidgetEnv }],
  templateUrl: './overlay-editor.component.html', styleUrl: './overlay-editor.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: { '(document:visibilitychange)': 'pauseHiddenTimeline()', '(window:beforeunload)': 'protectDraft($event)', '(window:pagehide)': 'saveLocalRecovery()', '(window:keydown)': 'onHistoryKeydown($event)', '(window:keyup)': 'onHistoryKeyup($event)', '(focusout)': 'endHistoryGroup()' }
})
export class OverlayEditorComponent {
  private readonly api = inject(OverlayApi);
  private readonly destroyRef = inject(DestroyRef);
  private readonly injector = inject(Injector);
  private readonly previewPreparations = new Map<string, AbortController>();
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef).nativeElement;
  readonly streamer = getRouteParam(inject(ActivatedRoute), 'streamer') ?? '';
  readonly owner = computed(() => this.auth.session()?.twitchUser.login.toLowerCase() === this.streamer.toLowerCase());
  readonly loading = signal(true);
  readonly loaded = signal(false);
  readonly busy = signal(false);
  readonly error = signal('');
  readonly conflict = signal(false);
  private recoveryRequestId: string | null = null;
  readonly astError = signal('');
  /** Sample text per alert event: each event renders with its own sample, so Bits never shows 0 bits first. */
  readonly rendered = signal<Partial<Record<AlertEvent, Record<string, string>>>>({});
  private readonly playbackTexts = signal<Record<string, string> | null>(null);
  readonly confirmRotate = signal(false);
  readonly liveTestKind = signal<EventKind>('tts');
  readonly liveTesting = signal(false);
  /** The trigger the Test panel plays, in the Studio and in OBS ('' = any trigger the scene's trigger boxes accept). */
  readonly testTriggerId = signal('');
  private readonly testTriggerList = signal<TriggerRecord[]>([]);
  readonly testTriggerOptions = computed(() => {
    const boxes = this.widgets().filter(w => w.visible && w.kind === 'trigger'); if (!boxes.length) return [];
    const any = boxes.some(w => w.triggerIds === undefined), ids = new Set(boxes.flatMap(w => w.triggerIds ?? []));
    return this.testTriggerList().filter(trigger => any || ids.has(trigger._id));
  });
  /** A choice the scene's boxes no longer accept falls back to any trigger. */
  readonly chosenTestTrigger = computed(() => { const id = this.testTriggerId(); return id && this.testTriggerOptions().some(trigger => trigger._id === id) ? id : undefined; });
  private readonly testMedia = inject(OverlayTestMediaService);
  /** Where the channel's trigger list stands; `retry` is the panel-open count a failure waits to pass. */
  private readonly testTriggerLoad = signal<{ channel: string; state: 'loading' | 'loaded' | 'failed'; failures: number; retry: number } | null>(null);
  /** Counts each time the Test panel is shown or a trigger test is pressed: a failed list load tries again then. */
  private readonly testTriggerRetry = signal(0);
  private readonly testPanelShown = computed(() => this.compact() ? this.mobileTab() === 'test' : this.testOpen());
  private readonly countTestPanelOpens = effect(() => { if (this.testPanelShown()) untracked(() => this.testTriggerRetry.update(n => n + 1)); });
  /**
   * The channel's triggers (the Test panel's trigger choice) load the first time the Test panel is shown or a trigger
   * test is pressed, once per channel, and only when the scene has a trigger box: an editor that never opens Test
   * makes no extra request. After a failure the next opening of the panel (or trigger test) tries again, at most 5
   * failed attempts per channel.
   */
  private readonly loadTestTriggers = effect(() => {
    if (this.embedded() || !this.loaded() || !this.auth.hasValidSession() || !this.widgets().some(w => w.kind === 'trigger')) return;
    const channel = this.channel, retry = this.testTriggerRetry(), load = this.testTriggerLoad(); if (!channel || !retry) return;
    const same = load?.channel === channel, failures = same ? load.failures : 0;
    if (same && (load.state !== 'failed' || retry <= load.retry || failures >= 5)) return;
    untracked(() => {
      this.testTriggerLoad.set({ channel, state: 'loading', failures, retry });
      this.testMedia.getTriggers(channel).pipe(takeUntilDestroyed(this.destroyRef)).subscribe({
        next: list => { if (this.channel !== channel) return; this.testTriggerList.set(list); this.testTriggerLoad.set({ channel, state: 'loaded', failures, retry }); },
        error: () => { if (this.testTriggerLoad()?.channel === channel) this.testTriggerLoad.set({ channel, state: 'failed', failures: failures + 1, retry: this.testTriggerRetry() }); }
      });
    });
  });
  readonly confirmDelete = signal(false);
  readonly recovery = signal<OverlayRecovery | null>(null);
  readonly storageError = signal(false);
  private readonly draftStorage = inject(OverlayDraftStorage);
  /** The overlays and designs as last saved (draft content only), to tell unsaved edits apart. */
  private readonly savedDocument = signal<DraftDocument | null>(null);
  private readonly recovered = signal(false);
  private consumedRecovery: OverlayRecovery | null = null;
  private revision = 0;
  readonly history = new OverlayHistory();
  readonly canUndo = computed(() => this.loaded() && !this.busy() && !this.loading() && this.history.undoCount() > 0);
  readonly canRedo = computed(() => this.loaded() && !this.busy() && !this.loading() && this.history.redoCount() > 0);
  private editDepth = 0;
  private serverScenes = new Map<string, OverlayScene>();
  private serverDesigns = new Map<string, AlertDesign>();
  channel = '';
  readonly assetPickerOpen = signal(false);
  readonly customWidgets = inject(CustomWidgetsService);
  readonly widgetEnv = inject(EditorWidgetEnv);
  readonly chatTests = CHAT_TESTS;
  readonly alertTests = ALERT_TESTS;
  /** The overlay being edited has custom widget layers (the Test drawer then offers chat and widget alert tests). */
  readonly customLayers = computed(() => !this.designDraft() && this.widgets().some(w => w.kind === 'custom'));
  readonly customImportOpen = signal(false);
  /** Code editor for a new widget ("New widget" in the Add panel). */
  readonly customCodeOpen = signal(false);
  readonly customError = signal('');
  readonly customBusy = signal('');
  /** The custom widget or alert design whose Manage panel is open, and whether its delete waits for the second tap. */
  readonly manage = signal<{ kind: 'custom' | 'design'; id: string; confirm: boolean } | null>(null);
  /** The audio picker is open to add a sound or to replace the file of one sound (any id is valid, so the mode is explicit). */
  readonly soundPicker = signal<{ mode: 'add' } | { mode: 'replace'; id: string } | null>(null);
  readonly alertSounds = computed(() => this.editingLayout()?.sounds ?? NO_SOUNDS);
  readonly maxSounds = MAX_ALERT_SOUNDS;
  readonly soundsFull = computed(() => this.alertSounds().length >= MAX_ALERT_SOUNDS);
  readonly assetKind = computed(() => this.selected()?.kind === 'video' ? 'video' as const : 'image' as const);
  private disposed = false;
  readonly language = inject(LanguageService);
  readonly auth = inject(SessionAuthService);
  private readonly clips = inject(ClipsService);
  readonly clipDesigns = computed(() => this.clips.getDesigns({ channelID: this.channel, login: this.streamer, planTier: this.auth.getPlanTierForStreamer(this.streamer) }));
  private readonly jobs = new Map<number, MediaJob>();
  private readonly assetCache = new OverlayAssetCache();
  private readonly previewLinks = new Map<string, { url: string; at: number }>();
  /** The design replay the renderer last showed whole, and work waiting for the current one. */
  private shownDesign = '';
  private designShown?: { key: string; run: () => void };
  private whenDesignShown(run: () => void): void {
    const epoch = this.designPlaybackKey(), key = 'static:' + epoch;
    if (!epoch || this.shownDesign === key) { this.designShown = undefined; run(); } else this.designShown = { key, run };
  }
  private readonly assetLibrary = inject(AssetLibraryService);
  private readonly designAssets = signal<Map<string, PreparedAsset>>(new Map());
  private readonly channelChoice = signal('');
  readonly testChannels = computed<TestChannel[]>(() => {
    const session = this.auth.session();
    if (!session) return [];
    const own = { id: session.appUser.twitch_user_id, login: session.twitchUser.login };
    return [own];
  });
  readonly testChannel = computed(() => {
    const channels = this.testChannels();
    const selected = this.channelChoice() || this.auth.getLastViewedStreamerSnapshot();
    return channels.find(c => c.id === selected || c.login === selected) ?? channels[0] ?? null;
  });
  private pointer: PointerSession | null = null;
  /** The last press began on the canvas itself, not on a layer (layers stop theirs). */
  workspacePressed = false;
  /** What the current drag snaps to, rebuilt only when the canvas or another layer changes. */
  private snaps: SnapTargets | null = null;
  private timers = new Set<ReturnType<typeof setTimeout>>();
  private nextId = Date.now();
  readonly icons = { AlignCenterHorizontal, AlignCenterVertical, ArrowDown, ArrowLeft, ArrowRight, ArrowUp, Bell, Check, ChevronDown, Clapperboard, Code2, Copy, CopyPlus, Ellipsis, ExternalLink, Eye, EyeOff, FileUp, FlaskConical, Keyboard, Languages, Link2, Moon, PanelsTopLeft, Pin, Scan, Sun, Undo2, Redo2, Layers3, LockKeyhole, LockOpen, Magnet, Monitor, Play, Plus, Puzzle, Radio, Settings2, Sparkles, Trash2, Volume2, X, Zap, ZoomIn, ZoomOut };
  readonly alertEvents = ALERT_EVENTS;
  readonly eventKinds = EVENT_KINDS;
  readonly designs = signal<AlertDesign[]>([]);
  readonly maxDesigns = MAX_ALERT_DESIGNS;
  /** At the cap, New design and Save as copy are off (the save would be refused) and the list says to delete one. */
  readonly designsFull = computed(() => this.designs().length >= MAX_ALERT_DESIGNS);
  readonly scenes = signal<OverlayScene[]>([]);
  readonly sceneId = signal('gameplay');
  readonly scene = computed(() => this.scenes().find(s => s.id === this.sceneId())!);
  readonly designDraft = signal<AlertDesign | null>(null);
  readonly designEvent = signal<AlertEvent>('follow');
  readonly variantId = signal<string | null>(null);
  readonly variants = computed(() => this.designDraft()?.variants?.[this.designEvent()] ?? []);
  readonly editingLayout = computed(() => this.variants().find(v => v.id === this.variantId())?.layout ?? this.designDraft()?.events[this.designEvent()]);
  readonly sampleTier = signal('1000');
  /**
   * `gift` samples a gift of {amount} subs (the gift count is what marks a gift, as in Twitch's channel.subscription.gift).
   * The amount is also the streams of a watch streak and the months of a mod anniversary, in Twitch's chat notice fields.
   */
  readonly sampleRaw = computed((): Record<string, unknown> => { const gift = this.sampleTier() === 'gift', amount = Number(this.sampleAmount()), count = Math.max(0, Math.round(amount) || 0);
    return { tier: gift ? '1000' : this.sampleTier(), bits: amount, viewers: amount, watch_streak: { streak_count: count }, modiversary: { months: count },
      ...(gift ? { total: Math.max(1, Math.round(amount) || 1) } : {}) }; });
  readonly bitsRules = inject(BitsRulesService);
  /** The shared Bits rule the sample amount matches (Bits looks follow it). */
  readonly sampleBitsRule = computed(() => matchBitsRule(this.bitsRules.view()?.rules ?? [], Number(this.sampleAmount())));
  ruleFor(kind: AlertEvent) { return kind === 'bits' ? this.sampleBitsRule() : null; }
  readonly matchedVariantId = computed(() => { const draft = this.designDraft(); return draft ? matchingVariant(draft, this.designEvent(), this.sampleRaw(), this.ruleFor(this.designEvent()))?.id ?? null : null; });
  readonly matchedVariantName = computed(() => {
    const draft = this.designDraft(); if (!draft) return '';
    if (this.designEvent() === 'bits') {
      const rule = this.sampleBitsRule(), b = (key: string, params?: Record<string, string | number>) => this.language.translate('bitsRules.' + key, params);
      if (!rule) return b('overlay.matchDefault');
      const name = rule.name || b('autoName', { amount: amountText(rule, this.language.currentLanguage() === 'es' ? 'es' : 'en') });
      if (!rule.alert) return b('overlay.matchNoAlert', { name });
      return this.matchedVariantId() ? name : b('overlay.matchRuleDefault', { name });
    }
    return matchingVariant(draft, this.designEvent(), this.sampleRaw())?.name ?? this.t('defaultVariant');
  });
  /** Bits: show the sample's match once the channel has rules (looks are optional per rule). */
  readonly showVariantMatch = computed(() => this.designEvent() === 'bits' ? !!this.bitsRules.view()?.rules.length : this.designEvent() !== 'follow' && this.variants().length > 0);
  readonly canvasWidth = computed(() => this.designDraft()?.width ?? this.scene()?.width ?? 1920);
  readonly canvasHeight = computed(() => this.designDraft()?.height ?? this.scene()?.height ?? 1080);
  readonly widgets = computed(() => this.editingLayout()?.widgets ?? this.scene()?.widgets ?? []);
  readonly widgetPlacement = computed(() => this.designDraft() ? 'design' as const : 'scene' as const);
  readonly palette = computed(() => widgetPalette(this.widgetPlacement()));
  /** Local-only sample controls belong to an instance, never to the shared live state. */
  readonly widgetPreviews = signal<Partial<Record<string, string>>>({});
  setWidgetPreview(id: string, fixture: string): void { this.widgetPreviews.update(all => ({ ...all, [id]: fixture })); }
  widgetModule(widget: OverlayWidget) { return widgetModuleFor(widget, this.widgetPlacement()); }
  readonly selectedId = signal<string | null>('alert-1');
  /** Remembered so the exact-numbers section stays open while hopping between sources. */
  readonly exactOpen = signal(false);
  readonly connection = signal<{ state: ConnectionState; connected: number }>({ state: 'checking', connected: 0 });
  /** OBS states where viewers can't see this overlay yet; the setup strip turns amber. */
  readonly obsWarning = computed(() => ['unsaved', 'unpublished', 'offline', 'attention'].includes(this.connection().state));
  readonly layersTopFirst = computed(() => this.widgets().slice().reverse());
  readonly snap = signal(true);
  readonly saved = signal(false);
  readonly notice = signal('');
  readonly nudgeStep = computed(() => this.snap() ? 10 : 1);
  readonly selected = computed(() => this.widgets().find(w => w.id === this.selectedId()) ?? null);
  readonly randomMargin = computed(() => triggerPlacementMargin(this.scene(), this.selected()?.triggerPlacement?.margin ?? 24));
  readonly randomPlacementAdjusted = computed(() => {
    const widget = this.selected();
    if (widget?.kind !== 'trigger' || widget.triggerPlacement?.mode !== 'random') return false;
    const placed = placeTrigger(widget, this.scene(), 'size-check');
    return placed.width < widget.width || placed.height < widget.height || this.randomMargin() < widget.triggerPlacement.margin;
  });
  /** Layers that stick out of the canvas (OBS cuts those parts off), minus hidden ones and ones the streamer chose to ignore. */
  readonly offCanvasLayers = computed(() => {
    const ignored = this.offCanvasIgnored(), owner = this.offCanvasOwner();
    return this.widgets().filter(w => w.visible && !ignored.has(owner + w.id)
      && (w.x < 0 || w.y < 0 || w.x + w.width > this.canvasWidth() || w.y + w.height > this.canvasHeight()));
  });
  /** "Hide this notice" per layer of each overlay or design, kept in this browser (often on purpose, e.g. a widget's empty margin). */
  private readonly offCanvasIgnored = signal<ReadonlySet<string>>(new Set());
  // Per overlay, or per look of a design (variants copy their layer IDs but may place them differently).
  private readonly offCanvasOwner = computed(() => this.designDraft()
    ? `design:${this.designDraft()!.id}:${this.designEvent()}:${this.variantId() ?? 'default'}:` : `scene:${this.sceneId()}:`);
  private readIgnoredOffCanvas(): void {
    try {
      const saved = JSON.parse(localStorage.getItem(OFF_CANVAS_KEY + this.channel) ?? '[]');
      this.offCanvasIgnored.set(new Set(Array.isArray(saved) ? saved.filter((key): key is string => typeof key === 'string') : []));
    } catch { this.offCanvasIgnored.set(new Set()); }
  }
  dismissOffCanvas(): void {
    const owner = this.offCanvasOwner();
    const next = new Set([...this.offCanvasIgnored(), ...this.offCanvasLayers().map(w => owner + w.id)]);
    this.offCanvasIgnored.set(next);
    if (!this.embedded()) try { localStorage.setItem(OFF_CANVAS_KEY + this.channel, JSON.stringify([...next].slice(-200))); } catch { /* hidden for this visit only */ }
  }
  /** Selects the next layer that sticks out, so it can be moved or resized. */
  showOffCanvas(): void {
    const layers = this.offCanvasLayers(); if (!layers.length) return;
    this.pick(layers[(layers.findIndex(w => w.id === this.selectedId()) + 1) % layers.length].id);
  }
  readonly queue = signal<MockEvent[]>([]);
  readonly active = signal<MockEvent | null>(null);
  readonly parallel = signal<MockEvent[]>([]);
  readonly previewDesign = signal(false);
  readonly motionReplay = signal(0);
  readonly timeline = signal<AlertTransport | null>(null);
  private timelineFrame = 0;
  private timelineSeek = 0;
  private playbackGeneration = 0;
  private designRequest = 0;
  readonly motionTransitions = ALERT_TRANSITIONS;
  readonly motionLoops = ALERT_LOOPS;
  readonly selectedMotion = computed(() => this.selected()?.motion ?? defaultMotion(this.selected()?.kind));
  private designPreviewTimer?: ReturnType<typeof setTimeout>;
  readonly sampleUser = signal('Luna');
  readonly sampleAmount = signal('100');
  readonly renderScene = computed<Snapshot>(() => ({ width:this.canvasWidth(),height:this.canvasHeight(),widgets:this.widgets(),designs:this.designs(),waitFor:this.scene()?.waitFor ?? [] }));
  readonly renderTexts = computed(() => this.designDraft() && (this.previewDesign() || this.timeline()) ? this.playbackTexts() ?? {} : this.rendered()[this.designEvent()] ?? {});
  // Moving a box changes its placement, but its text layers only change with the layout or sample text.
  private readonly idleLayouts = new WeakMap<AlertLayout, { texts: Record<string, string>; layout: AlertLayout }>();
  private idleLayout(layout: AlertLayout, kind: AlertEvent): AlertLayout {
    const texts = this.rendered()[kind];
    if (!texts) return layout;
    const cached = this.idleLayouts.get(layout);
    if (cached?.texts === texts) return cached.layout;
    const widgets = layout.widgets.map(layer => layer.kind === 'text' ? { ...layer, text: texts[layer.text || ''] ?? layer.text } : layer);
    const rendered = { ...layout, widgets };
    this.idleLayouts.set(layout, { texts, layout: rendered });
    return rendered;
  }
  readonly renderJobs = computed<OverlayRenderJob[]>(() => {
    if (this.designDraft()) return [];
    const scene = this.renderScene();
    const active = [this.active(),...this.parallel()].filter((event): event is MockEvent => !!event && !event.preparing && !!event.snapshot);
    const playing = active.map(event => ({ event:{ id:event.id,kind:event.kind,media:event.media,text:event.text,layouts:event.layouts,look:event.look },
      widgets:(event.placements ?? event.snapshot!.widgets.filter(w => event.targets?.includes(w.id))),snapshot:event.snapshot!,assets:event.assets,audioWidgetId:event.originalTargets?.[0] }));
    // A box's resting example hides as soon as a test for it starts preparing, so the
    // test appears whole instead of the example streaming in its pictures first.
    const occupied = new Set([this.active(),...this.parallel()].flatMap(event => event?.originalTargets ?? event?.targets ?? []));
    // Idle examples remain editable, but never animate or play sound. Active events
    // mount fresh OBS jobs, so their clocks/GIFs cannot inherit an idle preview's phase.
    const idle = scene.widgets.filter(w => w.visible && w.kind === 'alert' && !occupied.has(w.id)).flatMap(widget => {
      const kind = this.eventFor(widget), layout = this.playingLayout(widget, kind);
      if (!layout) return [];
      const event = { id: 'idle-' + widget.id, kind, layouts: { [widget.designId!]: this.idleLayout(layout, kind) } };
      return [{ event, widgets: [widget], snapshot: scene, idle: true, playbackKey: 0 }];
    });
    return [...idle,...playing];
  });
  readonly designPlaybackKey = computed(() => this.designDraft() && (this.previewDesign() || this.timeline()) ? this.motionReplay() : 0);
  readonly designPreparedAssets = this.designAssets.asReadonly();
  rendererStarted(report: OverlayPlacementReport): void { this.mediaStarted(Number(report.id),report.widgetId,report.duration); }
  rendererEnded(report: OverlayPlacementReport,failed = false): void { this.mediaFinished(Number(report.id),report.widgetId,failed); }
  readonly dirty = computed(() => this.lookSession() ? this.lookDirty() : this.studioDirty());
  /** Unsaved Overlay Studio edits (overlays and an open alert design), whether or not a trigger look is open on top. */
  readonly studioDirty = computed(() => {
    if (!this.loaded() || this.embedded()) return false;
    if (this.recovered() || !sameJson(this.draftDocument(), this.savedDocument())) return true;
    const draft = this.lookSession() ? null : this.designDraft();
    return !!draft && !sameJson(this.designContent(draft), this.designContent(this.designs().find(d => d.id === draft.id)));
  });
  /**
   * Per overlay, from the server: OBS already plays its saved draft. Only the server decides this, because
   * publishing may change the copy it stores (e.g. custom widget pins), so comparing that copy here can't work.
   */
  private readonly liveScenes = signal<Readonly<Record<string, boolean>>>({});
  /** Each overlay's content as last saved, to tell whether it has unsaved edits of its own. */
  private readonly savedContent = signal<ReadonlyMap<string, object>>(new Map());
  readonly unpublished = computed(() => {
    const scene = this.scene();
    if (!scene?.published || this.liveScenes()[scene.id] !== true) return true;
    // The server answered for the saved draft; edits to this overlay that aren't saved yet aren't in OBS either.
    const draft = this.designDraft();
    return !sameJson(this.sceneContent(scene, draft ? this.designs().map(d => d.id === draft.id ? draft : d) : this.designs()), this.savedContent().get(scene.id));
  });
  /** What publishing this overlay would send, as the editor holds it (draft vs saved, never vs the published copy). */
  private sceneContent(scene: OverlayScene, designs: readonly AlertDesign[]): object {
    // Saving increments design revisions even if no artwork changed.
    return { width: scene.width, height: scene.height, widgets: scene.widgets, waitFor: scene.waitFor,
      designs: designs.filter(d => scene.widgets.some(w => w.designId === d.id)).map(({ revision: _revision, ...d }) => d) };
  }
  /** The texts the preview renders and their sample values. Moving or restyling layers keeps the same request. */
  private readonly previewTexts = computed(() => {
    const ownTexts = this.widgets().filter(w => w.kind === 'text').map(w => w.text || '');
    const current = this.designEvent(), user = this.sampleUser(), amount = this.sampleAmount(), tier = this.sampleTier();
    const batches = ALERT_EVENTS.map(kind => {
      const designTexts = this.designs().flatMap(d => [d.events[kind], ...(d.variants?.[kind] ?? []).map(v => v.layout)])
        .flatMap(layout => layout?.widgets.filter(w => w.kind === 'text').map(w => w.text || '') ?? []);
      return { kind, texts: [...new Set([...(kind === current ? ownTexts : []), ...designTexts])].slice(0, 100) };
    }).filter(batch => batch.texts.length);
    return { user, amount, tier, batches };
  }, { equal: sameJson });
  readonly saveStatus = computed(() => this.loading() ? 'loading' : this.busy() ? 'saving' : this.dirty() ? 'unsavedChanges'
    : this.designDraft() ? 'statusDesignSaved' : this.unpublished() ? 'statusNotLive' : 'statusLive');
  readonly designUsage = computed(() => { const id = this.designDraft()?.id; return id ? this.usage(id) : 0; });
  readonly designEventEnabled = computed(() => this.scene()?.widgets.some(w => w.visible && w.kind === 'alert'
    && w.designId === this.designDraft()?.id && w.events?.includes(this.designEvent())) ?? false);

  // ── Studio layout (view state only; nothing here is saved) ─────────────────
  private readonly theme = inject(ThemeService);
  private readonly layoutFocus = inject(LayoutFocusService);
  private readonly workspace = viewChild<ElementRef<HTMLElement>>('workspace');
  /** Below 960px the studio stacks: pinned canvas on top, one panel at a time behind bottom tabs. */
  readonly compact = signal(false);
  readonly pop = signal<StudioPop | null>(null);
  private popTrigger: HTMLElement | null = null;
  readonly testOpen = signal(false);
  readonly panels = signal(true);
  readonly addOpen = signal(true);
  readonly rightTab = signal<'layer' | 'overlay'>('layer');
  /** Phones open on Layers: what is on the overlay (and its alert designs) before any one setting. */
  readonly mobileTab = signal<MobileTab>('layers');
  /** Inspector groups the streamer folded away stay folded while hopping between layers. */
  readonly sections = signal<Record<string, boolean>>({ settings: true, position: true, appearance: true, motion: true });
  readonly workspaceSize = signal({ width: 0, height: 0 });
  readonly zoomMode = signal<'fit' | number>('fit');
  readonly fitScale = computed(() => {
    const { width, height } = this.workspaceSize();
    if (!width || !height) return 0.3;
    const pad = this.compact() ? 10 : 32, toolbar = this.compact() ? 0 : 72;
    return Math.max(0.05, Math.min((width - pad * 2) / this.canvasWidth(), (height - pad * 2 - toolbar) / this.canvasHeight()));
  });
  readonly zoom = computed(() => { const mode = this.zoomMode(); return mode === 'fit' ? this.fitScale() : mode; });
  readonly zoomPercent = computed(() => Math.round(this.zoom() * 100));
  /** Alignment guides shown while dragging, in canvas pixels. */
  readonly guides = signal<{ v: number[]; h: number[] }>({ v: [], h: [] }, { equal: sameJson });
  readonly paletteGroups = computed(() => {
    const kinds = this.palette(), listed = new Set(PALETTE_GROUPS.flatMap(g => g.kinds));
    return PALETTE_GROUPS.map(group => ({ id: group.id, kinds: group.id === 'media' ? kinds.filter(k => !listed.has(k)) : group.kinds.filter(k => kinds.includes(k)) }))
      .filter(group => group.kinds.length);
  });
  readonly dark = computed(() => this.theme.isDarkMode());
  readonly accountName = computed(() => this.auth.session()?.twitchUser.display_name || this.auth.session()?.twitchUser.login || '');
  readonly accountAvatar = computed(() => this.auth.session()?.twitchUser.profile_image_url || '');
  readonly accountAvatarFailed = signal(false);
  /** The Layers row being dragged and the row it would take the place of. */
  readonly layerDrag = signal<{ id: string; over: string } | null>(null);
  private layerGesture?: () => void;

  constructor() {
    this.seed();
    // The studio is full screen once it is open; loading, error and permission screens keep the site navbar.
    effect(() => this.layoutFocus.active.set(this.owner() && this.loaded() && !this.embedded()));
    inject(DestroyRef).onDestroy(() => this.layoutFocus.active.set(false));
    // The Manage panel lives in the lists that a design hides; it never waits armed behind an open design.
    effect(() => { if (this.designDraft()) untracked(() => this.closeManagePanel()); });
    // A delete question ends as soon as the item can't go (used again, last design, deleted elsewhere); Undo later
    // must not bring the question back armed.
    effect(() => {
      const open = this.manage(); if (!open?.confirm) return;
      const source = open.kind === 'custom' ? this.customWidgets.widgets().find(w => w.id === open.id) : undefined;
      const deletable = open.kind === 'design' ? this.canDeleteDesign(open.id) : !!source && !this.customInUse(source);
      if (!deletable) untracked(() => this.manage.set({ ...open, confirm: false }));
    });
    // Desktop hides the timeline while Test is open in a design. Playback that is running when that happens
    // (the Test button, or resizing back from the phone layout) stops instead of running out of sight.
    const hiddenPlayback = computed(() => !this.compact() && this.testOpen() && !!this.designDraft() && !!this.timeline()?.playing);
    effect(() => { if (hiddenPlayback()) untracked(() => this.closeTimeline()); });
    // The event tab strip scrolls sideways on phones: keep the open event's tab in view (also when Test switches it).
    effect(() => {
      this.designEvent(); this.designDraft();
      afterNextRender(() => {
        const strip = this.host.querySelector<HTMLElement>('.design-event-tabs'), tab = strip?.querySelector<HTMLElement>('button.active');
        if (!strip || !tab) return;
        const box = strip.getBoundingClientRect(), item = tab.getBoundingClientRect();
        if (item.left < box.left) strip.scrollLeft -= box.left - item.left + 8;
        else if (item.right > box.right) strip.scrollLeft += item.right - box.right + 8;
      }, { injector: this.injector });
    });
    afterNextRender(() => {
      const media = window.matchMedia('(max-width: 959.98px)');
      const sync = () => this.compact.set(media.matches);
      sync(); media.addEventListener('change', sync);
      this.destroyRef.onDestroy(() => media.removeEventListener('change', sync));
    });
    // Phones: whatever scrolls into view (keyboard focus, error fields) lands between the pinned canvas
    // and the save bar/tabs instead of underneath them.
    effect(onCleanup => {
      if (!this.compact() || !this.workspace() || typeof ResizeObserver === 'undefined') return;
      const root = this.scrollRoot(), canvas = this.host.querySelector('.studio__canvas'), bar = this.host.querySelector('.lf-save-bar');
      if (!canvas || !bar) return;
      const apply = () => {
        root.style.scrollPaddingTop = Math.round(canvas.getBoundingClientRect().height + 8) + 'px';
        root.style.scrollPaddingBottom = Math.round(Math.max(0, window.innerHeight - bar.getBoundingClientRect().top) + 8) + 'px';
      };
      apply();
      const observer = new ResizeObserver(apply); observer.observe(canvas); observer.observe(bar); window.addEventListener('resize', apply);
      onCleanup(() => { observer.disconnect(); window.removeEventListener('resize', apply); root.style.scrollPaddingTop = ''; root.style.scrollPaddingBottom = ''; });
    });
    // "Fit" follows the workspace size, so hiding panels or opening the test drawer re-fits the canvas.
    effect(onCleanup => {
      const element = this.workspace()?.nativeElement;
      if (!element || typeof ResizeObserver === 'undefined') return;
      const measure = () => this.workspaceSize.set({ width: element.clientWidth, height: element.clientHeight });
      const wheel = (event: WheelEvent) => { if (!event.ctrlKey && !event.metaKey) return; event.preventDefault(); if (event.deltaY < 0) this.zoomIn(); else this.zoomOut(); };
      measure();
      const observer = new ResizeObserver(measure); observer.observe(element);
      element.addEventListener('wheel', wheel, { passive: false });
      onCleanup(() => { observer.disconnect(); element.removeEventListener('wheel', wheel); });
    });
    // On the Triggers page (a `look` input) the editor opens that trigger's look and never loads Overlay Studio state.
    afterNextRender(() => void (this.lookInput() ? this.openEmbeddedLook() : this.loadSaved()));
    effect(onCleanup => {
      if (!this.loaded() || !this.channel || this.loading() || this.embedded()) return;
      // Clearing only removes this editor's own copy; an offered recovery copy stays until the user chooses.
      // A trigger look open on top never enters the copy; the overlays' own unsaved edits keep theirs.
      const draft = this.studioDirty() ? this.localDraft() : null;
      const timer = setTimeout(() => { if (draft) this.writeRecovery(draft); else this.clearRecovery(); }, 250);
      onCleanup(() => clearTimeout(timer));
    });
    effect(onCleanup => {
      // Trigger looks render their texts through the look route (see the look effect below). On the Triggers page
      // (embedded) this never runs, also while the look is loading or failed: Studio routes are owner-only.
      if (this.embedded() || this.lookSession()) return;
      const { user, amount, tier, batches } = this.previewTexts();
      // `channel` is no signal: it is set while loading, so a finished load asks again.
      this.loading();
      if (!this.channel || !batches.length) return;
      let valid = true;
      const timer = setTimeout(() => {
        // Each event updates independently, so one slow render cannot hold back the others.
        for (const { kind, texts } of batches) void this.api.render(this.channel, texts, kind, user, amount, tier).then(values => {
          if (valid) { this.rendered.update(all => ({ ...all, [kind]: Object.fromEntries(texts.map((text, i) => [text, values[i]])) })); this.astError.set(''); }
        }).catch(e => { if (valid) this.astError.set(e?.error?.message || this.t('astFailed')); });
      }, 200);
      onCleanup(() => { valid = false; clearTimeout(timer); });
    });
    // A custom widget's new revision (code editor, file replace) reaches OBS only when its overlays are published again.
    let widgetRevisions: ReadonlyMap<string, number> | null = null;
    effect(() => {
      if (this.embedded() || !this.customWidgets.list()) return;
      const next = new Map(this.customWidgets.widgets().map(widget => [widget.id, widget.revision])), previous = widgetRevisions;
      widgetRevisions = next;
      if (!previous) return;
      const changed = new Set([...previous.keys(), ...next.keys()].filter(id => previous.get(id) !== next.get(id)));
      untracked(() => {
        const affected = [...this.serverScenes.values()].filter(scene => scene.widgets.some(w => w.kind === 'custom' && changed.has(w.config?.['widgetId'] as string)));
        if (!affected.length) return;
        // New code is never in OBS yet: these overlays are not live until the API answers (and stay so if it can't).
        this.liveScenes.update(live => ({ ...live, ...Object.fromEntries(affected.map(scene => [scene.id, false])) }));
        void this.refreshLive();
      });
    });
    // Widget code saved in another tab: ask again when the Studio comes back into view.
    afterNextRender(() => {
      const visible = () => { if (document.visibilityState === 'visible') void this.refreshLive(); };
      document.addEventListener('visibilitychange', visible);
      this.destroyRef.onDestroy(() => document.removeEventListener('visibilitychange', visible));
    });
    effect(onCleanup => {
      // Notices sit next to the save bar; they fade on their own instead of piling up.
      if (!this.notice()) return;
      const timer = setTimeout(() => this.notice.set(''), 8000);
      onCleanup(() => clearTimeout(timer));
    });
    inject(DestroyRef).onDestroy(() => { this.pointer?.unbind(); this.pointer = null; this.layerGesture?.(); this.flushRecovery(); this.disposed = true; this.resetSimulation(); this.assetCache.clear(); });
  }
  /** Counted strings have a `…One` variant for 1. */
  n(key: string, count: number, params: Record<string, string | number> = {}): string { return this.t(count === 1 ? key + 'One' : key, { count, ...params }); }
  t(key: string, params?: Record<string, string | number>): string {
    this.language.currentLanguage(); return this.language.translate(`overlayStudio.${key}`, params);
  }
  toggleSnap(): void { this.snap.update(v => !v); }

  // ── Studio layout ──────────────────────────────────────────────────────────
  /** Which panes show: desktop uses the side panels/drawer state, phones show one pane per bottom tab. */
  paneOn(pane: StudioPane, device: 'desktop' | 'phone'): boolean {
    // Trigger looks have no variants and no Test drawer (the toolbar's button replays the look).
    if (this.lookSession() && (pane === 'tester' || pane === 'variants')) return false;
    const design = !!this.designDraft();
    if (device === 'phone') {
      const tab = this.mobileTab();
      switch (pane) {
        case 'layers': case 'designs': return tab === 'layers';
        // Bits looks and variants pick what you are editing: they lead the Edit tab in design mode.
        case 'variants': return tab === 'edit';
        case 'add': return tab === 'add';
        // Alert designs: the timeline follows the selected object's settings, as before.
        case 'layer': case 'timeline': return tab === 'edit';
        case 'tester': return tab === 'test';
        case 'overlay': return tab === 'more';
      }
    }
    switch (pane) {
      case 'variants': return design;
      case 'designs': return !design;
      case 'add': case 'layers': return true;
      // The dock under the canvas shows one thing at a time: Test replaces the timeline until it closes.
      case 'timeline': return design && !this.testOpen();
      case 'tester': return this.testOpen();
      case 'layer': return this.rightTab() === 'layer';
      case 'overlay': return this.rightTab() === 'overlay';
    }
  }
  /** A layer picked by the streamer (canvas or list) opens its settings, on phones too. */
  pick(id: string): void {
    this.select(id); this.rightTab.set('layer');
    if (this.compact()) this.mobileTab.set('edit');
  }
  /**
   * Clicking empty canvas clears the selection, like most design tools. Only when the press began there: a resize that
   * ends off its layer (the logo banner stops at its smallest size) also clicks the canvas, and must keep the layer selected.
   */
  onWorkspaceClick(event: MouseEvent): void {
    const target = event.target as HTMLElement | null, pressed = this.workspacePressed; this.workspacePressed = false;
    if (!target || !pressed || target.closest('.widget, .resize-handle, .studio-toolbar, .pop')) return;
    if (this.selectedId()) { this.endHistoryGroup(); this.selectedId.set(null); }
  }
  setRightTab(tab: 'layer' | 'overlay'): void { this.rightTab.set(tab); }
  /** Adding from the palette selects the new layer; on phones it also opens its settings. */
  addFromPalette(kind: WidgetKind): void {
    this.addWidget(kind); this.rightTab.set('layer'); if (this.compact()) this.mobileTab.set('edit');
    this.keepFocus();
    // A new picture or video in a look needs a file from the trigger library: pick it right away.
    if (this.lookSession() && (kind === 'image' || kind === 'video') && this.selected()?.kind === kind) this.openLookPicker(kind === 'video' ? 'video' : 'picture', { mode: 'object' });
  }
  /** The button that added a layer can leave the screen with its panel: focus then goes to the new layer on the canvas. */
  private keepFocus(): void {
    afterNextRender(() => {
      const active = document.activeElement as HTMLElement | null, id = this.selectedId();
      if (!id || active && active !== document.body && active.offsetParent) return;
      this.host.querySelector<HTMLElement>(`.widget[data-widget-id="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
    }, { injector: this.injector });
  }
  /** "Add a source → Sound" in an alert design or trigger look: the same picker as Add sound under the timeline. */
  addSoundFromPalette(): void {
    if (!this.designDraft() || !this.channel || this.busy()) return;
    // Full: show the list and its "Up to 10 sounds" note (desktop hides palette hints, so a disabled button can't say why).
    if (this.soundsFull()) { const last = this.alertSounds().at(-1)?.id; if (last) this.revealSound(last, true); return; }
    if (this.lookSession()) this.openLookPicker('sound', { mode: 'add' }); else this.soundPicker.set({ mode: 'add' });
  }
  /** A sound that was just added (or, with `limit`, the list's limit note): its settings live under the timeline (the
   * Edit tab on phones, below the object rows on narrow desktops, behind the Test drawer), so bring them into view
   * and focus its row. On phones the scroll padding keeps it between the pinned canvas and the save bar. */
  private revealSound(id: string, limit = false): void {
    if (this.compact()) this.mobileTab.set('edit'); else if (this.testOpen()) this.testOpen.set(false);
    afterNextRender(() => {
      const row = this.host.querySelector<HTMLElement>(`.studio-timeline [data-sound-id="${CSS.escape(id)}"]`); if (!row) return;
      const target = limit ? this.host.querySelector<HTMLElement>('.studio-timeline #sounds-full') ?? row : row;
      target.scrollIntoView({ block: limit ? 'nearest' : 'start', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
      row.querySelector<HTMLElement>('.sound__main')?.focus({ preventScroll: true });
    }, { injector: this.injector });
  }
  setMobileTab(tab: MobileTab): void { this.closePop(); this.mobileTab.set(tab); }
  /** What scrolls the editor: the page, or (embedded, e.g. the Triggers page look dialog) the nearest scrolling ancestor. */
  private scrollRoot(): HTMLElement {
    if (this.embedded()) for (let el = this.host.parentElement; el && el !== document.body; el = el.parentElement) {
      const overflow = getComputedStyle(el).overflowY; if (overflow === 'auto' || overflow === 'scroll') return el;
    }
    return document.documentElement;
  }
  toggleTest(): void {
    if (this.lookSession()) { void this.testDesign(); return; }
    if (this.compact()) { this.setMobileTab('test'); return; }
    // The timeline hides while Test is open, so its playback stops instead of running out of sight.
    if (!this.testOpen() && this.designDraft()) this.closeTimeline();
    this.testOpen.update(open => !open);
  }
  togglePop(pop: StudioPop, event?: Event): void {
    if (this.pop() === pop) { this.closePop(); return; }
    this.popTrigger = (event?.currentTarget as HTMLElement | null) ?? null;
    this.pop.set(pop);
    setTimeout(() => (this.host.querySelector('.pop:not([hidden]) [data-autofocus]') as HTMLElement | null)?.focus(), 0);
  }
  closePop(): void {
    if (!this.pop()) return;
    this.pop.set(null); this.popTrigger?.focus(); this.popTrigger = null;
  }
  setSection(key: string, event: Event): void {
    const open = (event.target as HTMLDetailsElement).open;
    if (this.sections()[key] !== open) this.sections.update(all => ({ ...all, [key]: open }));
  }
  zoomIn(): void { const now = this.zoom(); this.zoomMode.set(ZOOM_STEPS.find(z => z > now + 0.001) ?? ZOOM_STEPS[ZOOM_STEPS.length - 1]); }
  zoomOut(): void { const now = this.zoom(); this.zoomMode.set([...ZOOM_STEPS].reverse().find(z => z < now - 0.001) ?? ZOOM_STEPS[0]); }
  fitCanvas(): void { this.zoomMode.set('fit'); }
  toggleTheme(): void { this.theme.toggleTheme(); }
  toggleLanguage(): void { this.language.toggleLanguage(); }
  sceneLayerCount(scene: OverlayScene): number { return scene.widgets.length; }
  /**
   * Drag a row in Layers to change what shows in front; the row takes the target's place.
   * Pointer events, so it works with touch: the grip drags at once, a mouse drags the row
   * after a few pixels, and a finger holds the row briefly (a quick swipe still scrolls).
   */
  startLayerDrag(event: PointerEvent, id: string, grip = false): void {
    const target = event.target as Element;
    // The grip handles its own press first; the row then sees a gesture in progress and skips it.
    // The logo banner never leaves the top, so its row does not move.
    const pinned = this.brandBanner()?.id;
    if (event.button !== 0 || this.layerGesture || id === pinned || target.closest('.layer-toggle')) return;
    const row = (event.currentTarget as HTMLElement).closest<HTMLElement>('.layer-row')!, touch = event.pointerType !== 'mouse';
    const pointerId = event.pointerId, startX = event.clientX, startY = event.clientY;
    // A drop only applies to the overlay or design it started in.
    const scope = this.sceneId() + '|' + (this.designDraft()?.id ?? '');
    let started = false, hold: ReturnType<typeof setTimeout> | undefined, frame = 0, lastX = startX, lastY = startY;
    const scroller = (() => { for (let node = row.parentElement; node; node = node.parentElement) { const overflow = getComputedStyle(node).overflowY; if ((overflow === 'auto' || overflow === 'scroll') && node.scrollHeight > node.clientHeight) return node; } return document.scrollingElement as HTMLElement | null; })();
    const retarget = () => {
      const over = document.elementFromPoint(lastX, lastY)?.closest<HTMLElement>('.layer-row[data-layer-id]')?.dataset['layerId'];
      // Over the banner means "to the top", which is the place right under it.
      const place = over === pinned ? this.layersTopFirst().find(w => w.id !== pinned)?.id : over;
      if (place) this.layerDrag.set({ id, over: place });
    };
    // Holding near the list's edge keeps scrolling, so rows out of view can be reached.
    const edgeScroll = () => {
      const box = scroller === document.scrollingElement ? { top: 0, bottom: innerHeight } : scroller?.getBoundingClientRect();
      const step = !scroller || !box ? 0 : lastY < box.top + 48 ? -8 : lastY > box.bottom - 48 ? 8 : 0;
      if (step) { scroller!.scrollBy(0, step); retarget(); }
      frame = requestAnimationFrame(edgeScroll);
    };
    const begin = () => {
      started = true; clearTimeout(hold); this.layerDrag.set({ id, over: id });
      try { row.setPointerCapture(pointerId); } catch { /* The pointer already ended. */ }
      if (touch) navigator.vibrate?.(12);
      frame = requestAnimationFrame(edgeScroll);
    };
    const move = (e: PointerEvent) => {
      if (e.pointerId !== pointerId) return;
      if (!started) {
        if (Math.hypot(e.clientX - startX, e.clientY - startY) < (touch ? 8 : 4)) return;
        // A finger that moves before the hold is scrolling the list, not dragging.
        if (touch && !grip) { stop(); return; }
        begin();
      }
      lastX = e.clientX; lastY = e.clientY; retarget();
    };
    // While dragging, the page must not scroll under the finger (needs a non-passive listener).
    const touchMove = (e: TouchEvent) => { if (started) e.preventDefault(); };
    const contextMenu = (e: Event) => e.preventDefault();
    const up = (e: PointerEvent) => {
      if (e.pointerId !== pointerId) return;
      const drag = started ? this.layerDrag() : null; stop();
      if (drag && drag.over !== drag.id && scope === this.sceneId() + '|' + (this.designDraft()?.id ?? '')) this.reorderLayer(drag.id, drag.over);
    };
    const cancel = (e: PointerEvent) => { if (e.pointerId === pointerId) stop(); };
    const stop = () => {
      clearTimeout(hold); cancelAnimationFrame(frame); this.layerDrag.set(null); this.layerGesture = undefined;
      removeEventListener('pointermove', move); removeEventListener('pointerup', up); removeEventListener('pointercancel', cancel);
      removeEventListener('touchmove', touchMove); row.removeEventListener('contextmenu', contextMenu);
    };
    addEventListener('pointermove', move); addEventListener('pointerup', up); addEventListener('pointercancel', cancel);
    addEventListener('touchmove', touchMove, { passive: false }); row.addEventListener('contextmenu', contextMenu);
    this.layerGesture = stop;
    if (touch && !grip) hold = setTimeout(begin, 350);
  }
  private reorderLayer(id: string, targetId: string): void {
    this.updateWidgets(all => {
      const from = all.findIndex(w => w.id === id), to = all.findIndex(w => w.id === targetId);
      if (from < 0 || to < 0) return all;
      const next = [...all], [moved] = next.splice(from, 1); next.splice(to, 0, moved); return next;
    });
  }
  /**
   * Snap a grid-rounded box to the canvas edges/centre and to other visible layers
   * within 8 screen pixels; otherwise it moves on the grid.
   */
  private alignMove(id: string, x: number, y: number, width: number, height: number, pxPerUnit: number): { x: number; y: number } {
    if (!this.snap()) { this.showGuides(null, null); return { x, y }; }
    const targets = this.snaps = snapTargets(this.snaps, id, this.widgets(), this.canvasWidth(), this.canvasHeight());
    const threshold = 8 / Math.max(pxPerUnit, 0.01), vx = snapAxis(x, width, targets.x, threshold), hy = snapAxis(y, height, targets.y, threshold);
    this.showGuides(vx.guide, hy.guide);
    return { x: vx.pos, y: hy.pos };
  }
  /** At most one guide per axis; the same guides as already shown change nothing. */
  private showGuides(v: number | null, h: number | null): void {
    const shown = this.guides();
    if ((shown.v[0] ?? null) === v && (shown.h[0] ?? null) === h) return;
    this.guides.set({ v: v === null ? [] : [v], h: h === null ? [] : [h] });
  }
  /** Studio shortcuts that are not edit history: Escape, zoom and delete. Typing in fields is never intercepted. */
  private onStudioKey(event: KeyboardEvent): void {
    if (event.defaultPrevented || event.isComposing) return;
    if (event.key === 'Escape' && this.pop()) { event.preventDefault(); this.closePop(); return; }
    if (event.key === 'Escape' && this.manage() && (event.target === document.body || (event.target instanceof Element && event.target.closest('.manage, [data-manage-toggle]')))) { event.preventDefault(); this.closeManage(); return; }
    const target = event.target instanceof Element ? event.target : null;
    // Modal dialogs (code editor, import…) own their keys: Delete or zoom there never acts on the canvas underneath.
    if (!this.loaded() || !target?.closest('app-overlay-editor') || target.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"]), .manage, [data-manage-toggle], app-overlay-sounds') || this.inDialog(target, 'dialog, [role="dialog"]:not(.pop), [role="alertdialog"]')) return;
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    if ((event.key === 'Delete' || event.key === 'Backspace') && this.selected() && !this.busy()) { event.preventDefault(); this.deleteSelected(); }
    else if (event.key === '+' || event.key === '=') { event.preventDefault(); this.zoomIn(); }
    else if (event.key === '-') { event.preventDefault(); this.zoomOut(); }
    else if (event.key === '0') { event.preventDefault(); this.fitCanvas(); }
  }
  select(id: string): void { if (this.selectedId() !== id) this.endHistoryGroup(); this.selectedId.set(id); }
  value(event: Event): string { return (event.target as HTMLInputElement).value; }
  private id(prefix: string): string { return `${prefix}-${this.nextId++}`; }
  private seed(): void {
    const design = makeDesign('aurora', this.t('starterDesign'));
    this.designs.set([design]);
    this.scenes.set([makeScene('gameplay', this.t('gameplay'), design.id), makeScene('chatting', this.t('chatting'), design.id)]);
  }
  private later(fn: () => void, ms: number): ReturnType<typeof setTimeout> {
    const timer = setTimeout(() => { this.timers.delete(timer); fn(); }, ms); this.timers.add(timer); return timer;
  }
  private updateLayout(update: (layout: AlertLayout) => AlertLayout): void {
    this.edit(() => this.designDraft.update(d => {
      if (!d) return d;
      const kind = this.designEvent(), id = this.variantId();
      if (id && d.variants?.[kind]?.some(v => v.id === id)) return {...d, variants: {...d.variants, [kind]: d.variants[kind]!.map(v => v.id === id ? {...v, layout: update(v.layout)} : v)}};
      return {...d, events: {...d.events, [kind]: update(d.events[kind])}};
    }));
  }
  selectVariant(id: string | null): void {
    this.resetSimulation(); this.stopPointer(); this.endHistoryGroup(); this.variantId.set(id);
    this.selectedId.set(this.designStartLayer());
  }
  private updateVariants(update: (variants: AlertVariant[]) => AlertVariant[]): void {
    this.resetSimulation();
    this.edit(() => this.designDraft.update(d => d ? {...d, variants: {...d.variants, [this.designEvent()]: update(d.variants?.[this.designEvent()] ?? [])}} : d));
  }
  addVariant(): void {
    if (this.designEvent() === 'follow' || this.variants().length >= 10 || !this.editingLayout()) return;
    const source = this.variants().find(v => v.id === this.variantId()), id = this.id('variant');
    this.edit(() => {
      const variant: AlertVariant = {id, name: source ? source.name.slice(0, 60) + ' · ' + this.t('copy') : this.t('newVariant'), enabled: true,
        ...(this.designEvent() === 'sub' ? {tier: source?.tier ?? '2000'} : {min: source?.min ?? FIRST_LOOK_AMOUNT[this.designEvent()] ?? 10, ...(source?.max === undefined ? {} : {max: source.max})}), layout: clone(this.editingLayout()!)};
      this.updateVariants(all => [...all, variant]); this.selectVariant(id);
    }, null);
  }
  patchVariant(change: Partial<AlertVariant>): void { this.updateVariants(all => all.map(v => v.id === this.variantId() ? {...v, ...change} : v)); }
  moveVariant(direction: -1 | 1): void {
    this.edit(() => this.updateVariants(all => { const next = [...all], index = next.findIndex(v => v.id === this.variantId()), target = index + direction;
      if (index >= 0 && target >= 0 && target < next.length) [next[index], next[target]] = [next[target], next[index]]; return next; }), null);
  }
  removeVariant(): void { this.edit(() => { this.updateVariants(all => all.filter(v => v.id !== this.variantId())); this.selectVariant(null); }, null); }
  /** Bits: a look for a shared Bits rule starts as a copy of the default Bits look. */
  addBitsLook(ruleId: string): void {
    const draft = this.designDraft(); if (!draft || this.designEvent() !== 'bits') return;
    const existing = draft.variants?.bits?.find(v => v.ruleId === ruleId);
    if (existing) { this.selectVariant(existing.id); return; }
    const rule = this.bitsRules.view()?.rules.find(r => r.id === ruleId), id = this.id('look');
    const name = (rule?.name || (rule ? amountText(rule, 'en') + ' Bits' : 'Bits')).slice(0, 80);
    this.edit(() => { this.updateVariants(all => [...all, { id, name, enabled: true, ruleId, layout: clone(draft.events.bits) }]); this.selectVariant(id); }, null);
  }
  removeBitsLook(ruleId: string): void {
    const look = this.designDraft()?.variants?.bits?.find(v => v.ruleId === ruleId); if (!look) return;
    this.edit(() => { this.updateVariants(all => all.filter(v => v.id !== look.id)); if (this.variantId() === look.id) this.selectVariant(null); }, null);
  }
  previewMatchingVariant(): void {
    const draft = this.designDraft(); if (!draft) return;
    this.selectVariant(matchingVariant(draft, this.designEvent(), this.sampleRaw(), this.ruleFor(this.designEvent()))?.id ?? null); this.testDesign();
  }
  alignEdge(edge: 'left' | 'right' | 'top' | 'bottom'): void {
    const w = this.selected(); if (!w || w.locked) return;
    this.patchSelected(edge === 'left' || edge === 'right' ? {x: edge === 'left' ? 0 : this.canvasWidth() - w.width} : {y: edge === 'top' ? 0 : this.canvasHeight() - w.height});
  }
  private playingLayout(widget: OverlayWidget, kind = this.eventFor(widget)): AlertLayout | undefined {
    const design = this.designFor(widget); return design ? selectAlertLayout(design, kind, this.sampleRaw(), this.ruleFor(kind)) : undefined;
  }
  private updateWidgets(update: (widgets: OverlayWidget[]) => OverlayWidget[]): void {
    this.edit(() => {
      if (this.designDraft()) this.updateLayout(layout => ({...layout, widgets: update(layout.widgets)}));
      // The logo banner stays the top layer whatever was added or reordered.
      else this.updateScene({ widgets: pinBrandBanner(update(this.widgets())) });
      this.reconcileTests();
    });
  }
  private updateScene(changes: Partial<OverlayScene>): void {
    this.edit(() => this.scenes.update(all => all.map(s => s.id === this.sceneId() ? { ...s, ...changes } : s)));
  }
  private patch(id: string, changes: Partial<OverlayWidget>): void {
    this.updateWidgets(all => all.map(w => w.id !== id ? w : isBrandBanner(w) ? placeBrandBanner(w, changes, this.canvasSize()) : { ...w, ...changes }));
  }
  selectClipDesign(event: Event): void {
    const design = this.value(event) as ClipDesignVariant;
    if (this.selected()?.kind !== 'clip' || !CLIP_DESIGN_VARIANTS.includes(design) || this.clipDesigns().find(d => d.variant === design)?.isLocked !== false) return;
    this.patchSelected({ clipDesign: design });
  }
  setMotionChoice(field: 'enter' | 'exit' | 'loop', event: Event): void {
    const value = this.value(event);
    if (!(field === 'loop' ? ALERT_LOOPS : ALERT_TRANSITIONS).includes(value as never)) return;
    const keyframes = {...this.selected()?.keyframes}; delete keyframes[field];
    this.patchSelected({ keyframes:Object.keys(keyframes).length ? keyframes : undefined, motion: { ...this.selectedMotion(), [field]: value } });
    // Show the new choice straight away, like picking from the motion catalog does.
    if (value !== 'none') this.testDesign();
  }
  prepareAnimationCatalog(): void { this.resetSimulation(); }
  editKeyframes(changes: Partial<OverlayWidget>): void { this.resetSimulation(); this.patchSelected(changes); }
  setMotionTime(field: 'delay' | 'enterDuration' | 'exitDuration' | 'loopDuration', event: Event): void {
    const value = Number(this.value(event)); if (!Number.isFinite(value)) return;
    const min = field === 'delay' ? 0 : field === 'loopDuration' ? .2 : .1;
    // A start never passes 0.1 s before a set end.
    const end = this.selectedMotion().end, max = field === 'delay' ? (end === undefined ? 120 : Math.max(0, tenthsDown(end - .1))) : field === 'loopDuration' ? 10 : 5;
    const next = Math.max(min, Math.min(max, value));
    this.patchSelected({ motion: { ...this.selectedMotion(), [field]: next } });
    // A clamped value can equal the stored one, which leaves the binding untouched: write it back so the field
    // never shows a time that was not kept.
    (event.target as HTMLInputElement).value = String(next);
  }
  /** "Ends at": empty, or at/after the alert's end, removes `end`; otherwise at least 0.1 s after the start. */
  setMotionEnd(event: Event): void {
    const motion = this.selectedMotion(), end = this.typedEnd(event, motion.delay); if (end === null) return;
    this.patchSelected({ motion: withTime(motion, 'end', end) });
    (event.target as HTMLInputElement).value = end === undefined ? '' : String(end);
  }
  /** Reads an end field: null = not a number (ignored), undefined = remove the end. */
  private typedEnd(event: Event, start: number): number | undefined | null {
    const raw = this.value(event).trim(), duration = this.editingLayout()?.duration ?? 5;
    if (raw === '') return undefined;
    const value = Number(raw); if (!Number.isFinite(value)) return null;
    const end = Math.min(120, Math.max(.1, tenthsUp(start + .1), Math.round(value * 10) / 10));
    return end >= duration ? undefined : end;
  }
  patchSelected(changes: Partial<OverlayWidget>): void { const id = this.selectedId(); if (id) this.patch(id, changes); }
  /** Look mode's "insert who fired it": the new template text, as its own undo step. */
  insertLookText(text: string): void { if (this.lookSession() && this.selected()?.kind === 'text') this.edit(() => this.patchSelected({ text }), null); }
  /** A file picked for the sounds panel: a new sound (default settings), or a new file that keeps the sound's timing. */
  useSound(asset: DesignAsset): void {
    const target = this.soundPicker(); this.soundPicker.set(null);
    if (asset.kind !== 'audio' || target === null) return;
    if (target.mode === 'add') {
      const sounds = this.alertSounds(); if (sounds.length >= MAX_ALERT_SOUNDS) return;
      const ids = new Set(sounds.map(s => s.id)); let n = sounds.length + 1; while (ids.has('sound-' + n)) n++;
      this.changeSounds(all => [...all, { id: 'sound-' + n, assetId: asset.id, name: asset.name, volume: 1, delay: 0, fadeIn: 0, fadeOut: 0 }], null);
      this.revealSound('sound-' + n);
    } else this.changeSounds(all => all.map(s => { if (s.id !== target.id) return s; const { library: _library, ...rest } = s; return { ...rest, assetId: asset.id, name: asset.name }; }), null);
  }
  /** One sound's settings from the panel; typing in one field (or dragging the volume) stays one undo step. */
  setSound(change: SoundEdit): void { this.changeSounds(all => all.map(s => s.id === change.id ? withTime(s, change.field, change.value) : s)); }
  removeSound(id: string): void { this.changeSounds(all => all.filter(s => s.id !== id), null); }
  private changeSounds(update: (sounds: AlertSound[]) => AlertSound[], group?: object | string | null): void {
    this.resetSimulation();
    this.edit(() => this.updateLayout(layout => { const { sounds: _sounds, sound: _legacy, ...rest } = layout, sounds = update(layoutSounds(layout)); return sounds.length ? { ...rest, sounds } : rest; }), group === undefined ? this.historyGroup() : group);
  }
  useAsset(asset: DesignAsset): void {
    if (this.selected()?.kind === asset.kind) this.patchSelected({ assetId: asset.id, mediaUrl: undefined, library: undefined });
    this.assetPickerOpen.set(false);
  }
  widgetIcon(kind: WidgetKind) { return getWidgetModule(kind)?.icon ?? Layers3; }
  widgetName(widget: OverlayWidget): string { return widget.name || this.t(getWidgetModule(widget.kind)?.nameKey ?? 'canvasItem'); }
  addWidget(kind: WidgetKind, position?: { x: number; y: number }): void {
    // One logo banner per overlay: adding it again selects the one that is there.
    const banner = kind === 'brand-banner' ? this.brandBanner() : null;
    if (banner) { this.select(banner.id); return; }
    const widget = createWidget(kind, { id: this.id(kind), placement: this.widgetPlacement(), position, defaultDesignId: this.designs()[0]?.id, canvas: this.canvasSize() });
    if (!widget) return;
    // A trigger has no viewer yet: a look's new text starts as plain words, not $(user).
    if (this.lookSession() && widget.kind === 'text') widget.text = this.lookSession()!.target.name.replace(/_/g, ' ');
    this.updateWidgets(all => [...all, widget]); this.select(widget.id);
  }
  /** Places an imported widget in the current overlay; its settings start from the widget's saved values. */
  addCustomWidget(source: CustomWidgetView): void {
    if (this.designDraft()) return;
    const widget = createWidget('custom', { id: this.id('custom'), placement: 'scene' });
    if (!widget) return;
    this.updateWidgets(all => [...all, { ...widget, name: source.name, config: { widgetId: source.id } }]); this.select(widget.id);
    this.rightTab.set('layer'); if (this.compact()) this.mobileTab.set('edit');
  }
  /** Layers in this overlay that still show the widget's old name follow a rename from the code editor. */
  customWidgetRenamed(change: { id: string | null; from: string; to: string }): void {
    if (!change.id) return;
    const follows = (w: OverlayWidget) => w.kind === 'custom' && w.config?.['widgetId'] === change.id && w.name === change.from;
    if (this.widgets().some(follows)) this.updateWidgets(all => all.map(w => follows(w) ? { ...w, name: change.to } : w));
  }
  customUses(source: CustomWidgetView): number { return this.scenes().reduce((sum, scene) => sum + scene.widgets.filter(w => w.kind === 'custom' && w.config?.['widgetId'] === source.id).length, 0); }
  customHint(source: CustomWidgetView): string {
    const settings = groupFields(source.fields).reduce((sum, group) => sum + group.fields.length, 0), uses = this.customUses(source);
    return [this.n('customSettingsCount', settings), uses ? this.n('customLayerCount', uses) : ''].filter(Boolean).join(' · ');
  }
  managing(kind: 'custom' | 'design', id: string): boolean { const open = this.manage(); return open?.kind === kind && open.id === id; }
  toggleManage(kind: 'custom' | 'design', id: string): void { this.manage.set(this.managing(kind, id) ? null : { kind, id, confirm: false }); this.customError.set(''); }
  /** The Manage panel belongs to the lists beside an overlay: it closes when a design opens or the overlay changes. */
  private closeManagePanel(): void { if (this.manage()) this.manage.set(null); }
  /** A delete asks again in place; focus goes to Cancel, the safe choice (and back to Delete when cancelled). */
  askDelete(event?: Event): void { const open = this.manage(); if (open) { this.manage.set({ ...open, confirm: true }); this.focusManage('[data-manage-cancel]', event); } }
  cancelDelete(event?: Event): void { const open = this.manage(); if (open) { this.manage.set({ ...open, confirm: false }); this.focusManage('[data-manage-delete]', event); } }
  /** Escape closes the Manage panel and returns focus to its ⋯ button. */
  closeManage(): void {
    const open = this.manage(); if (!open) return;
    this.manage.set(null);
    (this.host.querySelector(`[aria-controls="${open.kind}-manage-${open.id}"]`) as HTMLElement | null)?.focus();
  }
  private focusManage(selector: string, event?: Event): void {
    const open = this.manage();
    this.focusAfterDelete(selector === '[data-manage-toggle]' && open ? `[aria-controls="${open.kind}-manage-${open.id}"]` : `.manage ${selector}`, event);
  }
  /**
   * Moves focus (e.g. when the focused row or button went away). After a keyboard press it waits for the key to come up:
   * Enter activates on keydown, and focus moved before its keyup lets the same press click the next button too.
   */
  private focusAfterDelete(selector: string, event?: Event): void {
    const go = () => setTimeout(() => (this.host.querySelector(selector) as HTMLElement | null)?.focus({ preventScroll: true }), 0);
    if (!(event instanceof MouseEvent) || event.detail !== 0) { go(); return; }
    const done = () => { clearTimeout(timer); document.removeEventListener('keyup', done, true); go(); };
    const timer = setTimeout(done, 400); document.addEventListener('keyup', done, true);
  }
  private customLayer(source: CustomWidgetView): (w: OverlayWidget) => boolean { return w => w.kind === 'custom' && w.config?.['widgetId'] === source.id; }
  /**
   * Overlays whose draft has the widget, and overlays where only the published version (what OBS shows) still has it.
   * The server keeps the widget in the account until neither has it.
   */
  customUse(source: CustomWidgetView): { drafts: string[]; live: string[] } {
    const uses = this.customLayer(source), local = this.scenes(), drafts = local.filter(scene => scene.widgets.some(uses));
    // Not in this editor's draft, but still in the saved draft or the published version (what the server checks).
    const stored = (scene: OverlayScene | undefined) => !!scene && (scene.widgets.some(uses) || !!scene.published?.widgets.some(uses));
    const live = [...local.filter(scene => !drafts.includes(scene) && (stored(scene) || stored(this.serverScenes.get(scene.id)))),
      ...[...this.serverScenes.values()].filter(scene => !local.some(s => s.id === scene.id) && stored(scene))];
    return { drafts: drafts.map(scene => scene.name), live: live.map(scene => scene.name) };
  }
  customInUse(source: CustomWidgetView): boolean { const use = this.customUse(source); return use.drafts.length + use.live.length > 0; }
  /** The overlay being edited has the widget in its draft. */
  customHere(source: CustomWidgetView): boolean { return !this.designDraft() && this.widgets().some(this.customLayer(source)); }
  /** "Remove from this overlay" takes its layers off this draft only (Undo and Save as for any layer); the widget stays in the account. */
  removeCustomHere(source: CustomWidgetView, event?: Event): void {
    const uses = this.customLayer(source);
    this.updateWidgets(all => all.filter(w => !uses(w)));
    if (!this.widgets().some(w => w.id === this.selectedId())) this.selectedId.set(this.widgets().at(-1)?.id ?? null);
    this.notice.set('customRemovedHere');
    // The button just went away with the layers: focus stays on this widget's ⋯.
    this.focusAfterDelete(`[aria-controls="custom-manage-${source.id}"]`, event);
  }
  /** Deletes the widget from the account (second tap of "Delete from my account"); only offered once no overlay has it. */
  async deleteCustomWidget(source: CustomWidgetView): Promise<void> {
    if (this.customInUse(source) || this.customBusy()) return;
    this.customBusy.set(source.id); this.customError.set('');
    try {
      await this.customWidgets.remove(source.id);
      // Gone for good: Undo must not bring back a layer the server would refuse to save (and neither may a layer
      // that Undo restored while the request was on its way).
      const gone = this.customLayer(source), keep = <T extends { widgets: OverlayWidget[] }>(scene: T): T => ({ ...scene, widgets: scene.widgets.filter(w => !gone(w)) });
      this.history.rewrite(step => ({ ...step, document: { ...step.document, scenes: step.document.scenes.map(keep) } }));
      if (this.scenes().some(scene => scene.widgets.some(gone))) this.scenes.update(all => all.map(keep));
      this.notice.set('customDeleted');
      if (this.managing('custom', source.id)) { this.manage.set(null); this.focusAfterDelete('[data-custom-import]'); }
    }
    catch (e) {
      this.customError.set(apiMessage(e) || this.t('customDeleteFailed'));
      // The refusal shows in this widget's panel, back on its first step.
      if (this.managing('custom', source.id)) { this.manage.set({ kind: 'custom', id: source.id, confirm: false }); this.focusManage('[data-manage-toggle]'); }
    }
    finally { this.customBusy.set(''); }
  }
  private sampleAlertToWidgets(kind: AlertEvent): void {
    const name = this.sampleUser().trim().slice(0, 40) || 'Luna', amount = Math.max(1, Math.round(Number(this.sampleAmount()) || 100));
    // A gifted-subs sample is a gift of {amount} subs, as custom widgets get it from Twitch.
    const gift = kind === 'sub' && this.sampleTier() === 'gift';
    const base = testAlert(gift ? 'giftBulk' : kind === 'bits' ? 'bits' : kind === 'raid' ? 'raid' : kind === 'sub' ? 'sub' : 'follow');
    const tier = (gift ? '1000' : this.sampleTier()) as '1000' | '2000' | '3000';
    this.widgetEnv.emit({ type: 'alert', data: { ...base, user: { id: 'test-' + name.toLowerCase(), login: name.toLowerCase(), name },
      amount: kind === 'bits' || kind === 'raid' || gift ? amount : 1, message: kind === 'bits' ? `Cheer${amount}` : base.message, ...(kind === 'sub' ? { tier } : {}) } });
  }
  /** Custom widget tests go to the preview, or (after a confirmation) to this overlay in OBS. */
  readonly widgetTestTarget = signal<'preview' | 'obs'>('preview');
  readonly widgetTestBusy = signal(false);
  setWidgetTestTarget(target: 'preview' | 'obs'): void {
    if (target === 'obs' && this.widgetTestTarget() !== 'obs') {
      // Tests reach the published version, so only an overlay that was never published blocks them.
      if (!this.scene()?.published) { this.error.set(this.t('testPublishFirst')); return; }
      if (!window.confirm(this.t('widgetTestsObsConfirm', { overlay: this.scene().name }))) return;
    }
    this.widgetTestTarget.set(target);
  }
  private async sendWidgetTest(event: DimaEvent | null): Promise<void> {
    if (!event) return;
    if (this.widgetTestTarget() === 'preview') { this.revealStage(); this.widgetEnv.emit(event); return; }
    if (this.widgetTestBusy()) return;
    this.widgetTestBusy.set(true); this.error.set('');
    try {
      await this.api.request('POST', `${this.channel}/widget-test`, { sceneId: this.sceneId(), type: event.type, data: event.data });
      this.notice.set('testSent');
      // Then the totals that alert leads to, for widgets that read session data (best effort: maybe none listen).
      const session = event.type === 'alert' ? this.widgetEnv.obsSessionAfter(event.data) : null;
      if (session) void this.api.request('POST', `${this.channel}/widget-test`, { sceneId: this.sceneId(), type: 'session', data: session }).catch(() => {});
    } catch (e) { this.error.set((e as { error?: { message?: string } })?.error?.message || this.t('testPlaybackError')); }
    finally { this.widgetTestBusy.set(false); }
  }
  sendWidgetChat(kind: ChatTest): void { void this.sendWidgetTest(this.widgetEnv.chatTest(kind)); }
  sendWidgetAlert(kind: AlertTest): void { void this.sendWidgetTest(this.widgetEnv.alertTest(kind)); }
  deleteWidgetMessage(): void { void this.sendWidgetTest(this.widgetEnv.deleteTest()); }
  clearWidgetChat(): void { void this.sendWidgetTest(this.widgetEnv.clearTest()); }
  /** Bot events and live state the overlay's custom widgets ask for (widget.json `uses`). */
  readonly botTests = computed(() => {
    const uses = new Set(this.widgets().filter(widget => widget.kind === 'custom').flatMap(widget => this.customWidgets.widget(widget.config?.['widgetId'])?.manifest?.uses ?? []));
    return BOT_TEST_USES.filter(([, use]) => uses.has(use)).map(([kind]) => kind);
  });
  sendBotTest(kind: BotTestKind): void {
    if (!isStateTest(kind)) {
      // Paired events (TTS, pet, duel, roulette) send their second half a few seconds later, like the real ones.
      const { now, later } = botTestEvents(kind);
      void this.sendWidgetTest(now);
      if (later) setTimeout(() => void this.sendWidgetTest(later), 3000);
    } else {
      const value = testState(kind);
      if (this.widgetTestTarget() === 'preview') { this.revealStage(); this.widgetEnv.setState(kind, value); }
      else void this.sendWidgetTest({ type: 'state', data: { name: kind, value } });
    }
  }
  /**
   * "Replay recent chat": the channel's last 20 messages (text only), in order, a little apart. Preview only: stored
   * history keeps messages moderators deleted, which must never reach the stream.
   */
  readonly replaying = signal(false);
  async replayChat(): Promise<void> {
    if (this.replaying() || this.widgetTestTarget() !== 'preview') return;
    this.replaying.set(true); this.error.set('');
    try {
      const { messages } = await this.customWidgets.chatHistory();
      if (!messages.length) { this.notice.set('widgetTestReplayEmpty'); return; }
      this.revealStage();
      for (const message of messages) {
        this.widgetEnv.emit({ type: 'chat', data: message });
        await new Promise(resolve => setTimeout(resolve, 150));
      }
    } catch { this.error.set(this.t('widgetTestReplayFailed')); }
    finally { this.replaying.set(false); }
  }
  /** "Send a signal": what $(widget.signal name value) would send, from you. */
  readonly signalName = signal('');
  readonly signalValue = signal('');
  /** Signals the overlay's widgets declare in widget.json (quick picks). */
  private readonly shareLayers = effect(() => { const layers = this.widgets(); untracked(() => this.widgetEnv.sceneLayers.set(layers)); });
  readonly declaredSignals = computed(() => [...new Set(this.widgets().filter(w => w.kind === 'custom')
    .flatMap(w => this.customWidgets.widget(w.config?.['widgetId'])?.manifest?.signals?.map(s => s.name) ?? []))].slice(0, 12));
  sendWidgetSignal(): void {
    const name = this.signalName().trim().toLowerCase();
    if (!/^[a-z0-9_]{1,40}$/.test(name)) { this.error.set(this.t('widgetTestSignalInvalid')); return; }
    this.error.set('');
    const user = this.auth.session()?.twitchUser;
    void this.sendWidgetTest(this.widgetEnv.signalTest(name, this.signalValue(), null,
      { id: this.channel, login: user?.login ?? this.streamer, name: user?.display_name ?? this.streamer }));
  }
  onPaletteDrag(event: DragEvent, kind: WidgetKind): void { event.dataTransfer?.setData('application/x-overlay-widget', kind); }
  onCanvasDragOver(event: DragEvent): void { event.preventDefault(); }
  onCanvasDrop(event: DragEvent): void {
    event.preventDefault(); const kind = event.dataTransfer?.getData('application/x-overlay-widget') as WidgetKind;
    if (!this.palette().includes(kind)) return;
    const r = (event.currentTarget as HTMLElement).getBoundingClientRect();
    this.addWidget(kind, { x: this.round((event.clientX-r.left)/r.width*this.canvasWidth()), y: this.round((event.clientY-r.top)/r.height*this.canvasHeight()) });
  }
  startPointer(event: PointerEvent, widget: OverlayWidget, action: 'move' | 'resize'): void {
    if (this.busy() || widget.locked || event.button !== 0) return;
    // Touch: the first tap only selects, so swiping across the canvas still scrolls the page.
    if (event.pointerType === 'touch' && action === 'move' && this.selectedId() !== widget.id) { this.pick(widget.id); return; }
    event.preventDefault(); event.stopPropagation();
    const canvas = (event.currentTarget as HTMLElement).closest('.stage')?.getBoundingClientRect();
    // Cancelling pointerdown also cancels the browser's focus; focus the source so arrow keys work next.
    ((event.currentTarget as HTMLElement).closest('.widget') as HTMLElement | null)?.focus({ preventScroll: true });
    if (!canvas) return;
    // A new press replaces a drag still in progress (e.g. a second finger), which ends cleanly first.
    this.stopPointer(); this.pick(widget.id); this.workspacePressed = false;
    // The window hears the drag only while it lasts, and only from the pointer that started it.
    const unbind = followPointer(window, event.pointerId, e => this.onPointerMove(e), () => this.stopPointer());
    this.pointer = { id: widget.id, scope: this.editScope(), action, startX: event.clientX, startY: event.clientY, original: { ...widget }, canvas, unbind };
  }
  /** The overlay or design layout being edited: a drag only applies where it started. */
  private editScope(): string { return [this.sceneId(), this.designDraft()?.id ?? '', this.designEvent(), this.variantId() ?? ''].join('|'); }
  private onPointerMove(event: PointerEvent): void {
    const s = this.pointer; if (!s) return;
    // A mouse or pen released where the page couldn't see it (outside the window) still ends the drag.
    if (event.pointerType !== 'touch' && !(event.buttons & 1)) { this.stopPointer(); return; }
    if (this.busy() || this.loading()) return;
    // Another overlay or design is showing, or the layer is gone: the drag is over.
    const current = this.widgets().find(w => w.id === s.id);
    if (!current || s.scope !== this.editScope()) { this.stopPointer(); return; }
    const dx = (event.clientX-s.startX)/s.canvas.width*this.canvasWidth(), dy = (event.clientY-s.startY)/s.canvas.height*this.canvasHeight();
    const canvas = this.canvasSize(), moved: Partial<OverlayWidget> = s.action === 'move'
      ? this.alignMove(s.id, this.round(s.original.x+dx), this.round(s.original.y+dy), s.original.width, s.original.height, s.canvas.width/this.canvasWidth())
      : isBrandBanner(current) ? { width: this.round(dragBannerWidth(s.original, dx, dy)) }
      : { width: Math.max(MIN_OBJECT_SIZE,this.round(s.original.width+dx)), height: Math.max(MIN_OBJECT_SIZE,this.round(s.original.height+dy)) };
    // The logo banner keeps its aspect ratio, its smallest size and its place inside the canvas.
    const placed = isBrandBanner(current) ? placeBrandBanner(current, moved, canvas, s.action === 'resize') : null;
    const changes = placed ? { x: placed.x, y: placed.y, width: placed.width, height: placed.height } : moved;
    // Sub-unit pointer moves round to the same geometry: no new document, so nothing downstream recomputes.
    if (Object.entries(changes).every(([key, value]) => current[key as keyof OverlayWidget] === value)) return;
    this.patch(s.id, changes);
  }
  /** Ends the drag (pointer up or cancelled, window blurred, another overlay or design opened) and removes its listeners. */
  stopPointer(): void {
    const s = this.pointer;
    if (s) { this.pointer = null; s.unbind(); this.endHistoryGroup(); }
    this.snaps = null; this.showGuides(null, null);
  }
  onWidgetKeydown(event: KeyboardEvent, widget: OverlayWidget): void {
    if (event.target !== event.currentTarget) return;
    if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); this.pick(widget.id); return; }
    if ((event.key === 'Delete' || event.key === 'Backspace') && this.selectedId() === widget.id) { event.preventDefault(); this.deleteSelected(); return; }
    const moves: Record<string, number[]> = { ArrowLeft: [-1,0], ArrowRight: [1,0], ArrowUp: [0,-1], ArrowDown: [0,1] };
    const current = this.widgets().find(w => w.id === widget.id);
    const move = moves[event.key]; if (!move || !current || current.locked) return;
    event.preventDefault(); this.select(widget.id); const step = this.snap() ? 10 : 1;
    this.edit(() => this.patch(widget.id, { x: current.x+move[0]*step, y: current.y+move[1]*step }), 'nudge:' + widget.id);
  }
  /** The resize corner with the keyboard: right and down grow the layer, left and up shrink it (the logo banner keeps its shape). */
  onResizeKeydown(event: KeyboardEvent, widget: OverlayWidget): void {
    const grow: Record<string, number[]> = { ArrowLeft: [-1,0], ArrowRight: [1,0], ArrowUp: [0,-1], ArrowDown: [0,1] };
    const current = this.widgets().find(w => w.id === widget.id), by = grow[event.key];
    if (!by || !current || current.locked || event.ctrlKey || event.metaKey || event.altKey) return;
    event.preventDefault(); event.stopPropagation(); const step = this.nudgeStep();
    this.edit(() => {
      if (isBrandBanner(current)) this.patch(widget.id, { width: current.width + (by[0] + by[1]) * step });
      else this.patch(widget.id, { width: Math.max(MIN_OBJECT_SIZE, current.width + by[0]*step), height: Math.max(MIN_OBJECT_SIZE, current.height + by[1]*step) });
    }, 'resize:' + widget.id);
  }
  /** Touch-friendly alternative to dragging: consecutive taps are one undo step. */
  nudge(dx: number, dy: number): void {
    const item = this.selected(); if (!item || item.locked) return;
    const step = this.nudgeStep();
    this.edit(() => this.patch(item.id, { x: item.x + dx * step, y: item.y + dy * step }), 'nudge:' + item.id);
  }
  center(axis: 'x' | 'y'): void {
    const item = this.selected(); if (!item || item.locked) return;
    this.endHistoryGroup();
    this.patch(item.id, axis === 'x' ? { x: Math.round((this.canvasWidth() - item.width) / 2) } : { y: Math.round((this.canvasHeight() - item.height) / 2) });
  }
  setExactOpen(event: Event): void { this.exactOpen.set((event.target as HTMLDetailsElement).open); }
  updateDimension(field: Dimension, event: Event): void {
    const number = Number(this.value(event)); if (!Number.isFinite(number) || !this.value(event)) return;
    this.patchSelected({ [field]: Math.max(field === 'width' || field === 'height' ? MIN_OBJECT_SIZE : -16000, Math.min(16000, Math.round(number))) });
  }
  updateCanvas(field: 'width' | 'height', event: Event): void {
    const number = Number(this.value(event)); if (!Number.isFinite(number) || number < 100 || number > 7680) return;
    this.edit(() => {
      if (this.designDraft()) { this.designDraft.update(d => d ? { ...d, [field]: Math.round(number) } : d); return; }
      const banner = this.brandBanner();
      this.updateScene({ [field]: Math.round(number) });
      if (!banner) return;
      // The logo banner refits the new canvas from where it was before this field was touched, so the sizes typed on the
      // way (192 before 1920) never shrink or move it for good.
      const before = this.bannerBeforeCanvas?.scene === this.sceneId() ? this.bannerBeforeCanvas.banner : banner;
      this.bannerBeforeCanvas = { scene: this.sceneId(), banner: before };
      const placed = placeBrandBanner(before, {}, this.canvasSize());
      this.updateScene({ widgets: this.widgets().map(w => w.id === placed.id ? placed : w) });
    });
  }
  /** The overlay's DomDimaBot logo banner, if it has one (alert designs and looks never do). */
  readonly brandBanner = computed(() => this.designDraft() ? null : this.scene()?.widgets.find(isBrandBanner) ?? null);
  private readonly canvasSize = computed(() => ({ width: this.canvasWidth(), height: this.canvasHeight() }));
  private bannerBeforeCanvas: { scene: string; banner: OverlayWidget } | null = null;
  readonly isBanner = isBrandBanner;
  /** Where the discount card shows: the Overlay settings, or the banner's own settings. One place at a time, so one check runs. */
  readonly offerIn = computed(() => {
    if (this.designDraft() || this.embedded()) return null;
    const device = this.compact() ? 'phone' : 'desktop';
    return this.paneOn('overlay', device) ? 'overlay' : this.paneOn('layer', device) && isBrandBanner(this.selected()) ? 'layer' : null;
  });
  /** The selected banner's smallest and largest size on this canvas, for the size slider and its hint. */
  readonly bannerLimits = computed(() => {
    const item = this.brandBanner(); if (!item) return null;
    const spec = bannerSpec(item), { min, max } = bannerWidths(spec, this.canvasSize());
    return { min, max, minHeight: brandBannerHeight(spec, min), pct: max > min ? Math.max(0, Math.min(1, (item.width - min) / (max - min))) : 0 };
  });
  /** The banner's size slider: the width; the height follows, and it moves back inside when it would stick out. */
  setBannerWidth(event: Event): void {
    const banner = this.brandBanner(), width = Number(this.value(event));
    if (banner && !banner.locked && Number.isFinite(width)) this.patch(banner.id, { width });
  }
  /** Exact X, Y or W of the banner, once typed: numbers outside its limits become the nearest allowed one. */
  setBannerDimension(field: 'x' | 'y' | 'width', event: Event): void {
    const input = event.target as HTMLInputElement, banner = this.brandBanner(); if (!banner) return;
    const number = Number(input.value);
    if (input.value && Number.isFinite(number)) this.patch(banner.id, { [field]: Math.round(number) });
    input.value = String(this.brandBanner()?.[field] ?? banner[field]);
  }
  setTriggerPlacement(event: Event): void {
    const mode = this.value(event);
    if (this.selected()?.kind !== 'trigger' || (mode !== 'fixed' && mode !== 'random')) return;
    this.patchSelected({ triggerPlacement: { mode, margin: this.selected()?.triggerPlacement?.margin ?? 24 } });
  }
  setTriggerMargin(event: Event): void {
    const widget = this.selected(), input = event.target as HTMLInputElement, margin = Number(input.value);
    if (widget?.kind !== 'trigger' || widget.triggerPlacement?.mode !== 'random') return;
    if (!input.value || !Number.isFinite(margin)) { input.value = String(widget.triggerPlacement.margin); return; }
    this.patchSelected({ triggerPlacement: { mode: 'random', margin: Math.max(0, Math.min(500, Math.round(margin))) } });
  }
  rename(event: Event): void {
    const name = this.value(event).trim().slice(0,80); if (!name) return;
    this.edit(() => { if (this.designDraft()) this.designDraft.update(d => d ? { ...d, name } : d); else this.updateScene({ name }); });
  }
  toggleVisibility(id: string): void { const w = this.widgets().find(w => w.id === id); if(w && !isBrandBanner(w)) this.patch(id,{visible:!w.visible}); }
  toggleLock(id: string): void { const w = this.widgets().find(w => w.id === id); if(w) this.patch(id,{locked:!w.locked}); }
  duplicateSelected(): void {
    const w = this.selected(); if(!w || isBrandBanner(w)) return;
    const copy = { ...clone(w), id:this.id(w.kind), x:w.x+30,y:w.y+30,locked:false };
    this.updateWidgets(all=>[...all,copy]); this.select(copy.id);
  }
  deleteSelected(): void {
    this.updateWidgets(all=>all.filter(w=>w.id!==this.selectedId())); this.selectedId.set(this.widgets().at(-1)?.id ?? null);
    // The focused source or button just disappeared: keep focus in the studio so Ctrl+Z still undoes.
    (this.host.querySelector('.workspace') as HTMLElement | null)?.focus({ preventScroll: true });
  }
  moveLayer(direction: -1 | 1): void {
    const all=[...this.widgets()], index=all.findIndex(w=>w.id===this.selectedId()), next=index+direction;
    if(index<0||next<0||next>=all.length||isBrandBanner(all[index])||isBrandBanner(all[next])) return;
    [all[index],all[next]]=[all[next],all[index]]; this.updateWidgets(()=>all);
  }
  switchScene(id: string): void { if (id === this.sceneId()) return; this.closeManagePanel(); this.layerGesture?.(); this.stopPointer(); this.endHistoryGroup(); this.confirmRotate.set(false); this.confirmDelete.set(false); this.resetSimulation(); this.sceneId.set(id); this.selectedId.set(this.widgets()[0]?.id ?? null); this.saved.set(false); }
  newScene(): void {
    const scene=makeScene(this.id('overlay'),this.t('newOverlay'),this.designs()[0].id); scene.widgets=[]; scene.publicId='';
    this.stopPointer(); this.edit(() => { this.scenes.update(all=>[...all,scene]); this.sceneId.set(scene.id); this.selectedId.set(null); this.resetSimulation(); }, null);
  }
  openDesign(id?: string): void {
    if (this.designDraft() && this.dirty() && !window.confirm(this.t('discardDesign'))) return;
    this.stopPointer(); this.endHistoryGroup(); this.resetSimulation();
    // A new design starts from the Dima default alerts (the ones new accounts get), written in the Studio's language.
    if (!id && this.designsFull()) return;
    const design=this.designs().find(d=>d.id===id) ?? withDesignSoundLists(makeDefaultDesign(this.id('design'),this.t('newDesign'),this.language.currentLanguage()==='es'?'es':'en'));
    this.designDraft.set(clone(design)); this.variantId.set(null); this.designEvent.set('follow'); this.selectedId.set(this.designStartLayer()); this.saved.set(false);
    // Opening a design is to edit it: show the object's settings (and, on phones, its timeline).
    this.rightTab.set('layer'); if (this.compact()) this.mobileTab.set('edit');
  }
  async closeDesign(): Promise<void> { if (!await this.saveDesign()) return; this.stopPointer(); this.endHistoryGroup(); this.resetSimulation(); this.designDraft.set(null); this.selectedId.set('alert-1'); this.previewDesign.set(false); this.saved.set(false); if (this.compact()) this.mobileTab.set('layers'); }
  setDesignEvent(event: AlertEvent): void { this.resetSimulation(); this.stopPointer(); this.endHistoryGroup(); this.designEvent.set(event); this.variantId.set(null); this.selectedId.set(this.designStartLayer()); }
  /** A design opens on its first text, what streamers change first (the old two-part starter had it second, after the art). */
  private designStartLayer(): string | null { const all = this.widgets(); return (all.find(w => w.kind === 'text') ?? all[1] ?? all[0])?.id ?? null; }
  async saveDesign(asCopy=false): Promise<boolean> {
    const draft=this.designDraft(); if(!draft || (asCopy && this.designsFull())) return false;
    const saved={...clone(draft),id:asCopy?this.id('design'):draft.id,name:asCopy?`${draft.name} · ${this.t('copy')}`:draft.name,revision:asCopy?1:draft.revision+1};
    const update = () => {
      this.designs.update(all=>all.some(d=>d.id===saved.id)?all.map(d=>d.id===saved.id?saved:d):[...all,saved]);
      this.designDraft.set(clone(saved));
    };
    if (asCopy) this.edit(update, null); else update();
    if (!await this.persist()) return false; this.notice.set('designSaved'); return true;
  }
  /** Overlays whose draft has an Alerts layer on this design (the server refuses to save a layer without its design). */
  designOverlays(id: string): string[] { return this.scenes().filter(scene => scene.widgets.some(w => w.designId === id)).map(scene => scene.name); }
  /** Overlays whose draft no longer uses it but whose published version does: OBS keeps its own copy until the next publish. */
  designLive(id: string): string[] { return this.scenes().filter(scene => !scene.widgets.some(w => w.designId === id) && !!scene.published?.widgets.some(w => w.designId === id)).map(scene => scene.name); }
  canDeleteDesign(id: string): boolean { return this.designs().length > 1 && !this.designOverlays(id).length && this.designs().some(d => d.id === id); }
  /**
   * Second tap of "Delete design": an edit like any other (Save makes it final, Undo or Reload bring it back), so it
   * never saves other unsaved changes along with it.
   */
  deleteDesign(id: string, event?: Event): void {
    if (this.busy() || !this.canDeleteDesign(id)) return;
    this.stopPointer(); this.endHistoryGroup();
    this.edit(() => this.designs.update(all => all.filter(d => d.id !== id)), null);
    this.manage.set(null); this.notice.set('designDeleted'); this.focusAfterDelete('[data-new-design]', event);
  }
  useDesign(id: string): void { this.edit(() => { this.addWidget('alert'); this.patchSelected({designId:id}); }, null); }
  designFor(widget: OverlayWidget): AlertDesign | undefined { return this.designs().find(d=>d.id===widget.designId); }
  usage(id: string): number { return this.scenes().filter(s=>s.widgets.some(w=>w.designId===id)).length; }
  toggleEvent(event: AlertEvent): void { const events=this.selected()?.events??[]; this.patchSelected({events:events.includes(event)?events.filter(e=>e!==event):[...events,event]}); }
  enableDesignEvent(): void {
    const design = this.designDraft(); if (!design) return;
    const widget = this.scene().widgets.find(w => w.kind === 'alert' && w.designId === design.id);
    if (!widget) return;
    this.updateScene({ widgets: this.scene().widgets.map(w => w.id === widget.id
      ? { ...w, visible: true, events: [...new Set([...(w.events ?? []), this.designEvent()])] } : w) });
  }
  designLinked(): boolean { return this.scene().widgets.some(w => w.kind === 'alert' && w.designId === this.designDraft()?.id); }
  toggleWait(kind: EventKind): void { const wait=this.scene().waitFor; this.updateScene({waitFor:wait.includes(kind)?wait.filter(e=>e!==kind):[...wait,kind]}); }
  updateDuration(event: Event): void {
    const value=Number(this.value(event)); if(!Number.isFinite(value)) return;
    this.resetSimulation();
    this.updateLayout(layout => ({...layout, duration: Math.max(1,Math.min(120,value))}));
  }
  renderText(text='$(user)', widget?: OverlayWidget, kind: AlertEvent = widget?.kind === 'alert' ? this.eventFor(widget) : this.designEvent()): string {
    const event = widget && [this.active(), ...this.parallel()].find(e => e && !e.preparing && widget.events?.includes(e.kind as AlertEvent));
    const prepared = widget && this.designDraft() && (this.previewDesign() || this.timeline()) ? this.playbackTexts() : event?.texts;
    return prepared?.[text] ?? this.rendered()[kind]?.[text] ?? text;
  }
  alertLayout(widget: OverlayWidget): OverlayWidget[] { return this.playingLayout(widget)?.widgets ?? []; }
  eventFor(widget: OverlayWidget): AlertEvent {
    const playing=[this.active(),...this.parallel()].find(e=>e&&widget.events?.includes(e.kind as AlertEvent));
    return playing?.kind as AlertEvent ?? widget.events?.[0] ?? 'follow';
  }
  isPlaying(widget: OverlayWidget): boolean {
    return this.designDraft()?this.previewDesign():[this.active(),...this.parallel()].some(e=>e&&!e.preparing&&(widget.kind===e.kind && (!e.targets || e.targets.includes(widget.id)) || widget.kind==='alert'&&widget.events?.includes(e.kind as AlertEvent)));
  }
  changeTestChannel(event: Event): void { this.resetSimulation(); this.channelChoice.set(this.value(event)); }
  testBusy(kind: EventKind): boolean {
    return (kind === 'clip' || kind === 'trigger' || kind === 'tts') && [...this.queue(), this.active(), ...this.parallel()].some(e => e?.kind === kind);
  }
  mediaEvents(widget: OverlayWidget): MockEvent[] {
    if (this.designDraft()) return [];
    return [this.active(), ...this.parallel()].filter((e): e is MockEvent => Boolean(e?.media && e.targets?.includes(widget.id)));
  }
  previewPlacement(widget: OverlayWidget): OverlayWidget {
    return this.mediaEvents(widget).find(event => event.kind === 'trigger')?.placements?.find(w => w.id === widget.id) ?? widget;
  }
  /** Tests play on the canvas; on phones the test buttons sit below it, so bring it back into view. */
  private revealStage(): void {
    const stage = this.host.querySelector('.stage');
    if (!stage || typeof window === 'undefined') return;
    const box = stage.getBoundingClientRect();
    if (box.top >= 0 && box.bottom <= window.innerHeight) return;
    stage.scrollIntoView({ block: 'center', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
  }
  previewWidget(kind: EventKind): void {
    if (ALERT_EVENTS.includes(kind as AlertEvent)) this.designEvent.set(kind as AlertEvent);
    if (this.testBusy(kind)) return;
    if (kind === 'trigger') this.testTriggerRetry.update(n => n + 1);
    this.revealStage();
    // Custom widgets get the same sample alert (viewer, amount and tier from the Test drawer); their SDK has no watch streaks or mod anniversaries yet.
    const widgetAlert = ALERT_EVENTS.includes(kind as AlertEvent) && !isAddedAlertEvent(kind) && this.customLayers();
    if (widgetAlert) this.sampleAlertToWidgets(kind as AlertEvent);
    const real = kind === 'clip' || kind === 'trigger' || kind === 'tts',channel = this.testChannel();
    if (real && (!this.auth.hasValidSession() || !channel)) { this.notice.set('testSignIn'); return; }
    const targets = real ? this.widgets().filter(w => w.visible && w.kind === kind).map(w => w.id) : alertPlacementIds(this.widgets(),kind);
    if (!targets.length) { if (!widgetAlert) this.notice.set('testAddSource'); return; }
    const event: MockEvent = {id:this.nextId++,kind,serialized:this.scene().waitFor.includes(kind),preparing:true,targets,...(real && channel ? {channel:{...channel}} : {})};
    this.queue.update(queue => [...queue,event]); this.runNext();
  }
  private runNext(): void {
    const occupied = new Set([this.active(),...this.parallel()].flatMap(event => event?.originalTargets ?? event?.targets ?? []).filter(id => this.widgets().some(w => w.id === id && w.kind === 'alert')));
    let index: number;
    while ((index = this.queue().findIndex(event => (!event.serialized || !this.active()) && !(event.targets ?? []).some(id => occupied.has(id)))) >= 0) {
      const event = this.queue()[index]; this.queue.update(queue => queue.filter((_,i) => i !== index));
      if (event.serialized) this.active.set(event); else this.parallel.update(all => [...all,event]);
      for (const id of event.targets ?? []) if (this.widgets().some(w => w.id === id && w.kind === 'alert')) occupied.add(id);
      this.startEvent(event);
    }
  }
  private startEvent(event: MockEvent): void {
    const visible = new Set(this.widgets().filter(w => w.visible).map(w => w.id)),targets = event.targets?.filter(id => visible.has(id)) ?? [];
    if (!targets.length) { this.finishEvent(event.id); return; }
    const job: MediaJob = {pending:new Set(targets),started:new Set(),timers:new Map()}; this.jobs.set(event.id,job);
    const snapshot = clone(this.renderScene());
    let canceled = false; job.cancel = () => { canceled = true; };
    if (!event.channel) {
      void this.prepareAlert('event-'+event.id,event.kind as AlertEvent).then(async texts => {
        if (!texts || canceled || !this.jobs.has(event.id)) { if (!canceled) this.finishEvent(event.id); return; }
        const layouts = Object.fromEntries(snapshot.widgets.filter(w => targets.includes(w.id)).flatMap(widget => {
          const design = snapshot.designs.find(d => d.id === widget.designId); if (!design) return [];
          const layout = selectAlertLayout(design,event.kind as AlertEvent,this.sampleRaw(),this.ruleFor(event.kind as AlertEvent));
          return [[design.id,{...layout,widgets:layout.widgets.map(layer => layer.kind === 'text' ? {...layer,text:texts[layer.text || ''] ?? layer.text} : layer)}]];
        }));
        const assets = await this.prepareAssets(Object.values(layouts),() => !canceled && this.jobs.has(event.id));
        if (canceled || !this.jobs.has(event.id)) { assets.forEach(asset => asset.release()); return; }
        this.mountEvent({...event,preparing:false,texts,layouts,snapshot,assets},targets);
      }); return;
    }
    this.notice.set('preparingTest');
    const widgets = snapshot.widgets.filter(w => targets.includes(w.id));
    const triggerIds = widgets.some(w => w.triggerIds === undefined) ? undefined : [...new Set(widgets.flatMap(w => w.triggerIds ?? []))];
    if (event.kind === 'trigger' && triggerIds?.length === 0) { this.notice.set('noMatchingTriggers'); this.finishEvent(event.id); return; }
    // A trigger chosen in the Test panel ("Any trigger" sends none: the server picks one).
    const triggerId = event.kind === 'trigger' ? this.chosenTestTrigger() : undefined;
    void this.api.request<{media?:TestMedia;triggerId?:string;text?:string;look?:TriggerLook}>('POST',`${this.channel}/test`,{
      kind:event.kind,destination:'preview',sceneId:this.sceneId(),triggerIds,...(triggerId ? {triggerId} : {}),language:this.language.currentLanguage()
    },90000).then(result => {
      if (canceled || !this.jobs.has(event.id)) return;
      if (!result.media) throw new Error(this.t('testPlaybackError'));
      const media = {...result.media,triggerId:result.triggerId}; if (media.url.startsWith('/')) media.url = this.api.base+media.url;
      const selected = event.kind === 'trigger' ? targets.filter(id => snapshot.widgets.some(w => w.id === id && matchesTrigger(w,media.triggerId))) : targets;
      if (!selected.length) { this.notice.set('noMatchingTriggers'); this.finishEvent(event.id); return; }
      const placements = snapshot.widgets.filter(w => selected.includes(w.id)).map(w => placeTrigger(w,snapshot,String(event.id)));
      // The trigger's look (when it has one) plays in the trigger boxes instead of its media, as on OBS.
      const look = event.kind === 'trigger' ? eventLook(result) : undefined;
      this.mountEvent({...event,preparing:false,media,text:result.text,snapshot,placements,...(look ? {look:absoluteLook(look, this.api.base)} : {})},selected); this.notice.set('mediaReady');
    }).catch(error => { if (!canceled && this.jobs.has(event.id)) { this.error.set(error?.error?.message || this.t('testPlaybackError')); this.finishEvent(event.id); } });
  }
  private mountEvent(event: MockEvent,targets: string[]): void {
    const job = this.jobs.get(event.id); if (!job || !event.snapshot) return;
    job.pending = new Set(targets); event.targets = targets; event.originalTargets = [...targets];
    const patch = (current: MockEvent) => current.id === event.id ? event : current;
    this.active.update(current => current ? patch(current) : current); this.parallel.update(all => all.map(patch));
    // A designed alert's own clock starts when the renderer shows it (rendererReady).
    for (const widget of event.snapshot.widgets.filter(w => targets.includes(w.id))) {
      const seconds = placementMountSeconds({id:event.id,kind:event.kind,media:event.media,layouts:event.layouts,look:event.look},widget);
      job.timers.set(widget.id,this.later(() => this.mediaFinished(event.id,widget.id),seconds*1000));
    }
  }
  rendererReady(report: { id: OverlayPlaybackId }): void {
    if (typeof report.id === 'string' && report.id.startsWith('static:')) {
      this.shownDesign = report.id;
      if (this.designShown?.key === report.id) { const run = this.designShown.run; this.designShown = undefined; run(); }
      return;
    }
    const id = Number(report.id), job = this.jobs.get(id);
    const event = [this.active(),...this.parallel()].find(item => item?.id === id); if (!job || !event?.snapshot) return;
    for (const widget of event.snapshot.widgets.filter(w => job.pending.has(w.id))) {
      clearTimeout(job.timers.get(widget.id));
      const seconds = placementStartSeconds({id,kind:event.kind,media:event.media,layouts:event.layouts,look:event.look},widget);
      job.timers.set(widget.id,this.later(() => this.mediaFinished(id,widget.id),seconds*1000));
    }
  }
  private async prepareAssets(layouts: AlertLayout[],valid: () => boolean = () => true): Promise<Map<string,PreparedAsset>> {
    const generation = this.playbackGeneration;
    const ids = new Set(layouts.flatMap(layout => [...layout.widgets.filter(w => w.visible && (w.kind === 'image' || w.kind === 'video') && w.assetId).map(w => w.assetId!),...layoutSounds(layout).flatMap(sound => sound.assetId ?? [])]));
    // Dima library pictures and sounds are public site files: prepared from their own URL, keyed by library id.
    const library = [...new Set(layouts.flatMap(layout => [...layout.widgets.filter(w => w.visible && w.kind === 'image' && !w.assetId && w.library).map(w => w.library!),...layoutSounds(layout).flatMap(sound => !sound.assetId && sound.library ? [sound.library] : [])]))]
      .flatMap(id => libraryUrl(id) ? [{id,url:libraryUrl(id)}] : []);
    const assets = new Map<string,PreparedAsset>();
    const sources = [...library, ...await Promise.all([...ids].map(async id => {
      // Reusing a recent link keeps the bytes the cache already holds; links last 15 minutes.
      const recent = this.previewLinks.get(id);
      if (recent && Date.now() - recent.at < 10 * 60_000) return {id,url:recent.url};
      try { const url = await this.assetLibrary.preview(this.channel,id); this.previewLinks.set(id,{url,at:Date.now()}); return {id,url}; } catch { return null; }
    }))];
    if (this.disposed || generation !== this.playbackGeneration || !valid()) return assets;
    // Register ownership before preparing: the shared loader retains encoded
    // bytes only for the current source set, within its 64 MiB OBS cache cap.
    this.assetCache.warm(sources.flatMap(source => source ? [source.url] : []));
    await Promise.all(sources.map(async source => {
      if (!source) return;
      const asset = await this.assetCache.prepare(source.url); if (asset) assets.set(source.id,asset);
    }));
    if (this.disposed || generation !== this.playbackGeneration || !valid()) { assets.forEach(asset => asset.release()); return new Map(); }
    if (typeof document !== 'undefined' && document.fonts && layouts.some(layout => layout.widgets.some(w => w.visible && w.kind === 'text'))) {
      await Promise.race([Promise.all(['400','700'].map(weight => document.fonts.load(`${weight} 40px 'Plus Jakarta Sans'`))).catch(() => {}),new Promise(resolve => setTimeout(resolve,1500))]);
    }
    return assets;
  }
  mediaStarted(id: number,widgetId: string,actualDuration?: number): void {
    const job = this.jobs.get(id); if (!job || job.started.has(widgetId)) return; job.started.add(widgetId);
    clearTimeout(job.timers.get(widgetId));
    const event = [this.active(),...this.parallel()].find(event => event?.id === id); if (!event) return;
    const seconds = placementMediaSeconds({id:event.id,kind:event.kind,media:event.media},actualDuration);
    job.timers.set(widgetId,this.later(() => this.mediaFinished(id,widgetId),seconds*1000));
  }
  mediaFinished(id: number,widgetId: string,error = false): void {
    const job = this.jobs.get(id); if (!job || !job.pending.delete(widgetId)) return;
    clearTimeout(job.timers.get(widgetId)); job.timers.delete(widgetId);
    if (error) this.notice.set('testPlaybackError');
    const retain = (event: MockEvent) => event.id === id ? {...event,targets:event.targets?.filter(target => target !== widgetId),placements:event.placements?.filter(w => w.id !== widgetId)} : event;
    this.active.update(event => event ? retain(event) : event); this.parallel.update(all => all.map(retain));
    if (!job.pending.size) this.finishEvent(id);
  }
  private finishEvent(id: number): void {
    this.previewPreparations.get('event-'+id)?.abort();
    const event = [this.active(),...this.parallel()].find(event => event?.id === id); event?.assets?.forEach(asset => asset.release());
    const job = this.jobs.get(id); this.jobs.delete(id); job?.timers.forEach(timer => {clearTimeout(timer);this.timers.delete(timer);}); job?.cancel?.();
    this.parallel.update(all => all.filter(event => event.id !== id)); if (this.active()?.id === id) this.active.set(null);
    this.runNext();
  }
  private reconcileTests(): void {
    const visible = new Set(this.widgets().filter(w => w.visible).map(w => w.id));
    for (const [id,job] of this.jobs) for (const target of [...job.pending]) if (!visible.has(target)) this.mediaFinished(id,target);
  }
  failMedia(): void { const active = this.active(); if (active) { this.notice.set('mediaReleased'); this.finishEvent(active.id); } }
  seekTimeline(time: number): void {
    this.designRequest++;
    this.previewPreparations.get('timeline')?.abort();
    if (!this.designDraft()) return;
    if (!this.timeline()) { this.resetSimulation(); this.motionReplay.update(n => n + 1); }
    if (this.timelineFrame) cancelAnimationFrame(this.timelineFrame);
    this.timeline.set({ time: Math.max(0, Math.min(this.editingLayout()!.duration, time)), playing: false, seek: ++this.timelineSeek });
  }
  async toggleTimeline(): Promise<void> {
    const current = this.timeline();
    if (current?.playing) { this.seekTimeline(current.time); return; }
    const duration = this.editingLayout()?.duration ?? 5;
    this.seekTimeline(current && current.time < duration ? current.time : 0);
    // Play after the end is a replay: a new replay key, so a layer whose file failed for good retries it with a fresh
    // attempt. Resuming a paused timeline keeps the key (and the attempt).
    if (current && current.time >= duration) this.motionReplay.update(n => n + 1);
    const preparation = this.timelineSeek, generation = this.playbackGeneration;
    const texts = await this.prepareAlert('timeline');
    if (!texts || !this.timeline() || preparation !== this.timelineSeek || generation !== this.playbackGeneration) return;
    this.playbackTexts.set(texts);
    const assets = await this.prepareAssets([this.editingLayout()!],() => preparation === this.timelineSeek && !!this.timeline());
    if (!this.timeline() || this.disposed || preparation !== this.timelineSeek || generation !== this.playbackGeneration) { assets.forEach(asset => asset.release()); return; }
    // Same media as on screen: keep it, nothing reloads. New media: a fresh replay waits for it.
    const onScreen = this.designAssets();
    if (assets.size === onScreen.size && [...assets.keys()].every(id => onScreen.has(id))) assets.forEach(asset => asset.release());
    else { onScreen.forEach(asset => asset.release()); this.designAssets.set(assets); this.motionReplay.update(n => n + 1); }
    // The playhead moves only once the replay is shown whole.
    this.whenDesignShown(() => {
      if (!this.timeline() || this.disposed || preparation !== this.timelineSeek || generation !== this.playbackGeneration) return;
      const start = this.timeline()!.time, began = performance.now(), seek = this.timelineSeek;
      this.timeline.set({ time: start, playing: true, seek });
      const tick = () => {
        const time = Math.min(duration, start + (performance.now() - began) / 1000);
        this.timeline.set({ time, playing: time < duration, seek });
        if (time < duration) this.timelineFrame = requestAnimationFrame(tick);
      };
      this.timelineFrame = requestAnimationFrame(tick);
    });
  }
  pauseHiddenTimeline(): void { const clock = this.timeline(); if (document.hidden && clock?.playing) this.seekTimeline(clock.time); }
  closeTimeline(): void { this.previewPreparations.get('timeline')?.abort(); if (this.timelineFrame) cancelAnimationFrame(this.timelineFrame); this.timeline.set(null); }
  editTimeline(change: TimelineEdit): void {
    this.resetSimulation();
    const sound = change.id.startsWith(SOUND_ROW) ? change.id.slice(SOUND_ROW.length) : null;
    this.edit(() => this.updateLayout(layout => sound !== null
      ? { ...layout, sounds: layoutSounds(layout).map(s => s.id === sound ? withTime(s, change.field, change.value) : s) }
      : { ...layout, widgets: layout.widgets.map(w => w.id === change.id ? { ...w, motion: withTime(w.motion ?? defaultMotion(w.kind), change.field, change.value) } : w) }), 'timeline:' + change.id + ':' + change.field);
  }
  async testDesign(): Promise<void> {
    const request = ++this.designRequest;
    this.closeTimeline(); this.revealStage();
    if (this.designPreviewTimer) { clearTimeout(this.designPreviewTimer); this.timers.delete(this.designPreviewTimer); }
    this.previewDesign.set(false);
    const generation = this.playbackGeneration;
    const texts = await this.prepareAlert('design');
    if (!texts || generation !== this.playbackGeneration || request !== this.designRequest) return;
    const assets = await this.prepareAssets([this.editingLayout()!],() => request === this.designRequest);
    if (this.disposed || !this.designDraft() || generation !== this.playbackGeneration || request !== this.designRequest) { assets.forEach(asset => asset.release()); return; }
    this.designAssets().forEach(asset => asset.release()); this.designAssets.set(assets);
    this.playbackTexts.set(texts);
    this.motionReplay.update(value => value + 1); this.previewDesign.set(true);
    // The preview's clock starts once the renderer shows it whole; the longer bound covers a stalled picture.
    const duration = (this.editingLayout()?.duration ?? 5) * 1000;
    this.designPreviewTimer = this.later(() => this.previewDesign.set(false), duration + ALERT_READY_LIMIT_MS + 2000);
    this.whenDesignShown(() => {
      if (request !== this.designRequest || !this.previewDesign()) return;
      if (this.designPreviewTimer) { clearTimeout(this.designPreviewTimer); this.timers.delete(this.designPreviewTimer); }
      this.designPreviewTimer = this.later(() => this.previewDesign.set(false), duration);
    });
  }
  private resetSimulation(): void { this.designShown = undefined; this.playbackGeneration++; this.designRequest++; this.playbackTexts.set(null); this.previewPreparations.forEach(controller => controller.abort()); this.previewPreparations.clear(); this.closeTimeline(); this.previewDesign.set(false); this.jobs.forEach(job => job.cancel?.()); [this.active(),...this.parallel()].forEach(event => event?.assets?.forEach(asset => asset.release())); this.designAssets().forEach(asset => asset.release()); this.designAssets.set(new Map()); this.jobs.clear(); this.timers.forEach(t=>clearTimeout(t));this.timers.clear();this.active.set(null);this.parallel.set([]);this.queue.set([]); }
  private async prepareAlert(key: string, kind = this.designEvent()): Promise<Record<string, string> | null> {
    this.previewPreparations.get(key)?.abort();
    const controller = new AbortController();
    this.previewPreparations.set(key, controller);
    this.notice.set('preparingTest');
    try {
      // Settle the requested draft/variant before resolving its sample text.
      // Targeted media is prepared separately, with the OBS asset loader.
      const rendered = await new Promise<boolean>(resolve => {
        const abort = () => { ref.destroy(); resolve(false); };
        const ref = afterNextRender(() => { controller.signal.removeEventListener('abort', abort); resolve(true); }, { injector: this.injector });
        controller.signal.addEventListener('abort', abort, { once: true });
      });
      if (!rendered || controller.signal.aborted || this.disposed) return null;
      const texts = await this.resolvePlaybackTexts(kind);
      if (controller.signal.aborted || this.disposed) return null;
      this.astError.set(''); if (this.notice() === 'preparingTest') this.notice.set('');
      return texts;
    } catch (error) {
      if (!controller.signal.aborted && !this.disposed) {
        this.astError.set((error as { error?: { message?: string } })?.error?.message || this.t('astFailed'));
        if (this.notice() === 'preparingTest') this.notice.set('');
      }
      controller.abort();
      return null;
    } finally {
      if (this.previewPreparations.get(key) === controller) this.previewPreparations.delete(key);
    }
  }
  private async resolvePlaybackTexts(kind: AlertEvent): Promise<Record<string, string>> {
    const widgets = this.designDraft() ? this.widgets() : this.widgets()
      .filter(w => w.visible && w.kind === 'alert' && w.events?.includes(kind))
      .flatMap(w => this.playingLayout(w, kind)?.widgets ?? []);
    const texts = [...new Set(widgets.filter(w => w.visible && w.kind === 'text').map(w => w.text ?? ''))];
    if (this.lookSession()) return this.lookTexts(texts);
    const user = this.sampleUser(), amount = this.sampleAmount(), tier = this.sampleTier();
    // The API accepts at most 100 templates per request; never leave later layers unresolved.
    const batches = Array.from({ length: Math.ceil(texts.length / 100) }, (_, i) => texts.slice(i * 100, (i + 1) * 100));
    const rendered = await Promise.all(batches.map(async batch => {
      const values = await this.api.render(this.channel, batch, kind, user, amount, tier);
      if (!Array.isArray(values) || values.length !== batch.length || values.some(value => typeof value !== 'string')) throw new Error('Invalid AST preview response');
      return batch.map((text, i) => [text, values[i]] as const);
    }));
    return Object.fromEntries(rendered.flat());
  }
  async publish(): Promise<void> {
    if (!(this.designDraft() ? await this.saveDesign() : await this.persist())) return;
    this.busy.set(true);
    try { this.accept(await this.api.action(this.channel, this.sceneId(), this.revision, 'publish')); this.notice.set('publishedNotice'); }
    catch (e) { this.report(e); } finally { this.busy.set(false); }
  }
  async regenerateUrl(): Promise<void> {
    if (!this.confirmRotate()) { this.confirmRotate.set(true); return; }
    this.busy.set(true);
    try { const state = await this.api.action(this.channel, this.sceneId(), this.revision, 'rotate'); this.rememberServerState(state); this.revision = state.revision; if (state.live) this.liveScenes.set(state.live); else void this.refreshLive(); const remote = state.scenes.find(s => s.id === this.sceneId())!; this.scenes.update(all => all.map(s => s.id === remote.id ? { ...s, publicId: remote.publicId } : s)); this.notice.set('urlRegenerated'); this.confirmRotate.set(false); }
    catch (e) { this.report(e); } finally { this.busy.set(false); }
  }
  async saveDraft(): Promise<void> { if (this.designDraft()) await this.saveDesign(); else await this.persist(); }
  private liveRequest = 0;
  /** Asks the API again (new custom widget code changes what publishing would send). */
  private async refreshLive(): Promise<void> {
    if (!this.channel || !this.loaded() || this.embedded()) return;
    const request = ++this.liveRequest;
    try {
      const status = await this.api.live(this.channel);
      // Only the newest answer counts, and only about the saved draft open here.
      if (!this.disposed && request === this.liveRequest && status?.revision === this.revision && status.live) this.liveScenes.set(status.live);
    } catch { /* overlays already marked not live stay that way until the next answer */ }
  }
  private async persist(): Promise<boolean> {
    if (this.busy() || !this.channel) return false;
    this.stopPointer(); this.endHistoryGroup();
    this.busy.set(true); this.error.set('');
    // writer 2: `sounds` is authoritative; the editor never sends the legacy `sound` key.
    try { this.accept(await this.api.save(this.channel, { schemaVersion: 1, writer: STUDIO_WRITER, build: siteBuild(), revision: this.revision, scenes: this.scenes(), designs: this.designs() })); return true; }
    catch (e) { this.report(e); return false; } finally { this.busy.set(false); }
  }
  private accept(state: StudioState, preserveRecovery = false): void {
    if (this.disposed) return;
    this.rememberServerState(state);
    this.revision = state.revision; this.scenes.set(state.scenes);
    // The API answers with `sounds` plus a legacy mirror `sound` (for OBS pages on the old renderer); the editor keeps `sounds` only.
    this.designs.set(state.designs.map(design => withDesignSoundLists(withoutLegacyBitsLooks(design))));
    if (!state.scenes.some(s => s.id === this.sceneId())) this.sceneId.set(state.scenes[0].id);
    this.loaded.set(true);
    this.savedDocument.set(this.draftDocument());
    this.savedContent.set(new Map(this.scenes().map(scene => [scene.id, this.sceneContent(scene, this.designs())])));
    // Without a status (the API couldn't work it out) nothing counts as live until it answers again.
    this.liveScenes.set(state.live ?? {}); if (!state.live) void this.refreshLive();
    this.recovered.set(false); this.conflict.set(false); this.recoveryRequestId = null;
    // Saving makes the account draft current, so a recovery copy the user passed over is stale now.
    if (!preserveRecovery) { this.discardRecovery(); this.recovery.set(null); }
    this.clearRecovery();
    this.saved.set(true);
  }
  private report(e: unknown): void {
    const error = e as { status?: number; error?: { message?: string } };
    this.conflict.set(error.status === 409);
    this.error.set(error.status === 409 ? this.t('conflict') : error.error?.message || this.t('saveFailed')); this.saved.set(false);
  }
  exportLocalDraft(): void {
    // Overlay Studio recovery/conflict actions never run while a trigger look is open (or on the Triggers page).
    if (this.lookSession() || this.embedded()) return;
    this.flushRecovery();
    const url = URL.createObjectURL(new Blob([JSON.stringify(this.localDraft(), null, 2)], { type: 'application/json' }));
    const link = document.createElement('a'); link.href = url; link.download = 'overlay-draft-recovery.json'; link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  async recoverAsCopies(): Promise<void> {
    // Overlay Studio recovery/conflict actions never run while a trigger look is open (or on the Triggers page).
    if (this.lookSession() || this.embedded()) return;
    if (this.busy() || this.loading() || !this.loaded()) return;
    this.flushRecovery(); this.busy.set(true); this.error.set('');
    const draft = this.designDraft();
    const designs = draft ? [...this.designs().filter(d => d.id !== draft.id), draft] : this.designs();
    const existingIds = new Set(this.scenes().map(s => s.id));
    this.recoveryRequestId ??= crypto.randomUUID();
    try {
      const state = await this.api.request<StudioState>('POST', `${this.channel}/recover`, { recoveryId: this.recoveryRequestId, writer: STUDIO_WRITER, scenes: this.scenes(), designs });
      const copy = state.scenes.find(s => !existingIds.has(s.id) && s.id.startsWith('recovered-'));
      this.designDraft.set(null); this.accept(state); this.history.clear();
      if (copy) this.switchScene(copy.id);
      this.notice.set('recoveryCopiesSaved');
    } catch (e) {
      const error = e as { error?: { message?: string } };
      this.error.set(error.error?.message || this.t('saveFailed')); this.conflict.set(true);
    } finally { this.busy.set(false); }
  }
  async resetDraft(): Promise<void> {
    // Overlay Studio recovery/conflict actions never run while a trigger look is open (or on the Triggers page).
    if (this.lookSession() || this.embedded()) return;
    if (this.busy() || this.loading()) return;
    if (this.dirty() && !window.confirm(this.t('discardReload'))) return;
    await this.loadSaved();
  }
  private async loadSaved(): Promise<void> {
    const initial = !this.loaded(), rescan = initial || !!this.recovery();
    this.loading.set(true); this.error.set(''); this.stopPointer();
    try {
      if (this.owner()) {
        this.channel = (await firstValueFrom(this.auth.resolveChannelID(this.streamer))) || '';
        if (!this.channel) throw new Error('Channel unavailable');
        this.readIgnoredOffCanvas();
        // Look before loading, so a copy can still be restored if loading fails.
        if (initial) this.findRecovery();
        void this.bitsRules.load(this.channel);
        void this.customWidgets.load(this.channel).then(() => { if (this.customWidgets.enabled()) void this.widgetEnv.loadSession(); });
        const state = await this.api.load(this.channel);
        if (this.disposed) return;
        // Replace local work only after the server has returned a complete saved draft.
        this.resetSimulation(); this.designDraft.set(null);
        // Reloading saves nothing, so an offered copy stays offered.
        this.accept(state, true); this.history.clear();
        // Now that the saved draft is known, copies that match it are deleted instead of offered.
        if (rescan) this.findRecovery();
        this.selectedId.set(this.widgets()[0]?.id ?? null);
      }
    } catch (e) { this.report(e); } finally { this.loading.set(false); }
  }

  canLeave(): boolean {
    if (this.busy() || this.loading() && this.loaded()) return false;
    this.flushRecovery();
    return !(this.studioDirty() || this.lookDirty()) || window.confirm(this.t('leaveUnsaved'));
  }
  protectDraft(event: BeforeUnloadEvent): void {
    this.flushRecovery();
    if (this.studioDirty() || this.lookDirty()) { event.preventDefault(); event.returnValue = ''; }
  }
  private edit(change: () => void, group: object | string | null = this.historyGroup()): void {
    if (this.busy() || this.loading() || !this.loaded()) return;
    if (this.editDepth) { change(); return; }
    const before = this.editSnapshot();
    this.editDepth++;
    try { change(); }
    finally {
      this.editDepth--;
      if (this.history.record(before, this.editSnapshot(), group)) { this.saved.set(false); this.recoveryRequestId = null; }
    }
  }
  private historyGroup(): object | null {
    if (this.pointer) return this.pointer;
    const active = typeof document === 'undefined' ? null : document.activeElement;
    return active?.closest('app-overlay-editor') && active.matches('input, textarea, [contenteditable="true"]') ? active : null;
  }
  endHistoryGroup(): void { this.history.endGroup(); this.bannerBeforeCanvas = null; }
  private editSnapshot(): OverlayEditSnapshot {
    return {
      document: {
        scenes: this.scenes().map(({ publicId: _publicId, published: _published, revision: _revision, ...draft }) => draft),
        designs: this.designs().map(({ revision: _revision, ...draft }) => draft),
        designDraft: this.designDraft() ? (({ revision: _revision, ...draft }) => draft)(this.designDraft()!) : null
      },
      sceneId: this.sceneId(), designEvent: this.designEvent(), variantId: this.variantId(), selectedId: this.selectedId()
    };
  }
  private rememberServerState(state: StudioState): void {
    this.serverScenes = new Map(state.scenes.map(scene => [scene.id, scene]));
    this.serverDesigns = new Map(state.designs.map(design => [design.id, design]));
  }
  undo(): void {
    if (!this.canUndo()) return;
    this.stopPointer();
    const snapshot = this.history.undo(this.editSnapshot());
    if (snapshot) { this.keepHistoryFocus('redo'); this.restoreEdit(snapshot, 'undone'); }
  }
  redo(): void {
    if (!this.canRedo()) return;
    this.stopPointer();
    const snapshot = this.history.redo(this.editSnapshot());
    if (snapshot) { this.keepHistoryFocus('undo'); this.restoreEdit(snapshot, 'redone'); }
  }
  /** Undo/redo can remove the focused control (a sound or layer it just added): focus then moves to the toolbar's
   * other history button, so the next Ctrl+Z / Ctrl+Y still reaches the editor. */
  private keepHistoryFocus(next: 'undo' | 'redo'): void {
    const focused = document.activeElement;
    if (!(focused instanceof HTMLElement) || !this.host.contains(focused)) return;
    afterNextRender(() => {
      if (focused.isConnected && document.activeElement === focused) return;
      if (document.activeElement && document.activeElement !== document.body) return;
      const [undo, redo] = this.host.querySelectorAll<HTMLButtonElement>('.history-toolbar button');
      const target = next === 'redo' ? redo : undo;
      (target && !target.disabled ? target : [undo, redo].find(b => b && !b.disabled))?.focus({ preventScroll: true });
    }, { injector: this.injector });
  }
  private restoreEdit(snapshot: OverlayEditSnapshot, notice: string): void {
    this.bannerBeforeCanvas = null;
    this.resetSimulation(); this.previewDesign.set(false); this.assetPickerOpen.set(false); this.soundPicker.set(null); this.lookPicker.set(null);
    this.confirmRotate.set(false); this.confirmDelete.set(false);
    this.scenes.set(snapshot.document.scenes.map(scene => {
      const remote = this.serverScenes.get(scene.id);
      return { ...scene, publicId: remote?.publicId ?? '', revision: remote?.revision ?? 0, ...(remote?.published ? { published: remote.published } : {}) };
    }));
    this.designs.set(snapshot.document.designs.map(design => withDesignSoundLists({ ...design, revision: this.serverDesigns.get(design.id)?.revision ?? 1 })));
    const draft = snapshot.document.designDraft;
    this.designDraft.set(draft ? withDesignSoundLists({ ...draft, revision: this.serverDesigns.get(draft.id)?.revision ?? 1 }) : null);
    this.sceneId.set(snapshot.sceneId); this.designEvent.set(snapshot.designEvent); this.variantId.set(snapshot.variantId ?? null);
    this.selectedId.set(this.widgets().some(widget => widget.id === snapshot.selectedId) ? snapshot.selectedId : this.widgets()[0]?.id ?? null);
    this.saved.set(!this.dirty()); this.notice.set(notice); this.flushRecovery();
  }
  onHistoryKeydown(event: KeyboardEvent): void {
    this.onStudioKey(event);
    if (event.defaultPrevented || event.isComposing || event.altKey || !(event.ctrlKey || event.metaKey)) return;
    const key = event.key.toLowerCase();
    if (key !== 'z' && key !== 'y') return;
    const target = event.target instanceof Element ? event.target : null;
    if (!target?.closest('app-overlay-editor') || target.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])') || this.inDialog(target, 'dialog, [role="dialog"], [role="alertdialog"]')) return;
    if (!this.loaded() || this.busy() || this.loading() || this.assetPickerOpen() || this.soundPicker() !== null || this.lookPicker() !== null) return;
    event.preventDefault();
    if (key === 'y' || event.shiftKey) this.redo(); else this.undo();
  }
  onHistoryKeyup(event: KeyboardEvent): void { if (event.key.startsWith('Arrow')) this.endHistoryGroup(); }

  /** The overlays' draft content, for `sameJson` (it keeps the editor's unchanged objects, so comparing stays cheap). */
  private draftDocument(): DraftDocument {
    return { scenes: this.scenes().map(({ publicId: _publicId, published: _published, revision: _revision, ...draft }) => draft), designs: this.designs().map(({ revision: _revision, ...draft }) => draft) };
  }
  private designContent(design?: AlertDesign): Omit<AlertDesign, 'revision'> | undefined {
    if (!design) return undefined;
    const { revision: _revision, ...draft } = design;
    return draft;
  }
  private localDraft(): LocalOverlayDraft {
    return { schemaVersion: 1, writer: STUDIO_WRITER, channelID: this.channel, updatedAt: Date.now(), revision: this.revision,
      scenes: this.scenes().map(({ publicId: _publicId, published: _published, revision: _revision, ...draft }) => draft),
      // A trigger look open on top is not part of the overlays' copy.
      designs: this.designs(), designDraft: this.lookSession() ? null : this.designDraft(), sceneId: this.sceneId(), designEvent: this.designEvent(), variantId: this.variantId(),
      selectedId: this.lookSession() ? this.lookStash?.selectedId ?? null : this.selectedId() };
  }
  private writeRecovery(draft: LocalOverlayDraft): void {
    try { this.draftStorage.write(this.channel, draft); this.storageError.set(false); }
    catch { this.storageError.set(true); }
  }
  saveLocalRecovery(): void { this.flushRecovery(); }
  private flushRecovery(): void {
    // A trigger look is never part of the Studio's recovery copy (and the Triggers page never touches it).
    if (!this.channel || !this.loaded() || this.embedded()) return;
    if (this.studioDirty()) this.writeRecovery(this.localDraft());
    else this.clearRecovery();
  }
  /** Removes this editor's own copy and the copy it restored; a copy still on offer is left alone. */
  private clearRecovery(): void {
    try {
      this.draftStorage.clear(this.channel);
      if (this.consumedRecovery) this.draftStorage.discard(this.consumedRecovery);
      this.consumedRecovery = null; this.storageError.set(false);
    } catch { this.storageError.set(true); }
  }
  private findRecovery(): void {
    try { this.recovery.set(this.draftStorage.find(this.channel, this.loaded() ? draft => this.matchesSaved(draft) : undefined)); }
    catch { this.storageError.set(true); }
  }
  /** True when a recovery copy holds nothing beyond the draft just loaded from the account. */
  private matchesSaved(draft: LocalOverlayDraft): boolean {
    const scenes = (list: readonly DraftScene[]) => list.map(scene => { const { publicId: _publicId, published: _published, revision: _revision, ...rest } = scene as OverlayScene; return rest; });
    const design = (value: AlertDesign) => { const { revision: _revision, ...rest } = withoutLegacyBitsLooks(value); return rest; };
    const saved = this.designs();
    if (canonicalJson([scenes(draft.scenes), draft.designs.map(design)]) !== canonicalJson([scenes(this.scenes()), saved.map(design)])) return false;
    const open = draft.designDraft, match = open && saved.find(d => d.id === open.id);
    return !open || (!!match && canonicalJson(design(open)) === canonicalJson(design(match)));
  }
  restoreRecovery(): void {
    // Overlay Studio recovery/conflict actions never run while a trigger look is open (or on the Triggers page).
    if (this.lookSession() || this.embedded()) return;
    const recovery = this.recovery();
    if (!recovery || this.busy() || this.loading()) return;
    if (this.dirty() && !window.confirm(this.t('discardRestore'))) return;
    const draft = clone(recovery.draft), remote = this.scenes(), currentRevision = this.revision;
    this.resetSimulation(); this.stopPointer();
    this.scenes.set(draft.scenes.map(scene => {
      const saved = this.loaded() ? remote.find(s => s.id === scene.id) : undefined;
      return { ...scene, publicId: saved?.publicId ?? '', revision: saved?.revision ?? 0, ...(saved?.published ? { published: saved.published } : {}) };
    }));
    this.designs.set(draft.designs.map(design => withDesignSoundLists(withoutLegacyBitsLooks(design)))); this.designDraft.set(draft.designDraft && withDesignSoundLists(withoutLegacyBitsLooks(draft.designDraft))); this.sceneId.set(draft.sceneId);
    this.designEvent.set(draft.designEvent); this.variantId.set(draft.variantId ?? null); this.selectedId.set(draft.selectedId); this.revision = draft.revision;
    this.history.clear();
    this.loaded.set(true); this.recovered.set(true); this.saved.set(false);
    this.consumedRecovery = recovery; this.recovery.set(null);
    this.conflict.set(draft.revision !== currentRevision);
    this.error.set(draft.revision !== currentRevision ? this.t('conflict') : ''); this.notice.set('draftRestored');
    this.flushRecovery();
  }
  discardRecovery(): void {
    // Overlay Studio recovery/conflict actions never run while a trigger look is open (or on the Triggers page).
    if (this.lookSession() || this.embedded()) return;
    const recovery = this.recovery(); if (!recovery) return;
    try { this.draftStorage.discard(recovery); this.recovery.set(null); this.storageError.set(false); }
    catch { this.storageError.set(true); }
  }
  async copyUrl(): Promise<void> { try { await navigator.clipboard.writeText(this.overlayUrl()); this.notice.set('urlCopied'); } catch { this.notice.set('copyFailed'); } }
  overlayUrl(): string { return `https://domdimabot.com/overlays/${this.scene().publicId}`; }
  async deleteScene(): Promise<void> {
    if (this.scenes().length < 2) return;
    if (!this.confirmDelete()) { this.confirmDelete.set(true); return; }
    this.stopPointer(); this.edit(() => { this.scenes.update(all => all.filter(s => s.id !== this.sceneId())); this.sceneId.set(this.scenes()[0].id); this.selectedId.set(this.widgets()[0]?.id ?? null); this.resetSimulation(); }, null);
    if (await this.persist()) this.confirmDelete.set(false);
  }
  selectAlertKind(event: Event): void { const kind = this.value(event) as AlertEvent; if (ALERT_EVENTS.includes(kind)) this.designEvent.set(kind); }
  selectTestTrigger(event: Event): void { this.testTriggerId.set(this.value(event)); }
  selectLiveTest(event: Event): void {
    const kind = this.value(event) as EventKind; if (EVENT_KINDS.includes(kind)) this.liveTestKind.set(kind);
  }
  async testLiveAlert(): Promise<void> {
    if (this.liveTesting()) return;
    if (this.unpublished()) { this.error.set(this.t('testPublishFirst')); return; }
    const kind = this.liveTestKind();
    if (!window.confirm(this.t('confirmObsTest', { overlay: this.scene().name, event: this.t(kind + 'Name') }))) return;
    this.liveTesting.set(true); this.error.set('');
    try {
      const triggerId = kind === 'trigger' ? this.chosenTestTrigger() : undefined;
      await this.api.request('POST', `${this.channel}/test`, { kind, ...(triggerId ? { triggerId } : {}), sceneId: this.sceneId(), destination: 'obs', confirmed: true, language: this.language.currentLanguage(), user: this.sampleUser(), amount: Number(this.sampleAmount()), tier: this.sampleTier() }, 90000);
      this.notice.set('testSent');
    } catch(e) { this.error.set((e as {error?: {message?: string}})?.error?.message || this.t('testPlaybackError')); }
    finally { this.liveTesting.set(false); }
  }
  private round(value:number):number{return this.snap()?Math.round(value/10)*10:Math.round(value);}

  // ── Trigger look mode ──────────────────────────────────────────────────────
  // The design-mode UI editing one trigger's look (held as a one-layout design in `designDraft`). Its data logic lives
  // in TriggerLookSession; with the `look` input (Triggers page) no Overlay Studio state is read or written at all.
  /** Triggers page: the trigger whose look this editor opens (embedded mode). */
  readonly lookInput = input<TriggerLookTarget | null>(null, { alias: 'look' });
  /** The look editor closed (embedded: the host removes the editor; in the Studio: back to the overlay). */
  readonly lookClosed = output<TriggerLookClosed>();
  private readonly lookApi = inject(TriggerLooksService);
  readonly lookSession = signal<TriggerLookSession | null>(null);
  readonly lookIcons = { TriangleAlert };
  /** Alert wording that reads wrong for a trigger: look mode uses its `look_` variant. */
  private static readonly LOOK_WORDING = new Set(['textDescription', 'animationDescription', 'motionTimingHint', 'motionReplay', 'timeWithAlert', 'designEditorLabel', 'stageEmpty']);
  lt(key: string, params?: Record<string, string | number>): string { return this.t(this.lookSession() && OverlayEditorComponent.LOOK_WORDING.has(key) ? 'look_' + key : key, params); }
  readonly lookMode = computed(() => !!this.lookSession());
  readonly embedded = computed(() => !!this.lookInput());
  readonly lookOpening = signal(false);
  readonly lookLoadFailed = signal(false);
  readonly lookConflict = signal(false);
  /** What the trigger media picker is choosing: the selected object's file, a new sound ('add') or a sound's file (its id). */
  /** The trigger media picker: a file for the selected object, a new sound, or a new file for one sound (any id is valid, so the mode is explicit). */
  readonly lookPicker = signal<{ kind: TriggerMediaKind; target: LookPickTarget } | null>(null);
  readonly lookPrompt = signal<'close' | 'remove' | null>(null);
  private lookStash: { history: ReturnType<OverlayHistory['stash']>; selectedId: string | null; mobileTab: MobileTab; rightTab: 'layer' | 'overlay'; testOpen: boolean } | null = null;
  readonly lookDirty = computed(() => { const look = this.lookSession(); return !!look && look.fingerprint(this.designDraft()) !== look.baseline(); });
  readonly lookStatus = computed(() => this.busy() ? 'saving' : this.lookDirty() ? 'unsavedChanges' : this.lookSession()?.stored() ? 'lookStatusSaved' : 'lookStatusNew');
  readonly lookName = computed(() => this.lookSession()?.target.name ?? '');
  /** The editor's playback of the look: sounds and videos at the trigger's master volume (the stored layout keeps raw values). */
  readonly previewScene = computed<Snapshot>(() => { const look = this.lookSession(), scene = this.renderScene(); return look ? { ...scene, widgets: look.playbackWidgets(scene.widgets) } : scene; });
  readonly previewSounds = computed(() => { const look = this.lookSession(), sounds = this.alertSounds(); return look ? look.playbackSounds(sounds) : sounds; });
  readonly lookPromptActions = computed(() => this.lookPrompt() === 'remove'
    ? [{ id: 'cancel', label: this.t('lookKeep') }, { id: 'remove', label: this.t('lookRemoveConfirm'), kind: 'danger' as const }]
    : [{ id: 'save', label: this.t('lookSave'), kind: 'primary' as const }, { id: 'discard', label: this.t('lookDiscard'), kind: 'danger' as const }, { id: 'cancel', label: this.t('lookKeepEditing') }]);
  private readonly lookTextEffect = effect(onCleanup => {
    const look = this.lookSession(); if (!look) return;
    const texts = [...new Set(this.widgets().filter(w => w.kind === 'text').map(w => w.text || ''))].slice(0, 100);
    if (!texts.length) return;
    let valid = true;
    const timer = setTimeout(() => void look.render(texts).then(values => {
      if (valid) { this.rendered.update(all => ({ ...all, follow: { ...all.follow, ...values } })); this.astError.set(''); }
    }).catch(() => { if (valid) this.astError.set(this.t('lookRenderFailed')); }), 200);
    onCleanup(() => { valid = false; clearTimeout(timer); });
  });
  /** A save error stays until the look is edited again (it sits over the side tabs on desktop). */
  private readonly lookErrorReset = effect(() => { this.designDraft(); untracked(() => { if (this.lookSession() && this.error() && !this.busy()) this.error.set(''); }); });
  private async lookTexts(texts: string[]): Promise<Record<string, string>> {
    // A failed preview shows the text as written instead of stopping the replay.
    try { return await this.lookSession()!.render(texts); } catch { return Object.fromEntries(texts.map(text => [text, text])); }
  }
  private enterLook(session: TriggerLookSession, design: AlertDesign): void {
    this.stopPointer();
    this.lookSession.set(session); this.designDraft.set(design); this.variantId.set(null); this.designEvent.set('follow');
    this.selectedId.set(design.events.follow.widgets[0]?.id ?? null); this.saved.set(false); this.lookConflict.set(false);
    this.rightTab.set('layer'); if (this.compact()) this.mobileTab.set('edit');
  }
  async openEmbeddedLook(): Promise<void> {
    const target = this.lookInput(); if (!target) return;
    this.channel = target.channelID; this.loading.set(true); this.lookLoadFailed.set(false); this.error.set('');
    try {
      const session = new TriggerLookSession(target, this.lookApi), design = await session.open(target.name);
      if (this.disposed) return;
      this.history.clear(); this.enterLook(session, design); this.loaded.set(true);
    } catch { if (!this.disposed) { this.lookLoadFailed.set(true); this.error.set(this.t('lookLoadFailed')); } }
    finally { this.loading.set(false); }
  }
  /** Overlay Studio: a trigger box's "Give it its own look" / "Edit look" switches to look mode in place. */
  async openLook(target: TriggerLookTarget): Promise<void> {
    if (this.lookSession() || this.designDraft() || this.lookOpening() || this.busy()) return;
    this.lookOpening.set(true); this.error.set('');
    try {
      const session = new TriggerLookSession(target, this.lookApi), design = await session.open(target.name);
      if (this.disposed || this.designDraft()) return;
      this.stopPointer(); this.endHistoryGroup(); this.resetSimulation();
      // The overlays' latest edits get their recovery copy now (the pending one would be cancelled by the switch).
      this.flushRecovery();
      this.lookStash = { history: this.history.stash(), selectedId: this.selectedId(), mobileTab: this.mobileTab(), rightTab: this.rightTab(), testOpen: this.testOpen() };
      // The Test drawer replaces the timeline on desktop; looks need the timeline (the drawer comes back on return).
      this.testOpen.set(false);
      this.enterLook(session, design);
    } catch { if (!this.disposed) this.error.set(this.t('lookLoadFailed')); }
    finally { this.lookOpening.set(false); }
  }
  async saveLook(): Promise<boolean> {
    const look = this.lookSession(), draft = this.designDraft();
    if (!look || !draft || this.busy()) return false;
    this.stopPointer(); this.endHistoryGroup(); this.busy.set(true); this.error.set(''); this.lookConflict.set(false);
    try { await look.save(draft); this.saved.set(true); this.notice.set('lookSavedNotice'); return true; }
    catch (e) {
      // A conflict gets the banner with "Reload it" (no toast on top of it); other errors say what to fix.
      const key = TriggerLookSession.errorKey(e);
      this.lookConflict.set(key === 'lookConflict'); this.error.set(key === 'lookConflict' ? '' : this.t(key)); return false;
    } finally { this.busy.set(false); }
  }
  /** After a conflict: load the look as saved elsewhere, dropping the changes made here. */
  async reloadLook(): Promise<void> {
    const look = this.lookSession(); if (!look || this.busy()) return;
    this.busy.set(true); this.error.set('');
    try {
      const design = await look.open(look.target.name);
      this.resetSimulation(); this.history.clear(); this.busy.set(false); this.enterLook(look, design); this.notice.set('lookReloaded');
    } catch { this.error.set(this.t('lookLoadFailed')); }
    finally { this.busy.set(false); }
  }
  /** Back/close: unsaved changes ask first (saving is live, so it is never automatic). */
  closeLook(): void {
    if (!this.lookSession() || this.busy()) return;
    if (this.lookDirty()) { this.lookPrompt.set('close'); return; }
    this.finishLook();
  }
  async lookPromptChoice(choice: string): Promise<void> {
    const prompt = this.lookPrompt();
    if (choice === 'cancel') { this.lookPrompt.set(null); return; }
    if (prompt === 'close' && choice === 'discard') { this.lookPrompt.set(null); this.finishLook(); return; }
    if (prompt === 'close' && choice === 'save') { this.lookPrompt.set(null); if (await this.saveLook()) this.finishLook(); return; }
    if (prompt === 'remove' && choice === 'remove') {
      const look = this.lookSession(); if (!look) return;
      this.busy.set(true); this.error.set('');
      try { await look.remove(); this.lookPrompt.set(null); this.busy.set(false); this.notice.set('lookRemovedNotice'); this.finishLook(); }
      catch (e) { const key = TriggerLookSession.errorKey(e); this.lookPrompt.set(null); this.lookConflict.set(key === 'lookConflict'); this.error.set(key === 'lookConflict' ? '' : this.t(key === 'lookErrorSave' ? 'lookErrorRemove' : key)); }
      finally { this.busy.set(false); }
    }
  }
  private finishLook(): void {
    const look = this.lookSession(); if (!look) return;
    this.lookClosed.emit({ triggerId: look.target.triggerId, changed: look.changed, look: look.changed ? look.summary : null });
    if (this.embedded()) return;
    this.stopPointer(); this.resetSimulation(); this.lookPicker.set(null); this.lookPrompt.set(null); this.lookConflict.set(false); this.error.set('');
    this.designDraft.set(null); this.lookSession.set(null); this.previewDesign.set(false); this.saved.set(false);
    const stash = this.lookStash; this.lookStash = null;
    if (stash) { this.history.restore(stash.history); this.selectedId.set(stash.selectedId); this.rightTab.set(stash.rightTab); this.mobileTab.set(stash.mobileTab); this.testOpen.set(stash.testOpen); }
  }
  /** Triggers page route guard: a save in progress keeps the page; unsaved look changes ask before leaving. */
  lookCanLeave(): boolean {
    if (!this.lookSession()) return true;
    if (this.busy()) return false;
    return !this.lookDirty() || window.confirm(this.t('lookLeaveUnsaved'));
  }
  openLookPicker(kind: TriggerMediaKind, target: LookPickTarget): void { if (this.lookSession() && !this.busy()) this.lookPicker.set({ kind, target }); }
  /** The selected object's file in a look (picture/GIF or video). */
  lookObjectKind(): TriggerMediaKind { return this.selected()?.kind === 'video' ? 'video' : 'picture'; }
  /** A file picked from the trigger library: objects get `mediaId` + its playback URL, sounds `mediaId`, `url` and name. Never `assetId`. */
  useLookMedia(item: MediaLibraryItem): void {
    const picker = this.lookPicker(); this.lookPicker.set(null);
    const asset = item.asset; if (!picker || !asset?.playbackUrl) return;
    const mediaType = asset.mediaType ?? item.mediaType, name = (item.localAlias || asset.displayName || '').slice(0, 120);
    if (picker.target.mode === 'object') {
      const widget = this.selected();
      if (!widget || (widget.kind === 'video') !== (mediaType === 'video') || mediaType === 'audio') return;
      const { assetId: _asset, unavailable: _gone, ...rest } = widget;
      this.updateWidgets(all => all.map(w => w.id === widget.id ? { ...rest, mediaId: item._id, mediaUrl: asset.playbackUrl, mediaType } : w));
      return;
    }
    if (mediaType !== 'audio') return;
    const file = { mediaId: item._id, url: asset.playbackUrl, mediaType, name };
    if (picker.target.mode === 'add') {
      const sounds = this.alertSounds(); if (sounds.length >= MAX_ALERT_SOUNDS) return;
      const ids = new Set(sounds.map(s => s.id)); let n = sounds.length + 1; while (ids.has('sound-' + n)) n++;
      this.changeSounds(all => [...all, { id: 'sound-' + n, ...file, volume: 1, delay: 0, fadeIn: 0, fadeOut: 0 }], null);
      this.revealSound('sound-' + n);
    } else { const id = picker.target.id; this.changeSounds(all => all.map(s => { if (s.id !== id) return s; const { assetId: _a, unavailable: _u, ...rest } = s; return { ...rest, ...file }; }), null); }
  }
  /** A look's sound or object without a usable file (removed from the trigger library). */
  readonly lookMissing = computed(() => !!this.lookSession() && (this.widgets().some(w => w.unavailable) || this.alertSounds().some(s => s.unavailable)));
  /** Keyboard checks skip the editor's own dialogs, never a dialog that hosts the whole editor (Triggers page). */
  private inDialog(target: Element, selector: string): boolean {
    const dialog = target.closest(selector); return !!dialog && this.host.contains(dialog);
  }
}
