import { HttpClient } from '@angular/common/http';
import { Injectable, inject, untracked } from '@angular/core';
import { defer, filter, type Observable, share, tap } from 'rxjs';

import { LinksService } from './links.service';
import { SessionAuthService, type StoredSession } from './session-auth.service';

type InsightsResponse<T> = { error: boolean; data: T };

/** Paired dashboard cards share only overlapping reads of the same report. */
@Injectable({ providedIn: 'root' })
export class DashboardInsightsService {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);
  private readonly auth = inject(SessionAuthService);
  private readonly inFlight = new Map<string, {
    session: StoredSession;
    request: Observable<InsightsResponse<unknown>>;
  }>();

  get<T>(channelID: string, days: number, excludeRaids: boolean): Observable<InsightsResponse<T>> {
    const url = `${this.links.getApiUrl()}/dashboard/${channelID}/insights?days=${days}&raids=${excludeRaids ? 'exclude' : 'include'}`;
    return this.read<T>(url);
  }

  activity<T>(channelID: string, days: number, scope: 'streamer' | 'all'): Observable<InsightsResponse<T>> {
    return this.read<T>(`${this.links.getApiUrl()}/dashboard/${channelID}/activity?days=${days}&emoteScope=${scope}`);
  }

  private read<T>(url: string): Observable<InsightsResponse<T>> {
    return defer(() => {
      // Sample at subscription like the auth interceptor, outside the cards' effects.
      const session = untracked(() => this.auth.getSessionSnapshot());
      if (!session) return this.http.get<InsightsResponse<T>>(url);

      const pending = this.inFlight.get(url);
      if (pending?.session === session) return pending.request as Observable<InsightsResponse<T>>;

      const remove = () => {
        if (this.inFlight.get(url)?.request === request) this.inFlight.delete(url);
      };
      const request = this.http.get<InsightsResponse<T>>(url).pipe(
        // Discard a late response after logout or a new login. Permission updates
        // can replace the session object during an otherwise valid request.
        filter(() => {
          const current = untracked(() => this.auth.getSessionSnapshot());
          return current?.token === session.token && current.createdAt === session.createdAt;
        }),
        tap({ next: remove, error: remove, complete: remove, unsubscribe: remove }),
        share()
      );
      this.inFlight.set(url, { session, request });
      return request;
    });
  }
}
