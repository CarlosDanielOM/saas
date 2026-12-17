/* StreamForge events: standalone runtime state + editor UI */
(function () {
  'use strict';

  var SF = window.SF = window.SF || {};
  SF.runtime = SF.runtime || {};
  SF.modules = SF.modules || {};

  /* ------------------------------------------------------------------ *
   * Runtime functions. Each is closure-free and serializable on its own.
   * ------------------------------------------------------------------ */

  function createState(project, nowMs) {
    return {
      vars: {},
      fired: [],
      overrides: {},
      timers: [],
      anims: []
    };
  }

  function trigger(project, type, payload, timeMs, nowMs, rt, onlyEventId) {
    var result = [];
    if (!project || !Array.isArray(project.events) || !rt) return result;
    if (!payload || typeof payload !== "object") payload = {};
    var now = typeof nowMs === "number" && Number.isFinite(nowMs) ? nowMs : 0;
    if (!rt.vars || typeof rt.vars !== "object") rt.vars = {};
    if (!rt.fired || !Array.isArray(rt.fired)) rt.fired = [];
    if (!rt.overrides || typeof rt.overrides !== "object") rt.overrides = {};
    if (!rt.timers || !Array.isArray(rt.timers)) rt.timers = [];
    if (!rt.anims || !Array.isArray(rt.anims)) rt.anims = [];
    var items = Array.isArray(project.items) ? project.items : [];

    function findItem(id) {
      for (var i = 0; i < items.length; i++) {
        if (items[i] && items[i].id === id) return items[i];
      }
      return null;
    }

    function overrideFor(id, create) {
      var over = rt.overrides[id];
      if (over && typeof over === "object") return over;
      if (!create) return null;
      over = {};
      rt.overrides[id] = over;
      return over;
    }

    function effectiveText(id) {
      var over = overrideFor(id, false);
      if (over && typeof over.text !== "undefined") {
        return over.text === null || typeof over.text === "undefined" ? "" : String(over.text);
      }
      var item = findItem(id);
      if (item && item.text && typeof item.text.content !== "undefined") {
        return String(item.text.content);
      }
      return "";
    }

    function effectiveVisible(id) {
      var over = overrideFor(id, false);
      if (over && typeof over.visible !== "undefined") return Boolean(over.visible);
      var item = findItem(id);
      if (!item) return false;
      return !item.hidden;
    }

    function toNumeric(value) {
      if (typeof value === "number") return Number.isFinite(value) ? value : NaN;
      if (typeof value === "string" && value.trim() !== "") {
        var n = Number(value);
        return Number.isFinite(n) ? n : NaN;
      }
      return NaN;
    }

    function compareValues(actual, expected, op) {
      if (op === "exists") return actual !== null && typeof actual !== "undefined";
      if (op === "contains") {
        if (actual === null || typeof actual === "undefined") return false;
        return String(actual).indexOf(String(expected)) !== -1;
      }
      var na = toNumeric(actual);
      var nb = toNumeric(expected);
      if (!Number.isNaN(na) && !Number.isNaN(nb)) {
        if (op === "eq") return na === nb;
        if (op === "neq") return na !== nb;
        if (op === "gt") return na > nb;
        if (op === "gte") return na >= nb;
        if (op === "lt") return na < nb;
        if (op === "lte") return na <= nb;
        return false;
      }
      var sa = String(actual);
      var sb = String(expected);
      if (op === "eq") return sa === sb;
      if (op === "neq") return sa !== sb;
      if (op === "gt") return sa > sb;
      if (op === "gte") return sa >= sb;
      if (op === "lt") return sa < sb;
      if (op === "lte") return sa <= sb;
      return false;
    }

    function conditionActual(cond) {
      var c = cond || {};
      if (c.source === "variable") {
        var varKey = c.key;
        if (varKey !== null && typeof varKey !== "undefined"
          && Object.prototype.hasOwnProperty.call(rt.vars, varKey)) {
          return rt.vars[varKey];
        }
        return undefined;
      }
      if (c.source === "payload") {
        var payloadKey = c.key;
        if (payloadKey !== null && typeof payloadKey !== "undefined"
          && Object.prototype.hasOwnProperty.call(payload, payloadKey)) {
          return payload[payloadKey];
        }
        return undefined;
      }
      if (c.source === "itemText") return effectiveText(c.key);
      if (c.source === "itemVisible") return effectiveVisible(c.key);
      return undefined;
    }

    function conditionsPass(ev) {
      var conds = Array.isArray(ev.conditions) ? ev.conditions : [];
      for (var ci = 0; ci < conds.length; ci++) {
        var cond = conds[ci];
        if (!cond || typeof cond !== "object") return false;
        if (!compareValues(conditionActual(cond), cond.value, cond.op)) return false;
      }
      return true;
    }

    if (rt.timers.length) {
      var activeTimers = [];
      for (var tx = 0; tx < rt.timers.length; tx++) {
        var pendingTimer = rt.timers[tx];
        if (!pendingTimer) continue;
        if (typeof pendingTimer.until === "number" && pendingTimer.until > now) {
          activeTimers.push(pendingTimer);
          continue;
        }
        var expiredProp = typeof pendingTimer.prop === "string" && pendingTimer.prop
          ? pendingTimer.prop
          : "visible";
        var expiredOver = overrideFor(pendingTimer.itemId, true);
        if (typeof pendingTimer.prev === "undefined") delete expiredOver[expiredProp];
        else expiredOver[expiredProp] = pendingTimer.prev;
      }
      rt.timers = activeTimers;
    }

    for (var ei = 0; ei < project.events.length; ei++) {
      var ev = project.events[ei];
      if (!ev || typeof ev !== "object") continue;
      if (ev.enabled === false) continue;
      if (onlyEventId) {
        if (ev.id !== onlyEventId) continue;
      } else {
        var trg = ev.trigger || {};
        if (trg.type !== type) continue;
        if (trg.type === "bits") {
          var minBits = Number(trg.minBits);
          if (!Number.isFinite(minBits)) minBits = 1;
          var amount = Number(payload.amount);
          if (!Number.isFinite(amount) || amount < minBits) continue;
        }
      }
      if (!conditionsPass(ev)) continue;

      var actions = Array.isArray(ev.actions) ? ev.actions : [];
      for (var ai = 0; ai < actions.length; ai++) {
        var act = actions[ai];
        if (!act || typeof act !== "object") continue;
        if (act.type === "setVar") {
          if (typeof act.name !== "string") continue;
          if (act.op === "set") {
            rt.vars[act.name] = act.value;
          } else if (act.op === "add") {
            var base = Number(rt.vars[act.name]);
            if (!Number.isFinite(base)) base = 0;
            var increment = Number(act.value);
            if (!Number.isFinite(increment)) increment = 0;
            rt.vars[act.name] = base + increment;
          } else if (act.op === "toggle") {
            rt.vars[act.name] = !rt.vars[act.name];
          } else if (act.op === "clear") {
            delete rt.vars[act.name];
          }
        } else if (act.type === "setItem") {
          if (typeof act.itemId !== "string" || act.itemId === "") continue;
          var itemOver = overrideFor(act.itemId, true);
          if (act.prop === "visible") {
            for (var cancelIdx = rt.timers.length - 1; cancelIdx >= 0; cancelIdx--) {
              var cancelTimer = rt.timers[cancelIdx];
              if (cancelTimer && cancelTimer.itemId === act.itemId
                && (cancelTimer.prop || "visible") === "visible") {
                rt.timers.splice(cancelIdx, 1);
              }
            }
            itemOver.visible = Boolean(act.value);
          } else if (act.prop === "text") {
            itemOver.text = act.value === null || typeof act.value === "undefined" ? "" : String(act.value);
          } else if (act.prop === "opacity") {
            var opValue = Number(act.value);
            if (Number.isFinite(opValue)) {
              if (opValue < 0) opValue = 0;
              if (opValue > 1) opValue = 1;
              itemOver.opacity = opValue;
            }
          }
        } else if (act.type === "animate") {
          if (typeof act.itemId !== "string" || act.itemId === "") continue;
          var animDur = Number(act.durationMs);
          if (!Number.isFinite(animDur) || animDur < 0) animDur = 0;
          rt.anims.push({
            itemId: act.itemId,
            preset: act.preset,
            start: now,
            until: now + animDur
          });
        } else if (act.type === "showFor") {
          if (typeof act.itemId !== "string" || act.itemId === "") continue;
          var showDur = Number(act.durationMs);
          if (!Number.isFinite(showDur) || showDur < 0) showDur = 0;
          var showOver = overrideFor(act.itemId, true);
          var existingTimer = null;
          for (var ti = 0; ti < rt.timers.length; ti++) {
            var cand = rt.timers[ti];
            if (cand && cand.itemId === act.itemId && (cand.prop || "visible") === "visible") {
              existingTimer = cand;
              break;
            }
          }
          if (existingTimer) {
            var existingUntil = typeof existingTimer.until === "number" && Number.isFinite(existingTimer.until)
              ? existingTimer.until
              : now;
            if (existingUntil > now) {
              var extended = now + showDur;
              if (extended > existingTimer.until) existingTimer.until = extended;
              showOver.visible = true;
            } else {
              if (typeof existingTimer.prev === "undefined") delete showOver.visible;
              else showOver.visible = existingTimer.prev;
              for (var ri = rt.timers.length - 1; ri >= 0; ri--) {
                if (rt.timers[ri] === existingTimer) rt.timers.splice(ri, 1);
              }
              var restoredPrev = showOver.visible;
              showOver.visible = true;
              rt.timers.push({
                itemId: act.itemId,
                prop: "visible",
                prev: typeof restoredPrev === "undefined" ? undefined : restoredPrev,
                until: now + showDur
              });
            }
          } else {
            var previous = showOver.visible;
            showOver.visible = true;
            rt.timers.push({
              itemId: act.itemId,
              prop: "visible",
              prev: typeof previous === "undefined" ? undefined : previous,
              until: now + showDur
            });
          }
        }
      }

      rt.fired.push(ev.id);
      result.push(ev.id);
    }
    return result;
  }

  function advance(project, timeMs, nowMs, rt) {
    if (!rt) return rt;
    var now = typeof nowMs === "number" && Number.isFinite(nowMs) ? nowMs : 0;
    if (Array.isArray(rt.anims)) {
      var keptAnims = [];
      for (var i = 0; i < rt.anims.length; i++) {
        var anim = rt.anims[i];
        if (anim && typeof anim.until === "number" && anim.until > now) keptAnims.push(anim);
      }
      rt.anims = keptAnims;
    }
    if (Array.isArray(rt.timers)) {
      var keptTimers = [];
      for (var j = 0; j < rt.timers.length; j++) {
        var timer = rt.timers[j];
        if (!timer) continue;
        if (typeof timer.until === "number" && timer.until > now) {
          keptTimers.push(timer);
          continue;
        }
        var prop = typeof timer.prop === "string" && timer.prop ? timer.prop : "visible";
        if (!rt.overrides || typeof rt.overrides !== "object") rt.overrides = {};
        var over = rt.overrides[timer.itemId];
        if (!over || typeof over !== "object") {
          over = {};
          rt.overrides[timer.itemId] = over;
        }
        if (typeof timer.prev === "undefined") delete over[prop];
        else over[prop] = timer.prev;
      }
      rt.timers = keptTimers;
    }
    return rt;
  }

  SF.runtime.createState = createState;
  SF.runtime.trigger = trigger;
  SF.runtime.advance = advance;

  /* ------------------------------------------------------------------ *
   * Events module state and editor UI
   * ------------------------------------------------------------------ */

  var state = null;
  var initialized = false;
  var settleRaf = null;
  var settleTimeout = null;
  var SETTLE_TIMER_MAX_MS = 1000;
  var selectedEventId = null;
  var feedbackText = "Ready";

  var toolbarEl = null;
  var listEl = null;
  var editorEl = null;
  var feedbackEl = null;

  var TRIGGER_OPTIONS = [
    { value: "follow", label: "Follow" },
    { value: "sub", label: "Sub" },
    { value: "bits", label: "Bits" },
    { value: "manual", label: "Manual" }
  ];
  var SOURCE_OPTIONS = [
    { value: "variable", label: "Variable" },
    { value: "payload", label: "Payload" },
    { value: "itemText", label: "Item text" },
    { value: "itemVisible", label: "Item visible" }
  ];
  var OP_OPTIONS = [
    { value: "eq", label: "Equals" },
    { value: "neq", label: "Not equal" },
    { value: "gt", label: "Greater than" },
    { value: "gte", label: "At least" },
    { value: "lt", label: "Less than" },
    { value: "lte", label: "At most" },
    { value: "contains", label: "Contains" },
    { value: "exists", label: "Exists" }
  ];
  var ACTION_TYPE_OPTIONS = [
    { value: "setVar", label: "Set variable" },
    { value: "setItem", label: "Set item" },
    { value: "animate", label: "Animate" },
    { value: "showFor", label: "Show for" }
  ];
  var VAR_OP_OPTIONS = [
    { value: "set", label: "Set" },
    { value: "add", label: "Add" },
    { value: "toggle", label: "Toggle" },
    { value: "clear", label: "Clear" }
  ];
  var SET_ITEM_PROP_OPTIONS = [
    { value: "visible", label: "Visible" },
    { value: "text", label: "Text" },
    { value: "opacity", label: "Opacity" }
  ];
  var PRESET_OPTIONS = [
    { value: "pulse", label: "Pulse" },
    { value: "pop", label: "Pop" },
    { value: "slideIn", label: "Slide in" },
    { value: "fadeIn", label: "Fade in" },
    { value: "shake", label: "Shake" }
  ];
  var BOOL_OPTIONS = [
    { value: "true", label: "Visible" },
    { value: "false", label: "Hidden" }
  ];

  function hasOwn(obj, key) {
    return Object.prototype.hasOwnProperty.call(obj, key);
  }

  function makeEl(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (typeof text === "string" && text.length) node.textContent = text;
    return node;
  }

  function applyAttrs(node, attrs) {
    if (!attrs) return;
    for (var key in attrs) {
      if (!hasOwn(attrs, key)) continue;
      var value = attrs[key];
      if (value === null || typeof value === "undefined") continue;
      if (key === "text") {
        node.textContent = String(value);
      } else if (key === "value") {
        node.value = String(value);
      } else if (key === "checked") {
        node.checked = Boolean(value);
      } else if (value === false) {
        continue;
      } else if (value === true) {
        node.setAttribute(key, "");
      } else {
        node.setAttribute(key, String(value));
      }
    }
  }

  function makeInput(type, value, attrs) {
    var input = document.createElement("input");
    input.className = "sf-input";
    input.type = type || "text";
    if (typeof value !== "undefined" && value !== null) {
      input.value = String(value);
    } else {
      input.value = "";
    }
    applyAttrs(input, attrs);
    return input;
  }

  function makeSelect(options, value, attrs) {
    var select = document.createElement("select");
    select.className = "sf-select";
    var list = Array.isArray(options) ? options : [];
    for (var i = 0; i < list.length; i++) {
      var opt = document.createElement("option");
      opt.value = String(list[i].value);
      opt.textContent = String(list[i].label);
      select.appendChild(opt);
    }
    var wanted = typeof value === "undefined" || value === null ? "" : String(value);
    var found = false;
    for (var j = 0; j < list.length; j++) {
      if (String(list[j].value) === wanted) {
        found = true;
        break;
      }
    }
    if (found) select.value = wanted;
    else if (select.options.length) select.selectedIndex = 0;
    applyAttrs(select, attrs);
    return select;
  }

  function makeField(labelText, control) {
    var label = makeEl("label", "sf-field");
    label.appendChild(document.createTextNode(labelText + " "));
    if (!control.getAttribute("aria-label")) control.setAttribute("aria-label", labelText);
    control.style.flexBasis = "auto";
    label.appendChild(control);
    return label;
  }

  function makeButton(text, className, attrs) {
    var button = document.createElement("button");
    button.type = "button";
    button.className = "sf-btn" + (className ? " " + className : "");
    button.textContent = text;
    applyAttrs(button, attrs);
    return button;
  }

  function closestEl(node, selector) {
    while (node && node.nodeType === 1) {
      if (typeof node.matches === "function" && node.matches(selector)) return node;
      node = node.parentNode;
    }
    return null;
  }

  function getProject() {
    return SF.store && typeof SF.store.get === "function" ? SF.store.get() : null;
  }

  function findEvent(project, id) {
    if (!project || !Array.isArray(project.events) || !id) return null;
    for (var i = 0; i < project.events.length; i++) {
      if (project.events[i] && project.events[i].id === id) return project.events[i];
    }
    return null;
  }

  function ensureState() {
    if (!state) state = SF.runtime.createState(getProject(), 0);
    return state;
  }

  function hasPending(rt) {
    if (!rt) return false;
    return (Array.isArray(rt.anims) && rt.anims.length > 0) ||
      (Array.isArray(rt.timers) && rt.timers.length > 0);
  }

  function isTimelinePlaying() {
    if (!SF.timeline) return false;
    var value = SF.timeline.isPlaying;
    if (typeof value === "function") {
      try {
        return Boolean(value.call(SF.timeline));
      } catch (err) {
        return false;
      }
    }
    return Boolean(value);
  }

  function getCurrentTime() {
    if (SF.timeline && typeof SF.timeline.getTime === "function") {
      try {
        var value = SF.timeline.getTime();
        if (typeof value === "number" && Number.isFinite(value)) return value;
      } catch (err) {
        return 0;
      }
    }
    return 0;
  }

  function hasAnims(rt) {
    return Boolean(rt) && Array.isArray(rt.anims) && rt.anims.length > 0;
  }

  function nextTimerDelay(rt) {
    var now = performance.now();
    var earliest = null;
    var timers = rt && Array.isArray(rt.timers) ? rt.timers : [];
    for (var i = 0; i < timers.length; i++) {
      var timer = timers[i];
      if (!timer || typeof timer.until !== "number" || !Number.isFinite(timer.until)) continue;
      if (earliest === null || timer.until < earliest) earliest = timer.until;
    }
    if (earliest === null) return 0;
    var wait = earliest - now;
    if (!Number.isFinite(wait) || wait < 0) wait = 0;
    if (wait > SETTLE_TIMER_MAX_MS) wait = SETTLE_TIMER_MAX_MS;
    return wait;
  }

  function cancelSettle() {
    if (settleRaf !== null) {
      if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(settleRaf);
      settleRaf = null;
    }
    if (settleTimeout !== null) {
      if (typeof clearTimeout === "function") clearTimeout(settleTimeout);
      settleTimeout = null;
    }
  }

  function settleAdvance() {
    var now = performance.now();
    SF.runtime.advance(getProject(), getCurrentTime(), now, state);
    SF.bus.emit("runtime:change", {});
  }

  function settleFrame() {
    settleRaf = null;
    if (!state || !hasPending(state)) return;
    if (isTimelinePlaying()) return;
    if (!hasAnims(state)) {
      scheduleSettle();
      return;
    }
    settleAdvance();
    if (!state || !hasPending(state)) return;
    if (hasAnims(state)) {
      if (typeof requestAnimationFrame === "function") settleRaf = requestAnimationFrame(settleFrame);
    } else {
      scheduleSettle();
    }
  }

  function settleTimer() {
    settleTimeout = null;
    if (!state || !hasPending(state)) return;
    if (isTimelinePlaying()) return;
    if (hasAnims(state)) {
      scheduleSettle();
      return;
    }
    settleAdvance();
    if (state && hasPending(state)) scheduleSettle();
  }

  function scheduleSettle() {
    cancelSettle();
    if (!state || !hasPending(state)) return;
    if (isTimelinePlaying()) return;
    if (hasAnims(state)) {
      if (typeof requestAnimationFrame === "function") {
        settleRaf = requestAnimationFrame(settleFrame);
      }
      return;
    }
    if (typeof setTimeout === "function") {
      settleTimeout = setTimeout(settleTimer, nextTimerDelay(state));
    }
  }

  function toast(message, kind) {
    if (SF.bus && typeof SF.bus.emit === "function") {
      SF.bus.emit("toast", { message: String(message), kind: kind || "info" });
    }
  }

  function updateFeedback(text) {
    feedbackText = String(text);
    if (feedbackEl) feedbackEl.textContent = feedbackText;
  }

  function readSimUser() {
    var input = toolbarEl ? SF.util.$(".sf-event-sim-user", toolbarEl) : null;
    if (!input) input = SF.util.$(".sf-event-sim-user");
    var value = input && typeof input.value === "string" ? input.value.trim() : "";
    return value || "Viewer";
  }

  function readBitsAmount() {
    var input = SF.util.$("#sf-sim-bits");
    var n = input ? Number(input.value) : 100;
    return n || 100;
  }

  /* ---------------------------- API ---------------------------- */

  function getState() {
    return ensureState();
  }

  function reset() {
    cancelSettle();
    state = SF.runtime.createState(getProject(), 0);
    if (initialized) updateFeedback("Runtime reset");
    if (SF.bus && typeof SF.bus.emit === "function") SF.bus.emit("runtime:change", {});
    return state;
  }

  function advanceTime(timeMs, nowMs) {
    var rt = ensureState();
    var now = typeof nowMs === "number" && Number.isFinite(nowMs) ? nowMs : performance.now();
    SF.runtime.advance(getProject(), timeMs, now, rt);
    return rt;
  }

  function simulate(type, payload) {
    ensureState();
    var supplied = payload && typeof payload === "object" ? payload : {};
    var requestedUser = typeof supplied.user !== "undefined" && supplied.user !== null && String(supplied.user) !== ""
      ? supplied.user
      : readSimUser();
    var finalPayload = {};
    if (type === "sub") {
      finalPayload.user = requestedUser;
      finalPayload.tier = "1000";
      finalPayload.months = 1;
    } else if (type === "bits") {
      finalPayload.user = requestedUser;
      finalPayload.amount = readBitsAmount();
    } else {
      finalPayload.user = requestedUser;
    }
    for (var key in supplied) {
      if (!hasOwn(supplied, key)) continue;
      if (typeof supplied[key] !== "undefined") finalPayload[key] = supplied[key];
    }
    var project = getProject() || { events: [], items: [] };
    var time = getCurrentTime();
    var now = performance.now();
    var fired = SF.runtime.trigger(project, type, finalPayload, time, now, state);
    SF.bus.emit("runtime:change", {});
    scheduleSettle();
    var names = [];
    for (var i = 0; i < fired.length; i++) {
      var ev = findEvent(project, fired[i]);
      names.push(ev && ev.name ? ev.name : fired[i]);
    }
    var message = fired.length ? "Fired: " + names.join(", ") : "No events matched";
    updateFeedback(message);
    toast(message, fired.length ? "ok" : "info");
    return fired;
  }

  function triggerEvent(eventId, payload) {
    ensureState();
    var project = getProject() || { events: [], items: [] };
    var supplied = payload && typeof payload === "object" ? payload : {};
    var time = getCurrentTime();
    var now = performance.now();
    var fired = SF.runtime.trigger(project, "manual", supplied, time, now, state, eventId);
    SF.bus.emit("runtime:change", {});
    scheduleSettle();
    if (initialized) {
      if (fired.length) {
        var names = [];
        for (var i = 0; i < fired.length; i++) {
          var ev = findEvent(project, fired[i]);
          names.push(ev && ev.name ? ev.name : fired[i]);
        }
        updateFeedback("Fired: " + names.join(", "));
      } else {
        updateFeedback("No events matched");
      }
    }
    return fired;
  }

  function createEvent() {
    var prevSelected = selectedEventId;
    var ev = SF.schema.newEvent({});
    selectedEventId = ev.id;
    try {
      SF.store.update("Add event", function (draft) {
        if (!Array.isArray(draft.events)) draft.events = [];
        draft.events.push(SF.util.deepClone(ev));
      }, { source: "events" });
    } catch (err) {
      selectedEventId = prevSelected;
      throw err;
    }
    return SF.util.deepClone(ev);
  }

  function updateEvent(id, patch, options) {
    if (!patch || typeof patch !== "object") return;
    var opts = options;
    if (typeof opts === "string") opts = { coalesceKey: opts };
    opts = opts || {};
    SF.store.update(opts.label || "Update event", function (draft) {
      var target = findEvent(draft, id);
      if (!target) throw new Error("Event not found: " + id);
      if (hasOwn(patch, "name")) target.name = patch.name;
      if (hasOwn(patch, "enabled")) target.enabled = Boolean(patch.enabled);
      if (hasOwn(patch, "trigger") && patch.trigger && typeof patch.trigger === "object") {
        var merged = {};
        var existingTrigger = target.trigger || {};
        var k;
        for (k in existingTrigger) {
          if (hasOwn(existingTrigger, k)) merged[k] = existingTrigger[k];
        }
        var incoming = SF.util.deepClone(patch.trigger);
        for (k in incoming) {
          if (hasOwn(incoming, k)) merged[k] = incoming[k];
        }
        target.trigger = merged;
      }
      if (hasOwn(patch, "conditions")) {
        target.conditions = SF.util.deepClone(Array.isArray(patch.conditions) ? patch.conditions : []);
      }
      if (hasOwn(patch, "actions")) {
        target.actions = SF.util.deepClone(Array.isArray(patch.actions) ? patch.actions : []);
      }
    }, { source: "events", coalesceKey: opts.coalesceKey || null });
  }

  function removeEvent(id) {
    var project = getProject();
    if (!findEvent(project, id)) return false;
    SF.store.update("Delete event", function (draft) {
      draft.events = draft.events.filter(function (ev) {
        return ev && ev.id !== id;
      });
    }, { source: "events" });
    if (selectedEventId === id) selectedEventId = null;
    return true;
  }

  function duplicateEvent(id) {
    var project = getProject();
    var source = findEvent(project, id);
    if (!source) return null;
    var copy = SF.util.deepClone(source);
    var usedIds = {};
    function remember(value) {
      if (typeof value === "string" && value) usedIds[value] = true;
    }
    var existingEvents = project && Array.isArray(project.events) ? project.events : [];
    for (var ei = 0; ei < existingEvents.length; ei++) {
      var existing = existingEvents[ei];
      if (!existing) continue;
      remember(existing.id);
      var ec = Array.isArray(existing.conditions) ? existing.conditions : [];
      for (var cj = 0; cj < ec.length; cj++) {
        if (ec[cj]) remember(ec[cj].id);
      }
      var ea = Array.isArray(existing.actions) ? existing.actions : [];
      for (var aj = 0; aj < ea.length; aj++) {
        if (ea[aj]) remember(ea[aj].id);
      }
    }
    function freshId(prefix) {
      var next;
      do {
        next = SF.util.uid(prefix);
      } while (usedIds[next]);
      usedIds[next] = true;
      return next;
    }
    copy.id = freshId("evt");
    var copyConditions = Array.isArray(copy.conditions) ? copy.conditions : [];
    for (var ci = 0; ci < copyConditions.length; ci++) {
      if (copyConditions[ci] && typeof copyConditions[ci] === "object") {
        copyConditions[ci].id = freshId("cnd");
      }
    }
    var copyActions = Array.isArray(copy.actions) ? copy.actions : [];
    for (var ai = 0; ai < copyActions.length; ai++) {
      if (copyActions[ai] && typeof copyActions[ai] === "object") {
        copyActions[ai].id = freshId("act");
      }
    }
    var baseName = typeof copy.name === "string" && copy.name ? copy.name : "Event";
    copy.name = (baseName.length > 75 ? baseName.slice(0, 75) : baseName) + " copy";
    var prevSelected = selectedEventId;
    selectedEventId = copy.id;
    try {
      SF.store.update("Duplicate event", function (draft) {
        var idx = -1;
        for (var i = 0; i < draft.events.length; i++) {
          if (draft.events[i] && draft.events[i].id === id) {
            idx = i;
            break;
          }
        }
        if (idx < 0) draft.events.push(SF.util.deepClone(copy));
        else draft.events.splice(idx + 1, 0, SF.util.deepClone(copy));
      }, { source: "events" });
    } catch (err) {
      selectedEventId = prevSelected;
      throw err;
    }
    return SF.util.deepClone(copy);
  }

  /* ---------------------------- Editor helpers ---------------------------- */

  function captureFocus() {
    if (!listEl || !editorEl) return null;
    var active = document.activeElement;
    if (!active || (!listEl.contains(active) && !editorEl.contains(active))) return null;
    var key = active.getAttribute && active.getAttribute("data-focus-key");
    if (!key) return null;
    var info = { key: key, start: null, end: null };
    try {
      if (typeof active.selectionStart === "number") {
        info.start = active.selectionStart;
        info.end = active.selectionEnd;
      }
    } catch (err) {
      info.start = null;
      info.end = null;
    }
    return info;
  }

  function findFocusNode(key) {
    var roots = [listEl, editorEl];
    for (var r = 0; r < roots.length; r++) {
      var root = roots[r];
      if (!root) continue;
      var nodes = SF.util.$$("[data-focus-key]", root) || [];
      for (var i = 0; i < nodes.length; i++) {
        if (nodes[i].getAttribute("data-focus-key") === key) return nodes[i];
      }
    }
    return null;
  }

  function restoreFocus(info) {
    if (!info) return;
    var node = findFocusNode(info.key);
    if (!node) return;
    try {
      node.focus({ preventScroll: true });
    } catch (err) {
      try { node.focus(); } catch (err2) { return; }
    }
    if (info.start !== null) {
      try {
        if (typeof node.setSelectionRange === "function") node.setSelectionRange(info.start, info.end);
      } catch (err3) { /* number inputs do not support selection ranges */ }
    }
  }

  function focusKey(key) {
    var node = findFocusNode(key);
    if (!node) return;
    try { node.focus({ preventScroll: true }); } catch (err) { try { node.focus(); } catch (err2) {} }
  }

  function safeCommit(fn) {
    try {
      return fn();
    } catch (err) {
      toast(err && err.message ? err.message : "Update failed", "error");
      renderUI();
      return null;
    }
  }

  function itemOptions(project) {
    var out = [];
    var items = project && Array.isArray(project.items) ? project.items : [];
    for (var i = 0; i < items.length; i++) {
      if (!items[i]) continue;
      var name = items[i].name || "Layer";
      var label = name === items[i].id ? name : name + " (" + items[i].id + ")";
      out.push({ value: items[i].id, label: label });
    }
    return out;
  }

  function isItemSource(source) {
    return source === "itemText" || source === "itemVisible";
  }

  function defaultConditionKey(project, source, currentKey) {
    var key = typeof currentKey === "string" ? currentKey : "";
    if (isItemSource(source)) {
      if (key && itemExists(project, key)) return key;
      return defaultItemId(project, null);
    }
    var itemKey = Boolean(key) && (itemExists(project, key) || key.indexOf("itm_") === 0);
    if (!key || itemKey) return source === "payload" ? "user" : "counter";
    return key;
  }

  function itemExists(project, id) {
    var items = project && Array.isArray(project.items) ? project.items : [];
    for (var i = 0; i < items.length; i++) {
      if (items[i] && items[i].id === id) return true;
    }
    return false;
  }

  function makeItemSelect(project, value, attrs) {
    var options = itemOptions(project);
    var wanted = typeof value === "string" ? value : "";
    if (!options.length) {
      return makeSelect([{ value: "", label: "No layers available" }], "", attrs);
    }
    var found = false;
    for (var i = 0; i < options.length; i++) {
      if (options[i].value === wanted) {
        found = true;
        break;
      }
    }
    var finalOptions = [];
    if (!found) {
      finalOptions.push({ value: wanted, label: wanted ? "Missing item: " + wanted : "Select layer" });
    }
    for (var j = 0; j < options.length; j++) finalOptions.push(options[j]);
    return makeSelect(finalOptions, wanted, attrs);
  }

  function defaultItemId(project, prev) {
    var items = project && Array.isArray(project.items) ? project.items : [];
    if (prev && typeof prev.itemId === "string") {
      for (var i = 0; i < items.length; i++) {
        if (items[i] && items[i].id === prev.itemId) return prev.itemId;
      }
    }
    return items.length && items[0] ? items[0].id : "";
  }

  function needsItem(type) {
    return type === "setItem" || type === "animate" || type === "showFor";
  }

  function defaultActionForType(type, prev, project) {
    if (type === "setItem") {
      return { type: "setItem", itemId: defaultItemId(project, prev), prop: "visible", value: true };
    }
    if (type === "animate") {
      return { type: "animate", itemId: defaultItemId(project, prev), preset: "pulse", durationMs: 600 };
    }
    if (type === "showFor") {
      return { type: "showFor", itemId: defaultItemId(project, prev), durationMs: 3000 };
    }
    if (prev && prev.type === "setVar") {
      return {
        type: "setVar",
        name: typeof prev.name === "string" ? prev.name : "counter",
        op: prev.op || "set",
        value: typeof prev.value !== "undefined" ? prev.value : 0
      };
    }
    return { type: "setVar", name: "counter", op: "set", value: 0 };
  }

  function parseLooseValue(raw, original) {
    if (typeof raw === "boolean") return raw;
    if (typeof raw === "number") return Number.isFinite(raw) ? raw : original;
    var text = typeof raw === "string" ? raw : String(raw);
    if (typeof original === "boolean") {
      var lowered = text.trim().toLowerCase();
      return lowered === "true" || lowered === "1" || lowered === "on" || lowered === "yes" || lowered === "visible";
    }
    if (typeof original === "number") {
      var trimmed = text.trim();
      var parsed = Number(trimmed);
      if (trimmed !== "" && Number.isFinite(parsed)) return parsed;
      return text;
    }
    return text;
  }

  function validNumber(value, fallback) {
    return typeof value === "number" && Number.isFinite(value) ? value : fallback;
  }

  function parseBooleanValue(raw) {
    if (typeof raw === "boolean") return raw;
    var text = String(raw).trim().toLowerCase();
    return text === "true" || text === "1" || text === "on" || text === "yes" || text === "visible";
  }

  function parseDurationInput(target, isChange, fallback) {
    var raw = target.value;
    if (String(raw).trim() === "") return isChange ? fallback : null;
    var n = Number(raw);
    if (!Number.isFinite(n)) n = fallback;
    return Math.max(0, Math.round(n));
  }

  /* ---------------------------- Rendering ---------------------------- */

  function renderList(project, events) {
    listEl.textContent = "";
    if (!events.length) {
      listEl.appendChild(makeEl("div", "sf-empty", "No events yet. Use Event to add a trigger."));
      return;
    }
    var wrap = makeEl("div", "sf-list");
    for (var i = 0; i < events.length; i++) {
      var ev = events[i];
      if (!ev || typeof ev !== "object") continue;
      var isSelected = ev.id === selectedEventId;
      var row = makeEl("div", "sf-event-row" + (isSelected ? " is-selected" : ""));
      row.setAttribute("data-event-id", ev.id);

      var checkLabel = makeEl("label", "sf-check");
      var checkbox = document.createElement("input");
      checkbox.type = "checkbox";
      checkbox.checked = Boolean(ev.enabled);
      checkbox.setAttribute("data-ev-field", "enabled");
      checkbox.setAttribute("data-focus-key", "evt:" + ev.id + ":enabled");
      checkbox.setAttribute("aria-label", "Enable event " + (ev.name || "event"));
      checkLabel.appendChild(checkbox);
      row.appendChild(checkLabel);

      var nameInput = makeInput("text", typeof ev.name === "string" ? ev.name : "", {
        placeholder: "Event name",
        maxlength: "80",
        "aria-label": "Event name",
        "data-ev-field": "name",
        "data-focus-key": "evt:" + ev.id + ":name"
      });
      row.appendChild(nameInput);

      var buttons = makeEl("div", "sf-row");
      buttons.appendChild(makeButton("Edit", "small" + (isSelected ? " primary" : ""), {
        "data-event-action": "edit",
        "aria-label": "Edit event " + (ev.name || "event"),
        "aria-pressed": isSelected ? "true" : "false",
        "data-focus-key": "evt:" + ev.id + ":edit"
      }));
      buttons.appendChild(makeButton("Duplicate", "small", {
        "data-event-action": "duplicate",
        "aria-label": "Duplicate event " + (ev.name || "event"),
        "data-focus-key": "evt:" + ev.id + ":duplicate"
      }));
      buttons.appendChild(makeButton("Delete", "small danger", {
        "data-event-action": "delete",
        "aria-label": "Delete event " + (ev.name || "event"),
        "data-focus-key": "evt:" + ev.id + ":delete"
      }));
      row.appendChild(buttons);
      wrap.appendChild(row);
    }
    listEl.appendChild(wrap);
  }

  function renderTriggerSection(project, ev) {
    var section = makeEl("div", "sf-section");
    section.appendChild(makeEl("div", "sf-label", "Trigger"));
    var grid = makeEl("div", "sf-grid-2");
    var trigger = ev.trigger || {};
    var typeSelect = makeSelect(TRIGGER_OPTIONS, trigger.type || "follow", {
      "data-ev-scope": "trigger",
      "data-ev-field": "type",
      "aria-label": "Trigger type",
      "data-focus-key": "evt:" + ev.id + ":trigger:type"
    });
    grid.appendChild(makeField("Type", typeSelect));
    var minBitsInput = makeInput("number", validNumber(trigger.minBits, 1), {
      min: "1",
      step: "1",
      "data-ev-scope": "trigger",
      "data-ev-field": "minBits",
      "aria-label": "Minimum bits",
      "data-focus-key": "evt:" + ev.id + ":trigger:minBits"
    });
    grid.appendChild(makeField("Min bits", minBitsInput));
    section.appendChild(grid);
    return section;
  }

  function renderConditionRow(project, ev, cond, index) {
    var row = makeEl("div", "sf-condition-row");
    row.setAttribute("data-condition-index", String(index));
    var keyPrefix = "evt:" + ev.id + ":cond:" + index + ":";
    var source = cond.source || "variable";
    var sourceSelect = makeSelect(SOURCE_OPTIONS, source, {
      "data-ev-scope": "condition",
      "data-ev-index": String(index),
      "data-ev-field": "source",
      "aria-label": "Condition " + (index + 1) + " source",
      "data-focus-key": keyPrefix + "source"
    });
    row.appendChild(makeField("Source", sourceSelect));
    var keyAttrs = {
      "data-ev-scope": "condition",
      "data-ev-index": String(index),
      "data-ev-field": "key",
      "aria-label": "Condition " + (index + 1) + (isItemSource(source) ? " layer" : " key"),
      "data-focus-key": keyPrefix + "key"
    };
    var keyControl;
    if (isItemSource(source)) {
      var currentKey = typeof cond.key === "string" ? cond.key : "";
      if (currentKey && !itemExists(project, currentKey)) currentKey = "";
      keyControl = makeItemSelect(project, currentKey, keyAttrs);
      row.appendChild(makeField("Layer", keyControl));
    } else {
      keyControl = makeInput("text", typeof cond.key === "string" ? cond.key : (cond.key == null ? "" : String(cond.key)), Object.assign({
        placeholder: "Key"
      }, keyAttrs));
      row.appendChild(makeField("Key", keyControl));
    }
    var opSelect = makeSelect(OP_OPTIONS, cond.op || "eq", {
      "data-ev-scope": "condition",
      "data-ev-index": String(index),
      "data-ev-field": "op",
      "aria-label": "Condition " + (index + 1) + " operator",
      "data-focus-key": keyPrefix + "op"
    });
    row.appendChild(makeField("Test", opSelect));
    var valueInput = makeInput("text", cond.value == null ? "" : String(cond.value), {
      placeholder: "Value",
      "data-ev-scope": "condition",
      "data-ev-index": String(index),
      "data-ev-field": "value",
      "aria-label": "Condition " + (index + 1) + " value",
      "data-focus-key": keyPrefix + "value"
    });
    row.appendChild(makeField("Value", valueInput));
    row.appendChild(makeButton("Remove", "small danger", {
      "data-event-action": "remove-condition",
      "data-ev-index": String(index),
      "aria-label": "Remove condition " + (index + 1),
      "data-focus-key": keyPrefix + "remove"
    }));
    return row;
  }

  function renderConditionsSection(project, ev) {
    var section = makeEl("div", "sf-section");
    var head = makeEl("div", "sf-row");
    head.appendChild(makeEl("div", "sf-label", "Conditions"));
    head.appendChild(makeButton("+ Condition", "small", {
      "data-event-action": "add-condition",
      "aria-label": "Add condition",
      "data-focus-key": "evt:" + ev.id + ":add-condition"
    }));
    section.appendChild(head);
    var conds = Array.isArray(ev.conditions) ? ev.conditions : [];
    if (!conds.length) {
      section.appendChild(makeEl("div", "sf-hint", "No conditions — actions run whenever the trigger matches."));
    } else {
      for (var i = 0; i < conds.length; i++) {
        if (conds[i] && typeof conds[i] === "object") {
          section.appendChild(renderConditionRow(project, ev, conds[i], i));
        }
      }
    }
    return section;
  }

  function renderActionRow(project, ev, action, index) {
    var row = makeEl("div", "sf-action-row");
    row.setAttribute("data-action-index", String(index));
    var keyPrefix = "evt:" + ev.id + ":act:" + index + ":";
    var type = action.type || "setVar";
    var typeSelect = makeSelect(ACTION_TYPE_OPTIONS, type, {
      "data-ev-scope": "action",
      "data-ev-index": String(index),
      "data-ev-field": "type",
      "aria-label": "Action " + (index + 1) + " type",
      "data-focus-key": keyPrefix + "type"
    });
    row.appendChild(makeField("Type", typeSelect));

    var fieldAttrs = function (field, ariaLabel) {
      return {
        "data-ev-scope": "action",
        "data-ev-index": String(index),
        "data-ev-field": field,
        "aria-label": "Action " + (index + 1) + " " + ariaLabel,
        "data-focus-key": keyPrefix + field
      };
    };

    if (type === "setVar") {
      row.appendChild(makeField("Name", makeInput("text", typeof action.name === "string" ? action.name : "", Object.assign({
        placeholder: "Variable name"
      }, fieldAttrs("name", "variable name")))));
      row.appendChild(makeField("Operation", makeSelect(VAR_OP_OPTIONS, action.op || "set", fieldAttrs("op", "variable operation"))));
      row.appendChild(makeField("Value", makeInput("text", action.value == null ? "" : String(action.value), Object.assign({
        placeholder: "Value"
      }, fieldAttrs("value", "value")))));
    } else if (type === "setItem") {
      row.appendChild(makeField("Item", makeItemSelect(project, action.itemId || "", fieldAttrs("itemId", "item"))));
      row.appendChild(makeField("Property", makeSelect(SET_ITEM_PROP_OPTIONS, action.prop || "visible", fieldAttrs("prop", "item property"))));
      var prop = action.prop || "visible";
      var valueControl;
      if (prop === "visible") {
        var boolValue = action.value === false || action.value === 0 || action.value === "false" ? "false" : "true";
        valueControl = makeSelect(BOOL_OPTIONS, boolValue, fieldAttrs("value", "visibility value"));
      } else if (prop === "opacity") {
        valueControl = makeInput("number", validNumber(action.value, 1), Object.assign({
          min: "0",
          max: "1",
          step: "0.05"
        }, fieldAttrs("value", "opacity value")));
      } else {
        valueControl = makeInput("text", action.value == null ? "" : String(action.value), Object.assign({
          placeholder: "Text"
        }, fieldAttrs("value", "text value")));
      }
      row.appendChild(makeField("Value", valueControl));
    } else if (type === "animate") {
      row.appendChild(makeField("Item", makeItemSelect(project, action.itemId || "", fieldAttrs("itemId", "item"))));
      row.appendChild(makeField("Preset", makeSelect(PRESET_OPTIONS, action.preset || "pulse", fieldAttrs("preset", "animation preset"))));
      row.appendChild(makeField("Duration (ms)", makeInput("number", validNumber(action.durationMs, 600), Object.assign({
        min: "0",
        step: "50"
      }, fieldAttrs("durationMs", "animation duration in milliseconds")))));
    } else if (type === "showFor") {
      row.appendChild(makeField("Item", makeItemSelect(project, action.itemId || "", fieldAttrs("itemId", "item"))));
      row.appendChild(makeField("Duration (ms)", makeInput("number", validNumber(action.durationMs, 3000), Object.assign({
        min: "0",
        step: "50"
      }, fieldAttrs("durationMs", "show duration in milliseconds")))));
    }

    row.appendChild(makeButton("Remove", "small danger", {
      "data-event-action": "remove-action",
      "data-ev-index": String(index),
      "aria-label": "Remove action " + (index + 1),
      "data-focus-key": keyPrefix + "remove"
    }));
    return row;
  }

  function renderActionsSection(project, ev) {
    var section = makeEl("div", "sf-section");
    var head = makeEl("div", "sf-row");
    head.appendChild(makeEl("div", "sf-label", "Actions"));
    head.appendChild(makeButton("+ Action", "small", {
      "data-event-action": "add-action",
      "aria-label": "Add action",
      "data-focus-key": "evt:" + ev.id + ":add-action"
    }));
    section.appendChild(head);
    var actions = Array.isArray(ev.actions) ? ev.actions : [];
    if (!actions.length) {
      section.appendChild(makeEl("div", "sf-hint", "No actions — the event will only be recorded as fired."));
    } else {
      for (var i = 0; i < actions.length; i++) {
        if (actions[i] && typeof actions[i] === "object") {
          section.appendChild(renderActionRow(project, ev, actions[i], i));
        }
      }
    }
    return section;
  }

  function renderEditor(project) {
    editorEl.textContent = "";
    var ev = selectedEventId ? findEvent(project, selectedEventId) : null;
    if (!ev) {
      editorEl.appendChild(makeEl("div", "sf-empty", "Select or add an event to edit its trigger, conditions, and actions."));
      return;
    }
    editorEl.appendChild(renderTriggerSection(project, ev));
    editorEl.appendChild(renderConditionsSection(project, ev));
    editorEl.appendChild(renderActionsSection(project, ev));
  }

  function renderUI() {
    if (!initialized || !listEl || !editorEl) return;
    var focusInfo = captureFocus();
    var project = getProject() || { events: [], items: [] };
    var events = Array.isArray(project.events) ? project.events : [];
    if (!selectedEventId || !findEvent(project, selectedEventId)) {
      selectedEventId = events.length && events[0] ? events[0].id : null;
    }
    renderList(project, events);
    renderEditor(project);
    restoreFocus(focusInfo);
  }

  /* ---------------------------- Event handlers ---------------------------- */

  function enhanceToolbar() {
    if (!toolbarEl) return;
    if (!SF.util.$(".sf-event-sim-user", toolbarEl)) {
      var userLabel = makeEl("label", "sf-field inline");
      userLabel.appendChild(document.createTextNode("User "));
      var userInput = makeInput("text", "Viewer", {
        "aria-label": "Simulated user",
        placeholder: "Viewer",
        maxlength: "64",
        size: "8",
        autocomplete: "off",
        spellcheck: "false"
      });
      userInput.className = "sf-input sf-event-sim-user";
      userInput.style.width = "84px";
      userInput.style.maxWidth = "96px";
      userInput.style.minWidth = "0";
      userLabel.appendChild(userInput);
      toolbarEl.appendChild(userLabel);
    }
    if (!SF.util.$(".sf-event-reset", toolbarEl)) {
      toolbarEl.appendChild(makeButton("Reset", "small sf-event-reset", {
        "aria-label": "Reset simulation state"
      }));
    }
    if (!SF.util.$(".sf-event-feedback", toolbarEl)) {
      var output = document.createElement("output");
      output.className = "sf-hint sf-event-feedback";
      output.setAttribute("aria-live", "polite");
      output.textContent = feedbackText;
      feedbackEl = output;
      toolbarEl.appendChild(output);
    } else {
      feedbackEl = SF.util.$(".sf-event-feedback", toolbarEl);
    }
    var simButtons = SF.util.$$("[data-sf-sim]", toolbarEl) || [];
    for (var i = 0; i < simButtons.length; i++) simButtons[i].setAttribute("type", "button");
  }

  function getRowEventId(node) {
    var row = closestEl(node, ".sf-event-row");
    if (!row || !listEl || !listEl.contains(row)) return null;
    return row.getAttribute("data-event-id");
  }

  function bindToolbar() {
    if (!toolbarEl) return;
    toolbarEl.addEventListener("click", function (event) {
      var target = event.target;
      var simButton = closestEl(target, "[data-sf-sim]");
      if (simButton && toolbarEl.contains(simButton)) {
        event.preventDefault();
        try {
          simulate(simButton.getAttribute("data-sf-sim"), {});
        } catch (err) {
          toast(err && err.message ? err.message : "Simulation failed", "error");
        }
        return;
      }
      if (closestEl(target, "#sf-event-add")) {
        event.preventDefault();
        safeCommit(function () {
          var created = createEvent();
          if (created && created.id) {
            focusKey("evt:" + created.id + ":name");
          }
        });
        return;
      }
      if (closestEl(target, ".sf-event-reset")) {
        event.preventDefault();
        reset();
        updateFeedback("Runtime reset");
        toast("Simulation reset", "info");
      }
    });
  }

  function bindList() {
    if (!listEl) return;
    listEl.addEventListener("click", function (event) {
      var button = closestEl(event.target, "[data-event-action]");
      if (!button || !listEl.contains(button)) return;
      var id = getRowEventId(button);
      if (!id) return;
      var action = button.getAttribute("data-event-action");
      event.preventDefault();
      if (action === "edit") {
        selectedEventId = id;
        renderUI();
      } else if (action === "duplicate") {
        safeCommit(function () { duplicateEvent(id); });
      } else if (action === "delete") {
        safeCommit(function () { removeEvent(id); });
      }
    });

    function handleNameOrToggle(target, isChange) {
      if (!target || !listEl.contains(target)) return;
      var field = target.getAttribute("data-ev-field");
      if (field !== "name" && field !== "enabled") return;
      var id = getRowEventId(target);
      if (!id) return;
      var project = getProject();
      var ev = findEvent(project, id);
      if (!ev) return;
      if (field === "enabled") {
        if (isChange) {
          safeCommit(function () {
            updateEvent(id, { enabled: Boolean(target.checked) }, {
              coalesceKey: "events:" + id + ":enabled",
              label: "Toggle event"
            });
          });
        }
        return;
      }
      var nextName = target.value;
      if (nextName === (typeof ev.name === "string" ? ev.name : "")) return;
      safeCommit(function () {
        updateEvent(id, { name: nextName }, {
          coalesceKey: "events:" + id + ":name",
          label: "Update event name"
        });
      });
    }

    listEl.addEventListener("input", function (event) {
      var target = event.target;
      if (!target || target.tagName === "SELECT") return;
      handleNameOrToggle(target, false);
    });
    listEl.addEventListener("change", function (event) {
      var target = event.target;
      if (!target) return;
      if (target.getAttribute("data-ev-field") === "enabled") handleNameOrToggle(target, true);
      else if (target.getAttribute("data-ev-field") === "name") handleNameOrToggle(target, false);
    });
  }

  function commitEvent(id, patch, key, label) {
    updateEvent(id, patch, { coalesceKey: key || null, label: label || "Update event" });
  }

  function bindEditor() {
    if (!editorEl) return;

    function handleAddRemove(action, id, indexAttr) {
      var project = getProject();
      var ev = findEvent(project, id);
      if (!ev) return;
      if (action === "add-condition") {
        var conditions = Array.isArray(ev.conditions) ? SF.util.deepClone(ev.conditions) : [];
        conditions.push({ source: "variable", key: "counter", op: "exists", value: "" });
        safeCommit(function () {
          commitEvent(id, { conditions: conditions }, null, "Add condition");
          focusKey("evt:" + id + ":cond:" + (conditions.length - 1) + ":key");
        });
      } else if (action === "remove-condition") {
        var ci = Number(indexAttr);
        if (!Number.isInteger(ci)) return;
        var nextConds = Array.isArray(ev.conditions) ? SF.util.deepClone(ev.conditions) : [];
        nextConds.splice(ci, 1);
        safeCommit(function () {
          commitEvent(id, { conditions: nextConds }, null, "Remove condition");
        });
      } else if (action === "add-action") {
        var actions = Array.isArray(ev.actions) ? SF.util.deepClone(ev.actions) : [];
        actions.push(defaultActionForType("setVar", null, project));
        safeCommit(function () {
          commitEvent(id, { actions: actions }, null, "Add action");
          focusKey("evt:" + id + ":act:" + (actions.length - 1) + ":name");
        });
      } else if (action === "remove-action") {
        var ai = Number(indexAttr);
        if (!Number.isInteger(ai)) return;
        var nextActions = Array.isArray(ev.actions) ? SF.util.deepClone(ev.actions) : [];
        nextActions.splice(ai, 1);
        safeCommit(function () {
          commitEvent(id, { actions: nextActions }, null, "Remove action");
        });
      }
    }

    editorEl.addEventListener("click", function (event) {
      var button = closestEl(event.target, "[data-event-action]");
      if (!button || !editorEl.contains(button)) return;
      var action = button.getAttribute("data-event-action");
      if (action !== "add-condition" && action !== "remove-condition" && action !== "add-action" && action !== "remove-action") return;
      event.preventDefault();
      handleAddRemove(action, selectedEventId, button.getAttribute("data-ev-index"));
    });

    function handleField(target, isChange) {
      if (!target || !editorEl.contains(target)) return;
      var scope = target.getAttribute("data-ev-scope");
      var field = target.getAttribute("data-ev-field");
      if (!scope || !field) return;
      var indexAttr = target.getAttribute("data-ev-index");
      var project = getProject();
      var id = selectedEventId;
      var ev = findEvent(project, id);
      if (!ev) return;

      if (scope === "trigger") {
        var trigger = ev.trigger || {};
        if (field === "type") {
          if (!isChange) return;
          var newType = target.value;
          if (newType === trigger.type) return;
          safeCommit(function () {
            commitEvent(id, { trigger: { type: newType } }, "events:" + id + ":trigger:type", "Update event trigger");
          });
        } else if (field === "minBits") {
          var rawBits = target.value;
          if (!isChange && String(rawBits).trim() === "") return;
          var bitsNum = Number(rawBits);
          if (!Number.isFinite(bitsNum)) {
            if (!isChange) return;
            bitsNum = validNumber(trigger.minBits, 1);
          }
          bitsNum = Math.max(1, Math.floor(bitsNum));
          if (bitsNum === validNumber(trigger.minBits, 1)) {
            if (isChange) target.value = String(validNumber(trigger.minBits, 1));
            return;
          }
          safeCommit(function () {
            commitEvent(id, { trigger: { minBits: bitsNum } }, "events:" + id + ":trigger:minBits", "Update event trigger");
          });
        }
        return;
      }

      if (scope === "condition") {
        var ci = Number(indexAttr);
        if (!Number.isInteger(ci)) return;
        var conds = Array.isArray(ev.conditions) ? SF.util.deepClone(ev.conditions) : [];
        var cond = conds[ci];
        if (!cond) return;
        var nextValue;
        if (field === "source") {
          if (!isChange || target.value === cond.source) return;
          cond.source = target.value;
          cond.key = defaultConditionKey(project, cond.source, cond.key);
        } else if (field === "op") {
          if (!isChange || target.value === cond.op) return;
          cond.op = target.value;
        } else if (field === "key") {
          if (isItemSource(cond.source)) {
            if (!isChange) return;
            nextValue = target.value;
            if (nextValue !== "" && !itemExists(project, nextValue)) {
              toast("Choose an existing layer for this condition.", "error");
              renderUI();
              return;
            }
            if (nextValue === cond.key) return;
            cond.key = nextValue;
          } else {
            nextValue = target.value;
            if (nextValue === cond.key) return;
            cond.key = nextValue;
          }
        } else if (field === "value") {
          nextValue = parseLooseValue(target.value, cond.value);
          if (nextValue === cond.value) return;
          cond.value = nextValue;
        } else {
          return;
        }
        safeCommit(function () {
          commitEvent(id, { conditions: conds }, "events:" + id + ":cond:" + ci + ":" + field, "Update condition");
        });
        return;
      }

      if (scope === "action") {
        var ai = Number(indexAttr);
        if (!Number.isInteger(ai)) return;
        var actions = Array.isArray(ev.actions) ? SF.util.deepClone(ev.actions) : [];
        var action = actions[ai];
        if (!action) return;
        var type = action.type;

        if (field === "type") {
          if (!isChange) return;
          var chosen = target.value;
          if (chosen === type) return;
          if (needsItem(chosen) && !defaultItemId(project, action)) {
            toast("Add an item before choosing this action type.", "error");
            renderUI();
            return;
          }
          var replacement = defaultActionForType(chosen, action, project);
          actions[ai] = replacement;
          safeCommit(function () {
            commitEvent(id, { actions: actions }, "events:" + id + ":act:" + ai + ":type", "Update action");
          });
          return;
        }

        if (field === "itemId") {
          if (!isChange) return;
          if (!itemExists(project, target.value)) {
            toast("Choose an existing item for this action.", "error");
            renderUI();
            return;
          }
          if (target.value === action.itemId) return;
          action.itemId = target.value;
        } else if (type === "setVar") {
          if (field === "name") {
            var nextName = target.value;
            if (nextName === action.name) return;
            action.name = nextName;
          } else if (field === "op") {
            if (!isChange || target.value === action.op) return;
            action.op = target.value;
          } else if (field === "value") {
            var nextVarValue = parseLooseValue(target.value, action.value);
            if (nextVarValue === action.value) return;
            action.value = nextVarValue;
          } else {
            return;
          }
        } else if (type === "setItem") {
          if (field === "prop") {
            if (!isChange || target.value === action.prop) return;
            var newProp = target.value;
            if (newProp === "text") {
              action.value = typeof action.value === "string" ? action.value : "";
            } else if (newProp === "opacity") {
              var oldNum = Number(action.value);
              action.value = Number.isFinite(oldNum) ? Math.min(1, Math.max(0, oldNum)) : 1;
            } else {
              action.value = true;
            }
            action.prop = newProp;
          } else if (field === "value") {
            if (action.prop === "visible") {
              if (!isChange) return;
              var nextBool = parseBooleanValue(target.value);
              if (nextBool === action.value) return;
              action.value = nextBool;
            } else if (action.prop === "opacity") {
              var rawOpacity = target.value;
              var opacityNum;
              if (String(rawOpacity).trim() === "") {
                if (!isChange) return;
                opacityNum = validNumber(action.value, 1);
              } else {
                opacityNum = Number(rawOpacity);
                if (!Number.isFinite(opacityNum)) {
                  if (!isChange) return;
                  opacityNum = validNumber(action.value, 1);
                }
              }
              opacityNum = Math.min(1, Math.max(0, opacityNum));
              if (opacityNum === action.value) {
                if (isChange) target.value = String(validNumber(action.value, 1));
                return;
              }
              action.value = opacityNum;
            } else {
              var nextText = target.value;
              if (nextText === action.value) return;
              action.value = nextText;
            }
          } else {
            return;
          }
        } else if (type === "animate") {
          if (field === "preset") {
            if (!isChange || target.value === action.preset) return;
            action.preset = target.value;
          } else if (field === "durationMs") {
            var nextAnimDur = parseDurationInput(target, isChange, validNumber(action.durationMs, 600));
            if (nextAnimDur === null) return;
            if (nextAnimDur === action.durationMs) return;
            action.durationMs = nextAnimDur;
          } else {
            return;
          }
        } else if (type === "showFor") {
          if (field === "durationMs") {
            var nextShowDur = parseDurationInput(target, isChange, validNumber(action.durationMs, 3000));
            if (nextShowDur === null) return;
            if (nextShowDur === action.durationMs) return;
            action.durationMs = nextShowDur;
          } else {
            return;
          }
        } else {
          return;
        }

        safeCommit(function () {
          commitEvent(id, { actions: actions }, "events:" + id + ":act:" + ai + ":" + field, "Update action");
        });
      }
    }

    editorEl.addEventListener("input", function (event) {
      var target = event.target;
      if (!target || target.tagName === "SELECT") return;
      handleField(target, false);
    });
    editorEl.addEventListener("change", function (event) {
      var target = event.target;
      if (!target) return;
      handleField(target, true);
    });
  }

  function bindBus() {
    if (!SF.bus || typeof SF.bus.on !== "function") return;
    SF.bus.on("project:change", function (detail) {
      if (detail && (detail.reason === "replace" || detail.reason === "undo" || detail.reason === "redo")) {
        reset();
      }
      if (initialized) renderUI();
    });
    SF.bus.on("time:change", function () {
      if (!initialized) return;
      if (state && hasPending(state)) scheduleSettle();
    });
  }

  function init() {
    if (initialized) return;
    toolbarEl = SF.util.$("#sf-events-toolbar");
    listEl = SF.util.$("#sf-event-list");
    editorEl = SF.util.$("#sf-event-editor");
    enhanceToolbar();
    bindToolbar();
    bindList();
    bindEditor();
    bindBus();
    initialized = true;
    var project = getProject();
    var events = project && Array.isArray(project.events) ? project.events : [];
    if (!selectedEventId && events.length && events[0]) selectedEventId = events[0].id;
    reset();
    updateFeedback("Ready");
    renderUI();
  }

  SF.events = {
    getState: getState,
    reset: reset,
    advance: advanceTime,
    simulate: simulate,
    triggerEvent: triggerEvent,
    createEvent: createEvent,
    updateEvent: updateEvent,
    removeEvent: removeEvent,
    duplicateEvent: duplicateEvent
  };

  SF.modules.events = { init: init };
})();
