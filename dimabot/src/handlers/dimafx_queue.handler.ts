import { publishWidgetEvent, widgetsUse } from '../overlays/bridge.js';
import { getTwitchUserById } from '../functions/users/get_user_by_id.users.js';
import { randomUUID } from "node:crypto";
import fs from "fs/promises";

import type { IChannelExtensionItem } from "../schemas/channel_extension_item.schema.js";
import type { IMediaAsset } from "../schemas/media_asset.schema.js";
import { DimafxPlaybackSchema, type IDimafxPlayback } from "../schemas/dimafx_playback.schema.js";
import { refundDimafxOnce } from "../server/services/dimafx-fulfillment.service.js";
import { getChannelTtsSettings } from "../schemas/channel_tts_settings.schema.js";
import { getIO } from "../server/websocket.js";
import { buildMediaPlaybackUrl } from "../server/services/media_library.service.js";
import { kokoroTtsService } from "../server/services/tts/kokoro_tts.service.js";
import { resolveDimafxVoice } from "../server/services/dimafx.service.js";
import { resolveStandardVoice } from "../utils/tts/kokoro_voices.util.js";
import { getAudioFileDurationMs } from "../utils/tts/tts_playback_timeout.util.js";
import { promiseWithTimeout } from "../utils/tts/tts_deadline.util.js";
import { recordActivity } from "../utils/activity_log.js";
import { START_BUDGET_MS, goesThroughSources } from "../media_optimize/player_budget.js";
import { grantCopyReports } from "../media_optimize/copy_reports.js";

const LEASE_MS = 15_000;
const MAX_QUEUE_ITEMS = 25;
const TTS_SYNTHESIS_TIMEOUT_MS = 45_000;
const MIN_PLAYBACK_WAIT_MS = 2_000;
const MAX_PLAYBACK_WAIT_MS = 120_000;
const DEFAULT_MEDIA_WAIT_MS = 30_000;
const DEFAULT_IMAGE_WAIT_MS = 5_000;
const DEFAULT_TTS_WAIT_MS = 15_000;
const PLAYBACK_GRACE_MS = 750;
// Startup allowance added to every server deadline (it counts from dispatch); the player's ended/failed report still
// releases the queue early. A /media/:id image or video goes through /sources and may take the player's whole start
// budget (lookup + candidate step-down) before it starts: START_BUDGET_MS plus a margin. Everything else (TTS, audio,
// other links) plays as given with no start budget and keeps the plain allowance. goesThroughSources is the player's
// own rule (media-sources.js usesSources).
export const SOURCES_PLAYER_STARTUP_MS = START_BUDGET_MS + 500;
export const PLAIN_PLAYER_STARTUP_MS = 2_500;

/** The startup allowance for one dispatched link and type (see SOURCES_PLAYER_STARTUP_MS). */
export function playerStartupMs(url: string | undefined, mediaType: string | undefined): number {
  return goesThroughSources(url, mediaType) ? SOURCES_PLAYER_STARTUP_MS : PLAIN_PLAYER_STARTUP_MS;
}

export type DimafxQueueSource =
  | "bits_purchase"
  | "credit_purchase"
  | "redeem_saved"
  | "test";

export interface DimafxEnqueueInput {
  channelID: string;
  /** Stable ID for a purchase; retries return the original durable job. */
  triggerID?: string;
  item: IChannelExtensionItem;
  asset: IMediaAsset | null;
  /** Sanitized viewer text for custom TTS items. */
  viewerText?: string;
  /** Credits the viewer if the queued trigger fails before/during dispatch. */
  refundOnFailure?: { userID: string; priceBits: number };
  source: DimafxQueueSource;
  widget?: DimafxWidgetFacts;
}

export interface DimafxQueueItem {
  triggerID: string;
  channelID: string;
  itemID: string;
  name: string;
  category: string;
  mediaUrl?: string;
  mediaType?: string;
  volume: number;
  durationMs: number;
  tts?: { text: string; voice: string; language: "en" | "es" };
  refundOnFailure?: { userID: string; priceBits: number };
  source: DimafxQueueSource;
  enqueuedAt: number;
  /** Custom widget `dimafx` facts recorded at purchase: price paid (ledger), the buyer only when Twitch shared their identity, the viewer's own text. */
  widget?: DimafxWidgetFacts;
}
export interface DimafxWidgetFacts { bits: number | null; credits: number | null; buyerId: string | null; message: string | null }

export type DimafxEnqueueResult =
  | { ok: true; triggerID: string; queueLength: number; activeConnections: number }
  | { ok: false; status: number; message: string };

/** Persist before dispatch; claim without removing; finish only after playback. */
export class DimafxQueueHandler {
  private processingChannels = new Set<string>();
  private dispatchedTriggerIds = new Map<string, string>();
  private completionWaiters = new Map<string, () => void>();
  private ttsFiles = new Map<string, string>();
  private readonly owner = randomUUID();

  async isOverlayConnected(channelID: string): Promise<boolean> {
    return this.readySockets(channelID).length > 0;
  }

  private readySockets(channelID: string) {
    const sockets = getIO()?.of(`/overlays/dimafx/${channelID}`).sockets;
    return sockets ? [...sockets.values()].filter(socket => socket.connected && socket.data.dimafxReady) : [];
  }

  async existing(channelID: string, triggerID: string): Promise<DimafxEnqueueResult | null> {
    const job = await DimafxPlaybackSchema.findOne({ _id: triggerID, channelID }).lean();
    if (!job) return null;
    // Even refunded/completed jobs are receipts: never create the purchase again.
    return { ok: true, triggerID, queueLength: await this.queueLength(channelID), activeConnections: this.readySockets(channelID).length };
  }

  private queueLength(channelID: string): Promise<number> {
    return DimafxPlaybackSchema.countDocuments({ channelID, state: { $nin: ['completed', 'refunded'] } }).exec();
  }

  async enqueue(input: DimafxEnqueueInput): Promise<DimafxEnqueueResult> {
    const { channelID, item, asset } = input;
    const triggerID = input.triggerID || randomUUID();
    const existing = await this.existing(channelID, triggerID);
    if (existing) return existing;
    const isTts = item.category === 'tts';
    if (!isTts && !asset) return { ok: false, status: 500, message: 'DimaFX item has no playable media' };
    if (!await this.isOverlayConnected(channelID)) return { ok: false, status: 409, message: 'DimaFX overlay is disconnected' };
    if (await this.queueLength(channelID) >= MAX_QUEUE_ITEMS) return { ok: false, status: 429, message: 'DimaFX queue is full for this channel' };
    let tts: DimafxQueueItem['tts'];
    if (isTts) {
      const config = item.tts;
      const text = config?.mode === 'fixed' ? config.text : (input.viewerText || '');
      if (!text.trim()) return { ok: false, status: 400, message: 'TTS text is required for this item' };
      const language = config?.language === 'es' ? 'es' : 'en';
      // Empty = the channel's Standard voice for the item language; 'female'/'male' = that featured voice.
      const voice = resolveDimafxVoice(config?.voice, language) ?? (await getChannelTtsSettings(channelID, item.channelName || '')).voices[language];
      tts = { text: text.trim(), voice, language };
    }
    const payload: DimafxQueueItem = {
      triggerID, channelID, itemID: String(item._id), name: item.name, category: item.category,
      mediaUrl: asset ? buildMediaPlaybackUrl(asset._id) : undefined,
      mediaType: isTts ? 'audio/mpeg' : asset?.mimeType || item.mediaType,
      volume: Math.max(0, Math.min(100, Number(item.volume ?? 100))),
      durationMs: Math.max(0, Number(item.durationMs || 0)),
      ...(tts ? { tts } : {}),
      ...(input.refundOnFailure ? { refundOnFailure: input.refundOnFailure } : {}),
      source: input.source, enqueuedAt: Date.now(), ...(input.widget ? { widget: input.widget } : {}),
    };
    // _id is a built-in unique index. Upsert is safe even before custom indexes exist.
    try {
      await DimafxPlaybackSchema.updateOne({ _id: triggerID }, { $setOnInsert: { channelID, payload, state: 'queued', leaseOwner: '', leaseUntil: new Date(0) } }, { upsert: true });
    } catch (error) {
      if ((error as { code?: number }).code !== 11000) throw error;
    }
    void this.processNext(channelID);
    return { ok: true, triggerID, queueLength: await this.queueLength(channelID), activeConnections: this.readySockets(channelID).length };
  }

  async processNext(channelID: string): Promise<void> {
    if (this.processingChannels.has(channelID)) return;
    this.processingChannels.add(channelID);
    try {
      while (await this.isOverlayConnected(channelID)) {
        const first = await DimafxPlaybackSchema.findOne({ channelID, state: { $nin: ['completed', 'refunded'] } }).sort({ createdAt: 1, _id: 1 }).lean();
        if (!first) return;
        const job = await DimafxPlaybackSchema.findOneAndUpdate(
          { _id: first._id, state: { $nin: ['completed', 'refunded'] }, $or: [{ leaseUntil: { $lte: new Date() } }, { leaseOwner: this.owner }] },
          { $set: { leaseOwner: this.owner, leaseUntil: new Date(Date.now() + LEASE_MS) } }, { new: true },
        ).lean();
        // The previous process may still be alive. The connection poll retries
        // after its lease expires; never steal an active producer's work.
        if (!job) return;
        const heartbeat = setInterval(() => {
          void DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { leaseUntil: new Date(Date.now() + LEASE_MS) } }).catch(error => console.error('DimaFX lease renewal failed', error));
        }, LEASE_MS / 3);
        try {
          if (job.state === 'refunding') {
            await this.refundViewer(job);
            continue;
          }
          await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { state: 'playing' } });
          this.dispatchedTriggerIds.set(channelID, job._id);
          try {
            await this.dispatch(channelID, job.payload);
          } catch (error) {
            if (!await this.isOverlayConnected(channelID)) return;
            const failure = error instanceof Error ? error.message : String(error);
            await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: 'playing' }, { $set: { state: 'refunding', failure } });
            await this.refundViewer(job);
            continue;
          }
          // A disconnect cannot turn an unacknowledged purchase into success.
          // Keep its stable ID so the player can acknowledge/redeliver on reconnect.
          if (!await this.isOverlayConnected(channelID)) return;
          await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: 'playing' }, { $set: { state: 'completed' } });
        } finally {
          clearInterval(heartbeat);
          this.dispatchedTriggerIds.delete(channelID);
          await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { leaseOwner: '', leaseUntil: new Date(0) } });
        }
      }
    } catch (error) {
      // A storage failure leaves the durable job recoverable; it must not be
      // mistaken for a playback failure and refunded while still playing.
      console.error('DimaFX queue processing failed', { channelID, error });
    } finally {
      this.processingChannels.delete(channelID);
    }
  }

  /**
   * Custom widgets (`uses: dimafx`): once per purchase, outside the 5 s redelivery; never delays playback. The claim
   * lives on the playback job, so a job recovered after a restart or retried later isn't announced twice (at most once).
   */
  private publishWidget(channelID: string, item: DimafxQueueItem): void {
    if (!widgetsUse(channelID, 'dimafx')) return;
    const facts = item.widget, source = item.source === 'bits_purchase' ? 'bits' : item.source === 'credit_purchase' ? 'credits' : item.source === 'redeem_saved' ? 'saved' : 'test';
    void (async () => {
      const claimed = await DimafxPlaybackSchema.updateOne({ _id: item.triggerID, channelID, widgetSentAt: null }, { $set: { widgetSentAt: new Date() } });
      if (!claimed.modifiedCount) return;
      let user: { id: string; login: string; name: string } | null = null;
      if (facts?.buyerId) {
        const found = await Promise.race([getTwitchUserById(facts.buyerId).catch(() => null), new Promise<null>(resolve => setTimeout(() => resolve(null), 1500).unref())]);
        if (found && !found.error && found.data) user = { id: facts.buyerId, login: found.data.login, name: found.data.display_name };
      }
      publishWidgetEvent(channelID, 'dimafx', 'dimafx', { id: item.triggerID, item: { id: item.itemID, name: item.name, type: item.category }, source,
        bits: facts?.bits ?? null, credits: facts?.credits ?? null, user, message: facts?.message ?? null, at: Date.now(), test: item.source === 'test' });
    })().catch(() => {});
  }

  private async dispatch(channelID: string, queueItem: DimafxQueueItem): Promise<void> {
    let mediaUrl = queueItem.mediaUrl;
    let mediaType = queueItem.mediaType || "video/mp4";
    let playMs = this.playbackMs(queueItem);

    if (queueItem.tts) {
      const startedAt = Date.now();
      let synthesis: Awaited<ReturnType<typeof kokoroTtsService.synthesize>>;
      // Jobs stored before 2026-11-24 may carry a Piper voice: speak them with the Standard voice that replaced it.
      const voice = resolveStandardVoice(queueItem.tts.voice, queueItem.tts.language === "es" ? "es" : "en");
      // The timeout also stops the request, so no late file is written after a refund started.
      const deadline = new AbortController();
      const timer = setTimeout(() => deadline.abort(new Error("DimaFX TTS synthesis timed out")), TTS_SYNTHESIS_TIMEOUT_MS);
      try {
        synthesis = await promiseWithTimeout(
          kokoroTtsService.synthesize({
            signal: deadline.signal,
            deadlineAt: Date.now() + TTS_SYNTHESIS_TIMEOUT_MS,
            channelID,
            speechID: queueItem.triggerID,
            mode: "speak",
            provider: "kokoro",
            text: queueItem.tts.text,
            language: queueItem.tts.language,
            voice,
            outputPath: "",
          }),
          TTS_SYNTHESIS_TIMEOUT_MS,
          "DimaFX TTS synthesis timed out",
        );
      } catch (error) {
        synthesis = { error: true, message: error instanceof Error ? error.message : String(error) };
      } finally {
        clearTimeout(timer);
      }
      const failed = synthesis.error || !synthesis.outputPath || !synthesis.publicPath;
      // Extension voice is free and has no usage receipt; the owner's activity log is its only trace.
      recordActivity({
        kind: "voice", name: "kokoro", channelID, outcome: failed ? "failed" : "ok", reason: failed ? "synthesis_failed" : null,
        actor: queueItem.widget?.buyerId ? { id: queueItem.widget.buyerId } : null, ref: queueItem.triggerID,
        durationMs: Date.now() - startedAt,
        // A retried playback job synthesizes again; it is still one request.
        dedupeKey: `${queueItem.triggerID}:${failed ? "failed" : "ok"}`,
        data: { source: "dimafx", chars: Array.from(String(queueItem.tts.text ?? "")).length, voice,
          backend: synthesis.backend, fallbackReason: synthesis.fallbackReason, error: failed ? synthesis.message : undefined },
      });

      if (synthesis.error || !synthesis.outputPath || !synthesis.publicPath) {
        throw new Error(synthesis.message || "DimaFX TTS synthesis failed");
      }

      this.ttsFiles.set(`${channelID}:${queueItem.triggerID}`, synthesis.outputPath);
      mediaUrl = synthesis.publicPath;
      mediaType = synthesis.mimeType || "audio/mpeg";

      const probed = await getAudioFileDurationMs(synthesis.outputPath);
      playMs = probed > 0 ? probed : DEFAULT_TTS_WAIT_MS;
    }

    if (!mediaUrl) {
      this.scheduleTtsFileCleanup(channelID, queueItem.triggerID);
      throw new Error("DimaFX trigger has no media URL");
    }
    // Decided on the link and type the player receives.
    const waitMs = this.deadlineFor(playMs, mediaUrl, mediaType);

    // The overlay may have disconnected while TTS synthesis was running.
    if (!(await this.isOverlayConnected(channelID))) {
      this.scheduleTtsFileCleanup(channelID, queueItem.triggerID);
      throw new Error("DimaFX overlay disconnected before dispatch");
    }

    const body = {
      url: mediaUrl,
      mediaType,
      volume: queueItem.volume,
      source: "dimafx",
      itemID: queueItem.itemID,
      triggerID: queueItem.triggerID,
      name: queueItem.name,
      ...(queueItem.tts ? { text: queueItem.tts.text } : {}),
    };

    this.publishWidget(channelID, queueItem);
    try {
      const done = this.waitForCompletion(channelID, queueItem.triggerID, waitMs);
      const deliver = () => {
        const sockets = this.readySockets(channelID);
        for (const socket of sockets) socket.emit('dimafx-play', body);
        // Each page that got the item may report once how its file played (media_optimize/copy_reports.ts).
        if (sockets.length) grantCopyReports('dimafx', channelID, body.url, body.triggerID, sockets.length);
      };
      deliver();
      // Stable IDs let the OBS player reject duplicate deliveries, including
      // a lost acknowledgement or API restart during playback.
      const redelivery = setInterval(deliver, 5_000);
      console.log("DimaFX trigger dispatched", {
        channelID,
        triggerID: queueItem.triggerID,
        itemID: queueItem.itemID,
        source: queueItem.source,
        queuedMs: Date.now() - queueItem.enqueuedAt,
      });

      try { await done; } finally { clearInterval(redelivery); }
    } finally {
      this.scheduleTtsFileCleanup(channelID, queueItem.triggerID);
    }
  }

  /** Expected play time of a non-TTS item (its duration, else the image or media default). */
  private playbackMs(queueItem: DimafxQueueItem): number {
    const isImage = queueItem.category === "gif" || (queueItem.mediaType || "").startsWith("image");
    return queueItem.durationMs > 0
      ? queueItem.durationMs
      : isImage
        ? DEFAULT_IMAGE_WAIT_MS
        : DEFAULT_MEDIA_WAIT_MS;
  }

  /** Server-side deadline from dispatch: play time + grace (clamped), plus the player's startup allowance for this link. */
  private deadlineFor(playMs: number, url: string, mediaType: string): number {
    return this.clampWait(playMs + PLAYBACK_GRACE_MS) + playerStartupMs(url, mediaType);
  }

  private clampWait(value: number): number {
    return Math.min(MAX_PLAYBACK_WAIT_MS, Math.max(MIN_PLAYBACK_WAIT_MS, Math.ceil(value)));
  }

  /** Resolves on the overlay ack or when the duration timeout fires. */
  private waitForCompletion(channelID: string, triggerID: string, waitMs: number): Promise<void> {
    const waiterKey = `${channelID}:${triggerID}`;
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        this.completionWaiters.delete(waiterKey);
        resolve();
      }, waitMs);
      this.completionWaiters.set(waiterKey, () => {
        clearTimeout(timer);
        resolve();
      });
    });
  }

  /** Only authenticated, ready DimaFX sockets can complete their channel's job. */
  async handleTriggerEnded(channelID: string, triggerID?: string): Promise<void> {
    if (!triggerID || this.dispatchedTriggerIds.get(channelID) !== triggerID) return;
    await DimafxPlaybackSchema.updateOne(
      { _id: triggerID, channelID, leaseOwner: this.owner, state: 'playing' },
      { $set: { state: 'completed' } },
    );
    const key = `${channelID}:${triggerID}`;
    const waiter = this.completionWaiters.get(key);
    this.completionWaiters.delete(key);
    waiter?.();
  }

  async resumeIfIdle(channelID: string): Promise<void> {
    await this.processNext(channelID);
  }

  private async refundViewer(job: IDimafxPlayback): Promise<void> {
    const refund = job.payload.refundOnFailure;
    if (refund) await refundDimafxOnce(job.channelID, refund.userID, refund.priceBits, `refund:${job._id}`);
    await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { state: 'refunded' } });
  }

  private scheduleTtsFileCleanup(channelID: string, triggerID: string): void {
    const key = `${channelID}:${triggerID}`;
    const filePath = this.ttsFiles.get(key);
    if (!filePath) return;
    this.ttsFiles.delete(key);
    // Keep the file briefly so slow overlay fetches still succeed.
    setTimeout(() => {
      void fs.unlink(filePath).catch(() => {
        // Ignore missing temp files during delayed cleanup.
      });
    }, 120_000);
  }
}

const dimafxQueueHandler = new DimafxQueueHandler();

export { dimafxQueueHandler };
