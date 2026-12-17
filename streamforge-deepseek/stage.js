(function () {
  'use strict';

  const SF = window.SF = window.SF || {};
  SF.modules = SF.modules || {};

  const STAGE_W = 1920;
  const STAGE_H = 1080;
  const MIN_ZOOM = 0.1;
  const MAX_ZOOM = 2;
  const ZOOM_STEP = 1.25;
  const ZOOM_KEY = 'streamforge.v1.zoom';
  const SNAP_SCREEN_PX = 8;
  const HANDLE_SCREEN_PX = 12;
  const DRAG_THRESHOLD_PX = 2;
  const MIN_SIZE = 8;
  const MIN_TRANSFORM_SCALE = 1e-3;
  const FIT_GAP = 24;
  const HANDLE_DIRS = ['nw', 'n', 'ne', 'e', 'se', 's', 'sw', 'w'];

  let viewport = null;
  let scaler = null;
  let stage = null;
  let sceneEl = null;
  let overlay = null;
  let zoomLabel = null;
  let zoomOutBtn = null;
  let zoomFitBtn = null;
  let zoomInBtn = null;

  let initialized = false;
  let zoom = 1;
  let fitMode = true;
  let gesture = null;
  let gestureSeq = 0;
  let spaceHeld = false;
  let resizeObserver = null;
  let lastObservedSize = null;

  function num(value, fallback) {
    const n = Number(value);
    return Number.isFinite(n) ? n : fallback;
  }

  function clamp(value, min, max) {
    return Math.min(Math.max(value, min), max);
  }

  function clone(value) {
    if (SF.util && typeof SF.util.deepClone === 'function') return SF.util.deepClone(value);
    return JSON.parse(JSON.stringify(value));
  }

  function getSceneRoot() {
    if (sceneEl) return sceneEl;
    try {
      if (typeof document !== 'undefined') sceneEl = document.getElementById('sf-scene');
    } catch (_) { /* ignore */ }
    return sceneEl;
  }

  function currentTime() {
    try {
      if (SF.timeline && typeof SF.timeline.getTime === 'function') {
        const t = Number(SF.timeline.getTime());
        if (Number.isFinite(t)) return t;
      }
    } catch (_) { /* ignore */ }
    return 0;
  }

  function currentNow() {
    try {
      if (typeof performance !== 'undefined' && performance && typeof performance.now === 'function') {
        return performance.now();
      }
      return Date.now();
    } catch (_) {
      return 0;
    }
  }

  function currentRuntimeState() {
    try {
      if (SF.events && typeof SF.events.getState === 'function') {
        const state = SF.events.getState();
        if (state && typeof state === 'object') return state;
      }
    } catch (_) { /* ignore */ }
    return { vars: {}, fired: [], overrides: {}, timers: [], anims: [] };
  }

  function renderProjectScene(project) {
    if (!project) return;
    const root = getSceneRoot();
    if (!root) return;
    try {
      if (SF.runtime && typeof SF.runtime.renderScene === 'function') {
        SF.runtime.renderScene(root, project, currentTime(), currentNow(), currentRuntimeState());
        return;
      }
    } catch (_) { /* fall through to render module request */ }
    try {
      if (SF.render && typeof SF.render.request === 'function') SF.render.request();
    } catch (_) { /* ignore */ }
  }

  function renderStoreScene() {
    if (!SF.store || typeof SF.store.get !== 'function') return;
    let project = null;
    try { project = SF.store.get(); } catch (_) { return; }
    if (project) renderProjectScene(project);
  }

  function saveZoom() {
    try {
      if (typeof localStorage !== 'undefined') localStorage.setItem(ZOOM_KEY, String(zoom));
    } catch (_) { /* storage may be unavailable */ }
  }

  function readSavedZoom() {
    try {
      if (typeof localStorage === 'undefined') return null;
      const raw = localStorage.getItem(ZOOM_KEY);
      if (raw === null || raw === '') return null;
      let parsed = Number(raw);
      if (!Number.isFinite(parsed)) {
        const json = JSON.parse(raw);
        if (typeof json === 'number') parsed = json;
        else if (json && typeof json === 'object') parsed = Number(json.zoom);
      }
      if (Number.isFinite(parsed) && parsed >= MIN_ZOOM && parsed <= MAX_ZOOM) return parsed;
    } catch (_) { /* ignore corrupt zoom */ }
    return null;
  }

  function updateZoomLabel() {
    if (zoomLabel) zoomLabel.textContent = Math.round(zoom * 100) + '%';
  }

  function updateCursor() {
    const panning = !!(gesture && gesture.kind === 'pan');
    const value = panning ? 'grabbing' : (spaceHeld ? 'grab' : '');
    if (viewport) viewport.style.cursor = value;
    if (overlay) overlay.style.cursor = value;
  }

  function setScalerGeometry() {
    if (!scaler || !stage) return;
    scaler.style.width = (STAGE_W * zoom) + 'px';
    scaler.style.height = (STAGE_H * zoom) + 'px';
    stage.style.transform = 'scale(' + zoom + ')';
  }

  function applyZoom(next, opts) {
    if (!viewport || !stage || !scaler) return zoom;
    opts = opts || {};
    if (!Number.isFinite(next)) return zoom;
    const clamped = clamp(next, MIN_ZOOM, MAX_ZOOM);
    const prev = zoom;
    if (opts.fit) fitMode = true;
    else fitMode = false;

    let anchor = null;
    if (opts.anchorClient && Number.isFinite(opts.anchorClient.x) && Number.isFinite(opts.anchorClient.y)) {
      anchor = { x: opts.anchorClient.x, y: opts.anchorClient.y };
    } else if (opts.keepCenter) {
      const vr = viewport.getBoundingClientRect();
      anchor = { x: vr.left + vr.width / 2, y: vr.top + vr.height / 2 };
    }

    let anchorStage = null;
    if (anchor && Math.abs(clamped - prev) > 1e-9) {
      const rect = stage.getBoundingClientRect();
      anchorStage = {
        x: (anchor.x - rect.left) / prev,
        y: (anchor.y - rect.top) / prev
      };
    }

    if (Math.abs(clamped - prev) > 1e-9) {
      zoom = clamped;
      setScalerGeometry();
      if (anchorStage && anchor) {
        const nextRect = stage.getBoundingClientRect();
        const nextX = nextRect.left + anchorStage.x * zoom;
        const nextY = nextRect.top + anchorStage.y * zoom;
        viewport.scrollLeft += nextX - anchor.x;
        viewport.scrollTop += nextY - anchor.y;
      }
    }

    if (opts.resetScroll) {
      viewport.scrollLeft = 0;
      viewport.scrollTop = 0;
    }

    updateZoomLabel();
    redrawOverlay();
    if (opts.persist !== false) saveZoom();
    return zoom;
  }

  function fit() {
    fitMode = true;
    if (!viewport || !stage || !scaler) return zoom;
    const vw = viewport.clientWidth;
    const vh = viewport.clientHeight;
    if (!vw || !vh) return zoom;
    let padX = 0;
    let padY = 0;
    try {
      const cs = window.getComputedStyle(viewport);
      padX = (parseFloat(cs.paddingLeft) || 0) + (parseFloat(cs.paddingRight) || 0);
      padY = (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
    } catch (_) { /* ignore */ }
    const availW = Math.max(1, vw - padX);
    const availH = Math.max(1, vh - padY);
    const fitW = Math.max(1, availW - FIT_GAP);
    const fitH = Math.max(1, availH - FIT_GAP);
    const next = clamp(Math.min(fitW / STAGE_W, fitH / STAGE_H), MIN_ZOOM, MAX_ZOOM);
    lastObservedSize = { w: vw, h: vh };
    applyZoom(next, { fit: true, persist: true, resetScroll: true });
    return zoom;
  }

  function zoomIn() {
    if (!viewport || !stage || !scaler) return zoom;
    return applyZoom(zoom * ZOOM_STEP, { keepCenter: true, fit: false });
  }

  function zoomOut() {
    if (!viewport || !stage || !scaler) return zoom;
    return applyZoom(zoom / ZOOM_STEP, { keepCenter: true, fit: false });
  }

  function setZoom(value, opts) {
    if (!viewport || !stage || !scaler) return zoom;
    const n = Number(value);
    if (!Number.isFinite(n)) return zoom;
    const options = Object.assign({ fit: false }, opts || {});
    return applyZoom(n, options);
  }

  function zoomBy(factor, anchorClient) {
    if (!viewport || !stage || !scaler) return zoom;
    const f = Number(factor);
    if (!Number.isFinite(f) || f <= 0) return zoom;
    const opts = { fit: false };
    if (anchorClient && Number.isFinite(anchorClient.x) && Number.isFinite(anchorClient.y)) {
      opts.anchorClient = anchorClient;
    } else {
      opts.keepCenter = true;
    }
    return applyZoom(zoom * f, opts);
  }

  function itemScaleX(item) {
    return num(item.scaleX, 1);
  }

  function itemScaleY(item) {
    return num(item.scaleY, 1);
  }

  const GEOMETRY_PROPS = ['x', 'y', 'width', 'height', 'rotation', 'scaleX', 'scaleY'];

  function easeValue(name, p) {
    if (name === 'easeIn') return p * p;
    if (name === 'easeOut') return 1 - (1 - p) * (1 - p);
    if (name === 'easeInOut') {
      if (p < 0.5) return 2 * p * p;
      const q = 2 - 2 * p;
      return 1 - (q * q) / 2;
    }
    return p;
  }

  function resolveTrackValue(track, time, base) {
    const keys = track && track.keys;
    if (!Array.isArray(keys) || keys.length === 0) return base;
    let minKey = null;
    let maxKey = null;
    let prevKey = null;
    let nextKey = null;
    let exactKey = null;
    for (const key of keys) {
      if (!key || typeof key !== 'object') continue;
      const t = num(key.time, null);
      if (t === null) continue;
      const v = num(key.value, null);
      if (v === null) continue;
      if (!minKey || t < minKey.t) minKey = { t: t, v: v };
      if (!maxKey || t > maxKey.t) maxKey = { t: t, v: v };
      if (t === time) exactKey = { t: t, v: v };
      else if (t < time) {
        if (!prevKey || t > prevKey.t) prevKey = { t: t, v: v, easing: key.easing };
      } else if (!nextKey || t < nextKey.t) {
        nextKey = { t: t, v: v };
      }
    }
    if (!minKey || !maxKey) return base;
    if (time <= minKey.t) return minKey.v;
    if (time >= maxKey.t) return maxKey.v;
    if (exactKey) return exactKey.v;
    if (!prevKey || !nextKey) return base;
    const span = nextKey.t - prevKey.t;
    if (span <= 0) return nextKey.v;
    let p = (time - prevKey.t) / span;
    if (!Number.isFinite(p)) p = 0;
    if (p < 0) p = 0;
    if (p > 1) p = 1;
    return prevKey.v + (nextKey.v - prevKey.v) * easeValue(prevKey.easing, p);
  }

  function buildTrackIndex(project) {
    if (!project || !project.timeline || !Array.isArray(project.timeline.tracks)) return null;
    const tracks = project.timeline.tracks;
    if (!tracks.length) return null;
    const index = new Map();
    for (const track of tracks) {
      if (!track || typeof track !== 'object') continue;
      if (track.itemId === undefined || track.itemId === null) continue;
      if (track.property === undefined || track.property === null) continue;
      if (!Array.isArray(track.keys) || track.keys.length === 0) continue;
      const key = String(track.itemId) + '\u0000' + String(track.property);
      if (!index.has(key)) index.set(key, track);
    }
    return index;
  }

  function resolveItemGeometry(item, trackIndex, time) {
    const geom = {
      x: num(item.x, 0),
      y: num(item.y, 0),
      width: num(item.width, 0),
      height: num(item.height, 0),
      rotation: num(item.rotation, 0),
      scaleX: num(item.scaleX, 1),
      scaleY: num(item.scaleY, 1)
    };
    if (trackIndex && item && item.id !== undefined && item.id !== null) {
      const id = String(item.id);
      for (const prop of GEOMETRY_PROPS) {
        const track = trackIndex.get(id + '\u0000' + prop);
        if (track) geom[prop] = resolveTrackValue(track, time, geom[prop]);
      }
    }
    return geom;
  }

  function itemBounds(item) {
    const w = num(item.width, 0);
    const h = num(item.height, 0);
    const x = num(item.x, 0);
    const y = num(item.y, 0);
    const cx = x + w / 2;
    const cy = y + h / 2;
    const sx = itemScaleX(item);
    const sy = itemScaleY(item);
    const rad = num(item.rotation, 0) * Math.PI / 180;
    const cos = Math.abs(Math.cos(rad));
    const sin = Math.abs(Math.sin(rad));
    const hw = Math.abs(w * sx) / 2;
    const hh = Math.abs(h * sy) / 2;
    const ex = hw * cos + hh * sin;
    const ey = hw * sin + hh * cos;
    return { x: cx - ex, y: cy - ey, w: ex * 2, h: ey * 2 };
  }

  function localPoint(item, lx, ly) {
    const w = num(item.width, 0);
    const h = num(item.height, 0);
    const cx = num(item.x, 0) + w / 2;
    const cy = num(item.y, 0) + h / 2;
    const dx = lx * itemScaleX(item);
    const dy = ly * itemScaleY(item);
    const rad = num(item.rotation, 0) * Math.PI / 180;
    const cos = Math.cos(rad);
    const sin = Math.sin(rad);
    return {
      x: cx + dx * cos - dy * sin,
      y: cy + dx * sin + dy * cos
    };
  }

  function invTransformScale(value) {
    const s = Number(value);
    if (!Number.isFinite(s) || Math.abs(s) < MIN_TRANSFORM_SCALE) return 0;
    return 1 / s;
  }

  function worldDeltaToLocal(dx, dy, rotationDeg, sx, sy) {
    const rad = num(rotationDeg, 0) * Math.PI / 180;
    const cos = Math.cos(rad);
    const sin = Math.sin(rad);
    const rx = dx * cos + dy * sin;
    const ry = -dx * sin + dy * cos;
    return { x: rx * invTransformScale(sx), y: ry * invTransformScale(sy) };
  }

  function localDeltaToWorld(lx, ly, rotationDeg, sx, sy) {
    const dx = lx * num(sx, 1);
    const dy = ly * num(sy, 1);
    const rad = num(rotationDeg, 0) * Math.PI / 180;
    const cos = Math.cos(rad);
    const sin = Math.sin(rad);
    return { x: dx * cos - dy * sin, y: dx * sin + dy * cos };
  }

  function retainWorldAnchor(geom, start, factors, rotationDeg, sx, sy) {
    const oldCx = start.x + start.width / 2;
    const oldCy = start.y + start.height / 2;
    const oldAnchor = localDeltaToWorld(factors.x * start.width / 2, factors.y * start.height / 2, rotationDeg, sx, sy);
    const anchorWorldX = oldCx + oldAnchor.x;
    const anchorWorldY = oldCy + oldAnchor.y;
    const newAnchor = localDeltaToWorld(factors.x * geom.w / 2, factors.y * geom.h / 2, rotationDeg, sx, sy);
    const newCx = anchorWorldX - newAnchor.x;
    const newCy = anchorWorldY - newAnchor.y;
    geom.x = newCx - geom.w / 2;
    geom.y = newCy - geom.h / 2;
    return geom;
  }

  function handlePoint(item, dir) {
    const w = num(item.width, 0);
    const h = num(item.height, 0);
    const lx = dir.indexOf('w') >= 0 ? -w / 2 : (dir.indexOf('e') >= 0 ? w / 2 : 0);
    const ly = dir.indexOf('n') >= 0 ? -h / 2 : (dir.indexOf('s') >= 0 ? h / 2 : 0);
    return localPoint(item, lx, ly);
  }

  function unionBounds(list) {
    if (!list || !list.length) return null;
    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;
    for (const b of list) {
      if (!b) continue;
      minX = Math.min(minX, b.x);
      minY = Math.min(minY, b.y);
      maxX = Math.max(maxX, b.x + b.w);
      maxY = Math.max(maxY, b.y + b.h);
    }
    if (!Number.isFinite(minX) || !Number.isFinite(minY)) return null;
    return { x: minX, y: minY, w: maxX - minX, h: maxY - minY };
  }

  function collectSnapTargets(project, excludeIds) {
    const xs = [0, STAGE_W / 2, STAGE_W];
    const ys = [0, STAGE_H / 2, STAGE_H];
    if (!project || !Array.isArray(project.items)) return { xs: xs, ys: ys };
    const trackIndex = buildTrackIndex(project);
    const time = currentTime();
    for (const item of project.items) {
      if (!item) continue;
      if (excludeIds && excludeIds.has(item.id)) continue;
      if (item.hidden) continue;
      const b = itemBounds(resolveItemGeometry(item, trackIndex, time));
      xs.push(b.x, b.x + b.w / 2, b.x + b.w);
      ys.push(b.y, b.y + b.h / 2, b.y + b.h);
    }
    return { xs: xs, ys: ys };
  }

  function resolveSnap(lines, targets, threshold) {
    let best = null;
    for (const line of lines) {
      for (const target of targets) {
        const delta = target - line;
        const abs = Math.abs(delta);
        if (abs <= threshold && (!best || abs < best.abs - 1e-9)) {
          best = { delta: delta, line: target, abs: abs };
        }
      }
    }
    return best;
  }

  function rectsIntersect(a, b) {
    return a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
  }

  function createDiv(className) {
    const el = document.createElement('div');
    el.className = className;
    return el;
  }

  function redrawOverlay() {
    if (!overlay || !initialized) return;
    while (overlay.firstChild) overlay.removeChild(overlay.firstChild);
    if (!SF.store || typeof SF.store.get !== 'function') return;

    let project;
    let selection;
    try {
      project = gesture && gesture.previewProject ? gesture.previewProject : SF.store.get();
      selection = SF.store.getSelection() || [];
    } catch (_) {
      return;
    }

    const selIds = new Set(selection);
    const selectedItems = [];
    if (selIds.size && project && Array.isArray(project.items)) {
      for (const item of project.items) {
        if (item && selIds.has(item.id)) selectedItems.push(item);
      }
    }
    const trackIndex = buildTrackIndex(project);
    const time = currentTime();

    for (const item of selectedItems) {
      if (item.hidden) continue;
      const geom = resolveItemGeometry(item, trackIndex, time);
      const box = createDiv('sf-selection' + (item.locked ? ' is-locked' : ''));
      box.setAttribute('data-item-id', item.id);
      box.setAttribute('data-sf-item-id', item.id);
      box.setAttribute('aria-hidden', 'true');
      box.style.position = 'absolute';
      box.style.left = num(geom.x, 0) + 'px';
      box.style.top = num(geom.y, 0) + 'px';
      box.style.width = num(geom.width, 0) + 'px';
      box.style.height = num(geom.height, 0) + 'px';
      box.style.boxSizing = 'border-box';
      box.style.transformOrigin = 'center';
      box.style.transform = 'rotate(' + geom.rotation + 'deg) scale(' + itemScaleX(geom) + ',' + itemScaleY(geom) + ')';
      box.style.pointerEvents = 'none';
      overlay.appendChild(box);
    }

    if (selection.length === 1 && selectedItems.length === 1) {
      const item = selectedItems[0];
      if (!item.hidden && !item.locked) {
        const hs = HANDLE_SCREEN_PX / zoom;
        const geom = resolveItemGeometry(item, trackIndex, time);
        for (const dir of HANDLE_DIRS) {
          const handle = createDiv('sf-handle');
          handle.setAttribute('data-dir', dir);
          handle.setAttribute('aria-hidden', 'true');
          const pos = handlePoint(geom, dir);
          handle.style.position = 'absolute';
          handle.style.left = pos.x + 'px';
          handle.style.top = pos.y + 'px';
          handle.style.width = hs + 'px';
          handle.style.height = hs + 'px';
          handle.style.boxSizing = 'border-box';
          handle.style.transform = 'translate(-50%, -50%)';
          handle.style.pointerEvents = 'auto';
          handle.style.touchAction = 'none';
          overlay.appendChild(handle);
        }
      }
    }

    if (gesture && gesture.guides) {
      const gv = gesture.guides.v;
      const gh = gesture.guides.h;
      if (gv !== null && gv !== undefined) {
        const guideV = createDiv('sf-guide-v');
        guideV.setAttribute('aria-hidden', 'true');
        guideV.style.position = 'absolute';
        guideV.style.left = gv + 'px';
        guideV.style.top = '0px';
        guideV.style.height = STAGE_H + 'px';
        guideV.style.pointerEvents = 'none';
        overlay.appendChild(guideV);
      }
      if (gh !== null && gh !== undefined) {
        const guideH = createDiv('sf-guide-h');
        guideH.setAttribute('aria-hidden', 'true');
        guideH.style.position = 'absolute';
        guideH.style.left = '0px';
        guideH.style.top = gh + 'px';
        guideH.style.width = STAGE_W + 'px';
        guideH.style.pointerEvents = 'none';
        overlay.appendChild(guideH);
      }
    }

    if (gesture && gesture.kind === 'marquee' && gesture.rect) {
      const m = gesture.rect;
      const marquee = createDiv('sf-marquee');
      marquee.setAttribute('aria-hidden', 'true');
      marquee.style.position = 'absolute';
      marquee.style.left = m.x + 'px';
      marquee.style.top = m.y + 'px';
      marquee.style.width = m.w + 'px';
      marquee.style.height = m.h + 'px';
      marquee.style.boxSizing = 'border-box';
      marquee.style.pointerEvents = 'none';
      overlay.appendChild(marquee);
    }
  }

  function clientToStage(clientX, clientY) {
    const rect = stage.getBoundingClientRect();
    return {
      x: (clientX - rect.left) / zoom,
      y: (clientY - rect.top) / zoom
    };
  }

  function hitTestItem(pt, project) {
    if (!project || !Array.isArray(project.items)) return null;
    const trackIndex = buildTrackIndex(project);
    const time = currentTime();
    for (let i = project.items.length - 1; i >= 0; i--) {
      const item = project.items[i];
      if (!item || item.hidden) continue;
      const b = itemBounds(resolveItemGeometry(item, trackIndex, time));
      if (pt.x >= b.x && pt.x <= b.x + b.w && pt.y >= b.y && pt.y <= b.y + b.h) {
        return item;
      }
    }
    return null;
  }

  function getSingleSelectedVisibleUnlockedItem(projectArg) {
    if (!SF.store) return null;
    const selection = SF.store.getSelection() || [];
    if (selection.length !== 1) return null;
    const project = projectArg || SF.store.get();
    if (!project || !Array.isArray(project.items)) return null;
    let found = null;
    for (const item of project.items) {
      if (item && item.id === selection[0]) { found = item; break; }
    }
    if (!found || found.hidden || found.locked) return null;
    return found;
  }

  function capturePointer(pointerId) {
    if (!viewport) return;
    try {
      if (typeof viewport.setPointerCapture === 'function') viewport.setPointerCapture(pointerId);
    } catch (_) { /* synthetic or already released pointer */ }
  }

  function releasePointer(pointerId) {
    if (!viewport) return;
    try {
      if (typeof viewport.hasPointerCapture === 'function' && viewport.hasPointerCapture(pointerId) &&
          typeof viewport.releasePointerCapture === 'function') {
        viewport.releasePointerCapture(pointerId);
      }
    } catch (_) { /* ignore */ }
  }

  function nextCoalesceKey(kind, pointerId) {
    gestureSeq += 1;
    return 'stage:' + kind + ':' + Date.now().toString(36) + ':' + gestureSeq + ':' + pointerId;
  }

  function isEditableTarget(target) {
    if (!target || target.nodeType !== 1) return false;
    const tag = target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    if (target.isContentEditable) return true;
    if (typeof target.closest === 'function' && target.closest('[contenteditable="true"]')) return true;
    return false;
  }

  function blurEditableFocus() {
    try {
      const active = document.activeElement;
      if (active && active !== document.body && isEditableTarget(active) && typeof active.blur === 'function') {
        active.blur();
      }
    } catch (_) { /* ignore */ }
  }

  function beginItemDrag(g, event) {
    if (g.shiftClickId !== null && g.shiftClickId !== undefined) {
      const selNow = SF.store.getSelection() || [];
      if (selNow.indexOf(g.shiftClickId) < 0) {
        SF.store.setSelection([g.shiftClickId], 'add');
      }
    }
    const selection = SF.store.getSelection() || [];
    const selSet = new Set(selection);
    const startItems = (g.startProject && Array.isArray(g.startProject.items)) ? g.startProject.items : [];
    const trackIndex = buildTrackIndex(g.startProject);
    const time = currentTime();
    const dragItems = [];
    const boundsList = [];
    for (const item of startItems) {
      if (!item || !selSet.has(item.id)) continue;
      if (item.hidden || item.locked) continue;
      dragItems.push({ id: item.id, x: num(item.x, 0), y: num(item.y, 0) });
      boundsList.push(itemBounds(resolveItemGeometry(item, trackIndex, time)));
    }
    g.dragItems = dragItems;
    g.startBounds = unionBounds(boundsList);
    g.snapTargets = collectSnapTargets(g.startProject, selSet);
    g.lastDrag = null;
    g.guides = { v: null, h: null };
  }

  function ensurePreviewProject(g) {
    if (!g.previewProject) {
      const source = g.startProject;
      if (!source || typeof source !== 'object') return null;
      const preview = Object.assign({}, source);
      preview.items = Array.isArray(source.items) ? clone(source.items) : [];
      g.previewProject = preview;
    }
    return g.previewProject;
  }

  function findProjectItem(project, id) {
    if (!project || !Array.isArray(project.items)) return null;
    for (const item of project.items) {
      if (item && item.id === id) return item;
    }
    return null;
  }

  function applyMovePreview(g, dx, dy) {
    const preview = ensurePreviewProject(g);
    if (!preview) return false;
    for (const it of g.dragItems || []) {
      const item = findProjectItem(preview, it.id);
      if (item) {
        item.x = it.x + dx;
        item.y = it.y + dy;
      }
    }
    return true;
  }

  function applyResizePreview(g, geom) {
    const preview = ensurePreviewProject(g);
    if (!preview) return false;
    const item = findProjectItem(preview, g.itemId);
    if (!item) return false;
    item.x = geom.x;
    item.y = geom.y;
    item.width = geom.w;
    item.height = geom.h;
    return true;
  }

  function renderPreview(g) {
    if (g && g.previewProject) renderProjectScene(g.previewProject);
    redrawOverlay();
  }

  function commitMove(g, dx, dy) {
    const positions = new Map();
    for (const it of g.dragItems) positions.set(it.id, { x: it.x + dx, y: it.y + dy });
    SF.store.update('Move selection', function (draft) {
      if (!draft || !Array.isArray(draft.items)) return;
      for (const item of draft.items) {
        const pos = positions.get(item.id);
        if (pos) {
          item.x = pos.x;
          item.y = pos.y;
        }
      }
    }, { history: true, source: 'stage' });
    g.applied = true;
  }

  function updateItemDrag(g, pt, event) {
    if (!g.dragItems || !g.dragItems.length) return false;
    let dx = pt.x - g.startStage.x;
    let dy = pt.y - g.startStage.y;
    let lockX = false;
    let lockY = false;
    if (event.shiftKey) {
      if (Math.abs(dx) >= Math.abs(dy)) {
        dy = 0;
        lockY = true;
      } else {
        dx = 0;
        lockX = true;
      }
    }
    const guides = { v: null, h: null };
    if (!event.altKey && g.startBounds && g.snapTargets) {
      const threshold = SNAP_SCREEN_PX / zoom;
      const b = g.startBounds;
      if (!lockX) {
        const snapX = resolveSnap([b.x + dx, b.x + b.w / 2 + dx, b.x + b.w + dx], g.snapTargets.xs, threshold);
        if (snapX) {
          dx += snapX.delta;
          guides.v = snapX.line;
        }
      }
      if (!lockY) {
        const snapY = resolveSnap([b.y + dy, b.y + b.h / 2 + dy, b.y + b.h + dy], g.snapTargets.ys, threshold);
        if (snapY) {
          dy += snapY.delta;
          guides.h = snapY.line;
        }
      }
    }

    if (!g.previewProject && dx === 0 && dy === 0) {
      g.lastDrag = { dx: dx, dy: dy };
      g.guides = guides;
      return false;
    }
    if (g.lastDrag && Math.abs(g.lastDrag.dx - dx) < 1e-7 && Math.abs(g.lastDrag.dy - dy) < 1e-7) {
      g.guides = guides;
      return false;
    }
    g.lastDrag = { dx: dx, dy: dy };
    g.guides = guides;
    if (!applyMovePreview(g, dx, dy)) return false;
    renderPreview(g);
    return true;
  }

  function applyShiftAspect(hasW, hasE, hasN, hasS, edges, startGeom) {
    const ratio = startGeom.height > 0 ? startGeom.width / startGeom.height : 1;
    const safeRatio = Number.isFinite(ratio) && ratio > 0 ? ratio : 1;
    const horizontal = hasE || hasW;
    const vertical = hasS || hasN;
    let left = edges.left;
    let top = edges.top;
    let right = edges.right;
    let bottom = edges.bottom;

    if (horizontal && vertical) {
      const newW = Math.max(0, right - left);
      const newH = Math.max(0, bottom - top);
      const dw = Math.abs(newW - startGeom.width) / Math.max(1, startGeom.width);
      const dh = Math.abs(newH - startGeom.height) / Math.max(1, startGeom.height);
      let targetW;
      let targetH;
      if (dw >= dh) {
        targetW = Math.max(newW, 0);
        targetH = targetW / safeRatio;
      } else {
        targetH = Math.max(newH, 0);
        targetW = targetH * safeRatio;
      }
      const minW = Math.max(MIN_SIZE, MIN_SIZE * safeRatio);
      if (targetW < minW) {
        targetW = minW;
        targetH = targetW / safeRatio;
      }
      if (hasW) left = right - targetW;
      else right = left + targetW;
      if (hasN) top = bottom - targetH;
      else bottom = top + targetH;
    } else if (horizontal) {
      const anchorLeft = left;
      const anchorRight = right;
      let targetW = Math.max(MIN_SIZE, Math.max(0, right - left));
      const minW = Math.max(MIN_SIZE, MIN_SIZE * safeRatio);
      if (targetW < minW) targetW = minW;
      const targetH = targetW / safeRatio;
      const cy = startGeom.y + startGeom.height / 2;
      top = cy - targetH / 2;
      bottom = cy + targetH / 2;
      if (hasW) left = anchorRight - targetW;
      else right = anchorLeft + targetW;
    } else if (vertical) {
      const anchorTop = top;
      const anchorBottom = bottom;
      let targetH = Math.max(MIN_SIZE, Math.max(0, bottom - top));
      const minH = Math.max(MIN_SIZE, MIN_SIZE / safeRatio);
      if (targetH < minH) targetH = minH;
      const targetW = targetH * safeRatio;
      const cx = startGeom.x + startGeom.width / 2;
      left = cx - targetW / 2;
      right = cx + targetW / 2;
      if (hasN) top = anchorBottom - targetH;
      else bottom = anchorTop + targetH;
    }

    return { left: left, top: top, right: right, bottom: bottom };
  }

  function commitResize(g, geom) {
    SF.store.update('Resize item', function (draft) {
      if (!draft || !Array.isArray(draft.items)) return;
      for (const item of draft.items) {
        if (item.id === g.itemId) {
          item.x = geom.x;
          item.y = geom.y;
          item.width = geom.w;
          item.height = geom.h;
          break;
        }
      }
    }, { history: true, source: 'stage' });
    g.applied = true;
  }

  function resizeMatchesGeomStart(geom, start) {
    return Math.abs(geom.x - start.x) < 1e-7 && Math.abs(geom.y - start.y) < 1e-7 &&
      Math.abs(geom.w - start.width) < 1e-7 && Math.abs(geom.h - start.height) < 1e-7;
  }

  function resizeMatchesGeom(a, b) {
    return Math.abs(a.x - b.x) < 1e-7 && Math.abs(a.y - b.y) < 1e-7 &&
      Math.abs(a.w - b.w) < 1e-7 && Math.abs(a.h - b.h) < 1e-7;
  }

  function updateResize(g, pt, event) {
    let dx = pt.x - g.startStage.x;
    let dy = pt.y - g.startStage.y;
    const rotation = num(g.rotation, 0);
    const sx = num(g.scaleX, 1);
    const sy = num(g.scaleY, 1);
    const transformed = Math.abs(rotation) > 1e-9 || Math.abs(sx - 1) > 1e-9 || Math.abs(sy - 1) > 1e-9;
    if (transformed) {
      const local = worldDeltaToLocal(dx, dy, rotation, sx, sy);
      dx = local.x;
      dy = local.y;
    }
    const dir = g.dir;
    const hasE = dir.indexOf('e') >= 0;
    const hasW = dir.indexOf('w') >= 0;
    const hasS = dir.indexOf('s') >= 0;
    const hasN = dir.indexOf('n') >= 0;
    const s = g.geom;

    let left = s.x;
    let top = s.y;
    let right = s.x + s.width;
    let bottom = s.y + s.height;

    if (hasE) right += dx;
    if (hasW) left += dx;
    if (hasS) bottom += dy;
    if (hasN) top += dy;

    const guides = { v: null, h: null };
    if (!transformed && !event.altKey && g.snapTargets) {
      const threshold = SNAP_SCREEN_PX / zoom;
      if (hasW || hasE) {
        const moving = hasW ? left : right;
        const snapX = resolveSnap([moving], g.snapTargets.xs, threshold);
        if (snapX) {
          if (hasW) left = snapX.line;
          else right = snapX.line;
          guides.v = snapX.line;
        }
      }
      if (hasN || hasS) {
        const moving = hasN ? top : bottom;
        const snapY = resolveSnap([moving], g.snapTargets.ys, threshold);
        if (snapY) {
          if (hasN) top = snapY.line;
          else bottom = snapY.line;
          guides.h = snapY.line;
        }
      }
    }

    if (event.shiftKey) {
      const adjusted = applyShiftAspect(hasW, hasE, hasN, hasS, { left: left, top: top, right: right, bottom: bottom }, s);
      left = adjusted.left;
      top = adjusted.top;
      right = adjusted.right;
      bottom = adjusted.bottom;
    }

    if (right - left < MIN_SIZE) {
      if (hasW) left = right - MIN_SIZE;
      else right = left + MIN_SIZE;
    }
    if (bottom - top < MIN_SIZE) {
      if (hasN) top = bottom - MIN_SIZE;
      else bottom = top + MIN_SIZE;
    }

    const geom = {
      x: left,
      y: top,
      w: right - left,
      h: bottom - top
    };
    if (transformed) {
      retainWorldAnchor(geom, s, {
        x: hasE ? -1 : (hasW ? 1 : 0),
        y: hasS ? -1 : (hasN ? 1 : 0)
      }, rotation, sx, sy);
    }

    if (!g.previewProject && resizeMatchesGeomStart(geom, s)) {
      g.lastResize = geom;
      g.guides = guides;
      return false;
    }
    if (g.lastResize && resizeMatchesGeom(g.lastResize, geom)) {
      g.guides = guides;
      return false;
    }
    g.lastResize = geom;
    g.guides = guides;
    if (!applyResizePreview(g, geom)) return false;
    renderPreview(g);
    return true;
  }

  function updateMarquee(g, pt) {
    const x1 = clamp(g.startStage.x, 0, STAGE_W);
    const y1 = clamp(g.startStage.y, 0, STAGE_H);
    const x2 = clamp(pt.x, 0, STAGE_W);
    const y2 = clamp(pt.y, 0, STAGE_H);
    g.rect = {
      x: Math.min(x1, x2),
      y: Math.min(y1, y2),
      w: Math.abs(x2 - x1),
      h: Math.abs(y2 - y1)
    };
    return false;
  }

  function onPointerDown(event) {
    if (!initialized || !viewport || !stage || !overlay || gesture) return;
    if (event.button !== 0 && event.button !== 1) return;

    if (event.button === 1 || (event.button === 0 && spaceHeld)) {
      if (event.cancelable) event.preventDefault();
      gesture = {
        kind: 'pan',
        pointerId: event.pointerId,
        startClient: { x: event.clientX, y: event.clientY },
        startScroll: { left: viewport.scrollLeft, top: viewport.scrollTop },
        applied: false
      };
      capturePointer(event.pointerId);
      updateCursor();
      return;
    }
    if (event.button !== 0) return;

    if (event.cancelable) event.preventDefault();
    blurEditableFocus();

    const pt = clientToStage(event.clientX, event.clientY);
    const target = event.target && event.target.nodeType === 1 ? event.target : null;
    const handleEl = target && typeof target.closest === 'function' ? target.closest('.sf-handle') : null;
    if (handleEl && overlay.contains(handleEl)) {
      const project = SF.store.get();
      const item = getSingleSelectedVisibleUnlockedItem(project);
      const dir = handleEl.getAttribute('data-dir');
      if (item && dir && /^(nw|n|ne|e|se|s|sw|w)$/.test(dir)) {
        const trackIndex = buildTrackIndex(project);
        const time = currentTime();
        const resolved = resolveItemGeometry(item, trackIndex, time);
        gesture = {
          kind: 'resize',
          pointerId: event.pointerId,
          startClient: { x: event.clientX, y: event.clientY },
          startStage: pt,
          startProject: clone(project),
          itemId: item.id,
          dir: dir,
          geom: {
            x: num(resolved.x, 0),
            y: num(resolved.y, 0),
            width: num(resolved.width, 0),
            height: num(resolved.height, 0)
          },
          rotation: num(resolved.rotation, 0),
          scaleX: itemScaleX(resolved),
          scaleY: itemScaleY(resolved),
          snapTargets: collectSnapTargets(project, new Set([item.id])),
          activated: false,
          applied: false,
          coalesceKey: nextCoalesceKey('resize', event.pointerId),
          guides: { v: null, h: null },
          lastResize: null
        };
        capturePointer(event.pointerId);
        return;
      }
    }

    const project = SF.store.get();
    const hit = hitTestItem(pt, project);
    if (hit) {
      if (hit.locked) {
        gesture = {
          kind: 'marquee',
          pointerId: event.pointerId,
          startClient: { x: event.clientX, y: event.clientY },
          startStage: pt,
          lockedHitId: hit.id,
          startSelection: (SF.store.getSelection() || []).slice(),
          activated: false,
          rect: null
        };
        capturePointer(event.pointerId);
        return;
      }

      const selectedBefore = (SF.store.getSelection() || []).slice();
      const wasSelected = selectedBefore.indexOf(hit.id) >= 0;
      let shiftClickId = null;
      if (event.shiftKey) {
        shiftClickId = hit.id;
      } else if (!wasSelected) {
        SF.store.setSelection([hit.id], 'replace');
      }

      gesture = {
        kind: 'item',
        pointerId: event.pointerId,
        startClient: { x: event.clientX, y: event.clientY },
        startStage: pt,
        startProject: clone(SF.store.get()),
        clickedId: hit.id,
        shiftClickId: shiftClickId,
        collapseOnClick: !event.shiftKey && wasSelected && selectedBefore.length > 1,
        activated: false,
        applied: false,
        coalesceKey: nextCoalesceKey('drag', event.pointerId),
        guides: { v: null, h: null }
      };
      capturePointer(event.pointerId);
      return;
    }

    gesture = {
      kind: 'marquee',
      pointerId: event.pointerId,
      startClient: { x: event.clientX, y: event.clientY },
      startStage: pt,
      lockedHitId: null,
      startSelection: (SF.store.getSelection() || []).slice(),
      activated: false,
      rect: null
    };
    capturePointer(event.pointerId);
  }

  function onPointerMove(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    if (event.cancelable) event.preventDefault();
    const g = gesture;

    if (g.kind === 'pan') {
      const dx = event.clientX - g.startClient.x;
      const dy = event.clientY - g.startClient.y;
      g.applied = g.applied || dx !== 0 || dy !== 0;
      viewport.scrollLeft = g.startScroll.left - dx;
      viewport.scrollTop = g.startScroll.top - dy;
      return;
    }

    if (!g.activated) {
      const dist = Math.hypot(event.clientX - g.startClient.x, event.clientY - g.startClient.y);
      if (dist < DRAG_THRESHOLD_PX) return;
      g.activated = true;
      if (g.kind === 'item') beginItemDrag(g, event);
    }

    const pt = clientToStage(event.clientX, event.clientY);
    let updated = false;
    if (g.kind === 'item') {
      updated = updateItemDrag(g, pt, event);
    } else if (g.kind === 'resize') {
      updated = updateResize(g, pt, event);
    } else if (g.kind === 'marquee') {
      updated = updateMarquee(g, pt);
    }
    if (!updated) redrawOverlay();
  }

  function finishGesture(g, event) {
    releasePointer(g.pointerId);
    if (g.kind === 'pan') {
      updateCursor();
      redrawOverlay();
      return;
    }

    if (g.kind === 'item') {
      if (!g.activated) {
        if (g.shiftClickId !== null && g.shiftClickId !== undefined) {
          SF.store.setSelection([g.shiftClickId], 'toggle');
        } else if (g.collapseOnClick && g.clickedId) {
          SF.store.setSelection([g.clickedId], 'replace');
        }
      } else {
        const finalDrag = g.lastDrag || { dx: 0, dy: 0 };
        if (g.dragItems && g.dragItems.length &&
            (Math.abs(finalDrag.dx) > 1e-7 || Math.abs(finalDrag.dy) > 1e-7)) {
          commitMove(g, finalDrag.dx, finalDrag.dy);
        }
        if (typeof SF.store.endCoalesce === 'function') SF.store.endCoalesce();
        if (g.previewProject) renderStoreScene();
      }
      updateCursor();
      redrawOverlay();
      return;
    }

    if (g.kind === 'resize') {
      if (g.lastResize && !resizeMatchesGeomStart(g.lastResize, g.geom)) {
        commitResize(g, g.lastResize);
      }
      if (typeof SF.store.endCoalesce === 'function') SF.store.endCoalesce();
      if (g.previewProject) renderStoreScene();
      updateCursor();
      redrawOverlay();
      return;
    }

    if (g.kind === 'marquee') {
      if (!g.activated) {
        if (g.lockedHitId) {
          SF.store.setSelection([g.lockedHitId], event && event.shiftKey ? 'toggle' : 'replace');
        } else {
          SF.store.setSelection([], 'replace');
        }
      } else if (g.rect) {
        const project = SF.store.get();
        const trackIndex = buildTrackIndex(project);
        const time = currentTime();
        const ids = [];
        if (project && Array.isArray(project.items)) {
          for (const item of project.items) {
            if (!item || item.hidden || item.locked) continue;
            const b = itemBounds(resolveItemGeometry(item, trackIndex, time));
            if (rectsIntersect(g.rect, { x: b.x, y: b.y, w: b.w, h: b.h })) ids.push(item.id);
          }
        }
        if (event && event.shiftKey) {
          const base = Array.isArray(g.startSelection) ? g.startSelection : [];
          SF.store.setSelection(Array.from(new Set(base.concat(ids))), 'replace');
        } else {
          SF.store.setSelection(ids, 'replace');
        }
      }
      updateCursor();
      redrawOverlay();
    }
  }

  function onPointerUp(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    if (event.cancelable) event.preventDefault();
    const g = gesture;
    gesture = null;
    finishGesture(g, event);
  }

  function cancelActiveGesture(restore) {
    if (!gesture) return false;
    const g = gesture;
    gesture = null;
    if (g.kind === 'pan' && restore !== false) {
      viewport.scrollLeft = g.startScroll.left;
      viewport.scrollTop = g.startScroll.top;
    }
    releasePointer(g.pointerId);
    if ((g.kind === 'item' || g.kind === 'resize') && typeof SF.store.endCoalesce === 'function') {
      SF.store.endCoalesce();
    }
    if (g.previewProject) renderStoreScene();
    updateCursor();
    redrawOverlay();
    return true;
  }

  function onPointerCancel(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    cancelActiveGesture(true);
  }

  function onLostCapture(event) {
    if (!gesture || event.pointerId !== gesture.pointerId) return;
    cancelActiveGesture(true);
  }

  function onWheel(event) {
    if (!initialized || !viewport || !stage) return;
    if (!event.ctrlKey && !event.metaKey) return;
    if (event.cancelable) event.preventDefault();
    if (!Number.isFinite(event.deltaY) || event.deltaY === 0) return;
    const unitScale = event.deltaMode === 1 ? 0.05 : (event.deltaMode === 2 ? 1 : 0.0015);
    const factor = Math.exp(-event.deltaY * unitScale);
    const next = clamp(zoom * factor, MIN_ZOOM, MAX_ZOOM);
    applyZoom(next, {
      fit: false,
      anchorClient: { x: event.clientX, y: event.clientY }
    });
  }

  function isSpaceEvent(event) {
    return event.code === 'Space' || event.key === ' ' || event.key === 'Spacebar';
  }

  function onKeyDown(event) {
    if (event.key === 'Escape' && gesture) {
      if (event.cancelable) event.preventDefault();
      if (typeof event.stopImmediatePropagation === 'function') event.stopImmediatePropagation();
      else if (typeof event.stopPropagation === 'function') event.stopPropagation();
      cancelActiveGesture(true);
      return;
    }
    if (isEditableTarget(event.target)) return;
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    if (!isSpaceEvent(event)) return;
    spaceHeld = true;
    updateCursor();
  }

  function onKeyUp(event) {
    if (!isSpaceEvent(event)) return;
    spaceHeld = false;
    updateCursor();
  }

  function onWindowBlur() {
    spaceHeld = false;
    if (gesture) cancelActiveGesture(true);
    updateCursor();
  }

  function preventMiddleClick(event) {
    if (event.button === 1 && event.cancelable) event.preventDefault();
  }

  function setupGeometry() {
    viewport.style.position = 'relative';
    viewport.style.display = 'flex';
    viewport.style.overflow = 'auto';
    viewport.style.boxSizing = 'border-box';
    viewport.style.minWidth = '0';
    viewport.style.maxWidth = '100%';
    viewport.style.minHeight = '0';
    viewport.style.overscrollBehavior = 'contain';
    viewport.style.userSelect = 'none';
    viewport.style.touchAction = 'none';

    scaler.style.position = 'relative';
    scaler.style.margin = 'auto';
    scaler.style.flex = '0 0 auto';
    scaler.style.boxSizing = 'content-box';

    stage.style.position = 'absolute';
    stage.style.left = '0';
    stage.style.top = '0';
    stage.style.width = STAGE_W + 'px';
    stage.style.height = STAGE_H + 'px';
    stage.style.transformOrigin = '0 0';
    stage.style.touchAction = 'none';

    overlay.style.position = 'absolute';
    overlay.style.left = '0';
    overlay.style.top = '0';
    overlay.style.width = STAGE_W + 'px';
    overlay.style.height = STAGE_H + 'px';
    overlay.style.pointerEvents = 'auto';
    overlay.style.touchAction = 'none';
    overlay.style.userSelect = 'none';
    setScalerGeometry();
  }

  function bindEvents() {
    viewport.addEventListener('pointerdown', onPointerDown);
    viewport.addEventListener('pointermove', onPointerMove);
    viewport.addEventListener('pointerup', onPointerUp);
    viewport.addEventListener('pointercancel', onPointerCancel);
    viewport.addEventListener('lostpointercapture', onLostCapture);
    viewport.addEventListener('wheel', onWheel, { passive: false });
    viewport.addEventListener('auxclick', preventMiddleClick);
    viewport.addEventListener('dragstart', function (event) { event.preventDefault(); });

    if (zoomOutBtn) zoomOutBtn.addEventListener('click', function () { zoomOut(); });
    if (zoomFitBtn) zoomFitBtn.addEventListener('click', function () { fit(); });
    if (zoomInBtn) zoomInBtn.addEventListener('click', function () { zoomIn(); });

    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('blur', onWindowBlur);
  }

  function handleProjectChange(detail) {
    if (gesture) {
      const reason = detail && detail.reason;
      const source = detail && detail.source;
      if (reason === 'undo' || reason === 'redo' || reason === 'replace' || source !== 'stage') {
        const g = gesture;
        gesture = null;
        releasePointer(g.pointerId);
        if (g.previewProject) renderStoreScene();
        updateCursor();
      }
    }
    redrawOverlay();
  }

  function init() {
    if (initialized) return;
    if (typeof document === 'undefined') return;
    viewport = document.getElementById('sf-stage-viewport');
    scaler = document.getElementById('sf-stage-scaler');
    stage = document.getElementById('sf-stage');
    sceneEl = document.getElementById('sf-scene');
    overlay = document.getElementById('sf-overlay');
    zoomLabel = document.getElementById('sf-zoom-label');
    zoomOutBtn = document.getElementById('sf-zoom-out');
    zoomFitBtn = document.getElementById('sf-zoom-fit');
    zoomInBtn = document.getElementById('sf-zoom-in');
    if (!viewport || !scaler || !stage || !overlay) return;

    initialized = true;
    while (overlay.firstChild) overlay.removeChild(overlay.firstChild);
    setupGeometry();
    bindEvents();

    const saved = readSavedZoom();
    if (saved !== null) {
      fitMode = false;
      applyZoom(saved, { fit: false, persist: false });
    } else {
      fitMode = true;
      fit();
    }

    if (SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('selection:change', redrawOverlay);
      SF.bus.on('project:change', handleProjectChange);
      SF.bus.on('time:change', redrawOverlay);
    }

    redrawOverlay();

    if (typeof ResizeObserver !== 'undefined') {
      resizeObserver = new ResizeObserver(function () {
        if (!viewport) return;
        const w = viewport.clientWidth;
        const h = viewport.clientHeight;
        if (!w || !h) return;
        if (lastObservedSize && lastObservedSize.w === w && lastObservedSize.h === h) return;
        lastObservedSize = { w: w, h: h };
        if (fitMode) fit();
      });
      resizeObserver.observe(viewport);
    } else {
      window.addEventListener('resize', function () {
        if (!viewport) return;
        const w = viewport.clientWidth;
        const h = viewport.clientHeight;
        if (!w || !h) return;
        if (lastObservedSize && lastObservedSize.w === w && lastObservedSize.h === h) return;
        lastObservedSize = { w: w, h: h };
        if (fitMode) fit();
      });
    }
  }

  SF.stage = {
    init: init,
    fit: fit,
    zoomFit: fit,
    getZoom: function () { return zoom; },
    setZoom: setZoom,
    zoomIn: zoomIn,
    zoomOut: zoomOut,
    zoomBy: zoomBy,
    cancelGesture: function () { return cancelActiveGesture(true); },
    isGestureActive: function () { return !!gesture; }
  };

  SF.modules.stage = { init: init };
})();
