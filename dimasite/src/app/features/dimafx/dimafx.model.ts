import { MediaAsset } from '../triggers/triggers.model';

export type DimafxCategory = 'video' | 'gif' | 'audio' | 'tts';
export type DimafxTtsMode = 'fixed' | 'custom';
export type DimafxTtsLanguage = 'en' | 'es';

export interface DimafxTtsConfig {
  mode: DimafxTtsMode;
  text: string;
  /**
   * '' = the channel's voice, 'female' / 'male' = the Standard voice of the item language, a Standard (Kokoro) voice id,
   * a former voice id kept as stored, or `fish:<Fish voice ID>` for an AI voice (uses the channel's AI credits).
   */
  voice: string;
  language: DimafxTtsLanguage;
  /**
   * "Viewer writes it" items only: the longest message a viewer may type, a whole number from 1 to
   * DIMAFX_TTS_MAX_CHARS_LIMIT. New items start at the limit; items saved before the field existed read 280.
   */
  maxChars?: number;
}

/** Highest `tts.maxChars` the API accepts, and the value a new "viewer writes it" item starts with. */
export const DIMAFX_TTS_MAX_CHARS_LIMIT = 500;
/** `tts.maxChars` of an item saved before the field existed. */
export const DIMAFX_TTS_LEGACY_MAX_CHARS = 280;
/** Bits plays (also paid with saved Bits) cover this many AI credits for every 5 verified Bits, up to the standard Fish charge. */
export const DIMAFX_AI_CREDITS_PER_5_BITS = 800;

/** Prefix of an AI (Fish) voice in `tts.voice`. */
export const DIMAFX_FISH_VOICE_PREFIX = 'fish:';
/** Longest item cooldown the API accepts (6 hours). */
export const DIMAFX_MAX_COOLDOWN_SECONDS = 21600;

/**
 * Channel-wide timers (GET /items meta.cooldownSettings, PATCH /cooldowns). `globalSeconds`: every viewer waits after any
 * play; `userSeconds`: the viewer who played waits. Both start with the play, as does the item's own `cooldownSeconds`
 * for that viewer; the latest deadline wins. 0 turns a timer off (free items keep their 10-second anti-spam gap).
 */
export interface DimafxCooldownSettings {
  globalSeconds: number;
  userSeconds: number;
}

export const DEFAULT_DIMAFX_COOLDOWNS: DimafxCooldownSettings = { globalSeconds: 0, userSeconds: 10 };

export interface ApiEnvelope<T> {
  error: boolean;
  message?: string;
  status?: number;
  data?: T;
  meta?: Record<string, unknown>;
}

export interface ChannelExtensionItem {
  _id: string;
  id: string;
  channelID: string;
  channelName: string;
  assetID: string | null;
  name: string;
  description: string;
  category: DimafxCategory;
  mediaType: MediaAsset['mediaType'];
  thumbnailUrl: string;
  durationMs: number;
  bitsPrice: number;
  sku: string;
  volume: number;
  isEnabled: boolean;
  sortOrder: number;
  /** Seconds the viewer who played this item waits before playing it again (0 = only the channel timers). */
  cooldownSeconds: number;
  tts: DimafxTtsConfig | null;
  mediaUrl: string | null;
  asset: MediaAsset | null;
  createdAt: string;
  updatedAt: string;
}

export interface DimafxItemsResponse {
  items: ChannelExtensionItem[];
  allowedBitPrices: number[];
  cooldownSettings: DimafxCooldownSettings;
}

export interface CreateChannelExtensionItemRequest {
  assetID?: string;
  channelName?: string;
  name: string;
  description?: string;
  category: DimafxCategory;
  thumbnailUrl?: string;
  durationMs?: number;
  bitsPrice: number;
  volume?: number;
  isEnabled?: boolean;
  sortOrder?: number;
  cooldownSeconds?: number;
  tts?: DimafxTtsConfig;
  /** Sent when the streamer opted into a new or changed AI (Fish) voice and its credit use. */
  confirmVoiceCost?: true;
}

export type UpdateChannelExtensionItemRequest = Partial<CreateChannelExtensionItemRequest>;

export interface DimafxOverlayStatus {
  connected: boolean;
  overlayUrl: string;
}

/** One play in the streamer's DimaFX queue (GET /extensions/dimafx/:channelID/queue). */
export interface DimafxQueueEntry {
  id: string;
  itemID: string;
  itemName: string;
  category: string;
  source: 'bits' | 'credits' | 'saved' | 'free' | 'test';
  viewerName: string | null;
  text: string | null;
  createdAt: string;
}

export interface DimafxQueue {
  playing: DimafxQueueEntry | null;
  queued: DimafxQueueEntry[];
}

/** Test body for an item with an AI voice: the voice the dashboard showed and the streamer's OK to spend credits. */
export interface DimafxPaidTestRequest {
  expectedVoice: string;
  confirmVoiceCost: true;
}

export interface DimafxTestTriggerResult {
  queued: boolean;
  queueLength: number;
  triggerID: string;
}
