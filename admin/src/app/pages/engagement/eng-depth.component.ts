import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import type { EngagementDays, EngagementReport } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { barWidth, shareOf } from '../growth/growth-model';
import { DEPTH } from './engagement-model';
import { creatorsParams } from '../creators/creators-links';

/**
 * "How many modules do creators use while live?": creators seen in streams by distinct modules used in those
 * streams, from none (bot on, off or unknown) to 6 or more. Only uses linked to a stream count.
 */
@Component({
  selector: 'app-eng-depth',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, RouterLink],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .lf-bars__row.is-quiet .lf-bar > span {
      background: var(--line-strong);
    }
    .lf-bars__row.is-mine {
      background: var(--accent-soft);
    }
  `,
  template: `
    <section class="lf-tile lf-tile--flush eg-tile eg-tile--flush" aria-labelledby="eg-depth-title" data-eng-depth>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-depth-title"><app-icon name="sparkles" />Modules used while live</h2>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="eg-pad eg-lead">{{ lead() }}</p>
      @if (total()) {
        <ul class="lf-bars" [attr.aria-label]="creator() ? 'This creator by modules used in streams' : 'Creators seen live, by modules used in streams'">
          @for (row of rows(); track row.key) {
            <li class="lf-bars__row" [class.is-quiet]="row.key === 'quiet'" [class.is-mine]="creator() && row.count > 0" [attr.data-eng-band]="row.key">
              <span class="lf-bars__name">{{ row.label }}<small>{{ row.range }}</small></span>
              @if (row.link) {
                <a
                  class="lf-bars__value lf-drill"
                  routerLink="/creators"
                  [queryParams]="row.link"
                  [attr.data-creators-link]="'live-band:' + row.key"
                  >{{ num(row.count) }}<small>{{ row.share }}</small
                  ><span class="sr-only">{{ row.count === 1 ? 'creator' : 'creators' }} with {{ row.range }} used while live. Show them</span></a
                >
              } @else {
                <span class="lf-bars__value">
                  @if (creator()) {
                    {{ row.count ? 'This creator' : '—' }}
                  } @else {
                    {{ num(row.count) }}<small>{{ row.share }}</small>
                  }
                </span>
              }
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
            </li>
          }
        </ul>
      }
      <p class="eg-pad eg-meta">
        Counts distinct modules used inside streams. "No module yet" includes streams whose bot status is unknown. Uses outside a stream don't
        count here, but they still make a creator active.
      </p>
    </section>
  `,
})
export class EngDepthComponent {
  readonly depth = input.required<EngagementReport['depth']>();
  readonly creator = input(false);
  readonly periodChip = input.required<string>();
  /** The period, on the everyone view: each band links to its creators. */
  readonly drill = input<EngagementDays | null>(null);

  readonly num = formatNumber;

  readonly total = computed(() => DEPTH.reduce((sum, band) => sum + this.depth()[band.key], 0));

  readonly rows = computed(() => {
    const total = this.total();
    return DEPTH.map((band) => {
      const count = this.depth()[band.key];
      const days = this.drill();
      const link = days && !this.creator() && count > 0 ? creatorsParams({ days, band: band.key, live: true }) : null;
      return { ...band, count, share: shareOf(count, total), width: barWidth(count, total), link };
    });
  });

  readonly lead = computed(() => {
    const d = this.depth();
    const total = this.total();
    if (!total) return this.creator() ? 'No eligible stream observations for this creator yet, so there is no depth to show.' : 'Nobody was seen live in this period yet.';
    if (this.creator()) {
      const band = DEPTH.find((item) => d[item.key] > 0);
      return band?.key === 'quiet'
        ? 'This creator was seen live but used no module during those streams.'
        : `This creator used ${band?.range ?? 'some modules'} during their streams.`;
    }
    const multi = d.adopting + d.integrated + d.power;
    const quiet = d.quiet ? ` ${plural(d.quiet, 'creator')} used none yet.` : '';
    if (!multi) return `${d.exploring ? `${plural(d.exploring, 'creator')} used one module live; nobody used two or more yet.` : `No creator used a module during a stream yet.`}${quiet}`;
    return `${formatNumber(multi)} of ${plural(total, 'creator')} seen live used two or more modules in their streams (${shareOf(multi, total)}).${quiet}`;
  });
}
