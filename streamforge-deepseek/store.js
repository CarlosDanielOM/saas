/* StreamForge DeepSeek - utilities, event bus, schema validation and project store */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};

  /* ------------------------------------------------------------------ *
   * Utilities
   * ------------------------------------------------------------------ */

  function isFiniteNumber(value) {
    return typeof value === 'number' && isFinite(value);
  }

  function $(selector, root) {
    return (root || document).querySelector(selector);
  }

  function $$(selector, root) {
    return Array.prototype.slice.call((root || document).querySelectorAll(selector));
  }

  var uidCounter = 0;
  function uid(prefix) {
    var base = typeof prefix === 'string' && prefix ? prefix : 'id';
    var suffix = Date.now().toString(36) + (uidCounter++).toString(36);
    suffix += Math.random().toString(36).slice(2, 8);
    return base + '_' + suffix;
  }

  function clamp(value, min, max) {
    var n = Number(value);
    if (!isFinite(n)) n = min;
    if (n < min) return min;
    if (n > max) return max;
    return n;
  }

  function deepClone(value) {
    var seen = typeof WeakMap === 'function' ? new WeakMap() : null;

    function clone(v) {
      if (v === null || typeof v !== 'object') return v;
      if (seen && seen.has(v)) return seen.get(v);

      if (Array.isArray(v)) {
        var arr = [];
        if (seen) seen.set(v, arr);
        for (var i = 0; i < v.length; i++) arr.push(clone(v[i]));
        return arr;
      }

      if (v instanceof Date) return new Date(v.getTime());

      var out = {};
      if (seen) seen.set(v, out);
      var keys = Object.keys(v);
      for (var k = 0; k < keys.length; k++) {
        var key = keys[k];
        if (key === '__proto__') continue;
        out[key] = clone(v[key]);
      }
      return out;
    }

    return clone(value);
  }

  function debounce(fn, ms) {
    if (typeof fn !== 'function') throw new TypeError('debounce expects a function');
    var delay = isFiniteNumber(ms) && ms >= 0 ? ms : 0;
    var timer = null;
    var lastArgs = null;
    var lastThis = null;

    function invoke() {
      var args = lastArgs;
      var ctx = lastThis;
      lastArgs = null;
      lastThis = null;
      timer = null;
      return fn.apply(ctx, args || []);
    }

    function debounced() {
      lastArgs = arguments;
      lastThis = this;
      if (timer !== null) clearTimeout(timer);
      timer = setTimeout(invoke, delay);
    }

    debounced.cancel = function () {
      if (timer !== null) clearTimeout(timer);
      timer = null;
      lastArgs = null;
      lastThis = null;
    };

    debounced.flush = function () {
      if (timer === null) return undefined;
      clearTimeout(timer);
      return invoke();
    };

    return debounced;
  }

  function pad2(value) {
    return value < 10 ? '0' + value : String(value);
  }

  function formatTime(ms) {
    var t = Number(ms);
    if (!isFinite(t) || t < 0) t = 0;
    var totalCs = Math.floor(t / 10);
    var cs = totalCs % 100;
    var totalSec = Math.floor(totalCs / 100);
    var sec = totalSec % 60;
    var min = Math.floor(totalSec / 60);
    return pad2(min) + ':' + pad2(sec) + '.' + pad2(cs);
  }

  function download(name, data, mime) {
    var doc = document;
    var blob;
    if (typeof Blob !== 'undefined' && data instanceof Blob) {
      blob = data;
    } else {
      blob = new Blob([data == null ? '' : data], {
        type: mime || 'application/octet-stream'
      });
    }
    var url = URL.createObjectURL(blob);
    var a = doc.createElement('a');
    a.href = url;
    a.download = String(name || 'download');
    a.rel = 'noopener';
    a.style.display = 'none';
    (doc.body || doc.documentElement).appendChild(a);
    try {
      a.click();
    } finally {
      if (a.parentNode) a.parentNode.removeChild(a);
      setTimeout(function () {
        try { URL.revokeObjectURL(url); } catch (err) { /* ignore */ }
      }, 1000);
    }
  }

  SF.util = {
    $: $,
    $$: $$,
    uid: uid,
    clamp: clamp,
    deepClone: deepClone,
    debounce: debounce,
    formatTime: formatTime,
    download: download
  };

  /* ------------------------------------------------------------------ *
   * Event bus
   * ------------------------------------------------------------------ */

  var listeners = Object.create(null);

  function hasBusListeners(type) {
    return !!(listeners[type] && listeners[type].length);
  }

  function busOn(type, fn) {
    if (typeof type !== 'string' || typeof fn !== 'function') {
      return function () {};
    }
    if (!listeners[type]) listeners[type] = [];
    listeners[type].push(fn);
    var active = true;
    return function unsubscribe() {
      if (!active) return;
      active = false;
      busOff(type, fn);
    };
  }

  function busOff(type, fn) {
    if (typeof type !== 'string') return;
    var list = listeners[type];
    if (!list) return;
    for (var i = list.length - 1; i >= 0; i--) {
      if (list[i] === fn) list.splice(i, 1);
    }
    if (!list.length) delete listeners[type];
  }

  function busEmit(type, detail) {
    if (typeof type !== 'string') return;
    var list = listeners[type];
    if (!list || !list.length) return;
    var snapshot = list.slice();
    for (var i = 0; i < snapshot.length; i++) {
      try {
        snapshot[i].call(null, detail);
      } catch (err) {
        try {
          if (typeof console !== 'undefined' && console && console.error) {
            console.error('SF.bus listener error (' + type + '):', err);
          }
        } catch (ignored) { /* ignore */ }
      }
    }
  }

  SF.bus = {
    on: busOn,
    off: busOff,
    emit: busEmit
  };

  /* ------------------------------------------------------------------ *
   * Schema validation
   * ------------------------------------------------------------------ */

  var VERSION = 1;
  var KEY_PROPS = ['x', 'y', 'width', 'height', 'opacity', 'rotation', 'scaleX', 'scaleY', 'fontSize'];
  var ITEM_TYPES = ['text', 'shape', 'image'];
  var TEXT_ALIGNS = ['left', 'center', 'right'];
  var SHAPE_KINDS = ['rect', 'roundRect', 'ellipse', 'diamond', 'star', 'triangle'];
  var IMAGE_FITS = ['contain', 'cover', 'fill'];
  var EASINGS = ['linear', 'easeIn', 'easeOut', 'easeInOut'];
  var TRIGGER_TYPES = ['follow', 'sub', 'bits', 'manual'];
  var CONDITION_SOURCES = ['variable', 'payload', 'itemText', 'itemVisible'];
  var CONDITION_OPS = ['eq', 'neq', 'gt', 'gte', 'lt', 'lte', 'contains', 'exists'];
  var ACTION_TYPES = ['setVar', 'setItem', 'animate', 'showFor'];
  var SETVAR_OPS = ['set', 'add', 'toggle', 'clear'];
  var SETITEM_PROPS = ['visible', 'text', 'opacity'];
  var ANIM_PRESETS = ['pulse', 'pop', 'slideIn', 'fadeIn', 'shake'];
  var FONT_WEIGHTS = ['400', '700'];
  var FONT_STYLES = ['normal', 'italic'];
  var TYPE_NAMES = { text: 'Text', shape: 'Shape', image: 'Image' };
  var ITEM_DEFAULT_SIZES = {
    text: { width: 520, height: 90 },
    shape: { width: 220, height: 220 },
    image: { width: 480, height: 360 }
  };

  var IMAGE_MIMES = Object.create(null);
  ['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'image/svg+xml'].forEach(function (mime) {
    IMAGE_MIMES[mime] = true;
  });

  var FONT_MIMES = Object.create(null);
  [
    'font/woff2', 'font/woff', 'font/ttf', 'font/otf',
    'application/font-woff', 'application/x-font-woff',
    'application/x-font-ttf', 'application/x-font-otf',
    'application/vnd.ms-opentype'
  ].forEach(function (mime) {
    FONT_MIMES[mime] = true;
  });

  var ID_RE = /^(itm|trk|key|evt|cnd|act|img|fnt)_[A-Za-z0-9_-]{1,120}$/;
  var DATA_URL_RE = /^data:[a-z0-9][a-z0-9.+-]*\/[a-z0-9][a-z0-9.+-]*;base64,[A-Za-z0-9+/]+={0,2}$/i;

  var defaults = {
    meta: {
      name: 'Untitled Project',
      width: 1920,
      height: 1080,
      background: 'transparent'
    },
    item: {
      opacity: 1,
      rotation: 0,
      scaleX: 1,
      scaleY: 1,
      hidden: false,
      locked: false
    },
    text: {
      content: 'Text',
      fontFamily: 'system-ui, sans-serif',
      fontSize: 48,
      fontWeight: 700,
      color: '#ffffff',
      align: 'left',
      lineHeight: 1.2,
      letterSpacing: 0,
      strokeColor: '#000000',
      strokeWidth: 0,
      shadowColor: '#000000',
      shadowBlur: 0
    },
    shape: {
      kind: 'roundRect',
      fill: '#7c5cff',
      stroke: '#ffffff',
      strokeWidth: 0,
      radius: 24
    },
    image: {
      assetId: null,
      src: '',
      fit: 'contain'
    },
    timeline: {
      duration: 30000,
      loop: true,
      tracks: []
    },
    event: {
      name: 'New Event',
      enabled: true,
      trigger: { type: 'follow', minBits: 1 },
      conditions: [],
      actions: []
    }
  };

  function pget(obj, key) {
    return Object.prototype.hasOwnProperty.call(obj, key) ? obj[key] : undefined;
  }

  function isPlainObject(value) {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
    var proto = Object.getPrototypeOf ? Object.getPrototypeOf(value) : value.constructor && value.constructor.prototype;
    return proto === Object.prototype || proto === null;
  }

  function fail(path, message) {
    throw new Error((path ? path + ': ' : '') + message);
  }

  function describeValue(value) {
    if (typeof value === 'string') return JSON.stringify(value.length > 80 ? value.slice(0, 80) + '...' : value);
    if (typeof value === 'number' || typeof value === 'boolean' || value == null) return String(value);
    return typeof value;
  }

  function readString(obj, key, path, def) {
    var value = pget(obj, key);
    if (value === undefined) {
      if (def === undefined) fail(path + '.' + key, 'expected string');
      return def;
    }
    if (typeof value !== 'string') fail(path + '.' + key, 'expected string');
    return value;
  }

  function readNumber(obj, key, path, def, opts) {
    var value = pget(obj, key);
    if (value === undefined) {
      if (def === undefined) fail(path + '.' + key, 'expected finite number');
      value = def;
    }
    if (!isFiniteNumber(value)) fail(path + '.' + key, 'expected finite number');
    if (opts) {
      if (opts.min !== undefined && value < opts.min) fail(path + '.' + key, 'must be >= ' + opts.min);
      if (opts.max !== undefined && value > opts.max) fail(path + '.' + key, 'must be <= ' + opts.max);
      if (opts.gt !== undefined && !(value > opts.gt)) fail(path + '.' + key, 'must be > ' + opts.gt);
      if (opts.clamp) {
        if (value < opts.clamp[0]) value = opts.clamp[0];
        if (value > opts.clamp[1]) value = opts.clamp[1];
      }
    }
    return value;
  }

  function readBool(obj, key, path, def) {
    var value = pget(obj, key);
    if (value === undefined) {
      if (def === undefined) fail(path + '.' + key, 'expected boolean');
      return def;
    }
    if (typeof value !== 'boolean') fail(path + '.' + key, 'expected boolean');
    return value;
  }

  function readEnum(obj, key, path, allowed, def) {
    var value = pget(obj, key);
    if (value === undefined) {
      if (def === undefined) fail(path + '.' + key, 'missing required value');
      return def;
    }
    if (typeof value !== 'string' || allowed.indexOf(value) < 0) {
      fail(path + '.' + key, 'unknown value ' + describeValue(value));
    }
    return value;
  }

  function readScalar(obj, key, path, def) {
    var value = pget(obj, key);
    if (value === undefined) return def;
    if (value === null || typeof value === 'string' || typeof value === 'boolean') return value;
    if (typeof value === 'number') {
      if (!isFiniteNumber(value)) fail(path + '.' + key, 'expected finite scalar value');
      return value;
    }
    fail(path + '.' + key, 'expected string, finite number, boolean, or null');
  }

  function normalizeColorValue(value, path) {
    if (typeof value !== 'string') fail(path, 'expected color string');
    var s = value.trim();
    if (!s) fail(path, 'empty color');
    if (/^#[0-9a-f]{3,4}$/i.test(s) || /^#[0-9a-f]{6}(?:[0-9a-f]{2})?$/i.test(s)) return s;
    if (/^transparent$/i.test(s)) return s;

    var fn = /^(rgba?|hsla?)\(([^()]*)\)$/i.exec(s);
    if (!fn) fail(path, 'invalid color ' + describeValue(s));
    var fnName = fn[1].toLowerCase();
    var inner = fn[2].trim();
    if (!inner) fail(path, 'invalid color ' + describeValue(s));

    var parts = [];
    if (inner.indexOf(',') >= 0) {
      var commaParts = inner.split(',');
      for (var c = 0; c < commaParts.length; c++) {
        var cp = commaParts[c].trim();
        if (!cp) fail(path, 'invalid color ' + describeValue(s));
        parts.push(cp);
      }
    } else {
      var spaceParts = inner.split(/[\s/]+/);
      for (var sp = 0; sp < spaceParts.length; sp++) {
        if (spaceParts[sp]) parts.push(spaceParts[sp]);
      }
    }
    if (parts.length !== 3 && parts.length !== 4) fail(path, 'invalid color ' + describeValue(s));

    function validChannel(token) {
      if (!/^\d{1,3}(?:\.\d+)?%?$/.test(token)) return false;
      var isPercent = token.charAt(token.length - 1) === '%';
      var n = parseFloat(token);
      return isFiniteNumber(n) && n >= 0 && n <= (isPercent ? 100 : 255);
    }
    function validPercent(token) {
      if (!/^\d{1,3}(?:\.\d+)?%$/.test(token)) return false;
      var n = parseFloat(token);
      return isFiniteNumber(n) && n >= 0 && n <= 100;
    }
    function validAlpha(token) {
      if (token.charAt(token.length - 1) === '%') {
        return validPercent(token);
      }
      if (!/^(?:0|1|0?\.\d+|\d{1,2}(?:\.\d+)?)$/.test(token)) return false;
      var n = parseFloat(token);
      return isFiniteNumber(n) && n >= 0 && n <= 1;
    }
    function validHue(token) {
      var hue = token.replace(/deg$/i, '');
      if (!/^-?\d{1,4}(?:\.\d+)?$/.test(hue)) return false;
      var n = parseFloat(hue);
      return isFiniteNumber(n);
    }

    if (fnName === 'rgb' || fnName === 'rgba') {
      if (!validChannel(parts[0]) || !validChannel(parts[1]) || !validChannel(parts[2])) {
        fail(path, 'invalid color ' + describeValue(s));
      }
      if (parts.length === 4 && !validAlpha(parts[3])) fail(path, 'invalid color ' + describeValue(s));
    } else {
      if (!validHue(parts[0]) || !validPercent(parts[1]) || !validPercent(parts[2])) {
        fail(path, 'invalid color ' + describeValue(s));
      }
      if (parts.length === 4 && !validAlpha(parts[3])) fail(path, 'invalid color ' + describeValue(s));
    }
    return s;
  }

  function readColor(obj, key, path, def) {
    var value = pget(obj, key);
    if (value === undefined) return def;
    return normalizeColorValue(value, path + '.' + key);
  }

  function normalizeFontFamily(value, path, ctx) {
    var raw;
    if (value === undefined) raw = defaults.text.fontFamily;
    else {
      if (typeof value !== 'string') fail(path, 'expected font family string');
      raw = value;
    }
    var s = raw.trim();
    if (!s || s.length > 200) fail(path, 'invalid font family');
    if (/[\\;{}<>@]|url\s*\(|expression\s*\(|[\u0000-\u001f\u007f]/i.test(s)) {
      fail(path, 'invalid font family');
    }
    var parts = s.split(',');
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var token = parts[i].trim();
      if (!token) fail(path, 'invalid font family');
      var quoted = /^"[A-Za-z0-9 _-]{1,64}"$/.test(token) || /^'[A-Za-z0-9 _-]{1,64}'$/.test(token);
      if (quoted) {
        out.push(token);
        continue;
      }
      if (token.indexOf('SF_') === 0) {
        if (!/^SF_fnt_[A-Za-z0-9_-]{1,120}$/.test(token)) fail(path, 'invalid project font family');
        if (ctx && ctx.strictRefs && ctx.fonts && !ctx.fonts.has(token)) {
          fail(path, 'unknown project font family ' + describeValue(token));
        }
        out.push(token);
        continue;
      }
      if (!/^[A-Za-z][A-Za-z0-9 _-]{0,63}$/.test(token)) fail(path, 'invalid font family');
      out.push(token);
    }
    return out.join(', ');
  }

  var dataUrlCache = typeof Set === 'function' ? new Set() : null;

  function validateDataUrl(value, path, allowedMimes) {
    if (typeof value !== 'string') fail(path, 'expected data URL string');
    var commaIndex = value.indexOf(',');
    if (commaIndex < 0 || commaIndex > 120) fail(path, 'expected base64 data URL');
    var prefix = value.slice(0, commaIndex);
    if (!/;base64$/i.test(prefix)) fail(path, 'expected base64 data URL');
    var mimePart = prefix.slice(0, prefix.length - 7);
    var match = /^data:([a-z0-9][a-z0-9.+-]*\/[a-z0-9][a-z0-9.+-]*)$/i.exec(mimePart);
    if (!match) fail(path, 'invalid data URL header');
    var mime = match[1].toLowerCase();
    if (!allowedMimes[mime]) fail(path, 'unsupported MIME type ' + describeValue(mime));

    if (dataUrlCache && dataUrlCache.has(value)) return mime;
    if (!DATA_URL_RE.test(value)) fail(path, 'invalid base64 data URL');
    var payloadLength = value.length - commaIndex - 1;
    if (payloadLength <= 0 || payloadLength % 4 === 1) fail(path, 'invalid base64 data URL');
    if (value.charAt(value.length - 1) === '=' && payloadLength % 4 !== 0) {
      fail(path, 'invalid base64 padding');
    }
    if (dataUrlCache) {
      if (dataUrlCache.size >= 64) dataUrlCache.clear();
      dataUrlCache.add(value);
    }
    return mime;
  }

  function claimId(value, prefix, path, ctx) {
    if (typeof value !== 'string' || !ID_RE.test(value) || value.indexOf(prefix + '_') !== 0) {
      fail(path, 'invalid ' + prefix + ' id ' + describeValue(value));
    }
    if (ctx.usedIds.has(value)) fail(path, 'duplicate id ' + describeValue(value));
    ctx.usedIds.add(value);
    return value;
  }

  function generateId(prefix, ctx) {
    var id;
    do {
      id = uid(prefix);
    } while (ctx.usedIds.has(id));
    ctx.usedIds.add(id);
    return id;
  }

  function checkRefId(value, prefix, path) {
    if (typeof value !== 'string' || !ID_RE.test(value) || value.indexOf(prefix + '_') !== 0) {
      fail(path, 'invalid ' + prefix + ' reference ' + describeValue(value));
    }
    return value;
  }

  function normalizeTextStyle(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected text style object');
    return {
      content: readString(raw, 'content', path, defaults.text.content),
      fontFamily: normalizeFontFamily(pget(raw, 'fontFamily'), path + '.fontFamily', ctx),
      fontSize: readNumber(raw, 'fontSize', path, defaults.text.fontSize, { gt: 0 }),
      fontWeight: readNumber(raw, 'fontWeight', path, defaults.text.fontWeight, { clamp: [100, 900] }),
      color: readColor(raw, 'color', path, defaults.text.color),
      align: readEnum(raw, 'align', path, TEXT_ALIGNS, defaults.text.align),
      lineHeight: readNumber(raw, 'lineHeight', path, defaults.text.lineHeight, { gt: 0 }),
      letterSpacing: readNumber(raw, 'letterSpacing', path, defaults.text.letterSpacing),
      strokeColor: readColor(raw, 'strokeColor', path, defaults.text.strokeColor),
      strokeWidth: readNumber(raw, 'strokeWidth', path, defaults.text.strokeWidth, { min: 0 }),
      shadowColor: readColor(raw, 'shadowColor', path, defaults.text.shadowColor),
      shadowBlur: readNumber(raw, 'shadowBlur', path, defaults.text.shadowBlur, { min: 0 })
    };
  }

  function normalizeShapeStyle(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected shape style object');
    return {
      kind: readEnum(raw, 'kind', path, SHAPE_KINDS, defaults.shape.kind),
      fill: readColor(raw, 'fill', path, defaults.shape.fill),
      stroke: readColor(raw, 'stroke', path, defaults.shape.stroke),
      strokeWidth: readNumber(raw, 'strokeWidth', path, defaults.shape.strokeWidth, { min: 0 }),
      radius: readNumber(raw, 'radius', path, defaults.shape.radius, { min: 0 })
    };
  }

  function normalizeImageStyle(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected image style object');
    var assetId = pget(raw, 'assetId');
    if (assetId === undefined || assetId === null) {
      assetId = null;
    } else {
      checkRefId(assetId, 'img', path + '.assetId');
      if (ctx && ctx.strictRefs && ctx.images && !ctx.images.has(assetId)) {
        fail(path + '.assetId', 'dangling image asset reference ' + describeValue(assetId));
      }
    }
    var src = readString(raw, 'src', path, defaults.image.src);
    if (src !== '') validateDataUrl(src, path + '.src', IMAGE_MIMES);
    return {
      assetId: assetId,
      src: assetId === null ? src : '',
      fit: readEnum(raw, 'fit', path, IMAGE_FITS, defaults.image.fit)
    };
  }

  function normalizeItem(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected item object');
    var id = claimId(pget(raw, 'id'), 'itm', path + '.id', ctx);
    var typeValue = pget(raw, 'type');
    if (typeof typeValue !== 'string' || ITEM_TYPES.indexOf(typeValue) < 0) {
      fail(path + '.type', 'unknown item type ' + describeValue(typeValue));
    }
    var type = typeValue;

    var out = {
      id: id,
      type: type,
      name: readString(raw, 'name', path, TYPE_NAMES[type]),
      x: readNumber(raw, 'x', path),
      y: readNumber(raw, 'y', path),
      width: readNumber(raw, 'width', path, undefined, { gt: 0 }),
      height: readNumber(raw, 'height', path, undefined, { gt: 0 }),
      opacity: readNumber(raw, 'opacity', path, defaults.item.opacity, { clamp: [0, 1] }),
      rotation: readNumber(raw, 'rotation', path, defaults.item.rotation),
      scaleX: readNumber(raw, 'scaleX', path, defaults.item.scaleX),
      scaleY: readNumber(raw, 'scaleY', path, defaults.item.scaleY),
      hidden: readBool(raw, 'hidden', path, defaults.item.hidden),
      locked: readBool(raw, 'locked', path, defaults.item.locked)
    };

    if (type === 'text') {
      var textRaw = pget(raw, 'text');
      if (textRaw === undefined || textRaw === null) textRaw = deepClone(defaults.text);
      out.text = normalizeTextStyle(textRaw, path + '.text', ctx);
    } else if (type === 'shape') {
      var shapeRaw = pget(raw, 'shape');
      if (shapeRaw === undefined || shapeRaw === null) shapeRaw = deepClone(defaults.shape);
      out.shape = normalizeShapeStyle(shapeRaw, path + '.shape', ctx);
    } else {
      var imageRaw = pget(raw, 'image');
      if (imageRaw === undefined || imageRaw === null) imageRaw = deepClone(defaults.image);
      out.image = normalizeImageStyle(imageRaw, path + '.image', ctx);
    }
    return out;
  }

  function normalizeImageAsset(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected image asset object');
    var id = claimId(pget(raw, 'id'), 'img', path + '.id', ctx);
    var name = readString(raw, 'name', path, 'Image');
    var mimeValue = pget(raw, 'mime');
    if (typeof mimeValue !== 'string') fail(path + '.mime', 'expected MIME string');
    var mime = mimeValue.toLowerCase();
    if (!IMAGE_MIMES[mime]) fail(path + '.mime', 'unsupported image MIME type ' + describeValue(mimeValue));
    var dataUrl = pget(raw, 'dataUrl');
    var dataMime = validateDataUrl(dataUrl, path + '.dataUrl', IMAGE_MIMES);
    if (dataMime !== mime) {
      fail(path + '.mime', 'does not match data URL MIME type ' + describeValue(dataMime));
    }
    var width = readNumber(raw, 'width', path, undefined, { min: 0 });
    var height = readNumber(raw, 'height', path, undefined, { min: 0 });
    var asset = {
      id: id,
      name: name,
      mime: mime,
      dataUrl: dataUrl,
      width: width,
      height: height
    };
    ctx.images.set(id, asset);
    return asset;
  }

  function normalizeFontAsset(raw, path, ctx) {
    if (!isPlainObject(raw)) fail(path, 'expected font asset object');
    var id = claimId(pget(raw, 'id'), 'fnt', path + '.id', ctx);
    var name = readString(raw, 'name', path, 'Font');
    var mimeValue = pget(raw, 'mime');
    if (typeof mimeValue !== 'string') fail(path + '.mime', 'expected MIME string');
    var mime = mimeValue.toLowerCase();
    if (!FONT_MIMES[mime]) fail(path + '.mime', 'unsupported font MIME type ' + describeValue(mimeValue));
    var dataUrl = pget(raw, 'dataUrl');
    var dataMime = validateDataUrl(dataUrl, path + '.dataUrl', FONT_MIMES);
    if (dataMime !== mime) {
      fail(path + '.mime', 'does not match data URL MIME type ' + describeValue(dataMime));
    }
    var family = 'SF_' + id;
    var familyValue = pget(raw, 'family');
    if (familyValue !== undefined && familyValue !== null) {
      if (typeof familyValue !== 'string' || familyValue !== family) {
        fail(path + '.family', 'expected ' + describeValue(family));
      }
    }
    var weight = readEnum(raw, 'weight', path, FONT_WEIGHTS, '400');
    var style = readEnum(raw, 'style', path, FONT_STYLES, 'normal');
    var asset = {
      id: id,
      name: name,
      mime: mime,
      dataUrl: dataUrl,
      family: family,
      weight: weight,
      style: style
    };
    ctx.fonts.add(family);
    return asset;
  }

  function normalizeTrack(raw, path, ctx, duration, itemIds) {
    if (!isPlainObject(raw)) fail(path, 'expected track object');
    var id = claimId(pget(raw, 'id'), 'trk', path + '.id', ctx);
    var itemId = pget(raw, 'itemId');
    checkRefId(itemId, 'itm', path + '.itemId');
    if (ctx.strictRefs && !itemIds.has(itemId)) {
      fail(path + '.itemId', 'dangling item reference ' + describeValue(itemId));
    }
    var property = pget(raw, 'property');
    if (typeof property !== 'string' || KEY_PROPS.indexOf(property) < 0) {
      fail(path + '.property', 'unknown keyframe property ' + describeValue(property));
    }
    var pairKey = itemId + '|' + property;
    if (ctx.trackPairs.has(pairKey)) {
      fail(path, 'duplicate track for item ' + describeValue(itemId) + ' property ' + describeValue(property));
    }
    ctx.trackPairs.add(pairKey);

    var keysRaw = pget(raw, 'keys');
    if (keysRaw === undefined) keysRaw = [];
    if (!Array.isArray(keysRaw)) fail(path + '.keys', 'expected keyframe array');
    var keys = [];
    for (var i = 0; i < keysRaw.length; i++) {
      var keyPath = path + '.keys[' + i + ']';
      var keyRaw = keysRaw[i];
      if (!isPlainObject(keyRaw)) fail(keyPath, 'expected keyframe object');
      var keyId = claimId(pget(keyRaw, 'id'), 'key', keyPath + '.id', ctx);
      var time = readNumber(keyRaw, 'time', keyPath, undefined, { min: 0 });
      if (time > duration) fail(keyPath + '.time', 'must be <= ' + duration);
      var value = readNumber(keyRaw, 'value', keyPath);
      var easing = readEnum(keyRaw, 'easing', keyPath, EASINGS, 'linear');
      keys.push({ id: keyId, time: time, value: value, easing: easing });
    }
    return { id: id, itemId: itemId, property: property, keys: keys };
  }

  function normalizeCondition(raw, path, ctx, itemIds) {
    if (!isPlainObject(raw)) fail(path, 'expected condition object');
    var rawId = pget(raw, 'id');
    var id = rawId === undefined || rawId === null
      ? generateId('cnd', ctx)
      : claimId(rawId, 'cnd', path + '.id', ctx);
    var source = readEnum(raw, 'source', path, CONDITION_SOURCES, 'variable');
    var key = readString(raw, 'key', path, '');
    var op = readEnum(raw, 'op', path, CONDITION_OPS, 'eq');
    var value = readScalar(raw, 'value', path, '');
    if ((source === 'itemText' || source === 'itemVisible') && key !== '') {
      checkRefId(key, 'itm', path + '.key');
      if (ctx.strictRefs && !itemIds.has(key)) {
        fail(path + '.key', 'dangling item reference ' + describeValue(key));
      }
    }
    return { id: id, source: source, key: key, op: op, value: value };
  }

  function normalizeAction(raw, path, ctx, itemIds) {
    if (!isPlainObject(raw)) fail(path, 'expected action object');
    var rawId = pget(raw, 'id');
    var id = rawId === undefined || rawId === null
      ? generateId('act', ctx)
      : claimId(rawId, 'act', path + '.id', ctx);
    var typeValue = pget(raw, 'type');
    if (typeof typeValue !== 'string' || ACTION_TYPES.indexOf(typeValue) < 0) {
      fail(path + '.type', 'unknown action type ' + describeValue(typeValue));
    }
    var type = typeValue;

    if (type === 'setVar') {
      return {
        id: id,
        type: type,
        name: readString(raw, 'name', path, ''),
        op: readEnum(raw, 'op', path, SETVAR_OPS, 'set'),
        value: readScalar(raw, 'value', path, '')
      };
    }

    if (type === 'setItem') {
      var setItemId = pget(raw, 'itemId');
      checkRefId(setItemId, 'itm', path + '.itemId');
      if (ctx.strictRefs && !itemIds.has(setItemId)) {
        fail(path + '.itemId', 'dangling item reference ' + describeValue(setItemId));
      }
      return {
        id: id,
        type: type,
        itemId: setItemId,
        prop: readEnum(raw, 'prop', path, SETITEM_PROPS, 'visible'),
        value: readScalar(raw, 'value', path, '')
      };
    }

    if (type === 'animate') {
      var animateItemId = pget(raw, 'itemId');
      checkRefId(animateItemId, 'itm', path + '.itemId');
      if (ctx.strictRefs && !itemIds.has(animateItemId)) {
        fail(path + '.itemId', 'dangling item reference ' + describeValue(animateItemId));
      }
      return {
        id: id,
        type: type,
        itemId: animateItemId,
        preset: readEnum(raw, 'preset', path, ANIM_PRESETS, 'pulse'),
        durationMs: readNumber(raw, 'durationMs', path, 600, { min: 0 })
      };
    }

    var showItemId = pget(raw, 'itemId');
    checkRefId(showItemId, 'itm', path + '.itemId');
    if (ctx.strictRefs && !itemIds.has(showItemId)) {
      fail(path + '.itemId', 'dangling item reference ' + describeValue(showItemId));
    }
    return {
      id: id,
      type: type,
      itemId: showItemId,
      durationMs: readNumber(raw, 'durationMs', path, 3000, { min: 0 })
    };
  }

  function normalizeEvent(raw, path, ctx, itemIds) {
    if (!isPlainObject(raw)) fail(path, 'expected event object');
    var id = claimId(pget(raw, 'id'), 'evt', path + '.id', ctx);
    var name = readString(raw, 'name', path, defaults.event.name);
    var enabled = readBool(raw, 'enabled', path, defaults.event.enabled);

    var triggerRaw = pget(raw, 'trigger');
    if (triggerRaw === undefined || triggerRaw === null) triggerRaw = {};
    else if (!isPlainObject(triggerRaw)) fail(path + '.trigger', 'expected trigger object');
    var trigger = {
      type: readEnum(triggerRaw, 'type', path + '.trigger', TRIGGER_TYPES, defaults.event.trigger.type),
      minBits: readNumber(triggerRaw, 'minBits', path + '.trigger', defaults.event.trigger.minBits, { min: 0 })
    };

    var conditionsRaw = pget(raw, 'conditions');
    if (conditionsRaw === undefined) conditionsRaw = [];
    if (!Array.isArray(conditionsRaw)) fail(path + '.conditions', 'expected condition array');
    var conditions = [];
    for (var ci = 0; ci < conditionsRaw.length; ci++) {
      conditions.push(normalizeCondition(conditionsRaw[ci], path + '.conditions[' + ci + ']', ctx, itemIds));
    }

    var actionsRaw = pget(raw, 'actions');
    if (actionsRaw === undefined) actionsRaw = [];
    if (!Array.isArray(actionsRaw)) fail(path + '.actions', 'expected action array');
    var actions = [];
    for (var ai = 0; ai < actionsRaw.length; ai++) {
      actions.push(normalizeAction(actionsRaw[ai], path + '.actions[' + ai + ']', ctx, itemIds));
    }

    return {
      id: id,
      name: name,
      enabled: enabled,
      trigger: trigger,
      conditions: conditions,
      actions: actions
    };
  }

  function normalizeProject(raw) {
    if (!isPlainObject(raw)) fail('project', 'expected project object');
    if (pget(raw, 'version') !== VERSION) fail('version', 'expected version 1');

    var metaRaw = pget(raw, 'meta');
    if (metaRaw === undefined) metaRaw = {};
    else if (!isPlainObject(metaRaw)) fail('meta', 'expected meta object');
    var metaName = readString(metaRaw, 'name', 'meta', defaults.meta.name);
    var metaWidth = pget(metaRaw, 'width');
    if (metaWidth === undefined) metaWidth = defaults.meta.width;
    if (metaWidth !== 1920) fail('meta.width', 'expected 1920');
    var metaHeight = pget(metaRaw, 'height');
    if (metaHeight === undefined) metaHeight = defaults.meta.height;
    if (metaHeight !== 1080) fail('meta.height', 'expected 1080');
    var metaBackground = pget(metaRaw, 'background');
    if (metaBackground === undefined) metaBackground = defaults.meta.background;
    if (metaBackground !== 'transparent') fail('meta.background', 'expected "transparent"');

    var ctx = {
      usedIds: typeof Set === 'function' ? new Set() : null,
      strictRefs: true,
      images: new Map(),
      fonts: new Set(),
      trackPairs: new Set()
    };

    var assetsRaw = pget(raw, 'assets');
    if (assetsRaw === undefined) assetsRaw = {};
    else if (!isPlainObject(assetsRaw)) fail('assets', 'expected assets object');

    var imagesRaw = pget(assetsRaw, 'images');
    if (imagesRaw === undefined) imagesRaw = [];
    if (!Array.isArray(imagesRaw)) fail('assets.images', 'expected image array');
    var images = [];
    for (var ii = 0; ii < imagesRaw.length; ii++) {
      images.push(normalizeImageAsset(imagesRaw[ii], 'assets.images[' + ii + ']', ctx));
    }

    var fontsRaw = pget(assetsRaw, 'fonts');
    if (fontsRaw === undefined) fontsRaw = [];
    if (!Array.isArray(fontsRaw)) fail('assets.fonts', 'expected font array');
    var fonts = [];
    for (var fi = 0; fi < fontsRaw.length; fi++) {
      fonts.push(normalizeFontAsset(fontsRaw[fi], 'assets.fonts[' + fi + ']', ctx));
    }

    var itemsRaw = pget(raw, 'items');
    if (itemsRaw === undefined) itemsRaw = [];
    if (!Array.isArray(itemsRaw)) fail('items', 'expected item array');
    var items = [];
    var itemIds = new Set();
    for (var it = 0; it < itemsRaw.length; it++) {
      var item = normalizeItem(itemsRaw[it], 'items[' + it + ']', ctx);
      items.push(item);
      itemIds.add(item.id);
    }

    var timelineRaw = pget(raw, 'timeline');
    if (timelineRaw === undefined) timelineRaw = {};
    else if (!isPlainObject(timelineRaw)) fail('timeline', 'expected timeline object');
    var duration = readNumber(timelineRaw, 'duration', 'timeline', defaults.timeline.duration, {
      clamp: [500, 600000]
    });
    var loop = readBool(timelineRaw, 'loop', 'timeline', defaults.timeline.loop);
    var tracksRaw = pget(timelineRaw, 'tracks');
    if (tracksRaw === undefined) tracksRaw = [];
    if (!Array.isArray(tracksRaw)) fail('timeline.tracks', 'expected track array');
    var tracks = [];
    for (var ti = 0; ti < tracksRaw.length; ti++) {
      tracks.push(normalizeTrack(tracksRaw[ti], 'timeline.tracks[' + ti + ']', ctx, duration, itemIds));
    }

    var eventsRaw = pget(raw, 'events');
    if (eventsRaw === undefined) eventsRaw = [];
    if (!Array.isArray(eventsRaw)) fail('events', 'expected event array');
    var events = [];
    for (var ei = 0; ei < eventsRaw.length; ei++) {
      events.push(normalizeEvent(eventsRaw[ei], 'events[' + ei + ']', ctx, itemIds));
    }

    return {
      version: VERSION,
      meta: {
        name: metaName,
        width: 1920,
        height: 1080,
        background: 'transparent'
      },
      assets: { images: images, fonts: fonts },
      items: items,
      timeline: { duration: duration, loop: loop, tracks: tracks },
      events: events
    };
  }

  function blankProject() {
    return normalizeProject({ version: VERSION });
  }

  function applyKnownFields(target, source, fields) {
    for (var i = 0; i < fields.length; i++) {
      var key = fields[i];
      if (!Object.prototype.hasOwnProperty.call(source, key)) continue;
      var value = source[key];
      if (value === undefined) continue;
      target[key] = deepClone(value);
    }
  }

  function newItem(type, patch) {
    if (typeof type !== 'string' || ITEM_TYPES.indexOf(type) < 0) {
      fail('item.type', 'unknown item type ' + describeValue(type));
    }
    if (patch === undefined || patch === null) patch = {};
    if (!isPlainObject(patch)) fail('patch', 'expected patch object');

    var size = ITEM_DEFAULT_SIZES[type];
    var raw = {
      id: uid('itm'),
      type: type,
      name: TYPE_NAMES[type],
      x: (1920 - size.width) / 2,
      y: (1080 - size.height) / 2,
      width: size.width,
      height: size.height,
      opacity: defaults.item.opacity,
      rotation: defaults.item.rotation,
      scaleX: defaults.item.scaleX,
      scaleY: defaults.item.scaleY,
      hidden: defaults.item.hidden,
      locked: defaults.item.locked
    };
    applyKnownFields(raw, patch, [
      'name', 'x', 'y', 'width', 'height', 'opacity', 'rotation',
      'scaleX', 'scaleY', 'hidden', 'locked'
    ]);

    var styleKey = type === 'text' ? 'text' : type === 'shape' ? 'shape' : 'image';
    var styleRaw = pget(patch, styleKey);
    if (styleRaw === undefined || styleRaw === null) {
      raw[styleKey] = deepClone(defaults[styleKey]);
    } else {
      if (!isPlainObject(styleRaw)) fail('patch.' + styleKey, 'expected style object');
      var mergedStyle = deepClone(defaults[styleKey]);
      var styleKeys = Object.keys(styleRaw);
      for (var i = 0; i < styleKeys.length; i++) {
        var key = styleKeys[i];
        if (key === '__proto__') continue;
        if (styleRaw[key] === undefined) continue;
        mergedStyle[key] = deepClone(styleRaw[key]);
      }
      raw[styleKey] = mergedStyle;
    }

    var ctx = {
      usedIds: typeof Set === 'function' ? new Set() : null,
      strictRefs: false,
      images: null,
      fonts: null,
      trackPairs: null
    };
    return normalizeItem(raw, 'item', ctx);
  }

  function newEvent(patch) {
    if (patch === undefined || patch === null) patch = {};
    if (!isPlainObject(patch)) fail('patch', 'expected patch object');

    var raw = {
      id: uid('evt'),
      name: defaults.event.name,
      enabled: defaults.event.enabled,
      trigger: deepClone(defaults.event.trigger),
      conditions: [],
      actions: []
    };
    applyKnownFields(raw, patch, ['name', 'enabled']);

    var triggerPatch = pget(patch, 'trigger');
    if (triggerPatch !== undefined && triggerPatch !== null) {
      if (!isPlainObject(triggerPatch)) fail('patch.trigger', 'expected trigger object');
      var trig = {};
      if (Object.prototype.hasOwnProperty.call(triggerPatch, 'type') && triggerPatch.type !== undefined) {
        trig.type = triggerPatch.type;
      }
      if (Object.prototype.hasOwnProperty.call(triggerPatch, 'minBits') && triggerPatch.minBits !== undefined) {
        trig.minBits = triggerPatch.minBits;
      }
      raw.trigger = trig;
    }

    ['conditions', 'actions'].forEach(function (key) {
      var value = pget(patch, key);
      if (value === undefined) return;
      if (!Array.isArray(value)) {
        raw[key] = value;
        return;
      }
      raw[key] = value.map(function (entry) {
        if (!isPlainObject(entry)) return entry;
        var copy = deepClone(entry);
        if (Object.prototype.hasOwnProperty.call(copy, 'id')) delete copy.id;
        return copy;
      });
    });

    var ctx = {
      usedIds: typeof Set === 'function' ? new Set() : null,
      strictRefs: false,
      images: null,
      fonts: null,
      trackPairs: null
    };
    return normalizeEvent(raw, 'event', ctx, null);
  }

  SF.schema = {
    VERSION: VERSION,
    KEY_PROPS: KEY_PROPS.slice(),
    defaults: defaults,
    newItem: newItem,
    newEvent: newEvent,
    blankProject: blankProject,
    normalizeProject: normalizeProject
  };

  /* ------------------------------------------------------------------ *
   * Store, selection, history and autosave
   * ------------------------------------------------------------------ */

  var PROJECT_KEY = 'streamforge.v1.project';
  var CORRUPT_KEY = 'streamforge.v1.project.corrupt';
  var AUTOSAVE_DELAY = 300;
  var COALESCE_WINDOW = 600;
  var MAX_HISTORY = 100;

  var project = null;
  var selection = [];
  var undoStack = [];
  var redoStack = [];
  var lastCoalesceKey = null;
  var lastCoalesceAt = 0;
  var fresh = true;
  var savedAt = null;
  var dirty = false;
  var autosaveTimer = null;
  var lifecycleBound = false;
  var toastFlushBound = false;
  var queuedToasts = [];

  function getStorage() {
    try {
      if (typeof window !== 'undefined' && window.localStorage) return window.localStorage;
    } catch (err) { /* storage unavailable */ }
    return null;
  }

  function emitToast(message, kind) {
    if (hasBusListeners('toast')) {
      busEmit('toast', { message: message, kind: kind || 'info' });
      return;
    }
    if (SF.shell && typeof SF.shell.toast === 'function') {
      try {
        SF.shell.toast(message, kind || 'info');
        return;
      } catch (err) { /* fall back to queue */ }
    }
    queuedToasts.push({ message: message, kind: kind || 'info' });
    bindToastFlush();
  }

  function flushQueuedToasts() {
    if (!queuedToasts.length) return;
    if (hasBusListeners('toast')) {
      var viaBus = queuedToasts.slice();
      queuedToasts.length = 0;
      for (var j = 0; j < viaBus.length; j++) {
        busEmit('toast', viaBus[j]);
      }
      return;
    }
    if (SF.shell && typeof SF.shell.toast === 'function') {
      var viaShell = queuedToasts.slice();
      queuedToasts.length = 0;
      for (var i = 0; i < viaShell.length; i++) {
        try { SF.shell.toast(viaShell[i].message, viaShell[i].kind); } catch (err) { /* ignore */ }
      }
    }
  }

  function bindToastFlush() {
    if (toastFlushBound) return;
    toastFlushBound = true;
    busOn('app:ready', flushQueuedToasts);
    setTimeout(flushQueuedToasts, 0);
    setTimeout(flushQueuedToasts, 250);
  }

  function bindLifecycle() {
    if (lifecycleBound) return;
    lifecycleBound = true;
    try {
      if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
        window.addEventListener('pagehide', function () { if (dirty) flush(); });
        window.addEventListener('beforeunload', function () { if (dirty) flush(); });
        window.addEventListener('load', flushQueuedToasts, { once: true });
      }
    } catch (err) { /* ignore */ }
  }

  function currentProject() {
    if (!project) project = blankProject();
    return project;
  }

  function cancelAutosave() {
    if (autosaveTimer !== null) {
      clearTimeout(autosaveTimer);
      autosaveTimer = null;
    }
  }

  function scheduleAutosave() {
    dirty = true;
    cancelAutosave();
    autosaveTimer = setTimeout(function () {
      autosaveTimer = null;
      if (dirty) saveNow();
    }, AUTOSAVE_DELAY);
  }

  function saveNow() {
    var storage = getStorage();
    if (!storage) {
      dirty = true;
      emitToast('Could not save project: local storage is unavailable.', 'error');
      return false;
    }
    try {
      storage.setItem(PROJECT_KEY, JSON.stringify(currentProject()));
    } catch (err) {
      dirty = true;
      emitToast('Could not save project: storage is full or unavailable.', 'error');
      return false;
    }
    dirty = false;
    savedAt = Date.now();
    busEmit('store:saved', { at: savedAt });
    return true;
  }

  function flush() {
    cancelAutosave();
    return saveNow();
  }

  function pruneSelection() {
    var current = currentProject();
    var existing = new Set();
    for (var i = 0; i < current.items.length; i++) existing.add(current.items[i].id);
    var next = [];
    for (var j = 0; j < selection.length; j++) {
      if (existing.has(selection[j])) next.push(selection[j]);
    }
    if (next.length === selection.length) return false;
    selection = next;
    return true;
  }

  function emitSelectionIfChanged(changed) {
    if (changed) busEmit('selection:change', { ids: selection.slice() });
  }

  function endCoalesce() {
    lastCoalesceKey = null;
    lastCoalesceAt = 0;
  }

  function pushUndo(snapshot) {
    undoStack.push(snapshot);
    if (undoStack.length > MAX_HISTORY) undoStack.shift();
  }

  function pushRedo(snapshot) {
    redoStack.push(snapshot);
    if (redoStack.length > MAX_HISTORY) redoStack.shift();
  }

  function init() {
    cancelAutosave();
    undoStack = [];
    redoStack = [];
    selection = [];
    dirty = false;
    savedAt = null;
    fresh = true;
    endCoalesce();

    var storage = getStorage();
    var loaded = null;
    var corrupted = false;
    var raw = null;
    var readOk = false;
    if (storage) {
      try {
        raw = storage.getItem(PROJECT_KEY);
        readOk = true;
      } catch (err) { /* read failure behaves like no saved project */ }
    }

    if (readOk && raw !== null) {
      try {
        var parsed = JSON.parse(raw);
        loaded = normalizeProject(parsed);
      } catch (err) {
        corrupted = true;
        if (storage) {
          try { storage.setItem(CORRUPT_KEY, raw); } catch (ignored) { /* ignore */ }
        }
      }
    }

    if (loaded) {
      project = loaded;
      fresh = false;
    } else {
      project = blankProject();
      fresh = true;
    }

    bindLifecycle();
    busEmit('project:change', {
      project: project,
      reason: 'init',
      label: 'Initialize',
      source: 'store'
    });

    if (corrupted) {
      emitToast('Saved project was invalid or corrupt; a blank project was loaded and a backup was kept.', 'error');
    }
    return project;
  }

  function get() {
    return currentProject();
  }

  function getSelection() {
    return selection.slice();
  }

  function setSelection(ids, mode) {
    if (mode !== 'add' && mode !== 'toggle') mode = 'replace';
    if (typeof ids === 'string') ids = [ids];
    if (!Array.isArray(ids)) ids = [];

    var current = currentProject();
    var existing = new Set();
    for (var i = 0; i < current.items.length; i++) existing.add(current.items[i].id);

    var incoming = [];
    for (var j = 0; j < ids.length; j++) {
      var id = ids[j];
      if (typeof id !== 'string') continue;
      if (!existing.has(id)) continue;
      if (incoming.indexOf(id) >= 0) continue;
      incoming.push(id);
    }

    var next;
    if (mode === 'add') {
      next = selection.slice();
      for (var a = 0; a < incoming.length; a++) {
        if (next.indexOf(incoming[a]) < 0) next.push(incoming[a]);
      }
    } else if (mode === 'toggle') {
      next = selection.slice();
      for (var t = 0; t < incoming.length; t++) {
        var idx = next.indexOf(incoming[t]);
        if (idx >= 0) next.splice(idx, 1);
        else next.push(incoming[t]);
      }
    } else {
      next = incoming;
    }

    var changed = next.length !== selection.length;
    if (!changed) {
      for (var k = 0; k < next.length; k++) {
        if (next[k] !== selection[k]) { changed = true; break; }
      }
    }
    if (!changed) return selection.slice();
    selection = next;
    busEmit('selection:change', { ids: selection.slice() });
    return selection.slice();
  }

  function isFresh() {
    return fresh;
  }

  function update(label, mutator, options) {
    if (typeof mutator !== 'function') throw new TypeError('store.update expects a mutator function');
    var opts = options || {};
    var coalesceKey = opts.coalesceKey === undefined ? null : opts.coalesceKey;
    var useHistory = opts.history !== false;
    var source = opts.source === undefined ? 'store' : opts.source;
    var eventLabel = label === undefined || label === null ? '' : String(label);

    var current = currentProject();
    var draft = deepClone(current);
    mutator(draft);
    var next = normalizeProject(draft);

    var now = Date.now();
    var coalescing = useHistory && coalesceKey !== null &&
      lastCoalesceKey === coalesceKey &&
      (now - lastCoalesceAt) <= COALESCE_WINDOW;

    if (useHistory) {
      if (!coalescing) {
        pushUndo(deepClone(current));
        lastCoalesceKey = coalesceKey;
        lastCoalesceAt = now;
      } else {
        lastCoalesceAt = now;
      }
    } else {
      endCoalesce();
    }
    redoStack = [];

    project = next;
    var selectionChanged = pruneSelection();
    emitSelectionIfChanged(selectionChanged);
    busEmit('project:change', {
      project: project,
      reason: 'update',
      label: eventLabel,
      source: source
    });
    scheduleAutosave();
    return project;
  }

  function replaceProject(nextProject, options) {
    var opts = options || {};
    var eventLabel = opts.label === undefined ? 'Replace' : opts.label;
    var source = opts.source === undefined ? 'store' : opts.source;
    var useHistory = opts.history !== false;

    var next = normalizeProject(nextProject);
    var current = currentProject();
    if (useHistory) {
      pushUndo(deepClone(current));
      redoStack = [];
    }
    endCoalesce();
    project = next;
    var hadSelection = selection.length > 0;
    selection = [];
    if (hadSelection) busEmit('selection:change', { ids: [] });
    busEmit('project:change', {
      project: project,
      reason: 'replace',
      label: eventLabel,
      source: source
    });
    scheduleAutosave();
    return project;
  }

  function undo() {
    if (!undoStack.length) return false;
    var target = undoStack[undoStack.length - 1];
    var restored = normalizeProject(target);
    undoStack.pop();
    pushRedo(deepClone(currentProject()));
    project = restored;
    endCoalesce();
    var selectionChanged = pruneSelection();
    emitSelectionIfChanged(selectionChanged);
    busEmit('project:change', {
      project: project,
      reason: 'undo',
      label: 'Undo',
      source: 'store'
    });
    scheduleAutosave();
    return true;
  }

  function redo() {
    if (!redoStack.length) return false;
    var target = redoStack[redoStack.length - 1];
    var restored = normalizeProject(target);
    redoStack.pop();
    pushUndo(deepClone(currentProject()));
    project = restored;
    endCoalesce();
    var selectionChanged = pruneSelection();
    emitSelectionIfChanged(selectionChanged);
    busEmit('project:change', {
      project: project,
      reason: 'redo',
      label: 'Redo',
      source: 'store'
    });
    scheduleAutosave();
    return true;
  }

  function canUndo() {
    return undoStack.length > 0;
  }

  function canRedo() {
    return redoStack.length > 0;
  }

  function getSavedAt() {
    return savedAt;
  }

  var store = {
    init: init,
    isFresh: isFresh,
    get: get,
    getSelection: getSelection,
    setSelection: setSelection,
    update: update,
    replaceProject: replaceProject,
    undo: undo,
    redo: redo,
    canUndo: canUndo,
    canRedo: canRedo,
    endCoalesce: endCoalesce,
    flush: flush,
    getSavedAt: getSavedAt
  };

  SF.store = store;

  SF.modules = SF.modules || {};
  SF.modules.store = {
    init: function () {
      return store.init();
    }
  };
})();
