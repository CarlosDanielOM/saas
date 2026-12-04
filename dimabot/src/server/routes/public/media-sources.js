/*
 * Picks the copy of a trigger media file a player should load (MEDIA_OPTIMIZE.md → Players).
 * Plain browser script, no build step, served by the API at /overlays/media-sources.js; defines window.DimaMediaSources.
 * Used by trigger.html and dimafx-player.js. Only exact `<api origin>/media/<24 hex>` links are looked up; audio and
 * every other link play exactly as given.
 */
(function (root) {
  'use strict';

  var MEDIA_PATH = /^\/media\/[0-9a-f]{24}$/i;
  var KINDS = ['vp9', 'hevc', 'h264', 'webp', 'original'];
  var CAPABILITY_BUDGET_MS = 300;
  var SOURCES_TIMEOUT_MS = 1500;
  var CODECS = {
    vp9: 'video/webm; codecs="vp09.00.40.08"',
    hevc: 'video/mp4; codecs="hvc1.1.6.L120.90"'
  };
  var NO_HARDWARE = { vp9: false, hevc: false };

  function originOf(value) {
    try { return new URL(value).origin; } catch (e) { return null; }
  }

  // The configured API origin, plus the origin this script came from (the API serves it, also on local/test servers).
  var apiOrigins = ['https://api.domdimabot.com'];
  var scriptOrigin = root.document && root.document.currentScript ? originOf(root.document.currentScript.src) : null;
  if (scriptOrigin && scriptOrigin !== 'null' && apiOrigins.indexOf(scriptOrigin) < 0) apiOrigins.push(scriptOrigin);

  /** `{ sourcesUrl, fragment }` for an exact API `/media/<id>` link (query kept, fragment set aside), else null. */
  function parseMediaUrl(rawUrl) {
    if (typeof rawUrl !== 'string' || !rawUrl) return null;
    var url;
    try { url = new URL(rawUrl); } catch (e) { return null; }
    if (url.username || url.password || apiOrigins.indexOf(url.origin) < 0 || !MEDIA_PATH.test(url.pathname)) return null;
    var fragment = url.hash;
    var sources = new URL(url.href);
    sources.pathname = url.pathname + '/sources';
    sources.hash = '';
    return { sourcesUrl: sources.href, fragment: fragment };
  }

  /**
   * Distinct candidate URLs, best first: VP9/HEVC only when hardware-decoded (an alpha asset keeps VP9), the original
   * last. A list without the original ends with the plain link; an unusable list is just the plain link.
   */
  function pickCandidates(payload, caps, plainUrl, fragment) {
    var data = payload && typeof payload === 'object' ? payload.data : null;
    var list = data && Array.isArray(data.sources) ? data.sources : [];
    var alpha = !!(data && data.alpha === true);
    var hardware = caps || NO_HARDWARE;
    var out = [];
    var hasOriginal = false;
    for (var i = 0; i < list.length; i += 1) {
      var source = list[i];
      if (!source || typeof source !== 'object' || typeof source.url !== 'string' || KINDS.indexOf(source.kind) < 0) continue;
      if (source.kind === 'vp9' && !hardware.vp9 && !alpha) continue;
      if (source.kind === 'hevc' && !hardware.hevc) continue;
      var href;
      try {
        var url = new URL(source.url);
        if (url.protocol !== 'https:' && url.protocol !== 'http:') continue;
        if (fragment && !url.hash) url.hash = fragment;
        href = url.href;
      } catch (e) { continue; }
      if (out.indexOf(href) >= 0) continue;
      out.push(href);
      if (source.kind === 'original') hasOriginal = true;
    }
    if (!hasOriginal && out.indexOf(plainUrl) < 0) out.push(plainUrl);
    return out;
  }

  var capabilityPromise = null;

  /** Hardware decode of VP9/HEVC, checked once per page; absent, rejected or slower than 300 ms = none. */
  function capabilities() {
    if (capabilityPromise) return capabilityPromise;
    var media = root.navigator && root.navigator.mediaCapabilities;
    if (!media || typeof media.decodingInfo !== 'function') {
      capabilityPromise = Promise.resolve(NO_HARDWARE);
      return capabilityPromise;
    }
    var check = function (contentType) {
      try {
        return Promise.resolve(media.decodingInfo({
          type: 'file',
          video: { contentType: contentType, width: 1920, height: 1080, bitrate: 4e6, framerate: 30 }
        })).then(function (info) { return !!(info && info.supported && info.powerEfficient); }, function () { return false; });
      } catch (e) {
        return Promise.resolve(false);
      }
    };
    var checks = Promise.all([check(CODECS.vp9), check(CODECS.hevc)]).then(function (found) {
      return { vp9: found[0], hevc: found[1] };
    });
    var budget = new Promise(function (resolve) { setTimeout(function () { resolve(NO_HARDWARE); }, CAPABILITY_BUDGET_MS); });
    capabilityPromise = Promise.race([checks, budget]);
    return capabilityPromise;
  }

  /** The `/sources` body, or null on any failure or after 1.5 s. */
  function fetchSources(sourcesUrl) {
    if (typeof root.fetch !== 'function') return Promise.resolve(null);
    var controller = typeof root.AbortController === 'function' ? new root.AbortController() : null;
    var timer;
    var timeout = new Promise(function (resolve) {
      timer = setTimeout(function () {
        if (controller) controller.abort();
        resolve(null);
      }, SOURCES_TIMEOUT_MS);
    });
    var init = { cache: 'no-store', credentials: 'omit' };
    if (controller) init.signal = controller.signal;
    var request;
    try {
      request = Promise.resolve(root.fetch(sourcesUrl, init))
        .then(function (response) { return response && response.ok ? response.json() : null; })
        .then(function (body) { return body && body.data && Array.isArray(body.data.sources) ? body : null; })
        .catch(function () { return null; });
    } catch (e) {
      request = Promise.resolve(null);
    }
    return Promise.race([request, timeout]).then(function (result) {
      clearTimeout(timer);
      return result;
    });
  }

  /** Candidate URLs for one playback. Never rejects; falls back to `[url]`. */
  function resolveCandidates(url, mediaType) {
    if (typeof mediaType === 'string' && mediaType.toLowerCase().indexOf('audio') === 0) return Promise.resolve([url]);
    var target = parseMediaUrl(url);
    if (!target) return Promise.resolve([url]);
    return Promise.all([capabilities(), fetchSources(target.sourcesUrl)]).then(function (results) {
      return results[1] ? pickCandidates(results[1], results[0], url, target.fragment) : [url];
    }, function () { return [url]; });
  }

  /**
   * Plays `url` in `element`, one attempt state per call: each distinct candidate is tried once, errors before the last
   * candidate are swallowed, `onFailed` runs once after the last one fails, and `onStarted(url)` runs once when a
   * candidate first loads (images: `load`; video/audio: `loadeddata`). A candidate that already loaded is never
   * restarted from zero: a later error is the final failure. Returns `{ cancel() }` for teardown.
   */
  function play(element, url, options) {
    var opts = options || {};
    var isImage = typeof opts.mediaType === 'string' && opts.mediaType.toLowerCase().indexOf('image') === 0;
    var loadedEvent = isImage ? 'load' : 'loadeddata';
    var candidates = null;
    var index = -1;
    var started = false;
    var settled = false;

    function cleanup() {
      element.removeEventListener('error', onError);
      element.removeEventListener(loadedEvent, onLoaded);
    }
    function fail() {
      if (settled) return;
      settled = true;
      cleanup();
      if (typeof opts.onFailed === 'function') opts.onFailed();
    }
    function next() {
      index += 1;
      if (index >= candidates.length) { fail(); return; }
      element.src = candidates[index];
    }
    function onError() {
      if (settled || !candidates) return;
      if (started) { fail(); return; }
      next();
    }
    function onLoaded() {
      if (settled || started || !candidates) return;
      started = true;
      if (typeof opts.onStarted === 'function') opts.onStarted(candidates[index]);
    }

    element.addEventListener('error', onError);
    element.addEventListener(loadedEvent, onLoaded);
    resolveCandidates(url, opts.mediaType).then(function (list) {
      if (settled) return;
      candidates = list && list.length ? list : [url];
      next();
    });
    return {
      cancel: function () {
        settled = true;
        cleanup();
      }
    };
  }

  root.DimaMediaSources = {
    capabilities: capabilities,
    parseMediaUrl: parseMediaUrl,
    pickCandidates: pickCandidates,
    resolveCandidates: resolveCandidates,
    play: play
  };

  // Start the capability check at page load so the first play rarely waits for it.
  if (root.document) capabilities();
})(typeof window !== 'undefined' ? window : globalThis);
