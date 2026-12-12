import { afterEach, describe, expect, it, vi } from 'vitest';
import { EARLY_SOURCES_MAX_AGE_MS, MIN_CANDIDATE_MS, ORIGINAL_RESERVE_MS, PlayWatch, STUCK_AHEAD_S, SourcesPrefetch, StallTracker, bufferedAhead, leavesStuckCopy, STALL_MS, START_BUDGET_MS, SoundRefusal, StallWatch, alreadyStarted, askToPlay, callsPlay, controllerHolds, copyFailed, firstFrameHeld, playDeadline, playRejected, playTicket, replacementDeadline, ticketCurrent, timedVideoHeld, currentCandidate, markBlocked, stopMedia, hasNextCandidate, mediaSourcesUrl, playbackCandidates, readMediaSources, resolvePlaybackCandidates, resolvedAttempt, candidateKind, mediaAssetId, playbackSources, resolvePlaybackSources, ShowingMeter, copyReportPayload, hardwareDecode, knownHardwareDecode, playbackQuality, startAttempt, startDeadline, startsPlayback, stepDown, withStartTime, type DeadlineToken, type MediaSources, type PlayCopy, type PlaybackAttempt, type StallClock, newFrames, type CountedFrames } from './media-sources';

const API = 'https://api.example.test';
const ID = '0123456789abcdef01234567';
const PLAIN = `${API}/media/${ID}?k=sig`;
const copy = (kind: string) => `https://cdn.example.test/opt/${kind}.${kind === 'vp9' ? 'webm' : kind === 'webp' ? 'webp' : 'mp4'}`;
const ORIGINAL = 'https://cdn.example.test/original.mp4';
const all = (alpha = false): MediaSources => ({ alpha, sources: [
  { kind: 'vp9', url: copy('vp9'), mimeType: 'video/webm' },
  { kind: 'hevc', url: copy('hevc'), mimeType: 'video/mp4' },
  { kind: 'h264', url: copy('h264'), mimeType: 'video/mp4' },
  { kind: 'original', url: ORIGINAL, mimeType: 'video/mp4' }
] });
const NONE = { vp9: false, hevc: false };
const realFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = realFetch; });

describe('which links have OBS copies', () => {
  it('rewrites only <api>/media/<24 hex>, keeping the signature and other parameters but not the fragment', () => {
    expect(mediaSourcesUrl(PLAIN, API)).toBe(`${API}/media/${ID}/sources?k=sig`);
    expect(mediaSourcesUrl(`${API}/media/${ID}?k=sig&x=1#t=0.1`, `${API}/`)).toBe(`${API}/media/${ID}/sources?k=sig&x=1`);
    expect(mediaSourcesUrl(`${API}/media/${ID}#t=2`, API)).toBe(`${API}/media/${ID}/sources`);
    expect(mediaSourcesUrl(`${API}/media/${ID.toUpperCase()}`, API)).toBe(`${API}/media/${ID.toUpperCase()}/sources`);
  });
  it('leaves every other link alone', () => {
    for (const url of [`https://other.example.test/media/${ID}`, `${API}/media/${ID}/sources`, `${API}/media/${ID.slice(1)}`,
      `${API}/media/${ID.slice(1)}z`, `${API}/overlay-studio/public/x/assets/${ID}`, `/media/${ID}`, 'not a url', '', `http://api.example.test/media/${ID}`,
      `https://user:pass@api.example.test/media/${ID}?k=sig`, `https://user@api.example.test/media/${ID}`, `https://:pass@api.example.test/media/${ID}`]) {
      expect(mediaSourcesUrl(url, API)).toBeNull();
    }
  });
  it('sets or replaces the start-time fragment, and keeps the link for zero or unknown times', () => {
    expect(withStartTime('https://cdn.example.test/a.mp4', 12.34567)).toBe('https://cdn.example.test/a.mp4#t=12.346');
    expect(withStartTime('https://cdn.example.test/a.mp4#t=0.1', 3)).toBe('https://cdn.example.test/a.mp4#t=3');
    expect(withStartTime('https://cdn.example.test/a.mp4', 0)).toBe('https://cdn.example.test/a.mp4');
    expect(withStartTime('https://cdn.example.test/a.mp4', Number.NaN)).toBe('https://cdn.example.test/a.mp4');
  });
});

describe('the copies a player tries', () => {
  it('keeps the API order and drops VP9/HEVC without hardware decoding', () => {
    expect(playbackCandidates(all(), PLAIN, NONE)).toEqual([copy('h264'), ORIGINAL]);
    expect(playbackCandidates(all(), PLAIN, { vp9: true, hevc: false })).toEqual([copy('vp9'), copy('h264'), ORIGINAL]);
    expect(playbackCandidates(all(), PLAIN, { vp9: true, hevc: true })).toEqual([copy('vp9'), copy('hevc'), copy('h264'), ORIGINAL]);
  });
  it('keeps VP9 for a transparent video even without hardware decoding', () => {
    expect(playbackCandidates(all(true), PLAIN, NONE)).toEqual([copy('vp9'), copy('h264'), ORIGINAL]);
  });
  it('tries each URL once and carries a #t= fragment to every copy', () => {
    const doubled: MediaSources = { alpha: false, sources: [...all().sources, { kind: 'original', url: ORIGINAL, mimeType: 'video/mp4' }] };
    expect(playbackCandidates(doubled, PLAIN, NONE)).toEqual([copy('h264'), ORIGINAL]);
    expect(playbackCandidates(all(), PLAIN + '#t=0.1', NONE)).toEqual([copy('h264') + '#t=0.1', ORIGINAL + '#t=0.1']);
    const ownFragment: MediaSources = { alpha: false, sources: [{ kind: 'h264', url: copy('h264') + '#t=5', mimeType: 'video/mp4' }, { kind: 'original', url: ORIGINAL, mimeType: 'video/mp4' }] };
    expect(playbackCandidates(ownFragment, PLAIN + '#t=0.1', NONE)).toEqual([copy('h264') + '#t=5', ORIGINAL + '#t=0.1']);
  });
  it('falls back to the plain link alone without an answer, and closes a list that lacks the original with it', () => {
    expect(playbackCandidates(null, PLAIN, NONE)).toEqual([PLAIN]);
    expect(playbackCandidates({ alpha: false, sources: [] }, PLAIN, NONE)).toEqual([PLAIN]);
    expect(playbackCandidates({ alpha: false, sources: [{ kind: 'hevc', url: copy('hevc'), mimeType: 'video/mp4' }] }, PLAIN, NONE)).toEqual([PLAIN]);
    expect(playbackCandidates({ alpha: false, sources: [{ kind: 'webp', url: copy('webp'), mimeType: 'image/webp' }] }, PLAIN, NONE)).toEqual([copy('webp'), PLAIN]);
  });
  it('reads only well-formed /sources answers', () => {
    expect(readMediaSources(null)).toBeNull();
    expect(readMediaSources({ data: { sources: 'x' } })).toBeNull();
    expect(readMediaSources({ error: false, status: 200, data: { alpha: true, sources: [
      { kind: 'vp9', url: copy('vp9'), mimeType: 'video/webm' },
      { kind: 'av1', url: 'https://cdn.example.test/a.mp4', mimeType: 'video/mp4' },
      { kind: 'h264', url: 'javascript:alert(1)', mimeType: 'video/mp4' },
      { kind: 'original', url: ORIGINAL }
    ] } })).toEqual({ alpha: true, sources: [{ kind: 'vp9', url: copy('vp9'), mimeType: 'video/webm' }, { kind: 'original', url: ORIGINAL, mimeType: '' }] });
  });
});

describe('one playback = one attempt', () => {
  it('plays links without copies at once, and never looks up audio', () => {
    expect(currentCandidate(startAttempt('https://clips.example.test/a.mp4', 'video', API))).toBe('https://clips.example.test/a.mp4');
    expect(startAttempt(PLAIN, 'audio', API).resolving).toBe(false);
    expect(currentCandidate(startAttempt(PLAIN, 'audio', API))).toBe(PLAIN);
    const video = startAttempt(PLAIN, 'video', API);
    expect(video.resolving).toBe(true);
    expect(currentCandidate(video)).toBeNull();
    expect(currentCandidate(resolvedAttempt(video, []))).toBe(PLAIN);
  });
  it('moves one step per failure: a repeated or stale report of the same failure does nothing', () => {
    let attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), [copy('vp9'), copy('h264'), ORIGINAL]);
    const next = stepDown(attempt, copy('vp9'))!;
    expect(currentCandidate(next)).toBe(copy('h264'));
    expect(stepDown(next, copy('vp9'))).toBeNull(); // the element's error and play() rejection for the same copy
    attempt = stepDown(next, copy('h264'))!;
    expect(currentCandidate(attempt)).toBe(ORIGINAL);
    expect(hasNextCandidate(attempt)).toBe(false);
    const failed = stepDown(attempt, ORIGINAL)!;
    expect(failed.failed).toBe(true);
    expect(currentCandidate(failed)).toBeNull();
    expect(stepDown(failed, ORIGINAL)).toBeNull(); // failure is reported once
  });
  it('hands the position of a copy that already played to the next one', () => {
    const attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), [copy('vp9'), ORIGINAL]);
    const next = stepDown(attempt, copy('vp9'), 4.5)!;
    expect(currentCandidate(next)).toBe(ORIGINAL + '#t=4.5');
    expect(stepDown(next, ORIGINAL + '#t=4.5')!.failed).toBe(true);
  });
  it('keeps the position when a replacement fails before its own seek', () => {
    const attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), [copy('vp9'), copy('h264'), ORIGINAL]);
    const h264 = stepDown(attempt, copy('vp9'), 12)!;
    expect(currentCandidate(h264)).toBe(copy('h264') + '#t=12');
    expect(currentCandidate(stepDown(h264, copy('h264') + '#t=12', 0)!)).toBe(ORIGINAL + '#t=12');
    expect(currentCandidate(stepDown(h264, copy('h264') + '#t=12', 15.5)!)).toBe(ORIGINAL + '#t=15.5');
  });
});

describe('looking up the copies', () => {
  it('asks /sources with the signature and uses its answer', async () => {
    const asked: string[] = [];
    const picture: MediaSources = { alpha: false, sources: [
      { kind: 'webp', url: copy('webp'), mimeType: 'image/webp' },
      { kind: 'original', url: 'https://cdn.example.test/original.png', mimeType: 'image/png' }
    ] };
    globalThis.fetch = (async (url: string) => { asked.push(url); return new Response(JSON.stringify({ error: false, status: 200, data: picture }), { status: 200 }); }) as typeof fetch;
    expect(await resolvePlaybackCandidates(PLAIN, 'image', API, new AbortController().signal)).toEqual([copy('webp'), 'https://cdn.example.test/original.png']);
    expect(asked).toEqual([`${API}/media/${ID}/sources?k=sig`]);
  });
  it('plays the plain link when /sources fails, answers badly or is slow', async () => {
    globalThis.fetch = (async () => new Response('nope', { status: 404 })) as typeof fetch;
    expect(await resolvePlaybackCandidates(PLAIN, 'image', API, new AbortController().signal)).toEqual([PLAIN]);
    globalThis.fetch = (async () => { throw new TypeError('network'); }) as typeof fetch;
    expect(await resolvePlaybackCandidates(PLAIN, 'image', API, new AbortController().signal)).toEqual([PLAIN]);
    globalThis.fetch = ((_url: string, init?: RequestInit) => new Promise((_resolve, reject) => init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError'))))) as typeof fetch;
    const started = Date.now();
    expect(await resolvePlaybackCandidates(PLAIN, 'image', API, new AbortController().signal)).toEqual([PLAIN]);
    expect(Date.now() - started).toBeLessThan(3000);
  });
  it('drops VP9/HEVC for a video when this browser reports no hardware decoding', async () => {
    globalThis.fetch = (async () => new Response(JSON.stringify({ data: all() }), { status: 200 })) as typeof fetch;
    expect(await resolvePlaybackCandidates(PLAIN, 'video', API, new AbortController().signal)).toEqual([copy('h264'), ORIGINAL]);
  });
  it('never asks for audio or for other links', async () => {
    let asked = 0;
    globalThis.fetch = (async () => { asked++; return new Response('{}'); }) as typeof fetch;
    expect(await resolvePlaybackCandidates(PLAIN, 'audio', API, new AbortController().signal)).toEqual([PLAIN]);
    expect(await resolvePlaybackCandidates('https://clips.example.test/a.mp4', 'video', API, new AbortController().signal)).toEqual(['https://clips.example.test/a.mp4']);
    expect(asked).toBe(0);
  });
});

/** A clock the test moves by hand. */
function fakeClock() {
  let now = 0, id = 0;
  const timers = new Map<number, { at: number; run: () => void }>();
  const clock: StallClock = {
    now: () => now,
    setTimeout: (run, ms) => { timers.set(++id, { at: now + ms, run }); return id; },
    clearTimeout: timer => { timers.delete(timer as number); }
  };
  const advance = (ms: number) => {
    const end = now + ms;
    for (;;) {
      const next = [...timers.entries()].filter(([, timer]) => timer.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!next) break;
      timers.delete(next[0]); now = next[1].at; next[1].run();
    }
    now = end;
  };
  return { clock, advance, pending: () => timers.size };
}

describe('the player start budget', () => {
  const FILE = { url: PLAIN };
  /** A looked-up attempt over `candidates`, resolved `elapsed` ms into the budget. */
  const looked = (candidates: string[], elapsed: number): PlaybackAttempt => resolvedAttempt(startAttempt(PLAIN, 'video', API), candidates, elapsed);
  /** Plays one attempt on a fake clock: every copy stays silent (no error, no start) unless `startsOn` says so. */
  function run(candidates: string[], lookupMs: number, startsOn?: (url: string, mountedAt: number) => number | null) {
    const { clock, advance } = fakeClock();
    let attempt = startAttempt(PLAIN, 'video', API), failed = false, startedAt: number | null = null;
    const tried: { url: string; at: number; deadline: number }[] = [];
    const watch = new StallWatch(token => {
      if (token.index !== attempt.index || token.url !== currentCandidate(attempt)) return;
      const next = stepDown(attempt, token.url, undefined, watch.elapsed());
      if (!next) return;
      watch.drop(); attempt = next;
      if (next.failed) failed = true; else mount();
    }, clock);
    const mount = () => {
      const url = currentCandidate(attempt)!, at = watch.elapsed();
      watch.watch(FILE, attempt.index, attempt.candidates.length, url);
      tried.push({ url, at, deadline: startDeadline(attempt.index, attempt.candidates.length, at) });
      const startIn = startsOn?.(url, at) ?? null;
      if (startIn !== null) clock.setTimeout(() => { if (currentCandidate(attempt) === url && watch.event('playing')) startedAt = watch.elapsed(); }, startIn);
    };
    watch.begin(FILE); advance(lookupMs);
    attempt = resolvedAttempt(attempt, candidates, watch.elapsed()); mount();
    advance(30_000);
    return { tried, failed: () => failed, startedAt: () => startedAt };
  }

  it('uses the shared numbers', () => {
    expect([START_BUDGET_MS, STALL_MS, ORIGINAL_RESERVE_MS, MIN_CANDIDATE_MS]).toEqual([8000, 3500, 2500, 750]);
  });
  it('splits the time before 5.5 s between the copies left, at most 3.5 s each, and keeps 2.5 s or more for the original', () => {
    expect(startDeadline(0, 2, 200)).toBe(STALL_MS); // min(3500, 5300 / 1)
    expect(startDeadline(0, 4, 200)).toBeCloseTo(5300 / 3);
    expect(startDeadline(1, 3, 4000)).toBe(1500); // clamped, still watched
    expect(startDeadline(2, 3, 5500)).toBe(ORIGINAL_RESERVE_MS);
    expect(startDeadline(1, 2, 1000)).toBe(7000);
    expect(startDeadline(0, 1, 9000)).toBe(ORIGINAL_RESERVE_MS); // the original always gets a turn
  });
  it('reaches the original after two silent stalls, by 5.5 s, and gives it the rest of the 8 s', () => {
    const { tried, failed } = run([copy('hevc'), copy('h264'), ORIGINAL], 100);
    expect(tried.map(entry => entry.url)).toEqual([copy('hevc'), copy('h264'), ORIGINAL]);
    expect(tried[0].deadline).toBe(2700); // min(3500, 5400 / 2)
    expect(tried[1].deadline).toBe(2700);
    expect(tried[2].at).toBe(5500);
    expect(tried[2].deadline).toBe(ORIGINAL_RESERVE_MS);
    // Silent to the end: the playback fails only when the original's own deadline passes, at 8 s.
    expect(failed()).toBe(true);
  });
  it('plays the original when it starts within its turn', () => {
    const { tried, failed, startedAt } = run([copy('vp9'), copy('hevc'), copy('h264'), ORIGINAL], 200, url => url === ORIGINAL ? 1800 : null);
    expect(tried.map(entry => entry.url)).toEqual([copy('vp9'), copy('hevc'), copy('h264'), ORIGINAL]);
    expect(tried[3].at).toBeCloseTo(5500);
    expect(startedAt()).toBeCloseTo(7300);
    expect(failed()).toBe(false);
  });
  it('does not extend a deadline for loading progress; only a start settles it', () => {
    const { clock, advance } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); advance(500);
    watch.watch(FILE, 0, 2, 'copy-0'); // 3.5 s: passes at 4 s
    advance(STALL_MS - 100);
    for (const type of ['progress', 'loadstart', 'loadedmetadata', 'canplay', 'canplaythrough', 'loadeddata', 'waiting', 'suspend']) {
      expect(watch.event(type)).toBe(false);
    }
    // Watching the same copy again (a re-render, after a stop) keeps its deadline instead of restarting it.
    watch.stop(); watch.watch(FILE, 0, 2, 'copy-0');
    advance(99); expect(expired).toBe(0);
    advance(1); expect(expired).toBe(1);
    watch.watch(FILE, 0, 2, 'copy-0'); advance(10_000); expect(expired).toBe(1); // a passed deadline never fires twice
    // A copy that starts is settled for good.
    watch.watch(FILE, 1, 2, 'copy-1'); advance(500);
    expect(watch.event('playing')).toBe(true);
    advance(30_000); expect(expired).toBe(1);
    expect(watch.started).toBe(true);
    watch.watch(FILE, 1, 2, 'copy-1'); expect(watch.watching).toBe(false);
  });
  it('counts loadeddata as a start only for alert layers held on their first frame', () => {
    expect([startsPlayback('playing'), startsPlayback('load'), startsPlayback('loadeddata'), startsPlayback('canplay')]).toEqual([true, true, false, false]);
    expect([startsPlayback('loadeddata', true), startsPlayback('progress', true)]).toEqual([true, false]);
  });
  it('skips straight to the original when the remaining budget is short', () => {
    // A slow lookup: 4.9 s in, VP9 would get 300 ms and H.264 600 ms, both under 750 ms.
    const late = looked([copy('vp9'), copy('h264'), ORIGINAL], 4900);
    expect(currentCandidate(late)).toBe(ORIGINAL);
    expect(startDeadline(late.index, 3, 4900)).toBe(3100);
    // A step down late in the budget skips the copies left too.
    const early = looked([copy('vp9'), copy('hevc'), copy('h264'), ORIGINAL], 100);
    expect(currentCandidate(early)).toBe(copy('vp9'));
    expect(currentCandidate(stepDown(early, copy('vp9'), undefined, 4900)!)).toBe(ORIGINAL);
    // Just enough time keeps a copy: 4.75 s in, H.264 gets 750 ms.
    expect(currentCandidate(stepDown(looked([copy('hevc'), copy('h264'), ORIGINAL], 0), copy('hevc'), undefined, 4750)!)).toBe(copy('h264'));
    // After a start (no elapsed passed), a failure moves one step as before.
    expect(currentCandidate(stepDown(early, copy('vp9'), 3)!)).toBe(copy('hevc') + '#t=3');
    // Links without copies never skip.
    expect(currentCandidate(resolvedAttempt(startAttempt('https://clips.example.test/a.mp4', 'video', API), ['https://clips.example.test/a.mp4'], 9999))).toBe('https://clips.example.test/a.mp4');
  });
  it('stands still while waiting for a tap, then resumes with the time that was left', () => {
    const { clock, advance } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, 'copy-0'); advance(2000);
    watch.pause(); advance(60_000); expect(expired).toBe(0);
    expect(watch.elapsed()).toBe(2000);
    watch.resume(); advance(STALL_MS - 2000 - 1); expect(expired).toBe(0);
    advance(1); expect(expired).toBe(1);
  });
  it('starts a new budget for a new file and leaves no timer after stop', () => {
    const { clock, advance, pending } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); advance(7000);
    watch.watch(FILE, 0, 2, 'copy-0'); expect(watch.watching).toBe(true); // clamped to 0: expires at once, never dropped
    advance(0); expect(expired).toBe(1);
    watch.watch({ url: PLAIN + '&next' }, 0, 2, 'copy-0'); expect(watch.elapsed()).toBe(0);
    expect(pending()).toBe(1);
    watch.stop(); expect(pending()).toBe(0);
    advance(10_000); expect(expired).toBe(1);
  });

  it('applies only to a trigger file that asked /sources (also when the lookup failed); other links have no deadline', () => {
    expect(startAttempt(PLAIN, 'video', API).budget).toBe(true);
    expect(resolvedAttempt(startAttempt(PLAIN, 'video', API), [], 1600).budget).toBe(true); // lookup failed: the plain link, still under the budget
    for (const [url, kind] of [[PLAIN, 'audio'], ['https://clips.example.test/a.mp4', 'video'], ['https://cdn.example.test/typed.png', 'image']] as const) {
      expect(startAttempt(url, kind, API).budget).toBe(false);
    }
  });
});

describe('deadlines bound to their candidate', () => {
  const FILE = { url: PLAIN };
  /** A clock whose clearTimeout comes too late: the cancelled callback still runs. */
  function leakyClock() {
    const { clock, advance } = fakeClock();
    return { clock: { ...clock, clearTimeout: () => {} } as StallClock, advance };
  }
  it('cancels the old deadline at once on a step-down; a timer that fires for a replaced candidate does nothing', () => {
    const { clock, advance } = leakyClock();
    const fired: string[] = [];
    const watch = new StallWatch(token => fired.push(token.url), clock);
    watch.begin(FILE);
    watch.watch(FILE, 0, 3, copy('hevc')); // passes at 2750
    advance(1000);
    // The copy errors: the player drops its deadline before moving on.
    watch.drop();
    expect(watch.current).toBeNull();
    watch.watch(FILE, 1, 3, copy('h264')); // min(3500, 4500 / 1) = 3500: passes at 4500
    advance(2000); expect(fired).toEqual([]); // HEVC's old timer ran at 2750 and was ignored
    advance(1500); expect(fired).toEqual([copy('h264')]);
  });
  it('passes the token of the candidate it was set for, and a new file never inherits it', () => {
    const { clock, advance } = leakyClock();
    const fired: { key: unknown; index: number; url: string }[] = [];
    const watch = new StallWatch(token => fired.push(token), clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, copy('h264'));
    const other = { url: PLAIN + '&next' };
    advance(100); watch.watch(other, 0, 2, copy('h264')); // same index and URL, another file
    advance(3450); expect(fired).toEqual([]); // the first file's deadline (3500) was for a token that is gone
    advance(100); expect(fired).toEqual([{ key: other, index: 0, url: copy('h264') }]);
  });
  it('ends a tap wait with its candidate, so the next candidate\'s deadline runs', () => {
    const { clock, advance, pending } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, copy('h264'));
    advance(1000); watch.pause(); advance(5000);
    expect(pending()).toBe(0);
    watch.drop(); watch.watch(FILE, 1, 2, ORIGINAL);
    expect(watch.watching).toBe(true);
    expect(watch.elapsed()).toBe(1000); // the wait itself still does not count
    advance(7000); expect(expired).toBe(1); // max(2500, 8000 − 1000)
  });
});

describe('tap-to-play belongs to the current copy', () => {
  const attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), [copy('h264'), ORIGINAL], 100);
  it('blocks and unblocks the current copy only; a late answer from a replaced element changes nothing', () => {
    const blocked = markBlocked(attempt, copy('h264'), true)!;
    expect(blocked.blocked).toBe(true);
    expect(markBlocked(blocked, copy('h264'), true)).toBeNull();
    expect(markBlocked(blocked, ORIGINAL, false)).toBeNull();
    expect(markBlocked(blocked, copy('h264'), false)!.blocked).toBe(false);
  });
  it('starts every other copy and every new file unblocked', () => {
    const blocked = markBlocked(attempt, copy('h264'), true)!;
    const next = stepDown(blocked, copy('h264'), undefined, 3000)!;
    expect([currentCandidate(next), next.blocked]).toEqual([ORIGINAL, false]);
    expect(markBlocked(next, copy('h264'), true)).toBeNull();
    expect(stepDown(markBlocked(next, ORIGINAL, true)!, ORIGINAL)!.blocked).toBe(false);
    expect(startAttempt(PLAIN, 'video', API).blocked).toBe(false);
  });
});

describe('when a look layer counts as started', () => {
  it('counts a first frame only while the renderer (or its own timing) holds the video on it', () => {
    const firstFrame = { readyState: 2, paused: true };
    expect(alreadyStarted(firstFrame, true)).toBe(true);
    expect(alreadyStarted(firstFrame, false)).toBe(false); // an unheld autoplaying layer waits for playing
    expect(alreadyStarted({ readyState: 4, paused: true }, false)).toBe(false);
    expect(alreadyStarted({ readyState: 3, paused: false }, false)).toBe(true); // already playing
    expect(alreadyStarted({ readyState: 1, paused: false }, true)).toBe(false);
    expect(startsPlayback('loadeddata', false)).toBe(false);
    expect(startsPlayback('loadeddata', true)).toBe(true);
  });
  it('counts a loaded picture, and nothing for no element', () => {
    expect(alreadyStarted({ complete: true, naturalWidth: 10 }, false)).toBe(true);
    expect(alreadyStarted({ complete: true, naturalWidth: 0 }, true)).toBe(false);
    expect(alreadyStarted(null, true)).toBe(false);
  });
});

describe('a timed layer video (its own start time) counts as started', () => {
  const FILE = { url: PLAIN };
  /** Whether a first frame counts at `t` s into an alert, for a timed video starting at `delay` s and stopping at 10 s. */
  const held = (t: number, delay: number) => firstFrameHeld({ rendererHolds: false, timed: true, controllerHolds: timedVideoHeld({ time: t, playing: true }, delay, 10) });
  it('is held only while its controller keeps it paused', () => {
    expect(timedVideoHeld(null, 5, 10)).toBe(true); // a resting example or the still canvas: frame 0
    expect(timedVideoHeld({ time: 2, playing: true }, 5, 10)).toBe(true); // waits for its start time
    expect(timedVideoHeld({ time: 6, playing: true }, 5, 10)).toBe(false); // being played
    expect(timedVideoHeld({ time: 6, playing: false }, 5, 10)).toBe(true); // a paused timeline
    expect(timedVideoHeld({ time: 10, playing: true }, 5, 10)).toBe(true); // past its stop time
  });
  it('counts a first frame only while it is really held, not for every timed layer', () => {
    expect(firstFrameHeld({ rendererHolds: true, timed: true, controllerHolds: false })).toBe(true); // the alert waits to be revealed
    expect(firstFrameHeld({ rendererHolds: false, timed: true, controllerHolds: true })).toBe(true);
    expect(firstFrameHeld({ rendererHolds: false, timed: true, controllerHolds: false })).toBe(false); // the round-5 gap
    expect(firstFrameHeld({ rendererHolds: false, timed: false, controllerHolds: true })).toBe(false); // untimed: no controller
  });
  it('is not stepped down before a 5 s start time once its first frame is in', () => {
    const { clock, advance } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, copy('hevc')); // deadline 3500
    advance(1000);
    expect(watch.event('loadeddata', held(1, 5))).toBe(true); // held on frame 0 until 5 s: started
    advance(30_000);
    expect(expired).toBe(0);
  });
  it('waits for playing once its start time has passed and it is being played', () => {
    const { clock, advance } = fakeClock();
    let expired = 0;
    const watch = new StallWatch(() => expired++, clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, copy('hevc'));
    advance(3000);
    expect(watch.event('loadeddata', held(3, 2))).toBe(false); // started at 2 s, so the controller is playing it
    advance(499); expect(expired).toBe(0);
    advance(1); expect(expired).toBe(1); // never played: the next copy
    // The same late first frame followed by playing: started.
    const second = new StallWatch(() => expired++, clock);
    second.begin(FILE); second.watch(FILE, 0, 2, copy('hevc'));
    advance(3000);
    expect(second.event('loadeddata', held(3, 2))).toBe(false);
    advance(200); expect(second.event('playing', held(3.2, 2))).toBe(true);
    advance(30_000); expect(expired).toBe(1);
  });
});

describe('a timed video the controller has not ruled on yet', () => {
  const firstFrame = { readyState: 2, paused: true }; // a cached copy, mounted with its first frame
  const counts = (decision: boolean | undefined, t: number) =>
    alreadyStarted(firstFrame, firstFrameHeld({ rendererHolds: false, timed: true, controllerHolds: controllerHolds(decision, { time: t, playing: true }, 5, 10) }));
  it('goes by the alert clock, not simply held', () => {
    expect(controllerHolds(undefined, { time: 6, playing: true }, 5, 10)).toBe(false); // mounted after its start time
    expect(controllerHolds(undefined, { time: 2, playing: true }, 5, 10)).toBe(true);
    expect(controllerHolds(undefined, null, 5, 10)).toBe(true); // a resting example
    expect(controllerHolds(true, { time: 2, playing: true }, 5, 10)).toBe(false); // its own word wins
    expect(controllerHolds(false, { time: 6, playing: true }, 5, 10)).toBe(true);
  });
  it('does not count a cached copy\'s first frame as its start once it should be playing', () => {
    expect(counts(undefined, 6)).toBe(false); // waits for playing
    expect(counts(undefined, 2)).toBe(true); // before its start time: the first frame counts
  });
});

describe('a layer video after a frame-0 start: the play deadline', () => {
  const FILE = { url: PLAIN };
  const COPIES = [copy('hevc'), copy('h264'), ORIGINAL];
  /** A preload=auto video: play() clears `paused` at once, and once its data is in, readyState says it could play. */
  const fakeVideo = () => { const video = { paused: true, readyState: 0, play: () => { video.paused = false; } }; return video; };
  /**
   * The layer's glue on a fake clock (askToPlay, copyFailed, stepDown, the start deadline armed on each mount, the
   * element's own `playing` events): `ask` is the controller's or the reveal's play request, and the player then calls
   * play() like the layer does (callsPlay).
   */
  function layer(copies = COPIES) {
    const { clock, advance } = fakeClock();
    let attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), copies, 0), failures = 0, element = fakeVideo();
    const watches = { start: new StallWatch(token => expired(token), clock), play: new PlayWatch(token => expired(token), clock) };
    const shown = () => currentCandidate(attempt);
    const shownCopy = (): PlayCopy => ({ key: FILE, index: attempt.index, count: attempt.candidates.length, url: shown()! });
    const mount = () => { element = fakeVideo(); watches.start.watch(FILE, attempt.index, attempt.candidates.length, shown()!); };
    const fail = (url: string, stuck = false) => {
      const failure = copyFailed(watches, url, stuck);
      const next = stepDown(attempt, url, undefined, failure.elapsed);
      if (!next) return;
      failure.stepped(); attempt = next;
      if (next.failed) failures++; else mount();
    };
    function expired(token: DeadlineToken) { if (token.index === attempt.index && token.url === shown()) fail(token.url); }
    watches.start.begin(FILE); mount();
    const ask = (play: boolean, waiting = false) => {
      if (!shown()) return;
      askToPlay(watches, shownCopy(), element, { play, waiting });
      if (callsPlay({ play, paused: element.paused, pending: false, waiting })) element.play();
    };
    /** The controller's 40 ms ticks for `ms`. */
    const tick = (ms: number, play: boolean, waiting = false) => { for (let at = 0; at < ms; at += 40) { ask(play, waiting); advance(Math.min(40, ms - at)); } };
    /** The copy's first frame (`loadeddata`), while held or not. */
    const frame = (held: boolean) => { element.readyState = 4; watches.start.event('loadeddata', held); };
    /** The copy's real `playing` event. */
    const playing = () => { watches.start.event('playing'); watches.play.playing(shown()!, false); };
    return { advance, ask, tick, frame, playing, fail: () => fail(shown()!), stuck: () => fail(shown()!, true), element: () => element, watches, shown, failures: () => failures };
  }

  it('keeps recovery deadlines when the replacement is held at frame zero', () => {
    const l = layer();
    l.ask(true); l.playing(); l.stuck();
    l.frame(true); l.ask(true); l.advance(STALL_MS);
    expect(l.shown()).toBe(ORIGINAL);
    l.frame(true); l.ask(true); l.advance(60_000);
    expect(l.shown()).toBe(ORIGINAL);
    expect(l.failures()).toBe(0);
  });
  it('restores the original deadline when a recovered copy plays and then errors', () => {
    const l = layer();
    l.ask(true); l.playing(); l.stuck();
    l.ask(true); l.playing(); l.fail();
    l.advance(ORIGINAL_RESERVE_MS);
    expect(l.failures()).toBe(1);
  });
  it('gives each copy and the original the same share as its start deadline', () => {
    expect(playDeadline(0, 3, 0)).toBe(2750); // min(3500, 5500 / 2)
    expect(playDeadline(0, 2, 0)).toBe(STALL_MS);
    expect(playDeadline(1, 3, 5000)).toBe(500);
    expect(playDeadline(2, 3, 0)).toBe(START_BUDGET_MS); // a lone or early original gets the whole budget
    expect(playDeadline(2, 3, 6000)).toBe(ORIGINAL_RESERVE_MS);
    expect(playDeadline(0, 1, 9000)).toBe(ORIGINAL_RESERVE_MS);
  });
  it('steps down a copy that showed frame 0 but never plays once asked, though play() made it look playing', () => {
    const l = layer();
    l.tick(1000, false); l.frame(true); // frame 0 while held: started
    l.tick(4000, false); // waiting for its 5 s start time
    expect(l.shown()).toBe(copy('hevc'));
    expect(l.watches.play.current).toBeNull();
    l.ask(true); // its start time: play() clears paused, readyState 4, but no `playing` ever comes
    expect(l.element().paused).toBe(false);
    l.tick(2749, true); expect(l.shown()).toBe(copy('hevc'));
    l.advance(1); expect(l.shown()).toBe(copy('h264'));
    l.ask(true); l.frame(false); // the replacement, asked at once, loads but never plays: min(3500, (5500 − 2750) / 1)
    l.tick(2749, true); expect(l.shown()).toBe(copy('h264'));
    l.advance(1); expect(l.shown()).toBe(ORIGINAL);
    l.ask(true);
    l.tick(2499, true); expect(l.failures()).toBe(0); // max(2500, 8000 − 5500)
    l.advance(1); expect(l.failures()).toBe(1); // the original: failure reported once
    l.tick(30_000, true);
    expect(l.failures()).toBe(1);
  });
  it('keeps a copy whose real `playing` comes in time, or came before it was asked', () => {
    const l = layer();
    l.frame(true); l.ask(true);
    l.tick(2000, true); l.playing();
    l.tick(30_000, true);
    expect(l.shown()).toBe(copy('hevc'));
    expect(l.watches.play.watching).toBe(false);
    const early = layer();
    early.frame(true); early.playing(); // e.g. the start counted on `playing`, before any request
    early.ask(true); early.tick(30_000, true);
    expect(early.shown()).toBe(copy('hevc'));
  });
  it('never watches a copy that played this showing again (a later buffering dip is not a stall)', () => {
    const l = layer();
    l.frame(true); l.ask(true); l.playing();
    l.element().paused = true; l.element().readyState = 1; l.watches.play.stopped(copy('hevc'));
    l.tick(30_000, true);
    expect(l.shown()).toBe(copy('hevc'));
  });
  it('ignores a `playing` that a hold paused at once, and carries a copy still playing into a new showing', () => {
    const { clock } = fakeClock();
    const play = new PlayWatch(() => {}, clock);
    const hevc: PlayCopy = { key: FILE, index: 0, count: 3, url: copy('hevc') };
    expect(play.playing(copy('hevc'), true)).toBe(false); // the renderer's hold paused it: not a start
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(true);
    play.playing(copy('hevc'));
    expect(play.watching).toBe(false);
    play.reset(); // a new showing while it still plays
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(false);
    play.stopped(copy('hevc')); play.reset(); // paused before the next showing
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(true);
  });
  it('counts a video as playing now only by its own events, never by play() clearing `paused` (copy reports)', () => {
    const { clock } = fakeClock();
    const play = new PlayWatch(() => {}, clock);
    const hevc: PlayCopy = { key: FILE, index: 0, count: 3, url: copy('hevc') };
    play.request(hevc, { play: true, waiting: false }); // the reveal asked it to play: nothing has played yet
    expect(play.playingNow(copy('hevc'))).toBe(false);
    expect(play.playing(copy('hevc'), true)).toBe(false); // paused at once by a hold
    expect(play.playingNow(copy('hevc'))).toBe(false);
    play.playing(copy('hevc'));
    expect(play.playingNow(copy('hevc'))).toBe(true);
    expect(play.playingNow(copy('h264'))).toBe(false);
    play.reset(); // a new showing while it still plays: still playing now
    expect(play.playingNow(copy('hevc'))).toBe(true);
    play.stopped(copy('hevc'));
    expect(play.playingNow(copy('hevc'))).toBe(false);
  });
  it('a copy carried into a new showing that the old controller then pauses must play again', () => {
    const { clock } = fakeClock();
    const play = new PlayWatch(() => {}, clock);
    const hevc: PlayCopy = { key: FILE, index: 0, count: 3, url: copy('hevc') };
    play.request(hevc, { play: true, waiting: false });
    play.playing(copy('hevc'));
    play.reset(); // the controller is rebuilt while the copy plays (its pause event comes later)
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(false);
    play.stopped(copy('hevc')); // the old controller's pause
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(true); // a frozen copy is stepped down again
    play.playing(copy('hevc'));
    play.stopped(copy('hevc')); // a pause seen after a real `playing` in this showing keeps it played
    play.request(hevc, { play: true, waiting: false });
    expect(play.watching).toBe(false);
  });
  it('never steps down a held copy before a 5 s start time', () => {
    const l = layer();
    l.tick(1000, false); l.frame(true);
    l.tick(3999, false);
    expect(l.shown()).toBe(copy('hevc'));
    expect(l.watches.play.watching).toBe(false);
  });
  it('stands still while held, and a step-down while held keeps it still (no ticks while a timeline is paused)', () => {
    const l = layer();
    l.frame(true); l.ask(true); l.advance(1000);
    l.ask(false); // the timeline is paused
    l.fail(); // the copy errs while paused: the next copy goes on in its play phase
    expect(l.shown()).toBe(copy('h264'));
    l.advance(10_000); // a paused timeline sends no ticks: the budget must not run
    l.ask(true); // played again: min(3500, (5500 − 1000) / 1)
    l.tick(3499, true); expect(l.shown()).toBe(copy('h264'));
    l.advance(1); expect(l.shown()).toBe(ORIGINAL);
  });
  it('counts a first frame that came while asked once it is held again (a paused editor), then watches the play', () => {
    const l = layer();
    l.ask(true); l.advance(500); // asked at once (no delay): the start deadline (2750) waits for `playing`
    l.frame(false); // loadeddata while asked: not a start
    expect(l.watches.start.started).toBe(false);
    l.ask(false); // the editor pauses before `playing`
    expect(l.watches.start.started).toBe(true);
    l.advance(30_000);
    expect(l.shown()).toBe(copy('hevc'));
    l.ask(true); // played again: it must play within its play deadline
    l.tick(2749, true); expect(l.shown()).toBe(copy('hevc'));
    l.advance(1); expect(l.shown()).toBe(copy('h264'));
  });
  it('stands still while waiting for a gesture, and calls no play() until the click', () => {
    expect(playRejected('NotAllowedError', false)).toBe('mute'); // sound refused: go on muted, offer sound
    expect(playRejected('NotAllowedError', true)).toBe('wait'); // refused even muted: a muted placement, volume 0, iOS Low Power
    expect(playRejected('NotSupportedError', false)).toBe('fail');
    expect(playRejected('AbortError', false)).toBe('ignore');
    expect(playRejected(undefined, true)).toBe('ignore');
    expect(callsPlay({ play: true, paused: true, pending: false, waiting: true })).toBe(false);
    expect(callsPlay({ play: true, paused: true, pending: false, waiting: false })).toBe(true);
    expect(callsPlay({ play: true, paused: true, pending: true, waiting: false })).toBe(false);
    const l = layer();
    l.frame(true); l.ask(true); l.advance(1000);
    l.element().paused = true; // the muted play() was refused too
    l.tick(10_000, true, true);
    expect(l.element().paused).toBe(true); // no play() while waiting
    expect(l.shown()).toBe(copy('hevc'));
    l.ask(true); // the click
    l.advance(1749); expect(l.shown()).toBe(copy('hevc'));
    l.advance(1); expect(l.shown()).toBe(copy('h264'));
  });
  it('pauses the start deadline too while a copy that has not started waits for a gesture', () => {
    const l = layer();
    l.ask(true); l.advance(1000);
    l.tick(10_000, true, true);
    expect(l.shown()).toBe(copy('hevc'));
    l.ask(true);
    l.advance(1749); expect(l.shown()).toBe(copy('hevc'));
    l.advance(1); expect(l.shown()).toBe(copy('h264')); // its start deadline, 2750
  });
  it('plays an untimed look video after its reveal or steps it down (the reveal is its play request)', () => {
    const l = layer();
    l.frame(true); // held hidden on frame 0 while its alert waits
    l.advance(5000);
    l.ask(true); // the reveal plays it; nothing plays
    l.advance(2749); expect(l.shown()).toBe(copy('hevc'));
    l.advance(1); expect(l.shown()).toBe(copy('h264'));
    l.ask(true); l.playing(); // the replacement is asked at once and plays
    l.advance(30_000);
    expect(l.shown()).toBe(copy('h264'));
  });
  it('gives a copy replacing one that played its own fixed deadline, and reports the original failing once', () => {
    expect(replacementDeadline(0, 3)).toBe(STALL_MS);
    expect(replacementDeadline(2, 3)).toBe(ORIGINAL_RESERVE_MS);
    const l = layer();
    l.playing(); // started on `playing` (an untimed video plays by itself)
    l.advance(60_000); // the start budget is long spent
    l.fail(); // it errs after a minute: the next copy gets STALL_MS of its own, no copy skipped
    expect(l.shown()).toBe(copy('h264'));
    l.advance(3499); expect(l.shown()).toBe(copy('h264'));
    l.advance(1); expect(l.shown()).toBe(ORIGINAL);
    l.advance(2499); expect(l.failures()).toBe(0);
    l.advance(1); expect(l.failures()).toBe(1);
    l.advance(30_000); expect(l.failures()).toBe(1);
    const kept = layer();
    kept.playing(); kept.advance(60_000); kept.fail();
    kept.playing(); kept.advance(30_000);
    expect(kept.shown()).toBe(copy('h264'));
  });
  it('restarts a player\'s start watch for a copy that replaces one that played (Studio media players)', () => {
    const { clock, advance } = fakeClock();
    const expired: string[] = [];
    const watch = new StallWatch(token => expired.push(token.url), clock);
    watch.begin(FILE); watch.watch(FILE, 0, 2, copy('h264'));
    watch.event('playing'); advance(60_000);
    watch.restart();
    expect(watch.started).toBe(false);
    expect(watch.skipElapsed()).toBeUndefined();
    watch.watch(FILE, 1, 2, ORIGINAL);
    advance(2499); expect(expired).toEqual([]);
    advance(1); expect(expired).toEqual([ORIGINAL]);
  });
  it('ignores a play deadline that fires for a copy already replaced', () => {
    const { clock, advance } = fakeClock();
    const fired: string[] = [];
    const play = new PlayWatch(token => fired.push(token.url), { ...clock, clearTimeout: () => {} });
    play.request({ key: FILE, index: 0, count: 3, url: copy('hevc') }, { play: true, waiting: false });
    advance(1000);
    play.drop(); // the copy erred and was replaced
    play.request({ key: FILE, index: 1, count: 3, url: copy('h264') }, { play: true, waiting: false }); // min(3500, 4500 / 1)
    advance(2000); expect(fired).toEqual([]); // the HEVC timer ran at 2750 and did nothing
    advance(1500); expect(fired).toEqual([copy('h264')]);
  });
});

describe('a play() result belongs to the copy it was issued for', () => {
  const COPIES = [copy('hevc'), copy('h264'), ORIGINAL];
  it('is stale once the attempt moved on, even while the old element is still on the page', () => {
    const attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), COPIES, 0);
    const ticket = playTicket(attempt, copy('hevc'));
    expect(ticketCurrent(ticket, attempt, copy('hevc'))).toBe(true);
    const next = stepDown(attempt, copy('hevc'))!;
    expect(ticketCurrent(ticket, next, copy('hevc'))).toBe(false); // a late refusal: no prompt for the dead copy
    expect(ticketCurrent(playTicket(next, copy('hevc')), next, copy('hevc'))).toBe(false); // issued on the replaced element
    expect(ticketCurrent(playTicket(next, copy('h264')), next, copy('h264'))).toBe(true);
  });
  it('holds for a Studio asset (no copies) while its source is the same', () => {
    const asset = startAttempt('', 'video', API);
    expect(ticketCurrent(playTicket(asset, 'blob:a'), asset, 'blob:a')).toBe(true);
    expect(ticketCurrent(playTicket(asset, 'blob:a'), asset, 'blob:b')).toBe(false);
  });
});

describe('a refused sound belongs to its copy', () => {
  const first = { src: 'hevc' }, second = { src: 'h264' };
  it('prompts once per copy and mutes only that copy', () => {
    const refusal = new SoundRefusal<object>();
    expect(refusal.refuse(first)).toBe(true); // prompt + gesture listeners
    expect(refusal.refuse(first)).toBe(false); // the same copy again: no second prompt
    expect(refusal.mutes(first)).toBe(true);
    expect(refusal.mutes(second)).toBe(false); // a replacement tries sound again
  });
  it('ends with its copy (a step-down) or a gesture', () => {
    const refusal = new SoundRefusal<object>();
    refusal.refuse(first);
    expect(refusal.follow(first)).toBe(false); // still shown: still refused
    expect(refusal.follow(second)).toBe(true); // replaced: the prompt and listeners go
    expect(refusal.mutes(first)).toBe(false);
    expect(refusal.follow(second)).toBe(false);
    expect(refusal.refuse(second)).toBe(true); // the replacement is refused on its own: its own prompt
    expect(refusal.clear()).toBe(true); // "Enable sound" or any click
    expect(refusal.mutes(second)).toBe(false);
    expect(refusal.clear()).toBe(false);
  });
});

describe('a given-up element is stopped for good', () => {
  /** A media element that records what was done to it. */
  function fakeMedia(kind: 'video' | 'img') {
    const calls: string[] = [];
    const attributes = new Set(['src', 'autoplay']);
    const element = {
      autoplay: true,
      removeAttribute: (name: string) => { calls.push('remove ' + name); attributes.delete(name); },
      ...(kind === 'video' ? { pause: () => calls.push('pause'), load: () => calls.push('load:' + (attributes.has('src') ? 'with src' : 'empty')) } : {})
    };
    return { element, calls, attributes };
  }
  it('drops autoplay, pauses, removes the source and reloads empty', () => {
    const { element, calls, attributes } = fakeMedia('video');
    stopMedia(element);
    expect(element.autoplay).toBe(false);
    expect(calls).toEqual(['remove autoplay', 'pause', 'remove src', 'load:empty']);
    expect(attributes.size).toBe(0);
  });
  it('takes the source off a picture, and ignores a missing element', () => {
    const { element, calls } = fakeMedia('img');
    stopMedia(element);
    expect(calls).toEqual(['remove src']);
    stopMedia(null);
  });
});

describe('which copy started (copy reports)', () => {
  it('names each candidate like playbackCandidates orders them; the plain link that closes a list has no kind', () => {
    for (const codecs of [NONE, { vp9: true, hevc: true }]) expect(playbackSources(all(), PLAIN, codecs).map(item => item.url)).toEqual(playbackCandidates(all(), PLAIN, codecs));
    expect(playbackSources(all(), PLAIN, { vp9: true, hevc: false })).toEqual([{ url: copy('vp9'), kind: 'vp9' }, { url: copy('h264'), kind: 'h264' }, { url: ORIGINAL, kind: 'original' }]);
    expect(playbackSources({ alpha: false, sources: [{ kind: 'h264', url: copy('h264'), mimeType: 'video/mp4' }] }, PLAIN, NONE)).toEqual([{ url: copy('h264'), kind: 'h264' }, { url: PLAIN, kind: null }]);
    expect(playbackSources(null, PLAIN, NONE)).toEqual([{ url: PLAIN, kind: null }]);
  });
  it('reads the asset id of trigger media links only', () => {
    expect(mediaAssetId(`${API}/media/${ID.toUpperCase()}?k=sig#t=1`, API)).toBe(ID);
    expect(mediaAssetId('https://cdn.example.test/original.mp4', API)).toBeNull();
    expect(mediaAssetId(`https://other.example.test/media/${ID}`, API)).toBeNull();
  });
  it('the kind of the current candidate follows step-downs (VP9, then H.264, then the original resuming)', () => {
    let attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), playbackSources(all(), PLAIN, { vp9: true, hevc: false }), 0);
    expect(candidateKind(attempt)).toBe('vp9');
    attempt = stepDown(attempt, copy('vp9'), undefined, 100)!;
    expect(candidateKind(attempt)).toBe('h264');
    // A copy that had played hands on its position: the next one's URL changes, its kind does not.
    attempt = stepDown(attempt, copy('h264'), 4.5)!;
    expect([currentCandidate(attempt), candidateKind(attempt)]).toEqual([ORIGINAL + '#t=4.5', 'original']);
    expect(markBlocked(attempt, ORIGINAL + '#t=4.5', true)!.kinds).toEqual(attempt.kinds);
  });
  it('has no kind for the plain link alone, plain URL lists, while resolving or after failing', async () => {
    expect(candidateKind(resolvedAttempt(startAttempt(PLAIN, 'video', API), [{ url: PLAIN, kind: null }], 0))).toBeNull();
    expect(candidateKind(resolvedAttempt(startAttempt(PLAIN, 'video', API), [copy('h264'), ORIGINAL], 0))).toBeNull();
    expect(candidateKind(startAttempt(PLAIN, 'video', API))).toBeNull();
    const failed = stepDown(resolvedAttempt(startAttempt(PLAIN, 'video', API), [{ url: ORIGINAL, kind: 'original' }], 0), ORIGINAL)!;
    expect([failed.failed, candidateKind(failed)]).toEqual([true, null]);
    globalThis.fetch = (async () => { throw new Error('offline'); }) as typeof fetch;
    expect(await resolvePlaybackSources(PLAIN, 'image', API, new AbortController().signal)).toEqual([{ url: PLAIN, kind: null }]);
    expect(await resolvePlaybackSources(PLAIN, 'audio', API, new AbortController().signal)).toEqual([{ url: PLAIN, kind: null }]);
  });
});

describe('measuring a showing (copy reports)', () => {
  it('a reused element adds only the frames since it was last counted; reloaded counters count from zero', () => {
    const counted = new WeakMap<object, CountedFrames>();
    let totals = { droppedVideoFrames: 3, totalVideoFrames: 300 };
    const video = { currentSrc: 'https://api.example/media/a', getVideoPlaybackQuality: () => totals };
    expect(newFrames(counted, video)).toEqual({ dropped: 3, frames: 300 });
    expect(newFrames(counted, video)).toEqual({ dropped: 0, frames: 0 }); // the same showing sampled twice
    totals = { droppedVideoFrames: 5, totalVideoFrames: 540 };           // replayed in the next showing
    expect(newFrames(counted, video)).toEqual({ dropped: 2, frames: 240 });
    totals = { droppedVideoFrames: 0, totalVideoFrames: 60 };            // counters went back
    expect(newFrames(counted, video)).toEqual({ dropped: 0, frames: 60 });
    video.currentSrc = 'https://api.example/media/b'; totals = { droppedVideoFrames: 1, totalVideoFrames: 900 }; // another copy loaded
    expect(newFrames(counted, video)).toEqual({ dropped: 1, frames: 900 });
    expect(newFrames(counted, {})).toBeNull();
    expect(newFrames(counted, null)).toBeNull();
  });
  const clock = (start = 1000) => { let now = start; return { now: () => now, at: (ms: number) => { now = ms; } }; };
  it('load time, start time, step-downs, stalls with their time, duration and frames', () => {
    const time = clock(), meter = new ShowingMeter(time.now);
    meter.stepDown();
    meter.waiting(); // before the start: not a stall
    time.at(1300); meter.ready(); time.at(1350); meter.ready();
    time.at(1400); meter.started('h264'); meter.started('original');
    meter.hardware(true);
    time.at(2000); meter.waiting(); time.at(2100); meter.waiting(); time.at(2500); meter.playing();
    time.at(3000); meter.waiting(); time.at(3200); meter.playing(); meter.playing();
    time.at(6400);
    expect(meter.finish(false, { dropped: 30, frames: 150 })).toEqual({ kind: 'h264', stepDowns: 1, failed: false, loadMs: 300, startMs: 400, stalls: 2, stallMs: 700, dropped: 30, frames: 150, hw: true, durationMs: 5000 });
    expect(meter.finish(true, null)).toBeNull();
    meter.stepDown(); meter.waiting();
  });
  it('a start without a ready frame counts as loaded then', () => {
    const time = clock(0), meter = new ShowingMeter(time.now);
    time.at(900); meter.started('vp9');
    expect(meter.finish(false, null)).toMatchObject({ loadMs: 900, startMs: 900 });
  });
  it('an open stall counts until the end; dropped never exceeds frames; junk quality is ignored', () => {
    const time = clock(0), meter = new ShowingMeter(time.now);
    time.at(100); meter.started('vp9'); time.at(500); meter.waiting(); time.at(1500);
    expect(meter.finish(false, { dropped: 900, frames: 100 })).toMatchObject({ stalls: 1, stallMs: 1000, dropped: 100, frames: 100, hw: null });
    const other = new ShowingMeter(time.now); other.started('webp');
    expect(other.finish(false, { dropped: Number.NaN, frames: Number.NaN })).toMatchObject({ dropped: null, frames: null, startMs: 0 });
  });
  it('an intentional pause or end closes an open stall (the controller stopped it, nothing was buffering)', () => {
    const time = clock(0), meter = new ShowingMeter(time.now);
    time.at(100); meter.started('h264'); time.at(2000); meter.waiting(); time.at(2500); meter.stop(); time.at(9000);
    expect(meter.finish(false, null)).toMatchObject({ stalls: 1, stallMs: 500 });
  });
  it('a showing that never started: no kind, no start, no duration; hardware is only kept for a named copy', () => {
    const time = clock(), meter = new ShowingMeter(time.now);
    meter.hardware(false); meter.stepDown(); meter.stepDown(); time.at(9000);
    expect(meter.finish(true, null)).toEqual({ kind: null, stepDowns: 2, failed: true, loadMs: null, startMs: null, stalls: 0, stallMs: 0, dropped: null, frames: null, hw: null, durationMs: null });
  });
  it('hidden (not asked yet): step-downs and a final failure count, and it ends failed without a start (failed / no_start, never skipped)', () => {
    const time = clock(0), meter = new ShowingMeter(time.now, { asked: false });
    expect(meter.asked).toBe(false);
    time.at(300); meter.stepDown(); time.at(900); meter.stepDown(); time.at(1200);
    expect(meter.finish(true, null)).toMatchObject({ failed: true, stepDowns: 2, startMs: null, loadMs: null, kind: null });
    // A picture that loaded while hidden and was removed before the reveal never started showing.
    const removed = new ShowingMeter(time.now, { asked: false });
    time.at(1500); removed.ready(); removed.started('webp'); time.at(4000);
    expect(removed.finish(false, null)).toMatchObject({ failed: false, startMs: null, loadMs: 300, durationMs: null });
  });
  it('a copy that was ready or already playing at the reveal (the play request) started in 0 ms; duration counts from the reveal', () => {
    const time = clock(0), meter = new ShowingMeter(time.now, { asked: false });
    time.at(400); meter.ready(); time.at(450); meter.started('vp9');
    time.at(2000); meter.ask(); time.at(5000);
    expect(meter.finish(false, null)).toMatchObject({ loadMs: 400, startMs: 0, durationMs: 3000, kind: 'vp9' });
  });
  it('a timed video counts from its first play request', () => {
    const time = clock(0), meter = new ShowingMeter(time.now, { asked: false });
    time.at(2000); meter.ask(); time.at(2300); meter.ask(); time.at(2600); meter.started('h264');
    expect(meter.finish(false, null)?.startMs).toBe(600);
  });
  it('a playing copy that fails and is replaced: frames summed over both, kind and hardware become the replacement\'s, the first start kept', () => {
    const time = clock(0), meter = new ShowingMeter(time.now);
    time.at(500); const first = meter.started('h264'); meter.hardware(false, first);
    time.at(3000); meter.waiting();
    // The failing copy's frames are read before its element is reset, then the step-down.
    meter.quality({ dropped: 10, frames: 100 }); time.at(3400); meter.stepDown();
    expect(meter.awaitingStart).toBe(true);
    time.at(3500); meter.waiting(); // the replacement buffering before it plays is not a stall
    time.at(4000); const second = meter.started('original');
    expect(second).not.toBe(first);
    meter.hardware(true, first); // a late answer for the old copy changes nothing
    expect(meter.awaitingStart).toBe(false);
    time.at(8000);
    expect(meter.finish(false, { dropped: 5, frames: 50 })).toEqual({
      kind: 'original', stepDowns: 1, failed: false, loadMs: 500, startMs: 500, stalls: 1, stallMs: 400, dropped: 15, frames: 150, hw: null, durationMs: 7500
    });
    const named = new ShowingMeter(time.now); const copy = named.started('vp9'); named.stepDown(); named.hardware(true, named.started('hevc')); named.hardware(false, copy);
    expect(named.finish(false, null)).toMatchObject({ kind: 'hevc', hw: true, frames: null, dropped: null });
  });
  it('reads frame counts from a video and nothing from anything else', () => {
    expect(playbackQuality({ getVideoPlaybackQuality: () => ({ droppedVideoFrames: 3, totalVideoFrames: 90 }) })).toEqual({ dropped: 3, frames: 90 });
    expect(playbackQuality({ getVideoPlaybackQuality: () => { throw new Error('nope'); } })).toBeNull();
    expect(playbackQuality({})).toBeNull();
    expect(playbackQuality(null)).toBeNull();
  });
  it('hardware decode: only video copies are checked; no API means unknown; a settled answer is known at once', async () => {
    expect(await hardwareDecode('webp')).toBeNull();
    expect(await hardwareDecode('original')).toBeNull();
    expect(await hardwareDecode(null)).toBeNull();
    expect(knownHardwareDecode('webp')).toBeNull();
    expect(await hardwareDecode('h264')).toBeNull(); // node has no navigator.mediaCapabilities
    expect(knownHardwareDecode('h264')).toBeNull();
  });
  it('the page warms the three video checks once; copy choice (hardwareCodecs) reuses them', async () => {
    vi.resetModules();
    const asked: string[] = [];
    vi.stubGlobal('navigator', { mediaCapabilities: { decodingInfo: async ({ video }: { video: { contentType: string } }) => {
      asked.push(video.contentType);
      return { supported: true, powerEfficient: video.contentType.includes('vp09') || video.contentType.includes('avc1') };
    } } });
    try {
      const fresh = await import('./media-sources');
      expect(fresh.knownHardwareDecode('vp9')).toBeUndefined();
      fresh.prewarmHardwareDecode();
      await Promise.resolve(); await new Promise(resolve => setTimeout(resolve, 0));
      expect([fresh.knownHardwareDecode('vp9'), fresh.knownHardwareDecode('hevc'), fresh.knownHardwareDecode('h264')]).toEqual([true, false, true]);
      expect(await fresh.hardwareCodecs()).toEqual({ vp9: true, hevc: false });
      expect(asked).toHaveLength(3);
    } finally { vi.unstubAllGlobals(); vi.resetModules(); }
  });
  it('the payload carries the numbers, a play id and a short event id, never a URL', () => {
    const summary = { kind: 'vp9' as const, stepDowns: 0, failed: false, loadMs: 650, startMs: 400, stalls: 0, stallMs: 0, dropped: 1, frames: 300, hw: true, durationMs: 9000 };
    expect(copyReportPayload(ID, summary, 'p-1', 'ev-1')).toEqual({ assetId: ID, playId: 'p-1', eventId: 'ev-1', ...summary });
    expect(copyReportPayload(ID, summary, 'p-1', PLAIN)).not.toHaveProperty('eventId');
  });
});

describe('a copy that gets stuck while it plays', () => {
  const ranges = (...pairs: [number, number][]) => ({ length: pairs.length, start: (i: number) => pairs[i][0], end: (i: number) => pairs[i][1] });
  function tracker() {
    const { clock, advance, pending } = fakeClock();
    const log: string[] = [];
    const stalls = new StallTracker({ begin: () => log.push('begin'), end: () => log.push('end'), stuck: () => log.push('stuck') }, clock);
    const send = (...types: string[]) => { for (const type of types) stalls.event(type, false); };
    return { stalls, log, send, advance, pending };
  }
  it('counts a stall only after the copy played, once per waiting run, until it plays again', () => {
    const t = tracker();
    t.send('waiting'); // still loading: the start deadline's business, not a stall
    expect(t.log).toEqual([]);
    t.send('playing', 'waiting', 'waiting');
    expect([t.log, t.stalls.stalledNow]).toEqual([['begin'], true]);
    t.send('playing');
    expect([t.log, t.stalls.stalledNow]).toEqual([['begin', 'end'], false]);
  });
  it('a seek is never a stall, also when its `waiting` comes after the element already finished seeking', () => {
    const t = tracker();
    t.send('playing', 'seeking', 'waiting', 'seeked', 'playing'); // a loop's wrap or a resume at a position
    t.send('seeking', 'pause', 'waiting', 'seeked');               // a pause during a seek keeps it a seek
    expect(t.log).toEqual([]);
    t.send('waiting');                                             // after the seek: a real one
    expect(t.log).toEqual(['begin']);
    t.send('seeking');                                             // a seek closes an open stall
    expect(t.log).toEqual(['begin', 'end']);
  });
  it('hidden time, a pause on purpose and the end close a stall; a hidden page opens none', () => {
    const t = tracker();
    t.send('playing');
    t.stalls.event('waiting', true);
    expect(t.log).toEqual([]);
    t.send('waiting'); t.stalls.hide();
    t.send('waiting', 'pause');
    t.send('playing', 'waiting', 'ended');
    t.send('playing', 'waiting', 'emptied');
    expect(t.log).toEqual(['begin', 'end', 'begin', 'end', 'begin', 'end', 'begin', 'end']);
    expect(t.pending()).toBe(0);
  });
  it('calls a stall stuck only when no bytes arrived for STALL_MS; a slow download that still moves never is', () => {
    const t = tracker();
    t.send('playing', 'waiting');
    for (let i = 0; i < 10; i++) { t.advance(STALL_MS - 1); t.send('progress'); } // 35 s of trickling bytes
    expect(t.log).toEqual(['begin']);
    t.advance(STALL_MS - 1); expect(t.log).toEqual(['begin']);
    t.advance(1); expect(t.log).toEqual(['begin', 'stuck']);
    t.advance(60_000); expect(t.log).toEqual(['begin', 'stuck']);
    t.send('progress'); t.send('playing'); t.advance(60_000);
    expect(t.log).toEqual(['begin', 'stuck', 'end']);
  });
  it('another copy starts over: nothing played, no seek, no stall', () => {
    const t = tracker();
    t.send('playing', 'seeking', 'waiting');
    t.stalls.reset();
    t.send('waiting');
    expect(t.log).toEqual([]);
    t.send('playing', 'waiting');
    expect(t.log).toEqual(['begin']);
    t.stalls.reset();
    expect([t.log, t.pending()]).toEqual([['begin', 'end'], 0]);
  });
  it('measures what is buffered ahead of the playhead', () => {
    expect(bufferedAhead({ currentTime: 4, buffered: ranges([0, 2], [3.98, 6.5]) })).toBeCloseTo(2.5);
    expect(bufferedAhead({ currentTime: 6.5, buffered: ranges([0, 6.5]) })).toBe(0);
    expect(bufferedAhead({ currentTime: 1, buffered: ranges() })).toBe(0);
    expect(bufferedAhead(null)).toBe(0);
    expect(bufferedAhead({ currentTime: Number.NaN, buffered: ranges([0, 9]) })).toBe(0);
  });
  it('gives a stuck copy up only for another one, never for a transparent file, and only when the playhead ran dry', () => {
    const attempt = resolvedAttempt(startAttempt(PLAIN, 'video', API), playbackSources(all(), PLAIN, { vp9: true, hevc: true }), 0);
    const dry = { currentTime: 3, buffered: ranges([0, 3.2]) }, decoding = { currentTime: 3, buffered: ranges([0, 3 + STUCK_AHEAD_S]) };
    expect(leavesStuckCopy(attempt, dry)).toBe(true);
    expect(leavesStuckCopy(attempt, { ...dry, paused: true })).toBe(false);
    expect(leavesStuckCopy(attempt, { ...dry, seeking: true })).toBe(false);
    expect(leavesStuckCopy(attempt, decoding)).toBe(false);
    expect(leavesStuckCopy({ ...attempt, index: 3 }, dry)).toBe(false); // the last one plays on
    expect(leavesStuckCopy({ ...attempt, budget: false }, dry)).toBe(false); // not a trigger file
    const alpha = resolvedAttempt(startAttempt(PLAIN, 'video', API), playbackSources(all(true), PLAIN, NONE), 0);
    expect(alpha.alpha).toBe(true);
    expect(leavesStuckCopy(alpha, dry)).toBe(false);
  });
  it('the replacement resumes where the stuck copy was, keeping a time fragment\'s end', () => {
    const attempt = resolvedAttempt(startAttempt(`${PLAIN}#t=2,30`, 'video', API), playbackSources(all(), `${PLAIN}#t=2,30`, NONE), 0);
    expect(attempt.candidates[0]).toBe(`${copy('h264')}#t=2,30`);
    const next = stepDown(attempt, attempt.candidates[0], 12.5, undefined)!;
    expect(currentCandidate(next)).toBe(`${ORIGINAL}#t=12.5,30`);
    expect(withStartTime(`${ORIGINAL}#t=2,8`, 9)).toBe(`${ORIGINAL}#t=9`);
    expect(withStartTime(`${ORIGINAL}#t=,8`, 1)).toBe(`${ORIGINAL}#t=1,8`);
  });
  it('after a stuck copy, the next one gets STALL_MS to play and the last one no deadline (a slow original is not cut off)', () => {
    const FILE = { url: PLAIN };
    const { clock, advance, pending } = fakeClock();
    const expired: string[] = [];
    const watch = new StallWatch(token => expired.push(token.url), clock);
    watch.begin(FILE); watch.watch(FILE, 0, 3, copy('vp9'));
    watch.event('playing'); advance(20_000);
    watch.restart(true);
    watch.watch(FILE, 1, 3, copy('h264'));
    advance(STALL_MS - 1); expect(expired).toEqual([]);
    advance(1); expect(expired).toEqual([copy('h264')]);
    watch.restart();
    watch.watch(FILE, 2, 3, ORIGINAL);
    advance(120_000); expect([expired, pending()]).toEqual([[copy('h264')], 0]);
    watch.watch({ url: 'unrelated' }, 0, 1, ORIGINAL);
    expect(watch.watching).toBe(true);
    // A copy that played and then failed with an error still gives the original ORIGINAL_RESERVE_MS.
    const NEXT = { url: PLAIN };
    watch.begin(NEXT); watch.watch(NEXT, 0, 2, copy('h264')); watch.event('playing');
    watch.restart(); watch.watch(NEXT, 1, 2, ORIGINAL);
    advance(ORIGINAL_RESERVE_MS); expect(expired).toEqual([copy('h264'), ORIGINAL]);
  });
  it('a transparent VP9 copy reports software decoding', async () => {
    expect(knownHardwareDecode('vp9', true)).toBe(false);
    expect(await hardwareDecode('vp9', true)).toBe(false);
    expect(knownHardwareDecode('original', true)).toBeNull();
  });
});

describe('asking a plain trigger\'s copies with its details', () => {
  const BODY = all();
  function prefetch() {
    let now = 0;
    const asked: { url: string; signal: AbortSignal }[] = [];
    const early = new SourcesPrefetch(() => now, async (url, signal) => { asked.push({ url, signal }); return BODY; });
    return { early, asked, at: (ms: number) => { now = ms; } };
  }
  it('hands the answer only to its own event\'s players, for exactly the same file, while fresh', async () => {
    const p = prefetch();
    p.early.start('ev-1', PLAIN, 'video', API);
    p.early.start('ev-1', PLAIN, 'video', API); // asked once
    expect(p.asked.map(item => item.url)).toEqual([`${API}/media/${ID}/sources?k=sig`]);
    expect(p.early.take('ev-2', PLAIN)).toBeNull();
    expect(p.early.take(null, PLAIN)).toBeNull();
    expect(p.early.take('ev-1', `${API}/media/${ID}?k=other`)).toBeNull();
    p.at(EARLY_SOURCES_MAX_AGE_MS);
    expect(await p.early.take('ev-1', PLAIN)).toBe(BODY);
    p.at(EARLY_SOURCES_MAX_AGE_MS + 1);
    expect(p.early.take('ev-1', PLAIN)).toBeNull(); // too old: the player asks itself
  });
  it('asks nothing for audio or links without copies; the event\'s end aborts and forgets its lookup', () => {
    const p = prefetch();
    p.early.start('a', PLAIN, 'audio', API);
    p.early.start('b', 'https://clips.example.test/a.mp4', 'video', API);
    expect([p.asked.length, p.early.size]).toEqual([0, 0]);
    p.early.start('c', PLAIN, 'image', API);
    p.early.drop('c');
    expect([p.asked[0].signal.aborted, p.early.size, p.early.take('c', PLAIN)]).toEqual([true, 0, null]);
    p.early.start('d', PLAIN, 'video', API); p.early.start('e', PLAIN, 'video', API);
    p.early.clear();
    expect(p.asked.slice(1).map(item => item.signal.aborted)).toEqual([true, true]);
  });
  it('holds at most 64 lookups (the oldest goes)', () => {
    const p = prefetch();
    for (let i = 0; i < 70; i++) p.early.start(`ev-${i}`, PLAIN, 'video', API);
    expect(p.early.size).toBe(64);
    expect(p.asked.filter(item => item.signal.aborted)).toHaveLength(6);
    expect(p.early.take('ev-0', PLAIN)).toBeNull();
    expect(p.early.take('ev-69', PLAIN)).not.toBeNull();
  });
  it('a player with an early answer does not ask again; an early failure plays the plain link', async () => {
    let asked = 0;
    globalThis.fetch = (async () => { asked++; return new Response('{}'); }) as typeof fetch;
    const signal = new AbortController().signal;
    expect((await resolvePlaybackSources(PLAIN, 'video', API, signal, Promise.resolve(BODY))).map(source => source.url)).toEqual([copy('h264'), ORIGINAL]);
    expect(await resolvePlaybackSources(PLAIN, 'video', API, signal, Promise.resolve(null))).toEqual([{ url: PLAIN, kind: null }]);
    expect(asked).toBe(0);
    expect((await resolvePlaybackSources(PLAIN, 'image', API, signal, null)).map(source => source.url)).toEqual([PLAIN]); // its own lookup ('{}' = no answer)
    expect(asked).toBe(1);
  });
});
