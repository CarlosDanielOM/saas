import { afterEach, describe, expect, it } from 'vitest';
import { START_BUDGET_MS, STALL_TIMEOUT_MS, StallWatch, currentCandidate, hasNextCandidate, mediaSourcesUrl, playbackCandidates, readMediaSources, resolvePlaybackCandidates, resolvedAttempt, startAttempt, stepDown, withStartTime, type MediaSources, type StallClock } from './media-sources';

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

describe('replacing a copy that stalls without an error', () => {
  const FILE = { url: PLAIN };
  it('replaces a copy with no first frame after 3.5 s, and leaves one that showed it', () => {
    const { clock, advance } = fakeClock();
    let stalls = 0;
    const watch = new StallWatch(() => stalls++, clock);
    watch.begin(FILE); advance(200); // the /sources lookup
    watch.watch(FILE);
    advance(STALL_TIMEOUT_MS - 1); expect(stalls).toBe(0);
    advance(1); expect(stalls).toBe(1);
    expect(watch.watching).toBe(false);
    watch.watch(FILE); advance(1000); watch.settle();
    advance(10_000); expect(stalls).toBe(1);
  });
  it('replaces copies only while a full window fits in the 8 s start budget', () => {
    const { clock, advance, pending } = fakeClock();
    let stalls = 0;
    const watch = new StallWatch(() => stalls++, clock);
    watch.begin(FILE); advance(1500); // a slow lookup
    watch.watch(FILE); advance(STALL_TIMEOUT_MS); expect(stalls).toBe(1); // at 5 s
    watch.watch(FILE); // 5 s + 3.5 s > 8 s: not watched
    expect(watch.watching).toBe(false); expect(pending()).toBe(0);
    advance(20_000); expect(stalls).toBe(1);
    expect(1500 + 2 * STALL_TIMEOUT_MS).toBeGreaterThan(START_BUDGET_MS);
  });
  it('stands still while waiting for a tap, then resumes with the time that was left', () => {
    const { clock, advance } = fakeClock();
    let stalls = 0;
    const watch = new StallWatch(() => stalls++, clock);
    watch.watch(FILE); advance(2000);
    watch.pause(); advance(60_000); expect(stalls).toBe(0);
    watch.resume(); advance(STALL_TIMEOUT_MS - 2000 - 1); expect(stalls).toBe(0);
    advance(1); expect(stalls).toBe(1);
    // The minute spent waiting did not use up the budget: the next copy is still watched.
    watch.watch(FILE); expect(watch.watching).toBe(true);
  });
  it('a copy mounted while paused waits for the resume; a new file starts a new budget; stop leaves no timer', () => {
    const { clock, advance, pending } = fakeClock();
    let stalls = 0;
    const watch = new StallWatch(() => stalls++, clock);
    watch.watch(FILE); watch.pause(); watch.watch(FILE);
    expect(pending()).toBe(0);
    watch.resume(); expect(pending()).toBe(1);
    advance(7000); expect(stalls).toBe(1);
    watch.watch(FILE); expect(watch.watching).toBe(false); // 7 s spent on this file
    watch.watch({ url: PLAIN + '&next' }); expect(watch.watching).toBe(true); // another file: a fresh budget
    watch.stop(); expect(pending()).toBe(0);
    advance(10_000); expect(stalls).toBe(1);
  });
});
