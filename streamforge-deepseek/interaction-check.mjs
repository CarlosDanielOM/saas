#!/usr/bin/env node
// Focused StreamForge interaction check; usage: node interaction-check.mjs <editor.html>
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const arg = process.argv[2];
if (!arg || arg === '-h' || arg === '--help') {
  console.error('Usage: node streamforge-deepseek/interaction-check.mjs <path-to-editor.html>');
  process.exit(arg ? 0 : 2);
}
const htmlPath = path.resolve(process.cwd(), arg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
  console.error(`Not a local HTML file: ${htmlPath}`);
  process.exit(2);
}
const editorUrl = pathToFileURL(htmlPath).href;
const blocked = [];
const pageErrors = [];
const consoleErrors = [];
let browser = null;
let context = null;
let page = null;
let shapeId = null;
let currentStep = 'startup';
const dragDiagnostics = [];
function recordDiagnostic(entry) {
  dragDiagnostics.push(entry);
  if (dragDiagnostics.length > 12) dragDiagnostics.shift();
}

const near = (actual, expected, tolerance, label) => assert.ok(
  Number.isFinite(actual) && Math.abs(actual - expected) <= tolerance,
  `${label}: expected ${expected} ± ${tolerance}, got ${actual}`,
);
const sameGeometry = (actual, expected, tolerance, label, boxTolerance = tolerance) => {
  ['x', 'y', 'width', 'height']
    .forEach((key) => near(actual[key], expected[key], boxTolerance, `${label}.${key}`));
  ['rotation', 'scaleX', 'scaleY']
    .forEach((key) => near(actual[key], expected[key], tolerance, `${label}.${key}`));
};
const step = async (name, fn) => { currentStep = name; await fn(); console.log(`PASS ${name}`); };
function getItem() {
  return page.evaluate((id) => {
    const it = window.SF.store.get().items.find((entry) => entry.id === id);
    if (!it) throw new Error(`Item ${id} is missing`);
    const { x, y, width, height, rotation, scaleX, scaleY, opacity } = it;
    return { x, y, width, height, rotation, scaleX, scaleY, opacity };
  }, shapeId);
}
async function handleCenter(dir) {
  const handle = page.locator(`#sf-overlay .sf-handle[data-dir="${dir}"]`).first();
  await handle.waitFor({ state: 'visible', timeout: 4000 });
  const b = await handle.boundingBox();
  assert.ok(b && b.width > 0 && b.height > 0, `${dir} handle has no box: ${JSON.stringify(b)}`);
  return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
}
async function nextFrame() {
  await page.evaluate(() => new Promise((resolve) => {
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
  }));
}
async function getDomGeometry(id) {
  return page.evaluate((itemId) => {
    const el = Array.from(document.querySelectorAll('#sf-scene [data-sf-item-id]'))
      .find((node) => node.getAttribute('data-sf-item-id') === itemId);
    if (!el) return null;
    const cs = getComputedStyle(el);
    const matrix = cs.transform === 'none' ? new DOMMatrix() : new DOMMatrix(cs.transform);
    const scaleX = Math.hypot(matrix.a, matrix.b);
    const scaleY = Math.hypot(matrix.c, matrix.d);
    const rotation = Math.atan2(matrix.b, matrix.a) * 180 / Math.PI;
    return {
      x: parseFloat(cs.left),
      y: parseFloat(cs.top),
      width: parseFloat(cs.width),
      height: parseFloat(cs.height),
      rotation,
      scaleX,
      scaleY,
      inlineStyle: el.getAttribute('style'),
    };
  }, id);
}
async function elementAtPoint(point, label) {
  const hit = await page.evaluate(({ x, y, label }) => {
    const el = document.elementFromPoint(x, y);
    if (!el) return { phase: 'elementFromPoint', label, point: { x, y }, element: null };
    const r = el.getBoundingClientRect();
    return {
      phase: 'elementFromPoint',
      label,
      point: { x, y },
      element: {
        tag: el.tagName,
        id: el.id || null,
        className: typeof el.className === 'string' ? el.className : '',
        dir: el.getAttribute('data-dir'),
        style: el.getAttribute('style'),
        rect: { x: r.x, y: r.y, width: r.width, height: r.height },
      },
    };
  }, { x: point.x, y: point.y, label });
  recordDiagnostic(hit);
  return hit;
}
async function captureDragState(phase, extra) {
  const state = await page.evaluate(({ id, phase, extra }) => {
    const describe = (el) => {
      if (!el) return null;
      const cs = getComputedStyle(el);
      const r = el.getBoundingClientRect();
      return {
        tag: el.tagName,
        id: el.id || null,
        className: typeof el.className === 'string' ? el.className : '',
        dir: el.getAttribute('data-dir'),
        style: el.getAttribute('style'),
        rect: { x: r.x, y: r.y, width: r.width, height: r.height },
        computed: {
          left: cs.left,
          top: cs.top,
          width: cs.width,
          height: cs.height,
          transform: cs.transform,
          display: cs.display,
          visibility: cs.visibility,
          pointerEvents: cs.pointerEvents,
        },
      };
    };
    const scene = Array.from(document.querySelectorAll('#sf-scene [data-sf-item-id]'))
      .find((node) => node.getAttribute('data-sf-item-id') === id) || null;
    const selection = Array.from(document.querySelectorAll('#sf-overlay .sf-selection'))
      .find((node) => node.getAttribute('data-item-id') === id) || null;
    const handles = {};
    for (const dir of ['nw', 'n', 'ne', 'e', 'se', 's', 'sw', 'w']) {
      handles[dir] = describe(document.querySelector(`#sf-overlay .sf-handle[data-dir="${dir}"]`));
    }
    let committed = null;
    try {
      const item = window.SF.store.get().items.find((entry) => entry.id === id);
      if (item) {
        committed = {
          x: item.x,
          y: item.y,
          width: item.width,
          height: item.height,
          rotation: item.rotation,
          scaleX: item.scaleX,
          scaleY: item.scaleY,
          opacity: item.opacity,
        };
      }
    } catch (error) {
      committed = { error: String((error && error.message) || error) };
    }
    return {
      phase,
      extra: extra || null,
      gestureActive: !!(window.SF.stage && typeof window.SF.stage.isGestureActive === 'function' &&
        window.SF.stage.isGestureActive()),
      scene: describe(scene),
      selection: describe(selection),
      handles,
      committed,
    };
  }, { id: shapeId, phase, extra: extra || null });
  recordDiagnostic(state);
  return state;
}
async function decodePng(base64) {
  return page.evaluate(async (dataUrl) => {
    const img = new Image(); img.src = dataUrl; await img.decode();
    const c = document.createElement('canvas'); c.width = img.naturalWidth; c.height = img.naturalHeight;
    const ctx = c.getContext('2d', { willReadFrequently: true }); ctx.drawImage(img, 0, 0);
    const { data } = ctx.getImageData(0, 0, c.width, c.height);
    const pixel = (x, y) => { const i = (y * c.width + x) * 4; return [data[i], data[i + 1], data[i + 2], data[i + 3]]; };
    let edgeMaxAlpha = 0, edgeNonTransparent = 0;
    const check = (x, y) => { const a = pixel(x, y)[3]; edgeMaxAlpha = Math.max(edgeMaxAlpha, a); if (a !== 0) edgeNonTransparent += 1; };
    for (let x = 0; x < c.width; x += 1) { check(x, 0); check(x, c.height - 1); }
    for (let y = 0; y < c.height; y += 1) { check(0, y); check(c.width - 1, y); }
    const cx = Math.floor(c.width / 2), cy = Math.floor(c.height / 2), center = pixel(cx, cy);
    const centerAreaOpaque = [[0, 0], [-6, -6], [6, -6], [-6, 6], [6, 6]].every(([dx, dy]) => pixel(cx + dx, cy + dy)[3] === 255);
    return { width: c.width, height: c.height, edgeMaxAlpha, edgeNonTransparent, center, centerAreaOpaque };
  }, `data:image/png;base64,${base64}`);
}
try {
  browser = await chromium.launch({
    headless: true, args: ['--no-sandbox'], executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });
  context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
  await context.route('**/*', async (route) => {
    const url = route.request().url();
    if (/^(?:file:|data:|blob:|about:)/i.test(url)) return route.continue();
    blocked.push(url);
    return route.abort();
  });
  page = await context.newPage();
  page.on('pageerror', (error) => pageErrors.push(String((error && error.message) || error)));
  page.on('console', (message) => {
    if (message.type() === 'error') consoleErrors.push(message.text());
  });
  await page.goto(editorUrl, { waitUntil: 'load', timeout: 20000 });
  await page.waitForFunction(
    () => !!(window.SF && document.documentElement.dataset.sfReady === '1'),
    null,
    { timeout: 15000 },
  );
  await page.evaluate(async () => { if (window.SF && window.SF.ready) await window.SF.ready; });

  await step('setup rotated/scaled shape through SF.store', async () => {
    shapeId = await page.evaluate(() => {
      const item = window.SF.schema.newItem('shape', {
        name: 'Interaction shape', x: (1920 - 180) / 2, y: (1080 - 120) / 2,
        width: 180, height: 120, rotation: 30, scaleX: 1.4, scaleY: 0.8,
        shape: { kind: 'roundRect', fill: '#ff8a3d' },
      });
      const project = window.SF.schema.blankProject();
      project.items.push(item);
      window.SF.store.replaceProject(project, { label: 'Interaction check setup', source: 'check', history: false });
      window.SF.store.setSelection([item.id], 'replace');
      return item.id;
    });
    await page.locator(`#sf-scene [data-sf-item-id="${shapeId}"]`).waitFor({ state: 'visible', timeout: 4000 });
    await page.locator('#sf-overlay .sf-handle[data-dir="se"]').waitFor({ state: 'visible', timeout: 4000 });
    const item = await getItem();
    near(item.rotation, 30, 1e-6, 'setup.rotation');
    near(item.scaleX, 1.4, 1e-6, 'setup.scaleX');
    near(item.scaleY, 0.8, 1e-6, 'setup.scaleY');
  });
  await step('Alt SE-handle drag anchors NW, follows pointer, and undo restores geometry', async () => {
    const before = await getItem();
    const nw0 = await handleCenter('nw');
    const se0 = await handleCenter('se');
    const pressHit = await elementAtPoint(se0, 'se-handle-before-press');
    const target = { x: se0.x + 32, y: se0.y + 64 };
    await page.keyboard.down('Alt');
    try {
      await page.mouse.move(se0.x, se0.y);
      await page.mouse.down();
      await captureDragState('resize:pressed', { pressHit, se0, target });
      await page.mouse.move(target.x, target.y, { steps: 8 });
      await nextFrame();
      const movedState = await captureDragState('resize:moved', { target, se0, nw0 });
      assert.equal(
        movedState.gestureActive, true,
        `resize gesture is not active while pressed; diagnostics=${JSON.stringify(dragDiagnostics)}`,
      );
      const domDuring = await getDomGeometry(shapeId);
      assert.ok(domDuring, `scene DOM item missing during resize; diagnostics=${JSON.stringify(dragDiagnostics)}`);
      const nw1 = await handleCenter('nw');
      const se1 = await handleCenter('se');
      near(nw1.x, nw0.x, 1.5, 'NW handle anchor x');
      near(nw1.y, nw0.y, 1.5, 'NW handle anchor y');
      near(se1.x, target.x, 2, 'SE handle pointer-follow x');
      near(se1.y, target.y, 2, 'SE handle pointer-follow y');
      assert.ok(
        domDuring.width > before.width + 4 && domDuring.height > before.height + 4,
        `resize did not grow DOM shape: before=${JSON.stringify(before)} domDuring=${JSON.stringify(domDuring)}`,
      );
      near(domDuring.rotation, before.rotation, 1e-3, 'resize.rotation');
      near(domDuring.scaleX, before.scaleX, 1e-3, 'resize.scaleX');
      near(domDuring.scaleY, before.scaleY, 1e-3, 'resize.scaleY');
      sameGeometry(await getItem(), before, 1e-6, 'committed store during resize');
    } finally {
      await page.mouse.up().catch(() => {});
      await page.keyboard.up('Alt').catch(() => {});
    }
    await nextFrame();
    const resized = await getItem();
    assert.ok(
      resized.width > before.width + 4 && resized.height > before.height + 4,
      `resize was not committed on mouseup: ${JSON.stringify(resized)}`,
    );
    const domAfter = await getDomGeometry(shapeId);
    assert.ok(domAfter, 'scene DOM item missing after mouseup');
    sameGeometry(domAfter, resized, 1e-3, 'post-mouseup DOM geometry', 0.03);
    await page.locator('#sf-btn-undo').click();
    await nextFrame();
    sameGeometry(await getItem(), before, 1e-4, 'undo-restored geometry');
    const domUndone = await getDomGeometry(shapeId);
    assert.ok(domUndone, 'scene DOM item missing after undo');
    sameGeometry(domUndone, before, 1e-3, 'undo-restored DOM geometry', 0.03);
  });
  await step('Alt-dragging shape out and back to start leaves geometry unchanged', async () => {
    const before = await getItem();
    const box = await page.locator(`#sf-scene [data-sf-item-id="${shapeId}"]`).boundingBox();
    assert.ok(box && box.width > 0 && box.height > 0, `shape has no scene box: ${JSON.stringify(box)}`);
    const start = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    const pressHit = await elementAtPoint(start, 'shape-center-before-press');
    await page.keyboard.down('Alt');
    try {
      await page.mouse.move(start.x, start.y);
      await page.mouse.down();
      await captureDragState('move:pressed', { pressHit, start });
      await page.mouse.move(start.x + 48, start.y + 28, { steps: 6 });
      await nextFrame();
      const movedState = await captureDragState('move:away', { start });
      assert.equal(
        movedState.gestureActive, true,
        `move gesture is not active while pressed; diagnostics=${JSON.stringify(dragDiagnostics)}`,
      );
      const domMoved = await getDomGeometry(shapeId);
      assert.ok(domMoved, 'scene DOM item missing during move');
      assert.ok(
        Math.abs(domMoved.x - before.x) > 1 || Math.abs(domMoved.y - before.y) > 1,
        `Alt drag did not move DOM shape: before=${JSON.stringify(before)} domMoved=${JSON.stringify(domMoved)}`,
      );
      sameGeometry(await getItem(), before, 1e-6, 'committed store during move');
      await page.mouse.move(start.x, start.y, { steps: 6 });
      await nextFrame();
      await captureDragState('move:returned', { start });
      const domReturned = await getDomGeometry(shapeId);
      assert.ok(domReturned, 'scene DOM item missing after returning to start');
      sameGeometry(domReturned, before, 1e-4, 'returned-before-mouseup DOM geometry', 0.03);
      sameGeometry(await getItem(), before, 1e-6, 'committed store before mouseup');
    } finally {
      await page.mouse.up().catch(() => {});
      await page.keyboard.up('Alt').catch(() => {});
    }
    await nextFrame();
    sameGeometry(await getItem(), before, 1e-4, 'post-mouseup geometry');
  });

  await step('Layers has accessible selection button operable with Enter and aria-pressed', async () => {
    await page.locator('#sf-right-tabs [data-sf-tab="layers"]').click();
    await page.locator('#sf-tab-panel-layers').waitFor({ state: 'visible', timeout: 4000 });
    await page.evaluate(() => window.SF.store.setSelection([], 'replace'));
    const row = page.locator(`.sf-layer-row[data-item-id="${shapeId}"]`).first();
    await row.waitFor({ state: 'visible', timeout: 4000 });
    const selectButton = row.getByRole('button', { name: /select layer/i });
    assert.equal(await selectButton.count(), 1, 'expected one accessible Select layer button in the row');
    await selectButton.waitFor({ state: 'visible', timeout: 4000 });
    assert.equal(await selectButton.getAttribute('aria-pressed'), 'false', 'aria-pressed should start false');
    await selectButton.focus();
    assert.equal(await selectButton.evaluate((el) => document.activeElement === el), true, 'select button did not focus');
    await page.keyboard.press('Enter');
    await page.waitForFunction((id) => window.SF.store.getSelection().includes(id), shapeId, { timeout: 3000 });
    assert.equal(await selectButton.getAttribute('aria-pressed'), 'true', 'aria-pressed should become true after Enter');
  });

  await step('OBS export PNG is transparent at edges with opaque center', async () => {
    const obsHtml = await page.evaluate(() => window.SF.files.buildOBS(window.SF.store.get()));
    assert.match(obsHtml, /<!doctype html>/i);
    const obsPage = await context.newPage();
    obsPage.on('pageerror', (error) => pageErrors.push(`OBS: ${(error && error.message) || error}`));
    obsPage.on('console', (message) => {
      if (message.type() === 'error') consoleErrors.push(`OBS: ${message.text()}`);
    });
    await obsPage.setContent(obsHtml, { waitUntil: 'load', timeout: 10000 });
    await obsPage.waitForFunction(
      () => !!(window.__SF_OBS__ && document.querySelector('#sf-obs-stage .sf-item')),
      null,
      { timeout: 5000 },
    );
    const shot = await obsPage.screenshot({ omitBackground: true });
    await obsPage.close();
    const stats = await decodePng(shot.toString('base64'));
    assert.equal(stats.width, 1440, `unexpected screenshot width ${stats.width}`);
    assert.equal(stats.height, 900, `unexpected screenshot height ${stats.height}`);
    assert.equal(
      stats.edgeMaxAlpha, 0,
      `PNG edges must be transparent; max alpha=${stats.edgeMaxAlpha}, non-transparent=${stats.edgeNonTransparent}`,
    );
    assert.equal(stats.center[3], 255, `center must be opaque, got rgba=${JSON.stringify(stats.center)}`);
    assert.equal(stats.centerAreaOpaque, true, 'center area of exported overlay must be opaque');
  });

  await step('no remote requests, page errors, or console errors', async () => {
    assert.deepEqual(blocked, [], `Blocked remote requests: ${JSON.stringify(blocked.slice(0, 10))}`);
    assert.deepEqual(pageErrors, [], `Page errors: ${JSON.stringify(pageErrors.slice(0, 5))}`);
    assert.deepEqual(consoleErrors, [], `Console errors: ${JSON.stringify(consoleErrors.slice(0, 5))}`);
  });
} catch (error) {
  console.error(`FAIL ${currentStep}: ${error && error.message ? error.message : String(error)}`);
  console.error(`DIAGNOSTICS ${JSON.stringify({
    step: currentStep,
    blocked: blocked.slice(0, 10),
    pageErrors: pageErrors.slice(0, 10),
    consoleErrors: consoleErrors.slice(0, 10),
    drag: dragDiagnostics,
  }, null, 2)}`);
  process.exitCode = 1;
} finally {
  if (context) await context.close().catch(() => {});
  if (browser) await browser.close().catch(() => {});
}
