import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Types } from 'mongoose';
import type { OverlayScene, OverlayWidget } from '../model.js';

process.env.SECRET_KEY ??= 'a'.repeat(32); // modules behind the live store read it at load; nothing is encrypted here
const { BANNER_REPORT_MAX_AGE_MS, BANNER_TICK_MS, BrandBannerSessions, bannerKey, checkBannerPeer, createBrandBannerVerifier, parseBannerState, rankBannerResults } = await import('./brand_banner.live.js');
type BannerPeer = import('./brand_banner.live.js').BannerPeer;
type BannerReport = import('./brand_banner.live.js').BannerReport;
type BannerStore = import('./brand_banner.live.js').BannerStore;

const START = 1_800_000_000_000;
const layer = (extra: Partial<OverlayWidget> = {}) => ({ id: 'banner', kind: 'brand-banner', configVersion: 1, config: { design: '01' }, x: 100, y: 80, width: 405, height: 113, visible: true, locked: false, ...extra }) as OverlayWidget;
const report = (extra: Partial<BannerReport> = {}): BannerReport => ({ at: START, revision: 3, layerId: 'banner', obs: true, active: true, shown: true, visible: true,
  viewport: { width: 1920, height: 1080 }, box: { x: 100, y: 80, width: 405, height: 113 }, loaded: true, hiddenBy: null, ...extra });
const peer = (extra: Partial<BannerPeer> = {}, reported: Partial<BannerReport> | null = {}): BannerPeer => ({ key: 'k1', sceneId: 'gameplay', connected: true, protocol: 3, revision: 3,
  snapshot: { width: 1920, height: 1080, widgets: [layer()] }, ...(reported ? { report: report(reported) } : {}), ...extra });
const reason = (p: BannerPeer, now = START) => { const result = checkBannerPeer(p, now); return result.ok ? null : result.reason; };

/** Fake Valkey, Twitch and Mongo: every call is recorded; `fail` makes one kind of call throw. */
function setup(liveChannels = ['1']) {
  let now = START;
  const keys = new Map<string, unknown>(), sessions: { id: Types.ObjectId; channel: string; design: string; startedAt: Date; endedAt?: Date; reason?: string }[] = [], calls: string[] = [];
  const live = new Set(liveChannels), fail = new Set<string>();
  const step = (name: string) => { calls.push(name); if (fail.has(name)) throw new Error(name + ' failed'); };
  const store: BannerStore = {
    async set(channel, value) { step('set'); keys.set(channel, value); },
    async del(channel) { step('del'); keys.delete(channel); },
    async live() { step('live'); return new Set(live); },
    async startSession(channel, _scene, design, startedAt) { step('start'); const id = new Types.ObjectId(); sessions.push({ id, channel, design, startedAt }); return id; },
    async endSession(id, endedAt, why) { step('end'); Object.assign(sessions.find(s => s.id === id)!, { endedAt, reason: why }); },
    async closeOpenSessions(endedAt, why) { step('close-open'); const open = sessions.filter(s => !s.endedAt); open.forEach(s => Object.assign(s, { endedAt, reason: why })); return [...new Set(open.map(s => s.channel))]; }
  };
  const verifier = createBrandBannerVerifier(store, () => now);
  /** One 15 s pass; reports are fresh unless the page says otherwise. */
  const tick = async (...pages: BannerPeer[]) => {
    now += BANNER_TICK_MS;
    await verifier.tick(new Map([['1', pages.map(p => p.report ? { ...p, report: { ...p.report, at: p.report.at + now - START } } : p)]]));
  };
  return { verifier, store, keys, sessions, calls, live, fail, tick, get now() { return now; } };
}

test('a page that shows the whole banner in OBS passes; each broken rule is named', () => {
  assert.equal(reason(peer()), null);
  assert.deepEqual(checkBannerPeer(peer(), START), { ok: true, sceneId: 'gameplay', design: '01' });
  assert.equal(reason(peer({}, { active: null, shown: null })), null, 'OBS has not said anything yet: the page state decides');
  const cases: [string, BannerPeer][] = [
    ['no-banner', peer({ snapshot: { width: 1920, height: 1080, widgets: [] } })],
    ['several-banners', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer(), layer({ id: 'b' })] } })],
    ['scene-too-small', peer({ snapshot: { width: 320, height: 180, widgets: [layer({ x: 0, y: 0, width: 68, height: 19 })] } }, { viewport: { width: 320, height: 180 }, box: { x: 0, y: 0, width: 68, height: 19 } })],
    ['not-top', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer(), layer({ id: 't', kind: 'text' })] } })],
    ['hidden', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer({ visible: false })] } })],
    ['too-small', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer({ width: 300, height: 83 })] } })],
    ['aspect', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer({ height: 60 })] } })],
    ['off-canvas', peer({ snapshot: { width: 1920, height: 1080, widgets: [layer({ x: 1600 })] } })],
    ['no-source', peer({ connected: false })],
    ['old-source', peer({ protocol: 2 })],
    ['no-report', peer({}, null)],
    ['no-report', peer({}, { at: START - BANNER_REPORT_MAX_AGE_MS - 1 })],
    ['no-report', peer({}, { at: START + 60_000 })],
    ['not-obs', peer({}, { obs: false })],
    ['source-hidden', peer({}, { active: false })],
    ['source-hidden', peer({}, { shown: false })],
    ['source-hidden', peer({}, { visible: false })],
    ['updating', peer({}, { revision: 2 })],
    ['updating', peer({}, { layerId: null })],
    ['source-size', peer({}, { viewport: { width: 1280, height: 720 } })],
    ['source-size', peer({}, { viewport: { width: 1920, height: 1200 } })],
    ['source-size', peer({}, { viewport: { width: 0, height: 0 } })],
    ['updating', peer({}, { loaded: false })],
    ['banner-hidden', peer({}, { box: { x: 100, y: 80, width: 405, height: 1 } })],
    ['banner-hidden', peer({}, { hiddenBy: 'opacity' })],
    ['banner-hidden', peer({}, { box: null })],
    ['banner-hidden', peer({}, { box: { x: 1600, y: 80, width: 405, height: 113 } })],
    ['banner-hidden', peer({}, { box: { x: 100, y: 80, width: 200, height: 56 } })]
  ];
  for (const [expected, page] of cases) assert.equal(reason(page), expected, expected);
  assert.equal(reason(peer({}, { viewport: { width: 1900, height: 1069 }, box: { x: 99, y: 79, width: 400.9, height: 111.8 } })), null, 'within 2% of the width');
  assert.equal(reason(peer({}, { viewport: { width: 3840, height: 2160 }, box: { x: 200, y: 160, width: 810, height: 226 } })), null, 'a bigger source');
});

test('page reports are checked field by field', () => {
  const { at: _at, revision: _revision, ...raw } = report();
  assert.deepEqual(parseBannerState(raw, 3, START), report());
  assert.deepEqual(parseBannerState({ ...raw, box: null, layerId: null, active: null, shown: null }, 3, START), report({ box: null, layerId: null, active: null, shown: null }));
  for (const bad of [undefined, null, 'x', [], {}, { ...raw, obs: 'yes' }, { ...raw, obs: undefined }, { ...raw, active: 1 }, { ...raw, visible: undefined }, { ...raw, loaded: 1 }, { ...raw, layerId: 'a b' }, { ...raw, layerId: undefined },
    { ...raw, viewport: null }, { ...raw, viewport: { width: Infinity, height: 1 } }, { ...raw, viewport: { width: -1, height: 1 } }, { ...raw, box: undefined }, { ...raw, box: 'x' }, { ...raw, box: { x: 0, y: 0, width: 1 } }, { ...raw, box: { x: NaN, y: 0, width: 1, height: 1 } },
    { ...raw, hiddenBy: 'none' }, { ...raw, hiddenBy: undefined }]) assert.equal(parseBannerState(bad, 3, START), undefined, JSON.stringify(bad));
  assert.equal(Object.hasOwn(parseBannerState({ ...raw, publicId: 'secret' }, 3, START)!, 'publicId'), false);
});

test('verified while every check passes: the key is rewritten each tick and holds no link', async () => {
  const s = setup();
  await s.tick(peer()); const since = s.now;
  assert.deepEqual(s.keys.get('1'), { since, sceneId: 'gameplay', design: '01' });
  await s.tick(peer()); await s.tick(peer());
  assert.equal(s.calls.filter(c => c === 'set').length, 3); assert.deepEqual(s.keys.get('1'), { since, sceneId: 'gameplay', design: '01' });
  assert.equal(s.sessions.length, 1); assert.deepEqual(s.sessions[0].startedAt, new Date(since)); assert.equal(s.sessions[0].endedAt, undefined);
  assert.equal(bannerKey('1'), 'twitch:1:brand-banner:verified');
  assert.ok(!Object.keys(BrandBannerSessions.schema.paths).some(path => /public|link|url/i.test(path)));
});

test('the first failed check deletes the key and closes the session with its reason', async () => {
  const s = setup();
  await s.tick(peer()); await s.tick(peer({}, { shown: false }));
  assert.equal(s.keys.has('1'), false); assert.equal(s.sessions[0].reason, 'source-hidden'); assert.deepEqual(s.sessions[0].endedAt, new Date(s.now));
  await s.tick(peer()); assert.equal((s.keys.get('1') as { since: number }).since, s.now, 'a new session, a new since');
  await s.tick(); assert.equal(s.keys.has('1'), false, 'the page is gone'); assert.equal(s.sessions[1].reason, 'no-source');
  // A channel that never passed is never touched.
  const quiet = setup(); await quiet.tick(peer({}, { obs: false })); assert.deepEqual(quiet.calls, ['close-open', 'live']);
});

test('only while Twitch says live; unknown counts as offline', async () => {
  const s = setup([]);
  await s.tick(peer()); assert.equal(s.keys.size, 0); assert.equal(s.sessions.length, 0);
  s.live.add('1'); await s.tick(peer()); assert.equal(s.keys.size, 1);
  s.fail.add('live'); await s.tick(peer()); assert.equal(s.keys.size, 0); assert.equal(s.sessions[0].reason, 'stream-offline');
});

test('after a publish the page gets one tick to load it, and only then', async () => {
  const s = setup(), publishedNow = () => peer({ revision: 4 }, { revision: 3 });
  await s.tick(publishedNow()); assert.equal(s.keys.size, 0, 'no grace before the first pass');
  await s.tick(peer()); await s.tick(publishedNow()); assert.equal(s.keys.size, 1, 'grace');
  await s.tick(publishedNow()); assert.equal(s.keys.size, 0, 'only one tick'); assert.equal(s.sessions[0].reason, 'updating');
  await s.tick(peer({ revision: 4 }, { revision: 4 })); assert.equal(s.keys.size, 1);
  await s.tick(peer({ revision: 5 }, { revision: 4 })); assert.equal(s.keys.size, 1, 'a later publish has its own');
  // The new copy must pass the overlay rules itself, OBS must still show the source, and a page on the current revision gets none.
  for (const page of [peer({ revision: 6, snapshot: { width: 1920, height: 1080, widgets: [] } }, { revision: 5 }), peer({ revision: 6 }, { revision: 5, visible: false }), peer({ revision: 6 }, { revision: 6, layerId: null })]) {
    const t = setup(); await t.tick(peer({ revision: 5 }, { revision: 5 })); assert.equal(t.keys.size, 1);
    await t.tick(page); assert.equal(t.keys.size, 0);
  }
});

test('a new design gets one tick to load its frame', async () => {
  const s = setup(), loading = () => peer({ revision: 4 }, { revision: 4, loaded: false });
  await s.tick(peer()); await s.tick(loading()); assert.equal(s.keys.size, 1, 'grace');
  await s.tick(loading()); assert.equal(s.keys.size, 0, 'only one tick'); assert.equal(s.sessions[0].reason, 'updating');
});

test('another overlay or design starts a new session', async () => {
  const s = setup();
  await s.tick(peer()); await s.tick(peer({ sceneId: 'chatting' }));
  assert.deepEqual(s.keys.get('1'), { since: s.now, sceneId: 'chatting', design: '01' }); assert.equal(s.sessions[0].reason, 'changed');
  await s.tick(peer({ sceneId: 'chatting', snapshot: { width: 1920, height: 1080, widgets: [layer({ config: { design: '03' }, height: 110 })] } }));
  assert.equal((s.keys.get('1') as { design: string }).design, '03'); assert.equal(s.sessions.length, 3);
  // One passing page is enough, whatever the others do.
  await s.tick(peer({ key: 'old', protocol: 2 }), peer({ key: 'tab' }, { obs: false }), peer({ sceneId: 'chatting' })); assert.equal(s.keys.size, 1);
});

test('a restart closes what the last process left open before it checks anything', async () => {
  const s = setup();
  await s.tick(peer()); assert.equal(s.keys.size, 1);
  const next = createBrandBannerVerifier(s.store, () => s.now);
  await next.restore();
  assert.equal(s.keys.size, 0); assert.equal(s.sessions[0].reason, 'restart'); assert.equal(next.verified('1'), undefined);
  await next.tick(new Map()); assert.equal(s.calls.filter(c => c === 'close-open').length, 2, 'once per process');
  // Without Mongo nothing is verified until the old sessions could be closed.
  const down = setup(); down.fail.add('close-open');
  await assert.rejects(down.tick(peer())); assert.equal(down.keys.size, 0);
  down.fail.clear(); await down.tick(peer()); assert.equal(down.keys.size, 1);
});

test('storage trouble never leaves a discount running', async () => {
  const s = setup();
  await s.tick(peer()); s.fail.add('del'); await s.tick(peer({}, { visible: false }));
  assert.equal(s.keys.size, 1, 'the TTL ends it'); assert.equal(s.verifier.verified('1'), undefined);
  s.fail.clear(); await s.tick(); assert.equal(s.keys.size, 0, 'and the next tick deletes it, even without a page');
  // Verified only while billing can see the key: no write, no discount shown and no session.
  const w = setup(); w.fail.add('set'); await w.tick(peer()); assert.equal(w.verifier.verified('1'), undefined); assert.equal(w.sessions.length, 0);
  w.fail.clear(); await w.tick(peer()); assert.equal(w.keys.size, 1); const from = w.now;
  assert.deepEqual(w.verifier.showing(), [{ channelId: '1', since: w.verifier.verified('1')!.since, design: w.verifier.verified('1')!.design }]);
  w.fail.add('set'); await w.tick(peer()); await w.tick(peer()); assert.ok(w.verifier.verified('1'), 'the last good key still counts'); assert.equal(w.verifier.showing().length, 1);
  await w.tick(peer()); assert.equal(w.now - from, 45_000); assert.equal(w.verifier.verified('1'), undefined, 'it has expired'); assert.deepEqual(w.verifier.showing(), []); assert.equal(w.sessions[0].reason, 'not-saved');
  // A failed session write does not stop the check and is tried again.
  const m = setup(); m.fail.add('start'); await m.tick(peer()); assert.equal(m.keys.size, 1); assert.equal(m.sessions.length, 0); const since = m.now;
  m.fail.clear(); await m.tick(peer()); assert.deepEqual(m.sessions.map(x => x.startedAt), [new Date(since)]);
  await m.verifier.close(); assert.equal(m.keys.size, 0); assert.equal(m.sessions[0].reason, 'shutdown');
});

test('the Studio hears the first thing to fix for the overlay it edits', async () => {
  const s = setup(), scene = (widgets: OverlayWidget[], published?: OverlayWidget[], id = 'gameplay') => ({ id, name: id, width: 1920, height: 1080, widgets, waitFor: [], publicId: 'secret-link', revision: 3,
    ...(published ? { published: { width: 1920, height: 1080, widgets: published, designs: [], waitFor: [] } } : {}) }) as unknown as OverlayScene;
  const ask = async (scenes: OverlayScene[], peers: BannerPeer[], id: string | undefined = 'gameplay') => (await s.verifier.status('1', scenes, peers, id)).reason;
  const good = scene([layer()], [layer()]);
  assert.equal(await ask([scene([])], []), 'no-banner');
  assert.equal(await ask([scene([layer()])], []), 'not-published');
  assert.equal(await ask([scene([layer()], [])], [peer({ snapshot: { width: 1920, height: 1080, widgets: [] } })]), 'not-published', 'the page still shows the old copy');
  assert.equal(await ask([scene([layer({ x: 1900 })], [layer({ x: 1900 })])], [peer()]), 'off-canvas');
  assert.equal(await ask([scene([layer()], [layer({ x: 1900 })])], [peer()]), 'not-published', 'fixed here, not published yet');
  assert.equal(await ask([good], []), 'no-source');
  assert.equal(await ask([good], [peer({ sceneId: 'other' })]), 'no-source', 'another overlay\'s page says nothing about this one');
  assert.equal(await ask([good], [peer({ key: 'tab' }, { obs: false }), peer({}, { visible: false })]), 'source-hidden', 'OBS before a browser tab');
  assert.equal(await ask([good], [peer({ protocol: 2 })]), 'old-source');
  assert.equal(await ask([good], [peer({ key: 'closed', connected: false }), peer({}, null)]), 'no-report', 'the page open now, not the one OBS just closed');
  assert.equal(await ask([good], [peer()]), null, 'passes: verified at the next check');
  s.live.clear(); assert.equal(await ask([good], [peer()]), 'stream-offline'); s.live.add('1');
  assert.equal(await ask([], [], undefined), 'no-banner');
  await s.tick(peer());
  const status = await s.verifier.status('1', [good], [], 'gameplay');
  assert.deepEqual({ ...status, nextCheckMs: 0 }, { verified: true, since: s.now, sceneId: 'gameplay', design: '01', reason: null, live: true, checkedAt: s.now, nextCheckMs: 0 });
  assert.ok(status.nextCheckMs <= BANNER_TICK_MS); assert.ok(!JSON.stringify(status).includes('secret-link'));
  assert.equal(rankBannerResults([]), undefined);
});
