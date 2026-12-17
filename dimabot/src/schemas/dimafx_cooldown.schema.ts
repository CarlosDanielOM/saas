import { Schema, model } from 'mongoose';

/** Longest cooldown a streamer can set (six hours), for the channel, per viewer and per item. */
export const DIMAFX_COOLDOWN_MAX_SECONDS = 21_600;

/**
 * One row per channel, only when the streamer changed the defaults (shared 0 s, personal 10 s).
 * Deleted with the channel's DimaFX data.
 */
export interface IDimafxCooldownSettings {
  _id: string;
  globalSeconds: number;
  userSeconds: number;
  createdAt: Date;
  updatedAt: Date;
}

const settingsSchema = new Schema<IDimafxCooldownSettings>({
  _id: { type: String, required: true },
  globalSeconds: { type: Number, default: 0, min: 0, max: DIMAFX_COOLDOWN_MAX_SECONDS },
  userSeconds: { type: Number, default: 10, min: 0, max: DIMAFX_COOLDOWN_MAX_SECONDS },
}, { timestamps: true });
export const DimafxCooldownSettingsSchema = model<IDimafxCooldownSettings>('DimafxCooldownSettings', settingsSchema);

/**
 * One running timer. `k` is unique within a channel row: `v:<viewer key>` (the viewer's own pause) or
 * `i:<viewer key>:<item ID>` (that viewer's pause for one item). `u` is when it ends, `d` its full length in ms.
 * A viewer can have two keys (shared user ID and logged-in opaque ID); a play starts the timers of both.
 */
export interface IDimafxCooldownTimer {
  owner?: string;
  k: string;
  s: 'v' | 'i';
  v: string;
  i?: string;
  u: Date;
  d: number;
}

/**
 * Every running DimaFX timer of one channel in ONE document, so a play is admitted with one atomic
 * conditional update (MongoDB has no multi-document transactions here). Writes drop ended timers, so
 * the row only holds timers that are still running; it expires (TTL) once the last one ends.
 */
export interface IDimafxCooldownState {
  _id: string;
  channelOwner?: string;
  channelUntil?: Date | null;
  channelMs?: number;
  timers: IDimafxCooldownTimer[];
  expiresAt?: Date | null;
}

const stateSchema = new Schema<IDimafxCooldownState>({
  _id: { type: String, required: true },
  channelOwner: String,
  channelUntil: { type: Date, default: null },
  channelMs: { type: Number, default: 0 },
  // Written only through the native driver (pipeline updates); Mixed keeps Mongoose from recasting it.
  timers: { type: Schema.Types.Mixed, default: () => [] },
  expiresAt: { type: Date, default: null },
}, { versionKey: false });
stateSchema.index({ expiresAt: 1 }, { expireAfterSeconds: 0 });
export const DimafxCooldownStateSchema = model<IDimafxCooldownState>('DimafxCooldownState', stateSchema);
