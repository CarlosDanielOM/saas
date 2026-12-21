import { validKeyframes } from './keyframes.js';
import { randomBytes } from 'node:crypto';
import { Schema, model } from 'mongoose';
import Users from '../schemas/users.schema.js';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import { CLIP_DESIGN_VARIANTS, MAX_ALERT_SOUNDS, ALERT_TRANSITIONS, ALERT_LOOPS, ALERT_EVENTS, ALERT_EVENTS_VERSION, EVENT_KINDS, VARIANT_ALERT_EVENTS, isAddedAlertEvent, withAddedAlertEvents, type AlertEvent, type AlertLayout, type AlertSound, type AlertVariant, type AlertDesign, type OverlayScene, type OverlayWidget, makeScene } from './model.js';
import { initialQueueState, type QueueState } from './controls.js';
import { parseTemplate } from './ast.js';
import { BRAND_BANNER_DEFAULT, BRAND_BANNER_KIND, brandBannerDesign, brandBannerSpec, fitBrandBanner, parseWidgetModuleConfig } from './widget-contract.js';
import { MAX_BITS_RULES, validRuleId } from '../bits_rules/model.js';
import { designsWithLibraryUrls, isLibraryId, libraryUrl } from './library.js';
import { makeDefaultDesign, withDefaultLayouts, type DefaultAlertLanguage } from './default-alerts.js';

export class OverlayError extends Error { constructor(message: string, readonly status = 400) { super(message); } }
export interface StudioState { schemaVersion: 1; revision: number; scenes: OverlayScene[]; designs: AlertDesign[] }
interface Stored extends StudioState { _id: string; controls?: QueueState }
const schema = new Schema<Stored>({ _id: String, schemaVersion: Number, revision: Number, scenes: [Schema.Types.Mixed], designs: [Schema.Types.Mixed], controls: Schema.Types.Mixed }, { versionKey: false, collection: 'overlay_studios' });
schema.index({ 'scenes.publicId': 1 }, { unique: true });
export const Studio = model<Stored>('OverlayStudio', schema);
export const token = () => randomBytes(24).toString('hex');
export async function requireOverlayAccount(channel: string) {
  await getMongoDBConnection('overlay-studio');
  if (!await Users.exists({ accounts: { $elemMatch: { type: 'twitch', id: channel } } })) throw new OverlayError('Overlay account unavailable', 403);
}
export function object(value: unknown): Record<string, unknown> { if (!value || typeof value !== 'object' || Array.isArray(value)) throw new OverlayError('Expected an object'); return value as Record<string, unknown>; }
export function string(value: unknown, max = 100): string { if (typeof value !== 'string' || !value.trim() || value.length > max) throw new OverlayError('Invalid text'); return value; }
function id(value: unknown) { const result = string(value); if (!/^[a-zA-Z0-9_-]+$/.test(result)) throw new OverlayError('Invalid ID'); return result; }
function number(value: unknown, min: number, max: number) { if (typeof value !== 'number' || !Number.isFinite(value) || value < min || value > max) throw new OverlayError('Invalid dimension or duration'); return value; }
/** Optional end time (seconds from the alert's start); an absent key stays absent so older data is unchanged. */
const endTime = (value: Record<string, unknown>) => value.end !== undefined ? { end: number(value.end, .1, 120) } : {};
function boolean(value: unknown) { if (typeof value !== 'boolean') throw new OverlayError('Expected a boolean'); return value; }
function list(value: unknown, max: number): unknown[] { if (!Array.isArray(value) || value.length > max) throw new OverlayError('Too many or invalid items'); return value; }
function unique<T extends { id: string }>(items: T[]): T[] { if (new Set(items.map(x => x.id)).size !== items.length) throw new OverlayError('Duplicate ID'); return items; }
export function canvas(v: Record<string, unknown>) { return { width: number(v.width, 100, 7680), height: number(v.height, 100, 7680) }; }
/** `design`: Overlay Studio alert designs (Studio assets). `trigger`: trigger looks (channel media library items, see trigger-look.ts). */
export type LayoutMode = 'design' | 'trigger';
const hex24 = (value: unknown) => typeof value === 'string' && /^[a-f0-9]{24}$/.test(value);
/**
 * The DomDimaBot logo banner keeps only its place, size, lock and design: every other field (name, colour, opacity,
 * border, shadow, media...) is dropped, it is always shown, the width never goes below the overlay's minimum for its
 * design and the height always follows the design's aspect ratio. Checked on every save, so a new canvas size or design
 * refits it, and older editor tabs (which can drag, resize or hide any layer) can't break the rules.
 */
function brandBanner(item: OverlayWidget, raw: Record<string, unknown>, scene: { width: number; height: number }): OverlayWidget {
  const design = brandBannerDesign(raw) ?? BRAND_BANNER_DEFAULT;
  return { id: item.id, kind: item.kind, configVersion: 1, config: { design }, x: item.x, y: item.y,
    ...fitBrandBanner(brandBannerSpec(design)!, item.width, scene.width), visible: true, locked: item.locked };
}
/** `scene`: the canvas of the overlay these layers belong to (scenes only; layouts pass none). */
function widgets(value: unknown, nested: boolean, mode: LayoutMode = 'design', scene?: { width: number; height: number }): OverlayWidget[] {
  return unique(list(value, 60).map(raw => {
    const w = object(raw); const kind = string(w.kind) as OverlayWidget['kind'];
    const moduleConfig = parseWidgetModuleConfig(w, nested ? 'design' : 'scene');
    if (!moduleConfig) throw new OverlayError('Invalid widget module configuration');
    const item: OverlayWidget = { id: id(w.id), kind, x: number(w.x, -16000, 16000), y: number(w.y, -16000, 16000), width: number(w.width, 5, 16000), height: number(w.height, 5, 16000), visible: boolean(w.visible), locked: boolean(w.locked) };
    if (kind === BRAND_BANNER_KIND) {
      if (nested || !scene) throw new OverlayError('The DomDimaBot banner belongs in an overlay');
      return brandBanner(item, { ...moduleConfig.legacy, ...(moduleConfig.config ? { config: moduleConfig.config } : {}) }, scene);
    }
    if (moduleConfig.configVersion !== undefined) item.configVersion = moduleConfig.configVersion;
    if (moduleConfig.config !== undefined) item.config = moduleConfig.config;
    Object.assign(item, moduleConfig.legacy);
    if (w.keyframes !== undefined) {
      if (!nested || !validKeyframes(w.keyframes)) throw new OverlayError('Invalid object keyframes');
      // Rebuild the accepted data rather than storing unrecognized client fields.
      item.keyframes = Object.fromEntries(Object.entries(w.keyframes).map(([phase, sequence]) => [phase, { tracks: sequence.tracks.map(track => ({ property: track.property, points: track.points.map(({offset, value, easing}) => ({offset, value, easing})) })) }]));
    }
    if (w.motion !== undefined) {
      if (!nested) throw new OverlayError('Object animations require an alert design');
      const motion = object(w.motion);
      if (!ALERT_TRANSITIONS.includes(motion.enter as never) || !ALERT_TRANSITIONS.includes(motion.exit as never) || !ALERT_LOOPS.includes(motion.loop as never)) throw new OverlayError('Invalid object animation');
      item.motion = { enter: motion.enter as NonNullable<OverlayWidget['motion']>['enter'], exit: motion.exit as NonNullable<OverlayWidget['motion']>['exit'], loop: motion.loop as NonNullable<OverlayWidget['motion']>['loop'],
        delay: number(motion.delay, 0, 120), enterDuration: number(motion.enterDuration, .1, 5), exitDuration: number(motion.exitDuration, .1, 5), loopDuration: number(motion.loopDuration, .2, 10), ...endTime(motion) };
    }
    if (w.name !== undefined) item.name = typeof w.name === 'string' && w.name.length <= 80 ? w.name : string(w.name, 80);
    if (w.showTtsText !== undefined) {
      if (kind !== 'tts') throw new OverlayError('Spoken text settings require a TTS widget');
      item.showTtsText = boolean(w.showTtsText);
    }
    if (w.clipDesign !== undefined) {
      if (kind !== 'clip' || !CLIP_DESIGN_VARIANTS.includes(w.clipDesign as never)) throw new OverlayError('Invalid clip design');
      item.clipDesign = w.clipDesign as OverlayWidget['clipDesign'];
    }
    if (w.triggerIds !== undefined) {
      if (kind !== 'trigger') throw new OverlayError('Trigger filters require a trigger widget');
      item.triggerIds = list(w.triggerIds, 1000).map(value => {
        if (typeof value !== 'string' || !/^[a-f0-9]{24}$/.test(value)) throw new OverlayError('Invalid trigger selection');
        return value;
      });
      if (new Set(item.triggerIds).size !== item.triggerIds.length) throw new OverlayError('Duplicate trigger selection');
    }
    if (w.triggerPlacement !== undefined) {
      if (nested || kind !== 'trigger') throw new OverlayError('Trigger placement requires a trigger widget');
      const placement = object(w.triggerPlacement);
      if (placement.mode !== 'fixed' && placement.mode !== 'random') throw new OverlayError('Invalid trigger placement');
      item.triggerPlacement = { mode: placement.mode, margin: number(placement.margin, 0, 500) };
    }
    // `eventsVersion` is never taken from the client: validateState() sets it from the editor version (writer).
    if (kind === 'alert') { item.designId = id(w.designId); item.events = [...new Set(list(w.events, ALERT_EVENTS.length * 2).map(e => { if (!ALERT_EVENTS.includes(e as never)) throw new OverlayError('Invalid event'); return e as typeof ALERT_EVENTS[number]; }))]; }
    if (kind === 'custom' && !/^[a-f0-9]{24}$/.test(String(item.config?.['widgetId'] ?? ''))) throw new OverlayError('Choose a custom widget for this layer');
    if (kind === 'text') { item.text = typeof w.text === 'string' ? w.text : ''; if (nested) { try { parseTemplate(item.text); } catch (e) { throw new OverlayError((e as Error).message); } } }
    if (mode === 'trigger') {
      // Playback URLs come from the server only: a sent mediaUrl is dropped.
      if (w.assetId !== undefined) throw new OverlayError('Trigger looks use media from your trigger library, not Overlay Studio assets');
      if (w.mediaId !== undefined) {
        if (!['image', 'video'].includes(kind) || !hex24(w.mediaId)) throw new OverlayError('Invalid trigger media');
        item.mediaId = w.mediaId as string;
      }
    } else if (w.assetId) {
      if (!['image', 'video'].includes(kind) || !/^[a-f0-9]{24}$/.test(String(w.assetId))) throw new OverlayError('Invalid design asset');
      item.assetId = id(w.assetId);
    } else if (w.library !== undefined && (!w.mediaUrl || w.mediaUrl === libraryUrl(String(w.library)))) {
      // A picture from Dima's public overlay library: the id is the source; its own URL (filled in for OBS) is dropped.
      // A Studio asset or a different typed link wins over it: editors that predate the library keep the unknown field.
      if (!nested || kind !== 'image' || !isLibraryId(w.library, 'image')) throw new OverlayError('Invalid library picture');
      item.library = w.library;
    } else if (w.mediaUrl) { const url = string(w.mediaUrl, 2048); if (!/^https:\/\//i.test(url) || new URL(url).username || new URL(url).password) throw new OverlayError('Media requires an HTTPS URL'); item.mediaUrl = url; }
    if (w.color) { if (!/^#[0-9a-f]{6}$/i.test(String(w.color))) throw new OverlayError('Invalid color'); item.color = String(w.color); }
    if (w.fontSize !== undefined) item.fontSize = number(w.fontSize, 8, 300);
    for (const [key, choices] of Object.entries({ fontFamily: ['sans', 'serif', 'mono'], fontWeight: [400, 700], textAlign: ['left', 'center', 'right'], shape: ['rectangle', 'ellipse'] })) {
      if (w[key] !== undefined) { if (!(choices as unknown[]).includes(w[key])) throw new OverlayError('Invalid object style'); Object.assign(item, { [key]: w[key] }); }
    }
    if (w.italic !== undefined) item.italic = boolean(w.italic);
    for (const [key, max] of [['borderWidth', 40], ['radius', 500], ['opacity', 1]] as const) if (w[key] !== undefined) item[key] = number(w[key], 0, max);
    if (w.borderColor !== undefined) item.borderColor = color(w.borderColor);
    // A clip layer's own volume (scenes only: clip layers never sit in a layout). Clips never loop.
    if (kind === 'clip' && !nested && w.volume !== undefined && w.loop === undefined) item.volume = number(w.volume, 0, 1);
    else if (w.volume !== undefined || w.loop !== undefined) {
      if (!nested) throw new OverlayError('Video sound and looping require an alert layout');
      if (kind !== 'video') throw new OverlayError('Only videos have sound and looping settings');
      if (w.volume !== undefined) item.volume = number(w.volume, 0, 1);
      if (w.loop !== undefined) item.loop = boolean(w.loop);
    }
    if (w.shadow !== undefined) { const shadow = object(w.shadow); item.shadow = { color: color(shadow.color), blur: number(shadow.blur, 0, 100), x: number(shadow.x, -100, 100), y: number(shadow.y, -100, 100) }; }
    return item;
  }));
}
function color(value: unknown): string { if (typeof value !== 'string' || !/^#[0-9a-f]{6}$/i.test(value)) throw new OverlayError('Invalid color'); return value; }
function alertSound(raw: unknown, mode: LayoutMode, withId: boolean): AlertSound {
  const sound = object(raw);
  let source: Pick<AlertSound, 'assetId' | 'mediaId' | 'library'>;
  if (mode === 'trigger') {
    if (sound.assetId !== undefined) throw new OverlayError('Trigger looks use media from your trigger library, not Overlay Studio assets');
    if (!hex24(sound.mediaId)) throw new OverlayError('Invalid trigger sound');
    source = { mediaId: sound.mediaId as string };
  } else if (sound.assetId === undefined && sound.library !== undefined) {
    // A Dima library sound; a Studio asset wins over it (see widgets()).
    if (!isLibraryId(sound.library, 'audio')) throw new OverlayError('Invalid library sound');
    source = { library: sound.library as string };
  } else {
    if (!hex24(sound.assetId)) throw new OverlayError('Invalid alert sound');
    source = { assetId: sound.assetId as string };
  }
  // Rebuilt field by field: unknown fields (and a sent `url`) are dropped.
  return { ...(withId ? { id: id(sound.id) } : {}), ...source, ...(sound.name === undefined ? {} : { name: string(sound.name, 120) }),
    volume: number(sound.volume, 0, 1), delay: number(sound.delay, 0, 120), fadeIn: number(sound.fadeIn, 0, 10), fadeOut: number(sound.fadeOut, 0, 10), ...endTime(sound) };
}
export const MAX_LAYOUT_SOUNDS = MAX_ALERT_SOUNDS;
/**
 * `writer` is the save body's editor version. From 2 on, `sounds` is authoritative and `sound` is ignored. Without one
 * (an old editor tab, which keeps `sounds` as an unknown field and edits only `sound`), its edit is merged: `sound`
 * replaces the fields of `sounds[0]`, a missing `sound` removes `sounds[0]`, and with no `sounds` it becomes the only one.
 * Alert designs store the legacy mirror `sound` (= `sounds[0]` without its id) for OBS pages on the old renderer;
 * trigger looks are `sounds`-only.
 */
export function alertLayout(raw: unknown, writer?: number, mode: LayoutMode = 'design'): AlertLayout {
  const layout = object(raw), result: AlertLayout = { duration: number(layout.duration, 1, 120), widgets: widgets(layout.widgets, true, mode) };
  const listed = layout.sounds === undefined ? undefined : list(layout.sounds, MAX_LAYOUT_SOUNDS).map(sound => alertSound(sound, mode, true));
  let sounds: AlertSound[];
  if (mode === 'trigger' || (writer ?? 0) >= 2) sounds = listed ?? [];
  else {
    const single = layout.sound === undefined ? undefined : alertSound(layout.sound, mode, false);
    if (listed?.length) sounds = single ? [{ id: listed[0].id, ...single }, ...listed.slice(1)] : listed.slice(1);
    else sounds = single ? [{ id: 'sound', ...single }] : [];
  }
  unique(sounds as (AlertSound & { id: string })[]);
  if (sounds.length) {
    result.sounds = sounds;
    if (mode === 'design') { const { id: _id, ...first } = sounds[0]; result.sound = first; }
  }
  return result;
}
/**
 * An alert layer saved by an editor from before watch streaks and mod anniversaries (writer < 3): that editor can't show
 * them, so they stay as they were on the saved layer (or on the layer as loaded, see withAddedAlertEvents).
 */
function oldEditorEvents(item: OverlayWidget, previous: OverlayWidget | undefined): OverlayWidget {
  // Nothing chosen for them yet (a layer saved before them): loading adds them (withAddedAlertEvents).
  if (previous?.kind !== 'alert' || previous.eventsVersion === undefined) return item;
  const events = [...(item.events ?? []).filter(e => !isAddedAlertEvent(e)), ...(previous.events ?? []).filter(e => isAddedAlertEvent(e))];
  return { ...item, events, eventsVersion: previous.eventsVersion };
}
/** At most one logo banner per overlay, always the top layer (last): new layers go under it, whatever the editor sent. */
function pinBrandBanner(list: OverlayWidget[]): OverlayWidget[] {
  const banners = list.filter(w => w.kind === BRAND_BANNER_KIND);
  if (banners.length > 1) throw new OverlayError('An overlay can show the DomDimaBot banner only once');
  return banners.length && list.at(-1) !== banners[0] ? [...list.filter(w => w !== banners[0]), banners[0]] : list;
}
export function validateState(raw: unknown, previous: StudioState): Pick<StudioState, 'scenes' | 'designs'> {
  const body = object(raw);
  if (body.writer !== undefined && (typeof body.writer !== 'number' || !Number.isInteger(body.writer) || body.writer < 1)) throw new OverlayError('Invalid editor version');
  const writer = body.writer as number | undefined;
  const designs = unique(list(body.designs, 50).map(raw => {
    const d = object(raw); const events = object(d.events); const old = previous.designs.find(x => x.id === d.id);
    const design: AlertDesign = { id: id(d.id), name: string(d.name, 80), ...canvas(d), revision: (old?.revision ?? 0) + 1, events: {} as AlertDesign['events'] };
    // Events added later may be missing (an editor from before them): the saved layout stays, else the default look plays.
    for (const kind of ALERT_EVENTS) {
      if (events[kind] !== undefined || !isAddedAlertEvent(kind)) design.events[kind] = alertLayout(events[kind], writer);
      else if (old?.events?.[kind]) design.events[kind] = old.events[kind];
    }
    if (d.variants !== undefined) {
      const variants = object(d.variants); design.variants = {};
      if (Object.keys(variants).some(key => !VARIANT_ALERT_EVENTS.includes(key as AlertEvent))) throw new OverlayError('Invalid variant event');
      for (const kind of VARIANT_ALERT_EVENTS) if (variants[kind] !== undefined) {
        design.variants[kind] = unique(list(variants[kind], kind === 'bits' ? MAX_BITS_RULES : 10).map(raw => {
          const v = object(raw);
          const result: AlertVariant = { id: id(v.id), name: string(v.name, 80), enabled: boolean(v.enabled), layout: alertLayout(v.layout, writer) };
          if (kind === 'bits') {
            // Amounts, order and on/off live in the shared Bits rule; the design only keeps the look.
            if (v.tier !== undefined || v.min !== undefined || v.max !== undefined || !validRuleId(v.ruleId)) throw new OverlayError('Bits looks follow your Bits rules now. Reload the editor.');
            result.ruleId = v.ruleId;
          } else if (kind === 'sub') {
            if (v.min !== undefined || v.max !== undefined || v.ruleId !== undefined) throw new OverlayError('Choose a subscription tier');
            // A tier wins over `gift`: the current editor never sends both, so both means an older editor picked a tier.
            if (['1000', '2000', '3000'].includes(v.tier as string)) result.tier = v.tier as AlertVariant['tier'];
            else if (v.gift === true && v.tier === undefined) result.gift = true;
            else throw new OverlayError('Choose a subscription tier');
          } else {
            if (v.tier !== undefined || v.ruleId !== undefined) throw new OverlayError('Invalid amount rule');
            for (const key of ['min', 'max'] as const) if (v[key] !== undefined) {
              result[key] = number(v[key], 0, 1000000000);
              if (!Number.isInteger(result[key])) throw new OverlayError('Use a whole amount');
            }
            if (result.min === undefined || (result.max !== undefined && result.max < result.min)) throw new OverlayError('Invalid amount range');
          }
          return result;
        }));
        if (kind === 'bits' && new Set(design.variants.bits!.map(v => v.ruleId)).size !== design.variants.bits!.length) throw new OverlayError('A Bits rule can only have one look per design');
      }
    }
    // Editors from before the added events keep their looks (variants) as saved, whatever they send for them.
    if ((writer ?? 0) < 3) for (const kind of VARIANT_ALERT_EVENTS) if (isAddedAlertEvent(kind) && old?.variants?.[kind] && !(design.variants?.[kind])) {
      design.variants = { ...design.variants, [kind]: old.variants[kind] };
    }
    return design;
  }));
  const scenes = unique(list(body.scenes, 25).map(raw => {
    const s = object(raw); const old = previous.scenes.find(x => x.id === s.id), size = canvas(s);
    const scene: OverlayScene = { id: id(s.id), name: string(s.name, 80), ...size, widgets: pinBrandBanner(widgets(s.widgets, false, 'design', size)),
      waitFor: [...new Set(list(s.waitFor, EVENT_KINDS.length).map(e => { if (!EVENT_KINDS.includes(e as never)) throw new OverlayError('Invalid wait category'); return e as typeof EVENT_KINDS[number]; }))],
      publicId: old?.publicId ?? token(), revision: old?.revision ?? 0, ...(old?.published ? { published: old.published } : {}) };
    // Older editors can't show the added events: "wait for" keeps them as saved.
    if ((writer ?? 0) < 3 && old) scene.waitFor = [...scene.waitFor.filter(kind => !isAddedAlertEvent(kind)), ...old.waitFor.filter(kind => isAddedAlertEvent(kind))];
    // The current editor (writer 3) sends each alert layer's full choice of events; older editors keep the added ones as they were.
    scene.widgets = scene.widgets.map(w => w.kind !== 'alert' ? w : (writer ?? 0) >= 3 ? { ...w, eventsVersion: ALERT_EVENTS_VERSION }
      : oldEditorEvents(w, old?.widgets.find(x => x.id === w.id)));
    if (scene.widgets.some(w => w.kind === 'alert' && !designs.some(d => d.id === w.designId))) throw new OverlayError('Alert design is missing');
    return scene;
  }));
  if (!scenes.length || !designs.length) throw new OverlayError('Keep at least one overlay and alert design');
  if (Buffer.byteLength(JSON.stringify({ scenes, designs })) > 4 * 1024 * 1024) throw new OverlayError('Overlay storage limit reached');
  return { scenes, designs };
}
const languages = new Map<string, { language: DefaultAlertLanguage; at: number }>();
/** The owner's language for Dima's default alert text (es → Spanish, else English), cached for ten minutes. */
async function ownerLanguage(channel: string): Promise<DefaultAlertLanguage> {
  const cached = languages.get(channel);
  if (cached && Date.now() - cached.at < 10 * 60_000) return cached.language;
  const owner = await Users.findOne({ accounts: { $elemMatch: { type: 'twitch', id: channel } } }).select('language').lean();
  const language = owner?.language === 'es' ? 'es' : 'en';
  if (languages.size >= 2000) languages.clear();
  languages.set(channel, { language, at: Date.now() });
  return language;
}
/** Alert layers with the alert events added since they were saved (see withAddedAlertEvents). */
const currentWidgets = (widgets: OverlayWidget[]): OverlayWidget[] =>
  widgets.some(w => w.kind === 'alert' && (w.eventsVersion ?? 0) < ALERT_EVENTS_VERSION) ? widgets.map(withAddedAlertEvents) : widgets;
/** Designs with a layout for every alert event: missing ones play Dima's default look (see withDefaultLayouts). */
async function currentDesigns(designs: AlertDesign[], channel: string): Promise<AlertDesign[]> {
  if (designs.every(d => ALERT_EVENTS.every(kind => d.events?.[kind]))) return designs;
  const language = await ownerLanguage(channel);
  return designs.map(design => withDefaultLayouts(design, language));
}
/**
 * Saved overlays as the current editor and OBS pages read them, drafts and published copies alike (so the published
 * status still compares like with like). Nothing is written here; the next save stores it.
 */
async function currentScene(scene: OverlayScene, channel: string): Promise<OverlayScene> {
  return { ...scene, widgets: currentWidgets(scene.widgets),
    ...(scene.published ? { published: { ...scene.published, widgets: currentWidgets(scene.published.widgets), designs: await currentDesigns(scene.published.designs, channel) } } : {}) };
}
export async function load(channel: string): Promise<StudioState> {
  await requireOverlayAccount(channel); let stored = await Studio.findById(channel).lean();
  if (!stored) {
    // New studios start with the Dima default alerts, written in the streamer's language.
    const language = await ownerLanguage(channel);
    const design = makeDefaultDesign('starter', language === 'es' ? 'Mis alertas' : 'My alerts', language);
    const scene = makeScene('main', 'My overlay', design.id); scene.publicId = token();
    try { await Studio.create({ _id: channel, schemaVersion: 1, revision: 0, scenes: [scene], designs: [design] }); } catch (e) { if ((e as { code?: number }).code !== 11000) throw e; }
    stored = await Studio.findById(channel).lean();
  }
  return { schemaVersion: 1, revision: stored!.revision, scenes: await Promise.all(stored!.scenes.map(scene => currentScene(scene, channel))), designs: await currentDesigns(stored!.designs, channel) };
}
export async function change(channel: string, revision: number, operation: (state: StudioState) => void | Promise<void>): Promise<StudioState> {
  const state = await load(channel); if (!Number.isInteger(revision) || revision !== state.revision) throw new OverlayError('The draft changed. Reload before saving.', 409);
  await operation(state);
  const result = await Studio.updateOne({ _id: channel, revision }, { $set: { scenes: state.scenes, designs: state.designs }, $inc: { revision: 1 } });
  if (!result.modifiedCount) throw new OverlayError('The draft changed. Reload before saving.', 409);
  return { ...state, revision: revision + 1 };
}
export async function publicState(publicId: string) {
  if (!/^[a-f0-9]{48}$/.test(publicId)) throw new OverlayError('Overlay not found', 404);
  await getMongoDBConnection('overlay-public');
  const state = await Studio.findOne({ 'scenes.publicId': publicId }).lean();
  if (!state) throw new OverlayError('Overlay not found', 404);
  await requireOverlayAccount(state._id);
  const stored = state.scenes.find(s => s.publicId === publicId)!;
  if (!stored.published) throw new OverlayError('This overlay has not been published', 404);
  const scene = await currentScene(stored, state._id), published = scene.published!;
  // Library pictures and sounds also carry their file URL here, for OBS pages still on an older renderer.
  const snapshot = { ...published, designs: designsWithLibraryUrls(published.designs) };
  // `sceneId` stays on the server (the logo banner check and its sessions name overlays by id, never by link).
  return { channel: state._id, publicId, sceneId: stored.id, revision: scene.revision, snapshot, controls: { ...initialQueueState(), ...state.controls } };
}
