import { ChangeDetectionStrategy, Component, computed, input, signal } from '@angular/core';
import type { InsightsReport } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { barWidth, moduleLabel } from '../growth/growth-model';
import { share } from './insights-model';

const SHOWN = 6;

/** First module → second module paths for creators who signed up in the period. */
@Component({
  selector: 'app-ins-journeys',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .lf-bars__row {
      padding-inline: 0;
    }
    .ins-jr__path {
      display: inline-flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 0.1rem 0.35rem;
    }
    .ins-jr__path app-icon {
      width: 0.95rem;
      height: 0.95rem;
      color: var(--muted);
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-jr-title" data-ins-journeys>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-jr-title"><app-icon name="arrow" />What they try next</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="ins-lead">{{ lead() }}</p>
      @if (rows().length) {
        <ul class="lf-bars" aria-label="First module, then second module">
          @for (j of visible(); track j.key) {
            <li class="lf-bars__row" [attr.data-ins-journey]="j.key">
              <span class="lf-bars__name ins-jr__path"
                >{{ j.first }}<app-icon name="arrow" /><span class="sr-only">then</span>{{ j.second }}</span
              >
              <span class="lf-bars__value">{{ plural(j.creators, 'creator') }}<small>{{ j.share }}</small></span>
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="j.width"></span></span>
            </li>
          }
        </ul>
        @if (rows().length > shown) {
          <button type="button" class="lf-btn lf-btn--sm ins-toggle" (click)="all.set(!all())" [attr.aria-expanded]="all()" data-ins-journeys-more>
            {{ all() ? 'Show fewer' : 'Show all ' + rows().length + ' paths' }}
          </button>
        }
      } @else {
        <p class="ins-empty" data-ins-journeys-empty><app-icon name="info" /><span>Nobody who signed up in this period has tried a second module yet.</span></p>
      }
    </section>
  `,
})
export class InsightsJourneysComponent {
  readonly journeys = input.required<InsightsReport['journeys']>();
  readonly periodChip = input('Last 30 days');

  readonly plural = plural;
  readonly shown = SHOWN;
  readonly all = signal(false);

  private readonly total = computed(() => this.journeys().reduce((sum, j) => sum + j.creators, 0));
  readonly rows = computed(() => {
    const total = this.total();
    const top = Math.max(1, ...this.journeys().map((j) => j.creators));
    return [...this.journeys()]
      .filter((j) => j.creators > 0)
      .sort((a, b) => b.creators - a.creators || a.first.localeCompare(b.first))
      .map((j) => ({
        key: `${j.first}>${j.second}`,
        first: moduleLabel(j.first),
        second: moduleLabel(j.second),
        creators: j.creators,
        share: share(j.creators, total),
        width: barWidth(j.creators, top),
      }));
  });
  readonly visible = computed(() => (this.all() ? this.rows() : this.rows().slice(0, SHOWN)));

  readonly lead = computed(() => {
    const rows = this.rows();
    if (!rows.length) return 'Paths appear once new creators move on to a second module.';
    return `${plural(this.total(), 'creator')} tried a second module. The most common path is ${rows[0].first} → ${rows[0].second} (${formatNumber(rows[0].creators)}).`;
  });
}
