import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { BANDS, type EcosystemView, type Membership, barWidth, collectionDay, moduleLabel, previousPeriod, rate, shareOf } from './growth-model';

const PAIRS_FIRST = 5;

interface Row {
  key: string;
  label: string;
  sub: string;
  creators: number;
  share: string;
  width: number;
  kept: string;
}

/**
 * How deep creators go: the four breadth bands (1, 2–3, 4–5, 6+ modules) and the module pairs used
 * together, each with whether last period's members are still active.
 */
@Component({
  selector: 'app-growth-breadth',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-kept {
      grid-column: 1 / -1;
      color: var(--muted);
      font-size: 0.76rem;
    }
  `,
  template: `
    <section class="lf-tile lf-tile--flush gr-tile gr-tile--flush" aria-labelledby="gr-breadth-title" data-growth-breadth>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-breadth-title"><app-icon name="sparkles" />How deep they go</h3>
        <span class="lf-chip lf-chip--muted">30 days</span>
      </div>
      <p class="gr-pad gr-lead" data-growth-breadth-insight>{{ insight() }}</p>

      <h4 class="gr-subhead" id="gr-bands-title">Modules per creator</h4>
      <ul class="lf-bars" aria-labelledby="gr-bands-title">
        @for (row of bands(); track row.key) {
          <li class="lf-bars__row" [attr.data-growth-band]="row.key">
            <span class="lf-bars__name">{{ row.label }}<small>{{ row.sub }}</small></span>
            <span class="lf-bars__value">{{ num(row.creators) }}<small>{{ row.share }}</small></span>
            <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
            @if (row.kept) {
              <span class="gr-kept">{{ row.kept }}</span>
            }
          </li>
        }
      </ul>

      <h4 class="gr-subhead" id="gr-pairs-title">Used together</h4>
      @if (pairs().length) {
        <ul class="lf-bars" aria-labelledby="gr-pairs-title">
          @for (row of shownPairs(); track row.key) {
            <li class="lf-bars__row" [attr.data-growth-pair]="row.key">
              <span class="lf-bars__name">{{ row.label }}</span>
              <span class="lf-bars__value">{{ plural(row.creators, 'creator') }}<small>{{ row.share }} of active</small></span>
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
              @if (row.kept) {
                <span class="gr-kept">{{ row.kept }}</span>
              }
            </li>
          }
        </ul>
        @if (pairs().length > first) {
          <details class="lf-more" data-growth-more-pairs>
            <summary>{{ plural(pairs().length - first, 'more pair') }}<app-icon name="down" /></summary>
            <ul class="lf-bars">
              @for (row of pairs().slice(first); track row.key) {
                <li class="lf-bars__row">
                  <span class="lf-bars__name">{{ row.label }}</span>
                  <span class="lf-bars__value">{{ plural(row.creators, 'creator') }}</span>
                </li>
              }
            </ul>
          </details>
        }
      } @else {
        <div class="gr-pad">
          <p class="gr-empty"><app-icon name="info" /><span>No creator uses two modules together yet. Pairs show up once someone does.</span></p>
        </div>
      }
      <p class="gr-pad gr-meta">
        A creator counts in every pair they use, so pairs overlap.
        @if (compare() === 'none') {
          "Still active" compares with the 30 days before and starts on {{ firstCompare }}.
        } @else {
          "Still active" means last period's members used any module this period, even a different one.
        }
      </p>
    </section>
  `,
})
export class GrowthBreadthComponent {
  readonly eco = input.required<EcosystemView>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly first = PAIRS_FIRST;
  readonly firstCompare = collectionDay(30);
  readonly compare = computed(() => previousPeriod(this.eco().window));

  /** "2 of 3 from last period still active (67%)", or nothing to say before there is a last period. */
  private kept(m: Membership | undefined): string {
    if (!m || this.compare() === 'none') return '';
    if (!m.previous_creators) return 'Nobody here last period';
    return `${formatNumber(m.retained_creators)} of ${formatNumber(m.previous_creators)} from last period still active (${rate(m.rate)})`;
  }

  readonly bands = computed<Row[]>(() => {
    const e = this.eco();
    const known = new Set(BANDS.map((band) => band.key));
    const extra = Object.keys(e.bands).filter((key) => !known.has(key));
    return [...BANDS, ...extra.map((key) => ({ key, label: key, range: '' }))].map((band) => {
      const m = e.bands[band.key];
      const creators = m?.creators ?? 0;
      return {
        key: band.key,
        label: band.label,
        sub: band.range,
        creators,
        share: shareOf(creators, e.active_creators_30d),
        width: barWidth(creators, e.active_creators_30d),
        kept: this.kept(m),
      };
    });
  });

  readonly pairs = computed<Row[]>(() => {
    const e = this.eco();
    return e.pairs
      .filter((pair) => pair.creators > 0 || pair.previous_creators > 0)
      .map((pair) => ({
        key: pair.modules.join('+'),
        label: pair.modules.map(moduleLabel).join(' + '),
        sub: '',
        creators: pair.creators,
        share: shareOf(pair.creators, e.active_creators_30d),
        width: barWidth(pair.creators, e.active_creators_30d),
        kept: this.kept(pair),
      }))
      .sort((a, b) => b.creators - a.creators || a.label.localeCompare(b.label));
  });
  readonly shownPairs = computed(() => this.pairs().slice(0, PAIRS_FIRST));

  readonly insight = computed(() => {
    const e = this.eco();
    const active = e.active_creators_30d;
    if (!active) return 'Nobody is active yet, so there is no depth to show.';
    const multi = active - (e.bands['exploring']?.creators ?? 0);
    const top = this.pairs()[0];
    const pairText = top && top.creators ? ` The most common pair is ${top.label}.` : '';
    if (!multi) return `Every active creator uses a single module so far.${pairText}`;
    return `${plural(multi, 'creator')} of ${formatNumber(active)} use two or more modules (${shareOf(multi, active)}).${pairText}`;
  });
}
