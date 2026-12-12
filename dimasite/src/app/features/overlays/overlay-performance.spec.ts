import { describe, expect, it, vi } from 'vitest';
import { sameJson } from './overlay-same-json';
import { OverlayHistory, type OverlayEditSnapshot } from './overlay-history';
import { releaseImage } from '../../shared/directives/release-image.directive';
import type { OverlayWidget } from './overlay-model.generated';

describe('sameJson', () => {
  it('matches JSON equality whatever the key order, and ignores undefined keys', () => {
    expect(sameJson({ a: 1, b: [1, { c: 'x' }] }, { b: [1, { c: 'x' }], a: 1 })).toBe(true);
    expect(sameJson({ x: Math.round(-0.4) }, { x: 0 })).toBe(true);
    expect(sameJson({ a: 1, b: undefined }, { a: 1 })).toBe(true);
    expect(sameJson({ a: 1 }, { a: 1, b: undefined })).toBe(true);
    expect(sameJson({ a: undefined }, { b: undefined })).toBe(true);
  });
  it('tells real differences apart', () => {
    expect(sameJson({ a: 1 }, { a: 2 })).toBe(false);
    expect(sameJson({ a: 1 }, { a: 1, b: null })).toBe(false);
    expect(sameJson([1, 2], [2, 1])).toBe(false);
    expect(sameJson([1], { 0: 1 })).toBe(false);
    expect(sameJson({ a: [] }, { a: {} })).toBe(false);
    expect(sameJson({ a: 1 }, null)).toBe(false);
    expect(sameJson(undefined, {})).toBe(false);
    expect(sameJson('1', 1)).toBe(false);
  });
  it('does not walk branches the two values share', () => {
    const shared = { widgets: [{ id: 'a' }] };
    const spy = vi.spyOn(Object, 'keys');
    const same = sameJson({ x: 1, scene: shared }, { x: 1, scene: shared }), calls = spy.mock.calls.length;
    spy.mockRestore();
    expect(same).toBe(true);
    expect(calls).toBe(2); // the two outer objects only
  });
});

describe('edit history', () => {
  const widget = (x: number) => ({ id: 'a', kind: 'text', x, y: 0, width: 10, height: 10, visible: true, locked: false }) as OverlayWidget;
  const snap = (x: number): OverlayEditSnapshot => ({
    document: { scenes: [{ id: 's', name: 'Main', width: 1920, height: 1080, waitFor: [], widgets: [widget(x)] }], designs: [], designDraft: null },
    sceneId: 's', designEvent: 'follow', variantId: null, selectedId: 'a'
  });
  it('records a drag as one step and serializes only its start', () => {
    const history = new OverlayHistory(), group = {}, stringify = vi.spyOn(JSON, 'stringify');
    const recorded = Array.from({ length: 15 }, (_, x) => history.record(snap(x), snap(x + 1), group)), calls = stringify.mock.calls.length;
    stringify.mockRestore();
    expect(recorded.every(Boolean)).toBe(true);
    expect(calls).toBe(1);
    expect(history.undoCount()).toBe(1);
    expect(history.undo(snap(15))?.document.scenes[0].widgets[0].x).toBe(0);
  });
  it('keeps Redo when an edit changed nothing (key order or undefined keys included)', () => {
    const history = new OverlayHistory();
    history.record(snap(0), snap(1));
    history.undo(snap(1));
    expect(history.redoCount()).toBe(1);
    const same = snap(0), reordered = snap(0);
    reordered.document.scenes[0] = { widgets: same.document.scenes[0].widgets, waitFor: [], height: 1080, width: 1920, name: 'Main', id: 's' };
    (reordered.document.scenes[0] as { extra?: string }).extra = undefined;
    expect(history.record(same, reordered)).toBe(false);
    expect(history.redoCount()).toBe(1);
  });
});

describe('releaseImage', () => {
  const image = (isConnected: boolean) => {
    const calls: string[] = [];
    const adoptNode = vi.fn(() => { calls.push('adopt'); });
    const img = {
      isConnected,
      ownerDocument: { implementation: { createHTMLDocument: () => ({ adoptNode }) } },
      removeAttribute: (name: string) => { calls.push('remove ' + name); }
    } as unknown as HTMLImageElement;
    return { img, calls, adoptNode };
  };
  it('moves a removed picture out of the page document before clearing its source', () => {
    const { img, calls, adoptNode } = image(false);
    releaseImage(img);
    expect(adoptNode).toHaveBeenCalledWith(img);
    expect(calls).toEqual(['adopt', 'remove srcset', 'remove src']);
  });
  it('leaves a picture that is still on the page alone', () => {
    const { img, calls } = image(true);
    releaseImage(img);
    expect(calls).toEqual([]);
  });
});
