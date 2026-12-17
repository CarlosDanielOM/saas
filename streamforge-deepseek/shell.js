/* StreamForge DeepSeek - application shell, tabs, shortcuts, test hooks */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};
  SF.modules = SF.modules || {};
  SF.shell = SF.shell || {};

  var ORDER = ['store', 'templates', 'events', 'timeline', 'render', 'stage', 'layers', 'inspector', 'assets', 'files'];
  var STORAGE_PROJECT = 'streamforge.v1.project';
  var STORAGE_UI = 'streamforge.v1.ui';
  var STORAGE_ZOOM = 'streamforge.v1.zoom';
  var TOAST_MS = 2500;

  var readyResolve;
  var readyPromise = new Promise(function (resolve) { readyResolve = resolve; });
  SF.ready = readyPromise;

  var bootPromise = null;
  var toastTimer = 0;
  var currentTheme = 'dark';
  var stageInteracting = false;
  var stageResetTimer = 0;
  var modalPending = null;
  var spacePending = false;
  var spaceUsedForPan = false;

  function byId(id) {
    return document.getElementById(id);
  }

  function toArray(list) {
    return Array.prototype.slice.call(list || []);
  }

  function errorMessage(err) {
    if (err && typeof err.message === 'string' && err.message) return err.message;
    if (err == null) return 'Something went wrong';
    return String(err);
  }

  function showToast(message, kind) {
    var el = byId('sf-toast');
    if (!el) return;
    if (toastTimer) {
      window.clearTimeout(toastTimer);
      toastTimer = 0;
    }
    var k = kind === 'error' || kind === 'ok' ? kind : 'info';
    el.textContent = message == null ? '' : String(message);
    if (el.dataset) el.dataset.kind = k;
    if (el.classList) el.classList.add('is-visible');
    toastTimer = window.setTimeout(function () {
      toastTimer = 0;
      if (el.classList) el.classList.remove('is-visible');
    }, TOAST_MS);
  }

  function confirmDialog(opts) {
    opts = opts || {};
    var title = String(opts.title || 'Confirm');
    var message = String(opts.message || '');
    var confirmLabel = String(opts.confirmLabel || 'Confirm');
    var cancelLabel = String(opts.cancelLabel || 'Cancel');
    var danger = opts.danger !== false;
    var modal = byId('sf-modal');

    if (!modal || typeof modal.showModal !== 'function') {
      return Promise.resolve(!!window.confirm(title + '\n\n' + message));
    }

    if (modalPending) {
      var previous = modalPending;
      modalPending = null;
      previous(false);
      try { modal.close('cancel'); } catch (e) { /* ignore */ }
    }

    return new Promise(function (resolve) {
      modalPending = resolve;
      modal.textContent = '';
      modal.setAttribute('aria-label', title);

      var form = document.createElement('form');
      form.method = 'dialog';
      form.className = 'sf-section';

      var heading = document.createElement('h2');
      heading.className = 'sf-label';
      heading.textContent = title;

      var desc = document.createElement('p');
      desc.className = 'sf-hint';
      desc.textContent = message;

      var row = document.createElement('div');
      row.className = 'sf-row';

      var cancel = document.createElement('button');
      cancel.type = 'submit';
      cancel.value = 'cancel';
      cancel.className = 'sf-btn';
      cancel.textContent = cancelLabel;

      var okBtn = document.createElement('button');
      okBtn.type = 'submit';
      okBtn.value = 'confirm';
      okBtn.className = 'sf-btn ' + (danger ? 'danger' : 'primary');
      okBtn.textContent = confirmLabel;

      row.appendChild(cancel);
      row.appendChild(okBtn);
      form.appendChild(heading);
      form.appendChild(desc);
      form.appendChild(row);
      modal.appendChild(form);

      function onClose() {
        if (modalPending === resolve) modalPending = null;
        resolve(modal.returnValue === 'confirm');
      }
      modal.addEventListener('close', onClose, { once: true });
      modal.returnValue = 'cancel';

      try {
        modal.showModal();
      } catch (err) {
        modal.removeEventListener('close', onClose);
        modalPending = null;
        resolve(!!window.confirm(title + '\n\n' + message));
        return;
      }
      try { cancel.focus(); } catch (e) { /* ignore */ }
    });
  }

  SF.shell.toast = function (message, kind) {
    var k = kind === 'error' || kind === 'ok' ? kind : 'info';
    var msg = message == null ? '' : String(message);
    if (SF.bus && typeof SF.bus.emit === 'function') {
      SF.bus.emit('toast', { message: msg, kind: k });
    } else if (byId('sf-toast')) {
      showToast(msg, k);
    }
  };

  SF.shell.confirm = function (opts) {
    return confirmDialog(opts);
  };

  function readTheme() {
    try {
      var raw = window.localStorage.getItem(STORAGE_UI);
      if (!raw) return 'dark';
      var data = JSON.parse(raw);
      return data && data.theme === 'light' ? 'light' : 'dark';
    } catch (e) {
      return 'dark';
    }
  }

  function writeTheme(theme) {
    try {
      window.localStorage.setItem(STORAGE_UI, JSON.stringify({ theme: theme }));
    } catch (e) { /* storage unavailable */ }
  }

  function setButtonIcon(btn, name, opts) {
    if (!btn || typeof SF.icon !== 'function') return;
    opts = opts || {};
    if (btn.querySelector('svg') && !opts.force) return;
    var size = opts.size || 18;
    if (opts.replace) btn.textContent = '';
    var hasText = !!(btn.textContent && btn.textContent.trim());
    btn.insertAdjacentHTML('afterbegin', SF.icon(name, size) + (hasText ? ' ' : ''));
  }

  function updateThemeButton() {
    var btn = byId('sf-theme-toggle');
    if (!btn) return;
    var next = currentTheme === 'dark' ? 'light' : 'dark';
    setButtonIcon(btn, currentTheme === 'dark' ? 'sun' : 'moon', { replace: true, force: true, size: 18 });
    btn.setAttribute('aria-label', 'Switch to ' + next + ' theme');
    btn.title = 'Switch to ' + next + ' theme';
  }

  function applyTheme(theme, opts) {
    currentTheme = theme === 'light' ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', currentTheme);
    updateThemeButton();
    if (opts && opts.emit && SF.bus && typeof SF.bus.emit === 'function') {
      SF.bus.emit('theme:change', { theme: currentTheme });
    }
  }

  function toggleTheme() {
    var next = currentTheme === 'dark' ? 'light' : 'dark';
    applyTheme(next, { emit: true });
    writeTheme(next);
  }

  function decorateChrome() {
    if (typeof SF.icon !== 'function') return;

    var brand = byId('sf-brand');
    if (brand && !brand.querySelector('svg')) {
      brand.insertAdjacentHTML('afterbegin', SF.icon('logo', 22) + ' ');
    }

    setButtonIcon(byId('sf-btn-undo'), 'undo', { replace: true, size: 18 });
    setButtonIcon(byId('sf-btn-redo'), 'redo', { replace: true, size: 18 });
    setButtonIcon(byId('sf-btn-new'), 'add', { size: 16 });
    setButtonIcon(byId('sf-btn-import'), 'upload', { size: 16 });
    setButtonIcon(byId('sf-btn-export'), 'download', { size: 16 });
    setButtonIcon(byId('sf-btn-obs'), 'export', { size: 16 });

    var tabIcons = {
      assets: 'assets',
      templates: 'templates',
      inspector: 'settings',
      layers: 'layers',
      events: 'events'
    };
    toArray(document.querySelectorAll('.sf-tab[data-sf-tab]')).forEach(function (tab) {
      var name = tab.getAttribute('data-sf-tab');
      if (tabIcons[name]) setButtonIcon(tab, tabIcons[name], { size: 16 });
    });

    setButtonIcon(byId('sf-zoom-out'), 'zoomOut', { replace: true, size: 16 });
    setButtonIcon(byId('sf-zoom-fit'), 'fit', { size: 16 });
    setButtonIcon(byId('sf-zoom-in'), 'zoomIn', { replace: true, size: 16 });
    setButtonIcon(byId('sf-play-toggle'), 'play', { replace: true, size: 16 });

    setButtonIcon(byId('sf-asset-upload'), 'upload', { size: 16 });
    setButtonIcon(byId('sf-add-text'), 'text', { size: 16 });
    setButtonIcon(byId('sf-add-shape'), 'shape', { size: 16 });
    setButtonIcon(byId('sf-add-image'), 'image', { size: 16 });
    setButtonIcon(byId('sf-event-add'), 'add', { size: 16 });

    updateThemeButton();
  }

  function findByTab(asideId, name) {
    var aside = byId(asideId);
    if (!aside) return null;
    return aside.querySelector('.sf-tab[data-sf-tab="' + name + '"]');
  }

  function activateTab(tab, shouldFocus) {
    if (!tab) return;
    var list = tab.parentNode;
    while (list && !(list.getAttribute && list.getAttribute('role') === 'tablist')) {
      list = list.parentNode;
    }
    var tabs = list ? toArray(list.querySelectorAll('.sf-tab[data-sf-tab]')) : [tab];
    for (var i = 0; i < tabs.length; i++) {
      var t = tabs[i];
      var selected = t === tab;
      t.setAttribute('aria-selected', selected ? 'true' : 'false');
      t.tabIndex = selected ? 0 : -1;
      var panel = byId('sf-tab-panel-' + t.getAttribute('data-sf-tab'));
      if (panel) panel.hidden = !selected;
    }
    if (shouldFocus) {
      try { tab.focus(); } catch (e) { /* ignore */ }
    }
  }

  function onTabKeydown(ev, tab) {
    var key = ev.key;
    if (key !== 'ArrowLeft' && key !== 'ArrowRight' && key !== 'ArrowUp' && key !== 'ArrowDown' &&
        key !== 'Home' && key !== 'End') {
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
    var list = tab.parentNode;
    while (list && !(list.getAttribute && list.getAttribute('role') === 'tablist')) {
      list = list.parentNode;
    }
    var tabs = list ? toArray(list.querySelectorAll('.sf-tab[data-sf-tab]')) : [tab];
    if (!tabs.length) return;
    var idx = tabs.indexOf(tab);
    if (idx < 0) idx = 0;
    var next = idx;
    if (key === 'Home') next = 0;
    else if (key === 'End') next = tabs.length - 1;
    else if (key === 'ArrowLeft' || key === 'ArrowUp') next = (idx - 1 + tabs.length) % tabs.length;
    else next = (idx + 1) % tabs.length;
    activateTab(tabs[next], true);
  }

  function bindTabs() {
    toArray(document.querySelectorAll('.sf-tab[data-sf-tab]')).forEach(function (tab) {
      var panelId = 'sf-tab-panel-' + tab.getAttribute('data-sf-tab');
      tab.setAttribute('aria-controls', panelId);
      tab.addEventListener('click', function () {
        activateTab(tab, false);
      });
      tab.addEventListener('keydown', function (ev) {
        onTabKeydown(ev, tab);
      });
    });

    var leftDefault = findByTab('sf-left', 'templates') || findByTab('sf-left', 'assets');
    var rightDefault = findByTab('sf-right', 'layers') || findByTab('sf-right', 'inspector');
    if (leftDefault) activateTab(leftDefault, false);
    if (rightDefault) activateTab(rightDefault, false);
  }

  function callFiles(method) {
    try {
      var files = SF.files;
      if (!files || typeof files[method] !== 'function') {
        showToast('File actions are not available', 'error');
        return;
      }
      var result = files[method]();
      if (result && typeof result.then === 'function') {
        result.then(null, function (err) {
          showToast(errorMessage(err), 'error');
        });
      }
      return result;
    } catch (err) {
      showToast(errorMessage(err), 'error');
    }
  }

  function bindTopbar() {
    var undoBtn = byId('sf-btn-undo');
    var redoBtn = byId('sf-btn-redo');
    var newBtn = byId('sf-btn-new');
    var importBtn = byId('sf-btn-import');
    var exportBtn = byId('sf-btn-export');
    var obsBtn = byId('sf-btn-obs');
    var themeBtn = byId('sf-theme-toggle');

    if (undoBtn) {
      undoBtn.addEventListener('click', function () {
        try {
          if (SF.store && typeof SF.store.canUndo === 'function' && SF.store.canUndo()) SF.store.undo();
        } catch (err) {
          showToast(errorMessage(err), 'error');
        }
      });
    }
    if (redoBtn) {
      redoBtn.addEventListener('click', function () {
        try {
          if (SF.store && typeof SF.store.canRedo === 'function' && SF.store.canRedo()) SF.store.redo();
        } catch (err) {
          showToast(errorMessage(err), 'error');
        }
      });
    }
    if (newBtn) {
      newBtn.addEventListener('click', function () {
        confirmDialog({
          title: 'New project',
          message: 'Start a new project from the default template? The current project will be replaced.',
          confirmLabel: 'New project',
          danger: true
        }).then(function (ok) {
          if (ok) callFiles('newProject');
        });
      });
    }
    if (importBtn) {
      importBtn.addEventListener('click', function () {
        confirmDialog({
          title: 'Import JSON',
          message: 'Importing a JSON project file replaces the current project. Continue?',
          confirmLabel: 'Choose file',
          danger: true
        }).then(function (ok) {
          if (!ok) return;
          var input = byId('sf-file-input');
          if (input) {
            input.value = '';
            input.click();
          }
        });
      });
    }
    if (exportBtn) {
      exportBtn.addEventListener('click', function () {
        callFiles('downloadJSON');
      });
    }
    if (obsBtn) {
      obsBtn.addEventListener('click', function () {
        callFiles('downloadOBS');
      });
    }
    if (themeBtn) {
      themeBtn.addEventListener('click', toggleTheme);
    }
  }

  function updateHistoryButtons() {
    var undoBtn = byId('sf-btn-undo');
    var redoBtn = byId('sf-btn-redo');
    var canUndo = !!(SF.store && typeof SF.store.canUndo === 'function' && SF.store.canUndo());
    var canRedo = !!(SF.store && typeof SF.store.canRedo === 'function' && SF.store.canRedo());
    if (undoBtn) undoBtn.disabled = !canUndo;
    if (redoBtn) redoBtn.disabled = !canRedo;
  }

  function setSaveState(state, at) {
    var el = byId('sf-save-state');
    if (!el) return;
    if (state === 'saving') {
      el.textContent = 'Saving…';
      el.title = 'Saving changes';
    } else if (state === 'saved') {
      el.textContent = 'Saved';
      if (typeof at === 'number' && isFinite(at)) {
        try {
          el.title = 'Last saved at ' + new Date(at).toLocaleTimeString();
        } catch (e) {
          el.title = 'Saved';
        }
      } else {
        el.title = 'Saved';
      }
    } else {
      el.textContent = 'Draft';
      el.title = 'Not saved yet';
    }
  }

  function syncProjectName(project, force) {
    var input = byId('sf-project-name');
    if (!input || !project || !project.meta) return;
    if (!force && document.activeElement === input) return;
    var name = typeof project.meta.name === 'string' ? project.meta.name : '';
    if (input.value !== name) input.value = name;
  }

  function bindProjectName() {
    var input = byId('sf-project-name');
    if (!input) return;

    function commitName() {
      var value = input.value;
      try {
        if (SF.store && typeof SF.store.get === 'function') {
          var project = SF.store.get();
          if (!project || !project.meta || project.meta.name !== value) {
            SF.store.update('Rename project', function (draft) {
              draft.meta.name = value;
            }, { coalesceKey: 'meta.name', source: 'shell' });
          }
        }
        if (SF.store && typeof SF.store.endCoalesce === 'function') SF.store.endCoalesce();
      } catch (err) {
        showToast(errorMessage(err), 'error');
      }
      try {
        if (SF.store && typeof SF.store.get === 'function') syncProjectName(SF.store.get(), false);
      } catch (e) { /* ignore */ }
    }

    input.addEventListener('input', function () {
      var value = input.value;
      try {
        if (!SF.store || typeof SF.store.get !== 'function') return;
        var project = SF.store.get();
        if (project && project.meta && project.meta.name === value) return;
        SF.store.update('Rename project', function (draft) {
          draft.meta.name = value;
        }, { coalesceKey: 'meta.name', source: 'shell' });
      } catch (err) {
        showToast(errorMessage(err), 'error');
      }
    });
    input.addEventListener('change', commitName);
    input.addEventListener('blur', commitName);
  }

  function bindStoreEvents() {
    if (!SF.bus || typeof SF.bus.on !== 'function') return;

    SF.bus.on('project:change', function (detail) {
      var project = detail && detail.project ? detail.project : (SF.store ? SF.store.get() : null);
      var force = !!(detail && (detail.reason === 'replace' || detail.reason === 'undo' || detail.reason === 'redo'));
      syncProjectName(project, force);
      updateHistoryButtons();
      setSaveState('saving');
    });

    SF.bus.on('store:saved', function (detail) {
      var at = detail && typeof detail.at === 'number' ? detail.at : null;
      if (at == null && SF.store && typeof SF.store.getSavedAt === 'function') at = SF.store.getSavedAt();
      setSaveState('saved', at);
    });
  }

  function bindStageSelectionInspector() {
    window.addEventListener('pointerdown', function (ev) {
      if (closestMatch(ev.target, '#sf-overlay')) {
        stageInteracting = true;
        if (stageResetTimer) {
          window.clearTimeout(stageResetTimer);
          stageResetTimer = 0;
        }
      }
    }, true);

    function endStageInteraction() {
      if (!stageInteracting) return;
      if (stageResetTimer) window.clearTimeout(stageResetTimer);
      stageResetTimer = window.setTimeout(function () {
        stageInteracting = false;
        stageResetTimer = 0;
      }, 0);
    }
    window.addEventListener('pointerup', endStageInteraction, true);
    window.addEventListener('pointercancel', endStageInteraction, true);
    window.addEventListener('blur', function () {
      stageInteracting = false;
      if (stageResetTimer) {
        window.clearTimeout(stageResetTimer);
        stageResetTimer = 0;
      }
    });

    if (SF.bus && typeof SF.bus.on === 'function') {
      SF.bus.on('selection:change', function (detail) {
        var ids = detail && detail.ids;
        if (stageInteracting && ids && ids.length) {
          var inspectorTab = findByTab('sf-right', 'inspector');
          if (inspectorTab) activateTab(inspectorTab, false);
        }
      });
    }
  }

  function closestMatch(el, selector) {
    if (!el || typeof el.closest !== 'function') return false;
    try { return !!el.closest(selector); } catch (e) { return false; }
  }

  function isEditable(el) {
    if (!el) return false;
    var tag = el.tagName ? el.tagName.toLowerCase() : '';
    if (tag === 'input' || tag === 'textarea' || tag === 'select') return true;
    if (el.isContentEditable) return true;
    return closestMatch(el, '[contenteditable=""],[contenteditable="true"],[contenteditable="plaintext-only"]');
  }

  function isInteractiveTarget(el) {
    if (!el) return false;
    var tag = el.tagName ? el.tagName.toLowerCase() : '';
    if (tag === 'button' || tag === 'a' || tag === 'input' || tag === 'textarea' || tag === 'select' || tag === 'summary') {
      return true;
    }
    if (isEditable(el)) return true;
    return closestMatch(el, 'button,a,[role="button"],[role="tab"],[role="checkbox"],[role="switch"],[role="menuitem"],[role="option"]');
  }

  function clickControl(id) {
    var btn = byId(id);
    if (btn && !btn.disabled) {
      try { btn.click(); } catch (e) { /* ignore */ }
    }
  }

  function stageGestureActive() {
    try {
      return !!(SF.stage && typeof SF.stage.isGestureActive === 'function' && SF.stage.isGestureActive());
    } catch (e) {
      return false;
    }
  }

  function stageHasGestureProbe() {
    return !!(SF.stage && typeof SF.stage.isGestureActive === 'function');
  }

  function escapeBlockedByStage() {
    if (stageHasGestureProbe()) return stageGestureActive();
    return stageInteracting || stageGestureActive();
  }

  function isSpaceKey(ev) {
    return ev.code === 'Space' || ev.key === ' ' || ev.key === 'Spacebar';
  }

  function isInViewport(target) {
    var viewport = byId('sf-stage-viewport');
    if (!viewport || !target) return false;
    if (target === viewport) return true;
    return typeof viewport.contains === 'function' && viewport.contains(target);
  }

  function clearSpacePress() {
    spacePending = false;
    spaceUsedForPan = false;
  }

  function onSpacePointerDown(ev) {
    if (!spacePending) return;
    if (ev.button !== 0 && ev.button !== 1) return;
    if (isInViewport(ev.target)) spaceUsedForPan = true;
  }

  function onSpacePointerCancel(ev) {
    if (!spacePending) return;
    if (spaceUsedForPan || isInViewport(ev.target)) clearSpacePress();
  }

  function togglePlayback() {
    if (SF.timeline && typeof SF.timeline.toggle === 'function') {
      SF.timeline.toggle();
    } else {
      clickControl('sf-play-toggle');
    }
  }

  function togglePlaybackSafely() {
    try {
      togglePlayback();
    } catch (err) {
      showToast(errorMessage(err), 'error');
    }
  }

  function onKeydown(ev) {
    if (ev.isComposing || ev.keyCode === 229) return;
    if (ev.defaultPrevented) return;
    var modal = byId('sf-modal');
    if (modal && modal.open) return;

    var key = ev.key;
    var target = ev.target;
    var editable = isEditable(target);

    if (key === 'Escape' || key === 'Esc') {
      if (editable && target && typeof target.blur === 'function') target.blur();
      if (escapeBlockedByStage()) return;
      try {
        if (SF.store && typeof SF.store.getSelection === 'function' && typeof SF.store.setSelection === 'function') {
          var ids = SF.store.getSelection();
          if (ids && ids.length) SF.store.setSelection([], 'replace');
        }
      } catch (err) {
        showToast(errorMessage(err), 'error');
      }
      return;
    }

    if (editable) return;

    var mod = ev.ctrlKey || ev.metaKey;
    if (mod && !ev.altKey) {
      var lower = typeof key === 'string' && key.length === 1 ? key.toLowerCase() : key;
      if (lower === 'z') {
        ev.preventDefault();
        try {
          if (ev.shiftKey) {
            if (SF.store && typeof SF.store.redo === 'function') SF.store.redo();
          } else if (SF.store && typeof SF.store.undo === 'function') {
            SF.store.undo();
          }
        } catch (err) {
          showToast(errorMessage(err), 'error');
        }
        return;
      }
      if (lower === 'y') {
        ev.preventDefault();
        try {
          if (SF.store && typeof SF.store.redo === 'function') SF.store.redo();
        } catch (err) {
          showToast(errorMessage(err), 'error');
        }
        return;
      }
      if (lower === 's') {
        ev.preventDefault();
        callFiles('downloadJSON');
        return;
      }
      if (lower === 'd') {
        ev.preventDefault();
        try {
          if (SF.layers && typeof SF.layers.duplicateSelected === 'function') SF.layers.duplicateSelected();
        } catch (err) {
          showToast(errorMessage(err), 'error');
        }
        return;
      }
      if (key === 'Enter') {
        ev.preventDefault();
        callFiles('downloadOBS');
        return;
      }
      return;
    }

    if (mod || ev.altKey) return;

    if (isInteractiveTarget(target)) return;

    if (isSpaceKey(ev)) {
      ev.preventDefault();
      if (ev.repeat) return;
      spacePending = true;
      spaceUsedForPan = false;
      return;
    }

    if (key === 'Delete' || key === 'Backspace') {
      ev.preventDefault();
      try {
        if (SF.layers && typeof SF.layers.deleteSelected === 'function') SF.layers.deleteSelected();
      } catch (err) {
        showToast(errorMessage(err), 'error');
      }
      return;
    }

    if (key === 'ArrowLeft' || key === 'ArrowRight' || key === 'ArrowUp' || key === 'ArrowDown') {
      var selected = SF.store && typeof SF.store.getSelection === 'function' ? SF.store.getSelection() : [];
      if (!selected || !selected.length) return;
      ev.preventDefault();
      var step = ev.shiftKey ? 10 : 1;
      var dx = key === 'ArrowLeft' ? -step : key === 'ArrowRight' ? step : 0;
      var dy = key === 'ArrowUp' ? -step : key === 'ArrowDown' ? step : 0;
      try {
        if (SF.layers && typeof SF.layers.nudgeSelected === 'function') SF.layers.nudgeSelected(dx, dy);
      } catch (err) {
        showToast(errorMessage(err), 'error');
      }
      return;
    }

    if (key === '0') {
      ev.preventDefault();
      clickControl('sf-zoom-fit');
      return;
    }
    if (key === '+' || key === '=') {
      ev.preventDefault();
      clickControl('sf-zoom-in');
      return;
    }
    if (key === '-') {
      ev.preventDefault();
      clickControl('sf-zoom-out');
    }
  }

  function onKeyup(ev) {
    if (!isSpaceKey(ev)) return;
    var wasPending = spacePending;
    var usedForPan = spaceUsedForPan;
    clearSpacePress();
    if (!wasPending || usedForPan) return;
    if (ev.isComposing || ev.keyCode === 229) return;
    var modal = byId('sf-modal');
    if (modal && modal.open) return;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    if (isEditable(ev.target) || isInteractiveTarget(ev.target)) return;
    if (stageGestureActive()) return;
    if (ev.cancelable) ev.preventDefault();
    togglePlaybackSafely();
  }

  function bindShortcuts() {
    document.addEventListener('keydown', onKeydown, false);
    document.addEventListener('keyup', onKeyup, false);
    document.addEventListener('pointerdown', onSpacePointerDown, true);
    window.addEventListener('pointercancel', onSpacePointerCancel, true);
    window.addEventListener('blur', clearSpacePress);
  }

  function snapshotScene() {
    var time = 0;
    try {
      if (SF.timeline && typeof SF.timeline.getTime === 'function') time = SF.timeline.getTime();
    } catch (e) { /* ignore */ }
    var els = toArray(document.querySelectorAll('#sf-scene [data-sf-item-id]'));
    var items = els.map(function (el) {
      return {
        id: el.getAttribute('data-sf-item-id'),
        text: el.textContent,
        x: el.offsetLeft,
        y: el.offsetTop,
        w: el.offsetWidth,
        h: el.offsetHeight,
        opacity: el.style.opacity,
        display: el.style.display,
        transform: el.style.transform
      };
    });
    return { time: time, items: items };
  }

  function resetAll() {
    try {
      window.localStorage.removeItem(STORAGE_PROJECT);
      window.localStorage.removeItem(STORAGE_UI);
      window.localStorage.removeItem(STORAGE_ZOOM);
    } catch (e) { /* ignore */ }

    applyTheme('dark', { emit: true });

    try {
      var defaultProject = null;
      if (SF.templates && typeof SF.templates.createDefault === 'function') {
        defaultProject = SF.templates.createDefault();
      } else if (SF.schema && typeof SF.schema.blankProject === 'function') {
        defaultProject = SF.schema.blankProject();
      }
      if (defaultProject && SF.store && typeof SF.store.replaceProject === 'function') {
        var copy = SF.util && typeof SF.util.deepClone === 'function'
          ? SF.util.deepClone(defaultProject)
          : defaultProject;
        SF.store.replaceProject(copy, { label: 'Reset', source: 'test', history: false });
      }
    } catch (err) {
      console.error('[StreamForge] reset project failed', err);
    }

    try {
      if (SF.timeline) {
        if (typeof SF.timeline.pause === 'function') SF.timeline.pause();
        if (typeof SF.timeline.setTime === 'function') SF.timeline.setTime(0);
      }
    } catch (err) {
      console.error('[StreamForge] reset timeline failed', err);
    }

    try {
      if (SF.events && typeof SF.events.reset === 'function') SF.events.reset();
    } catch (err) {
      console.error('[StreamForge] reset events failed', err);
    }

    try {
      if (SF.store) {
        if (typeof SF.store.setSelection === 'function') SF.store.setSelection([], 'replace');
        if (typeof SF.store.flush === 'function') SF.store.flush();
      }
    } catch (err) {
      console.error('[StreamForge] reset store failed', err);
    }

    try { window.localStorage.removeItem(STORAGE_ZOOM); } catch (e) { /* ignore */ }

    try {
      if (SF.store && typeof SF.store.get === 'function') syncProjectName(SF.store.get(), true);
      updateHistoryButtons();
      var at = SF.store && typeof SF.store.getSavedAt === 'function' ? SF.store.getSavedAt() : null;
      setSaveState('saved', at);
    } catch (e) { /* ignore */ }
    return true;
  }

  function buildTestHooks() {
    var clone = SF.util && typeof SF.util.deepClone === 'function'
      ? SF.util.deepClone
      : function (value) { return JSON.parse(JSON.stringify(value)); };

    SF.test = {
      getProject: function () {
        return clone(SF.store.get());
      },
      getSelection: function () {
        return clone(SF.store.getSelection());
      },
      getRuntimeState: function () {
        if (SF.events && typeof SF.events.getState === 'function') {
          return clone(SF.events.getState());
        }
        return null;
      },
      setTime: function (ms) {
        if (SF.timeline && typeof SF.timeline.setTime === 'function') SF.timeline.setTime(ms);
      },
      trigger: function (type, payload) {
        if (SF.events && typeof SF.events.simulate === 'function') {
          return SF.events.simulate(type, payload === undefined ? {} : payload);
        }
        return null;
      },
      triggerEvent: function (id, payload) {
        if (SF.events && typeof SF.events.triggerEvent === 'function') {
          return SF.events.triggerEvent(id, payload === undefined ? {} : payload);
        }
        return null;
      },
      snapshot: snapshotScene,
      exportOBS: function () {
        return SF.files.buildOBS();
      },
      reset: resetAll
    };
  }

  function bindShell() {
    currentTheme = readTheme();
    bindStoreEvents();
    decorateChrome();
    bindTabs();
    bindTopbar();
    bindProjectName();
    bindStageSelectionInspector();
    bindShortcuts();
    applyTheme(currentTheme, { emit: true });

    var project = SF.store && typeof SF.store.get === 'function' ? SF.store.get() : null;
    if (project) syncProjectName(project, true);
    updateHistoryButtons();
    var savedAt = SF.store && typeof SF.store.getSavedAt === 'function' ? SF.store.getSavedAt() : null;
    setSaveState(savedAt ? 'saved' : 'draft', savedAt);
  }

  function showStartupError(failures) {
    var unique = [];
    for (var i = 0; i < failures.length; i++) {
      if (unique.indexOf(failures[i]) === -1) unique.push(failures[i]);
    }
    var message = 'Startup error: failed modules: ' + unique.join(', ');
    try { console.error('[StreamForge] ' + message); } catch (e) { /* ignore */ }
    try {
      if (!byId('sf-toast')) return;
      showToast(message, 'error');
      if (toastTimer) {
        window.clearTimeout(toastTimer);
        toastTimer = 0;
      }
    } catch (e) { /* ignore */ }
  }

  function boot() {
    if (bootPromise) return bootPromise;
    bootPromise = (async function () {
      var failures = [];

      try {
        if (SF.bus && typeof SF.bus.on === 'function') {
          SF.bus.on('toast', function (detail) {
            if (detail) showToast(detail.message, detail.kind);
          });
        }

        for (var i = 0; i < ORDER.length; i++) {
          var name = ORDER[i];
          var mod = SF.modules && SF.modules[name];
          if (!mod || typeof mod.init !== 'function') {
            console.warn('[StreamForge] module missing: ' + name);
            if (failures.indexOf(name) === -1) failures.push(name);
            continue;
          }
          try {
            await mod.init();
          } catch (err) {
            if (failures.indexOf(name) === -1) failures.push(name);
            console.error('[StreamForge] module init failed: ' + name, err);
          }
        }

        try {
          bindShell();
        } catch (err) {
          failures.push('shell');
          console.error('[StreamForge] shell bind failed', err);
        }

        try {
          buildTestHooks();
        } catch (err) {
          console.error('[StreamForge] test hooks failed', err);
        }

        if (failures.length) {
          document.documentElement.setAttribute('data-sf-ready', 'error');
          showStartupError(failures);
        } else {
          document.documentElement.setAttribute('data-sf-ready', '1');
          try {
            if (SF.bus && typeof SF.bus.emit === 'function') SF.bus.emit('app:ready', {});
          } catch (err) {
            console.error('[StreamForge] app:ready failed', err);
          }
        }
      } catch (err) {
        console.error('[StreamForge] boot failed', err);
        if (!failures.length) failures.push('shell');
        try { document.documentElement.setAttribute('data-sf-ready', 'error'); } catch (e) { /* ignore */ }
        try { showStartupError(failures); } catch (e) { /* ignore */ }
      } finally {
        if (readyResolve) {
          readyResolve();
          readyResolve = null;
        }
      }
    })();

    return bootPromise;
  }

  function scheduleBoot() {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', function () {
        boot().catch(function (err) {
          console.error('[StreamForge] boot failed', err);
        });
      }, { once: true });
    } else {
      window.setTimeout(function () {
        boot().catch(function (err) {
          console.error('[StreamForge] boot failed', err);
        });
      }, 0);
    }
  }

  SF.modules.shell = {
    init: function () {
      return boot();
    }
  };

  try {
    scheduleBoot();
  } catch (err) {
    console.error('[StreamForge] boot scheduling failed', err);
  }
})();
