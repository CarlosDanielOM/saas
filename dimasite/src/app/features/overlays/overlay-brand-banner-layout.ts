/**
 * How the Studio keeps a DomDimaBot logo banner layer inside its rules while it is edited: aspect ratio fixed, never
 * below the overlay's minimum, whole on the canvas, always shown and always the top layer. The API enforces the same
 * on save (brandBanner and pinBrandBanner in dimabot/src/overlays/store.ts), except for the place on the canvas: a
 * banner that sticks out is saved as sent and simply earns no discount.
 */
import { BRAND_BANNER_DEFAULT, BRAND_BANNER_KIND, brandBannerDesign, brandBannerMinWidth, brandBannerSpec, fitBrandBanner, type BrandBannerSpec } from './overlay-widget-contract.generated';
import type { OverlayWidget } from './overlay-model.generated';

export interface BannerCanvas { width: number; height: number }
const clamp = (value: number, max: number) => Math.max(0, Math.min(Math.round(value), max));

export const isBrandBanner = (widget: { kind: string } | null | undefined): boolean => widget?.kind === BRAND_BANNER_KIND;
export const bannerSpec = (widget: object): BrandBannerSpec => brandBannerSpec(brandBannerDesign(widget) ?? BRAND_BANNER_DEFAULT)!;
/** The narrowest and widest a design can be on this canvas. A canvas too short for the minimum keeps the minimum. */
export function bannerWidths(spec: BrandBannerSpec, canvas: BannerCanvas): { min: number; max: number } {
  const min = brandBannerMinWidth(spec, canvas.width);
  return { min, max: Math.max(min, Math.min(canvas.width, Math.floor(canvas.height * spec.width / spec.height))) };
}
/**
 * The banner layer after `changes`: only place, width, design and lock can change. The box moves back inside when it
 * would stick out; with `anchored` (dragging the corner) the top-left corner stays and the width stops at the edge.
 */
export function placeBrandBanner(widget: OverlayWidget, changes: Partial<OverlayWidget>, canvas: BannerCanvas, anchored = false): OverlayWidget {
  const next = { ...widget, ...changes }, spec = bannerSpec(next), room = bannerWidths(spec, canvas);
  const edge = anchored ? Math.min(canvas.width - widget.x, Math.floor((canvas.height - widget.y) * spec.width / spec.height)) : room.max;
  const size = fitBrandBanner(spec, Math.min(next.width, room.max, edge), canvas.width);
  return { id: widget.id, kind: widget.kind, configVersion: 1, config: { design: spec.id },
    x: clamp(next.x, canvas.width - size.width), y: clamp(next.y, canvas.height - size.height), ...size, visible: true, locked: next.locked };
}
/** The width a corner drag of (dx, dy) canvas pixels asks for: the pointer projected on the banner's diagonal. */
export function dragBannerWidth(box: { width: number; height: number }, dx: number, dy: number): number {
  return box.width * (1 + (dx * box.width + dy * box.height) / (box.width ** 2 + box.height ** 2));
}
/** The same list with the banner last (the top layer); the list itself when it already is. */
export function pinBrandBanner(widgets: OverlayWidget[]): OverlayWidget[] {
  const at = widgets.findIndex(isBrandBanner);
  return at < 0 || at === widgets.length - 1 ? widgets : [...widgets.filter((_, index) => index !== at), widgets[at]];
}
/** The banner on the Studio canvas: what the streamer chose there (`moving`, `paused`), else still with reduced motion. */
export function bannerPreviewMoves(choice: string | undefined): boolean {
  return choice ? choice === 'moving' : !matchMedia('(prefers-reduced-motion: reduce)').matches;
}
