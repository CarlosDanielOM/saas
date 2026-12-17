/* StreamForge DeepSeek - timeline module */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};

  var FALLBACK_KEY_PROPS = ['x', 'y', 'width', 'height', 'opacity', 'rotation', 'scaleX', 'scaleY', 'fontSize'];
  var PROP_LABELS = {
    x: 'X',
    y: 'Y',
    width: 'Width',
    height: 'Height',
    opacity: 'Opacity',
    rotation: 'Rotation',
    scaleX: 'Scale X',
    scaleY: 'Scale Y',
    fontSize: 'Font size'
  };
  var EASINGS = ['linear', 'easeIn', 'easeOut', 'easeInOut'];
  var EASING_LABELS = {
    linear: 'Linear',
    easeIn: 'Ease in',
    easeOut: 'Ease out',
    easeInOut: 'Ease in-out'
  };
  var FRAME_MS = 1000 / 30;
  var MIN_DURATION = 500;
  var MAX_DURATION = 600000;
  var TIMELINE_INSET = 16;
  var TRACK_HEIGHT = 46;

  var time = 0;
  var duration = 30000;
  var playing = false;
  var rafId = null;
  var lastFrameNow = 0;
  var initialized = false;
  var mounts = null;
  var selectedKeyId = null;
  var layoutWidth = 0;
  var bodyWidth = 0;
  var propOptionsKey = '';
  var keyEditor = null;
  var dragState = null;
  var suppressKeyClick = false;
  var gestureSeq = 0;
  var lastPlayIcon = null;

  function clamp(n, min, max) {
    if (SF.util && typeof SF.util.clamp === 'function') return SF.util.clamp(n, min, max);
    return Math.min(max, Math.max(min, n));
  }

  function getPlotMetrics(width) {
    var w = Number(width);
    if (!isFinite(w) || w <= 0) w = 0;
    var inset = w > 0 ? Math.min(TIMELINE_INSET, Math.max(0, w / 4)) : 0;
    return { width: w, inset: inset, plotWidth: Math.max(0, w - inset * 2) };
  }

  function ratioToX(ratio, width) {
    var metrics = getPlotMetrics(width);
    var pct = clamp(Number(ratio) || 0, 0, 1);
    return metrics.inset + pct * metrics.plotWidth;
  }

  function timeToX(ms, width, totalDuration) {
    var total = totalDuration === undefined ? duration : totalDuration;
    var pct = total > 0 ? clamp((Number(ms) || 0) / total, 0, 1) : 0;
    return ratioToX(pct, width);
  }

  function xToRatio(clientX, rect) {
    if (!rect || !(rect.width > 0)) return 0;
    var metrics = getPlotMetrics(rect.width);
    if (metrics.plotWidth <= 0) return 0;
    return clamp((clientX - rect.left - metrics.inset) / metrics.plotWidth, 0, 1);
  }

  function measureLayoutWidth() {
    var w = 0;
    if (mounts && mounts.tracks) w = mounts.tracks.clientWidth;
    if ((!isFinite(w) || w <= 0) && mounts && mounts.body) w = mounts.body.clientWidth;
    if (mounts && mounts.body) bodyWidth = mounts.body.clientWidth || 0;
    return isFinite(w) && w > 0 ? w : 0;
  }

  function syncRulerWidth() {
    if (!mounts || !mounts.ruler) return;
    if (layoutWidth > 0) {
      mounts.ruler.style.width = layoutWidth + 'px';
      mounts.ruler.style.minWidth = '0';
    } else {
      mounts.ruler.style.width = '100%';
    }
  }

  function formatTime(ms) {
    if (SF.util && typeof SF.util.formatTime === 'function') return SF.util.formatTime(ms);
    var total = Math.max(0, Number(ms) || 0);
    var minutes = Math.floor(total / 60000);
    var seconds = Math.floor((total % 60000) / 1000);
    var centis = Math.floor((total % 1000) / 10);
    return String(minutes).padStart(2, '0') + ':' + String(seconds).padStart(2, '0') + '.' + String(centis).padStart(2, '0');
  }

  var uidFallback = 0;
  function uid(prefix) {
    if (SF.util && typeof SF.util.uid === 'function') return SF.util.uid(prefix);
    uidFallback += 1;
    return prefix + '_' + Date.now().toString(36) + uidFallback.toString(36);
  }

  function notify(message, kind) {
    if (SF.bus && typeof SF.bus.emit === 'function') {
      SF.bus.emit('toast', { message: message, kind: kind || 'info' });
    } else if (SF.shell && typeof SF.shell.toast === 'function') {
      SF.shell.toast(message, kind || 'info');
    }
  }

  function debounce(fn, ms) {
    if (SF.util && typeof SF.util.debounce === 'function') return SF.util.debounce(fn, ms);
    var timer = null;
    return function () {
      var args = arguments;
      var ctx = this;
      if (timer) clearTimeout(timer);
      timer = setTimeout(function () {
        timer = null;
        fn.apply(ctx, args);
      }, ms);
    };
  }

  function getProject() {
    return SF.store && typeof SF.store.get === 'function' ? SF.store.get() : null;
  }

  function getSelection() {
    return SF.store && typeof SF.store.getSelection === 'function' ? SF.store.getSelection() : [];
  }

  function keyPropsList() {
    if (SF.schema && Array.isArray(SF.schema.KEY_PROPS)) return SF.schema.KEY_PROPS.slice();
    return FALLBACK_KEY_PROPS.slice();
  }

  function isValidProp(property) {
    return keyPropsList().indexOf(property) >= 0;
  }

  function clampDuration(n) {
    var value = Number(n);
    if (!isFinite(value)) return 30000;
    return clamp(value, MIN_DURATION, MAX_DURATION);
  }

  function setStyles(el, map) {
    if (!el) return;
    for (var key in map) {
      if (Object.prototype.hasOwnProperty.call(map, key)) el.style[key] = map[key];
    }
  }

  function iconHtml(name, size) {
    try {
      if (typeof SF.icon === 'function') return SF.icon(name, size);
    } catch (err) {
      if (window.console && console.error) console.error(err);
    }
    return '';
  }

  function formatValue(value) {
    if (typeof value !== 'number' || !isFinite(value)) return String(value);
    var rounded = Math.round(value * 10000) / 10000;
    if (Object.is && Object.is(rounded, -0)) rounded = 0;
    return String(rounded);
  }

  function formatRulerTime(ms) {
    var step = arguments.length > 1 ? arguments[1] : 1000;
    var decimals = 0;
    if (step % 1000 !== 0) decimals = step % 100 === 0 ? 1 : 2;
    var totalSec = Math.max(0, ms) / 1000;
    var minutes = Math.floor(totalSec / 60 + 1e-9);
    var sec = totalSec - minutes * 60;
    if (decimals === 0) {
      var whole = Math.floor(sec + 1e-6);
      return minutes + ':' + (whole < 10 ? '0' : '') + whole;
    }
    var text = sec.toFixed(decimals);
    if (sec < 10) text = '0' + text;
    return minutes + ':' + text;
  }

  function findItem(project, itemId) {
    if (!project || !Array.isArray(project.items)) return null;
    for (var i = 0; i < project.items.length; i++) {
      if (project.items[i] && project.items[i].id === itemId) return project.items[i];
    }
    return null;
  }

  function findTrack(project, itemId, property) {
    if (!project || !project.timeline || !Array.isArray(project.timeline.tracks)) return null;
    var tracks = project.timeline.tracks;
    for (var i = 0; i < tracks.length; i++) {
      if (tracks[i] && tracks[i].itemId === itemId && tracks[i].property === property) return tracks[i];
    }
    return null;
  }

  function findTrackKey(project, keyId) {
    if (!project || !project.timeline || !Array.isArray(project.timeline.tracks)) return null;
    var tracks = project.timeline.tracks;
    for (var i = 0; i < tracks.length; i++) {
      var track = tracks[i];
      if (!track || !Array.isArray(track.keys)) continue;
      for (var j = 0; j < track.keys.length; j++) {
        if (track.keys[j] && track.keys[j].id === keyId) {
          return { track: track, key: track.keys[j], keyIndex: j };
        }
      }
    }
    return null;
  }

  function keyInfo(project, keyId) {
    var found = findTrackKey(project, keyId);
    if (!found) return null;
    return {
      track: found.track,
      key: found.key,
      keyIndex: found.keyIndex,
      item: findItem(project, found.track.itemId)
    };
  }

  function baseValue(item, property) {
    if (!item) return undefined;
    if (property === 'fontSize') {
      if (item.type !== 'text' || !item.text) return undefined;
      var fontSize = item.text.fontSize;
      return typeof fontSize === 'number' && isFinite(fontSize) ? fontSize : undefined;
    }
    if (property === 'x' || property === 'y' || property === 'width' || property === 'height' ||
        property === 'opacity' || property === 'rotation' || property === 'scaleX' || property === 'scaleY') {
      var raw = item[property];
      return typeof raw === 'number' && isFinite(raw) ? raw : undefined;
    }
    return undefined;
  }

  function byKeyTime(a, b) {
    return (a && a.time ? a.time : 0) - (b && b.time ? b.time : 0);
  }

  function sortKeys(keys) {
    if (Array.isArray(keys)) keys.sort(byKeyTime);
  }

  function ease(easing, p) {
    if (easing === 'easeIn') return p * p;
    if (easing === 'easeOut') return 1 - (1 - p) * (1 - p);
    if (easing === 'easeInOut') return p < 0.5 ? 2 * p * p : 1 - Math.pow(-2 * p + 2, 2) / 2;
    return p;
  }

  function resolveValue(project, item, property, timeMs) {
    var base = baseValue(item, property);
    if (base === undefined) return undefined;
    var track = findTrack(project, item.id, property);
    if (!track || !Array.isArray(track.keys) || track.keys.length === 0) return base;
    var keys = track.keys.slice().sort(byKeyTime);
    if (timeMs <= keys[0].time) return keys[0].value;
    if (timeMs >= keys[keys.length - 1].time) return keys[keys.length - 1].value;
    for (var i = 0; i < keys.length - 1; i++) {
      var a = keys[i];
      var b = keys[i + 1];
      if (timeMs >= a.time && timeMs <= b.time) {
        var span = b.time - a.time;
        if (span <= 0) return b.value;
        var p = ease(a.easing, (timeMs - a.time) / span);
        return a.value + (b.value - a.value) * p;
      }
    }
    return base;
  }

  function snapTime(ms, maxTime) {
    var snapped = Math.round(ms / FRAME_MS) * FRAME_MS;
    return clamp(snapped, 0, maxTime);
  }

  function keyAriaLabel(item, property, key) {
    var itemName = item ? (item.name || 'Untitled') : '(Missing item)';
    var propLabel = PROP_LABELS[property] || property;
    var easeLabel = EASING_LABELS[key.easing] || key.easing;
    return itemName + ' ' + propLabel + ' keyframe at ' + formatTime(key.time) +
      ', value ' + formatValue(key.value) + ', ' + easeLabel;
  }

  function isTrackVisible(project, track) {
    var selection = getSelection();
    if (!selection.length) return true;
    return selection.indexOf(track.itemId) >= 0;
  }

  function isKeyVisible(project, keyId) {
    var info = keyInfo(project, keyId);
    if (!info) return false;
    return isTrackVisible(project, info.track);
  }

  function emitTime() {
    if (SF.bus && typeof SF.bus.emit === 'function') {
      SF.bus.emit('time:change', { time: time, playing: playing });
    }
  }

  function stopRaf() {
    if (rafId !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafId);
    }
    rafId = null;
  }

  function nowMs() {
    return typeof performance !== 'undefined' && typeof performance.now === 'function' ? performance.now() : Date.now();
  }

  function tick(now) {
    rafId = null;
    if (!playing) return;
    if (typeof now !== 'number' || !isFinite(now)) now = nowMs();
    var dt = now - lastFrameNow;
    if (!isFinite(dt) || dt < 0) dt = 0;
    if (dt > 500) dt = 500;
    lastFrameNow = now;

    var project = getProject();
    var loop = project && project.timeline ? !!project.timeline.loop : true;
    var d = duration > 0 ? duration : 30000;
    var ended = false;

    time += dt;
    if (loop) {
      time = time % d;
      if (time < 0) time += d;
    } else if (time >= d) {
      time = d;
      ended = true;
    }

    if (SF.events && typeof SF.events.advance === 'function') {
      try {
        SF.events.advance(time, now);
      } catch (err) {
        if (window.console && console.error) console.error(err);
      }
    }

    if (ended) {
      stopRaf();
      playing = false;
    }
    updatePlayButton();
    updateTimeUI();
    emitTime();
    if (SF.bus && typeof SF.bus.emit === 'function') {
      SF.bus.emit('runtime:change', {});
    }
    if (ended) return;

    if (playing) rafId = requestAnimationFrame(tick);
  }

  function setTime(ms, options) {
    options = options || {};
    var next = Number(ms);
    if (!isFinite(next)) next = time;
    var d = duration > 0 ? duration : 30000;
    time = clamp(next, 0, d);
    updateTimeUI();
    if (options.emit !== false) emitTime();
    return time;
  }

  function play() {
    if (playing) return;
    var project = getProject();
    var loop = project && project.timeline ? !!project.timeline.loop : true;
    if (!loop && time >= duration) time = 0;
    playing = true;
    lastFrameNow = nowMs();
    updateTimeUI();
    updatePlayButton();
    emitTime();
    if (typeof requestAnimationFrame === 'function') rafId = requestAnimationFrame(tick);
  }

  function pause() {
    if (!playing) return;
    stopRaf();
    playing = false;
    updatePlayButton();
    emitTime();
  }

  function toggle() {
    if (playing) pause();
    else play();
  }

  function updatePlayButton() {
    if (!mounts || !mounts.playToggle) return;
    var label = playing ? 'Pause' : 'Play';
    var iconName = playing ? 'pause' : 'play';
    mounts.playToggle.setAttribute('aria-label', label);
    mounts.playToggle.title = label;
    if (lastPlayIcon !== iconName) {
      lastPlayIcon = iconName;
      var html = iconHtml(iconName, 18);
      if (html) mounts.playToggle.innerHTML = html;
      else mounts.playToggle.textContent = playing ? '\u275A\u275A' : '\u25B6';
    }
  }

  function updateTimeUI() {
    if (!mounts) return;
    if (mounts.playhead) {
      var width = layoutWidth || measureLayoutWidth();
      mounts.playhead.style.left = timeToX(time, width) + 'px';
    }
    if (mounts.timeReadout) mounts.timeReadout.textContent = formatTime(time);
    if (mounts.ruler) {
      mounts.ruler.setAttribute('aria-valuemin', '0');
      mounts.ruler.setAttribute('aria-valuemax', String(Math.round(duration)));
      mounts.ruler.setAttribute('aria-valuenow', String(Math.round(time)));
      mounts.ruler.setAttribute('aria-valuetext', formatTime(time));
    }
  }

  function makeTick(tickTime, step, width) {
    var el = document.createElement('div');
    el.className = 'sf-ruler-tick';
    el.setAttribute('aria-hidden', 'true');
    setStyles(el, {
      position: 'absolute',
      left: timeToX(tickTime, width) + 'px',
      top: '0',
      bottom: '0',
      width: '1px'
    });
    var label = document.createElement('span');
    label.textContent = formatRulerTime(tickTime, step);
    var isLast = tickTime >= duration - 0.001;
    setStyles(label, {
      position: 'absolute',
      top: '3px',
      left: isLast ? 'auto' : '4px',
      right: isLast ? '4px' : 'auto',
      whiteSpace: 'nowrap',
      fontSize: '10px',
      lineHeight: '1',
      pointerEvents: 'none'
    });
    el.appendChild(label);
    return el;
  }

  function chooseTickStep(totalMs, widthPx) {
    var maxTicks = Math.max(2, Math.floor(Math.max(160, widthPx) / 68));
    var raw = totalMs / maxTicks;
    var steps = [100, 200, 250, 500, 1000, 2000, 5000, 10000, 15000, 30000, 60000, 120000, 300000];
    for (var i = 0; i < steps.length; i++) {
      if (steps[i] >= raw) return steps[i];
    }
    return 300000;
  }

  function renderRuler() {
    if (!mounts || !mounts.ruler) return;
    var width = layoutWidth > 0 ? layoutWidth : measureLayoutWidth();
    var metrics = getPlotMetrics(width);
    var step = chooseTickStep(duration, metrics.plotWidth);
    mounts.ruler.textContent = '';
    var frag = document.createDocumentFragment();
    var t = 0;
    var guard = 0;
    var lastT = -1;
    while (t <= duration + 0.001 && guard < 500) {
      frag.appendChild(makeTick(t, step, width));
      lastT = t;
      t += step;
      guard += 1;
    }
    if (lastT < duration - 0.001) frag.appendChild(makeTick(duration, step, width));
    mounts.ruler.appendChild(frag);
  }

  function allowedProps(project, selection) {
    var all = keyPropsList();
    var hasText = false;
    if (selection && selection.length) {
      for (var i = 0; i < selection.length; i++) {
        var item = findItem(project, selection[i]);
        if (item && item.type === 'text') {
          hasText = true;
          break;
        }
      }
    } else if (project && Array.isArray(project.items)) {
      for (var j = 0; j < project.items.length; j++) {
        if (project.items[j] && project.items[j].type === 'text') {
          hasText = true;
          break;
        }
      }
    }
    return all.filter(function (prop) {
      return prop !== 'fontSize' || hasText;
    });
  }

  function updatePropertyOptions(project) {
    if (!mounts || !mounts.keyProp) return;
    var props = allowedProps(project, getSelection());
    var signature = props.join('|');
    if (signature === propOptionsKey) return;
    propOptionsKey = signature;
    var previous = mounts.keyProp.value;
    mounts.keyProp.textContent = '';
    var frag = document.createDocumentFragment();
    props.forEach(function (prop) {
      var opt = document.createElement('option');
      opt.value = prop;
      opt.textContent = PROP_LABELS[prop] || prop;
      frag.appendChild(opt);
    });
    mounts.keyProp.appendChild(frag);
    if (previous && props.indexOf(previous) >= 0) mounts.keyProp.value = previous;
    else mounts.keyProp.value = props.indexOf('opacity') >= 0 ? 'opacity' : (props[0] || '');
  }

  function renderTracks(project) {
    if (!mounts || !mounts.tracks) return;
    var container = mounts.tracks;
    container.textContent = '';
    var selection = getSelection();
    var selectedSet = {};
    selection.forEach(function (id) { selectedSet[id] = true; });
    var tracks = (project.timeline.tracks || []).filter(function (track) {
      return selection.length === 0 || !!selectedSet[track.itemId];
    });
    if (!tracks.length) {
      var empty = document.createElement('div');
      empty.className = 'sf-empty';
      empty.textContent = selection.length
        ? 'No keyframed tracks for the selected item. Choose a property and add a key.'
        : 'No keyframed tracks yet. Select an item, choose a property, and add a key.';
      setStyles(empty, { padding: '12px 10px', fontSize: '12px', lineHeight: '1.4' });
      container.appendChild(empty);
      layoutWidth = measureLayoutWidth();
      syncRulerWidth();
      return;
    }

    var selectedInfo = selectedKeyId ? keyInfo(project, selectedKeyId) : null;
    var selectedTrackId = selectedInfo ? selectedInfo.track.id : null;
    var frag = document.createDocumentFragment();
    var pendingKeys = [];

    tracks.forEach(function (track) {
      var item = findItem(project, track.itemId);
      var itemName = item ? (item.name || 'Untitled') : '(Missing item)';
      var propLabel = PROP_LABELS[track.property] || track.property;

      var row = document.createElement('div');
      row.className = 'sf-track';
      row.setAttribute('data-item-id', track.itemId);
      row.setAttribute('data-property', track.property);
      row.setAttribute('data-track-id', track.id);
      if (selectedTrackId && selectedTrackId === track.id) row.classList.add('is-selected');
      setStyles(row, {
        position: 'relative',
        display: 'block',
        height: TRACK_HEIGHT + 'px',
        minWidth: '0',
        width: '100%',
        boxSizing: 'border-box',
        padding: '0',
        margin: '0 0 3px',
        flex: '0 0 auto',
        borderLeftWidth: '0',
        borderRightWidth: '0',
        overflow: 'visible'
      });

      var label = document.createElement('div');
      label.className = 'sf-chip sf-track-label';
      label.title = itemName + ' \u00B7 ' + propLabel;
      setStyles(label, {
        position: 'absolute',
        left: TIMELINE_INSET + 'px',
        top: '1px',
        height: '14px',
        maxWidth: 'calc(100% - ' + (TIMELINE_INSET * 2) + 'px)',
        overflow: 'hidden',
        textOverflow: 'ellipsis',
        whiteSpace: 'nowrap',
        pointerEvents: 'none',
        zIndex: '0',
        fontSize: '10px',
        lineHeight: '12px',
        padding: '0 6px',
        boxSizing: 'border-box'
      });
      var nameSpan = document.createElement('span');
      nameSpan.textContent = itemName;
      nameSpan.style.fontWeight = '600';
      var sep = document.createElement('span');
      sep.className = 'sf-label';
      sep.textContent = ' \u00B7 ';
      var propSpan = document.createElement('span');
      propSpan.className = 'sf-label';
      propSpan.textContent = propLabel;
      label.appendChild(nameSpan);
      label.appendChild(sep);
      label.appendChild(propSpan);
      row.appendChild(label);

      var lane = document.createElement('div');
      lane.className = 'sf-track-lane';
      setStyles(lane, {
        position: 'absolute',
        left: '0',
        right: '0',
        top: '19px',
        bottom: '1px',
        touchAction: 'none',
        cursor: 'ew-resize',
        zIndex: '1'
      });

      var keys = Array.isArray(track.keys) ? track.keys.slice().sort(byKeyTime) : [];
      keys.forEach(function (key) {
        var keyEl = document.createElement('button');
        keyEl.type = 'button';
        keyEl.className = 'sf-key';
        keyEl.setAttribute('data-key-id', key.id);
        if (key.id === selectedKeyId) keyEl.classList.add('is-selected');
        keyEl.setAttribute('aria-pressed', key.id === selectedKeyId ? 'true' : 'false');
        setStyles(keyEl, {
          position: 'absolute',
          left: '0px',
          top: '50%',
          translate: 'none',
          transform: 'translate(-50%, -50%) rotate(45deg)',
          width: '18px',
          height: '18px',
          padding: '0',
          touchAction: 'none',
          cursor: 'grab',
          zIndex: '2'
        });
        var aria = keyAriaLabel(item, track.property, key);
        keyEl.setAttribute('aria-label', aria);
        keyEl.title = aria + ' \u2014 drag or use Left/Right arrows; Enter edits value; Delete removes';
        pendingKeys.push({ el: keyEl, time: key.time });
        lane.appendChild(keyEl);
      });

      row.appendChild(lane);
      frag.appendChild(row);
    });

    container.appendChild(frag);
    layoutWidth = measureLayoutWidth();
    syncRulerWidth();
    pendingKeys.forEach(function (entry) {
      entry.el.style.left = timeToX(entry.time, layoutWidth) + 'px';
    });
  }

  function configureValueInput(el, prop) {
    var min = null;
    var max = null;
    var step = 'any';
    if (prop === 'opacity') {
      min = '0';
      max = '1';
      step = '0.05';
    } else if (prop === 'width' || prop === 'height') {
      min = '0';
      step = '1';
    } else if (prop === 'fontSize') {
      min = '1';
      step = '1';
    } else if (prop === 'scaleX' || prop === 'scaleY') {
      step = '0.05';
    } else {
      step = '1';
    }
    if (min !== null) el.setAttribute('min', min); else el.removeAttribute('min');
    if (max !== null) el.setAttribute('max', max); else el.removeAttribute('max');
    el.setAttribute('step', step);
  }

  function clampPropValue(prop, value) {
    if (prop === 'opacity') return clamp(value, 0, 1);
    if (prop === 'width' || prop === 'height') return Math.max(0, value);
    if (prop === 'fontSize') return Math.max(1, value);
    return value;
  }

  function updateEditor() {
    if (!keyEditor || !initialized) return;
    var project = getProject();
    var info = selectedKeyId && project ? keyInfo(project, selectedKeyId) : null;
    if (!info) {
      keyEditor.root.hidden = true;
      keyEditor.root.style.display = 'none';
      keyEditor.valueEl.disabled = true;
      keyEditor.easingEl.disabled = true;
      keyEditor.lastKeyId = null;
      return;
    }
    keyEditor.valueEl.disabled = false;
    keyEditor.easingEl.disabled = false;
    keyEditor.root.hidden = false;
    keyEditor.root.style.display = 'flex';
    var prop = info.track.property;
    var propLabel = PROP_LABELS[prop] || prop;
    var itemName = info.item ? (info.item.name || 'Untitled') : '(Missing item)';
    keyEditor.timeEl.textContent = 'Key @ ' + formatTime(info.key.time) + ' \u00B7 ' + propLabel;
    keyEditor.timeEl.title = itemName + ' \u00B7 ' + propLabel + ' at ' + formatTime(info.key.time);
    configureValueInput(keyEditor.valueEl, prop);
    var keyChanged = keyEditor.lastKeyId !== info.key.id;
    if (keyChanged || document.activeElement !== keyEditor.valueEl) {
      keyEditor.valueEl.value = formatValue(info.key.value);
    }
    keyEditor.easingEl.value = info.key.easing;
    keyEditor.lastKeyId = info.key.id;
  }

  function updateSelectionVisuals() {
    if (!initialized || !mounts || !mounts.tracks) return;
    var project = getProject();
    var info = selectedKeyId && project ? keyInfo(project, selectedKeyId) : null;
    if (!info) selectedKeyId = null;
    var trackId = info ? info.track.id : null;
    var trackEls = mounts.tracks.querySelectorAll('.sf-track');
    for (var i = 0; i < trackEls.length; i++) {
      var row = trackEls[i];
      var isRowSelected = !!trackId && row.getAttribute('data-track-id') === trackId;
      if (row.classList) row.classList.toggle('is-selected', isRowSelected);
    }
    var keyEls = mounts.tracks.querySelectorAll('.sf-key');
    for (var j = 0; j < keyEls.length; j++) {
      var keyEl = keyEls[j];
      var isSelected = !!selectedKeyId && keyEl.getAttribute('data-key-id') === selectedKeyId;
      if (keyEl.classList) keyEl.classList.toggle('is-selected', isSelected);
      keyEl.setAttribute('aria-pressed', isSelected ? 'true' : 'false');
    }
    updateEditor();
  }

  function findKeyElement(keyId) {
    if (!mounts || !mounts.tracks) return null;
    var keyEls = mounts.tracks.querySelectorAll('.sf-key');
    for (var i = 0; i < keyEls.length; i++) {
      if (keyEls[i].getAttribute('data-key-id') === keyId) return keyEls[i];
    }
    return null;
  }

  function selectKey(keyId, focusEditor) {
    selectedKeyId = keyId;
    updateSelectionVisuals();
    if (focusEditor && keyEditor && !keyEditor.root.hidden) {
      try {
        keyEditor.valueEl.focus();
      } catch (err) { /* ignore */ }
    }
  }

  function render() {
    if (!initialized || !mounts) return;
    var project = getProject();
    if (!project || !project.timeline) return;
    duration = clampDuration(project.timeline.duration);
    if (time > duration) time = duration;
    if (time < 0) time = 0;
    if (selectedKeyId && !findTrackKey(project, selectedKeyId)) selectedKeyId = null;

    updatePlayButton();
    if (mounts.timeReadout) mounts.timeReadout.textContent = formatTime(time);
    if (mounts.durationInput && document.activeElement !== mounts.durationInput) {
      mounts.durationInput.value = String(project.timeline.duration);
    }
    if (mounts.loopToggle) mounts.loopToggle.checked = !!project.timeline.loop;
    updatePropertyOptions(project);

    var active = document.activeElement;
    var focusedKeyId = null;
    if (active && mounts.tracks && mounts.tracks.contains(active) && active.closest) {
      var focusedKey = active.closest('.sf-key');
      if (focusedKey) focusedKeyId = focusedKey.getAttribute('data-key-id');
    }
    var scrollTop = mounts.tracks ? mounts.tracks.scrollTop : 0;

    renderTracks(project);
    renderRuler();
    if (mounts.tracks) mounts.tracks.scrollTop = scrollTop;

    updateTimeUI();
    updateEditor();

    if (focusedKeyId) {
      var target = findKeyElement(focusedKeyId);
      if (target && typeof target.focus === 'function') {
        try { target.focus({ preventScroll: true }); } catch (err) { target.focus(); }
      }
    }
  }

  function moveKeyTo(keyId, nextTime, coalesceKey) {
    try {
      if (SF.store && typeof SF.store.update === 'function') {
        SF.store.update('Move keyframe', function (draft) {
          var found = findTrackKey(draft, keyId);
          if (!found) return;
          found.key.time = clamp(nextTime, 0, draft.timeline.duration);
          sortKeys(found.track.keys);
        }, { label: 'Move keyframe', source: 'timeline', coalesceKey: coalesceKey });
      }
    } catch (err) {
      notify('Could not move keyframe: ' + (err && err.message ? err.message : err), 'error');
    }
  }

  function removeKeyById(keyId) {
    var project = getProject();
    if (!project) return false;
    var found = findTrackKey(project, keyId);
    if (!found) {
      if (selectedKeyId === keyId) selectedKeyId = null;
      updateSelectionVisuals();
      return false;
    }
    var trackId = found.track.id;
    try {
      if (SF.store && typeof SF.store.update === 'function') {
        SF.store.update('Remove keyframe', function (draft) {
          var hit = findTrackKey(draft, keyId);
          if (!hit) return;
          var keys = hit.track.keys;
          for (var i = 0; i < keys.length; i++) {
            if (keys[i].id === keyId) {
              keys.splice(i, 1);
              break;
            }
          }
          if (keys.length === 0) {
            var tracks = draft.timeline.tracks;
            for (var j = 0; j < tracks.length; j++) {
              if (tracks[j].id === trackId) {
                tracks.splice(j, 1);
                break;
              }
            }
          }
        }, { label: 'Remove keyframe', source: 'timeline' });
      }
    } catch (err) {
      notify('Could not remove keyframe: ' + (err && err.message ? err.message : err), 'error');
      return false;
    }
    if (selectedKeyId === keyId) selectedKeyId = null;
    updateSelectionVisuals();
    return true;
  }

  function removeKeyframe(itemId, property, timeMs, tolerance) {
    var project = getProject();
    if (!project) return false;
    var tol = Number(tolerance);
    if (tolerance === undefined || tolerance === null || !isFinite(tol)) tol = 17;
    tol = Math.max(0, tol);
    var targetTime = Number(timeMs);
    if (!isFinite(targetTime)) targetTime = time;
    var track = findTrack(project, itemId, property);
    if (!track || !Array.isArray(track.keys)) return false;
    var best = null;
    var bestDist = Infinity;
    for (var i = 0; i < track.keys.length; i++) {
      var distance = Math.abs(track.keys[i].time - targetTime);
      if (distance <= tol + 1e-9 && distance < bestDist) {
        bestDist = distance;
        best = track.keys[i];
      }
    }
    if (!best) return false;
    return removeKeyById(best.id);
  }

  function addKeysToTargets(targets, selectResult) {
    var project = getProject();
    if (!project) return null;
    var plan = [];
    var failures = [];
    targets.forEach(function (target) {
      var item = findItem(project, target.itemId);
      if (!item) {
        failures.push('item not found');
        return;
      }
      if (!isValidProp(target.property)) {
        failures.push('unknown property');
        return;
      }
      var base = baseValue(item, target.property);
      if (base === undefined) {
        failures.push((item.name || 'Item') + ' has no ' + (PROP_LABELS[target.property] || target.property));
        return;
      }
      var keyTime = clamp(time, 0, project.timeline.duration);
      var value = resolveValue(project, item, target.property, keyTime);
      if (value === undefined || !isFinite(value)) value = base;
      plan.push({ itemId: item.id, property: target.property, time: keyTime, value: value });
    });
    if (!plan.length) {
      notify(failures.length ? 'Cannot add keyframe: ' + failures[0] + '.' : 'Cannot add keyframe.', 'error');
      return null;
    }
    if (failures.length) {
      notify('Skipped ' + failures.length + ' item(s): ' + failures[0] + '.', 'info');
    }

    var lastKeyId = null;
    try {
      if (!SF.store || typeof SF.store.update !== 'function') return null;
      SF.store.update('Add keyframe', function (draft) {
        plan.forEach(function (entry) {
          var track = findTrack(draft, entry.itemId, entry.property);
          if (!track) {
            track = { id: uid('trk'), itemId: entry.itemId, property: entry.property, keys: [] };
            draft.timeline.tracks.push(track);
          }
          var existing = null;
          for (var i = 0; i < track.keys.length; i++) {
            if (Math.abs(track.keys[i].time - entry.time) < 0.5) {
              existing = track.keys[i];
              break;
            }
          }
          if (existing) {
            existing.value = entry.value;
            lastKeyId = existing.id;
          } else {
            var newId = uid('key');
            track.keys.push({ id: newId, time: entry.time, value: entry.value, easing: 'linear' });
            lastKeyId = newId;
          }
          sortKeys(track.keys);
        });
      }, { label: 'Add keyframe', source: 'timeline' });
    } catch (err) {
      notify('Could not add keyframe: ' + (err && err.message ? err.message : err), 'error');
      return null;
    }

    if (lastKeyId) {
      var freshProject = getProject();
      if (selectResult && freshProject && isKeyVisible(freshProject, lastKeyId)) {
        selectedKeyId = lastKeyId;
        updateSelectionVisuals();
      }
    }
    return lastKeyId;
  }

  function addKeyframe(itemId, property) {
    if (!itemId || !property) return null;
    return addKeysToTargets([{ itemId: itemId, property: property }], true);
  }

  function addKeyFromToolbar() {
    var project = getProject();
    if (!project) return;
    var selection = getSelection();
    var items = selection.map(function (id) { return findItem(project, id); }).filter(Boolean);
    if (!items.length) {
      notify('Select an item to add a keyframe.', 'info');
      return;
    }
    var property = mounts && mounts.keyProp && mounts.keyProp.value ? mounts.keyProp.value : 'opacity';
    var targets = items.map(function (item) { return { itemId: item.id, property: property }; });
    addKeysToTargets(targets, true);
  }

  function deleteKeyFromToolbar() {
    var project = getProject();
    if (!project) return;
    if (selectedKeyId && keyInfo(project, selectedKeyId)) {
      removeKeyById(selectedKeyId);
      return;
    }
    var selection = getSelection();
    var items = selection.map(function (id) { return findItem(project, id); }).filter(Boolean);
    if (!items.length) {
      notify('Select an item to remove a keyframe.', 'info');
      return;
    }
    var property = mounts && mounts.keyProp && mounts.keyProp.value ? mounts.keyProp.value : 'opacity';
    var removed = false;
    items.forEach(function (item) {
      if (removeKeyframe(item.id, property, time, 17)) removed = true;
    });
    if (!removed) notify('No keyframe at the playhead.', 'info');
  }

  function updateKeyValue(keyId, value) {
    try {
      if (SF.store && typeof SF.store.update === 'function') {
        SF.store.update('Change keyframe value', function (draft) {
          var found = findTrackKey(draft, keyId);
          if (!found) return;
          found.key.value = value;
        }, {
          label: 'Change keyframe value',
          source: 'timeline',
          coalesceKey: 'timeline:key-value:' + keyId
        });
      }
    } catch (err) {
      notify('Could not change keyframe value: ' + (err && err.message ? err.message : err), 'error');
    }
  }

  function updateKeyEasing(keyId, easing) {
    if (EASINGS.indexOf(easing) < 0) return;
    try {
      if (SF.store && typeof SF.store.update === 'function') {
        SF.store.update('Change keyframe easing', function (draft) {
          var found = findTrackKey(draft, keyId);
          if (!found) return;
          found.key.easing = easing;
        }, {
          label: 'Change keyframe easing',
          source: 'timeline',
          coalesceKey: 'timeline:key-easing:' + keyId
        });
      }
    } catch (err) {
      notify('Could not change keyframe easing: ' + (err && err.message ? err.message : err), 'error');
    }
  }

  function onKeyValueInput(isFinal) {
    if (!keyEditor) return;
    var project = getProject();
    var info = selectedKeyId && project ? keyInfo(project, selectedKeyId) : null;
    if (!info) return;
    var raw = keyEditor.valueEl.value;
    var parsed = Number(raw);
    if (raw === '' || !isFinite(parsed)) {
      if (isFinal) keyEditor.valueEl.value = formatValue(info.key.value);
      return;
    }
    var value = clampPropValue(info.track.property, parsed);
    var keyId = info.key.id;
    updateKeyValue(keyId, value);
    if (isFinal) {
      var fresh = getProject();
      var freshInfo = fresh ? keyInfo(fresh, keyId) : null;
      if (freshInfo) keyEditor.valueEl.value = formatValue(freshInfo.key.value);
    }
  }

  function onEasingChange() {
    if (!keyEditor) return;
    var project = getProject();
    var info = selectedKeyId && project ? keyInfo(project, selectedKeyId) : null;
    if (!info) return;
    var easing = keyEditor.easingEl.value;
    if (EASINGS.indexOf(easing) < 0) {
      keyEditor.easingEl.value = info.key.easing;
      return;
    }
    if (easing === info.key.easing) return;
    updateKeyEasing(info.key.id, easing);
  }

  function onTracksKeyDown(e) {
    if (!mounts || !mounts.tracks) return;
    var target = e.target && e.target.nodeType === 1 ? e.target : (e.target && e.target.parentElement);
    if (!target || !target.closest) return;
    var keyEl = target.closest('.sf-key');
    if (!keyEl || !mounts.tracks.contains(keyEl)) return;
    var keyId = keyEl.getAttribute('data-key-id');
    if (!keyId) return;

    if (e.key === 'Enter') {
      e.preventDefault();
      selectKey(keyId, true);
      return;
    }
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      var project = getProject();
      var info = project ? keyInfo(project, keyId) : null;
      if (!info) return;
      selectedKeyId = keyId;
      updateSelectionVisuals();
      var dir = e.key === 'ArrowRight' ? 1 : -1;
      var frames = e.shiftKey ? Math.round(1000 / FRAME_MS) : 1;
      var base = Math.round(info.key.time / FRAME_MS) * FRAME_MS;
      var next = clamp(base + dir * FRAME_MS * frames, 0, duration);
      moveKeyTo(keyId, next, 'timeline:key-nudge:' + keyId);
      return;
    }
    if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault();
      selectedKeyId = keyId;
      updateSelectionVisuals();
      moveKeyTo(keyId, e.key === 'Home' ? 0 : duration, 'timeline:key-nudge:' + keyId);
      return;
    }
    if (e.key === 'Delete' || e.key === 'Backspace') {
      e.preventDefault();
      removeKeyById(keyId);
    }
  }

  function onTracksClick(e) {
    if (!mounts || !mounts.tracks) return;
    if (suppressKeyClick) {
      suppressKeyClick = false;
      return;
    }
    var target = e.target && e.target.nodeType === 1 ? e.target : (e.target && e.target.parentElement);
    if (!target || !target.closest) return;
    var keyEl = target.closest('.sf-key');
    if (keyEl && mounts.tracks.contains(keyEl)) {
      var keyId = keyEl.getAttribute('data-key-id');
      if (keyId) selectKey(keyId, false);
    }
  }

  function onTracksDblClick(e) {
    if (!mounts || !mounts.tracks) return;
    var target = e.target && e.target.nodeType === 1 ? e.target : (e.target && e.target.parentElement);
    if (!target || !target.closest) return;
    var keyEl = target.closest('.sf-key');
    if (!keyEl || !mounts.tracks.contains(keyEl)) return;
    var keyId = keyEl.getAttribute('data-key-id');
    var project = getProject();
    var info = project ? keyInfo(project, keyId) : null;
    if (!info) return;
    selectKey(keyId, false);
    setTime(info.key.time);
  }

  function beginScrub(el, e) {
    if (!el) return;
    if (e.button !== undefined && e.button !== 0) return;
    var rect = el.getBoundingClientRect();
    if (!rect || rect.width <= 0) return;
    e.preventDefault();
    var onMove = function (ev) {
      if (ev.cancelable) ev.preventDefault();
      setTime(Math.round(xToRatio(ev.clientX, rect) * duration));
    };
    var onUp = function () {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      window.removeEventListener('pointercancel', onUp);
    };
    onMove(e);
    window.addEventListener('pointermove', onMove, { passive: false });
    window.addEventListener('pointerup', onUp);
    window.addEventListener('pointercancel', onUp);
  }

  function startKeyDrag(keyEl, e) {
    if (!keyEl) return;
    if (e.button !== undefined && e.button !== 0) return;
    if (dragState && typeof dragState.cancel === 'function') dragState.cancel();
    var previousSelectedKeyId = selectedKeyId;
    var keyId = keyEl.getAttribute('data-key-id');
    var project = getProject();
    var info = project ? keyInfo(project, keyId) : null;
    if (!info) return;
    var row = keyEl.closest ? keyEl.closest('.sf-track') : null;
    if (!row) return;
    var rect = row.getBoundingClientRect();
    if (!rect || rect.width <= 0) return;
    e.preventDefault();
    if (keyEl.classList) keyEl.classList.add('is-active');
    var gesture = ++gestureSeq;
    var state = {
      keyId: keyId,
      previousSelectedKeyId: previousSelectedKeyId,
      gesture: gesture,
      startTime: info.key.time,
      startLeft: keyEl.style.left || '',
      startClientX: e.clientX,
      rect: rect,
      duration: duration,
      pointerId: e.pointerId,
      moved: false,
      lastTime: info.key.time,
      keyEl: keyEl,
      active: true,
      cancel: null
    };
    dragState = state;

    var currentDragWidth = function () {
      if (layoutWidth > 0) return layoutWidth;
      if (state.rect && state.rect.width > 0) return state.rect.width;
      return 0;
    };

    var currentKeyEl = function () {
      var el = findKeyElement(state.keyId);
      if (el) state.keyEl = el;
      return el || state.keyEl;
    };

    var previewTime = function (nextTime) {
      var el = currentKeyEl();
      if (!el) return;
      el.style.left = timeToX(nextTime, currentDragWidth(), state.duration) + 'px';
    };

    var restoreVisual = function () {
      var el = currentKeyEl();
      if (!el) return;
      el.style.left = state.startLeft || (timeToX(state.startTime, currentDragWidth(), state.duration) + 'px');
    };

    var removeListeners = function () {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      window.removeEventListener('pointercancel', onPointerCancel);
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('blur', onCancel);
      if (state.keyEl && state.keyEl.removeEventListener) state.keyEl.removeEventListener('blur', onCancel);
      var el = currentKeyEl();
      if (el && el.classList) el.classList.remove('is-active');
      state.active = false;
      state.cancel = null;
    };

    var cancel = function () {
      if (!state.active) return;
      removeListeners();
      if (dragState === state) dragState = null;
      restoreVisual();
      selectedKeyId = state.previousSelectedKeyId;
      suppressKeyClick = true;
      updateSelectionVisuals();
    };
    state.cancel = cancel;

    var onMove = function (ev) {
      if (!state.active || dragState !== state) return;
      if (state.pointerId !== undefined && ev.pointerId !== undefined && ev.pointerId !== state.pointerId) return;
      if (ev.cancelable) ev.preventDefault();
      var dx = ev.clientX - state.startClientX;
      if (Math.abs(dx) > 0.5) state.moved = true;
      if (!state.moved) return;
      var plotWidth = getPlotMetrics(state.rect.width).plotWidth;
      if (plotWidth <= 0) return;
      var raw = state.startTime + (dx / plotWidth) * state.duration;
      var next = ev.altKey ? raw : snapTime(raw, state.duration);
      next = clamp(next, 0, state.duration);
      if (Math.abs(next - state.lastTime) < 0.0001) return;
      state.lastTime = next;
      previewTime(next);
    };

    var onUp = function (ev) {
      if (!state.active) return;
      if (state.pointerId !== undefined && ev && ev.pointerId !== undefined && ev.pointerId !== state.pointerId) return;
      var targetTime = state.lastTime;
      var changed = state.moved && Math.abs(targetTime - state.startTime) >= 0.0001;
      if (changed) {
        var liveProject = getProject();
        if (!liveProject || !findTrackKey(liveProject, state.keyId)) changed = false;
      }
      removeListeners();
      if (!changed) {
        if (dragState === state) dragState = null;
        restoreVisual();
        selectedKeyId = state.keyId;
        updateSelectionVisuals();
        return;
      }
      var committed = false;
      try {
        if (SF.store && typeof SF.store.update === 'function') {
          SF.store.update('Move keyframe', function (draft) {
            var found = findTrackKey(draft, state.keyId);
            if (!found) return;
            found.key.time = clamp(targetTime, 0, draft.timeline.duration);
            sortKeys(found.track.keys);
          }, { label: 'Move keyframe', source: 'timeline' });
          committed = true;
        }
      } catch (err) {
        notify('Could not move keyframe: ' + (err && err.message ? err.message : err), 'error');
      }
      if (dragState === state) dragState = null;
      if (!committed) {
        restoreVisual();
        selectedKeyId = state.previousSelectedKeyId;
        updateSelectionVisuals();
        return;
      }
      selectedKeyId = state.keyId;
      render();
    };

    var onPointerCancel = function (ev) {
      if (!state.active) return;
      if (state.pointerId !== undefined && ev && ev.pointerId !== undefined && ev.pointerId !== state.pointerId) return;
      cancel();
    };

    var onCancel = function () {
      if (!state.active) return;
      cancel();
    };

    var onKeyDown = function (ev) {
      if (!state.active) return;
      if (ev.key !== 'Escape' && ev.key !== 'Esc') return;
      if (ev.cancelable) ev.preventDefault();
      ev.stopPropagation();
      if (typeof ev.stopImmediatePropagation === 'function') ev.stopImmediatePropagation();
      cancel();
    };

    window.addEventListener('pointermove', onMove, { passive: false });
    window.addEventListener('pointerup', onUp);
    window.addEventListener('pointercancel', onPointerCancel);
    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('blur', onCancel);
    if (keyEl.addEventListener) keyEl.addEventListener('blur', onCancel);
  }

  function onTracksPointerDown(e) {
    if (!mounts || !mounts.tracks) return;
    suppressKeyClick = false;
    var target = e.target && e.target.nodeType === 1 ? e.target : (e.target && e.target.parentElement);
    if (!target || !target.closest) return;
    var keyEl = target.closest('.sf-key');
    if (keyEl && mounts.tracks.contains(keyEl)) {
      startKeyDrag(keyEl, e);
      return;
    }
    var row = target.closest('.sf-track');
    if (row && mounts.tracks.contains(row)) beginScrub(row, e);
  }

  function onRulerPointerDown(e) {
    if (!mounts || !mounts.ruler) return;
    beginScrub(mounts.ruler, e);
  }

  function onRulerKeyDown(e) {
    var next = null;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      var dir = e.key === 'ArrowRight' ? 1 : -1;
      var step = e.shiftKey ? 1000 : FRAME_MS;
      var base = e.shiftKey ? time : Math.round(time / FRAME_MS) * FRAME_MS;
      next = base + dir * step;
    } else if (e.key === 'PageUp' || e.key === 'PageDown') {
      next = time + (e.key === 'PageUp' ? 1 : -1) * 1000;
    } else if (e.key === 'Home') {
      next = 0;
    } else if (e.key === 'End') {
      next = duration;
    }
    if (next === null) return;
    e.preventDefault();
    setTime(clamp(next, 0, duration));
  }

  function commitDuration(evt) {
    if (!mounts || !mounts.durationInput) return;
    var project = getProject();
    if (!project) return;
    var input = mounts.durationInput;
    var isFinal = !!(evt && evt.type === 'change');
    var raw = Number(input.value);
    if (input.value === '' || !isFinite(raw)) {
      if (isFinal) input.value = String(project.timeline.duration);
      return;
    }
    var next = clamp(Math.round(raw), MIN_DURATION, MAX_DURATION);
    if (next === project.timeline.duration) {
      if (isFinal) input.value = String(project.timeline.duration);
      return;
    }
    try {
      if (!SF.store || typeof SF.store.update !== 'function') return;
      SF.store.update('Change duration', function (draft) {
        draft.timeline.duration = next;
        (draft.timeline.tracks || []).forEach(function (track) {
          var keys = Array.isArray(track.keys) ? track.keys.slice().sort(byKeyTime) : [];
          var out = [];
          keys.forEach(function (key) {
            key.time = clamp(key.time, 0, next);
            if (out.length && Math.abs(key.time - out[out.length - 1].time) < 0.5) return;
            out.push(key);
          });
          track.keys = out;
        });
      }, { label: 'Change duration', source: 'timeline', coalesceKey: 'timeline:duration' });
    } catch (err) {
      notify('Could not change duration: ' + (err && err.message ? err.message : err), 'error');
      if (isFinal) input.value = String(project.timeline.duration);
      return;
    }
    if (isFinal) {
      input.value = String(next);
      if (SF.store && typeof SF.store.endCoalesce === 'function') {
        try { SF.store.endCoalesce(); } catch (err) { /* ignore */ }
      }
    }
  }

  function onLoopChange() {
    if (!mounts || !mounts.loopToggle) return;
    var value = !!mounts.loopToggle.checked;
    var project = getProject();
    if (!project || !project.timeline) return;
    if (!!project.timeline.loop === value) return;
    try {
      if (SF.store && typeof SF.store.update === 'function') {
        SF.store.update('Toggle loop', function (draft) {
          draft.timeline.loop = value;
        }, { label: 'Toggle loop', source: 'timeline' });
      }
    } catch (err) {
      notify('Could not change loop: ' + (err && err.message ? err.message : err), 'error');
      render();
    }
  }

  function onProjectChange(detail) {
    if (!initialized) return;
    var project = getProject();
    if (!project || !project.timeline) return;
    var reason = detail && detail.reason;
    if (reason === 'replace') {
      selectedKeyId = null;
      stopRaf();
      playing = false;
      time = 0;
      duration = clampDuration(project.timeline.duration);
      updatePlayButton();
      updateTimeUI();
      updateEditor();
      render();
      emitTime();
      return;
    }
    duration = clampDuration(project.timeline.duration);
    if (selectedKeyId && !findTrackKey(project, selectedKeyId)) selectedKeyId = null;
    var clamped = false;
    if (time > duration) {
      time = duration;
      clamped = true;
    }
    if (time < 0) {
      time = 0;
      clamped = true;
    }
    if (clamped) {
      if (playing && !project.timeline.loop && time >= duration) {
        stopRaf();
        playing = false;
        updatePlayButton();
      }
      updateTimeUI();
      emitTime();
    }
    if (dragState) {
      updateEditor();
      return;
    }
    render();
  }

  function onSelectionChange() {
    if (!initialized) return;
    var project = getProject();
    if (selectedKeyId && project) {
      var info = keyInfo(project, selectedKeyId);
      if (!info || !isTrackVisible(project, info.track)) selectedKeyId = null;
    }
    render();
  }

  function buildChrome() {
    setStyles(mounts.panel, {
      display: 'flex',
      flexDirection: 'column',
      minHeight: '0',
      overflow: 'hidden'
    });
    setStyles(mounts.toolbar, {
      display: 'flex',
      flexWrap: 'wrap',
      alignItems: 'center',
      gap: '6px 8px',
      flex: '0 0 auto',
      minWidth: '0'
    });
    setStyles(mounts.body, {
      position: 'relative',
      display: 'flex',
      flexDirection: 'column',
      flex: '1 1 auto',
      minHeight: '0',
      overflow: 'hidden',
      padding: '0'
    });
    setStyles(mounts.ruler, {
      position: 'relative',
      flex: '0 0 auto',
      height: '26px',
      width: '100%',
      minWidth: '0',
      boxSizing: 'border-box',
      overflow: 'hidden',
      padding: '0',
      touchAction: 'none',
      cursor: 'ew-resize'
    });
    mounts.ruler.setAttribute('role', 'slider');
    mounts.ruler.setAttribute('tabindex', '0');
    mounts.ruler.setAttribute('aria-label', 'Timeline time');
    setStyles(mounts.tracks, {
      position: 'relative',
      flex: '1 1 auto',
      minHeight: '0',
      width: '100%',
      boxSizing: 'border-box',
      overflowY: 'auto',
      overflowX: 'hidden',
      scrollbarWidth: 'thin',
      scrollbarColor: 'var(--sf-scroll-thumb) transparent'
    });
    if (mounts.playhead) {
      mounts.playhead.classList.add('sf-playhead');
      mounts.playhead.setAttribute('aria-hidden', 'true');
      setStyles(mounts.playhead, {
        position: 'absolute',
        top: '0',
        bottom: '0',
        left: '0px',
        width: '0px',
        minWidth: '0',
        overflow: 'visible',
        pointerEvents: 'none',
        zIndex: '4'
      });
    }
    if (mounts.playToggle) {
      setStyles(mounts.playToggle, { display: 'inline-flex', alignItems: 'center', justifyContent: 'center' });
    }
    if (mounts.keyAdd) {
      mounts.keyAdd.setAttribute('aria-label', 'Add keyframe');
      mounts.keyAdd.title = 'Add keyframe at the playhead';
      setStyles(mounts.keyAdd, { display: 'inline-flex', alignItems: 'center', gap: '4px' });
      var addIcon = iconHtml('keyframe', 14);
      if (addIcon) mounts.keyAdd.innerHTML = addIcon + '<span>+ Key</span>';
      else mounts.keyAdd.textContent = '+ Key';
    }
    if (mounts.keyDel) {
      mounts.keyDel.setAttribute('aria-label', 'Delete keyframe');
      mounts.keyDel.title = 'Delete selected keyframe or key at the playhead';
      setStyles(mounts.keyDel, { display: 'inline-flex', alignItems: 'center', gap: '4px' });
      var delIcon = iconHtml('keyframe', 14);
      if (delIcon) mounts.keyDel.innerHTML = delIcon + '<span>\u2212 Key</span>';
      else mounts.keyDel.textContent = '\u2212 Key';
    }

    var editor = document.createElement('div');
    editor.className = 'sf-row sf-key-editor';
    editor.hidden = true;
    setStyles(editor, {
      display: 'none',
      flexWrap: 'wrap',
      alignItems: 'center',
      gap: '4px 6px',
      minWidth: '0',
      flex: '0 1 auto'
    });

    var timeEl = document.createElement('span');
    timeEl.className = 'sf-label';
    timeEl.textContent = 'Key';
    setStyles(timeEl, { fontSize: '11px', whiteSpace: 'nowrap' });

    var valueLabel = document.createElement('label');
    valueLabel.className = 'sf-field inline';
    valueLabel.appendChild(document.createTextNode('Value '));
    var valueEl = document.createElement('input');
    valueEl.type = 'number';
    valueEl.className = 'sf-input';
    valueEl.step = 'any';
    valueEl.setAttribute('aria-label', 'Keyframe value');
    valueEl.autocomplete = 'off';
    setStyles(valueEl, { width: '72px' });
    valueLabel.appendChild(valueEl);

    var easingLabel = document.createElement('label');
    easingLabel.className = 'sf-field inline';
    easingLabel.appendChild(document.createTextNode('Easing '));
    var easingEl = document.createElement('select');
    easingEl.className = 'sf-select';
    easingEl.setAttribute('aria-label', 'Keyframe easing');
    setStyles(easingEl, { minWidth: '94px' });
    EASINGS.forEach(function (value) {
      var option = document.createElement('option');
      option.value = value;
      option.textContent = EASING_LABELS[value] || value;
      easingEl.appendChild(option);
    });
    easingLabel.appendChild(easingEl);

    editor.appendChild(timeEl);
    editor.appendChild(valueLabel);
    editor.appendChild(easingLabel);
    mounts.toolbar.appendChild(editor);
    keyEditor = {
      root: editor,
      timeEl: timeEl,
      valueEl: valueEl,
      easingEl: easingEl,
      lastKeyId: null
    };
  }

  function bindEvents() {
    if (mounts.playToggle) {
      mounts.playToggle.addEventListener('click', function () { toggle(); });
    }
    if (mounts.durationInput) {
      mounts.durationInput.addEventListener('input', function (e) { commitDuration(e); });
      mounts.durationInput.addEventListener('change', function (e) { commitDuration(e); });
      mounts.durationInput.addEventListener('keydown', function (e) {
        if (e.key === 'Enter') {
          e.preventDefault();
          commitDuration({ type: 'change' });
          mounts.durationInput.blur();
        }
      });
    }
    if (mounts.loopToggle) {
      mounts.loopToggle.addEventListener('change', onLoopChange);
    }
    if (mounts.keyAdd) {
      mounts.keyAdd.addEventListener('click', addKeyFromToolbar);
    }
    if (mounts.keyDel) {
      mounts.keyDel.addEventListener('click', deleteKeyFromToolbar);
    }
    if (keyEditor) {
      keyEditor.valueEl.addEventListener('input', function () { onKeyValueInput(false); });
      keyEditor.valueEl.addEventListener('change', function () { onKeyValueInput(true); });
      keyEditor.easingEl.addEventListener('change', onEasingChange);
      keyEditor.root.addEventListener('keydown', function (e) {
        if (e.key === 'Escape') {
          e.stopPropagation();
          selectedKeyId = null;
          updateSelectionVisuals();
        }
      });
    }
    if (mounts.ruler) {
      mounts.ruler.addEventListener('pointerdown', onRulerPointerDown);
      mounts.ruler.addEventListener('keydown', onRulerKeyDown);
    }
    if (mounts.tracks) {
      mounts.tracks.addEventListener('pointerdown', onTracksPointerDown);
      mounts.tracks.addEventListener('keydown', onTracksKeyDown);
      mounts.tracks.addEventListener('click', onTracksClick);
      mounts.tracks.addEventListener('dblclick', onTracksDblClick);
    }

    var onResize = debounce(function () {
      if (initialized) render();
    }, 80);
    window.addEventListener('resize', onResize);
    if (typeof ResizeObserver === 'function' && mounts.body) {
      var observer = new ResizeObserver(function () {
        if (!initialized || !mounts.body) return;
        var width = mounts.body.clientWidth;
        if (width && Math.abs(width - bodyWidth) > 0.5) onResize();
      });
      observer.observe(mounts.body);
    }
  }

  function init() {
    if (initialized) return;
    var byId = function (id) { return document.getElementById(id); };
    mounts = {
      panel: byId('sf-timeline-panel'),
      toolbar: byId('sf-timeline-toolbar'),
      body: byId('sf-timeline-body'),
      ruler: byId('sf-timeline-ruler'),
      tracks: byId('sf-timeline-tracks'),
      playhead: byId('sf-playhead'),
      playToggle: byId('sf-play-toggle'),
      timeReadout: byId('sf-time-readout'),
      durationInput: byId('sf-timeline-duration'),
      loopToggle: byId('sf-loop-toggle'),
      keyProp: byId('sf-key-prop'),
      keyAdd: byId('sf-key-add'),
      keyDel: byId('sf-key-del')
    };
    initialized = true;
    var project = getProject();
    duration = clampDuration(project && project.timeline ? project.timeline.duration : 30000);
    time = 0;
    playing = false;
    selectedKeyId = null;
    buildChrome();
    bindEvents();
    if (SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('project:change', onProjectChange);
      SF.bus.on('selection:change', onSelectionChange);
    }
    render();
  }

  var api = {
    getTime: function () { return time; },
    setTime: setTime,
    play: play,
    pause: pause,
    toggle: toggle,
    addKeyframe: addKeyframe,
    removeKeyframe: removeKeyframe,
    render: render
  };
  Object.defineProperty(api, 'isPlaying', {
    get: function () { return playing; },
    enumerable: true
  });

  SF.timeline = api;
  SF.modules = SF.modules || {};
  SF.modules.timeline = { init: init };
})();
