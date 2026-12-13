import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { type SummaryView, barWidth, shareOf, sourceLabel } from './growth-model';

const STEPS: Record<string, { label: string; unit: string }> = {
  visit: { label: 'Visited the site', unit: 'visitors' },
  signup: { label: 'Signed up after that visit', unit: 'creators' },
  activity: { label: 'Then used a module', unit: 'creators' },
};

/**
 * Where creators come from in the chosen period: the first-touch funnel (visit → signup → first use)
 * drawn as narrowing bars, then each source with its visitors, signups and activations.
 */
@Component({
  selector: 'app-growth-acquisition',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-funnel {
      display: grid;
      gap: 0.2rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .gr-step {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 0.3rem 0.75rem;
      align-items: baseline;
    }
    .gr-step__label {
      font-size: 0.88rem;
      font-weight: 700;
    }
    .gr-step__value {
      font-size: 1.15rem;
      font-weight: 800;
      font-variant-numeric: tabular-nums;
    }
    .gr-step__value small {
      color: var(--muted);
      font-size: 0.72rem;
      font-weight: 600;
      margin-left: 0.25rem;
    }
    .gr-step__bar {
      grid-column: 1 / -1;
      display: flex;
      justify-content: center;
      height: 1.6rem;
      border-radius: 6px;
      background: var(--tile-2);
    }
    .gr-step__bar > span {
      border-radius: 4px;
      background: var(--accent);
      opacity: var(--o, 1);
    }
    .gr-conv {
      display: flex;
      justify-content: center;
      padding: 0.15rem 0 0.35rem;
    }
    .gr-conv .lf-chip {
      min-height: 1.5rem;
      font-size: 0.72rem;
    }
  `,
  template: `
    @let s = summary();
    <section class="lf-tile lf-tile--flush gr-tile gr-tile--flush" aria-labelledby="gr-acq-funnel-title" data-growth-acquisition>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-acq-funnel-title"><app-icon name="filter" />Where creators come from</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>

      <div class="gr-pad gr-stack">
        @if (hasFunnel()) {
          <ol class="gr-funnel" aria-label="Signup funnel, first touch">
            @for (step of steps(); track step.key; let i = $index) {
              @if (i > 0) {
                <li class="gr-conv" aria-hidden="true"><span class="lf-chip lf-chip--accent">↓ {{ step.conversion }}</span></li>
              }
              <li class="gr-step" [attr.data-growth-funnel]="step.key">
                <span class="gr-step__label">{{ step.label }}</span>
                <span class="gr-step__value">{{ num(step.count) }}<small>{{ step.unit }}</small></span>
                <span class="gr-step__bar" aria-hidden="true"><span [style.width.%]="step.width" [style.--o]="step.opacity"></span></span>
                @if (i > 0) {
                  <span class="gr-sr">{{ step.conversion }} of the step before</span>
                }
              </li>
            }
          </ol>
        } @else {
          <p class="gr-empty" data-growth-funnel-empty>
            <app-icon name="info" />
            <span><strong>No site visits recorded in this period.</strong>Visits count only from browsers that allow analytics (no Do Not Track or GPC).</span>
          </p>
        }
        @if (s.attribution.unattributed_signups > 0) {
          <p class="gr-lead" data-growth-unattributed>
            {{ plural(s.attribution.unattributed_signups, 'more signup') }} had no tracked visit first, so
            {{ s.attribution.unattributed_signups === 1 ? "it isn't" : "they aren't" }} in the funnel.
          </p>
        }
        <p class="gr-meta">
          First touch: each signup goes to its earliest visit in the period. Visitors are anonymous browsers, so one person can count twice; the
          other steps count creators.
        </p>
      </div>

      <h4 class="gr-subhead" id="gr-sources-title">By source</h4>
      @if (sources().length) {
        <ul class="lf-bars" aria-labelledby="gr-sources-title">
          @for (row of sources(); track row.source) {
            <li class="lf-bars__row" [attr.data-growth-source]="row.source">
              <span class="lf-bars__name">{{ row.label }}<small>{{ row.sub }}</small></span>
              <span class="lf-bars__value">{{ plural(row.visitors, 'visitor') }}<small>{{ row.conversion }}</small></span>
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
            </li>
          }
        </ul>
      }
      @if (silent().length) {
        <details class="lf-more" data-growth-silent-sources>
          <summary>{{ plural(silent().length, 'source') }} with no visits<app-icon name="down" /></summary>
          <div class="lf-more__body">
            <div class="gr-chips">
              @for (name of silent(); track name) {
                <span class="lf-chip lf-chip--muted">{{ name }}</span>
              }
            </div>
          </div>
        </details>
      }
    </section>
  `,
})
export class GrowthAcquisitionComponent {
  readonly summary = input.required<SummaryView>();
  readonly periodChip = input('30 days');

  readonly num = formatNumber;
  readonly plural = plural;

  readonly steps = computed(() => {
    const funnel = this.summary().funnel;
    const top = Math.max(1, ...funnel.map((step) => step.count));
    return funnel.map((step, i) => {
      const known = STEPS[step.step];
      return {
        key: step.step,
        label: known?.label ?? step.step,
        unit: known?.unit ?? step.unit.replace(/_/g, ' '),
        count: step.count,
        width: barWidth(step.count, top),
        opacity: 1 - i * 0.18,
        conversion: i > 0 && funnel[i - 1].count > 0 ? shareOf(step.count, funnel[i - 1].count) : '—',
      };
    });
  });

  readonly hasFunnel = computed(() => this.steps().some((step) => step.count > 0));

  readonly sources = computed(() => {
    const rows = this.summary().acquisition.filter((row) => row.visitors > 0 || row.signups > 0);
    const top = Math.max(1, ...rows.map((row) => row.visitors));
    return rows.map((row) => ({
      source: row.source,
      label: sourceLabel(row.source),
      visitors: row.visitors,
      sub: `${plural(row.signups, 'signup')} · ${formatNumber(row.activated)} used a module`,
      conversion: row.visitors > 0 ? `${shareOf(row.signups, row.visitors)} signed up` : 'signups, no visits',
      width: barWidth(row.visitors, top),
    }));
  });

  readonly silent = computed(() =>
    this.summary()
      .acquisition.filter((row) => !row.visitors && !row.signups)
      .map((row) => sourceLabel(row.source)),
  );
}
