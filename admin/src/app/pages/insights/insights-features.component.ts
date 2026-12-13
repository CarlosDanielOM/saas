import { ChangeDetectionStrategy, Component, computed, input, linkedSignal, output, untracked } from '@angular/core';
import type { FeatureInsight, Rate } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { moduleLabel } from '../growth/growth-model';
import { MIN_SAMPLE } from './insights-model';
import { InsightsRateComponent } from './insights-rate.component';

const SHOWN = 6;

/** A request from the page to show one module's row, even below the first six. `n` makes repeats new. */
export interface FeatureReveal {
  module: string;
  n: number;
}

/**
 * Per module, for creators who signed up in the period: how often it was the first or second module,
 * set up but never run, dropped within 7 days, and followed by a first payment within 7 days.
 */
/** Set up but never ran, as a rate over the creators who set it up ("Not yet" when nobody did). */
const unusedRate = (f: FeatureInsight): Rate => ({
  eligible: f.configured,
  converted: f.never_used,
  rate: f.configured > 0 ? f.never_used / f.configured : null,
});

@Component({
  selector: 'app-ins-features',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, InsightsRateComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .ins-ft {
      display: grid;
      margin: 0;
      padding: 0;
      list-style: none;
      container-type: inline-size;
    }
    .ins-ft__row {
      display: grid;
      gap: 0.5rem;
      padding: 0.8rem 0;
      border-top: 1px solid var(--line);
    }
    .ins-ft__top {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 0.2rem 0.75rem;
    }
    .ins-ft__name {
      font-weight: 750;
    }
    .ins-ft__top .ins-meta {
      flex-basis: 100%;
    }
    .ins-ft__used {
      font-weight: 800;
      font-variant-numeric: tabular-nums;
    }
    @container (min-width: 46rem) {
      .ins-ft__row {
        grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr);
        align-items: center;
        column-gap: 1rem;
      }
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-ft-title" data-ins-features>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-ft-title"><app-icon name="sparkles" />Which modules stick</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="ins-lead" data-ins-features-answer>{{ lead() }}</p>

      @if (rows().length) {
        <ul class="ins-ft" aria-label="Modules used by new creators">
          @for (f of visible(); track f.module) {
            <li class="ins-ft__row" [id]="'ins-feature-' + f.module" tabindex="-1" [attr.data-ins-feature]="f.module">
              <div class="ins-ft__top">
                <span class="ins-ft__name">{{ f.label }}</span>
                <span class="ins-ft__used">{{ plural(f.used, 'creator') }}</span>
                <span class="ins-meta">First module for {{ num(f.first) }} · second for {{ num(f.second) }} · set up by {{ num(f.configured) }}</span>
              </div>
              <div class="ins-rates">
                <div class="ins-rates__grid">
                  <app-ins-rate
                    [rate]="f.unused"
                    [warn]="f.never_used > 0 && f.configured >= minimum"
                    label="Set up, never ran"
                    waiting="Nobody set it up"
                    data-ins-never-used
                  />
                  <app-ins-rate [rate]="f.abandoned" label="Not used again in 7 days" waiting="No first use 7+ days before the end" />
                  <app-ins-rate [rate]="f.paid" label="Paid within 7 days" waiting="Nobody eligible yet" />
                </div>
              </div>
            </li>
          }
        </ul>
        @if (rows().length > shown) {
          <button type="button" class="lf-btn lf-btn--sm ins-toggle" (click)="all.set(!all())" [attr.aria-expanded]="all()" data-ins-features-more>
            {{ all() ? 'Show fewer' : 'Show all ' + rows().length + ' modules' }}
          </button>
        }
        <button type="button" class="lf-btn lf-btn--sm ins-toggle" (click)="retention.emit()" data-ins-features-retention>
          Return by first module<app-icon name="chevron" />
        </button>
      } @else {
        <p class="ins-empty" data-ins-features-empty><app-icon name="info" /><span>No creator who signed up in this period has used a module yet.</span></p>
      }

      <details class="lf-more ins-how">
        <summary>How modules count<app-icon name="down" /></summary>
        <div class="lf-more__body ins-meta">
          <ul>
            <li><b>Set up, never ran:</b> saved a setting for the module, but no matching use followed on the same channel.</li>
            <li><b>Not used again in 7 days:</b> no further use of the same module on a later UTC date within 7 days of the first use. Only first uses at least 7 days before the report end count.</li>
            <li><b>Paid within 7 days:</b> a first observed subscription payment within 7 days of the first use, among creators with no earlier one. It doesn't show the module caused it.</li>
          </ul>
        </div>
      </details>
    </section>
  `,
})
export class InsightsFeaturesComponent {
  readonly features = input.required<FeatureInsight[]>();
  readonly periodChip = input('Last 30 days');
  /** Asks the page to show retention grouped by first module. */
  readonly retention = output<void>();
  /** Expands the list when the module asked for sits below the first six (from "See evidence"). */
  readonly reveal = input<FeatureReveal | null>(null);

  readonly num = formatNumber;
  readonly plural = plural;
  readonly shown = SHOWN;
  readonly minimum = MIN_SAMPLE;

  readonly rows = computed(() =>
    [...this.features()]
      .filter((f) => f.used > 0 || f.configured > 0)
      .sort((a, b) => b.used - a.used || b.configured - a.configured || a.module.localeCompare(b.module))
      .map((f) => ({ ...f, label: moduleLabel(f.module), unused: unusedRate(f) })),
  );
  /** Each reveal request opens the full list when its row is hidden; Show fewer still works afterwards. */
  readonly all = linkedSignal<FeatureReveal | null, boolean>({
    source: this.reveal,
    computation: (reveal, previous) => {
      const was = previous?.value ?? false;
      if (!reveal) return was;
      return was || untracked(() => this.rows().findIndex((f) => f.module === reveal.module)) >= SHOWN;
    },
  });
  readonly visible = computed(() => (this.all() ? this.rows() : this.rows().slice(0, SHOWN)));

  readonly lead = computed(() => {
    const rows = this.rows();
    if (!rows.length) return 'Module adoption appears here once new creators start using the bot.';
    const first = [...rows].sort((a, b) => b.first - a.first)[0];
    const parts = [`${rows.length === 1 ? '1 module' : `${rows.length} modules`} used or set up by new creators.`];
    if (first.first > 0) parts.push(`${first.label} is the most common first module (${plural(first.first, 'creator')}).`);
    return parts.join(' ');
  });
}
