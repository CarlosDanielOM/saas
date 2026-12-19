import { ChangeDetectionStrategy, Component, computed, input, linkedSignal, output, signal } from '@angular/core';
import { DatePipe } from '@angular/common';

import { IconComponent } from '../../shared/icon/icon.component';
import { formatMs } from './observability-format';
import { formatBytes, formatPct } from './observability-infra';
import {
  buildWorkersView,
  formatActiveReading,
  formatCount,
  formatGaugeNumber,
  formatPendingShort,
  formatPercentileBound,
  formatSampleAge,
  unitLabel,
  type TimingStats,
  type WorkerOverviewGroup,
  type WorkerTelemetryView,
  type WorkersOverviewSummary,
} from './observability-workers.model';

export type WorkerFilter = 'all' | 'attention' | 'backlog' | 'active' | 'stale' | 'go' | 'ts' | 'disabled';
export type WorkerSort = 'attention' | 'slowest' | 'backlog' | 'registry';

interface StatusAnswer {
  tone: 'ok' | 'warn' | 'live' | 'muted';
  icon: string;
  title: string;
  text: string;
}

@Component({
  selector: 'app-obs-workers',
  imports: [DatePipe, IconComponent],
  templateUrl: './observability-workers.component.html',
  styleUrl: './observability-workers.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ObservabilityWorkersComponent {
  readonly groups = input<readonly WorkerOverviewGroup[]>([]);
  readonly generatedAt = input<string | null>(null);
  readonly minutes = input(60);
  readonly rangeLong = input('hour');
  readonly service = input('');
  readonly channel = input('');
  readonly selectedWorker = input<string | null>(null);
  readonly loading = input(false);

  readonly selectWorker = output<string | null>();
  readonly clearChannel = output<void>();
  readonly selectCronService = output<void>();

  readonly view = computed(() => buildWorkersView(this.groups(), this.generatedAt()));

  /** Automatically normalizes obsolete runtime-only filters when fleetMode or disabled count changes. */
  readonly filter = linkedSignal<{ mode: WorkersOverviewSummary['fleetMode']; disabled: number }, WorkerFilter>({
    source: () => ({ mode: this.view().fleetMode, disabled: this.view().disabledWorkers.length }),
    computation: ({ mode, disabled }, prev) => {
      const current = prev?.value ?? 'all';
      if ((current === 'go' || current === 'ts') && mode !== 'mixed') return 'all';
      if (current === 'active' && mode !== 'go' && mode !== 'mixed') return 'all';
      if (current === 'disabled' && disabled === 0) return 'all';
      return current;
    },
  });
  readonly sort = signal<WorkerSort>('attention');
  readonly query = signal('');

  readonly Math = Math;
  readonly activeExpected = computed(() => this.view().activeWorkers.length);

  readonly scopeBlocked = computed<'channel' | 'service' | null>(() => {
    if (this.channel()) return 'channel';
    const svc = this.service();
    if (svc && svc !== 'cron') return 'service';
    return null;
  });

  readonly counts = computed(() => {
    const { activeWorkers, disabledWorkers } = this.view();
    return {
      all: activeWorkers.length,
      attention: activeWorkers.filter((w) => w.hasAttention).length,
      backlog: activeWorkers.filter((w) => w.hasBacklog).length,
      active: activeWorkers.filter((w) => w.isActiveRecent).length,
      stale: activeWorkers.filter((w) => w.isStaleOrMissing).length,
      go: activeWorkers.filter((w) => w.source === 'go').length,
      ts: activeWorkers.filter((w) => w.source === 'ts').length,
      disabled: disabledWorkers.length,
    };
  });

  readonly answer = computed<StatusAnswer>(() => {
    const v = this.view();
    const range = this.rangeLong();
    const expected = v.activeWorkers.length;
    const disabledNote = v.disabledWorkers.length
      ? 'EventSub reconciliation is disabled by default.'
      : 'EventSub reconciliation is enabled and reporting.';

    if (v.fleetMode === 'empty') {
      return {
        tone: 'muted',
        icon: 'info',
        title: `No cron worker telemetry in the last ${range}`,
        text: `None of the ${expected} active workers reported Trio Go or TypeScript metrics in this range. ${disabledNote}`,
      };
    }

    if (v.fleetMode === 'ts') {
      const ts = v.tsTotals;
      const critical: string[] = [];
      if (ts.restarts > 0) critical.push(`${formatCount(ts.restarts)} ${ts.restarts === 1 ? 'restart' : 'restarts'}`);
      if (ts.processErrors > 0) critical.push(`${formatCount(ts.processErrors)} process ${ts.processErrors === 1 ? 'error' : 'errors'}`);

      const warnings: string[] = [];
      if (ts.batchErrors > 0) warnings.push(`${formatCount(ts.batchErrors)} failed ${ts.batchErrors === 1 ? 'batch' : 'batches'}`);
      if (ts.healthFailedWorkers > 0) warnings.push(`${ts.healthFailedWorkers} failed health ${ts.healthFailedWorkers === 1 ? 'probe' : 'probes'}`);
      if (ts.probeErrors > 0) warnings.push(`${formatCount(ts.probeErrors)} probe ${ts.probeErrors === 1 ? 'error' : 'errors'}`);
      if (ts.stale > 0) warnings.push(`${ts.stale} stale`);
      if (ts.missing > 0) warnings.push(`${ts.missing} not reporting`);
      if (ts.overflowWorkers > 0) warnings.push(`${ts.overflowWorkers} with > 5 min overflow`);

      const rollbackNote = ts.rolledBackWorkers > 0
        ? ` Fresh TS preferred over stale historical Go for ${ts.rolledBackWorkers} ${ts.rolledBackWorkers === 1 ? 'worker' : 'workers'}.`
        : '';
      const tsRetainedNote = ts.deadWorkers > 0
        ? ` Retained in storage: ${formatGaugeNumber(ts.deadTotal)} dead ${ts.deadTotal === 1 ? 'letter' : 'letters'} across ${ts.deadWorkers} ${ts.deadWorkers === 1 ? 'worker' : 'workers'} (new-in-range not measured in TS).`
        : '';

      if (critical.length || warnings.length) {
        const affected = this.counts().attention;
        return {
          tone: critical.length ? 'live' : 'warn',
          icon: 'alert',
          title: `TypeScript fallback: ${affected} ${affected === 1 ? 'worker needs' : 'workers need'} attention`,
          text: `${[...critical, ...warnings].join(' · ')} in the last ${range}.${tsRetainedNote}${rollbackNote} Batch-only coverage; per-item timings, idle splits, and stall checks require Trio Go.`,
        };
      }

      if (ts.deadWorkers > 0) {
        return {
          tone: 'warn',
          icon: 'info',
          title: `TypeScript fallback: no batch failures in the last ${range} · ${formatGaugeNumber(ts.deadTotal)} retained dead in storage`,
          text: `${formatGaugeNumber(ts.deadTotal)} retained dead ${ts.deadTotal === 1 ? 'letter remains' : 'letters remain'} across ${ts.deadWorkers} ${ts.deadWorkers === 1 ? 'worker' : 'workers'} for review (new-in-range dead letters are not measured in TypeScript).${rollbackNote} Batch-only coverage; per-item timings, idle splits, and stall checks require Trio Go.`,
        };
      }

      return {
        tone: 'muted',
        icon: 'info',
        title: `Showing TypeScript fallback (${ts.reporting} of ${expected} active workers)`,
        text: `Batch-only coverage from worker.*, project_batch, and runtime gauges.${rollbackNote} Per-item timings, idle splits, and stall checks require Trio Go cron_worker telemetry.`,
      };
    }

    const go = v.goTotals;
    const ts = v.tsTotals;
    const isMixed = v.fleetMode === 'mixed';
    const retainedParts: string[] = [];
    if (go.deadWorkers > 0) {
      const authNote = go.deadAuthTotal > 0 ? ` (incl. ${formatGaugeNumber(go.deadAuthTotal)} editor authorization failures older than 24h)` : '';
      const missingNote = go.deadAddedMissingWithRetained > 0
        ? ` · new-in-range counter unavailable for ${go.deadAddedMissingWithRetained} ${go.deadAddedMissingWithRetained === 1 ? 'worker' : 'workers'}`
        : '';
      retainedParts.push(`${formatGaugeNumber(go.deadTotal)} dead ${go.deadTotal === 1 ? 'letter' : 'letters'} across ${go.deadWorkers} ${go.deadWorkers === 1 ? 'worker' : 'workers'}${authNote}${missingNote}`);
    } else if (go.deadAuthWorkers > 0) {
      const missingNote = go.deadAddedMissingWithRetained > 0
        ? ` · new-in-range counter unavailable for ${go.deadAddedMissingWithRetained} ${go.deadAddedMissingWithRetained === 1 ? 'worker' : 'workers'}`
        : '';
      retainedParts.push(`${formatGaugeNumber(go.deadAuthTotal)} older (>24h) editor auth dead ${go.deadAuthTotal === 1 ? 'letter' : 'letters'} (total retained gauge unavailable${missingNote})`);
    }
    if (isMixed && ts.deadWorkers > 0) {
      retainedParts.push(`TS ${formatGaugeNumber(ts.deadTotal)} retained dead across ${ts.deadWorkers} ${ts.deadWorkers === 1 ? 'worker' : 'workers'} (new-in-range not measured in TS)`);
    }
    const retainedText = retainedParts.join(' · ');

    const critical: string[] = [];
    if (go.stalledNow > 0) critical.push(`${go.stalledNow} stalled (5 min+ without progress)`);
    if (go.watchdogs > 0) critical.push(`${formatCount(go.watchdogs)} watchdog ${go.watchdogs === 1 ? 'expiration' : 'expirations'}`);
    if (go.restarts > 0) critical.push(`${formatCount(go.restarts)} supervisor ${go.restarts === 1 ? 'restart' : 'restarts'}`);
    if (go.processErrors > 0) critical.push(`${formatCount(go.processErrors)} process ${go.processErrors === 1 ? 'error' : 'errors'}`);
    if (go.deadAddedTotal > 0) critical.push(`${formatCount(go.deadAddedTotal)} new dead ${go.deadAddedTotal === 1 ? 'letter' : 'letters'} across ${go.deadAddedWorkers} ${go.deadAddedWorkers === 1 ? 'worker' : 'workers'}`);
    if (isMixed) {
      if (ts.restarts > 0) critical.push(`TS ${formatCount(ts.restarts)} ${ts.restarts === 1 ? 'restart' : 'restarts'}`);
      if (ts.processErrors > 0) critical.push(`TS ${formatCount(ts.processErrors)} process ${ts.processErrors === 1 ? 'error' : 'errors'}`);
    }

    if (critical.length) {
      const affected = v.activeWorkers.filter((w) => w.severity === 'live').length;
      return {
        tone: 'live',
        icon: 'alert',
        title: `${affected} ${affected === 1 ? 'worker needs' : 'workers need'} immediate attention`,
        text: `${critical.join(' · ')} in the last ${range}.${retainedText ? ` Retained in storage: ${retainedText}.` : ''}${isMixed ? ` Mixed coverage: ${go.reporting} Go · ${ts.reporting} TS fallback.` : ''}`,
      };
    }

    const warnings: string[] = [];
    if (go.itemErrors > 0) warnings.push(`${formatCount(go.itemErrors)} failed ${go.itemErrors === 1 ? 'item' : 'items'}`);
    if (go.passErrors > 0) warnings.push(`${formatCount(go.passErrors)} failed ${go.passErrors === 1 ? 'pass' : 'passes'}`);
    if (go.stale > 0) warnings.push(`${go.stale} stale or missing ${go.stale === 1 ? 'heartbeat' : 'heartbeats'}`);
    if (go.staleGaugeWorkers > go.stale) warnings.push(`${go.staleGaugeWorkers - go.stale} with stale gauges`);
    if (go.missingGaugeWorkers > 0) warnings.push(`${go.missingGaugeWorkers} missing core gauges`);
    if (go.missing > 0) warnings.push(`${go.missing} active ${go.missing === 1 ? 'worker' : 'workers'} not reporting`);
    if (go.probeErrors > 0) warnings.push(`${formatCount(go.probeErrors)} probe ${go.probeErrors === 1 ? 'error' : 'errors'}`);
    if (go.overflowWorkers > 0) warnings.push(`${go.overflowWorkers} with > 5 min latency overflow`);
    if (go.stalledEarlierWorkers > 0) warnings.push(`${go.stalledEarlierWorkers} stalled earlier`);
    if (isMixed) {
      if (ts.batchErrors > 0) warnings.push(`TS ${formatCount(ts.batchErrors)} failed ${ts.batchErrors === 1 ? 'batch' : 'batches'}`);
      if (ts.healthFailedWorkers > 0) warnings.push(`TS ${ts.healthFailedWorkers} failed health ${ts.healthFailedWorkers === 1 ? 'probe' : 'probes'}`);
      if (ts.stale > 0) warnings.push(`TS ${ts.stale} stale`);
      if (ts.overflowWorkers > 0) warnings.push(`TS ${ts.overflowWorkers} > 5 min overflow`);
      if (ts.rolledBackWorkers > 0) warnings.push(`${ts.rolledBackWorkers} rolled back to fresh TS`);
    }

    if (warnings.length || isMixed) {
      const attentionCount = this.counts().attention;
      if (isMixed) {
        return {
          tone: 'warn',
          icon: 'alert',
          title: `Mixed runtime coverage (${go.reporting} Go · ${ts.reporting} TS fallback)${attentionCount > 0 ? ` · ${attentionCount} need a look` : ''}`,
          text: `${warnings.length ? `${warnings.join(' · ')} in the last ${range}. ` : ''}${retainedText ? `Retained in storage: ${retainedText}. ` : ''}Trio Go and TypeScript fallback metrics are kept separate.`,
        };
      }
      return {
        tone: 'warn',
        icon: 'alert',
        title: `${attentionCount} ${attentionCount === 1 ? 'worker has' : 'workers have'} warnings or gaps`,
        text: `${warnings.join(' · ')} in the last ${range}.${retainedText ? ` Retained in storage: ${retainedText}.` : ''}`,
      };
    }

    if (go.deadWorkers > 0 || go.deadAuthWorkers > 0) {
      const headlineCount = go.deadWorkers > 0
        ? `${formatGaugeNumber(go.deadTotal)} retained dead ${go.deadTotal === 1 ? 'letter' : 'letters'}`
        : `${formatGaugeNumber(go.deadAuthTotal)} >24h editor auth dead ${go.deadAuthTotal === 1 ? 'letter' : 'letters'}`;
      if (go.deadAddedMissingWithRetained === 0) {
        return {
          tone: 'warn',
          icon: 'info',
          title: `No worker failures in the last ${range} · ${headlineCount} in storage`,
          text: `All ${go.reporting} active Trio Go workers are reporting with 0 new dead letters in the last ${range}. Retained in storage: ${retainedText} — stored backlog for review, not new failures. ${disabledNote}`,
        };
      }
      return {
        tone: 'warn',
        icon: 'info',
        title: `No confirmed failures in the last ${range} · ${headlineCount} in storage`,
        text: `All ${go.reporting} active Trio Go workers are reporting. Retained in storage: ${retainedText} — visible for review, not confirmed as new failures. ${disabledNote}`,
      };
    }

    return {
      tone: 'ok',
      icon: 'ok',
      title: `All ${go.reporting} active Trio Go workers are reporting smoothly`,
      text: `${go.activeRecent} active in recent samples · ${formatCount(go.busyPasses)} busy passes · ${formatCount(go.idlePasses)} idle passes in the last ${range}. ${disabledNote}`,
    };
  });

  readonly filteredWorkers = computed<WorkerTelemetryView[]>(() => {
    const { activeWorkers, disabledWorkers } = this.view();
    const f = this.filter();
    const q = this.query().trim().toLowerCase();
    const s = this.sort();

    let list: WorkerTelemetryView[];
    if (f === 'disabled') {
      list = [...disabledWorkers];
    } else {
      list = activeWorkers.filter((w) => {
        if (f === 'attention') return w.hasAttention;
        if (f === 'backlog') return w.hasBacklog;
        if (f === 'active') return w.isActiveRecent;
        if (f === 'stale') return w.isStaleOrMissing;
        if (f === 'go') return w.source === 'go';
        if (f === 'ts') return w.source === 'ts';
        return true;
      });
    }

    if (q) {
      list = list.filter((w) =>
        `${w.entry.label} ${w.entry.name} ${w.entry.prefix} ${w.entry.unitPlural} ${w.entry.role}`.toLowerCase().includes(q),
      );
    }

    return [...list].sort((a, b) => {
      if (s === 'registry') return a.index - b.index;
      if (s === 'slowest') {
        if (b.slowSortScore !== a.slowSortScore) return b.slowSortScore - a.slowSortScore;
        return a.index - b.index;
      }
      if (s === 'backlog') {
        if (b.backlogSortScore !== a.backlogSortScore) return b.backlogSortScore - a.backlogSortScore;
        return b.attentionRank - a.attentionRank || a.index - b.index;
      }
      return b.attentionRank - a.attentionRank || b.backlogSortScore - a.backlogSortScore || a.index - b.index;
    });
  });

  readonly goIssuesNote = computed(() => {
    const go = this.view().goTotals;
    const newDeadPart =
      go.deadAddedReportedWorkers > 0
        ? `${formatCount(go.deadAddedTotal)} new dead${go.deadAddedMissingWithRetained > 0 ? ` (${go.deadAddedMissingWithRetained} unavailable)` : ''}`
        : 'new dead unavailable';
    const parts = [
      `${go.stalledNow} stalled`,
      `${formatCount(go.watchdogs)} watchdogs`,
      newDeadPart,
      `${formatCount(go.itemErrors)} item err`,
      `${formatCount(go.passErrors)} pass err`,
    ];
    if (go.restarts > 0) parts.push(`${formatCount(go.restarts)} restarts`);
    if (go.processErrors > 0) parts.push(`${formatCount(go.processErrors)} proc err`);
    if (go.probeErrors > 0) parts.push(`${formatCount(go.probeErrors)} probe err`);
    return parts.join(' · ');
  });

  readonly goRetainedDeadNote = computed(() => {
    const go = this.view().goTotals;
    if (go.deadWorkers > 0) {
      const auth = go.deadAuthTotal > 0 ? ` (incl. ${formatGaugeNumber(go.deadAuthTotal)} >24h editor auth)` : '';
      return `Retained in storage: ${formatGaugeNumber(go.deadTotal)} dead across ${go.deadWorkers} ${go.deadWorkers === 1 ? 'worker' : 'workers'}${auth}`;
    }
    if (go.deadAuthWorkers > 0) {
      return `Retained in storage: ${formatGaugeNumber(go.deadAuthTotal)} >24h editor auth dead (total retained gauge unavailable)`;
    }
    if (go.staleDeadWorkers > 0) {
      return `Retained dead gauge stale on ${go.staleDeadWorkers} ${go.staleDeadWorkers === 1 ? 'worker' : 'workers'}`;
    }
    return '';
  });

  readonly tsIssuesNote = computed(() => {
    const ts = this.view().tsTotals;
    const parts = [
      `${formatCount(ts.batchErrors)} batch err`,
      `${formatCount(ts.restarts)} restarts`,
      `${formatCount(ts.processErrors)} proc err`,
    ];
    if (ts.healthFailedWorkers > 0) parts.push(`${ts.healthFailedWorkers} health failed`);
    return parts.join(' · ');
  });

  readonly tsRetainedDeadNote = computed(() => {
    const ts = this.view().tsTotals;
    if (ts.deadWorkers > 0) {
      return `Retained in storage: ${formatGaugeNumber(ts.deadTotal)} dead across ${ts.deadWorkers} ${ts.deadWorkers === 1 ? 'worker' : 'workers'} (new in range not measured in TS)`;
    }
    if (ts.staleDeadWorkers > 0) {
      return `Retained dead gauge stale on ${ts.staleDeadWorkers} ${ts.staleDeadWorkers === 1 ? 'worker' : 'workers'}`;
    }
    return '';
  });

  readonly goPendingHeadline = computed(() => {
    const go = this.view().goTotals;
    if (go.pendingCappedCount > 0) {
      return `≥ ${formatGaugeNumber(go.pendingExact + go.pendingCappedSum)}`;
    }
    if (go.pendingExactProbed > 0) {
      return go.pendingBooleanWaiting > 0 ? `${formatGaugeNumber(go.pendingExact)}+` : formatGaugeNumber(go.pendingExact);
    }
    if (go.pendingBooleanWaiting > 0) return 'Waiting';
    if (go.estimatedBacklogProbed > 0) return `~${formatGaugeNumber(go.estimatedBacklog)} est.`;
    if (go.pendingBooleanProbed > 0) return 'None';
    return 'Unknown';
  });

  readonly goPendingNote = computed(() => {
    const go = this.view().goTotals;
    const parts: string[] = [];
    const hasExactOrCapped = go.pendingExactProbed > 0 || go.pendingCappedCount > 0;
    if (go.pendingCappedCount > 0) parts.push(`${go.pendingCappedCount} capped lower bound`);
    else if (go.pendingExactProbed > 0) parts.push(`${go.pendingExactProbed} exact ${go.pendingExactProbed === 1 ? 'probe' : 'probes'}`);
    if (go.pendingBooleanWaiting > 0) parts.push(`${go.pendingBooleanWaiting} waiting (count unknown)`);
    if (go.estimatedBacklogProbed > 0) {
      parts.push(
        hasExactOrCapped || go.pendingBooleanWaiting > 0
          ? `~${formatGaugeNumber(go.estimatedBacklog)} TTS est. (separate)`
          : 'TTS estimated only · no exact probes',
      );
    }
    if (go.processingTotal > 0) parts.push(`${formatGaugeNumber(go.processingTotal)} processing`);
    if (go.oldestMaxMs !== null) parts.push(`oldest ${formatMs(go.oldestMaxMs)}`);
    if (!parts.length) {
      if (go.pendingBooleanProbed > 0) return `${go.pendingBooleanProbed} boolean probe · none waiting`;
      return go.stalePendingWorkers > 0 ? 'Pending probes stale · depth unknown' : 'No fresh pending probes in range';
    }
    return parts.join(' · ');
  });

  readonly tsHealthHeadline = computed(() => {
    const ts = this.view().tsTotals;
    if (ts.pendingExactProbed > 0) return formatGaugeNumber(ts.pendingExact);
    if (ts.estimatedBacklogProbed > 0) return `~${formatGaugeNumber(ts.estimatedBacklog)} est.`;
    return 'Unknown';
  });

  readonly tsHealthNote = computed(() => {
    const ts = this.view().tsTotals;
    const parts: string[] = [];
    if (ts.pendingExactProbed > 0) parts.push(`${ts.pendingExactProbed} exact ${ts.pendingExactProbed === 1 ? 'probe' : 'probes'}`);
    if (ts.estimatedBacklogProbed > 0) {
      parts.push(ts.pendingExactProbed > 0 ? `~${formatGaugeNumber(ts.estimatedBacklog)} TTS est. (separate)` : 'TTS estimated only');
    }
    if (ts.oldestMaxMs !== null) parts.push(`oldest ${formatMs(ts.oldestMaxMs)}`);
    if (!parts.length) {
      return ts.stalePendingWorkers > 0 ? 'Legacy pending probes stale' : 'No fresh legacy pending probes';
    }
    return parts.join(' · ');
  });

  setFilter(next: WorkerFilter): void {
    this.filter.set(next);
  }

  setSort(next: WorkerSort): void {
    this.sort.set(next);
  }

  toggleWorker(name: string): void {
    this.selectWorker.emit(this.selectedWorker() === name ? null : name);
  }

  isSelected(w: WorkerTelemetryView): boolean {
    return this.selectedWorker() === w.entry.name;
  }

  timingsFor(w: WorkerTelemetryView): TimingStats[] {
    if (w.source === 'go') {
      return [w.itemMs, w.waitMs, w.passMs, w.idleMs].filter((t): t is TimingStats => t !== null);
    }
    if (w.source === 'ts' && w.tsBatchMs) return [w.tsBatchMs];
    return [];
  }

  chipClass(w: WorkerTelemetryView): string {
    if (w.severity === 'live') return 'lf-chip--live';
    if (w.severity === 'warn') return 'lf-chip--warn';
    if (w.severity === 'ok') return 'lf-chip--ok';
    return 'lf-chip--muted';
  }

  timingKindLabel(w: WorkerTelemetryView): string {
    if (!w.primaryTiming) return '';
    if (w.source === 'ts') return 'Batch p95';
    return w.primaryTiming.metric === 'item_ms' ? 'Item p95' : 'Pass p95';
  }

  hasRowBadSignal(w: WorkerTelemetryView): boolean {
    if (w.source === 'go') {
      return w.itemErrors > 0 || w.passErrors > 0 || w.watchdogs > 0 || w.goRestarts > 0 || w.goProcessErrors > 0 || w.hasNewDead;
    }
    if (w.source === 'ts') {
      return w.tsBatchErrors > 0 || w.tsRestarts > 0 || w.tsProcessErrors > 0 || w.tsHealthFailed;
    }
    return false;
  }

  rowErrorPrimary(w: WorkerTelemetryView): string {
    if (w.source === 'missing' || w.source === 'disabled') return '—';
    if (w.source === 'go') {
      if (w.itemErrors > 0 && w.passErrors > 0) {
        return `${formatCount(w.itemErrors)} item · ${formatCount(w.passErrors)} pass`;
      }
      if (w.itemErrors > 0) return `${formatCount(w.itemErrors)} item err`;
      if (w.passErrors > 0) return `${formatCount(w.passErrors)} pass err`;
      if (w.hasNewDead) return `${formatCount(w.deadAdded)} new dead`;
      return '0 err';
    }
    if (w.tsBatchMs) return `${formatCount(w.tsBatchErrors)} batch err`;
    if (w.tsRestarts > 0) return `${formatCount(w.tsRestarts)} restarts`;
    if (w.tsProcessErrors > 0) return `${formatCount(w.tsProcessErrors)} proc err`;
    return '—';
  }

  rowCriticalSub(w: WorkerTelemetryView): string {
    const parts: string[] = [];
    if (w.source === 'go') {
      if (w.watchdogs > 0) parts.push(`${formatCount(w.watchdogs)} watchdogs`);
      if (w.goRestarts > 0) parts.push(`${formatCount(w.goRestarts)} restarts`);
      if (w.goProcessErrors > 0) parts.push(`${formatCount(w.goProcessErrors)} proc err`);
      if (w.hasNewDead && (w.itemErrors > 0 || w.passErrors > 0)) {
        parts.push(`${formatCount(w.deadAdded)} new dead`);
      }
    } else if (w.source === 'ts') {
      if (w.tsBatchMs && w.tsRestarts > 0) parts.push(`${formatCount(w.tsRestarts)} restarts`);
      if ((w.tsBatchMs || w.tsRestarts > 0) && w.tsProcessErrors > 0) parts.push(`${formatCount(w.tsProcessErrors)} proc err`);
    }
    return parts.join(' · ');
  }

  rowRetainedDeadSub(w: WorkerTelemetryView): string {
    if (w.source === 'go') {
      const newNote = !w.hasNewDead
        ? (w.deadAdded === 0 ? ' · 0 new' : ' · new unavailable')
        : '';
      if (w.hasRetainedDead) {
        const auth = w.hasFreshDeadAuth ? ` (${formatGaugeNumber(w.deadAuth!.value)} >24h auth)` : '';
        return `${formatGaugeNumber(w.dead!.value)} retained dead${auth}${newNote}`;
      }
      if (w.hasFreshDeadAuth) {
        return `${formatGaugeNumber(w.deadAuth!.value)} >24h auth dead${newNote}`;
      }
      if (w.dead && w.dead.stale && w.dead.value > 0) {
        return `${formatGaugeNumber(w.dead.value)} retained dead (stale)${newNote}`;
      }
      return '';
    }
    if (w.source === 'ts') {
      if (w.hasRetainedDead) return `${formatGaugeNumber(w.dead!.value)} retained dead · new unavailable in TS`;
      if (w.dead && w.dead.stale && w.dead.value > 0) return `${formatGaugeNumber(w.dead.value)} retained dead (stale)`;
    }
    return '';
  }

  unitsSummary(w: WorkerTelemetryView): string {
    if (w.reportedUnits === null) return '';
    return `${formatCount(w.reportedUnits)} ${unitLabel(w.reportedUnits, w.entry)}`;
  }

  ms(value: number | null | undefined): string {
    return formatMs(value);
  }

  bound(value: number | null, count: number): string {
    return formatPercentileBound(value, count);
  }

  num(value: number | null | undefined): string {
    return formatCount(value);
  }

  gauge(value: number | null | undefined): string {
    return formatGaugeNumber(value);
  }

  sampleAge(ageMs: number): string {
    return formatSampleAge(ageMs);
  }

  activeText(w: WorkerTelemetryView): string {
    return w.active ? formatActiveReading(w.active) : 'Not reported';
  }

  pendingShort(w: WorkerTelemetryView): string {
    return formatPendingShort(w.pending);
  }

  bytes(value: number | null): string {
    return formatBytes(value);
  }

  pct(value: number | null): string {
    return value === null ? '—' : formatPct(value * 100);
  }
}
