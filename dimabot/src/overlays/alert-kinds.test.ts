// Watch streak and mod anniversary alerts (2026-11-24): the alert kinds list, Twitch chat notices, count looks, layers and
// designs saved before them, old editor tabs and the default looks.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ALERT_EVENTS, ALERT_EVENTS_VERSION, EVENT_KINDS, alertCount, alertEventProtocol, makeDesign, makeScene, matchingVariant, selectAlertLayout, withAddedAlertEvents, type AlertDesign, type OverlayWidget } from './model.js';
import { AlertEventFilter } from './alert-events.js';
import { DEFAULT_ALERT_CANVAS, defaultAlertLayout, fitDefaultLayout, makeDefaultDesign, withDefaultLayouts } from './default-alerts.js';
import { OVERLAY_LIBRARY } from './library.js';
import { parseTemplate, sampleEvent } from './ast.js';
import { isUntouchedStarter, legacyStarterDesign } from './default-alerts-migration.js';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const { validateState } = await import('./store.js');
const empty = { schemaVersion: 1 as const, revision: 0, scenes: [], designs: [] };
const json = <T>(value: T): T => JSON.parse(JSON.stringify(value));
const notice = (type: string, extra: Record<string, unknown> = {}) => ({ broadcaster_user_id: '1', chatter_user_id: 'u', chatter_user_name: 'Ada', notice_type: type, source_broadcaster_user_id: null, ...extra });

test('Twitch chat notices: watch streaks and mod anniversaries are alerts, other notices and shared-chat copies are not', () => {
  const filter = new AlertEventFilter();
  assert.equal(filter.kind('1', 'channel.chat.notification', notice('watch_streak', { watch_streak: { streak_count: 5 } }), 0), 'streak');
  assert.equal(filter.kind('1', 'channel.chat.notification', notice('modiversary', { modiversary: { months: 6 } }), 0), 'modiversary');
  for (const type of ['announcement', 'sub', 'resub', 'raid', 'sub_gift', 'shared_chat_raid', 'toString', '']) assert.equal(filter.kind('1', 'channel.chat.notification', notice(type), 0), null, type);
  assert.equal(filter.kind('1', 'channel.chat.notification', notice('watch_streak', { source_broadcaster_user_id: '2' }), 0), null, 'another channel in a shared chat');
  assert.equal(filter.kind('1', 'channel.chat.notification', notice('watch_streak', { source_broadcaster_user_id: '1' }), 0), 'streak', 'our own notice in a shared chat');
  assert.equal(filter.kind('1', 'channel.chat.notification', notice('watch_streak', { source_broadcaster_user_id: '1' }), 1), 'streak', 'every share alerts (no repeat filter)');
});

test('counts: raid viewers, streams in a streak and months as a moderator; malformed data has none', () => {
  assert.equal(alertCount('raid', { viewers: 12 }), 12);
  assert.equal(alertCount('streak', { watch_streak: { streak_count: 70 } }), 70);
  assert.equal(alertCount('modiversary', { modiversary: { months: 6 } }), 6);
  for (const raw of [{}, { watch_streak: null }, { watch_streak: [] }, { watch_streak: { streak_count: '7' } }, { watch_streak: { streak_count: 1.5 } }, { watch_streak: { streak_count: -1 } }]) assert.equal(alertCount('streak', raw), undefined, JSON.stringify(raw));
  assert.equal(alertCount('follow', { viewers: 5 }), undefined);
  assert.equal(alertEventProtocol('streak'), 2); assert.equal(alertEventProtocol('modiversary'), 2); assert.equal(alertEventProtocol('follow'), 0); assert.equal(alertEventProtocol('tts'), 0);
});

test('count looks: at least, exactly and from–to, the first enabled match wins, else the default', () => {
  const design = makeDesign('d', 'D'), look = (id: string, min: number, max?: number, enabled = true) => ({ id, name: id, enabled, min, ...(max === undefined ? {} : { max }), layout: { duration: 3, widgets: [] } });
  design.variants = { streak: [look('exact-7', 7, 7), look('off', 0, undefined, false), look('ten-plus', 10), look('range', 3, 9)], modiversary: [look('year', 12, 12)] };
  const streak = (n: number) => matchingVariant(design, 'streak', sampleEvent('streak', 'Ada', n))?.id;
  assert.equal(streak(7), 'exact-7'); assert.equal(streak(8), 'range'); assert.equal(streak(10), 'ten-plus'); assert.equal(streak(500), 'ten-plus'); assert.equal(streak(2), undefined);
  assert.equal(matchingVariant(design, 'modiversary', sampleEvent('modiversary', 'Ada', 12))?.id, 'year');
  assert.equal(selectAlertLayout(design, 'modiversary', sampleEvent('modiversary', 'Ada', 13)), design.events.modiversary, 'no match: the default');
  assert.equal(matchingVariant(design, 'streak', { watch_streak: { streak_count: 'x' } }), undefined);
});

test('layers saved before the new events: a layer with follows gets them, a Bits-only layer does not, a chosen layer is kept', () => {
  const layer = (events: OverlayWidget['events'], eventsVersion?: number): OverlayWidget => ({ id: 'a', kind: 'alert', x: 0, y: 0, width: 10, height: 10, visible: true, locked: false, designId: 'd', events, ...(eventsVersion === undefined ? {} : { eventsVersion }) });
  assert.deepEqual(withAddedAlertEvents(layer(['bits', 'follow', 'raid'])).events, ['bits', 'follow', 'raid', 'streak', 'modiversary']);
  assert.equal(withAddedAlertEvents(layer(['bits'])).eventsVersion, ALERT_EVENTS_VERSION);
  assert.deepEqual(withAddedAlertEvents(layer(['bits'])).events, ['bits']);
  const chosen = layer(['follow', 'streak'], ALERT_EVENTS_VERSION);
  assert.equal(withAddedAlertEvents(chosen), chosen, 'the streamer turned mod anniversaries off: unchanged');
  assert.deepEqual(withAddedAlertEvents(layer(['follow', 'streak'])).events, ['follow', 'streak', 'modiversary'], 'nothing doubles');
  const text: OverlayWidget = { id: 't', kind: 'text', x: 0, y: 0, width: 1, height: 1, visible: true, locked: false };
  assert.equal(withAddedAlertEvents(text), text);
  const scene = makeScene('main', 'M', 'd');
  assert.deepEqual(scene.widgets.find(w => w.kind === 'alert')!.events, ALERT_EVENTS, 'new overlays play every alert');
  assert.equal(scene.widgets.find(w => w.kind === 'alert')!.eventsVersion, ALERT_EVENTS_VERSION);
});

function studio(events: OverlayWidget['events']) {
  const design = makeDesign('d', 'D'), scene = makeScene('main', 'M', 'd');
  const alert = scene.widgets.find(w => w.kind === 'alert')!; alert.events = events; delete alert.eventsVersion;
  return { scenes: [scene], designs: [design] };
}
const alertOf = (state: { scenes: { widgets: OverlayWidget[] }[] }) => state.scenes[0].widgets.find(w => w.kind === 'alert')!;

test('saves: the current editor stamps its choice, older editors keep the new events as they were', () => {
  // Current editor (writer 3): the list is the streamer's choice and is stamped.
  const current = validateState(json({ writer: 3, ...studio(['follow', 'streak']) }), empty);
  assert.deepEqual(alertOf(current).events, ['follow', 'streak']); assert.equal(alertOf(current).eventsVersion, ALERT_EVENTS_VERSION);
  const sent = json({ writer: 3, ...studio(['follow']) }); (alertOf(sent) as { eventsVersion?: unknown }).eventsVersion = 'x';
  assert.equal(alertOf(validateState(sent, empty)).eventsVersion, ALERT_EVENTS_VERSION, 'the client never sets the version');
  // An old tab (writer 2) saving the same layer: it can't see the new events, so the saved choice stays.
  const previous = { ...empty, ...current };
  const old = validateState(json({ writer: 2, ...studio(['bits', 'follow', 'modiversary']) }), previous);
  assert.deepEqual(alertOf(old).events, ['bits', 'follow', 'streak']); assert.equal(alertOf(old).eventsVersion, ALERT_EVENTS_VERSION);
  // An old tab saving a layer nobody chose for yet: left for loading to add them.
  const fresh = validateState(json({ writer: 2, ...studio(['follow']) }), empty);
  assert.deepEqual(alertOf(fresh).events, ['follow']); assert.equal(alertOf(fresh).eventsVersion, undefined);
  assert.deepEqual(alertOf(validateState(json({ writer: 3, ...studio([...ALERT_EVENTS, ...ALERT_EVENTS]) }), empty)).events, ALERT_EVENTS, 'duplicates collapse');
  assert.throws(() => validateState(json({ writer: 3, ...studio(['follow', 'hosts' as never]) }), empty), /Invalid event/);
});

test('saves: every event can wait for the others; looks for streaks and mod anniversaries are amount looks', () => {
  const state = studio(['follow']); state.scenes[0].waitFor = [...EVENT_KINDS];
  assert.deepEqual(validateState(json({ writer: 3, ...state }), empty).scenes[0].waitFor, EVENT_KINDS);
  const design = state.designs[0] as AlertDesign, layout = { duration: 4, widgets: [] };
  design.variants = { streak: [{ id: 's', name: 'S', enabled: true, min: 10, layout }], modiversary: [{ id: 'm', name: 'M', enabled: true, min: 12, max: 12, layout }] };
  const saved = validateState(json({ writer: 3, ...state }), empty).designs[0];
  assert.deepEqual(saved.variants?.streak?.map(v => [v.min, v.max]), [[10, undefined]]);
  assert.deepEqual(saved.variants?.modiversary?.map(v => [v.min, v.max]), [[12, 12]]);
  for (const bad of [{ tier: '1000' }, { min: 5, max: 2 }, { min: 1.5 }, {}]) {
    design.variants = { streak: [{ id: 's', name: 'S', enabled: true, layout, ...bad } as never] };
    assert.throws(() => validateState(json({ writer: 3, ...state }), empty), /amount|tier|Invalid/, JSON.stringify(bad));
  }
  design.variants = { follow: [{ id: 'f', name: 'F', enabled: true, min: 1, layout }] } as never;
  assert.throws(() => validateState(json({ writer: 3, ...state }), empty), /Invalid variant event/);
});

test('saves: a design from before the new events may lack them; a saved layout is kept for older editors', () => {
  const state = studio(['follow']), design = state.designs[0] as AlertDesign;
  delete (design.events as Partial<AlertDesign['events']>).streak; delete (design.events as Partial<AlertDesign['events']>).modiversary;
  const saved = validateState(json({ writer: 2, ...state }), empty).designs[0];
  assert.equal(saved.events.streak, undefined); assert.ok(saved.events.follow);
  const withStreak = { ...empty, designs: [{ ...saved, events: { ...saved.events, streak: { duration: 9, widgets: [] } } }], scenes: [] };
  assert.equal(validateState(json({ writer: 2, ...state }), withStreak).designs[0].events.streak?.duration, 9);
  delete (design.events as Partial<AlertDesign['events']>).follow;
  assert.throws(() => validateState(json({ writer: 3, ...state }), empty), /Expected an object/, 'the first four stay required');
});

test('default looks: every event in both languages, with library art that exists and text the alert engine accepts', () => {
  for (const language of ['en', 'es'] as const) {
    const design = makeDefaultDesign('starter', 'Mine', language);
    assert.deepEqual(Object.keys(design.events).sort(), [...ALERT_EVENTS].sort());
    for (const kind of ['streak', 'modiversary'] as const) {
      const layout = design.events[kind];
      for (const w of layout.widgets) { if (w.library) assert.ok(OVERLAY_LIBRARY[w.library], w.library); if (w.kind === 'text') parseTemplate(w.text ?? ''); }
      assert.equal(layout.sounds?.[0].library, `dima-${kind}-sound`); assert.ok(OVERLAY_LIBRARY[`dima-${kind}-sound`]);
    }
    const texts = (kind: 'streak' | 'modiversary') => design.events[kind].widgets.filter(w => w.kind === 'text').map(w => w.text);
    assert.ok(texts('streak').includes('$(twitch.streak)')); assert.ok(texts('modiversary').includes('$(twitch.modiversary)'));
  }
  assert.ok(defaultAlertLayout('streak', 'es').widgets.some(w => w.text === 'Racha de visualización'));
});

test('designs from before the new events play the default look, fitted to their canvas and in the owner language', () => {
  const design = makeDesign('d', 'D'); design.width = 560; design.height = 400;
  delete (design.events as Partial<AlertDesign['events']>).streak;
  const filled = withDefaultLayouts(design, 'es');
  assert.equal(filled.events.follow, design.events.follow, 'existing layouts are untouched');
  assert.equal(withDefaultLayouts(filled, 'es'), filled, 'nothing to fill: same object');
  const streak = filled.events.streak, scale = 560 / DEFAULT_ALERT_CANVAS.width, top = (400 - DEFAULT_ALERT_CANVAS.height * scale) / 2;
  const card = streak.widgets.find(w => w.id === 'card')!, original = defaultAlertLayout('streak', 'es').widgets.find(w => w.id === 'card')!;
  assert.equal(card.x, Math.round(original.x * scale * 100) / 100); assert.equal(card.y, Math.round((top + original.y * scale) * 100) / 100);
  assert.equal(card.width, Math.round(original.width * scale * 100) / 100);
  assert.ok(streak.widgets.every(w => w.width >= 5 && w.height >= 5 && (w.fontSize === undefined || w.fontSize >= 8)));
  assert.ok(streak.widgets.some(w => w.text === 'Racha de visualización'));
  const tiny = fitDefaultLayout(defaultAlertLayout('streak', 'en'), { width: 100, height: 100 });
  assert.ok(tiny.widgets.every(w => w.width >= 5 && w.height >= 5 && (w.fontSize === undefined || w.fontSize >= 8)), 'the Studio minimums hold');
  // The filled design saves like any other.
  assert.doesNotThrow(() => validateState(json({ writer: 3, scenes: [makeScene('main', 'M', 'd')], designs: [filled] }), empty));
});

test('sample events: chat-notice shaped, with the count in Twitch fields', () => {
  const streak = sampleEvent('streak', 'Ada', 12), mod = sampleEvent('modiversary', 'Ada', 6);
  assert.equal(streak.notice_type, 'watch_streak'); assert.deepEqual(streak.watch_streak, { streak_count: 12, channel_points_awarded: 450 }); assert.equal(streak.chatter_user_name, 'Ada');
  assert.equal(mod.notice_type, 'modiversary'); assert.deepEqual(mod.modiversary, { months: 6 });
  assert.doesNotThrow(() => parseTemplate('$(user) · $(twitch.streak) · $(twitch.modiversary)'));
});

test('the old starter design keeps its four events, so the default-alerts migration still recognises it', () => {
  assert.deepEqual(Object.keys(legacyStarterDesign().events).sort(), ['bits', 'follow', 'raid', 'sub']);
  assert.equal(isUntouchedStarter(legacyStarterDesign()), true);
  assert.equal(isUntouchedStarter(withDefaultLayouts(legacyStarterDesign(), 'en')), false, 'once it has the new layouts it is no longer the untouched starter');
});

test('older editors keep streak and mod anniversary looks and "wait for" as saved', () => {
  const state = studio(['follow', 'streak']), design = state.designs[0] as AlertDesign, layout = { duration: 4, widgets: [] };
  design.variants = { streak: [{ id: 's', name: 'S', enabled: true, min: 10, layout }] };
  state.scenes[0].waitFor = ['tts', 'streak', 'follow'];
  const saved = { ...empty, ...validateState(json({ writer: 3, ...state }), empty) };
  const old = json({ writer: 2, ...state }); delete (old.designs[0] as AlertDesign).variants; old.scenes[0].waitFor = ['tts', 'follow', 'bits'];
  const result = validateState(old, saved);
  assert.deepEqual(result.designs[0].variants?.streak?.map(v => v.id), ['s']);
  assert.deepEqual(result.scenes[0].waitFor, ['tts', 'follow', 'bits', 'streak']);
  const current = json({ writer: 3, ...state }); delete (current.designs[0] as AlertDesign).variants; current.scenes[0].waitFor = ['tts'];
  const removed = validateState(current, saved);
  assert.equal(removed.designs[0].variants?.streak, undefined, 'the current editor can remove them');
  assert.deepEqual(removed.scenes[0].waitFor, ['tts']);
});
