import { ChangeDetectionStrategy, Component, computed, input, output } from '@angular/core';
import { DatePipe } from '@angular/common';

import { IconComponent } from '../../shared/icon/icon.component';
import {
  buildWorkersView,
  formatCount,
  formatGaugeNumber,
  formatSampleAge,
  type GaugeReading,
  type WorkerOverviewGroup,
  type WorkerTelemetryView,
} from './observability-workers.model';

interface MaintenanceAnswer {
  tone: 'ok' | 'warn' | 'muted';
  icon: string;
  title: string;
  text: string;
}

@Component({
  selector: 'app-obs-maintenance',
  imports: [DatePipe, IconComponent],
  templateUrl: './observability-maintenance.component.html',
  styleUrl: './observability-maintenance.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ObservabilityMaintenanceComponent {
  readonly groups = input<readonly WorkerOverviewGroup[]>([]);
  readonly generatedAt = input<string | null>(null);
  readonly rangeLong = input('hour');
  readonly service = input('');
  readonly channel = input('');

  readonly clearChannel = output<void>();
  readonly selectCronService = output<void>();
  readonly openWorker = output<string>();

  readonly view = computed(() => buildWorkersView(this.groups(), this.generatedAt()));

  readonly scopeBlocked = computed<'channel' | 'service' | null>(() => {
    if (this.channel()) return 'channel';
    const svc = this.service();
    if (svc && svc !== 'cron') return 'service';
    return null;
  });

  readonly goRows = computed<WorkerTelemetryView[]>(() =>
    this.view()
      .activeWorkers.filter((w) => w.source === 'go' && (w.dead !== null || w.deadAuth !== null))
      .sort((a, b) => this.rowRank(b) - this.rowRank(a) || a.index - b.index),
  );

  readonly tsRows = computed<WorkerTelemetryView[]>(() =>
    this.view()
      .activeWorkers.filter((w) => w.source === 'ts' && w.dead !== null)
      .sort((a, b) => this.rowRank(b) - this.rowRank(a) || a.index - b.index),
  );

  readonly goHasAnyDeadAuth = computed(() => this.goRows().some((w) => w.deadAuth !== null));

  readonly goRetainedHeadline = computed(() => {
    const go = this.view().goTotals;
    if (go.deadProbedFreshWorkers > 0) return formatGaugeNumber(go.deadTotal);
    return 'Unavailable';
  });

  readonly goRetainedNote = computed(() => {
    const go = this.view().goTotals;
    if (go.staleDeadWorkers && go.deadProbedFreshWorkers) return `From ${go.deadProbedFreshWorkers} fresh probes · ${go.staleDeadWorkers} stale excluded`;
    if (go.deadWorkers > 0) {
      return `Across ${go.deadWorkers} fresh Go ${this.plural(go.deadWorkers, 'worker', 'workers')} (${go.deadProbedFreshWorkers} probed)`;
    }
    if (go.deadProbedFreshWorkers > 0) {
      return `Confirmed 0 across ${go.deadProbedFreshWorkers} fresh ${this.plural(go.deadProbedFreshWorkers, 'probe', 'probes')}`;
    }
    if (go.staleDeadWorkers > 0) {
      return `${go.staleDeadWorkers} stale ${this.plural(go.staleDeadWorkers, 'gauge', 'gauges')} excluded from fresh total`;
    }
    return 'No dead-letter storage probes in range';
  });

  readonly goAuthHeadline = computed(() => {
    const go = this.view().goTotals;
    if (go.deadAuthWorkers > 0) return formatGaugeNumber(go.deadAuthTotal);
    if (this.goHasAnyDeadAuth()) return 'Unavailable';
    return '—';
  });

  readonly goAuthNote = computed(() => {
    const go = this.view().goTotals;
    if (go.deadAuthWorkers > 0) return 'Subset of retained total — not added';
    if (this.goHasAnyDeadAuth()) return 'Missing, older or inconsistent total';
    return 'Not reported in range';
  });

  readonly tsRetainedHeadline = computed(() => {
    const ts = this.view().tsTotals;
    if (ts.deadProbedFreshWorkers > 0) return formatGaugeNumber(ts.deadTotal);
    return 'Unavailable';
  });

  readonly tsRetainedNote = computed(() => {
    const ts = this.view().tsTotals;
    if (ts.staleDeadWorkers && ts.deadProbedFreshWorkers) return `From ${ts.deadProbedFreshWorkers} fresh probes · ${ts.staleDeadWorkers} stale excluded`;
    if (ts.deadWorkers > 0) {
      return `Across ${ts.deadWorkers} fresh TS ${this.plural(ts.deadWorkers, 'worker', 'workers')} (separate from Go)`;
    }
    if (ts.deadProbedFreshWorkers > 0) {
      return `Confirmed 0 across ${ts.deadProbedFreshWorkers} fresh legacy ${this.plural(ts.deadProbedFreshWorkers, 'probe', 'probes')}`;
    }
    if (ts.staleDeadWorkers > 0) {
      return `${ts.staleDeadWorkers} stale legacy ${this.plural(ts.staleDeadWorkers, 'gauge', 'gauges')} excluded from fresh total`;
    }
    return 'No legacy dead-letter probes in range';
  });

  readonly answer = computed<MaintenanceAnswer>(() => {
    const v = this.view();
    const range = this.rangeLong();
    const readOnlyNote = 'Read-only · no replay or deletion.';

    if (v.fleetMode === 'empty') {
      return {
        tone: 'muted',
        icon: 'info',
        title: `No worker dead-letter telemetry in the last ${range}`,
        text: `No Trio Go or TypeScript worker telemetry was reported in this range, so retained dead-letter stock is unavailable. ${readOnlyNote}`,
      };
    }

    if (v.fleetMode === 'ts') {
      const ts = v.tsTotals;
      const staleNote = ts.staleDeadWorkers > 0
        ? ` ${ts.staleDeadWorkers} stale legacy ${this.plural(ts.staleDeadWorkers, 'gauge is', 'gauges are')} excluded from fresh totals.`
        : '';

      if (ts.deadWorkers > 0) {
        return {
          tone: 'muted',
          icon: 'history',
          title: `${formatGaugeNumber(ts.deadTotal)} retained dead ${this.plural(ts.deadTotal, 'letter', 'letters')} in TypeScript fallback storage`,
          text: `Across ${ts.deadWorkers} TypeScript fallback ${this.plural(ts.deadWorkers, 'worker', 'workers')} (legacy probe; new-in-range and older editor auth subsets are not measured in TS).${staleNote} ${readOnlyNote}`,
        };
      }
      if (ts.deadProbedFreshWorkers > 0) {
        return {
          tone: ts.staleDeadWorkers > 0 ? 'warn' : 'ok',
          icon: ts.staleDeadWorkers > 0 ? 'info' : 'ok',
          title: 'No retained dead letters in current TypeScript samples',
          text: `Confirmed 0 across ${ts.deadProbedFreshWorkers} fresh legacy ${this.plural(ts.deadProbedFreshWorkers, 'probe', 'probes')} in the last ${range}.${staleNote} ${readOnlyNote}`,
        };
      }
      if (ts.staleDeadWorkers > 0) {
        return {
          tone: 'warn',
          icon: 'info',
          title: 'TypeScript retained dead-letter gauges are stale',
          text: `Fresh retained stock is unavailable because ${ts.staleDeadWorkers} legacy ${this.plural(ts.staleDeadWorkers, 'sample is', 'samples are')} older than 90 s and excluded from fresh totals. ${readOnlyNote}`,
        };
      }
      return {
        tone: 'muted',
        icon: 'info',
        title: `Retained dead-letter storage unavailable in TypeScript fallback`,
        text: `No legacy dead-letter gauges were reported in the last ${range}, so zero retained stock cannot be confirmed. ${readOnlyNote}`,
      };
    }

    const go = v.goTotals;
    const ts = v.tsTotals;
    const isMixed = v.fleetMode === 'mixed';
    const goStaleNote = go.staleDeadWorkers > 0
      ? ` ${go.staleDeadWorkers} Go ${this.plural(go.staleDeadWorkers, 'worker has a', 'workers have')} stale dead-letter gauge (excluded from fresh totals).`
      : '';
    const tsMixedNote = isMixed
      ? ts.deadWorkers > 0
        ? ` TypeScript fallback (separate): ${formatGaugeNumber(ts.deadTotal)} retained across ${ts.deadWorkers} ${this.plural(ts.deadWorkers, 'worker', 'workers')}.`
        : ts.staleDeadWorkers > 0
          ? ` TypeScript fallback (separate): ${ts.staleDeadWorkers} stale dead-letter ${this.plural(ts.staleDeadWorkers, 'gauge', 'gauges')} excluded from totals.`
          : ''
      : '';

    if (go.deadWorkers > 0) {
      const authNote = go.deadAuthTotal > 0
        ? ` Includes ${formatGaugeNumber(go.deadAuthTotal)} older (>24h) channel editor authorization failures (subset, not added to total).`
        : '';
      return {
        tone: 'muted',
        icon: 'history',
        title: `${formatGaugeNumber(go.deadTotal)} retained dead ${this.plural(go.deadTotal, 'letter', 'letters')} in Trio Go storage`,
        text: `Across ${go.deadWorkers} Go ${this.plural(go.deadWorkers, 'worker', 'workers')} with recent readings.${authNote}${goStaleNote}${tsMixedNote} ${readOnlyNote}`,
      };
    }

    if (go.deadProbedFreshWorkers > 0) {
      return {
        tone: go.staleDeadWorkers > 0 || ts.staleDeadWorkers > 0 ? 'warn' : isMixed ? 'muted' : 'ok',
        icon: go.staleDeadWorkers > 0 || isMixed ? 'info' : 'ok',
        title: 'No retained dead letters in current Go samples',
        text: `Confirmed 0 across ${go.deadProbedFreshWorkers} fresh Go ${this.plural(go.deadProbedFreshWorkers, 'probe', 'probes')} in the last ${range}.${goStaleNote}${tsMixedNote} ${readOnlyNote}`,
      };
    }

    if (go.staleDeadWorkers > 0) {
      return {
        tone: 'warn',
        icon: 'info',
        title: 'Trio Go retained dead-letter gauges are stale',
        text: `Fresh retained stock is unavailable because all ${go.staleDeadWorkers} dead-letter ${this.plural(go.staleDeadWorkers, 'gauge is', 'gauges are')} older than 90 s and excluded from fresh totals.${tsMixedNote} ${readOnlyNote}`,
      };
    }

    return {
      tone: 'muted',
      icon: 'info',
      title: `Retained dead-letter storage unavailable in the last ${range}`,
      text: `${go.reporting} Trio Go ${this.plural(go.reporting, 'worker', 'workers')} reported, but no dead-letter storage gauges (dead) were received in this range — zero retained stock cannot be confirmed.${tsMixedNote} ${readOnlyNote}`,
    };
  });

  primaryGauge(w: WorkerTelemetryView): GaugeReading | null {
    return w.dead;
  }

  gauge(value: number | null | undefined): string {
    return formatGaugeNumber(value);
  }

  num(value: number | null | undefined): string {
    return formatCount(value);
  }

  sampleAge(ageMs: number): string {
    return formatSampleAge(ageMs);
  }

  plural(count: number, one: string, many: string): string {
    return count === 1 ? one : many;
  }

  private rowRank(w: WorkerTelemetryView): number {
    if (w.hasRetainedDead) return 1_000_000 + w.dead!.value;
    if (w.dead && w.dead.stale && w.dead.value > 0) return 500_000 + w.dead.value;
    if (w.hasFreshDeadAuth) return 200_000 + w.deadAuth!.value;
    if (w.dead && w.dead.stale) return 100_000;
    if (w.deadAuth) return 50_000;
    return 1;
  }
}
