import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import { clockTime, formatCompact, formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { BANDS, type GoalReport, type ReportSource, percent } from './ov-growth';
import { creatorsParams } from '../creators/creators-links';

/** Milestones as shares of the goal: 10, 25, 50, 100, 250, 500, 750 and 1,000 for a goal of 1,000. */
const MILESTONES = [0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 0.75, 1];
const MONTH_MS = (365.25 / 12) * 86_400_000;

interface FlowItem {
  key: string;
  value: string;
  label: string;
  tone: 'ok' | 'accent' | 'warn' | 'danger' | 'muted';
  /** The creators behind it, where the creator list can reproduce the number. */
  link?: Record<string, string>;
}

/** Creator-list links for the numbers it can reproduce (30-day window unless named). */
const LINKS = {
  active: creatorsParams({ filter: 'active' }),
  week: creatorsParams({ days: 7, filter: 'active' }),
  fresh: creatorsParams({ filter: 'new_or_back' }),
  stopped: creatorsParams({ filter: 'stopped' }),
};

/**
 * "Road to 1,000": active streamers against the yearly goal, a milestone path that shows early progress
 * without stretching the scale, what changed since the 30 days before, and how many features each one uses.
 */
@Component({
  selector: 'app-ov-goal',
  template: `
    <section class="ovp ovg" aria-labelledby="ovg-heading" [attr.aria-busy]="(!source().data() && !source().failed()) || null" data-ov-goal>
      <div class="ovp-head">
        <h2 class="ovp-title" id="ovg-heading"><app-icon name="users" />{{ title() }}</h2>
        <a class="ovp-link" routerLink="/growth">Growth report<app-icon name="chevron" /></a>
      </div>
      @if (view(); as v) {
        <div class="ovg-lead">
          <p class="ovg-figure" data-ov-goal-figure>
            <strong>{{ v.active }}</strong><span class="ovg-figure__of">/ {{ v.target }}</span>
          </p>
          <p class="ovg-label">streamers active in the last 30 days</p>
          <p class="ovp-note ovg-def" data-ov-goal-definition>{{ v.definition }}</p>
          <ul class="ovg-cadence" aria-label="At a glance">
            <li class="lf-chip lf-chip--accent">{{ v.share }} of the goal</li>
            @for (item of v.cadence; track item.text) {
              @if (item.link) {
                <li>
                  <a class="lf-chip lf-chip--muted ovg-chip-link" routerLink="/creators" [queryParams]="item.link" data-creators-link="active-7"
                    >{{ item.text }}<app-icon name="chevron"
                  /></a>
                </li>
              } @else {
                <li class="lf-chip lf-chip--muted">{{ item.text }}</li>
              }
            }
          </ul>
          @if (goalActive() > 0) {
            <a class="ovp-link ovg-who" routerLink="/creators" [queryParams]="links.active" data-creators-link="active"
              ><app-icon name="users" />See who's active<app-icon name="chevron"
            /></a>
          }
        </div>
        <div class="ovg-path" role="img" [attr.aria-label]="v.pathLabel">
          <span class="ovg-path__track"><span class="ovg-path__fill" [style.width.%]="v.fill"></span></span>
          <ol class="ovg-path__stops" [style.grid-template-columns]="'repeat(' + v.stops.length + ', minmax(0, 1fr))'">
            @for (stop of v.stops; track stop.value) {
              <li class="ovg-stop" [class.is-reached]="stop.reached" [class.is-next]="stop.next">
                <span class="ovg-stop__dot"></span><span class="ovg-stop__label">{{ stop.label }}</span>
              </li>
            }
          </ol>
        </div>
        <p class="ovg-next" data-ov-goal-next>{{ v.next }}</p>
        <ul class="ovg-flow" aria-label="Change from the 30 days before">
          @for (item of v.flow; track item.key) {
            <li class="ovg-flow__item" [attr.data-tone]="item.tone">
              @if (item.link) {
                <a class="lf-drill" routerLink="/creators" [queryParams]="item.link" [attr.data-creators-link]="item.key"
                  ><strong>{{ item.value }}</strong> {{ item.label }}</a
                >
              } @else {
                <strong>{{ item.value }}</strong> {{ item.label }}
              }
            </li>
          }
        </ul>
        @if (v.fresh > 0) {
          <a class="ovp-link ovg-who" routerLink="/creators" [queryParams]="links.fresh" data-creators-link="new_or_back"
            >See the {{ v.freshText }} new or back<app-icon name="chevron"
          /></a>
        }
        @if (v.flowNote) {
          <p class="ovp-note">{{ v.flowNote }}</p>
        }
        @if (v.depth; as d) {
          <div class="ovg-depth" data-ov-goal-depth>
            <p class="ovg-depth__line">{{ d.line }}</p>
            <span class="ovg-depth__bar" aria-hidden="true">
              @for (seg of d.segments; track seg.key) {
                <span class="ovg-seg" [attr.data-band]="seg.key" [style.flex-grow]="seg.creators"></span>
              }
            </span>
            <ul class="ovg-depth__key">
              @for (seg of d.segments; track seg.key) {
                @if (seg.creators > 0) {
                  <li>
                    <a class="lf-drill ovg-band" routerLink="/creators" [queryParams]="seg.link" [attr.data-creators-link]="'band:' + seg.key"
                      ><i class="ovg-seg" [attr.data-band]="seg.key"></i>{{ seg.text }}</a
                    >
                  </li>
                }
              }
            </ul>
          </div>
        }
        @if (source().failed()) {
          <p class="ovp-stale" role="status">
            <span id="ovg-stale">Couldn't refresh. Showing the numbers from {{ at() }}.</span>
            <button type="button" class="lf-btn lf-btn--sm lf-btn--ghost ovp-btn" (click)="source().load()" aria-describedby="ovg-stale">Try again</button>
          </p>
        }
      } @else if (source().failed()) {
        <div class="ovp-state" role="status" data-ov-goal-error>
          <strong id="ovg-error">Couldn't load the active streamer count</strong>
          <span>Money, sign-ups and everything below still work.</span>
          <button type="button" class="lf-btn lf-btn--sm ovp-btn" (click)="source().load()" [attr.aria-busy]="source().loading()" aria-describedby="ovg-error">Try again</button>
        </div>
      } @else {
        <div class="ovp-skel">
          <app-skeleton width="9rem" height="3rem" />
          <app-skeleton width="70%" height="0.9rem" />
          <app-skeleton height="1.6rem" />
          <app-skeleton width="85%" height="0.9rem" />
          <app-skeleton height="2.25rem" />
        </div>
      }
      <a class="ovp-link ovg-live" routerLink="/engagement" data-ov-engagement-link><app-icon name="monitor" />Stream engagement<app-icon name="chevron" /></a>
    </section>
  `,
  styleUrls: ['./ov-pulse.css', './ov-goal.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent, SkeletonComponent],
})
export class OvGoalComponent {
  readonly source = input.required<ReportSource<GoalReport>>();

  readonly links = LINKS;
  readonly title = computed(() => `Road to ${formatNumber(this.source().data()?.target ?? 1000)}`);
  readonly goalActive = computed(() => this.source().data()?.active30 ?? 0);
  readonly at = computed(() => clockTime(this.source().at()));

  readonly view = computed(() => {
    const goal = this.source().data();
    if (!goal) return null;
    const active = goal.active30;

    // Evenly spaced milestones: 4 of 1,000 still shows as 40% of the way to the first stop.
    const values = [...new Set(MILESTONES.map((share) => Math.max(1, Math.round(goal.target * share))))];
    const nextIndex = values.findIndex((value) => active < value);
    const stops = values.map((value, i) => ({
      value,
      label: formatCompact(value),
      reached: active >= value,
      next: i === nextIndex,
    }));
    let fill = 100;
    if (nextIndex >= 0) {
      const previous = nextIndex === 0 ? 0 : values[nextIndex - 1];
      fill = ((nextIndex + (active - previous) / (values[nextIndex] - previous)) / values.length) * 100;
    }

    let next: string;
    if (goal.remaining <= 0 || nextIndex < 0) {
      next = `Goal reached: ${formatNumber(active)} active streamers.`;
    } else {
      const stop = values[nextIndex];
      next = `Next stop ${formatNumber(stop)}: ${formatNumber(stop - active)} to go.`;
      const pace = this.monthlyPace(goal);
      if (pace) next += ` To reach ${formatNumber(goal.target)} by the end of ${goal.year}, about ${formatNumber(pace)} more each month.`;
    }

    // The 7-day count has a creator list; the creator list has no 24-hour window, so that chip stays plain.
    const cadence = [
      goal.active7 !== null ? { text: `${formatNumber(goal.active7)} in the last 7 days`, link: goal.active7 > 0 ? LINKS.week : null } : null,
      goal.active1 !== null ? { text: `${formatNumber(goal.active1)} in the last 24 h`, link: null } : null,
    ].filter((item): item is { text: string; link: Record<string, string> | null } => item !== null);
    // "New" and "back after a break" together are the creators active now and not in the 30 days before.
    const fresh = (goal.fresh ?? 0) + (goal.returning ?? 0);

    // Say who counts, and split the count once the report says how many only went live with the bot on.
    const definition =
      goal.enabledOnly !== null && active > 0
        ? `${formatNumber(Math.max(0, active - goal.enabledOnly))} used a feature · ${formatNumber(goal.enabledOnly)} only went live with the bot on`
        : 'Used a feature (live or offline) or went live with the bot on. A visit alone doesn’t count.';

    return {
      active: formatNumber(active),
      definition,
      target: formatNumber(goal.target),
      share: percent(goal.progress),
      cadence,
      stops,
      fill: Math.max(0, Math.min(100, fill)),
      pathLabel: `Milestones ${values.map(formatNumber).join(', ')}. ${formatNumber(active)} active now.`,
      next,
      flow: this.flow(goal),
      fresh: goal.fresh !== null && goal.returning !== null ? fresh : 0,
      freshText: formatNumber(fresh),
      flowNote: this.flowNote(goal),
      depth: this.depth(goal),
    };
  });

  /** Net new active streamers needed per month to reach the goal by the end of its year. */
  private monthlyPace(goal: GoalReport): number | null {
    if (goal.year === null) return null;
    const months = (Date.UTC(goal.year + 1, 0, 1) - Date.now()) / MONTH_MS;
    return months >= 1 ? Math.ceil(goal.remaining / months) : null;
  }

  private flow(goal: GoalReport): FlowItem[] {
    const items: FlowItem[] = [];
    if (goal.fresh !== null) items.push({ key: 'new', value: `+${formatNumber(goal.fresh)}`, label: 'new', tone: goal.fresh > 0 ? 'ok' : 'muted' });
    if (goal.returning !== null)
      items.push({ key: 'back', value: `+${formatNumber(goal.returning)}`, label: 'back after a break', tone: goal.returning > 0 ? 'accent' : 'muted' });
    if (goal.inactive !== null)
      items.push({
        key: 'stopped',
        value: `−${formatNumber(goal.inactive)}`,
        label: 'stopped',
        tone: goal.inactive > 0 ? 'warn' : 'muted',
        ...(goal.inactive > 0 ? { link: LINKS.stopped } : {}),
      });
    if (goal.retained !== null && goal.inactive !== null) {
      const change = goal.active30 - (goal.retained + goal.inactive);
      items.push({
        key: 'net',
        value: change > 0 ? `Up ${formatNumber(change)}` : change < 0 ? `Down ${formatNumber(-change)}` : 'No change',
        label: 'on the 30 days before',
        tone: change > 0 ? 'ok' : change < 0 ? 'danger' : 'muted',
      });
    }
    return items;
  }

  /** Early on there is no previous month to compare with; say so instead of celebrating "all new". */
  private flowNote(goal: GoalReport): string | null {
    const before = (goal.retained ?? 0) + (goal.inactive ?? 0) + (goal.returning ?? 0);
    if (goal.active30 > 0 && before === 0 && goal.fresh === goal.active30) {
      return 'Nothing to compare with yet: counting started recently and no history was imported, so everyone shows as new.';
    }
    return null;
  }

  private depth(goal: GoalReport) {
    if (!goal.bands) return null;
    const total = goal.bands.reduce((sum, band) => sum + band.creators, 0);
    if (!total) return null;
    const multi = total - (goal.bands.find((band) => band.key === 'exploring')?.creators ?? 0);
    const segments = goal.bands.map((band) => {
      const meta = BANDS.find((item) => item.key === band.key)!;
      return {
        key: band.key,
        creators: band.creators,
        text: `${formatNumber(band.creators)} ${band.creators === 1 ? meta.one : meta.many}`,
        link: creatorsParams({ band: band.key }),
      };
    });
    let line: string;
    // Bands count streamers who used a feature; those active only through a bot-on stream aren't in them.
    if (multi) line = `${formatNumber(multi)} of ${plural(total, 'streamer')} who used a feature (${percent(multi / total)}) ${multi === 1 ? 'uses' : 'use'} more than one.`;
    else line = total === 1 ? 'The one streamer who used a feature uses a single one so far.' : `All ${formatNumber(total)} who used a feature use a single one so far.`;
    return { line, segments };
  }
}
