/* DimaFX's own player. Future global-overlay embedding uses this same protocol. */
(() => {
  const channelID = window.location.pathname.split('/')[3];
  const storageKey = `dimafx-playback:${channelID}`;
  const active = new Map();
  let completed;
  try { completed = JSON.parse(localStorage.getItem(storageKey) || '{}'); }
  catch { completed = {}; }
  if (!completed || typeof completed !== 'object' || Array.isArray(completed)) completed = {};
  const socket = io(`/overlays/dimafx/${channelID}`, {
    auth: { token: new URLSearchParams(window.location.search).get('token') },
    reconnection: true, reconnectionDelay: 1000, reconnectionDelayMax: 5000,
  });
  const acknowledge = triggerID => socket.emit('dimafx-ended', { triggerID });
  // Copy chooser (media-sources.js): best copy first, steps down on errors. Without it, the plain link as before.
  const playMedia = (media, url, mediaType, handlers) => {
    if (window.DimaMediaSources) return window.DimaMediaSources.play(media, url, { mediaType, ...handlers });
    media.addEventListener('error', handlers.onFailed, { once: true });
    if (handlers.onStarted) media.addEventListener(mediaType.startsWith('image') ? 'load' : 'loadeddata', () => handlers.onStarted(url), { once: true });
    media.src = url;
    return { cancel() {} };
  };
  socket.on('connect', () => { socket.emit('dimafx-ready'); });
  socket.on('dimafx-play', data => {
    const { triggerID, url, mediaType, volume } = data || {};
    if (typeof triggerID !== 'string' || typeof url !== 'string' || typeof mediaType !== 'string') return;
    if (completed[triggerID]) { acknowledge(triggerID); return; }
    if (active.has(triggerID)) return;
    const type = mediaType.split('/')[0];
    if (!['audio', 'video', 'image'].includes(type)) return;
    const media = document.createElement(type === 'image' ? 'img' : type);
    active.set(triggerID, media);
    let finished = false;
    let playback = null;
    const done = () => {
      if (finished) return;
      finished = true;
      // Stops the copy chooser's start/stall timers and listeners before the element goes.
      if (playback) playback.cancel();
      completed[triggerID] = Date.now();
      // The server persists terminal jobs indefinitely. A week of browser
      // receipts additionally covers a crash before it persisted the last ack.
      for (const [id, at] of Object.entries(completed)) if (at < Date.now() - 7 * 86400000) delete completed[id];
      try { localStorage.setItem(storageKey, JSON.stringify(completed)); } catch { /* In-memory dedup still survives a socket reconnect. */ }
      active.delete(triggerID);
      media.remove();
      acknowledge(triggerID);
    };
    if (type !== 'image') {
      media.autoplay = true;
      media.playsInline = true;
      media.volume = Number.isFinite(volume) ? Math.max(0, Math.min(1, volume / 100)) : 1;
      media.addEventListener('ended', done, { once: true });
    }
    // How the showing went (media-sources.js onEnd), once when it ends: the copy that played, its start time, stalls
    // and dropped frames; never a URL.
    const onEnd = (summary) => {
      const report = window.DimaMediaSources && window.DimaMediaSources.copyReport ? window.DimaMediaSources.copyReport(summary, { triggerID }) : null;
      if (report && socket.connected) socket.emit('media-played', report);
    };
    // Acknowledged only after a normal end or the last candidate's failure; an image's 5 s start when one loads.
    playback = playMedia(media, url, mediaType, {
      onFailed: done,
      onEnd,
      onStarted: type === 'image' ? () => setTimeout(done, 5000) : undefined,
    });
    document.getElementById('dimafx-player').appendChild(media);
  });
})();
