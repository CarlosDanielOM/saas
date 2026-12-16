import { LanguageService } from '../../services/language.service';
import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { map, Observable } from 'rxjs';

import { LinksService } from '../../services/links.service';
import {
  ApiEnvelope,
  ChannelExtensionItem,
  CreateChannelExtensionItemRequest,
  DimafxItemsResponse,
  DimafxOverlayStatus,
  DimafxQueue,
  DimafxTestTriggerResult,
  UpdateChannelExtensionItemRequest
} from './dimafx.model';

@Injectable({ providedIn: 'root' })
export class DimafxService {
  private readonly http = inject(HttpClient);
  private readonly language = inject(LanguageService);
  private readonly linksService = inject(LinksService);

  getItems(channelId: string): Observable<DimafxItemsResponse> {
    return this.http
      .get<ApiEnvelope<ChannelExtensionItem[]>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/items`)
      .pipe(
        map((response) => ({
          items: (response.data || []).map((item) => this.normalizeItem(item)),
          allowedBitPrices: (response.meta?.['allowedBitPrices'] as number[] | undefined) || [5, 10, 25, 50, 100]
        }))
      );
  }

  createItem(channelId: string, request: CreateChannelExtensionItemRequest): Observable<ChannelExtensionItem> {
    return this.http
      .post<ApiEnvelope<ChannelExtensionItem>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/items`, request)
      .pipe(map((response) => this.requireItem(response, this.language.translate('modules.dimafx.toasts.saveFailed'))));
  }

  updateItem(channelId: string, itemId: string, request: UpdateChannelExtensionItemRequest): Observable<ChannelExtensionItem> {
    return this.http
      .patch<ApiEnvelope<ChannelExtensionItem>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/items/${itemId}`, request)
      .pipe(map((response) => this.requireItem(response, this.language.translate('modules.dimafx.toasts.saveFailed'))));
  }

  deleteItem(channelId: string, itemId: string, refundSaved = false): Observable<void> {
    return this.http
      .delete<ApiEnvelope<{ id: string }>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/items/${itemId}`, {
        params: refundSaved ? { refundSaved: 'true' } : undefined
      })
      .pipe(
        map((response) => {
          if (response.error) throw new Error(response.message || this.language.translate('modules.dimafx.toasts.deleteFailed'));
        })
      );
  }

  getOverlayStatus(channelId: string): Observable<DimafxOverlayStatus> {
    return this.http
      .get<ApiEnvelope<DimafxOverlayStatus>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/overlay-status`)
      .pipe(
        map((response) => {
          if (response.error || !response.data) throw new Error(response.message || this.language.translate('modules.dimafx.toasts.loadFailed'));
          return response.data;
        })
      );
  }

  // Twitch extension rule 7.4: the streamer can see and remove viewer plays.
  getQueue(channelId: string): Observable<DimafxQueue> {
    return this.http
      .get<ApiEnvelope<DimafxQueue>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/queue`)
      .pipe(
        map((response) => {
          if (response.error || !response.data) throw new Error(response.message || this.language.translate('modules.dimafx.queue.toasts.failed'));
          return { playing: response.data.playing ?? null, queued: response.data.queued ?? [] };
        })
      );
  }

  skipQueueEntry(channelId: string, id?: string): Observable<{ skipped: string | null }> {
    return this.http
      .post<ApiEnvelope<{ skipped: string | null }>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/queue/skip`, id ? { id } : {})
      .pipe(
        map((response) => {
          if (response.error || !response.data) throw new Error(response.message || this.language.translate('modules.dimafx.queue.toasts.failed'));
          return response.data;
        })
      );
  }

  clearQueue(channelId: string): Observable<{ removed: number }> {
    return this.http
      .post<ApiEnvelope<{ removed: number }>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/queue/clear`, {})
      .pipe(
        map((response) => {
          if (response.error || !response.data) throw new Error(response.message || this.language.translate('modules.dimafx.queue.toasts.failed'));
          return response.data;
        })
      );
  }

  testItem(channelId: string, itemId: string): Observable<DimafxTestTriggerResult> {
    return this.http
      .post<ApiEnvelope<DimafxTestTriggerResult>>(`${this.linksService.getApiUrl()}/extensions/dimafx/${channelId}/items/${itemId}/test`, {})
      .pipe(
        map((response) => {
          if (response.error || !response.data) throw new Error(response.message || this.language.translate('modules.dimafx.testFailed'));
          return response.data;
        })
      );
  }

  private requireItem(response: ApiEnvelope<ChannelExtensionItem>, fallbackMessage: string): ChannelExtensionItem {
    if (response.error || !response.data) {
      throw new Error(response.message || fallbackMessage);
    }
    return this.normalizeItem(response.data);
  }

  private normalizeItem(item: ChannelExtensionItem): ChannelExtensionItem {
    return {
      ...item,
      _id: String(item._id || item.id),
      id: String(item.id || item._id),
      assetID: item.assetID ? String(item.assetID) : null,
      bitsPrice: Number(item.bitsPrice || 0),
      durationMs: Number(item.durationMs || 0),
      // 0 is a real volume (silent); only a missing or unreadable value falls back to 100.
      volume: item.volume === null || item.volume === undefined || !Number.isFinite(Number(item.volume)) ? 100 : Number(item.volume),
      sortOrder: Number(item.sortOrder || 0),
      tts: item.tts ?? null,
      thumbnailUrl: item.thumbnailUrl || item.asset?.playbackUrl || '',
      mediaUrl: item.mediaUrl || item.asset?.playbackUrl || null
    };
  }
}
