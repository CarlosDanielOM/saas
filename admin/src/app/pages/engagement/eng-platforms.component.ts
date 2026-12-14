import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import type { EngagementPlatform, EngagementReport } from '../../services/growth-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { PLATFORMS, PLATFORM_LABEL, formatSeconds, isEmptyTotals, rate } from './engagement-model';

/**
 * Twitch and Kick side by side. On a creator report this is the summary of every linked account: how many
 * channels on each platform were seen and what happened in their streams.
 */
@Component({
  selector: 'app-eng-platforms',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent],
  styleUrls: ['./engagement-shared.css'],
  styles: `
    .eg-plats {
      display: grid;
      gap: 0.75rem;
    }
    .eg-plat {
      display: grid;
      gap: 0.4rem;
      padding: 0.75rem 0.85rem;
      border: 1px solid var(--line);
      border-radius: var(--radius-sm);
    }
    .eg-plat h3 {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 0.5rem;
      font-size: 0.95rem;
      font-weight: 800;
    }
    .eg-plat .lf-dl > div {
      min-height: 2.25rem;
    }
    .eg-plat .eg-empty {
      border: 0;
      padding: 0;
    }
    @container (min-width: 34rem) {
      .eg-plats {
        grid-template-columns: repeat(2, minmax(0, 1fr));
      }
    }
    :host {
      container-type: inline-size;
    }
  `,
  template: `
    <section class="lf-tile eg-tile" aria-labelledby="eg-plat-title" data-eng-platforms>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="eg-plat-title"><app-icon name="twitch" />{{ creator() ? 'Linked accounts' : 'By platform' }}</h2>
      </div>
      <p class="eg-lead">{{ lead() }}</p>
      <div class="eg-plats">
        @for (p of rows(); track p.key) {
          <section class="eg-plat" [attr.aria-labelledby]="'eg-plat-' + p.key" [attr.data-eng-platform]="p.key">
            <h3 [id]="'eg-plat-' + p.key">
              {{ p.label }}
              <span class="lf-chip" [class.lf-chip--muted]="p.empty" [class.lf-chip--accent]="!p.empty">{{ plural(p.t.channels, 'channel') }}</span>
            </h3>
            @if (p.empty) {
              @if (p.key === 'kick') {
                <p class="eg-empty eg-meta" data-eng-kick-none>
                  <app-icon name="info" /><span>No Kick data in this period. Kick shows up only when Kick activity is actually reported; there is no live Kick collector yet.</span>
                </p>
              } @else {
                <p class="eg-empty eg-meta"><app-icon name="info" /><span>No {{ p.label }} streams or uses in this period.</span></p>
              }
            } @else {
              <dl class="lf-dl">
                <div><dt>Streams</dt><dd>{{ num(p.t.streams) }}</dd></div>
                @if (!creator()) {
                  <div><dt>Creators</dt><dd>{{ num(p.t.creators) }}</dd></div>
                }
                <div><dt>Used Dima</dt><dd>{{ num(p.t.used) }} · {{ rate(p.t.use_rate) }}</dd></div>
                <div><dt>Used or bot on</dt><dd>{{ rate(p.t.coverage) }}</dd></div>
                <div><dt>Uses in streams</dt><dd>{{ num(p.t.uses) }}</dd></div>
                <div><dt>Ended stream time</dt><dd>{{ seconds(p.t.seconds) }}</dd></div>
              </dl>
            }
          </section>
        }
      </div>
      <p class="eg-meta">
        {{ creator() ? 'Every account linked to this creator is included.' : 'A creator on both platforms counts on each.' }}
        Time on each platform is measured on its own, so the two can add up to more than the overlapping total.
      </p>
    </section>
  `,
})
export class EngPlatformsComponent {
  readonly report = input.required<EngagementReport>();
  readonly creator = input(false);

  readonly num = formatNumber;
  readonly plural = plural;
  readonly rate = rate;
  readonly seconds = formatSeconds;

  readonly rows = computed(() =>
    PLATFORMS.map((key: EngagementPlatform) => {
      const t = this.report().platforms[key];
      return { key, label: PLATFORM_LABEL[key], t, empty: isEmptyTotals(t) };
    }),
  );

  readonly lead = computed(() => {
    const [twitch, kick] = this.rows();
    const channels = twitch.t.channels + kick.t.channels;
    if (this.creator()) {
      if (!channels) return 'No linked account has eligible stream observations in this period.';
      return `${plural(channels, 'linked channel')} seen: ${formatNumber(twitch.t.channels)} on Twitch and ${formatNumber(kick.t.channels)} on Kick.`;
    }
    if (twitch.empty && kick.empty) return 'No platform reported streams in this period.';
    if (kick.empty) return `All ${plural(twitch.t.streams, 'stream')} came from Twitch.`;
    return `${plural(twitch.t.streams, 'stream')} on Twitch and ${plural(kick.t.streams, 'stream')} on Kick.`;
  });
}
