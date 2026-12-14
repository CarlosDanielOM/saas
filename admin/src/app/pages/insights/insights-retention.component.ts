import { ChangeDetectionStrategy, Component, computed, input, output, signal } from '@angular/core';
import type { InsightsReport, Rate, Retention } from '../../services/growth-api.service';
import { IconComponent } from '../../shared/icon/icon.component';
import { formatNumber, plural } from '../../shared/format';
import { rate as pct } from '../growth/growth-model';
import { type CohortGroup, DAY_KEYS, DAY_LABELS, GROUPS, MIN_SAMPLE, breadthOrder, cohortLabel, isBucket, ofText } from './insights-model';

const SHOWN = 8;
const tint = (value: number): number => (value < 0.1 ? 1 : value < 0.25 ? 2 : value < 0.45 ? 3 : 4);
const total = (rows: Retention[], day: 'd1' | 'd7'): Rate => {
  const eligible = rows.reduce((sum, r) => sum + r[day].eligible, 0);
  const converted = rows.reduce((sum, r) => sum + r[day].converted, 0);
  return { eligible, converted, rate: eligible ? converted / eligible : null };
};

/**
 * Return after signup, by cohort: signup week, first module, plan at first use or day-1 breadth. A cell is
 * solid when everyone in the cohort is old enough, dashed while it is still filling in, "—" when nobody
 * is, and uncoloured below MIN_SAMPLE so small groups don't look like trends.
 */
@Component({
  selector: 'app-ins-retention',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./insights-shared.css', './insights-retention.component.css'],
  template: `
    <section class="lf-tile ins-tile ins-ret" aria-labelledby="ins-ret-title" data-ins-retention>
      <div class="lf-tile__head">
        <h3 class="lf-h2" id="ins-ret-title"><app-icon name="history" />Do new creators come back?</h3>
        <span class="lf-chip lf-chip--muted">{{ periodChip() }}</span>
      </div>
      <p class="ins-lead" data-ins-retention-answer>{{ lead() }}</p>

      <div class="lf-seg ins-ret__seg" role="radiogroup" aria-label="Group new creators by">
        @for (g of groups; track g.key) {
          <label>
            <input type="radio" name="ins-cohort" [checked]="group() === g.key" (change)="groupChange.emit(g.key)" [attr.data-ins-cohort]="g.key" />
            <span>{{ g.label }}</span>
          </label>
        }
      </div>
      <p class="ins-meta">{{ about() }}</p>

      @if (rows().length) {
        <ul class="ins-coh" [attr.aria-label]="'Return by ' + noun()">
          <li class="ins-coh__row ins-coh__head" aria-hidden="true">
            <span>{{ groupLabel() }}</span>
            <span class="ins-cells">
              @for (d of days; track d) {
                <span>{{ dayLabels[d] }}</span>
              }
            </span>
          </li>
          @for (row of visible(); track row.key) {
            <li class="ins-coh__row" [attr.data-ins-cohort-row]="row.key">
              <div class="ins-coh__name">
                <strong>{{ row.name }}</strong><small>{{ plural(row.creators, 'creator') }}</small>
              </div>
              <dl class="ins-cells">
                @for (c of row.cells; track c.day) {
                  <div class="ins-cell" [attr.data-ins-cell]="c.day" [attr.data-state]="c.state" [attr.data-tint]="c.tint" [class.is-few]="c.few">
                    <dt>{{ c.label }}</dt>
                    <dd><b>{{ c.value }}</b><small aria-hidden="true">{{ c.note }}</small><span class="sr-only">{{ c.sr }}</span></dd>
                  </div>
                }
              </dl>
            </li>
          }
        </ul>
        @if (rows().length > shown) {
          <button type="button" class="lf-btn lf-btn--sm ins-toggle" (click)="all.set(!all())" [attr.aria-expanded]="all()" data-ins-cohort-more>
            {{ all() ? 'Show fewer' : 'Show all ' + rows().length }}
          </button>
        }
        <ul class="ins-legend" aria-label="How to read the cells">
          <li><span class="ins-key" data-tint="3"></span>Everyone in the group is old enough</li>
          <li><span class="ins-key" data-state="partial"></span>Still filling in: only creators old enough count</li>
          <li><span class="ins-key" data-state="waiting"></span>— Too new to measure</li>
          <li><span class="ins-key"></span>No colour: fewer than {{ minimum }} creators</li>
        </ul>
      } @else {
        <p class="ins-empty" data-ins-retention-empty><app-icon name="info" /><span>{{ emptyText() }}</span></p>
      }

      <details class="lf-more ins-how">
        <summary>How return counts<app-icon name="down" /></summary>
        <div class="lf-more__body ins-meta">
          <ul>
            <li>
              Day N counts a creator who used a module or went live with the bot on during day N after signing up (from N to N+1 full days later). A
              visit alone doesn't count.
            </li>
            <li>Only days that finished by the report end count: a creator who signed up 3 days before the report end is still waiting for day 7.</li>
            <li>Returns are counted only through the report end, never after it.</li>
          </ul>
        </div>
      </details>
    </section>
  `,
})
export class InsightsRetentionComponent {
  readonly report = input.required<InsightsReport>();
  readonly group = input<CohortGroup>('weeks');
  readonly periodChip = input('Last 30 days');
  readonly groupChange = output<CohortGroup>();

  readonly groups = GROUPS;
  readonly days = DAY_KEYS;
  readonly dayLabels = DAY_LABELS;
  readonly shown = SHOWN;
  readonly minimum = MIN_SAMPLE;
  readonly plural = plural;
  readonly all = signal(false);

  private readonly info = computed(() => GROUPS.find((g) => g.key === this.group()) ?? GROUPS[0]);
  readonly about = computed(() => this.info().about);
  readonly noun = computed(() => this.info().noun);
  readonly groupLabel = computed(() => this.info().label);

  readonly rows = computed(() => {
    const group = this.group();
    const rows = [...(this.report()[group] ?? [])];
    if (group === 'weeks') rows.sort((a, b) => b.key.localeCompare(a.key));
    // Breadth reads as a scale, so it keeps 0, 1, 2, 3+ order; "0" is still never compared.
    else if (group === 'breadth') rows.sort((a, b) => breadthOrder(a.key) - breadthOrder(b.key) || a.key.localeCompare(b.key));
    else rows.sort((a, b) => Number(isBucket(a.key)) - Number(isBucket(b.key)) || b.creators - a.creators || a.key.localeCompare(b.key));
    return rows.map((row) => ({
      key: row.key,
      name: cohortLabel(group, row.key),
      creators: row.creators,
      cells: DAY_KEYS.map((day) => {
        const r = row[day];
        const state = r.eligible <= 0 ? 'waiting' : r.eligible < row.creators ? 'partial' : 'measured';
        const few = state !== 'waiting' && r.eligible < MIN_SAMPLE;
        const waitingFor = row.creators - r.eligible;
        return {
          day,
          label: DAY_LABELS[day],
          state,
          few,
          tint: state === 'waiting' || few || r.rate === null ? 0 : tint(r.rate),
          value: state === 'waiting' ? '—' : pct(r.rate),
          note: state === 'waiting' ? 'too new' : `${formatNumber(r.converted)}/${formatNumber(r.eligible)}`,
          sr:
            state === 'waiting'
              ? ', nobody old enough yet'
              : `, ${ofText(r)} came back${state === 'partial' ? `, ${formatNumber(waitingFor)} still too new` : ''}${few ? ', small sample' : ''}`,
        };
      }),
    }));
  });
  readonly visible = computed(() => (this.all() ? this.rows() : this.rows().slice(0, SHOWN)));

  readonly lead = computed(() => {
    const weeks = this.report().weeks;
    const creators = weeks.reduce((sum, w) => sum + w.creators, 0);
    if (!creators) return 'No one signed up in this period, so there is nobody to follow yet.';
    const d1 = total(weeks, 'd1');
    const d7 = total(weeks, 'd7');
    if (!d1.eligible) return `${plural(creators, 'signup')} to follow. None has finished day 1 yet, so there is no return rate.`;
    const week = d7.eligible ? `, and ${pct(d7.rate)} on day 7 (${ofText(d7)})` : '. None has reached day 7 yet';
    return `Of ${plural(creators, 'signup')}, ${pct(d1.rate)} came back on day 1 (${ofText(d1)} old enough)${week}.`;
  });

  readonly emptyText = computed(() =>
    this.group() === 'weeks'
      ? 'No one signed up in this period.'
      : `No signup is at least 24 hours old yet, so nobody can be grouped by ${this.noun()}.`,
  );
}
