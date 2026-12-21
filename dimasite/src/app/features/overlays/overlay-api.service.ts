import type { InteractionKind, InteractionReadinessSnapshot } from './overlay-interaction.model';
import type { QueueStatus, OverlayAction, OverlayScope } from './overlay-queue.model';
import { Injectable, inject } from '@angular/core';
import { HttpClient } from '@angular/common/http';
import { firstValueFrom, map, timeout } from 'rxjs';
import { LinksService } from '../../services/links.service';
import type { AlertDesign, OverlayScene, AlertEvent } from './overlay-model.generated';
export interface StudioState {
  schemaVersion: 1; revision: number; scenes: OverlayScene[]; designs: AlertDesign[];
  /** Save bodies only: 2 = this editor (layouts carry `sounds`; the legacy `sound` key is never sent). */
  writer?: number;
  /** Save bodies only: the site build that saved (admin client versions report). */
  build?: string;
  /** Server responses only: per overlay, whether OBS already plays its saved draft (publishing would change nothing). */
  live?: Record<string, boolean>;
}
/** The live status alone, for the saved draft at `revision`. */
export interface StudioLive { revision: number; live: Record<string, boolean> }
export interface OverlaySourceConnection {
  connected: boolean; connectedAt: number; disconnectedAt: number | null; lastReportAt: number | null; revision: number | null;
  status: 'reconnecting' | 'loading' | 'unresponsive' | 'updating' | 'ready';
  issue: 'snapshot' | 'event' | 'media' | 'autoplay' | null; issueAt: number | null; activationFailed: boolean; stateFailed: boolean; dropped?: number;
  /** What the page reported when it connected; null right after an API restart until it reconnects. Absent from older APIs. */
  protocol?: number | null; build?: string | null;
  /** The page runs an older version than the site: refreshing the OBS source loads the current one. */
  outdated?: boolean;
}
export interface OverlayConnections {
  checkedAt: number; pollingFailed: boolean;
  scenes: { id: string; published: boolean; revision: number; width: number; height: number; receives: string[]; sources: OverlaySourceConnection[] }[];
}
export type Snapshot = NonNullable<OverlayScene['published']>;
/** Why the logo banner earns no discount yet (dimabot/src/overlays/live/brand_banner.live.ts BANNER_REASONS). */
export type BrandBannerReason = 'not-published' | 'no-banner' | 'several-banners' | 'scene-too-small' | 'not-top' | 'hidden' | 'too-small' | 'aspect' | 'off-canvas'
  | 'no-source' | 'old-source' | 'no-report' | 'not-obs' | 'source-hidden' | 'updating' | 'source-size' | 'banner-hidden' | 'stream-offline';
/** The logo banner offer: verified now (since, which overlay and design), or the first thing to fix. */
export interface BrandBannerStatus {
  verified: boolean; since: number | null; sceneId: string | null; design: string | null;
  reason: BrandBannerReason | null; live: boolean; checkedAt: number; nextCheckMs: number;
}
@Injectable({ providedIn: 'root' })
export class OverlayApi {
  private readonly http = inject(HttpClient);
  readonly base = inject(LinksService).getApiUrl();
  request<T>(method: string, path: string, body?: unknown, timeoutMs = 20000): Promise<T> {
    return firstValueFrom(this.http.request<{ data: T }>(method, `${this.base}/overlay-studio/${path}`, { body }).pipe(timeout(timeoutMs), map(r => r.data)));
  }
  load(channel: string) { return this.request<StudioState>('GET', channel); }
  live(channel: string) { return this.request<StudioLive>('GET', `${channel}/live`); }
  twitchEvents(channel: string) { return this.request<InteractionReadinessSnapshot>('GET', `${channel}/twitch-events`); }
  activateTwitchEvents(channel: string, kind: InteractionKind) { return this.request<InteractionReadinessSnapshot>('POST', `${channel}/twitch-events/${kind}`, {}, 60000); }
  connections(channel: string) { return this.request<OverlayConnections>('GET', `${channel}/connections`); }
  brandBanner(channel: string, sceneId: string) { return this.request<BrandBannerStatus>('GET', `${channel}/brand-banner?scene=${encodeURIComponent(sceneId)}`); }
  queue(channel: string) { return this.request<QueueStatus>('GET', `${channel}/queue`); }
  control(channel: string, action: OverlayAction, platform: OverlayScope) { return this.request<QueueStatus>('POST', `${channel}/queue`, { action, platform }); }
  save(channel: string, state: StudioState) { return this.request<StudioState>('PUT', channel, state); }
  action(channel: string, scene: string, revision: number, action: 'publish' | 'rotate') { return this.request<StudioState>('POST', `${channel}/scenes/${scene}/${action}`, { revision }); }
  render(channel: string, texts: string[], kind: AlertEvent, user: string, amount: string, tier = '1000') { return this.request<string[]>('POST', `${channel}/preview`, { texts, kind, user, amount, tier }); }
}
