import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { CommercialReport, PlanRow } from '../../services/growth-api.service';
import { formatCreditValue, formatCredits, formatNumber, formatUSD, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatDays, formatRate, planChip, planLabel, ratePct } from './commercial-format';

type Credits = CommercialReport['credits'];

interface Flow {
  key: 'granted' | 'purchased' | 'consumed' | 'debited';
  label: string;
  hint: string;
  value: number;
  pct: number;
  gold: boolean;
  sub: boolean;
}

/** Credits in and out, credit packs (orders, buyers, repeat buyers, conversion) and credit use per plan. */
@Component({
  selector: 'app-commercial-credits',
  template: `
    @let c = credits();
    <section class="lf-tile lf-tile--flush cmc" aria-labelledby="cm-credits-h" data-cm-credits>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-credits-h" tabindex="-1"><app-icon name="credits" />Credits and packs</h2>
      </div>
      <p class="lf-note cmc-pad">Credit amounts with their nominal value at 100,000 credits per $1; that value is not money received. Only pack orders are billed money.</p>

      <h3 class="cmc-h3">Credit flow in this window</h3>
      <ul class="lf-bars" data-cm-flows>
        @for (flow of flows(); track flow.key) {
          <li class="lf-bars__row" [class.cmc-sub]="flow.sub" [attr.data-cm-flow]="flow.key">
            <span class="lf-bars__name">{{ flow.label }}<small>{{ flow.hint }}</small></span>
            <span class="lf-bars__value">{{ creditsText(flow.value) }}<small>{{ value(flow.value) }}</small></span>
            <span class="lf-bar" [class.lf-bar--gold]="flow.gold" aria-hidden="true"><span [style.width.%]="flow.pct"></span></span>
          </li>
        }
      </ul>

      <h3 class="cmc-h3">Credit packs</h3>
      <div class="cmc-packs" data-cm-packs>
        <p class="cmc-lead">
          @if (packUsd() === 0 && c.pack_orders > 0) {
            <b>Amount unknown</b> for {{ plural(c.pack_orders, 'paid order') }} by {{ plural(c.pack_buyers, 'buyer') }}
          } @else {
            <b>{{ usd(packUsd()) }}</b> gross billed from {{ plural(c.pack_orders, 'paid order') }} by {{ plural(c.pack_buyers, 'buyer') }}
          }
        </p>
        @if (unknownAmounts() > 0 && packUsd() > 0) {
          <p class="lf-note" data-cm-packs-unknown>
            {{ plural(unknownAmounts(), 'paid order') }} in this window {{ unknownAmounts() === 1 ? 'has' : 'have' }} no known amount; any that were packs are not in
            this total.
          </p>
        }
        <dl class="lf-dl">
          <div><dt>Repeat buyers</dt><dd data-cm-repeat>{{ num(c.repeat_buyers) }}</dd></div>
          <div><dt>Time between a buyer's purchases</dt><dd>{{ c.avg_days_between_purchases === null ? 'Not enough repeat orders' : days(c.avg_days_between_purchases) + ' on average' }}</dd></div>
        </dl>
      </div>
      <ul class="lf-bars">
        <li class="lf-bars__row" data-cm-rate="pack">
          <span class="lf-bars__name"
            >Credit users who bought a pack
            <small>
              @if (c.eligible_creators > 0) {
                {{ num(c.converted_creators) }} of {{ plural(c.eligible_creators, 'creator') }} who used credits bought a pack in this window
              } @else {
                Nobody used credits in this window
              }
            </small>
          </span>
          <span class="lf-bars__value">{{ rate(c.pack_conversion_rate) }}</span>
          <span class="lf-bar lf-bar--gold" aria-hidden="true"><span [style.width.%]="pct(c.pack_conversion_rate)"></span></span>
        </li>
      </ul>

      <h3 class="cmc-h3">Credit use by plan</h3>
      @if (plans().length) {
        <ul class="lf-bars" data-cm-plans>
          @for (row of plans(); track row.plan) {
            <li class="lf-bars__row" [attr.data-cm-plan]="row.plan">
              <span class="lf-bars__name">
                <span class="lf-chip" [class]="chip(row.plan)">{{ label(row.plan) }}</span>
                <small>{{ plural(row.creators, 'creator') }} · {{ creditsText(row.avg_credits) }} each on average</small>
              </span>
              <span class="lf-bars__value">{{ creditsText(row.consumed) }}<small>{{ value(row.consumed) }}</small></span>
              <span class="lf-bar" [class.lf-bar--gold]="row.plan === 'premium' || row.plan === 'pro'" aria-hidden="true"
                ><span [style.width.%]="row.share"></span
              ></span>
            </li>
          }
        </ul>
      } @else {
        <p class="lf-note cmc-pad cmc-empty">No credits were used in this window.</p>
      }
    </section>
  `,
  styleUrl: './commercial-credits.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialCreditsComponent {
  readonly credits = input.required<Credits>();
  /** Gross billed pack USD from the report's revenue block (known amounts only). */
  readonly packUsd = input.required<number>();
  /** Paid orders (subscriptions and packs) in the window with no known amount. */
  readonly unknownAmounts = input(0);

  readonly flows = computed<Flow[]>(() => {
    const c = this.credits();
    const max = Math.max(1, c.granted, c.purchased, c.consumed, c.debited);
    const pct = (value: number) => (value > 0 ? Math.max(1.5, (value / max) * 100) : 0);
    return [
      { key: 'granted', label: 'Added', hint: 'Plan credits, packs and other grants', value: c.granted, pct: pct(c.granted), gold: false, sub: false },
      { key: 'purchased', label: 'Bought in packs', hint: 'Part of Added', value: c.purchased, pct: pct(c.purchased), gold: true, sub: true },
      { key: 'consumed', label: 'Used by features', hint: 'Consumed by voices, AI, chat protection, clips and more', value: c.consumed, pct: pct(c.consumed), gold: false, sub: false },
      { key: 'debited', label: 'Removed (debits)', hint: 'Taken off balances outside feature use', value: c.debited, pct: pct(c.debited), gold: false, sub: false },
    ];
  });

  readonly plans = computed(() => {
    const rows: PlanRow[] = [...(this.credits().by_plan ?? [])].sort((a, b) => b.consumed - a.consumed);
    const total = rows.reduce((sum, row) => sum + Math.max(0, row.consumed), 0);
    return rows.map((row) => ({ ...row, share: total > 0 && row.consumed > 0 ? Math.max(1.5, (row.consumed / total) * 100) : 0 }));
  });

  readonly num = formatNumber;
  readonly usd = formatUSD;
  readonly plural = plural;
  readonly rate = formatRate;
  readonly pct = ratePct;
  readonly days = formatDays;
  readonly value = formatCreditValue;
  readonly label = planLabel;
  readonly chip = planChip;
  creditsText(value: number): string {
    return formatCredits(value, true);
  }
}
