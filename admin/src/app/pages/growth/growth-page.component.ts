import { ChangeDetectionStrategy, Component, OnDestroy, OnInit, computed, inject, signal } from '@angular/core';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { Subscription } from 'rxjs';

import { GrowthApiService } from '../../services/growth-api.service';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { clockTime, formatNumber, plural } from '../../shared/format';
import {
  COLLECTION_START_LABEL,
  type EcosystemView,
  type SummaryView,
  coverage,
  ecosystemView,
  formatSeconds,
  previousPeriod,
  rate,
  summaryView,
  windowLabel,
} from './growth-model';
import { GrowthGoalComponent } from './growth-goal.component';
import { GrowthActivityComponent } from './growth-activity.component';
import { GrowthModulesComponent } from './growth-modules.component';
import { GrowthBreadthComponent } from './growth-breadth.component';
import { GrowthCheckpointsComponent, type Checkpoint } from './growth-checkpoints.component';
import { GrowthAcquisitionComponent } from './growth-acquisition.component';
import { GrowthEnrollmentComponent } from './growth-enrollment.component';
import { GrowthPeriodComponent } from './growth-period.component';
import { GrowthMeasuresComponent } from './growth-measures.component';

export type GrowthDays = 7 | 30 | 90 | 365;

/** The rolling periods the summary API offers. The ecosystem report is always the last 30 days. */
const PERIODS: Array<{ days: GrowthDays; short: string; long: string }> = [
  { days: 7, short: '7d', long: '7 days' },
  { days: 30, short: '30d', long: '30 days' },
  { days: 90, short: '90d', long: '90 days' },
  { days: 365, short: '1y', long: '1 year' },
];
const DEFAULT_DAYS: GrowthDays = 30;
const parseDays = (value: string | null): GrowthDays => {
  const days = Number(value);
  return PERIODS.find((period) => period.days === days)?.days ?? DEFAULT_DAYS;
};
const periodText = (days: number): string => (days === 365 ? 'Last year' : `Last ${days} days`);

/** In-page shortcuts for a long phone page. The fallback is the zone, which exists in every state. */
const JUMPS = [
  { id: 'gr-goal', zone: 'gr-eco', label: 'Goal' },
  { id: 'gr-modules', zone: 'gr-eco', label: 'Modules' },
  { id: 'gr-retention', zone: 'gr-eco', label: 'Retention' },
  { id: 'gr-acq', zone: 'gr-acq', label: 'Acquisition' },
  { id: 'gr-usage', zone: 'gr-acq', label: 'Usage' },
];

/**
 * Growth report: "Are we on the way to 1,000 active creators, and where do they come from?"
 *
 * Two reports, kept visibly apart:
 * - the ecosystem report (`/admin-site/growth/ecosystem`): a fixed rolling 30-day window that matches the goal;
 * - the summary report (`/admin-site/growth/summary?days=`): acquisition, enrollment and usage over the
 *   period the owner picks (7, 30, 90 or 365 days, in the URL as `?days=`).
 * Collection is first-party only and started Dec 13, 2026, with no imported history: windows reaching
 * further back say how much of them is collected.
 */
@Component({
  selector: 'app-growth-page',
  templateUrl: './growth-page.component.html',
  styleUrls: ['./growth-shared.css', './growth-page.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    RouterLink,
    ReportTabsComponent,
    IconComponent,
    SkeletonComponent,
    GrowthGoalComponent,
    GrowthActivityComponent,
    GrowthModulesComponent,
    GrowthBreadthComponent,
    GrowthCheckpointsComponent,
    GrowthAcquisitionComponent,
    GrowthEnrollmentComponent,
    GrowthPeriodComponent,
    GrowthMeasuresComponent,
  ],
})
export class GrowthPageComponent implements OnInit, OnDestroy {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);

  readonly periods = PERIODS;
  readonly jumps = JUMPS;
  readonly startLabel = COLLECTION_START_LABEL;
  readonly num = formatNumber;
  readonly plural = plural;
  readonly seconds = formatSeconds;

  /** The period picked in the URL. The summary on screen may still be an earlier one while this loads. */
  readonly days = signal<GrowthDays>(DEFAULT_DAYS);

  readonly eco = signal<EcosystemView | null>(null);
  readonly ecoLoading = signal(true);
  readonly ecoFailed = signal(false);
  readonly ecoAt = signal<number | null>(null);
  private ecoRequest?: Subscription;

  readonly summary = signal<SummaryView | null>(null);
  readonly summaryLoading = signal(true);
  readonly summaryFailed = signal(false);
  readonly summaryAt = signal<number | null>(null);
  private summaryRequest?: Subscription;
  private paramsSub?: Subscription;

  /* ---------- Ecosystem (fixed 30 days) ---------- */

  readonly ecoWindow = computed(() => windowLabel(this.eco()?.window));
  readonly ecoCoverage = computed(() => coverage(this.eco()?.window));
  readonly ecoUpdated = computed(() => clockTime(this.ecoAt()));

  /** The page's answer: where the goal stands, in words, and how much of the window is collected. */
  readonly answer = computed(() => {
    const e = this.eco();
    if (!e) return null;
    const active = e.active_creators_30d;
    const goal = e.goal?.active_creators || 1000;
    const remaining = Math.max(0, e.goal?.remaining ?? goal - active);
    const reached = remaining === 0 && active > 0;
    // The share rides in the headline; "to go", the milestone and the pace sit in the goal tile right below, so they aren't repeated here.
    const share = active ? ` · ${rate(e.goal?.progress ?? active / goal)}` : '';
    const title = reached
      ? `Goal reached: ${formatNumber(active)} active creators`
      : `${formatNumber(active)} of ${formatNumber(goal)} active creators${share}`;
    const parts: string[] = [];
    if (reached) parts.push(`The ${e.goal.year} goal of ${formatNumber(goal)} is met for the last 30 days.`);
    else if (!active) parts.push(`No creator used a module or went live with the bot on in the last 30 days yet; ${formatNumber(goal)} to go.`);
    // Active = a module use (live or offline) or a live stream seen with the bot on; say how many only went live.
    const enabledOnly = e.enabled_only_creators;
    if (active && typeof enabledOnly === 'number' && enabledOnly > 0) {
      parts.push(`${formatNumber(Math.max(0, active - enabledOnly))} used a module; ${formatNumber(enabledOnly)} only went live with the bot on.`);
    }
    if (active && previousPeriod(e.window) !== 'none') {
      parts.push(
        `${formatNumber(e.new_creators)} new, ${formatNumber(e.retained_creators)} kept, ${formatNumber(e.returning_creators)} came back and ${formatNumber(e.inactive_creators)} stopped.`,
      );
    }
    const cov = this.ecoCoverage();
    const partial = cov.partial
      ? `Only ${plural(cov.covered, 'day')} of ${cov.total} ${cov.covered === 1 ? 'is' : 'are'} collected: data starts ${COLLECTION_START_LABEL}, with no older history.`
      : null;
    return { tone: reached ? ('ok' as const) : ('plain' as const), title, text: parts.join(' '), partial };
  });

  readonly usageCheckpoints = computed<Checkpoint[]>(() => {
    const r = this.eco()?.retention;
    return [
      { key: 'd1', label: 'Day 1', window: r?.d1 },
      { key: 'd7', label: 'Day 7', window: r?.d7 },
      { key: 'd30', label: 'Day 30', window: r?.d30 },
      { key: 'd90', label: 'Day 90', window: r?.d90 },
    ];
  });

  readonly retentionAnswer = computed(() => {
    const r = this.eco()?.retention;
    if (!r || !r.signups) return `No signups since collection started on ${COLLECTION_START_LABEL}, so there is nobody to follow yet.`;
    const first = [r.d1, r.d7, r.d30, r.d90].find((w) => w && w.eligible > 0);
    if (!first || !r.d1?.eligible) {
      return `${plural(r.signups, 'signup')} to follow. The first check needs a full day 1 after signup to pass, so no rate yet.`;
    }
    return `${formatNumber(r.d1.returned)} of ${formatNumber(r.d1.eligible)} creators were active again on day 1 (${rate(r.d1.rate)}), from ${plural(r.signups, 'signup')} in the last year.`;
  });

  readonly streams = computed(() => {
    const s = this.eco()?.streams;
    if (!s) return null;
    const average = Number.isFinite(s.modules_average) ? Math.round(s.modules_average * 10) / 10 : 0;
    return { ...s, average: s.identified ? average.toLocaleString('en-US') : '—' };
  });

  /* ---------- Summary (rolling period) ---------- */

  /** The period of the numbers on screen, which can lag the picked one while it loads or after an error. */
  readonly shownDays = computed(() => this.summary()?.window?.days ?? this.days());
  readonly periodChip = computed(() => periodText(this.shownDays()));
  readonly summaryWindow = computed(() => windowLabel(this.summary()?.window));
  readonly summaryCoverage = computed(() => coverage(this.summary()?.window));
  readonly summaryUpdated = computed(() => clockTime(this.summaryAt()));
  readonly summaryStale = computed(() => !!this.summary() && this.shownDays() !== this.days());
  readonly pickedText = computed(() => periodText(this.days()).toLowerCase());

  ngOnInit(): void {
    this.loadEcosystem();
    this.paramsSub = this.route.queryParamMap.subscribe((params) => {
      const days = parseDays(params.get('days'));
      const changed = days !== this.days();
      this.days.set(days);
      if (changed || (!this.summary() && !this.summaryRequest)) this.loadSummary();
    });
  }

  ngOnDestroy(): void {
    this.paramsSub?.unsubscribe();
    this.ecoRequest?.unsubscribe();
    this.summaryRequest?.unsubscribe();
  }

  refresh(): void {
    this.loadEcosystem();
    this.loadSummary();
  }

  /** Keeps the period in the URL (30 days is the default and stays out of it), so links and Back restore it. */
  setDays(days: GrowthDays): void {
    if (days === this.days()) return;
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams: { days: days === DEFAULT_DAYS ? null : days },
      queryParamsHandling: 'merge',
      replaceUrl: true,
    });
  }

  loadEcosystem(): void {
    this.ecoRequest?.unsubscribe();
    this.ecoLoading.set(true);
    this.ecoRequest = this.api.ecosystem().subscribe({
      next: (response) => {
        if (!response || response.error || !response.data) {
          this.ecoFailedNow();
          return;
        }
        this.eco.set(ecosystemView(response.data));
        this.ecoAt.set(Date.now());
        this.ecoFailed.set(false);
        this.ecoLoading.set(false);
      },
      error: () => this.ecoFailedNow(),
    });
  }

  loadSummary(): void {
    this.summaryRequest?.unsubscribe();
    this.summaryLoading.set(true);
    this.summaryRequest = this.api.summary(this.days()).subscribe({
      next: (response) => {
        if (!response || response.error || !response.data) {
          this.summaryFailedNow();
          return;
        }
        this.summary.set(summaryView(response.data));
        this.summaryAt.set(Date.now());
        this.summaryFailed.set(false);
        this.summaryLoading.set(false);
      },
      error: () => this.summaryFailedNow(),
    });
  }

  /** Scrolls to a part of the page and moves focus there, so keyboard and screen-reader users land with it. */
  jump(id: string, zone: string): void {
    const target = document.getElementById(id) ?? document.getElementById(zone);
    if (!target) return;
    const reduce = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
    target.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
    target.focus({ preventScroll: true });
  }

  private ecoFailedNow(): void {
    this.ecoFailed.set(true);
    this.ecoLoading.set(false);
  }

  private summaryFailedNow(): void {
    this.summaryFailed.set(true);
    this.summaryLoading.set(false);
  }
}
