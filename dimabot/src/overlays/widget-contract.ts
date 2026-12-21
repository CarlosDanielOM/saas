/** Portable Overlay Studio module contract. Keep this file free of server/framework imports. */
import { ALERT_EVENTS } from './model.js';
export type WidgetPlacement = 'scene' | 'design';
/** `code` widgets run their own code (custom widgets); the widget engine feeds them. */
export type WidgetDelivery = 'static' | 'state' | 'event' | 'code';
export interface WidgetConfigField {
  readonly values?: readonly unknown[];
  readonly type?: 'string' | 'number' | 'boolean' | 'object';
  readonly maxLength?: number;
  /** For `object` fields: JSON size limit. Module code validates the contents. */
  readonly maxBytes?: number;
  readonly min?: number;
  readonly max?: number;
}
export interface WidgetDefinition {
  kind: string;
  configVersion: number;
  placements: readonly WidgetPlacement[];
  delivery: WidgetDelivery;
  defaultSize: { readonly width: number; readonly height: number };
  defaults: Readonly<Record<string, unknown>>;
  /** Module-owned fields, also accepted in their legacy flattened representation. */
  configFields?: Readonly<Record<string, WidgetConfigField>>;
  /** Omit a supported placement from its creation palette (saved widgets remain valid). */
  palette?: Partial<Record<WidgetPlacement, boolean>>;
  state?: { readonly source: string; readonly stateKey: string };
}
/**
 * DomDimaBot logo banners (art: marketing/widgets/logo-banners) for the `brand-banner` scene layer, which earns the 10%
 * AI credit discount while it is live in OBS (dimabot/LOGO_BANNER_DISCOUNT.md, owner decisions 2026-12-21).
 * `width`×`height` is the design stage; `minW1080` the smallest width on a 1920-wide canvas (the wordmark letters at
 * least 22 px tall on 1080p). build.mjs there checks its banners against this table.
 */
export const BRAND_BANNERS = [
  { id: '01', name: 'Neon Sign', width: 720, height: 200, minW1080: 405 },
  { id: '02', name: 'Holo Foil Card', width: 520, height: 210, minW1080: 460 },
  { id: '03', name: 'Signal Pill', width: 440, height: 120, minW1080: 375 },
  { id: '04', name: 'Lower Third Ticker', width: 960, height: 120, minW1080: 740 },
  { id: '05', name: 'Arcade CRT', width: 640, height: 220, minW1080: 410 },
  { id: '06', name: 'Orbit Sticker', width: 320, height: 320, minW1080: 280 },
  { id: '08', name: 'Mascot on Duty', width: 400, height: 320, minW1080: 320 },
  { id: '10', name: 'Circuit Flow', width: 720, height: 220, minW1080: 405 }
] as const;
export type BrandBannerSpec = typeof BRAND_BANNERS[number];
export type BrandBannerDesign = BrandBannerSpec['id'];
export const BRAND_BANNER_DESIGNS: readonly BrandBannerDesign[] = BRAND_BANNERS.map(banner => banner.id);
export const BRAND_BANNER_DEFAULT: BrandBannerDesign = '01';
export const BRAND_BANNER_KIND = 'brand-banner';
/** Overlays smaller than this never earn the discount: a tiny canvas in a tiny OBS source would pass every relative check. */
export const BRAND_BANNER_MIN_SCENE = { width: 1280, height: 720 } as const;
export const brandBannerSpec = (design: unknown): BrandBannerSpec | undefined => BRAND_BANNERS.find(banner => banner.id === design);
/** The smallest banner width on a canvas this wide: the 1080p minimum scaled with the width, rounded up. */
export const brandBannerMinWidth = (spec: BrandBannerSpec, sceneWidth: number): number => Math.ceil(sceneWidth * spec.minW1080 / 1920);
/** The banner's height for a width: its design aspect ratio, rounded to whole pixels. */
export const brandBannerHeight = (spec: BrandBannerSpec, width: number): number => Math.round(width * spec.height / spec.width);
/** A banner layer's design: `config.design` wins over a flattened field; anything else is undefined. */
export function brandBannerDesign(widget: object): BrandBannerDesign | undefined {
  const raw = widget as { config?: unknown; design?: unknown }, config = raw.config && typeof raw.config === 'object' ? raw.config as Record<string, unknown> : undefined;
  const value = config && Object.hasOwn(config, 'design') ? config['design'] : raw.design;
  return brandBannerSpec(value)?.id;
}
/** A banner box on a canvas `sceneWidth` wide: the width moved up to the minimum (never down), the height from the aspect ratio. */
export function fitBrandBanner(spec: BrandBannerSpec, width: number, sceneWidth: number): { width: number; height: number } {
  const fitted = Math.max(Math.round(width), brandBannerMinWidth(spec, sceneWidth));
  return { width: fitted, height: brandBannerHeight(spec, fitted) };
}
/** The published overlay rules the API checks before it looks at any OBS page (live/brand_banner.live.ts), in that order. */
export type BrandBannerSceneIssue = 'no-banner' | 'several-banners' | 'scene-too-small' | 'not-top' | 'hidden' | 'too-small' | 'aspect' | 'off-canvas';
interface BannerBox { kind: string; id: string; x: number; y: number; width: number; height: number; visible: boolean; config?: Record<string, unknown> }
/** The first rule a scene breaks for the discount, or null with its banner. Pure: shared by the API and the Studio. */
export function brandBannerSceneCheck(scene: { width: number; height: number; widgets: readonly BannerBox[] }): { issue: BrandBannerSceneIssue; banner?: BannerBox } | { issue: null; banner: BannerBox; spec: BrandBannerSpec } {
  const banners = scene.widgets.filter(w => w.kind === BRAND_BANNER_KIND);
  if (!banners.length) return { issue: 'no-banner' };
  if (banners.length > 1) return { issue: 'several-banners' };
  const banner = banners[0], spec = brandBannerSpec(brandBannerDesign(banner));
  if (scene.width < BRAND_BANNER_MIN_SCENE.width || scene.height < BRAND_BANNER_MIN_SCENE.height) return { issue: 'scene-too-small', banner };
  if (scene.widgets[scene.widgets.length - 1] !== banner) return { issue: 'not-top', banner };
  if (banner.visible !== true) return { issue: 'hidden', banner };
  if (!spec || banner.width < brandBannerMinWidth(spec, scene.width)) return { issue: 'too-small', banner };
  if (Math.abs(banner.height - banner.width * spec.height / spec.width) > 1) return { issue: 'aspect', banner };
  if (banner.x < 0 || banner.y < 0 || banner.x + banner.width > scene.width || banner.y + banner.height > scene.height) return { issue: 'off-canvas', banner };
  return { issue: null, banner, spec };
}
export const WIDGET_DEFINITIONS = [
  { kind: 'poll', configVersion: 1, placements: ['scene'], delivery: 'state', defaultSize: { width: 560, height: 360 }, defaults: { interactionDesign: 'card' }, configFields: { interactionDesign: { values: ['card', 'compact'] } }, state: { source: 'twitch-interactions', stateKey: 'poll' } },
  { kind: 'prediction', configVersion: 1, placements: ['scene'], delivery: 'state', defaultSize: { width: 560, height: 460 }, defaults: { interactionDesign: 'card' }, configFields: { interactionDesign: { values: ['card', 'compact'] } }, state: { source: 'twitch-interactions', stateKey: 'prediction' } },
  { kind: 'tts', configVersion: 1, placements: ['scene'], delivery: 'event', defaultSize: { width: 580, height: 160 }, defaults: {} },
  { kind: 'trigger', configVersion: 1, placements: ['scene'], delivery: 'event', defaultSize: { width: 300, height: 180 }, defaults: {} },
  { kind: 'clip', configVersion: 1, placements: ['scene'], delivery: 'event', defaultSize: { width: 300, height: 180 }, defaults: {} },
  { kind: 'alert', configVersion: 1, placements: ['scene'], delivery: 'event', defaultSize: { width: 640, height: 192 }, defaults: { events: [...ALERT_EVENTS] } },
  { kind: 'text', configVersion: 1, placements: ['scene', 'design'], palette: { scene: false }, delivery: 'static', defaultSize: { width: 400, height: 80 }, defaults: { text: '$(user)' } },
  { kind: 'image', configVersion: 1, placements: ['scene', 'design'], delivery: 'static', defaultSize: { width: 300, height: 180 }, defaults: {} },
  { kind: 'video', configVersion: 1, placements: ['scene', 'design'], delivery: 'static', defaultSize: { width: 300, height: 180 }, defaults: {} },
  { kind: 'animation', configVersion: 1, placements: ['design'], delivery: 'static', defaultSize: { width: 300, height: 180 }, defaults: {} },
  { kind: 'shape', configVersion: 1, placements: ['scene', 'design'], delivery: 'static', defaultSize: { width: 300, height: 180 }, defaults: {} },
  // Created from an imported widget (Studio's custom widget list), not from the generic palette.
  { kind: 'custom', configVersion: 1, placements: ['scene'], palette: { scene: false }, delivery: 'code', defaultSize: { width: 480, height: 640 }, defaults: {}, configFields: { widgetId: { type: 'string', maxLength: 24 }, values: { type: 'object', maxBytes: 64000 }, revision: { type: 'number', min: 1, max: 1000000000 }, goalSource: { values: ['dima', 'twitch'] } } },
  // The DomDimaBot logo banner (BRAND_BANNERS): move and enlarge only, always the top layer, one per overlay (store.ts).
  // Its size comes from the design (fitBrandBanner) when it is created and whenever the design or the canvas changes.
  { kind: 'brand-banner', configVersion: 1, placements: ['scene'], delivery: 'static', defaultSize: { width: 405, height: 113 }, defaults: { config: { design: '01' } }, configFields: { design: { values: BRAND_BANNER_DESIGNS } } }
] as const satisfies readonly WidgetDefinition[];
export type WidgetKind = typeof WIDGET_DEFINITIONS[number]['kind'];
const definitions = new Map<unknown, WidgetDefinition & { kind: WidgetKind }>(WIDGET_DEFINITIONS.map(def => [def.kind, def]));
const moduleFields = [...new Set(WIDGET_DEFINITIONS.flatMap((def: WidgetDefinition) => Object.keys(def.configFields ?? {})))];
const utf8 = new TextEncoder();
let byteBuffer = new Uint8Array(0);
export function getWidgetDefinition(kind: unknown): WidgetDefinition & { kind: WidgetKind } | undefined {
  return definitions.get(kind);
}
/** Placement support is independent of palette visibility. */
export function widgetKinds(placement: WidgetPlacement): WidgetKind[] {
  return WIDGET_DEFINITIONS.filter(definition => (definition.placements as readonly WidgetPlacement[]).includes(placement)).map(definition => definition.kind);
}
export interface ParsedWidgetModuleConfig { configVersion?: number; config?: Record<string, unknown>; legacy: Record<string, unknown> }
function validModuleValue(field: WidgetConfigField | undefined, value: unknown): boolean {
  if (!field) return false;
  if (field.values) return field.values.includes(value);
  if (field.type === 'string') return typeof value === 'string' && value.length > 0 && value.length <= (field.maxLength ?? 2000);
  if (field.type === 'number') return typeof value === 'number' && Number.isFinite(value) && value >= (field.min ?? -Number.MAX_VALUE) && value <= (field.max ?? Number.MAX_VALUE);
  if (field.type === 'object') {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
    try {
      const json = JSON.stringify(value), limit = field.maxBytes ?? 2000;
      // UTF-8 needs one to three bytes per UTF-16 code unit. Only measure ambiguous sizes.
      if (json.length * 3 <= limit) return true;
      if (json.length > limit) return false;
      // The buffer is bounded by the schema, never by the size of the input.
      if (byteBuffer.length !== limit) byteBuffer = new Uint8Array(limit);
      return utf8.encodeInto(json, byteBuffer).read === json.length;
    } catch { return false; }
  }
  return field.type === 'boolean' && typeof value === 'boolean';
}
// Parsing copies accepted values. Render and state checks use the same rules without copying them.
function checkConfig(raw: Record<string, unknown>, placement: WidgetPlacement, output?: ParsedWidgetModuleConfig): boolean {
  const definition = getWidgetDefinition(raw['kind']);
  if (!definition || !definition.placements.includes(placement)) return false;
  const version = raw['configVersion'];
  if ((version === undefined ? 1 : version) !== definition.configVersion) return false;
  if (output && version !== undefined) output.configVersion = definition.configVersion;
  const fields = definition.configFields;
  for (const key of moduleFields) {
    const value = raw[key];
    if (value === undefined) continue;
    if (!validModuleValue(fields?.[key], value)) return false;
    if (output) output.legacy[key] = structuredClone(value);
  }
  const config = raw['config'];
  if (config === undefined) return true;
  if (!config || typeof config !== 'object' || Array.isArray(config)) return false;
  if (output) output.config = {};
  for (const key in config) {
    if (!Object.hasOwn(config, key)) continue;
    const value = (config as Record<string, unknown>)[key];
    if (!fields || !Object.hasOwn(fields, key) || !validModuleValue(fields[key], value)) return false;
    if (output?.config) output.config[key] = structuredClone(value);
  }
  return true;
}
export function parseWidgetModuleConfig(raw: Record<string, unknown>, placement: WidgetPlacement): ParsedWidgetModuleConfig | undefined {
  const result: ParsedWidgetModuleConfig = { legacy: {} };
  return checkConfig(raw, placement, result) ? result : undefined;
}
export function validWidgetModuleConfig(raw: Record<string, unknown>, placement: WidgetPlacement): boolean {
  return checkConfig(raw, placement);
}
/** A missing key means unavailable/unrequested; a null state explicitly clears that module. */
export interface WidgetStateEntry { revision: number; state: unknown }
export type WidgetStates = Record<string, WidgetStateEntry>;
export interface WidgetStateSnapshot { widgetStates: WidgetStates; serverTime: number; failedSources?: string[] }
