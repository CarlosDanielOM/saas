import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { InsightStage } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { barWidth, formatSeconds } from '../growth/growth-model';
import { STAGES, STAGE_ORDER, share } from './insights-model';
import { InsightsRateComponent } from './insights-rate.component';

const GROUP_OF: Record<string, string> = { 'first visit': 'From the first visit', signup: 'From signup', 'first use': 'From the first module use' };

/**
 * Six onboarding steps, each with how many got there so far, how fast (median and 90th percentile) and
 * the share of mature creators who got there within 1 hour, 24 hours and 7 days.
 */
@Component({
  selector: 'app-ins-funnel',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, InsightsRateComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .ins-fn {
      display: grid;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .ins-fn__group {
      padding: 0.75rem 0 0.35rem;
    }
    .ins-fn__group:first-child {
      padding-top: 0;
    }
    .ins-fn__row {
      display: grid;
      grid-template-columns: auto minmax(0, 1fr);
      gap: 0.35rem 0.7rem;
      padding: 0.75rem 0;
      border-top: 1px solid var(--line);
    }
    .ins-fn__num {
      display: grid;
      place-items: center;
      width: 1.6rem;
      height: 1.6rem;
      border-radius: 999px;
      background: var(--accent-soft);
      color: var(--accent);
      font-size: 0.78rem;
      font-weight: 800;
    }
    .ins-fn__body {
      display: grid;
      gap: 0.45rem;
      min-width: 0;
    }
    .ins-fn__top {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 0.2rem 0.75rem;
    }
    .ins-fn__name {
      font-weight: 750;
    }
    .ins-fn__count {
      font-weight: 800;
      font-variant-numeric: tabular-nums;
    }
    .ins-fn__count small {
      color: var(--muted);
      font-size: 0.76rem;
      font-weight: 650;
    }
    .lf-bar {
      height: 0.35rem;
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-fn-title" data-ins-funnel>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-fn-title"><app-icon name="list" />Where new creators get stuck</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="ins-lead" data-ins-funnel-answer>{{ lead() }}</p>

      @if (rows().length) {
        <ol class="ins-fn" aria-label="Onboarding steps">
          @for (row of rows(); track row.stage) {
            @if (row.group) {
              <li class="ins-fn__group" aria-hidden="true"><p class="ins-sub">{{ row.group }}</p></li>
            }
            <li class="ins-fn__row" [id]="'ins-stage-' + row.stage" tabindex="-1" [attr.data-ins-stage]="row.stage">
              <span class="ins-fn__num" aria-hidden="true">{{ row.n }}</span>
              <div class="ins-fn__body">
                <div class="ins-fn__top">
                  <span class="ins-fn__name">{{ row.label }}</span>
                  <span class="ins-fn__count">{{ num(row.completed) }} <small>of {{ plural(row.base, row.baseOne, row.baseMany) }} · {{ row.share }}</small></span>
                </div>
                <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
                <p class="ins-meta">{{ row.speed }}</p>
                <div class="ins-rates">
                  <div class="ins-rates__grid">
                    <app-ins-rate [rate]="row.h1" label="Within 1 hour" />
                    <app-ins-rate [rate]="row.h24" label="Within 24 hours" />
                    <app-ins-rate [rate]="row.d7" label="Within 7 days" />
                  </div>
                </div>
              </div>
            </li>
          }
        </ol>
      } @else {
        <p class="ins-empty"><app-icon name="info" /><span>No onboarding steps were reported for this period.</span></p>
      }

      <details class="lf-more ins-how">
        <summary>How the steps count<app-icon name="down" /></summary>
        <div class="lf-more__body ins-meta">
          <ul>
            @for (key of order; track key) {
              <li><b>{{ info[key].label }}:</b> {{ info[key].about }}</li>
            }
            <li>"Of" counts everyone who got there by the report end. The 1 hour, 24 hours and 7 days rates only count creators whose clock has run that long, and a step counts only when reached strictly within it.</li>
          </ul>
        </div>
      </details>
    </section>
  `,
})
export class InsightsFunnelComponent {
  readonly stages = input.required<InsightStage[]>();
  readonly signups = input(0);
  readonly periodChip = input('Last 30 days');

  readonly num = formatNumber;
  readonly plural = plural;
  readonly info = STAGES;
  readonly order = STAGE_ORDER;

  readonly rows = computed(() => {
    const byKey = new Map(this.stages().map((s) => [s.stage, s]));
    let previous = '';
    return STAGE_ORDER.filter((key) => byKey.has(key)).map((key, index) => {
      const s = byKey.get(key)!;
      const info = STAGES[key];
      const group = info.from !== previous ? GROUP_OF[info.from] : '';
      previous = info.from;
      const speed =
        s.median_seconds === null
          ? `No one has reached this step yet, so there is no time to show.`
          : `Half got there within ${formatSeconds(s.median_seconds)} of their ${info.from}${s.p90_seconds !== null ? `, 9 in 10 within ${formatSeconds(s.p90_seconds)}` : ''}.`;
      const [baseOne, baseMany] = info.base === 'visitors' ? ['visitor', 'visitors'] : info.base === 'signups' ? ['signup', 'signups'] : ['first-time user', 'first-time users'];
      return { ...s, n: index + 1, label: info.label, group, speed, baseOne, baseMany, share: share(s.completed, s.base), width: barWidth(s.completed, s.base) };
    });
  });

  readonly lead = computed(() => {
    const byKey = new Map(this.stages().map((s) => [s.stage, s]));
    const signups = this.signups();
    if (!signups) return 'No one signed up in this period, so there is no onboarding to follow yet.';
    const steps = (['authorization', 'configuration', 'activation'] as const)
      .map((key) => byKey.get(key))
      .filter((s) => !!s)
      .map((s) => `${formatNumber(s!.completed)} ${STAGES[s!.stage].verb}`);
    return `Of ${plural(signups, 'signup')} in this period: ${steps.join(', ')} so far.`;
  });
}
