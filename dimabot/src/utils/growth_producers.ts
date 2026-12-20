/**
 * Growth producers (Step 4.3): turn real, successful product outcomes into `recordChannel` milestones
 * (`utils/growth/enrollment.ts`). Every call here is fire-and-forget and never throws: growth must never
 * delay, fail or change the feature that reports it. Milestones carry no chat text and no viewer identity;
 * receipts are our own IDs (deterministic wherever the source has one) and stay well under the 512-character
 * receipt limit the event ID applies after adding its module/metric prefix.
 *
 * Billing is untouched: credit figures are read from (or computed exactly like) what billing already charged.
 */
import { randomUUID } from 'node:crypto';
import { solicitationWon } from './moderation/spam_categories.js';
import { recordChannel } from './growth/enrollment.js';
import { countCodePoints, MAX_STREAM_SECONDS, MAX_TTS_CHARACTERS, STREAM_OBSERVED_MAX_AGE_MS, STREAM_OBSERVED_MAX_SKEW_MS,
    type MODERATION_REASONS, type Platform, type VOICE_TIERS } from './growth/events.js';
import RESERVED_COMMANDS from '../config/commands/reservedcommands.json' with { type: 'json' };

type Milestone = Parameters<typeof recordChannel>[1];
export type ModerationReason = (typeof MODERATION_REASONS)[number];
export type ModerationApplied = 'ban' | 'timeout' | 'message_deleted';

const MAX_METRIC_VALUE = 1_000_000_000;
const MAX_CREDITS_SPENT = 9_999_999;
/** Leaves room for the `<module>/<metric>/` prefix inside the 512-character receipt limit. */
const MAX_RECEIPT_LENGTH = 400;
/** A stream that closed longer ago than this is history, not a new closure. */
export const STREAM_ENDED_MAX_AGE_MS = 48 * 60 * 60 * 1000;

const positive = (value: unknown, max: number): number | undefined =>
    typeof value === 'number' && Number.isSafeInteger(value) && value >= 1 && value <= max ? value : undefined;

/** Joins ID parts into one receipt, or null when a part is empty or the result is not a clean identifier. */
export function growthReceipt(...parts: unknown[]): string | null {
    const strings = parts.map((part) => part === null || part === undefined ? '' : String(part));
    if (strings.some((part) => part === '')) return null;
    const value = strings.join('/');
    return value.length <= MAX_RECEIPT_LENGTH && value.isWellFormed() && value.trim() === value && !/\p{Cc}/u.test(value) ? value : null;
}

function send(channelID: string, milestone: Milestone, platform: Platform = 'twitch'): void {
    if (!channelID) return;
    try {
        void Promise.resolve(recordChannel(channelID, milestone, platform)).catch(() => undefined);
    } catch {
        // Growth delivery is best effort; the caller carries on.
    }
}

function metric(channelID: string, module: 'commands' | 'timers', name: 'created' | 'enabled' | 'active', id: unknown): void {
    // Creation is unique per document. Re-enabling is a new transition, with
    // its own timestamp, scope and stream. Queue retries reuse the same receipt.
    const receipt = name === 'created' ? growthReceipt(id) : growthReceipt(id, randomUUID());
    if (receipt) send(channelID, { type: 'module_metric', module, metric: name, value: 1, receipt });
}

// ---------------------------------------------------------------------------
// Commands

/** Functions of the commands we ship (`config/commands/reservedcommands.json`); a channel's own commands use other names. */
const SHIPPED_FUNCS = new Set((RESERVED_COMMANDS.commands as Array<{ func?: string }>)
    .map((command) => command.func).filter((func): func is string => !!func && func !== 'custom'));

/**
 * `built_in` for the commands we ship (built-ins, and the editable defaults such as !so or !game, whose
 * function name is one of ours), `custom` for commands and keywords the channel made itself.
 */
export function commandKind(command: { reserved?: boolean | null; func?: string | null } | null | undefined): 'custom' | 'built_in' {
    if (command?.reserved) return 'built_in';
    return typeof command?.func === 'string' && SHIPPED_FUNCS.has(command.func) ? 'built_in' : 'custom';
}

/** A command or keyword was saved for the first time. Receipt: its ID, so each command counts once. */
export const recordCommandCreated = (channelID: string, commandID: unknown) => metric(channelID, 'commands', 'created', commandID);
/** A stored command went from off to on. Each persisted transition counts once. */
export const recordCommandEnabled = (channelID: string, commandID: unknown) => metric(channelID, 'commands', 'enabled', commandID);

// ---------------------------------------------------------------------------
// Timers

/** A stored timer went from off (or not existing) to on. Each activation counts once. */
export const recordTimerActive = (channelID: string, timerID: unknown) => metric(channelID, 'timers', 'active', timerID);

/** The timer worker posted a timer's message to chat. Receipt: the timer and its exact firing time. */
export function recordTimerDelivered(channelID: string, timerID: unknown, firedAt: number): void {
    const receipt = Number.isFinite(firedAt) ? growthReceipt(timerID, firedAt) : null;
    if (receipt) send(channelID, { type: 'module_used', module: 'timers', receipt, occurredAt: new Date(firedAt) });
}

// ---------------------------------------------------------------------------
// Moderation

const SPAM_CATEGORY_REASONS: readonly ModerationReason[] = ['spam', 'ads', 'self_promotion', 'profanity', 'insults'];

/** Growth has no separate solicitation reason. Keep those actions in the existing other bucket. */
export function spamProtectionReason(scores: unknown): ModerationReason {
    let best: { reason: ModerationReason; score: number } | null = null;
    if (scores && typeof scores === 'object') {
        if (solicitationWon(scores as Record<string, unknown>)) return 'other';
        for (const reason of SPAM_CATEGORY_REASONS) {
            const score = (scores as Record<string, unknown>)[reason];
            if (typeof score === 'number' && Number.isFinite(score) && (!best || score > best.score)) best = { reason, score };
        }
    }
    return best?.reason ?? 'spam';
}

/** A channel's own chat rule: emote spam is spam; caps, links and blocked words are the channel's rules. */
export const moderationRuleReason = (ruleType: unknown): ModerationReason => ruleType === 'emote_spam' ? 'spam' : 'rule';

/** What Twitch applied for a moderation step: a timeout without a duration is a permanent ban. */
export function moderationApplied(action: unknown, timeoutSeconds?: unknown): ModerationApplied | null {
    if (action === 'delete') return 'message_deleted';
    if (action === 'ban') return 'ban';
    if (action === 'timeout') return typeof timeoutSeconds === 'number' && timeoutSeconds > 0 ? 'timeout' : 'ban';
    return null;
}

/** Call only after Twitch accepted the action (an already banned user is an error, never reported). */
export function recordModerationApplied(channelID: string, input: {
    action: ModerationApplied; reason: ModerationReason; initiator: 'automatic' | 'manual'; receipt: string | null; occurredAt?: Date;
}): void {
    if (!input.receipt) return;
    send(channelID, { type: 'module_used', module: 'moderation', receipt: input.receipt, action: input.action, reason: input.reason,
        initiator: input.initiator, outcome: 'applied', ...(input.occurredAt ? { occurredAt: input.occurredAt } : {}) });
}

// ---------------------------------------------------------------------------
// AI

export interface AiGrowthTally { calls: number; tokens: number; credits: number }
export const newAiGrowthTally = (): AiGrowthTally => ({ calls: 0, tokens: 0, credits: 0 });

/**
 * The credits `ingestPolarSHEvent` charges for one LLM call of `costUsd` (its `llm` branch, rounding included):
 * cents rounded to 8 decimals, cut to 12 characters, × 1000, rounded up.
 */
export function llmCreditsForCost(costUsd: number): number {
    if (!Number.isFinite(costUsd) || costUsd <= 0) return 0;
    let cents = Math.round(costUsd * 100 * 1e8) / 1e8;
    const text = cents.toString();
    if (text.length > 12) cents = parseFloat(text.substring(0, 12));
    return Math.ceil(cents * 1000);
}

/**
 * Adds one billed provider call to the tally. `charged`: the channel has a Polar customer, the only case in which
 * `trackUsage` sends the event that takes credits. The cost is the same upstream figure `trackUsage` bills.
 */
export function tallyAiUsage(tally: AiGrowthTally | undefined, usage: {
    total_tokens?: number; cost_details?: { upstream_inference_prompt_cost?: number; upstream_inference_completions_cost?: number };
} | undefined, charged: boolean): void {
    if (!tally || !usage) return;
    try {
        tally.calls += 1;
        const tokens = Number(usage.total_tokens);
        if (Number.isSafeInteger(tokens) && tokens > 0) tally.tokens += tokens;
        if (charged) {
            const cost = (usage.cost_details?.upstream_inference_prompt_cost || 0) + (usage.cost_details?.upstream_inference_completions_cost || 0);
            tally.credits += llmCreditsForCost(cost);
        }
    } catch {
        // A tally is never worth a failed request.
    }
}

// A request starts when the first model call is made, even when it fails.
// A tool loop is a single request. Usage for all its rounds belongs to the answer.
export function recordAiRequested(channelID: string, requestID: unknown): void {
    const receipt = growthReceipt(requestID);
    if (receipt) send(channelID, { type: 'module_metric', module: 'ai', metric: 'requests', value: 1, receipt });
}

export function recordAiAnswered(channelID: string, requestID: unknown, tally: AiGrowthTally): void {
    const receipt = growthReceipt(requestID);
    if (!receipt) return;
    const occurredAt = new Date();
    send(channelID, { type: 'module_used', module: 'ai', receipt, occurredAt });
    for (const [name, value] of [['tokens', tally.tokens], ['credits', tally.credits]] as const) {
        const amount = positive(value, MAX_METRIC_VALUE);
        if (amount) send(channelID, { type: 'module_metric', module: 'ai', metric: name, value: amount, receipt, occurredAt });
    }
}

// ---------------------------------------------------------------------------
// TTS

export interface TtsGrowthDetails {
    tts_characters?: number;
    measured_by?: 'cdom';
    voice_tier: (typeof VOICE_TIERS)[number];
    input_origin: 'twitch' | 'creator_template' | 'unknown';
    credits_spent?: number;
}

/**
 * Details of a synthesized message: Unicode code points of the text that was spoken (counted here, not by the
 * provider), the voice tier that really spoke and the credits billing took for it (`credits` only when charged).
 */
export function ttsGrowthDetails(input: { provider: unknown; text: unknown; source?: unknown; credits?: number }): TtsGrowthDetails {
    let characters: number | undefined;
    try { characters = positive(countCodePoints(String(input.text ?? '')), MAX_TTS_CHARACTERS); } catch { characters = undefined; }
    const credits = positive(input.credits, MAX_CREDITS_SPENT);
    return {
        ...(characters ? { tts_characters: characters, measured_by: 'cdom' as const } : {}),
        voice_tier: input.provider === 'fish' ? 'ai' : input.provider === 'minimax' ? 'quality' : 'standard',
        input_origin: input.source === 'chat-command' || input.source === 'redemption' ? 'twitch' : input.source === 'ast' ? 'creator_template' : 'unknown',
        ...(credits ? { credits_spent: credits } : {}),
    };
}

/** A message finished playing. Without details (an older path) it still counts, without the typed fields. */
export function recordTtsCompleted(channelID: string, speechID: unknown, details?: TtsGrowthDetails): void {
    const receipt = growthReceipt(speechID);
    if (receipt) send(channelID, { type: 'module_used', module: 'tts', receipt, ...(details ?? {}) });
}

// ---------------------------------------------------------------------------
// Streams

/** The milestone for a session that just closed, or null when it is not a usable, recent closure. */
export function streamEndedMilestone(session: { stream_id?: unknown; started_at?: unknown }, endedAt: Date, now = Date.now()): Milestone | null {
    const streamId = providerStreamId(session.stream_id);
    const started = session.started_at instanceof Date ? session.started_at.getTime() : new Date(String(session.started_at ?? '')).getTime();
    const ended = endedAt instanceof Date ? endedAt.getTime() : NaN;
    if (!streamId || !Number.isFinite(started) || !Number.isFinite(ended) || now - ended > STREAM_ENDED_MAX_AGE_MS) return null;
    const seconds = positive(Math.round((ended - started) / 1000), MAX_STREAM_SECONDS);
    return seconds ? { type: 'stream_ended', streamId, stream_seconds: seconds, occurredAt: new Date(ended) } : null;
}

/**
 * Call once, right after this process closed a live session (EventSub offline, snapshot check or a newer stream).
 * `platform` lets another platform's own lifecycle report its closures; Twitch is the only one that has one today.
 */
export function recordStreamEnded(channelID: string, session: { stream_id?: unknown; started_at?: unknown }, endedAt: Date, platform: Platform = 'twitch'): void {
    try {
        const milestone = streamEndedMilestone(session, endedAt);
        if (milestone) send(channelID, milestone, platform);
    } catch {
        // Never fail the session update that reported it.
    }
}

/** A provider stream ID usable in a ref: present and clean; our synthetic `stream-<channel>-<ms>` fallbacks are not provider IDs. */
function providerStreamId(value: unknown): string | null {
    if (typeof value !== 'string' || value.startsWith('stream-')) return null;
    return growthReceipt(value);
}

/**
 * A verified, fresh sighting of a live stream: the provider told us `streamId` is live at `observedAt` (EventSub online,
 * a Helix /streams confirmation, or another platform's equivalent). `receipt` names that sighting and must be the same
 * on every retry of it. Stale, future or malformed sightings are dropped; repeats are throttled where they are recorded.
 * Never call it for tests, previews, replays, repairs or a session that is not live.
 */
export function recordStreamObserved(channelID: string, input: { streamId: unknown; observedAt: Date; receipt: string | null }, platform: Platform = 'twitch'): void {
    try {
        const streamId = providerStreamId(input.streamId);
        const at = input.observedAt instanceof Date ? input.observedAt.getTime() : NaN;
        const now = Date.now();
        if (!streamId || !input.receipt || !Number.isFinite(at) || now - at > STREAM_OBSERVED_MAX_AGE_MS || at - now > STREAM_OBSERVED_MAX_SKEW_MS) return;
        send(channelID, { type: 'stream_observed', streamId, occurredAt: new Date(at), receipt: input.receipt }, platform);
    } catch {
        // Never fail the session update that reported it.
    }
}

/** What a journaled Twitch stream.online carries (`DomainEventEnvelope`), structurally. */
export interface OnlineEnvelope {
    eventKey?: unknown; source?: unknown; type?: unknown; streamID?: unknown; journaledAt?: unknown;
    payload?: { event?: unknown }; metadata?: { messageTimestamp?: unknown; staleRetry?: unknown };
}

/**
 * The sighting a stream.online envelope proves, or null when it is a test, a Twitch stale retry, has no provider stream
 * ID, or reaches us late (consumer backlog, retry or admin replay of a retained event). Its time is when Twitch sent the
 * notification (else when we journaled it): fixed per envelope, so retries stamp the same sighting.
 */
export function onlineObservation(event: OnlineEnvelope, now = Date.now()): { streamId: string; observedAt: Date; receipt: string } | null {
    if (event.source !== 'twitch-eventsub' || event.type !== 'stream.started' || event.metadata?.staleRetry === true) return null;
    const raw = event.payload?.event && typeof event.payload.event === 'object' ? event.payload.event as { id?: unknown } : {};
    const streamId = providerStreamId(event.streamID || raw.id);
    const receipt = growthReceipt('online', event.eventKey);
    const journaled = event.journaledAt instanceof Date ? event.journaledAt.getTime() : NaN;
    const stamp = event.metadata?.messageTimestamp;
    const sent = typeof stamp === 'string' && stamp ? Date.parse(stamp) : NaN;
    const at = Number.isFinite(sent) ? sent : journaled;
    if (!streamId || !receipt || !Number.isFinite(journaled) || !Number.isFinite(at)) return null;
    if (now - journaled > STREAM_OBSERVED_MAX_AGE_MS || now - at > STREAM_OBSERVED_MAX_AGE_MS || at - now > STREAM_OBSERVED_MAX_SKEW_MS) return null;
    return { streamId, observedAt: new Date(at), receipt };
}

/** Call only after stream.online was applied by this delivery and left that stream's session live. */
export function recordOnlineObserved(channelID: string, event: OnlineEnvelope): void {
    try {
        const observation = onlineObservation(event);
        if (observation) recordStreamObserved(channelID, observation);
    } catch {
        // Never fail the delivery that reported it.
    }
}

/** The snapshot worker confirmed through Helix that a live session's stream is live at `capturedAt`. */
export function recordStreamConfirmed(channelID: string, streamId: unknown, capturedAt: Date): void {
    try {
        const at = capturedAt instanceof Date ? capturedAt.getTime() : NaN;
        if (Number.isFinite(at)) recordStreamObserved(channelID, { streamId, observedAt: capturedAt, receipt: growthReceipt('helix', at) });
    } catch {
        // Never fail the snapshot that reported it.
    }
}
