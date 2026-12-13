import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import { clockTime, formatNumber, formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { type MoneyReport, type ReportSource, percent } from './ov-growth';

const shortDate = (iso: string): string =>
  new Date(iso).toLocaleDateString('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC' });

/**
 * "Money": revenue from paid orders in the window, then the three numbers a subscription business steers by
 * (observed monthly recurring revenue, streamers on a paid plan, sign-ups who paid), and a warning when paid
 * streamers stopped paying. Dollars are known USD from real paid orders only; unknown amounts are named, never zero.
 */
@Component({
  selector: 'app-ov-money',
  template: `
    <section class="ovp ovm" aria-labelledby="ovm-heading" [attr.aria-busy]="(!source().data() && !source().failed()) || null" data-ov-money>
      <div class="ovp-head">
        <h2 class="ovp-title" id="ovm-heading"><app-icon name="dollar" />Money</h2>
        <a class="ovp-link" routerLink="/commercial">Commercial report<app-icon name="chevron" /></a>
      </div>
      @if (source().data()) {
        @if (empty()) {
          <div class="ovp-state" data-ov-money-empty>
            <strong>No payments recorded yet</strong>
            <span>Payments, plans and credit use show up here as they happen. No earlier history was imported.</span>
          </div>
        } @else if (view(); as v) {
          <div class="ovm-lead">
            <p class="ovm-figure" data-ov-revenue><strong>{{ v.revenue }}</strong><span>gross billed, {{ v.period }}</span></p>
            <p class="ovm-split">{{ v.split }}</p>
          </div>
          <dl class="ovm-kpis">
            @for (kpi of v.kpis; track kpi.key) {
              <div class="ovm-kpi" [attr.data-kpi]="kpi.key">
                <dt>{{ kpi.label }}</dt>
                <dd>
                  <strong [class.is-unknown]="kpi.unknown">{{ kpi.value }}</strong><span>{{ kpi.note }}</span>
                </dd>
              </div>
            }
          </dl>
          @if (v.churn) {
            <p class="ovm-alert" data-ov-churn><app-icon name="alert" /><span>{{ v.churn }}</span></p>
          }
          @for (note of v.notes; track note) {
            <p class="ovp-note">{{ note }}</p>
          }
        }
        @if (source().failed()) {
          <p class="ovp-stale" role="status">
            <span id="ovm-stale">Couldn't refresh. Showing the numbers from {{ at() }}.</span>
            <button type="button" class="lf-btn lf-btn--sm lf-btn--ghost ovp-btn" (click)="source().load()" aria-describedby="ovm-stale">Try again</button>
          </p>
        }
      } @else if (source().failed()) {
        <div class="ovp-state" role="status" data-ov-money-error>
          <strong id="ovm-error">Couldn't load revenue and plans</strong>
          <span>The other numbers on this page still work.</span>
          <button type="button" class="lf-btn lf-btn--sm ovp-btn" (click)="source().load()" [attr.aria-busy]="source().loading()" aria-describedby="ovm-error">Try again</button>
        </div>
      } @else {
        <div class="ovp-skel">
          <app-skeleton width="8rem" height="2.2rem" />
          <app-skeleton width="80%" height="0.9rem" />
          <app-skeleton height="3.6rem" />
        </div>
      }
    </section>
  `,
  styleUrls: ['./ov-pulse.css', './ov-money.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent, SkeletonComponent],
})
export class OvMoneyComponent {
  readonly source = input.required<ReportSource<MoneyReport>>();

  readonly at = computed(() => clockTime(this.source().at()));

  /** Before the first recorded event there is nothing to add up: say so instead of showing $0. */
  readonly empty = computed(() => {
    const report = this.source().data();
    return !!report && report.firstEventAt === null && report.events === 0;
  });

  readonly view = computed(() => {
    const report = this.source().data();
    if (!report || this.empty()) return null;

    const days = report.days ?? 30;
    const split = report.unknownAmounts > 0 ? 'Some payments have no USD price.' : [
      `${formatUSD(report.subscriptionUSD)} subscriptions`,
      `${formatUSD(report.packUSD)} credit packs`,
      report.payingCreators ? `from ${plural(report.payingCreators, 'paying streamer')}` : 'no paying streamers yet',
    ].join(' · ');

    const planSplit = [
      report.premium ? `${formatNumber(report.premium)} Premium` : null,
      report.pro ? `${formatNumber(report.pro)} Pro` : null,
    ].filter(Boolean);
    const kpis = [
      {
        key: 'mrr',
        label: 'Monthly recurring',
        value: report.mrr === null ? 'Not known' : formatUSD(report.mrr),
        unknown: report.mrr === null,
        note: report.mrr === null ? (report.activePaid ? 'missing a subscription price' : 'no paid subscription observed') : 'as last seen',
      },
      {
        key: 'paid',
        label: 'On a paid plan',
        value: formatNumber(report.activePaid),
        unknown: false,
        note: planSplit.length ? planSplit.join(' · ') : 'none yet',
      },
      {
        key: 'conversion',
        label: 'Sign-ups who paid',
        value: report.conversionRate === null ? '—' : percent(report.conversionRate),
        unknown: report.conversionRate === null,
        note: report.signups ? `${formatNumber(report.convertedSignups)} of ${formatNumber(report.signups)}` : 'no sign-ups yet',
      },
    ];

    let churn: string | null = null;
    if (report.churned > 0) {
      churn = `${plural(report.churned, 'paid streamer')} stopped paying`;
      if (report.churnRate !== null && report.startingPaid > 0) churn += ` (${percent(report.churnRate)} of the ${formatNumber(report.startingPaid)} paying at the start)`;
      churn += '.';
    }

    const notes: string[] = [];
    if (report.unknownAmounts > 0) {
      notes.push(`${plural(report.unknownAmounts, 'payment')} without a known dollar amount ${report.unknownAmounts === 1 ? "isn't" : "aren't"} counted.`);
    }
    if (report.firstEventAt && report.from && Date.parse(report.firstEventAt) > Date.parse(report.from)) {
      notes.push(`Recording began ${shortDate(report.firstEventAt)}, so this covers less than ${days} days.`);
    }

    return {
      revenue: report.unknownAmounts ? (report.revenue ? formatUSD(report.revenue) + '+' : 'Unknown') : formatUSD(report.revenue),
      period: `last ${days} days`,
      split,
      kpis,
      churn,
      notes,
    };
  });
}
