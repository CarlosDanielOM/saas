import { ChangeDetectionStrategy, Component, computed, input, signal } from '@angular/core';

import type { CommercialReport } from '../../services/growth-api.service';
import { formatCreditValue, formatCredits, formatNumber, formatUSD } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { Bucket, bucketDaily } from './commercial-format';

type Metric = 'money' | 'cost' | 'credits' | 'payments';

const METRICS: Array<{ key: Metric; label: string; name: string; note: string }> = [
  {
    key: 'money',
    label: 'Gross billed',
    name: 'Gross billed',
    note: 'Gross billed USD from paid subscription and credit-pack orders with a known amount: taxes included, before refunds, not net cash.',
  },
  { key: 'cost', label: 'Cost', name: 'Recorded provider cost', note: 'Only charges a provider recorded. Uses without a recorded cost add nothing here.' },
  { key: 'credits', label: 'Credits used', name: 'Credits used', note: 'Credits consumed by features, with their nominal value at 100,000 credits per $1. Not money received.' },
  { key: 'payments', label: 'Payments', name: 'Payments', note: 'Paid subscription and credit-pack orders, with or without a known amount.' },
];

interface Bar extends Bucket {
  value: number;
  /** Gross billed only: paid orders were recorded but none had a known amount (known amounts are never $0). */
  unpriced: boolean;
  height: number;
  aria: string;
}

/**
 * Money, cost, credits or payments over the window: one bar per day (7 and 30 days), week (90) or month
 * (a year). One tab stop; arrow keys, Home and End move between bars, and the read-out says the picked
 * bar. Days before the first recorded event are hatched, never drawn as zero; a period whose paid orders
 * all lack an amount reads "Amount unknown", not $0. "Show as a list" gives the same numbers as rows.
 */
@Component({
  selector: 'app-commercial-trend',
  template: `
    <section class="lf-tile lf-tile--flush cmt" aria-labelledby="cm-trend-h" data-cm-trend>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-trend-h" tabindex="-1"><app-icon name="chart" />Over time</h2>
        <p class="cmt-total" data-cm-trend-total>
          <span>Window total</span> <b>{{ totalText() }}</b>
          @if (metric() === 'money' && unknownAmounts() > 0) {
            <small data-cm-trend-unknown>+{{ payments(unknownAmounts()) }} with no known amount</small>
          }
        </p>
      </div>
      <div class="cmt-body">
        <div class="lf-strip cmt-metrics" role="group" aria-label="What the chart shows">
          @for (item of metrics; track item.key) {
            <button type="button" class="lf-chip" [attr.aria-pressed]="metric() === item.key" (click)="metric.set(item.key)" [attr.data-cm-trend-metric]="item.key">
              {{ item.label }}
            </button>
          }
        </div>
        <p class="lf-note">{{ current().note }}</p>

        <figure class="cmt-fig">
          @let shown = picked();
          <figcaption class="cmt-read" aria-live="polite" data-cm-trend-read>
            @if (shown) {
              @if (shown.notCollected) {
                <b class="cmt-read__off">Before the first recorded event</b>
              } @else if (shown.unpriced) {
                <b class="cmt-read__off">Amount unknown</b>
                <span>{{ payments(shown.payments) }} with no known amount</span>
              } @else {
                <b>{{ format(shown.value) }}</b>
                @if (metric() === 'money' && shown.value > 0) {
                  <span><i class="cmt-sw cmt-sw--sub"></i>{{ usd(shown.subscription_usd) }} subscriptions</span>
                  <span><i class="cmt-sw cmt-sw--pack"></i>{{ usd(shown.pack_usd) }} packs</span>
                }
                @if (metric() === 'credits') {
                  <span>{{ creditValue(shown.credits) }}</span>
                }
                @if (shown.partlyCollected) {
                  <span class="cmt-read__part">part of this period is before the first recorded event</span>
                }
              }
              <span class="cmt-read__when">{{ shown.long }}</span>
            }
          </figcaption>

          @if (metric() === 'money') {
            <p class="cmt-legend" aria-hidden="true">
              <span><i class="cmt-sw cmt-sw--sub"></i>Subscriptions</span><span><i class="cmt-sw cmt-sw--pack"></i>Credit packs</span>
              @if (hasOff()) {
                <span><i class="cmt-sw cmt-sw--off"></i>No records yet</span>
              }
            </p>
          } @else if (hasOff()) {
            <p class="cmt-legend" aria-hidden="true"><span><i class="cmt-sw cmt-sw--off"></i>No records yet</span></p>
          }

          <div class="cmt-plot">
            <span class="cmt-max" aria-hidden="true">{{ max() > 0 ? format(max()) : '' }}</span>
            <div class="cmt-bars" role="toolbar" [attr.aria-label]="current().name + ' per ' + step() + ', use arrow keys to move'" (keydown)="onKey($event)">
              @for (bar of bars(); track bar.key; let index = $index) {
                <button
                  type="button"
                  class="cmt-bar"
                  [class.is-picked]="index === pickedIndex()"
                  [class.is-off]="bar.notCollected"
                  [attr.tabindex]="index === pickedIndex() ? 0 : -1"
                  [attr.aria-label]="bar.aria"
                  (click)="pick(index)"
                  (focus)="pick(index)"
                  data-cm-bar
                >
                  <span class="cmt-stack" [style.height.%]="bar.height">
                    @if (bar.notCollected) {
                      <span class="cmt-seg cmt-seg--off"></span>
                    } @else if (metric() === 'money') {
                      @if (bar.pack_usd > 0) {
                        <span class="cmt-seg cmt-seg--pack" [style.flex-grow]="bar.pack_usd"></span>
                      }
                      @if (bar.subscription_usd > 0) {
                        <span class="cmt-seg" [style.flex-grow]="bar.subscription_usd"></span>
                      }
                    } @else if (bar.value > 0) {
                      <span class="cmt-seg"></span>
                    }
                  </span>
                </button>
              }
            </div>
          </div>
          <div class="cmt-axis" aria-hidden="true">
            <span>{{ firstLabel() }}</span><span>{{ lastLabel() }}</span>
          </div>
        </figure>
      </div>

      <details class="lf-more cmt-list" data-cm-trend-list>
        <summary>Show as a list<app-icon name="down" /></summary>
        <ul class="lf-rows">
          @for (bar of newestFirst(); track bar.key) {
            <li class="lf-row">
              <span class="lf-row__main">
                <span class="lf-row__title">{{ bar.long }}</span>
                @if (bar.notCollected) {
                  <span class="lf-row__meta">Before the first recorded event</span>
                } @else if (bar.unpriced) {
                  <span class="lf-row__meta">{{ payments(bar.payments) }} with no known amount</span>
                } @else if (metric() === 'money') {
                  <span class="lf-row__meta">{{ usd(bar.subscription_usd) }} subscriptions · {{ usd(bar.pack_usd) }} packs · {{ payments(bar.payments) }}</span>
                } @else if (metric() === 'credits') {
                  <span class="lf-row__meta">{{ creditValue(bar.credits) }}</span>
                }
              </span>
              <span class="lf-row__value">{{ bar.notCollected ? '—' : bar.unpriced ? 'Unknown' : format(bar.value) }}</span>
            </li>
          }
        </ul>
      </details>
    </section>
  `,
  styleUrl: './commercial-trend.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialTrendComponent {
  readonly report = input.required<CommercialReport>();

  readonly metrics = METRICS;
  readonly metric = signal<Metric>('money');
  readonly current = computed(() => METRICS.find((item) => item.key === this.metric())!);
  private readonly pickedKey = signal<string | null>(null);

  readonly buckets = computed(() => bucketDaily(this.report()));
  readonly step = computed(() => (this.report().window.days > 120 ? 'month' : this.report().window.days > 31 ? 'week' : 'day'));
  readonly hasOff = computed(() => this.buckets().some((bucket) => bucket.notCollected || bucket.partlyCollected));

  readonly bars = computed<Bar[]>(() => {
    const metric = this.metric();
    const values = this.buckets().map((bucket) => (bucket.notCollected ? 0 : this.valueOf(bucket, metric)));
    const max = Math.max(0, ...values);
    return this.buckets().map((bucket, index) => {
      const value = values[index];
      const height = bucket.notCollected ? 100 : max > 0 && value > 0 ? Math.max(4, (value / max) * 100) : 0;
      const unpriced = metric === 'money' && !bucket.notCollected && value === 0 && bucket.payments > 0;
      let aria = `${bucket.long}: ${
        bucket.notCollected ? 'before the first recorded event' : unpriced ? `amount unknown for ${this.payments(bucket.payments)}` : this.format(value)
      }`;
      if (!bucket.notCollected && metric === 'money' && value > 0) aria += `, ${formatUSD(bucket.subscription_usd)} subscriptions, ${formatUSD(bucket.pack_usd)} packs`;
      if (bucket.partlyCollected) aria += ', partly before the first recorded event';
      return { ...bucket, value, height, aria, unpriced };
    });
  });
  readonly max = computed(() => Math.max(0, ...this.bars().map((bar) => bar.value)));
  readonly total = computed(() => this.bars().reduce((sum, bar) => sum + bar.value, 0));
  /** Paid orders in the window with no known amount (report level; days don't carry it). */
  readonly unknownAmounts = computed(() => this.report().revenue.unknown_amounts ?? 0);
  /** Gross billed with nothing priced but orders of unknown amount is "Unknown", never $0. */
  readonly totalText = computed(() =>
    this.metric() === 'money' && this.total() === 0 && this.unknownAmounts() > 0 ? 'Unknown' : this.format(this.total()),
  );
  readonly newestFirst = computed(() => [...this.bars()].reverse());
  readonly firstLabel = computed(() => this.buckets().at(0)?.label ?? '');
  readonly lastLabel = computed(() => this.buckets().at(-1)?.label ?? '');

  readonly pickedIndex = computed(() => {
    const bars = this.bars();
    const index = bars.findIndex((bar) => bar.key === this.pickedKey());
    return index >= 0 ? index : bars.length - 1;
  });
  readonly picked = computed<Bar | null>(() => this.bars()[this.pickedIndex()] ?? null);

  readonly usd = formatUSD;
  readonly creditValue = formatCreditValue;

  format(value: number): string {
    switch (this.metric()) {
      case 'money':
      case 'cost':
        return formatUSD(value);
      case 'credits':
        return formatCredits(value, true);
      default:
        return formatNumber(value);
    }
  }

  payments(count: number): string {
    return `${formatNumber(count)} ${count === 1 ? 'payment' : 'payments'}`;
  }

  pick(index: number): void {
    const bar = this.bars()[index];
    if (bar) this.pickedKey.set(bar.key);
  }

  onKey(event: KeyboardEvent): void {
    const count = this.bars().length;
    if (!count) return;
    const moves: Record<string, number> = {
      ArrowLeft: this.pickedIndex() - 1,
      ArrowRight: this.pickedIndex() + 1,
      Home: 0,
      End: count - 1,
    };
    const next = moves[event.key];
    if (next === undefined) return;
    event.preventDefault();
    const index = Math.max(0, Math.min(count - 1, next));
    this.pick(index);
    const buttons = (event.currentTarget as HTMLElement).querySelectorAll<HTMLButtonElement>('button');
    buttons[index]?.focus();
  }

  private valueOf(bucket: Bucket, metric: Metric): number {
    switch (metric) {
      case 'money':
        return bucket.subscription_usd + bucket.pack_usd;
      case 'cost':
        return bucket.cost_usd;
      case 'credits':
        return bucket.credits;
      default:
        return bucket.payments;
    }
  }
}
