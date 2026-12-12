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
  // Start budget, counted from the start of the /sources lookup (same numbers and rules as
  // src/media_optimize/player_budget.ts and dimasite's overlays/media-sources.ts; see startDeadline).
  var START_BUDGET_MS = 8000;
  var ORIGINAL_RESERVE_MS = 2500;
  var STALL_MS = 3500;
  var MIN_CANDIDATE_MS = 750;
  // A stuck copy holding at least this much ahead of its playhead (seconds) waits for its decoder, not its download.
  var STUCK_AHEAD_S = 0.5;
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

  /** The asset id (24 hex, lower case) of an exact API `/media/<id>` link, else null. Never a URL. */
  function assetIdOf(rawUrl) {
    if (parseMediaUrl(rawUrl) === null) return null;
    return new URL(rawUrl).pathname.split('/')[2].toLowerCase();
  }

  /**
   * Distinct candidates `{ url, kind }`, best first: VP9/HEVC only when hardware-decoded (an alpha asset keeps VP9; each
   * of its candidates carries `alpha: true`), the original last. A list without the original ends with the plain link
   * (kind null: it redirects to a copy the page can't name); an unusable list is just the plain link.
   */
  function pickSources(payload, caps, plainUrl, fragment) {
    var data = payload && typeof payload === 'object' ? payload.data : null;
    var list = data && Array.isArray(data.sources) ? data.sources : [];
    var alpha = !!(data && data.alpha === true);
    var hardware = caps || NO_HARDWARE;
    var out = [];
    var seen = [];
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
      if (seen.indexOf(href) >= 0) continue;
      seen.push(href);
      out.push(alpha ? { url: href, kind: source.kind, alpha: true } : { url: href, kind: source.kind });
      if (source.kind === 'original') hasOriginal = true;
    }
    if (!hasOriginal && seen.indexOf(plainUrl) < 0) out.push(alpha ? { url: plainUrl, kind: null, alpha: true } : { url: plainUrl, kind: null });
    return out;
  }

  /** The URLs of pickSources, in the same order. */
  function pickCandidates(payload, caps, plainUrl, fragment) {
    return pickSources(payload, caps, plainUrl, fragment).map(function (source) { return source.url; });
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
    // The same per-format checks as the reports' hardwareDecode (one browser question per format and page); an
    // unknown answer (rejected, slow) counts as no hardware decode here.
    var checks = Promise.all([hardwareDecode('vp9'), hardwareDecode('hevc')]).then(function (found) {
      return { vp9: found[0] === true, hevc: found[1] === true };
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
    var init = { cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer' };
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

  /**
   * Whether a playback asks `/sources`: an exact API `/media/<id>` link that is not audio. Only those run under the start
   * budget (also when the lookup then fails and only the plain link is left); audio, TTS, clips and any other link play
   * as given with no deadline. The DimaFX queue uses the same rule (src/media_optimize/player_budget.ts
   * goesThroughSources; a unit test checks both agree).
   */
  function usesSources(url, mediaType) {
    if (typeof mediaType === 'string' && mediaType.toLowerCase().indexOf('audio') === 0) return false;
    return parseMediaUrl(url) !== null;
  }

  /**
   * Candidates `{ url, kind }` for one playback. Never rejects; falls back to `[{ url, kind: null }]` (no lookup, or it
   * failed: the page can't tell which copy the plain link redirects to).
   */
  function resolveSources(url, mediaType) {
    var plainOnly = [{ url: url, kind: null }];
    if (!usesSources(url, mediaType)) return Promise.resolve(plainOnly);
    var target = parseMediaUrl(url);
    return Promise.all([capabilities(), fetchSources(target.sourcesUrl)]).then(function (results) {
      return results[1] ? pickSources(results[1], results[0], url, target.fragment) : plainOnly;
    }, function () { return plainOnly; });
  }

  /** Candidate URLs for one playback. Never rejects; falls back to `[url]`. */
  function resolveCandidates(url, mediaType) {
    return resolveSources(url, mediaType).then(function (list) {
      return list.map(function (source) { return source.url; });
    });
  }

  function monotonicNow() {
    var perf = root.performance;
    return perf && typeof perf.now === 'function' ? perf.now() : Date.now();
  }

  /**
   * The one hard start deadline (ms) of candidate `index` of `count`, `elapsed` ms into the start budget (same formula as
   * dimasite's startDeadline). A copy before the original gets min(STALL_MS, (START_BUDGET_MS - ORIGINAL_RESERVE_MS -
   * elapsed) / the copies left including it); the original, always last, gets max(ORIGINAL_RESERVE_MS,
   * START_BUDGET_MS - elapsed). Progress events never move a deadline.
   */
  function startDeadline(index, count, elapsed) {
    if (index >= count - 1) return Math.max(ORIGINAL_RESERVE_MS, START_BUDGET_MS - elapsed);
    return Math.max(0, Math.min(STALL_MS, (START_BUDGET_MS - ORIGINAL_RESERVE_MS - elapsed) / (count - 1 - index)));
  }

  /**
   * `url` starting at `seconds` (a `#t=` fragment, millisecond precision); a fragment's end time is kept while it is
   * still ahead. Same as dimasite's withStartTime.
   */
  function withStartTime(url, seconds) {
    if (!Number.isFinite(seconds) || seconds <= 0) return url;
    var at = url.indexOf('#');
    var base = at < 0 ? url : url.slice(0, at);
    var match = /(?:^|&)t=[\d.]*,(\d+(?:\.\d+)?)(?:$|&)/.exec(at < 0 ? '' : url.slice(at + 1));
    var start = Math.round(seconds * 1000) / 1000;
    var end = match ? Number(match[1]) : NaN;
    return base + '#t=' + start + (end > start ? ',' + end : '');
  }

  /** Seconds buffered from the playhead on (0 when the playhead's range is missing or unknown). */
  function bufferedAhead(element) {
    var ranges = element && element.buffered;
    var time = element && element.currentTime;
    if (!ranges || typeof time !== 'number' || !Number.isFinite(time)) return 0;
    for (var i = 0; i < ranges.length; i += 1) {
      if (ranges.start(i) <= time + 0.05 && time < ranges.end(i)) return ranges.end(i) - time;
    }
    return 0;
  }

  /** Whether the page is hidden (an OBS source out of view, a background tab): media is throttled, so no stall counts. */
  function pageHidden() {
    return !!(root.document && root.document.hidden === true);
  }

  /**
   * Tells one copy's real stalls apart, same rules as dimasite's StallTracker: a stall begins with a `waiting` after the
   * copy played (`playing`) while the page is visible and no seek runs (`seeking` … `seeked`: a loop's wrap or a resume
   * at a position fire `waiting` too); it ends with `playing`, a pause, an end, `emptied`, a seek, `hide` (the page hid)
   * or `reset` (another copy). `on.begin`/`on.end` follow it. While it lasts, `on.stuck` runs when no media bytes
   * arrived (`progress`) for STALL_MS: the download stopped. One that still moves, however slowly, never counts.
   */
  function createStallTracker(on) {
    var played = false;
    var seeking = false;
    var stalled = false;
    var timer = null;
    function close() {
      if (timer !== null) { clearTimeout(timer); timer = null; }
      if (!stalled) return;
      stalled = false;
      if (on.end) on.end();
    }
    function arm() {
      if (timer !== null) clearTimeout(timer);
      timer = setTimeout(function () { timer = null; if (stalled && on.stuck) on.stuck(); }, STALL_MS);
    }
    return {
      event: function (type, hidden) {
        if (type === 'waiting') {
          if (!played || seeking || stalled || (hidden === undefined ? pageHidden() : hidden)) return;
          stalled = true;
          if (on.begin) on.begin();
          arm();
        } else if (type === 'progress') {
          if (stalled) arm();
        } else if (type === 'seeked') {
          seeking = false;
        } else if (type === 'playing' || type === 'seeking' || type === 'pause' || type === 'ended' || type === 'emptied') {
          if (type === 'playing') played = true;
          if (type === 'seeking') seeking = true;
          else if (type !== 'pause' && type !== 'ended') seeking = false;
          close();
        }
      },
      hide: close,
      reset: function () { close(); played = false; seeking = false; }
    };
  }

  /**
   * Stops `element` for good: pause, drop the file (src removed, load() so the browser abandons the request) and, unless
   * another candidate follows on this element, drop autoplay, so a file that finishes loading late can never start (or
   * play sound) after the player moved on, failed or was torn down. Pictures only lose their src.
   */
  function stopElement(element, keepAutoplay) {
    var isMedia = typeof element.pause === 'function';
    if (isMedia) {
      try { element.pause(); } catch (e) { /* stopping must never throw */ }
      if (!keepAutoplay) {
        element.autoplay = false;
        element.removeAttribute('autoplay');
      }
    }
    element.removeAttribute('src');
    if (isMedia && typeof element.load === 'function') {
      try { element.load(); } catch (e) { /* idem */ }
    }
  }

  /**
   * The measurements of one showing (MEDIA_OPTIMIZE.md → Copy reports), same rules as dimasite's ShowingMeter:
   * `startMs` from the ask (the play request) to the first start, `stepDowns` copies given up, `stalls` = `waiting` after
   * the start (a second `waiting` before `playing` is the same stall), `stallMs` from each `waiting` to the next
   * `playing` or `stop` (an open stall counts until the end), `durationMs` from the start to the end. A step-down from a
   * playing copy closes its stall; the replacement's start switches `kind`/`hw` (started returns the copy's number for
   * `hardware`) and keeps the first start time. `quality` adds one copy's frames (read before its element is reset);
   * `finish` adds the last one's and returns the summary once, then null.
   */
  function createMeter(now) {
    var clock = typeof now === 'function' ? now : monotonicNow;
    var createdAt = clock();
    var askedAt = createdAt;
    var readyAt = null;
    var startedAt = null;
    var kind = null;
    var stepDowns = 0;
    var stalls = 0;
    var stallMs = 0;
    var stalledAt = null;
    var hw = null;
    var copy = 0;
    var switching = false;
    var frames = null;
    var dropped = null;
    var done = false;
    var whole = function (value) { return Math.max(0, Math.round(value)); };
    function closeStall() { if (stalledAt === null || done) return; stallMs += clock() - stalledAt; stalledAt = null; }
    function addQuality(sample) {
      if (done || !sample || !Number.isFinite(sample.frames)) return;
      var count = whole(sample.frames);
      frames = (frames || 0) + count;
      dropped = (dropped || 0) + (Number.isFinite(sample.dropped) ? Math.min(count, whole(sample.dropped)) : 0);
    }
    return {
      ask: function () { if (startedAt === null) askedAt = clock(); },
      ready: function () { if (readyAt === null && !done) readyAt = clock(); },
      stepDown: function () {
        if (done) return;
        stepDowns += 1;
        if (startedAt !== null) { closeStall(); switching = true; }
      },
      started: function (startedKind) {
        if (done || (startedAt !== null && !switching)) return 0;
        if (startedAt === null) { startedAt = clock(); if (readyAt === null) readyAt = startedAt; }
        switching = false;
        kind = startedKind || null;
        hw = null;
        copy += 1;
        return copy;
      },
      waiting: function () { if (startedAt === null || switching || stalledAt !== null || done) return; stalls += 1; stalledAt = clock(); },
      playing: closeStall,
      stop: closeStall,
      hardware: function (value, forCopy) { if (!done && (forCopy === undefined || forCopy === copy)) hw = value === true || value === false ? value : null; },
      quality: addQuality,
      finish: function (failed, quality) {
        if (done) return null;
        addQuality(quality);
        closeStall();
        done = true;
        var end = clock();
        return {
          kind: kind, stepDowns: stepDowns, failed: failed === true,
          loadMs: readyAt === null ? null : whole(readyAt - createdAt),
          startMs: startedAt === null ? null : whole(startedAt - askedAt),
          stalls: stalls, stallMs: whole(stallMs), dropped: dropped, frames: frames,
          hw: kind === null ? null : hw,
          durationMs: startedAt === null ? null : whole(end - startedAt)
        };
      }
    };
  }

  /** `{ dropped, frames }` from getVideoPlaybackQuality, or null (pictures, audio, unsupported, throws). */
  function playbackQuality(element) {
    try {
      if (!element || typeof element.getVideoPlaybackQuality !== 'function' || element.tagName === 'AUDIO') return null;
      var quality = element.getVideoPlaybackQuality();
      return quality ? { dropped: quality.droppedVideoFrames, frames: quality.totalVideoFrames } : null;
    } catch (e) { return null; }
  }

  var DECODE_TYPES = { vp9: CODECS.vp9, hevc: CODECS.hevc, h264: 'video/mp4; codecs="avc1.640028"' };
  var decodeChecks = {};
  /** Settled answers of decodeChecks, so a started copy gets its `hw` at once once the check has answered. */
  var decodeAnswers = {};

  /**
   * What the browser says about hardware decode of a copy's format: true (supported and power efficient), false
   * (unsupported, or decoded in software), null (no check for this kind: WebP, the original; or the API is missing,
   * rejects or takes over 300 ms). Checked once per page per kind; only for reports, never for choosing a copy.
   */
  function hardwareDecode(kind) {
    var contentType = DECODE_TYPES[kind];
    if (!contentType) return Promise.resolve(null);
    if (decodeChecks[kind]) return decodeChecks[kind];
    var media = root.navigator && root.navigator.mediaCapabilities;
    if (!media || typeof media.decodingInfo !== 'function') { decodeChecks[kind] = Promise.resolve(null); return decodeChecks[kind]; }
    var check;
    try {
      check = Promise.resolve(media.decodingInfo({
        type: 'file', video: { contentType: contentType, width: 1920, height: 1080, bitrate: 4e6, framerate: 30 }
      })).then(function (info) { return info ? !!(info.supported && info.powerEfficient) : null; }, function () { return null; });
    } catch (e) { check = Promise.resolve(null); }
    var budget = new Promise(function (resolve) { setTimeout(function () { resolve(null); }, CAPABILITY_BUDGET_MS); });
    decodeChecks[kind] = Promise.race([check, budget]).then(function (value) { decodeAnswers[kind] = value; return value; });
    return decodeChecks[kind];
  }

  /** The settled hardwareDecode answer for `kind`: true/false/null, or undefined while unknown (not asked or pending). */
  function knownHardwareDecode(kind) {
    return Object.prototype.hasOwnProperty.call(decodeAnswers, kind) ? decodeAnswers[kind] : undefined;
  }

  /** Asks the three video checks once at page load, so most reports carry `hw` without waiting. */
  function prewarmHardwareDecode() {
    for (var kind in DECODE_TYPES) if (Object.prototype.hasOwnProperty.call(DECODE_TYPES, kind)) hardwareDecode(kind);
  }

  /** Finishers of the showings still running, flushed on page unload (best effort). */
  var activeReports = [];
  function flushReports() {
    var pending = activeReports.slice();
    for (var i = 0; i < pending.length; i += 1) {
      try { pending[i](); } catch (e) { /* one report must not stop the others */ }
    }
  }

  /**
   * Plays `url` in `element`, one attempt state per call. A candidate counts as started on `playing` (video/audio; the
   * element must autoplay) or `load` (images), and `onStarted(url, copy)` then runs once; `copy` is `{ assetId, kind }`,
   * kind null when the page can't tell which copy played (no /sources answer, or the plain link that closes a list
   * without the original), assetId null for links that aren't trigger media. Before that, an error or (only for a
   * playback that asked /sources, see usesSources) the candidate's start deadline (see START_BUDGET_MS above) moves to
   * the next candidate; `onFailed` runs once, only after the last candidate errors or misses its deadline. Every give-up
   * stops the element first (stopElement), before the next candidate loads or `onFailed` runs. A started candidate is
   * never restarted from zero: a later error is the final failure. A started copy whose download stopped while it
   * stalls (createStallTracker `stuck`, the playhead out of data) gives way to the next candidate, which resumes at
   * its position (`#t=`); the last candidate and a file with transparency are never given up for a stall. That
   * replacement gets STALL_MS to play, the last one no deadline. Returns `{ cancel() }` for teardown (call it when
   * playback ends or the element is removed): it clears the timer and stops the element too.
   * `onEnd(summary)` runs once when the showing ends (cancel, final failure, or page unload via flushReports), before
   * `onFailed` and before the element is stopped: `{ assetId, kind, stepDowns, failed, loadMs, startMs, stalls, stallMs,
   * dropped, frames, hw, durationMs }` (createMeter; loadMs runs from this call to the first frame (`loadeddata`) or the
   * picture's `load`, startMs from the play request to `playing`/`load`; stalls only while playing visibly, outside
   * seeks; frames summed over the copies that played; hw false for a transparent VP9 copy, which Chromium decodes in
   * software); copyReport turns it into the socket payload.
   */
  function play(element, url, options) {
    var opts = options || {};
    var isImage = typeof opts.mediaType === 'string' && opts.mediaType.toLowerCase().indexOf('image') === 0;
    var startedEvent = isImage ? 'load' : 'playing';
    var budgeted = usesSources(url, opts.mediaType);
    var assetId = budgeted ? assetIdOf(url) : null;
    var lookupStartedAt = monotonicNow();
    var meter = createMeter();
    var candidates = null;
    var index = -1;
    var started = false;
    var settled = false;
    var reported = false;
    var deadlineTimer = null;
    // A started copy got stuck and was given up: the replacements resume at `resumeAt` with fixed deadlines.
    var replacing = false;
    var resumeAt = 0;
    var stallTracker = createStallTracker({ begin: meter.waiting, end: meter.stop, stuck: onStuck });
    var STALL_EVENTS = ['waiting', 'playing', 'seeking', 'seeked', 'pause', 'progress', 'ended', 'emptied'];
    var doc = root.document && typeof root.document.addEventListener === 'function' ? root.document : null;

    function clearDeadline() {
      if (deadlineTimer !== null) { clearTimeout(deadlineTimer); deadlineTimer = null; }
    }
    function cleanup() {
      clearDeadline();
      stallTracker.reset();
      element.removeEventListener('error', onError);
      element.removeEventListener(startedEvent, onStarted);
      element.removeEventListener('loadeddata', onReady);
      for (var i = 0; i < STALL_EVENTS.length; i += 1) element.removeEventListener(STALL_EVENTS[i], onMediaEvent);
      if (doc) doc.removeEventListener('visibilitychange', onVisibility);
    }
    /** The showing's summary, once, read before the element is stopped. */
    function report(failed) {
      if (reported) return;
      reported = true;
      var at = activeReports.indexOf(finishOnUnload);
      if (at >= 0) activeReports.splice(at, 1);
      var summary = meter.finish(failed, isImage ? null : playbackQuality(element));
      if (!summary || typeof opts.onEnd !== 'function') return;
      summary.assetId = assetId;
      try { opts.onEnd(summary); } catch (e) { /* a report must never break playback */ }
    }
    function finishOnUnload() { report(false); }
    function fail() {
      if (settled) return;
      settled = true;
      cleanup();
      report(true);
      stopElement(element, false);
      if (typeof opts.onFailed === 'function') opts.onFailed();
    }
    /**
     * Gives up the current candidate (if any) and loads the next one. Under the budget the next one gets its one hard
     * start deadline, set once here; copies whose deadline would be under MIN_CANDIDATE_MS are skipped unloaded, each share
     * recomputed at the same elapsed time; the original is never skipped. Without a lookup there is no deadline.
     */
    function next() {
      clearDeadline();
      var gaveUp = index >= 0;
      index += 1;
      var count = candidates.length;
      if (index >= count) { fail(); return; }
      if (gaveUp) meter.stepDown();
      if (index > 0) stopElement(element, true);
      stallTracker.reset();
      if (replacing) {
        // After a stuck copy: STALL_MS for each copy before the last, the last one may take its time.
        if (index < count - 1) deadlineTimer = setTimeout(onDeadline, STALL_MS);
      } else if (budgeted) {
        var elapsed = monotonicNow() - lookupStartedAt;
        while (index < count - 1 && startDeadline(index, count, elapsed) < MIN_CANDIDATE_MS) index += 1;
        deadlineTimer = setTimeout(onDeadline, startDeadline(index, count, elapsed));
      }
      element.src = replacing ? withStartTime(candidates[index].url, resumeAt) : candidates[index].url;
    }
    /** The started copy's download stopped (createStallTracker): the next copy takes over where it is. */
    function onStuck() {
      if (settled || !started || element.paused || element.seeking || pageHidden() || !candidates || candidates[index].alpha || index >= candidates.length - 1 || bufferedAhead(element) >= STUCK_AHEAD_S) return;
      var position = element.currentTime;
      if (Number.isFinite(position) && position > 0) resumeAt = position;
      meter.quality(playbackQuality(element));
      started = false;
      replacing = true;
      next();
    }
    function onDeadline() {
      deadlineTimer = null;
      if (settled || started || !candidates) return;
      next();
    }
    function onError() {
      if (settled || !candidates) return;
      if (started) { fail(); return; }
      next();
    }
    function onStarted() {
      if (settled || started || !candidates) return;
      started = true;
      clearDeadline();
      var source = candidates[index];
      var copy = meter.started(source.kind);
      // Chromium decodes VP9 with transparency in software.
      var known = source.alpha && source.kind === 'vp9' ? false : source.kind ? knownHardwareDecode(source.kind) : null;
      if (known !== undefined) meter.hardware(known, copy);
      else hardwareDecode(source.kind).then(function (value) { meter.hardware(value, copy); });
      // The page hears about the first start only (a replacement after a stuck copy goes on the same showing).
      if (!replacing && typeof opts.onStarted === 'function') opts.onStarted(source.url, { assetId: assetId, kind: source.kind });
    }
    function onReady() { if (!settled && candidates) meter.ready(); }
    function onMediaEvent(event) {
      if (settled || !candidates || (event.type === 'waiting' && element.paused)) return;
      stallTracker.event(event.type);
    }
    function onVisibility() {
      if (pageHidden()) stallTracker.hide();
      // A download can stay stuck across a hidden interval without a second waiting event.
      else if (!element.paused && !element.seeking && element.readyState < 3) stallTracker.event('waiting');
    }

    element.addEventListener('error', onError);
    element.addEventListener(startedEvent, onStarted);
    if (!isImage) {
      element.addEventListener('loadeddata', onReady);
      for (var e = 0; e < STALL_EVENTS.length; e += 1) element.addEventListener(STALL_EVENTS[e], onMediaEvent);
      if (doc) doc.addEventListener('visibilitychange', onVisibility);
    }
    activeReports.push(finishOnUnload);
    resolveSources(url, opts.mediaType).then(function (list) {
      if (settled) return;
      candidates = list && list.length ? list : [{ url: url, kind: null }];
      next();
    });
    return {
      cancel: function () {
        if (settled) return;
        settled = true;
        cleanup();
        report(false);
        stopElement(element, false);
      }
    };
  }

  var REPORT_ID = /^[A-Za-z0-9_:.-]{1,80}$/;
  var REPORT_NUMBERS = ['stepDowns', 'loadMs', 'startMs', 'stalls', 'stallMs', 'dropped', 'frames', 'durationMs'];

  /**
   * The `media-played` socket payload for one ended showing (MEDIA_OPTIMIZE.md → Copy reports), or null when there is
   * nothing to report (not trigger media). Never carries a URL. `summary` is play()'s onEnd argument; `ids` may name the
   * showing: `{ triggerID }` (trigger page, DimaFX) or `{ eventId }`; other values are dropped.
   */
  function copyReport(summary, ids) {
    if (!summary || typeof summary.assetId !== 'string' || !/^[0-9a-f]{24}$/.test(summary.assetId)) return null;
    var report = {
      assetId: summary.assetId,
      kind: KINDS.indexOf(summary.kind) >= 0 ? summary.kind : null,
      playId: randomId(),
      failed: summary.failed === true,
      hw: summary.hw === true || summary.hw === false ? summary.hw : null
    };
    for (var i = 0; i < REPORT_NUMBERS.length; i += 1) {
      var value = summary[REPORT_NUMBERS[i]];
      report[REPORT_NUMBERS[i]] = typeof value === 'number' && Number.isFinite(value) && value >= 0 ? Math.round(value) : null;
    }
    if (ids && typeof ids.triggerID === 'string' && REPORT_ID.test(ids.triggerID)) report.triggerID = ids.triggerID;
    if (ids && typeof ids.eventId === 'string' && REPORT_ID.test(ids.eventId)) report.eventId = ids.eventId;
    return report;
  }

  /** A random id for one showing (dedupes a repeated report of it). */
  function randomId() {
    var crypto = root.crypto;
    if (crypto && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
    return Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 12);
  }

  root.DimaMediaSources = {
    START_BUDGET_MS: START_BUDGET_MS,
    ORIGINAL_RESERVE_MS: ORIGINAL_RESERVE_MS,
    STALL_MS: STALL_MS,
    STUCK_AHEAD_S: STUCK_AHEAD_S,
    MIN_CANDIDATE_MS: MIN_CANDIDATE_MS,
    startDeadline: startDeadline,
    usesSources: usesSources,
    capabilities: capabilities,
    parseMediaUrl: parseMediaUrl,
    pickCandidates: pickCandidates,
    pickSources: pickSources,
    assetIdOf: assetIdOf,
    copyReport: copyReport,
    createMeter: createMeter,
    playbackQuality: playbackQuality,
    hardwareDecode: hardwareDecode,
    knownHardwareDecode: knownHardwareDecode,
    createStallTracker: createStallTracker,
    bufferedAhead: bufferedAhead,
    withStartTime: withStartTime,
    flushReports: flushReports,
    resolveCandidates: resolveCandidates,
    resolveSources: resolveSources,
    play: play
  };

  // Start the capability check at page load so the first play rarely waits for it.
  if (root.document) capabilities();
  // A page closing mid-showing still sends what it measured (best effort; the socket may already be gone).
  if (typeof root.addEventListener === 'function') root.addEventListener('pagehide', flushReports);
  // Only pages that can play (a browser with mediaCapabilities) ask; reports then carry `hw` without waiting.
  if (root.navigator && root.navigator.mediaCapabilities) prewarmHardwareDecode();
})(typeof window !== 'undefined' ? window : globalThis);
