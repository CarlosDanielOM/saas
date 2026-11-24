import type { AlertKeyframes } from './keyframes.js';
import type { WidgetKind } from './widget-contract.js';
export type { WidgetKind } from './widget-contract.js';
/**
 * Overlay Studio data model, shared by the API and the site. Portable: copied to dimasite as
 * `overlay-model.generated.ts` by `node scripts/sync-overlay-widget-contract.mjs` (edit only this file).
 */
export const CLIP_DESIGN_VARIANTS = ['classic', 'third', 'tile', 'cinema', 'orbit', 'pill', 'hud', 'slash'] as const;
export type ClipDesignVariant = typeof CLIP_DESIGN_VARIANTS[number];
/**
 * Alert events. The first four shipped with the Studio; each later one is listed in ADDED_ALERT_EVENTS with the
 * ALERT_EVENTS_VERSION that added it. Adding one: this type, ALERT_EVENTS, ADDED_ALERT_EVENTS (+ ALERT_COUNTS when its
 * looks match a number), its source in alert-events.ts, its sample in ast.ts, its default look in default-alerts.ts
 * (art: marketing/alerts) and its names in the site's i18n. Layers and designs saved before it pick it up on load
 * (withAddedAlertEvents here, withDefaultLayouts in default-alerts.ts); OBS pages older than the protocol that added it
 * never receive it (connections.live.ts).
 */
export type AlertEvent = 'sub' | 'bits' | 'follow' | 'raid' | 'streak' | 'modiversary';
export type EventKind = 'tts' | 'trigger' | 'clip' | AlertEvent;
export const ALERT_TRANSITIONS = ['none', 'fade', 'slide-left', 'slide-right', 'slide-up', 'slide-down', 'zoom', 'bounce', 'flip', 'spin'] as const;
export const ALERT_LOOPS = ['none', 'pulse', 'float', 'sway', 'spin'] as const;
export interface AlertMotion {
  enter: typeof ALERT_TRANSITIONS[number]; exit: typeof ALERT_TRANSITIONS[number]; loop: typeof ALERT_LOOPS[number];
  delay: number; enterDuration: number; exitDuration: number; loopDuration: number;
  /** Seconds from the alert's start at which the object is gone (its exit finishes then). Omitted = stays until the alert ends. */
  end?: number;
}
export interface OverlayWidget {
  id: string; kind: WidgetKind; name?: string;
  /** Absent on legacy widgets: each module treats omission as its original v1 config. */
  configVersion?: number;
  /** Module-owned, validated configuration for new modules; legacy flattened fields remain supported. */
  config?: Record<string, unknown>;
  x: number; y: number; width: number; height: number;
  visible: boolean; locked: boolean;
  /** TTS stays active when captions are off; omitted settings default to audio-only. */
  showTtsText?: boolean;
  interactionDesign?: 'card' | 'compact';
  motion?: AlertMotion;
  keyframes?: AlertKeyframes;
  fontFamily?: 'sans' | 'serif' | 'mono'; fontWeight?: 400 | 700; italic?: boolean; textAlign?: 'left' | 'center' | 'right';
  shape?: 'rectangle' | 'ellipse'; borderColor?: string; borderWidth?: number; radius?: number; opacity?: number;
  shadow?: { color: string; blur: number; x: number; y: number };
  mediaUrl?: string; assetId?: string; color?: string; fontSize?: number;
  triggerIds?: string[]; clipDesign?: ClipDesignVariant; designId?: string; events?: AlertEvent[]; text?: string;
  /** Alert layers: the ALERT_EVENTS_VERSION the layer's `events` were chosen with. Absent = before added events (see withAddedAlertEvents). */
  eventsVersion?: number;
  triggerPlacement?: { mode: 'fixed' | 'random'; margin: number };
  /**
   * Videos in alert layouts: present = the video plays its own sound at this volume (0–1, 0 = silent but timed).
   * Clip layers in scenes: how loud clips play there (0–1); absent = full volume.
   */
  volume?: number;
  /** Videos in alert layouts only. Absent = loops (as before); `false` = plays once from its start time and holds its last frame. */
  loop?: boolean;
  /** Trigger looks only: the trigger library item shown (the API adds `mediaUrl`, `mediaType` and `unavailable` in editor form). */
  mediaId?: string;
  /** Alert design pictures: an item of Dima's public overlay library (library.ts) instead of a Studio asset. */
  library?: string;
  /** Editor form of a trigger look (from the API, never stored): the file's kind. */
  mediaType?: 'image' | 'gif' | 'video' | 'audio';
  /** Editor form of a trigger look (from the API, never stored): the library item or its file is gone. */
  unavailable?: boolean;
}
/** An omitted selection receives all triggers; an empty selection receives none. */
export const matchesTrigger = (widget: OverlayWidget, triggerId?: string): boolean => widget.triggerIds === undefined || !!triggerId && widget.triggerIds.includes(triggerId);
/**
 * `end`: seconds from the alert's start at which the sound has stopped (its fade-out finishes then). Omitted = plays until its file or the alert ends.
 * `id` is unique inside its layout (the legacy single sound has none). `assetId` = Overlay Studio asset (alert designs),
 * `mediaId` = trigger library item (trigger looks); `url` is a playback URL only the server produces (never stored).
 */
export interface AlertSound { id?: string; assetId?: string; mediaId?: string; library?: string; url?: string; name?: string; volume: number; delay: number; fadeIn: number; fadeOut: number; end?: number;
  /** Editor form of a trigger look (from the API): the file's kind, and whether its library item is gone. */
  mediaType?: 'image' | 'gif' | 'video' | 'audio'; unavailable?: boolean }
export const MAX_ALERT_SOUNDS = 10;
/** When the sound has stopped: `end` capped at the alert length. At or before `delay` the sound stays silent. */
export function soundStop(sound: AlertSound, duration: number): number {
  return typeof sound.end === 'number' && Number.isFinite(sound.end) ? Math.min(duration, sound.end) : duration;
}
/** `sounds` is the canonical list (0–10, unique ids); `sound` is the legacy single sound / the server's mirror of `sounds[0]`. */
export interface AlertLayout { duration: number; widgets: OverlayWidget[]; sounds?: AlertSound[]; sound?: AlertSound }
const legacySounds = new WeakMap<AlertSound, AlertSound[]>();
/**
 * The layout's sounds: `sounds` wins; a legacy-only `sound` reads as one sound with id `sound`. The same layout always
 * gives the same objects (renderer inputs compare by identity, so a new copy would restart the sound).
 */
export function layoutSounds(layout: AlertLayout | Pick<AlertLayout, 'sounds' | 'sound'>): AlertSound[] {
  if (layout.sounds) return layout.sounds;
  const sound = layout.sound; if (!sound) return [];
  let list = legacySounds.get(sound);
  if (!list) { list = [{ id: 'sound', ...sound }]; legacySounds.set(sound, list); }
  return list;
}
/** A video in an alert layout that plays on the alert's clock: it has its own sound (`volume`) or plays once (`loop: false`). */
export const isTimedVideo = (widget: Pick<OverlayWidget, 'kind' | 'volume' | 'loop'>): boolean => widget.kind === 'video' && (typeof widget.volume === 'number' || widget.loop === false);
/** Sub variants match a tier and raid variants an amount; Bits variants are looks for a shared Bits rule (`ruleId`). */
export interface AlertVariant { id: string; name: string; enabled: boolean; tier?: '1000' | '2000' | '3000'; gift?: true; min?: number; max?: number; ruleId?: string; layout: AlertLayout }
export interface AlertDesign {
  id: string; name: string; revision: number; width: number; height: number;
  events: Record<AlertEvent, AlertLayout>;
  variants?: Partial<Record<AlertEvent, AlertVariant[]>>;
}
export interface OverlayScene {
  id: string; name: string; width: number; height: number;
  widgets: OverlayWidget[]; waitFor: EventKind[]; publicId: string; revision: number;
  published?: { width: number; height: number; widgets: OverlayWidget[]; waitFor: EventKind[]; designs: AlertDesign[] };
}
export const ALERT_EVENTS: AlertEvent[] = ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary'];
export const EVENT_KINDS: EventKind[] = ['tts', 'trigger', 'clip', ...ALERT_EVENTS];
/** Bumped by each release that adds alert events (see AlertEvent). */
export const ALERT_EVENTS_VERSION = 1;
/**
 * Alert events added after the first four: the ALERT_EVENTS_VERSION that added them and the first OVERLAY_PROTOCOL whose
 * OBS page plays them (older pages never receive them). Watch streaks and mod anniversaries are Twitch chat notices.
 */
export const ADDED_ALERT_EVENTS: readonly { kind: AlertEvent; version: number; protocol: number }[] = [{ kind: 'streak', version: 1, protocol: 2 }, { kind: 'modiversary', version: 1, protocol: 2 }];
export const isAddedAlertEvent = (kind: unknown): boolean => ADDED_ALERT_EVENTS.some(added => added.kind === kind);
/** The oldest OBS page protocol that plays this event (0 = every page). */
export const alertEventProtocol = (kind: unknown): number => ADDED_ALERT_EVENTS.find(added => added.kind === kind)?.protocol ?? 0;
const record = (value: unknown): Record<string, unknown> => value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {};
/** Events whose looks match a number (at least, exactly, from–to): raid viewers, watch streak streams, months as a moderator. */
export const ALERT_COUNTS: Partial<Record<AlertEvent, (raw: Record<string, unknown>) => unknown>> = {
  raid: raw => raw['viewers'], streak: raw => record(raw['watch_streak'])['streak_count'], modiversary: raw => record(raw['modiversary'])['months']
};
export const COUNT_ALERT_EVENTS = Object.keys(ALERT_COUNTS) as AlertEvent[];
/** Events that can have looks (variants): sub tiers, Bits rules and counts. Follows have none. */
export const VARIANT_ALERT_EVENTS: AlertEvent[] = ['sub', 'bits', ...COUNT_ALERT_EVENTS];
/** The number an event's looks match, or undefined when it has none or the data is malformed. */
export function alertCount(kind: AlertEvent, raw: Record<string, unknown>): number | undefined {
  const value = ALERT_COUNTS[kind]?.(raw);
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : undefined;
}
/**
 * An alert layer with the events added since it was saved: a layer that plays follows (the general one) plays them too;
 * other layers, such as one only for Bits, are unchanged. The result carries the current version, so a later save keeps the
 * streamer's choice (an event they turned off stays off).
 */
export function withAddedAlertEvents(widget: OverlayWidget): OverlayWidget {
  const version = widget.eventsVersion ?? 0;
  if (widget.kind !== 'alert' || version >= ALERT_EVENTS_VERSION) return widget;
  const events = widget.events ?? [];
  const added = events.includes('follow') ? ADDED_ALERT_EVENTS.filter(e => e.version > version && !events.includes(e.kind)).map(e => e.kind) : [];
  return { ...widget, events: [...events, ...added], eventsVersion: ALERT_EVENTS_VERSION };
}
export const STORAGE_KEY = 'domdimabot-overlay-editor-mock-v2';
export const clone = <T>(value: T): T => structuredClone(value);
export function makeDesign(id: string, name: string): AlertDesign {
  const layout = (event: AlertEvent): AlertLayout => ({ duration: 5, widgets: [
    { id: `${event}-art`, kind: 'animation', x: 50, y: 50, width: 120, height: 120, visible: true, locked: false },
    { id: `${event}-text`, kind: 'text', x: 190, y: 65, width: 530, height: 90, visible: true, locked: false, text: '$(user)' }
  ] });
  return { id, name, revision: 1, width: 800, height: 240,
    events: Object.fromEntries(ALERT_EVENTS.map(event => [event, layout(event)])) as AlertDesign['events'] };
}
export function makeScene(id: string, name: string, designId: string): OverlayScene {
  return { id, name, width: 1920, height: 1080, revision: 0, publicId: `mock-${id}`,
    waitFor: ['tts', 'trigger', 'bits', 'follow'], widgets: [
      { id: 'tts-1', kind: 'tts', x: 670, y: 62, width: 580, height: 160, visible: true, locked: false },
      { id: 'trigger-1', kind: 'trigger', x: 75, y: 755, width: 510, height: 230, visible: true, locked: false },
      { id: 'clip-1', kind: 'clip', x: 1410, y: 775, width: 430, height: 250, visible: true, locked: false },
      { id: 'alert-1', kind: 'alert', x: 640, y: 450, width: 640, height: 192, visible: true, locked: false,
        designId, events: [...ALERT_EVENTS], eventsVersion: ALERT_EVENTS_VERSION }
    ] };
}

/** A sub alert that is a gift: Twitch's channel.subscription.gift always carries the number of subs gifted (`total`), a sub never does. */
export const isGiftEvent = (raw: Record<string, unknown>): boolean => typeof raw['total'] === 'number';
/**
 * Sub and counted events (raid, watch streak, mod anniversary): ordered rules, the first enabled match wins. Bits: the
 * shared Bits rule that matched the cheer picks its look; no rule, or a rule without its own look, uses the default.
 * Malformed data uses the default.
 */
export function matchingVariant(design: AlertDesign, kind: AlertEvent, raw: Record<string, unknown>, bitsRule?: { id: string } | null): AlertVariant | undefined {
  if (kind === 'follow') return undefined;
  if (kind === 'bits') return bitsRule ? design.variants?.bits?.find(v => v.ruleId === bitsRule.id) : undefined;
  // A gift plays the first gifted-subs look; without one it falls back to the tier looks, as gifts always did.
  if (kind === 'sub' && isGiftEvent(raw)) { const gift = design.variants?.sub?.find(v => v.enabled && v.gift); if (gift) return gift; }
  return design.variants?.[kind]?.find(v => {
    if (!v.enabled) return false;
    if (kind === 'sub') return !v.gift && !!v.tier && raw['tier'] === v.tier;
    const amount = alertCount(kind, raw);
    return amount !== undefined && amount >= (v.min ?? 0) && (v.max === undefined || amount <= v.max);
  });
}
export function selectAlertLayout(design: AlertDesign, kind: AlertEvent, raw: Record<string, unknown>, bitsRule?: { id: string } | null): AlertLayout {
  return matchingVariant(design, kind, raw, bitsRule)?.layout ?? design.events[kind];
}
export const designLayouts = (design: AlertDesign): AlertLayout[] => [
  ...Object.values(design.events), ...Object.values(design.variants ?? {}).flatMap(variants => variants.map(v => v.layout))
];
