import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import type { InsightsReport } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { MIN_SAMPLE, ofText, rateText } from './insights-model';

const CAP = 12;

/**
 * Every attributed active creator (a module use of any scope, or a live stream seen with the bot on), whatever their signup date: kept week to week and month to
 * month, stopped, came back, and weeks in a row with activity. Fixed rolling windows, not the period.
 */
@Component({
  selector: 'app-ins-activity',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./insights-shared.css'],
  styles: `
    .ins-act {
      container-type: inline-size;
    }
    .ins-act__body {
      display: grid;
      gap: 1rem;
    }
    .lf-stats {
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .ins-few {
      color: var(--warn);
      font-weight: 700;
    }
    /* Weeks 1–6 over 7–12+ on phones; one row of twelve once each column gets ~2.3rem. */
    .ins-st-box {
      container: ins-st / inline-size;
    }
    .ins-st {
      display: grid;
      grid-template-columns: repeat(6, minmax(0, 1fr));
      grid-auto-rows: 6.25rem;
      align-items: end;
      gap: 0.6rem 0.35rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    @container ins-st (min-width: 28rem) {
      .ins-st {
        grid-template-columns: repeat(12, minmax(0, 1fr));
        grid-auto-rows: 8.5rem;
        gap: 0.25rem;
      }
    }
    .ins-st li {
      position: relative;
      display: grid;
      grid-template-rows: auto minmax(0, 1fr) auto;
      justify-items: center;
      gap: 0.15rem;
      height: 100%;
      min-width: 0;
    }
    .ins-st__v {
      max-width: 100%;
      font-size: 0.72rem;
      font-weight: 800;
      line-height: 1.15;
      text-align: center;
      font-variant-numeric: tabular-nums;
      overflow-wrap: anywhere;
    }
    .ins-st__track {
      display: flex;
      align-items: flex-end;
      width: 100%;
      max-width: 2rem;
      height: 100%;
      border-radius: 0.3rem;
      background: var(--tile-2);
      box-shadow: inset 0 0 0 1px var(--line);
      overflow: hidden;
    }
    .ins-st__fill {
      width: 100%;
      border-radius: 0.25rem 0.25rem 0 0;
      background: var(--accent-solid);
    }
    .ins-st__w {
      color: var(--muted);
      font-size: 0.72rem;
      font-weight: 700;
    }
    @container (min-width: 44rem) {
      .ins-act__body {
        grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
        column-gap: 1.5rem;
        align-items: start;
      }
    }
  `,
  template: `
    @let a = activity();
    <section class="lf-tile ins-tile ins-act" aria-labelledby="ins-act-title" data-ins-activity>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-act-title"><app-icon name="pulse" />Are active creators staying active?</h3>
        <span class="lf-chip lf-chip--muted">Rolling 7 and 30 days</span>
      </div>
      <p class="ins-lead" data-ins-activity-answer>{{ lead() }}</p>

      <div class="ins-act__body">
        <ul class="lf-stats">
          <li class="lf-stat" data-ins-activity-stat="weekly">
            <span class="lf-stat__label">Kept week to week</span>
            <span class="lf-stat__value">{{ a.weekly.eligible ? rate(a.weekly) : 'Not yet' }}</span>
            <span class="lf-stat__note">{{ a.weekly.eligible ? of(a.weekly) + ' active the week before' : 'Nobody active the week before' }}</span>
            @if (a.weekly.eligible && a.weekly.eligible < minimum) {
              <span class="lf-stat__note ins-few">Small sample</span>
            }
          </li>
          <li class="lf-stat" data-ins-activity-stat="monthly">
            <span class="lf-stat__label">Kept month to month</span>
            <span class="lf-stat__value">{{ a.monthly.eligible ? rate(a.monthly) : 'Not yet' }}</span>
            <span class="lf-stat__note">{{ a.monthly.eligible ? of(a.monthly) + ' active the month before' : 'Nobody active the month before' }}</span>
            @if (a.monthly.eligible && a.monthly.eligible < minimum) {
              <span class="lf-stat__note ins-few">Small sample</span>
            }
          </li>
          <li class="lf-stat" data-ins-activity-stat="inactive">
            <span class="lf-stat__label">Stopped</span>
            <span class="lf-stat__value">{{ num(a.inactive) }}</span>
            <span class="lf-stat__note">Active the 30 days before, not since</span>
          </li>
          <li class="lf-stat" data-ins-activity-stat="reactivated">
            <span class="lf-stat__label">Came back</span>
            <span class="lf-stat__value">{{ num(a.reactivated) }}</span>
            <span class="lf-stat__note">After 30 days with no activity, active before that</span>
          </li>
        </ul>

        <div class="ins-tile ins-st-box">
          <p class="ins-sub" id="ins-st-title">Weeks in a row with activity</p>
          @if (streakTotal()) {
            <ol class="ins-st" aria-labelledby="ins-st-title">
              @for (s of streaks(); track s.weeks) {
                <li [attr.data-ins-streak]="s.weeks">
                  <span class="ins-st__v" aria-hidden="true">{{ s.creators ? num(s.creators) : '' }}</span>
                  <span class="ins-st__track" aria-hidden="true"><span class="ins-st__fill" [style.height.%]="s.height"></span></span>
                  <span class="ins-st__w" aria-hidden="true">{{ s.label }}</span>
                  <span class="sr-only">{{ s.sr }}</span>
                </li>
              }
            </ol>
            <p class="ins-meta">Bars show creators per number of weeks in a row (1 to {{ cap }}+). Counted back from now in 7-day steps, up to {{ cap }} weeks. {{ plural(streakTotal(), 'creator') }} active in the last 7 days.</p>
          } @else {
            <p class="ins-empty" data-ins-streaks-empty><app-icon name="info" /><span>No creator used a module or went live with the bot on in the last 7 days.</span></p>
          }
        </div>
      </div>
    </section>
  `,
})
export class InsightsActivityComponent {
  readonly activity = input.required<InsightsReport['activity']>();

  readonly num = formatNumber;
  readonly plural = plural;
  readonly rate = rateText;
  readonly of = ofText;
  readonly minimum = MIN_SAMPLE;
  readonly cap = CAP;

  readonly streakTotal = computed(() => this.activity().streaks.reduce((sum, s) => sum + Math.max(0, s.creators), 0));

  /** Weeks 1–12, zeros included so gaps show; 12 means "12 or more". */
  readonly streaks = computed(() => {
    const byWeeks = new Map<number, number>();
    for (const s of this.activity().streaks) {
      const weeks = Math.min(CAP, s.weeks);
      byWeeks.set(weeks, (byWeeks.get(weeks) ?? 0) + Math.max(0, s.creators));
    }
    const top = Math.max(1, ...byWeeks.values());
    return Array.from({ length: CAP }, (_, i) => {
      const weeks = i + 1;
      const creators = byWeeks.get(weeks) ?? 0;
      const label = weeks === CAP ? `${CAP}+` : String(weeks);
      return {
        weeks,
        creators,
        label,
        height: creators > 0 ? Math.max(4, (creators / top) * 100) : 0,
        sr: `${weeks === CAP ? `${CAP} or more weeks` : plural(weeks, 'week')} in a row: ${plural(creators, 'creator')}`,
      };
    });
  });

  readonly lead = computed(() => {
    const a = this.activity();
    if (!a.weekly.eligible && !a.monthly.eligible && !a.reactivated) return 'No creator was active in the 30 days before, so there is nothing to compare yet.';
    if (a.weekly.eligible) return `${rateText(a.weekly)} of the creators active the week before were active again in the last 7 days (${ofText(a.weekly)}).`;
    if (a.monthly.eligible) return `${ofText(a.monthly)} creators active the month before stayed active in the last 30 days (${rateText(a.monthly)}).`;
    return `${plural(a.reactivated, 'creator')} came back after a month with no activity.`;
  });
}
