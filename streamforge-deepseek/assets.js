/* StreamForge DeepSeek - asset library module */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};

  var MAX_IMAGE_BYTES = 5 * 1024 * 1024;
  var MAX_FONT_BYTES = 1 * 1024 * 1024;
  var MAX_TOTAL_BYTES = 4 * 1024 * 1024;

  var IMAGE_EXT = {
    png: 'image/png',
    jpg: 'image/jpeg',
    jpeg: 'image/jpeg',
    webp: 'image/webp',
    gif: 'image/gif',
    svg: 'image/svg+xml'
  };

  var IMAGE_MIME = {
    'image/png': 'image/png',
    'image/jpeg': 'image/jpeg',
    'image/jpg': 'image/jpeg',
    'image/webp': 'image/webp',
    'image/gif': 'image/gif',
    'image/svg+xml': 'image/svg+xml'
  };

  var FONT_EXT = {
    woff2: 'font/woff2',
    woff: 'font/woff',
    ttf: 'font/ttf',
    otf: 'font/otf'
  };

  var FONT_MIME = {
    'font/woff2': 'font/woff2',
    'application/font-woff2': 'font/woff2',
    'application/x-font-woff2': 'font/woff2',
    'font/woff': 'font/woff',
    'application/font-woff': 'font/woff',
    'application/x-font-woff': 'font/woff',
    'font/ttf': 'font/ttf',
    'application/x-font-ttf': 'font/ttf',
    'font/otf': 'font/otf',
    'application/x-font-otf': 'font/otf',
    'application/vnd.ms-opentype': 'font/otf'
  };

  var assetList = null;
  var uploadBtn = null;
  var fileInput = null;
  var initialized = false;
  var fileChain = Promise.resolve();
  var fontState = Object.create(null);
  var failedFontToasts = Object.create(null);
  var lastImages = null;
  var lastFonts = null;

  /* ---------- small helpers ---------- */

  function makeUserError(message) {
    var err = new Error(message);
    err.sfUser = true;
    return err;
  }

  function notify(message, kind) {
    try {
      if (SF.bus && typeof SF.bus.emit === 'function') {
        SF.bus.emit('toast', { message: String(message), kind: kind || 'info' });
      }
    } catch (e) { /* toast failures must never break asset work */ }
  }

  function getEl(id) {
    return typeof document !== 'undefined' ? document.getElementById(id) : null;
  }

  function uid(prefix) {
    if (SF.util && typeof SF.util.uid === 'function') return SF.util.uid(prefix);
    return prefix + '_' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  }

  function deepCopy(value) {
    if (SF.util && typeof SF.util.deepClone === 'function') return SF.util.deepClone(value);
    return JSON.parse(JSON.stringify(value));
  }

  function currentProject() {
    if (!SF.store || typeof SF.store.get !== 'function') return null;
    var project = SF.store.get();
    return project && typeof project === 'object' ? project : null;
  }

  function requireProject() {
    var project = currentProject();
    if (!project) throw makeUserError('The project is not ready yet.');
    return project;
  }

  function extensionOf(name) {
    var text = String(name || '');
    var dot = text.lastIndexOf('.');
    if (dot < 0 || dot === text.length - 1) return '';
    return text.slice(dot + 1).toLowerCase();
  }

  function cleanName(name, fallback) {
    var text = String(name || '').replace(/[\u0000-\u001f\u007f]/g, '').trim();
    return text || fallback;
  }

  function cloneImage(asset) {
    return {
      id: asset.id,
      name: asset.name,
      mime: asset.mime,
      dataUrl: asset.dataUrl,
      width: asset.width,
      height: asset.height
    };
  }

  function cloneFont(asset) {
    return {
      id: asset.id,
      name: asset.name,
      mime: asset.mime,
      dataUrl: asset.dataUrl,
      family: asset.family,
      weight: asset.weight,
      style: asset.style
    };
  }

  function formatBytes(bytes) {
    var n = Number(bytes) || 0;
    if (n < 1024) return Math.round(n) + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + ' KB';
    return (n / (1024 * 1024)).toFixed(2) + ' MB';
  }

  function dataUrlBytes(url) {
    if (typeof url !== 'string') return 0;
    var comma = url.indexOf(',');
    if (comma < 0) return url.length;
    var header = url.slice(0, comma);
    var payload = url.slice(comma + 1);
    if (/;base64$/i.test(header)) {
      var padding = 0;
      if (payload.slice(-2) === '==') padding = 2;
      else if (payload.slice(-1) === '=') padding = 1;
      return Math.max(0, Math.floor(payload.length * 3 / 4) - padding);
    }
    try {
      if (typeof TextEncoder === 'function') {
        return new TextEncoder().encode(decodeURIComponent(payload)).length;
      }
      return decodeURIComponent(payload).length;
    } catch (e) {
      return payload.length;
    }
  }

  function totalAssetBytes(project) {
    if (!project || !project.assets) return 0;
    var total = 0;
    var images = Array.isArray(project.assets.images) ? project.assets.images : [];
    var fonts = Array.isArray(project.assets.fonts) ? project.assets.fonts : [];
    var i;
    for (i = 0; i < images.length; i++) total += dataUrlBytes(images[i] && images[i].dataUrl);
    for (i = 0; i < fonts.length; i++) total += dataUrlBytes(fonts[i] && fonts[i].dataUrl);
    return total;
  }

  function uniqueAssetId(prefix, project) {
    var used = Object.create(null);
    var assets = project && project.assets ? project.assets : {};
    var lists = [assets.images || [], assets.fonts || []];
    var i, j, list;
    for (i = 0; i < lists.length; i++) {
      list = lists[i];
      if (!Array.isArray(list)) continue;
      for (j = 0; j < list.length; j++) {
        if (list[j] && typeof list[j].id === 'string') used[list[j].id] = true;
      }
    }
    var id = uid(prefix);
    for (var tries = 0; tries < 20 && used[id]; tries++) id = uid(prefix);
    return id;
  }

  function resolveFileKind(file) {
    if (!file || typeof file !== 'object') return null;
    var mime = String(file.type || '').split(';')[0].trim().toLowerCase();
    var ext = extensionOf(file.name);
    if (IMAGE_MIME[mime]) return { kind: 'image', mime: IMAGE_MIME[mime] };
    if (FONT_MIME[mime]) return { kind: 'font', mime: FONT_MIME[mime] };
    if (IMAGE_EXT[ext]) return { kind: 'image', mime: IMAGE_EXT[ext] };
    if (FONT_EXT[ext]) return { kind: 'font', mime: FONT_EXT[ext] };
    return null;
  }

  function isSafeImageDataUrl(url) {
    if (typeof url !== 'string' || url.length > 16 * 1024 * 1024) return false;
    return /^data:image\/(?:png|jpe?g|webp|gif|svg\+xml)(?:;[a-z0-9=.+-]+)*,./i.test(url);
  }

  function isSafeFontDataUrl(url) {
    if (typeof url !== 'string' || url.length > 8 * 1024 * 1024) return false;
    if (!/^data:(?:font\/[a-z0-9.+-]+|application\/(?:font-woff2?|x-font-woff|x-font-ttf|x-font-otf|vnd\.ms-opentype|octet-stream))(?:;[a-z0-9=.+-]+)*;base64,./i.test(url)) {
      return false;
    }
    return !/[^A-Za-z0-9+/=;:,._-]/.test(url);
  }

  function isValidFontAsset(font) {
    if (!font || typeof font !== 'object') return false;
    if (!/^SF_[A-Za-z0-9_-]+$/.test(String(font.family || ''))) return false;
    return isSafeFontDataUrl(font.dataUrl);
  }

  function readFileDataUrl(file, mime) {
    return new Promise(function (resolve, reject) {
      var reader;
      try {
        reader = new FileReader();
      } catch (e) {
        reject(makeUserError('Could not read the file.'));
        return;
      }
      reader.onerror = function () {
        reject(makeUserError('Could not read the file.'));
      };
      reader.onabort = function () {
        reject(makeUserError('Reading the file was cancelled.'));
      };
      reader.onload = function () {
        var raw = typeof reader.result === 'string' ? reader.result : '';
        var comma = raw.indexOf(',');
        if (comma < 0) {
          reject(makeUserError('Could not read the file.'));
          return;
        }
        var header = raw.slice(0, comma);
        var payload = raw.slice(comma + 1);
        if (!/;base64$/i.test(header)) {
          try {
            var bytes = new TextEncoder().encode(decodeURIComponent(payload));
            var binary = '';
            for (var i = 0; i < bytes.length; i += 0x8000) {
              binary += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
            }
            payload = btoa(binary);
          } catch (e) {
            reject(makeUserError('Could not read the file.'));
            return;
          }
        }
        if (!payload || !/^[A-Za-z0-9+/]*={0,2}$/.test(payload)) {
          reject(makeUserError('Could not read the file.'));
          return;
        }
        resolve('data:' + mime + ';base64,' + payload);
      };
      try {
        reader.readAsDataURL(file);
      } catch (e) {
        reject(makeUserError('Could not read the file.'));
      }
    });
  }

  function decodeImageDataUrl(dataUrl, mime) {
    return new Promise(function (resolve, reject) {
      var img = new Image();
      var settled = false;
      function finish(ok, value) {
        if (settled) return;
        settled = true;
        img.onload = null;
        img.onerror = null;
        if (ok) resolve(value);
        else reject(value);
      }
      img.onload = function () {
        var w = Number(img.naturalWidth) || 0;
        var h = Number(img.naturalHeight) || 0;
        if (!(w > 0 && h > 0)) {
          if (mime === 'image/svg+xml') {
            w = 300;
            h = 150;
          } else {
            finish(false, makeUserError('Image has no usable dimensions.'));
            return;
          }
        }
        finish(true, {
          width: Math.max(1, Math.round(w)),
          height: Math.max(1, Math.round(h))
        });
      };
      img.onerror = function () {
        finish(false, makeUserError('Image decode failed.'));
      };
      try {
        img.src = dataUrl;
      } catch (e) {
        finish(false, makeUserError('Image decode failed.'));
      }
    });
  }

  /* ---------- font registry ---------- */

  function normalizedWeight(font) {
    return font && font.weight === '700' ? '700' : '400';
  }

  function normalizedStyle(font) {
    return font && font.style === 'italic' ? 'italic' : 'normal';
  }

  function fontSignature(font) {
    var url = typeof font.dataUrl === 'string' ? font.dataUrl : '';
    return [
      font.family,
      normalizedWeight(font),
      normalizedStyle(font),
      url.length,
      url.slice(0, 64),
      url.slice(-32)
    ].join('|');
  }

  function forgetFontFamily(family) {
    var entry = fontState[family];
    if (!entry) return;
    if (entry.face && typeof document !== 'undefined' && document.fonts && typeof document.fonts.delete === 'function') {
      try { document.fonts.delete(entry.face); } catch (e) { /* ignore */ }
    }
    delete fontState[family];
  }

  function loadFontAsset(font, options) {
    if (!isValidFontAsset(font)) return Promise.resolve(false);
    var family = font.family;
    var signature = fontSignature(font);
    var existing = fontState[family];
    if (existing && existing.signature === signature) return existing.promise;

    if (existing) forgetFontFamily(family);
    if (typeof FontFace !== 'function' || typeof document === 'undefined' || !document.fonts) {
      return Promise.resolve(false);
    }

    var weight = normalizedWeight(font);
    var style = normalizedStyle(font);
    var face;
    try {
      face = new FontFace(family, 'url("' + font.dataUrl + '")', { weight: weight, style: style });
    } catch (e) {
      return Promise.resolve(false);
    }

    var entry = {
      signature: signature,
      face: face,
      promise: null,
      pending: !!(options && options.pending)
    };
    var loadPromise;
    try {
      loadPromise = face.load();
    } catch (e) {
      return Promise.resolve(false);
    }
    var promise = loadPromise.then(function (loaded) {
      if (fontState[family] !== entry) return false;
      var activeFace = loaded || face;
      entry.face = activeFace;
      try {
        document.fonts.add(activeFace);
        return true;
      } catch (e) {
        return false;
      }
    }, function () {
      return false;
    });

    entry.promise = promise;
    fontState[family] = entry;
    return promise;
  }

  function ensureProjectFonts(project) {
    if (!project || !project.assets || !Array.isArray(project.assets.fonts) || !project.assets.fonts.length) {
      return Promise.resolve();
    }
    var jobs = project.assets.fonts.map(function (font) {
      if (!isValidFontAsset(font)) {
        var badSig = font && font.family ? fontSignature(font) : String(font && font.id);
        if (!failedFontToasts[badSig]) {
          failedFontToasts[badSig] = true;
          notify('Could not load font "' + cleanName(font && font.name, 'Font') + '". The file may be corrupt or unsupported.', 'error');
        }
        return Promise.resolve();
      }
      return loadFontAsset(font).then(function (ok) {
        if (!ok) {
          var sig = fontSignature(font);
          if (!failedFontToasts[sig]) {
            failedFontToasts[sig] = true;
            notify('Could not load font "' + cleanName(font.name, 'Font') + '". The file may be corrupt or unsupported.', 'error');
          }
        }
      });
    });
    return Promise.all(jobs).then(function () {}, function () {});
  }

  function reconcileFonts(project) {
    var assets = project && project.assets ? project.assets : {};
    var fonts = Array.isArray(assets.fonts) ? assets.fonts : [];
    var present = Object.create(null);
    for (var i = 0; i < fonts.length; i++) {
      var font = fonts[i];
      if (font && isValidFontAsset(font) && typeof font.family === 'string') {
        present[font.family] = true;
      }
    }
    var families = Object.keys(fontState);
    for (var j = 0; j < families.length; j++) {
      var family = families[j];
      var entry = fontState[family];
      if (!entry || entry.pending || present[family]) continue;
      forgetFontFamily(family);
    }
  }

  /* ---------- asset operations ---------- */

  function list() {
    var project = currentProject();
    var current = assetLists(project);
    return {
      images: current.images.map(cloneImage),
      fonts: current.fonts.map(cloneFont)
    };
  }

  function assetLists(project) {
    var assets = project && project.assets ? project.assets : {};
    return {
      images: Array.isArray(assets.images) ? assets.images : [],
      fonts: Array.isArray(assets.fonts) ? assets.fonts : []
    };
  }

  function sameAsset(a, b, kind) {
    if (a === b) return true;
    if (!a || !b) return false;
    if (a.id !== b.id || a.name !== b.name || a.mime !== b.mime || a.dataUrl !== b.dataUrl) return false;
    if (kind === 'image') return a.width === b.width && a.height === b.height;
    return a.family === b.family && a.weight === b.weight && a.style === b.style;
  }

  function sameAssetList(previous, next, kind) {
    if (previous === next) return true;
    if (!previous || !next || previous.length !== next.length) return false;
    for (var i = 0; i < next.length; i++) {
      if (!sameAsset(previous[i], next[i], kind)) return false;
    }
    return true;
  }

  function detectFontWeight(name) {
    var base = String(name || '').replace(/\.[^.]+$/, '');
    return /bold|black|heavy|semibold|demibold|extrabold|ultrabold|(?:^|[^0-9])[6-9]00(?:[^0-9]|$)/i.test(base) ? '700' : '400';
  }

  function detectFontStyle(name) {
    var base = String(name || '').replace(/\.[^.]+$/, '');
    return /italic|oblique/i.test(base) ? 'italic' : 'normal';
  }

  function addImage(file) {
    return Promise.resolve().then(function () {
      if (!file || typeof file !== 'object') {
        throw makeUserError('No image file selected.');
      }
      var name = cleanName(file.name, 'Image');
      var info = resolveFileKind(file);
      if (!info || info.kind !== 'image') {
        throw makeUserError('Unsupported image "' + name + '". Use PNG, JPEG, WebP, GIF, or SVG.');
      }
      var size = Number(file.size);
      if (!(size > 0)) throw makeUserError('The image file "' + name + '" is empty.');
      if (size > MAX_IMAGE_BYTES) {
        throw makeUserError('Image "' + name + '" is too large (max 5 MB).');
      }
      var project = requireProject();
      if (totalAssetBytes(project) + size > MAX_TOTAL_BYTES) {
        throw makeUserError('Project assets would exceed the 4 MB limit. Delete an asset first.');
      }
      return readFileDataUrl(file, info.mime).then(function (dataUrl) {
        return decodeImageDataUrl(dataUrl, info.mime).catch(function () {
          throw makeUserError('Could not decode image "' + name + '". The file may be corrupt or unsupported.');
        }).then(function (dims) {
          var latest = requireProject();
          var assetBytes = Math.max(size, dataUrlBytes(dataUrl));
          if (totalAssetBytes(latest) + assetBytes > MAX_TOTAL_BYTES) {
            throw makeUserError('Project assets would exceed the 4 MB limit. Delete an asset first.');
          }
          var asset = {
            id: uniqueAssetId('img', latest),
            name: name,
            mime: info.mime,
            dataUrl: dataUrl,
            width: dims.width,
            height: dims.height
          };
          try {
            SF.store.update('Add image', function (draft) {
              draft.assets.images.push(asset);
            }, { source: 'assets' });
          } catch (e) {
            throw makeUserError('Could not add image "' + name + '".');
          }
          return cloneImage(asset);
        });
      }, function (err) {
        if (err && err.sfUser) throw err;
        throw makeUserError('Could not read image "' + name + '".');
      });
    }).catch(function (err) {
      var error = err && err.sfUser ? err : makeUserError('Could not add image.');
      notify(error.message, 'error');
      throw error;
    });
  }

  function addFont(file) {
    return Promise.resolve().then(function () {
      if (!file || typeof file !== 'object') {
        throw makeUserError('No font file selected.');
      }
      var name = cleanName(file.name, 'Font');
      var info = resolveFileKind(file);
      if (!info || info.kind !== 'font') {
        throw makeUserError('Unsupported font "' + name + '". Use WOFF2, WOFF, TTF, or OTF.');
      }
      var size = Number(file.size);
      if (!(size > 0)) throw makeUserError('The font file "' + name + '" is empty.');
      if (size > MAX_FONT_BYTES) {
        throw makeUserError('Font "' + name + '" is too large (max 1 MB).');
      }
      var project = requireProject();
      if (totalAssetBytes(project) + size > MAX_TOTAL_BYTES) {
        throw makeUserError('Project assets would exceed the 4 MB limit. Delete an asset first.');
      }
      return readFileDataUrl(file, info.mime).then(function (dataUrl) {
        var latest = requireProject();
        var assetBytes = Math.max(size, dataUrlBytes(dataUrl));
        if (totalAssetBytes(latest) + assetBytes > MAX_TOTAL_BYTES) {
          throw makeUserError('Project assets would exceed the 4 MB limit. Delete an asset first.');
        }
        var id = uniqueAssetId('fnt', latest);
        var family = 'SF_' + id;
        var asset = {
          id: id,
          name: name,
          mime: info.mime,
          dataUrl: dataUrl,
          family: family,
          weight: detectFontWeight(name),
          style: detectFontStyle(name)
        };
        return loadFontAsset(asset, { pending: true }).then(function (ok) {
          if (!ok) {
            forgetFontFamily(family);
            throw makeUserError('Could not decode font "' + name + '". The file may be corrupt or unsupported.');
          }
          var finalProject = requireProject();
          if (totalAssetBytes(finalProject) + dataUrlBytes(dataUrl) > MAX_TOTAL_BYTES) {
            forgetFontFamily(family);
            throw makeUserError('Project assets would exceed the 4 MB limit. Delete an asset first.');
          }
          try {
            SF.store.update('Add font', function (draft) {
              draft.assets.fonts.push(asset);
            }, { source: 'assets' });
          } catch (e) {
            forgetFontFamily(family);
            throw makeUserError('Could not add font "' + name + '".');
          }
          var committed = fontState[family];
          if (committed && committed.signature === fontSignature(asset)) committed.pending = false;
          return cloneFont(asset);
        });
      }, function (err) {
        if (err && err.sfUser) throw err;
        throw makeUserError('Could not read font "' + name + '".');
      });
    }).catch(function (err) {
      var error = err && err.sfUser ? err : makeUserError('Could not add font.');
      notify(error.message, 'error');
      throw error;
    });
  }

  function findImageAsset(project, id) {
    var images = project && project.assets && Array.isArray(project.assets.images) ? project.assets.images : [];
    for (var i = 0; i < images.length; i++) {
      if (images[i] && images[i].id === id) return images[i];
    }
    return null;
  }

  function findFontAsset(project, id) {
    var fonts = project && project.assets && Array.isArray(project.assets.fonts) ? project.assets.fonts : [];
    for (var i = 0; i < fonts.length; i++) {
      if (fonts[i] && fonts[i].id === id) return fonts[i];
    }
    return null;
  }

  function insertImage(assetId) {
    var project = currentProject();
    if (!project) {
      notify('The project is not ready yet.', 'error');
      return null;
    }
    var asset = findImageAsset(project, assetId);
    if (!asset) {
      notify('Image asset not found.', 'error');
      return null;
    }
    if (!SF.schema || typeof SF.schema.newItem !== 'function' || !SF.store || typeof SF.store.update !== 'function') {
      notify('Could not insert image.', 'error');
      return null;
    }
    var w = Math.max(1, Number(asset.width) || 1);
    var h = Math.max(1, Number(asset.height) || 1);
    var scale = Math.min(1, 720 / w, 480 / h);
    var width = Math.max(1, Math.round(w * scale));
    var height = Math.max(1, Math.round(h * scale));
    var item;
    try {
      item = SF.schema.newItem('image', {
        name: cleanName(asset.name, 'Image'),
        x: (1920 - width) / 2,
        y: (1080 - height) / 2,
        width: width,
        height: height,
        image: { assetId: asset.id, src: '', fit: 'contain' }
      });
    } catch (e) {
      notify('Could not insert image.', 'error');
      return null;
    }
    var itemId = item.id;
    try {
      SF.store.update('Insert image', function (draft) {
        draft.items.push(item);
      }, { source: 'assets' });
    } catch (e) {
      notify('Could not insert image.', 'error');
      return null;
    }
    if (typeof SF.store.setSelection === 'function') {
      try { SF.store.setSelection([itemId]); } catch (e) { /* selection is best effort */ }
    }
    return deepCopy(item);
  }

  function fontsUsingFamily(project, family) {
    if (typeof family !== 'string' || !family) return 0;
    var count = 0;
    var items = project && Array.isArray(project.items) ? project.items : [];
    for (var i = 0; i < items.length; i++) {
      var item = items[i];
      if (!item || item.type !== 'text' || !item.text) continue;
      var tokens = String(item.text.fontFamily || '').split(',');
      for (var j = 0; j < tokens.length; j++) {
        var token = tokens[j].trim();
        if (token.length >= 2) {
          var first = token.charAt(0);
          var last = token.charAt(token.length - 1);
          if ((first === '"' && last === '"') || (first === "'" && last === "'")) {
            token = token.slice(1, -1).trim();
          }
        }
        if (token === family) {
          count++;
          break;
        }
      }
    }
    return count;
  }

  function imagesUsingAsset(project, assetId) {
    var count = 0;
    var items = project && Array.isArray(project.items) ? project.items : [];
    for (var i = 0; i < items.length; i++) {
      var item = items[i];
      if (item && item.type === 'image' && item.image && item.image.assetId === assetId) count++;
    }
    return count;
  }

  function remove(id) {
    var project = currentProject();
    if (!project) return false;
    var image = findImageAsset(project, id);
    var font = image ? null : findFontAsset(project, id);
    if (!image && !font) return false;
    var asset = image || font;
    var name = cleanName(asset.name, image ? 'Image' : 'Font');

    if (image) {
      var usedByImages = imagesUsingAsset(project, id);
      if (usedByImages > 0) {
        notify('Cannot delete "' + name + '": still used by ' + usedByImages + (usedByImages === 1 ? ' image layer.' : ' image layers.'), 'error');
        return false;
      }
    } else {
      var usedByText = fontsUsingFamily(project, font.family);
      if (usedByText > 0) {
        notify('Cannot delete "' + name + '": still used by ' + usedByText + (usedByText === 1 ? ' text layer.' : ' text layers.'), 'error');
        return false;
      }
    }

    var removedFamily = font ? font.family : null;
    try {
      SF.store.update('Delete asset', function (draft) {
        if (image) {
          draft.assets.images = draft.assets.images.filter(function (entry) { return !entry || entry.id !== id; });
        } else {
          draft.assets.fonts = draft.assets.fonts.filter(function (entry) { return !entry || entry.id !== id; });
        }
      }, { source: 'assets' });
    } catch (e) {
      notify('Could not delete "' + name + '".', 'error');
      return false;
    }
    if (removedFamily) forgetFontFamily(removedFamily);
    return true;
  }

  /* ---------- rendering ---------- */

  function appendTrustedIcon(parent, name, size, fallbackText) {
    if (SF.icon && typeof SF.icon === 'function') {
      try {
        parent.innerHTML = SF.icon(name, size);
        return;
      } catch (e) { /* fall through */ }
    }
    parent.textContent = fallbackText || '';
  }

  function createDeleteButton(name) {
    var btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'sf-btn small icon';
    btn.setAttribute('data-asset-action', 'delete');
    btn.setAttribute('aria-label', 'Delete ' + name);
    btn.title = 'Delete';
    appendTrustedIcon(btn, 'trash', 15, '\u2715');
    return btn;
  }

  function createRow(asset, kind) {
    var row = document.createElement('div');
    row.className = 'sf-row-item sf-asset-row';
    row.setAttribute('role', 'listitem');
    row.setAttribute('data-asset-id', String(asset && asset.id || ''));
    row.setAttribute('data-asset-kind', kind);
    row.style.display = 'flex';
    row.style.alignItems = 'center';
    row.style.flexWrap = 'wrap';
    row.style.gap = '8px';
    return row;
  }

  function createInfo(nameText, metaText) {
    var info = document.createElement('div');
    info.className = 'sf-asset-info';
    info.style.flex = '1 1 84px';
    info.style.minWidth = '0';

    var name = document.createElement('div');
    name.className = 'sf-asset-name';
    name.textContent = nameText;
    name.title = nameText;
    name.style.overflow = 'hidden';
    name.style.textOverflow = 'ellipsis';
    name.style.whiteSpace = 'nowrap';

    var meta = document.createElement('div');
    meta.className = 'sf-hint sf-asset-meta';
    meta.textContent = metaText;
    meta.style.overflow = 'hidden';
    meta.style.textOverflow = 'ellipsis';
    meta.style.whiteSpace = 'nowrap';

    info.appendChild(name);
    info.appendChild(meta);
    return info;
  }

  function createActions() {
    var actions = document.createElement('div');
    actions.className = 'sf-asset-actions';
    actions.style.display = 'flex';
    actions.style.alignItems = 'center';
    actions.style.gap = '4px';
    actions.style.marginLeft = 'auto';
    return actions;
  }

  function renderImageRow(asset) {
    var nameText = cleanName(asset && asset.name, 'Image');
    var row = createRow(asset, 'image');

    var thumb = document.createElement('div');
    thumb.className = 'sf-thumb sf-asset-thumb';
    thumb.setAttribute('aria-hidden', 'true');
    thumb.style.flex = '0 0 auto';
    if (asset && isSafeImageDataUrl(asset.dataUrl)) {
      var img = document.createElement('img');
      img.alt = '';
      img.draggable = false;
      img.decoding = 'async';
      img.style.display = 'block';
      img.style.width = '100%';
      img.style.height = '100%';
      img.style.objectFit = 'contain';
      img.addEventListener('error', function () {
        while (thumb.firstChild) thumb.removeChild(thumb.firstChild);
        appendTrustedIcon(thumb, 'image', 18, '?');
      });
      img.src = asset.dataUrl;
      thumb.appendChild(img);
    } else {
      appendTrustedIcon(thumb, 'image', 18, '?');
    }
    row.appendChild(thumb);

    var width = Number(asset && asset.width) || 0;
    var height = Number(asset && asset.height) || 0;
    row.appendChild(createInfo(nameText, width + ' \u00d7 ' + height + ' \u00b7 ' + formatBytes(dataUrlBytes(asset && asset.dataUrl))));

    var actions = createActions();
    var insertBtn = document.createElement('button');
    insertBtn.type = 'button';
    insertBtn.className = 'sf-btn small';
    insertBtn.textContent = 'Insert';
    insertBtn.setAttribute('data-asset-action', 'insert');
    insertBtn.setAttribute('aria-label', 'Insert ' + nameText);
    insertBtn.title = 'Insert image on stage';
    actions.appendChild(insertBtn);
    actions.appendChild(createDeleteButton(nameText));
    row.appendChild(actions);
    return row;
  }

  function fontStyleLabel(font) {
    var weight = normalizedWeight(font) === '700' ? 'Bold' : 'Regular';
    return normalizedStyle(font) === 'italic' ? weight + ' Italic' : weight;
  }

  function renderFontRow(asset) {
    var nameText = cleanName(asset && asset.name, 'Font');
    var family = asset && typeof asset.family === 'string' && /^SF_[A-Za-z0-9_-]+$/.test(asset.family) ? asset.family : '';
    var row = createRow(asset, 'font');

    var thumb = document.createElement('div');
    thumb.className = 'sf-thumb sf-asset-thumb sf-font-thumb';
    thumb.setAttribute('aria-hidden', 'true');
    thumb.style.flex = '0 0 auto';
    var sample = document.createElement('span');
    sample.className = 'sf-font-preview';
    sample.textContent = 'Aa';
    sample.style.fontFamily = family ? '"' + family + '", system-ui, sans-serif' : 'system-ui, sans-serif';
    sample.style.fontWeight = normalizedWeight(asset);
    sample.style.fontStyle = normalizedStyle(asset);
    sample.style.lineHeight = '1';
    thumb.appendChild(sample);
    row.appendChild(thumb);

    row.appendChild(createInfo(nameText, fontStyleLabel(asset) + ' \u00b7 ' + formatBytes(dataUrlBytes(asset && asset.dataUrl))));

    var actions = createActions();
    actions.appendChild(createDeleteButton(nameText));
    row.appendChild(actions);
    return row;
  }

  function render() {
    if (!assetList) return;
    var project = currentProject();
    var assets = project && project.assets ? project.assets : {};
    var images = Array.isArray(assets.images) ? assets.images : [];
    var fonts = Array.isArray(assets.fonts) ? assets.fonts : [];

    var frag = document.createDocumentFragment();
    if (!images.length && !fonts.length) {
      var empty = document.createElement('div');
      empty.className = 'sf-empty';
      empty.textContent = 'No assets yet. Add images (PNG, JPEG, WebP, GIF, SVG) or fonts (WOFF2, WOFF, TTF, OTF). Total assets up to 4 MB.';
      frag.appendChild(empty);
    } else {
      var quota = document.createElement('div');
      quota.className = 'sf-hint sf-asset-quota';
      quota.textContent = images.length + (images.length === 1 ? ' image' : ' images') +
        ' \u00b7 ' + fonts.length + (fonts.length === 1 ? ' font' : ' fonts') +
        ' \u00b7 ' + formatBytes(totalAssetBytes(project)) + ' / 4 MB';
      frag.appendChild(quota);
      var i;
      for (i = 0; i < images.length; i++) {
        if (images[i]) frag.appendChild(renderImageRow(images[i]));
      }
      for (i = 0; i < fonts.length; i++) {
        if (fonts[i]) frag.appendChild(renderFontRow(fonts[i]));
      }
    }
    while (assetList.firstChild) assetList.removeChild(assetList.firstChild);
    assetList.appendChild(frag);
  }

  /* ---------- events ---------- */

  function onProjectChange(detail) {
    var project = detail && detail.project ? detail.project : currentProject();
    reconcileFonts(project);
    var current = assetLists(project);
    var imagesChanged = !sameAssetList(lastImages, current.images, 'image');
    var fontsChanged = !sameAssetList(lastFonts, current.fonts, 'font');
    if (imagesChanged) lastImages = current.images.slice();
    if (fontsChanged) lastFonts = current.fonts.slice();
    if (imagesChanged || fontsChanged) render();
    if (fontsChanged) ensureProjectFonts(project);
  }

  function processFiles(files) {
    var index = 0;
    function step() {
      if (index >= files.length) return Promise.resolve();
      var file = files[index++];
      var info = resolveFileKind(file);
      var job;
      if (!info) {
        notify('Unsupported file "' + cleanName(file && file.name, 'file') + '". Use PNG, JPEG, WebP, GIF, SVG, or WOFF/WOFF2/TTF/OTF.', 'error');
        job = Promise.resolve();
      } else if (info.kind === 'image') {
        job = addImage(file).catch(function () {});
      } else {
        job = addFont(file).catch(function () {});
      }
      return job.then(step);
    }
    return step();
  }

  function onFilesSelected(event) {
    var input = event && event.currentTarget ? event.currentTarget : fileInput;
    var files = [];
    if (input && input.files) {
      for (var i = 0; i < input.files.length; i++) files.push(input.files[i]);
    }
    if (input) input.value = '';
    if (!files.length) return;
    fileChain = fileChain.then(function () {
      return processFiles(files);
    }).then(function () {}, function () {});
  }

  function onUploadClick(event) {
    if (event && typeof event.preventDefault === 'function') event.preventDefault();
    if (!fileInput) return;
    try { fileInput.value = ''; } catch (e) { /* ignore */ }
    fileInput.click();
  }

  function onListClick(event) {
    var target = event && event.target;
    if (!target || typeof target.closest !== 'function') return;
    var button = target.closest('[data-asset-action]');
    if (!button || !assetList || !assetList.contains(button)) return;
    var row = button.closest('.sf-asset-row');
    var assetId = row ? row.getAttribute('data-asset-id') : '';
    var action = button.getAttribute('data-asset-action');
    if (!assetId) return;
    if (action === 'insert') {
      insertImage(assetId);
    } else if (action === 'delete') {
      remove(assetId);
    }
  }

  /* ---------- lifecycle ---------- */

  function init() {
    if (initialized) {
      var existing = currentProject();
      reconcileFonts(existing);
      var existingAssets = assetLists(existing);
      lastImages = existingAssets.images.slice();
      lastFonts = existingAssets.fonts.slice();
      render();
      return ensureProjectFonts(existing);
    }
    initialized = true;

    assetList = getEl('sf-asset-list');
    uploadBtn = getEl('sf-asset-upload');
    fileInput = getEl('sf-asset-file');

    if (assetList) {
      assetList.setAttribute('role', 'list');
      assetList.addEventListener('click', onListClick);
    }
    if (uploadBtn) {
      if (!uploadBtn.getAttribute('type')) uploadBtn.setAttribute('type', 'button');
      if (SF.icon && typeof SF.icon === 'function' && !uploadBtn.querySelector('[data-sf-asset-upload-icon]')) {
        var iconSpan = document.createElement('span');
        iconSpan.setAttribute('data-sf-asset-upload-icon', '');
        iconSpan.setAttribute('aria-hidden', 'true');
        iconSpan.style.display = 'inline-flex';
        iconSpan.style.alignItems = 'center';
        iconSpan.style.verticalAlign = '-3px';
        iconSpan.style.marginRight = '6px';
        iconSpan.style.lineHeight = '0';
        appendTrustedIcon(iconSpan, 'upload', 16, '');
        uploadBtn.insertBefore(iconSpan, uploadBtn.firstChild);
      }
      uploadBtn.addEventListener('click', onUploadClick);
    }
    if (fileInput) {
      fileInput.addEventListener('change', onFilesSelected);
    }
    if (SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('project:change', onProjectChange);
    }

    var project = currentProject();
    reconcileFonts(project);
    var current = assetLists(project);
    lastImages = current.images.slice();
    lastFonts = current.fonts.slice();
    render();
    return ensureProjectFonts(project);
  }

  SF.assets = {
    list: list,
    addImage: addImage,
    addFont: addFont,
    insertImage: insertImage,
    remove: remove
  };

  SF.modules = SF.modules || {};
  SF.modules.assets = { init: init };
})();
