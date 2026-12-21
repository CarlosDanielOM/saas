import { ChangeDetectionStrategy, Component, OnInit, computed, inject, input, signal } from '@angular/core';
import { firstValueFrom } from 'rxjs';

import { BrandBannerApiService, type BrandBannerReport, type BrandBannerSession } from '../../services/brand-banner-api.service';
import { apiErrorMessage } from '../../services/api-util';
import { dateTime } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';

/** The banners' names, as the Overlay Studio shows them. */
const DESIGNS: Record<string, string> = {
  '01': 'Neon sign', '02': 'Holo foil card', '03': 'Signal pill', '04': 'Lower third ticker',
  '05': 'Arcade CRT', '06': 'Orbit sticker', '08': 'Mascot on duty', '10': 'Circuit flow',
};
/** What is missing now (`now`) and why a stretch ended (`ended`), by the API's reason. */
const REASONS: Record<string, { now: string; ended: string }> = {
  'no-banner': { now: 'No overlay open in OBS has the banner.', ended: 'Banner removed' },
  'several-banners': { now: 'The overlay in OBS has more than one banner.', ended: 'More than one banner' },
  'scene-too-small': { now: 'The overlay canvas is too small for the banner.', ended: 'Canvas too small' },
  'not-top': { now: 'Another layer sits above the banner.', ended: 'Covered by a layer' },
  hidden: { now: 'The banner layer is hidden.', ended: 'Layer hidden' },
  'too-small': { now: 'The banner is smaller than its minimum size.', ended: 'Below the minimum size' },
  aspect: { now: 'The banner is stretched.', ended: 'Stretched' },
  'off-canvas': { now: 'Part of the banner is outside the overlay.', ended: 'Outside the overlay' },
  'no-source': { now: 'The overlay with the banner is no longer open in OBS.', ended: 'OBS source closed' },
  'old-source': { now: 'OBS has an older version of the overlay open.', ended: 'Older overlay version' },
  'no-report': { now: 'Waiting for OBS to confirm the banner.', ended: 'OBS stopped confirming' },
  'not-obs': { now: 'The overlay is only open in a normal browser tab.', ended: 'Only a browser tab' },
  'source-hidden': { now: 'The overlay is not in the scene OBS shows now.', ended: 'OBS switched scene' },
  updating: { now: 'OBS is loading the version just published.', ended: 'New version published' },
  'source-size': { now: 'The browser source in OBS has another size than the overlay.', ended: 'Source size changed' },
  'banner-hidden': { now: 'OBS is not showing the whole banner.', ended: 'Hidden in OBS' },
  'stream-offline': { now: 'OBS shows the banner, but the channel is offline.', ended: 'Stream ended' },
  changed: { now: '', ended: 'Changed banner or overlay' },
  'not-saved': { now: '', ended: 'Our server could not save it' },
  restart: { now: '', ended: 'Our server restarted' },
  shutdown: { now: '', ended: 'Our server restarted' },
};

/** Whether the channel shows our logo right now (10% off credits), and its latest times, for spot checks. */
@Component({
  selector: 'app-channel-logo-banner',
  template: `
    <section class="lf-tile lf-tile--flush" aria-labelledby="logo-banner-heading" data-logo-banner>
      <div class="lf-tile__head">
        <h2 class="lf-h2" id="logo-banner-heading"><app-icon name="tag" />Logo banner</h2>
        @if (report(); as data) {
          <span class="lf-chip" [class.lf-chip--ok]="data.verified" [class.lf-chip--muted]="!data.verified" data-logo-banner-state>{{ data.verified ? '10% off now' : 'No discount now' }}</span>
        }
      </div>
      @if (error()) {
        <div class="lf-notice body" role="alert">
          <span>{{ error() }}</span>
          <button type="button" class="lf-btn lf-btn--sm" (click)="load()">Retry</button>
        </div>
      } @else if (report(); as data) {
        <p class="lf-note body" data-logo-banner-now>{{ now() }}</p>
        @if (data.sessions.length) {
          <details class="lf-more">
            <summary>Latest times on stream <app-icon name="down" /></summary>
            <ul class="lf-rows">
              @for (session of data.sessions; track session.startedAt) {
                <li class="lf-row">
                  <div class="lf-row__main">
                    <span class="lf-row__title">{{ design(session.design) }}</span>
                    <span class="lf-row__meta"><time [attr.datetime]="session.startedAt">{{ when(session.startedAt) }}</time> · {{ ended(session) }}</span>
                  </div>
                  <span class="lf-row__value">{{ length(session) }}</span>
                </li>
              }
            </ul>
          </details>
        }
      } @else {
        <div class="body" role="status" aria-label="Loading the logo banner"><app-skeleton width="70%" height="0.9rem" /></div>
      }
    </section>
  `,
  styles: `
    .body { margin: 0 1rem 1rem; }
    @media (min-width: 640px) { .body { margin-inline: 1.25rem; } }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [IconComponent, SkeletonComponent],
})
export class ChannelLogoBannerComponent implements OnInit {
  private readonly api = inject(BrandBannerApiService);
  private version = 0;
  readonly channelID = input.required<string>();
  readonly report = signal<BrandBannerReport | null>(null);
  readonly error = signal<string | null>(null);

  readonly now = computed(() => {
    const data = this.report();
    if (!data) return '';
    if (data.verified) return `Showing "${this.design(data.design)}" on the live stream since ${dateTime(data.since)}.`;
    if (!data.reason) return 'OBS shows the banner on a live stream. The discount starts at the next check.';
    return REASONS[data.reason]?.now || 'The banner does not pass the check.';
  });

  ngOnInit(): void {
    void this.load();
  }

  async load(): Promise<void> {
    const version = ++this.version;
    this.error.set(null);
    this.report.set(null);
    try {
      const response = await firstValueFrom(this.api.report(this.channelID()));
      if (!Array.isArray(response.data?.sessions)) throw new Error('unexpected answer');
      if (version === this.version) this.report.set(response.data);
    } catch (caught) {
      if (version === this.version) this.error.set(apiErrorMessage(caught, "Couldn't load the logo banner"));
    }
  }

  design(id: string | null): string {
    return (id && DESIGNS[id]) || 'Logo banner';
  }
  when(value: string): string {
    return dateTime(value);
  }
  length(session: BrandBannerSession): string {
    const minutes = Math.max(0, Math.round(((session.endedAt ? Date.parse(session.endedAt) : Date.now()) - Date.parse(session.startedAt)) / 60_000));
    if (minutes < 1) return '<1 min';
    return minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
  }
  ended(session: BrandBannerSession): string {
    return session.endedAt ? REASONS[session.endReason ?? '']?.ended || 'Ended' : 'Showing now';
  }
}
