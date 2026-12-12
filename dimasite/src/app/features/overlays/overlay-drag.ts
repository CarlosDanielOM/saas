import type { OverlayWidget } from './overlay-model.generated';

/** Edges and centres one drag can snap to, in canvas pixels: the canvas and every other visible layer. */
export interface SnapTargets {
  readonly id: string; readonly width: number; readonly height: number;
  /** The layers the targets were read from (only the dragged one may change while they stay valid). */
  readonly widgets: readonly OverlayWidget[];
  readonly x: readonly number[]; readonly y: readonly number[];
}

/**
 * The targets for dragging layer `id`. `previous` is reused while the canvas size and every other layer are the same
 * objects (edits replace a changed layer, so the dragged layer's own moves keep it), and rebuilt when anything else
 * changed, so a drag never snaps to where a layer used to be.
 */
export function snapTargets(previous: SnapTargets | null, id: string, widgets: readonly OverlayWidget[], width: number, height: number): SnapTargets {
  if (previous && previous.id === id && previous.width === width && previous.height === height && sameOthers(previous.widgets, widgets, id)) return previous;
  const x = [0, width / 2, width], y = [0, height / 2, height];
  for (const widget of widgets) {
    if (widget.id === id || !widget.visible) continue;
    x.push(widget.x, widget.x + widget.width / 2, widget.x + widget.width);
    y.push(widget.y, widget.y + widget.height / 2, widget.y + widget.height);
  }
  return { id, width, height, widgets, x, y };
}
function sameOthers(previous: readonly OverlayWidget[], widgets: readonly OverlayWidget[], id: string): boolean {
  if (previous === widgets) return true;
  if (previous.length !== widgets.length) return false;
  for (let i = 0; i < widgets.length; i++) if (previous[i] !== widgets[i] && (previous[i].id !== id || widgets[i].id !== id)) return false;
  return true;
}

// A guide can meet the start, centre or end of the moving box. Sort these possible box positions once
// for a large drag, preserving the original guide order for equal distances.
interface SnapPoint { pos: number; guide: number; order: number }
const axes = new WeakMap<readonly number[], { size: number; points: SnapPoint[] }>();
function sortedPositions(targets: readonly number[], size: number): SnapPoint[] {
  const cached = axes.get(targets);
  if (cached?.size === size) return cached.points;
  const points: SnapPoint[] = [];
  for (const guide of targets) {
    for (const offset of [0, size / 2, size]) points.push({ pos: guide - offset, guide, order: points.length });
  }
  points.sort((a, b) => a.pos - b.pos);
  axes.set(targets, { size, points });
  return points;
}

export function snapAxis(pos: number, size: number, targets: readonly number[], threshold: number): { pos: number; guide: number | null } {
  const points = sortedPositions(targets, size);
  // Find the first candidate in reach. Equal distances favour the earlier guide, then the earlier edge.
  let lo = 0, hi = points.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (points[mid].pos < pos - threshold) lo = mid + 1;
    else hi = mid;
  }
  let best: SnapPoint | undefined, distance = threshold;
  for (let i = lo; i < points.length; i++) {
    const point = points[i], delta = point.pos - pos;
    if (delta > distance) break;
    const d = Math.abs(delta);
    if (d < distance || (d === distance && best && point.order < best.order)) { best = point; distance = d; }
  }
  return best ? { pos: Math.round(best.pos), guide: best.guide } : { pos, guide: null };
}

/**
 * Follows one pointer on `target` (the window) for a drag: `move` gets that pointer's moves, `end` runs when it is
 * released or cancelled, or the window loses focus. Other pointers are ignored. Returns what removes every listener.
 */
export function followPointer(target: EventTarget, pointerId: number, move: (event: PointerEvent) => void, end: () => void): () => void {
  const onMove = (event: Event) => { if ((event as PointerEvent).pointerId === pointerId) move(event as PointerEvent); };
  const onEnd = (event: Event) => { if ((event as PointerEvent).pointerId === pointerId) end(); };
  target.addEventListener('pointermove', onMove); target.addEventListener('pointerup', onEnd);
  target.addEventListener('pointercancel', onEnd); target.addEventListener('blur', end);
  return () => {
    target.removeEventListener('pointermove', onMove); target.removeEventListener('pointerup', onEnd);
    target.removeEventListener('pointercancel', onEnd); target.removeEventListener('blur', end);
  };
}
