import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import type { EngagementDays, EngagementTotals } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { shareOf } from '../growth/growth-model';
import { STATES, type StateKey } from './engagement-model';
import { type CreatorFilter, creatorsParams } from '../creators/creators-links';

/** Each stream state opens the creators with at least one stream in that state. */
const STATE_FILTER: Record<StateKey, CreatorFilter> = { used: 'used_live', quiet_enabled: 'quiet_enabled', disabled: 'disabled', unknown: 'unknown' };

/**
 * "What happened in each stream?": the four exclusive stream states as one stacked bar and a legend with counts and
 * shares of all streams, plus the streams seen with the bot on at least once (which can overlap "Used Dima").
 */
@Component({
  selector: 'app-eng-status',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, RouterLink],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .eg-mix {
      display: flex;
      gap: 2px;
      height: 1rem;
      overflow: hidden;
      border-radius: 5px;
      background: var(--line);
    }
    .eg-mix > span {
      min-width: 3px;
    }
    .eg-legend {
      display: grid;
      gap: 0.55rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .eg-legend li {
      display: grid;
      grid-template-columns: auto minmax(0, 1fr) auto;
      align-items: baseline;
      gap: 0.55rem;
      font-size: 0.9rem;
      font-weight: 650;
    }
    .eg-legend small {
      display: block;
      color: var(--muted);
      font-size: 0.75rem;
      font-weight: 500;
    }
    .eg-legend b {
      font-weight: 800;
      font-variant-numeric: tabular-nums;
      text-align: right;
    }
    .eg-legend b small {
      font-weight: 600;
    }
    .eg-who {
      grid-column: 2 / -1;
      display: inline-flex;
      align-items: center;
      justify-self: start;
      gap: 0.2rem;
      min-height: 1.75rem;
      color: var(--accent);
      font-size: 0.78rem;
      font-weight: 700;
      text-decoration: underline;
      text-underline-offset: 3px;
    }
    .eg-who app-icon {
      width: 0.9rem;
      height: 0.9rem;
    }
  `,
  template: `
    @let t = totals();
    <section class="lf-tile eg-tile" aria-labelledby="eg-status-title" data-eng-states>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-status-title"><app-icon name="monitor" />What happened in each stream</h2>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      @if (t.streams) {
        <p class="eg-lead">{{ lead() }}</p>
        <div class="eg-mix" aria-hidden="true">
          @for (s of rows(); track s.key) {
            @if (s.count > 0) {
              <span [class]="'eg-c-' + s.key" [style.flex-grow]="s.count"></span>
            }
          }
        </div>
        <ul class="eg-legend" [attr.aria-label]="'Streams by bot status, ' + plural(t.streams, 'stream') + ' in all'">
          @for (s of rows(); track s.key) {
            <li [attr.data-eng-state]="s.key">
              <span [class]="'eg-sw eg-c-' + s.key" aria-hidden="true"></span>
              <span>{{ s.label }}<small>{{ s.hint }}</small></span>
              <b>{{ num(s.count) }}<small>{{ s.share }}</small></b>
              @if (s.link) {
                <a class="eg-who" routerLink="/creators" [queryParams]="s.link" [attr.data-creators-link]="'state:' + s.key"
                  >Creators with a stream like this<app-icon name="chevron"
                /></a>
              }
            </li>
          }
        </ul>
        <p class="eg-meta" data-eng-enabled>
          {{ plural(t.enabled, 'stream') }} {{ t.enabled === 1 ? 'was' : 'were' }} seen with the bot on at least once; that can overlap "Used Dima".
          "Bot on" means the bot was set up to work on the channel when the stream was checked. It doesn't prove the bot stayed connected.
        </p>
      } @else {
        <p class="eg-empty"><app-icon name="info" /><span><strong>No streams in this period.</strong>A stream shows up once Dima sees it live, a module is used in it, or it ends.</span></p>
      }
    </section>
  `,
})
export class EngStatusComponent {
  readonly totals = input.required<EngagementTotals>();
  readonly periodChip = input.required<string>();
  /** The period, on the everyone view: each state links to its creators. Null on a creator's own report. */
  readonly drill = input<EngagementDays | null>(null);

  readonly num = formatNumber;
  readonly plural = plural;

  readonly rows = computed(() => {
    const t = this.totals();
    const days = this.drill();
    return STATES.map((s) => ({
      ...s,
      count: t[s.key],
      share: shareOf(t[s.key], t.streams),
      link: days && t[s.key] > 0 ? creatorsParams({ days, filter: STATE_FILTER[s.key] }) : null,
    }));
  });

  readonly lead = computed(() => {
    const t = this.totals();
    const known = t.used + t.quiet_enabled + t.disabled;
    if (!known) return `None of the ${plural(t.streams, 'stream')} has a clear bot status or a module use yet.`;
    // The page answer already says how many used Dima; this explains the split and warns when status is mostly missing.
    const base = 'Each stream sits in exactly one group, picked in this order: a real use, then the bot on, then the bot off.';
    return t.unknown / t.streams >= 0.5
      ? `${base} The bot status of ${shareOf(t.unknown, t.streams)} of streams isn't known, so coverage reads low.`
      : base;
  });
}
