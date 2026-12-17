(function () {
  'use strict';

  var SF = window.SF = window.SF || {};

  function renderScene(root, project, timeMs, nowMs, rt) {
    'use strict';
    if (!root || !root.ownerDocument) return;
    var doc = root.ownerDocument;

    function num(value, fallback) {
      if (typeof value === 'number') return Number.isFinite(value) ? value : fallback;
      if (typeof value === 'string' && value.trim() !== '') {
        var parsed = Number(value);
        if (Number.isFinite(parsed)) return parsed;
      }
      return fallback;
    }

    function str(value, fallback) {
      if (value === undefined || value === null) return fallback;
      return String(value);
    }

    function fmtNum(value) {
      var n = Number.isFinite(value) ? value : 0;
      var rounded = Math.round(n * 1000000) / 1000000;
      if (rounded === 0) rounded = 0;
      return String(rounded);
    }

    function ease(name, p) {
      if (name === 'easeIn') return p * p;
      if (name === 'easeOut') return 1 - (1 - p) * (1 - p);
      if (name === 'easeInOut') {
        if (p < 0.5) return 2 * p * p;
        var q = 2 - 2 * p;
        return 1 - (q * q) / 2;
      }
      return p;
    }

    function resolveTrack(track, time, base) {
      var keys = track.keys;
      if (!Array.isArray(keys) || keys.length === 0) return base;
      var minKey = null;
      var maxKey = null;
      var prevKey = null;
      var nextKey = null;
      var exactKey = null;
      var i;
      for (i = 0; i < keys.length; i++) {
        var key = keys[i];
        if (!key || typeof key !== 'object') continue;
        var t = num(key.time, null);
        if (t === null) continue;
        var v = num(key.value, null);
        if (v === null) continue;
        if (!minKey || t < minKey.t) minKey = { t: t, v: v };
        if (!maxKey || t > maxKey.t) maxKey = { t: t, v: v };
        if (t === time) {
          exactKey = { t: t, v: v };
        } else if (t < time) {
          if (!prevKey || t > prevKey.t) prevKey = { t: t, v: v, easing: key.easing };
        } else {
          if (!nextKey || t < nextKey.t) nextKey = { t: t, v: v };
        }
      }
      if (!minKey || !maxKey) return base;
      if (time <= minKey.t) return minKey.v;
      if (time >= maxKey.t) return maxKey.v;
      if (exactKey) return exactKey.v;
      if (!prevKey || !nextKey) return base;
      var span = nextKey.t - prevKey.t;
      if (span <= 0) return nextKey.v;
      var p = (time - prevKey.t) / span;
      if (!Number.isFinite(p)) p = 0;
      if (p < 0) p = 0;
      if (p > 1) p = 1;
      var eased = ease(prevKey.easing, p);
      return prevKey.v + (nextKey.v - prevKey.v) * eased;
    }

    function safeImageSrc(value) {
      if (typeof value !== 'string') return '';
      var trimmed = value.trim();
      if (!/^data:image\/[a-z0-9.+-]+(?:;[^,]*)?,/i.test(trimmed)) return '';
      var comma = trimmed.indexOf(',');
      if (comma < 0) return '';
      var payload = trimmed.slice(comma + 1);
      if (payload.trim() === '') return '';
      return trimmed;
    }

    function freshState() {
      return {
        childKind: '',
        child: null,
        childStyleSig: null,
        wrapperStyle: null,
        textValue: null
      };
    }

    function ensureChild(node, state, kind) {
      if (state.childKind === kind && state.child && state.child.parentNode === node) {
        return state.child;
      }
      var old = node.firstChild;
      while (old) {
        var next = old.nextSibling;
        node.removeChild(old);
        old = next;
      }
      var el;
      if (kind === 'text') {
        el = doc.createElement('div');
        el.className = 'sf-item-text';
      } else if (kind === 'shape') {
        el = doc.createElement('div');
        el.className = 'sf-item-shape';
      } else if (kind === 'image') {
        el = doc.createElement('img');
        el.className = 'sf-item-image';
        el.setAttribute('alt', '');
        el.setAttribute('draggable', 'false');
      } else {
        el = doc.createElement('div');
        el.className = 'sf-item-image sf-item-missing';
        el.style.cssText = 'display:block;width:100%;height:100%;background:transparent;pointer-events:none;';
      }
      node.appendChild(el);
      state.childKind = kind;
      state.child = el;
      state.childStyleSig = null;
      state.textValue = null;
      return el;
    }

    var time = num(timeMs, 0);
    var now = num(nowMs, 0);
    var keyProps = ['x', 'y', 'width', 'height', 'opacity', 'rotation', 'scaleX', 'scaleY', 'fontSize'];
    var items = project && Array.isArray(project.items) ? project.items : [];
    var tracks = project && project.timeline && Array.isArray(project.timeline.tracks)
      ? project.timeline.tracks
      : [];
    var images = project && project.assets && Array.isArray(project.assets.images)
      ? project.assets.images
      : [];
    var anims = rt && Array.isArray(rt.anims) ? rt.anims : [];
    var overrides = rt && rt.overrides && typeof rt.overrides === 'object' ? rt.overrides : null;

    var trackIndex = null;
    if (tracks.length > 0) {
      trackIndex = new Map();
      for (var ti = 0; ti < tracks.length; ti++) {
        var track = tracks[ti];
        if (!track || typeof track !== 'object') continue;
        if (track.itemId === undefined || track.itemId === null) continue;
        if (track.property === undefined || track.property === null) continue;
        if (!Array.isArray(track.keys) || track.keys.length === 0) continue;
        var trackKey = String(track.itemId) + '\u0000' + String(track.property);
        if (!trackIndex.has(trackKey)) trackIndex.set(trackKey, track);
      }
    }

    var imageIndex = null;
    if (images.length > 0) {
      imageIndex = new Map();
      for (var ii = 0; ii < images.length; ii++) {
        var asset = images[ii];
        if (!asset || typeof asset !== 'object') continue;
        if (asset.id === undefined || asset.id === null) continue;
        var assetKey = String(asset.id);
        if (!imageIndex.has(assetKey)) imageIndex.set(assetKey, asset);
      }
    }

    var animIndex = null;
    if (anims.length > 0) {
      animIndex = new Map();
      for (var ai = 0; ai < anims.length; ai++) {
        var anim = anims[ai];
        if (!anim || typeof anim !== 'object') continue;
        if (anim.itemId === undefined || anim.itemId === null) continue;
        var animKey = String(anim.itemId);
        var list = animIndex.get(animKey);
        if (!list) {
          list = [];
          animIndex.set(animKey, list);
        }
        list.push(anim);
      }
    }

    var visibleItems = [];
    var desiredIds = new Map();
    for (var vi = 0; vi < items.length; vi++) {
      var item = items[vi];
      if (!item || typeof item !== 'object') continue;
      if (item.id === undefined || item.id === null) continue;
      if (item.type !== 'text' && item.type !== 'shape' && item.type !== 'image') continue;
      var idStr = String(item.id);
      if (idStr === '' || desiredIds.has(idStr)) continue;
      var override = overrides ? overrides[idStr] : null;
      if (!override || typeof override !== 'object') override = null;
      var visible = !item.hidden;
      if (override && override.visible !== undefined && override.visible !== null) {
        visible = Boolean(override.visible);
      }
      if (!visible) continue;
      desiredIds.set(idStr, true);
      visibleItems.push({ item: item, id: idStr, override: override });
    }

    var existing = new Map();
    var childNode = root.firstChild;
    while (childNode) {
      var nextNode = childNode.nextSibling;
      var keepKey = null;
      if (childNode.nodeType === 1 && typeof childNode.getAttribute === 'function') {
        var foundKey = childNode.getAttribute('data-sf-item-id');
        if (foundKey !== null && desiredIds.has(foundKey) && !existing.has(foundKey)) {
          keepKey = foundKey;
          existing.set(foundKey, childNode);
        }
      }
      if (keepKey === null) root.removeChild(childNode);
      childNode = nextNode;
    }

    var cursor = root.firstChild;
    for (var si = 0; si < visibleItems.length; si++) {
      var entry = visibleItems[si];
      var node = existing.get(entry.id);
      var state;
      if (!node) {
        node = doc.createElement('div');
        node.className = 'sf-item';
        node.setAttribute('data-sf-item-id', entry.id);
        state = freshState();
        node.__sfSceneState = state;
      } else {
        state = node.__sfSceneState;
        if (!state || typeof state !== 'object') {
          state = freshState();
          node.__sfSceneState = state;
          if (node.className !== 'sf-item') node.className = 'sf-item';
        }
      }

      if (node === cursor) {
        cursor = cursor.nextSibling;
      } else {
        root.insertBefore(node, cursor);
      }

      var currentItem = entry.item;
      var ov = entry.override;

      var props = {
        x: num(currentItem.x, 0),
        y: num(currentItem.y, 0),
        width: num(currentItem.width, 0),
        height: num(currentItem.height, 0),
        opacity: num(currentItem.opacity, 1),
        rotation: num(currentItem.rotation, 0),
        scaleX: num(currentItem.scaleX, 1),
        scaleY: num(currentItem.scaleY, 1),
        fontSize: currentItem.type === 'text'
          ? num(currentItem.text && currentItem.text.fontSize, 48)
          : 0
      };

      if (trackIndex) {
        for (var pi = 0; pi < keyProps.length; pi++) {
          var propName = keyProps[pi];
          var propTrack = trackIndex.get(entry.id + '\u0000' + propName);
          if (propTrack) props[propName] = resolveTrack(propTrack, time, props[propName]);
        }
      }

      var overrideOpacity = 1;
      if (ov && ov.opacity !== undefined && ov.opacity !== null) {
        overrideOpacity = num(ov.opacity, 1);
      }
      var animScale = 1;
      var animDx = 0;
      var animOpacity = 1;
      if (animIndex) {
        var itemAnims = animIndex.get(entry.id);
        if (itemAnims) {
          for (var li = 0; li < itemAnims.length; li++) {
            var itemAnim = itemAnims[li];
            var start = num(itemAnim.start, 0);
            var until = num(itemAnim.until, start);
            var dur = until - start;
            var p = dur > 0 ? (now - start) / dur : 1;
            if (!Number.isFinite(p)) p = 1;
            if (p < 0) p = 0;
            if (p > 1) p = 1;
            var preset = itemAnim.preset;
            if (preset === 'pulse') {
              animScale *= 1 + 0.08 * Math.sin(Math.PI * p);
            } else if (preset === 'pop') {
              var popEase = 1 - (1 - p) * (1 - p);
              animScale *= 0.6 + 0.4 * popEase;
            } else if (preset === 'slideIn') {
              animDx += 40 * (1 - p);
              animOpacity *= p;
            } else if (preset === 'fadeIn') {
              animOpacity *= p;
            } else if (preset === 'shake') {
              animDx += 10 * Math.sin(4 * Math.PI * p) * (1 - p);
            }
          }
        }
      }

      var opacity = props.opacity * overrideOpacity * animOpacity;
      var scaleX = props.scaleX * animScale;
      var scaleY = props.scaleY * animScale;

      var wrapperStyle = 'position:absolute;left:' + fmtNum(props.x) + 'px;top:' + fmtNum(props.y)
        + 'px;width:' + fmtNum(props.width) + 'px;height:' + fmtNum(props.height)
        + 'px;box-sizing:border-box;transform-origin:center;opacity:' + fmtNum(opacity)
        + ';transform:translate(' + fmtNum(animDx) + 'px, 0px) rotate(' + fmtNum(props.rotation)
        + 'deg) scale(' + fmtNum(scaleX) + ', ' + fmtNum(scaleY)
        + ');pointer-events:none;display:block;';
      if (state.wrapperStyle !== wrapperStyle) {
        node.style.cssText = wrapperStyle;
        state.wrapperStyle = wrapperStyle;
      }

      var currentType = currentItem.type;
      if (currentType === 'text') {
        var textChild = ensureChild(node, state, 'text');
        var ts = currentItem.text && typeof currentItem.text === 'object' ? currentItem.text : {};
        var fontFamily = str(ts.fontFamily, 'system-ui, sans-serif');
        if (fontFamily === '') fontFamily = 'system-ui, sans-serif';
        var fontWeight = num(ts.fontWeight, 700);
        var textColor = str(ts.color, '#ffffff');
        if (textColor === '') textColor = '#ffffff';
        var align = ts.align === 'center' || ts.align === 'right' || ts.align === 'left'
          ? ts.align
          : 'left';
        var lineHeight = num(ts.lineHeight, 1.2);
        var letterSpacing = num(ts.letterSpacing, 0);
        var strokeColor = str(ts.strokeColor, '#000000');
        if (strokeColor === '') strokeColor = '#000000';
        var strokeWidth = num(ts.strokeWidth, 0);
        if (strokeWidth < 0) strokeWidth = 0;
        var shadowColor = str(ts.shadowColor, '#000000');
        if (shadowColor === '') shadowColor = '#000000';
        var shadowBlur = num(ts.shadowBlur, 0);
        if (shadowBlur < 0) shadowBlur = 0;
        var fontSize = num(props.fontSize, 48);
        var textSig = [
          fontFamily,
          fmtNum(fontSize),
          fmtNum(fontWeight),
          textColor,
          align,
          fmtNum(lineHeight),
          fmtNum(letterSpacing),
          strokeWidth > 0 ? fmtNum(strokeWidth) + ' ' + strokeColor : '',
          shadowBlur > 0 ? fmtNum(shadowBlur) + ' ' + shadowColor : ''
        ].join('\u0001');
        if (state.childStyleSig !== textSig) {
          var tcs = textChild.style;
          tcs.display = 'block';
          tcs.width = '100%';
          tcs.height = '100%';
          tcs.boxSizing = 'border-box';
          tcs.margin = '0';
          tcs.padding = '0';
          tcs.pointerEvents = 'none';
          tcs.whiteSpace = 'pre-wrap';
          tcs.fontStyle = 'normal';
          tcs.fontFamily = fontFamily;
          tcs.fontSize = fmtNum(fontSize) + 'px';
          tcs.fontWeight = fmtNum(fontWeight);
          tcs.color = textColor;
          tcs.textAlign = align;
          tcs.lineHeight = fmtNum(lineHeight);
          tcs.letterSpacing = fmtNum(letterSpacing) + 'px';
          if (strokeWidth > 0) {
            tcs.setProperty('-webkit-text-stroke', fmtNum(strokeWidth) + 'px ' + strokeColor);
          } else {
            tcs.removeProperty('-webkit-text-stroke');
          }
          if (shadowBlur > 0) {
            tcs.textShadow = '0px 0px ' + fmtNum(shadowBlur) + 'px ' + shadowColor;
          } else {
            tcs.textShadow = 'none';
          }
          state.childStyleSig = textSig;
        }
        var content;
        if (ov && ov.text !== undefined && ov.text !== null) {
          content = String(ov.text);
        } else {
          content = str(ts.content, '');
        }
        if (state.textValue !== content) {
          textChild.textContent = content;
          state.textValue = content;
        }
      } else if (currentType === 'shape') {
        var shapeChild = ensureChild(node, state, 'shape');
        var sh = currentItem.shape && typeof currentItem.shape === 'object' ? currentItem.shape : {};
        var kind = sh.kind;
        if (kind !== 'rect' && kind !== 'roundRect' && kind !== 'ellipse' && kind !== 'diamond'
          && kind !== 'star' && kind !== 'triangle') {
          kind = 'roundRect';
        }
        var fill = str(sh.fill, '#7c5cff');
        if (fill === '') fill = '#7c5cff';
        var stroke = str(sh.stroke, '#ffffff');
        if (stroke === '') stroke = '#ffffff';
        var shapeStrokeWidth = num(sh.strokeWidth, 0);
        if (shapeStrokeWidth < 0) shapeStrokeWidth = 0;
        var radius = num(sh.radius, 24);
        if (radius < 0) radius = 0;
        var clip = 'none';
        var borderRadius = '0px';
        if (kind === 'roundRect') {
          borderRadius = fmtNum(radius) + 'px';
        } else if (kind === 'ellipse') {
          borderRadius = '50%';
          clip = 'ellipse(50% 50% at 50% 50%)';
        } else if (kind === 'diamond') {
          clip = 'polygon(50% 0%, 100% 50%, 50% 100%, 0% 50%)';
        } else if (kind === 'star') {
          clip = 'polygon(50% 0%, 61% 35%, 98% 35%, 68% 57%, 79% 91%, 50% 70%, 21% 91%, 32% 57%, 2% 35%, 39% 35%)';
        } else if (kind === 'triangle') {
          clip = 'polygon(50% 0%, 100% 100%, 0% 100%)';
        }
        var shapeSig = [
          kind,
          fill,
          stroke,
          fmtNum(shapeStrokeWidth),
          fmtNum(radius),
          borderRadius,
          clip
        ].join('\u0001');
        if (state.childStyleSig !== shapeSig) {
          var scs = shapeChild.style;
          scs.display = 'block';
          scs.width = '100%';
          scs.height = '100%';
          scs.boxSizing = 'border-box';
          scs.pointerEvents = 'none';
          scs.backgroundColor = fill;
          scs.backgroundImage = 'none';
          if (shapeStrokeWidth > 0) {
            scs.borderStyle = 'solid';
            scs.borderWidth = fmtNum(shapeStrokeWidth) + 'px';
            scs.borderColor = stroke;
          } else {
            scs.borderStyle = 'none';
            scs.borderWidth = '0px';
            scs.borderColor = 'transparent';
          }
          scs.borderRadius = borderRadius;
          scs.clipPath = clip;
          state.childStyleSig = shapeSig;
        }
      } else {
        var im = currentItem.image && typeof currentItem.image === 'object' ? currentItem.image : {};
        var safeSrc = '';
        if (im.assetId !== undefined && im.assetId !== null && im.assetId !== '') {
          var imageAsset = imageIndex ? imageIndex.get(String(im.assetId)) : null;
          if (imageAsset) safeSrc = safeImageSrc(imageAsset.dataUrl);
        }
        if (safeSrc === '') safeSrc = safeImageSrc(im.src);
        if (safeSrc !== '') {
          var imgChild = ensureChild(node, state, 'image');
          var fit = im.fit;
          if (fit !== 'cover' && fit !== 'fill') fit = 'contain';
          if (state.childStyleSig !== fit) {
            var ics = imgChild.style;
            ics.display = 'block';
            ics.width = '100%';
            ics.height = '100%';
            ics.boxSizing = 'border-box';
            ics.pointerEvents = 'none';
            ics.objectFit = fit;
            state.childStyleSig = fit;
          }
          if (imgChild.getAttribute('src') !== safeSrc) {
            imgChild.setAttribute('src', safeSrc);
          }
        } else {
          ensureChild(node, state, 'missing');
        }
      }
    }
  }

  var rafPending = false;
  var rootEl = null;
  var busBound = false;

  function findRoot() {
    try {
      if (typeof document === 'undefined' || !document) return null;
      if (SF.util && typeof SF.util.$ === 'function') {
        var viaUtil = SF.util.$('#sf-scene');
        if (viaUtil) return viaUtil;
      }
      return typeof document.getElementById === 'function' ? document.getElementById('sf-scene') : null;
    } catch (e) {
      return null;
    }
  }

  function bindBus() {
    if (busBound) return;
    var bus = SF.bus;
    if (!bus || typeof bus.on !== 'function') return;
    busBound = true;
    var types = ['project:change', 'time:change', 'runtime:change'];
    for (var i = 0; i < types.length; i++) {
      try {
        bus.on(types[i], request);
      } catch (e) {
        /* A missing bus listener must not stop rendering. */
      }
    }
  }

  function draw() {
    var active = SF;
    try {
      if (typeof window !== 'undefined' && window && window.SF && window.SF !== SF) {
        SF = window.SF;
        active = SF;
      }
    } catch (e) {
      active = SF;
    }
    if (!rootEl) rootEl = findRoot();
    if (!rootEl) return;

    var project = null;
    try {
      if (active.store && typeof active.store.get === 'function') {
        var loaded = active.store.get();
        if (loaded && typeof loaded === 'object') project = loaded;
      }
    } catch (e2) {
      project = null;
    }
    if (!project) return;

    var time = 0;
    try {
      if (active.timeline && typeof active.timeline.getTime === 'function') {
        var rawTime = active.timeline.getTime();
        if (typeof rawTime === 'number' && Number.isFinite(rawTime)) time = rawTime;
      }
    } catch (e3) {
      time = 0;
    }

    var now = 0;
    try {
      if (typeof performance !== 'undefined' && performance && typeof performance.now === 'function') {
        now = performance.now();
      } else {
        now = Date.now();
      }
    } catch (e4) {
      now = 0;
    }

    var state = null;
    try {
      if (active.events && typeof active.events.getState === 'function') {
        state = active.events.getState();
      }
    } catch (e5) {
      state = null;
    }
    if (!state || typeof state !== 'object') {
      state = { vars: {}, fired: [], overrides: {}, timers: [], anims: [] };
    }

    var runtime = active.runtime;
    if (!runtime || typeof runtime !== 'object') runtime = active.runtime = {};
    var render = runtime.renderScene;
    if (typeof render !== 'function') {
      runtime.renderScene = renderScene;
      render = renderScene;
    }
    return render(rootEl, project, time, now, state);
  }

  function onFrame() {
    rafPending = false;
    draw();
  }

  function request() {
    if (rafPending) return;
    try {
      if (typeof window !== 'undefined' && window && typeof window.requestAnimationFrame === 'function') {
        rafPending = true;
        window.requestAnimationFrame(onFrame);
        return;
      }
      if (typeof requestAnimationFrame === 'function') {
        rafPending = true;
        requestAnimationFrame(onFrame);
        return;
      }
    } catch (e) {
      rafPending = false;
    }
    draw();
  }

  var moduleApi = { init: init };

  function init() {
    try {
      if (typeof window !== 'undefined' && window && window.SF && window.SF !== SF) {
        SF = window.SF;
      }
    } catch (e) {
      /* keep the namespace created at evaluation time */
    }
    attach();
    rootEl = findRoot();
    bindBus();
    if (!rootEl) {
      request();
      return;
    }
    draw();
  }

  function attach() {
    if (!SF || typeof SF !== 'object') SF = window.SF = window.SF || {};
    if (!SF.runtime || typeof SF.runtime !== 'object') SF.runtime = {};
    SF.runtime.renderScene = renderScene;
    if (!SF.render || typeof SF.render !== 'object') SF.render = {};
    SF.render.init = init;
    SF.render.request = request;
    SF.render.draw = draw;
    if (!SF.modules || typeof SF.modules !== 'object') SF.modules = {};
    SF.modules.render = moduleApi;
  }

  attach();
})();
