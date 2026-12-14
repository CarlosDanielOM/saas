import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { formatNumber, plural } from '../../shared/format';
import type { EcosystemView } from './growth-model';

const COLS = 40;
const ROWS = 25;
const CELL = 10;
const DOTS = COLS * ROWS;
const MILESTONES = [10, 25, 50, 100, 250, 500, 750, 1000];
const MONTH_MS = 30.44 * 86_400_000;

/** One zero-length round-capped segment per dot: two paths draw the whole grid, no patterns or url(#) refs. */
function dotPath(from: number, to: number): string {
  const parts: string[] = [];
  for (let i = from; i < to; i++) {
    parts.push(`M${(i % COLS) * CELL + CELL / 2} ${Math.floor(i / COLS) * CELL + CELL / 2}h0`);
  }
  return parts.join('');
}

/**
 * The page answer above carries the share of the goal; this tile adds the picture, what's left, the milestone and the pace.
 * The 2027 goal as 1,000 dots, one per creator: lit dots are creators active in the last 30 days,
 * the ring marks the next milestone. The numbers beside it say the same thing in words.
 */
@Component({
  selector: 'app-growth-goal',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styleUrls: ['./growth-shared.css'],
  styles: `
    .gr-goal {
      display: grid;
      gap: 1rem;
      height: 100%;
      background:
        radial-gradient(circle at 100% 0%, var(--accent-soft), transparent 18rem),
        var(--tile);
    }
    .gr-goal__count {
      display: flex;
      align-items: baseline;
      flex-wrap: wrap;
      gap: 0.15rem 0.5rem;
      margin-top: 0.3rem;
    }
    .gr-goal__count strong {
      font-size: clamp(2.6rem, 13vw, 3.6rem);
      font-weight: 800;
      letter-spacing: -0.05em;
      line-height: 0.95;
    }
    .gr-goal__count span {
      color: var(--muted);
      font-size: 1.05rem;
      font-weight: 700;
    }
    .gr-goal__what {
      margin-top: 0.35rem;
      font-size: 0.92rem;
      font-weight: 650;
    }
    .gr-dots {
      display: block;
      width: 100%;
      max-width: 32rem;
      height: auto;
    }
    .gr-dots__off {
      stroke: var(--line-strong);
      stroke-width: 4;
      stroke-linecap: round;
    }
    .gr-dots__on {
      stroke: var(--accent);
      stroke-width: 6.6;
      stroke-linecap: round;
    }
    .gr-dots__next {
      fill: none;
      stroke: var(--accent);
      stroke-width: 1.4;
    }
    .gr-goal .lf-dl {
      align-self: end;
    }
    .gr-goal .lf-dl dd {
      flex-direction: column;
      align-items: flex-end;
      gap: 0;
    }
    .gr-goal .lf-dl small {
      color: var(--muted);
      font-size: 0.75rem;
      font-weight: 600;
    }
    @media (min-width: 640px) {
      .gr-goal {
        grid-template-columns: minmax(0, 1.25fr) minmax(0, 1fr);
        align-items: start;
        column-gap: 1.5rem;
      }
      .gr-goal > header,
      .gr-goal .gr-meta {
        grid-column: 1 / -1;
      }
    }
  `,
  template: `
    @let e = eco();
    <section class="lf-tile gr-goal" aria-labelledby="gr-goal-title" data-growth-goal>
      <header>
        <p class="lf-kicker">{{ e.goal.year }} goal</p>
        <h3 class="gr-sr" id="gr-goal-title">Progress to {{ goalText() }} active creators</h3>
        <p class="gr-goal__count">
          <strong data-growth-goal-active>{{ activeText() }}</strong><span>of {{ goalText() }}</span>
        </p>
        <p class="gr-goal__what">active creators in the last 30 days</p>
      </header>

      <svg class="gr-dots" viewBox="0 0 400 250" role="img" [attr.aria-label]="dotsLabel()" data-growth-dots>
        <path class="gr-dots__off" [attr.d]="offPath()" />
        @if (filled() > 0) {
          <path class="gr-dots__on" [attr.d]="onPath()" />
        }
        @if (nextDot(); as dot) {
          <circle class="gr-dots__next" [attr.cx]="dot.x" [attr.cy]="dot.y" r="4.6" />
        }
      </svg>

      <dl class="lf-dl">
        <div>
          <dt>Still to go</dt>
          <dd data-growth-remaining>{{ remainingText() }}</dd>
        </div>
        @if (next(); as m) {
          <div>
            <dt>Next milestone <span aria-hidden="true">◯</span></dt>
            <dd>{{ m.label }}<small>{{ m.toGo }}</small></dd>
          </div>
        }
        @if (pace(); as p) {
          <div>
            <dt>Pace to finish {{ e.goal.year }}</dt>
            <dd>{{ p.perMonth }}<small>{{ p.note }}</small></dd>
          </div>
        }
      </dl>
      @if (enabledOnly() > 0) {
        <p class="gr-meta" data-growth-goal-split>{{ split() }}</p>
      }
      <p class="gr-meta">
        A creator counts after a successful module use (live or offline) or a live stream seen with the bot on in the last 30 days. A dashboard
        visit alone doesn't count. One creator can own several channels.
      </p>
    </section>
  `,
})
export class GrowthGoalComponent {
  readonly eco = input.required<EcosystemView>();

  readonly goal = computed(() => Math.max(1, this.eco().goal?.active_creators || 1000));
  readonly active = computed(() => Math.max(0, this.eco().active_creators_30d));
  readonly remaining = computed(() => Math.max(0, this.eco().goal?.remaining ?? this.goal() - this.active()));
  /** Active only through a bot-on live stream; 0 or absent shows no split. */
  readonly enabledOnly = computed(() => Math.max(0, this.eco().enabled_only_creators ?? 0));
  readonly split = computed(
    () =>
      `${formatNumber(Math.max(0, this.active() - this.enabledOnly()))} used a module · ${formatNumber(this.enabledOnly())} only went live with the bot on, no module use yet.`,
  );

  /** Dots lit: one per creator on the default goal, scaled if the goal ever changes; any creator lights at least one. */
  readonly filled = computed(() => {
    const active = this.active();
    if (!active) return 0;
    return Math.min(DOTS, Math.max(1, Math.round((active / this.goal()) * DOTS)));
  });
  readonly offPath = computed(() => dotPath(this.filled(), DOTS));
  readonly onPath = computed(() => dotPath(0, this.filled()));

  readonly activeText = computed(() => formatNumber(this.active()));
  readonly goalText = computed(() => formatNumber(this.goal()));
  readonly remainingText = computed(() => (this.remaining() ? `${formatNumber(this.remaining())} creators` : 'Goal reached'));

  readonly dotsLabel = computed(
    () => `${this.activeText()} of ${this.goalText()} dots lit, one dot per creator active in the last 30 days.`,
  );

  readonly next = computed(() => {
    const active = this.active();
    const target = MILESTONES.find((value) => value > active && value < this.goal());
    if (!target) return null;
    return { value: target, label: `${formatNumber(target)} creators`, toGo: `${formatNumber(target - active)} to go` };
  });

  /** Where the next milestone sits in the grid, ringed. */
  readonly nextDot = computed(() => {
    const next = this.next();
    if (!next) return null;
    const index = Math.min(DOTS, Math.round((next.value / this.goal()) * DOTS)) - 1;
    return { x: (index % COLS) * CELL + CELL / 2, y: Math.floor(index / COLS) * CELL + CELL / 2 };
  });

  /**
   * The net growth a month that reaches the goal by the last day of the goal year. A requirement worked
   * out from today's count, not a forecast: there is no history to forecast from yet.
   */
  readonly pace = computed(() => {
    const remaining = this.remaining();
    const year = this.eco().goal?.year;
    const now = Date.parse(this.eco().window?.to) || Date.now();
    const end = Date.UTC(year, 11, 31, 23, 59, 59);
    if (!remaining || !year || !(end > now)) return null;
    const months = Math.max(1, (end - now) / MONTH_MS);
    const perMonth = Math.ceil(remaining / months);
    return { perMonth: `+${formatNumber(perMonth)} a month`, note: `net, over ${plural(Math.round(months), 'month')}` };
  });
}
