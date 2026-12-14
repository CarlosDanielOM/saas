import { ChangeDetectionStrategy, Component, computed, input, signal } from '@angular/core';

import type { EngagementReport } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { type DayBucket, dayBuckets, formatSeconds } from './engagement-model';

type Metric = 'streams' | 'uses' | 'time';

const METRICS: Array<{ key: Metric; label: string; name: string; note: string }> = [
  {
    key: 'streams',
    label: 'Streams',
    name: 'Streams',
    note: 'Streams first seen that day. The solid part used Dima; the light part had no recorded use (bot on, off or unknown).',
  },
  { key: 'uses', label: 'Uses', name: 'Module uses in streams', note: 'Module uses linked to a stream, on the day that stream was first seen.' },
  {
    key: 'time',
    label: 'Stream time',
    name: 'Ended stream time',
    note: 'Time of ended streams that fell on that UTC day; a stream past midnight is split across both days. Open streams add no time yet. Not bot uptime.',
  },
];

interface Bar extends DayBucket {
  value: number;
  height: number;
  /** Share of the bar that used Dima (streams only), 0..100. */
  usedHeight: number;
  aria: string;
}

/**
 * Streams, uses or stream time over the period: one bar per UTC day (7 or 30 days) or per 7 days (90 days or a year).
 * One tab stop; arrow keys, Home and End move between bars and the read-out says the picked one. Days before
 * collection started are hatched, never drawn as zero. "Show as a list" gives the same numbers as rows.
 */
@Component({
  selector: 'app-eng-daily',
  templateUrl: './eng-daily.component.html',
  styleUrls: ['./engagement-shared.css', './eng-daily.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class EngDailyComponent {
  readonly report = input.required<EngagementReport>();
  readonly periodChip = input.required<string>();

  readonly metrics = METRICS;
  readonly metric = signal<Metric>('streams');
  readonly current = computed(() => METRICS.find((item) => item.key === this.metric())!);
  private readonly pickedKey = signal<string | null>(null);

  readonly buckets = computed(() => dayBuckets(this.report()));
  readonly weekly = computed(() => this.report().window.days > 30);
  readonly step = computed(() => (this.weekly() ? '7 days' : 'day'));
  readonly hasBefore = computed(() => this.buckets().some((bucket) => bucket.before));
  readonly anyData = computed(() => this.buckets().some((bucket) => bucket.streams || bucket.uses || bucket.seconds));

  readonly bars = computed<Bar[]>(() => {
    const metric = this.metric();
    const values = this.buckets().map((bucket) => this.valueOf(bucket, metric));
    const max = Math.max(0, ...values);
    return this.buckets().map((bucket, index) => {
      const value = values[index];
      const height = bucket.before ? 100 : max > 0 && value > 0 ? Math.max(4, (value / max) * 100) : 0;
      const usedHeight = metric === 'streams' && value > 0 ? Math.min(100, (bucket.used / value) * 100) : 0;
      let aria = `${bucket.label}: `;
      if (bucket.before) aria += 'before collection started';
      else if (metric === 'streams') aria += `${plural(bucket.streams, 'stream')}, ${formatNumber(bucket.used)} used Dima`;
      else aria += this.format(value);
      return { ...bucket, value, height, usedHeight, aria };
    });
  });
  readonly max = computed(() => Math.max(0, ...this.bars().map((bar) => bar.value)));
  readonly total = computed(() => this.bars().reduce((sum, bar) => sum + bar.value, 0));
  readonly usedTotal = computed(() => this.bars().reduce((sum, bar) => sum + (bar.before ? 0 : bar.used), 0));
  readonly newestFirst = computed(() => [...this.bars()].reverse().filter((bar) => !bar.before));
  readonly firstLabel = computed(() => this.buckets().at(0)?.label.split(' – ')[0] ?? '');
  readonly lastLabel = computed(() => this.buckets().at(-1)?.label.split(' – ').at(-1) ?? '');

  readonly pickedIndex = computed(() => {
    const bars = this.bars();
    const index = bars.findIndex((bar) => bar.key === this.pickedKey());
    return index >= 0 ? index : bars.length - 1;
  });
  readonly picked = computed<Bar | null>(() => this.bars()[this.pickedIndex()] ?? null);

  readonly num = formatNumber;
  readonly plural = plural;

  format(value: number): string {
    switch (this.metric()) {
      case 'time':
        return formatSeconds(value);
      case 'uses':
        return plural(value, 'use');
      default:
        return plural(value, 'stream');
    }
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
    (event.currentTarget as HTMLElement).querySelectorAll<HTMLButtonElement>('button')[index]?.focus();
  }

  private valueOf(bucket: DayBucket, metric: Metric): number {
    if (bucket.before) return 0;
    return metric === 'time' ? bucket.seconds : metric === 'uses' ? bucket.uses : bucket.streams;
  }
}
