/* StreamForge Standalone Prototype - inspector.js
 * Owns #sf-inspector. No DOM access or state reads at evaluation time.
 */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};
  SF.modules = SF.modules || {};

  var NUMBER_FIELDS = {
    x: { min: -10000000, max: 10000000, step: 1 },
    y: { min: -10000000, max: 10000000, step: 1 },
    width: { min: 8, max: 1000000, step: 1 },
    height: { min: 8, max: 1000000, step: 1 },
    opacity: { min: 0, max: 100, step: 1 },
    rotation: { min: -36000, max: 36000, step: 1 },
    scaleX: { min: 0.01, max: 1000, step: 0.01 },
    scaleY: { min: 0.01, max: 1000, step: 0.01 },
    'text.fontSize': { min: 1, max: 2000, step: 1 },
    'text.lineHeight': { min: 0.1, max: 20, step: 0.05 },
    'text.letterSpacing': { min: -1000, max: 1000, step: 0.5 },
    'text.strokeWidth': { min: 0, max: 500, step: 0.5 },
    'text.shadowBlur': { min: 0, max: 500, step: 0.5 },
    'shape.strokeWidth': { min: 0, max: 500, step: 0.5 },
    'shape.radius': { min: 0, max: 100000, step: 1 }
  };

  var BASE_PROPS = ['name', 'x', 'y', 'width', 'height', 'opacity', 'rotation', 'scaleX', 'scaleY'];
  var TEXT_PROPS = [
    'content', 'fontFamily', 'fontSize', 'fontWeight', 'color', 'align',
    'lineHeight', 'letterSpacing', 'strokeColor', 'strokeWidth', 'shadowColor', 'shadowBlur'
  ];
  var SHAPE_PROPS = ['kind', 'fill', 'stroke', 'strokeWidth', 'radius'];
  var IMAGE_PROPS = ['assetId', 'fit'];

  var ACTION_LABELS = {
    name: 'Rename layer',
    x: 'Move layer',
    y: 'Move layer',
    width: 'Resize layer',
    height: 'Resize layer',
    opacity: 'Change opacity',
    rotation: 'Rotate layer',
    scaleX: 'Scale layer',
    scaleY: 'Scale layer',
    'text.content': 'Edit text',
    'text.fontFamily': 'Change font family',
    'text.fontSize': 'Change font size',
    'text.fontWeight': 'Change font weight',
    'text.color': 'Change text color',
    'text.align': 'Change text alignment',
    'text.lineHeight': 'Change line height',
    'text.letterSpacing': 'Change letter spacing',
    'text.strokeColor': 'Change outline color',
    'text.strokeWidth': 'Change outline width',
    'text.shadowColor': 'Change shadow color',
    'text.shadowBlur': 'Change shadow blur',
    'shape.kind': 'Change shape kind',
    'shape.fill': 'Change fill color',
    'shape.stroke': 'Change stroke color',
    'shape.strokeWidth': 'Change stroke width',
    'shape.radius': 'Change corner radius',
    'image.assetId': 'Change image asset',
    'image.fit': 'Change image fit'
  };

  var state = {
    root: null,
    bound: false,
    project: null,
    ids: [],
    itemId: null,
    type: null,
    locked: false
  };

  /* ---------- low-level helpers ---------- */

  function clamp(n, min, max) {
    return n < min ? min : n > max ? max : n;
  }

  function formatNumber(n) {
    if (typeof n !== 'number' || !isFinite(n)) return '';
    var rounded = Math.round(n * 1000) / 1000;
    if (rounded === 0) rounded = 0;
    return String(rounded);
  }

  function colorInputValue(v) {
    if (typeof v === 'string') {
      var t = v.trim();
      if (/^#[0-9a-fA-F]{6}$/.test(t)) return t.toLowerCase();
      if (/^#[0-9a-fA-F]{3}$/.test(t)) {
        return ('#' + t.charAt(1) + t.charAt(1) + t.charAt(2) + t.charAt(2) + t.charAt(3) + t.charAt(3)).toLowerCase();
      }
    }
    return '#000000';
  }

  function findItem(project, id) {
    if (!project || !project.items) return null;
    for (var i = 0; i < project.items.length; i++) {
      if (project.items[i] && project.items[i].id === id) return project.items[i];
    }
    return null;
  }

  function resolveSelection(project) {
    var ids = (SF.store && typeof SF.store.getSelection === 'function') ? SF.store.getSelection() : [];
    var out = [];
    var seen = {};
    if (!ids || !ids.length) return out;
    for (var i = 0; i < ids.length; i++) {
      var id = ids[i];
      if (!id || seen[id]) continue;
      if (!findItem(project, id)) continue;
      seen[id] = true;
      out.push(id);
    }
    return out;
  }

  function readProp(item, prop) {
    if (!item) return undefined;
    var dot = prop.indexOf('.');
    if (dot === -1) return item[prop];
    var group = item[prop.slice(0, dot)];
    if (!group) return undefined;
    return group[prop.slice(dot + 1)];
  }

  function readDisplayValue(item, prop) {
    if (!item) return '';
    if (prop === 'opacity') {
      var op = Number(item.opacity);
      return isFinite(op) ? op * 100 : 100;
    }
    return readProp(item, prop);
  }

  function isAllowedProp(type, prop) {
    if (BASE_PROPS.indexOf(prop) !== -1) return true;
    if (type === 'text' && prop.indexOf('text.') === 0) {
      return TEXT_PROPS.indexOf(prop.slice(5)) !== -1;
    }
    if (type === 'shape' && prop.indexOf('shape.') === 0) {
      return SHAPE_PROPS.indexOf(prop.slice(6)) !== -1;
    }
    if (type === 'image' && prop.indexOf('image.') === 0) {
      return IMAGE_PROPS.indexOf(prop.slice(6)) !== -1;
    }
    return false;
  }

  function sameValue(prop, current, next) {
    if (prop === 'image.assetId') {
      return (current == null ? null : current) === (next == null ? null : next);
    }
    if (prop === 'opacity' || NUMBER_FIELDS[prop] || prop === 'text.fontWeight') {
      return Number(current) === Number(next);
    }
    return current === next;
  }

  function labelFor(prop) {
    return ACTION_LABELS[prop] || ('Edit ' + prop);
  }

  function typeLabel(type) {
    if (type === 'text') return 'Text';
    if (type === 'shape') return 'Shape';
    if (type === 'image') return 'Image';
    return 'Layer';
  }

  function isFocusInside() {
    if (!state.root) return false;
    var active = document.activeElement;
    return !!(active && active !== state.root && state.root.contains(active));
  }

  /* ---------- DOM builders (contract classes only) ---------- */

  function el(tag, className) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    return node;
  }

  function span(className, text) {
    var node = el('span', className);
    if (text != null) node.textContent = text;
    return node;
  }

  function hint(text) {
    var node = el('p', 'sf-hint');
    node.textContent = text;
    return node;
  }

  function heading(text) {
    var node = el('div', 'sf-label');
    node.textContent = text;
    return node;
  }

  function fieldWrap(labelText, control) {
    var label = el('label', 'sf-field');
    label.appendChild(span('sf-label', labelText));
    label.appendChild(control);
    return label;
  }

  function grid2(children) {
    var grid = el('div', 'sf-grid-2');
    for (var i = 0; i < children.length; i++) {
      if (children[i]) grid.appendChild(children[i]);
    }
    return grid;
  }

  function numberField(labelText, prop, item, locked) {
    var cfg = NUMBER_FIELDS[prop] || {};
    var input = el('input', 'sf-input');
    input.type = 'number';
    input.setAttribute('data-prop', prop);
    input.autocomplete = 'off';
    if (cfg.min != null) input.setAttribute('min', String(cfg.min));
    if (cfg.max != null) input.setAttribute('max', String(cfg.max));
    if (cfg.step != null) input.setAttribute('step', String(cfg.step));
    input.value = formatNumber(readDisplayValue(item, prop));
    if (locked) input.disabled = true;
    return fieldWrap(labelText, input);
  }

  function colorField(labelText, prop, item, locked) {
    var input = el('input', 'sf-color');
    input.type = 'color';
    input.setAttribute('data-prop', prop);
    input.value = colorInputValue(readProp(item, prop));
    if (locked) input.disabled = true;
    return fieldWrap(labelText, input);
  }

  function textareaField(labelText, prop, item, locked) {
    var area = el('textarea', 'sf-textarea');
    area.setAttribute('data-prop', prop);
    area.setAttribute('rows', '3');
    area.setAttribute('spellcheck', 'true');
    var raw = readProp(item, prop);
    area.value = raw == null ? '' : String(raw);
    if (locked) area.disabled = true;
    return fieldWrap(labelText, area);
  }

  function selectField(labelText, prop, options, item, locked) {
    var select = el('select', 'sf-select');
    select.setAttribute('data-prop', prop);
    var i;
    for (i = 0; i < options.length; i++) {
      var opt = document.createElement('option');
      opt.value = options[i].value;
      opt.textContent = options[i].label;
      select.appendChild(opt);
    }
    var raw = readProp(item, prop);
    var current = prop === 'image.assetId'
      ? (raw == null ? '' : String(raw))
      : (raw == null ? '' : String(raw));
    var found = false;
    for (i = 0; i < options.length; i++) {
      if (options[i].value === current) { found = true; break; }
    }
    if (!found && current !== '') {
      var extra = document.createElement('option');
      extra.value = current;
      extra.textContent = current;
      select.appendChild(extra);
    }
    select.value = current;
    if (locked) select.disabled = true;
    return fieldWrap(labelText, select);
  }

  function section() {
    return el('div', 'sf-section');
  }

  /* ---------- option lists ---------- */

  function fontOptions(project) {
    var opts = [
      { value: 'system-ui, sans-serif', label: 'System UI' },
      { value: 'Georgia, serif', label: 'Georgia' },
      { value: '"Courier New", monospace', label: 'Courier New' }
    ];
    var seen = {};
    var i;
    for (i = 0; i < opts.length; i++) seen[opts[i].value] = true;
    var fonts = (project.assets && project.assets.fonts) ? project.assets.fonts : [];
    for (i = 0; i < fonts.length; i++) {
      var f = fonts[i];
      if (!f || !f.family || seen[f.family]) continue;
      seen[f.family] = true;
      var label = f.name || f.family;
      var bits = [];
      if (f.weight === '700') bits.push('Bold');
      if (f.style === 'italic') bits.push('Italic');
      if (bits.length) label += ' (' + bits.join(' ') + ')';
      opts.push({ value: f.family, label: label });
    }
    return opts;
  }

  function weightOptions() {
    return [
      { value: '100', label: '100 Thin' },
      { value: '200', label: '200 Extra Light' },
      { value: '300', label: '300 Light' },
      { value: '400', label: '400 Regular' },
      { value: '500', label: '500 Medium' },
      { value: '600', label: '600 Semi Bold' },
      { value: '700', label: '700 Bold' },
      { value: '800', label: '800 Extra Bold' },
      { value: '900', label: '900 Black' }
    ];
  }

  function alignOptions() {
    return [
      { value: 'left', label: 'Left' },
      { value: 'center', label: 'Center' },
      { value: 'right', label: 'Right' }
    ];
  }

  function shapeKindOptions() {
    return [
      { value: 'rect', label: 'Rectangle' },
      { value: 'roundRect', label: 'Rounded rectangle' },
      { value: 'ellipse', label: 'Ellipse' },
      { value: 'diamond', label: 'Diamond' },
      { value: 'star', label: 'Star' },
      { value: 'triangle', label: 'Triangle' }
    ];
  }

  function imageAssetOptions(project) {
    var opts = [{ value: '', label: 'None (use fallback)' }];
    var images = (project.assets && project.assets.images) ? project.assets.images : [];
    for (var i = 0; i < images.length; i++) {
      var img = images[i];
      if (!img || !img.id) continue;
      var label = img.name || 'Image';
      if (isFinite(Number(img.width)) && isFinite(Number(img.height)) && Number(img.width) > 0 && Number(img.height) > 0) {
        label += ' (' + img.width + ' \u00d7 ' + img.height + ')';
      }
      opts.push({ value: img.id, label: label });
    }
    return opts;
  }

  function fitOptions() {
    return [
      { value: 'contain', label: 'Contain' },
      { value: 'cover', label: 'Cover' },
      { value: 'fill', label: 'Fill' }
    ];
  }

  /* ---------- render ---------- */

  function buildProjectInfo(project) {
    var frag = document.createDocumentFragment();
    var items = project.items || [];
    var tracks = (project.timeline && project.timeline.tracks) ? project.timeline.tracks : [];
    var events = project.events || [];
    var images = (project.assets && project.assets.images) ? project.assets.images : [];
    var fonts = (project.assets && project.assets.fonts) ? project.assets.fonts : [];
    var counts = { text: 0, shape: 0, image: 0 };
    for (var i = 0; i < items.length; i++) {
      if (items[i] && counts[items[i].type] != null) counts[items[i].type]++;
    }
    var keys = 0;
    for (i = 0; i < tracks.length; i++) {
      if (tracks[i] && tracks[i].keys) keys += tracks[i].keys.length;
    }

    var sec = section();
    var chips = el('div', 'sf-row');
    chips.appendChild(span('sf-chip', 'Project'));
    chips.appendChild(span('sf-chip', '1920 \u00d7 1080'));
    chips.appendChild(span('sf-chip', 'Transparent'));
    sec.appendChild(chips);

    var name = (project.meta && project.meta.name) ? String(project.meta.name) : 'Untitled';
    sec.appendChild(hint('Project: ' + name));
    sec.appendChild(hint('Fixed 1920 \u00d7 1080 transparent canvas.'));

    var tiles = el('div', 'sf-grid-2');
    var stats = [
      ['Layers', items.length],
      ['Text', counts.text],
      ['Shapes', counts.shape],
      ['Images', counts.image],
      ['Keyframes', keys],
      ['Events', events.length],
      ['Image assets', images.length],
      ['Fonts', fonts.length]
    ];
    for (i = 0; i < stats.length; i++) {
      var tile = el('div', 'sf-field');
      tile.appendChild(span('sf-label', stats[i][0]));
      tile.appendChild(span('sf-badge', String(stats[i][1])));
      tiles.appendChild(tile);
    }
    sec.appendChild(tiles);
    sec.appendChild(hint('Select a layer on the stage or in the Layers tab to edit its properties.'));
    frag.appendChild(sec);
    return frag;
  }

  function buildMultiInfo(ids) {
    var frag = document.createDocumentFragment();
    var sec = section();
    var row = el('div', 'sf-row');
    row.appendChild(span('sf-badge', String(ids.length) + ' layers selected'));
    sec.appendChild(row);
    sec.appendChild(hint('Select a single layer to edit its properties.'));
    sec.appendChild(hint('Use the Layers tab to reorder, lock, hide, duplicate, or delete multiple layers.'));
    frag.appendChild(sec);
    return frag;
  }

  function buildSingle(project, item) {
    var locked = !!item.locked;
    var frag = document.createDocumentFragment();

    /* Identity + status */
    var identity = section();
    var head = el('div', 'sf-row');
    head.appendChild(span('sf-chip', typeLabel(item.type)));
    if (locked) head.appendChild(span('sf-badge', 'Locked'));
    if (item.hidden) head.appendChild(span('sf-badge', 'Hidden'));
    identity.appendChild(head);
    if (locked) {
      identity.appendChild(hint('This layer is locked. Unlock it in the Layers tab to edit its properties.'));
    } else if (item.hidden) {
      identity.appendChild(hint('This layer is hidden. Toggle visibility in the Layers tab to show it on the stage.'));
    }
    identity.appendChild(fieldWrap('Layer name', (function () {
      var input = el('input', 'sf-input');
      input.type = 'text';
      input.setAttribute('data-prop', 'name');
      input.setAttribute('autocomplete', 'off');
      input.value = item.name == null ? '' : String(item.name);
      if (locked) input.disabled = true;
      return input;
    })()));
    frag.appendChild(identity);

    /* Position & size */
    var geometry = section();
    geometry.appendChild(heading('Position & size'));
    geometry.appendChild(grid2([
      numberField('X', 'x', item, locked),
      numberField('Y', 'y', item, locked)
    ]));
    geometry.appendChild(grid2([
      numberField('Width', 'width', item, locked),
      numberField('Height', 'height', item, locked)
    ]));
    frag.appendChild(geometry);

    /* Transform */
    var transform = section();
    transform.appendChild(heading('Transform'));
    transform.appendChild(grid2([
      numberField('Opacity (%)', 'opacity', item, locked),
      numberField('Rotation (\u00b0)', 'rotation', item, locked)
    ]));
    transform.appendChild(grid2([
      numberField('Scale X', 'scaleX', item, locked),
      numberField('Scale Y', 'scaleY', item, locked)
    ]));
    frag.appendChild(transform);

    if (item.type === 'text' && item.text) {
      var textSec = section();
      textSec.appendChild(heading('Text'));
      textSec.appendChild(textareaField('Content', 'text.content', item, locked));
      textSec.appendChild(selectField('Font', 'text.fontFamily', fontOptions(project), item, locked));
      textSec.appendChild(grid2([
        numberField('Size', 'text.fontSize', item, locked),
        selectField('Weight', 'text.fontWeight', weightOptions(), item, locked)
      ]));
      textSec.appendChild(grid2([
        numberField('Line height', 'text.lineHeight', item, locked),
        numberField('Letter spacing', 'text.letterSpacing', item, locked)
      ]));
      textSec.appendChild(grid2([
        selectField('Align', 'text.align', alignOptions(), item, locked),
        colorField('Color', 'text.color', item, locked)
      ]));
      textSec.appendChild(grid2([
        colorField('Outline', 'text.strokeColor', item, locked),
        numberField('Outline width', 'text.strokeWidth', item, locked)
      ]));
      textSec.appendChild(grid2([
        colorField('Shadow', 'text.shadowColor', item, locked),
        numberField('Shadow blur', 'text.shadowBlur', item, locked)
      ]));
      frag.appendChild(textSec);
    }

    if (item.type === 'shape' && item.shape) {
      var shapeSec = section();
      shapeSec.appendChild(heading('Shape'));
      shapeSec.appendChild(selectField('Kind', 'shape.kind', shapeKindOptions(), item, locked));
      shapeSec.appendChild(grid2([
        colorField('Fill', 'shape.fill', item, locked),
        colorField('Stroke', 'shape.stroke', item, locked)
      ]));
      shapeSec.appendChild(grid2([
        numberField('Stroke width', 'shape.strokeWidth', item, locked),
        numberField('Corner radius', 'shape.radius', item, locked)
      ]));
      frag.appendChild(shapeSec);
    }

    if (item.type === 'image' && item.image) {
      var imageSec = section();
      imageSec.appendChild(heading('Image'));
      imageSec.appendChild(selectField('Asset', 'image.assetId', imageAssetOptions(project), item, locked));
      imageSec.appendChild(selectField('Fit', 'image.fit', fitOptions(), item, locked));
      var hasAsset = false;
      var images = (project.assets && project.assets.images) ? project.assets.images : [];
      if (item.image.assetId) {
        for (var i = 0; i < images.length; i++) {
          if (images[i] && images[i].id === item.image.assetId) { hasAsset = true; break; }
        }
        if (!hasAsset) imageSec.appendChild(hint('The linked asset is missing. Choose another image asset.'));
      } else if (item.image.src) {
        imageSec.appendChild(hint('Using the embedded fallback image (no asset linked).'));
      } else {
        imageSec.appendChild(hint('No image selected. Add one in the Assets tab, then choose it here.'));
      }
      frag.appendChild(imageSec);
    }

    return frag;
  }

  function render() {
    if (!state.root) return;
    var store = SF.store;
    if (!store || typeof store.get !== 'function') return;
    var project = store.get();
    var ids = resolveSelection(project);
    var scrollTop = state.root.scrollTop || 0;
    var frag;

    state.project = project;
    state.ids = ids;

    if (ids.length === 0) {
      state.itemId = null;
      state.type = null;
      state.locked = false;
      frag = buildProjectInfo(project);
    } else if (ids.length > 1) {
      state.itemId = null;
      state.type = null;
      state.locked = false;
      frag = buildMultiInfo(ids);
    } else {
      var item = findItem(project, ids[0]);
      if (!item) {
        state.itemId = null;
        state.type = null;
        state.locked = false;
        frag = buildProjectInfo(project);
      } else {
        state.itemId = item.id;
        state.type = item.type;
        state.locked = !!item.locked;
        frag = buildSingle(project, item);
      }
    }

    state.root.replaceChildren(frag);
    state.root.scrollTop = scrollTop;
  }

  /* ---------- control value sync / restore ---------- */

  function setInvalid(ctrl, invalid) {
    if (!ctrl) return;
    if (invalid) ctrl.setAttribute('aria-invalid', 'true');
    else ctrl.removeAttribute('aria-invalid');
  }

  function setControlFromItem(ctrl, prop, item) {
    if (!ctrl || !item) return;
    var raw = readProp(item, prop);
    if (ctrl.tagName === 'SELECT') {
      var selected = prop === 'image.assetId'
        ? (raw == null ? '' : String(raw))
        : (raw == null ? '' : String(raw));
      ctrl.value = selected;
    } else if (ctrl.type === 'color') {
      ctrl.value = colorInputValue(raw);
    } else if (ctrl.type === 'number') {
      ctrl.value = formatNumber(readDisplayValue(item, prop));
    } else {
      ctrl.value = raw == null ? '' : String(raw);
    }
    setInvalid(ctrl, false);
  }

  function restoreControl(ctrl, prop) {
    if (!ctrl || !state.root) return;
    var store = SF.store;
    if (!store || typeof store.get !== 'function') return;
    var project = store.get();
    var ids = resolveSelection(project);
    if (ids.length !== 1) return;
    var item = findItem(project, ids[0]);
    if (!item) return;
    if (!isAllowedProp(item.type, prop)) return;
    setControlFromItem(ctrl, prop, item);
  }

  function syncValues(project, item) {
    if (!state.root || !item) return;
    var controls = state.root.querySelectorAll('[data-prop]');
    for (var i = 0; i < controls.length; i++) {
      var ctrl = controls[i];
      var prop = ctrl.getAttribute('data-prop');
      if (!isAllowedProp(item.type, prop)) continue;
      setControlFromItem(ctrl, prop, item);
    }
  }

  /* ---------- commits ---------- */

  function applyCommit(prop, value, ctrl) {
    var store = SF.store;
    if (!store || typeof store.update !== 'function') return false;
    var project = store.get();
    var ids = resolveSelection(project);
    if (ids.length !== 1) {
      if (ctrl) restoreControl(ctrl, prop);
      render();
      return false;
    }
    var id = ids[0];
    var item = findItem(project, id);
    if (!item) {
      if (ctrl) restoreControl(ctrl, prop);
      render();
      return false;
    }
    if (item.locked || !isAllowedProp(item.type, prop)) {
      if (ctrl) restoreControl(ctrl, prop);
      return false;
    }
    var current = readProp(item, prop);
    if (sameValue(prop, current, value)) return false;

    try {
      store.update(labelFor(prop), function (draft) {
        var target = findItem(draft, id);
        if (!target || target.locked || !isAllowedProp(target.type, prop)) return;
        var dot = prop.indexOf('.');
        if (dot === -1) {
          target[prop] = value;
        } else {
          var group = prop.slice(0, dot);
          if (target[group]) target[group][prop.slice(dot + 1)] = value;
        }
      }, {
        source: 'inspector',
        coalesceKey: 'inspector:' + id + ':' + prop
      });
    } catch (err) {
      if (ctrl) restoreControl(ctrl, prop);
      if (SF.bus && typeof SF.bus.emit === 'function') {
        SF.bus.emit('toast', {
          message: (err && err.message) ? err.message : 'Could not update property',
          kind: 'error'
        });
      }
      return false;
    }
    return true;
  }

  function clampNumber(prop, n) {
    if (typeof n !== 'number' || !isFinite(n)) return null;
    var cfg = NUMBER_FIELDS[prop];
    if (cfg) n = clamp(n, cfg.min, cfg.max);
    return n;
  }

  /* ---------- event handlers ---------- */

  function getControl(target) {
    if (!target || !state.root || !state.root.contains(target)) return null;
    if (typeof target.closest !== 'function') return null;
    var ctrl = target.closest('[data-prop]');
    if (!ctrl || !state.root.contains(ctrl)) return null;
    return ctrl;
  }

  function handleNumber(ctrl, prop, finalize) {
    var raw = ctrl.value;
    var bad = (ctrl.validity && ctrl.validity.badInput) ||
      raw === null || String(raw).trim() === '' || !isFinite(Number(raw));
    if (bad) {
      setInvalid(ctrl, true);
      if (finalize) restoreControl(ctrl, prop);
      return;
    }
    var clamped = clampNumber(prop, Number(raw));
    if (clamped == null) {
      setInvalid(ctrl, true);
      if (finalize) restoreControl(ctrl, prop);
      return;
    }
    setInvalid(ctrl, false);
    var value = prop === 'opacity' ? clamped / 100 : clamped;
    applyCommit(prop, value, ctrl);
    if (finalize) restoreControl(ctrl, prop);
  }

  function handleColor(ctrl, prop, finalize) {
    var v = ctrl.value;
    if (typeof v !== 'string' || !/^#[0-9a-fA-F]{6}$/.test(v)) {
      setInvalid(ctrl, true);
      if (finalize) restoreControl(ctrl, prop);
      return;
    }
    setInvalid(ctrl, false);
    applyCommit(prop, v.toLowerCase(), ctrl);
    if (finalize) restoreControl(ctrl, prop);
  }

  function handleText(ctrl, prop, finalize) {
    var value = ctrl.value;
    if (prop === 'name' && String(value).trim() === '') {
      setInvalid(ctrl, true);
      if (finalize) restoreControl(ctrl, prop);
      return;
    }
    setInvalid(ctrl, false);
    applyCommit(prop, value, ctrl);
    if (finalize && prop === 'name') restoreControl(ctrl, prop);
  }

  function handleSelect(ctrl, prop) {
    var raw = ctrl.value;
    var value;
    if (prop === 'image.assetId') {
      value = raw ? raw : null;
    } else if (prop === 'text.fontWeight') {
      var n = Number(raw);
      if (!isFinite(n)) {
        restoreControl(ctrl, prop);
        return;
      }
      value = clamp(n, 100, 900);
    } else {
      value = String(raw);
    }
    applyCommit(prop, value, ctrl);
  }

  function onInput(e) {
    var ctrl = getControl(e.target);
    if (!ctrl || ctrl.disabled) return;
    if (ctrl.tagName === 'SELECT') return;
    var prop = ctrl.getAttribute('data-prop');
    if (!prop) return;
    if (ctrl.type === 'number') {
      handleNumber(ctrl, prop, false);
    } else if (ctrl.type === 'color') {
      handleColor(ctrl, prop, false);
    } else {
      handleText(ctrl, prop, false);
    }
  }

  function onChange(e) {
    var ctrl = getControl(e.target);
    if (!ctrl || ctrl.disabled) return;
    var prop = ctrl.getAttribute('data-prop');
    if (!prop) return;
    if (ctrl.tagName === 'SELECT') {
      handleSelect(ctrl, prop);
    } else if (ctrl.type === 'number') {
      handleNumber(ctrl, prop, true);
    } else if (ctrl.type === 'color') {
      handleColor(ctrl, prop, true);
    } else {
      handleText(ctrl, prop, true);
    }
  }

  function onFocusOut(e) {
    var ctrl = getControl(e.target);
    if (!ctrl) return;
    var prop = ctrl.getAttribute('data-prop');
    if (!prop) return;
    if (ctrl.tagName === 'SELECT') {
      /* keep */
    } else if (ctrl.type === 'number' || ctrl.type === 'color' || prop === 'name') {
      restoreControl(ctrl, prop);
    }
    if (SF.store && typeof SF.store.endCoalesce === 'function') {
      SF.store.endCoalesce();
    }
  }

  function onKeyDown(e) {
    if (!e || e.key !== 'Escape') return;
    var ctrl = getControl(e.target);
    if (!ctrl) return;
    if (ctrl.getAttribute('aria-invalid') === 'true') {
      var prop = ctrl.getAttribute('data-prop');
      if (prop) restoreControl(ctrl, prop);
      e.preventDefault();
      e.stopPropagation();
    }
  }

  function onProjectChange(detail) {
    if (!state.root) return;
    var store = SF.store;
    if (!store || typeof store.get !== 'function') return;
    var project = (detail && detail.project) ? detail.project : store.get();
    var ids = resolveSelection(project);
    var prev = state.ids || [];
    var sameSelection = ids.length === prev.length;
    if (sameSelection) {
      for (var i = 0; i < ids.length; i++) {
        if (ids[i] !== prev[i]) { sameSelection = false; break; }
      }
    }

    var single = ids.length === 1 ? findItem(project, ids[0]) : null;
    var prevKey = (state.itemId || '') + ':' + (state.type || '') + ':' + (state.locked ? '1' : '0');
    var nextKey = single ? (single.id + ':' + single.type + ':' + (single.locked ? '1' : '0')) : '';
    var reason = detail && detail.reason;
    var source = detail && detail.source;
    var external = source !== 'inspector';
    var structural = reason === 'replace' || reason === 'undo' || reason === 'redo' || reason === 'init';

    if (!sameSelection || structural || external || prevKey !== nextKey) {
      render();
      return;
    }

    if (isFocusInside()) return;

    state.project = project;
    if (single) syncValues(project, single);
  }

  function onSelectionChange() {
    if (!state.root) return;
    render();
  }

  /* ---------- lifecycle ---------- */

  function init() {
    if (state.bound) {
      render();
      return;
    }
    var root = (SF.util && typeof SF.util.$ === 'function')
      ? SF.util.$('#sf-inspector')
      : document.getElementById('sf-inspector');
    if (!root) return;
    state.root = root;
    state.bound = true;

    root.addEventListener('input', onInput);
    root.addEventListener('change', onChange);
    root.addEventListener('focusout', onFocusOut);
    root.addEventListener('keydown', onKeyDown);

    if (SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('project:change', onProjectChange);
      SF.bus.on('selection:change', onSelectionChange);
    }

    render();
  }

  SF.inspector = {
    init: init,
    render: render
  };
  SF.modules.inspector = { init: init };
})();
