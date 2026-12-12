import { describe, expect, it, vi } from 'vitest';
import type { OverlayWidget } from './overlay-model.generated';
import { followPointer, snapAxis, snapTargets } from './overlay-drag';

const layer = (id: string, x: number, y: number, extra: Partial<OverlayWidget> = {}) =>
  ({ id, kind: 'text', x, y, width: 100, height: 50, visible: true, locked: false, ...extra }) as OverlayWidget;

describe('drag snapping', () => {
  it('snaps a box edge or centre to the closest target within the threshold, from where the pointer put it', () => {
    expect(snapAxis(503, 100, [0, 960, 1920, 500], 8)).toEqual({ pos: 500, guide: 500 }); // start edge
    expect(snapAxis(906, 100, [0, 960, 1920], 8)).toEqual({ pos: 910, guide: 960 }); // centre
    expect(snapAxis(1815, 100, [0, 960, 1920], 8)).toEqual({ pos: 1820, guide: 1920 }); // end edge
    expect(snapAxis(700, 100, [0, 960, 1920], 8)).toEqual({ pos: 700, guide: null });
    expect(snapAxis(508, 100, [500], 8)).toEqual({ pos: 508, guide: null }); // exactly at the threshold: no snap
    // The first of equally close targets wins, as before.
    expect(snapAxis(505, 100, [500, 510], 8)).toEqual({ pos: 500, guide: 500 });
    expect(snapAxis(505, 100, [510, 500], 8)).toEqual({ pos: 510, guide: 510 });
    // An odd centre rounds like before.
    expect(snapAxis(10, 5, [12], 8)).toEqual({ pos: 10, guide: 12 });
  });

  it('keeps the targets while only the dragged layer moves, and rebuilds them when anything else changes', () => {
    const a = layer('a', 0, 0), b = layer('b', 300, 200), hidden = layer('h', 700, 700, { visible: false });
    const first = snapTargets(null, 'a', [a, b, hidden], 1920, 1080);
    expect(first.x).toEqual([0, 960, 1920, 300, 350, 400]);
    expect(first.y).toEqual([0, 540, 1080, 200, 225, 250]);
    // The dragged layer moved (a new object for it, the same objects for the others): same targets.
    expect(snapTargets(first, 'a', [{ ...a, x: 40 }, b, hidden], 1920, 1080)).toBe(first);
    expect(snapTargets(first, 'a', [{ ...a, x: 80 }, b, hidden], 1920, 1080)).toBe(first);
    // Another layer changed (undo, a remote edit…), the canvas was resized, or another layer is dragged: rebuilt.
    const moved = snapTargets(first, 'a', [a, { ...b, x: 500 }, hidden], 1920, 1080);
    expect(moved).not.toBe(first);
    expect(moved.x).toEqual([0, 960, 1920, 500, 550, 600]);
    expect(snapTargets(first, 'a', [a, b, { ...hidden, visible: true }], 1920, 1080).x).toContain(750);
    expect(snapTargets(first, 'a', [a, b, hidden], 1280, 720).x.slice(0, 3)).toEqual([0, 640, 1280]);
    expect(snapTargets(first, 'b', [a, b, hidden], 1920, 1080).x).toEqual([0, 960, 1920, 0, 50, 100]);
    expect(snapTargets(first, 'a', [a, b], 1920, 1080)).not.toBe(first);
  });

  it('follows only the pointer that started the drag, ends on release, cancel or blur, and unbinds every listener', () => {
    const target = new EventTarget(), add = vi.spyOn(target, 'addEventListener'), remove = vi.spyOn(target, 'removeEventListener');
    const pointer = (type: string, pointerId: number) => target.dispatchEvent(Object.assign(new Event(type), { pointerId }));
    const moves: number[] = [], end = vi.fn();
    const unbind = followPointer(target, 7, event => moves.push(event.pointerId), end);
    pointer('pointermove', 7); pointer('pointermove', 8); pointer('pointerup', 8); pointer('pointercancel', 8);
    expect(moves).toEqual([7]);
    expect(end).not.toHaveBeenCalled();
    pointer('pointerup', 7); pointer('pointercancel', 7); target.dispatchEvent(new Event('blur'));
    expect(end).toHaveBeenCalledTimes(3);
    unbind();
    expect(remove.mock.calls.map(call => [call[0], call[1]])).toEqual(add.mock.calls.map(call => [call[0], call[1]]));
    pointer('pointermove', 7); pointer('pointerup', 7); target.dispatchEvent(new Event('blur'));
    expect(moves).toEqual([7]);
    expect(end).toHaveBeenCalledTimes(3);
  });
});
