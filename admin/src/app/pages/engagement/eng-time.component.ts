import { ChangeDetectionStrategy, Component, input } from '@angular/core';

import type { EngagementTotals } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { barWidth, shareOf } from '../growth/growth-model';
import { decimal, formatSeconds, hours } from './engagement-model';

/**
 * "How much stream time do we measure, and how busy is Dima in it?": ended stream time (the denominator of every
 * per-hour number), the part of it in streams that used Dima or had the bot on, and uses per hour as a worked
 * formula so the denominator is never hidden.
 */
@Component({
  selector: 'app-eng-time',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .eg-big {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      gap: 0.2rem 0.5rem;
    }
    .eg-big strong {
      font-size: clamp(1.9rem, 9vw, 2.4rem);
      font-weight: 800;
      letter-spacing: -0.04em;
      line-height: 1;
      font-variant-numeric: tabular-nums;
    }
    .eg-big span {
      color: var(--muted);
      font-size: 0.85rem;
      font-weight: 650;
    }
    .eg-cover {
      display: grid;
      gap: 0.35rem;
      font-size: 0.86rem;
    }
    .eg-cover .lf-bar {
      height: 0.55rem;
    }
    .eg-formula {
      display: grid;
      gap: 0.2rem;
      padding: 0.75rem 0.85rem;
      border-radius: var(--radius-sm);
      background: var(--tile-2);
      font-size: 0.86rem;
    }
    .eg-formula b {
      font-size: 1.05rem;
      font-weight: 800;
      font-variant-numeric: tabular-nums;
    }
    .eg-formula span {
      color: var(--muted);
      font-size: 0.78rem;
    }
    .eg-how ul {
      display: grid;
      gap: 0.35rem;
      margin: 0;
      padding-left: 1.1rem;
    }
  `,
  template: `
    @let t = totals();
    <section class="lf-tile eg-tile" aria-labelledby="eg-time-title" data-eng-time>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-time-title"><app-icon name="clock" />Measured stream time</h2>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="eg-big">
        <strong data-eng-seconds>{{ seconds(t.seconds) }}</strong>
        <span>from {{ plural(t.closed, 'ended stream') }} of {{ num(t.streams) }}</span>
      </p>
      @if (t.seconds > 0) {
        <div class="eg-cover" data-eng-covered>
          <span>
            <b>{{ seconds(t.covered_seconds) }}</b> ({{ share(t.covered_seconds, t.seconds) }}) was in streams that used Dima or had the bot on.
          </span>
          <span class="lf-bar" aria-hidden="true"><span [style.width.%]="width(t.covered_seconds, t.seconds)"></span></span>
        </div>
      }
      <p class="eg-formula" data-eng-per-hour>
        @if (t.seconds > 0) {
          <b>{{ decimal(t.uses_per_hour) }} uses per hour</b>
          <span>{{ plural(t.timed_uses, 'use') }} inside {{ hours(t.seconds) }} of ended streams. Uses in open streams or outside a stream aren't counted here.</span>
        } @else {
          <b>No per-hour rate yet</b>
          <span>No stream in this period has ended with a known length, so there is no time to divide by.</span>
        }
      </p>
      <details class="lf-more eg-how">
        <summary>How time is measured<app-icon name="down" /></summary>
        <div class="lf-more__body eg-meta">
          <ul>
            <li>Only ended streams have a length. Each is cut to this period, so a stream that started earlier adds only its hours inside it.</li>
            <li>Streams of the same creator that overlap (two accounts, or Twitch and Kick at once) count their shared time once.</li>
            <li>The used-or-bot-on part is the whole length of those streams. It isn't how long the bot stayed connected.</li>
            <li>Uses per stream ({{ decimal(t.uses_per_stream) }}) divide all {{ plural(t.uses, 'use') }} by all {{ plural(t.streams, 'stream') }}, ended or not.</li>
          </ul>
        </div>
      </details>
    </section>
  `,
})
export class EngTimeComponent {
  readonly totals = input.required<EngagementTotals>();
  readonly periodChip = input.required<string>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly seconds = formatSeconds;
  readonly decimal = decimal;
  readonly hours = hours;
  readonly share = shareOf;
  readonly width = barWidth;
}
