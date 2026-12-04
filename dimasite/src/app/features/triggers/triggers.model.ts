export type PlanTier = 'free' | 'premium' | 'pro';
export type MediaScope = 'public' | 'private';
export type MediaType = 'video' | 'audio' | 'image' | 'gif';
export const SUPPORTED_TRIGGER_MEDIA_TYPES: ReadonlySet<MediaType> = new Set(['video', 'audio', 'image', 'gif']);

// File types browsers report that both pass the API upload filter
// (dimabot trigger.route.ts `acceptableMimeTypes`) and play in OBS.
// iPhone MOV videos upload after a warning (the API makes copies OBS can play); HEIC photos and SVG are refused on
// purpose. Keep in sync with the API list.
export const TRIGGER_UPLOAD_MIME_TYPES: ReadonlySet<string> = new Set([
  'image/png', 'image/jpeg', 'image/gif', 'image/webp', 'image/bmp',
  'video/mp4', 'video/webm',
  'audio/mpeg', 'audio/mp3', 'audio/wav', 'audio/ogg', 'audio/flac', 'audio/aac'
]);
const HEIC_UPLOAD_MIME_TYPES = new Set(['image/heic', 'image/heif', 'image/heic-sequence', 'image/heif-sequence']);
// Windows and Android often report HEIC files with an empty type, so the extension counts too.
const HEIC_UPLOAD_EXTENSION = /\.(heic|heif)$/i;
const MOV_UPLOAD_MIME_TYPES = new Set(['video/quicktime', 'video/mov']);
const MOV_UPLOAD_EXTENSION = /\.mov$/i;
/** What browsers report for a file type they don't know (the API then goes by the extension). */
const UNKNOWN_UPLOAD_MIME_TYPES = new Set(['', 'application/octet-stream']);

/** `heic` and `unsupported` are refused; `mov` (an iPhone video) uploads once the streamer accepts a warning. */
export type TriggerUploadIssue = 'heic' | 'mov' | 'unsupported';
export type TriggerUploadRefusal = Exclude<TriggerUploadIssue, 'mov'>;

/** An iPhone/QuickTime video: by its type, or by its `.mov` name when the browser doesn't know the type. */
export function isMovUpload(file: Pick<File, 'name' | 'type'>): boolean {
  const type = file.type.toLowerCase();
  return MOV_UPLOAD_MIME_TYPES.has(type) || UNKNOWN_UPLOAD_MIME_TYPES.has(type) && MOV_UPLOAD_EXTENSION.test(file.name);
}

export function getTriggerUploadIssue(file: Pick<File, 'name' | 'type'>): TriggerUploadIssue | null {
  const type = file.type.toLowerCase();
  if (HEIC_UPLOAD_MIME_TYPES.has(type) || HEIC_UPLOAD_EXTENSION.test(file.name)) return 'heic';
  if (isMovUpload(file)) return 'mov';
  return TRIGGER_UPLOAD_MIME_TYPES.has(type) ? null : 'unsupported';
}

/** The library type a picked file becomes (a `.mov` without a type counts as video); null when unknown. */
export function triggerUploadMediaType(file: Pick<File, 'name' | 'type'>): MediaType | null {
  const type = file.type.toLowerCase();
  if (type === 'image/gif') return 'gif';
  if (type.startsWith('image/')) return 'image';
  if (type.startsWith('video/') || isMovUpload(file)) return 'video';
  if (type.startsWith('audio/')) return 'audio';
  return null;
}

/** A video's display size and length, as the browser reads them before uploading. */
export interface VideoFacts { width: number; height: number; duration: number }
/** What OBS plays reliably (dimabot/MEDIA_OPTIMIZE.md "Owner rules"); bigger videos get a 1080p/30 copy. */
export const OBS_VIDEO_LIMITS = { longSide: 1920, shortSide: 1080, bitsPerSecond: 6_000_000 } as const;

/** Bigger than 1920×1080 in either orientation, or more than 6 Mbps on average (size × 8 / length). */
export function exceedsObsVideoLimits(facts: VideoFacts, bytes: number): boolean {
  const long = Math.max(facts.width, facts.height), short = Math.min(facts.width, facts.height);
  if (long > OBS_VIDEO_LIMITS.longSide || short > OBS_VIDEO_LIMITS.shortSide) return true;
  return Number.isFinite(facts.duration) && facts.duration > 0 && Number.isFinite(bytes)
    && bytes * 8 / facts.duration > OBS_VIDEO_LIMITS.bitsPerSecond;
}

export type MediaOptimizeStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped' | 'unknown';
const OPTIMIZE_STATUSES: ReadonlySet<string> = new Set(['pending', 'running', 'done', 'failed', 'skipped', 'unknown']);
/** How the API is making OBS copies of a library file (`asset.optimize`; absent on older API versions). */
export interface MediaOptimizeSummary {
  status: MediaOptimizeStatus;
  reasons: string[];
  originalBytes: number;
  /** The copy OBS plays, only when it exists and is smaller than the original. */
  optimizedBytes?: number;
}
/** A library row's badge: copies on their way, or a copy that saves at least 1 MB. */
export type OptimizeBadge = { state: 'working' } | { state: 'saved'; savedBytes: number };
export const OPTIMIZE_MIN_SAVING_BYTES = 1024 * 1024;
/** Library lists refresh this often while a shown file is still being optimized. */
export const OPTIMIZE_POLL_MS = 15_000;

/** `asset.optimize` from an API response, or undefined when absent or unreadable (shows nothing). */
export function readOptimizeSummary(value: unknown): MediaOptimizeSummary | undefined {
  if (!value || typeof value !== 'object') return undefined;
  const raw = value as Record<string, unknown>;
  const status = typeof raw['status'] === 'string' && OPTIMIZE_STATUSES.has(raw['status']) ? raw['status'] as MediaOptimizeStatus : 'unknown';
  const originalBytes = Number(raw['originalBytes']), optimizedBytes = raw['optimizedBytes'] == null ? NaN : Number(raw['optimizedBytes']);
  return {
    status,
    reasons: Array.isArray(raw['reasons']) ? raw['reasons'].filter((reason): reason is string => typeof reason === 'string') : [],
    originalBytes: Number.isFinite(originalBytes) && originalBytes > 0 ? originalBytes : 0,
    ...(Number.isFinite(optimizedBytes) && optimizedBytes >= 0 ? { optimizedBytes } : {})
  };
}

/** Pending/running: "Optimizing for OBS…"; done and ≥ 1 MB smaller: "Optimized · saved …"; anything else: no badge. */
export function optimizeBadge(summary: MediaOptimizeSummary | null | undefined): OptimizeBadge | null {
  if (!summary) return null;
  if (summary.status === 'pending' || summary.status === 'running') return { state: 'working' };
  if (summary.status !== 'done' || summary.optimizedBytes === undefined) return null;
  const savedBytes = summary.originalBytes - summary.optimizedBytes;
  return savedBytes >= OPTIMIZE_MIN_SAVING_BYTES ? { state: 'saved', savedBytes } : null;
}

export function isOptimizing(item: { asset: { optimize?: MediaOptimizeSummary } | null }): boolean {
  return optimizeBadge(item.asset?.optimize)?.state === 'working';
}

/**
 * A polled library list's optimize states merged into the list on screen (by item id); null when nothing changed.
 * Nothing else changes, so a poll that crosses an upload, a delete or an added file never brings back or drops a row.
 */
export function mergeOptimizeStates(items: readonly MediaLibraryItem[], polled: readonly MediaLibraryItem[]): MediaLibraryItem[] | null {
  const fresh = new Map(polled.map(item => [item._id, item.asset?.optimize]));
  let changed = false;
  const merged = items.map(item => {
    if (!item.asset || !fresh.has(item._id)) return item;
    const optimize = fresh.get(item._id);
    if (JSON.stringify(optimize) === JSON.stringify(item.asset.optimize)) return item;
    changed = true;
    return { ...item, asset: { ...item.asset, optimize } };
  });
  return changed ? merged : null;
}
export type TriggersTab = 'library' | 'marketplace';

export interface ApiEnvelope<T> {
  error: boolean;
  message?: string;
  status?: number;
  data?: T;
  total?: number;
  meta?: Record<string, unknown>;
}

export interface TriggerRecord {
  _id: string;
  name: string;
  channel: string;
  channelID: string;
  rewardID: string;
  file: string;
  fileID?: string | null;
  assetID?: string | null;
  libraryItemID?: string | null;
  type: string;
  mediaType: string;
  isEnabled: boolean;
  cost: number;
  cooldown: number;
  prompt: string;
  volume: number;
  reward?: LinkedRewardRecord | null;
  /** Present when the trigger has its own look (list/create/update responses never carry the layout). */
  look?: TriggerLookSummary | null;
}

/** What trigger list responses say about a trigger's look. */
export interface TriggerLookSummary {
  revision: number;
  width: number;
  height: number;
  updatedAt: string;
  objectCount: number;
  soundCount: number;
  /** Library item ids the look uses (its objects and sounds): those files count as in use. */
  mediaIds?: string[];
}

/**
 * A trigger's look in editor form (GET/PUT `/triggers/:channelID/:triggerID/look`). Its layout is an alert layout
 * (see `features/overlays/overlay-model.generated.ts` `AlertLayout`) whose files reference trigger library items (`mediaId`);
 * the API adds `mediaUrl`/`url`, `mediaType` and `unavailable: true` to each of them. No master volume applied.
 */
export interface TriggerLook {
  width: number;
  height: number;
  layout: unknown;
  mediaIds?: string[];
  revision: number;
  updatedAt?: string;
}

/** `revision` is the trigger's look revision counter (0 when no look was ever saved); `volume` its 0–100 master volume. */
export interface TriggerLookState {
  look: TriggerLook | null;
  volume: number;
  revision: number;
}

export interface TriggerLookSaveRequest {
  width: number;
  height: number;
  layout: unknown;
  revision: number;
}

/** Error codes of the look routes (400 unless noted); bodies over 320 kB get an HTML 413 instead. */
export type TriggerLookErrorCode = 'invalid_look' | 'look_media_unavailable' | 'look_media_kind' | 'look_too_large' | 'look_conflict' | 'too_large';

/** Upload size per plan, as the API enforces it (dimabot trigger.route.ts). */
export function triggerUploadLimitBytes(planTier: PlanTier): number {
  return planTier === 'pro' ? 100 * 1024 * 1024 : planTier === 'premium' ? 25 * 1024 * 1024 : 5 * 1024 * 1024;
}

/** A valid trigger/media name from any text (same rule as the Triggers page upload): letters, digits and `_`, no leading digit. */
export function safeMediaName(name: string): string {
  return name
    .replace(/[^A-Za-z0-9_]/g, '_')
    .replace(/_+/g, '_')
    .replace(/^_+|_+$/g, '')
    .replace(/^\d+/, '')
    .slice(0, 60);
}

export interface LinkedRewardRecord {
  _id: string;
  rewardID: string;
  title: string;
  type: string;
  prompt: string;
  originalCost: number;
  cost: number;
  isEnabled: boolean;
  message: string;
  costChange: number;
  returnToOriginalCost: boolean;
  duration: number;
  cooldown: number;
  backgroundColor?: string;
  createdFrom: string;
  createdFor: string;
}

export interface MediaAsset {
  _id: string;
  ownerChannelID: string;
  ownerChannelName: string;
  displayName: string;
  fileName: string;
  extension: string;
  mimeType: string;
  mediaType: MediaType;
  bytes: number;
  storageUrl: string;
  playbackUrl: string;
  scope: MediaScope;
  marketplaceStatus: 'not_listed' | 'published' | 'pending_review' | 'hidden' | 'removed';
  createdAt: string;
  updatedAt: string;
  /** Library and upload responses only. */
  optimize?: MediaOptimizeSummary;
}

export interface MediaLibraryItem {
  _id: string;
  assetID: string;
  relationType: 'owner_upload' | 'public_library_add';
  localAlias: string | null;
  quotaBytesCharged: number;
  assetScope: MediaScope;
  mediaType: MediaType;
  isActive: boolean;
  createdAt: string;
  updatedAt: string;
  asset: MediaAsset | null;
}

export interface MediaLibraryMeta {
  planTier: PlanTier;
  quotaBytesUsed: number;
  quotaBytesLimit: number;
}

export interface MediaLibraryResponse {
  items: MediaLibraryItem[];
  total: number;
  meta: MediaLibraryMeta;
}

export interface MediaLibraryMutationResult {
  item: MediaLibraryItem;
  /** null when the API response carries no quota info (e.g. the item already existed). */
  meta: MediaLibraryMeta | null;
}

export interface CreateTriggerRequest {
  name: string;
  libraryItemID: string;
  volume?: number;
  reward?: TriggerRewardDraft | null;
}

export interface UpdateTriggerRequest {
  name?: string;
  libraryItemID?: string;
  volume?: number;
  isEnabled?: boolean;
  reward?: TriggerRewardDraft | null;
}

export interface TriggerRewardDraft {
  create?: boolean;
  title?: string;
  prompt?: string;
  cost?: number;
  message?: string;
  cooldown?: number;
  userInput?: boolean;
  skipQueue?: boolean;
  isEnabled?: boolean;
  costChange?: number;
  returnToOriginalCost?: boolean;
  duration?: number;
  backgroundColor?: string;
}

export interface UploadMediaRequest {
  file: File;
  name: string;
  scope: MediaScope;
}

export interface TriggerTestPayload {
  triggerId?: string;
  name?: string;
  url: string;
  mediaType: string;
  volume: number;
  /** Who pressed Test (the signed-in user): a look's `$(user)` shows them. Empty fields are left out. */
  firedBy?: { login?: string; name?: string };
}

/** The trigger a look belongs to, as the Triggers page or Overlay Studio knows it. */
export interface TriggerLookTarget {
  channelID: string;
  triggerId: string;
  name: string;
  /** The trigger's own file (first content of a new look). */
  libraryItemID: string | null;
  mediaType: MediaType | null;
  mediaUrl: string;
  mediaName?: string;
}

/** What the host learns when the look editor closes (the Triggers page refreshes that row). */
export interface TriggerLookClosed { triggerId: string; changed: boolean; look: TriggerLookSummary | null }

/** The look target for a trigger, with its own file found in the channel's library. */
export function lookTargetFor(channelID: string, trigger: TriggerRecord, library: readonly MediaLibraryItem[]): TriggerLookTarget {
  const item = library.find(entry => entry._id === trigger.libraryItemID) ?? library.find(entry => entry.assetID === trigger.assetID);
  return {
    channelID, triggerId: trigger._id, name: trigger.name, libraryItemID: item?._id ?? trigger.libraryItemID ?? null,
    mediaType: item?.asset?.mediaType ?? item?.mediaType ?? null, mediaUrl: item?.asset?.playbackUrl ?? '',
    mediaName: item ? (item.localAlias || item.asset?.displayName || trigger.name) : trigger.name
  };
}
