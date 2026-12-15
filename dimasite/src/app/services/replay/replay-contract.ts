/**
 * Wire contract for the opt-in interaction replay (`POST {API}/growth/replay`). Pure helpers only:
 * no Angular, no DOM, so the recorder, the Profile page and the unit tests share one vocabulary.
 *
 * A frame is a schematic, never a picture: the page name from a closed list, one action kind,
 * the viewport size, a normalized pointer position, the page scroll percentage and up to 32
 * role boxes in 0..1000 viewport units. No text, URLs, attributes, ids, values or HTML.
 */

export const REPLAY_PAGES = [
  'dashboard', 'commands', 'modules', 'widgets', 'chat-sound', 'roulette', 'clips', 'chat-events', 'triggers',
  'dimafx', 'pet', 'analytics', 'timeline', 'follows', 'referrals', 'redemptions', 'tts', 'follow-defense',
  'moderation', 'library'
] as const;
export type ReplayPage = (typeof REPLAY_PAGES)[number];

export const REPLAY_KINDS = ['open', 'click', 'move', 'scroll', 'change', 'submit', 'invalid', 'error'] as const;
export type ReplayKind = (typeof REPLAY_KINDS)[number];

export const REPLAY_ROLES = [
  'nav', 'heading', 'panel', 'button', 'link', 'toggle', 'tab', 'field', 'select', 'dialog', 'save', 'add', 'edit',
  'delete', 'cancel', 'back', 'help', 'search', 'filter', 'play', 'menu', 'next'
] as const;
export type ReplayRole = (typeof REPLAY_ROLES)[number];

export interface ReplayBox {
  role: ReplayRole;
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface ReplayFrame {
  seq: number;
  ms: number;
  page: ReplayPage;
  kind: ReplayKind;
  width: number;
  height: number;
  x: number;
  y: number;
  scroll: number;
  boxes: ReplayBox[];
}

export interface ReplayBatch {
  session: string;
  version: number;
  frames: ReplayFrame[];
}

export interface ReplayPreference {
  enabled: boolean;
  version: number;
}

export const REPLAY_LIMITS = {
  framesPerBatch: 12,
  batchBytes: 48 * 1024,
  framesPerSession: 600,
  sessionMs: 30 * 60 * 1000,
  idleMs: 5 * 60 * 1000,
  boxesPerFrame: 32,
  /** Space requests out: the API allows 40 per minute per creator. */
  minPostGapMs: 3000,
  /** A partly filled batch waits at most this long. */
  flushDelayMs: 4000
} as const;

const PAGE_SET = new Set<string>(REPLAY_PAGES);
const ROLE_SET = new Set<string>(REPLAY_ROLES);
const KIND_SET = new Set<string>(REPLAY_KINDS);

export function isReplayRole(value: unknown): value is ReplayRole {
  return typeof value === 'string' && ROLE_SET.has(value);
}

/** `/:streamer/modules/<segment>` pages that may be recorded. Everything else under modules is not. */
const MODULE_PAGES: Readonly<Record<string, ReplayPage>> = {
  widgets: 'widgets',
  'chat-sound': 'chat-sound',
  roulette: 'roulette',
  clips: 'clips',
  'chat-events': 'chat-events',
  triggers: 'triggers',
  dimafx: 'dimafx',
  pet: 'pet',
  analytics: 'analytics',
  referrals: 'referrals',
  redemptions: 'redemptions',
  tts: 'tts',
  'follow-defense': 'follow-defense',
  moderation: 'moderation',
  library: 'library'
};

export interface ReplayOwner {
  /** Twitch login, lowercase. */
  login: string;
  /** Twitch user id. */
  id: string;
}

/**
 * The replay page for a route, or null when it must not be recorded: another channel (delegated
 * management), Profile, Settings, billing, Overlay Studio, editors of free text (AI personality,
 * memories, summaries), the embedded 403 and every unknown path.
 */
export function replayPageFor(segments: readonly string[], owner: ReplayOwner): ReplayPage | null {
  const [streamer, section, sub, leaf, ...rest] = segments.map((segment) => segment.trim().toLowerCase());
  if (!streamer || rest.length) return null;
  const login = owner.login.trim().toLowerCase();
  const id = owner.id.trim().toLowerCase();
  if (!(login && streamer === login) && !(id && streamer === id)) return null;
  if (section === 'dashboard' || section === 'commands') return sub === undefined ? section : null;
  if (section !== 'modules') return null;
  if (sub === undefined) return 'modules';
  const page = MODULE_PAGES[sub];
  if (!page) return null;
  if (leaf === undefined) return page;
  if (sub === 'widgets' && (leaf === 'duel' || leaf === 'dbd')) return 'widgets';
  if (sub === 'analytics' && (leaf === 'timeline' || leaf === 'follows')) return leaf;
  return null;
}

/** `{enabled, version}` from the API; null for anything else (treated as off). */
export function parseReplayPreference(value: unknown): ReplayPreference | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  const raw = value as Record<string, unknown>;
  const version = raw['version'];
  if (typeof raw['enabled'] !== 'boolean' || typeof version !== 'number' || !Number.isSafeInteger(version) || version < 0) {
    return null;
  }
  return { enabled: raw['enabled'], version };
}

/** Whether frames may be sent under this preference (the API requires version >= 1). */
export function replayPreferenceAllowsRecording(pref: ReplayPreference | null): pref is ReplayPreference {
  return !!pref && pref.enabled && pref.version >= 1;
}

export function clampInt(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return min;
  return Math.min(max, Math.max(min, Math.round(value)));
}

/** Pointer position in 0..1000 viewport units; 0 when unknown. */
export function normalizePoint(clientX: number, clientY: number, width: number, height: number): { x: number; y: number } {
  if (!(width > 0) || !(height > 0)) return { x: 0, y: 0 };
  return { x: clampInt((clientX / width) * 1000, 0, 1000), y: clampInt((clientY / height) * 1000, 0, 1000) };
}

/** Page scroll as a whole percentage of the scrollable range; 0 when the page does not scroll. */
export function scrollPercent(scrollY: number, scrollHeight: number, viewportHeight: number): number {
  const range = scrollHeight - viewportHeight;
  if (!(range > 0)) return 0;
  return clampInt((scrollY / range) * 100, 0, 100);
}

export interface ViewportRect {
  left: number;
  top: number;
  right: number;
  bottom: number;
}

/**
 * Clips a CSS-pixel rectangle to the viewport and turns it into 0..1000 units with x, y <= 999,
 * w, h >= 1, x + w <= 1000 and y + h <= 1000. Null when nothing of it is visible.
 */
export function normalizeBox(role: ReplayRole, rect: ViewportRect, width: number, height: number): ReplayBox | null {
  if (!(width > 0) || !(height > 0)) return null;
  const left = Math.max(0, rect.left);
  const top = Math.max(0, rect.top);
  const right = Math.min(width, rect.right);
  const bottom = Math.min(height, rect.bottom);
  if (!(right - left >= 1) || !(bottom - top >= 1)) return null;
  const x = clampInt(Math.floor((left / width) * 1000), 0, 999);
  const y = clampInt(Math.floor((top / height) * 1000), 0, 999);
  const x2 = clampInt(Math.ceil((right / width) * 1000), x + 1, 1000);
  const y2 = clampInt(Math.ceil((bottom / height) * 1000), y + 1, 1000);
  return { role, x, y, w: x2 - x, h: y2 - y };
}

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

export function isReplaySessionId(value: unknown): value is string {
  return typeof value === 'string' && UUID_V4.test(value);
}

/** A random lowercase UUIDv4 from 16 random bytes. */
export function replaySessionIdFromBytes(bytes: Uint8Array): string {
  const b = Uint8Array.from(bytes.subarray(0, 16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = Array.from(b, (byte) => byte.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20, 32)}`;
}

/** Bytes of the JSON body (frames only hold ASCII, so characters equal bytes). */
export function replayBatchBytes(batch: ReplayBatch): number {
  return JSON.stringify(batch).length;
}

function isInt(value: unknown, min: number, max: number): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= min && value <= max;
}

function exactKeys(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
  const own = Object.keys(value);
  return own.length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

const FRAME_KEYS = ['seq', 'ms', 'page', 'kind', 'width', 'height', 'x', 'y', 'scroll', 'boxes'] as const;
const BOX_KEYS = ['role', 'x', 'y', 'w', 'h'] as const;

/** Same rules as the API validator: exact keys, integers in range, closed vocabularies. */
export function isValidReplayFrame(frame: unknown): frame is ReplayFrame {
  if (!exactKeys(frame, FRAME_KEYS)) return false;
  const f = frame;
  if (!isInt(f['seq'], 0, REPLAY_LIMITS.framesPerSession - 1) || !isInt(f['ms'], 0, REPLAY_LIMITS.sessionMs)) return false;
  if (typeof f['page'] !== 'string' || !PAGE_SET.has(f['page'])) return false;
  if (typeof f['kind'] !== 'string' || !KIND_SET.has(f['kind'])) return false;
  if (!isInt(f['width'], 1, 10000) || !isInt(f['height'], 1, 10000)) return false;
  if (!isInt(f['x'], 0, 1000) || !isInt(f['y'], 0, 1000) || !isInt(f['scroll'], 0, 100)) return false;
  const boxes = f['boxes'];
  if (!Array.isArray(boxes) || boxes.length > REPLAY_LIMITS.boxesPerFrame) return false;
  return boxes.every((box) => {
    if (!exactKeys(box, BOX_KEYS) || !isReplayRole(box['role'])) return false;
    const x = box['x'];
    const y = box['y'];
    return isInt(x, 0, 999) && isInt(y, 0, 999) && isInt(box['w'], 1, 1000 - x) && isInt(box['h'], 1, 1000 - y);
  });
}

export function isValidReplayBatch(batch: unknown): batch is ReplayBatch {
  if (!exactKeys(batch, ['session', 'version', 'frames'])) return false;
  const frames = batch['frames'];
  return (
    isReplaySessionId(batch['session']) &&
    isInt(batch['version'], 1, Number.MAX_SAFE_INTEGER) &&
    Array.isArray(frames) &&
    frames.length >= 1 &&
    frames.length <= REPLAY_LIMITS.framesPerBatch &&
    frames.every(isValidReplayFrame) &&
    replayBatchBytes(batch as unknown as ReplayBatch) <= REPLAY_LIMITS.batchBytes
  );
}
