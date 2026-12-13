import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import { clockTime, formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';
import { type ReportSource, type SignupReport, percent } from './ov-growth';

/**
 * "New streamers": the path from a site visit to the first feature that ran, the step where most of them
 * stall, and whether they came back a week later. Step rates compare the same sign-up group; visitors are
 * anonymous, so the visit → sign-up step shows counts only.
 */
@Component({
  selector: 'app-ov-signups',
  template: `
    <section class="ovp ovf" aria-labelledby="ovf-heading" [attr.aria-busy]="(!source().data() && !source().failed()) || null" data-ov-signups>
      <div class="ovp-head">
        <h2 class="ovp-title" id="ovf-heading"><app-icon name="user" />New streamers</h2>
        <a class="ovp-link" routerLink="/growth">Growth report<app-icon name="chevron" /></a>
      </div>
      @if (view(); as v) {
        <ol class="ovf-steps">
          @for (step of v.steps; track step.key) {
            <li class="ovf-step" [attr.data-step]="step.key">
              <strong class="ovf-step__value">{{ step.value }}</strong>
              <span class="ovf-step__label">{{ step.label }}</span>
              @if (step.rate) {
                <span class="ovf-step__rate"><span class="sr-only">, </span>{{ step.rate }}<span class="sr-only"> of the step before</span></span>
              }
            </li>
          }
        </ol>
        <p class="ovf-insight" data-ov-signups-insight>{{ v.insight }}</p>
        @if (v.weekLater) {
          <p class="ovp-note">{{ v.weekLater }}</p>
        }
        @if (source().failed()) {
          <p class="ovp-stale" role="status">
            <span id="ovf-stale">Couldn't refresh. Showing the numbers from {{ at() }}.</span>
            <button type="button" class="lf-btn lf-btn--sm lf-btn--ghost ovp-btn" (click)="source().load()" aria-describedby="ovf-stale">Try again</button>
          </p>
        }
      } @else if (source().failed()) {
        <div class="ovp-state" role="status" data-ov-signups-error>
          <strong id="ovf-error">Couldn't load sign-ups</strong>
          <span>The other numbers on this page still work.</span>
          <button type="button" class="lf-btn lf-btn--sm ovp-btn" (click)="source().load()" [attr.aria-busy]="source().loading()" aria-describedby="ovf-error">Try again</button>
        </div>
      } @else {
        <div class="ovp-skel">
          <app-skeleton height="3.4rem" />
          <app-skeleton width="85%" height="0.9rem" />
        </div>
      }
    </section>
  `,
  styleUrls: ['./ov-pulse.css', './ov-signups.component.css'],
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, IconComponent, SkeletonComponent],
})
export class OvSignupsComponent {
  readonly source = input.required<ReportSource<SignupReport>>();

  readonly at = computed(() => clockTime(this.source().at()));

  readonly view = computed(() => {
    const report = this.source().data();
    if (!report) return null;
    const rate = (part: number, whole: number) => (whole > 0 ? percent(part / whole) : null);
    const steps = [
      { key: 'visited', value: formatNumber(report.visitors), label: 'Visited', rate: null },
      { key: 'signed_up', value: formatNumber(report.signups), label: 'Signed up', rate: null },
      { key: 'connected', value: formatNumber(report.connected), label: 'Connected', rate: rate(report.connected, report.signups) },
      { key: 'first_use', value: formatNumber(report.firstUse), label: 'Used a feature', rate: rate(report.firstUse, report.connected) },
    ];
    const days = report.days ?? 30;

    let insight: string;
    if (!report.signups) {
      insight = report.visitors
        ? `${plural(report.visitors, 'visitor')} in the last ${days} days, no sign-ups yet.`
        : `No visits or sign-ups recorded in the last ${days} days yet.`;
    } else {
      // Name the step where the most new streamers are still waiting; "yet" because they can still move on.
      const notConnected = report.signups - report.connected;
      const notUsed = report.connected - report.firstUse;
      const verb = (count: number) => (count === 1 ? "hasn't" : "haven't");
      if (notConnected <= 0 && notUsed <= 0) insight = 'Every new streamer connected and used a feature.';
      else if (notConnected >= notUsed)
        insight = `Biggest drop-off: connecting Twitch or Kick. ${formatNumber(notConnected)} of ${formatNumber(report.signups)} ${verb(notConnected)} yet.`;
      else
        insight = `Biggest drop-off: the first feature. ${formatNumber(notUsed)} of ${formatNumber(report.connected)} connected ${verb(notUsed)} used one yet.`;
    }

    let weekLater: string | null = null;
    const week = report.weekLater;
    if (week && report.signups) {
      weekLater = week.eligible
        ? `Back a week after signing up: ${formatNumber(week.returned)} of ${formatNumber(week.eligible)}${week.rate !== null ? ` (${percent(week.rate)})` : ''}.`
        : 'Too early to tell who comes back a week after signing up.';
    }
    return { steps, insight, weekLater };
  });
}
