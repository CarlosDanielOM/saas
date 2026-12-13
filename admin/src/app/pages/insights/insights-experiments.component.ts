import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { ExperimentArm, ExperimentsReport } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { experimentLabel, rangeLabel } from './insights-model';
import { InsightsRateComponent } from './insights-rate.component';

const ARMS: Record<string, { label: string; note: string }> = {
  control: { label: 'Control', note: 'Current experience' },
  treatment: { label: 'Treatment', note: 'New experience' },
};
const slowest = (arm: ExperimentArm): number => Math.min(arm.activation_24h.eligible, arm.retention_d7.eligible, arm.conversion_d30.eligible);

/**
 * Read-only experiment report. Switching an experiment on or changing its rollout happens in the growth
 * engine's configuration, never here. Results are shown side by side as observed; no winner is declared,
 * and "ready" only means every arm has the minimum sample for every outcome.
 */
@Component({
  selector: 'app-ins-experiments',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, InsightsRateComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .ins-xp {
      display: grid;
      gap: 0.75rem;
      padding: 0.75rem;
      border: 1px solid var(--line);
      border-radius: var(--radius-sm);
      background: var(--tile-2);
      container-type: inline-size;
    }
    .ins-xp__top {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 0.35rem 0.75rem;
    }
    .ins-xp__name {
      font-size: 0.98rem;
      font-weight: 750;
    }
    .ins-xp__arms {
      display: grid;
      gap: 0.6rem;
    }
    .ins-arm {
      display: grid;
      gap: 0.5rem;
      padding: 0.65rem;
      border: 1px solid var(--line);
      border-radius: 0.8rem;
      background: var(--tile);
    }
    .ins-arm__head {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 0.2rem 0.6rem;
    }
    .ins-arm__head b {
      font-weight: 750;
    }
    .lf-bar {
      height: 0.35rem;
    }
    @container (min-width: 40rem) {
      .ins-xp__arms {
        grid-template-columns: repeat(2, minmax(0, 1fr));
      }
    }
  `,
  template: `
    @let r = report();
    <section class="lf-tile ins-tile" aria-labelledby="ins-xp-title" data-ins-experiments>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-xp-title"><app-icon name="flask" />Experiments</h3>
        <span class="lf-chip" [class.lf-chip--ok]="r.enabled" [class.lf-chip--muted]="!r.enabled" data-ins-experiments-switch>
          {{ r.enabled ? 'Switched on' : 'Switched off' }}
        </span>
      </div>
      <p class="ins-lead" data-ins-experiments-answer>{{ lead() }}</p>

      @for (x of experiments(); track x.name) {
        <article class="ins-xp" [attr.data-ins-experiment]="x.name" [attr.data-ready]="x.ready" [attr.aria-labelledby]="'ins-xp-' + x.name">
          <div class="ins-xp__top">
            <h4 class="ins-xp__name" [id]="'ins-xp-' + x.name">{{ x.label }}</h4>
            <span class="lf-chip" [class.lf-chip--ok]="x.live" [class.lf-chip--muted]="!x.live">{{ x.state }}</span>
          </div>
          <p class="ins-meta" data-ins-experiment-ready>{{ x.readiness }}</p>
          @if (x.arms.length) {
            <div class="ins-xp__arms">
              @for (arm of x.arms; track arm.variant) {
                <div class="ins-arm" [attr.data-ins-arm]="arm.variant">
                  <div class="ins-arm__head">
                    <b>{{ arm.label }} <span class="ins-meta">· {{ arm.note }}</span></b>
                    <span class="ins-meta">{{ plural(arm.exposed, 'creator') }} shown</span>
                  </div>
                  <span class="lf-bar" aria-hidden="true"><span [style.width.%]="arm.progress"></span></span>
                  <span class="ins-meta">{{ arm.progressText }}</span>
                  <div class="ins-rates">
                    <div class="ins-rates__grid">
                      <app-ins-rate [rate]="arm.activation_24h" label="Used a module within 24 h" waiting="Nobody 24 h past exposure" />
                      <app-ins-rate [rate]="arm.retention_d7" label="Active on day 7" waiting="Nobody 8 days past exposure" />
                      <app-ins-rate [rate]="arm.conversion_d30" label="Paid within 30 days" waiting="Nobody 30 days past exposure" />
                    </div>
                  </div>
                </div>
              }
            </div>
          } @else {
            <p class="ins-empty"><app-icon name="info" /><span>No creator has been shown either version.</span></p>
          }
        </article>
      } @empty {
        <p class="ins-empty" data-ins-experiments-empty><app-icon name="info" /><span>No experiments are defined.</span></p>
      }

      <p class="ins-meta">
        Read-only{{ windowText() ? ' · ' + windowText() : '' }}. Dima never picks a winner: compare only when an experiment is ready, and read a
        difference as observed, not proven. Being assigned a version doesn't count; only creators actually shown it do.
      </p>
    </section>
  `,
})
export class InsightsExperimentsComponent {
  readonly report = input.required<ExperimentsReport>();

  readonly plural = plural;
  readonly windowText = computed(() => rangeLabel(this.report().window?.from, this.report().window?.to));

  readonly experiments = computed(() => {
    const on = this.report().enabled;
    return (this.report().experiments ?? []).map((x) => {
      const live = on && x.enabled && x.rollout_percent > 0;
      const state = !on ? 'Off (all experiments)' : !x.enabled ? 'Off' : `${formatNumber(x.rollout_percent)}% of new creators`;
      const arms = (x.arms ?? []).map((arm) => {
        const have = slowest(arm);
        const need = Math.max(1, x.minimum_per_arm);
        return {
          ...arm,
          ...(ARMS[arm.variant] ?? { label: arm.variant, note: '' }),
          progress: Math.min(100, (have / need) * 100),
          progressText: `${formatNumber(Math.min(have, need))} of ${formatNumber(need)} needed for the slowest result`,
        };
      });
      const readiness = x.ready
        ? `Ready to compare: every group has at least ${formatNumber(x.minimum_per_arm)} creators for every result.`
        : `Collecting: each group needs ${formatNumber(x.minimum_per_arm)} creators old enough for every result before comparing.`;
      return { name: x.name, label: experimentLabel(x.name), ready: x.ready, live, state, readiness, arms };
    });
  });

  readonly lead = computed(() => {
    const r = this.report();
    const xs = this.experiments();
    if (!r.enabled) return 'Experiments are switched off in the growth engine. Nobody is assigned or shown a variant, and nothing can be switched on from here.';
    const live = xs.filter((x) => x.live).length;
    if (!live) return `No experiment is running. ${xs.length ? 'Rollout is set in the growth engine, not here.' : ''}`.trim();
    const ready = xs.filter((x) => x.ready).length;
    return `${plural(live, 'experiment')} running, ${formatNumber(ready)} ready to compare.`;
  });
}
