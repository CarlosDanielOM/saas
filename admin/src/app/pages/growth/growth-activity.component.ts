import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';
import { IconComponent } from '../../shared/icon/icon.component';
import { creatorsParams } from '../creators/creators-links';
import { formatNumber, plural } from '../../shared/format';
import { COLLECTION_START_LABEL, type EcosystemView, collectionDay, previousPeriod, shareOf } from './growth-model';

interface Segment {
  key: 'retained' | 'returning' | 'new';
  label: string;
  hint: string;
  count: number;
}

/**
 * Who is active: 1/7/30-day counts, then the 30-day creators split into kept, came back and new
 * (one stacked bar, labelled in a legend), and the channels behind them.
 */
@Component({
  selector: 'app-growth-activity',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, RouterLink],
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-act .lf-stats {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
    .gr-act .lf-stat__value {
      font-variant-numeric: normal;
    }
    .gr-mix {
      display: flex;
      gap: 2px;
      height: 0.8rem;
      overflow: hidden;
      border-radius: 4px;
      background: var(--line);
    }
    .gr-mix > span {
      min-width: 3px;
      border-radius: 4px;
    }
    .gr-sw {
      display: inline-block;
      width: 0.7rem;
      height: 0.7rem;
      border-radius: 3px;
      flex-shrink: 0;
    }
    .gr-c-retained {
      background: var(--accent);
    }
    .gr-c-returning {
      background: color-mix(in srgb, var(--accent) 62%, var(--tile));
    }
    .gr-c-new {
      background: color-mix(in srgb, var(--accent) 34%, var(--tile));
    }
    .gr-legend {
      display: grid;
      gap: 0.4rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .gr-legend li {
      display: grid;
      grid-template-columns: auto minmax(0, 1fr) auto;
      align-items: baseline;
      gap: 0.5rem;
      font-size: 0.88rem;
    }
    .gr-legend b {
      font-weight: 800;
      font-variant-numeric: tabular-nums;
      text-align: right;
    }
    .gr-legend b small {
      font-weight: 600;
    }
    .gr-legend small {
      display: block;
      color: var(--muted);
      font-size: 0.75rem;
    }
    .gr-stopped {
      display: flex;
      gap: 0.5rem;
      align-items: flex-start;
      font-size: 0.85rem;
    }
    .lf-stat .lf-stat__label app-icon {
      margin-left: auto;
      color: var(--accent);
    }
    .gr-legend__drill {
      text-align: right;
    }
    .gr-who {
      display: inline-flex;
      align-items: center;
      justify-self: start;
      gap: 0.2rem;
      min-height: 2.75rem;
      color: var(--accent);
      font-size: 0.84rem;
      font-weight: 700;
      text-decoration: underline;
      text-underline-offset: 3px;
    }
    .gr-who app-icon {
      width: 0.95rem;
      height: 0.95rem;
    }
    .gr-who--inline {
      display: inline;
      min-height: 0;
      font-size: inherit;
    }
    .gr-stopped app-icon {
      width: 1rem;
      height: 1rem;
      margin-top: 0.1rem;
      color: var(--warn);
    }
  `,
  template: `
    @let e = eco();
    <section class="lf-tile gr-tile gr-act" aria-labelledby="gr-act-title" data-growth-activity>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="gr-act-title"><app-icon name="pulse" />Who's active</h3>
        <span class="lf-chip lf-chip--muted">30 days</span>
      </div>

      <div class="lf-stats">
        <div class="lf-stat" data-growth-active="1d">
          <span class="lf-stat__label">Last 24 h</span>
          <span class="lf-stat__value">{{ num(e.active_creators_1d) }}</span>
        </div>
        <a class="lf-stat" routerLink="/creators" [queryParams]="links.week" data-growth-active="7d" data-creators-link="active-7">
          <span class="lf-stat__label">Last 7 days<app-icon name="chevron" /></span>
          <span class="lf-stat__value">{{ num(e.active_creators_7d) }}</span>
          <span class="sr-only">. See who was active in the last 7 days</span>
        </a>
        <a class="lf-stat" routerLink="/creators" [queryParams]="links.month" data-growth-active="30d" data-creators-link="active">
          <span class="lf-stat__label">Last 30 days<app-icon name="chevron" /></span>
          <span class="lf-stat__value">{{ num(e.active_creators_30d) }}</span>
          <span class="sr-only">. See who was active in the last 30 days</span>
        </a>
      </div>

      @if (e.active_creators_30d > 0) {
        <div class="gr-mix" aria-hidden="true">
          @for (s of segments(); track s.key) {
            @if (s.count > 0) {
              <span [class]="'gr-c-' + s.key" [style.flex-grow]="s.count" [title]="s.label + ': ' + num(s.count)"></span>
            }
          }
        </div>
        <ul class="gr-legend" aria-label="Active creators in the last 30 days, by history">
          @for (s of segments(); track s.key) {
            <li [attr.data-growth-lifecycle]="s.key">
              <span [class]="'gr-sw gr-c-' + s.key" aria-hidden="true"></span>
              <span>{{ s.label }}<small>{{ s.hint }}</small></span>
              @if (s.key === 'retained' && s.count > 0) {
                <a class="lf-drill gr-legend__drill" routerLink="/creators" [queryParams]="links.kept" data-creators-link="retained"
                  ><b>{{ num(s.count) }}<small>{{ share(s.count) }}</small></b><span class="sr-only">kept. Show them</span></a
                >
              } @else {
                <b>{{ num(s.count) }}<small>{{ share(s.count) }}</small></b>
              }
            </li>
          }
        </ul>
        @if (e.new_creators + e.returning_creators > 0) {
          <a class="gr-who" routerLink="/creators" [queryParams]="links.fresh" data-creators-link="new_or_back"
            >See the {{ num(e.new_creators + e.returning_creators) }} new or back<app-icon name="chevron"
          /></a>
        }
      } @else {
        <p class="gr-empty"><app-icon name="info" /><span>No creator used a module or went live with the bot on in the last 30 days, so there is nothing to split yet.</span></p>
      }

      @if (compare() === 'none') {
        <p class="gr-meta" data-growth-no-previous>
          Kept, came back and stopped compare with the 30 days before. Collection started {{ startLabel }}, so until
          {{ firstCompare }} every active creator shows as new.
        </p>
      } @else {
        <p class="gr-stopped" data-growth-stopped>
          <app-icon [name]="e.inactive_creators ? 'alert' : 'ok'" />
          <span>
            @if (e.inactive_creators) {
              {{ plural(e.inactive_creators, 'creator') }} stopped: active in the 30 days before, not in these 30.
              <a class="gr-who gr-who--inline" routerLink="/creators" [queryParams]="links.stopped" data-creators-link="stopped">See who stopped</a>
            } @else {
              Nobody stopped: everyone active in the 30 days before is still active.
            }
            @if (compare() === 'partial') {
              The earlier period is only partly collected until {{ fullCompare }}, so this runs low.
            }
          </span>
        </p>
      }

      <dl class="lf-dl">
        <div>
          <dt>Successful uses</dt>
          <dd>{{ num(e.uses) }}</dd>
        </div>
        <div>
          <dt>Active channels</dt>
          <dd>{{ num(e.active_channels) }}</dd>
        </div>
        <div>
          <dt>· with the bot on</dt>
          <dd>{{ num(e.authorized_channels) }}</dd>
        </div>
        <div>
          <dt>· without the bot on</dt>
          <dd>{{ num(e.ecosystem_channels) }}</dd>
        </div>
        <div>
          <dt>Feature set-ups saved</dt>
          <dd>{{ num(e.feature_configured) }}</dd>
        </div>
      </dl>
      <p class="gr-meta">Channels count once per platform and include uses no creator could be matched to. A channel whose access changed counts on both lines.</p>
    </section>
  `,
})
export class GrowthActivityComponent {
  readonly eco = input.required<EcosystemView>();

  readonly startLabel = COLLECTION_START_LABEL;
  readonly firstCompare = collectionDay(30);
  readonly fullCompare = collectionDay(60);
  readonly num = formatNumber;
  readonly plural = plural;
  /** The 30-day numbers the creator list can reproduce; "new" and "came back" only together (rows know one period back). */
  readonly links = {
    week: creatorsParams({ days: 7, filter: 'active' }),
    month: creatorsParams({ filter: 'active' }),
    kept: creatorsParams({ filter: 'retained' }),
    fresh: creatorsParams({ filter: 'new_or_back' }),
    stopped: creatorsParams({ filter: 'stopped' }),
  };

  readonly compare = computed(() => previousPeriod(this.eco().window));

  readonly segments = computed<Segment[]>(() => {
    const e = this.eco();
    return [
      { key: 'retained', label: 'Kept', hint: 'Also active the 30 days before', count: e.retained_creators },
      { key: 'returning', label: 'Came back', hint: 'Away last period, active earlier', count: e.returning_creators },
      { key: 'new', label: 'New', hint: 'First use we have seen', count: e.new_creators },
    ];
  });

  share(count: number): string {
    return shareOf(count, this.eco().active_creators_30d);
  }
}
