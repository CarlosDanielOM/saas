import { ChangeDetectionStrategy, Component, Injector, OnDestroy, OnInit, afterNextRender, computed, inject, signal } from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import { ActivatedRoute, Router } from '@angular/router';
import { Observable, Subscription } from 'rxjs';

import { type Envelope } from '../../services/api-util';
import { type ExperimentsReport, GrowthApiService, type HealthReport, type InsightsReport } from '../../services/growth-api.service';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { clockTime, formatNumber, plural } from '../../shared/format';
import { COLLECTION_START_LABEL, coverage } from '../growth/growth-model';
import { buildHighlights } from './insights-highlights';
import { healthProblems } from './insights-health';
import {
  type CohortGroup,
  DEFAULT_DAYS,
  type InsightsDays,
  MIN_SAMPLE,
  PERIODS,
  insightsView,
  isGroup,
  parseDays,
  periodText,
  rangeLabel,
} from './insights-model';
import { type Evidence, InsightsHighlightsComponent } from './insights-highlights.component';
import { InsightsFunnelComponent } from './insights-funnel.component';
import { InsightsRetentionComponent } from './insights-retention.component';
import { type FeatureReveal, InsightsFeaturesComponent } from './insights-features.component';
import { InsightsJourneysComponent } from './insights-journeys.component';
import { InsightsActivityComponent } from './insights-activity.component';
import { InsightsHealthComponent } from './insights-health.component';
import { InsightsFeedsComponent } from './insights-feeds.component';
import { InsightsExperimentsComponent } from './insights-experiments.component';

/** One report the page reads, with its own loading, failure and retry. */
class Source<T> {
  readonly data = signal<T | null>(null);
  readonly loading = signal(true);
  readonly failed = signal(false);
  readonly at = signal<number | null>(null);
  private request?: Subscription;

  load(read: () => Observable<Envelope<T>>, map: (data: T) => T = (data) => data): void {
    this.request?.unsubscribe();
    this.loading.set(true);
    this.request = read().subscribe({
      next: (response) => {
        if (!response || response.error || !response.data) {
          this.fail();
          return;
        }
        try {
          this.data.set(map(response.data));
        } catch {
          this.fail();
          return;
        }
        this.at.set(Date.now());
        this.failed.set(false);
        this.loading.set(false);
      },
      error: () => this.fail(),
    });
  }
  get busy(): boolean {
    return !!this.request && !this.request.closed;
  }
  stop(): void {
    this.request?.unsubscribe();
  }
  private fail(): void {
    this.failed.set(true);
    this.loading.set(false);
  }
}

// Highlights fall back to the answer, which holds the load error and Try again when the report is missing.
const JUMPS = [
  { id: 'ins-highlights', zone: 'ins-answer', label: 'Highlights' },
  { id: 'ins-funnel', zone: 'ins-z-new', label: 'Funnel' },
  { id: 'ins-retention', zone: 'ins-z-new', label: 'Return' },
  { id: 'ins-features', zone: 'ins-z-new', label: 'Modules' },
  { id: 'ins-activity', zone: 'ins-z-active', label: 'Activity' },
  { id: 'ins-health', zone: 'ins-health', label: 'Data health' },
  { id: 'ins-experiments', zone: 'ins-experiments', label: 'Experiments' },
];

/** Where a row's evidence falls back to when the row itself isn't on screen. */
function fallbackOf(id: string): string | undefined {
  if (id.startsWith('ins-feature-')) return 'ins-features';
  if (id.startsWith('ins-stage-')) return 'ins-funnel';
  if (/^ins-(producer|queue|commercial|feed)-/.test(id)) return 'ins-health';
  return undefined;
}

/** In the page and laid out (an empty anchor or a collapsed row has no height). */
const shown = (el: HTMLElement | null): el is HTMLElement => !!el && el.offsetHeight > 0 && el.getClientRects().length > 0;

/**
 * Insights (step 4.5): "What keeps new creators, where do they get stuck, and can I trust the data?"
 *
 * Three owner-only reports load and retry on their own: insights over the period picked in the URL
 * (`?days=7|30|90|365`, 30 by default), and the live delivery health and read-only experiments, which the
 * period doesn't change. Highlights are written here from the insights report, sample-gated.
 */
@Component({
  selector: 'app-insights-page',
  templateUrl: './insights-page.component.html',
  styleUrls: ['./insights-shared.css', './insights-page.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    NgTemplateOutlet,
    ReportTabsComponent,
    IconComponent,
    SkeletonComponent,
    InsightsHighlightsComponent,
    InsightsFunnelComponent,
    InsightsRetentionComponent,
    InsightsFeaturesComponent,
    InsightsJourneysComponent,
    InsightsActivityComponent,
    InsightsHealthComponent,
    InsightsFeedsComponent,
    InsightsExperimentsComponent,
  ],
})
export class InsightsPageComponent implements OnInit, OnDestroy {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly injector = inject(Injector);
  private paramsSub?: Subscription;
  private destroyed = false;
  private reveals = 0;

  readonly periods = PERIODS;
  readonly jumps = JUMPS;
  readonly startLabel = COLLECTION_START_LABEL;
  readonly plural = plural;
  readonly clock = clockTime;

  readonly days = signal<InsightsDays>(DEFAULT_DAYS);
  readonly cohort = signal<CohortGroup>('weeks');
  /** Asks the modules tile to show a row hidden below its first six. */
  readonly revealFeature = signal<FeatureReveal | null>(null);

  readonly insights = new Source<InsightsReport>();
  readonly health = new Source<HealthReport>();
  readonly experiments = new Source<ExperimentsReport>();

  readonly report = computed(() => this.insights.data());
  readonly busy = computed(() => this.insights.loading() || this.health.loading() || this.experiments.loading());
  readonly updated = computed(() => clockTime(this.insights.at() ?? this.health.at()));

  /* ---------- Period ---------- */

  /** The period of the numbers on screen, which can lag the picked one while it loads or after an error. */
  readonly shownDays = computed(() => this.report()?.window?.days ?? this.days());
  readonly periodChip = computed(() => periodText(this.shownDays()));
  readonly pickedText = computed(() => periodText(this.days()).toLowerCase());
  readonly stalePeriod = computed(() => !!this.report() && this.shownDays() !== this.days());
  readonly range = computed(() => rangeLabel(this.report()?.window?.from, this.report()?.window?.to));
  readonly collected = computed(() => {
    const w = this.report()?.window;
    return w ? coverage({ ...w, retention_years: 0 }) : { covered: 0, total: 0, partial: false };
  });

  /* ---------- Answer ---------- */

  readonly highlights = computed(() => {
    const r = this.report();
    return r ? buildHighlights(r, periodText(r.window.days).toLowerCase()) : [];
  });
  private readonly activation = computed(() => this.report()?.stages.find((s) => s.stage === 'activation'));
  readonly dayOld = computed(() => this.activation()?.h24.eligible ?? 0);
  readonly weekOld = computed(() => this.activation()?.d7.eligible ?? 0);

  readonly problems = computed(() => {
    const r = this.report();
    return healthProblems(this.health.data(), r ? { feeds: r.coverage, to: r.window.to, days: r.window.days } : null);
  });

  /** The live health report alone (feeds are judged with the insights report). */
  readonly healthState = computed(() => {
    const h = this.health.data();
    if (!h) return this.health.failed() ? 'error' : 'loading';
    if (healthProblems(h, null).length) return 'problem';
    return h.producers.length || h.queues.length || h.commercial.length ? 'ok' : 'unknown';
  });

  /**
   * Can the numbers be trusted? "ok" only when live health loaded fresh with nothing wrong and the feeds of the
   * period on screen were checked. A failed, stale or empty report is "unknown", never green.
   */
  readonly trust = computed<'ok' | 'problem' | 'unknown'>(() => {
    if (this.problems().length) return 'problem';
    if (this.healthState() !== 'ok' || this.health.failed()) return 'unknown';
    const r = this.report();
    if (!r || this.insights.failed() || this.stalePeriod() || !r.coverage.length) return 'unknown';
    return 'ok';
  });
  readonly healthSummary = computed(() => {
    if (this.trust() === 'problem') return plural(this.problems().length, 'problem');
    if (this.trust() === 'ok') return 'No problems found';
    if (!this.health.data()) return 'Health unknown';
    if (this.health.failed()) return 'Not rechecked';
    if (this.healthState() !== 'ok') return 'Nothing reported yet';
    if (!this.report() || this.insights.failed() || this.stalePeriod()) return 'Feeds not checked';
    return 'Feeds not reported';
  });

  readonly answer = computed(() => {
    const r = this.report();
    if (!r) return null;
    const period = periodText(r.window.days).toLowerCase();
    const list = this.highlights();
    const top = list[0];
    if (top) {
      const attention = list.filter((h) => h.tone === 'warn').length;
      const rest = list.length > 1 ? `${plural(list.length, 'highlight')} in all, ${formatNumber(attention)} needing attention.` : '';
      // Green only when the data behind it is confirmed; problems have their own banner below.
      const good = top.tone === 'good' && this.trust() === 'ok';
      const unconfirmed = this.trust() === 'unknown' && !this.health.loading() ? 'Data health isn\'t confirmed, so these numbers may be incomplete.' : '';
      return {
        tone: top.tone === 'warn' ? 'warn' : good ? 'ok' : 'plain',
        icon: top.tone === 'warn' ? 'alert' : good ? 'ok' : 'bulb',
        title: top.title,
        lines: [`${top.sample}.`, rest, unconfirmed].filter(Boolean),
        action: { label: 'See evidence', target: top.target, cohort: top.cohort } satisfies Evidence & { label: string },
      };
    }
    if (!r.signups) {
      return {
        tone: 'muted',
        icon: 'info',
        title: this.collected().partial ? 'No signups recorded yet' : `No signups recorded in the ${period}`,
        lines: ['The funnel, return and module insights start with the first signups. Activity of existing creators and data health are below.'],
        action: { label: 'See activity', target: 'ins-activity' } satisfies Evidence & { label: string },
      };
    }
    return {
      tone: 'plain',
      icon: 'chart',
      title: `${plural(r.signups, 'signup')} in the ${period}, too few for highlights yet`,
      lines: [`A highlight needs ${MIN_SAMPLE} creators old enough to measure. ${formatNumber(this.dayOld())} have finished their first day, ${formatNumber(this.weekOld())} their first week.`],
      action: { label: 'See the funnel', target: 'ins-funnel' } satisfies Evidence & { label: string },
    };
  });

  /* ---------- Loading ---------- */

  ngOnInit(): void {
    this.loadHealth();
    this.loadExperiments();
    this.paramsSub = this.route.queryParamMap.subscribe((params) => {
      const days = parseDays(params.get('days'));
      const by = params.get('by');
      this.cohort.set(isGroup(by) ? by : 'weeks');
      const changed = days !== this.days();
      this.days.set(days);
      if (changed || (!this.report() && !this.insights.busy)) this.loadInsights();
    });
  }

  ngOnDestroy(): void {
    this.destroyed = true;
    this.paramsSub?.unsubscribe();
    this.insights.stop();
    this.health.stop();
    this.experiments.stop();
  }

  refresh(): void {
    this.loadInsights();
    this.loadHealth();
    this.loadExperiments();
  }
  loadInsights(): void {
    this.insights.load(() => this.api.insights(this.days()), insightsView);
  }
  loadHealth(): void {
    this.health.load(() => this.api.health(), (h) => ({ ...h, producers: h.producers ?? [], queues: h.queues ?? [], commercial: h.commercial ?? [] }));
  }
  loadExperiments(): void {
    this.experiments.load(() => this.api.experiments(), (x) => ({ ...x, experiments: x.experiments ?? [] }));
  }

  /* Try again: ignored while that report is already loading, so repeated presses send one request. */
  retryInsights(): void {
    if (!this.insights.busy) this.loadInsights();
  }
  retryHealth(): void {
    if (!this.health.busy) this.loadHealth();
  }
  retryExperiments(): void {
    if (!this.experiments.busy) this.loadExperiments();
  }

  /* ---------- URL state ---------- */

  /** The period lives in the URL (30 days stays out of it), so links and Back restore it. */
  setDays(days: InsightsDays): void {
    if (days !== this.days()) this.navigate({ days: days === DEFAULT_DAYS ? null : days });
  }
  setCohort(group: CohortGroup): void {
    if (group === this.cohort()) return;
    this.cohort.set(group);
    this.navigate({ by: group === 'weeks' ? null : group });
  }
  private navigate(queryParams: Record<string, string | number | null>): void {
    void this.router.navigate([], { relativeTo: this.route, queryParams, queryParamsHandling: 'merge' });
  }

  /* ---------- Navigation within the page ---------- */

  evidence(e: Evidence): void {
    if (e.cohort) this.setCohort(e.cohort);
    if (e.target.startsWith('ins-feature-')) this.revealFeature.set({ module: e.target.slice('ins-feature-'.length), n: ++this.reveals });
    this.jumpWhenReady(e.target, fallbackOf(e.target));
  }

  /**
   * Lets the new grouping or the expanded modules list render, then jumps. Waits for Angular's next render
   * and a few frames more for the row; a timer covers a render that never comes. Falls back to the tile.
   */
  private jumpWhenReady(id: string, zone?: string): void {
    let done = false;
    let frames = 0;
    const attempt = (): void => {
      if (done || this.destroyed) return;
      if (shown(document.getElementById(id)) || frames++ >= 10) {
        done = true;
        this.jump(id, zone);
        return;
      }
      requestAnimationFrame(attempt);
    };
    afterNextRender(attempt, { injector: this.injector });
    setTimeout(attempt, 80);
  }

  /** Scrolls to a part of the page and moves focus there, so keyboard and screen-reader users land with it. */
  jump(id: string, zone?: string): void {
    const found = [id, zone].map((key) => (key ? document.getElementById(key) : null));
    const target = found.find(shown) ?? found.find((el) => !!el);
    if (!target) return;
    const reduce = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
    target.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
    target.focus({ preventScroll: true });
  }

  /** From the modules tile: return grouped by first module. */
  firstModuleReturn(): void {
    this.evidence({ target: 'ins-retention', cohort: 'first_modules' });
  }

  firstProblem(): void {
    const first = this.problems()[0];
    this.jump(first?.target ?? 'ins-health', 'ins-health');
  }
}
