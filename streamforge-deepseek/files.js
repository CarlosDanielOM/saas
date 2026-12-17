(function () {
  'use strict';

  var SF = window.SF = window.SF || {};
  SF.modules = SF.modules || {};

  var MAX_IMPORT_BYTES = 32 * 1024 * 1024;
  var MAX_IMPORT_CHARS = 32 * 1024 * 1024;
  var MAX_ITEMS = 5000;
  var MAX_TRACKS = 10000;
  var MAX_TOTAL_KEYS = 200000;
  var MAX_EVENTS = 2000;
  var MAX_EVENT_PARTS = 100000;
  var MAX_IMAGES = 1000;
  var MAX_FONTS = 500;
  var MAX_SINGLE_DATA_URL = 16 * 1024 * 1024;
  var MAX_TOTAL_DATA_URL = 48 * 1024 * 1024;

  var importSequence = 0;
  var boundInput = null;

  function slug(value) {
    var text = String(value == null ? '' : value)
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 64);
    return text || 'streamforge';
  }

  function htmlEscape(value) {
    return String(value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function cssString(value) {
    var text = String(value);
    var out = '"';
    for (var i = 0; i < text.length; i += 1) {
      var ch = text.charAt(i);
      var code = text.charCodeAt(i);
      if (ch === '"' || ch === '\\') {
        out += '\\' + ch;
      } else if (ch === '<') {
        out += '\\3c ';
      } else if (ch === '>') {
        out += '\\3e ';
      } else if (code < 0x20 || code === 0x7f) {
        out += '\\' + code.toString(16) + ' ';
      } else {
        out += ch;
      }
    }
    return out + '"';
  }

  function protectScriptSource(source) {
    var text = String(source);
    var commentOpen = '<' + '!' + '--';
    if (text.indexOf(commentOpen) !== -1) {
      text = text.split(commentOpen).join('<\\u0021--');
    }
    return text.replace(/<\/script/gi, function (match) {
      return '<\\/' + match.slice(2);
    });
  }

  function encodeForScript(value) {
    var json = JSON.stringify(value);
    if (typeof json !== 'string') {
      throw new Error('Project could not be serialized.');
    }
    return JSON.stringify(json)
      .replace(/</g, '\\u003c')
      .replace(/>/g, '\\u003e')
      .replace(/\u2028/g, '\\u2028')
      .replace(/\u2029/g, '\\u2029');
  }

  function fontFormat(font) {
    var hint = String(font.mime || '').toLowerCase()
      + ' ' + String(font.name || '').toLowerCase()
      + ' ' + String(font.dataUrl || '').slice(0, 120).toLowerCase();
    if (hint.indexOf('woff2') !== -1) return 'woff2';
    if (hint.indexOf('woff') !== -1) return 'woff';
    if (hint.indexOf('truetype') !== -1 || hint.indexOf('ttf') !== -1) return 'truetype';
    if (hint.indexOf('opentype') !== -1 || hint.indexOf('otf') !== -1) return 'opentype';
    return '';
  }

  function buildFontCss(project) {
    var fonts = project && project.assets && Array.isArray(project.assets.fonts)
      ? project.assets.fonts
      : [];
    var rules = [];
    for (var i = 0; i < fonts.length; i += 1) {
      var font = fonts[i];
      if (!font || typeof font !== 'object') continue;
      var family = typeof font.family === 'string' ? font.family : '';
      var dataUrl = typeof font.dataUrl === 'string' ? font.dataUrl : '';
      if (!family || !/^data:/i.test(dataUrl) || /[\u0000-\u001f\u007f]/.test(dataUrl)) continue;
      var weight = font.weight === '700' ? '700' : '400';
      var style = font.style === 'italic' ? 'italic' : 'normal';
      var format = fontFormat(font);
      var src = 'url(' + cssString(dataUrl) + ')';
      if (format) src += ' format(' + cssString(format) + ')';
      rules.push('@font-face{font-family:' + cssString(family)
        + ';src:' + src
        + ';font-weight:' + weight
        + ';font-style:' + style
        + ';font-display:block}');
    }
    return rules.join('\n');
  }

  function runtimeFnSource(name) {
    var runtime = SF.runtime;
    if (!runtime || typeof runtime[name] !== 'function') {
      throw new Error('Shared runtime function "' + name + '" is unavailable.');
    }
    var source = String(Function.prototype.toString.call(runtime[name])).trim();
    if (!source) {
      throw new Error('Shared runtime function "' + name + '" has no source.');
    }
    if (/^(?:async\s+)?[A-Za-z_$][\w$]*\s*\(/.test(source)) {
      source = source.replace(/^(async\s+)?/, function (match, asyncPrefix) {
        return (asyncPrefix || '') + 'function ';
      });
    }
    return protectScriptSource(source);
  }

  function buildObsScript(project) {
    var projectLiteral = encodeForScript(project);
    var lines = [];
    lines.push('(function () {');
    lines.push("'use strict';");
    lines.push('var __SF_RT__ = {');
    lines.push('createState: ' + runtimeFnSource('createState') + ',');
    lines.push('trigger: ' + runtimeFnSource('trigger') + ',');
    lines.push('advance: ' + runtimeFnSource('advance') + ',');
    lines.push('renderScene: ' + runtimeFnSource('renderScene'));
    lines.push('};');
    lines.push('var __SF_PROJECT_JSON__ = ' + projectLiteral + ';');
    lines.push('var project = JSON.parse(__SF_PROJECT_JSON__);');
    lines.push("var stage = document.getElementById('sf-obs-stage');");
    lines.push('if (!stage) return;');
    lines.push('var duration = Number(project && project.timeline && project.timeline.duration);');
    lines.push('if (!isFinite(duration) || duration < 1) duration = 30000;');
    lines.push('var loop = Boolean(project && project.timeline && project.timeline.loop);');
    lines.push('var rt = __SF_RT__.createState(project, 0);');
    lines.push('var start = performance.now();');
    lines.push('function currentTime(now) {');
    lines.push('  if (now < start) return 0;');
    lines.push('  var elapsed = now - start;');
    lines.push('  if (loop) {');
    lines.push('    var wrapped = elapsed % duration;');
    lines.push('    return wrapped < 0 ? 0 : wrapped;');
    lines.push('  }');
    lines.push('  return elapsed > duration ? duration : elapsed;');
    lines.push('}');
    lines.push('function fitStage() {');
    lines.push("  var viewWidth = window.innerWidth || document.documentElement.clientWidth || 0;");
    lines.push("  var viewHeight = window.innerHeight || document.documentElement.clientHeight || 0;");
    lines.push('  if (!(viewWidth > 0) || !(viewHeight > 0)) return;');
    lines.push('  var scale = Math.min(viewWidth / 1920, viewHeight / 1080);');
    lines.push('  if (!isFinite(scale) || scale <= 0) return;');
    lines.push('  var offsetX = (viewWidth - 1920 * scale) / 2;');
    lines.push('  var offsetY = (viewHeight - 1080 * scale) / 2;');
    lines.push("  stage.style.transform = 'translate(' + offsetX + 'px,' + offsetY + 'px) scale(' + scale + ')';");
    lines.push('}');
    lines.push('function renderAt(now) {');
    lines.push('  var timeMs = currentTime(now);');
    lines.push('  __SF_RT__.advance(project, timeMs, now, rt);');
    lines.push('  __SF_RT__.renderScene(stage, project, timeMs, now, rt);');
    lines.push('}');
    lines.push('function frame(now) {');
    lines.push('  renderAt(now);');
    lines.push('  window.requestAnimationFrame(frame);');
    lines.push('}');
    lines.push('function triggerEvent(type, payload) {');
    lines.push('  var now = performance.now();');
    lines.push('  var timeMs = currentTime(now);');
    lines.push("  var data = payload && typeof payload === 'object' ? payload : {};");
    lines.push('  var fired = __SF_RT__.trigger(project, String(type == null ? \'\' : type), data, timeMs, now, rt);');
    lines.push('  renderAt(now);');
    lines.push('  return fired;');
    lines.push('}');
    lines.push("window.addEventListener('message', function (event) {");
    lines.push('  var data = event && event.data;');
    lines.push("  if (!data || typeof data !== 'object') return;");
    lines.push('  var request = data.sfTrigger;');
    lines.push("  if (!request || typeof request !== 'object' || typeof request.type !== 'string') return;");
    lines.push("  var payload = request.payload && typeof request.payload === 'object' ? request.payload : {};");
    lines.push('  triggerEvent(request.type, payload);');
    lines.push('});');
    lines.push("window.addEventListener('resize', fitStage);");
    lines.push('window.__SF_OBS__ = {');
    lines.push('  project: project,');
    lines.push('  trigger: triggerEvent,');
    lines.push('  now: function () { return currentTime(performance.now()); }');
    lines.push('};');
    lines.push('fitStage();');
    lines.push('renderAt(start);');
    lines.push('window.requestAnimationFrame(frame);');
    lines.push('})();');
    return lines.join('\n');
  }

  function resolveProject(project) {
    if (project !== undefined) return project;
    if (!SF.store || typeof SF.store.get !== 'function') {
      throw new Error('Project store is unavailable.');
    }
    return SF.store.get();
  }

  function utf8ByteLength(text) {
    var bytes = 0;
    for (var i = 0; i < text.length; i += 1) {
      var code = text.charCodeAt(i);
      if (code < 0x80) {
        bytes += 1;
      } else if (code < 0x800) {
        bytes += 2;
      } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
        var next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          bytes += 4;
          i += 1;
        } else {
          bytes += 3;
        }
      } else {
        bytes += 3;
      }
    }
    return bytes;
  }

  function exportJSON(project) {
    var resolved = resolveProject(project);
    if (!resolved || typeof resolved !== 'object' || Array.isArray(resolved)) {
      throw new Error('No project is available to export.');
    }
    checkProjectBounds(resolved);
    var text = JSON.stringify(resolved, null, 2);
    if (typeof text !== 'string') {
      throw new Error('Project could not be exported.');
    }
    if (utf8ByteLength(text) <= MAX_IMPORT_BYTES) return text;
    var compact = JSON.stringify(resolved);
    if (typeof compact !== 'string') {
      throw new Error('Project could not be exported.');
    }
    if (utf8ByteLength(compact) > MAX_IMPORT_BYTES) {
      throw new Error('Project file is too large to export (compact JSON exceeds 32 MB). Reduce items, keyframes, events, or asset sizes before downloading.');
    }
    return compact;
  }

  function downloadJSON(project) {
    var resolved = resolveProject(project);
    var text = exportJSON(resolved);
    if (!SF.util || typeof SF.util.download !== 'function') {
      throw new Error('Download helper is unavailable.');
    }
    var name = resolved && resolved.meta && typeof resolved.meta.name === 'string'
      ? resolved.meta.name
      : 'streamforge';
    SF.util.download(slug(name) + '.json', text, 'application/json');
    return text;
  }

  function checkProjectBounds(raw) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return;

    if (Array.isArray(raw.items) && raw.items.length > MAX_ITEMS) {
      throw new Error('Project has too many items (limit ' + MAX_ITEMS + ').');
    }

    if (raw.timeline && typeof raw.timeline === 'object' && Array.isArray(raw.timeline.tracks)) {
      var tracks = raw.timeline.tracks;
      if (tracks.length > MAX_TRACKS) {
        throw new Error('Project has too many tracks (limit ' + MAX_TRACKS + ').');
      }
      var totalKeys = 0;
      for (var i = 0; i < tracks.length; i += 1) {
        var track = tracks[i];
        if (track && typeof track === 'object' && Array.isArray(track.keys)) {
          totalKeys += track.keys.length;
          if (totalKeys > MAX_TOTAL_KEYS) {
            throw new Error('Project has too many keyframes (limit ' + MAX_TOTAL_KEYS + ').');
          }
        }
      }
    }

    if (Array.isArray(raw.events)) {
      var events = raw.events;
      if (events.length > MAX_EVENTS) {
        throw new Error('Project has too many events (limit ' + MAX_EVENTS + ').');
      }
      var parts = 0;
      for (var j = 0; j < events.length; j += 1) {
        var event = events[j];
        if (!event || typeof event !== 'object') continue;
        if (Array.isArray(event.conditions)) parts += event.conditions.length;
        if (Array.isArray(event.actions)) parts += event.actions.length;
        if (parts > MAX_EVENT_PARTS) {
          throw new Error('Project has too many event conditions or actions (limit ' + MAX_EVENT_PARTS + ').');
        }
      }
    }

    if (raw.assets && typeof raw.assets === 'object') {
      var totalData = 0;
      var checkAssets = function (list, max, label) {
        if (!Array.isArray(list)) return;
        if (list.length > max) {
          throw new Error('Project has too many ' + label + ' (limit ' + max + ').');
        }
        for (var index = 0; index < list.length; index += 1) {
          var asset = list[index];
          if (!asset || typeof asset !== 'object') continue;
          if (typeof asset.dataUrl === 'string') {
            if (asset.dataUrl.length > MAX_SINGLE_DATA_URL) {
              throw new Error('Project asset data is too large.');
            }
            totalData += asset.dataUrl.length;
            if (totalData > MAX_TOTAL_DATA_URL) {
              throw new Error('Project asset data is too large.');
            }
          }
        }
      };
      checkAssets(raw.assets.images, MAX_IMAGES, 'images');
      checkAssets(raw.assets.fonts, MAX_FONTS, 'fonts');
    }
  }

  function importJSON(text) {
    if (typeof text !== 'string') {
      throw new Error('Project file must be text.');
    }
    if (text.length > MAX_IMPORT_CHARS || utf8ByteLength(text) > MAX_IMPORT_BYTES) {
      throw new Error('Project file is too large (limit 32 MB).');
    }
    var source = text;
    if (source.charCodeAt(0) === 0xfeff) source = source.slice(1);

    var raw;
    try {
      raw = JSON.parse(source);
    } catch (error) {
      throw new Error('Invalid JSON: ' + (error && error.message ? error.message : 'could not parse file'));
    }

    checkProjectBounds(raw);
    if (!SF.schema || typeof SF.schema.normalizeProject !== 'function') {
      throw new Error('Project schema is unavailable.');
    }
    var normalized = SF.schema.normalizeProject(raw);
    checkProjectBounds(normalized);
    if (!SF.store || typeof SF.store.replaceProject !== 'function') {
      throw new Error('Project store is unavailable.');
    }
    SF.store.replaceProject(normalized, {
      label: 'Import project',
      source: 'files',
      history: true
    });
    return normalized;
  }

  function newProject() {
    if (SF.templates && typeof SF.templates.apply === 'function') {
      return SF.templates.apply();
    }
    if (!SF.schema || typeof SF.schema.blankProject !== 'function'
      || !SF.store || typeof SF.store.replaceProject !== 'function') {
      throw new Error('Templates are unavailable.');
    }
    return SF.store.replaceProject(SF.schema.blankProject(), {
      label: 'New project',
      source: 'files',
      history: true
    });
  }

  function buildOBS(project) {
    var resolved = resolveProject(project);
    if (!SF.schema || typeof SF.schema.normalizeProject !== 'function') {
      throw new Error('Project schema is unavailable.');
    }
    var normalized = SF.schema.normalizeProject(resolved);
    var title = normalized.meta && typeof normalized.meta.name === 'string' && normalized.meta.name
      ? normalized.meta.name
      : 'StreamForge';
    var css = [
      'html,body{margin:0;width:100%;height:100%;background:transparent;overflow:hidden}',
      '#sf-obs-stage{position:absolute;left:0;top:0;width:1920px;height:1080px;transform-origin:0 0;overflow:hidden;pointer-events:none}'
    ];
    var fontCss = buildFontCss(normalized);
    if (fontCss) css.push(fontCss);
    var script = buildObsScript(normalized);
    var styleOpen = '<' + 'style' + '>';
    var styleClose = '<' + '/style' + '>';
    var scriptOpen = '<' + 'script' + '>';
    var scriptClose = '<' + '/script' + '>';
    return [
      '<!doctype html>',
      '<html lang="en">',
      '<head>',
      '<meta charset="utf-8">',
      '<meta name="viewport" content="width=device-width, initial-scale=1">',
      '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; img-src data:; font-src data:; style-src \'unsafe-inline\'; script-src \'unsafe-inline\'">',
      '<title>' + htmlEscape(title) + '</title>',
      styleOpen,
      css.join('\n'),
      styleClose,
      '</head>',
      '<body>',
      '<div id="sf-obs-stage"></div>',
      scriptOpen,
      script,
      scriptClose,
      '</body>',
      '</html>',
      ''
    ].join('\n');
  }

  function downloadOBS(project) {
    var resolved = resolveProject(project);
    var html = buildOBS(resolved);
    if (!SF.util || typeof SF.util.download !== 'function') {
      throw new Error('Download helper is unavailable.');
    }
    var name = resolved && resolved.meta && typeof resolved.meta.name === 'string'
      ? resolved.meta.name
      : 'streamforge';
    SF.util.download(slug(name) + '.obs.html', html, 'text/html;charset=utf-8');
    return html;
  }

  function showToast(message, kind) {
    if (SF.bus && typeof SF.bus.emit === 'function') {
      try {
        SF.bus.emit('toast', { message: message, kind: kind || 'info' });
      } catch (error) {
        // Toast delivery must never interrupt file handling.
      }
    }
  }

  function readFileText(file) {
    if (typeof file.text === 'function') {
      try {
        return Promise.resolve(file.text());
      } catch (error) {
        return Promise.reject(error);
      }
    }
    return new Promise(function (resolve, reject) {
      var reader = new FileReader();
      reader.onload = function () {
        resolve(String(reader.result == null ? '' : reader.result));
      };
      reader.onerror = function () {
        reject(reader.error || new Error('Could not read file.'));
      };
      reader.readAsText(file);
    });
  }

  function init() {
    var input = SF.util && typeof SF.util.$ === 'function'
      ? SF.util.$('#sf-file-input')
      : document.getElementById('sf-file-input');
    if (!input || input === boundInput) return;
    boundInput = input;
    input.addEventListener('change', function () {
      var file = input.files && input.files.length ? input.files[0] : null;
      if (!file) return;
      var sequence = ++importSequence;
      input.value = '';
      if (typeof file.size === 'number' && file.size > MAX_IMPORT_BYTES) {
        showToast('Import failed: file is too large (limit 32 MB).', 'error');
        return;
      }
      readFileText(file).then(function (text) {
        if (sequence !== importSequence) return;
        try {
          importJSON(text);
          showToast('Project imported.', 'ok');
        } catch (error) {
          showToast('Import failed: ' + (error && error.message ? error.message : String(error)), 'error');
        }
      }, function () {
        if (sequence !== importSequence) return;
        showToast('Import failed: could not read the selected file.', 'error');
      });
    });
  }

  SF.files = {
    exportJSON: exportJSON,
    downloadJSON: downloadJSON,
    importJSON: importJSON,
    newProject: newProject,
    buildOBS: buildOBS,
    downloadOBS: downloadOBS
  };

  SF.modules.files = { init: init };
})();
