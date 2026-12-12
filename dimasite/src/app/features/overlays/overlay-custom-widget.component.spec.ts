import { TestBed, type ComponentFixture } from '@angular/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { LanguageService } from '../../services/language.service';
import type { JsonObject, WidgetManifest } from './custom-widget-format.generated';
import { CustomWidgetsService } from './custom-widgets.service';
import { OverlayCustomWidgetComponent } from './overlay-custom-widget.component';
import type { DimaEvent, DimaSession } from './widget-runtime/dima-events';
import { widgetFrames } from './widget-runtime/frame-hub';
import { testAlert } from './widget-runtime/test-events';
import { CUSTOM_WIDGET_ENV, WidgetEventBus, type CustomWidgetEnv, type RuntimeBundle } from './widget-runtime/widget-env';

const WIDGET = 'b'.repeat(24), OTHER = 'c'.repeat(24);
const REMOTE = 'https://cdn.streamelements.com/uploads/alert.mp3', COPIED = 'https://api.example/overlay-studio/public/p/assets/a1';

/** Host behaviour around the sandboxed frame, driven with fake frame messages (no widget code runs here). */
describe('custom widget frame host', () => {
  let fixture: ComponentFixture<OverlayCustomWidgetComponent>;
  let bus: WidgetEventBus;
  let rpc: Mock<CustomWidgetEnv['rpc']>;
  /** What the env's session() answers (on stream: the server's snapshot, once it arrived). */
  let session: DimaSession | null;
  const bundle = (engine: WidgetManifest['engine'], uses: WidgetManifest['uses']): RuntimeBundle => ({
    widgetId: WIDGET, revision: 1, engine, manifest: { engine, api: 1, uses },
    html: '', css: '', js: '', fields: [], data: { sound: REMOTE, list: [REMOTE] }, media: { [REMOTE]: COPIED },
    channel: { id: '1', login: 'chan', name: 'Chan' }
  });
  const layer = (name = '', values?: JsonObject, clockOffset = 0) => ({
    widget: { id: 'layer-1', kind: 'custom', name, config: values ? { widgetId: WIDGET, revision: 1, values } : { widgetId: WIDGET, revision: 1 }, x: 0, y: 0, width: 100, height: 100, visible: true, locked: false },
    state: null, preview: false, clockOffset
  });

  async function start(engine: WidgetManifest['engine'] = 'dima', uses: WidgetManifest['uses'] = ['storage'], name = '', options: { values?: JsonObject; load?: boolean } = {}) {
    bus = new WidgetEventBus(); session = null;
    rpc = vi.fn<CustomWidgetEnv['rpc']>();
    const env: CustomWidgetEnv = {
      mode: 'live', bundle: async () => bundle(engine, uses), subscribe: listener => bus.subscribe(listener),
      rpc: (...args) => rpc(...args), session: () => session, states: () => ({}), report: () => {}
    };
    TestBed.configureTestingModule({ providers: [
      { provide: CUSTOM_WIDGET_ENV, useValue: env },
      { provide: CustomWidgetsService, useValue: { widget: () => undefined, list: () => null } },
      { provide: LanguageService, useValue: { translate: (key: string) => key } }
    ] });
    fixture = TestBed.createComponent(OverlayCustomWidgetComponent);
    fixture.componentRef.setInput('context', layer(name, options.values));
    fixture.detectChanges();
    return loadedFrame(undefined, options.load);
  }
  /** Waits for a (new) frame, spies on what the host posts to it and (unless told not to) reports it as loaded. */
  async function loadedFrame(previous?: HTMLIFrameElement, load = true) {
    let frame: HTMLIFrameElement | null = null;
    for (let i = 0; i < 100 && (!frame || frame === previous); i++) { await new Promise(r => setTimeout(r, 5)); frame = fixture.nativeElement.querySelector('iframe'); }
    if (!frame || frame === previous) throw new Error('frame not created');
    const posts: Record<string, unknown>[] = [];
    vi.spyOn(frame.contentWindow!, 'postMessage').mockImplementation((message: unknown) => { posts.push(message as Record<string, unknown>); });
    const exec = (fixture.componentInstance as unknown as { exec: string }).exec;
    const send = (data: Record<string, unknown>, source: Window | null = frame!.contentWindow) => window.dispatchEvent(new MessageEvent('message', { source, data: { dima: 1, exec, ...data } }));
    if (load) send({ type: 'loaded' });
    return { frame, posts, send };
  }
  const wait = (ms: number) => new Promise(r => setTimeout(r, ms));
  const currentFrame = () => fixture.nativeElement.querySelector('iframe') as HTMLIFrameElement | null;
  const ofType = (posts: Record<string, unknown>[], type: string) => posts.filter(message => message['type'] === type);

  beforeEach(() => { vi.stubGlobal('fetch', vi.fn(async () => new Response('/*jquery*/'))); });
  afterEach(() => { fixture?.destroy(); TestBed.resetTestingModule(); vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

  it('starts the frame with copied media in its settings', async () => {
    const { posts } = await start();
    const init = posts.find(message => message['type'] === 'init') as { context: { fields: Record<string, unknown> } };
    expect(init.context.fields).toEqual({ sound: COPIED, list: [COPIED] });
  });

  it('on stream, a widget that reads session data waits for the server snapshot, then starts with it', async () => {
    const { posts, send } = await start('dima', ['session', 'alerts'], '', { load: false });
    send({ type: 'loaded' });
    bus.emit({ type: 'alert', data: testAlert('follow') });
    expect(ofType(posts, 'init')).toEqual([]); // held: no init and no events yet
    session = { data: { 'follower-latest': { name: 'Sam' } }, recents: [] };
    bus.emit({ type: 'session', data: session });
    const init = posts.find(message => message['type'] === 'init') as { context: { session: DimaSession } };
    expect(init.context.session.data).toEqual({ 'follower-latest': { name: 'Sam' } });
    // Then what arrived while it waited, then the snapshot itself (it already counts those events).
    expect(ofType(posts, 'event').map(message => (message['event'] as DimaEvent).type)).toEqual(['alert', 'session']);
  });

  it('preserves buffered alerts and the snapshot when an edit races the session wait', async () => {
    const old = await start('dima', ['session', 'alerts'], '', { load: false });
    old.send({ type: 'loaded' });
    bus.emit({ type: 'alert', data: testAlert('follow') });
    fixture.componentRef.setInput('context', layer('', { color: 'blue' }));
    fixture.detectChanges();
    session = { data: {}, recents: [] };
    bus.emit({ type: 'session', data: session });
    const next = await loadedFrame(old.frame);
    expect(ofType(old.posts, 'event')).toEqual([]);
    expect(ofType(next.posts, 'event').map(post => (post['event'] as DimaEvent).type)).toEqual(['alert', 'session']);
  });

  it('starts a waiting frame anyway when no snapshot arrives in time', async () => {
    const { posts, send } = await start('dima', ['session'], '', { load: false });
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    send({ type: 'loaded' });
    vi.advanceTimersByTime(2499);
    expect(ofType(posts, 'init')).toEqual([]);
    vi.advanceTimersByTime(1);
    expect((ofType(posts, 'init')[0] as { context: { session: unknown } }).context.session).toBeNull();
  });

  it('delivers store updates only from the store this widget shares', async () => {
    const { posts } = await start();
    const store = (namespace?: string): DimaEvent => ({ type: 'storage', data: { key: 'score', value: 1, namespace } });
    bus.emit(store(OTHER)); bus.emit(store('se')); bus.emit(store(WIDGET));
    const delivered = posts.filter(message => message['type'] === 'event').map(message => (message['event'] as DimaEvent).data);
    expect(delivered).toEqual([{ key: 'score', value: 1, namespace: WIDGET }]);
  });

  it('StreamElements widgets share the "se" store', async () => {
    const { posts } = await start('streamelements');
    bus.emit({ type: 'storage', data: { key: 'k', value: 2, namespace: WIDGET } }); bus.emit({ type: 'storage', data: { key: 'k', value: 3, namespace: 'se' } });
    expect(posts.filter(message => message['type'] === 'event').map(message => (message['event'] as { data: { value: number } }).data.value)).toEqual([3]);
  });

  it('signals reach widgets that use them, and .to signals only the layer with that name', async () => {
    const signal = (name: string, target: string | null): DimaEvent => ({ type: 'signal', data: { id: name, name, value: '', json: null, args: [], at: 1, user: null, source: { kind: 'command', name }, target } });
    const { posts } = await start('dima', ['signals'], 'Chat box');
    for (const [name, target] of [['all', null], ['mine', 'chat BOX'], ['other', 'Pet'], ['spaced', ' Chat box ']] as const) bus.emit(signal(name, target));
    expect(posts.filter(message => message['type'] === 'event').map(message => (message['event'] as { data: { name: string } }).data.name)).toEqual(['all', 'mine', 'spaced']);
    fixture.destroy(); TestBed.resetTestingModule();
    const other = await start('dima', ['storage']);
    bus.emit(signal('all', null));
    expect(other.posts.filter(message => message['type'] === 'event')).toEqual([]);
  });

  it('live state reaches a widget only for the names it uses; frames start with the state known so far', async () => {
    const { posts } = await start('dima', ['polls']);
    bus.emit({ type: 'state', data: { name: 'goals', value: [{ id: 'secret-goal' }] } });
    bus.emit({ type: 'state', data: { name: 'polls', value: { poll: null, prediction: null } } });
    bus.emit({ type: 'tts', data: { id: 't', phase: 'start', text: 'x', user: null, reason: null, at: 1, test: true } });
    const delivered = posts.filter(message => message['type'] === 'event').map(message => message['event'] as DimaEvent);
    expect(delivered.map(event => event.type === 'state' ? 'state:' + event.data.name : event.type)).toEqual(['state:polls']);
    const init = posts.find(message => message['type'] === 'init') as { context: { states: Record<string, unknown> } };
    expect(init.context.states).toEqual({}); // nothing known when it started (states() is empty here)
  });

  it('drops answers to requests made by a frame that has since restarted', async () => {
    const first = await start();
    let answer!: (value: unknown) => void;
    rpc.mockReturnValueOnce(new Promise(resolve => { answer = resolve; }));
    first.send({ type: 'rpc', id: 7, method: 'store.get', params: { key: 'score' } });
    await new Promise(r => setTimeout(r, 0));
    expect(rpc).toHaveBeenCalledTimes(1);
    (fixture.componentInstance as unknown as { reload(): void }).reload();
    const second = await loadedFrame(first.frame);
    answer(42);
    await new Promise(r => setTimeout(r, 0));
    expect([...first.posts, ...second.posts].some(message => message['type'] === 'rpc-result')).toBe(false);

    // The new run's own requests are answered.
    rpc.mockResolvedValueOnce(5);
    second.send({ type: 'rpc', id: 1, method: 'store.get', params: { key: 'score' } });
    await new Promise(r => setTimeout(r, 0));
    expect(second.posts.find(message => message['type'] === 'rpc-result')).toMatchObject({ id: 1, ok: true, value: 5 });
  });

  it('takes messages only from its own frame and its current run', async () => {
    const { send } = await start();
    const request = { type: 'rpc', id: 3, method: 'store.get', params: { key: 'score' } };
    send(request, window); // another window, right run ID
    window.dispatchEvent(new MessageEvent('message', { source: currentFrame()!.contentWindow, data: { dima: 1, exec: 'old-run', ...request } }));
    await wait(0);
    expect(rpc).not.toHaveBeenCalled();
    send(request);
    await wait(0);
    expect(rpc).toHaveBeenCalledTimes(1);
  });

  it('shares one page listener and watchdog between layers and leaves none behind', async () => {
    expect(widgetFrames.size).toBe(0);
    await start();
    const second = TestBed.createComponent(OverlayCustomWidgetComponent);
    second.componentRef.setInput('context', { ...layer(), widget: { ...layer().widget, id: 'layer-2' } }); second.detectChanges();
    await vi.waitFor(() => expect(widgetFrames.size).toBe(2));
    second.destroy(); fixture.destroy();
    expect(widgetFrames.size).toBe(0);
  });

  // OBS gets a fresh copy of every layer with each overlay update, and its clock offset moves with every live-state
  // update: an unchanged layer must keep its frame (a restart replays the widget's intro and loses its state).
  for (const engine of ['dima', 'streamelements'] as const) {
    it(`${engine}: equal settings sent again never restart the frame or resend settings`, async () => {
      const { frame, posts } = await start(engine, ['storage'], '', { values: { color: 'red', list: [1, 2] } });
      fixture.componentRef.setInput('context', layer('', { list: [1, 2], color: 'red' }, 42)); fixture.detectChanges();
      fixture.componentRef.setInput('context', structuredClone(layer('', { color: 'red', list: [1, 2] }, -7))); fixture.detectChanges();
      await wait(400);
      expect(currentFrame()).toBe(frame);
      expect(ofType(posts, 'fields')).toEqual([]);
    });
  }

  it('a layer without values stays put when its context changes', async () => {
    const { frame, posts } = await start('streamelements');
    fixture.componentRef.setInput('context', layer('', undefined, 99)); fixture.detectChanges();
    fixture.componentRef.setInput('context', layer('', {}, 100)); fixture.detectChanges();
    await wait(400);
    expect(currentFrame()).toBe(frame);
    expect(ofType(posts, 'fields')).toEqual([]);
  });

  it('rebuilds stale document settings if a change arrives before init', async () => {
    const old = await start('streamelements', ['storage'], '', { values: { color: 'red' }, load: false });
    fixture.componentRef.setInput('context', layer('', { color: 'blue' }));
    fixture.detectChanges();
    old.send({ type: 'loaded' });
    const next = await loadedFrame(old.frame);
    expect(ofType(old.posts, 'init')).toEqual([]);
    expect(ofType(next.posts, 'init')).toMatchObject([{ context: { fields: { color: 'blue' } } }]);
    expect(next.frame.srcdoc).toContain('"color":"blue"');
    await wait(320);
    expect(currentFrame()).toBe(next.frame);
  });

  it('changed settings still reach the frame: Dima widgets get them live, StreamElements widgets restart', async () => {
    const dima = await start('dima', ['storage'], '', { values: { color: 'red' } });
    fixture.componentRef.setInput('context', layer('', { color: 'blue' })); fixture.detectChanges();
    await wait(150);
    expect(currentFrame()).toBe(dima.frame);
    expect(ofType(dima.posts, 'fields').map(message => message['fields'])).toEqual([{ sound: COPIED, list: [COPIED], color: 'blue' }]);
    fixture.destroy(); TestBed.resetTestingModule();

    const se = await start('streamelements', ['storage'], '', { values: { color: 'red' } });
    fixture.componentRef.setInput('context', layer('', { color: 'blue' })); fixture.detectChanges();
    const restarted = await loadedFrame(se.frame);
    expect((restarted.posts.find(message => message['type'] === 'init') as { context: { fields: JsonObject } }).context.fields).toEqual({ sound: COPIED, list: [COPIED], color: 'blue' });
    expect(ofType(se.posts, 'fields')).toEqual([]);
  });

  it('never brings back a frame that was stopped', async () => {
    await start('streamelements', ['chat']);
    (fixture.componentInstance as unknown as { stopNavigated(): void }).stopNavigated();
    expect(currentFrame()).toBeNull();
    bus.emit({ type: 'chat.clear', data: { userId: null } }); // StreamElements widgets restart on a cleared chat…
    (fixture.componentInstance as unknown as { reload(): void }).reload();
    await wait(50);
    expect(currentFrame()).toBeNull(); // …but only a running one
  });
});
