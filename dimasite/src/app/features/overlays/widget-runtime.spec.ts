import { afterEach, describe, expect, it, vi } from 'vitest';
import { buildFrameDocument, rewriteMedia, rewriteValues, substitute, type WidgetBundle } from './widget-runtime/frame-document';
import { dimaSdk } from './widget-runtime/dima-sdk';
import { FrameHub } from './widget-runtime/frame-hub';
import { seShim } from './widget-runtime/se-shim';
import { testAlert, testChat } from './widget-runtime/test-events';

const bundle = (engine: 'dima' | 'streamelements', extra: Partial<WidgetBundle> = {}): WidgetBundle => ({
  widgetId: 'a'.repeat(24), revision: 1, engine, uses: ['chat'], html: '<p data-x="{color}">{{ name }}</p>', css: '.a { color: {color}; } .b { x: { }; }',
  js: 'const c = "{color}"; const s = "</script><b>";', media: {}, ...extra
});
const scripts = { sdk: 'function sdk(){/*SDK*/}', shim: '/*SHIM*/', jquery: '/*JQUERY*/' };
const boot = { exec: 'run-1', origin: 'https://domdimabot.com' };

describe('custom widget frame document', () => {
  it('substitutes {key} and {{key}} for known settings only, like StreamElements', () => {
    expect(substitute('a {x} b {{ y }} c { } d {missing} e {list}', { x: 1, y: 'two', list: ['p', 'q'] })).toBe('a 1 b two c { } d {missing} e p,q');
    expect(substitute('{n}', { n: null })).toBe('');
  });
  it('rewrites copied media URLs (longest first)', () => {
    expect(rewriteMedia('url(https://cdn.x/a.png) https://cdn.x/a.png.webm', { 'https://cdn.x/a.png': 'L1', 'https://cdn.x/a.png.webm': 'L2' })).toBe('url(L1) L2');
    // URLs are matched literally, never as patterns.
    expect(rewriteMedia('https://cdn.x/a+b.png?v=1 https://cdn.xa+b.png', { 'https://cdn.x/a+b.png?v=1': 'L3' })).toBe('L3 https://cdn.xa+b.png');
    expect(rewriteMedia('nothing here', {})).toBe('nothing here');
  });
  it('rewrites setting values, keeping parts without copied files (and every key) as they were', () => {
    const media = { 'https://cdn.x/a.png': 'L1' };
    const untouched = { n: 1, list: ['x', { y: true }] }, values = JSON.parse('{"img":"https://cdn.x/a.png","__proto__":"https://cdn.x/a.png","deep":[{"src":"https://cdn.x/a.png"}]}');
    Object.assign(values, { untouched });
    const out = rewriteValues(values, media);
    expect(JSON.stringify(out)).toBe('{"img":"L1","__proto__":"L1","deep":[{"src":"L1"}],"untouched":{"n":1,"list":["x",{"y":true}]}}');
    expect(Object.getPrototypeOf(out)).toBe(Object.prototype);
    expect(out['untouched']).toBe(untouched);
    expect(values['img']).toBe('https://cdn.x/a.png'); // the input is never changed
    expect(rewriteValues(untouched, media)).toBe(untouched);
    expect(rewriteValues(values, {})).toBe(values);
  });
  it('reuses the template without retaining field values or an earlier code edit', () => {
    const source = bundle('streamelements');
    source.html = '<p>{name}</p>';
    expect(buildFrameDocument(source, { name: 'first' }, scripts, boot)).toContain('<p>first</p>');
    expect(buildFrameDocument(source, { name: 'next' }, scripts, boot)).toContain('<p>next</p>');
    source.html = '<div>{name}</div>';
    expect(buildFrameDocument(source, { name: 'last' }, scripts, boot)).toContain('<div>last</div>');
  });
  it('builds the same document every time (scripts made safe once)', () => {
    const tricky = { sdk: 'function sdk(){return "</script><!--"}', shim: '/*SHIM</SCRIPT>*/', jquery: '/*JQ<!--*/' };
    const first = buildFrameDocument(bundle('streamelements'), { color: 'red', name: 'Ana' }, tricky, boot);
    expect(buildFrameDocument(bundle('streamelements'), { color: 'red', name: 'Ana' }, { ...tricky }, boot)).toBe(first);
    expect(first).toContain('return "<\\/script><\\!--"');
    expect(first).toContain('/*SHIM<\\/SCRIPT>*/');
    expect(first).toContain('/*JQ<\\!--*/');
  });
  it('orders scripts and substitutes per engine, without letting values close our tags', () => {
    const se = buildFrameDocument(bundle('streamelements'), { color: 'red', name: 'Ana' }, scripts, boot);
    expect(se).toContain('(function sdk(){/*SDK*/})(window, {"exec":"run-1","fields":{"color":"red","name":"Ana"}});');
    expect(se).toContain('<base href="https://domdimabot.com/">');
    expect(se).toContain("object-src 'none'; form-action 'none'");
    expect(se.indexOf('/*SDK*/')).toBeLessThan(se.indexOf('/*JQUERY*/'));
    expect(se.indexOf('/*JQUERY*/')).toBeLessThan(se.indexOf('/*SHIM*/'));
    expect(se).toContain('<p data-x="red">Ana</p>');
    expect(se).toContain('.a { color: red; } .b { x: { }; }');
    expect(se).toContain('const c = "red"');
    expect(se).toContain('<\\/script><b>');
    expect(se.match(/<\/script>/g)!.length).toBe(6);
    // Early inline onerror handlers wait for the widget's script (held before the widget's HTML, released after its script).
    expect(se.indexOf('__dimaReleaseErrors')).toBeLessThan(se.indexOf('<p data-x'));
    expect(se.lastIndexOf('window.__dimaReleaseErrors&&')).toBeGreaterThan(se.indexOf('const c = "red"'));
    const dima = buildFrameDocument(bundle('dima'), { color: 'red', name: 'Ana' }, scripts, boot);
    expect(dima).not.toContain('/*JQUERY*/');
    expect(dima).not.toContain('/*SHIM*/');
    expect(dima).toContain('const c = "{color}"');
    const evil = buildFrameDocument(bundle('streamelements', { css: '.a{color:{color}}' }), { color: 'x</style><script>alert(1)</script>' }, scripts, boot);
    expect(evil).not.toContain('"fields":{"color":"x</');
    expect(evil).toContain('<\\/style>');
  });
});

describe('Dima SDK and StreamElements layer (inside a fake frame)', () => {
  const host: { data: Record<string, unknown> }[] = [];
  const onHost = (event: MessageEvent) => { if (event.data?.dima === 1) host.push({ data: event.data }); };
  const send = (data: Record<string, unknown>, exec = 'run-1') => window.dispatchEvent(new MessageEvent('message', { source: window, data: { dima: 1, exec, ...data } }));
  afterEach(() => { window.removeEventListener('message', onHost); });

  it('Dima.state: the value known when the frame started, then changes, per name', async () => {
    // A fake frame window of its own (the SDK installs a read-only Dima once per window).
    const handlers: ((event: unknown) => void)[] = [], parent = { postMessage: () => {} };
    const win: Record<string, unknown> = { parent, console: {}, setInterval: () => 0, setTimeout: (fn: () => void) => setTimeout(fn, 0), clearTimeout: () => {},
      addEventListener: (type: string, fn: (event: unknown) => void) => { if (type === 'message') handlers.push(fn); }, document: { readyState: 'complete' } };
    dimaSdk(win, { exec: 'run-2', fields: {} });
    const post = (data: Record<string, unknown>) => { for (const fn of handlers) fn({ source: parent, data: { dima: 1, exec: 'run-2', ...data } }); };
    const Dima = win['Dima'] as { state(name: string, fn: (value: unknown) => void): () => void };
    const tick = () => new Promise(r => setTimeout(r, 5));
    // Registered before the start message (the widget's script runs first): seeded values still arrive.
    const early: unknown[] = [];
    Dima.state('polls', value => early.push(value));
    post({ type: 'init', context: { fields: {}, mode: 'live', states: { polls: { poll: null, prediction: null } } } });
    expect(early).toEqual([{ poll: null, prediction: null }]);
    const polls: unknown[] = [], goals: unknown[] = [];
    const off = Dima.state('polls', value => polls.push(value));
    Dima.state('goals', value => goals.push(value));
    await tick();
    expect([polls, goals]).toEqual([[{ poll: null, prediction: null }], []]); // goals stay unknown until sent
    post({ type: 'event', event: { type: 'state', data: { name: 'goals', value: [{ id: 'g' }] } } });
    expect([polls.length, goals]).toEqual([1, [[{ id: 'g' }]]]);
    off();
    post({ type: 'event', event: { type: 'state', data: { name: 'polls', value: { poll: { id: 'p' }, prediction: null } } } });
    expect(polls.length).toBe(1);
    const late: unknown[] = [];
    Dima.state('goals', value => late.push(value)); await tick();
    expect(late).toEqual([[{ id: 'g' }]]); // late handlers get the latest value
    // A newer value before the deferred first delivery: never the stale one after it.
    const racing: unknown[] = [];
    Dima.state('goals', value => racing.push(value));
    post({ type: 'event', event: { type: 'state', data: { name: 'goals', value: [{ id: 'g2' }] } } });
    await tick();
    expect(racing).toEqual([[{ id: 'g2' }]]);
    // Stopped before the deferred delivery: nothing arrives.
    const stopped: unknown[] = [];
    const stop = Dima.state('goals', value => stopped.push(value)); stop(); await tick();
    expect(stopped).toEqual([]);
  });

  it('starts, delivers SE-shaped events and maps SE_API to Dima calls', async () => {
    window.addEventListener('message', onHost);
    const win = window as unknown as Record<string, unknown>;
    const seEvents: CustomEvent[] = [];
    window.addEventListener('onWidgetLoad', e => seEvents.push(e as CustomEvent));
    window.addEventListener('onEventReceived', e => seEvents.push(e as CustomEvent));
    window.addEventListener('onSessionUpdate', e => seEvents.push(e as CustomEvent));
    dimaSdk(window, { exec: 'run-1', fields: { color: 'boot' } }); seShim(window);
    expect(typeof (win['Dima'] as { ready: unknown }).ready).toBe('function');
    expect((win['Dima'] as { fields: unknown }).fields).toEqual({ color: 'boot' }); // settings before init
    send({ type: 'init', context: { fields: { color: 'stale' } } }, 'old-run');
    await new Promise(r => setTimeout(r, 0));
    expect(seEvents.length).toBe(0); // messages for an earlier run are ignored
    expect(typeof (win['SE_API'] as { store: unknown }).store).toBe('object');
    send({ type: 'init', context: { widget: { id: 'w' }, channel: { id: '1', login: 'chan', name: 'Chan' }, fields: { color: 'red' }, mode: 'editor', session: { data: { 'follower-latest': { name: 'Sam' } }, recents: [] },
      states: { goals: [{ id: 'cached' }] } } });
    await new Promise(r => setTimeout(r, 0));
    const load = seEvents.find(e => e.type === 'onWidgetLoad')!;
    // Live state known when the frame (re)started arrives right after onWidgetLoad, with no new push needed.
    await new Promise(r => setTimeout(r, 5));
    const cached = seEvents.find(e => e.type === 'onEventReceived' && e.detail.listener === 'dima:goals')!;
    expect(seEvents.indexOf(cached)).toBeGreaterThan(seEvents.indexOf(load));
    expect(cached.detail.event).toEqual({ goals: [{ id: 'cached' }] });
    expect(load.detail.fieldData).toEqual({ color: 'red' });
    expect(load.detail.channel.username).toBe('chan');
    expect(load.detail.overlay).toEqual({ isEditorMode: true, muted: false });
    expect(load.detail.session.data['follower-latest']).toEqual({ name: 'Sam' });

    const chat = testChat('emotes'); chat.user.roles.vip = true;
    send({ type: 'event', event: { type: 'chat', data: chat } });
    const message = seEvents.find(e => e.type === 'onEventReceived' && e.detail.listener === 'message')!.detail.event;
    expect(message.data.text).toBe('this stream Kappa LUL so good SeemsGood');
    expect(message.data.emotes.map((e: { name: string; start: number; end: number }) => [e.name, e.start, e.end])).toEqual([['Kappa', 12, 16], ['LUL', 18, 20], ['SeemsGood', 30, 38]]);
    expect(message.data.emotes[0].urls[4]).toContain('/25/static/dark/3.0');
    expect(message.data.tags).toMatchObject({ subscriber: '1', vip: '1', mod: '0', 'first-msg': '0', 'badge-info': 'subscriber/14', 'room-id': '1' });
    expect(message.data.tags.emotes.split('/').sort()).toEqual(['25:12-16', '425618:18-20', '64138:30-38']);
    expect(message.renderedText).toContain('<img class="dima-emote"');

    send({ type: 'event', event: { type: 'alert', data: testAlert('giftBulk') } });
    const gift = seEvents.filter(e => e.detail?.listener === 'subscriber-latest').at(-1)!.detail.event;
    expect(gift).toMatchObject({ name: 'Yuzu', amount: 5, bulkGifted: true, gifted: true, sender: 'Yuzu', isCommunityGift: true });
    const session = seEvents.filter(e => e.type === 'onSessionUpdate').at(-1)!.detail.session;
    // A community gift counts its subs (like the server's totals), the Goals-page goal too.
    expect([session['subscriber-session'], session['subscriber-total'], session['subscriber-goal']]).toEqual([{ count: 5 }, { count: 5 }, { amount: 5 }]);
    send({ type: 'event', event: { type: 'alert', data: testAlert('bits') } });
    expect(seEvents.filter(e => e.detail?.listener === 'cheer-latest').at(-1)!.detail.event).toMatchObject({ name: 'Ame', amount: 500 });
    send({ type: 'event', event: { type: 'chat.delete', data: { messageId: 'm1', userId: 'u' } } });
    expect(seEvents.filter(e => e.detail?.listener === 'delete-message').at(-1)!.detail.event).toEqual({ msgId: 'm1' });
    send({ type: 'event', event: { type: 'storage', data: { key: 'score', value: 3 } } });
    expect(seEvents.filter(e => e.detail?.listener === 'kvstore:update').at(-1)!.detail.event).toEqual({ data: { key: 'customWidget.score', value: 3 } });
    send({ type: 'event', event: { type: 'button', data: { field: 'test', value: 'v' } } });
    expect(seEvents.filter(e => e.detail?.listener === 'widget-button').at(-1)!.detail.event).toEqual({ listener: 'widget-button', field: 'test', value: 'v' });

    // SE_API.store.get → Dima RPC → host reply.
    const seApi = win['SE_API'] as { store: { get: (key: string) => Promise<unknown> }; cheerFilter: (text: string) => Promise<string> };
    const pending = seApi.store.get('score');
    await new Promise(r => setTimeout(r, 0));
    const rpc = host.find(item => item.data['type'] === 'rpc')!.data;
    expect(rpc).toMatchObject({ method: 'store.get', params: { key: 'score' } });
    send({ type: 'rpc-result', id: rpc['id'], ok: true, value: 42 });
    await expect(pending).resolves.toBe(42);
    await expect(seApi.cheerFilter('Cheer100 nice Kappa10 cheer5 cheerful')).resolves.toBe('nice cheerful');
    // The SDK reports it loaded after the DOM is ready, and messages from other windows are ignored.
    expect(host.some(item => item.data['type'] === 'loaded' && item.data['exec'] === 'run-1')).toBe(true);
    // widgetDuration queue: the second alert waits for resumeQueue().
    (win['Dima'] as { fields: Record<string, unknown> }).fields['widgetDuration'] = 30;
    const before = seEvents.filter(e => e.detail?.listener === 'follower-latest').length;
    send({ type: 'event', event: { type: 'alert', data: testAlert('follow') } });
    send({ type: 'event', event: { type: 'alert', data: testAlert('follow') } });
    expect(seEvents.filter(e => e.detail?.listener === 'follower-latest').length).toBe(before + 1);
    (win['SE_API'] as { resumeQueue: () => void }).resumeQueue();
    expect(seEvents.filter(e => e.detail?.listener === 'follower-latest').length).toBe(before + 2);
    // counters.get carries both documented and legacy shapes.
    const counter = (win['SE_API'] as { counters: { get: (name: string) => Promise<unknown> } }).counters.get('deaths');
    await new Promise(r => setTimeout(r, 0));
    const call = host.filter(item => item.data['type'] === 'rpc').at(-1)!.data;
    send({ type: 'rpc-result', id: call['id'], ok: true, value: 7 });
    await expect(counter).resolves.toEqual({ id: 'deaths', count: 7, counter: 'deaths', value: 7 });
  });
});

describe('widget frame hub', () => {
  afterEach(() => { vi.useRealTimers(); vi.restoreAllMocks(); document.body.replaceChildren(); });
  const frame = () => { const element = document.createElement('iframe'); document.body.append(element); return element; };
  const message = (source: Window | null, data: unknown) => window.dispatchEvent(new MessageEvent('message', { source, data }));

  it('one listener and one watchdog for all layers; each layer gets only its own frame\'s messages', () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    const add = vi.spyOn(window, 'addEventListener'), remove = vi.spyOn(window, 'removeEventListener');
    const hub = new FrameHub(), a = frame();
    const b = frame();
    const got: string[] = [], checks: string[] = [];
    const offA = hub.add({ frame: a, receive: data => got.push('a:' + data), check: () => checks.push('a') });
    const offB = hub.add({ frame: b, receive: data => got.push('b:' + data), check: () => checks.push('b') });
    expect(add.mock.calls.filter(([type]) => type === 'message')).toHaveLength(1);
    message(a.contentWindow, 1); message(b.contentWindow, 2); message(window, 3); message(null, 4);
    expect(got).toEqual(['a:1', 'b:2']);
    // A replaced (or moved) frame has a new window: the layer hears that one, never the old one.
    const old = b.contentWindow;
    b.remove(); document.body.append(b);
    expect(b.contentWindow !== old).toBe(true);
    message(old, 5); message(b.contentWindow, 6); message(a.contentWindow, 7);
    expect(got).toEqual(['a:1', 'b:2', 'b:6', 'a:7']);
    message(old, 8);
    expect(got).toHaveLength(4);
    vi.advanceTimersByTime(2000);
    expect(checks).toEqual(['a', 'b']);
    offA(); offA();
    message(a.contentWindow, 9);
    expect(got).toHaveLength(4);
    expect(remove.mock.calls.filter(([type]) => type === 'message')).toHaveLength(0);
    offB();
    expect(remove.mock.calls.filter(([type]) => type === 'message')).toHaveLength(1);
    vi.advanceTimersByTime(6000);
    expect(checks).toEqual(['a', 'b']);
    expect(hub.size).toBe(0);
  });
});

describe('Dima SDK details (fake frame window)', () => {
  const fakeFrame = (mode?: 'live' | 'editor') => {
    const handlers: ((event: unknown) => void)[] = [], posted: Record<string, unknown>[] = [], local: unknown[][] = [];
    const parent = { postMessage: (data: Record<string, unknown>) => { posted.push(data); } };
    const consoleLike = Object.fromEntries(['log', 'info', 'warn', 'error', 'debug'].map(level => [level, (...args: unknown[]) => { local.push([level, ...args]); }]));
    const win: Record<string, unknown> = { parent, console: consoleLike, setInterval: () => 0, setTimeout: (fn: () => void) => setTimeout(fn, 0), clearTimeout: () => {},
      addEventListener: (type: string, fn: (event: unknown) => void) => { if (type === 'message') handlers.push(fn); }, document: { readyState: 'complete' } };
    dimaSdk(win, { exec: 'run-3', fields: {}, mode });
    const send = (data: Record<string, unknown>) => { for (const fn of handlers) fn({ source: parent, data: { dima: 1, exec: 'run-3', ...data } }); };
    return { win, posted, local, send, Dima: win['Dima'] as { on(type: string, fn: (data: unknown) => void): () => void; html(message: unknown): string; escape(text: unknown): string; log(...args: unknown[]): void } };
  };
  const logs = (posted: Record<string, unknown>[]) => posted.filter(item => item['type'] === 'log').map(item => item['level']);

  it('keeps the live error budget free during boot, before init', () => {
    const live = fakeFrame('live');
    const logger = live.win['console'] as Record<string, (...args: unknown[]) => void>;
    for (let i = 0; i < 201; i++) live.Dima.log(i);
    logger['warn']('local only');
    logger['error']('startup failure');
    expect(logs(live.posted)).toEqual(['error']);
    expect(live.local).toHaveLength(2);
  });

  it('on stream only errors leave the frame; the local console and the editor keep every level', () => {
    const live = fakeFrame();
    live.send({ type: 'init', context: { fields: {}, mode: 'live' } });
    (live.win['console'] as Record<string, (...args: unknown[]) => void>)['log']('a', { big: 1 });
    (live.win['console'] as Record<string, (...args: unknown[]) => void>)['warn']('b');
    (live.win['console'] as Record<string, (...args: unknown[]) => void>)['error']('c');
    live.Dima.log('d');
    expect(logs(live.posted)).toEqual(['error']);
    expect(live.local.map(([level]) => level)).toEqual(['log', 'warn', 'error']);
    const editor = fakeFrame();
    editor.send({ type: 'init', context: { fields: {}, mode: 'editor' } });
    (editor.win['console'] as Record<string, (...args: unknown[]) => void>)['log']('a');
    (editor.win['console'] as Record<string, (...args: unknown[]) => void>)['debug']('b');
    editor.Dima.log('c');
    expect(logs(editor.posted)).toEqual(['info', 'debug', 'info']);
    expect(editor.posted.find(item => item['type'] === 'log')).toMatchObject({ dima: 1, exec: 'run-3', args: ['a'] });
  });

  it('handlers registered when an event arrives get it, in order; changes made by a handler apply from the next event', () => {
    const { Dima, send, posted } = fakeFrame();
    send({ type: 'init', context: { fields: {}, mode: 'editor' } });
    const seen: string[] = [];
    const late = (data: unknown) => seen.push('late:' + data);
    const offFirst = Dima.on('chat', data => { seen.push('first:' + data); offFirst(); Dima.on('chat', late); });
    send({ type: 'event', event: { type: 'chat', data: 1 } });
    send({ type: 'event', event: { type: 'chat', data: 2 } });
    expect(seen).toEqual(['first:1', 'late:2']);
    const offSecond = Dima.on('chat', () => { seen.push('second'); offThird(); });
    const offThird = Dima.on('chat', () => { seen.push('third'); throw new Error('boom'); });
    send({ type: 'event', event: { type: 'chat', data: 3 } });
    expect(seen.slice(2)).toEqual(['late:3', 'second', 'third']);
    expect(posted.filter(item => item['type'] === 'error').map(item => item['message'])).toEqual(['boom']);
    offSecond();
  });

  it('rechecks every emote source and escapes the current label on reuse', () => {
    const { Dima } = fakeFrame();
    const images = { '1x': 'small', '2x': 'two', '4x': 'four' };
    const part = { type: 'emote', text: 'first', images };
    const render = () => Dima.html({ parts: [part] });
    expect(render()).toContain('two 2x, four 4x');
    part.text = '"&';
    expect(render()).toContain('alt="&#34;&#38;"');
    images['2x'] = 'another"';
    expect(render()).toContain('another&#34; 2x');
    images['4x'] = 'large&';
    expect(render()).toContain('large&#38; 4x');
  });

  it('escapes chat text exactly as before', () => {
    const { Dima } = fakeFrame();
    expect(Dima.escape(`<b a="1">'&'</b>`)).toBe('&#60;b a=&#34;1&#34;&#62;&#39;&#38;&#39;&#60;/b&#62;');
    expect(Dima.escape(null)).toBe('');
    expect(Dima.escape('plain')).toBe('plain');
    expect(Dima.html({ text: '<hi>' })).toBe('&#60;hi&#62;');
    expect(Dima.html({ parts: [{ type: 'text', text: 'a&' }, null, { type: 'mention', text: '@b"' },
      { type: 'emote', text: 'K<', images: { '1x': 'u1"', '2x': 'u2', '4x': 'u4' } }, { type: 'emote', text: 'noimg' }] }))
      .toBe('a&#38;<span class="dima-mention">@b&#34;</span><img class="dima-emote" src="u1&#34;" srcset="u1&#34; 1x, u2 2x, u4 4x" alt="K&#60;">noimg');
  });
});

describe('StreamElements chat positions', () => {
  it('counts an emoji as one character before an emote, like Twitch', () => {
    const handlers: ((event: unknown) => void)[] = [], parent = { postMessage: () => {} };
    const received: { listener: string; event: { data: { emotes: { start: number; end: number }[]; tags: Record<string, string> } } }[] = [];
    const win: Record<string, unknown> = { parent, console: {}, setInterval: () => 0, setTimeout: (fn: () => void) => setTimeout(fn, 0), clearTimeout: () => {},
      addEventListener: (type: string, fn: (event: unknown) => void) => { if (type === 'message') handlers.push(fn); },
      CustomEvent: class { type: string; detail: unknown; constructor(type: string, init: { detail: unknown }) { this.type = type; this.detail = init.detail; } },
      dispatchEvent: (event: { type: string; detail: never }) => { if (event.type === 'onEventReceived') received.push(event.detail); },
      document: { readyState: 'complete' } };
    dimaSdk(win, { exec: 'run-4', fields: {} }); seShim(win);
    const send = (data: Record<string, unknown>) => { for (const fn of handlers) fn({ source: parent, data: { dima: 1, exec: 'run-4', ...data } }); };
    send({ type: 'init', context: { fields: {}, mode: 'live', channel: { id: '1', login: 'c', name: 'C' } } });
    const chat = testChat('emotes'), lead = '👨‍👩‍👧 \uD83D x ', offset = Array.from(lead).length;
    chat.parts = [{ type: 'text', text: lead }, ...chat.parts];
    send({ type: 'event', event: { type: 'chat', data: chat } });
    const message = received.find(item => item.listener === 'message')!.event;
    expect(message.data.emotes.map(emote => [emote.start, emote.end])).toEqual([[12 + offset, 16 + offset], [18 + offset, 20 + offset], [30 + offset, 38 + offset]]);
    // Numeric emote IDs listed in ascending order, as before.
    expect(message.data.tags['emotes']).toBe(`25:${12 + offset}-${16 + offset}/64138:${30 + offset}-${38 + offset}/425618:${18 + offset}-${20 + offset}`);
  });
});
