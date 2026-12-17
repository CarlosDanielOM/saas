#!/usr/bin/env node
// Focused regression checks for confirmed StreamForge review defects. Usage: node regression-check.mjs <editor.html>
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';
const arg = process.argv[2];
if (!arg || arg === '-h' || arg === '--help') { console.error('Usage: node streamforge-deepseek/regression-check.mjs <path-to-editor.html>'); process.exit(arg ? 0 : 2); }
const htmlPath = path.resolve(process.cwd(), arg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) { console.error(`Not a local HTML file: ${htmlPath}`); process.exit(2); }
const editorUrl = pathToFileURL(htmlPath).href;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
let browser = null, page = null, currentStep = 'startup';
const blocked = [], pageErrors = [], consoleErrors = [];
const getProject = () => page.evaluate(() => window.SF.test.getProject());
const getEventState = (eventId) => page.evaluate((id) => {
  const project = window.SF.store.get();
  const cond = project.events.find((entry) => entry.id === id)?.conditions?.[0];
  return { source: cond?.source, key: cond?.key, itemIds: project.items.map((item) => item.id) };
}, eventId);
const getKeyState = (itemId, keyId) => page.evaluate(({ itemId, keyId }) => {
  const project = window.SF.store.get(), item = project.items.find((entry) => entry.id === itemId);
  const key = project.timeline.tracks.flatMap((track) => track.keys).find((entry) => entry.id === keyId) || null;
  return { itemExists: !!item, x: item?.x, keyExists: !!key, keyTime: key?.time };
}, { itemId, keyId });
const waitFrames = (count = 2) => page.evaluate((total) => new Promise((resolve) => {
  let remaining = Math.max(1, Number(total) || 1);
  const next = () => { remaining -= 1; if (remaining <= 0) resolve(); else requestAnimationFrame(next); };
  requestAnimationFrame(next);
}), count);
const getKeyDomState = (keyId) => page.evaluate((id) => {
  const el = Array.from(document.querySelectorAll('.sf-key')).find((node) => node.getAttribute('data-key-id') === id) || null;
  if (!el) return null;
  const rect = el.getBoundingClientRect();
  return {
    styleLeft: el.style.left,
    left: Number.parseFloat(el.style.left),
    rect: { x: rect.x, y: rect.y, width: rect.width, height: rect.height }
  };
}, keyId);
const getStageItemDomState = (itemId) => page.evaluate((id) => {
  const el = Array.from(document.querySelectorAll('#sf-scene [data-sf-item-id]')).find((node) => node.getAttribute('data-sf-item-id') === id) || null;
  if (!el) return null;
  const rect = el.getBoundingClientRect();
  return {
    styleLeft: el.style.left,
    styleTop: el.style.top,
    left: Number.parseFloat(el.style.left),
    top: Number.parseFloat(el.style.top),
    rect: { x: rect.x, y: rect.y, width: rect.width, height: rect.height }
  };
}, itemId);
async function waitReady() {
  await page.waitForFunction(() => !!(window.SF && document.documentElement.dataset.sfReady === '1'), null, { timeout: 15000 });
  await page.evaluate(async () => { if (window.SF && window.SF.ready) await window.SF.ready; });
  await page.locator('#sf-app').waitFor({ state: 'visible', timeout: 5000 });
}
async function reset({ reload = false } = {}) {
  await page.evaluate(() => window.SF.test.reset());
  if (reload) { await page.reload({ waitUntil: 'load', timeout: 20000 }); await waitReady(); }
}
async function clickTab(name) {
  await page.locator(`#sf-right-tabs [data-sf-tab="${name}"]`).first().click();
  await page.locator(`#sf-tab-panel-${name}`).waitFor({ state: 'visible', timeout: 4000 });
}
async function changeCondition(eventId, field, value) {
  const control = page.locator(`#sf-event-editor [data-ev-scope="condition"][data-ev-index="0"][data-ev-field="${field}"]`).first();
  await control.waitFor({ state: 'visible', timeout: 4000 }); await control.selectOption(value);
  await page.waitForFunction(({ id, field, value }) => window.SF.store.get().events.find((entry) => entry.id === id)?.conditions?.[0]?.[field] === value,
    { id: eventId, field, value }, { timeout: 4000 });
}
async function step(name, fn) {
  currentStep = name; await fn(); assert.deepEqual(pageErrors, [], `${name}: page errors`); console.log(`PASS ${name}`);
}
try {
  browser = await chromium.launch({ headless: true, args: ['--no-sandbox'], executablePath: process.env.SAAS_CHROMIUM_PATH || undefined });
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
  await context.route('**/*', (route) => {
    const url = route.request().url();
    if (/^(?:file:|data:|blob:|about:)/i.test(url)) return route.continue();
    blocked.push(url); return route.abort();
  });
  page = await context.newPage();
  page.on('pageerror', (error) => pageErrors.push(String(error && error.message || error)));
  page.on('console', (message) => { if (message.type() === 'error') consoleErrors.push(message.text()); });
  await page.goto(editorUrl, { waitUntil: 'load', timeout: 20000 }); await waitReady();
  await step('duplicate built-in event via UI keeps nested IDs unique', async () => {
    await reset(); await clickTab('events');
    const before = await getProject(), source = before.events[0];
    assert.ok(source && source.conditions?.length && source.actions?.length, 'default event lacks nested conditions/actions');
    await page.locator(`.sf-event-row[data-event-id="${source.id}"] [data-event-action="duplicate"]`).click();
    await page.waitForFunction((count) => window.SF.store.get().events.length === count, before.events.length + 1, { timeout: 4000 });
    const after = await getProject(), copy = after.events.find((entry) => !before.events.some((old) => old.id === entry.id));
    assert.ok(copy, 'duplicate button did not add a new event');
    assert.equal(copy.conditions.length, source.conditions.length, 'duplicate lost conditions');
    assert.equal(copy.actions.length, source.actions.length, 'duplicate lost actions');
    const ids = after.events.flatMap((ev) => [ev.id, ...(ev.conditions || []).map((item) => item.id), ...(ev.actions || []).map((item) => item.id)]);
    assert.ok(ids.every((id) => typeof id === 'string' && id.length > 0), 'event nested ID missing');
    assert.equal(new Set(ids).size, ids.length, `duplicated event reused an ID: ${ids.join(', ')}`);
  });
  await step('payload condition switches to itemText/itemVisible with valid editable layer dropdown', async () => {
    await reset(); await clickTab('events');
    const eventId = await page.locator('.sf-event-row').first().getAttribute('data-event-id');
    let state = await getEventState(eventId);
    assert.equal(state.source, 'payload', `expected built-in payload condition, got ${state.source}`);
    await changeCondition(eventId, 'source', 'itemText'); state = await getEventState(eventId);
    assert.ok(state.itemIds.includes(state.key) && state.key !== 'user', `itemText key is not a real item ID: ${JSON.stringify(state.key)}`);
    const keyControl = page.locator('#sf-event-editor [data-ev-scope="condition"][data-ev-index="0"][data-ev-field="key"]').first();
    await keyControl.waitFor({ state: 'visible', timeout: 4000 });
    assert.equal(await keyControl.inputValue(), state.key, 'layer dropdown does not show condition item key');
    await changeCondition(eventId, 'key', state.itemIds.find((id) => id !== state.key));
    await changeCondition(eventId, 'source', 'itemVisible'); state = await getEventState(eventId);
    assert.ok(state.itemIds.includes(state.key), `itemVisible key is not a real item ID: ${JSON.stringify(state.key)}`);
    assert.equal(await keyControl.inputValue(), state.key, 'itemVisible layer dropdown lost item key');
    const otherItem = state.itemIds.find((id) => id !== state.key);
    await changeCondition(eventId, 'key', otherItem); state = await getEventState(eventId);
    assert.equal(state.key, otherItem, 'editing layer dropdown did not update itemVisible condition key');
  });
  await step('default image layers store assetId without duplicated src', async () => {
    await reset();
    const project = await getProject(), assetIds = new Set(project.assets.images.map((asset) => asset.id));
    const images = project.items.filter((item) => item.type === 'image');
    assert.ok(images.length > 0, 'default project has no image layers');
    for (const item of images) {
      assert.ok(item.image && assetIds.has(item.image.assetId), `image layer ${item.id} has invalid assetId ${JSON.stringify(item.image?.assetId)}`);
      assert.ok(!item.image.src, `image layer ${item.id} duplicates inline src (${String(item.image.src).slice(0, 48)}...)`);
    }
  });
  await step('timeline key ArrowRight moves key not layer, Delete removes key not layer', async () => {
    await reset();
    const setup = await page.evaluate(() => {
      const sf = window.SF, project = sf.store.get();
      const track = project.timeline.tracks.find((entry) => entry.keys.some((key) => key.time < project.timeline.duration - 100));
      if (!track) throw new Error('default project has no editable keyframe track');
      const key = track.keys.slice().sort((a, b) => a.time - b.time).find((entry) => entry.time < project.timeline.duration - 100);
      const item = project.items.find((entry) => entry.id === track.itemId);
      sf.store.setSelection([track.itemId], 'replace');
      return { itemId: track.itemId, keyId: key.id, keyTime: key.time, x: item.x };
    });
    const key = page.locator(`.sf-key[data-key-id="${setup.keyId}"]`).first();
    await key.waitFor({ state: 'visible', timeout: 4000 });
    await key.focus(); await page.keyboard.press('ArrowRight');
    let state = await getKeyState(setup.itemId, setup.keyId);
    assert.ok(state.keyTime > setup.keyTime, `ArrowRight did not advance key time (${setup.keyTime} -> ${state.keyTime})`);
    assert.equal(state.x, setup.x, `ArrowRight nudged layer x (${setup.x} -> ${state.x}) instead of only key`);
    await key.focus(); await page.keyboard.press('Delete'); state = await getKeyState(setup.itemId, setup.keyId);
    assert.equal(state.keyExists, false, `Delete did not remove focused key ${setup.keyId}`);
    assert.equal(state.itemExists, true, `Delete removed layer ${setup.itemId} instead of only its key`);
  });
  await step('key drag with >600ms pause previews in DOM only then Escape restores preview and project', async () => {
    await reset();
    await waitFrames(2);
    const setup = await page.evaluate(() => {
      const sf = window.SF, project = sf.store.get();
      const track = project.timeline.tracks.find((entry) => entry.keys.some((key) => key.time > 0 && key.time < project.timeline.duration - 5000));
      if (!track) throw new Error('default project has no draggable keyframe track');
      const key = track.keys.slice().sort((a, b) => a.time - b.time).find((entry) => entry.time > 0 && entry.time < project.timeline.duration - 5000);
      sf.store.setSelection([track.itemId], 'replace');
      return { itemId: track.itemId, keyId: key.id, keyTime: key.time, project: sf.test.getProject(), canUndo: sf.store.canUndo(), canRedo: sf.store.canRedo() };
    });
    const key = page.locator(`.sf-key[data-key-id="${setup.keyId}"]`).first();
    await key.waitFor({ state: 'visible', timeout: 4000 });
    await waitFrames(1);
    const beforeDom = await getKeyDomState(setup.keyId);
    assert.ok(beforeDom && Number.isFinite(beforeDom.left), `key ${setup.keyId} has no DOM position`);
    assert.ok(beforeDom.rect.width > 0 && beforeDom.rect.height > 0, `key ${setup.keyId} has no rendered box`);
    const box = await key.boundingBox();
    assert.ok(box && box.width > 0 && box.height > 0, `key ${setup.keyId} has no pointer box`);
    const x = box.x + box.width / 2, y = box.y + box.height / 2;
    await page.mouse.move(x, y); await page.mouse.down();
    try {
      await page.mouse.move(x + 70, y, { steps: 8 });
      await waitFrames(1);
      const preview = await getKeyDomState(setup.keyId);
      assert.ok(preview, `key ${setup.keyId} disappeared during drag preview`);
      assert.ok(preview.left > beforeDom.left + 0.5, `key drag did not move preview DOM left (${beforeDom.left} -> ${preview.left})`);
      assert.ok(preview.rect.x > beforeDom.rect.x + 0.5, `key drag did not move rendered key box (${beforeDom.rect.x} -> ${preview.rect.x})`);
      assert.equal((await getKeyState(setup.itemId, setup.keyId)).keyTime, setup.keyTime, 'key drag wrote model key time during pointermove');
      assert.equal(JSON.stringify(await getProject()), JSON.stringify(setup.project), 'key drag changed store project during pointermove');
      await sleep(700);
      const paused = await getKeyDomState(setup.keyId);
      assert.ok(paused && Math.abs(paused.left - preview.left) < 0.01, `key drag preview did not persist across >600ms pause (${preview.left} -> ${paused?.left})`);
      assert.equal((await getKeyState(setup.itemId, setup.keyId)).keyTime, setup.keyTime, 'key drag wrote model key time during pause');
      assert.equal(JSON.stringify(await getProject()), JSON.stringify(setup.project), 'key drag changed store project during pause');
      await page.mouse.move(x + 130, y, { steps: 6 });
      await waitFrames(1);
      const further = await getKeyDomState(setup.keyId);
      assert.ok(further && further.left > preview.left + 0.5, `key drag preview did not advance after pause (${preview.left} -> ${further?.left})`);
      assert.equal((await getKeyState(setup.itemId, setup.keyId)).keyTime, setup.keyTime, 'key drag wrote model key time on later pointermove');
      assert.equal(JSON.stringify(await getProject()), JSON.stringify(setup.project), 'key drag changed store project on later pointermove');
      await page.keyboard.press('Escape');
    } finally { await page.mouse.up().catch(() => {}); }
    await waitFrames(1);
    const after = await getProject(), afterKey = await getKeyState(setup.itemId, setup.keyId), afterDom = await getKeyDomState(setup.keyId);
    assert.ok(afterDom, `key ${setup.keyId} missing after Escape`);
    assert.ok(Math.abs(afterDom.left - beforeDom.left) < 0.01, `Escape did not restore key DOM left (${beforeDom.left} -> ${afterDom.left})`);
    assert.ok(Math.abs(afterDom.rect.x - beforeDom.rect.x) <= 0.5 && Math.abs(afterDom.rect.y - beforeDom.rect.y) <= 0.5,
      `Escape did not restore rendered key box (${beforeDom.rect.x},${beforeDom.rect.y} -> ${afterDom.rect.x},${afterDom.rect.y})`);
    assert.equal(afterKey.keyTime, setup.keyTime, `Escape left model key time changed (${setup.keyTime} -> ${afterKey.keyTime})`);
    if (JSON.stringify(after) !== JSON.stringify(setup.project)) throw new Error(`Escape after key drag+pause left project changed (key time ${setup.keyTime} -> ${afterKey.keyTime})`);
    const afterHistory = await page.evaluate(() => ({ canUndo: window.SF.store.canUndo(), canRedo: window.SF.store.canRedo() }));
    assert.equal(afterHistory.canUndo, setup.canUndo, 'Escape after key drag changed undo availability');
    assert.equal(afterHistory.canRedo, setup.canRedo, 'Escape after key drag changed redo availability');
  });
  await step('Space+pan scrolls viewport without starting playback', async () => {
    await reset();
    for (let i = 0; i < 4; i += 1) await page.locator('#sf-zoom-in').click();
    await page.evaluate(() => document.activeElement && document.activeElement.blur());
    const box = await page.locator('#sf-stage-viewport').boundingBox();
    assert.ok(box && box.width > 0 && box.height > 0, 'stage viewport has no box');
    const read = () => page.evaluate(() => {
      const el = document.getElementById('sf-stage-viewport');
      return { playing: !!window.SF.timeline.isPlaying, time: window.SF.timeline.getTime(), left: el.scrollLeft, top: el.scrollTop };
    });
    const before = await read();
    assert.equal(before.playing, false, 'timeline was already playing before Space+pan');
    const startX = box.x + box.width / 2, startY = box.y + box.height / 2;
    await page.keyboard.down('Space');
    try {
      await page.mouse.move(startX, startY); await page.mouse.down();
      await page.mouse.move(startX - 80, startY - 50, { steps: 8 }); await sleep(120);
      const during = await read();
      assert.equal(during.playing, false, `Space+drag pan started playback (time ${before.time}->${during.time})`);
      await page.mouse.up(); await page.keyboard.up('Space');
    } finally { await page.mouse.up().catch(() => {}); await page.keyboard.up('Space').catch(() => {}); }
    const after = await read();
    assert.equal(after.playing, false, 'Space+pan left playback running');
    assert.ok(after.left > before.left || after.top > before.top, `Space+drag did not pan viewport (${before.left},${before.top} -> ${after.left},${after.top})`);
    assert.equal(after.time, before.time, `Space+pan advanced timeline (${before.time} -> ${after.time})`);
  });
  await step('cancelled stage drag previews in DOM only then Escape restores DOM, project, undo and redo', async () => {
    await reset({ reload: true });
    await waitFrames(2);
    await page.locator('#sf-zoom-fit').click();
    await waitFrames(2);
    const setup = await page.evaluate(() => {
      const sf = window.SF, project = sf.store.get();
      const center = { x: 960, y: 540 };
      const candidates = project.items.filter((entry) => entry && !entry.hidden && !entry.locked &&
        Number.isFinite(entry.x) && Number.isFinite(entry.y) && Number.isFinite(entry.width) && Number.isFinite(entry.height));
      let item = null;
      for (let i = candidates.length - 1; i >= 0; i -= 1) {
        const candidate = candidates[i];
        if (center.x >= candidate.x && center.x <= candidate.x + candidate.width &&
            center.y >= candidate.y && center.y <= candidate.y + candidate.height) { item = candidate; break; }
      }
      if (!item) item = candidates.find((entry) => entry.id === 'itm_aurora_title') ||
        candidates.find((entry) => entry.id === 'itm_aurora_subtitle') || candidates[0];
      if (!item) throw new Error('default project has no visible unlocked layer');
      sf.store.setSelection([item.id], 'replace'); const x0 = item.x;
      sf.store.update('History A', (draft) => { draft.items.find((entry) => entry.id === item.id).x += 10; });
      sf.store.update('History B', (draft) => { draft.items.find((entry) => entry.id === item.id).x += 10; }); sf.store.undo();
      return { id: item.id, x0, xA: sf.store.get().items.find((entry) => entry.id === item.id).x, canUndo: sf.store.canUndo(), canRedo: sf.store.canRedo(), project: sf.test.getProject() };
    });
    assert.ok(setup.canUndo && setup.canRedo, 'history setup did not leave undo and redo available');
    await waitFrames(2);
    const item = page.locator(`#sf-scene [data-sf-item-id="${setup.id}"]`).first();
    await item.waitFor({ state: 'attached', timeout: 4000 });
    const beforeDom = await getStageItemDomState(setup.id);
    assert.ok(beforeDom && Number.isFinite(beforeDom.left) && Number.isFinite(beforeDom.top), `stage item ${setup.id} has no DOM position`);
    const box1 = await item.boundingBox();
    await waitFrames(1);
    const box2 = await item.boundingBox();
    assert.ok(box1 && box1.width > 0 && box1.height > 0, `stage item ${setup.id} has no box`);
    assert.ok(box2 && Math.abs(box2.x - box1.x) <= 0.5 && Math.abs(box2.y - box1.y) <= 0.5 && Math.abs(box2.width - box1.width) <= 0.5 && Math.abs(box2.height - box1.height) <= 0.5,
      `stage item ${setup.id} geometry is not stable before drag`);
    const stageBox = await page.locator('#sf-stage-viewport').boundingBox();
    assert.ok(stageBox && stageBox.width > 0 && stageBox.height > 0, 'stage viewport has no box');
    const x = box2.x + box2.width / 2, y = box2.y + box2.height / 2;
    assert.ok(x > stageBox.x && x < stageBox.x + stageBox.width && y > stageBox.y && y < stageBox.y + stageBox.height,
      `stage item ${setup.id} center (${x},${y}) is outside the visible viewport`);
    await page.mouse.move(x, y); await page.mouse.down();
    try {
      await page.mouse.move(x + 40, y + 30, { steps: 8 });
      await waitFrames(1);
      const previewDom = await getStageItemDomState(setup.id);
      assert.ok(previewDom, `stage item ${setup.id} disappeared during drag preview`);
      assert.ok(Math.abs(previewDom.left - beforeDom.left) > 0.5 || Math.abs(previewDom.top - beforeDom.top) > 0.5,
        `stage drag did not move preview DOM position (${beforeDom.left},${beforeDom.top} -> ${previewDom.left},${previewDom.top})`);
      assert.ok(Math.abs(previewDom.rect.x - beforeDom.rect.x) > 0.5 || Math.abs(previewDom.rect.y - beforeDom.rect.y) > 0.5,
        `stage drag did not move rendered layer box (${beforeDom.rect.x},${beforeDom.rect.y} -> ${previewDom.rect.x},${previewDom.rect.y})`);
      const mid = await page.evaluate((id) => {
        const sf = window.SF, item = sf.store.get().items.find((entry) => entry.id === id);
        return { project: sf.test.getProject(), x: item?.x, canUndo: sf.store.canUndo(), canRedo: sf.store.canRedo() };
      }, setup.id);
      assert.equal(mid.x, setup.xA, `stage drag wrote model x during pointermove (${setup.xA} -> ${mid.x})`);
      if (JSON.stringify(mid.project) !== JSON.stringify(setup.project)) throw new Error('stage drag changed store project during pointermove');
      assert.equal(mid.canUndo, true, 'stage drag preview altered undo availability mid-gesture');
      assert.equal(mid.canRedo, true, 'stage drag preview altered redo availability mid-gesture');
      await page.keyboard.press('Escape');
    } finally { await page.mouse.up().catch(() => {}); }
    await waitFrames(1);
    const afterDom = await getStageItemDomState(setup.id);
    assert.ok(afterDom, `stage item ${setup.id} missing after Escape`);
    assert.ok(Math.abs(afterDom.left - beforeDom.left) <= 0.01 && Math.abs(afterDom.top - beforeDom.top) <= 0.01,
      `Escape did not restore stage DOM position (${beforeDom.left},${beforeDom.top} -> ${afterDom.left},${afterDom.top})`);
    assert.ok(Math.abs(afterDom.rect.x - beforeDom.rect.x) <= 0.5 && Math.abs(afterDom.rect.y - beforeDom.rect.y) <= 0.5,
      `Escape did not restore rendered layer box (${beforeDom.rect.x},${beforeDom.rect.y} -> ${afterDom.rect.x},${afterDom.rect.y})`);
    const after = await page.evaluate(() => ({ project: window.SF.test.getProject(), canUndo: window.SF.store.canUndo(), canRedo: window.SF.store.canRedo() }));
    if (JSON.stringify(after.project) !== JSON.stringify(setup.project)) throw new Error('cancelled stage drag did not restore the pre-drag project');
    assert.equal(after.canUndo, true, 'cancelled stage drag lost undo history');
    assert.equal(after.canRedo, true, 'cancelled stage drag lost redo history');
    const history = await page.evaluate((id) => {
      const sf = window.SF, xOf = () => sf.store.get().items.find((entry) => entry.id === id).x;
      sf.store.undo(); const xUndo = xOf(); sf.store.redo(); const xRedoA = xOf(); sf.store.redo(); const xRedoB = xOf();
      return { xUndo, xRedoA, xRedoB };
    }, setup.id);
    assert.equal(history.xUndo, setup.x0, `undo after cancel went to ${history.xUndo}, expected ${setup.x0}`);
    assert.equal(history.xRedoA, setup.xA, `first redo after cancel went to ${history.xRedoA}, expected ${setup.xA}`);
    assert.equal(history.xRedoB, setup.xA + 10, `second redo after cancel went to ${history.xRedoB}, expected ${setup.xA + 10}`);
  });
  assert.deepEqual(blocked, [], `blocked remote requests: ${JSON.stringify(blocked.slice(0, 10))}`);
  assert.deepEqual(pageErrors, [], `page errors: ${JSON.stringify(pageErrors.slice(0, 5))}`);
  assert.deepEqual(consoleErrors, [], `console errors: ${JSON.stringify(consoleErrors.slice(0, 5))}`);
  console.log('regression-check: all checks passed');
} catch (error) {
  console.error(`FAIL ${currentStep}: ${error && error.message ? error.message : String(error)}`);
  if (blocked.length) console.error(`blocked remote requests: ${JSON.stringify(blocked.slice(0, 10))}`);
  if (pageErrors.length) console.error(`page errors: ${JSON.stringify(pageErrors.slice(0, 5))}`);
  if (consoleErrors.length) console.error(`console errors: ${JSON.stringify(consoleErrors.slice(0, 5))}`);
  process.exitCode = 1;
} finally { if (browser) await browser.close().catch(() => {}); }
