/**
 * copy_reports.ts: `media-played` validation and clamping, outcomes, the delivery ledger (trigger page and DimaFX
 * reports must match a real delivery), caps (socket, channel page, process), name lookups (cached, coalesced, fail
 * closed, only files the channel may use), dedupe, channel from the socket, the row.
 */
import assert from 'node:assert/strict';
import test, { beforeEach } from 'node:test';
import {
    CHANNEL_REPORTS_PER_MINUTE, DELIVERIES_MAX, DELIVERIES_PER_CHANNEL, DELIVERY_TTL_MS, GLOBAL_REPORTS_PER_MINUTE, REPORT_CAPS,
    SOCKET_REPORTS_PER_MINUTE, TRIGGER_CHANNEL_REPORTS_PER_MINUTE, assetAllowed, channelWindowCount, copyOutcome, createCopyReporter,
    deliveredAssetId, deliveriesLeft, deliveryCount, grantCopyReports, isLaggy, readCopyReport, resetCopyReports,
    type AssetFacts, type CopyPage
} from './copy_reports.js';
import { buildActivityRow, type ActivityInput } from '../utils/activity_log.js';

const ID = '0123456789abcdef01234567';
const OTHER = 'fedcba9876543210fedcba98';
const URL_TEXT = `https://api.domdimabot.com/media/${ID}?k=sig`;
const link = (id: string) => `https://api.domdimabot.com/media/${id}?k=sig#t=1`;
const START = 1_000_000;
/** What the pages send for a normal play (media-sources.js copyReport / dimasite copyReportPayload). */
const played = (extra: Record<string, unknown> = {}) => ({
    assetId: ID, kind: 'vp9', playId: 'p-1', failed: false, hw: true, stepDowns: 0, loadMs: 820, startMs: 412, stalls: 0, stallMs: 0,
    dropped: 2, frames: 300, durationMs: 9000, ...extra
});
const OWN: AssetFacts = { owned: true, inLibrary: false, scope: 'private', name: 'Moon_meme' };

beforeEach(() => resetCopyReports());

interface HarnessOptions {
    page?: CopyPage; channelID?: string; socketKey?: string;
    facts?: Record<string, AssetFacts | null | Error>;
    /** Delay each lookup until the test releases it (coalescing). */
    held?: boolean;
    clock?: { now: number };
}

function harness(options: HarnessOptions = {}) {
    const rows: ActivityInput[] = [];
    const lookups: Array<[string, string]> = [];
    const clock = options.clock ?? { now: START };
    const waiting: Array<() => void> = [];
    const page = options.page ?? 'studio';
    const channelID = options.channelID ?? '111';
    const report = createCopyReporter({
        page, channelID, socketKey: options.socketKey ?? 'sock-a',
        deps: {
            now: () => clock.now,
            record: input => { rows.push(input); },
            lookup: async (channel, assetId) => {
                lookups.push([channel, assetId]);
                if (options.held) await new Promise<void>(resolve => waiting.push(resolve));
                const value = options.facts && assetId in options.facts ? options.facts[assetId] : OWN;
                if (value instanceof Error) throw value;
                return value;
            }
        }
    });
    /** A delivery of `assetId` to this channel's pages (what trigger.route.ts / the DimaFX queue record when they send). */
    const socketKey = options.socketKey ?? 'sock-a';
    const deliver = (recipients: string[] = [socketKey], triggerID?: string, assetId = ID) => {
        if (page === 'trigger' || page === 'dimafx') grantCopyReports(page, channelID, link(assetId), triggerID, recipients, clock.now);
    };
    return { rows, lookups, report, deliver, clock, release: () => { for (const run of waiting.splice(0)) run(); }, advance: (ms: number) => { clock.now += ms; } };
}

test('readCopyReport: a normal play; the page decides which id is read', () => {
    assert.deepEqual(readCopyReport(played({ triggerID: 'job_1', eventId: 'ignored' }), 'trigger'), {
        assetId: ID, kind: 'vp9', failed: false, hw: true, stepDowns: 0, stalls: 0, stallMs: 0, startMs: 412, loadMs: 820, dropped: 2, frames: 300,
        durationMs: 9000, playId: 'p-1', triggerID: 'job_1', eventId: null
    });
    assert.equal(readCopyReport(played({ eventId: 'alert-65f0:1', triggerID: 'ignored' }), 'studio')?.eventId, 'alert-65f0:1');
    for (const kind of ['vp9', 'hevc', 'h264', 'webp', 'original', null]) assert.ok(readCopyReport(played({ kind }), 'dimafx'), String(kind));
});

test('readCopyReport: numbers are rounded and clamped to their caps; dropped never exceeds frames; absent counts default', () => {
    const huge = readCopyReport(played({ stepDowns: 99, loadMs: 9e9, startMs: 9e9, stalls: 5000, stallMs: 9e12, dropped: 5e6, frames: 4e6, durationMs: 1e10 }), 'trigger')!;
    assert.deepEqual([huge.stepDowns, huge.loadMs, huge.startMs, huge.stalls, huge.stallMs, huge.dropped, huge.frames, huge.durationMs],
        [REPORT_CAPS.stepDowns, 120_000, 120_000, 1000, REPORT_CAPS.stallMs, 1_000_000, 1_000_000, REPORT_CAPS.durationMs]);
    assert.equal(readCopyReport(played({ startMs: 412.6 }), 'trigger')!.startMs, 413);
    assert.equal(readCopyReport(played({ loadMs: 0.4 }), 'trigger')!.loadMs, 0);
    assert.deepEqual(readCopyReport(played({ dropped: 50, frames: 10 }), 'trigger')!.dropped, 10);
    assert.equal(readCopyReport(played({ frames: null, dropped: 5 }), 'trigger')!.dropped, null, 'dropped without frames means nothing');
    const bare = readCopyReport({ assetId: ID, kind: null, failed: true }, 'trigger')!;
    assert.deepEqual([bare.stepDowns, bare.stalls, bare.stallMs, bare.loadMs, bare.startMs, bare.dropped, bare.frames, bare.durationMs, bare.hw],
        [0, 0, 0, null, null, null, null, null, null], 'old pages without loadMs still read');
    assert.equal(readCopyReport(played({ kind: null, hw: true }), 'trigger')!.hw, null, 'hardware decode means nothing without a named copy');
});

test('readCopyReport: anything malformed is rejected (ids, kinds, strict booleans, negative or non-numbers, URLs)', () => {
    for (const raw of [
        null, 'x', [ID, 'h264'], {},
        played({ assetId: ID.toUpperCase() }), played({ assetId: ID.slice(1) }), played({ assetId: URL_TEXT }), played({ assetId: 42 }),
        played({ kind: 'av1' }), played({ kind: 'H264' }), played({ kind: URL_TEXT }),
        played({ failed: undefined }), played({ failed: 'false' }), played({ failed: 0 }), played({ hw: 1 }), played({ hw: 'yes' }),
        played({ startMs: -1 }), played({ loadMs: -5 }), played({ loadMs: '1' }), played({ stalls: '2' }), played({ stallMs: Number.NaN }),
        played({ frames: Infinity }), played({ dropped: true }),
        played({ triggerID: URL_TEXT }), played({ triggerID: 'a/b' }), played({ triggerID: 7 }), played({ triggerID: '' }),
        played({ playId: 'x'.repeat(101) }), played({ playId: 'a?b' })
    ]) assert.equal(readCopyReport(raw, 'trigger'), null, JSON.stringify(raw));
    assert.equal(readCopyReport(played({ eventId: URL_TEXT }), 'studio'), null);
});

test('outcome: failed (no_start / media_error), skipped when removed before a start, ok otherwise; laggy from the numbers', () => {
    const read = (extra: Record<string, unknown>) => readCopyReport(played(extra), 'trigger')!;
    assert.deepEqual(copyOutcome(read({ failed: true, kind: null, startMs: null })), { outcome: 'failed', reason: 'no_start' });
    assert.deepEqual(copyOutcome(read({ failed: true })), { outcome: 'failed', reason: 'media_error' });
    assert.deepEqual(copyOutcome(read({ kind: null, startMs: null })), { outcome: 'skipped', reason: 'not_started' });
    assert.deepEqual(copyOutcome(read({})), { outcome: 'ok', reason: null });
    assert.equal(isLaggy(read({})), false);
    assert.equal(isLaggy(read({ stalls: 1 })), true);
    assert.equal(isLaggy(read({ startMs: 3001 })), true);
    assert.equal(isLaggy(read({ startMs: 3000 })), false);
    assert.equal(isLaggy(read({ dropped: 16, frames: 300 })), true);
    assert.equal(isLaggy(read({ dropped: 15, frames: 300 })), false);
});

test('a play records one system/media_copy row for the socket channel: numbers in data (12 keys), duration, no URL', async () => {
    const h = harness({ page: 'dimafx', channelID: '533538623' });
    h.deliver(undefined, 'job_1');
    await h.report(played({ triggerID: 'job_1', channelID: '999', url: 'https://s3.invalid/x.mp4' }));
    assert.deepEqual(h.lookups, [['533538623', ID]], 'the channel comes from the socket, never the payload');
    assert.equal(h.rows.length, 1);
    const row = h.rows[0];
    assert.deepEqual({ ...row, dedupeKey: undefined }, {
        kind: 'system', name: 'media_copy', channelID: '533538623', outcome: 'ok', reason: null, ref: ID, durationMs: 9000,
        data: { kind: 'vp9', page: 'dimafx', file: 'Moon_meme', triggerID: 'job_1', stepDowns: 0, loadMs: 820, startMs: 412, stalls: 0, stallMs: 0, dropped: 2, frames: 300, hw: true },
        dedupeKey: undefined
    });
    assert.doesNotMatch(JSON.stringify(row), /https?:|s3\.invalid/);
    const stored = buildActivityRow(row)!;
    assert.equal(Object.keys(stored.data).length, 12, 'every fact survives the 12-key limit');
    assert.equal(stored.durationMs, 9000);
});

test('a failed play is a failed row; a removed one is skipped', async () => {
    const { rows, report } = harness({ page: 'studio' });
    await report(played({ playId: 'a', kind: null, startMs: null, durationMs: null, failed: true, stepDowns: 3, eventId: 'alert-1' }));
    await report(played({ playId: 'b', kind: null, startMs: null, durationMs: null }));
    assert.deepEqual(rows.map(row => [row.outcome, row.reason, row.data?.stepDowns, row.data?.eventId]), [['failed', 'no_start', 3, 'alert-1'], ['skipped', 'not_started', 0, undefined]]);
});

// ── Delivery ledger ──

test('delivery ledger: a trigger-page report needs a delivery to that very socket; one each; then nothing', async () => {
    const h = harness({ page: 'trigger', socketKey: 'obs' });
    const stranger = harness({ page: 'trigger', socketKey: 'stranger' });
    await h.report(played({ playId: 'nothing-sent' }));
    assert.equal(h.rows.length, 0, 'no delivery, no row');
    assert.equal(h.lookups.length, 0, 'an unbound report does not even look the file up');
    h.deliver(['obs']);
    for (const playId of ['s1', 's2']) await stranger.report(played({ playId }));
    assert.equal(stranger.rows.length, 0, 'a socket the file was not sent to cannot use the page\'s allowance');
    assert.equal(deliveriesLeft('trigger', '111', ID, null, 'obs'), 1);
    h.deliver(['obs', 'stranger']);
    for (const playId of ['a', 'b', 'c']) await h.report(played({ playId }));
    assert.equal(h.rows.length, 2, 'two sends to this socket: two reports');
    await stranger.report(played({ playId: 's3' }));
    assert.equal(stranger.rows.length, 1, 'the other socket got it once');
    assert.equal(deliveriesLeft('trigger', '111', ID), 0);
    h.deliver(['obs']);
    await h.report(played({ playId: 'd' }));
    assert.equal(h.rows.length, 3, 'the same file sent again plays (and reports) again');
    grantCopyReports('trigger', '111', link(OTHER), undefined, [], START);
    assert.equal(deliveriesLeft('trigger', '111', OTHER), 0, 'no page connected (Studio only): nothing granted');
});

test('delivery ledger: the trigger id, the asset and the channel must all match', async () => {
    const h = harness({ page: 'trigger' });
    h.deliver(undefined, 'job_1');
    await h.report(played({ playId: 'a' }));
    await h.report(played({ playId: 'b', triggerID: 'job_2' }));
    await h.report(played({ playId: 'c', assetId: OTHER, triggerID: 'job_1' }));
    const other = harness({ page: 'trigger', channelID: '222' });
    await other.report(played({ playId: 'd', triggerID: 'job_1' }));
    const dimafx = harness({ page: 'dimafx' });
    await dimafx.report(played({ playId: 'e', triggerID: 'job_1' }));
    assert.deepEqual([h.rows.length, other.rows.length, dimafx.rows.length], [0, 0, 0]);
    await h.report(played({ playId: 'f', triggerID: 'job_1' }));
    assert.equal(h.rows.length, 1);
});

test('delivery ledger: allowances expire after the TTL; links that are not /media/<id> grant nothing', async () => {
    const h = harness({ page: 'trigger' });
    h.deliver();
    h.advance(DELIVERY_TTL_MS);
    await h.report(played());
    assert.equal(h.rows.length, 0, 'expired');
    assert.equal(deliveryCount(), 0, 'the expired entry is gone');
    for (const url of ['https://s3.invalid/c/clip.mp4', `https://api.domdimabot.com/media/${ID}/sources`, 'not a url', null, 42]) grantCopyReports('trigger', '111', url, undefined, ['s'], START);
    assert.equal(deliveryCount(), 0);
    assert.equal(deliveredAssetId(`https://api.domdimabot.com/media/${ID.toUpperCase()}?k=x#t=2`), ID);
});

test('delivery ledger: DimaFX redeliveries only top up for new sockets', async () => {
    const h = harness({ page: 'dimafx', socketKey: 'a' });
    h.deliver(['a'], 'fx_9');
    h.deliver(['a'], 'fx_9');
    h.deliver(['a'], 'fx_9');
    assert.equal(deliveriesLeft('dimafx', '111', ID, 'fx_9'), 1, 'the same socket redelivered to every 5 s');
    h.deliver(['a', 'b'], 'fx_9');
    assert.equal(deliveriesLeft('dimafx', '111', ID, 'fx_9'), 2, 'a second page came online');
    await h.report(played({ playId: 'a', triggerID: 'fx_9' }));
    h.deliver(['a', 'b'], 'fx_9');
    assert.equal(deliveriesLeft('dimafx', '111', ID, 'fx_9'), 1, 'a redelivery gives a used allowance no new one');
    h.deliver(['c'], 'fx_9');
    assert.equal(deliveriesLeft('dimafx', '111', ID, 'fx_9', 'c'), 1, 'a page that reloaded mid-item (new socket) gets its own');
});

test('delivery ledger: bounded per channel and in total (oldest first), expired entries pruned', () => {
    const asset = (i: number) => i.toString(16).padStart(24, '0');
    for (let i = 0; i < DELIVERIES_PER_CHANNEL + 20; i += 1) grantCopyReports('trigger', '111', link(asset(i)), undefined, ['s'], START);
    assert.equal(deliveryCount(), DELIVERIES_PER_CHANNEL);
    assert.equal(deliveriesLeft('trigger', '111', asset(0)), 0, 'the oldest went first');
    assert.equal(deliveriesLeft('trigger', '111', asset(DELIVERIES_PER_CHANNEL + 19)), 1);
    resetCopyReports();
    const channels = Math.ceil(DELIVERIES_MAX / 50) + 10;
    for (let c = 0; c < channels; c += 1) {
        for (let i = 0; i < 50; i += 1) grantCopyReports('trigger', `c${c}`, link(asset(i)), undefined, ['s'], START);
        // c0 keeps sending: it stays recent, so c1 (idle since) gives way first.
        if (c > 0) grantCopyReports('trigger', 'c0', link(asset(49)), undefined, ['s'], START);
    }
    assert.equal(deliveryCount(), DELIVERIES_MAX);
    assert.equal(deliveriesLeft('trigger', 'c1', asset(0)), 0, 'the channel granted to longest ago gave way');
    assert(deliveriesLeft('trigger', 'c0', asset(49)) > 0, 'an active channel is kept');
    assert.equal(deliveriesLeft('trigger', `c${channels - 1}`, asset(49)), 1);
    // A grant after the TTL prunes that channel's expired entries.
    resetCopyReports();
    for (let i = 0; i < 10; i += 1) grantCopyReports('trigger', '111', link(asset(i)), undefined, ['s'], START);
    grantCopyReports('trigger', '111', link(asset(99)), undefined, ['s'], START + DELIVERY_TTL_MS);
    assert.equal(deliveryCount(), 1);
    // A huge recipient list is capped, and so is one socket's backlog for one file.
    grantCopyReports('trigger', '111', link(asset(98)), undefined, Array.from({ length: 1000 }, (_, i) => `s${i}`), START + DELIVERY_TTL_MS);
    assert.equal(deliveriesLeft('trigger', '111', asset(98)), 50);
    for (let i = 0; i < 20; i += 1) grantCopyReports('trigger', '111', link(asset(98)), undefined, Array.from({ length: 50 }, (_, j) => `r${i}-${j}`), START + DELIVERY_TTL_MS);
    assert.equal(deliveriesLeft('trigger', '111', asset(98)), 50, 'new sockets across sends never grow one entry past 50');
    assert.equal(deliveriesLeft('trigger', '111', asset(98), null, 'r19-49'), 1, 'the newest kept');
    for (let i = 0; i < 30; i += 1) grantCopyReports('trigger', '111', link(asset(97)), undefined, ['s'], START + DELIVERY_TTL_MS);
    assert.equal(deliveriesLeft('trigger', '111', asset(97)), 10);
    grantCopyReports('trigger', '111', link(asset(96)), undefined, ['a/b', 'x?y', '', 'https://x'], START + DELIVERY_TTL_MS);
    assert.equal(deliveriesLeft('trigger', '111', asset(96)), 0, 'odd socket ids grant nothing');
});

test('Overlay Studio reports need no delivery (their namespace is the overlay\'s own)', async () => {
    const h = harness({ page: 'studio' });
    await h.report(played({ eventId: 'alert-1' }));
    assert.equal(h.rows.length, 1);
});

// ── Which files may become a row ──

test('assetAllowed: own files everywhere; library files everywhere; public files except on the trigger page; never another channel\'s private file', () => {
    const facts = (extra: Partial<AssetFacts>): AssetFacts => ({ owned: false, inLibrary: false, scope: 'public', name: 'x', ...extra });
    for (const page of ['trigger', 'dimafx', 'studio'] as const) {
        assert.equal(assetAllowed(facts({ owned: true, scope: 'private' }), page), true, page);
        assert.equal(assetAllowed(facts({ inLibrary: true }), page), true, page);
        assert.equal(assetAllowed(facts({ scope: 'private' }), page), false, page);
        assert.equal(assetAllowed(facts({ scope: 'private', inLibrary: true }), page), false, `${page}: another channel's private file, even in a library`);
        assert.equal(assetAllowed(null, page), false, `${page}: missing, deleted, system or audio`);
    }
    assert.equal(assetAllowed(facts({}), 'trigger'), false, 'a public marketplace id alone does not count on the trigger page');
    assert.equal(assetAllowed(facts({}), 'studio'), true);
    assert.equal(assetAllowed(facts({}), 'dimafx'), true);
});

test('no row for another channel\'s private file, an unusable asset (system, audio, deleted), or a public file on the trigger page', async () => {
    const studio = harness({ page: 'studio', facts: { [ID]: { owned: false, inLibrary: false, scope: 'private', name: 'Secret' }, [OTHER]: null } });
    await studio.report(played({ playId: 'a' }));
    await studio.report(played({ playId: 'b', assetId: OTHER }));
    assert.equal(studio.rows.length, 0);
    resetCopyReports();
    const trigger = harness({ page: 'trigger', facts: { [ID]: { owned: false, inLibrary: false, scope: 'public', name: 'Market' } } });
    trigger.deliver();
    await trigger.report(played());
    assert.equal(trigger.rows.length, 0);
    resetCopyReports();
    const library = harness({ page: 'trigger', facts: { [ID]: { owned: false, inLibrary: true, scope: 'public', name: 'Mine now' } } });
    library.deliver();
    await library.report(played());
    assert.deepEqual(library.rows.map(row => row.data?.file), ['Mine now']);
});

test('a failed lookup records nothing (fails closed) and is not cached', async () => {
    const failing = harness({ facts: { [ID]: new Error('mongo down') } });
    await failing.report(played({ playId: 'a' }));
    await failing.report(played({ playId: 'b' }));
    assert.equal(failing.rows.length, 0);
    assert.equal(failing.lookups.length, 2, 'each report asks again');
});

test('lookups: names cached per channel and asset; unusable assets cached apart and briefly; concurrent lookups coalesce', async () => {
    const h = harness({ facts: { [OTHER]: null } });
    for (let i = 0; i < 5; i += 1) await h.report(played({ playId: `p${i}` }));
    assert.equal(h.lookups.length, 1, 'a looping overlay asks once');
    const second = harness({ channelID: '222' });
    await second.report(played());
    assert.equal(second.lookups.length, 1, 'another channel looks it up for itself');
    await h.report(played({ playId: 'x1', assetId: OTHER }));
    await h.report(played({ playId: 'x2', assetId: OTHER }));
    assert.equal(h.lookups.filter(([, id]) => id === OTHER).length, 1, 'an unusable asset is remembered');
    h.advance(60_000);
    await h.report(played({ playId: 'x3', assetId: OTHER }));
    assert.equal(h.lookups.filter(([, id]) => id === OTHER).length, 2, '…only for a minute');
    await h.report(played({ playId: 'p9' }));
    assert.equal(h.lookups.filter(([, id]) => id === ID).length, 1, 'and never pushed the name out');

    resetCopyReports();
    const held = harness({ held: true });
    const pending = [held.report(played({ playId: 'q1' })), held.report(played({ playId: 'q2' })), held.report(played({ playId: 'q3' }))];
    await new Promise(resolve => setImmediate(resolve));
    held.release();
    await Promise.all(pending);
    assert.deepEqual([held.lookups.length, held.rows.length], [1, 3], 'three reports, one query');
});

// ── Caps ──

test('invalid reports are ignored silently and use no cap slot', async () => {
    const { rows, lookups, report } = harness();
    for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE + 5; i += 1) await report(played({ playId: `p${i}`, failed: 'no' }));
    await report(played({ playId: 'ok' }));
    assert.deepEqual([rows.length, lookups.length], [1, 1]);
});

test('the same showing reported twice is one row; separate showings are separate rows with distinct dedupe keys', async () => {
    const { rows, report } = harness();
    await report(played({ playId: 'p-1', eventId: 'job_1' }));
    await report(played({ playId: 'p-1', eventId: 'job_1', kind: 'h264' }));
    await report(played({ playId: 'p-2', eventId: 'job_1' }));
    await report(played({ playId: undefined }));
    await report(played({ playId: undefined }));
    assert.equal(rows.length, 4, 'reports without a play id are each their own showing');
    assert.equal(new Set(rows.map(row => row.dedupeKey)).size, 4);
    assert.ok(rows.every(row => typeof row.dedupeKey === 'string' && row.dedupeKey.startsWith('media_copy:studio:')));
});

test('each socket is capped per minute; the window slides', async () => {
    const { rows, report, advance } = harness();
    for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE + 10; i += 1) await report(played({ playId: `p${i}` }));
    assert.equal(rows.length, SOCKET_REPORTS_PER_MINUTE);
    advance(60_000);
    await report(played({ playId: 'later' }));
    assert.equal(rows.length, SOCKET_REPORTS_PER_MINUTE + 1);
});

test('a channel page is capped across sockets (20 a minute for the tokenless trigger page); others keep their own cap', async () => {
    const clock = { now: START };
    const sockets = Array.from({ length: Math.ceil(CHANNEL_REPORTS_PER_MINUTE / SOCKET_REPORTS_PER_MINUTE) + 1 }, (_, i) => harness({ socketKey: `s${i}`, clock }));
    let total = 0;
    for (const socket of sockets) {
        for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE; i += 1) await socket.report(played({ playId: `p${i}` }));
        total += socket.rows.length;
    }
    assert.equal(total, CHANNEL_REPORTS_PER_MINUTE);
    const other = harness({ channelID: '222', clock });
    await other.report(played());
    assert.equal(other.rows.length, 1);

    const keys = ['t1', 't2', 't3'];
    const triggerSockets = keys.map(socketKey => harness({ page: 'trigger', socketKey, clock }));
    for (let i = 0; i < 10; i += 1) triggerSockets[0].deliver(keys);
    for (const socket of triggerSockets) for (let i = 0; i < 10; i += 1) await socket.report(played({ playId: `t${i}` }));
    assert.equal(triggerSockets.reduce((sum, socket) => sum + socket.rows.length, 0), TRIGGER_CHANNEL_REPORTS_PER_MINUTE);
    assert.equal(deliveriesLeft('trigger', '111', ID), 30 - TRIGGER_CHANNEL_REPORTS_PER_MINUTE, 'a capped report keeps its allowance');
});

test('the whole process is capped per minute across channels and pages', async () => {
    const clock = { now: START };
    let total = 0;
    for (let c = 0; c < 6; c += 1) {
        for (let s = 0; s < CHANNEL_REPORTS_PER_MINUTE / SOCKET_REPORTS_PER_MINUTE; s += 1) {
            const socket = harness({ channelID: `ch${c}`, socketKey: `s${s}`, clock });
            for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE; i += 1) await socket.report(played({ playId: `p${i}` }));
            total += socket.rows.length;
        }
    }
    assert.equal(total, GLOBAL_REPORTS_PER_MINUTE);
    const late = harness({ channelID: 'late', clock });
    await late.report(played());
    assert.equal(late.rows.length, 0, 'over the process cap');
    clock.now += 60_000;
    await late.report(played({ playId: 'next-minute' }));
    assert.equal(late.rows.length, 1);
});

test('channel windows are bounded (the least recently used one goes; no scan)', async () => {
    const clock = { now: START };
    for (let c = 0; c < 1100; c += 1) {
        clock.now += 200;
        await harness({ channelID: `w${c}`, clock }).report(played());
    }
    assert.ok(channelWindowCount() <= 1000, String(channelWindowCount()));
});

test('a throwing recorder never escapes the handler', async () => {
    const report = createCopyReporter({ page: 'studio', channelID: '111', socketKey: 's', deps: {
        now: () => 0, lookup: async () => OWN, record: () => { throw new Error('boom'); }
    } });
    await report(played());
});
