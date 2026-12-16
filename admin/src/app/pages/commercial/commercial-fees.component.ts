import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { CommercialReport } from '../../services/growth-api.service';
import { formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { POLAR_TERMS, coverage, overallContributionGaps, polarFeeEstimate } from './commercial-format';

/** One flat shape (not a union) so the template reads it without narrowing. */
interface View {
  state: 'shown' | 'withheld' | 'no-events' | 'no-report';
  fee: string;
  after: string;
  earnings?: { cost: string; remaining: string; loss: boolean };
  gap?: string;
  negative: boolean;
  basis: string;
  reason: string;
}
const EMPTY: Omit<View, 'state'> = { fee: '', after: '', negative: false, basis: '', reason: '' };

const pct = (bps: number) => `${(bps / 100).toFixed(2)}%`;
const cents = (value: number) => `$${(value / 100).toFixed(2)}`;

/**
 * Polar fees: the Early Member terms (always shown, with or without a report) and, for the window on screen, an
 * estimated Polar fee and gross after fees. The estimate starts from gross billed (taxes included, before refunds),
 * so it is not a payout; it is withheld whenever a paid order has no known amount.
 */
@Component({
  selector: 'app-commercial-fees',
  template: `
    @let v = view();
    <section class="lf-tile lf-tile--flush cmf" aria-labelledby="cm-fees-h" data-cm-fees>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-fees-h" tabindex="-1"><app-icon name="tag" />Polar fees and AI costs</h2>
        <span class="lf-chip lf-chip--accent" data-cm-fees-plan>{{ terms.plan }} · {{ terms.price }}</span>
      </div>

      <div class="cmf-pad" data-cm-fees-estimate [attr.data-state]="v.state">
        @switch (v.state) {
          @case ('shown') {
            <dl class="lf-dl cmf-est">
              <div data-cm-fees-row="fee">
                <dt>Estimated Polar fee</dt>
                <dd data-cm-fees-fee>{{ v.fee }}</dd>
              </div>
              <div data-cm-fees-row="after">
                <dt>Gross after fees <small>(estimate)</small></dt>
                <dd data-cm-fees-after [class.cmf-neg]="v.negative">{{ v.after }}</dd>
              </div>
              @if (v.earnings; as e) {
                <div><dt>AI provider costs</dt><dd data-cm-ai-cost>{{ e.cost }}</dd></div>
                <div>
                  <dt>After fees and AI costs <small>(estimate)</small></dt>
                  <dd data-cm-earnings [class.cmf-neg]="e.loss">{{ e.remaining }}</dd>
                </div>
              }
            </dl>
            @if (v.gap) {
              <p class="lf-note" data-cm-earnings-gap>After-cost estimate unavailable. {{ v.gap }}.</p>
            }
            <p class="lf-note" data-cm-fees-basis>{{ v.basis }}</p>
          }
          @case ('withheld') {
            <p class="cmf-withheld" role="note" data-cm-fees-withheld>
              <app-icon name="info" />
              <span><b>Fee not estimated.</b> {{ v.reason }}</span>
            </p>
          }
          @case ('no-events') {
            <p class="lf-note" data-cm-fees-empty>No commercial events are on record yet, so there is no fee to estimate. The terms below still apply.</p>
          }
          @default {
            <p class="lf-note" data-cm-fees-empty>The fee estimate appears once the report loads. The terms below don't depend on it.</p>
          }
        }
      </div>

      <h3 class="cmf-h3">{{ terms.plan }} terms</h3>
      <dl class="lf-dl cmf-pad cmf-terms" data-cm-fees-terms>
        <div data-cm-fees-term="price"><dt>Plan price</dt><dd>{{ terms.price }}</dd></div>
        <div data-cm-fees-term="transaction"><dt>Every transaction</dt><dd>{{ transaction }}</dd></div>
        <div data-cm-fees-term="subscription"><dt>Subscription payments</dt><dd>+{{ subscription }}</dd></div>
        <div data-cm-fees-term="includes">
          <dt>Includes</dt>
          <dd>{{ terms.includes.join(' · ') }}</dd>
        </div>
      </dl>
    </section>
  `,
  styleUrl: './commercial-fees.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialFeesComponent {
  /** The report for the window on screen; null when none is loaded (the terms still show). */
  readonly report = input<CommercialReport | null>(null);

  readonly terms = POLAR_TERMS;
  readonly transaction = `${pct(POLAR_TERMS.transactionBps)} + ${cents(POLAR_TERMS.transactionCents)}`;
  readonly subscription = pct(POLAR_TERMS.subscriptionBps);

  readonly view = computed<View>(() => {
    const report = this.report();
    if (!report) return { ...EMPTY, state: 'no-report' };
    if (!coverage(report).started) return { ...EMPTY, state: 'no-events' };
    const estimate = polarFeeEstimate(report);
    if (estimate.state === 'withheld') return { ...EMPTY, state: 'withheld', reason: estimate.reason };
    const { revenue, costs } = report;
    // The report already deducts AI costs and withholds contribution when coverage is incomplete.
    const remaining = costs.contribution_usd == null ? null : Math.round((costs.contribution_usd - estimate.feeUsd) * 1e9) / 1e9;
    const span = `in the last ${report.window.days} days`;
    const subscriptions = revenue.subscription_usd > 0 ? `, including ${formatUSD(revenue.subscription_usd)} in subscriptions` : '';
    const basis =
      estimate.orders === 0
        ? `No paid orders recorded ${span}.`
        : `Based on ${plural(estimate.orders, 'paid order')} recorded ${span}. Gross billed was ${formatUSD(revenue.total_usd)}${subscriptions}. ` +
          'Gross includes taxes and is before refunds. The actual payout may differ.';
    return {
      ...EMPTY,
      state: 'shown',
      fee: formatUSD(estimate.feeUsd),
      after: formatUSD(estimate.afterUsd),
      earnings: remaining === null ? undefined : { cost: formatUSD(costs.known_usd), remaining: formatUSD(remaining), loss: remaining < 0 },
      gap: overallContributionGaps(report).join(', '),
      negative: estimate.afterUsd < 0,
      basis,
    };
  });
}
