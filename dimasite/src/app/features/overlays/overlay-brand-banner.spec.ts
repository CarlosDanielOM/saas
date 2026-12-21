import { afterEach, describe, expect, it } from 'vitest';
import type { Snapshot } from './overlay-api.service';
import { bannerWidths, bannerSpec, dragBannerWidth, isBrandBanner, pinBrandBanner, placeBrandBanner } from './overlay-brand-banner-layout';
import { bannerHiding, bannerState, isScale } from './overlay-brand-banner-report';
import type { OverlayWidget } from './overlay-model.generated';
import { BRAND_BANNERS, brandBannerSceneCheck } from './overlay-widget-contract.generated';
import { createWidget } from './overlay-widget-registry';
import { BANNER_PAGES } from './brand-banner-art.generated';

const HD = { width: 1920, height: 1080 };
const add = (canvas = HD, position?: { x: number; y: number }) => createWidget('brand-banner', { id: 'banner', placement: 'scene', canvas, position })!;
const text = (id: string) => ({ id, kind: 'text', x: 0, y: 0, width: 100, height: 50, visible: true, locked: false }) as OverlayWidget;
const box = (w: OverlayWidget) => [w.x, w.y, w.width, w.height];
const passes = (w: OverlayWidget, canvas = HD) => brandBannerSceneCheck({ ...canvas, widgets: [text('a'), w] }).issue;

describe('logo banner layer in the Studio', () => {
  it('starts at the smallest size in the top right corner, or where it was dropped, always inside', () => {
    expect(box(add())).toEqual([1475, 40, 405, 113]);
    expect(add()).toMatchObject({ kind: 'brand-banner', configVersion: 1, config: { design: '01' }, visible: true, locked: false });
    expect(box(add(HD, { x: 1900, y: 1070 }))).toEqual([1515, 967, 405, 113]);
    expect(box(add({ width: 3840, height: 2160 }))).toEqual([2950, 80, 810, 225]);
    expect(createWidget('brand-banner', { id: 'x', placement: 'design' })).toBeNull();
    for (const canvas of [HD, { width: 1280, height: 720 }, { width: 2560, height: 1440 }, { width: 1080, height: 1920 }]) expect(passes(add(canvas), canvas)).toBe(canvas.width < 1280 ? 'scene-too-small' : null);
  });
  it('moves, grows and changes design only within the rules', () => {
    const start = add();
    expect(box(placeBrandBanner(start, { x: -50, y: 2000 }, HD))).toEqual([0, 967, 405, 113]);
    expect(box(placeBrandBanner(start, { width: 10 }, HD))).toEqual(box(start));
    expect(box(placeBrandBanner(start, { width: 810 }, HD))).toEqual([1110, 40, 810, 225]); // moves in from the edge
    expect(box(placeBrandBanner(start, { width: 810 }, HD, true))).toEqual([1475, 40, 445, 124]); // the corner stops at the edge
    expect(box(placeBrandBanner(start, { width: 99999 }, HD))).toEqual([0, 40, 1920, 533]);
    expect(placeBrandBanner(start, { visible: false, name: 'x', opacity: .1, color: '#000000', locked: true } as Partial<OverlayWidget>, HD)).toEqual({ ...start, locked: true });
    // Every design, from any size, lands on a box the API accepts.
    for (const spec of BRAND_BANNERS) for (const width of [5, 405, 1000, 5000]) {
      const next = placeBrandBanner({ ...start, width }, { config: { design: spec.id } }, HD);
      expect(next.config).toEqual({ design: spec.id }); expect(passes(next)).toBeNull();
    }
    const round = placeBrandBanner(start, { config: { design: '06' } }, HD);
    expect(bannerWidths(bannerSpec(round), HD)).toEqual({ min: 280, max: 1080 });
  });
  it('drags its corner along the diagonal, so a sideways or downward pull both grow it', () => {
    const start = { width: 400, height: 100 };
    expect(dragBannerWidth(start, 0, 0)).toBe(400);
    expect(dragBannerWidth(start, 40, 10)).toBeCloseTo(440);
    expect(dragBannerWidth(start, 40, 0)).toBeGreaterThan(400); expect(dragBannerWidth(start, 0, 40)).toBeGreaterThan(400);
    expect(dragBannerWidth(start, -40, -10)).toBeCloseTo(360);
  });
  it('stays the top layer', () => {
    const a = text('a'), b = text('b'), banner = add(), list = [a, banner];
    expect(pinBrandBanner(list)).toBe(list);
    expect(pinBrandBanner([banner, a, b]).map(w => w.id)).toEqual(['a', 'b', 'banner']);
    const none = [a, b]; expect(pinBrandBanner(none)).toBe(none);
    expect([isBrandBanner(banner), isBrandBanner(a), isBrandBanner(null)]).toEqual([true, false, false]);
  });
  it('has a page for every design, without timers or frame loops', () => {
    expect(Object.keys(BANNER_PAGES).sort()).toEqual(BRAND_BANNERS.map(b => b.id));
    for (const page of Object.values(BANNER_PAGES)) expect(page.join('')).not.toMatch(/requestAnimationFrame|setInterval|setTimeout/);
  });
});

describe('logo banner report of an OBS page', () => {
  afterEach(() => { document.body.replaceChildren(); document.body.removeAttribute('style'); delete (window as { obsstudio?: unknown }).obsstudio; });
  const viewport = { width: innerWidth, height: innerHeight };
  const scene = { ...HD, widgets: [text('a'), add()], designs: [], waitFor: [] } as unknown as Snapshot;
  const scale = Math.min(viewport.width / HD.width, viewport.height / HD.height);
  function draw(): { root: HTMLElement; canvas: HTMLElement; frame: HTMLIFrameElement } {
    const root = document.createElement('app-overlay-runtime'), renderer = document.createElement('app-overlay-scene-renderer'), canvas = document.createElement('div');
    canvas.className = 'canvas'; canvas.style.transform = `matrix(${scale}, 0, 0, ${scale}, 0, 0)`;
    const placement = document.createElement('div'); placement.className = 'placement brand'; placement.dataset['widgetId'] = 'banner'; placement.dataset['kind'] = 'brand-banner';
    const frame = document.createElement('iframe'); frame.dataset['loaded'] = 'true';
    placement.append(frame); canvas.append(placement); renderer.append(canvas); root.append(renderer); document.body.append(root);
    return { root, canvas, frame };
  }
  it('reads the canvas scale from its transform', () => {
    expect(isScale('matrix(0.5, 0, 0, 0.5, 0, 0)', .5)).toBe(true); expect(isScale('matrix(1, 0, 0, 1, 0, 0)', 1)).toBe(true);
    for (const bad of ['none', '', 'matrix(0.4, 0, 0, 0.5, 0, 0)', 'matrix(0.5, 0, 0, 0.5, 40, 0)', 'matrix(0.5, 0.1, 0, 0.5, 0, 0)', 'matrix3d(1)']) expect(isScale(bad, .5)).toBe(false);
  });
  it('says what it measures and never guesses about OBS', () => {
    const { root } = draw(), state = bannerState(root, scene, viewport, { active: null, shown: true });
    expect(state).toMatchObject({ layerId: 'banner', obs: false, active: null, shown: true, visible: true, viewport, loaded: true });
    expect(state.box).not.toBeNull();
    (window as { obsstudio?: unknown }).obsstudio = {};
    expect(bannerState(root, scene, viewport, { active: true, shown: true }).obs).toBe(true);
    expect(bannerState(root, { ...scene, widgets: [text('a')] }, viewport, { active: true, shown: true })).toMatchObject({ layerId: null, box: null, loaded: false, hiddenBy: null });
    expect(bannerState(root, null, viewport, { active: true, shown: true }).layerId).toBeNull();
  });
  it('names the style that hides the banner, on the frame or any ancestor', () => {
    const { frame, canvas } = draw();
    const check = (element: HTMLElement, property: string, value: string) => { const old = element.style.getPropertyValue(property); element.style.setProperty(property, value); const found = bannerHiding(frame, scale); element.style.setProperty(property, old); return found; };
    for (const element of [frame, frame.parentElement!, canvas, document.body]) {
      expect(check(element, 'display', 'none')).toBe('display');
      expect(check(element, 'visibility', 'hidden')).toBe('visibility');
      expect(check(element, 'opacity', '0.99')).toBe('opacity');
    }
    expect(check(canvas, 'transform', 'matrix(0.01, 0, 0, 0.01, 0, 0)')).toBe('transform');
    expect(check(frame, 'transform', 'matrix(1, 0, 0, 1, 5000, 0)')).toBe('transform');
  });
});
