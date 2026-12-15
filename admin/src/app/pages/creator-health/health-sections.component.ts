import { ChangeDetectionStrategy, Component, computed, input, output } from '@angular/core';

import { formatNumber, plural } from '../../shared/format';
import { STATES } from '../engagement/engagement-model';
import { barWidth, moduleLabel, rate, shareOf } from '../growth/growth-model';
import {
  type Compare,
  type FirstOutcome,
  HEALTH_FLOOR_LABEL,
  type HealthShow,
  type HealthState,
  type HealthView,
  LOOKBACK_DAYS,
  OUTCOMES,
  type PeriodView,
  compareStart,
  outcomeOf,
} from './creator-health-model';

interface Group {
  key: 'paid' | 'cancel';
  show: HealthShow;
  title: string;
  lead: string;
  n: number;
  streamed: number;
  used: number;
  partial: number;
  modules: Array<{ key: string; label: string; creators: number; width: number }>;
}

/**
 * The patterns behind the list, for every listed creator in the period: how the first stream after a setup save went,
 * how streams went, which features went unused (once comparisons are on), and what creators did in the 14 days before
 * paying or canceling. Every count is a button that shows those creators in the list above. Descriptions, not causes.
 */
@Component({
  selector: 'app-health-sections',
  templateUrl: './health-sections.component.html',
  styleUrl: './health-sections.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class HealthSectionsComponent {
  readonly rows = input.required<HealthView[]>();
  readonly compare = input<Compare>('none');
  readonly days = input(30);
  readonly first = input<FirstOutcome | null>(null);
  readonly dropped = input<string | null>(null);
  readonly show = input<HealthShow>('look');
  /** A filter change; the page applies it and moves focus to the list. */
  readonly pick = output<Partial<HealthState>>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly floorLabel = HEALTH_FLOOR_LABEL;
  readonly lookback = LOOKBACK_DAYS;
  readonly startDay = computed(() => compareStart(this.days()));

  /* ---------- First stream after setup ---------- */

  readonly outcomes = computed(() => {
    const counts = new Map<FirstOutcome, number>();
    let setups = 0;
    for (const r of this.rows()) {
      const o = outcomeOf(r);
      if (!o) continue;
      setups += 1;
      counts.set(o, (counts.get(o) ?? 0) + 1);
    }
    const max = Math.max(0, ...counts.values());
    const rows = OUTCOMES.map((o) => ({ ...o, count: counts.get(o.key) ?? 0, width: barWidth(counts.get(o.key) ?? 0, max) }));
    const worked = counts.get('worked') ?? 0;
    const decided = worked + (counts.get('other') ?? 0) + (counts.get('quiet_enabled') ?? 0) + (counts.get('disabled') ?? 0);
    return { setups, worked, decided, rows };
  });

  readonly firstLead = computed(() => {
    const o = this.outcomes();
    if (!o.setups) return 'Nobody saved a setup in this period.';
    const head = `${plural(o.setups, 'creator')} saved a setup.`;
    if (!o.decided) return `${head} None has a finished first stream with a clear bot status yet.`;
    return `${head} ${formatNumber(o.worked)} of ${formatNumber(o.decided)} with a clear first stream used what they set up (${shareOf(o.worked, o.decided)}).`;
  });

  pickOutcome(key: FirstOutcome): void {
    this.pick.emit({ first: this.first() === key ? null : key, dropped: null, show: 'all', page: 1 });
  }

  /* ---------- Streams ---------- */

  readonly streams = computed(() => {
    const t = { streams: 0, used: 0, quiet_enabled: 0, disabled: 0, unknown: 0, uses: 0, creators: 0 };
    for (const r of this.rows()) {
      const p = r.current;
      t.streams += p.streams;
      t.used += p.used;
      t.quiet_enabled += p.quiet_enabled;
      t.disabled += p.disabled;
      t.unknown += p.unknown;
      t.uses += p.uses;
      if (p.streams) t.creators += 1;
    }
    const states = STATES.map((s) => ({ ...s, count: t[s.key] }));
    return { ...t, states, known: t.used + t.quiet_enabled + t.disabled };
  });

  /* ---------- Features unused now ---------- */

  readonly features = computed(() => {
    const counts = new Map<string, number>();
    for (const r of this.rows()) if (r.signals.dropped) for (const m of r.lost_modules) counts.set(m, (counts.get(m) ?? 0) + 1);
    const max = Math.max(0, ...counts.values());
    return [...counts.entries()]
      .map(([key, creators]) => ({ key, label: moduleLabel(key), creators, width: barWidth(creators, max) }))
      .sort((a, b) => b.creators - a.creators || a.label.localeCompare(b.label));
  });

  pickDropped(key: string): void {
    this.pick.emit({ dropped: this.dropped() === key ? null : key, first: null, show: 'dropped', page: 1 });
  }

  /* ---------- Before paying / canceling ---------- */

  readonly groups = computed<Group[]>(() => {
    const build = (key: Group['key']): Group => {
      const paid = key === 'paid';
      const members = this.rows().filter((r) => (paid ? r.paid_at : r.cancel_at));
      const periods = members.map((r) => (paid ? r.before_paid : r.before_cancel)).filter((p): p is PeriodView => !!p);
      const byModule = new Map<string, number>();
      for (const p of periods) for (const m of Object.keys(p.modules)) byModule.set(m, (byModule.get(m) ?? 0) + 1);
      const n = members.length;
      return {
        key,
        show: paid ? 'paid' : 'canceled',
        title: paid ? `${LOOKBACK_DAYS} days before paying` : `${LOOKBACK_DAYS} days before canceling`,
        lead: paid ? 'First payment seen in the period; some are renewals.' : 'Set to cancel or ended in the period; not necessarily the plan now.',
        n,
        streamed: periods.filter((p) => p.streams > 0).length,
        used: periods.filter((p) => p.used > 0).length,
        partial: members.filter((r) => (paid ? r.paidLookbackPartial : r.cancelLookbackPartial)).length,
        modules: [...byModule.entries()]
          .map(([m, creators]) => ({ key: m, label: moduleLabel(m), creators, width: barWidth(creators, n) }))
          .sort((a, b) => b.creators - a.creators || a.label.localeCompare(b.label)),
      };
    };
    return [build('paid'), build('cancel')];
  });

  share(part: number, whole: number): string {
    return whole ? rate(part / whole) : '—';
  }

  pickGroup(show: HealthShow): void {
    this.pick.emit({ show: this.show() === show ? 'look' : show, first: null, dropped: null, page: 1 });
  }
}
