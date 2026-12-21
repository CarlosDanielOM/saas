import { ChangeDetectionStrategy, Component, OnInit, computed, inject, signal } from '@angular/core';
import { RouterLink } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { BrandBannerApiService, type BrandBannerChannel } from '../../services/brand-banner-api.service';
import { formatNumber, plural } from '../../shared/format';
import { IconComponent } from '../../shared/icon/icon.component';
import { AvatarComponent } from '../../shared/avatar/avatar.component';
import { bannerName, showingTime } from '../../shared/logo-banner';
import { SkeletonComponent } from '../../shared/skeleton/skeleton.component';

/** `/logo-banners`: every channel getting 10% off for showing our logo right now, with its stream one tap away to look. */
@Component({
  selector: 'app-logo-banners-page',
  template: `
    <div class="lf">
      <div class="lf-main">
        <header class="lf-head">
          <a class="lf-back" routerLink="/ai"><app-icon name="back" />AI</a>
          <div class="lf-head__row">
            <div>
              <h1 class="lf-title">Logo banners</h1>
              <p class="lf-sub">Streamers who get 10% off AI credits for showing our logo. Open a stream to see it for yourself.</p>
            </div>
            <div class="lf-head__actions">
              <button type="button" class="lf-btn" (click)="load()" [attr.aria-disabled]="loading()" data-banners-refresh>
                <app-icon name="refresh" [class.lf-spinning]="loading()" />Refresh
              </button>
            </div>
          </div>
        </header>

        <div role="status" [attr.aria-busy]="loading()">
          @if (rows(); as list) {
            <div class="lf-status" [class.lf-status--ok]="list.length > 0" [class.lf-status--muted]="!list.length" data-banners-answer>
              <app-icon name="tag" />
              <div class="lf-status__body">
                <strong class="lf-status__title">{{ list.length ? plural(list.length, 'channel shows', 'channels show') + ' our logo now' : 'No channel shows our logo now' }}</strong>
                <span class="lf-status__text">{{ list.length ? 'Most viewers first.' : 'A channel appears here while it is live on Twitch with the banner in OBS.' }}</span>
              </div>
            </div>
          } @else if (!failed()) {
            <div class="lf-status">
              <app-skeleton width="1.35rem" height="1.35rem" variant="circle" />
              <div class="lf-status__body"><span class="sr-only">Loading the channels</span><app-skeleton width="60%" height="1.2rem" /></div>
            </div>
          }
        </div>

        @if (failed()) {
          <div class="lf-notice" role="alert" data-banners-error>
            <span>{{ rows() ? "Couldn't refresh. This is the list from before." : "The list didn't load." }}</span>
            <button type="button" class="lf-btn" (click)="load()">Retry</button>
          </div>
        }

        @if (rows(); as list) {
          @if (list.length) {
            <section class="lf-tile lf-tile--flush" aria-labelledby="showing-h">
              <div class="lf-tile__head"><h2 class="lf-h2" id="showing-h">Showing now</h2></div>
              <ul class="lf-rows">
                @for (row of list; track row.channelID) {
                  <li class="lf-row" [attr.data-banner-channel]="row.channelID">
                    <app-avatar [name]="row.login ?? '?'" [fetch]="!!row.login" [live]="true" />
                    <div class="lf-row__main">
                      <a class="lf-row__title name" [routerLink]="['/channels', row.channelID, 'usage']">{{ row.login ?? 'Channel ' + row.channelID }}</a>
                      <span class="lf-row__meta">{{ row.meta }}</span>
                    </div>
                    @if (row.login) {
                      <a class="lf-btn" [href]="'https://twitch.tv/' + row.login" target="_blank" rel="noopener" [attr.aria-label]="'Watch ' + row.login + ' on Twitch (new tab)'">
                        Watch<app-icon name="external" />
                      </a>
                    }
                  </li>
                }
              </ul>
            </section>
          }
        }
      </div>
    </div>
  `,
  styles: `
    .name { display: inline-flex; align-items: center; justify-self: start; min-height: 1.75rem; color: var(--fg); overflow-wrap: anywhere; }
    .name:hover { color: var(--accent); text-decoration: underline; }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, AvatarComponent, IconComponent, SkeletonComponent],
})
export class LogoBannersPageComponent implements OnInit {
  private readonly api = inject(BrandBannerApiService);
  private readonly answer = signal<{ at: number; channels: BrandBannerChannel[] } | null>(null);
  readonly loading = signal(false);
  readonly failed = signal(false);
  readonly plural = plural;

  readonly rows = computed(() => {
    const answer = this.answer();
    return answer && answer.channels.map((row) => ({
      ...row,
      meta: [bannerName(row.design), `showing for ${showingTime(row.since, answer.at)}`, ...(row.viewers === null ? [] : [`${formatNumber(row.viewers)} watching`])].join(' · '),
    }));
  });

  ngOnInit(): void {
    void this.load();
  }

  async load(): Promise<void> {
    if (this.loading()) return;
    this.loading.set(true);
    this.failed.set(false);
    try {
      const { data } = await firstValueFrom(this.api.showing());
      if (!Array.isArray(data?.channels)) throw new Error('unexpected answer');
      this.answer.set({ at: Date.now(), channels: data.channels });
    } catch {
      this.failed.set(true);
    } finally {
      this.loading.set(false);
    }
  }
}
