import { isPlatformBrowser } from '@angular/common';
import { DestroyRef, Injectable, PLATFORM_ID, inject, signal } from '@angular/core';

import { SiteStats } from '../models/site-stats.model';
import {
  EMPTY_SITE_STATS,
  connectSiteAnalytics,
  type LiveChannelBoardEntry,
  type SiteAnalyticsStatus
} from '../shared/utils/site-analytics-stream';

export type { LiveChannelBoardEntry } from '../shared/utils/site-analytics-stream';

/**
 * Public site analytics (metrics + live channels) as signals. The polling itself lives in
 * shared/utils/site-analytics-stream.ts, which the prerendered landing runtime also uses.
 */
@Injectable({ providedIn: 'root' })
export class SiteAnalyticsService {
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));

  readonly siteStats = signal<SiteStats>(EMPTY_SITE_STATS);
  readonly liveChannels = signal<LiveChannelBoardEntry[]>([]);
  readonly connectionStatus = signal<SiteAnalyticsStatus>('disconnected');

  private stop: (() => void) | null = null;
  private users = 0;

  constructor() {
    inject(DestroyRef).onDestroy(() => this.teardown());
  }

  /**
   * Safe to call from multiple consumers: they share one poller. Returns release(); the
   * poller stops once every consumer that started it has released it (the signals keep
   * the last data for the next start).
   * Browser-only: during prerender/SSR no snapshot is fetched and no timer is set, so live
   * telemetry is never baked into static HTML.
   */
  start(): () => void {
    if (!this.isBrowser) {
      return () => undefined;
    }
    this.users += 1;
    if (!this.stop) {
      this.stop = connectSiteAnalytics({
        snapshot: ({ stats, liveChannels }) => {
          this.siteStats.set(stats);
          this.liveChannels.set(liveChannels);
        },
        status: (status) => this.connectionStatus.set(status)
      });
    }
    let released = false;
    return () => {
      if (released) return;
      released = true;
      this.users -= 1;
      if (this.users <= 0) this.teardown();
    };
  }

  private teardown(): void {
    this.users = 0;
    this.stop?.();
    this.stop = null;
    this.connectionStatus.set('disconnected');
  }
}
