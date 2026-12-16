import assert from 'node:assert/strict';
import test from 'node:test';
import fs from 'node:fs';
import vm from 'node:vm';
const source = fs.readFileSync(new URL('./public/dimafx-player.js', import.meta.url), 'utf8');

type Listener = (event?: unknown) => void;
interface FakeNode {
  tag: string; textContent: string; removed: boolean; src?: string; listeners: Record<string, Listener>;
  [key: string]: unknown;
}
interface SourcesCall { url: string; options: { mediaType: string; onFailed: () => void; onStarted?: (url: string) => void; onEnd?: (summary: unknown) => void } }

/** The OBS page in a sandbox: fake socket, timers and DOM; `sources` adds a fake copy chooser (media-sources.js). */
function fixture({ sources = false, container = true, play = () => Promise.resolve() }: { sources?: boolean; container?: boolean; play?: () => Promise<void> } = {}) {
  const handlers = new Map<string, (data?: unknown) => void>();
  const events: { name: string; data: { triggerID?: string; status?: string; captions?: boolean } }[] = [];
  const actions: string[] = [];
  const timers = new Map<number, { fn: () => void; ms: number }>();
  const sourcesCalls: SourcesCall[] = [];
  let nextTimer = 0;
  const nodes: FakeNode[] = [];
  const window: Record<string, unknown> = { location: { pathname: '/overlays/dimafx/42', search: '?token=fixture' } };
  if (sources) window.DimaMediaSources = {
    // Like media-sources.js: the src is set only after the /sources lookup, which the test answers by hand.
    play: (_element: FakeNode, url: string, options: SourcesCall['options']) => { sourcesCalls.push({ url, options }); return { cancel: () => actions.push('cancel') }; },
    copyReport: () => null,
  };
  const sandbox = {
    window, URLSearchParams,
    localStorage: { getItem: () => null, setItem: () => {} },
    io: () => ({ connected: true, on: (name: string, fn: (data?: unknown) => void) => handlers.set(name, fn), emit: (name: string, data: { status?: string }) => { actions.push(`ack:${data?.status || ''}`); events.push({ name, data }); } }),
    setTimeout: (fn: () => void, ms: number) => { const id = ++nextTimer; timers.set(id, { fn, ms }); return id; },
    clearTimeout: (id: number) => timers.delete(id),
    document: {
      getElementById: () => (container ? { appendChild: () => {} } : null),
      createElement: (tag: string) => {
        const node: FakeNode = { tag, textContent: '', removed: false, style: {}, listeners: {},
          setAttribute: () => {}, removeAttribute: (name: string) => { if (name === 'src') { actions.push('removeSrc'); delete node.src; } }, load: () => actions.push('load'),
          addEventListener: (name: string, fn: Listener) => { node.listeners[name] = fn; },
          removeEventListener: (name: string, fn: Listener) => { if (node.listeners[name] === fn) delete node.listeners[name]; },
          pause: () => actions.push('pause'), play: () => { actions.push('play'); return play(); }, remove: () => { node.removed = true; },
        };
        nodes.push(node); return node;
      },
    },
  };
  vm.runInNewContext(source, sandbox);
  const send = (extra = {}) => handlers.get('dimafx-play')!({ triggerID: 'job', url: 'https://fixture.invalid/media', mediaType: 'audio/mpeg', timeoutMs: 4000, ...extra });
  return { handlers, events, actions, timers, nodes, sourcesCalls, play: send };
}
const flush = () => new Promise(resolve => setImmediate(resolve));

test('player announces caption support and displays the Twitch name/text using textContent', () => {
  const f = fixture(); f.handlers.get('connect')!();
  assert.equal(f.events[0].data.captions, true);
  f.play({ viewer: { name: 'Viewer <name>', text: '<script>hello</script>' } });
  assert.equal(f.nodes[1].textContent, 'Viewer <name>: “<script>hello</script>”');
  f.nodes[0].listeners.ended();
  assert.equal(f.nodes[1].removed, true); assert.equal(f.events.at(-1)?.data.status, 'completed');
  assert.ok(f.actions.indexOf('pause') < f.actions.indexOf('ack:completed'));
});
test('media error remains failed across redeliveries; stop removes caption and acknowledges skipped', () => {
  const f = fixture(); f.play({ viewer: { name: 'Viewer', text: 'Hi' } });
  f.nodes[0].listeners.error();
  assert.equal(f.events.at(-1)?.data.status, 'failed'); assert.equal(f.nodes[1].removed, true);
  f.play(); assert.equal(f.nodes.length, 2); assert.equal(f.events.at(-1)?.data.status, 'failed');
  const second = fixture(); second.play({ viewer: { name: 'Viewer', text: 'Hi' } });
  second.handlers.get('dimafx-stop')!({ triggerID: 'job', reason: 'removed_by_broadcaster' });
  assert.equal(second.nodes[0].removed, true); assert.equal(second.nodes[1].removed, true);
  assert.equal(second.events.at(-1)?.data.status, 'skipped');
});
test('images use the item duration; watchdog stops media before reporting failure', () => {
  const f = fixture(); f.play({ mediaType: 'image/gif', durationMs: 1234 }); f.nodes[0].listeners.load();
  const imageTimer = [...f.timers.values()].find(timer => timer.ms === 1234); assert.ok(imageTimer); imageTimer.fn();
  assert.equal(f.events.at(-1)?.data.status, 'completed');
  const second = fixture(); second.play();
  [...second.timers.values()][0].fn();
  assert.equal(second.events.at(-1)?.data.status, 'failed'); assert.equal(second.nodes[0].removed, true);
  assert.ok(second.actions.indexOf('pause') < second.actions.indexOf('ack:failed'));
});
test('with the copy chooser the player never calls play() itself (the src comes after the /sources lookup)', () => {
  const f = fixture({ sources: true });
  f.play({ mediaType: 'video/mp4', url: 'https://api.domdimabot.com/media/0123456789abcdef01234567' });
  assert.equal(f.sourcesCalls.length, 1);
  assert.equal(f.nodes[0].autoplay, true, 'the element starts by itself once the chooser sets its src');
  assert.ok(!f.actions.includes('play'));
  assert.equal(f.events.length, 0, 'no failure before the lookup answered');
  // The chooser's last candidate failed: reported once, as failed.
  f.sourcesCalls[0].options.onFailed();
  assert.equal(f.events.at(-1)?.data.status, 'failed'); assert.equal(f.events.length, 1);
});
test('a skip cancels the copy chooser before the file is dropped, then stops the media, then acknowledges', () => {
  const f = fixture({ sources: true });
  f.play({ mediaType: 'video/mp4' });
  f.handlers.get('dimafx-stop')!({ triggerID: 'job', reason: 'removed_by_broadcaster' });
  const order = ['cancel', 'pause', 'removeSrc', 'ack:skipped'].map(action => f.actions.indexOf(action));
  assert.ok(order.every(index => index >= 0), f.actions.join(','));
  assert.deepEqual([...order].sort((a, b) => a - b), order, f.actions.join(','));
  // A late failure from the chooser after the skip changes nothing.
  f.sourcesCalls[0].options.onFailed();
  assert.equal(f.events.filter(event => event.name === 'dimafx-ended').length, 1);
});
test('a picture through the copy chooser shows for the item duration (5 s without one) from its start', () => {
  for (const [durationMs, expected] of [[2500, 2500], [0, 5000]]) {
    const f = fixture({ sources: true });
    f.play({ mediaType: 'image/webp', durationMs });
    assert.ok(![...f.timers.values()].some(timer => timer.ms === expected), 'the duration counts from the start, not the delivery');
    f.sourcesCalls[0].options.onStarted!('https://fixture.invalid/copy');
    const shown = [...f.timers.values()].find(timer => timer.ms === expected); assert.ok(shown); shown.fn();
    assert.equal(f.events.at(-1)?.data.status, 'completed');
    assert.ok(f.actions.indexOf('cancel') < f.actions.indexOf('removeSrc'));
  }
});
test('the plain fallback drops its listeners before the file goes, so a late error is not a second report', () => {
  const f = fixture();
  f.play();
  assert.ok(f.actions.includes('play'), 'the plain link is played right away');
  const lateError = f.nodes[0].listeners.error;
  f.nodes[0].listeners.ended();
  assert.equal(f.nodes[0].listeners.error, undefined);
  assert.equal(f.nodes[0].listeners.playing, undefined);
  lateError();
  assert.deepEqual(f.events.filter(event => event.name === 'dimafx-ended').map(event => event.data.status), ['completed']);
});
test('the plain fallback reports a refused play() as a failure', async () => {
  const f = fixture({ play: () => Promise.reject(new Error('NotAllowedError')) });
  f.play();
  await flush();
  assert.equal(f.events.at(-1)?.data.status, 'failed');
  assert.ok(f.actions.indexOf('pause') < f.actions.indexOf('ack:failed'));
});
test('malformed attribution or a page without its player box fails without playing anything', () => {
  for (const viewer of [{ name: '', text: 'Hi' }, { name: 'Viewer', text: 7 }, { name: ' ', text: 'Hi' }]) {
    const f = fixture(); f.play({ viewer });
    assert.equal(f.events.at(-1)?.data.status, 'failed');
    assert.ok(!f.actions.includes('play')); assert.ok(!f.nodes.some(node => node.tag === 'div'));
  }
  const boxless = fixture({ container: false }); boxless.handlers.get('connect')!();
  assert.equal(boxless.events[0].data.captions, false, 'no captions without the player box');
  boxless.play({ viewer: { name: 'Viewer', text: 'Hi' } });
  assert.equal(boxless.events.at(-1)?.data.status, 'failed'); assert.equal(boxless.nodes.length, 0);
});
test('older receipts (a bare timestamp) still acknowledge a redelivery as played', () => {
  const handlers = new Map<string, (data?: unknown) => void>();
  const events: { data: { status?: string } }[] = [];
  vm.runInNewContext(source, {
    window: { location: { pathname: '/overlays/dimafx/42', search: '' } }, URLSearchParams, setTimeout, clearTimeout,
    localStorage: { getItem: () => JSON.stringify({ old: Date.now() }), setItem: () => {} },
    io: () => ({ on: (name: string, fn: (data?: unknown) => void) => handlers.set(name, fn), emit: (_name: string, data: { status?: string }) => events.push({ data }) }),
    document: { getElementById: () => ({ appendChild: () => {} }), createElement: () => { throw new Error('must not play again'); } },
  });
  handlers.get('dimafx-play')!({ triggerID: 'old', url: 'https://fixture.invalid/media', mediaType: 'audio/mpeg' });
  assert.equal(events.at(-1)?.data.status, 'completed');
});
