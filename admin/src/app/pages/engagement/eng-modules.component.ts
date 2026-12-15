import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import type { EngagementDays, EngagementReport } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { MODULES, barWidth, moduleLabel, shareOf } from '../growth/growth-model';
import { decimal } from './engagement-model';
import { creatorsParams } from '../creators/creators-links';

const ORDER = Object.keys(MODULES);
const rank = (key: string): number => {
  const index = ORDER.indexOf(key);
  return index < 0 ? ORDER.length : index;
};

/**
 * "Which modules do creators use while live?": every recognised module with the streams it appeared in, uses,
 * creators and uses per measured hour. Modules nobody used live fold into one line so the list stays short.
 */
@Component({
  selector: 'app-eng-modules',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, RouterLink],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .lf-bars__row > .lf-bar {
      margin-top: 0.15rem;
    }
    .eg-unused {
      color: var(--muted);
      font-size: 0.84rem;
      line-height: 1.5;
    }
  `,
  template: `
    <section class="lf-tile lf-tile--flush eg-tile eg-tile--flush" aria-labelledby="eg-mod-title" data-eng-modules>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-mod-title"><app-icon name="overview" />Modules in streams</h2>
        <span class="lf-chip lf-chip--muted">{{ plural(distinct(), 'module') }} used</span>
      </div>
      <p class="eg-pad eg-lead">{{ lead() }}</p>
      @if (rows().length) {
        <ul class="lf-bars" aria-label="Modules by streams they were used in">
          @for (row of rows(); track row.key) {
            <li class="lf-bars__row" [attr.data-eng-module]="row.key">
              <span class="lf-bars__name"
                >{{ row.label }}<small
                  >{{ row.detail }}
                  @if (row.link) {
                    ·
                    <a
                      class="lf-drill"
                      routerLink="/creators"
                      [queryParams]="row.link"
                      [attr.aria-label]="'See the ' + plural(row.creators, 'creator') + ' who used ' + row.label + ' while live'"
                      [attr.data-creators-link]="'live-module:' + row.key"
                      >{{ plural(row.creators, 'creator') }}</a
                    >
                  }
                </small></span
              >
              <span class="lf-bars__value">{{ plural(row.streams, 'stream') }}<small>{{ row.share }} of streams</small></span>
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
            </li>
          }
        </ul>
      }
      @if (unused().length) {
        <details class="lf-more" data-eng-modules-unused>
          <summary>{{ plural(unused().length, 'module') }} not used in a stream<app-icon name="down" /></summary>
          <p class="lf-more__body eg-unused">{{ unused().join(', ') }}</p>
        </details>
      }
    </section>
  `,
})
export class EngModulesComponent {
  readonly report = input.required<EngagementReport>();
  readonly creator = input(false);
  /** The period, on the everyone view: each module's creator count links to them. */
  readonly drill = input<EngagementDays | null>(null);

  readonly plural = plural;

  readonly all = computed(() => {
    const r = this.report();
    const streams = r.totals.streams;
    return Object.entries(r.modules).map(([key, m]) => {
      const days = this.drill();
      const link = days && !this.creator() && m.creators > 0 ? creatorsParams({ days, module: key, live: true }) : null;
      const parts = [plural(m.uses, 'use')];
      if (m.per_hour !== null) parts.push(`${decimal(m.per_hour)} per hour`);
      if (!this.creator() && !link) parts.push(plural(m.creators, 'creator'));
      return {
        key,
        link,
        creators: m.creators,
        label: moduleLabel(key),
        streams: m.streams,
        uses: m.uses,
        detail: parts.join(' · '),
        share: shareOf(m.streams, streams),
        width: barWidth(m.streams, streams),
      };
    });
  });

  readonly rows = computed(() =>
    this.all()
      .filter((row) => row.streams > 0 || row.uses > 0)
      .sort((a, b) => b.streams - a.streams || b.uses - a.uses || rank(a.key) - rank(b.key)),
  );

  readonly unused = computed(() =>
    this.all()
      .filter((row) => !row.streams && !row.uses)
      .sort((a, b) => rank(a.key) - rank(b.key))
      .map((row) => row.label),
  );

  readonly distinct = computed(() => this.report().totals.distinct_modules || this.rows().length);

  readonly lead = computed(() => {
    const rows = this.rows();
    const streams = this.report().totals.streams;
    if (!rows.length) return streams ? 'No module was used inside a stream in this period.' : 'Nothing was seen live in this period yet.';
    const top = rows[0];
    const lead = `${top.label} appears in the most streams: ${formatNumber(top.streams)} of ${formatNumber(streams)} (${top.share}).`;
    return rows.length > 1 ? `${lead} ${rows[1].label} follows with ${plural(rows[1].streams, 'stream')}.` : lead;
  });
}
