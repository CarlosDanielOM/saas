// D1 is served only to Local Test. Observe the SDK boundary, never serialize
// arbitrary messages, callback data, user identifiers or error text into a trace.
(() => {
  "use strict";
  const ui = window.probeView;
  const sdk = window.Twitch?.ext;
  const query = new URLSearchParams(location.search);
  const mobile = location.pathname === "/mobile.html";
  const spanish = /^es([-_]|$)/i.test(query.get("language") || query.get("locale") || navigator.language);
  const say = (en, es) => spanish ? es : en;
  const share = document.getElementById("share");
  const catalog = document.getElementById("catalog");
  const bits = document.getElementById("bits");
  const run = Array.from(crypto.getRandomValues(new Uint8Array(6)), n => n.toString(16).padStart(2, "0")).join("");
  const started = performance.now();
  const elapsed = (then = started) => Math.min(3600000, Math.max(0, Math.round(performance.now() - then)));
  const pending = [];
  let auth, confirmed = false, allowed = false, seq = 0, generation = 0, sending = false, flushTimer, failures = 0;
  let offer, productOK = false, productRead = 0, checkout, shareAt, linked = false, seenCatalog;
  let shareTimer, bitsTimer, attempt = 0;
  const status = (key, en, es = en) => ui.status(key, say(en, es));
  const notice = (en, es) => ui.notice(say(en, es));
  const focus = () => ({ visible: !document.hidden, focused: document.hasFocus() });
  const click = e => ({ ...focus(), trusted: e.isTrusted, active: !!navigator.userActivation?.isActive,
    everActive: !!navigator.userActivation?.hasBeenActive, pointer: e.detail > 0 });
  function fault(err) {
    return { denied: err?.name === "NotAllowedError" || err?.name === "SecurityError",
      unsupported: err?.name === "NotSupportedError", timeout: err?.name === "TimeoutError",
      network: err?.name === "TypeError" || !navigator.onLine };
  }
  function record(event, info = {}) {
    const row = { seq: ++seq, ms: elapsed(), event, info };
    ui.log(row.ms, event, Object.entries(info).map(([k,v]) => k+"="+v).join(" "));
    if (pending.length >= 96) pending.shift();
    pending.push(row);
    schedule();
  }
  function schedule() {
    if (!auth || sending || flushTimer || !pending.length || failures >= 4) return;
    flushTimer = setTimeout(flush, failures ? 1500 * failures : 190);
  }
  async function api(path, body, session = auth) {
    const options = { method: body ? "POST" : "GET", headers: { Authorization: "Bearer "+session.token },
      cache: "no-store", credentials: "omit", redirect: "error", signal: typeof AbortSignal.timeout === "function" ? AbortSignal.timeout(9000) : undefined };
    if (body) Object.assign(options, { body: JSON.stringify(body), keepalive: path === "/diagnostic",
      headers: { ...options.headers, "Content-Type": "application/json" } });
    const res = await fetch("/v1"+path, options);
    if (res.status === 204) return { status: 204 };
    const envelope = await res.json().catch(() => null);
    return { status: res.status, data: res.ok && envelope?.error === false ? envelope.data : null };
  }
  async function flush() {
    clearTimeout(flushTimer);
    flushTimer = null;
    if (!auth || sending || !pending.length || failures >= 4) return;
    sending = true;
    const session = auth;
    const batch = pending.splice(0, 12);
    try {
      const result = await api("/diagnostic", { run, batch }, session);
      if (result.status === 400) {
        status("telemetry","Batch rejected","Lote rechazado");
        return;
      }
      if (session !== auth) {
        if (result.status !== 204 && session.channelId === auth.channelId && session.userId === auth.userId) pending.unshift(...batch);
        return;
      }
      if (result.status !== 204) {
        if (result.status === 403 || result.status === 401) {
          allowed = false;
          controls();
          failures = 4;
          notice("Test access unavailable. Check your account and channel.", "Revisa tu cuenta y el canal de prueba.");
        }
        throw new Error();
      }
      failures = 0;
      status("telemetry", "Sent #"+batch.at(-1).seq, "Enviado #"+batch.at(-1).seq);
      if (!allowed) {
        if (generation === 1 && shareAt == null) {
          if (linked) notice("ID already shared. Check products next.", "ID ya compartida. Verifica los productos.");
          else notice("Ready. Try Share Twitch ID first.", "Listo. Prueba compartir tu ID de Twitch.");
        }
        allowed = true;
        controls();
        void loadOffer(session);

      }
    } catch {
      if (session.channelId !== auth.channelId || session.userId !== auth.userId) return;
      pending.unshift(...batch);
      pending.length = Math.min(96, pending.length);
      failures++;
      status("telemetry", "Local only", "Solo local");
    } finally { sending = false; schedule(); }
  }
  let lastEnabled;
  const enabled = () => sdk?.features?.isBitsEnabled === true;
  function controls() {
    if (auth && productOK) status("catalog", enabled() ? "bits25 OK · Bits on" : "bits25 OK · Bits off", enabled() ? "bits25 OK · Bits activos" : "bits25 OK · Bits desactivados");
    share.disabled = !auth || typeof sdk?.actions?.requestIdShare !== "function";
    catalog.disabled = !auth || typeof sdk?.bits?.getProducts !== "function";
    bits.disabled = !(allowed && !confirmed && productOK && offer && enabled() && !checkout &&
      typeof sdk?.bits?.useBits === "function" && typeof sdk.bits.onTransactionComplete === "function");
  }
  function features() {
    lastEnabled = enabled();
    record("features", { enabled: enabled(), linked: !!sdk.viewer?.isLinked, viewerId: !!sdk.viewer?.id });
    controls();
  }
  function checkCatalog() {
    if (catalog.disabled) return;
    const call = ++productRead;
    const then = performance.now();
    status("catalog","Checking…","Verificando…");
    const timer = setTimeout(() => {
      if (call !== productRead) return;
      record("catalog.silent", { delay: elapsed(then) });
      status("catalog","No response","Sin respuesta");
    }, 8000);
    function failed(err) {
      clearTimeout(timer);
      if (call !== productRead) return;
      productOK = false;
      controls();
      record("catalog.error", fault(err));
      status("catalog","Unavailable","No disponible");
    }
    try {
      const promise = sdk.bits.getProducts();
      record("catalog.called", { repeated: promise != null && seenCatalog === promise });
      seenCatalog = promise;
      Promise.resolve(promise).then(list => {
        clearTimeout(timer);
        if (call !== productRead) return;
        const products = Array.isArray(list) ? list : [];
        const p = products.find(p => p?.sku === "bits25");
        const amount = Number(p?.cost?.amount);
        const currency = String(p?.cost?.type).toLowerCase() === "bits";
        const development = String(p?.inDevelopment).toLowerCase() === "true";
        productOK = currency && amount === 25 && !development;
        record("catalog.result", { count: Math.min(1000, products.length), available: !!p, currency, development, devReported:p?.inDevelopment !== undefined,
          matched: productOK, amount: Number.isInteger(amount) && amount >= 0 && amount <= 10000 ? amount : 0,
          enabled: enabled(), delay: elapsed(then) });
        status("catalog", productOK ? products.length+" · bits25 OK" : "bits25 unavailable",
          productOK ? products.length+" · bits25 OK" : "bits25 no disponible");
        controls();
      }, failed);
    } catch (e) { failed(e); }
  }
  async function loadOffer(session) {
    const then = performance.now();
    const prefix = "/channels/"+encodeURIComponent(session.channelId);
    const result = await api(prefix+"/items", null, session).catch(() => ({ status: 0 }));
    if (auth !== session) return;
    const items = Array.isArray(result.data) ? result.data : [];
    offer = items.find(row => row.sku === "bits25" && Number(row.bitsPrice) === 25 &&
      row.category !== "tts" && row.isEnabled !== false && row.id);
    record("items", { status: result.status, available: !!offer, count: Math.min(items.length,1000), delay: elapsed(then) });
    status("item", offer ? String(offer.name).slice(0,80) : "No 25 Bits item", offer ? String(offer.name).slice(0,80) : "Sin alerta de 25 Bits");
    controls();
    const result2 = await api(prefix+"/overlay-status", null, session).catch(() => ({status:0}));
    if (session === auth) record("overlay", {status: result2.status, connected: !!result2.data?.connected});
  }
  async function identity(session) {
    const then = performance.now();
    const requestedAt = shareAt;
    const result = await api("/me", null, session).catch(() => ({status:0}));
    if (session !== auth) return;
    linked = result.data?.identityShared === true;
    record("identity", {status: result.status, linked: !!sdk.viewer?.isLinked, serverLinked: linked, delay: elapsed(then)});
    status("identity", !result.data ? "Unknown" : linked ? "Shared" : "Not shared",
      !result.data ? "Desconocido" : linked ? "Compartida" : "Sin compartir");
    if (shareAt != null && shareAt === requestedAt && result.data) {
      record(linked ? "share.granted" : "share.unchanged", { delay: elapsed(shareAt) });
      clearTimeout(shareTimer);
      shareAt = null;
      if (linked) notice("Twitch ID shared.", "ID de Twitch compartida.");
      else notice("Twitch refreshed access without sharing an ID.", "Twitch actualizó el acceso sin compartir la ID.");
    }
  }
  function authorize(next) {
    const sameViewer = !!auth && auth.userId === next.userId;
    const sameChannel = !!auth && auth.channelId === next.channelId;
    const tokenChanged = !!auth && next.token !== auth.token;
    if (auth && (!sameViewer || !sameChannel)) {
      pending.length = 0;
      clearTimeout(shareTimer); clearTimeout(bitsTimer);
      shareAt = checkout = null;
    }
    auth = next;
    linked = productOK = allowed = false;
    offer = null;
    failures = 0;
    generation++;
    const role = ["viewer","moderator","broadcaster","staff"].indexOf(sdk.viewer?.role)+1;
    status("auth", "OK · "+(["unknown","viewer","moderator","broadcaster","staff"][role]));
    status("identity","Checking…","Verificando…");
    record("authorized", { role, sameChannel, sameViewer, tokenChanged, linked: !!sdk.viewer?.isLinked,
      opaque: !!next.userId, signedIn: String(next.userId).startsWith("U"), version: generation });
    features();
    checkCatalog();
    void identity(next);
    if (next.userId?.startsWith("U")) void resume();
  }
  // These calls stay in the original click task. No awaits, debounces or automatic replays.
  share.addEventListener("click", e => {
    record("share.tap", { ...click(e), linked: !!sdk.viewer?.isLinked, serverLinked:linked });
    if (linked) {
      notice("Your ID is already shared. Twitch may skip this prompt.", "Tu ID ya está compartida. Es posible que Twitch no muestre la solicitud.");
      // Test the same direct SDK action, without reporting an existing grant as new.
      try { sdk.actions.requestIdShare(); record("share.called", {linked:true}); }
      catch (err) { record("share.throw", fault(err)); }
      return;
    }
    shareAt = performance.now();
    clearTimeout(shareTimer);
    shareTimer = setTimeout(() => {
      if (shareAt == null) return;
      record("share.silent", { ...focus(), delay: elapsed(shareAt), linked: !!sdk.viewer?.isLinked });
      notice("No new ID grant. Check Twitch permissions.", "Sin permiso nuevo. Revisa los permisos en Twitch.");
      shareAt = null;
    }, 8000);
    try { sdk.actions.requestIdShare(); record("share.called"); }
    catch (err) { clearTimeout(shareTimer); shareAt = null; record("share.throw", fault(err)); }
  });
  catalog.addEventListener("click", e => {
    record("catalog.tap", click(e)); features(); checkCatalog();
    if (allowed) void loadOffer(auth);
  });
  bits.addEventListener("click", e => {
    if (bits.disabled || !e.isTrusted) return;
    const now = performance.now();
    record("bits.tap", { ...click(e), attempt: ++attempt, linked, enabled: enabled() });
    checkout = { then: now, item: offer, channel: auth.channelId, viewer: auth.userId };
    controls();
    bitsTimer = setTimeout(() => {
      if (!checkout) return;
      record("bits.silent", { ...focus(), delay: elapsed(now) });
      notice("No reply. Check Twitch before retrying.", "Sin respuesta. Revisa Twitch antes de volver a intentar.");
    }, 15000);
    try {
      sdk.bits.useBits("bits25");
      record("bits.called");
    } catch (err) {
      clearTimeout(bitsTimer); checkout = null; controls(); record("bits.throw", fault(err));
    }
  });

  // A tester is told to cancel. If they actually confirm, keep the same recovery
  // format as the storefront and submit only through normal verified fulfillment.
  // This storage is separate from the report and is never exported in a trace.
  const key = "dimafx-pending-bits";
  const memory = new Map(), busy = new Set(), completed = new Set();
  function buyerOf(receipt) {
    // Used only for matching local retries. The server verifies identity and payment.
    try {
      const payload = JSON.parse(atob(receipt.split(".")[1].replace(/-/g,"+").replace(/_/g,"/")));
      const data = typeof payload.data === "string" ? JSON.parse(payload.data) : payload.data;
      return String(data.userId ?? data.userID ?? "");
    } catch { return ""; }
  }
  const id = row => row.body.transactionID || row.body.transactionReceipt;
  function stored() {
    try {
      const rows = JSON.parse(localStorage.getItem(key) || "[]");
      if (Array.isArray(rows)) return rows;
    } catch { /* WebViews can disable storage. */ }
    return [];
  }
  function persist(entry, finished) {
    const rows = stored().filter(row => row?.body && id(row) !== id(entry));
    if (finished) { memory.delete(id(entry)); completed.add(id(entry)); }
    else { memory.set(id(entry), entry); rows.push(entry); }
    try { localStorage.setItem(key, JSON.stringify(rows)); }
    catch { record("receipt.storage", { available:false }); }
  }
  let retry, retryCount = 0;
  async function resume() {
    if (!auth) return;
    for (const row of stored()) {
      if (row?.diagnostic === 1 && row.body?.transactionReceipt && Date.now()-row.at < 2592000000) memory.set(id(row), row);
    }
    for (const row of memory.values()) {
      const k = id(row);
      if (busy.has(k) || !row.viewer || row.viewer !== auth.userId || row.channelID !== auth.channelId) continue;
      if (row.notBefore > Date.now()) {
        setTimeout(resume, row.notBefore - Date.now() + 50);
        continue;
      }
      busy.add(k);
      const then = performance.now();
      const session = auth;
      const result = await api("/channels/"+encodeURIComponent(row.channelID)+"/items/"+encodeURIComponent(row.itemID)+"/purchase",
        row.body, session).catch(() => ({status:0}));
      busy.delete(k);
      const ok = result.status === 200 && !!result.data;
      const terminal = ok || (result.status >= 400 && result.status < 500 && ![401,408,425,429].includes(result.status));
      if (terminal) persist(row,true);
      else {
        clearTimeout(retry);
        retry = setTimeout(resume, [1500,4000,10000][retryCount++] ?? 20000);
      }
      if (auth.userId === row.viewer && auth.channelId === row.channelID) {
        record(ok ? "receipt.result" : "receipt.error", { status: result.status, delay: elapsed(then), success:ok, pending:!terminal,
          madeGood:!!result.data?.madeGood, blocked:!!result.data?.blocked, queued:!!result.data?.queued });
        if (!terminal) {
          notice("Still confirming with Twitch. Leave this open.", "Esperando a Twitch. Deja esta ventana abierta.");
          continue;
        }
        notice(ok ? "Confirmation handled. Check your activity." : "Check your Bits history. Do not retry checkout.",
          ok ? "Confirmación procesada. Revisa tu actividad." : "Revisa tu historial de Bits. No repitas la operación.");
      }
    }
  }
  function complete(tx) {
    const own = (tx?.initiator || "current_user") === "current_user";
    const receipt = tx?.transactionReceipt;
    const matched = !!checkout && own && checkout.viewer === auth?.userId && checkout.channel === auth?.channelId &&
      (!tx?.product?.sku || tx.product.sku === "bits25");
    record("bits.complete", { own, matched, pending: !!checkout, development: String(tx?.product?.inDevelopment).toLowerCase() === "true", receipt: !!receipt, delay: checkout ? elapsed(checkout.then) : 0 });
    if (!own || !auth?.userId || !receipt || typeof receipt !== "string") {
      record("receipt.ignored");
      return;
    }
    const transactionID = String(tx.transactionID || tx.transactionId || "");
    const k = transactionID || receipt;
    if (completed.has(k) || memory.has(k) || stored().some(row => row?.body && id(row) === k)) return;
    const entry = { diagnostic:1, at:Date.now(), channelID:auth.channelId, viewer:auth.userId,
      itemID:matched ? String(checkout.item.id) : "unmatched", name:"DimaFX", action:"use_now", session:run,
      buyer:buyerOf(receipt), body:{ sku:String(tx.product?.sku || "bits25"), transactionID, transactionReceipt:receipt, action:"use_now" } };
    // A copy in another tab may know the intended item. Give it time to process
    // this receipt first, just as the normal storefront does.
    if (!matched) entry.notBefore = Date.now()+60000;
    else {
      confirmed = true;
      checkout = null;
      clearTimeout(bitsTimer);
    }
    persist(entry, false);
    record("receipt.pending");
    void resume();
    // One confirmed action per page. Never repeat a paid confirmation automatically.
    controls();
  }
  // Inspect only parent message types and a few outcome bits. Neither SDK tokens
  // nor untrusted payloads, descriptions, URLs or names enter the event stream.
  const hostEvents = new Map([
    ["twitch-ext-bootstrap","host.bootstrap"], ["twitch-ext-auth","host.auth"],
    ["twitch-ext-viewer-update","host.identity"], ["twitch-ext-use-bits-complete","host.bits"],
    ["twitch-ext-bits-products","host.products"], ["twitch-ext-error","host.error"],
    ["twitch-ext-bits-transaction-complete","host.transaction"], ["twitch-ext-reload","host.reload"],
    ["twitch-ext-visibility-changed","host.visibility"],
  ]);
  let unknown = 0;
  window.addEventListener("message", e => {
    if (e.source && e.source !== window.parent && e.source !== window) return;
    let message = e.data;
    const encoded = typeof message === "string";
    if (encoded) {
      if (message.length > 32768 || !message.startsWith("{")) return;
      try { message = JSON.parse(message); } catch { return; }
    }
    if (!message || typeof message.action !== "string") return;
    const event = hostEvents.get(message.action);
    if (!event) {
      if (message.action !== "twitch-ext-context" && unknown++ < 3) record("host.other");
      return;
    }
    const info = { parent:e.source === window.parent, self:e.source === window, native:!e.source, encoded, supervisor:e.origin === "https://supervisor.ext-twitch.tv",
      twitchParent:/^https:\/\/([a-z0-9-]+\.)*twitch\.tv$/.test(e.origin) };
    if (event === "host.bits") {
      for (const k of ["didConfirm","didUseBits"]) if (typeof message[k] === "boolean") info[k] = message[k];
      if (checkout) info.delay = elapsed(checkout.then);
    }
    record(event, info);
  }, true);
  let resized;
  const size = () => ({width:Math.min(innerWidth,10000), height:Math.min(innerHeight,10000)});
  window.addEventListener("resize", () => {
    clearTimeout(resized);
    resized = setTimeout(() => record("resize",size()),250);
  });
  for (const type of ["focus","blur","online","offline","pageshow","pagehide"]) {
    window.addEventListener(type, e => {
      record(type, { ...focus(), persisted:!!e.persisted });
      if (type === "pagehide") void flush();
      if (type === "online") { failures = 0; schedule(); void resume(); }
    });
  }
  document.addEventListener("visibilitychange", () => {
    record(document.hidden ? "hidden" : "visible", focus());
    if (document.hidden) void flush();
  });
  window.addEventListener("error", e => record("script.error", fault(e.error)));
  window.addEventListener("unhandledrejection", e => record("rejection", fault(e.reason)));
  document.addEventListener("securitypolicyviolation", e => record("csp", {phase:["script","connect","style","img","frame"].indexOf(e.effectiveDirective.split("-")[0])+1}));
  const ua = navigator.userAgent;
  let storage = false;
  try { localStorage.setItem("d1-check","1"); localStorage.removeItem("d1-check"); storage = true; } catch {}
  status("run",run);
  status("platform",(mobile ? "mobile" : "panel")+" · "+(/Android/.test(ua) ? "Android" : /iPhone|iPad/.test(ua) ? "iOS" : "web"));
  record("boot",{ ...size(), ...focus(), mobile, panel:query.get("anchor")==="panel", viewer:query.get("mode")==="viewer", hostMobile:query.get("platform") === "mobile", test:query.get("state")==="testing", embedded:window.top!==window,
    secure:window.isSecureContext, online:navigator.onLine, storage, cookies:navigator.cookieEnabled });
  record("environment", { android:/Android/.test(ua), ios:/iPhone|iPad/.test(ua), webview:/\bwv\b/.test(ua),
    os:Number(ua.match(/(?:Android |OS )(\d{1,3})/)?.[1] || 0), chrome:Number(ua.match(/Chrome\/(\d{1,3})/)?.[1] || 0),
    touch:Math.min(50,navigator.maxTouchPoints || 0) });
  record("helper",{ helper:!!sdk, share:!!sdk?.actions?.requestIdShare, bits:!!sdk?.bits?.useBits,
    catalog:!!sdk?.bits?.getProducts, complete:!!sdk?.bits?.onTransactionComplete, cancel:!!sdk?.bits?.onTransactionCancelled });
  if (!sdk?.onAuthorized) {
    status("auth","Helper missing","Sin helper");
    return;
  }
  let prevTheme;
  sdk.onContext?.(ctx => {
    if (enabled() !== lastEnabled) features();
    if (ctx?.theme && ctx.theme !== prevTheme) {
      prevTheme = ctx.theme;
      ui.theme(ctx.theme);
      record("context",{dark:ctx.theme === "dark", enabled:enabled()});
    }
  });
  sdk.onVisibilityChanged?.(visible => record("visibility",{visible:!!visible}));
  sdk.onError?.(e => {
    record("sdk.error", { ...fault(e), pending:!!checkout, delay:checkout ? elapsed(checkout.then) : 0 });
    notice("Twitch reported an error.", "Twitch informó de un error.");
  });
  sdk.features?.onChanged?.(features);
  sdk.bits?.onTransactionCancelled?.(() => {
    const delay = checkout ? elapsed(checkout.then) : 0;
    record("bits.cancel", { delay, pending:!!checkout, ...focus() });
    clearTimeout(bitsTimer);
    checkout = null;
    controls();
    notice("Twitch returned cancellation ("+delay+" ms).", "Twitch canceló la solicitud ("+delay+" ms).");
  });
  sdk.bits?.onTransactionComplete?.(complete);
  sdk.onAuthorized(authorize);
  setTimeout(() => {
    if (!auth) {
      record("host.timeout");
      status("auth","No Twitch session","Sin sesión de Twitch");
    }
  },8000);
})();
