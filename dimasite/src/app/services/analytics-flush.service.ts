import { Injectable } from '@angular/core';

/**
 * Code that is about to leave the site (Twitch sign-in, Polar checkout) awaits
 * `beforeLeaving()` so analytics can deliver events captured before PostHog finished
 * loading. AnalyticsService registers the waiter; it resolves at once when nothing is
 * pending. Kept separate from AnalyticsService so SessionAuthService (which
 * AnalyticsService depends on) can use it without a dependency cycle.
 */
@Injectable({ providedIn: 'root' })
export class AnalyticsFlushService {
  private waiter: (() => Promise<void>) | null = null;

  register(waiter: () => Promise<void>): void {
    this.waiter = waiter;
  }

  beforeLeaving(): Promise<void> {
    return this.waiter ? this.waiter() : Promise.resolve();
  }
}
