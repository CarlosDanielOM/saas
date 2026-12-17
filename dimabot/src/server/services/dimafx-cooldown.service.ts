import { randomUUID } from 'node:crypto';
import type { Document } from 'mongodb';
import type { Types } from 'mongoose';
import {
  DIMAFX_COOLDOWN_MAX_SECONDS,
  DimafxCooldownSettingsSchema,
  DimafxCooldownStateSchema,
  type IDimafxCooldownTimer,
} from '../../schemas/dimafx_cooldown.schema.js';
import { DimafxFreePaceSchema } from '../../schemas/dimafx_playback.schema.js';
import { ExtensionWalletTransactionSchema } from '../../schemas/extension_wallet_transaction.schema.js';
import { DIMAFX_VIEWER_COOLDOWN_MS } from './dimafx-fulfillment.service.js';

/*
 * Streamer cooldowns for DimaFX plays: three timers that run side by side, and the longest one wins.
 *  - channel: after any play, nobody can play for `globalSeconds` (default 0 = off);
 *  - viewer:  after a viewer's play, that viewer waits `userSeconds` (default 10);
 *  - item:    after a viewer plays an item, that viewer waits the item's `cooldownSeconds` for that item
 *             (0 = only the two timers above).
 * Free, credit and saved-copy plays are admitted with one atomic conditional update of the channel's
 * timer row, so parallel requests cannot slip past each other. Confirmed Bits receipts are never
 * refused: they start the timers from the receipt's ledger time (stored on the ledger once, so a retry
 * never restarts them). Saves start no timers, except a Bits save, which starts the viewer pause.
 * The old 10 s pace on free items (`admitFreeDimafx`) stays as it is, on top of these timers.
 */

export interface DimafxCooldownSettings {
  globalSeconds: number;
  userSeconds: number;
}

export const DEFAULT_DIMAFX_COOLDOWN_SETTINGS: Readonly<DimafxCooldownSettings> = Object.freeze({ globalSeconds: 0, userSeconds: 10 });

/** A whole number of seconds from 0 to 21600, or null. Strings and fractions are refused, never rounded. */
export function parseDimafxCooldownSeconds(value: unknown): number | null {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= DIMAFX_COOLDOWN_MAX_SECONDS ? value : null;
}

function normalizeSettings(row: { globalSeconds?: unknown; userSeconds?: unknown } | null | undefined): DimafxCooldownSettings {
  return {
    globalSeconds: parseDimafxCooldownSeconds(row?.globalSeconds) ?? DEFAULT_DIMAFX_COOLDOWN_SETTINGS.globalSeconds,
    userSeconds: parseDimafxCooldownSeconds(row?.userSeconds) ?? DEFAULT_DIMAFX_COOLDOWN_SETTINGS.userSeconds,
  };
}

export async function getDimafxCooldownSettings(channelID: string): Promise<DimafxCooldownSettings> {
  const row = await DimafxCooldownSettingsSchema.findById(channelID).select('globalSeconds userSeconds').lean();
  return normalizeSettings(row);
}

/** Saves the given fields (already validated). Lowering a value also shortens timers that are already running. */
export async function updateDimafxCooldownSettings(channelID: string, patch: Partial<DimafxCooldownSettings>): Promise<DimafxCooldownSettings> {
  const $set: Partial<DimafxCooldownSettings> = {};
  const $setOnInsert: Partial<DimafxCooldownSettings> = {};
  for (const field of ['globalSeconds', 'userSeconds'] as const) {
    if (patch[field] !== undefined) $set[field] = patch[field];
    else $setOnInsert[field] = DEFAULT_DIMAFX_COOLDOWN_SETTINGS[field];
  }
  const row = await DimafxCooldownSettingsSchema.findOneAndUpdate(
    { _id: channelID },
    { $set, ...(Object.keys($setOnInsert).length ? { $setOnInsert } : {}) },
    { upsert: true, new: true },
  ).lean();
  const next = normalizeSettings(row);
  await clampDimafxCooldowns(channelID, {
    ...(patch.globalSeconds !== undefined ? { channelMs: next.globalSeconds * 1000 } : {}),
    ...(patch.userSeconds !== undefined ? { viewerMs: next.userSeconds * 1000 } : {}),
  });
  return next;
}

/**
 * Timer keys for one viewer: the shared Twitch user ID and the logged-in opaque ID (`U…`, stable per
 * viewer). Timers are started under both and checked under both, so sharing or unsharing identity
 * between two plays cannot skip a pause. Only the extension server (service token) supplies these.
 */
export function dimafxViewerKeys(ids: { userID?: unknown; opaqueUserID?: unknown }): string[] {
  const keys: string[] = [];
  if (typeof ids.userID === 'string' && ids.userID && ids.userID.length <= 64) keys.push(`u:${ids.userID}`);
  if (typeof ids.opaqueUserID === 'string' && ids.opaqueUserID.startsWith('U') && ids.opaqueUserID.length <= 128) keys.push(`o:${ids.opaqueUserID}`);
  return keys;
}

export interface DimafxCooldownPlan {
  keys: string[];
  itemID: string;
  channelMs: number;
  viewerMs: number;
  itemMs: number;
}

/** `play` starts all three timers; `save` (only Bits saves use it) starts the viewer pause alone. */
export async function planDimafxCooldown(channelID: string, input: {
  keys: string[];
  itemID: string;
  itemSeconds?: unknown;
  kind: 'play' | 'save';
}): Promise<DimafxCooldownPlan> {
  const settings = await getDimafxCooldownSettings(channelID);
  const play = input.kind === 'play';
  return {
    keys: input.keys,
    itemID: input.itemID,
    channelMs: play ? settings.globalSeconds * 1000 : 0,
    viewerMs: settings.userSeconds * 1000,
    itemMs: play ? (parseDimafxCooldownSeconds(input.itemSeconds) ?? 0) * 1000 : 0,
  };
}

interface TimerSet {
  channelUntil: Date | null;
  channelMs: number;
  timers: IDimafxCooldownTimer[];
}

function timersFor(plan: DimafxCooldownPlan, start: Date): TimerSet {
  const at = start.getTime();
  const timers: IDimafxCooldownTimer[] = [];
  for (const v of plan.keys) {
    if (plan.viewerMs > 0) timers.push({ k: `v:${v}`, s: 'v', v, u: new Date(at + plan.viewerMs), d: plan.viewerMs });
    if (plan.itemMs > 0) timers.push({ k: `i:${v}:${plan.itemID}`, s: 'i', v, i: plan.itemID, u: new Date(at + plan.itemMs), d: plan.itemMs });
  }
  return { channelUntil: plan.channelMs > 0 ? new Date(at + plan.channelMs) : null, channelMs: plan.channelMs, timers };
}

function blockingKeys(keys: string[], itemID: string): string[] {
  return keys.flatMap((v) => [`v:${v}`, `i:${v}:${itemID}`]);
}

const TIMERS = { $ifNull: ['$timers', []] };

/** The row expires (TTL) when its last timer ends; a row with nothing running expires right away. */
function expiresStage(now: Date): Document {
  return { $set: { expiresAt: { $ifNull: [{ $max: [{ $max: '$timers.u' }, '$channelUntil'] }, now] } } };
}

/** Drops ended timers and adds `set`, keeping the later end when a timer with the same key still runs (longest wins). */
function mergePipeline(now: Date, set: TimerSet, owner: string): Document[] {
  const keys = set.timers.map((timer) => timer.k);
  const stage: Document = {
    timers: { $concatArrays: [
      { $filter: { input: TIMERS, as: 't', cond: { $and: [{ $gt: ['$$t.u', now] }, { $not: [{ $in: ['$$t.k', { $literal: keys }] }] }] } } },
      { $map: { input: { $literal: set.timers.map(timer => ({ ...timer, owner })) }, as: 'n', in: { $let: {
        vars: { old: { $first: { $filter: { input: TIMERS, as: 'e', cond: { $and: [{ $eq: ['$$e.k', '$$n.k'] }, { $gt: ['$$e.u', '$$n.u'] }] } } } } },
        in: { $ifNull: ['$$old', '$$n'] },
      } } } },
    ] },
  };
  if (set.channelUntil) {
    stage.channelOwner = { $cond: [{ $gte: [set.channelUntil, { $ifNull: ['$channelUntil', new Date(0)] }] }, owner, '$channelOwner'] };
    stage.channelMs = { $cond: [{ $gte: [set.channelUntil, { $ifNull: ['$channelUntil', new Date(0)] }] }, set.channelMs, '$channelMs'] };
    stage.channelUntil = { $max: ['$channelUntil', set.channelUntil] };
  }
  return [{ $set: stage }, expiresStage(now)];
}

export interface DimafxCooldownView {
  channelUntil: Date | null;
  channelMs: number;
  timers: IDimafxCooldownTimer[];
}

/** Server-side filtered read: only this viewer's timers (and, with an item, only that item's), never the whole row. */
function viewProjection(keys: string[], itemID?: string): Document {
  const cond: Document[] = [{ $in: ['$$t.v', { $literal: keys }] }];
  if (itemID !== undefined) cond.push({ $or: [{ $eq: ['$$t.s', 'v'] }, { $eq: ['$$t.i', { $literal: itemID }] }] });
  return { _id: 0, channelUntil: 1, channelMs: 1, timers: { $filter: { input: TIMERS, as: 't', cond: { $and: cond } } } };
}

function toView(doc: Document | null | undefined): DimafxCooldownView {
  const timers = Array.isArray(doc?.timers) ? (doc.timers as IDimafxCooldownTimer[]) : [];
  return {
    channelUntil: doc?.channelUntil instanceof Date ? doc.channelUntil : null,
    channelMs: typeof doc?.channelMs === 'number' ? doc.channelMs : 0,
    timers: timers.filter((timer) => timer && timer.u instanceof Date && typeof timer.d === 'number'),
  };
}

function stateCollection() {
  return DimafxCooldownStateSchema.collection;
}

/** Read only: polls never write. */
export async function readDimafxCooldowns(channelID: string, keys: string[], itemID?: string): Promise<DimafxCooldownView> {
  const doc = await stateCollection().findOne({ _id: channelID } as Document, { projection: viewProjection(keys, itemID) });
  return toView(doc);
}

export function isDimafxCooldownBlocking(view: DimafxCooldownView, keys: string[], itemID: string, now = Date.now()): boolean {
  if (view.channelUntil && view.channelUntil.getTime() > now) return true;
  const blocking = new Set(blockingKeys(keys, itemID));
  return view.timers.some((timer) => blocking.has(timer.k) && timer.u.getTime() > now);
}

/** What one admission started, so a play that definitely did not happen can give exactly those timers back. */
export interface DimafxCooldownGrant { owner: string }

export type DimafxCooldownAdmission =
  | { allowed: true; grant: DimafxCooldownGrant | null; view: DimafxCooldownView }
  | { allowed: false; view: DimafxCooldownView };

/**
 * Atomically checks every timer that applies to this viewer and item and, when none runs, starts the
 * planned ones in the same update. A refused request changes nothing.
 */
export async function admitDimafxCooldown(channelID: string, plan: DimafxCooldownPlan): Promise<DimafxCooldownAdmission> {
  const now = new Date();
  const set = timersFor(plan, now);
  const owner = randomUUID();
  if (!set.channelUntil && !set.timers.length) {
    // Nothing to start, so nothing to race on: a read decides.
    const view = await readDimafxCooldowns(channelID, plan.keys, plan.itemID);
    return isDimafxCooldownBlocking(view, plan.keys, plan.itemID, now.getTime()) ? { allowed: false, view } : { allowed: true, grant: null, view };
  }
  const filter = { _id: channelID, $nor: [
    { channelUntil: { $gt: now } },
    { timers: { $elemMatch: { k: { $in: blockingKeys(plan.keys, plan.itemID) }, u: { $gt: now } } } },
  ] } as Document;
  // A refused filter on an existing row surfaces as a duplicate _id from the upsert. Two first plays on a
  // channel with no row yet can also collide there, so one retry tells "blocked" from "row just created".
  for (let attempt = 0; attempt < 2; attempt++) {
    try {
      const doc = await stateCollection().findOneAndUpdate(filter, mergePipeline(now, set, owner), {
        upsert: true, returnDocument: 'after', projection: viewProjection(plan.keys, plan.itemID),
      });
      if (doc) {
        return {
          allowed: true,
          grant: { owner },
          view: toView(doc),
        };
      }
    } catch (error) {
      if ((error as { code?: number }).code !== 11000) throw error;
    }
  }
  return { allowed: false, view: await readDimafxCooldowns(channelID, plan.keys, plan.itemID) };
}

/**
 * Gives back the timers of a play that definitely did not happen (refused, refunded, never queued).
 * Match by grant, even after a duration edit. A later play's timer is never removed.
 */
export async function releaseDimafxCooldown(channelID: string, grant: DimafxCooldownGrant | null | undefined): Promise<void> {
  if (!grant) return;
  const now = new Date();
  await stateCollection().updateOne({ _id: channelID } as Document, [{ $set: {
    timers: { $filter: { input: TIMERS, as: 't', cond: { $ne: ['$$t.owner', grant.owner] } } },
    channelUntil: { $cond: [{ $eq: ['$channelOwner', grant.owner] }, now, '$channelUntil'] },
  } }, expiresStage(now)]);
}

/** Starts timers from `start` without ever refusing (confirmed Bits). Re-applying the same plan changes nothing. */
export async function applyDimafxCooldown(channelID: string, plan: DimafxCooldownPlan, start: Date, owner: string): Promise<void> {
  const now = new Date();
  const set = timersFor(plan, start);
  set.timers = set.timers.filter((timer) => timer.u > now);
  if (set.channelUntil && set.channelUntil <= now) set.channelUntil = null;
  if (!set.channelUntil && !set.timers.length) return;
  await stateCollection().updateOne({ _id: channelID } as Document, mergePipeline(now, set, owner), { upsert: true });
}

/** Shortens running timers to a lowered length, counted from when each one started. Never lengthens them. */
export async function clampDimafxCooldowns(channelID: string, limits: { channelMs?: number; viewerMs?: number; itemID?: string; itemMs?: number }): Promise<void> {
  const shortened = (ms: number) => ({ $mergeObjects: ['$$t', { u: { $min: ['$$t.u', { $add: [{ $subtract: ['$$t.u', '$$t.d'] }, ms] }] }, d: ms }] });
  const branches: Document[] = [];
  if (limits.viewerMs !== undefined) {
    branches.push({ case: { $and: [{ $eq: ['$$t.s', 'v'] }, { $gt: ['$$t.d', limits.viewerMs] }] }, then: shortened(limits.viewerMs) });
  }
  if (limits.itemID !== undefined && limits.itemMs !== undefined) {
    branches.push({ case: { $and: [{ $eq: ['$$t.s', 'i'] }, { $eq: ['$$t.i', { $literal: limits.itemID }] }, { $gt: ['$$t.d', limits.itemMs] }] }, then: shortened(limits.itemMs) });
  }
  const stage: Document = {};
  if (branches.length) stage.timers = { $map: { input: TIMERS, as: 't', in: { $switch: { branches, default: '$$t' } } } };
  if (limits.channelMs !== undefined) {
    const shorter = { $and: [{ $ne: [{ $ifNull: ['$channelUntil', null] }, null] }, { $gt: [{ $ifNull: ['$channelMs', 0] }, limits.channelMs] }] };
    stage.channelUntil = { $cond: [shorter, { $add: [{ $subtract: ['$channelUntil', '$channelMs'] }, limits.channelMs] }, '$channelUntil'] };
    stage.channelMs = { $cond: [shorter, limits.channelMs, '$channelMs'] };
  }
  if (!Object.keys(stage).length) return;
  await stateCollection().updateOne({ _id: channelID } as Document, [{ $set: stage }, expiresStage(new Date())]);
}

export interface DimafxCooldownEntry {
  scope: 'viewer' | 'channel' | 'item' | 'tts';
  itemID?: string;
  durationMs: number;
  remainingMs: number;
  /** The viewer time shown comes from the 10 s pace on free items; other plays wait less (or not at all). */
  freeOnly?: true;
}

export interface DimafxFreePaceGate {
  until: number;
  durationMs: number;
}

/** Running timers as response entries: one viewer entry (the longest), the channel, and one per item. */
export function dimafxCooldownEntries(view: DimafxCooldownView, now = Date.now(), freePace?: DimafxFreePaceGate): DimafxCooldownEntry[] {
  const left = (until: number, durationMs: number) => ({ durationMs, remainingMs: Math.min(durationMs, until - now) });
  let viewer: IDimafxCooldownTimer | undefined;
  const items = new Map<string, IDimafxCooldownTimer>();
  for (const timer of view.timers) {
    const until = timer.u.getTime();
    if (until <= now) continue;
    if (timer.s === 'v') {
      if (!viewer || until > viewer.u.getTime()) viewer = timer;
    } else if (timer.i) {
      const previous = items.get(timer.i);
      if (!previous || until > previous.u.getTime()) items.set(timer.i, timer);
    }
  }
  const entries: DimafxCooldownEntry[] = [];
  const free = freePace && freePace.until > now ? freePace : undefined;
  if (viewer) entries.push({ scope: 'viewer', ...left(viewer.u.getTime(), viewer.d) });
  if (free && (!viewer || viewer.u.getTime() < free.until)) entries.push({ scope: 'viewer', ...left(free.until, free.durationMs), freeOnly: true });
  if (view.channelUntil && view.channelUntil.getTime() > now) {
    const until = view.channelUntil.getTime();
    entries.push({ scope: 'channel', ...left(until, view.channelMs > 0 ? view.channelMs : until - now) });
  }
  for (const [itemID, timer] of items) entries.push({ scope: 'item', itemID, ...left(timer.u.getTime(), timer.d) });
  return entries;
}

/** The free-item pace of one viewer, read only (the status poll must not create rows). */
export async function readDimafxFreePace(channelID: string, viewerID: string | undefined): Promise<DimafxFreePaceGate | undefined> {
  if (!viewerID) return undefined;
  const row = await DimafxFreePaceSchema.findById(`${channelID}:${viewerID}`).select('nextAt').lean<{ nextAt?: Date }>();
  return row?.nextAt instanceof Date ? { until: row.nextAt.getTime(), durationMs: DIMAFX_VIEWER_COOLDOWN_MS } : undefined;
}

/**
 * The timer lengths a Bits receipt started, frozen on its ledger the first time it is fulfilled. Times
 * always count from the ledger's `createdAt`, so a retry or recovery never restarts or lengthens them.
 */
export type DimafxBitsCooldown = DimafxCooldownPlan;

export function parseDimafxBitsCooldown(value: unknown): DimafxBitsCooldown | null {
  if (!value || typeof value !== 'object') return null;
  const raw = value as Record<string, unknown>;
  const ms = (field: unknown) => (typeof field === 'number' && Number.isFinite(field) && field >= 0 ? field : 0);
  if (!Array.isArray(raw.keys) || typeof raw.itemID !== 'string') return null;
  return {
    keys: raw.keys.filter((key): key is string => typeof key === 'string'),
    itemID: raw.itemID,
    channelMs: ms(raw.channelMs),
    viewerMs: ms(raw.viewerMs),
    itemMs: ms(raw.itemMs),
  };
}

/** Stores the snapshot once (the first fulfillment wins) and returns the stored one. */
export async function recordDimafxBitsCooldown(ledgerID: Types.ObjectId, plan: DimafxCooldownPlan): Promise<DimafxBitsCooldown> {
  const snapshot: DimafxBitsCooldown = { ...plan };
  const updated = await ExtensionWalletTransactionSchema.findOneAndUpdate(
    { _id: ledgerID, 'metadata.cooldown': { $exists: false } },
    { $set: { 'metadata.cooldown': snapshot } },
    { new: true },
  ).select('metadata.cooldown').lean();
  const stored = updated ?? await ExtensionWalletTransactionSchema.findById(ledgerID).select('metadata.cooldown').lean();
  return parseDimafxBitsCooldown(stored?.metadata?.cooldown) ?? snapshot;
}

/**
 * Entries derived from the receipt's own ledger time, so every retry and reload reports one deadline.
 * Ledgers fulfilled before streamer cooldowns existed report the old 10 s viewer pause.
 */
export function dimafxBitsCooldownEntries(snapshot: DimafxBitsCooldown | null, createdAt: Date | undefined, now = Date.now()): DimafxCooldownEntry[] {
  if (!createdAt) return [];
  if (!snapshot) {
    const until = createdAt.getTime() + DIMAFX_VIEWER_COOLDOWN_MS;
    return until > now ? [{ scope: 'viewer', durationMs: DIMAFX_VIEWER_COOLDOWN_MS, remainingMs: Math.min(DIMAFX_VIEWER_COOLDOWN_MS, until - now) }] : [];
  }
  const set = timersFor(snapshot, createdAt);
  return dimafxCooldownEntries({ channelUntil: set.channelUntil, channelMs: set.channelMs, timers: set.timers }, now);
}

/** Longest Bits pause that a reload can still need to report: the longest timer a streamer can set. */
export const DIMAFX_COOLDOWN_MAX_MS = DIMAFX_COOLDOWN_MAX_SECONDS * 1000;
