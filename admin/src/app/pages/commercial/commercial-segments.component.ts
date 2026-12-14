import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { CommercialReport } from '../../services/growth-api.service';
import { formatNumber } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';

type Segments = CommercialReport['segments'];
type SegmentKey = keyof Segments;

interface SegmentDef {
  key: SegmentKey;
  label: string;
  /** How the group is defined; `{days}` becomes the window length. */
  hint: string;
  icon: string;
  tone?: 'warn' | 'gold';
}

/** Grouped by what the owner does next: keep payers, turn engaged free users into payers, win back. */
const GROUPS: Array<{ id: string; title: string; items: SegmentDef[] }> = [
  {
    id: 'paying',
    title: 'Paying',
    items: [
      { key: 'paying', label: 'Paying', hint: 'Active paid subscription in the records on hand', icon: 'dollar', tone: 'gold' },
      { key: 'frequent_buyers', label: 'Frequent pack buyers', hint: '2 or more paid pack orders in this window', icon: 'credits', tone: 'gold' },
    ],
  },
  {
    id: 'free',
    title: 'Free',
    items: [
      { key: 'engaged_free', label: 'Engaged on Free', hint: 'Latest known plan is Free, used 3 or more features', icon: 'sparkles' },
      { key: 'active_free', label: 'Active on Free', hint: 'Latest known plan is Free, used a feature or went live with the bot on (includes Engaged on Free)', icon: 'user' },
    ],
  },
  {
    id: 'movement',
    title: 'Coming and going',
    items: [
      { key: 'new_exploring', label: 'New and exploring', hint: 'Any plan, first observed use in this window, one feature so far', icon: 'plus' },
      { key: 'returning', label: 'Returning', hint: 'Active now and before the previous {days} days, but not during them', icon: 'history' },
      { key: 'at_risk', label: 'At risk', hint: 'Active in the previous {days} days, not in this window', icon: 'alert', tone: 'warn' },
    ],
  },
];

/** Aggregate creator groups. They overlap, so they never add up to a total and show no shares. */
@Component({
  selector: 'app-commercial-segments',
  template: `
    <section class="lf-tile lf-tile--flush cmg" aria-labelledby="cm-segments-h" data-cm-segments>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="cm-segments-h" tabindex="-1"><app-icon name="users" />Creator groups</h2>
      </div>
      <p class="lf-note cmg-pad">
        Counts of creators, never names. A creator can be in several groups, so they don't add up. Active means a feature use (live or offline) or a
        live stream seen with the bot on; feature counts need real uses. Free groups count only creators whose plan was recorded as Free; creators with
        no known plan are left out.
      </p>
      @for (group of groups(); track group.id) {
        <h3 class="cmg-h3" [id]="'cm-seg-' + group.id">{{ group.title }}</h3>
        <ul class="lf-rows" [attr.aria-labelledby]="'cm-seg-' + group.id">
          @for (item of group.items; track item.key) {
            <li class="lf-row cmg-row" [class.lf-row--attention]="item.tone === 'warn' && item.value > 0" [attr.data-cm-segment]="item.key">
              <app-icon class="cmg-icon" [class.cmg-icon--gold]="item.tone === 'gold'" [class.cmg-icon--warn]="item.tone === 'warn'" [name]="item.icon" />
              <span class="lf-row__main">
                <span class="lf-row__title">{{ item.label }}</span>
                <span class="lf-row__meta">{{ item.text }}</span>
              </span>
              <span class="lf-row__value">{{ num(item.value) }}</span>
            </li>
          }
        </ul>
      }
    </section>
  `,
  styleUrl: './commercial-segments.component.css',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
})
export class CommercialSegmentsComponent {
  readonly segments = input.required<Segments>();
  readonly days = input.required<number>();

  readonly groups = computed(() => {
    const segments = this.segments();
    const days = String(this.days());
    return GROUPS.map((group) => ({
      ...group,
      items: group.items.map((item) => ({
        ...item,
        value: segments[item.key] ?? 0,
        text: item.hint.replace('{days}', days),
      })),
    }));
  });

  readonly num = formatNumber;
}
