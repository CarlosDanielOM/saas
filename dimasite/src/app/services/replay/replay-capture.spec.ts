import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ReplayCapture, type ReplayStopReason } from './replay-capture';
import { REPLAY_LIMITS, isValidReplayBatch, replaySessionIdFromBytes, type ReplayBatch } from './replay-contract';

interface Harness {
  capture: ReplayCapture;
  sent: ReplayBatch[];
  stops: ReplayStopReason[];
  setAllowed: (value: boolean) => void;
  failNext: () => void;
}

let sessions = 0;

function harness(): Harness {
  const sent: ReplayBatch[] = [];
  const stops: ReplayStopReason[] = [];
  let allowed = true;
  let fail = false;
  const capture = new ReplayCapture({
    win: window,
    version: 3,
    send: async (batch) => {
      if (fail) return false;
      sent.push(JSON.parse(JSON.stringify(batch)) as ReplayBatch);
      return true;
    },
    allowed: () => allowed,
    onStop: (reason) => stops.push(reason),
    newSessionId: () => replaySessionIdFromBytes(new Uint8Array(16).fill(++sessions)),
    now: () => Date.now(),
    boxes: () => [{ role: 'button', x: 10, y: 10, w: 100, h: 50 }]
  });
  return { capture, sent, stops, setAllowed: (value) => (allowed = value), failNext: () => (fail = true) };
}

function page(markup: string): HTMLElement {
  const root = document.createElement('main');
  root.innerHTML = markup;
  document.body.appendChild(root);
  return root;
}

function click(el: Element, x = 512, y = 384): void {
  el.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, clientX: x, clientY: y, detail: 1 }));
}

const frames = (sent: ReplayBatch[]) => sent.flatMap((batch) => batch.frames);
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

function setVisibility(state: 'visible' | 'hidden'): void {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
  document.dispatchEvent(new Event('visibilitychange'));
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date('2026-12-15T12:00:00Z'));
  setVisibility('visible');
});

afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = '';
});

describe('replay capture', () => {
  it('starts with an open frame, records clicks and sends one valid batch', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('dashboard');
    await wait(400);
    click(root.querySelector('#b')!, 256, 192);
    await wait(150);
    click(root.querySelector('#b')!, 768, 576);
    expect(sent).toHaveLength(0);
    await wait(REPLAY_LIMITS.flushDelayMs);
    expect(sent).toHaveLength(1);
    const batch = sent[0];
    expect(isValidReplayBatch(batch)).toBe(true);
    expect(batch.version).toBe(3);
    expect(batch.frames.map((f) => [f.seq, f.kind, f.page])).toEqual([[0, 'open', 'dashboard'], [1, 'click', 'dashboard'], [2, 'click', 'dashboard']]);
    expect([batch.frames[1].x, batch.frames[1].y]).toEqual([250, 250]);
    expect([batch.frames[2].x, batch.frames[2].y]).toEqual([750, 750]);
    expect(batch.frames[0].x + batch.frames[0].y).toBe(0);
    expect(batch.frames.every((f, i, all) => i === 0 || f.ms >= all[i - 1].ms)).toBe(true);
    capture.dispose();
  });

  it('never records typing, text values or private zones', async () => {
    const root = page(`
      <input id="name" value="" /><input id="box" type="checkbox" />
      <div data-replay-private><button id="secret" type="button"></button></div>
      <textarea id="editor"></textarea>
    `);
    const { capture, sent } = harness();
    capture.show('commands');
    await wait(400);
    const name = root.querySelector<HTMLInputElement>('#name')!;
    name.value = 'my secret command';
    name.dispatchEvent(new KeyboardEvent('keydown', { key: 's', bubbles: true }));
    name.dispatchEvent(new Event('input', { bubbles: true }));
    name.dispatchEvent(new Event('change', { bubbles: true }));
    click(root.querySelector('#secret')!);
    click(root.querySelector('#editor')!);
    const box = root.querySelector<HTMLInputElement>('#box')!;
    box.checked = true;
    box.dispatchEvent(new Event('change', { bubbles: true }));
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs);
    expect(frames(sent).map((f) => f.kind)).toEqual(['open', 'change']);
    expect(JSON.stringify(sent)).not.toMatch(/secret|true|editor|"name"/);
  });

  it('pauses during navigation and keeps the session on the next safe page', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('dashboard');
    await wait(400);
    capture.pause();
    click(root.querySelector('#b')!);
    capture.show('triggers');
    await wait(400);
    click(root.querySelector('#b')!);
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs);
    const all = frames(sent);
    expect(all.map((f) => [f.kind, f.page])).toEqual([['open', 'dashboard'], ['open', 'triggers'], ['click', 'triggers']]);
    expect(all.map((f) => f.seq)).toEqual([0, 1, 2]);
    expect(new Set(sent.map((b) => b.session)).size).toBe(1);
  });

  it('records the open first when an action beats the open delay', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('tts');
    click(root.querySelector('#b')!);
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs);
    expect(frames(sent).map((f) => [f.seq, f.kind])).toEqual([[0, 'open'], [1, 'click']]);
  });

  it('stops for good on a failed request and drops the rest', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent, stops, failNext } = harness();
    capture.show('dashboard');
    await wait(400);
    failNext();
    click(root.querySelector('#b')!);
    await wait(REPLAY_LIMITS.flushDelayMs);
    expect(stops).toEqual(['failed']);
    expect(capture.isDisposed).toBe(true);
    click(root.querySelector('#b')!);
    await wait(REPLAY_LIMITS.flushDelayMs * 2);
    expect(sent).toHaveLength(0);
  });

  it('checks consent and identity before every request', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent, stops, setAllowed } = harness();
    capture.show('dashboard');
    await wait(400);
    click(root.querySelector('#b')!);
    setAllowed(false);
    await wait(REPLAY_LIMITS.flushDelayMs);
    expect(sent).toHaveLength(0);
    expect(stops).toEqual(['blocked']);
  });

  it('drops queued frames when disposed and stops listening after leave', async () => {
    const root = page('<button id="b" type="button"></button>');
    const first = harness();
    first.capture.show('dashboard');
    await wait(400);
    click(root.querySelector('#b')!);
    first.capture.dispose();
    await wait(REPLAY_LIMITS.flushDelayMs * 2);
    expect(first.sent).toHaveLength(0);

    const second = harness();
    second.capture.show('dashboard');
    await wait(400);
    second.capture.leave();
    click(root.querySelector('#b')!);
    await wait(REPLAY_LIMITS.flushDelayMs * 2);
    expect(frames(second.sent).map((f) => f.kind)).toEqual(['open']);
  });

  it('batches at most 12 frames, spaces requests and rotates sessions at 600 frames', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('dashboard');
    await wait(400);
    for (let i = 0; i < 640; i++) {
      click(root.querySelector('#b')!, (i * 37) % 1024, (i * 53) % 768);
      await wait(300);
    }
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs * 4);
    expect(sent.every((batch) => batch.frames.length <= REPLAY_LIMITS.framesPerBatch && isValidReplayBatch(batch))).toBe(true);
    const bySession = new Map<string, number[]>();
    for (const batch of sent) bySession.set(batch.session, [...(bySession.get(batch.session) ?? []), ...batch.frames.map((f) => f.seq)]);
    expect(bySession.size).toBe(2);
    const [firstSeqs, secondSeqs] = [...bySession.values()];
    expect(firstSeqs).toEqual(Array.from({ length: 600 }, (_, i) => i));
    expect(secondSeqs[0]).toBe(0);
    const second = sent.filter((batch) => batch.session === [...bySession.keys()][1]).flatMap((batch) => batch.frames);
    expect(second[0].kind).toBe('open');
    expect(frames(sent).filter((f) => f.kind === 'click')).toHaveLength(640);
  });

  it('drops queued interactions on hide and never opens a hidden session', async () => {
    const root = page('<button id="hidden-press" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('commands');
    window.dispatchEvent(new Event('scroll'));
    setVisibility('hidden');
    click(root.querySelector('#hidden-press')!);
    await wait(6000);
    expect(sent).toHaveLength(0);
    setVisibility('visible');
    await wait(400);
    capture.leave();
    await wait(5000);
    expect(frames(sent).map(f => f.kind)).toEqual(['open']);
    capture.dispose();
  });

  it('ends the session after 5 idle minutes and when the tab is hidden', async () => {
    const root = page('<button id="b" type="button"></button>');
    const { capture, sent } = harness();
    capture.show('dashboard');
    await wait(400);
    click(root.querySelector('#b')!);
    await wait(REPLAY_LIMITS.idleMs + 1000);
    click(root.querySelector('#b')!);
    setVisibility('hidden');
    await wait(REPLAY_LIMITS.minPostGapMs * 2);
    setVisibility('visible');
    await wait(400);
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs * 2);
    const sessionsSeen = [...new Set(sent.map((b) => b.session))];
    expect(sessionsSeen).toHaveLength(3);
    const kindsBySession = sessionsSeen.map((id) => sent.filter((b) => b.session === id).flatMap((b) => b.frames.map((f) => f.kind)));
    expect(kindsBySession).toEqual([['open', 'click'], ['open', 'click'], ['open']]);
  });

  it('records generic errors without details, at most one every 2 seconds', async () => {
    page('');
    const { capture, sent } = harness();
    capture.show('clips');
    await wait(400);
    capture.noteError();
    capture.noteError();
    await wait(2100);
    capture.noteError();
    capture.leave();
    await wait(REPLAY_LIMITS.minPostGapMs);
    expect(frames(sent).map((f) => f.kind)).toEqual(['open', 'error', 'error']);
  });
});
