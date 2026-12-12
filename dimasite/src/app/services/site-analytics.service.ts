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
 * Public site analytics (metrics + live channels) as signals. The stream itself lives in
 * shared/utils/site-analytics-stream.ts, which the prerendered landing runtime also uses.
 */
@Injectable({ providedIn: 'root' })
export class SiteAnalyticsService {
  private readonly isBrowser = isPlatformBrowser(inject(PLATFORM_ID));

  readonly siteStats = signal<SiteStats>(EMPTY_SITE_STATS);
  readonly liveChannels = signal<LiveChannelBoardEntry[]>([]);
  readonly connectionStatus = signal<SiteAnalyticsStatus>('disconnected');

  private stop: (() => void) | null = null;

  constructor() {
    inject(DestroyRef).onDestroy(() => this.teardown());
  }

  /**
   * Idempotent — safe to call from multiple consumers.
   * Browser-only: during prerender/SSR no snapshot is fetched and no SSE
   * connection is opened, so live telemetry is never baked into static HTML.
   */
  start(): void {
    if (!this.isBrowser || this.stop) {
      return;
    }
    this.stop = connectSiteAnalytics({
      snapshot: ({ stats, liveChannels }) => {
        this.siteStats.set(stats);
        this.liveChannels.set(liveChannels);
      },
      status: (status) => this.connectionStatus.set(status)
    });
  }

  private teardown(): void {
    this.stop?.();
    this.stop = null;
    this.connectionStatus.set('disconnected');
  }
}
