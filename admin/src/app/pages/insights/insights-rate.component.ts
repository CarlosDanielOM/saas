import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { Rate } from '../../services/growth-api.service';
import { MIN_SAMPLE, ofText, rateText } from './insights-model';

/**
 * One labelled rate: "Within 24 h · 42% · 10 of 24". Nobody eligible yet reads "Not yet"; fewer than
 * MIN_SAMPLE eligible creators is marked "small sample" so a lucky 3 of 4 isn't read as a trend.
 *
 * Put rates in `.ins-rates > .ins-rates__grid` (insights-shared.css): a narrow container shows each rate
 * as one compact row (label left, value right), and from 17rem, where three cards get at least ~85px
 * each, they sit side by side as cards.
 */
@Component({
  selector: 'app-ins-rate',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: { class: 'ins-rate', '[class.is-empty]': 'empty()', '[class.is-few]': 'few()', '[class.is-warn]': 'warn() && !empty()' },
  styles: `
    :host {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: baseline;
      gap: 0.05rem 0.6rem;
      min-width: 0;
      padding: 0.45rem 0.65rem;
      border: 1px solid var(--line);
      border-radius: 0.7rem;
      background: var(--tile-2);
    }
    :host(.is-empty) {
      border-style: dashed;
      background: transparent;
    }
    .l {
      color: var(--muted);
      font-size: 0.78rem;
      font-weight: 700;
      line-height: 1.3;
    }
    .v {
      grid-row: span 2;
      align-self: center;
      font-size: 1.05rem;
      font-weight: 800;
      letter-spacing: -0.02em;
      font-variant-numeric: tabular-nums;
      text-align: right;
      white-space: nowrap;
    }
    :host(.is-empty) .v {
      color: var(--muted);
      font-size: 0.9rem;
    }
    :host(.is-warn) .v {
      color: var(--warn);
    }
    .n {
      color: var(--muted);
      font-size: 0.74rem;
      line-height: 1.3;
      font-variant-numeric: tabular-nums;
      overflow-wrap: anywhere;
    }
    .few {
      color: var(--warn);
      font-weight: 700;
    }
    @container ins-rates (min-width: 17rem) {
      :host {
        grid-template-columns: minmax(0, 1fr);
        align-content: start;
        align-items: start;
        gap: 0.1rem;
        padding: 0.5rem 0.6rem;
      }
      .l {
        font-size: 0.7rem;
        line-height: 1.25;
      }
      .v {
        grid-row: auto;
        align-self: start;
        text-align: left;
        white-space: normal;
        overflow-wrap: anywhere;
      }
      :host(.is-empty) .v {
        font-size: 1.05rem;
      }
      .n {
        font-size: 0.72rem;
      }
    }
  `,
  template: `
    <span class="l">{{ label() }}</span>
    <span class="v">{{ value() }}</span>
    <span class="n"
      >{{ note() }}
      @if (few()) {
        <span class="few">· small sample</span>
      }
    </span>
  `,
})
export class InsightsRateComponent {
  readonly rate = input.required<Rate>();
  readonly label = input('');
  /** What "eligible" means here, for the empty note: "none old enough yet". */
  readonly waiting = input('None old enough yet');
  /** Colours the value as a warning (only when somebody is measured). */
  readonly warn = input(false);

  readonly empty = computed(() => !(this.rate().eligible > 0));
  readonly few = computed(() => !this.empty() && this.rate().eligible < MIN_SAMPLE);
  readonly value = computed(() => (this.empty() ? 'Not yet' : rateText(this.rate())));
  readonly note = computed(() => (this.empty() ? this.waiting() : ofText(this.rate())));
}
