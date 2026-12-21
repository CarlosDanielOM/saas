import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { LinksService } from './links.service';
import { Envelope } from './api-util';

/** One stretch of time the API saw the logo banner on a live stream. */
export interface BrandBannerSession {
  /** Banner id, e.g. "03". */
  design: string;
  startedAt: string;
  /** null while it is still showing. */
  endedAt: string | null;
  endReason: string | null;
}

/**
 * A channel's DomDimaBot logo banner (10% off AI credits while it shows on a live stream).
 * Backend: `dimabot/src/server/routes/admin_site/brand_banner.route.ts`; reasons in `overlays/live/brand_banner.live.ts`.
 */
export interface BrandBannerReport {
  /** The discount applies right now. */
  verified: boolean;
  /** Unix ms; null unless verified. */
  since: number | null;
  design: string | null;
  /** The first thing missing in what OBS has open; null when verified or about to be. */
  reason: string | null;
  live: boolean;
  /** Newest first, at most 10. */
  sessions: BrandBannerSession[];
}

/** A channel getting the discount right now. */
export interface BrandBannerChannel {
  channelID: string;
  login: string | null;
  design: string;
  /** Unix ms. */
  since: number;
  viewers: number | null;
}

@Injectable({ providedIn: 'root' })
export class BrandBannerApiService {
  private readonly http = inject(HttpClient);
  private readonly links = inject(LinksService);

  /** `GET /admin-site/brand-banners` (owner only, read-only): every channel showing the banner now. */
  showing(): Observable<Envelope<{ channels: BrandBannerChannel[] }>> {
    return this.http.get<Envelope<{ channels: BrandBannerChannel[] }>>(`${this.links.getApiUrl()}/admin-site/brand-banners`);
  }

  /** `GET /admin-site/users/:channelID/brand-banner` (owner only, read-only). */
  report(channelID: string): Observable<Envelope<BrandBannerReport>> {
    return this.http.get<Envelope<BrandBannerReport>>(`${this.links.getApiUrl()}/admin-site/users/${encodeURIComponent(channelID)}/brand-banner`);
  }
}
