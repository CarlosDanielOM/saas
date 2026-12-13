import assert from 'node:assert/strict';
import { test } from 'node:test';
import { OVERLAY_FLUSHES_PER_SWEEP, OVERLAY_USAGE_WINDOW_MS, alertSetup, createOverlayUsage, overlaySession, recordAlertDelivered } from './growth.live.js';

type Call = { channel: string; milestone: Record<string, unknown> };
function harness(start = 1_000_000) {
  const calls: Call[] = [];
  const clock = { now: start };
  const record = ((channel: string, milestone: Record<string, unknown>) => { calls.push({ channel, milestone }); }) as never;
  return { calls, clock, usage: createOverlayUsage(record, () => clock.now) };
}
const source = (key: string, since: number, visible = [true, true, false]) => ({ key, channel: '1234', since, state: { snapshot: { widgets: visible.map(v => ({ visible: v })) } } });
const metrics = (calls: Call[], metric: string) => calls.filter(c => c.milestone.type === 'module_metric' && c.milestone.metric === metric).map(c => c.milestone);

test('a new source session is one use with its connection and visible layer count, under a hashed receipt', () => {
  const { calls, clock, usage } = harness();
  clock.now += 10;
  usage.connected(source('abc:client', clock.now));
  const receipt = overlaySession('abc:client', clock.now);
  assert.match(receipt, /^overlay-session:[0-9a-f]{64}$/);
  assert.ok(!receipt.includes('abc'), 'the public overlay ID never appears in a receipt');
  assert.deepEqual(calls.map(c => c.channel), ['1234', '1234', '1234']);
  assert.deepEqual(calls.map(c => c.milestone), [
    { type: 'module_used', module: 'overlays', receipt, occurredAt: new Date(clock.now) },
    { type: 'module_metric', module: 'overlays', metric: 'connected', value: 1, receipt, occurredAt: new Date(clock.now) },
    { type: 'module_metric', module: 'overlays', metric: 'component', value: 2, receipt, occurredAt: new Date(clock.now) },
  ]);
});

test('an overlay with no visible layers reports no component count', () => {
  const { calls, clock, usage } = harness();
  usage.connected(source('k', clock.now, [false]));
  assert.equal(metrics(calls, 'component').length, 0);
  assert.equal(calls.filter(c => c.milestone.type === 'module_used').length, 1);
});

test('reconnects inside a session are not new uses and the disconnected gap is not counted', () => {
  const { calls, clock, usage } = harness();
  const since = clock.now;
  usage.connected(source('k', since));
  clock.now += 60_000; usage.disconnected('k');
  clock.now += 90_000; usage.connected(source('k', since));
  clock.now += 30_000; usage.ended('k');
  assert.equal(calls.filter(c => c.milestone.type === 'module_used').length, 1);
  const seconds = metrics(calls, 'active_seconds');
  assert.equal(seconds.length, 1);
  assert.equal(seconds[0].value, 90, '60 s + 30 s connected; the 90 s gap is left out');
  assert.equal(seconds[0].receipt, `${overlaySession('k', since)}/${since}`);
  assert.equal(usage.size(), 0);
});

test('connected time goes out in windows of an hour, each with its own receipt, and sessions without time send nothing', () => {
  const { calls, clock, usage } = harness();
  usage.connected(source('k', clock.now));
  const first = clock.now;
  clock.now += OVERLAY_USAGE_WINDOW_MS - 1; usage.sweep();
  assert.equal(metrics(calls, 'active_seconds').length, 0);
  clock.now += 1; usage.sweep();
  clock.now += 15_000; usage.ended('k');
  const seconds = metrics(calls, 'active_seconds');
  assert.deepEqual(seconds.map(m => m.value), [3600, 15]);
  assert.notEqual(seconds[0].receipt, seconds[1].receipt);
  assert.ok(String(seconds[0].receipt).endsWith(`/${first}`));
  const quiet = harness();
  quiet.usage.connected(source('q', quiet.clock.now)); quiet.usage.ended('q');
  assert.equal(metrics(quiet.calls, 'active_seconds').length, 0);
});

test('a sweep sends a bounded number of windows; the rest follow on the next sweep', () => {
  const { calls, clock, usage } = harness();
  const count = OVERLAY_FLUSHES_PER_SWEEP + 5;
  for (let i = 0; i < count; i++) usage.connected(source(`k${i}`, clock.now));
  clock.now += OVERLAY_USAGE_WINDOW_MS;
  usage.sweep();
  assert.equal(metrics(calls, 'active_seconds').length, OVERLAY_FLUSHES_PER_SWEEP);
  clock.now += 15_000; usage.sweep();
  assert.equal(metrics(calls, 'active_seconds').length, count);
});

test('a session restored after an API restart is metered but not reported again', () => {
  const { calls, clock, usage } = harness();
  usage.connected(source('k', clock.now - 5_000));
  assert.equal(calls.length, 0);
  clock.now += 20_000; usage.ended('k');
  assert.deepEqual(metrics(calls, 'active_seconds').map(m => m.value), [20]);
});

test('a recorder that throws never reaches the overlay path', () => {
  const usage = createOverlayUsage((() => { throw new Error('growth down'); }) as never);
  assert.doesNotThrow(() => { usage.connected(source('k', Date.now() + 1)); usage.disconnected('k'); usage.sweep(); usage.ended('k'); });
  assert.doesNotThrow(() => recordAlertDelivered('1234', 'e1', new Date(), 1, (() => { throw new Error('growth down'); }) as never));
});

test('an alert delivery is one use plus the number of sources, keyed by the event log row', () => {
  const calls: Call[] = [];
  const record = ((channel: string, milestone: Record<string, unknown>) => { calls.push({ channel, milestone }); }) as never;
  const at = new Date('2026-12-13T10:00:00Z');
  recordAlertDelivered('1234', '6750a1b2c3d4e5f601234567', at, 2, record);
  assert.deepEqual(calls, [
    { channel: '1234', milestone: { type: 'module_used', module: 'alerts', receipt: 'alert:6750a1b2c3d4e5f601234567', occurredAt: at } },
    { channel: '1234', milestone: { type: 'module_metric', module: 'alerts', metric: 'delivered', value: 2, receipt: 'alert:6750a1b2c3d4e5f601234567', occurredAt: at } },
  ]);
  recordAlertDelivered('1234', 'x', at, 0, record);
  recordAlertDelivered('', 'x', at, 1, record);
  assert.equal(calls.length, 2, 'nothing for no sources or no channel');
});

test('alert setup ignores key order and non-alert layers but sees design and alert layer changes', () => {
  const state = (designs: unknown, widgets: Array<Record<string, unknown> & { kind: string }>) => ({ designs, scenes: [{ widgets }] });
  const base = alertSetup(state([{ id: 'd', events: { follow: { a: 1, b: 2 } } }], [{ kind: 'alert', id: 'a', x: 1, events: ['follow'] }, { kind: 'tts', id: 't', x: 5 }]));
  assert.equal(alertSetup(state([{ events: { follow: { b: 2, a: 1 } }, id: 'd' }], [{ events: ['follow'], x: 1, id: 'a', kind: 'alert' }, { kind: 'tts', id: 't', x: 50 }])), base);
  assert.notEqual(alertSetup(state([{ id: 'd', events: { follow: { a: 1, b: 3 } } }], [{ kind: 'alert', id: 'a', x: 1, events: ['follow'] }])), base);
  assert.notEqual(alertSetup(state([{ id: 'd', events: { follow: { a: 1, b: 2 } } }], [{ kind: 'alert', id: 'a', x: 2, events: ['follow'] }])), base);
  const cyclic: Record<string, unknown> = {}; cyclic.self = cyclic;
  assert.equal(alertSetup(state(cyclic, [])), '', 'never throws inside a save');
});
