// Offline check of Luna de Bits' clock and goal logic, with no browser: runs js.txt against a tiny stand-in page and a
// virtual 60 Hz display. Reports how many frames the widget asks for in each state (hidden must be 0, quiet ~30/s,
// cheers ~60/s) and repeats the goal/celebration rules of checks.mjs. It can't see pixels: checks.mjs and a real
// Chromium run cover rendering.
//   node marketing/widgets/luna-de-bits/preview/pacing.mjs
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const dir = new URL('../', import.meta.url);
const source = readFileSync(new URL('js.txt', dir), 'utf8');
const html = readFileSync(new URL('html.txt', dir), 'utf8');
const fieldDefs = JSON.parse(readFileSync(new URL('fields.txt', dir), 'utf8'));
const VSYNC = 1000 / 60;
let failures = 0;
const ok = (cond, label, extra = '') => { console.log((cond ? 'PASS ' : 'FAIL ') + label + (extra ? '  ' + extra : '')); if (!cond) failures++; };

function run({ mode = 'live', width = 700, height = 90, fields: fieldPatch = {} } = {}) {
  // ---- virtual clock ----
  let now = 0, seq = 0;
  const timers = new Map(), rafs = new Map();
  const errors = [];
  const counters = { raf: 0, workFrames: 0, styleWrites: 0, canvasOps: 0, starWrites: 0 };
  let dirty = false;
  const guard = (fn, ...args) => { try { fn(...args); } catch (error) { errors.push(String(error && error.stack || error)); } };

  // ---- stand-in page ----
  const styleOf = owner => new Proxy({ setProperty(k, v) { this[k] = v; } }, {
    set(target, key, value) {
      target[key] = value;
      if (owner.counted) { counters.styleWrites++; dirty = true; if (owner.id === 'starFront' || owner.id === 'starBack') counters.starWrites++; }
      return true;
    }
  });
  class Ctx {
    constructor() { this._fill = '#000000'; return new Proxy(this, { get: (t, k) => k in t || typeof k === 'symbol' ? t[k] : (...a) => { counters.canvasOps++; dirty = true; return k.startsWith('create') ? { addColorStop() {} } : undefined; } }); }
    get fillStyle() { return this._fill; }
    set fillStyle(v) { const m = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(String(v)); if (m) this._fill = '#' + (m[1].length === 3 ? [...m[1]].map(c => c + c).join('') : m[1]).toLowerCase(); }
    createConicGradient() { return { addColorStop() {} }; }
  }
  class El {
    constructor(tag, id = '') {
      this.tagName = tag.toUpperCase(); this.id = id; this.dataset = {}; this.nodes = []; this.parentElement = null; this.counted = true;
      this.style = styleOf(this); this._classes = new Set();
      const self = this;
      this.classList = { add: c => self._classes.add(c), remove: c => self._classes.delete(c), contains: c => self._classes.has(c),
        toggle: (c, force) => { const on = force === undefined ? !self._classes.has(c) : force; on ? self._classes.add(c) : self._classes.delete(c); return on; } };
      this.width = 300; this.height = 150;
    }
    get className() { return [...this._classes].join(' '); }
    set className(v) { this._classes = new Set(String(v).split(/\s+/).filter(Boolean)); }
    get children() { return this.nodes.filter(n => n instanceof El); }
    get textContent() { return this.nodes.map(n => n instanceof El ? n.textContent : String(n)).join(''); }
    set textContent(v) { this.nodes = v === '' ? [] : [String(v)]; dirty = true; }
    set innerHTML(v) { this.nodes = []; }
    get outerHTML() { return `<${this.tagName.toLowerCase()} class="${this.className}">${this.textContent}</${this.tagName.toLowerCase()}>`; }
    append(...items) { for (const item of items) { if (item instanceof El) item.parentElement = this; this.nodes.push(item); } }
    remove() { if (this.parentElement) this.parentElement.nodes = this.parentElement.nodes.filter(n => n !== this); }
    setAttribute(k, v) { this[k] = v; dirty = true; }
    addEventListener() {}
    querySelector(sel) { const m = /\[data-at="(\d+)"\]/.exec(sel); return m ? this.children.find(c => c.dataset.at === m[1]) || null : null; }
    querySelectorAll() { return []; }
    get offsetWidth() { return this.id === 'icon' ? 56 : 100; }
    get offsetHeight() { return 100; }
    getBoundingClientRect() { return RECTS[this.id] || { left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0 }; }
    getContext() { return this._ctx || (this._ctx = new Ctx()); }
  }
  const RECTS = {
    card: { left: 8, top: 8, width: width - 16, height: height - 16, right: width - 8, bottom: height - 8 },
    bg: { left: 8, top: 8, width: width - 16, height: height - 16, right: width - 8, bottom: height - 8 },
    track: { left: 100, top: height / 2, width: width - 140, height: 10, right: width - 40, bottom: height / 2 + 10 },
    icon: { left: 20, top: height / 2 - 28, width: 56, height: 56, right: 76, bottom: height / 2 + 28 }
  };
  const byId = {};
  for (const [, tag, id] of html.matchAll(/<(\w+)[^>]*\sid="([^"]+)"/g)) byId[id] = new El(tag, id);
  const bg = new El('div', 'bg'); bg.append(byId.cosmos);
  for (let i = 0; i < 4; i++) byId.orbit.append(new El('i'));
  const documentElement = new El('html');
  const document = {
    getElementById: id => byId[id] || null,
    createElement: tag => new El(tag),
    head: new El('head'), documentElement, fonts: undefined
  };

  // ---- Dima SDK stand-in ----
  const listeners = new Map();
  const on = (type, fn) => { if (!listeners.has(type)) listeners.set(type, new Set()); listeners.get(type).add(fn); return () => listeners.get(type).delete(fn); };
  const emit = (type, data) => { for (const fn of [...(listeners.get(type) || [])]) guard(fn, data); };
  const fieldValues = Object.fromEntries(Object.entries(fieldDefs).map(([k, d]) => [k, d.value]));
  Object.assign(fieldValues, fieldPatch);
  let resolveReady;
  const Dima = {
    fields: fieldValues, mode,
    on, off: (t, fn) => listeners.get(t)?.delete(fn),
    state: (name, fn) => on('state:' + name, fn),
    ready: () => new Promise(r => { resolveReady = r; }),
    log: (...args) => errors.push('Dima.log ' + args.map(a => String(a && a.stack || a)).join(' '))
  };

  const context = {
    document, Dima, console, Path2D: class {}, Intl,
    innerWidth: width, innerHeight: height, devicePixelRatio: 1,
    addEventListener() {}, getComputedStyle: () => ({ borderTopLeftRadius: '18px' }),
    performance: { now: () => now },
    setTimeout: (fn, ms) => { const id = ++seq; timers.set(id, { at: now + Math.max(0, Number(ms) || 0), seq: id, fn }); return id; },
    clearTimeout: id => timers.delete(id),
    // A frame request runs at the first vsync after it was made.
    requestAnimationFrame: fn => { const id = ++seq; rafs.set(id, { fn, at: (Math.floor(now / VSYNC + 1e-9) + 1) * VSYNC }); return id; },
    cancelAnimationFrame: id => rafs.delete(id)
  };
  context.window = context;
  vm.createContext(context);
  guard(() => vm.runInContext(source, context, { filename: 'js.txt' }));
  // Count celebrations and milestones, like checks.mjs (top-level functions are globals of the classic script).
  const count = { supernova: 0, ignite: 0 };
  const celebrate = context.celebrate, milestone = context.milestone;
  context.celebrate = function () { count.supernova++; return celebrate.apply(this, arguments); };
  context.milestone = function () { count.ignite++; return milestone.apply(this, arguments); };

  function advance(ms) {
    const end = now + ms;
    for (;;) {
      let next = null;
      for (const t of timers.values()) if (!next || t.at < next.at || (t.at === next.at && t.seq < next.seq)) next = t;
      let vsync = Infinity;
      for (const r of rafs.values()) vsync = Math.min(vsync, r.at);
      const at = Math.min(next ? next.at : Infinity, vsync);
      if (at > end) break;
      now = at;
      if (next && next.at <= vsync) { timers.delete(next.seq); guard(next.fn); continue; }
      const callbacks = [];
      for (const [id, r] of rafs) if (r.at <= now) { callbacks.push(r.fn); rafs.delete(id); }
      dirty = false;
      for (const fn of callbacks) { counters.raf++; guard(fn, now); }
      if (dirty) counters.workFrames++;
    }
    now = end;
  }
  // Frames per second over `ms`: callbacks woken, and frames that changed anything (style, text, canvas).
  function measure(ms) {
    const a = { ...counters };
    advance(ms);
    const per = k => Math.round((counters[k] - a[k]) / (ms / 1000) * 10) / 10;
    return { raf: per('raf'), work: per('workFrames'), styleWrites: per('styleWrites'), canvasOps: per('canvasOps'), starWrites: per('starWrites'), pending: { rafs: rafs.size, timers: timers.size } };
  }
  const state = () => ({ current: byId.current.textContent, pct: byId.percent.textContent, reached: byId.sky.dataset.reached, note: byId.note.textContent,
    sky: byId.sky.dataset.state, count: { ...count } });
  return {
    advance, measure, state, errors, byId,
    async init() { emit('ready-wait'); await Promise.resolve(); resolveReady({ mode, goalSource: 'dima' }); await new Promise(r => setImmediate(r)); },
    goals: value => emit('state:goals', value),
    alert: (amount, name, test) => emit('alert', { type: 'bits', amount, test: !!test, user: name ? { name } : null }),
    button: field => emit('button', { field, value: field }),
    fields: patch => { Object.assign(fieldValues, patch); emit('fields', { ...fieldValues }); }
  };
}
const goal = patch => Object.assign({ id: 'g1', source: 'dima', name: 'Meta de Bits', metric: 'bits', mode: 'total', target: 5000, current: 0, status: 'active' }, patch);
const show = (label, m) => console.log(`     ${label.padEnd(26)} frames/s woken ${String(m.raf).padStart(5)}  with changes ${String(m.work).padStart(5)}  style writes/s ${String(m.styleWrites).padStart(6)}  canvas ops/s ${String(m.canvasOps).padStart(7)}`);

// ---------- Pacing at the published 700x90 size ----------
{
  const w = run();
  await w.init();
  const hidden = w.measure(3000);
  show('hidden (no goal yet)', hidden);
  ok(hidden.raf === 0 && hidden.pending.rafs === 0 && hidden.pending.timers === 0, 'hidden before goals: no frames, no timers', JSON.stringify(hidden.pending));
  w.goals([]);
  const empty = w.measure(3000);
  show('hidden (no Bits goal)', empty);
  ok(empty.raf === 0, 'no Bits goal: no frames');
  w.goals([goal({ id: 'zero', current: 0 })]);
  w.advance(2900);
  const zero = w.measure(3000);
  show('idle 0%', zero);
  ok(zero.raf >= 28 && zero.raf <= 31 && zero.work >= 28, 'idle at 0%: about 30 frames/s', `${zero.raf}`);
  w.goals([goal({ id: 'part', current: 2000 })]);
  w.advance(2900);
  const part = w.measure(7600);   // two sheen passes
  show('idle 40%', part);
  ok(part.raf >= 28 && part.raf <= 40, 'idle at 40%: ~30 frames/s plus the sheen passes at 60', `${part.raf}`);
  w.goals([goal({ id: 'cheer', current: 1000 })]);
  w.advance(2900);
  w.alert(400, 'Estrellita', false);
  const flying = w.measure(1200);
  w.goals([goal({ id: 'cheer', current: 1400 })]);
  const moving = w.measure(1150);   // the 8% move takes about 1.2 s
  show('cheer comet', flying); show('bar moving', moving);
  ok(flying.raf >= 58 && moving.raf >= 58, 'cheer and bar move: every display frame', `${flying.raf} ${moving.raf}`);
  w.goals([goal({ id: 'comp', current: 4500 })]);
  w.advance(2900);
  w.alert(500, 'Selene', false);
  w.advance(1200);
  w.goals([goal({ id: 'comp', current: 5000, status: 'reached' })]);
  const finale = w.measure(3300);
  show('finale', finale);
  ok(finale.raf >= 58 && w.state().count.supernova === 1, 'finale: every display frame, one celebration', JSON.stringify(w.state().count));
  w.advance(4000);
  const reachedIdle = w.measure(7600);
  show('idle reached', reachedIdle);
  ok(reachedIdle.raf <= 42, 'idle reached: ~30 frames/s plus the sheen passes', `${reachedIdle.raf}`);
  w.goals([goal({ id: 'rec', current: 0 })]);
  w.advance(2600);
  const rec = w.measure(3000);
  show('recovery 0%', rec);
  ok(rec.raf >= 28 && rec.raf <= 31, 'back to a 0% goal: about 30 frames/s', `${rec.raf}`);
  w.goals([]);
  w.advance(1200);
  const gone = w.measure(3000);
  show('recovery empty', gone);
  ok(gone.raf === 0 && gone.pending.rafs === 0 && gone.pending.timers <= 3, 'goal removed: no frames (only finished-effect timers may remain)', JSON.stringify(gone.pending));
  w.goals([goal({ id: 'back', current: 2500 })]);
  w.advance(100);
  ok(w.measure(1000).raf > 0, 'a goal again wakes the clock');
  ok(w.errors.length === 0, 'no errors (pacing)', w.errors.slice(0, 3).join(' | '));
}

// ---------- Settings: star theme, panel off, motion, stacked layout ----------
{
  const w = run({ fields: { theme: 'estrella', motion: 'lots' } });
  await w.init();
  w.goals([goal({ current: 2600 })]);
  w.advance(3000);
  const star = w.measure(4500);
  show('star theme 52%, lots', star);
  ok(star.starWrites > 0 && star.starWrites <= 30, 'star theme: the pulse repaints only on visible steps', `${star.starWrites}/s`);
  w.fields({ panel: false, theme: 'luna', motion: 'calm' });
  w.advance(500);
  const panelOff = w.measure(3000);
  show('panel off, calm', panelOff);
  ok(panelOff.raf >= 28 && panelOff.raf <= 40, 'panel off: still ~30 frames/s for the moon and bar', `${panelOff.raf}`);
  ok(w.errors.length === 0, 'no errors (settings)', w.errors.slice(0, 3).join(' | '));
  const s = run({ width: 480, height: 640 });
  await s.init();
  s.goals([goal({ current: 5000, status: 'reached' })]);
  s.advance(3000);
  const stack = s.measure(3000);
  show('480x640 reached', stack);
  ok(s.byId.sky.dataset.layout === 'stack' && s.state().count.supernova === 0, 'stacked layout; an already complete goal never celebrates');
  ok(s.errors.length === 0, 'no errors (stack)', s.errors.slice(0, 3).join(' | '));
}

{
  const w = run();
  await w.init();
  w.goals([goal({ id: 'return', current: 2000 })]);
  w.advance(3000);
  w.alert(100, 'Luna', true);
  w.goals([]);
  const hidden = w.measure(500);
  ok(!hidden.pending.timers && !hidden.pending.rafs, 'no test or animation timers after hiding a goal');
  w.goals([goal({ id: 'return', current: 5000, status: 'reached' })]);
  w.advance(3500);
  ok(w.state().count.supernova === 0 && w.state().current === '5,000', 'returning goal has no test offset or repeat celebration');
}

// ---------- Goal rules (same cases as checks.mjs) ----------
{
  const t = run();
  await t.init();
  t.goals([goal({ target: 1000, current: 1000, status: 'reached' })]);
  t.advance(900);
  t.goals([goal({ target: 1000, current: 1001, status: 'reached' })]);
  t.advance(3500);
  let s = t.state();
  ok(s.count.supernova === 0 && s.count.ignite === 0, 'complete goal + more bits during intro: no celebration', JSON.stringify(s));
  t.goals([goal({ current: 900, target: 2000 })]);
  t.advance(2500);
  t.goals([goal({ current: 900, target: 800, status: 'reached' })]);
  t.advance(2500);
  s = t.state();
  ok(s.count.supernova === 0 && s.reached === 'true', 'target lowered below the total: shows reached, no celebration', JSON.stringify(s));
  t.goals([goal({ current: 700, target: 1000 })]);
  t.advance(2500);
  t.goals([goal({ current: 1000, target: 1000, status: 'reached' })]);
  t.advance(3500);
  ok(t.state().count.supernova === 1, 'progress crosses 100% on the same target: one celebration', JSON.stringify(t.state().count));
  ok(t.errors.length === 0, 'no errors (live)', t.errors.slice(0, 3).join(' | '));
}
{
  const t = run();
  await t.init();
  t.goals([goal({ id: 'A', target: 1000, current: 100 })]);
  t.advance(2900);
  t.alert(200, 'Tester', true);
  t.advance(400);
  t.goals([goal({ id: 'B', target: 1000, current: 0, name: 'Otra meta' })]);
  t.advance(3500);
  let s = t.state();
  ok(s.current === '0' && s.pct === '0%', 'goal switch drops the previous test cheer', JSON.stringify(s));
  t.goals([goal({ id: 'C', current: 200, target: 1000 })]);
  t.advance(3000);
  t.alert(150, 'Uno', false);
  t.advance(500);
  t.alert(400, 'Dos', false);
  t.advance(1000);
  t.goals([goal({ id: 'C', current: 350, target: 1000 })]);
  t.advance(500);
  t.goals([goal({ id: 'C', current: 750, target: 1000 })]);
  t.advance(6000);
  s = t.state();
  ok(s.current === '750' && s.count.ignite === 3 && s.count.supernova === 0, 'overlapping cheers (20% to 75%): real total, 25/50/75% light once each', JSON.stringify(s));
  ok(s.note.includes('Dos') && s.note.includes('400'), 'footer shows the latest cheer', s.note);
  ok(t.errors.length === 0, 'no errors (switch/overlap)', t.errors.slice(0, 3).join(' | '));
}
{
  const t = run({ mode: 'editor' });
  await t.init();
  t.advance(4200);
  t.button('testGoal');
  t.advance(5200);
  const a = t.state();
  ok(a.reached === 'true' && a.count.supernova === 1, 'example: first finale', JSON.stringify(a));
  t.button('testGoal');
  t.advance(6500);
  const b = t.state();
  ok(b.reached === 'true' && b.count.supernova === 2, 'example: finale replays after the reset', JSON.stringify(b));
  t.advance(21000);
  const c = t.state();
  ok(c.current === '1,240' && c.reached === 'false', 'example: test progress expires after 20 s', JSON.stringify(c));
  ok(t.errors.length === 0, 'no errors (editor)', t.errors.slice(0, 3).join(' | '));
}
{
  const t = run({ mode: 'editor' });
  await t.init();
  t.goals([goal({ target: 1000, current: 1200, status: 'reached' })]);
  t.advance(3000);
  t.button('testGoal');
  t.advance(1800);
  ok(t.state().count.supernova === 1, 'complete real goal: finale button celebrates', JSON.stringify(t.state().count));
}
console.log(failures ? `${failures} FAILED` : 'ALL PASSED');
process.exit(failures ? 1 : 0);
