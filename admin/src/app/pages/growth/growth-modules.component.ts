import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';
import { IconComponent } from '../../shared/icon/icon.component';
import { creatorsParams } from '../creators/creators-links';
import { formatNumber, plural } from '../../shared/format';
import { MODULES, type EcosystemView, barWidth, collectionDay, metricLine, moduleLabel, previousPeriod, shareOf } from './growth-model';

interface ModuleRow {
  key: string;
  label: string;
  creators: number;
  useCount: number;
  share: string;
  width: number;
  uses: string;
  channels: string;
  adopted: number;
  retained: number;
  lost: number;
  configured: number;
  metrics: string;
  /** Creators with a use of this module in the 30 days, when there are any. */
  link: Record<string, string> | null;
}

/** Module order for ties: the owner's usual order, then anything new alphabetically. */
const ORDER = Object.keys(MODULES);
const rank = (key: string) => (ORDER.includes(key) ? ORDER.indexOf(key) : ORDER.length);

/**
 * What creators use in the last 30 days: one row per module with reach among active creators, uses,
 * channels, the month's movement and the extra quantities the module reports. Unused modules fold away.
 */
@Component({
  selector: 'app-growth-modules',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, RouterLink],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-mod__flow {
      display: flex;
      flex-wrap: wrap;
      gap: 0.3rem;
      grid-column: 1 / -1;
      margin-top: 0.15rem;
    }
    .gr-mod__flow .lf-chip {
      min-height: 1.5rem;
      font-size: 0.72rem;
    }
    .gr-mod__extra {
      grid-column: 1 / -1;
      color: var(--muted);
      font-size: 0.76rem;
    }
    .lf-bars__row > .lf-bar {
      margin-top: 0.15rem;
    }
    .gr-insight {
      margin: 0;
    }
  `,
  template: `
    <section class="lf-tile lf-tile--flush gr-tile gr-tile--flush" aria-labelledby="gr-mod-title" data-growth-modules>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-mod-title"><app-icon name="overview" />What creators use</h3>
        <span class="lf-chip lf-chip--muted">30 days</span>
      </div>
      <div class="gr-pad">
        <p class="gr-lead gr-insight" data-growth-module-insight>{{ insight() }}</p>
      </div>

      @if (rows().length) {
        <ul class="lf-bars" aria-label="Modules by active creators">
          @for (row of rows(); track row.key) {
            <li class="lf-bars__row" [attr.data-growth-module]="row.key">
              <span class="lf-bars__name">{{ row.label }}<small>{{ row.uses }} · {{ row.channels }}</small></span>
              @if (row.link) {
                <a
                  class="lf-bars__value lf-drill"
                  routerLink="/creators"
                  [queryParams]="row.link"
                  [attr.data-creators-link]="'module:' + row.key"
                  >{{ num(row.creators) }}<small>{{ row.share }} of active</small
                  ><span class="sr-only">{{ row.creators === 1 ? 'creator' : 'creators' }} used {{ row.label }}. Show them</span></a
                >
              } @else {
                <span class="lf-bars__value">{{ num(row.creators) }}<small>{{ row.share }} of active</small></span>
              }
              <span class="lf-bar" aria-hidden="true"><span [style.width.%]="row.width"></span></span>
              @if (compare() !== 'none' || row.configured) {
                <span class="gr-mod__flow">
                  @if (compare() !== 'none') {
                    <span class="lf-chip" [class.lf-chip--ok]="row.adopted > 0" [class.lf-chip--muted]="!row.adopted">+{{ num(row.adopted) }} started</span>
                    <span class="lf-chip lf-chip--muted">{{ num(row.retained) }} kept</span>
                    <span class="lf-chip" [class.lf-chip--warn]="row.lost > 0" [class.lf-chip--muted]="!row.lost">−{{ num(row.lost) }} stopped</span>
                  }
                  @if (row.configured) {
                    <span class="lf-chip lf-chip--accent">{{ plural(row.configured, 'set-up') }} saved</span>
                  }
                </span>
              }
              @if (row.metrics) {
                <span class="gr-mod__extra">{{ row.metrics }}</span>
              }
            </li>
          }
        </ul>
      } @else {
        <div class="gr-pad">
          <p class="gr-empty"><app-icon name="info" /><span><strong>No module use recorded in the last 30 days.</strong>A module shows up here after its first successful use.</span></p>
        </div>
      }

      @if (compare() === 'none' && rows().length) {
        <p class="gr-pad gr-meta">Started, kept and stopped per module need the 30 days before; they appear from {{ firstCompare }}.</p>
      }

      @if (definitions().length) {
        <details class="lf-more" data-growth-use-definitions>
          <summary>What counts as a use<app-icon name="down" /></summary>
          <div class="lf-more__body">
            <dl class="lf-dl">
              @for (d of definitions(); track d.label) {
                <div>
                  <dt>{{ d.label }}</dt>
                  <dd>{{ d.counts }}</dd>
                </div>
              }
            </dl>
            <p class="gr-meta">Only successful outcomes count. Saved set-ups and the extra quantities never add uses.</p>
          </div>
        </details>
      }

      @if (unused().length) {
        <details class="lf-more" data-growth-unused-modules>
          <summary>{{ plural(unused().length, 'module') }} with no recorded use<app-icon name="down" /></summary>
          <div class="lf-more__body">
            <div class="gr-chips">
              @for (name of unused(); track name) {
                <span class="lf-chip lf-chip--muted">{{ name }}</span>
              }
            </div>
            <p class="gr-meta">Some modules aren't measured yet, so an empty module isn't proof that nobody uses it.</p>
          </div>
        </details>
      }
    </section>
  `,
})
export class GrowthModulesComponent {
  readonly eco = input.required<EcosystemView>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly firstCompare = collectionDay(30);
  readonly compare = computed(() => previousPeriod(this.eco().window));

  private readonly all = computed(() => {
    const e = this.eco();
    return Object.entries(e.modules).map(([key, m]): ModuleRow => {
      return {
        key,
        label: moduleLabel(key),
        creators: m.active_creators,
        useCount: m.uses,
        share: shareOf(m.active_creators, e.active_creators_30d),
        width: barWidth(m.active_creators, e.active_creators_30d),
        uses: plural(m.uses, 'use'),
        channels: plural(m.active_channels, 'channel'),
        adopted: m.adopted_creators,
        retained: m.retained_creators,
        lost: m.lost_creators,
        configured: m.feature_configured,
        metrics: metricLine(e.metrics[key], key),
        link: m.active_creators > 0 ? creatorsParams({ module: key }) : null,
      };
    });
  });

  /** Anything that happened counts: a use, a stop, a saved set-up or a reported quantity. */
  readonly rows = computed(() =>
    this.all()
      .filter((row) => row.creators || row.useCount || row.lost || row.configured || row.metrics)
      .sort((a, b) => b.creators - a.creators || b.useCount - a.useCount || rank(a.key) - rank(b.key)),
  );

  readonly unused = computed(() => {
    const shown = new Set(this.rows().map((row) => row.key));
    return this.all()
      .filter((row) => !shown.has(row.key))
      .sort((a, b) => rank(a.key) - rank(b.key) || a.label.localeCompare(b.label))
      .map((row) => row.label);
  });

  readonly definitions = computed(() =>
    this.rows()
      .map((row) => ({ label: row.label, counts: MODULES[row.key]?.counts }))
      .filter((d): d is { label: string; counts: string } => !!d.counts && d.counts !== 'uses')
      .map((d) => ({ label: d.label, counts: d.counts.charAt(0).toUpperCase() + d.counts.slice(1) })),
  );

  /** One plain sentence on reach: what everyone uses, and what is still rare. */
  readonly insight = computed(() => {
    const rows = this.rows();
    const active = this.eco().active_creators_30d;
    if (!rows.length || !active) return 'No module has a successful use in the last 30 days yet.';
    const top = rows[0];
    if (!top.creators) return 'Modules were used, but no creator could be matched to those uses yet.';
    const lead =
      top.creators >= active
        ? `${top.label} reaches every active creator`
        : `${top.label} leads, used by ${top.share} of active creators`;
    const used = rows.filter((row) => row.creators > 0).length;
    if (used <= 1) return `${lead}; no other module has a creator yet.`;
    const runner = rows[1];
    return `${lead}; ${runner.label} follows with ${plural(runner.creators, 'creator')}. ${plural(used, 'module')} in use.`;
  });
}
