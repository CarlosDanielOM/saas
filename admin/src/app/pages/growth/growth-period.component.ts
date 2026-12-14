import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { MODULES, type SummaryView, barWidth, moduleLabel, productAction } from './growth-model';

const ORDER = Object.keys(MODULES);
const ACTION_ORDER = ['command_saved', 'overlay_saved', 'voice_selected', 'editor_limit_reached'];

/**
 * Activity across the chosen period: active creators and channels, breadth, channels per module and
 * the owner actions saved in editors (product actions are separate from module uses).
 */
@Component({
  selector: 'app-growth-period',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-period {
      container-type: inline-size;
    }
    .gr-period__body {
      display: grid;
      gap: 1rem;
      align-items: start;
    }
    .gr-period .lf-stats {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
    @container (min-width: 50rem) {
      .gr-period__body {
        grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1fr);
        column-gap: 1.5rem;
      }
      .gr-period .lf-stats {
        grid-template-columns: minmax(0, 1fr);
      }
    }
    .gr-period .lf-stat__value {
      font-variant-numeric: normal;
    }
    .gr-sub {
      font-size: 0.9rem;
      font-weight: 750;
    }
    .gr-period .lf-bars__row {
      padding-inline: 0;
    }
    .gr-upsell {
      color: var(--gold);
      font-weight: 700;
    }
  `,
  template: `
    @let s = summary();
    <section class="lf-tile gr-tile gr-period" aria-labelledby="gr-period-title" data-growth-period>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-period-title"><app-icon name="chart" />Activity in this period</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>

      <div class="gr-period__body">
        <div class="lf-stats">
          <div class="lf-stat" data-growth-period-stat="creators">
            <span class="lf-stat__label">Active creators</span>
            <span class="lf-stat__value">{{ num(s.active_creators) }}</span>
            <span class="lf-stat__note">Used a module or went live with the bot on</span>
          </div>
          <div class="lf-stat" data-growth-period-stat="channels">
            <span class="lf-stat__label">Channels</span>
            <span class="lf-stat__value">{{ num(s.active_channels) }}</span>
            <span class="lf-stat__note">{{ num(s.authorized_channels) }} with the bot on</span>
          </div>
          <div class="lf-stat" data-growth-period-stat="breadth">
            <span class="lf-stat__label">3+ modules</span>
            <span class="lf-stat__value">{{ num(s.creators_3plus) }}</span>
            <span class="lf-stat__note">creators</span>
          </div>
        </div>

        <div class="gr-stack">
          <h4 class="gr-sub" id="gr-reach-title">Channels per module</h4>
          @if (reach().length) {
            <ul class="lf-bars" aria-labelledby="gr-reach-title">
              @for (row of reach(); track row.key) {
                <li class="lf-bars__row" [attr.data-growth-reach]="row.key">
                  <span class="lf-bars__name">{{ row.label }}</span>
                  <span class="lf-bars__value">{{ plural(row.channels, 'channel') }}</span>
                  <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
                </li>
              }
            </ul>
          } @else {
            <p class="gr-empty"><app-icon name="info" /><span>No module was used in this period.</span></p>
          }
        </div>

        <div class="gr-stack">
          <h4 class="gr-sub" id="gr-actions-title">Saved in editors</h4>
          @if (actions().length) {
            <ul class="lf-bars" aria-labelledby="gr-actions-title">
              @for (row of actions(); track row.key) {
                <li class="lf-bars__row" [attr.data-growth-product-action]="row.key">
                  <span class="lf-bars__name" [class.gr-upsell]="row.key === 'editor_limit_reached'">{{ row.label }}<small>{{ row.hint }}</small></span>
                  <span class="lf-bars__value">{{ plural(row.events, 'time') }}<small>{{ plural(row.creators, 'creator') }}</small></span>
                </li>
              }
            </ul>
          } @else {
            <p class="gr-empty"><app-icon name="info" /><span>No editor saves recorded in this period. Creators who turned product analytics off are never counted here.</span></p>
          }
        </div>
      </div>
      <p class="gr-meta" data-growth-samples>{{ samples() }}</p>
    </section>
  `,
})
export class GrowthPeriodComponent {
  readonly summary = input.required<SummaryView>();
  readonly periodChip = input('30 days');

  readonly num = formatNumber;
  readonly plural = plural;

  readonly reach = computed(() => {
    const entries = Object.entries(this.summary().modules).filter(([, channels]) => channels > 0);
    const top = Math.max(1, ...entries.map(([, channels]) => channels));
    return entries
      .sort(([a, x], [b, y]) => y - x || ORDER.indexOf(a) - ORDER.indexOf(b))
      .map(([key, channels]) => ({ key, label: moduleLabel(key), channels, width: barWidth(channels, top) }));
  });

  readonly actions = computed(() =>
    Object.entries(this.summary().product_actions)
      .filter(([, total]) => total.events > 0)
      .sort(([a], [b]) => (ACTION_ORDER.indexOf(a) + 1 || 99) - (ACTION_ORDER.indexOf(b) + 1 || 99))
      .map(([key, total]) => ({ key, ...productAction(key), events: total.events, creators: total.creators })),
  );

  /** What the numbers are built from, so a quiet period reads as "little data", not "no growth". */
  readonly samples = computed(() => {
    const sm = this.summary().samples;
    const events = sm?.events ?? 0;
    if (!events) return 'No events were recorded in this period.';
    const parts = [plural(sm.module_used_events ?? 0, 'module use event'), plural(sm.visit_events ?? 0, 'visit'), plural(sm.signup_events ?? 0, 'signup')];
    return `Built from ${plural(events, 'recorded event')}: ${parts.join(', ')}.`;
  });
}
