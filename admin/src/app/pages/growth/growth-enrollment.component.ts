import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { type SummaryView, barWidth, platformLabel, shareOf } from './growth-model';
import { GrowthCheckpointsComponent, type Checkpoint } from './growth-checkpoints.component';

interface Milestone {
  key: string;
  label: string;
  count: number;
  note: string;
  width: number;
}

/**
 * The enrollment path for people who signed up in the period: anonymous steps first, then the signup
 * cohort through broadcaster authorization, first set-up and first successful use, then dashboard returns.
 */
@Component({
  selector: 'app-growth-enrollment',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, GrowthCheckpointsComponent],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-path {
      display: grid;
      margin: 0;
      padding: 0;
      list-style: none;
      counter-reset: gr-step;
    }
    .gr-path li {
      position: relative;
      display: grid;
      grid-template-columns: 1.6rem minmax(0, 1fr) auto;
      gap: 0.15rem 0.65rem;
      align-items: center;
      padding: 0.55rem 0;
      counter-increment: gr-step;
    }
    .gr-path li::before {
      content: counter(gr-step);
      display: grid;
      place-items: center;
      width: 1.6rem;
      height: 1.6rem;
      border-radius: 999px;
      background: var(--accent-soft);
      color: var(--accent);
      font-size: 0.75rem;
      font-weight: 800;
    }
    .gr-path li.is-cohort::before {
      background: var(--accent-solid);
      color: #fff;
    }
    .gr-path li + li::after {
      content: '';
      position: absolute;
      top: -0.9rem;
      left: calc(0.8rem - 1px);
      width: 2px;
      height: 1.45rem;
      background: var(--line-strong);
    }
    .gr-path__label {
      font-size: 0.88rem;
      font-weight: 700;
    }
    .gr-path__label small {
      display: block;
      color: var(--muted);
      font-size: 0.74rem;
      font-weight: 500;
    }
    .gr-path__value {
      font-weight: 800;
      font-variant-numeric: tabular-nums;
    }
    .gr-path .lf-bar {
      grid-column: 2 / -1;
      height: 0.3rem;
    }
    .gr-cohort-start {
      margin-top: 0.4rem;
      padding-top: 0.5rem;
      border-top: 1px dashed var(--line-strong);
    }
    .gr-returns {
      display: grid;
      gap: 0.6rem;
      padding-top: 0.85rem;
      border-top: 1px solid var(--line);
    }
    .gr-returns h4 {
      font-size: 0.9rem;
      font-weight: 750;
    }
  `,
  template: `
    <section class="lf-tile gr-tile" aria-labelledby="gr-enroll-title" data-growth-enrollment>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-enroll-title"><app-icon name="user" />Getting started</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="gr-lead" data-growth-enrollment-answer>{{ answer() }}</p>

      <ol class="gr-path" aria-label="Enrollment steps">
        @for (m of milestones(); track m.key; let i = $index) {
          <li [class.is-cohort]="i >= 2" [class.gr-cohort-start]="i === 2" [attr.data-growth-milestone]="m.key">
            <span class="gr-path__label">{{ m.label }}<small>{{ m.note }}</small></span>
            <span class="gr-path__value">{{ num(m.count) }}</span>
            <span class="lf-bar" aria-hidden="true"><span [style.width.%]="m.width"></span></span>
          </li>
        }
      </ol>

      @if (platforms().length) {
        <ul class="gr-chips" aria-label="Broadcaster accounts these signups connected">
          @for (p of platforms(); track p.key) {
            <li class="lf-chip lf-chip--muted" [attr.data-growth-platform]="p.key">{{ p.text }}</li>
          }
        </ul>
      }

      <div class="gr-returns" data-growth-dashboard-returns>
        <h4>Came back to the dashboard</h4>
        <app-growth-checkpoints [checkpoints]="returns()" label="Dashboard returns after signup" />
        <p class="gr-meta">
          A return is a dashboard visit 7 or 30 days after signup (a 24-hour window). Creators whose window hasn't ended yet are still waiting.
          This differs from usage retention above, which needs a real module use.
        </p>
      </div>
    </section>
  `,
})
export class GrowthEnrollmentComponent {
  readonly summary = input.required<SummaryView>();
  readonly periodChip = input('30 days');

  readonly num = formatNumber;

  readonly milestones = computed<Milestone[]>(() => {
    const e = this.summary().enrollment;
    const top = Math.max(1, e.visitors, e.registration_starts, e.signups);
    const ofSignups = (n: number) => (e.signups ? `${shareOf(n, e.signups)} of signups` : 'of signups');
    return [
      { key: 'visitors', label: 'Visited the site', count: e.visitors, note: 'Anonymous browsers' },
      {
        key: 'starts',
        label: 'Started Twitch sign-up',
        count: e.registration_starts,
        note: `${formatNumber(e.visitors_started)} after a tracked visit`,
      },
      {
        key: 'signups',
        label: 'Signed up',
        count: e.signups,
        note: `First signup in this period · ${formatNumber(e.signups_after_start)} after a tracked start`,
      },
      { key: 'authorized', label: 'Connected as broadcaster', count: e.authorized_creators, note: ofSignups(e.authorized_creators) },
      { key: 'configured', label: 'Set up a feature', count: e.first_configuration_creators, note: ofSignups(e.first_configuration_creators) },
      { key: 'executed', label: 'First successful use', count: e.first_execution_creators, note: ofSignups(e.first_execution_creators) },
    ].map((m) => ({ ...m, width: barWidth(m.count, top) }));
  });

  readonly platforms = computed(() =>
    Object.entries(this.summary().enrollment.broadcasters)
      .filter(([, counts]) => counts.accounts > 0 || counts.creators > 0)
      .map(([key, counts]) => ({
        key,
        text: `${platformLabel(key)}: ${plural(counts.accounts, 'account')}, ${plural(counts.creators, 'creator')}`,
      })),
  );

  readonly returns = computed<Checkpoint[]>(() => {
    const e = this.summary().enrollment;
    return [
      { key: 'd7', label: 'Day 7', window: e.d7 },
      { key: 'd30', label: 'Day 30', window: e.d30 },
    ];
  });

  readonly answer = computed(() => {
    const e = this.summary().enrollment;
    if (!e.signups) {
      return e.visitors || e.registration_starts
        ? `No new signups in this period yet, from ${plural(e.visitors, 'visitor')} and ${plural(e.registration_starts, 'started sign-up')}.`
        : 'No visits, sign-up starts or signups recorded in this period.';
    }
    const executed = e.first_execution_creators;
    return `${plural(e.signups, 'new signup')}; ${executed ? `${formatNumber(executed)} reached a first successful use (${shareOf(executed, e.signups)})` : 'none has reached a first successful use yet'}.`;
  });
}
