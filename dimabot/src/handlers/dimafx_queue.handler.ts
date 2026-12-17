import { publishWidgetEvent, widgetsUse } from '../overlays/bridge.js';
import { getTwitchUserById } from '../functions/users/get_user_by_id.users.js';
import { randomUUID } from "node:crypto";
import fs from "fs/promises";

import type { DimafxTextDecision } from '../utils/moderation/dimafx_tts.js';
import type { IChannelExtensionItem } from "../schemas/channel_extension_item.schema.js";
import type { IMediaAsset } from "../schemas/media_asset.schema.js";
import { DimafxPlaybackSchema, DimafxQueueGateSchema, type IDimafxPlayback } from "../schemas/dimafx_playback.schema.js";
import { makeGoodDimafx } from "../server/services/dimafx-fulfillment.service.js";
import { dimafxTextLimit } from '../server/services/dimafx.service.js';
import * as speechUsage from '../utils/tts_usage.js';
import { getIO } from "../server/websocket.js";
import { buildMediaPlaybackUrl } from "../server/services/media_library.service.js";
import { kokoroTtsService } from "../server/services/tts/kokoro_tts.service.js";
import { fishTtsService } from "../server/services/tts/fish_tts.service.js";
import {
  DIMAFX_FISH_UNAVAILABLE, chargeDimafxFishSpeech, checkDimafxFishBilling, prepareDimafxFishText, resolveDimafxSpeechVoice,
  type DimafxVoiceProvider,
} from "../server/services/dimafx-voices.service.js";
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
const REDELIVERY_MS = 5_000;
const TERMINAL_STATES: IDimafxPlayback['state'][] = ['completed', 'refunded', 'removed_by_broadcaster'];
// Viewer text plays only on a player that shows the viewer's name (dimafx-ready { captions: true }). When the only
// connected players are older pages that can't, the job at the head of the queue waits this long for an updated one
// (a browser source refresh), then is made good so the plays behind it are not stuck.
export const CAPTION_PLAYER_WAIT_MS = 30_000;
// Each ready player polls every 2 s; a longer gap means no player was connected, which starts the wait again.
const CAPTION_POLL_GAP_MS = 6_000;
export const CAPTION_PLAYER_FAILURE = 'OBS player cannot show viewer names; refresh the DimaFX browser source';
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
  /** Verified Bits from the ledger or a consumed saved Bits copy. */
  fundedBits?: number;
  channelID: string;
  /** Stable ID for a purchase; retries return the original durable job. */
  triggerID?: string;
  item: IChannelExtensionItem;
  asset: IMediaAsset | null;
  /** Sanitized viewer text for custom TTS items. */
  viewerText?: string;
  /** Credits the viewer if the queued trigger fails before/during dispatch. */
  cooldownOwner?: string;
  refundOnFailure?: { userID: string; priceBits: number };
  source: DimafxQueueSource;
  moderation?: DimafxTextDecision;
  viewerUserID?: string;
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
  /**
   * `provider` absent = the Standard voice (jobs stored before AI Voices). `fish`: `voice` is the Fish reference id,
   * chosen by the streamer on the item and paid by the streamer in AI credits per play.
   */
  tts?: { text: string; voice: string; language: "en" | "es"; provider?: DimafxVoiceProvider };
  ttsMode?: "fixed" | "custom";
  /** Planned coverage. Only completed synthesis has a corresponding usage receipt. */
  speechCoverage?: ReturnType<typeof speechUsage.dimafxFishCoverage>;
  cooldownOwner?: string;
  refundOnFailure?: { userID: string; priceBits: number };
  source: DimafxQueueSource;
  enqueuedAt: number;
  viewer?: { userID: string; name: string; text: string };
  moderation?: DimafxTextDecision;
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
  private completionWaiters = new Map<string, (failure?: string) => void>();
  private ttsFiles = new Map<string, string>();
  /** One stop per running dispatch: a skip aborts it, so it can neither deliver nor redeliver afterwards. */
  private dispatchStops = new Map<string, AbortController>();
  /** Head jobs waiting for a player that shows viewer names (see CAPTION_PLAYER_WAIT_MS). */
  private captionWaits = new Map<string, { since: number; seen: number }>();
  private readonly owner = randomUUID();

  async isOverlayConnected(channelID: string): Promise<boolean> {
    return this.readySockets(channelID).length > 0;
  }

  /**
   * Players are connected, but none of them can show viewer names (pages loaded before captions existed): viewer
   * text can't play until the streamer refreshes the DimaFX browser source. For the dashboard's warning.
   */
  playerUpdateNeeded(channelID: string): boolean {
    return this.readySockets(channelID).length > 0 && this.readySockets(channelID, true).length === 0;
  }

  private readySockets(channelID: string, requireCaptions = false) {
    const sockets = getIO()?.of(`/overlays/dimafx/${channelID}`).sockets;
    return sockets ? [...sockets.values()].filter(socket => socket.connected && socket.data.dimafxReady && (!requireCaptions || socket.data.dimafxCaptions)) : [];
  }

  /**
   * Whether a head job that needs captions has waited CAPTION_PLAYER_WAIT_MS while only players that can't show them
   * were connected. Called on every pass of processNext (each ready player polls every 2 s).
   */
  private captionWaitExpired(channelID: string, triggerID: string, now = Date.now()): boolean {
    // Entries of jobs skipped or recovered elsewhere meanwhile; deleting while iterating a Map is safe.
    for (const [staleKey, stale] of this.captionWaits) if (now - stale.seen > 10 * CAPTION_POLL_GAP_MS) this.captionWaits.delete(staleKey);
    const key = `${channelID}:${triggerID}`;
    const wait = this.captionWaits.get(key);
    if (!wait || now - wait.seen > CAPTION_POLL_GAP_MS) {
      if (!wait) console.warn('DimaFX viewer text waits for an OBS player that shows viewer names', { channelID, triggerID });
      this.captionWaits.set(key, { since: now, seen: now });
      return false;
    }
    wait.seen = now;
    return now - wait.since >= CAPTION_PLAYER_WAIT_MS;
  }

  async outcome(channelID: string, triggerID: string) {
    return DimafxPlaybackSchema.findOne({ _id: triggerID, channelID }).lean();
  }

  private async persistReservation(channelID: string, payload: DimafxQueueItem): Promise<void> {
    try {
      await DimafxPlaybackSchema.updateOne({ _id: payload.triggerID }, { $setOnInsert: {
        channelID, payload, state: 'queued', leaseOwner: '', leaseUntil: new Date(0),
      } }, { upsert: true });
    } catch (error) { if ((error as { code?: number }).code !== 11000) throw error; }
  }

  /** Inserts the job of every reserved slot that lacks one, and frees the slots of finished jobs. */
  private async recoverAdmissions(channelID: string): Promise<void> {
    const gate = await DimafxQueueGateSchema.findById(channelID).lean();
    for (const payload of gate?.slots || []) {
      await this.persistReservation(channelID, payload as DimafxQueueItem);
      const job = await this.outcome(channelID, payload.triggerID);
      if (job && TERMINAL_STATES.includes(job.state)) {
        await DimafxQueueGateSchema.updateOne({ _id: channelID }, { $pull: { slots: { triggerID: job._id } } });
      }
    }
  }

  /** One bounded admission: the reservation and its immutable payload in ONE gate document update. */
  private admit(channelID: string, payload: DimafxQueueItem) {
    return DimafxQueueGateSchema.updateOne(
      { _id: channelID, 'slots.triggerID': { $ne: payload.triggerID }, [`slots.${MAX_QUEUE_ITEMS - 1}`]: { $exists: false } },
      { $push: { slots: payload } },
    );
  }

  async existing(channelID: string, triggerID: string): Promise<DimafxEnqueueResult | null> {
    let job = await this.outcome(channelID, triggerID);
    if (!job) {
      const gate = await DimafxQueueGateSchema.findOne({ _id: channelID, 'slots.triggerID': triggerID }).lean();
      const reserved = gate?.slots.find(payload => payload.triggerID === triggerID);
      if (!reserved) return null;
      await this.persistReservation(channelID, reserved as DimafxQueueItem);
      job = await this.outcome(channelID, triggerID);
      if (!job) throw new Error('DimaFX reserved playback could not be recovered');
    }
    // Even refunded/completed jobs are receipts: never create the purchase again.
    return { ok: true, triggerID, queueLength: await this.queueLength(channelID), activeConnections: this.readySockets(channelID).length };
  }

  private queueLength(channelID: string): Promise<number> {
    return DimafxPlaybackSchema.countDocuments({ channelID, state: { $nin: TERMINAL_STATES } }).exec();
  }

  async enqueue(input: DimafxEnqueueInput): Promise<DimafxEnqueueResult> {
    const { channelID, item, asset } = input;
    const triggerID = input.triggerID || randomUUID();
    const existing = await this.existing(channelID, triggerID);
    if (existing) return existing;
    const isTts = item.category === 'tts';
    if (!isTts && !asset) return { ok: false, status: 500, message: 'DimaFX item has no playable media' };
    if (!await this.isOverlayConnected(channelID)) return { ok: false, status: 409, message: 'DimaFX overlay is disconnected' };

    let tts: DimafxQueueItem['tts'];
    let speechCoverage: DimafxQueueItem['speechCoverage'];
    if (isTts) {
      const config = item.tts;
      const mode = config?.mode === 'fixed' ? 'fixed' : 'custom';
      let text = (mode === 'fixed' ? config?.text ?? '' : (input.viewerText || '')).trim();
      if (!text) return { ok: false, status: 400, message: 'TTS text is required for this item' };
      if (mode === 'custom' && text.length > dimafxTextLimit(config)) return { ok: false, status: 400, message: 'Message exceeds the limit for this item' };
      const language = config?.language === 'es' ? 'es' : 'en';
      // The streamer's voice for this item (dimafx-voices.service.ts); the viewer never picks it.
      const speech = await resolveDimafxSpeechVoice(channelID, item.channelName || '', config?.voice, language);
      if (!speech) return { ok: false, status: 400, message: 'This item has an invalid voice' };
      if (speech.provider === 'fish') {
        // Only the tags the channel allows reach the AI Voice; the spoken text is also what the player shows.
        text = await prepareDimafxFishText(channelID, item.channelName || '', text, mode, mode === 'fixed' ? 500 : dimafxTextLimit(config));
        if (!text) return { ok: false, status: 400, message: 'TTS text is required for this item' };
        const bits = input.source === 'bits_purchase' || input.source === 'redeem_saved' ? input.fundedBits : undefined;
        speechCoverage = speechUsage.dimafxFishCoverage(text.length, bits);
        const billing = await checkDimafxFishBilling(channelID, undefined, {}, speechCoverage.netCredits === 0);
        if (!billing.ok) return { ok: false, status: billing.reason === 'credit_check_failed' ? 503 : 402, message: DIMAFX_FISH_UNAVAILABLE[billing.reason] };
      }
      tts = { text, voice: speech.voice, language, ...(speech.provider === 'fish' ? { provider: 'fish' as const } : {}) };
    }
    let viewer: DimafxQueueItem['viewer'];
    if (isTts && item.tts?.mode !== 'fixed') {
      if (!input.viewerUserID || !input.moderation?.allowed) return { ok: false, status: 403, message: 'Viewer text requires shared identity and an allowed moderation decision' };
      if (!this.readySockets(channelID, true).length) return { ok: false, status: 409, message: 'Update the DimaFX OBS player to show viewer attribution' };
      for (let attempt = 0; attempt < 2 && !viewer; attempt++) {
        const found = await promiseWithTimeout(getTwitchUserById(input.viewerUserID), 2_000, 'DimaFX username lookup timed out').catch(() => null);
        const name = found && !found.error && found.data ? found.data.display_name || found.data.login : '';
        if (typeof name === 'string' && name.trim()) viewer = { userID: input.viewerUserID, name: name.trim().slice(0, 80), text: tts!.text };
      }
      if (!viewer) return { ok: false, status: 503, message: 'DimaFX cannot verify the viewer Twitch username' };
    }
    const payload: DimafxQueueItem = {
      triggerID, channelID, itemID: String(item._id), name: item.name, category: item.category,
      mediaUrl: asset ? buildMediaPlaybackUrl(asset._id) : undefined,
      mediaType: isTts ? 'audio/mpeg' : asset?.mimeType || item.mediaType,
      volume: Math.max(0, Math.min(100, Number(item.volume ?? 100))),
      durationMs: Math.max(0, Number(item.durationMs || 0)),
      ...(tts ? { tts, ttsMode: item.tts?.mode === 'fixed' ? 'fixed' as const : 'custom' as const } : {}),
      ...(speechCoverage ? { speechCoverage } : {}),
      ...(input.cooldownOwner ? { cooldownOwner: input.cooldownOwner } : {}),
      ...(input.refundOnFailure ? { refundOnFailure: input.refundOnFailure } : {}),
      ...(viewer ? { viewer } : {}), ...(input.moderation ? { moderation: input.moderation } : {}),
      source: input.source, enqueuedAt: Date.now(), ...(input.widget ? { widget: input.widget } : {}),
    };
    // Seed once with any jobs accepted before this release.
    const gate = await DimafxQueueGateSchema.findById(channelID).lean();
    if (!gate) {
      const legacy = await DimafxPlaybackSchema.find({ channelID, state: { $nin: TERMINAL_STATES } }).lean();
      try { await DimafxQueueGateSchema.updateOne({ _id: channelID }, { $setOnInsert: { slots: legacy.map(job => job.payload) } }, { upsert: true }); }
      catch (error) { if ((error as { code?: number }).code !== 11000) throw error; }
    }
    let admitted = await this.admit(channelID, payload);
    if (!admitted.modifiedCount) {
      const duplicate = await this.existing(channelID, triggerID);
      if (duplicate) return duplicate;
      // A full gate may still hold slots of finished plays (a crash between finishing and freeing the slot): free
      // those, then try once more before turning the viewer away.
      await this.recoverAdmissions(channelID);
      admitted = await this.admit(channelID, payload);
      if (!admitted.modifiedCount) {
        const retried = await this.existing(channelID, triggerID);
        if (retried) return retried;
        return { ok: false, status: 429, message: 'DimaFX queue is full for this channel' };
      }
    }
    await this.persistReservation(channelID, payload);
    void this.processNext(channelID);
    return { ok: true, triggerID, queueLength: await this.queueLength(channelID), activeConnections: this.readySockets(channelID).length };
  }

  async processNext(channelID: string): Promise<void> {
    if (this.processingChannels.has(channelID)) return;
    this.processingChannels.add(channelID);
    try {
      await this.recoverAdmissions(channelID);
      while (await this.isOverlayConnected(channelID)) {
        const first = await DimafxPlaybackSchema.findOne({ channelID, state: { $nin: TERMINAL_STATES } }).sort({ createdAt: 1, _id: 1 }).lean();
        if (!first) return;
        // Viewer text never plays without the viewer's name on screen. Wait (bounded) for a player that shows it.
        const captionsMissing = Boolean(first.payload.viewer) && first.state !== 'refunding' && !this.readySockets(channelID, true).length;
        if (captionsMissing && !this.captionWaitExpired(channelID, first._id)) return;
        if (!captionsMissing) this.captionWaits.delete(`${channelID}:${first._id}`);
        const job = await DimafxPlaybackSchema.findOneAndUpdate(
          { _id: first._id, state: { $nin: TERMINAL_STATES }, $or: [{ leaseUntil: { $lte: new Date() } }, { leaseOwner: this.owner }] },
          { $set: { leaseOwner: this.owner, leaseUntil: new Date(Date.now() + LEASE_MS) } }, { new: true },
        ).lean();
        // The previous process may still be alive. The connection poll retries
        // after its lease expires; never steal an active producer's work.
        if (!job) return;
        const heartbeat = setInterval(() => {
          void DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { leaseUntil: new Date(Date.now() + LEASE_MS) } }).catch(error => console.error('DimaFX lease renewal failed', error));
        }, LEASE_MS / 3);
        try {
          if (job.payload.tts && !job.payload.ttsMode) {
            await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: { $in: ['queued', 'playing', 'refunding'] } }, { $set: { state: 'refunding', failure: 'Legacy speech lacks verified viewer attribution' } });
            await this.refundViewer(job); continue;
          }
          if (job.state === 'refunding') {
            await this.refundViewer(job);
            continue;
          }
          if (captionsMissing && !this.readySockets(channelID, true).length) {
            // Bounded: made good once, so the plays behind it go on the players that are connected.
            console.warn('DimaFX viewer text made good: no connected OBS player shows viewer names', { channelID, triggerID: job._id });
            this.captionWaits.delete(`${channelID}:${job._id}`);
            await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: { $in: ['queued', 'playing'] } }, { $set: { state: 'refunding', failure: CAPTION_PLAYER_FAILURE } });
            await this.refundViewer(job); continue;
          }
          const started = await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: { $in: ['queued', 'playing'] } }, { $set: { state: 'playing' } });
          if (!started.matchedCount) continue;
          this.dispatchedTriggerIds.set(channelID, job._id);
          const stopKey = `${channelID}:${job._id}`;
          const stop = new AbortController();
          this.dispatchStops.set(stopKey, stop);
          try {
            const running = this.dispatch(channelID, job.payload, stop.signal);
            // A skipped dispatch may still settle after the race below; it can no longer deliver (see dispatch).
            running.catch(() => {});
            await Promise.race([running, new Promise<void>(resolve => {
              if (stop.signal.aborted) resolve(); else stop.signal.addEventListener('abort', () => resolve(), { once: true });
            })]);
          } catch (error) {
            // Skipped by the broadcaster: removed, never made good.
            if (stop.signal.aborted) continue;
            const failure = error instanceof Error ? error.message : String(error);
            await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: 'playing' }, { $set: { state: 'refunding', failure } });
            await this.refundViewer(job);
            continue;
          } finally {
            if (this.dispatchStops.get(stopKey) === stop) this.dispatchStops.delete(stopKey);
          }
          // A disconnect cannot turn an unacknowledged purchase into success.
          // Keep its stable ID so the player can acknowledge/redeliver on reconnect.
          if (!await this.isOverlayConnected(channelID)) return;
          await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner, state: 'playing' }, { $set: { state: 'completed' } });
        } finally {
          clearInterval(heartbeat);
          this.dispatchedTriggerIds.delete(channelID);
          await DimafxPlaybackSchema.updateOne({ _id: job._id, leaseOwner: this.owner }, { $set: { leaseOwner: '', leaseUntil: new Date(0) } });
          const terminal = await this.outcome(channelID, job._id);
          if (terminal && TERMINAL_STATES.includes(terminal.state)) {
            await DimafxQueueGateSchema.updateOne({ _id: channelID }, { $pull: { slots: { triggerID: job._id } } });
          }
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
    // Free plays share the purchase path but get server IDs starting with "free-".
    const facts = item.widget, source = item.source === 'bits_purchase' ? item.triggerID.startsWith('free-') ? 'free' : 'bits' : item.source === 'credit_purchase' ? 'credits' : item.source === 'redeem_saved' ? 'saved' : 'test';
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

  /**
   * Synthesizes (TTS), delivers and waits for the player's report. `stop` (a broadcaster skip) ends it at any point:
   * the speech request is aborted, and nothing is delivered or redelivered once it fired.
   */
  private async dispatch(channelID: string, queueItem: DimafxQueueItem, stop?: AbortSignal): Promise<void> {
    let mediaUrl = queueItem.mediaUrl;
    let mediaType = queueItem.mediaType || "video/mp4";
    let playMs = this.playbackMs(queueItem);
    const key = `${channelID}:${queueItem.triggerID}`;

    try {
      if (queueItem.tts) {
        const startedAt = Date.now();
        const fish = queueItem.tts.provider === "fish";
        let synthesis: Awaited<ReturnType<typeof kokoroTtsService.synthesize>>;
        // Jobs stored before 2026-11-24 may carry a Piper voice: speak them with the Standard voice that replaced it.
        const voice = fish ? queueItem.tts.voice : resolveStandardVoice(queueItem.tts.voice, queueItem.tts.language === "es" ? "es" : "en");
        const actorID = queueItem.viewer?.userID ?? queueItem.widget?.buyerId ?? null;
        let billing: Awaited<ReturnType<typeof checkDimafxFishBilling>> | null = null;
        if (fish) {
          // Recheck the uncovered amount in case credits ran out in the queue.
          const coverage = speechUsage.dimafxFishCoverage(queueItem.tts.text.length, queueItem.speechCoverage?.fundedBits);
          billing = await checkDimafxFishBilling(channelID, stop, {}, coverage.netCredits === 0);
          if (stop?.aborted) return;
          if (!billing.ok) {
            recordActivity({
              kind: "voice", name: "fish", channelID, outcome: "skipped", reason: billing.reason,
              actor: actorID ? { id: actorID } : null, ref: queueItem.triggerID, durationMs: Date.now() - startedAt,
              dedupeKey: `${queueItem.triggerID}:skipped`, data: { source: "dimafx", chars: queueItem.tts.text.length, voice },
            });
            throw new Error(DIMAFX_FISH_UNAVAILABLE[billing.reason]);
          }
        }
        // The timeout (or a skip) also stops the request, so no late file is written after a refund or skip started.
        const deadline = new AbortController();
        const timer = setTimeout(() => deadline.abort(new Error("DimaFX TTS synthesis timed out")), TTS_SYNTHESIS_TIMEOUT_MS);
        try {
          synthesis = await promiseWithTimeout(
            (fish ? fishTtsService : kokoroTtsService).synthesize({
              signal: stop ? AbortSignal.any([deadline.signal, stop]) : deadline.signal,
              deadlineAt: Date.now() + TTS_SYNTHESIS_TIMEOUT_MS,
              channelID,
              speechID: queueItem.triggerID,
              mode: "speak",
              provider: fish ? "fish" : "kokoro",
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
        // A request the skip aborted is the broadcaster's choice, not a voice failure.
        const skipped = failed && stop?.aborted === true;
        const outcome = skipped ? "skipped" : failed ? "failed" : "ok";
        // The Standard voice is free here and has no usage receipt; the owner's activity log is its only trace. An AI
        // Voice also gets its usage receipt below.
        recordActivity({
          kind: "voice", name: fish ? "fish" : "kokoro", channelID, outcome, reason: skipped ? "removed_by_broadcaster" : failed ? "synthesis_failed" : null,
          actor: queueItem.widget?.buyerId ? { id: queueItem.widget.buyerId } : null, ref: queueItem.triggerID,
          durationMs: Date.now() - startedAt,
          // A retried playback job synthesizes again; it is still one request.
          dedupeKey: `${queueItem.triggerID}:${outcome}`,
          data: { source: "dimafx", chars: fish ? String(queueItem.tts.text ?? "").length : Array.from(String(queueItem.tts.text ?? "")).length, voice,
            ...(fish && !failed && queueItem.speechCoverage ? {
              fundedBits: String(queueItem.speechCoverage.fundedBits),
              grossCredits: String(queueItem.speechCoverage.grossCredits),
              coveredCredits: String(queueItem.speechCoverage.coveredCredits),
              netCredits: String(queueItem.speechCoverage.netCredits),
            } : {}),
            backend: fish ? synthesis.providerCost?.backend : synthesis.backend, fallbackReason: synthesis.fallbackReason, error: failed && !skipped ? synthesis.message : undefined },
        });
        if (skipped) return;

        if (synthesis.error || !synthesis.outputPath || !synthesis.publicPath) {
          // An AI Voice that fails is never replaced by another voice: the play fails and the viewer is made good.
          throw new Error(synthesis.message || "DimaFX TTS synthesis failed");
        }
        if (fish && billing?.ok) {
          // Once per play (one usage entry per trigger ID): a retried or recovered job is not charged again. Charged
          // as soon as the provider produced the audio, also when a skip arrives afterwards (the provider charged us).
          // Usage that cannot be recorded durably fails the play.
          this.ttsFiles.set(key, synthesis.outputPath);
          await chargeDimafxFishSpeech({ channelID, streamer: billing.streamer, triggerID: queueItem.triggerID, text: queueItem.tts.text,
            ...(queueItem.speechCoverage?.fundedBits ? { fundedBits: queueItem.speechCoverage.fundedBits } : {}),
            voice, providerCost: synthesis.providerCost, actorID });
          if (stop?.aborted) return;
        }

        this.ttsFiles.set(key, synthesis.outputPath);
        mediaUrl = synthesis.publicPath;
        mediaType = synthesis.mimeType || "audio/mpeg";

        const probed = await getAudioFileDurationMs(synthesis.outputPath);
        playMs = probed > 0 ? probed : DEFAULT_TTS_WAIT_MS;
      }

      if (!mediaUrl) throw new Error("DimaFX trigger has no media URL");
      // Decided on the link and type the player receives.
      const waitMs = this.deadlineFor(playMs, mediaUrl, mediaType);
      if (stop?.aborted) return;

      // The overlay may have disconnected while TTS synthesis was running.
      if (!(await this.isOverlayConnected(channelID))) throw new Error("DimaFX overlay disconnected before dispatch");
      // A skip during the checks above, or one handled by another API process (its stop signal can't reach this one).
      if ((await this.outcome(channelID, queueItem.triggerID))?.state === 'removed_by_broadcaster' || stop?.aborted) return;

      const body = {
        url: mediaUrl,
        mediaType,
        volume: queueItem.volume,
        durationMs: queueItem.durationMs,
        timeoutMs: waitMs,
        source: "dimafx",
        itemID: queueItem.itemID,
        triggerID: queueItem.triggerID,
        name: queueItem.name,
        ...(queueItem.viewer ? { viewer: queueItem.viewer } : {}),
        ...(queueItem.tts ? { text: queueItem.tts.text } : {}),
      };

      this.publishWidget(channelID, queueItem);
      let delivering = true;
      const deliver = () => {
        // Never after the wait ended or a skip: a page that has no receipt (an OBS reload) would play it again.
        if (!delivering || stop?.aborted) return;
        // Viewer text only reaches players that show the viewer's name.
        const sockets = this.readySockets(channelID, Boolean(queueItem.viewer));
        for (const socket of sockets) socket.emit('dimafx-play', body);
        // Each page that got the item may report once how its file played (media_optimize/copy_reports.ts).
        grantCopyReports('dimafx', channelID, body.url, body.triggerID, sockets.map(socket => socket.id));
      };
      const done = this.waitForCompletion(channelID, queueItem.triggerID, waitMs, stop);
      deliver();
      // Stable IDs let the OBS player reject duplicate deliveries, including
      // a lost acknowledgement or API restart during playback.
      const redelivery = setInterval(() => {
        void this.outcome(channelID, queueItem.triggerID).then(job => {
          // Skipped through another API process: stop the players here too and let the queue move on.
          if (job?.state === 'removed_by_broadcaster') { if (delivering) this.stopPlayers(channelID, queueItem.triggerID); return; }
          deliver();
        }, () => deliver());
      }, REDELIVERY_MS);
      console.log("DimaFX trigger dispatched", {
        channelID,
        triggerID: queueItem.triggerID,
        itemID: queueItem.itemID,
        source: queueItem.source,
        queuedMs: Date.now() - queueItem.enqueuedAt,
      });

      try { await done; } finally { delivering = false; clearInterval(redelivery); }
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

  /**
   * Missing acknowledgements are uncertain delivery: stop, then make good; never call them success. A skip (`stop`)
   * resolves the wait at once.
   */
  private waitForCompletion(channelID: string, triggerID: string, waitMs: number, stop?: AbortSignal): Promise<void> {
    const key = `${channelID}:${triggerID}`;
    return new Promise((resolve, reject) => {
      const finish = (failure?: string) => {
        clearTimeout(timer);
        stop?.removeEventListener('abort', onStop);
        if (this.completionWaiters.get(key) === finish) this.completionWaiters.delete(key);
        if (failure) reject(new Error(failure)); else resolve();
      };
      const onStop = () => finish();
      const timer = setTimeout(() => {
        for (const socket of this.readySockets(channelID)) socket.emit('dimafx-stop', { triggerID });
        finish('DimaFX playback acknowledgement timed out (delivery uncertain)');
      }, waitMs);
      this.completionWaiters.set(key, finish);
      if (stop?.aborted) finish(); else stop?.addEventListener('abort', onStop, { once: true });
    });
  }

  /** The broadcaster removed this play: every player here stops it, and the running dispatch ends (no redelivery). */
  private stopPlayers(channelID: string, triggerID: string): void {
    const key = `${channelID}:${triggerID}`;
    // Abort first: the dispatch must not deliver once the players were told to stop.
    this.dispatchStops.get(key)?.abort();
    for (const socket of this.readySockets(channelID)) socket.emit('dimafx-stop', { triggerID, reason: 'removed_by_broadcaster' });
    const waiter = this.completionWaiters.get(key);
    this.completionWaiters.delete(key);
    waiter?.();
  }

  /** Legacy dimafx-ended acknowledgements without status remain successful. */
  async handleTriggerEnded(channelID: string, triggerID?: string, status?: string): Promise<void> {
    if (!triggerID || this.dispatchedTriggerIds.get(channelID) !== triggerID) return;
    const failed = status === 'failed';
    const result = await DimafxPlaybackSchema.updateOne(
      { _id: triggerID, channelID, leaseOwner: this.owner, state: 'playing' },
      { $set: { state: failed ? 'refunding' : 'completed', ...(failed ? { failure: 'Player reported media failure' } : {}) } },
    );
    if (!result.modifiedCount) return;
    if (failed) for (const socket of this.readySockets(channelID)) socket.emit('dimafx-stop', { triggerID });
    const key = `${channelID}:${triggerID}`;
    const waiter = this.completionWaiters.get(key);
    this.completionWaiters.delete(key);
    waiter?.(failed ? 'Player reported media failure' : undefined);
  }

  async snapshot(channelID: string): Promise<{ playing: Record<string, unknown> | null; queued: Record<string, unknown>[] }> {
    await this.recoverAdmissions(channelID);
    const jobs = await DimafxPlaybackSchema.find({ channelID, state: { $in: ['queued', 'playing'] } }).sort({ createdAt: 1, _id: 1 }).lean();
    const entry = (job: IDimafxPlayback) => ({ id: job._id, itemID: job.payload.itemID, itemName: job.payload.name,
      category: job.payload.category,
      source: job.payload.source === 'bits_purchase' ? job._id.startsWith('free-') ? 'free' : 'bits' : job.payload.source === 'credit_purchase' ? 'credits' : job.payload.source === 'redeem_saved' ? 'saved' : 'test',
      viewerName: job.payload.viewer?.name ?? null, text: job.payload.viewer?.text ?? null, createdAt: job.createdAt,
    });
    const playing = jobs.find(job => job.state === 'playing');
    return { playing: playing ? entry(playing) : null, queued: jobs.filter(job => job.state === 'queued').map(entry) };
  }

  async skip(channelID: string, id?: string): Promise<string | null> {
    await this.recoverAdmissions(channelID);
    const job = await DimafxPlaybackSchema.findOneAndUpdate({ channelID,
      ...(id ? { _id: id, state: { $in: ['queued', 'playing'] } } : { state: 'playing' }),
    }, { $set: { state: 'removed_by_broadcaster', failure: 'removed_by_broadcaster' } }, { new: true }).lean();
    if (!job) return null;
    this.captionWaits.delete(`${channelID}:${job._id}`);
    this.stopPlayers(channelID, job._id);
    await DimafxQueueGateSchema.updateOne({ _id: channelID }, { $pull: { slots: { triggerID: job._id } } });
    return job._id;
  }

  async clear(channelID: string): Promise<number> {
    await this.recoverAdmissions(channelID);
    // Conditional per-job removal cannot clear a job that started between the read and update.
    const queued = await DimafxPlaybackSchema.find({ channelID, state: 'queued' }).lean();
    let removed = 0;
    for (const job of queued) {
      const result = await DimafxPlaybackSchema.updateOne({ _id: job._id, channelID, state: 'queued' }, { $set: { state: 'removed_by_broadcaster', failure: 'removed_by_broadcaster' } });
      if (!result.modifiedCount) continue;
      removed++;
      this.captionWaits.delete(`${channelID}:${job._id}`);
      await DimafxQueueGateSchema.updateOne({ _id: channelID }, { $pull: { slots: { triggerID: job._id } } });
    }
    return removed;
  }

  async resumeIfIdle(channelID: string): Promise<void> {
    await this.processNext(channelID);
  }

  private async refundViewer(job: IDimafxPlayback): Promise<void> {
    if ((await this.outcome(job.channelID, job._id))?.state === 'removed_by_broadcaster') return;
    const refund = job.payload.refundOnFailure;
    if (refund) await makeGoodDimafx(job.channelID, refund.userID, refund.priceBits, `refund:${job._id}`, job.payload.itemID);
    if (job.payload.cooldownOwner) {
      const { releaseDimafxCooldown } = await import('../server/services/dimafx-cooldown.service.js');
      await releaseDimafxCooldown(job.channelID, { owner: job.payload.cooldownOwner });
    }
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
    }, 120_000).unref();
  }
}

const dimafxQueueHandler = new DimafxQueueHandler();

export { dimafxQueueHandler };
