import { validKeyframes } from './overlay-keyframes.generated';
import { CLIP_DESIGN_VARIANTS } from '../clips/clips.model';
import { DOCUMENT } from '@angular/common';
import { Injectable, inject } from '@angular/core';
import { ALERT_EVENTS, EVENT_KINDS, ALERT_TRANSITIONS, ALERT_LOOPS, MAX_ALERT_SOUNDS, VARIANT_ALERT_EVENTS, isAddedAlertEvent, withAddedAlertEvents, type AlertDesign, type AlertEvent, type AlertLayout, type OverlayScene, type OverlayWidget } from './overlay-model.generated';
import { STUDIO_WRITER } from './overlay-protocol.generated';
import { withDefaultLayouts, type DefaultAlertLanguage } from './overlay-default-alerts.generated';
import { mergeOldEditorSounds, withDesignSoundLists } from './overlay-editor-sounds';
import { validWidgetModuleConfig, type WidgetPlacement } from './overlay-widget-contract.generated';
import { isLibraryId } from './overlay-library.generated';

export type DraftScene = Omit<OverlayScene, 'publicId' | 'published' | 'revision'>;
export interface LocalOverlayDraft {
  schemaVersion: 1;
  /**
   * The editor version that wrote it (STUDIO_WRITER): 2+ keeps `sounds` only (absent = the editor before, see
   * `mergeOldEditorSounds`); 3+ knows watch streaks and mod anniversaries (older drafts get them as on load).
   */
  writer?: number;
  channelID: string;
  updatedAt: number;
  revision: number;
  scenes: DraftScene[];
  designs: AlertDesign[];
  designDraft: AlertDesign | null;
  sceneId: string;
  designEvent: AlertEvent;
  variantId?: string | null;
  selectedId: string | null;
}
export interface OverlayRecovery { key: string; serialized: string; draft: LocalOverlayDraft }
const PREFIX = 'domdimabot-overlay-draft:';
const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value);
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value);
/** Optional object/sound end, the same range the API accepts. */
const validEnd = (value: unknown): boolean => value === undefined || finite(value) && value >= .1 && value <= 120;
function validMotion(value: unknown): boolean {
  if (value === undefined) return true;
  if (!record(value) || !ALERT_TRANSITIONS.includes(value['enter'] as never) || !ALERT_TRANSITIONS.includes(value['exit'] as never) || !ALERT_LOOPS.includes(value['loop'] as never)) return false;
  return ([['delay', 0, 120], ['enterDuration', .1, 5], ['exitDuration', .1, 5], ['loopDuration', .2, 10]] as [string, number, number][]).every(([key, min, max]) => {
    const n = value[key]; return finite(n) && n >= Number(min) && n <= Number(max);
  }) && validEnd(value['end']);
}
function validWidgets(value: unknown, placement: WidgetPlacement): value is OverlayWidget[] {
  return Array.isArray(value) && value.length <= 1000 && value.every(w => record(w)
    && typeof w['id'] === 'string' && typeof w['kind'] === 'string'
    && validWidgetModuleConfig(w, placement)
    && ['x', 'y', 'width', 'height'].every(key => finite(w[key]))
    && typeof w['visible'] === 'boolean' && typeof w['locked'] === 'boolean'
    && (w['showTtsText'] === undefined || w['kind'] === 'tts' && typeof w['showTtsText'] === 'boolean')
    && ['name', 'mediaUrl', 'assetId', 'library', 'color', 'designId', 'text'].every(key => w[key] === undefined || typeof w[key] === 'string')
    && (w['clipDesign'] === undefined || w['kind'] === 'clip' && CLIP_DESIGN_VARIANTS.includes(w['clipDesign'] as never))
    && (w['triggerIds'] === undefined || w['kind'] === 'trigger' && Array.isArray(w['triggerIds']) && w['triggerIds'].length <= 1000 && new Set(w['triggerIds']).size === w['triggerIds'].length && w['triggerIds'].every(value => typeof value === 'string' && /^[a-f0-9]{24}$/.test(value)))
    && (w['keyframes'] === undefined || validKeyframes(w['keyframes']))
    && validStyle(w) && validMotion(w['motion'])
    && (w['fontSize'] === undefined || finite(w['fontSize']))
    && (w['events'] === undefined || Array.isArray(w['events']) && w['events'].every(event => ALERT_EVENTS.includes(event)))
    && (w['volume'] === undefined || (placement === 'design' && w['kind'] === 'video' || placement === 'scene' && w['kind'] === 'clip') && finite(w['volume']) && w['volume'] >= 0 && w['volume'] <= 1)
    && (w['loop'] === undefined || placement === 'design' && w['kind'] === 'video' && typeof w['loop'] === 'boolean'));
}
function validSound(value: unknown): boolean {
  if (value === undefined) return true;
  if (!record(value) || value['id'] !== undefined && (typeof value['id'] !== 'string' || !/^[a-zA-Z0-9_-]{1,100}$/.test(value['id']))) return false;
  // Same sources as the API (store.ts alertSound): a Studio asset, or a Dima library sound when there is no asset.
  if (value['assetId'] === undefined && value['library'] !== undefined) { if (!isLibraryId(value['library'], 'audio')) return false; }
  else if (typeof value['assetId'] !== 'string' || !/^[a-f0-9]{24}$/.test(value['assetId'])) return false;
  if (value['name'] !== undefined && (typeof value['name'] !== 'string' || !value['name'].trim() || value['name'].length > 120)) return false;
  return ([['volume', 1], ['delay', 120], ['fadeIn', 10], ['fadeOut', 10]] as [string, number][]).every(([key, max]) => finite(value[key]) && value[key] >= 0 && value[key] <= max) && validEnd(value['end']);
}
function validStyle(w: Record<string, unknown>): boolean {
  if (Object.entries({fontFamily:['sans','serif','mono'],fontWeight:[400,700],textAlign:['left','center','right'],shape:['rectangle','ellipse']}).some(([key, values]) => w[key] !== undefined && !(values as unknown[]).includes(w[key]))) return false;
  if (w['italic'] !== undefined && typeof w['italic'] !== 'boolean') return false;
  if (([['borderWidth',40],['radius',500],['opacity',1]] as const).some(([key,max]) => w[key] !== undefined && (!finite(w[key]) || w[key] < 0 || w[key] > max))) return false;
  const color = (value: unknown) => typeof value === 'string' && /^#[0-9a-f]{6}$/i.test(value);
  if (w['borderColor'] !== undefined && !color(w['borderColor'])) return false;
  const shadow = w['shadow'];
  return shadow === undefined || record(shadow) && color(shadow['color']) && finite(shadow['blur']) && shadow['blur'] >= 0 && shadow['blur'] <= 100 && ['x','y'].every(key => finite(shadow[key]) && Math.abs(shadow[key]) <= 100);
}
function validSounds(value: unknown): boolean {
  if (value === undefined) return true;
  return Array.isArray(value) && value.length <= MAX_ALERT_SOUNDS && value.every(sound => record(sound) && typeof sound['id'] === 'string' && validSound(sound))
    && new Set(value.map(sound => (sound as Record<string, unknown>)['id'])).size === value.length;
}
function validLayout(layout: unknown): boolean { return record(layout) && finite(layout['duration']) && layout['duration'] >= 1 && layout['duration'] <= 120 && validWidgets(layout['widgets'], 'design') && validSound(layout['sound']) && validSounds(layout['sounds']); }
/** Drafts in the editor's form: the previous editor's `sound` edits merged into `sounds` (unmarked drafts), `sounds` only. */
function withSoundLists(design: AlertDesign, oldEditor: boolean): AlertDesign {
  if (!oldEditor) return withDesignSoundLists(design);
  const merge = (layout: AlertLayout) => mergeOldEditorSounds(layout);
  const events = Object.fromEntries(Object.entries(design.events).map(([kind, layout]) => [kind, merge(layout)])) as Record<AlertEvent, AlertLayout>;
  const variants = design.variants && Object.fromEntries(Object.entries(design.variants).map(([kind, list]) => [kind, list?.map(v => ({ ...v, layout: merge(v.layout) }))]));
  return withDesignSoundLists({ ...design, events, ...(variants ? { variants } : {}) });
}
function validDesign(value: unknown): value is AlertDesign {
  if (!record(value) || typeof value['id'] !== 'string' || typeof value['name'] !== 'string'
    || !finite(value['width']) || !finite(value['height']) || !finite(value['revision'])) return false;
  const events = value['events'];
  if (value['variants'] !== undefined) {
    const variants = value['variants'];
    if (!record(variants) || Object.entries(variants).some(([kind, items]) => !VARIANT_ALERT_EVENTS.includes(kind as AlertEvent) || !Array.isArray(items) || items.length > (kind === 'bits' ? 50 : 10) || items.some(v => !record(v) || typeof v['id'] !== 'string' || typeof v['name'] !== 'string' || typeof v['enabled'] !== 'boolean' || !validLayout(v['layout'])
      // Bits looks belong to a shared Bits rule; older amount-based Bits looks are still accepted and dropped on restore.
      // Sub looks match a tier or gifted subs (`gift: true` without a tier), like the API's validator.
      || (kind === 'sub' ? !(['1000','2000','3000'].includes(v['tier'] as string) || v['gift'] === true && v['tier'] === undefined)
        : kind === 'bits' && typeof v['ruleId'] === 'string' ? false
        : !finite(v['min']) || v['min'] < 0 || (v['max'] !== undefined && (!finite(v['max']) || v['max'] < v['min'])))))) return false;
  }
  // Drafts from before an added event have no layout for it (it is filled with the default look on restore).
  return record(events) && ALERT_EVENTS.every(kind => events[kind] === undefined && isAddedAlertEvent(kind) || validLayout(events[kind]));
}
/** `language`: for Dima's default looks of alert events a draft predates. */
function parseDraft(serialized: string, channel: string, language: DefaultAlertLanguage): LocalOverlayDraft | null {
  try {
    const value: unknown = JSON.parse(serialized);
    if (!record(value) || value['schemaVersion'] !== 1 || value['channelID'] !== channel
      || !finite(value['updatedAt']) || !Number.isInteger(value['revision']) || Number(value['revision']) < 0
      || typeof value['sceneId'] !== 'string' || !ALERT_EVENTS.includes(value['designEvent'] as AlertEvent)
      || !(value['variantId'] === undefined || value['variantId'] === null || typeof value['variantId'] === 'string')
      || !(value['selectedId'] === null || typeof value['selectedId'] === 'string')) return null;
    const scenes = value['scenes'], designs = value['designs'];
    if (!Array.isArray(scenes) || !scenes.length || scenes.length > 1000
      || !scenes.every(s => record(s) && typeof s['id'] === 'string' && typeof s['name'] === 'string'
        && finite(s['width']) && finite(s['height']) && validWidgets(s['widgets'], 'scene')
        && Array.isArray(s['waitFor']) && s['waitFor'].every(kind => EVENT_KINDS.includes(kind)))
      || !Array.isArray(designs) || !designs.length || designs.length > 1000 || !designs.every(validDesign)
      || !(value['designDraft'] === null || validDesign(value['designDraft']))) return null;
    if (!scenes.some(s => s.id === value['sceneId']) || scenes.some(s => s.widgets.some((w: OverlayWidget) => w.kind === 'alert' && !designs.some(d => d.id === w.designId)))) return null;
    const draft = value as unknown as LocalOverlayDraft, writer = typeof draft.writer === 'number' ? draft.writer : 0, oldEditor = writer < 2;
    // An editor before watch streaks and mod anniversaries never chose them: its alert layers get them as on load.
    const restored = writer < 3 ? draft.scenes.map(scene => ({ ...scene, widgets: scene.widgets.map(withAddedAlertEvents) })) : draft.scenes;
    // Default looks carry the legacy `sound` mirror: drop it like the editor does (withDesignSoundLists), so the copy compares equal to the saved draft.
    const restore = (design: AlertDesign) => withDesignSoundLists(withDefaultLayouts(withSoundLists(design, oldEditor), language));
    return { ...draft, writer: STUDIO_WRITER, scenes: restored, designs: draft.designs.map(restore), designDraft: draft.designDraft && restore(draft.designDraft) };
  } catch { return null; }
}

/** Recovery copies belong to a channel and tab, and never contain account credentials or OBS URLs. */
@Injectable()
export class OverlayDraftStorage {
  private readonly document = inject(DOCUMENT);
  private tabId = '';
  /** The page language (LanguageService sets `<html lang>`), for default looks a recovered draft predates. */
  private get language(): DefaultAlertLanguage { return this.document.documentElement?.lang?.startsWith('es') ? 'es' : 'en'; }
  private previousTabId = '';
  private get storage(): Storage {
    const storage = this.document.defaultView?.localStorage;
    if (!storage) throw new Error('Local storage unavailable');
    return storage;
  }
  private key(channel: string): string {
    if (!this.tabId) {
      this.tabId = crypto.randomUUID();
      try {
        const session = this.document.defaultView?.sessionStorage;
        const previous = session?.getItem('domdimabot-overlay-tab');
        if (previous && /^[a-f0-9-]{36}$/.test(previous)) this.previousTabId = previous;
        // A duplicated tab inherits sessionStorage. Give every editor instance its own
        // writer ID, while retaining the previous ID solely to prefer its recovery copy.
        session?.setItem('domdimabot-overlay-tab', this.tabId);
      } catch { /* The in-memory tab identity still keeps other tabs' drafts separate. */ }
    }
    return `${PREFIX}${channel}:${this.tabId}`;
  }
  /**
   * The copy to offer: this tab's previous copy, else the newest. Copies `holdsNothingNew` accepts
   * (they match the draft saved to the account) are deleted instead.
   */
  find(channel: string, holdsNothingNew?: (draft: LocalOverlayDraft) => boolean): OverlayRecovery | null {
    const storage = this.storage, ownKey = this.key(channel);
    const preferredKey = `${PREFIX}${channel}:${this.previousTabId}`;
    let latest: OverlayRecovery | null = null, preferred: OverlayRecovery | null = null;
    const stale: [string, string][] = [];
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (!key?.startsWith(`${PREFIX}${channel}:`)) continue;
      const serialized = storage.getItem(key);
      const draft = serialized && parseDraft(serialized, channel, this.language);
      if (!draft || !serialized) continue;
      if (holdsNothingNew?.(draft)) { stale.push([key, serialized]); continue; }
      const recovery = { key, serialized, draft };
      if (key === ownKey || key === preferredKey) preferred = recovery;
      if (!latest || draft.updatedAt > latest.draft.updatedAt) latest = recovery;
    }
    // Another tab may have written new work under that key meanwhile.
    for (const [key, serialized] of stale) if (storage.getItem(key) === serialized) storage.removeItem(key);
    return preferred ?? latest;
  }
  write(channel: string, draft: LocalOverlayDraft): void { this.storage.setItem(this.key(channel), JSON.stringify(draft)); }
  clear(channel: string): void { this.storage.removeItem(this.key(channel)); }
  /** Deletes a copy the user has dealt with (restored, discarded or saved over). Other copies may hold other work. */
  discard(recovery: OverlayRecovery): void {
    // Another tab may have updated this copy since the recovery banner appeared.
    if (this.storage.getItem(recovery.key) === recovery.serialized) this.storage.removeItem(recovery.key);
  }
}
