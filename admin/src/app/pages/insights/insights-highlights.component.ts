import { ChangeDetectionStrategy, Component, computed, input, output, signal } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import type { Highlight } from './insights-highlights';
import { MIN_SAMPLE } from './insights-model';

export interface Evidence {
  target: string;
  cohort?: Highlight['cohort'];
}

const SHOWN = 4;
const ICONS = { warn: 'alert', good: 'ok', info: 'bulb' } as const;

/**
 * Actionable, sample-gated highlights. Each says what happened, the sample and period it rests on,
 * and links to its evidence. With too little data it says how far each gate is, not "no insights".
 */
@Component({
  selector: 'app-ins-highlights',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .ins-hl {
      display: grid;
      gap: 0.6rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .ins-hl__item {
      display: grid;
      grid-template-columns: auto minmax(0, 1fr);
      gap: 0.25rem 0.7rem;
      padding: 0.85rem 0.9rem;
      border: 1px solid var(--line);
      border-left: 3px solid var(--accent-line);
      border-radius: var(--radius-sm);
      background: var(--tile-2);
    }
    .ins-hl__item[data-tone='warn'] {
      border-left-color: var(--warn);
    }
    .ins-hl__item[data-tone='good'] {
      border-left-color: var(--ok);
    }
    .ins-hl__item > app-icon {
      grid-row: span 3;
      width: 1.15rem;
      height: 1.15rem;
      margin-top: 0.1rem;
      color: var(--accent);
    }
    [data-tone='warn'] > app-icon {
      color: var(--warn);
    }
    [data-tone='good'] > app-icon {
      color: var(--ok);
    }
    .ins-hl__title {
      font-size: 0.95rem;
      font-weight: 750;
      line-height: 1.35;
    }
    .ins-hl__detail {
      color: var(--muted);
      font-size: 0.85rem;
      line-height: 1.45;
    }
    .ins-hl__foot {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 0.35rem 0.75rem;
    }
    .ins-hl__sample {
      display: inline-flex;
      align-items: flex-start;
      gap: 0.3rem;
      color: var(--muted);
      font-size: 0.76rem;
      font-weight: 650;
      font-variant-numeric: tabular-nums;
    }
    .ins-hl__sample app-icon {
      width: 0.9rem;
      height: 0.9rem;
      margin-top: 0.05rem;
    }
    .ins-gates {
      display: grid;
      gap: 0.3rem;
      margin: 0.35rem 0 0;
      padding-left: 1.1rem;
    }
    @media (min-width: 960px) {
      .ins-hl {
        grid-template-columns: repeat(2, minmax(0, 1fr));
      }
    }
  `,
  template: `
    <section class="lf-tile ins-tile" aria-labelledby="ins-hl-title" data-ins-highlights>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="ins-hl-title"><app-icon name="bulb" />Highlights</h2>
        <span class="lf-chip lf-chip--muted">{{ minimum }}+ creators per side</span>
      </div>

      @if (items().length) {
        <ul class="ins-hl">
          @for (h of visible(); track h.kind) {
            <li class="ins-hl__item" [attr.data-tone]="h.tone" [attr.data-ins-highlight]="h.kind">
              <app-icon [name]="icons[h.tone]" />
              <p class="ins-hl__title">{{ h.title }}</p>
              @if (h.detail) {
                <p class="ins-hl__detail">{{ h.detail }}</p>
              }
              <div class="ins-hl__foot">
                <span class="ins-hl__sample" data-ins-sample><app-icon name="users" />{{ h.sample }}</span>
                <button type="button" class="lf-btn lf-btn--sm" (click)="evidence.emit({ target: h.target, cohort: h.cohort })" data-ins-evidence>
                  See evidence<app-icon name="chevron" />
                </button>
              </div>
            </li>
          }
        </ul>
        @if (items().length > shown) {
          <button type="button" class="lf-btn lf-btn--sm ins-toggle" (click)="all.set(!all())" [attr.aria-expanded]="all()" data-ins-highlights-more>
            {{ all() ? 'Show fewer' : 'Show ' + plural(items().length - shown, 'more highlight') }}
          </button>
        }
      } @else {
        <div class="ins-empty" data-ins-highlights-empty>
          <app-icon name="info" />
          <div>
            <strong>Not enough data for highlights yet</strong>
            <p>A highlight needs at least {{ minimum }} creators old enough to measure, on every side of a comparison. Right now:</p>
            <ul class="ins-gates">
              <li>{{ plural(signups(), 'signup') }} in this period</li>
              <li>{{ num(dayOld()) }} of them at least a day old, {{ num(weekOld()) }} at least 7 days old</li>
              <li>{{ plural(weeklyBase(), 'creator') }} active in the 7 days before, for week-to-week activity</li>
            </ul>
          </div>
        </div>
      }
      <p class="ins-meta">Highlights describe what Dima recorded. They show what happened together, not what caused it.</p>
    </section>
  `,
})
export class InsightsHighlightsComponent {
  readonly items = input.required<Highlight[]>();
  readonly signups = input(0);
  /** Signups whose first 24 hours, and first 7 days, have passed. */
  readonly dayOld = input(0);
  readonly weekOld = input(0);
  readonly weeklyBase = input(0);
  readonly evidence = output<Evidence>();

  readonly minimum = MIN_SAMPLE;
  readonly shown = SHOWN;
  readonly icons = ICONS;
  readonly num = formatNumber;
  readonly plural = plural;
  readonly all = signal(false);
  readonly visible = computed(() => (this.all() ? this.items() : this.items().slice(0, SHOWN)));
}
