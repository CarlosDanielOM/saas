import { BRAND_BANNER_KIND } from './overlay-widget-contract.generated';
import { sceneScale } from './overlay-playback';
import type { Snapshot } from './overlay-api.service';

/** Styles that hide the banner frame or an ancestor (`transform`: anything but the canvas at its own scale). */
export type BannerHiding = 'display' | 'visibility' | 'opacity' | 'filter' | 'mask' | 'clip-path' | 'blend' | 'transform';
/**
 * What an OBS page (protocol 3) tells the API about its logo banner, with each `overlay-health` report. The API decides
 * (dimabot/src/overlays/live/brand_banner.live.ts, parseBannerState): this only measures. Nothing here looks inside the
 * banner frame, uses elementFromPoint (the renderer has no pointer events) or waits on OBS.
 */
export interface BannerState {
  layerId: string | null; obs: boolean; active: boolean | null; shown: boolean | null; visible: boolean;
  viewport: { width: number; height: number };
  box: { x: number; y: number; width: number; height: number } | null;
  loaded: boolean; hiddenBy: BannerHiding | null;
}
const round = (value: number) => Math.round(value * 100) / 100;
/** `matrix(a, b, c, d, e, f)` equals a plain scale `s` (the renderer's `transform: scale(s)`). */
export function isScale(transform: string, scale: number): boolean {
  const match = /^matrix\(([^)]+)\)$/.exec(transform.trim());
  if (!match) return false;
  const [a, b, c, d, e, f] = match[1].split(',').map(Number);
  return [a - scale, b, c, d - scale, e, f].every(value => Number.isFinite(value) && Math.abs(value) < 1e-3);
}
const set = (value: string | undefined): boolean => !!value && value !== 'none';
/** The first style on the frame or an ancestor that hides or distorts the banner, or null. */
export function bannerHiding(frame: Element, scale: number): BannerHiding | null {
  const rect = frame.getBoundingClientRect(); let page = false;
  for (let element: Element | null = frame; element; element = element.parentElement) {
    const style = getComputedStyle(element);
    if (style.display === 'none') return 'display';
    if (style.visibility !== 'visible' || style.contentVisibility === 'hidden') return 'visibility';
    if (style.opacity !== '' && Number(style.opacity) < 1) return 'opacity';
    if (set(style.filter) || set(style.backdropFilter)) return 'filter';
    if (set(style.maskImage) || set((style as CSSStyleDeclaration & { webkitMaskImage?: string }).webkitMaskImage)) return 'mask';
    if (set(style.clipPath) || (style.clip && style.clip !== 'auto')) return 'clip-path';
    // Cut off by a smaller box around it (1 px of rounding). Outside the overlay page's own elements nothing clips it.
    if (element !== frame && !page) {
      const box = element.getBoundingClientRect();
      if (style.overflowX !== 'visible' && (rect.left < box.left - 1 || rect.right > box.right + 1) || style.overflowY !== 'visible' && (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)) return 'clip-path';
    }
    page ||= element.localName === 'app-overlay-runtime';
    if (set(style.mixBlendMode) && style.mixBlendMode !== 'normal') return 'blend';
    // The renderer's canvas is the one element that scales (to the OBS source size); nothing else may transform.
    const canvas = element.classList.contains('canvas') && element.parentElement?.localName === 'app-overlay-scene-renderer';
    if (canvas ? !isScale(style.transform, scale) : set(style.transform)) return 'transform';
  }
  return null;
}
/** The page's report for the published overlay `scene` drawn under `root`. */
export function bannerState(root: HTMLElement, scene: Snapshot | null, viewport: { width: number; height: number }, obs: { active: boolean | null; shown: boolean | null }): BannerState {
  const view = root.ownerDocument.defaultView;
  const layer = scene?.widgets.find(widget => widget.kind === BRAND_BANNER_KIND);
  const placement = layer && [...root.querySelectorAll<HTMLElement>(`.placement[data-kind="${BRAND_BANNER_KIND}"]`)].find(element => element.dataset['widgetId'] === layer.id);
  const frame = placement?.querySelector('iframe') ?? null;
  const rect = frame?.getBoundingClientRect();
  return {
    layerId: layer?.id ?? null,
    obs: !!view && typeof (view as Window & { obsstudio?: unknown }).obsstudio === 'object' && (view as Window & { obsstudio?: unknown }).obsstudio !== null,
    active: obs.active, shown: obs.shown, visible: root.ownerDocument.visibilityState === 'visible',
    viewport: { width: view?.innerWidth ?? viewport.width, height: view?.innerHeight ?? viewport.height },
    box: rect ? { x: round(rect.x), y: round(rect.y), width: round(rect.width), height: round(rect.height) } : null,
    loaded: frame?.dataset['loaded'] === 'true',
    hiddenBy: frame && scene ? bannerHiding(frame, sceneScale(scene, viewport)) : null
  };
}
