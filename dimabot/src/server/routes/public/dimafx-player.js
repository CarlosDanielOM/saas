/* DimaFX player: stable receipts preserve the actual outcome across reconnects. */
(() => {
  const channelID = window.location.pathname.split('/')[3];
  const storageKey = `dimafx-playback:${channelID}`;
  const container = document.getElementById('dimafx-player');
  const active = new Map();
  let completed;
  try { completed = JSON.parse(localStorage.getItem(storageKey) || '{}'); } catch { completed = {}; }
  if (!completed || typeof completed !== 'object' || Array.isArray(completed)) completed = {};
  const receiptAt = receipt => (receipt && typeof receipt === 'object' ? receipt.at : receipt);
  const socket = io(`/overlays/dimafx/${channelID}`, {
    auth: { token: new URLSearchParams(window.location.search).get('token') },
    reconnection: true, reconnectionDelay: 1000, reconnectionDelayMax: 5000,
  });
  const acknowledge = (triggerID, status = 'completed') => socket.emit('dimafx-ended', { triggerID, status });
  // Copy chooser (media-sources.js): best copy first, steps down on errors. It sets the element's src only once its
  // /sources lookup answered, so nothing here calls play() on it: the element autoplays. Without the script, the plain
  // link plays at once. Either way `cancel()` drops every listener and timer before the element is torn down.
  const playMedia = (media, url, mediaType, handlers) => {
    if (window.DimaMediaSources) return window.DimaMediaSources.play(media, url, { mediaType, ...handlers });
    const startedEvent = mediaType.startsWith('image') ? 'load' : 'playing';
    let settled = false;
    const onStarted = () => { if (!settled && handlers.onStarted) handlers.onStarted(url); };
    const cancel = () => {
      if (settled) return;
      settled = true;
      media.removeEventListener('error', onError);
      media.removeEventListener(startedEvent, onStarted);
    };
    function onError() {
      if (settled) return;
      cancel();
      handlers.onFailed();
    }
    media.addEventListener('error', onError);
    media.addEventListener(startedEvent, onStarted, { once: true });
    media.src = url;
    if (!mediaType.startsWith('image')) {
      const started = media.play();
      if (started && typeof started.catch === 'function') started.catch(onError);
    }
    return { cancel };
  };
  // `captions: true` tells the server this page shows the viewer's name with viewer text (it needs the player box).
  socket.on('connect', () => { socket.emit('dimafx-ready', { captions: Boolean(container) }); });
  socket.on('dimafx-stop', data => active.get(data?.triggerID)?.(data?.reason === 'removed_by_broadcaster' ? 'skipped' : 'failed'));
  socket.on('dimafx-play', data => {
    const { triggerID, url, mediaType, volume, durationMs, timeoutMs } = data || {};
    if (typeof triggerID !== 'string' || typeof url !== 'string' || typeof mediaType !== 'string') return;
    if (completed[triggerID]) { acknowledge(triggerID, completed[triggerID].status || 'completed'); return; }
    if (active.has(triggerID)) return;
    const type = mediaType.split('/')[0];
    if (!['audio', 'video', 'image'].includes(type) || !container) { acknowledge(triggerID, 'failed'); return; }
    const media = document.createElement(type === 'image' ? 'img' : type);
    // Viewer text never plays without the viewer's Twitch name: the caption is on screen before the media starts.
    let caption = null;
    if (data.viewer) {
      const { name, text } = data.viewer;
      if (typeof name !== 'string' || !name.trim() || typeof text !== 'string') { acknowledge(triggerID, 'failed'); return; }
      caption = document.createElement('div');
      caption.textContent = `${name}: “${text}”`;
      caption.setAttribute('role', 'status');
      Object.assign(caption.style, { position: 'fixed', bottom: '5%', left: '50%', transform: 'translateX(-50%)', maxWidth: '90vw', padding: '12px 20px', borderRadius: '8px', background: 'rgba(0,0,0,.9)', color: '#fff', font: '600 24px/1.4 system-ui,sans-serif', textAlign: 'center', overflowWrap: 'anywhere', whiteSpace: 'pre-wrap', zIndex: '9999' });
      container.appendChild(caption);
    }
    let finished = false, timer, watchdog, playback = null;
    const done = (status = 'completed') => {
      if (finished) return;
      finished = true;
      clearTimeout(timer); clearTimeout(watchdog);
      // The copy chooser (or the plain fallback) lets go first, so dropping the file below can't make it load another
      // copy or report an error. Then stop actual audio/video before acknowledging and allowing another job.
      if (playback) playback.cancel();
      if (type !== 'image') media.pause();
      media.removeAttribute('src');
      if (type !== 'image') media.load();
      media.remove(); if (caption) caption.remove(); active.delete(triggerID);
      completed[triggerID] = { at: Date.now(), status };
      // The server persists terminal jobs indefinitely. A week of browser
      // receipts additionally covers a crash before it persisted the last ack.
      for (const [id, receipt] of Object.entries(completed)) if (!(receiptAt(receipt) >= Date.now() - 7 * 86400000)) delete completed[id];
      try { localStorage.setItem(storageKey, JSON.stringify(completed)); } catch { /* In-memory dedup still survives a socket reconnect. */ }
      acknowledge(triggerID, status);
    };
    active.set(triggerID, done);
    // Just before the server's own deadline (it includes the start allowance): stop and report, never play on.
    watchdog = setTimeout(() => done('failed'), Number.isFinite(timeoutMs) && timeoutMs > 0 ? Math.max(1, timeoutMs - 100) : 120000);
    if (type !== 'image') {
      media.autoplay = true;
      media.playsInline = true;
      media.volume = Number.isFinite(volume) ? Math.max(0, Math.min(1, volume / 100)) : 1;
      media.addEventListener('ended', () => done(), { once: true });
    }
    // How the showing went (media-sources.js onEnd), once when it ends: the copy that played, its start time, stalls
    // and dropped frames; never a URL.
    const onEnd = (summary) => {
      const report = window.DimaMediaSources && window.DimaMediaSources.copyReport ? window.DimaMediaSources.copyReport(summary, { triggerID }) : null;
      if (report && socket.connected) socket.emit('media-played', report);
    };
    container.appendChild(media);
    // Acknowledged after a normal end, the last candidate's failure or the watchdog. A picture shows for the item's
    // duration (5 s without one) from the moment one loads.
    playback = playMedia(media, url, mediaType, {
      onFailed: () => done('failed'),
      onEnd,
      onStarted: type === 'image'
        ? () => { if (!finished) timer = setTimeout(() => done(), Number.isFinite(durationMs) && durationMs > 0 ? durationMs : 5000); }
        : undefined,
    });
  });
})();
