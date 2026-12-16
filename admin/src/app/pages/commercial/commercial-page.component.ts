import { ChangeDetectionStrategy, Component, OnDestroy, OnInit, computed, inject, signal } from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import { ActivatedRoute, Router } from '@angular/router';
import { Subscription } from 'rxjs';

import { apiErrorMessage } from '../../services/api-util';
import { GrowthApiService, type CommercialReport } from '../../services/growth-api.service';
import { clockTime, formatNumber, formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { ReportTabsComponent } from '../../shared/report-tabs/report-tabs.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { CommercialCreditsComponent } from './commercial-credits.component';
import { CommercialFeaturesComponent } from './commercial-features.component';
import { CommercialFeesComponent } from './commercial-fees.component';
import {
  DEFAULT_DAYS,
  WINDOWS,
  WindowDays,
  contributionText,
  coverage,
  formatRate,
  grossText,
  isLoss,
  isWindowDays,
  marginText,
  overallContributionGaps,
  utcDay,
  windowText,
} from './commercial-format';
import { CommercialSegmentsComponent } from './commercial-segments.component';
import { CommercialSubscriptionsComponent } from './commercial-subscriptions.component';
import { CommercialTrendComponent } from './commercial-trend.component';

interface Answer {
  tone: 'ok' | 'warn' | 'muted';
  icon: string;
  title: string;
  lines: string[];
  action: { label: string; target: string } | null;
}

interface Stat {
  key: string;
  icon: string;
  label: string;
  value: string;
  tone?: 'gold' | 'danger' | 'muted';
  notes: Array<{ text: string; tone?: 'warn' | 'danger' }>;
}

const FALLBACK_ERROR = "The report service didn't answer. Your window choice is kept; try again in a moment.";

/** The report's sections, for the phone "On this page" strip. Targets are the section headings. */
/** Short labels, each a word from its heading, so the strip stays near one row on a phone. */
const JUMPS = [
  { target: 'cm-trend-h', label: 'Over time' },
  { target: 'cm-subs-h', label: 'Plans' },
  { target: 'cm-features-h', label: 'Costs' },
  { target: 'cm-fees-h', label: 'Fees' },
  { target: 'cm-credits-h', label: 'Credits' },
  { target: 'cm-segments-h', label: 'Groups' },
  { target: 'cm-about-h', label: 'About' },
];

/**
 * Commercial (`/commercial?days=7|30|90|365`): is DomDimaBot earning, from whom, and what do features cost?
 * Answers first in plain words, then money, plans, credits, feature contribution and creator groups.
 * Everything comes from the commercial events on record: dollars are gross billed (taxes included, before
 * refunds), unknown amounts and costs stay unknown (never $0, never a ceiling), and the window lives in the URL.
 * The one estimate is the Polar fee tile, labelled as such and withheld when an amount is unknown.
 */
@Component({
  selector: 'app-commercial-page',
  templateUrl: './commercial-page.component.html',
  styleUrl: './commercial-page.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    NgTemplateOutlet,
    IconComponent,
    SkeletonComponent,
    ReportTabsComponent,
    CommercialTrendComponent,
    CommercialSubscriptionsComponent,
    CommercialCreditsComponent,
    CommercialFeaturesComponent,
    CommercialFeesComponent,
    CommercialSegmentsComponent,
  ],
})
export class CommercialPageComponent implements OnInit, OnDestroy {
  private readonly api = inject(GrowthApiService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private routeSub?: Subscription;
  private request?: Subscription;

  readonly windows = WINDOWS;
  readonly jumps = JUMPS;

  /** The window in the URL. */
  readonly days = signal<WindowDays>(DEFAULT_DAYS);
  readonly report = signal<CommercialReport | null>(null);
  /** The window the stored report was asked for. */
  private readonly reportDays = signal<WindowDays | null>(null);
  private requestedDays: WindowDays | null = null;
  readonly loading = signal(false);
  readonly failed = signal(false);
  readonly errorText = signal('');
  readonly loadedAt = signal<number | null>(null);

  /** The report for the window on screen; null while another window loads (never show stale numbers under a new label). */
  readonly current = computed(() => (this.reportDays() === this.days() ? this.report() : null));
  readonly cov = computed(() => {
    const report = this.current();
    return report ? coverage(report) : null;
  });
  readonly rangeText = computed(() => {
    const report = this.current();
    return report ? `${windowText(report.window)} (UTC)` : `Last ${this.days()} days`;
  });
  readonly firstEventAt = computed(() => this.current()?.first_event_at ?? null);
  readonly unknownAmounts = computed(() => this.current()?.revenue.unknown_amounts ?? 0);
  readonly updatedAt = computed(() => {
    const at = this.loadedAt();
    return at ? clockTime(at) : null;
  });

  readonly answer = computed<Answer | null>(() => {
    const report = this.current();
    if (!report) return null;
    if (!coverage(report).started) {
      return {
        tone: 'muted',
        icon: 'info',
        title: 'No commercial events recorded yet',
        lines: [
          'Payments, plans and credit use appear here as commercial events are recorded. An empty report does not by itself mean collection is off, and nothing is estimated in the meantime.',
        ],
        action: null,
      };
    }
    const { revenue, subscriptions: subs, costs } = report;
    const span = `the last ${report.window.days} days`;
    const unknown = revenue.unknown_amounts;
    // The key numbers right below already show the subscription/pack split, payers and observed MRR with their caveats,
    // so the answer keeps only what they can't say: unknown amounts, unpriced plans, churn and losses.
    const lines: string[] = [];
    if (unknown > 0) {
      lines.push(
        revenue.total_usd > 0
          ? `${plural(unknown, 'payment')} had no known USD amount and ${unknown === 1 ? 'is' : 'are'} not in this total, so the real gross is higher.`
          : `${plural(unknown, 'payment')} ${unknown === 1 ? 'was' : 'were'} recorded without a known USD amount, so gross billed is unknown, not $0.`,
      );
    }
    if (subs.mrr_usd === null && subs.active_paid > 0) {
      lines.push(`${plural(subs.active_paid, 'paid subscription')} ${subs.active_paid === 1 ? 'is' : 'are'} active, but MRR can't be priced from the records on hand.`);
    }
    if (subs.churned > 0) {
      const share = subs.churn_rate !== null ? ` (${formatRate(subs.churn_rate)} of those paying at the start)` : '';
      lines.push(`${plural(subs.churned, 'paying subscriber')} left${share}.`);
    }
    const losing = isLoss(costs.contribution_usd);
    if (losing) {
      lines.push(`Recorded provider costs (${formatUSD(costs.known_usd)}) are higher than gross billed receipts: ${formatUSD(costs.contribution_usd)} after costs.`);
    }
    return {
      tone: losing || (revenue.total_usd === 0 && unknown > 0) ? 'warn' : revenue.total_usd > 0 ? 'ok' : 'muted',
      icon: losing ? 'alert' : revenue.total_usd === 0 && unknown > 0 ? 'info' : 'dollar',
      title:
        revenue.total_usd > 0
          ? `${formatUSD(revenue.total_usd)}${unknown > 0 ? ' or more' : ''} gross billed over ${span}`
          : unknown > 0
            ? `${plural(unknown, 'payment')} in ${span}, amount${unknown === 1 ? '' : 's'} unknown`
            : `No paid orders recorded in ${span}`,
      lines,
      action: losing ? { label: 'See feature costs', target: 'cm-features-h' } : null,
    };
  });

  /** The first recorded event falls inside the window: say how many days can have records. */
  readonly partialNotice = computed(() => {
    const report = this.current();
    const cov = this.cov();
    if (!report || !cov?.partial) return null;
    return `The first commercial event on record is from ${utcDay(report.first_event_at, true)}, so only ${plural(cov.coveredDays, 'day')} of these ${report.window.days} can have data. Earlier days have no records; they are not zero.`;
  });

  readonly stats = computed<Stat[]>(() => {
    const report = this.current();
    if (!report) return [];
    const { revenue, subscriptions: subs, costs } = report;
    const unknown = revenue.unknown_amounts;
    const gaps = overallContributionGaps(report);
    const contributionNotes: Stat['notes'] = gaps.length
      ? gaps.map((text) => ({ text, tone: 'warn' as const }))
      : [
          { text: costs.margin === null ? 'No gross billed · not cash profit' : `${marginText(costs.margin)} of gross · not cash profit` },
          ...(isLoss(costs.contribution_usd) ? [{ text: 'Costs exceed gross billed', tone: 'danger' as const }] : []),
        ];
    const revenueNotes: Stat['notes'] =
      revenue.total_usd === 0 && unknown > 0
        ? [{ text: `${plural(unknown, 'payment')} with no known amount`, tone: 'warn' }]
        : [
            { text: `${formatUSD(revenue.subscription_usd)} subscriptions · ${formatUSD(revenue.pack_usd)} packs` },
            ...(unknown > 0 ? [{ text: `+${plural(unknown, 'payment')} with no known amount`, tone: 'warn' as const }] : []),
          ];
    revenueNotes.push({ text: 'taxes included · before refunds · not net cash' });
    return [
      {
        key: 'revenue',
        icon: 'dollar',
        label: 'Gross billed',
        value: grossText(revenue.total_usd, unknown),
        tone: revenue.total_usd === 0 && unknown > 0 ? 'muted' : undefined,
        notes: revenueNotes,
      },
      {
        key: 'mrr',
        icon: 'calendar',
        label: 'MRR (observed)',
        value: subs.mrr_usd === null ? '—' : formatUSD(subs.mrr_usd),
        tone: 'gold',
        notes:
          subs.mrr_usd === null && subs.active_paid > 0
            ? [{ text: `${formatNumber(subs.active_paid)} active paid · price unknown`, tone: 'warn' }]
            : [{ text: `${formatNumber(subs.active_paid)} active paid` }],
      },
      {
        key: 'payers',
        icon: 'users',
        label: 'Paying creators',
        value: formatNumber(revenue.paying_creators),
        notes: [{ text: 'paid in this window' }],
      },
      {
        key: 'ltv',
        icon: 'history',
        label: 'Lifetime value (observed)',
        value: revenue.observed_ltv_usd === null ? '—' : formatUSD(revenue.observed_ltv_usd),
        notes:
          revenue.observed_ltv_usd === null && revenue.lifetime_payers > 0
            ? [{ text: `${plural(revenue.lifetime_payers, 'payer')} on record · some amounts unknown`, tone: 'warn' }]
            : [{ text: `gross per payer · ${plural(revenue.lifetime_payers, 'payer')} on record` }],
      },
      {
        key: 'contribution',
        icon: 'bolt',
        label: 'Gross after provider cost',
        value: contributionText(costs.contribution_usd),
        tone: isLoss(costs.contribution_usd) ? 'danger' : costs.contribution_usd === null ? 'muted' : undefined,
        notes: contributionNotes,
      },
    ];
  });

  readonly utcDay = utcDay;
  readonly plural = plural;

  ngOnInit(): void {
    this.routeSub = this.route.queryParamMap.subscribe((params) => {
      const raw = Number(params.get('days'));
      const days: WindowDays = isWindowDays(raw) ? raw : DEFAULT_DAYS;
      this.days.set(days);
      // Other query changes don't refetch what is already on its way or already here.
      if (this.requestedDays === days) return;
      if (this.reportDays() === days) {
        // Back to the window on screen: drop a request for the window just left so it can't replace it.
        if (this.requestedDays !== null) {
          this.request?.unsubscribe();
          this.requestedDays = null;
          this.loading.set(false);
        }
        this.failed.set(false);
        return;
      }
      this.load();
    });
  }

  ngOnDestroy(): void {
    this.routeSub?.unsubscribe();
    this.request?.unsubscribe();
  }

  setDays(days: WindowDays): void {
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams: { days: days === DEFAULT_DAYS ? null : days },
      queryParamsHandling: 'merge',
    });
  }

  /** Load (or reload) the window in the URL. Never stacks: a new call replaces the one on its way. */
  load(): void {
    this.request?.unsubscribe();
    const days = this.days();
    this.requestedDays = days;
    this.loading.set(true);
    this.failed.set(false);
    this.request = this.api.commercial(days).subscribe({
      next: (response) => {
        const data = response?.data;
        if (response?.error || !data || !data.window) {
          this.fail(response?.message);
          return;
        }
        this.report.set(data);
        this.reportDays.set(days);
        this.loadedAt.set(Date.now());
        this.requestedDays = null;
        this.loading.set(false);
      },
      error: (error: unknown) => this.fail(apiErrorMessage(error, FALLBACK_ERROR)),
    });
  }

  /** Scroll to a section and move focus to its heading so keyboard and screen-reader users land there too. */
  jump(target: string): void {
    const heading = document.getElementById(target);
    if (!heading) return;
    const reduce = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
    heading.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
    heading.focus({ preventScroll: true });
  }

  private fail(message?: string): void {
    this.errorText.set(message && message.length < 200 ? message : FALLBACK_ERROR);
    this.failed.set(true);
    this.requestedDays = null;
    this.loading.set(false);
  }
}
