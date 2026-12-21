import assert from 'node:assert/strict';
import { test } from 'node:test';
import { makeDesign, makeScene, type OverlayScene, type OverlayWidget } from './model.js';
import { buildPublished } from './publish.js';
import { BRAND_BANNERS, brandBannerHeight, brandBannerMinWidth, brandBannerSceneCheck, brandBannerSpec, fitBrandBanner, parseWidgetModuleConfig, widgetKinds } from './widget-contract.js';

process.env.SECRET_KEY ??= 'a'.repeat(32); // the save validator's module reads it at load; nothing is encrypted here
const { validateState, OverlayError } = await import('./store.js');

const empty = { schemaVersion: 1 as const, revision: 0, scenes: [], designs: [] };
const banner = (extra: Record<string, unknown> = {}) => ({ id: 'banner', kind: 'brand-banner', configVersion: 1, config: { design: '01' }, x: 100, y: 80, width: 405, height: 113, visible: true, locked: false, ...extra });
const text = (id: string) => ({ id, kind: 'text', x: 0, y: 0, width: 300, height: 100, visible: true, locked: false, text: 'Hi', color: '#ffffff', fontSize: 40 });
/** Saves one overlay with these layers, as the editor sends it. */
function save(widgets: unknown[], size: { width?: number; height?: number } = {}): OverlayScene {
  const design = makeDesign('starter', 'My alerts'), scene = { ...makeScene('main', 'My overlay', design.id), ...size, widgets };
  return validateState(JSON.parse(JSON.stringify({ scenes: [scene], designs: [design] })), empty).scenes[0];
}
const saved = (extra: Record<string, unknown> = {}, size = {}): OverlayWidget => save([banner(extra)], size).widgets[0];
const rejects = (run: () => unknown, message?: string) => assert.throws(run, (e: unknown) => e instanceof OverlayError && e.status === 400 && (!message || e.message === message));

test('the owner\'s minimum sizes at 1920 wide, and scaled up to the next pixel elsewhere', () => {
  assert.deepEqual(BRAND_BANNERS.map(spec => [spec.id, brandBannerMinWidth(spec, 1920), brandBannerHeight(spec, spec.minW1080)]),
    [['01', 405, 113], ['02', 460, 186], ['03', 375, 102], ['04', 740, 93], ['05', 410, 141], ['06', 280, 280], ['08', 320, 256], ['10', 405, 124]]);
  const neon = brandBannerSpec('01')!;
  assert.equal(brandBannerMinWidth(neon, 1280), 270); assert.equal(brandBannerMinWidth(neon, 2560), 540);
  assert.equal(brandBannerMinWidth(neon, 1921), 406, 'rounded up');
  assert.deepEqual(fitBrandBanner(neon, 720, 1920), { width: 720, height: 200 });
  assert.equal(brandBannerSpec('07'), undefined); assert.equal(brandBannerSpec('09'), undefined);
});

test('the banner is a scene layer only, with one of the eight designs', () => {
  assert.ok(widgetKinds('scene').includes('brand-banner')); assert.ok(!widgetKinds('design').includes('brand-banner'));
  assert.ok(parseWidgetModuleConfig(banner(), 'scene')); assert.equal(parseWidgetModuleConfig(banner(), 'design'), undefined);
  for (const config of [{ design: '07' }, { design: 1 }, { design: '01', opacity: 0.2 }]) rejects(() => saved({ config }));
  assert.deepEqual(saved({ config: undefined, configVersion: undefined }).config, { design: '01' }, 'no design is the first one');
  const design = makeDesign('starter', 'My alerts'), layer = JSON.parse(JSON.stringify({ scenes: [makeScene('main', 'My overlay', design.id)], designs: [design] }));
  layer.designs[0].events.follow.widgets.push(banner());
  rejects(() => validateState(layer, empty));
});

test('a save keeps only its place, size, lock and design, and always shows it', () => {
  assert.deepEqual(saved({ visible: false, locked: true, name: 'Hidden', opacity: 0.01, color: '#000000', shadow: 1, borderWidth: 9, borderColor: '#000000', radius: 200, fontSize: 9, mediaUrl: 'https://x.invalid/a.png', motion: { enter: 'fade' }, rotation: 45 }),
    { id: 'banner', kind: 'brand-banner', configVersion: 1, config: { design: '01' }, x: 100, y: 80, width: 405, height: 113, visible: true, locked: true });
});

test('the size never goes below the minimum and always follows the design', () => {
  const size = (extra: Record<string, unknown>, scene = {}) => { const w = saved(extra, scene); return [w.width, w.height]; };
  assert.deepEqual(size({ width: 5, height: 5 }), [405, 113]);
  assert.deepEqual(size({ width: 404.4, height: 113 }), [405, 113]);
  assert.deepEqual(size({ width: 720, height: 9 }), [720, 200], 'a squashed banner gets its height back');
  assert.deepEqual(size({ width: 405, height: 113, config: { design: '06' } }), [405, 405], 'another design refits');
  assert.deepEqual(size({ width: 405, height: 113, config: { design: '04' } }), [740, 93]);
  assert.deepEqual(size({ width: 405, height: 113 }, { width: 3840, height: 2160 }), [810, 225], 'a bigger canvas raises the minimum');
  assert.deepEqual(size({ width: 405, height: 113 }, { width: 1280, height: 720 }), [405, 113], 'a smaller one keeps the size');
  // Every design saves as it is at its minimum, and that passes the published check.
  for (const spec of BRAND_BANNERS) assert.equal(brandBannerSceneCheck(save([banner({ config: { design: spec.id }, width: 5, height: 5 })])).issue, null, spec.name);
});

test('one per overlay, always the top layer', () => {
  assert.deepEqual(save([banner(), text('a'), text('b')]).widgets.map(w => w.id), ['a', 'b', 'banner']);
  assert.deepEqual(save([text('a'), text('b')]).widgets.map(w => w.id), ['a', 'b']);
  rejects(() => save([banner(), banner({ id: 'second' })]), 'An overlay can show the DomDimaBot banner only once');
});

test('publishing keeps the banner as saved', () => {
  const design = makeDesign('starter', 'My alerts');
  const state = validateState(JSON.parse(JSON.stringify({ scenes: [{ ...makeScene('main', 'My overlay', design.id), widgets: [banner({ visible: false }), text('a')] }], designs: [design] })), empty);
  const published = buildPublished(state.scenes[0], state.designs, new Map());
  assert.equal(published.widgets.at(-1)!.kind, 'brand-banner');
  assert.equal(brandBannerSceneCheck(published).issue, null);
});

test('the published overlay check names the first broken rule', () => {
  const scene = (widgets: unknown[], size = { width: 1920, height: 1080 }) => ({ ...size, widgets: widgets as OverlayWidget[] });
  const issue = (widgets: unknown[], size?: { width: number; height: number }) => brandBannerSceneCheck(scene(widgets, size)).issue;
  assert.equal(issue([text('a')]), 'no-banner');
  assert.equal(issue([banner(), banner({ id: 'b' })]), 'several-banners');
  // The tiny canvas trick: every relative rule passes, the absolute minimum does not.
  assert.equal(issue([banner({ x: 0, y: 0, width: 68, height: 19 })], { width: 320, height: 180 }), 'scene-too-small');
  assert.equal(issue([banner({ x: 0, y: 0 })], { width: 1920, height: 719 }), 'scene-too-small');
  assert.equal(issue([banner(), text('a')]), 'not-top');
  assert.equal(issue([banner({ visible: false })]), 'hidden');
  assert.equal(issue([banner({ width: 404, height: 112 })]), 'too-small');
  assert.equal(issue([banner({ config: { design: '07' } })]), 'too-small', 'an unknown design never passes');
  assert.equal(issue([banner({ height: 90 })]), 'aspect');
  for (const place of [{ x: -1 }, { y: -1 }, { x: 1516 }, { y: 968 }]) assert.equal(issue([banner(place)]), 'off-canvas');
  assert.equal(issue([banner({ x: 1515, y: 967 })]), null, 'flush with the corner is whole');
});
