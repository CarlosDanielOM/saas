import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { CommercialReport } from '../../services/growth-api.service';
import { formatNumber, formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatDays, formatRate, ratePct } from './commercial-format';

type Subscriptions = CommercialReport['subscriptions'];

/**
 * Plans and subscriptions: who is paying now (observed plan mix and MRR), how many signups and trials
 * became paid, how many paying subscribers left, and the subscription payments in the window.
 */
@Component({
  selector: 'app-commercial-subscriptions',
  template: `
    @let s = subs();
    <section class="lf-tile lf-tile--flush cms" aria-labelledby="cm-subs-h" data-cm-subs>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-subs-h" tabindex="-1"><app-icon name="dollar" />Plans and subscriptions</h2>
      </div>

      <div class="cms-now" data-cm-plan-mix>
        <div class="cms-now__top">
          <p class="cms-big"><b>{{ num(s.active_paid) }}</b> active paid</p>
          <p class="cms-mrr" data-cm-mrr>
            <span>MRR</span> <b>{{ s.mrr_usd === null ? 'Not priced' : usd(s.mrr_usd) }}</b>
          </p>
        </div>
        @if (s.active_paid > 0) {
          <div class="cms-split" role="img" [attr.aria-label]="mixLabel()">
            @if (s.pro > 0) {
              <span class="cms-split__pro" [style.flex-grow]="s.pro"></span>
            }
            @if (s.premium > 0) {
              <span class="cms-split__premium" [style.flex-grow]="s.premium"></span>
            }
            @if (otherPlans() > 0) {
              <span class="cms-split__other" [style.flex-grow]="otherPlans()"></span>
            }
          </div>
          <p class="cms-keys" aria-hidden="true">
            <span><i class="cms-sw cms-sw--pro"></i>Pro {{ num(s.pro) }}</span>
            <span><i class="cms-sw cms-sw--premium"></i>Premium {{ num(s.premium) }}</span>
            @if (otherPlans() > 0) {
              <span><i class="cms-sw"></i>Plan not known {{ num(otherPlans()) }}</span>
            }
          </p>
        } @else {
          <p class="lf-note">No active paid subscription has been observed.</p>
        }
        <p class="lf-note" data-cm-mrr-note>{{ mrrNote() }}</p>
      </div>

      <h3 class="cms-h3">Becoming paid and leaving</h3>
      <ul class="lf-bars">
        <li class="lf-bars__row" data-cm-rate="conversion">
          <span class="lf-bars__name"
            >Signups who paid
            <small>
              @if (s.signups > 0) {
                {{ num(s.converted_signups) }} of {{ plural(s.signups, 'new signup') }} paid within the window{{ s.avg_days_to_pay !== null ? ', after ' + days(s.avg_days_to_pay) + ' on average' : '' }}
              } @else {
                No new signups in this window
              }
            </small>
          </span>
          <span class="lf-bars__value">{{ rate(s.conversion_rate) }}</span>
          <span class="lf-bar" aria-hidden="true"><span [style.width.%]="pct(s.conversion_rate)"></span></span>
        </li>
        <li class="lf-bars__row" data-cm-rate="churn">
          <span class="lf-bars__name"
            >Paid subscribers who left
            <small>
              @if (s.starting_paid > 0) {
                {{ num(s.churned) }} of {{ num(s.starting_paid) }} paying at the start of the window
              } @else {
                Nobody was paying at the start of the window
              }
            </small>
          </span>
          <span class="lf-bars__value" [class.cms-bad]="s.churned > 0">{{ rate(s.churn_rate) }}</span>
          <span class="lf-bar lf-bar--live" aria-hidden="true"><span [style.width.%]="pct(s.churn_rate)"></span></span>
        </li>
        <li class="lf-bars__row" data-cm-rate="trials">
          <span class="lf-bars__name"
            >Trials
            <small>
              @if (s.trial_starts > 0) {
                {{ plural(s.trial_starts, 'trial') }} started in this window; {{ num(s.trial_conversions) }} of them {{ s.trial_conversions === 1 ? 'has' : 'have' }} a recorded payment since
              } @else {
                No trial started in this window
              }
            </small>
          </span>
          <span class="lf-bars__value">{{ num(s.trial_conversions) }} paid</span>
        </li>
      </ul>

      <h3 class="cms-h3">Subscription payments in this window</h3>
      <dl class="cms-grid" data-cm-payments>
        <div class="cms-grid__lead"><dt>Payments</dt><dd>{{ num(s.payments) }}</dd></div>
        <div><dt>First payments</dt><dd>{{ num(s.first_payments) }}</dd></div>
        <div><dt>Renewals</dt><dd>{{ num(s.renewals) }}</dd></div>
        <div><dt>Upgrades</dt><dd>{{ num(s.upgrades) }}</dd></div>
        <div><dt>Downgrades</dt><dd>{{ num(s.downgrades) }}</dd></div>
        <div><dt>Cancellations</dt><dd [class.cms-bad]="s.cancellations > 0">{{ num(s.cancellations) }}</dd></div>
      </dl>
    </section>
  `,
  styleUrl: './commercial-subscriptions.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialSubscriptionsComponent {
  readonly subs = input.required<Subscriptions>();

  /** Active paid subscriptions whose plan was neither Premium nor Pro in what was collected. */
  readonly otherPlans = computed(() => Math.max(0, this.subs().active_paid - this.subs().premium - this.subs().pro));
  readonly mixLabel = computed(() => {
    const s = this.subs();
    const parts = [`${formatNumber(s.pro)} Pro`, `${formatNumber(s.premium)} Premium`];
    if (this.otherPlans() > 0) parts.push(`${formatNumber(this.otherPlans())} with plan not known`);
    return `${plural(s.active_paid, 'active paid subscription')}: ${parts.join(', ')}`;
  });
  readonly mrrNote = computed(() => {
    const s = this.subs();
    if (s.mrr_usd !== null)
      return 'MRR adds up the last known monthly price of each active paid subscription (yearly plans count as 1/12). It is what the records on hand show, not the billing system’s own total.';
    if (s.active_paid > 0) return 'MRR is not shown: an active subscription has no known USD price, and a partial total would understate it.';
    return 'MRR appears once a priced paid subscription is recorded.';
  });

  readonly num = formatNumber;
  readonly usd = formatUSD;
  readonly plural = plural;
  readonly rate = formatRate;
  readonly pct = ratePct;
  readonly days = formatDays;
}
