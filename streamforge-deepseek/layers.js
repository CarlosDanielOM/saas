/* StreamForge DeepSeek - Layers panel module */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};
  SF.modules = SF.modules || {};

  var listEl = null;
  var bound = false;
  var draggedId = null;

  function bus() {
    return SF.bus || null;
  }

  function toast(message, kind) {
    var b = bus();
    if (b && typeof b.emit === 'function') {
      b.emit('toast', { message: message, kind: kind || 'info' });
    }
  }

  function closestEl(node, selector) {
    if (!node || !node.closest) return null;
    return node.closest(selector);
  }

  function doc() {
    return listEl ? listEl.ownerDocument : document;
  }

  function byId(id) {
    var d = doc();
    return d ? d.getElementById(id) : null;
  }

  function currentProject() {
    if (!SF.store || typeof SF.store.get !== 'function') return null;
    return SF.store.get();
  }

  function currentSelection() {
    if (!SF.store || typeof SF.store.getSelection !== 'function') return [];
    var ids = SF.store.getSelection();
    return Array.isArray(ids) ? ids : [];
  }

  function toSet(ids) {
    var set = {};
    var i;
    for (i = 0; i < ids.length; i++) {
      if (typeof ids[i] === 'string') set[ids[i]] = true;
    }
    return set;
  }

  function findItem(project, id) {
    if (!project || !Array.isArray(project.items)) return null;
    var i;
    for (i = 0; i < project.items.length; i++) {
      if (project.items[i] && project.items[i].id === id) return project.items[i];
    }
    return null;
  }

  function itemIndex(items, id) {
    var i;
    for (i = 0; i < items.length; i++) {
      if (items[i] && items[i].id === id) return i;
    }
    return -1;
  }

  function commit(label, mutator, options) {
    if (!SF.store || typeof SF.store.update !== 'function') return false;
    var opts = { source: 'layers' };
    var key;
    if (options) {
      for (key in options) {
        if (Object.prototype.hasOwnProperty.call(options, key)) opts[key] = options[key];
      }
    }
    if (!opts.source) opts.source = 'layers';
    try {
      SF.store.update(label, mutator, opts);
      return true;
    } catch (err) {
      toast((err && err.message) ? err.message : 'Could not update layers.', 'error');
      return false;
    }
  }

  function endCoalesce() {
    if (SF.store && typeof SF.store.endCoalesce === 'function') {
      SF.store.endCoalesce();
    }
  }

  function warnLocked() {
    toast('Unlock the layer first.', 'error');
  }

  function uniqueItemId(used) {
    var id;
    var util = SF.util || {};
    do {
      id = typeof util.uid === 'function' ? util.uid('itm') : ('itm_' + Date.now().toString(36) + Math.random().toString(36).slice(2));
    } while (used[id]);
    used[id] = true;
    return id;
  }

  function removeItemsFromDraft(draft, ids, disabledEvents) {
    if (!draft || !ids) return;
    if (Array.isArray(draft.items)) {
      draft.items = draft.items.filter(function (item) {
        return item && !ids[item.id];
      });
    }
    if (draft.timeline && Array.isArray(draft.timeline.tracks)) {
      draft.timeline.tracks = draft.timeline.tracks.filter(function (track) {
        return track && !ids[track.itemId];
      });
    }
    if (Array.isArray(draft.events)) {
      draft.events.forEach(function (ev) {
        if (!ev) return;
        var lostCondition = false;
        if (Array.isArray(ev.conditions)) {
          ev.conditions = ev.conditions.filter(function (cond) {
            if (!cond) return false;
            var refsItem = cond.source === 'itemText' || cond.source === 'itemVisible';
            if (refsItem && typeof cond.key === 'string' && ids[cond.key]) {
              lostCondition = true;
              return false;
            }
            return true;
          });
        }
        if (lostCondition && ev.enabled) {
          ev.enabled = false;
          if (Array.isArray(disabledEvents)) disabledEvents.push(ev.id);
        }
        if (Array.isArray(ev.actions)) {
          ev.actions = ev.actions.filter(function (action) {
            if (!action) return false;
            return !(typeof action.itemId === 'string' && ids[action.itemId]);
          });
        }
      });
    }
  }

  function duplicateIntoDraft(draft, src, used, insertAfter) {
    var clone = SF.util && typeof SF.util.deepClone === 'function'
      ? SF.util.deepClone(src)
      : JSON.parse(JSON.stringify(src));
    clone.id = uniqueItemId(used);
    clone.name = String(src.name == null ? 'Layer' : src.name) + ' copy';
    clone.x = (Number(src.x) || 0) + 24;
    clone.y = (Number(src.y) || 0) + 24;
    clone.locked = false;
    if (insertAfter) {
      var idx = itemIndex(draft.items, src.id);
      if (idx >= 0) {
        draft.items.splice(idx + 1, 0, clone);
        return clone.id;
      }
    }
    draft.items.push(clone);
    return clone.id;
  }

  function selectRow(id, toggle) {
    if (!SF.store || typeof SF.store.setSelection !== 'function') return;
    var project = currentProject();
    if (!findItem(project, id)) return;
    SF.store.setSelection([id], toggle ? 'toggle' : 'replace');
  }

  function deleteByIds(ids) {
    var project = currentProject();
    if (!project) return;
    var selectedSet = toSet(ids);
    var targets = [];
    var i;
    for (i = 0; i < project.items.length; i++) {
      if (selectedSet[project.items[i].id]) targets.push(project.items[i]);
    }
    if (!targets.length) return;
    var deletable = {};
    var deletableCount = 0;
    var lockedCount = 0;
    for (i = 0; i < targets.length; i++) {
      if (targets[i].locked) {
        lockedCount++;
      } else {
        deletable[targets[i].id] = true;
        deletableCount++;
      }
    }
    if (!deletableCount) {
      toast('Locked layers can\'t be deleted. Unlock them first.', 'error');
      return;
    }
    if (lockedCount > 0) {
      toast('Locked layers were skipped.', 'error');
    }
    var label = deletableCount === 1 ? 'Delete layer' : 'Delete layers';
    var disabledEvents = [];
    var ok = commit(label, function (draft) {
      removeItemsFromDraft(draft, deletable, disabledEvents);
    }, { source: 'layers' });
    if (ok && disabledEvents.length) {
      toast(
        disabledEvents.length === 1
          ? 'Disabled 1 event because its condition referenced a deleted layer.'
          : 'Disabled ' + disabledEvents.length + ' events because their conditions referenced a deleted layer.',
        'info'
      );
    }
  }

  function deleteSelected() {
    var ids = currentSelection();
    if (!ids.length) return;
    deleteByIds(ids);
  }

  function duplicateItemById(id) {
    var project = currentProject();
    var item = findItem(project, id);
    if (!item) return;
    if (item.locked) {
      toast('Locked layers can\'t be duplicated. Unlock them first.', 'error');
      return;
    }
    var newId = null;
    var ok = commit('Duplicate layer', function (draft) {
      var src = findItem(draft, id);
      if (!src || src.locked) return;
      var used = {};
      draft.items.forEach(function (it) { if (it) used[it.id] = true; });
      newId = duplicateIntoDraft(draft, src, used, true);
    }, { source: 'layers' });
    if (ok && newId && SF.store && typeof SF.store.setSelection === 'function') {
      SF.store.setSelection([newId], 'replace');
    }
  }

  function duplicateSelected() {
    var project = currentProject();
    if (!project) return;
    var ids = currentSelection();
    if (!ids.length) return;
    var selSet = toSet(ids);
    var lockedCount = 0;
    var hasTarget = false;
    var i;
    for (i = 0; i < project.items.length; i++) {
      var it = project.items[i];
      if (!selSet[it.id]) continue;
      hasTarget = true;
      if (it.locked) lockedCount++;
    }
    if (!hasTarget) return;
    if (lockedCount === project.items.filter(function (it) { return selSet[it.id]; }).length) {
      toast('Locked layers can\'t be duplicated. Unlock them first.', 'error');
      return;
    }
    if (lockedCount > 0) {
      toast('Locked layers were skipped.', 'error');
    }
    var newIds = [];
    var ok = commit('Duplicate layers', function (draft) {
      var used = {};
      draft.items.forEach(function (it) { if (it) used[it.id] = true; });
      var sources = draft.items.filter(function (it) {
        return it && selSet[it.id] && !it.locked;
      });
      sources.forEach(function (src) {
        var id = duplicateIntoDraft(draft, src, used, false);
        if (id) newIds.push(id);
      });
    }, { source: 'layers' });
    if (ok && newIds.length && SF.store && typeof SF.store.setSelection === 'function') {
      SF.store.setSelection(newIds, 'replace');
    }
  }

  function nudgeSelected(dx, dy) {
    dx = Number(dx);
    dy = Number(dy);
    if (!isFinite(dx) || !isFinite(dy) || (dx === 0 && dy === 0)) return;
    var project = currentProject();
    if (!project) return;
    var ids = currentSelection();
    if (!ids.length) return;
    var selSet = toSet(ids);
    var any = false;
    project.items.forEach(function (it) {
      if (selSet[it.id] && !it.locked) any = true;
    });
    if (!any) return;
    commit('Nudge layer', function (draft) {
      draft.items.forEach(function (it) {
        if (!it || !selSet[it.id] || it.locked) return;
        it.x = (Number(it.x) || 0) + dx;
        it.y = (Number(it.y) || 0) + dy;
      });
    }, { source: 'layers', coalesceKey: 'layer-nudge' });
  }

  function moveStep(id, dir) {
    var project = currentProject();
    var item = findItem(project, id);
    if (!item) return;
    if (item.locked) {
      warnLocked();
      return;
    }
    var idx = itemIndex(project.items, id);
    var next = idx + dir;
    if (idx < 0 || next < 0 || next >= project.items.length) return;
    commit('Reorder layers', function (draft) {
      var i = itemIndex(draft.items, id);
      var j = i + dir;
      if (i < 0 || j < 0 || j >= draft.items.length) return;
      if (draft.items[i].locked) return;
      var tmp = draft.items[i];
      draft.items[i] = draft.items[j];
      draft.items[j] = tmp;
    }, { source: 'layers' });
  }

  function reorderByDrop(draft, id, targetId, placeAfter) {
    if (!draft || !Array.isArray(draft.items)) return;
    var src = findItem(draft, id);
    if (!src || src.locked) return;
    var byId = {};
    var displayIds = [];
    var i;
    for (i = 0; i < draft.items.length; i++) {
      byId[draft.items[i].id] = draft.items[i];
      displayIds.push(draft.items[i].id);
    }
    displayIds.reverse();
    var from = displayIds.indexOf(id);
    var to = displayIds.indexOf(targetId);
    if (from < 0 || to < 0 || from === to) return;
    displayIds.splice(from, 1);
    to = displayIds.indexOf(targetId);
    if (to < 0) return;
    displayIds.splice(placeAfter ? to + 1 : to, 0, id);
    var nextItems = displayIds.reverse().map(function (itemId) { return byId[itemId]; });
    draft.items.length = 0;
    for (i = 0; i < nextItems.length; i++) {
      draft.items.push(nextItems[i]);
    }
  }

  function moveByDrop(id, targetId, placeAfter) {
    var project = currentProject();
    var item = findItem(project, id);
    if (!item) return;
    if (item.locked) {
      warnLocked();
      return;
    }
    commit('Reorder layers', function (draft) {
      reorderByDrop(draft, id, targetId, placeAfter);
    }, { source: 'layers' });
  }

  function toggleLock(id) {
    var project = currentProject();
    var item = findItem(project, id);
    if (!item) return;
    var next = !item.locked;
    commit(next ? 'Lock layer' : 'Unlock layer', function (draft) {
      var target = findItem(draft, id);
      if (!target) return;
      target.locked = next;
    }, { source: 'layers' });
  }

  function toggleHide(id) {
    var project = currentProject();
    var item = findItem(project, id);
    if (!item) return;
    if (item.locked) {
      warnLocked();
      return;
    }
    var next = !item.hidden;
    commit(next ? 'Hide layer' : 'Show layer', function (draft) {
      var target = findItem(draft, id);
      if (!target || target.locked) return;
      target.hidden = next;
    }, { source: 'layers' });
  }

  function handleAction(action, id) {
    if (!action || !id) return;
    if (action === 'lock') toggleLock(id);
    else if (action === 'hide') toggleHide(id);
    else if (action === 'up') moveStep(id, 1);
    else if (action === 'down') moveStep(id, -1);
    else if (action === 'duplicate') duplicateItemById(id);
    else if (action === 'delete') deleteByIds([id]);
  }

  function addItem(kind) {
    var project = currentProject();
    if (!project || !SF.schema || typeof SF.schema.newItem !== 'function') return;
    var patch;
    if (kind === 'text') {
      patch = { x: 700, y: 495, width: 520, height: 90 };
    } else if (kind === 'shape') {
      patch = { x: 850, y: 430, width: 220, height: 220 };
    } else if (kind === 'image') {
      var images = project.assets && Array.isArray(project.assets.images) ? project.assets.images : [];
      if (!images.length) {
        toast('Add an image in the Assets tab first.', 'info');
        return;
      }
      var asset = images[0];
      var aw = Number(asset.width) || 480;
      var ah = Number(asset.height) || 320;
      if (!(aw > 0)) aw = 480;
      if (!(ah > 0)) ah = 320;
      var scale = Math.min(1, 640 / aw, 480 / ah);
      if (!(scale > 0)) scale = 1;
      var w = Math.max(8, Math.round(aw * scale));
      var h = Math.max(8, Math.round(ah * scale));
      patch = {
        x: Math.round((1920 - w) / 2),
        y: Math.round((1080 - h) / 2),
        width: w,
        height: h
      };
    } else {
      return;
    }
    var item;
    try {
      item = SF.schema.newItem(kind, patch);
    } catch (err) {
      toast((err && err.message) ? err.message : 'Could not create layer.', 'error');
      return;
    }
    if (kind === 'image') {
      var assetForItem = (project.assets && Array.isArray(project.assets.images)) ? project.assets.images[0] : null;
      if (!assetForItem) return;
      if (!item.image || typeof item.image !== 'object') item.image = {};
      item.image.assetId = assetForItem.id;
      item.image.src = typeof assetForItem.dataUrl === 'string' ? assetForItem.dataUrl : '';
      item.image.fit = 'contain';
    }
    var ok = commit('Add ' + kind, function (draft) {
      draft.items.push(item);
    }, { source: 'layers' });
    if (ok && SF.store && typeof SF.store.setSelection === 'function') {
      SF.store.setSelection([item.id], 'replace');
    }
  }

  function makeIcon(name, size) {
    var span = doc().createElement('span');
    span.className = 'sf-layer-icon';
    span.setAttribute('aria-hidden', 'true');
    span.style.display = 'inline-flex';
    span.style.alignItems = 'center';
    span.style.flex = '0 0 auto';
    if (typeof SF.icon === 'function') {
      span.innerHTML = SF.icon(name, size || 16); // trusted SVG from icons.js
    } else {
      span.textContent = (name && name.charAt(0).toUpperCase()) || '•';
    }
    return span;
  }

  function makeActionButton(action, iconName, label, pressed, disabled) {
    var d = doc();
    var btn = d.createElement('button');
    btn.type = 'button';
    btn.className = 'sf-btn icon small';
    btn.setAttribute('data-layer-action', action);
    btn.setAttribute('aria-label', label);
    btn.setAttribute('title', label);
    if (typeof pressed === 'boolean') btn.setAttribute('aria-pressed', pressed ? 'true' : 'false');
    if (disabled) btn.disabled = true;
    btn.appendChild(makeIcon(iconName, 15));
    return btn;
  }

  function typeIconName(type) {
    if (type === 'text') return 'text';
    if (type === 'shape') return 'shape';
    if (type === 'image') return 'image';
    return 'layers';
  }

  function makeSelectButton(item, selected) {
    var d = doc();
    var btn = d.createElement('button');
    btn.type = 'button';
    btn.className = 'sf-layer-select';
    btn.setAttribute('data-layer-select', '');
    var fullName = item.name == null ? '' : String(item.name);
    btn.setAttribute('aria-label', 'Select layer ' + (fullName || 'Unnamed layer'));
    btn.setAttribute('aria-pressed', selected ? 'true' : 'false');
    var glyph = makeIcon(typeIconName(item.type), 16);
    glyph.classList.add('sf-layer-type');
    btn.appendChild(glyph);
    return btn;
  }

  function buildRow(item, index, project, selSet) {
    var d = doc();
    var row = d.createElement('div');
    row.className = 'sf-layer-row sf-row-item';
    if (selSet[item.id]) row.classList.add('is-selected');
    if (item.hidden) row.classList.add('is-hidden');
    if (item.locked) row.classList.add('is-locked');
    row.setAttribute('data-item-id', item.id);
    row.setAttribute('role', 'listitem');
    row.setAttribute('draggable', item.locked ? 'false' : 'true');

    var main = d.createElement('div');
    main.className = 'sf-layer-main';
    main.appendChild(makeSelectButton(item, !!selSet[item.id]));

    var input = d.createElement('input');
    input.type = 'text';
    input.className = 'sf-input sf-layer-name';
    input.setAttribute('aria-label', 'Layer name');
    input.setAttribute('spellcheck', 'false');
    input.setAttribute('autocomplete', 'off');
    input.maxLength = 80;
    input.value = item.name == null ? '' : String(item.name);
    input.disabled = !!item.locked;
    if (item.locked) input.setAttribute('title', 'Unlock the layer to rename it');
    main.appendChild(input);

    main.appendChild(makeActionButton(
      'hide',
      item.hidden ? 'hidden' : 'eye',
      item.hidden ? 'Show layer' : 'Hide layer',
      !!item.hidden,
      !!item.locked
    ));
    main.appendChild(makeActionButton(
      'lock',
      item.locked ? 'unlock' : 'lock',
      item.locked ? 'Unlock layer' : 'Lock layer',
      !!item.locked,
      false
    ));
    row.appendChild(main);

    var total = project.items.length;
    var actions = d.createElement('div');
    actions.className = 'sf-layer-actions';
    actions.appendChild(makeActionButton(
      'up',
      'up',
      'Bring forward',
      undefined,
      !!item.locked || index >= total - 1
    ));
    actions.appendChild(makeActionButton(
      'down',
      'down',
      'Send backward',
      undefined,
      !!item.locked || index <= 0
    ));
    actions.appendChild(makeActionButton(
      'duplicate',
      'duplicate',
      'Duplicate layer',
      undefined,
      !!item.locked
    ));
    actions.appendChild(makeActionButton(
      'delete',
      'trash',
      'Delete layer',
      undefined,
      !!item.locked
    ));
    row.appendChild(actions);
    return row;
  }

  function findRowById(id) {
    if (!listEl || !listEl.children) return null;
    var i;
    for (i = 0; i < listEl.children.length; i++) {
      var child = listEl.children[i];
      if (child && child.getAttribute && child.getAttribute('data-item-id') === id) return child;
    }
    return null;
  }

  function render() {
    if (!listEl) return;
    var project = currentProject();
    if (!project) {
      listEl.textContent = '';
      return;
    }
    var selSet = toSet(currentSelection());
    var d = doc();
    var active = d ? d.activeElement : null;
    var focusState = null;
    if (active && listEl.contains(active)) {
      var frow = closestEl(active, '.sf-layer-row');
      if (frow) {
        var focusId = frow.getAttribute('data-item-id');
        if (active.classList && active.classList.contains('sf-layer-name')) {
          var selStart = null;
          var selEnd = null;
          try {
            selStart = active.selectionStart;
            selEnd = active.selectionEnd;
          } catch (err) {
            selStart = null;
            selEnd = null;
          }
          focusState = { kind: 'name', id: focusId, start: selStart, end: selEnd };
        } else if (active.classList && active.classList.contains('sf-layer-select')) {
          focusState = { kind: 'select', id: focusId };
        } else if (active.hasAttribute && active.hasAttribute('data-layer-action')) {
          focusState = {
            kind: 'action',
            id: focusId,
            action: active.getAttribute('data-layer-action')
          };
        }
      }
    }
    var prevScroll = listEl.scrollTop;
    var frag = d.createDocumentFragment();
    if (!Array.isArray(project.items) || !project.items.length) {
      var empty = d.createElement('div');
      empty.className = 'sf-empty';
      empty.textContent = 'No layers yet. Add text, a shape or an image.';
      frag.appendChild(empty);
    } else {
      var i;
      for (i = project.items.length - 1; i >= 0; i--) {
        frag.appendChild(buildRow(project.items[i], i, project, selSet));
      }
    }
    listEl.textContent = '';
    listEl.appendChild(frag);
    listEl.scrollTop = prevScroll;

    if (focusState) {
      var restoreRow = findRowById(focusState.id);
      if (restoreRow) {
        if (focusState.kind === 'name') {
          var input = restoreRow.querySelector('.sf-layer-name');
          if (input && !input.disabled) {
            input.focus();
            if (focusState.start !== null) {
              try {
                input.setSelectionRange(focusState.start, focusState.end === null ? focusState.start : focusState.end);
              } catch (err) {
                /* ignore */
              }
            }
          }
        } else if (focusState.kind === 'select') {
          var selectButton = restoreRow.querySelector('.sf-layer-select');
          if (selectButton) selectButton.focus();
        } else if (focusState.kind === 'action') {
          var actionButton = restoreRow.querySelector('[data-layer-action="' + focusState.action + '"]');
          if (actionButton && !actionButton.disabled) {
            actionButton.focus();
          } else {
            var fallbackButton = restoreRow.querySelector('.sf-layer-select');
            if (fallbackButton) fallbackButton.focus();
          }
        }
      }
    }
  }

  function commitRename(input) {
    if (!input) return;
    var row = closestEl(input, '.sf-layer-row');
    if (!row) return;
    var id = row.getAttribute('data-item-id');
    var project = currentProject();
    var item = findItem(project, id);
    if (!item || item.locked) return;
    var nextName = input.value;
    if (nextName === item.name) return;
    commit('Rename layer', function (draft) {
      var target = findItem(draft, id);
      if (!target || target.locked) return;
      target.name = nextName;
    }, { source: 'layers', coalesceKey: 'layer-name:' + id });
  }

  function onListClick(e) {
    var row = closestEl(e.target, '.sf-layer-row');
    if (!row || !listEl.contains(row)) return;
    var id = row.getAttribute('data-item-id');
    if (!id) return;
    var actionBtn = closestEl(e.target, '[data-layer-action]');
    if (actionBtn && row.contains(actionBtn)) {
      e.preventDefault();
      handleAction(actionBtn.getAttribute('data-layer-action'), id);
      return;
    }
    var selectButton = closestEl(e.target, '.sf-layer-select');
    if (selectButton && row.contains(selectButton)) {
      e.preventDefault();
      var toggleSelect = !!e.shiftKey || !!selectButton.__sfShiftKey;
      selectButton.__sfShiftKey = false;
      selectRow(id, toggleSelect);
      return;
    }
    if (closestEl(e.target, 'input, textarea, select, button, a')) return;
    selectRow(id, !!e.shiftKey);
  }

  function onListInput(e) {
    var target = e.target;
    if (!target || !target.classList || !target.classList.contains('sf-layer-name')) return;
    if (target.disabled) return;
    commitRename(target);
  }

  function onListChange(e) {
    var target = e.target;
    if (!target || !target.classList || !target.classList.contains('sf-layer-name')) return;
    if (target.disabled) return;
    commitRename(target);
    endCoalesce();
  }

  function onListFocusOut(e) {
    var target = e.target;
    if (!target || !target.classList) return;
    if (target.classList.contains('sf-layer-select') && target.__sfShiftKey) {
      target.__sfShiftKey = false;
    }
    if (!target.classList.contains('sf-layer-name')) return;
    if (!target.isConnected) return;
    endCoalesce();
  }

  function onListKeyDown(e) {
    var target = e.target;
    if (!target) return;
    if (target.classList && target.classList.contains('sf-layer-name')) {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        var row = closestEl(target, '.sf-layer-row');
        var id = row ? row.getAttribute('data-item-id') : null;
        var item = findItem(currentProject(), id);
        if (item) target.value = item.name == null ? '' : String(item.name);
        target.blur();
        endCoalesce();
      } else if (e.key === 'Enter') {
        e.preventDefault();
        target.blur();
      }
      return;
    }
    var selectButton = closestEl(target, '.sf-layer-select');
    if (selectButton && listEl && listEl.contains(selectButton)) {
      if (e.key === 'Enter' || e.key === ' ' || e.key === 'Spacebar') {
        selectButton.__sfShiftKey = !!e.shiftKey;
      }
    }
  }

  function onDragStart(e) {
    var row = closestEl(e.target, '.sf-layer-row');
    if (!row) return;
    var dragBlocker = closestEl(e.target, 'input, textarea, select, button, a');
    if (dragBlocker && !(dragBlocker.classList && dragBlocker.classList.contains('sf-layer-select'))) {
      e.preventDefault();
      return;
    }
    var id = row.getAttribute('data-item-id');
    var item = findItem(currentProject(), id);
    if (!item || item.locked) {
      e.preventDefault();
      return;
    }
    draggedId = id;
    if (e.dataTransfer) {
      try {
        e.dataTransfer.effectAllowed = 'move';
        e.dataTransfer.setData('text/plain', id);
      } catch (err) {
        /* ignore */
      }
    }
    try {
      row.classList.add('is-active');
    } catch (err2) {
      /* ignore */
    }
  }

  function onDragOver(e) {
    if (!draggedId) return;
    var row = closestEl(e.target, '.sf-layer-row');
    if (!row) return;
    if (row.getAttribute('data-item-id') === draggedId) return;
    e.preventDefault();
    if (e.dataTransfer) {
      try {
        e.dataTransfer.dropEffect = 'move';
      } catch (err) {
        /* ignore */
      }
    }
  }

  function onDrop(e) {
    if (!draggedId) return;
    var row = closestEl(e.target, '.sf-layer-row');
    if (!row) return;
    var targetId = row.getAttribute('data-item-id');
    if (!targetId || targetId === draggedId) return;
    e.preventDefault();
    var rect = row.getBoundingClientRect();
    var placeAfter = e.clientY > rect.top + rect.height / 2;
    var id = draggedId;
    draggedId = null;
    moveByDrop(id, targetId, placeAfter);
  }

  function onDragEnd() {
    draggedId = null;
    if (!listEl) return;
    var activeRows = listEl.querySelectorAll('.sf-layer-row.is-active');
    var i;
    for (i = 0; i < activeRows.length; i++) {
      activeRows[i].classList.remove('is-active');
    }
  }

  function decorateAddButton(btn, iconName, label, title) {
    if (!btn) return;
    var d = doc();
    btn.textContent = '';
    btn.appendChild(makeIcon(iconName, 15));
    var text = d.createElement('span');
    text.textContent = label;
    btn.appendChild(text);
    btn.setAttribute('title', title);
    btn.setAttribute('aria-label', title);
  }

  function init() {
    listEl = byId('sf-layer-list');
    var addText = byId('sf-add-text');
    var addShape = byId('sf-add-shape');
    var addImage = byId('sf-add-image');

    decorateAddButton(addText, 'text', 'Text', 'Add text layer');
    decorateAddButton(addShape, 'shape', 'Shape', 'Add shape layer');
    decorateAddButton(addImage, 'image', 'Image', 'Add image layer');

    if (addText && !addText.__sfLayerBound) {
      addText.__sfLayerBound = true;
      addText.addEventListener('click', function () { addItem('text'); });
    }
    if (addShape && !addShape.__sfLayerBound) {
      addShape.__sfLayerBound = true;
      addShape.addEventListener('click', function () { addItem('shape'); });
    }
    if (addImage && !addImage.__sfLayerBound) {
      addImage.__sfLayerBound = true;
      addImage.addEventListener('click', function () { addItem('image'); });
    }

    if (listEl && !bound) {
      listEl.setAttribute('role', 'list');
      listEl.addEventListener('click', onListClick);
      listEl.addEventListener('input', onListInput);
      listEl.addEventListener('change', onListChange);
      listEl.addEventListener('focusout', onListFocusOut);
      listEl.addEventListener('keydown', onListKeyDown);
      listEl.addEventListener('dragstart', onDragStart);
      listEl.addEventListener('dragover', onDragOver);
      listEl.addEventListener('drop', onDrop);
      listEl.addEventListener('dragend', onDragEnd);
    }

    if (!bound && SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('project:change', render);
      SF.bus.on('selection:change', render);
    }
    bound = true;
    render();
  }

  SF.layers = {
    deleteSelected: deleteSelected,
    duplicateSelected: duplicateSelected,
    nudgeSelected: nudgeSelected
  };

  SF.modules.layers = { init: init };
})();
