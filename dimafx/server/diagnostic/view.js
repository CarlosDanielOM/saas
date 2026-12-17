/* DimaFX Local Test diagnostic view (D1).
 * UI only: renders what probe.js reports through window.probeView. It registers no Twitch
 * callbacks and wires no test buttons; probe.js owns #share, #catalog and #bits.
 * All dynamic text goes through textContent / textarea.value. */
(function () {
  'use strict';

  var VERSION = 'D1';
  var MAX_EVENTS = 400;
  var MAX_TEXT = 500;
  var MAX_EXTRA_KEYS = 20;
  var KNOWN_KEYS = ['run', 'platform', 'auth', 'identity', 'catalog', 'item', 'telemetry'];

  var STRINGS = {
    en: {
      badge: 'Local Test',
      title: 'Extension test',
      intro: 'Run the steps in order. Results appear below.',
      'notice.start': 'Getting ready…',
      waiting: 'Waiting…',
      'status.title': 'Status',
      'label.run': 'Run',
      'label.platform': 'Platform',
      'label.auth': 'Connection',
      'label.identity': 'Twitch ID',
      'label.catalog': 'Bits products',
      'label.item': 'Item that plays',
      'label.telemetry': 'Test events',
      'tests.title': 'Tests',
      'share.title': 'Share your Twitch ID',
      'share.desc': 'Links this test to your Twitch account. Twitch asks you first.',
      'share.button': 'Share Twitch ID',
      'catalog.title': 'Load Bits products',
      'catalog.desc': 'Checks which Bits options Twitch gives this extension.',
      'catalog.button': 'Check products',
      'bits.title': 'Try 25 real Bits',
      'bits.real': 'This uses 25 real Bits from your account.',
      'bits.confirm': 'Twitch asks you to confirm. You can cancel there.',
      'bits.plays': 'If you confirm, the item below plays on stream.',
      'bits.auto': 'Nothing is taken automatically.',
      'bits.button': 'Use 25 Bits',
      privacy: 'During this test, DimaFX automatically receives technical events. They never include IDs, tokens or receipts.',
      'timeline.title': 'Timeline',
      'timeline.events': 'events',
      'timeline.empty': 'No events yet.',
      'report.title': 'Report',
      'report.hint': 'Copy this text and send it to DimaFX support.',
      'report.label': 'Test report',
      'report.copy': 'Copy report',
      'copy.done': 'Report copied.',
      'copy.manual': 'Copying is blocked here. The report is selected: use your device’s Copy option.',
      'copy.failed': 'Copying is blocked here. Press and hold the report text to select and copy it.',
      'extra.unnamed': 'Other'
    },
    es: {
      badge: 'Prueba local',
      title: 'Prueba de la extensión',
      intro: 'Haz los pasos en orden. Los resultados aparecen abajo.',
      'notice.start': 'Preparando…',
      waiting: 'Esperando…',
      'status.title': 'Estado',
      'label.run': 'Prueba',
      'label.platform': 'Plataforma',
      'label.auth': 'Conexión',
      'label.identity': 'ID de Twitch',
      'label.catalog': 'Productos de Bits',
      'label.item': 'Artículo que se reproduce',
      'label.telemetry': 'Eventos de prueba',
      'tests.title': 'Pruebas',
      'share.title': 'Comparte tu ID de Twitch',
      'share.desc': 'Vincula esta prueba con tu cuenta de Twitch. Twitch te pregunta antes.',
      'share.button': 'Compartir ID de Twitch',
      'catalog.title': 'Cargar productos de Bits',
      'catalog.desc': 'Revisa qué opciones de Bits le da Twitch a esta extensión.',
      'catalog.button': 'Revisar productos',
      'bits.title': 'Probar 25 Bits reales',
      'bits.real': 'Esto usa 25 Bits reales de tu cuenta.',
      'bits.confirm': 'Twitch te pide confirmar. Ahí puedes cancelar.',
      'bits.plays': 'Si confirmas, el artículo de abajo se reproduce en el stream.',
      'bits.auto': 'No se toma nada de forma automática.',
      'bits.button': 'Usar 25 Bits',
      privacy: 'Durante esta prueba, DimaFX recibe automáticamente eventos técnicos. Nunca incluyen IDs, tokens ni recibos.',
      'timeline.title': 'Cronología',
      'timeline.events': 'eventos',
      'timeline.empty': 'Aún no hay eventos.',
      'report.title': 'Reporte',
      'report.hint': 'Copia este texto y envíalo al soporte de DimaFX.',
      'report.label': 'Reporte de la prueba',
      'report.copy': 'Copiar reporte',
      'copy.done': 'Reporte copiado.',
      'copy.manual': 'Aquí no se puede copiar automáticamente. El reporte está seleccionado: usa la opción Copiar de tu celular o computadora.',
      'copy.failed': 'Aquí no se puede copiar automáticamente. Mantén presionado el texto del reporte para seleccionarlo y copiarlo.',
      'extra.unnamed': 'Otro'
    }
  };

  // Report labels stay in English: the report is read by DimaFX support, not the viewer.
  var REPORT_LABELS = {
    run: 'Run',
    platform: 'Platform',
    auth: 'Connection',
    identity: 'Twitch ID',
    catalog: 'Bits products',
    item: 'Item',
    telemetry: 'Test events'
  };

  var root = document.documentElement;
  var params;
  try { params = new URLSearchParams(window.location.search); } catch (e) { params = null; }
  var rawLang = String((params && (params.get('language') || params.get('locale'))) || navigator.language || 'en').toLowerCase();
  var lang = rawLang.indexOf('es') === 0 ? 'es' : 'en';
  var strings = STRINGS[lang];

  function t(key) {
    return Object.prototype.hasOwnProperty.call(strings, key) ? strings[key] : STRINGS.en[key] || '';
  }

  function toText(value) {
    var text = value == null ? '' : String(value);
    text = text.replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g, '').trim();
    return text.length > MAX_TEXT ? text.slice(0, MAX_TEXT - 1) + '…' : text;
  }

  function $(id) { return document.getElementById(id); }

  var els = {
    notice: $('notice'),
    timeline: $('timeline'),
    timelineBox: $('timeline-box'),
    timelineEmpty: $('timeline-empty'),
    timelineCount: $('timeline-count'),
    extra: $('status-extra'),
    report: $('report'),
    copy: $('copy'),
    copyStatus: $('copy-status')
  };

  // ---------- language ----------

  root.lang = lang === 'es' ? 'es-MX' : 'en';
  root.setAttribute('data-lang', lang);
  root.setAttribute('data-version', VERSION);
  Array.prototype.forEach.call(document.querySelectorAll('[data-i18n]'), function (node) {
    var text = t(node.getAttribute('data-i18n'));
    if (text) node.textContent = text;
  });

  // ---------- state ----------

  var statusValues = new Map(); // key -> text, insertion order kept for extra keys
  var statusNodes = new Map(); // key -> [elements]
  KNOWN_KEYS.forEach(function (key) { statusNodes.set(key, []); });
  Array.prototype.forEach.call(document.querySelectorAll('[data-status-key]'), function (node) {
    var key = node.getAttribute('data-status-key');
    if (statusNodes.has(key)) statusNodes.get(key).push(node);
  });

  var events = [];
  var droppedEvents = 0;
  var currentTheme = root.classList.contains('dark') ? 'dark' : 'light';
  var viewStart = (window.performance && performance.now) ? performance.now() : 0;

  // ---------- status ----------

  function extraNodes(key) {
    if (statusNodes.has(key)) return statusNodes.get(key);
    var extraCount = statusNodes.size - KNOWN_KEYS.length;
    if (extraCount >= MAX_EXTRA_KEYS) return null;
    var row = document.createElement('div');
    row.className = 'dx-dl__row';
    var dt = document.createElement('dt');
    dt.textContent = key || t('extra.unnamed');
    var dd = document.createElement('dd');
    dd.setAttribute('data-status-key', key);
    dd.setAttribute('data-extra', 'true');
    row.appendChild(dt);
    row.appendChild(dd);
    els.extra.appendChild(row);
    els.extra.hidden = false;
    statusNodes.set(key, [dd]);
    return statusNodes.get(key);
  }

  function setStatus(key, value) {
    key = toText(key).slice(0, 40);
    var text = toText(value);
    statusValues.set(key, text);
    var nodes = extraNodes(key);
    if (nodes) {
      nodes.forEach(function (node) {
        node.textContent = text || (key === 'run' ? '…' : t('waiting'));
        node.setAttribute('data-state', text ? 'set' : 'waiting');
        node.setAttribute('data-value', text);
      });
    }
    scheduleReport();
  }

  // ---------- timeline ----------

  function elapsedLabel(ms, decimals) {
    ms = Math.max(0, ms);
    var minutes = Math.floor(ms / 60000);
    var seconds = (ms - minutes * 60000) / 1000;
    var secText = seconds.toFixed(decimals);
    if (seconds < 10) secText = '0' + secText;
    return minutes + ':' + secText;
  }

  function nearBottom(box) {
    return box.scrollHeight - box.scrollTop - box.clientHeight < 24;
  }

  function addEvent(timeMs, name, detail) {
    var ms = typeof timeMs === 'number' && isFinite(timeMs)
      ? timeMs
      : ((window.performance && performance.now) ? performance.now() - viewStart : 0);
    var entry = { ms: ms, name: toText(name) || 'event', detail: toText(detail) };
    events.push(entry);

    var stick = nearBottom(els.timelineBox);
    var li = document.createElement('li');
    li.className = 'dx-event';
    li.setAttribute('data-event', entry.name);
    li.setAttribute('data-time-ms', String(Math.round(ms)));
    var time = document.createElement('span');
    time.className = 'dx-event__time';
    time.textContent = elapsedLabel(ms, 1);
    var label = document.createElement('span');
    label.className = 'dx-event__name';
    label.textContent = entry.name;
    var info = document.createElement('span');
    info.className = 'dx-event__detail';
    info.textContent = entry.detail;
    li.appendChild(time);
    li.appendChild(label);
    li.appendChild(info);
    els.timeline.appendChild(li);

    while (events.length > MAX_EVENTS) {
      events.shift();
      droppedEvents += 1;
      if (els.timeline.firstElementChild) els.timeline.removeChild(els.timeline.firstElementChild);
    }

    var total = String(events.length + droppedEvents);
    els.timeline.setAttribute('data-count', total);
    els.timelineCount.setAttribute('data-count', total);
    els.timelineCount.textContent = total;
    els.timelineEmpty.hidden = true;
    if (stick) els.timelineBox.scrollTop = els.timelineBox.scrollHeight;
    scheduleReport();
  }

  // ---------- notice (announced) ----------

  var noticeTimer = 0;
  function setNotice(message) {
    var text = toText(message);
    window.clearTimeout(noticeTimer);
    // Clear first so screen readers announce a repeated message again.
    els.notice.textContent = '';
    if (!text) return;
    noticeTimer = window.setTimeout(function () { els.notice.textContent = text; }, 60);
    els.notice.setAttribute('data-message', text);
  }

  // ---------- theme ----------

  function setTheme(value) {
    var v = toText(value).toLowerCase();
    if (v !== 'dark' && v !== 'light') return;
    currentTheme = v;
    root.classList.toggle('dark', v === 'dark');
    root.setAttribute('data-theme', v);
    scheduleReport();
  }

  // ---------- report ----------

  function buildReport() {
    var lines = [];
    lines.push('DimaFX Local Test ' + VERSION);
    lines.push('Language: ' + lang + ' · Theme: ' + currentTheme);
    KNOWN_KEYS.forEach(function (key) {
      var value = statusValues.get(key);
      lines.push(REPORT_LABELS[key] + ': ' + (value ? value : '-'));
    });
    statusValues.forEach(function (value, key) {
      if (KNOWN_KEYS.indexOf(key) === -1) lines.push((key || 'other') + ': ' + (value ? value : '-'));
    });
    lines.push('');
    lines.push('Timeline (' + (events.length + droppedEvents) + ' events)');
    if (droppedEvents) lines.push('(' + droppedEvents + ' earlier events not kept)');
    events.forEach(function (entry) {
      lines.push(elapsedLabel(entry.ms, 3) + '  ' + entry.name + (entry.detail ? ' - ' + entry.detail : ''));
    });
    return lines.join('\n');
  }

  var reportTimer = 0;
  var reportStale = false;
  function writeReport(force) {
    reportTimer = 0;
    // Don't replace the text while someone is selecting it; refresh when they leave the box.
    if (!force && document.activeElement === els.report) { reportStale = true; return; }
    reportStale = false;
    els.report.value = buildReport();
    els.report.setAttribute('data-lines', String(els.report.value.split('\n').length));
  }
  function scheduleReport() {
    if (!reportTimer) reportTimer = window.setTimeout(writeReport, 120);
  }
  els.report.addEventListener('blur', function () { if (reportStale) writeReport(); });

  // ---------- copy ----------

  function copyResult(kind, key) {
    els.copyStatus.setAttribute('data-copy-result', kind);
    els.copyStatus.textContent = '';
    window.setTimeout(function () { els.copyStatus.textContent = t(key); }, 60);
  }

  function selectReport() {
    var field = els.report;
    field.focus();
    field.select();
    try { field.setSelectionRange(0, field.value.length); } catch (e) { /* some WebViews refuse */ }
  }

  function legacyCopy() {
    try {
      selectReport();
      var ok = typeof document.execCommand === 'function' && document.execCommand('copy');
      if (ok) {
        try { els.report.setSelectionRange(0, 0); } catch (e) { /* ignore */ }
        els.copy.focus();
        copyResult('execCommand', 'copy.done');
        return;
      }
    } catch (e) { /* fall through to manual */ }
    try {
      selectReport();
      copyResult('manual', 'copy.manual');
    } catch (e) {
      copyResult('manual', 'copy.failed');
    }
  }

  els.copy.addEventListener('click', function () {
    writeReport(true);
    var text = els.report.value;
    var clip = navigator.clipboard;
    if (!clip || typeof clip.writeText !== 'function' || window.isSecureContext === false) {
      legacyCopy();
      return;
    }
    var settled = false;
    // Some WebViews leave the clipboard promise pending forever; don't wait long.
    var guard = window.setTimeout(function () {
      if (settled) return;
      settled = true;
      legacyCopy();
    }, 1200);
    var attempt;
    try { attempt = clip.writeText(text); } catch (e) { attempt = Promise.reject(e); }
    Promise.resolve(attempt).then(function () {
      if (settled) return;
      settled = true;
      window.clearTimeout(guard);
      copyResult('clipboard', 'copy.done');
    }, function () {
      if (settled) return;
      settled = true;
      window.clearTimeout(guard);
      legacyCopy();
    });
  });

  // ---------- public API for probe.js ----------

  function guard(fn) {
    return function () {
      try { fn.apply(null, arguments); } catch (e) { /* the view must never break the probe */ }
    };
  }

  window.probeView = Object.freeze({
    status: guard(setStatus),
    log: guard(addEvent),
    notice: guard(setNotice),
    theme: guard(setTheme)
  });

  writeReport(true);
  root.setAttribute('data-view-ready', 'true');
}());
