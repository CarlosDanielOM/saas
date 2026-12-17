#!/usr/bin/env node
// Black-box UI check for a StreamForge standalone editor file (direct index.html
// or the packaged single-file build).
// Usage: node streamforge-deepseek/edit-check.mjs <editor.html>
// Runs one headless Chromium (fresh profile, 1440x900), blocks remote requests,
// and drives user-facing controls: boot, layer add, drag/resize via mouse and
// handles, undo/redo, lock, duplicate/order/delete, inspector editing, autosave
// reload and keyboard shortcuts.

import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const arg = process.argv[2];
if (!arg || arg === '-h' || arg === '--help') {
  console.error('Usage: node streamforge-deepseek/edit-check.mjs <path-to-editor.html>');
  process.exit(arg ? 0 : 2);
}
const htmlPath = path.resolve(process.cwd(), arg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
  console.error(`Not a local HTML file: ${htmlPath}`);
  process.exit(2);
}
const editorUrl = pathToFileURL(htmlPath).href;

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

let browser = null;
let context = null;
let page = null;
let currentStep = 'startup';
const blockedRequests = [];
const pageErrors = [];
const consoleErrors = [];
const passedSteps = [];

function logPass(name) {
  passedSteps.push(name);
  console.log(`PASS ${name}`);
}

async function step(name, fn) {
  currentStep = name;
  try {
    await fn();
    logPass(name);
  } catch (error) {
    error.message = `[${name}] ${error.message}`;
    throw error;
  }
}

async function until(description, getter, predicate, timeout = 5000) {
  const start = Date.now();
  let last;
  let lastError = null;
  while (Date.now() - start < timeout) {
    try {
      last = await getter();
      lastError = null;
      if (predicate(last)) return last;
    } catch (error) {
      lastError = error;
    }
    await sleep(50);
  }
  const rendered = (() => {
    try {
      const text = JSON.stringify(last);
      return text && text.length > 1200 ? `${text.slice(0, 1200)}...` : text;
    } catch {
      return String(last);
    }
  })();
  const suffix = lastError ? ` (last getter error: ${lastError.message})` : '';
  throw new Error(`Timed out after ${timeout}ms waiting for ${description}; last=${rendered}${suffix}`);
}

const getProject = () => page.evaluate(() => window.SF.store.get());
const getSelection = () => page.evaluate(() => window.SF.store.getSelection());
const getItem = async (id) => {
  const project = await getProject();
  return project.items.find((item) => item.id === id) || null;
};
const getOrder = async () => (await getProject()).items.map((item) => item.id);

async function waitReady() {
  await page.waitForFunction(
    () => !!(window.SF && document.documentElement.dataset.sfReady === '1'),
    null,
    { timeout: 15000 },
  );
  await page.evaluate(async () => {
    if (window.SF && window.SF.ready) await window.SF.ready;
  });
  await page.locator('#sf-app').waitFor({ state: 'visible', timeout: 5000 });
}

async function blurActive() {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active && typeof active.blur === 'function') active.blur();
  });
}

async function clickTab(name) {
  const tab = page.locator(`#sf-right-tabs [data-sf-tab="${name}"]`).first();
  await tab.waitFor({ state: 'visible', timeout: 4000 });
  await tab.click();
  await page.locator(`#sf-tab-panel-${name}`).waitFor({ state: 'visible', timeout: 4000 });
}

async function sceneBox(id) {
  const locator = page.locator(`#sf-scene [data-sf-item-id="${id}"]`).first();
  await locator.waitFor({ state: 'attached', timeout: 4000 });
  const box = await locator.boundingBox();
  if (!box || box.width <= 0 || box.height <= 0) {
    throw new Error(`Item ${id} has no visible scene box (${JSON.stringify(box)})`);
  }
  return box;
}

async function clickSceneItem(id) {
  const box = await sceneBox(id);
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await until(
    `selection of ${id}`,
    getSelection,
    (selection) => Array.isArray(selection) && selection.includes(id),
    3000,
  );
}

async function dragFromTo(startX, startY, dx, dy, steps = 8) {
  await page.mouse.move(startX, startY);
  await page.mouse.down();
  await page.mouse.move(startX + dx / steps, startY + dy / steps);
  for (let i = 2; i <= steps; i += 1) {
    await page.mouse.move(startX + (dx * i) / steps, startY + (dy * i) / steps);
  }
  await page.mouse.up();
}

async function visibleHandleCount() {
  return page.evaluate(() => {
    const handles = [...document.querySelectorAll('#sf-overlay .sf-handle')];
    return handles.filter((handle) => {
      const rect = handle.getBoundingClientRect();
      const style = getComputedStyle(handle);
      return style.display !== 'none' && style.visibility !== 'hidden' && rect.width > 0 && rect.height > 0;
    }).length;
  });
}

async function findLayerButton(itemId, names, labelRegex) {
  const row = page.locator(`.sf-layer-row[data-item-id="${itemId}"]`).first();
  await row.waitFor({ state: 'attached', timeout: 4000 });
  await row.scrollIntoViewIfNeeded().catch(() => {});
  const buttons = row.locator('[data-layer-action], button');
  const count = await buttons.count();
  const lowerNames = names.map((name) => name.toLowerCase());
  for (let i = 0; i < count; i += 1) {
    const button = buttons.nth(i);
    const action = ((await button.getAttribute('data-layer-action')) || '').toLowerCase();
    if (action && lowerNames.includes(action)) return button;
  }
  for (let i = 0; i < count; i += 1) {
    const button = buttons.nth(i);
    const aria = (await button.getAttribute('aria-label')) || '';
    const title = (await button.getAttribute('title')) || '';
    const text = await button.innerText().catch(() => '');
    if (labelRegex.test(`${aria} ${title} ${text}`)) return button;
  }
  // Some implementations dispatch actions through data attributes on non-button elements.
  const fallback = row.locator(names.map((n) => `[data-layer-action="${n}"]`).join(','));
  if (await fallback.count()) return fallback.first();
  throw new Error(
    `No layer action matching [${names.join(', ')}] / ${labelRegex} in row ${itemId}`,
  );
}

async function clickLayerAction(itemId, names, labelRegex) {
  const button = await findLayerButton(itemId, names, labelRegex);
  await button.scrollIntoViewIfNeeded().catch(() => {});
  await button.click();
}

function numericZoom(text) {
  const match = /(-?\d+(?:\.\d+)?)/.exec(text || '');
  return match ? Number(match[1]) : NaN;
}

async function bootCheckState() {
  return page.evaluate(() => {
    const sf = window.SF || null;
    const safe = (fn) => {
      try { return fn(); } catch (error) { return `ERR:${error.message}`; }
    };
    return {
      url: location.href,
      ready: !!sf && document.documentElement.dataset.sfReady === '1',
      hasStore: !!sf && !!sf.store,
      selection: safe(() => (sf && sf.store ? sf.store.getSelection() : null)),
      project: safe(() => {
        if (!sf || !sf.store) return null;
        const project = sf.store.get();
        return {
          name: project && project.meta ? project.meta.name : null,
          items: project && Array.isArray(project.items)
            ? project.items.slice(-6).map((item) => ({
                id: item.id, type: item.type, name: item.name,
                x: item.x, y: item.y, w: item.width, h: item.height,
                locked: item.locked,
              }))
            : null,
        };
      }),
    };
  });
}

try {
  browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox'],
    executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });
  context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 1,
    acceptDownloads: true,
  });
  await context.route('**/*', async (route) => {
    const url = route.request().url();
    if (
      url.startsWith('file:') ||
      url.startsWith('data:') ||
      url.startsWith('blob:') ||
      url.startsWith('about:')
    ) {
      await route.continue();
    } else {
      blockedRequests.push(url);
      await route.abort();
    }
  });
  page = await context.newPage();
  page.on('pageerror', (error) => pageErrors.push(String(error && error.stack || error)));
  page.on('console', (message) => {
    if (message.type() === 'error') consoleErrors.push(message.text());
  });

  await page.goto(editorUrl, { waitUntil: 'load', timeout: 20000 });

  let shapeId = null;
  let copyId = null;

  await step('boot and default project', async () => {
    await waitReady();
    const state = await page.evaluate(() => {
      const sf = window.SF;
      const project = sf.store.get();
      return {
        hasStore: !!(sf && sf.store && typeof sf.store.get === 'function'),
        hasLayers: !!sf.layers,
        hasInspector: !!sf.inspector,
        hasTimeline: !!sf.timeline,
        items: Array.isArray(project.items) ? project.items.length : -1,
        version: project.version,
        width: project.meta && project.meta.width,
        height: project.meta && project.meta.height,
      };
    });
    if (!state.hasStore) throw new Error('SF.store API is missing');
    if (state.version !== 1) throw new Error(`Unexpected project version: ${state.version}`);
    if (state.width !== 1920 || state.height !== 1080) {
      throw new Error(`Unexpected canvas size: ${state.width}x${state.height}`);
    }
    if (state.items < 0) throw new Error('Project items is not an array');
    await page.locator('#sf-add-shape').waitFor({ state: 'attached', timeout: 3000 });
  });

  await step('add centered shape via Layers UI', async () => {
    await clickTab('layers');
    const before = await getProject();
    const beforeIds = new Set(before.items.map((item) => item.id));
    await page.locator('#sf-add-shape').click();
    const after = await until(
      'a new item after clicking + Shape',
      getProject,
      (project) => project.items.length === before.items.length + 1,
      4000,
    );
    const added = after.items.find((item) => !beforeIds.has(item.id));
    if (!added) throw new Error('Project item count grew but no new item ID was found');
    if (added.type !== 'shape') throw new Error(`Added item is type ${added.type}, expected shape`);
    shapeId = added.id;
    if (!/^itm_/.test(shapeId)) throw new Error(`Item ID ${shapeId} does not match expected itm_ prefix`);
    const expectedX = (1920 - added.width) / 2;
    const expectedY = (1080 - added.height) / 2;
    if (Math.abs(added.width - 220) > 1 || Math.abs(added.height - 220) > 1) {
      throw new Error(`New shape is ${added.width}x${added.height}, expected 220x220`);
    }
    if (Math.abs(added.x - expectedX) > 1.5 || Math.abs(added.y - expectedY) > 1.5) {
      throw new Error(
        `New shape at (${added.x}, ${added.y}), expected centered (${expectedX}, ${expectedY})`,
      );
    }
    const selection = await getSelection();
    if (!selection.includes(shapeId)) {
      throw new Error(`New shape is not selected; selection=${JSON.stringify(selection)}`);
    }
    const handles = await visibleHandleCount();
    if (handles < 8) throw new Error(`Expected 8 visible resize handles, found ${handles}`);
    await page.locator('#sf-overlay .sf-handle[data-dir="se"]').first().waitFor({ state: 'visible', timeout: 3000 });
  });

  await step('drag shape with mouse', async () => {
    const item = await getItem(shapeId);
    if (!item) throw new Error(`Shape ${shapeId} disappeared`);
    const box = await sceneBox(shapeId);
    const startX = box.x + box.width / 2;
    const startY = box.y + box.height / 2;
    const dx = Math.max(40, Math.min(80, box.width * 0.9));
    const dy = Math.max(30, Math.min(60, box.height * 0.8));
    await dragFromTo(startX, startY, dx, dy, 10);
    const moved = await until(
      'shape position to change after mouse drag',
      () => getItem(shapeId),
      (next) => !!next && (Math.abs(next.x - item.x) > 4 || Math.abs(next.y - item.y) > 4),
      3000,
    );
    if (!(moved.x > item.x) || !(moved.y > item.y)) {
      throw new Error(
        `Drag did not move shape down-right: before=(${item.x},${item.y}) after=(${moved.x},${moved.y})`,
      );
    }
  });

  await step('undo and redo drag with topbar buttons', async () => {
    const moved = await getItem(shapeId);
    await page.locator('#sf-btn-undo').click();
    // The previous position is whatever the drag gesture started from: probe by
    // redoing after undo and checking that both snapshots differ and undo restored.
    const afterUndo = await until(
      'shape to change after clicking Undo',
      () => getItem(shapeId),
      (next) => !!next && (next.x !== moved.x || next.y !== moved.y),
      3000,
    );
    if (afterUndo.x === moved.x && afterUndo.y === moved.y) {
      throw new Error('Undo button did not change the shape position');
    }
    await page.locator('#sf-btn-redo').click();
    const afterRedo = await until(
      'shape to return after clicking Redo',
      () => getItem(shapeId),
      (next) => !!next && Math.abs(next.x - moved.x) < 1 && Math.abs(next.y - moved.y) < 1,
      3000,
    );
    if (Math.abs(afterRedo.x - moved.x) > 1 || Math.abs(afterRedo.y - moved.y) > 1) {
      throw new Error(
        `Redo did not restore dragged position: expected (${moved.x},${moved.y}), got (${afterRedo.x},${afterRedo.y})`,
      );
    }
  });

  await step('resize shape via se handle', async () => {
    const item = await getItem(shapeId);
    const handle = page.locator('#sf-overlay .sf-handle[data-dir="se"]').first();
    await handle.waitFor({ state: 'visible', timeout: 3000 });
    const box = await handle.boundingBox();
    if (!box || box.width <= 0 || box.height <= 0) {
      throw new Error(`SE resize handle has no clickable box: ${JSON.stringify(box)}`);
    }
    await dragFromTo(box.x + box.width / 2, box.y + box.height / 2, 48, 36, 8);
    const resized = await until(
      'shape size to grow after dragging SE handle',
      () => getItem(shapeId),
      (next) => !!next && next.width > item.width + 8 && next.height > item.height + 6,
      3000,
    );
    if (!(resized.width > item.width + 8) || !(resized.height > item.height + 6)) {
      throw new Error(
        `Resize failed: before=${item.width}x${item.height} after=${resized.width}x${resized.height}`,
      );
    }
  });

  await step('undo and redo resize with keyboard shortcuts', async () => {
    const resized = await getItem(shapeId);
    await blurActive();
    await page.keyboard.press('Control+z');
    const undone = await until(
      'shape size to change after Control+z',
      () => getItem(shapeId),
      (next) => !!next && (Math.abs(next.width - resized.width) > 1 || Math.abs(next.height - resized.height) > 1),
      3000,
    );
    if (Math.abs(undone.width - resized.width) <= 1 && Math.abs(undone.height - resized.height) <= 1) {
      throw new Error('Control+z did not undo the resize');
    }
    await page.keyboard.press('Control+Shift+z');
    const redone = await until(
      'shape size to return after Control+Shift+z',
      () => getItem(shapeId),
      (next) => !!next && Math.abs(next.width - resized.width) < 1 && Math.abs(next.height - resized.height) < 1,
      3000,
    );
    if (Math.abs(redone.width - resized.width) > 1 || Math.abs(redone.height - resized.height) > 1) {
      throw new Error('Control+Shift+z did not redo the resize');
    }
  });

  await step('lock and unlock shape via layer row', async () => {
    await clickTab('layers');
    await clickLayerAction(shapeId, ['lock', 'toggle-lock'], /lock/i);
    const locked = await until(
      'shape.locked to become true',
      () => getItem(shapeId),
      (item) => !!item && item.locked === true,
      3000,
    );
    if (!locked.locked) throw new Error('Shape was not locked');
    await until('handles to hide while locked', visibleHandleCount, (count) => count === 0, 2000);
    const handlesWhileLocked = await visibleHandleCount();
    if (handlesWhileLocked !== 0) {
      throw new Error(`Locked selection still shows ${handlesWhileLocked} handles`);
    }
    await clickLayerAction(shapeId, ['lock', 'toggle-lock'], /lock/i);
    const unlocked = await until(
      'shape.locked to become false',
      () => getItem(shapeId),
      (item) => !!item && item.locked === false,
      3000,
    );
    if (unlocked.locked) throw new Error('Shape did not unlock');
    await until('handles to return after unlock', visibleHandleCount, (count) => count > 0, 2000);
  });

  await step('duplicate shape via layer action', async () => {
    await clickTab('layers');
    const before = await getProject();
    const beforeIds = new Set(before.items.map((item) => item.id));
    const original = before.items.find((item) => item.id === shapeId);
    if (!original) throw new Error(`Shape ${shapeId} missing before duplicate`);
    await clickLayerAction(shapeId, ['duplicate', 'dup'], /duplicate|copy/i);
    const after = await until(
      'a duplicated item in project',
      getProject,
      (project) => project.items.length === before.items.length + 1,
      3000,
    );
    const added = after.items.find((item) => !beforeIds.has(item.id));
    if (!added) throw new Error('Duplicate did not add a new item ID');
    copyId = added.id;
    if (Math.abs(added.x - (original.x + 24)) > 1.5 || Math.abs(added.y - (original.y + 24)) > 1.5) {
      throw new Error(
        `Duplicate offset wrong: original=(${original.x},${original.y}) copy=(${added.x},${added.y})`,
      );
    }
    if (!/copy/i.test(added.name || '')) {
      throw new Error(`Duplicate name does not indicate a copy: ${JSON.stringify(added.name)}`);
    }
    if (added.type !== 'shape') throw new Error(`Duplicate type ${added.type}, expected shape`);
  });

  await step('reorder shape via layer up action', async () => {
    await clickTab('layers');
    const beforeOrder = await getOrder();
    const originalIndex = beforeOrder.indexOf(shapeId);
    if (originalIndex < 0) throw new Error(`Shape ${shapeId} missing before reorder`);
    if (originalIndex >= beforeOrder.length - 1) {
      throw new Error(`Expected shape not to be frontmost before reorder: index=${originalIndex}`);
    }
    await clickLayerAction(shapeId, ['up', 'move-up', 'raise', 'forward'], /\b(up|raise|forward)\b/i);
    const afterOrder = await until(
      'item order to change after Up',
      getOrder,
      (order) => order.join('|') !== beforeOrder.join('|'),
      3000,
    );
    const newIndex = afterOrder.indexOf(shapeId);
    if (!(newIndex > originalIndex)) {
      throw new Error(
        `Up action did not move shape toward front: ${originalIndex} -> ${newIndex}; order=${JSON.stringify(afterOrder.slice(-5))}`,
      );
    }
  });

  await step('delete duplicate via layer action', async () => {
    await clickTab('layers');
    const before = await getItem(copyId);
    if (!before) throw new Error(`Duplicate ${copyId} missing before delete`);
    const countBefore = (await getProject()).items.length;
    await clickLayerAction(copyId, ['delete', 'remove'], /delete|remove/i);
    const after = await until(
      'duplicate item to be removed',
      getProject,
      (project) => project.items.length === countBefore - 1,
      3000,
    );
    if (after.items.some((item) => item.id === copyId)) {
      throw new Error(`Duplicate ${copyId} still present after delete`);
    }
    if (!after.items.some((item) => item.id === shapeId)) {
      throw new Error(`Original shape ${shapeId} was removed instead of the duplicate`);
    }
  });

  const editedName = 'QA Hero Shape';
  const editedX = 640;

  await step('edit inspector name and position', async () => {
    await clickSceneItem(shapeId);
    await clickTab('inspector');
    const panel = page.locator('#sf-inspector');
    const nameField = panel.locator('[data-prop="name"]').first();
    await nameField.waitFor({ state: 'visible', timeout: 4000 });
    await nameField.click();
    await nameField.fill(editedName);
    await nameField.press('Tab');
    await until(
      `item name to become ${JSON.stringify(editedName)}`,
      () => getItem(shapeId),
      (item) => !!item && item.name === editedName,
      3000,
    );

    const xField = panel.locator('[data-prop="x"]').first();
    await xField.waitFor({ state: 'visible', timeout: 4000 });
    await xField.click();
    await xField.fill(String(editedX));
    await xField.press('Tab');
    const item = await until(
      `item x to become ${editedX}`,
      () => getItem(shapeId),
      (next) => !!next && Math.abs(next.x - editedX) < 1,
      3000,
    );
    if (Math.abs(item.x - editedX) > 1) {
      throw new Error(`Inspector x edit failed: expected ${editedX}, got ${item.x}`);
    }
  });

  await step('autosave persists project across reload', async () => {
    await page.waitForFunction(
      ({ id, name, x }) => {
        try {
          const raw = localStorage.getItem('streamforge.v1.project');
          if (!raw) return false;
          const project = JSON.parse(raw);
          const item = project && Array.isArray(project.items)
            ? project.items.find((entry) => entry.id === id)
            : null;
          return !!(item && item.name === name && Math.abs(item.x - x) < 1);
        } catch {
          return false;
        }
      },
      { id: shapeId, name: editedName, x: editedX },
      { timeout: 5000 },
    );
    await page.reload({ waitUntil: 'load', timeout: 20000 });
    await waitReady();
    const project = await getProject();
    const item = project.items.find((entry) => entry.id === shapeId);
    if (!item) {
      throw new Error(`Shape ${shapeId} missing after reload; items=${JSON.stringify(project.items.map((i) => i.id))}`);
    }
    if (item.name !== editedName) {
      throw new Error(`Name after reload is ${JSON.stringify(item.name)}, expected ${JSON.stringify(editedName)}`);
    }
    if (Math.abs(item.x - editedX) > 1) {
      throw new Error(`x after reload is ${item.x}, expected ${editedX}`);
    }
  });

  await step('keyboard nudge shortcut', async () => {
    await clickSceneItem(shapeId);
    await blurActive();
    const before = await getItem(shapeId);
    await page.keyboard.press('ArrowRight');
    const afterRight = await until(
      'x to increase by 1 on ArrowRight',
      () => getItem(shapeId),
      (item) => !!item && Math.abs(item.x - (before.x + 1)) < 0.6,
      3000,
    );
    if (Math.abs(afterRight.x - (before.x + 1)) >= 0.6) {
      throw new Error(`ArrowRight x=${afterRight.x}, expected ${before.x + 1}`);
    }
    await page.keyboard.press('Shift+ArrowDown');
    const afterDown = await until(
      'y to increase by 10 on Shift+ArrowDown',
      () => getItem(shapeId),
      (item) => !!item && Math.abs(item.y - (before.y + 10)) < 0.6,
      3000,
    );
    if (Math.abs(afterDown.y - (before.y + 10)) >= 0.6) {
      throw new Error(`Shift+ArrowDown y=${afterDown.y}, expected ${before.y + 10}`);
    }
  });

  await step('Escape clears selection', async () => {
    await clickSceneItem(shapeId);
    const selected = await getSelection();
    if (!selected.includes(shapeId)) throw new Error('Could not select shape before Escape');
    await blurActive();
    await page.keyboard.press('Escape');
    await until('selection to clear on Escape', getSelection, (selection) => selection.length === 0, 3000);
  });

  await step('Mod+D and Delete shortcuts', async () => {
    await clickSceneItem(shapeId);
    await blurActive();
    const before = await getProject();
    const beforeIds = new Set(before.items.map((item) => item.id));
    await page.keyboard.press('Control+d');
    const after = await until(
      'Mod+D to add a duplicated item',
      getProject,
      (project) => project.items.length === before.items.length + 1,
      3000,
    );
    const added = after.items.find((item) => !beforeIds.has(item.id));
    if (!added) throw new Error('Mod+D did not add a new item ID');
    let selection = await getSelection();
    if (!selection.includes(added.id)) {
      // Select the top-most new copy through the stage if the shortcut did not select it.
      await clickSceneItem(added.id);
      selection = await getSelection();
    }
    if (!selection.includes(added.id)) {
      throw new Error(`Could not select shortcut duplicate ${added.id}; selection=${JSON.stringify(selection)}`);
    }
    await blurActive();
    await page.keyboard.press('Delete');
    const removed = await until(
      'Delete to remove selected duplicate',
      getProject,
      (project) => project.items.length === before.items.length && !project.items.some((item) => item.id === added.id),
      3000,
    );
    if (removed.items.some((item) => item.id === added.id)) {
      throw new Error(`Duplicate ${added.id} survived Delete shortcut`);
    }
    if (!removed.items.some((item) => item.id === shapeId)) {
      throw new Error('Delete shortcut removed the original shape');
    }
  });

  await step('Space toggles playback', async () => {
    await blurActive();
    const playing = () => page.evaluate(() => !!(window.SF.timeline && window.SF.timeline.isPlaying));
    const before = await playing();
    if (before) {
      await page.keyboard.press('Space');
      await until('playback to pause before test', playing, (value) => value === false, 2000);
    }
    await blurActive();
    await page.keyboard.press('Space');
    await until('Space to start playback', playing, (value) => value === true, 2000);
    await blurActive();
    await page.keyboard.press('Space');
    await until('Space to pause playback', playing, (value) => value === false, 2000);
  });

  await step('zoom shortcuts minus, plus and fit', async () => {
    await blurActive();
    const readZoom = async () => numericZoom(await page.locator('#sf-zoom-label').innerText());
    const initial = await readZoom();
    if (!Number.isFinite(initial)) throw new Error(`Unreadable zoom label before shortcut test: ${initial}`);
    await page.keyboard.press('-');
    const zoomedOut = await until(
      'zoom to decrease on -',
      readZoom,
      (value) => Number.isFinite(value) && value < initial,
      2500,
    );
    if (!(zoomedOut < initial)) throw new Error(`Zoom did not decrease: ${initial} -> ${zoomedOut}`);
    await blurActive();
    await page.keyboard.press('Shift+Equal');
    const zoomedIn = await until(
      'zoom to increase on +',
      readZoom,
      (value) => Number.isFinite(value) && value > zoomedOut,
      2500,
    );
    if (!(zoomedIn > zoomedOut)) throw new Error(`Zoom did not increase: ${zoomedOut} -> ${zoomedIn}`);
    await blurActive();
    await page.keyboard.press('0');
    const fitted = await until(
      'zoom to return to Fit on 0',
      readZoom,
      (value) => Number.isFinite(value) && Math.abs(value - initial) <= 1,
      2500,
    );
    if (Math.abs(fitted - initial) > 1) {
      throw new Error(`Fit zoom ${fitted} differs from initial ${initial}`);
    }
  });

  await step('no remote requests, console errors or page errors', async () => {
    if (blockedRequests.length) {
      throw new Error(`Blocked remote request(s): ${JSON.stringify(blockedRequests.slice(0, 10))}`);
    }
    if (pageErrors.length) {
      throw new Error(`Page error(s): ${JSON.stringify(pageErrors.slice(0, 5))}`);
    }
    if (consoleErrors.length) {
      throw new Error(`Console error(s): ${JSON.stringify(consoleErrors.slice(0, 5))}`);
    }
  });

  console.log(`edit-check: all ${passedSteps.length} steps passed`);
} catch (error) {
  console.error(`FAIL ${currentStep}: ${error && error.message ? error.message : String(error)}`);
  try {
    console.error(`url: ${editorUrl}`);
  } catch {}
  if (page && !page.isClosed()) {
    try {
      const state = await bootCheckState();
      console.error(`state: ${JSON.stringify(state)}`);
    } catch (stateError) {
      console.error(`state unavailable: ${stateError.message}`);
    }
  }
  if (blockedRequests.length) console.error(`blocked remote requests: ${JSON.stringify(blockedRequests.slice(0, 10))}`);
  if (pageErrors.length) console.error(`page errors: ${JSON.stringify(pageErrors.slice(0, 5))}`);
  if (consoleErrors.length) console.error(`console errors: ${JSON.stringify(consoleErrors.slice(0, 5))}`);
  process.exitCode = 1;
} finally {
  if (context) await context.close().catch(() => {});
  if (browser) await browser.close().catch(() => {});
}
