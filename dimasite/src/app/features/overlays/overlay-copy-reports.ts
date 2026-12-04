import { DOCUMENT } from '@angular/common';
import { DestroyRef, Injectable, inject } from '@angular/core';
import { copyReportPayload, prewarmHardwareDecode, type ShowingSummary } from './media-sources';

/** The socket event the API reads (dimabot/src/media_optimize/copy_reports.ts). */
export const MEDIA_PLAYED_EVENT = 'media-played';

interface ReportSocket { readonly connected: boolean; emit(event: string, ...args: unknown[]): unknown }

/**
 * Tells the API how each showing of a trigger file went on this OBS source (dimabot/MEDIA_OPTIMIZE.md → Copy reports):
 * the copy that played, its start time, stalls, dropped frames and hardware decode, once when the showing ends; never
 * a URL. Provided only by the OBS page (overlay-runtime.component.ts), so the Studio editor, its previews and the
 * website never report; players inject it optionally. Showings still running when the page closes report what they
 * measured (best effort). A report while the socket is down is dropped (it is a debugging aid).
 */
@Injectable()
export class MediaCopyReports {
  private socket: ReportSocket | null = null;
  private readonly open = new Set<() => void>();
  readonly flush = (): void => { for (const finish of [...this.open]) { try { finish(); } catch { /* the others still report */ } } };

  constructor() {
    const view = inject(DOCUMENT).defaultView;
    view?.addEventListener('pagehide', this.flush);
    // The OBS page asks the hardware decode checks at load: reports then carry `hw` at once, and copy choice doesn't wait.
    prewarmHardwareDecode();
    inject(DestroyRef).onDestroy(() => view?.removeEventListener('pagehide', this.flush));
  }

  attach(socket: ReportSocket): void { this.socket = socket; }

  /** A showing runs: `finish` ends it on page unload; call the returned function once it ended by itself. */
  track(finish: () => void): () => void {
    this.open.add(finish);
    return () => { this.open.delete(finish); };
  }

  report(assetId: string, summary: ShowingSummary, eventId: string | null): void {
    const socket = this.socket;
    if (!socket?.connected) return;
    socket.emit(MEDIA_PLAYED_EVENT, copyReportPayload(assetId, summary, playId(), eventId));
  }
}

/** Random per showing (the API dedupes a repeated report of it). */
function playId(): string {
  return typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`;
}
