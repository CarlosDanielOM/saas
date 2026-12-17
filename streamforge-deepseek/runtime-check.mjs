#!/usr/bin/env node
// Compact runtime check for the StreamForge standalone editor (direct or packaged HTML).
// Usage: node streamforge-deepseek/runtime-check.mjs <editor.html>
// Writes no files, starts no server, blocks remote requests and uses one headless Chromium.
// This script is intentionally test-only; it never edits the prototype.

import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { chromium } from '../ops/checks/lib/browser-kit.mjs';

const htmlArg = process.argv[2];
if (!htmlArg || htmlArg === '-h' || htmlArg === '--help') {
  console.error('Usage: node streamforge-deepseek/runtime-check.mjs <editor.html>');
  process.exit(htmlArg ? 0 : 2);
}
const htmlPath = path.resolve(process.cwd(), htmlArg);
if (!fs.existsSync(htmlPath) || !fs.statSync(htmlPath).isFile()) {
  console.error(`runtime-check: editor HTML not found: ${htmlPath}`);
  process.exit(2);
}
const fileUrl = pathToFileURL(htmlPath).href;

const MAIN_ALLOWED = new Set(['file:', 'data:', 'blob:', 'about:']);
const OBS_ALLOWED = new Set(['data:', 'blob:', 'about:']);
const VIEWPORT = { width: 1440, height: 900 };

function errText(error) {
  return String(error?.message || error).replace(/\s+/g, ' ').trim().slice(0, 900);
}

function unique(values, limit = 12) {
  return [...new Set(values)].slice(0, limit);
}

function watchPage(page, record) {
  page.on('pageerror', (error) => {
    record.errors.push(String(error?.message || error).split('\n')[0]);
  });
  page.on('console', (message) => {
    if (message.type() === 'error') record.consoleErrors.push(message.text());
  });
}

async function guardContext(context, allowedSchemes, record) {
  await context.route('**/*', async (route) => {
    const request = route.request();
    let protocol = '';
    try { protocol = new URL(request.url()).protocol; } catch { /* invalid URL */ }
    if (allowedSchemes.has(protocol)) return route.continue().catch(() => {});
    record.blocked.push(`${request.method()} ${request.resourceType()} ${request.url().slice(0, 180)}`);
    return route.abort('blockedbyclient').catch(() => {});
  });
  if (typeof context.routeWebSocket === 'function') {
    await context.routeWebSocket(/.*/, (socket) => {
      record.blocked.push(`WS ${socket.url()}`);
      try { socket.close(); } catch { /* already closed */ }
    }).catch(() => {});
  }
}

async function newPage(browser, record, allowedSchemes) {
  const context = await browser.newContext({
    viewport: VIEWPORT,
    deviceScaleFactor: 1,
    colorScheme: 'dark',
    locale: 'en-US',
    timezoneId: 'UTC',
    serviceWorkers: 'block',
  });
  try {
    await guardContext(context, allowedSchemes, record);
    const page = await context.newPage();
    page.setDefaultTimeout(15000);
    watchPage(page, record);
    return { context, page };
  } catch (error) {
    await context.close().catch(() => {});
    throw error;
  }
}

const results = [];
async function test(name, fn) {
  try {
    const detail = await fn();
    results.push({ name, ok: true, detail });
    console.log(`PASS ${name}${detail ? `: ${detail}` : ''}`);
  } catch (error) {
    const message = errText(error);
    results.push({ name, ok: false, message });
    console.log(`FAIL ${name}: ${message}`);
  }
}

const mainNet = { errors: [], consoleErrors: [], blocked: [] };
const obsNet = { errors: [], consoleErrors: [], blocked: [] };
let fixture = null;
let obsHtml = null;
let obsContext = null;
let fatal = null;
let browser = null;

console.log(`StreamForge runtime check: ${fileUrl}`);
try {
  browser = await chromium.launch({
    headless: true,
    args: ['--no-sandbox'],
    executablePath: process.env.SAAS_CHROMIUM_PATH || undefined,
  });

  const { context, page } = await newPage(browser, mainNet, MAIN_ALLOWED);
  await page.goto(fileUrl, { waitUntil: 'load', timeout: 30000 });
  await page.waitForFunction(
    () => Boolean(window.SF && window.SF.ready && document.documentElement.getAttribute('data-sf-ready') === '1'),
    undefined,
    { timeout: 15000 },
  );

  await test('boot', async () => page.evaluate(() => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    assert(window.SF && typeof window.SF === 'object', 'window.SF missing');
    const modules = ['util', 'schema', 'store', 'bus', 'modules', 'render', 'runtime', 'events', 'timeline', 'stage', 'layers', 'inspector', 'assets', 'templates', 'files', 'shell', 'test'];
    const missing = modules.filter((name) => !SF[name]);
    assert(missing.length === 0, `missing SF modules: ${missing.join(', ')}`);
    for (const fn of ['createState', 'trigger', 'advance', 'renderScene']) assert(typeof SF.runtime[fn] === 'function', `SF.runtime.${fn} missing`);
    for (const fn of ['getTime', 'setTime', 'play', 'pause', 'toggle', 'addKeyframe', 'removeKeyframe']) assert(typeof SF.timeline[fn] === 'function', `SF.timeline.${fn} missing`);
    for (const fn of ['getState', 'reset', 'advance', 'simulate', 'triggerEvent']) assert(typeof SF.events[fn] === 'function', `SF.events.${fn} missing`);
    assert(typeof SF.files.buildOBS === 'function', 'SF.files.buildOBS missing');
    assert(document.documentElement.getAttribute('data-sf-ready') === '1', 'data-sf-ready is not 1');
    assert(document.querySelector('#sf-app') && document.querySelector('#sf-scene'), 'editor DOM missing');
    const project = SF.store.get();
    assert(project && project.meta && project.meta.name === 'Aurora Observatory', `default project not applied (name=${project?.meta?.name})`);
    assert(Array.isArray(project.items) && project.items.length > 0, 'default project has no items');
    const rendered = document.querySelectorAll('#sf-scene [data-sf-item-id]').length;
    assert(rendered > 0, 'default scene rendered no items');
    return `ready; "${project.meta.name}" with ${project.items.length} items (${rendered} rendered); APIs present`;
  }));

  await test('all 4 templates', async () => page.evaluate(async () => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const required = ['aurora-observatory', 'gilded-greenhouse', 'neon-tide', 'lantern-theater'];
    const listed = SF.templates.list();
    assert(Array.isArray(listed), 'SF.templates.list() did not return an array');
    const missing = required.filter((id) => !listed.some((asset) => asset.id === id));
    assert(missing.length === 0, `SF.templates.list() missing: ${missing.join(', ')}`);
    const counts = {};
    for (const id of required) {
      SF.templates.apply(id);
      await frame();
      const project = SF.store.get();
      assert(Array.isArray(project.items) && project.items.length >= 8, `template "${id}" has ${project.items?.length ?? 0} items (<8)`);
      assert(Array.isArray(project.assets?.images) && project.assets.images.length > 0, `template "${id}" has no image assets`);
      assert(project.assets.images.every((asset) => typeof asset.dataUrl === 'string' && asset.dataUrl.startsWith('data:image/')), `template "${id}" has a non-data image asset`);
      const visible = project.items.filter((item) => !item.hidden);
      const ids = [...document.querySelectorAll('#sf-scene [data-sf-item-id]')].map((el) => el.getAttribute('data-sf-item-id'));
      assert(ids.length === visible.length, `template "${id}" rendered ${ids.length} items; expected ${visible.length} visible of ${project.items.length}`);
      const renderedIds = new Set(ids);
      assert(visible.every((item) => renderedIds.has(item.id)), `template "${id}" scene is missing visible item IDs`);
      counts[id] = project.items.length;
    }
    return `applied ${required.join(', ')} (${JSON.stringify(counts)} items)`;
  }));

  await test('timeline add/scrub/play/pause', async () => page.evaluate(async () => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
    SF.timeline.pause();
    const project = SF.store.get();
    const duration = project.timeline.duration;
    let changes = 0;
    let lastTime = null;
    const off = SF.bus.on('time:change', (detail) => { changes += 1; lastTime = detail.time; });
    try {
      const target = Math.min(1234, duration);
      SF.timeline.setTime(target);
      assert(Math.abs(SF.timeline.getTime() - target) <= 0.001, `scrub to ${target} produced ${SF.timeline.getTime()}`);
      assert(changes > 0 && lastTime !== null && Math.abs(lastTime - target) <= 0.001, `time:change missing/incorrect for scrub to ${target}`);
      SF.timeline.setTime(-25);
      assert(SF.timeline.getTime() === 0, `setTime(-25) should clamp to 0, got ${SF.timeline.getTime()}`);
      SF.timeline.setTime(duration + 25);
      assert(Math.abs(SF.timeline.getTime() - duration) <= 0.001, `setTime(duration+25) should clamp to ${duration}, got ${SF.timeline.getTime()}`);

      const item = project.items.find((it) => !it.hidden && !project.timeline.tracks.some((tr) => tr.itemId === it.id && tr.property === 'x'))
        || project.items.find((it) => !it.hidden)
        || project.items[0];
      assert(item, 'timeline test project has no item');
      const existing = SF.store.get().timeline.tracks.find((tr) => tr.itemId === item.id && tr.property === 'x');
      const beforeKeys = existing ? existing.keys.length : 0;
      SF.store.setSelection([item.id]);
      SF.timeline.setTime(0);
      SF.timeline.addKeyframe(item.id, 'x');
      await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      const track = SF.store.get().timeline.tracks.find((tr) => tr.itemId === item.id && tr.property === 'x');
      assert(track && track.keys.length > beforeKeys, `addKeyframe did not add an x key for ${item.id} (before=${beforeKeys}, after=${track?.keys.length ?? 0})`);
      assert(document.querySelector(`#sf-timeline-tracks .sf-track[data-item-id="${item.id}"][data-property="x"]`), `timeline track DOM missing for ${item.id}/x`);

      SF.timeline.setTime(Math.min(200, duration * 0.1));
      const start = SF.timeline.getTime();
      const beforePlay = changes;
      SF.timeline.play();
      assert(SF.timeline.isPlaying === true, 'timeline.play() did not set isPlaying');
      await wait(220);
      const moved = SF.timeline.getTime();
      assert(moved > start + 10, `timeline did not advance while playing (start=${start}, after=${moved})`);
      assert(changes > beforePlay, 'playing emitted no time:change events');
      SF.timeline.pause();
      assert(SF.timeline.isPlaying === false, 'timeline.pause() did not clear isPlaying');
      const pausedAt = SF.timeline.getTime();
      const changesAtPause = changes;
      await wait(140);
      assert(Math.abs(SF.timeline.getTime() - pausedAt) < 0.5, `timeline time moved after pause (${pausedAt} -> ${SF.timeline.getTime()})`);
      assert(changes === changesAtPause, 'time:change emitted while timeline was paused');
      return `keyframe added (${beforeKeys}->${track.keys.length}); scrub/clamp ok; play advanced ${(moved - start).toFixed(1)}ms; pause held ${pausedAt.toFixed(1)}ms`;
    } finally {
      off();
      SF.timeline.pause();
    }
  }));

  await test('linear interpolation (deterministic)', async () => page.evaluate(() => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    const draft = SF.schema.blankProject();
    const item = SF.schema.newItem('shape');
    item.x = 0;
    item.y = 20;
    item.width = 120;
    item.height = 80;
    item.opacity = 0.5;
    item.rotation = 0;
    const track = (property, pairs) => ({
      id: SF.util.uid('trk'),
      itemId: item.id,
      property,
      keys: pairs.map(([time, value]) => ({ id: SF.util.uid('key'), time, value, easing: 'linear' })),
    });
    draft.items = [item];
    draft.timeline.duration = 5000;
    draft.timeline.loop = false;
    draft.timeline.tracks = [
      track('x', [[0, 100], [1000, 500], [2000, 200]]),
      track('opacity', [[0, 0.2], [1000, 0.6]]),
      track('rotation', [[0, 0], [1000, 90]]),
    ];
    const project = SF.schema.normalizeProject(draft);
    const before = JSON.stringify(project);
    const host = document.createElement('div');
    host.hidden = true;
    document.body.appendChild(host);
    try {
      const rt = SF.runtime.createState(project, 0);
      const cases = [
        { t: -100, x: 100, o: 0.2, r: 0 },
        { t: 0, x: 100, o: 0.2, r: 0 },
        { t: 250, x: 200, o: 0.3, r: 22.5 },
        { t: 500, x: 300, o: 0.4, r: 45 },
        { t: 750, x: 400, o: 0.5, r: 67.5 },
        { t: 1000, x: 500, o: 0.6, r: 90 },
        { t: 1250, x: 425, o: 0.6, r: 90 },
        { t: 2000, x: 200, o: 0.6, r: 90 },
        { t: 2500, x: 200, o: 0.6, r: 90 },
      ];
      for (const sample of cases) {
        SF.runtime.renderScene(host, project, sample.t, 0, rt);
        const el = host.querySelector(`[data-sf-item-id="${item.id}"]`);
        assert(el, `no rendered item at t=${sample.t}`);
        const left = parseFloat(el.style.left);
        const opacity = parseFloat(el.style.opacity);
        const match = /rotate\(([-+0-9.eE]+)deg\)/.exec(el.style.transform || '');
        assert(Number.isFinite(left) && Math.abs(left - sample.x) < 1e-3, `x at t=${sample.t}: expected ${sample.x}, got ${JSON.stringify(el.style.left)}`);
        assert(Number.isFinite(opacity) && Math.abs(opacity - sample.o) < 1e-3, `opacity at t=${sample.t}: expected ${sample.o}, got ${JSON.stringify(el.style.opacity)}`);
        assert(match, `transform missing rotate(...deg) at t=${sample.t}: ${JSON.stringify(el.style.transform)}`);
        const rotation = parseFloat(match[1]);
        assert(Math.abs(rotation - sample.r) < 1e-3, `rotation at t=${sample.t}: expected ${sample.r}, got ${match[0]}`);
      }
      assert(JSON.stringify(project) === before, 'renderScene mutated the project during interpolation checks');
      return `exact at ${cases.length} sample times (piecewise x, opacity, rotation); project unchanged`;
    } finally {
      host.remove();
    }
  }));

  await test('sample follow simulation with paused clock', async () => page.evaluate(async () => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    SF.templates.apply('aurora-observatory');
    SF.timeline.pause();
    SF.timeline.setTime(500);
    SF.events.reset();
    SF.store.flush();
    const project = SF.store.get();
    const followEvents = project.events.filter((event) => event.enabled && event.trigger && event.trigger.type === 'follow');
    assert(followEvents.length > 0, 'default template has no enabled follow event');
    const storedBefore = localStorage.getItem('streamforge.v1.project');
    assert(typeof storedBefore === 'string' && storedBefore.length > 0, 'default project was not saved before simulation');
    const projectBefore = JSON.stringify(project);
    let runtimeChanges = 0;
    let projectChanges = 0;
    const offRuntime = SF.bus.on('runtime:change', () => { runtimeChanges += 1; });
    const offProject = SF.bus.on('project:change', () => { projectChanges += 1; });
    try {
      assert(SF.timeline.isPlaying === false, 'timeline is playing before sample follow simulation');
      SF.events.simulate('follow');
      const state = SF.events.getState();
      const fired = Array.isArray(state.fired) ? state.fired : [];
      assert(fired.length > 0, 'simulate("follow") fired no event');
      const firedFollow = project.events.filter((event) => followEvents.some((f) => f.id === event.id) && fired.includes(event.id));
      assert(firedFollow.length > 0, `no follow-triggered event fired (fired=${JSON.stringify(fired)})`);
      const actions = firedFollow.flatMap((event) => event.actions || []);
      const showActions = actions.filter((action) => action.type === 'showFor');
      const variableActions = actions.filter((action) => action.type === 'setVar');
      assert(showActions.length > 0, `sample follow event(s) had no showFor action (actions=${JSON.stringify(actions.map((a) => a.type))})`);
      assert(variableActions.length > 0, 'sample follow event(s) had no setVar action');
      for (const action of showActions) {
        assert(state.overrides[action.itemId] && state.overrides[action.itemId].visible === true, `showFor visible override missing for ${action.itemId}`);
        assert(state.timers.some((timer) => timer.itemId === action.itemId), `showFor timer missing for ${action.itemId}`);
      }
      for (const action of variableActions) {
        if (action.op === 'set') {
          assert(Object.prototype.hasOwnProperty.call(state.vars, action.name) && state.vars[action.name] === action.value, `setVar ${action.name}: expected ${JSON.stringify(action.value)}, got ${JSON.stringify(state.vars[action.name])}`);
        } else {
          assert(Object.prototype.hasOwnProperty.call(state.vars, action.name), `setVar ${action.name} produced no variable`);
        }
      }
      assert(runtimeChanges === 1, `simulate emitted ${runtimeChanges} runtime:change event(s), expected 1`);
      await frame();
      for (const action of showActions) {
        assert(document.querySelector(`#sf-scene [data-sf-item-id="${action.itemId}"]`), `showFor item ${action.itemId} not rendered after follow simulation`);
      }
      assert(SF.timeline.isPlaying === false, 'timeline started playing during simulation');
      assert(Math.abs(SF.timeline.getTime() - 500) < 0.001, `paused clock moved from 500 to ${SF.timeline.getTime()}`);
      assert(projectChanges === 0, `simulation emitted ${projectChanges} project:change event(s)`);
      assert(JSON.stringify(SF.store.get()) === projectBefore, 'simulation mutated project in SF.store');
      assert(localStorage.getItem('streamforge.v1.project') === storedBefore, 'simulation mutated stored project in localStorage');
      return `fired [${firedFollow.map((event) => event.name || event.id).join(', ')}]; showFor + setVar applied; scene rendered; stored project unchanged`;
    } finally {
      offRuntime();
      offProject();
      SF.timeline.pause();
    }
  }));

  await test('repeated showFor', async () => page.evaluate(() => {
    const assert = (condition, message) => { if (!condition) throw new Error(message); };
    const draft = SF.schema.blankProject();
    const item = SF.schema.newItem('shape');
    item.x = 30;
    item.y = 30;
    item.width = 100;
    item.height = 100;
    item.hidden = true;
    const event = SF.schema.newEvent();
    event.name = 'Repeated show';
    event.enabled = true;
    event.trigger = { type: 'manual', minBits: 1 };
    event.conditions = [];
    event.actions = [{ type: 'showFor', itemId: item.id, durationMs: 1000 }];
    draft.items = [item];
    draft.events = [event];
    const project = SF.schema.normalizeProject(draft);
    const before = JSON.stringify(project);
    const rt = SF.runtime.createState(project, 0);
    const host = document.createElement('div');
    host.hidden = true;
    document.body.appendChild(host);
    try {
      const render = (time, now) => SF.runtime.renderScene(host, project, time, now, rt);
      const visible = () => Boolean(host.querySelector(`[data-sf-item-id="${item.id}"]`));
      const visibleOverride = () => rt.overrides[item.id]?.visible;
      render(0, 0);
      assert(!visible(), 'hidden item rendered before first showFor');
      assert(SF.runtime.trigger(project, 'manual', {}, 0, 0, rt).length === 1, 'first showFor trigger did not fire');
      assert(visibleOverride() === true, 'first showFor did not set visible override');
      render(0, 0);
      assert(visible(), 'item not rendered after first showFor');
      assert(SF.runtime.trigger(project, 'manual', {}, 100, 400, rt).length === 1, 'second overlapping showFor trigger did not fire');
      assert(visibleOverride() === true, 'second showFor did not keep visible override');
      render(100, 400);
      assert(visible(), 'item hidden immediately after repeated showFor');
      SF.runtime.advance(project, 100, 1001, rt);
      assert(visibleOverride() === true, `overlapping showFor lost visibility before the last timer expired (visible=${JSON.stringify(visibleOverride())})`);
      render(100, 1001);
      assert(visible(), 'item disappeared before repeated showFor expiry');
      SF.runtime.advance(project, 100, 1401, rt);
      assert(visibleOverride() === undefined, `showFor restore left visible override=${JSON.stringify(visibleOverride())} after expiry`);
      render(100, 1401);
      assert(!visible(), 'hidden item remained rendered after repeated showFor expired');
      assert(SF.runtime.trigger(project, 'manual', {}, 200, 2000, rt).length === 1, 'sequential showFor trigger did not fire');
      render(200, 2000);
      assert(visible(), 'item not rendered after sequential showFor');
      SF.runtime.advance(project, 200, 3001, rt);
      render(200, 3001);
      assert(!visible(), 'item remained visible after sequential showFor expired');
      assert(JSON.stringify(project) === before, 'runtime trigger/advance/renderScene mutated the project');
      return 'overlapping showFor held until last expiry then restored hidden; sequential repeat restored; project unchanged';
    } finally {
      host.remove();
    }
  }));

  await test('custom project + buildOBS', async () => {
    const prepared = await page.evaluate(async () => {
      const assert = (condition, message) => { if (!condition) throw new Error(message); };
      const draft = SF.schema.blankProject();
      draft.meta.name = 'Runtime Check Custom';
      const box = SF.schema.newItem('shape');
      box.name = 'Bits Box';
      box.x = 160;
      box.y = 160;
      box.width = 420;
      box.height = 140;
      box.hidden = true;
      const label = SF.schema.newItem('text');
      label.name = 'Status Label';
      label.x = 160;
      label.y = 360;
      label.width = 600;
      label.height = 80;
      label.text.content = 'idle';
      const setup = SF.schema.newEvent();
      setup.name = 'Arm setup';
      setup.enabled = true;
      setup.trigger = { type: 'follow', minBits: 1 };
      setup.conditions = [];
      setup.actions = [
        { type: 'setVar', name: 'armed', op: 'set', value: 1 },
        { type: 'setVar', name: 'score', op: 'set', value: 2 },
      ];
      const up = SF.schema.newEvent();
      up.name = 'Score up';
      up.enabled = true;
      up.trigger = { type: 'sub', minBits: 1 };
      up.conditions = [];
      up.actions = [{ type: 'setVar', name: 'score', op: 'add', value: 1 }];
      const bits = SF.schema.newEvent();
      bits.name = 'Bits reward';
      bits.enabled = true;
      bits.trigger = { type: 'bits', minBits: 100 };
      bits.conditions = [
        { source: 'variable', key: 'armed', op: 'eq', value: 1 },
        { source: 'variable', key: 'score', op: 'gte', value: 3 },
        { source: 'payload', key: 'amount', op: 'gte', value: 100 },
      ];
      bits.actions = [
        { type: 'setVar', name: 'score', op: 'add', value: 2 },
        { type: 'setVar', name: 'lastGrant', op: 'set', value: 'bits' },
        { type: 'setItem', itemId: label.id, prop: 'text', value: 'BITS OK' },
        { type: 'setItem', itemId: box.id, prop: 'opacity', value: 0.8 },
        { type: 'showFor', itemId: box.id, durationMs: 60000 },
      ];
      draft.items = [box, label];
      draft.events = [setup, up, bits];
      draft.timeline.tracks = [];
      const project = SF.schema.normalizeProject(draft);
      SF.store.replaceProject(project, { label: 'Runtime check custom', source: 'runtime-check', history: false });
      SF.timeline.pause();
      SF.timeline.setTime(0);
      SF.events.reset();
      SF.store.flush();
      const built = SF.files.buildOBS();
      const html = built && typeof built.then === 'function' ? await built : built;
      assert(typeof html === 'string' && html.length > 0, 'SF.files.buildOBS() returned no HTML string');
      return {
        obsHtml: html,
        ids: {
          boxId: box.id,
          labelId: label.id,
          setupEventId: setup.id,
          upEventId: up.id,
          bitsEventId: bits.id,
        },
        expected: { labelText: 'BITS OK', boxOpacity: 0.8 },
      };
    });
    fixture = prepared.ids;
    obsHtml = prepared.obsHtml;
    return `custom project built; buildOBS returned ${obsHtml.length} chars`;
  });

  await test('bits threshold/conditions/actions with custom state', async () => {
    if (!fixture) throw new Error('custom project prerequisite failed');
    const ids = fixture;
    return page.evaluate(async ({ ids, expected }) => {
      const assert = (condition, message) => { if (!condition) throw new Error(message); };
      const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      SF.timeline.pause();
      SF.timeline.setTime(0);
      SF.events.reset();
      SF.store.flush();
      const storedBefore = localStorage.getItem('streamforge.v1.project');
      assert(typeof storedBefore === 'string' && storedBefore.length > 0, 'custom project was not saved before simulation');
      const projectBefore = JSON.stringify(SF.store.get());
      let runtimeChanges = 0;
      let projectChanges = 0;
      const offRuntime = SF.bus.on('runtime:change', () => { runtimeChanges += 1; });
      const offProject = SF.bus.on('project:change', () => { projectChanges += 1; });
      try {
        const input = document.querySelector('#sf-sim-bits');
        assert(input, '#sf-sim-bits input missing');
        const state = () => SF.events.getState();

        input.value = '99';
        SF.events.simulate('bits');
        let current = state();
        assert(current.fired.length === 0, `bits 99 fired below minBits=100: ${JSON.stringify(current.fired)}`);

        input.value = '100';
        SF.events.simulate('bits');
        current = state();
        assert(current.fired.length === 0, `bits 100 fired before custom state conditions were met: ${JSON.stringify(current.fired)}`);

        SF.events.simulate('follow');
        current = state();
        assert(current.fired.includes(ids.setupEventId), `follow setup event did not fire: ${JSON.stringify(current.fired)}`);
        assert(current.vars.armed === 1 && current.vars.score === 2, `follow setup vars wrong: ${JSON.stringify(current.vars)}`);

        SF.events.simulate('bits');
        current = state();
        assert(!current.fired.includes(ids.bitsEventId), 'bits fired with score=2 (condition gte 3 should block)');

        SF.events.simulate('sub');
        current = state();
        assert(current.vars.score === 3, `sub action should make score=3, got ${JSON.stringify(current.vars.score)}`);

        const firedBefore = current.fired.length;
        SF.events.simulate('bits');
        current = state();
        assert(current.fired.length === firedBefore + 1 && current.fired[current.fired.length - 1] === ids.bitsEventId,
          `bits 100 did not fire event ${ids.bitsEventId}: ${JSON.stringify(current.fired)}`);
        assert(current.vars.score === 5 && current.vars.lastGrant === 'bits', `bits actions produced wrong vars: ${JSON.stringify(current.vars)}`);
        assert(current.overrides[ids.labelId]?.text === expected.labelText, `label text override wrong: ${JSON.stringify(current.overrides[ids.labelId])}`);
        assert(Math.abs((current.overrides[ids.boxId]?.opacity ?? NaN) - expected.boxOpacity) < 1e-9, `box opacity override wrong: ${JSON.stringify(current.overrides[ids.boxId])}`);
        assert(current.overrides[ids.boxId]?.visible === true, 'showFor did not set box visible override');
        assert(current.timers.some((timer) => timer.itemId === ids.boxId), 'showFor timer missing after bits reward');
        assert(runtimeChanges === 6, `6 simulations emitted ${runtimeChanges} runtime:change event(s)`);

        await frame();
        const labelEl = document.querySelector(`#sf-scene [data-sf-item-id="${ids.labelId}"]`);
        assert(labelEl, 'label item not rendered in editor scene');
        assert(labelEl.textContent.trim() === expected.labelText, `editor label text expected "${expected.labelText}", got "${labelEl.textContent.trim()}"`);
        const boxEl = document.querySelector(`#sf-scene [data-sf-item-id="${ids.boxId}"]`);
        assert(boxEl, 'bits reward box not rendered in editor scene');
        const opacity = parseFloat(boxEl.style.opacity || getComputedStyle(boxEl).opacity);
        assert(Math.abs(opacity - expected.boxOpacity) < 0.01, `editor box opacity expected ${expected.boxOpacity}, got ${boxEl.style.opacity}`);

        assert(projectChanges === 0, `simulations emitted ${projectChanges} project:change event(s)`);
        assert(JSON.stringify(SF.store.get()) === projectBefore, 'bits simulation mutated project in SF.store');
        assert(localStorage.getItem('streamforge.v1.project') === storedBefore, 'bits simulation mutated stored project in localStorage');
        return 'bits 99 blocked; pre-state bits blocked; follow+sub reached custom state; bits 100 applied actions/showFor; scene matches; stored project unchanged';
      } finally {
        offRuntime();
        offProject();
      }
    }, { ids, expected: { labelText: 'BITS OK', boxOpacity: 0.8 } });
  });

  await test('OBS export runtime in isolated page', async () => {
    if (!obsHtml || !fixture) throw new Error('custom project / buildOBS prerequisite failed');
    const isolated = await newPage(browser, obsNet, OBS_ALLOWED);
    obsContext = isolated.context;
    const obsPage = isolated.page;
    try {
      await obsPage.setContent(obsHtml, { waitUntil: 'load', timeout: 15000 });
      await obsPage.waitForFunction(
        () => Boolean(window.__SF_OBS__ && typeof window.__SF_OBS__.trigger === 'function' && document.querySelector('#sf-obs-stage')),
        undefined,
        { timeout: 15000 },
      );
      const result = await obsPage.evaluate(async ({ ids, expected }) => {
        const assert = (condition, message) => { if (!condition) throw new Error(message); };
        const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        const api = window.__SF_OBS__;
        assert(api && typeof api.trigger === 'function' && typeof api.now === 'function', '__SF_OBS__ API missing');
        assert(api.project && api.project.meta && api.project.meta.name === 'Runtime Check Custom', `OBS project name wrong: ${api.project?.meta?.name}`);
        const itemEl = (id) => document.querySelector(`#sf-obs-stage [data-sf-item-id="${id}"]`);
        const text = () => { const el = itemEl(ids.labelId); return el ? el.textContent.trim() : null; };
        const box = () => itemEl(ids.boxId);
        const boxOpacity = () => {
          const el = box();
          return el ? parseFloat(el.style.opacity || getComputedStyle(el).opacity) : null;
        };
        await frame();
        assert(text() === 'idle', `OBS initial label expected "idle", got ${JSON.stringify(text())}`);
        assert(!box(), 'OBS rendered hidden reward box before trigger');
        api.trigger('bits', { user: 'Viewer', amount: 99 });
        await frame();
        assert(text() === 'idle' && !box(), 'OBS fired bits 99 below threshold');
        api.trigger('bits', { user: 'Viewer', amount: 100 });
        await frame();
        assert(text() === 'idle' && !box(), 'OBS fired bits 100 before custom state conditions were met');
        api.trigger('follow', { user: 'Viewer' });
        api.trigger('sub', { user: 'Viewer', tier: '1000', months: 1 });
        await frame();
        assert(text() === 'idle' && !box(), 'OBS setup follow/sub triggers changed reward visibility early');
        const firedReturn = api.trigger('bits', { user: 'Viewer', amount: 100 });
        await frame();
        assert(text() === expected.labelText, `OBS label expected "${expected.labelText}", got ${JSON.stringify(text())}`);
        assert(box(), 'OBS reward box not rendered after bits trigger');
        const opacity = boxOpacity();
        assert(Math.abs(opacity - expected.boxOpacity) < 0.01, `OBS box opacity expected ${expected.boxOpacity}, got ${JSON.stringify(opacity)}`);
        if (Array.isArray(firedReturn)) {
          assert(firedReturn.includes(ids.bitsEventId), `OBS trigger() returned ${JSON.stringify(firedReturn)}, missing ${ids.bitsEventId}`);
        }
        assert(typeof api.now() === 'number' && Number.isFinite(api.now()), 'OBS now() did not return a finite number');
        return { text: text(), opacity, fired: Array.isArray(firedReturn) ? firedReturn : null };
      }, { ids: fixture, expected: { labelText: 'BITS OK', boxOpacity: 0.8 } });
      return `same bits trigger produced label "${result.text}" and opacity ${result.opacity} in isolated OBS page${result.fired ? ` (fired ${result.fired.join(', ')})` : ''}`;
    } finally {
      await obsContext.close().catch(() => {});
      obsContext = null;
    }
  });
} catch (error) {
  fatal = errText(error);
} finally {
  if (obsContext) await obsContext.close().catch(() => {});
  if (browser) await browser.close().catch(() => {});
}

const extraFailures = [];
if (fatal) extraFailures.push(`fatal: ${fatal}`);
for (const [label, record] of [['editor', mainNet], ['OBS', obsNet]]) {
  if (record.errors.length) extraFailures.push(`${label} page errors: ${unique(record.errors).join(' | ')}`);
  if (record.blocked.length) extraFailures.push(`${label} blocked remote requests: ${unique(record.blocked).join(' | ')}`);
}

const failed = results.filter((entry) => !entry.ok);
const totalFailures = failed.length + extraFailures.length;
if (failed.length) {
  console.log('Failures:');
  for (const entry of failed) console.log(`  - ${entry.name}: ${entry.message}`);
}
if (extraFailures.length) {
  console.log('Runtime failures:');
  for (const message of extraFailures) console.log(`  - ${message}`);
}
for (const [label, record] of [['editor', mainNet], ['OBS', obsNet]]) {
  if (record.consoleErrors.length) console.log(`${label} console errors: ${unique(record.consoleErrors).join(' | ')}`);
}
console.log(`Result: ${results.length - failed.length}/${results.length} checks passed, ${totalFailures} failure(s)`);
console.log(totalFailures === 0 ? 'RESULT: PASS' : 'RESULT: FAIL');
process.exitCode = totalFailures === 0 ? 0 : 1;
