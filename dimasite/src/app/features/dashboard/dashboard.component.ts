import {
  afterNextRender,
  afterRenderEffect,
  AfterRenderRef,
  ChangeDetectionStrategy,
  Component,
  computed,
  effect,
  ElementRef,
  inject,
  Injector,
  OnDestroy,
  OnInit,
  signal,
  viewChild
} from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { distinctUntilChanged, map, of, shareReplay, Subscription, switchMap } from 'rxjs';

import {
  DashboardStreamHistoryPoint,
  LiveSessionMetrics
} from '../../models/dashboard.model';
import type { ModerationActionLogEntry } from '../../models/moderation.model';
import type { AiUsageSummaryData } from '../../models/usage.model';
import { BotAccessService } from '../../services/bot-access.service';
import { DashboardApiService } from '../../services/dashboard-api.service';
import { LanguageService } from '../../services/language.service';
import { ModerationApiService } from '../../services/moderation-api.service';
import { SessionAuthService } from '../../services/session-auth.service';
import { UsageApiService } from '../../services/usage-api.service';
import { LfIconComponent, LfIconName } from '../../shared/lf-icon/lf-icon.component';
import { ThrottleClickDirective } from '../../shared/directives/throttle-click.directive';
import { getRouteParam, watchRouteParam } from '../../shared/utils/route-param.util';
import { creditDisplay, usageCreditDisplay } from '../../shared/utils/credit-display.util';
import type { ReferralPromoReward } from '../../shared/referral-promo-banner/referral-promo-banner.component';
import { environment } from '../../../environments/environment';
import { ChatEventsService } from '../chat-events/chat-events.service';
import { GoalsSectionComponent } from './components/goals/goals-section.component';
import { DashboardModerationCardComponent, ModLoad } from './components/dashboard-moderation-card.component';
import { compareWeeks, pctChange, summarizeAutomod } from './dashboard-week.util';
import { dashboardFormatters, dashboardLocale, formatHours, toUtcDayKey } from './dashboard-format.util';
import { DashboardUsageCardComponent } from './components/dashboard-usage-card.component';
import { DashboardRaidCardComponent } from './components/dashboard-raid-card.component';
import { DashboardInsightsCardComponent } from './components/dashboard-insights-card.component';
// Used only inside @defer blocks, so each downloads on first use (keep them out of
// other code in this file, or they join the dashboard's first download again).
import { DashboardHistoryChartComponent } from './components/dashboard-history-chart.component';
import { LoadingIndicatorComponent } from '../../components/loading/loading-indicator.component';
import { ReferralPromoBannerComponent } from '../../shared/referral-promo-banner/referral-promo-banner.component';

type TimeRange = '7d' | '15d' | '30d';
type Topic = 'tips' | 'games' | 'days' | 'raids' | 'moderation' | 'commands' | 'emotes';
type Pane = 'channel' | 'bot';

const TOPICS: Topic[] = ['tips', 'games', 'days', 'raids', 'moderation', 'commands', 'emotes'];
const CHANNEL_TOPICS: Topic[] = ['tips', 'games', 'days', 'raids'];
const BOT_TOPICS: Topic[] = ['moderation', 'commands', 'emotes'];
const TOPICS_KEY = 'dimasite.dashboard.topics';

/** Cards still being built: shown as "coming soon" so the layout is final. */
const SOON_ICONS: Partial<Record<Topic, LfIconName>> & Record<'tips', LfIconName> = {
  tips: 'bulb',
  games: 'gamepad',
  days: 'calendar',
  raids: 'users',
  commands: 'terminal',
  emotes: 'smile'
};

type DashboardViewerRole = 'owner' | 'admin' | 'viewer';

interface WeekFact {
  key: 'streams' | 'hours' | 'follows' | 'viewers' | 'subs' | 'bits';
  value: string;
  change: number | null;
}

/**
 * Streamer dashboard ("Split + Briefing"): bot health on top, shortcuts to
 * the most used modules, then the channel's week next to what the bot did.
 * Phones switch sides with two tabs and keep a one-line bot strip. "Show me"
 * chips choose the topics. Cards whose data isn't collected yet show as
 * "coming soon". The 30-day chart, stream list and goals sit in folded
 * sections at the bottom; their code and data load the first time they open.
 */
@Component({
  selector: 'app-dashboard',
  imports: [
    GoalsSectionComponent,
    DashboardHistoryChartComponent,
    ReferralPromoBannerComponent,
    LfIconComponent,
    DashboardModerationCardComponent,
    DashboardRaidCardComponent,
    DashboardUsageCardComponent,
    DashboardInsightsCardComponent,
    LoadingIndicatorComponent,
    ThrottleClickDirective,
    RouterLink
  ],
  templateUrl: './dashboard.component.html',
  styleUrl: './dashboard.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush
})
export class DashboardComponent implements OnInit, OnDestroy {
  private readonly route = inject(ActivatedRoute);
  /**
   * Goals fold. Links like Overlay Studio's "Open Goals" (#goals) open it and bring it
   * into view, on arrival or later. The goals code loads the first time it opens.
   */
  readonly goalsExpanded = signal(this.route.snapshot.fragment === 'goals');
  readonly goalsLoaded = signal(this.goalsExpanded());
  private readonly goalsFold = viewChild<ElementRef<HTMLDetailsElement>>('goalsFold');
  /** Bumped for each #goals request (the first comes from the fragment on arrival). */
  private readonly goalsScrollRequest = signal(0);
  private goalsScrollHandled = 0;
  /** Stream history fold: the chart and the stream rows render the first time it opens. */
  readonly historyExpanded = signal(false);
  readonly historyOpened = signal(false);
  private readonly dashboardApi = inject(DashboardApiService);
  private readonly languageService = inject(LanguageService);
  private readonly sessionAuth = inject(SessionAuthService);
  private readonly moderationApi = inject(ModerationApiService);
  private readonly usageApi = inject(UsageApiService);
  private readonly chatEvents = inject(ChatEventsService);
  readonly botAccess = inject(BotAccessService);
  /** One formatter set per language: templates format dozens of numbers on every render. */
  private readonly locale = computed(() => dashboardLocale(this.languageService.currentLanguage()));
  private readonly formatters = computed(() => dashboardFormatters(this.locale()));
  private readonly shortDateFormatter = computed(() =>
    new Intl.DateTimeFormat(this.locale(), { month: 'short', day: 'numeric' })
  );
  private readonly streamerParam$ = watchRouteParam(this.route, 'streamer').pipe(
    map((value) => (value ?? '').trim().toLowerCase()),
    distinctUntilChanged(),
    shareReplay({ bufferSize: 1, refCount: true })
  );

  private dashboardLoadSub?: Subscription;
  private extrasSub = new Subscription();
  private timeContextInterval: number | null = null;
  private viewportResizeHandler: (() => void) | null = null;

  readonly selectedTimeRange = signal<TimeRange>('30d');
  readonly timeRanges: TimeRange[] = ['7d', '15d', '30d'];
  readonly isMobileViewport = signal(false);
  /** 960px and up: both panes show side by side (matches the stylesheet's breakpoint). */
  readonly isWideLayout = signal(false);
  readonly streamer = toSignal(this.streamerParam$, {
    initialValue: (getRouteParam(this.route, 'streamer') ?? '').trim().toLowerCase()
  });
  readonly channelID = signal<string | null>(null);
  readonly bootstrap = computed(() => this.dashboardApi.bootstrapData()?.data ?? null);
  readonly loading = computed(() => this.dashboardApi.loading());
  readonly errorMessage = signal<string | null>(null);

  readonly planTier = computed(() => this.sessionAuth.getPlanTierForStreamer(this.streamer()));
  readonly planLabel = computed(() => {
    const tier = this.planTier();
    if (tier === 'premium') return this.t('navbar.planPremium');
    if (tier === 'pro') return this.t('navbar.planPro');
    return this.t('navbar.planFree');
  });

  readonly channelName = computed(() => this.bootstrap()?.channel.name ?? '');
  readonly profileImageUrl = signal<string | null>(null);
  readonly displayName = computed(() => {
    const name = this.channelName().trim();
    if (name) {
      return name;
    }
    const login = this.streamer().trim();
    return login || '—';
  });
  readonly avatarUrl = computed(() => {
    const fromProfile = this.profileImageUrl();
    if (fromProfile) {
      return fromProfile;
    }
    const session = this.sessionAuth.session();
    const sessionLogin = (session?.twitchUser.login || '').trim().toLowerCase();
    if (sessionLogin && sessionLogin === this.streamer() && session?.twitchUser.profile_image_url) {
      return session.twitchUser.profile_image_url;
    }
    return null;
  });
  readonly avatarLetter = computed(() => {
    const name = this.displayName().trim();
    return name ? name.charAt(0).toUpperCase() : '?';
  });
  readonly viewerRole = computed<DashboardViewerRole | null>(() => this.bootstrap()?.role ?? null);
  readonly viewerRoleLabel = computed(() => {
    const role = this.viewerRole();
    if (role === 'owner' || role === 'admin') {
      return this.t(`dashboard.roles.${role}`);
    }

    return '';
  });
  readonly isOwner = computed(() => this.viewerRole() === 'owner');
  readonly streamHistoryData = computed<DashboardStreamHistoryPoint[]>(() => {
    const history = this.getDisplayStreamHistory();
    return this.filterByTimeRange(history);
  });
  readonly streamHistoryRows = computed<DashboardStreamHistoryPoint[]>(() => {
    const history = [...this.streamHistoryData()];
    history.sort((left, right) => new Date(right.date).getTime() - new Date(left.date).getTime());
    return history;
  });
  readonly totalFollowers = computed(() => this.bootstrap()?.totalFollowers ?? 0);
  readonly totalSubs = computed(() => this.bootstrap()?.totalSubs ?? 0);

  // ---------------------------------------------------------------- AI credits
  readonly usageSummary = signal<AiUsageSummaryData | null>(null);
  readonly aiCreditDisplay = computed(() => creditDisplay(this.dashboardApi.aiCredits(), this.planTier()));
  readonly aiCreditsData = computed(() => this.aiCreditDisplay().credits);
  readonly aiCreditsEstimated = computed(() => this.aiCreditDisplay().estimated);
  readonly aiCreditsAvailable = computed(() => this.aiCreditsData()?.available ?? false);
  readonly aiCreditsPercentLeft = computed(() => {
    const data = this.aiCreditsData();
    if (!data?.limit || data.limit <= 0) return 0;
    return Math.min(100, Math.max(0, Math.round(((data.limit - data.used) / data.limit) * 100)));
  });
  readonly aiCreditsExhausted = computed(() => {
    const data = this.aiCreditsData();
    return !!data && data.available && data.balance <= 0;
  });
  /** Short "will my credits last?" line for the health row. */
  readonly creditsForecast = computed<{ warn: boolean; text: string }>(() => {
    const summary = this.usageSummary();
    const pace = usageCreditDisplay(summary).pacing;
    const endsAt = summary?.billingPeriod?.endsAt;
    const date = endsAt ? this.shortDate(endsAt) : '';
    if (!this.aiCreditsAvailable()) {
      return {
        warn: false,
        text: this.t(this.aiCreditsEstimated() ? 'usage.balance.syncing' : 'dashboard.kpis.aiCreditsNotAvailable')
      };
    }
    if (this.aiCreditsExhausted() || pace?.status === 'exhausted') {
      return { warn: true, text: date ? this.t('dashboard.brief.credits.out', { date }) : this.t('dashboard.brief.credits.outNow') };
    }
    if (!pace || !date) {
      return { warn: false, text: this.t('dashboard.brief.credits.left') };
    }
    if (pace.status === 'no_usage') {
      return { warn: false, text: this.t('dashboard.brief.credits.noUsage', { date }) };
    }
    const runout = pace.estimatedDaysUntilExhaustion;
    if (pace.expectedToExhaustWithinPeriod && runout !== null) {
      const gap = Math.max(1, Math.round(pace.remainingPeriodDays - runout));
      return runout < 1
        ? { warn: true, text: this.t('dashboard.brief.credits.runOutSoon', { gap }) }
        : {
            warn: true,
            text: this.t(gap === 1 ? 'dashboard.brief.credits.runOutOne' : 'dashboard.brief.credits.runOut', {
              days: Math.floor(runout),
              gap
            })
          };
    }
    return { warn: false, text: this.t('dashboard.brief.credits.lasts', { date }) };
  });

  // ----------------------------------------------------------- bot + automod
  /** The signed-in streamer's own channel (not one they manage for someone else). */
  readonly isOwnChannel = computed(() => this.botAccess.isOwnChannel(this.channelID()));
  /** Own channel follows the navbar's add/remove control; other channels use the bootstrap. */
  readonly chatEnabled = computed(() =>
    this.isOwnChannel() ? this.botAccess.chatEnabled() : (this.bootstrap()?.channel.chatEnabled ?? false)
  );
  /**
   * Own channel without full access yet: show the "Get started" card and keep the states
   * that only full access turns on (chat events, automod) calm instead of orange.
   */
  readonly setupMode = computed(() => this.isOwnChannel() && !this.botAccess.hasFullAccess());
  /** Phone strip colour: orange only for real problems. */
  readonly stripTone = computed<'ok' | 'calm' | 'warn'>(() => {
    const setup = this.setupMode();
    if ((!this.chatEnabled() && !setup) || this.creditsForecast().warn || (!setup && this.modEnabled() === false)) return 'warn';
    return this.chatEnabled() ? 'ok' : 'calm';
  });

  readonly modState = signal<ModLoad>('loading');
  readonly modLogs = signal<ModerationActionLogEntry[]>([]);
  readonly modTotal = signal(0);
  readonly modEnabled = signal<boolean | null>(null);
  readonly automod = computed(() => summarizeAutomod(this.modLogs(), this.modTotal(), this.currentTimeContext()));
  readonly automodCount = computed(() => {
    const week = this.automod();
    return `${this.formatNumber(week.actions)}${week.capped ? '+' : ''}`;
  });

  readonly eventsState = signal<ModLoad>('loading');
  readonly eventsOn = signal(0);
  readonly eventsTotal = signal(0);

  // ------------------------------------------------------------- live + week
  readonly isLive = computed(() => this.dashboardApi.liveStatus()?.data?.isLive ?? false);
  readonly liveStream = computed(() => this.dashboardApi.liveStatus()?.data?.stream ?? null);
  readonly liveSession = computed(() => this.dashboardApi.liveSessionMetrics());
  readonly liveFor = computed(() => this.formatHours((this.liveSession()?.durationMinutes ?? 0) / 60));

  readonly currentTimeContext = signal(new Date());
  readonly serverTimeDisplay = computed(() => this.formatTimeContext(this.currentTimeContext(), 'UTC'));
  readonly localTimeDisplay = computed(() => this.formatTimeContext(this.currentTimeContext()));

  readonly week = computed(() => compareWeeks(this.getDisplayStreamHistory(), this.currentTimeContext()));
  readonly weekLabel = computed(() =>
    this.t('dashboard.brief.week', { from: this.shortDate(this.week().from), to: this.shortDate(this.week().to) })
  );
  readonly followChange = computed(() => pctChange(this.week().now.follows, this.week().before.follows));
  readonly weekFacts = computed<WeekFact[]>(() => {
    const { now, before } = this.week();
    return [
      { key: 'streams', value: this.formatNumber(now.streams), change: pctChange(now.streams, before.streams) },
      { key: 'hours', value: this.formatHours(now.hours), change: pctChange(now.hours, before.hours) },
      { key: 'follows', value: this.formatNumber(now.follows), change: pctChange(now.follows, before.follows) },
      { key: 'viewers', value: this.formatNumber(now.viewers), change: pctChange(now.viewers, before.viewers) },
      { key: 'subs', value: this.formatNumber(now.subs), change: pctChange(now.subs, before.subs) },
      { key: 'bits', value: this.formatCompactNumber(now.bits), change: pctChange(now.bits, before.bits) }
    ];
  });
  readonly answerHeadline = computed(() => {
    const now = this.week().now;
    if (!now.streams) return this.t('dashboard.brief.answer.none');
    return this.t(now.streams === 1 ? 'dashboard.brief.answer.streamsOne' : 'dashboard.brief.answer.streams', {
      count: now.streams,
      hours: this.formatHours(now.hours)
    });
  });
  readonly answerRest = computed(() => {
    const { now, lastStream } = this.week();
    const parts: string[] = [];
    if (now.streams) {
      const change = this.followChange();
      parts.push(
        change === null
          ? this.t('dashboard.brief.answer.follows', { count: this.formatNumber(now.follows) })
          : this.t('dashboard.brief.answer.followsChange', { count: this.formatNumber(now.follows), change: this.signedPct(change) })
      );
    } else if (lastStream) {
      parts.push(this.t('dashboard.brief.answer.last', { date: this.shortDate(lastStream) }));
    }
    if (!this.setupMode() && this.modState() === 'ready' && this.modEnabled() !== false) {
      parts.push(
        this.automod().actions
          ? this.t('dashboard.brief.answer.automod', { count: this.automodCount() })
          : this.t('dashboard.brief.answer.automodNone')
      );
    }
    return parts.join(' ');
  });

  // ----------------------------------------------------------- layout choices
  readonly pane = signal<Pane>('channel');
  private readonly injector = inject(Injector);
  private afterPaintRef: AfterRenderRef | null = null;
  private afterPaintFrame: number | null = null;
  private afterPaintTimer: ReturnType<typeof setTimeout> | null = null;
  /** Stops keeping the goals fold in view (see pinGoals). */
  private goalsPinStop: (() => void) | null = null;
  /** The bot pane is on screen: always from 960px up, on phones once its tab is picked. */
  readonly botPaneShown = computed(() => this.isWideLayout() || this.pane() === 'bot');
  readonly topics = TOPICS;
  readonly chosenTopics = signal<Topic[]>(this.readTopics());
  readonly anyChannel = computed(() => CHANNEL_TOPICS.some((t) => this.chosenTopics().includes(t)));
  readonly anyBot = computed(() => BOT_TOPICS.some((t) => this.chosenTopics().includes(t)));
  readonly soonIcons = SOON_ICONS as Record<Topic, LfIconName>;
  readonly shortcuts: Array<{ key: string; icon: LfIconName; path: string }> = [
    { key: 'tts', icon: 'mic', path: 'tts' },
    { key: 'chatEvents', icon: 'chat', path: 'chat-events' },
    { key: 'triggers', icon: 'play', path: 'triggers' },
    { key: 'moderation', icon: 'shield', path: 'moderation' }
  ];

  /**
   * Axis color guide shown under the chart on small screens, where the rotated
   * y-axis names are hidden to keep the tick labels from colliding. Each chip
   * lists the series colors that share that scale.
   */
  readonly chartAxisChips = computed<{ id: string; label: string; colors: string[] }[]>(() => [
    {
      id: 'engagement',
      label: this.t('dashboard.charts.axes.engagement'),
      colors: ['#22c55e', '#8b5cf6', '#a78bfa']
    },
    { id: 'hours', label: this.t('dashboard.charts.axes.hours'), colors: ['#7c3aed'] },
    { id: 'bits', label: this.t('dashboard.charts.axes.bits'), colors: ['#f59e0b'] },
    { id: 'donations', label: this.t('dashboard.charts.axes.donations'), colors: ['#ec4899'] }
  ]);

  private readonly REFERRAL_PROMO_DISMISS_KEY = 'dimasite.referral_promo.dismissed_at';
  private readonly REFERRAL_PROMO_DISMISS_TTL_MS = 7 * 24 * 60 * 60 * 1000;
  readonly showReferralPromo = signal(false);
  readonly referralPromoLink = computed(() => `/${this.streamer()}/modules/referrals`);
  // Mirrors BOT_SUBSCRIPTION_REWARDS (monthly) in dimabot/src/utils/referral.ts.
  readonly referralPromoRewards = computed<ReferralPromoReward[]>(() => [
    {
      plan: 'premium',
      label: this.t('dashboard.referralPromo.premium'),
      amount: this.t('dashboard.referralPromo.perMonth', { credits: 50 })
    },
    {
      plan: 'pro',
      label: this.t('dashboard.referralPromo.pro'),
      amount: this.t('dashboard.referralPromo.perMonth', { credits: 100 })
    }
  ]);

  constructor() {
    effect(() => {
      const tier = this.planTier();
      if (typeof document !== 'undefined') {
        document.documentElement.setAttribute('data-plan-tier', tier);
      }
    });

    // #goals arriving later (a link while the dashboard is already open) opens the fold too.
    this.route.fragment.pipe(takeUntilDestroyed()).subscribe((fragment) => {
      if (fragment === 'goals') this.openGoals();
    });

    // Scrolls once the fold exists: on arrival the dashboard body renders only after its data loads.
    afterRenderEffect(() => {
      const request = this.goalsScrollRequest();
      const fold = this.goalsFold()?.nativeElement;
      if (!fold || request === this.goalsScrollHandled) return;
      this.goalsScrollHandled = request;
      this.pinGoals(fold);
    });
  }

  ngOnInit(): void {
    this.startTimeContextClock();
    this.setupViewportTracking();
    let bootstrapRequestedAt = 0;

    this.dashboardLoadSub = this.streamerParam$
      .pipe(
        switchMap((streamer) => {
          this.resetDashboardView();

          if (!streamer) {
            this.errorMessage.set(this.t('dashboard.errors.missingChannel'));
            return of(null);
          }

          void this.loadChannelAvatar(streamer);

          return this.sessionAuth.resolveChannelID(streamer).pipe(
            switchMap((channelID) => {
              if (!channelID) {
                this.errorMessage.set(this.t('dashboard.errors.missingChannel'));
                return of(null);
              }

              this.channelID.set(channelID);
              bootstrapRequestedAt = Date.now();
              return this.dashboardApi.getBootstrap(channelID);
            })
          );
        })
      )
      .subscribe({
        next: (response) => {
          const channelID = this.channelID();
          if (!response || !channelID) {
            return;
          }

          if (response.error || !response.data) {
            this.errorMessage.set(response.message ?? this.t('dashboard.errors.loadFailed'));
            return;
          }

          this.errorMessage.set(null);
          if (this.botAccess.isOwnChannel(channelID)) {
            // Ignored if the streamer added/removed the bot after this request started.
            this.botAccess.syncChatEnabled(Boolean(response.data.channel.chatEnabled), bootstrapRequestedAt);
          }
          // Health numbers shown above the fold: their requests start now.
          this.dashboardApi.startAiCreditsPolling(channelID);
          this.loadExtras(channelID);
          this.checkAndShowReferralPromo();
          // Bootstrap already carries live status; the socket starts once the summary has painted.
          this.runAfterPaint(() => {
            if (this.channelID() !== channelID) return;
            this.dashboardApi.startLiveStatusPolling(channelID);
          });
        },
        error: () => {
          this.errorMessage.set(this.t('dashboard.errors.loadFailed'));
        }
      });
  }

  ngOnDestroy(): void {
    this.cancelAfterPaint();
    this.stopGoalsPin();
    this.dashboardLoadSub?.unsubscribe();
    this.extrasSub.unsubscribe();
    this.dashboardApi.stopLiveStatusPolling();
    this.dashboardApi.resetState();

    if (this.timeContextInterval !== null) {
      window.clearInterval(this.timeContextInterval);
      this.timeContextInterval = null;
    }

    if (this.viewportResizeHandler && typeof window !== 'undefined') {
      window.removeEventListener('resize', this.viewportResizeHandler);
      this.viewportResizeHandler = null;
    }
  }

  t(key: string, params?: Record<string, string | number>): string {
    return this.languageService.translate(key, params);
  }

  link(...parts: string[]): string[] {
    return ['/', this.streamer(), ...parts];
  }

  // ------------------------------------------------------------------ topics
  on(topic: Topic): boolean {
    return this.chosenTopics().includes(topic);
  }

  toggleTopic(topic: Topic): void {
    const now = this.chosenTopics();
    const next = now.includes(topic) ? now.filter((t) => t !== topic) : TOPICS.filter((t) => t === topic || now.includes(t));
    this.chosenTopics.set(next);
    try {
      localStorage.setItem(TOPICS_KEY, JSON.stringify(next));
    } catch {
      // storage may be blocked
    }
  }

  private readTopics(): Topic[] {
    try {
      const raw = typeof localStorage !== 'undefined' ? localStorage.getItem(TOPICS_KEY) : null;
      if (raw) {
        const saved = JSON.parse(raw) as unknown;
        if (Array.isArray(saved)) return TOPICS.filter((t) => saved.includes(t));
      }
    } catch {
      // ignore broken saved state
    }
    return [...TOPICS];
  }

  /** Bot pane on phones: jump there from the one-line strip. */
  showBotPane(event: Event): void {
    event.preventDefault();
    this.pane.set('bot');
    if (typeof document !== 'undefined') {
      document.getElementById('dash-bot')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  }

  onHistoryToggle(event: Event): void {
    const open = (event.target as HTMLDetailsElement).open;
    this.historyExpanded.set(open);
    if (open) this.historyOpened.set(true);
  }

  /** Follows the streamer's own open/close, so later updates never fight it. */
  onGoalsToggle(event: Event): void {
    const open = (event.target as HTMLDetailsElement).open;
    this.goalsExpanded.set(open);
    if (open) this.goalsLoaded.set(true);
    else this.stopGoalsPin();
  }

  private openGoals(): void {
    this.goalsExpanded.set(true);
    this.goalsLoaded.set(true);
    this.goalsScrollRequest.update((value) => value + 1);
  }

  // -------------------------------------------------------------- formatting
  signedPct(value: number): string {
    return `${value > 0 ? '+' : value < 0 ? '−' : ''}${Math.abs(value)}%`;
  }

  shortDate(value: string | Date): string {
    const date = value instanceof Date ? value : new Date(value);
    if (Number.isNaN(date.getTime())) return '';
    return this.shortDateFormatter().format(date);
  }

  formatHistoryDate(value: string): string {
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) {
      return value;
    }

    return this.formatters().tableDate.format(date);
  }

  isStreamLiveToday(stream: DashboardStreamHistoryPoint): boolean {
    const liveMetrics = this.dashboardApi.liveSessionMetrics();
    if (!liveMetrics?.isLive) {
      return false;
    }

    return toUtcDayKey(stream.date) === toUtcDayKey(new Date().toISOString());
  }

  formatHours(hours: number): string {
    return formatHours(hours);
  }

  formatNumber(value: number): string {
    return this.formatters().number.format(Math.max(0, Math.round(value)));
  }

  formatCurrency(value: number): string {
    return this.formatters().currency.format(Math.max(0, value));
  }

  selectTimeRange(range: TimeRange): void {
    this.selectedTimeRange.set(range);
  }

  private getDisplayStreamHistory(): DashboardStreamHistoryPoint[] {
    const bootstrap = this.bootstrap();
    const history = [...(bootstrap?.streamHistory ?? [])];
    const liveSession = this.dashboardApi.liveSessionMetrics();
    const isLive = this.isLive();

    if (bootstrap?.isLive && history.length > 0) {
      const lastPoint = history[history.length - 1];
      if (this.isLikelySyntheticLivePoint(lastPoint)) {
        history.pop();
      }
    }

    if (isLive && liveSession) {
      history.push(this.buildLiveHistoryPoint(liveSession));
    }

    return history;
  }

  private buildLiveHistoryPoint(liveSession: LiveSessionMetrics): DashboardStreamHistoryPoint {
    return {
      date: new Date().toISOString(),
      viewers: liveSession.averageViewers,
      hours: Math.round(liveSession.durationMinutes / 6) / 10,
      bits: liveSession.bits,
      donations: liveSession.donations,
      follows: liveSession.follows,
      subs: liveSession.subs
    };
  }

  private isLikelySyntheticLivePoint(point: DashboardStreamHistoryPoint | undefined): boolean {
    if (!point) {
      return false;
    }

    const todayKey = toUtcDayKey(new Date().toISOString());
    return toUtcDayKey(point.date) === todayKey;
  }

  timeRangeLabel(range: TimeRange): string {
    return this.t(`dashboard.timeRange.${range}`);
  }

  private filterByTimeRange<T extends { date: string }>(source: T[]): T[] {
    if (source.length === 0) {
      return source;
    }

    const range = this.selectedTimeRange();
    const days = range === '7d' ? 7 : range === '15d' ? 15 : 30;
    return [...source]
      .sort((left, right) => new Date(left.date).getTime() - new Date(right.date).getTime())
      .slice(-days);
  }

  private startTimeContextClock(): void {
    if (this.timeContextInterval !== null) {
      window.clearInterval(this.timeContextInterval);
    }

    this.currentTimeContext.set(new Date());
    this.timeContextInterval = window.setInterval(() => {
      this.currentTimeContext.set(new Date());
    }, 60_000);
  }

  private setupViewportTracking(): void {
    if (typeof window === 'undefined') {
      return;
    }

    const updateViewport = () => {
      this.isMobileViewport.set(window.innerWidth <= 720);
      this.isWideLayout.set(window.innerWidth >= 960);
    };

    this.viewportResizeHandler = updateViewport;
    updateViewport();
    window.addEventListener('resize', updateViewport, { passive: true });
  }

  private formatTimeContext(value: Date, timeZone?: string): string {
    return new Intl.DateTimeFormat(this.getDashboardLocale(), {
      month: 'short',
      day: 'numeric',
      hour: 'numeric',
      minute: '2-digit',
      timeZone,
      timeZoneName: 'short'
    }).format(value);
  }

  private getDashboardLocale(): string {
    return this.locale();
  }

  formatCompactNumber(value: number): string {
    return this.formatters().compactNumber.format(Math.max(0, Number(value || 0)));
  }

  /**
   * The header's bot button (own channel): turn on works without full access (only the chat
   * approval from sign-in); turning off asks for a second tap. Clicks are throttled to 1 s.
   */
  readonly botButtonState = computed<'out' | 'needs-ok' | 'in' | 'confirm'>(() => {
    if (!this.chatEnabled()) return this.botAccess.chatNeedsTwitchOk() ? 'needs-ok' : 'out';
    return this.botLeaveConfirm() ? 'confirm' : 'in';
  });
  readonly botButtonLabel = computed(() => {
    this.languageService.currentLanguage();
    switch (this.botButtonState()) {
      case 'needs-ok': return this.t('botAccess.chat.allow');
      case 'in': return this.t('dashboard.quickActions.leaveChat');
      case 'confirm': return this.t('botAccess.chat.confirmOff');
      default: return this.t('dashboard.quickActions.joinBot');
    }
  });
  private readonly botLeaveConfirm = signal(false);
  private botLeaveConfirmTimer: ReturnType<typeof setTimeout> | null = null;

  onBotButton(): void {
    if (this.botAccess.chatBusy()) return;
    switch (this.botButtonState()) {
      case 'needs-ok':
        this.botAccess.allowChatOnTwitch();
        return;
      case 'out':
        void this.botAccess.setChat(true);
        return;
      case 'in':
        this.botLeaveConfirm.set(true);
        this.clearBotLeaveTimer();
        this.botLeaveConfirmTimer = setTimeout(() => this.botLeaveConfirm.set(false), 4000);
        return;
      case 'confirm':
        this.clearBotLeaveTimer();
        this.botLeaveConfirm.set(false);
        void this.botAccess.setChat(false);
        return;
    }
  }

  private clearBotLeaveTimer(): void {
    if (this.botLeaveConfirmTimer) {
      clearTimeout(this.botLeaveConfirmTimer);
      this.botLeaveConfirmTimer = null;
    }
  }

  giveFullAccess(): void {
    this.botAccess.startFullAccess('dashboard_setup');
  }

  /** Bot-side numbers: automod, chat events and the credits forecast. Each fails on its own. */
  private loadExtras(channelID: string): void {
    this.extrasSub.unsubscribe();
    this.extrasSub = new Subscription();

    this.extrasSub.add(
      this.moderationApi.getLogs(channelID, 1, 100).subscribe({
        next: (response) => {
          if (response.error || !response.data) {
            this.modState.set('error');
            return;
          }
          this.modLogs.set(response.data.logs ?? []);
          this.modTotal.set(response.data.total ?? 0);
          this.modState.set('ready');
        },
        error: () => this.modState.set('error')
      })
    );
    this.extrasSub.add(
      this.moderationApi.getSettings(channelID).subscribe({
        next: (response) => this.modEnabled.set(response.data ? response.data.enabled : null),
        error: () => this.modEnabled.set(null)
      })
    );
    this.extrasSub.add(
      this.chatEvents.getEvents(channelID).subscribe({
        next: (events) => {
          this.eventsTotal.set(events.length);
          this.eventsOn.set(events.filter((event) => event.enabled).length);
          this.eventsState.set('ready');
        },
        error: () => this.eventsState.set('error')
      })
    );
    this.extrasSub.add(
      this.usageApi.getSummary(channelID).subscribe({
        next: (response) => this.usageSummary.set(response.data ?? null),
        error: () => this.usageSummary.set(null)
      })
    );
  }

  reloadPage(): void {
    location.reload();
  }

  /**
   * Runs `task` just after the next render has been painted: after Angular renders,
   * wait one frame, then one task. A hidden tab never paints, so it only waits for the render.
   */
  private runAfterPaint(task: () => void): void {
    this.cancelAfterPaint();
    if (typeof window === 'undefined' || typeof window.requestAnimationFrame !== 'function') {
      task();
      return;
    }
    this.afterPaintRef = afterNextRender(() => {
      this.afterPaintRef = null;
      const later = () => {
        this.afterPaintFrame = null;
        this.afterPaintTimer = setTimeout(() => {
          this.afterPaintTimer = null;
          task();
        }, 0);
      };
      if (document.visibilityState === 'hidden') {
        later();
      } else {
        this.afterPaintFrame = window.requestAnimationFrame(later);
      }
    }, { injector: this.injector });
  }

  /**
   * Brings the goals fold to the top and keeps it there while the page is still growing:
   * the cards above, the goals list and fonts arrive after the jump and would push the
   * fold (and its New goal button) out of view. Each size change of the page or the fold
   * re-aligns it before paint. Stops at the streamer's first input (so it never fights
   * their scrolling), when the fold closes, on a new #goals request, or after 10 seconds.
   * Never moves focus.
   */
  private pinGoals(fold: HTMLDetailsElement): void {
    this.stopGoalsPin();
    // Instant: the page's smooth scrolling would aim at a spot that moves while it animates.
    const align = () => fold.scrollIntoView({ block: 'start', behavior: 'instant' });
    align();
    if (typeof window === 'undefined' || typeof ResizeObserver === 'undefined') return;

    const observer = new ResizeObserver(() => {
      if (!fold.isConnected || !fold.open) {
        this.stopGoalsPin();
        return;
      }
      align();
    });
    observer.observe(fold);
    observer.observe(document.body);
    const main = fold.closest('main');
    if (main) observer.observe(main);

    const inputEvents = ['pointerdown', 'wheel', 'touchstart', 'keydown'] as const;
    const onInput = () => this.stopGoalsPin();
    for (const name of inputEvents) {
      window.addEventListener(name, onInput, { capture: true, passive: true });
    }
    const cap = setTimeout(onInput, 10_000);

    this.goalsPinStop = () => {
      observer.disconnect();
      clearTimeout(cap);
      for (const name of inputEvents) {
        window.removeEventListener(name, onInput, { capture: true });
      }
    };
  }

  private stopGoalsPin(): void {
    const stop = this.goalsPinStop;
    this.goalsPinStop = null;
    stop?.();
  }

  private cancelAfterPaint(): void {
    this.afterPaintRef?.destroy();
    this.afterPaintRef = null;
    if (this.afterPaintFrame !== null) {
      window.cancelAnimationFrame(this.afterPaintFrame);
      this.afterPaintFrame = null;
    }
    if (this.afterPaintTimer !== null) {
      clearTimeout(this.afterPaintTimer);
      this.afterPaintTimer = null;
    }
  }

  private resetDashboardView(): void {
    this.cancelAfterPaint();
    this.stopGoalsPin();
    this.historyExpanded.set(false);
    this.historyOpened.set(false);
    this.dashboardApi.stopLiveStatusPolling();
    this.dashboardApi.resetState();
    this.extrasSub.unsubscribe();
    this.channelID.set(null);
    this.errorMessage.set(null);
    this.profileImageUrl.set(null);
    this.usageSummary.set(null);
    this.modState.set('loading');
    this.modLogs.set([]);
    this.modTotal.set(0);
    this.modEnabled.set(null);
    this.eventsState.set('loading');
    this.eventsOn.set(0);
    this.eventsTotal.set(0);
  }

  private async loadChannelAvatar(login: string): Promise<void> {
    const normalized = login.trim().toLowerCase();
    if (!normalized) {
      this.profileImageUrl.set(null);
      return;
    }

    const session = this.sessionAuth.session();
    const sessionLogin = (session?.twitchUser.login || '').trim().toLowerCase();
    if (sessionLogin === normalized && session?.twitchUser.profile_image_url) {
      this.profileImageUrl.set(session.twitchUser.profile_image_url);
      return;
    }

    try {
      const response = await fetch(
        `${environment.DIMA_API}/users?username=${encodeURIComponent(normalized)}`
      );
      if (!response.ok) {
        return;
      }
      const body = (await response.json()) as {
        data?: { profile_image_url?: string };
      };
      const imageUrl = body.data?.profile_image_url?.trim();
      if (imageUrl) {
        this.profileImageUrl.set(imageUrl);
      }
    } catch {
      // keep letter fallback
    }
  }

  private shouldShowReferralPromo(): boolean {
    let dismissedAt: string | null;
    try {
      dismissedAt = localStorage.getItem(this.REFERRAL_PROMO_DISMISS_KEY);
    } catch {
      return false;
    }
    if (!dismissedAt) {
      return true;
    }

    const elapsed = Date.now() - Number(dismissedAt);
    return !Number.isFinite(elapsed) || elapsed >= this.REFERRAL_PROMO_DISMISS_TTL_MS;
  }

  protected dismissReferralPromo(): void {
    try {
      localStorage.setItem(this.REFERRAL_PROMO_DISMISS_KEY, Date.now().toString());
    } catch { /* Still dismiss for the current page. */ }
    this.showReferralPromo.set(false);
  }

  private checkAndShowReferralPromo(): void {
    const role = this.viewerRole();
    if (role === 'viewer' || role === null) {
      return;
    }

    if (!this.shouldShowReferralPromo()) {
      return;
    }

    this.showReferralPromo.set(true);
  }
}
