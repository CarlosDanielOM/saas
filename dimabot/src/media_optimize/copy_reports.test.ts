/** copy_reports.ts: `media-played` validation and clamping, outcomes, caps, dedupe, channel from the socket, the row. */
import assert from 'node:assert/strict';
import test, { beforeEach } from 'node:test';
import {
    CHANNEL_REPORTS_PER_MINUTE, REPORT_CAPS, SOCKET_REPORTS_PER_MINUTE, copyOutcome, createCopyReporter, isLaggy, readCopyReport,
    resetCopyReports, type AssetName, type CopyPage
} from './copy_reports.js';
import { buildActivityRow, type ActivityInput } from '../utils/activity_log.js';

const ID = '0123456789abcdef01234567';
const OTHER = 'fedcba9876543210fedcba98';
const URL_TEXT = `https://api.domdimabot.com/media/${ID}?k=sig`;
/** What the pages send for a normal play (media-sources.js copyReport / dimasite copyReportPayload). */
const played = (extra: Record<string, unknown> = {}) => ({
    assetId: ID, kind: 'vp9', playId: 'p-1', failed: false, hw: true, stepDowns: 0, startMs: 412, stalls: 0, stallMs: 0,
    dropped: 2, frames: 300, durationMs: 9000, ...extra
});

beforeEach(() => resetCopyReports());

function harness(options: { page?: CopyPage; channelID?: string; socketKey?: string; names?: Record<string, AssetName | Error> } = {}) {
    const rows: ActivityInput[] = [];
    const lookups: Array<[string, string]> = [];
    let now = 1_000_000;
    const report = createCopyReporter({
        page: options.page ?? 'trigger', channelID: options.channelID ?? '111', socketKey: options.socketKey ?? 'sock-a',
        deps: {
            now: () => now,
            record: input => { rows.push(input); },
            lookup: async (channelID, assetId) => {
                lookups.push([channelID, assetId]);
                const value = options.names?.[assetId] ?? { exists: true, name: 'Moon_meme' };
                if (value instanceof Error) throw value;
                return value;
            }
        }
    });
    return { rows, lookups, report, advance: (ms: number) => { now += ms; } };
}

test('readCopyReport: a normal play; the page decides which id is read', () => {
    assert.deepEqual(readCopyReport(played({ triggerID: 'job_1', eventId: 'ignored' }), 'trigger'), {
        assetId: ID, kind: 'vp9', failed: false, hw: true, stepDowns: 0, stalls: 0, stallMs: 0, startMs: 412, dropped: 2, frames: 300,
        durationMs: 9000, playId: 'p-1', triggerID: 'job_1', eventId: null
    });
    assert.equal(readCopyReport(played({ eventId: 'alert-65f0:1', triggerID: 'ignored' }), 'studio')?.eventId, 'alert-65f0:1');
    for (const kind of ['vp9', 'hevc', 'h264', 'webp', 'original', null]) assert.ok(readCopyReport(played({ kind }), 'dimafx'), String(kind));
});

test('readCopyReport: numbers are rounded and clamped to their caps; dropped never exceeds frames; absent counts default', () => {
    const huge = readCopyReport(played({ stepDowns: 99, startMs: 9e9, stalls: 5000, stallMs: 9e12, dropped: 5e6, frames: 4e6, durationMs: 1e10 }), 'trigger')!;
    assert.deepEqual([huge.stepDowns, huge.startMs, huge.stalls, huge.stallMs, huge.dropped, huge.frames, huge.durationMs],
        [REPORT_CAPS.stepDowns, 120_000, 1000, REPORT_CAPS.stallMs, 1_000_000, 1_000_000, REPORT_CAPS.durationMs]);
    assert.equal(readCopyReport(played({ startMs: 412.6 }), 'trigger')!.startMs, 413);
    assert.deepEqual(readCopyReport(played({ dropped: 50, frames: 10 }), 'trigger')!.dropped, 10);
    assert.equal(readCopyReport(played({ frames: null, dropped: 5 }), 'trigger')!.dropped, null, 'dropped without frames means nothing');
    const bare = readCopyReport({ assetId: ID, kind: null, failed: true }, 'trigger')!;
    assert.deepEqual([bare.stepDowns, bare.stalls, bare.stallMs, bare.startMs, bare.dropped, bare.frames, bare.durationMs, bare.hw], [0, 0, 0, null, null, null, null, null]);
    assert.equal(readCopyReport(played({ kind: null, hw: true }), 'trigger')!.hw, null, 'hardware decode means nothing without a named copy');
});

test('readCopyReport: anything malformed is rejected (ids, kinds, strict booleans, negative or non-numbers, URLs)', () => {
    for (const raw of [
        null, 'x', [ID, 'h264'], {},
        played({ assetId: ID.toUpperCase() }), played({ assetId: ID.slice(1) }), played({ assetId: URL_TEXT }), played({ assetId: 42 }),
        played({ kind: 'av1' }), played({ kind: 'H264' }), played({ kind: URL_TEXT }),
        played({ failed: undefined }), played({ failed: 'false' }), played({ failed: 0 }), played({ hw: 1 }), played({ hw: 'yes' }),
        played({ startMs: -1 }), played({ stalls: '2' }), played({ stallMs: Number.NaN }), played({ frames: Infinity }), played({ dropped: true }),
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

test('a play records one system/media_copy row for the socket channel: numbers in data (≤ 12 keys), duration, no URL', async () => {
    const { rows, lookups, report } = harness({ page: 'dimafx', channelID: '533538623' });
    await report(played({ triggerID: 'job_1', channelID: '999', url: 'https://s3.invalid/x.mp4' }));
    assert.deepEqual(lookups, [['533538623', ID]], 'the channel comes from the socket, never the payload');
    assert.equal(rows.length, 1);
    const row = rows[0];
    assert.deepEqual({ ...row, dedupeKey: undefined }, {
        kind: 'system', name: 'media_copy', channelID: '533538623', outcome: 'ok', reason: null, ref: ID, durationMs: 9000,
        data: { kind: 'vp9', page: 'dimafx', file: 'Moon_meme', triggerID: 'job_1', stepDowns: 0, startMs: 412, stalls: 0, stallMs: 0, dropped: 2, frames: 300, hw: true },
        dedupeKey: undefined
    });
    assert.doesNotMatch(JSON.stringify(row), /https?:|s3\.invalid/);
    const stored = buildActivityRow(row)!;
    assert.equal(Object.keys(stored.data).length, 11, 'every fact survives the 12-key limit');
    assert.equal(stored.durationMs, 9000);
});

test('a failed play is a failed row; a removed one is skipped', async () => {
    const { rows, report } = harness({ page: 'studio' });
    await report(played({ playId: 'a', kind: null, startMs: null, durationMs: null, failed: true, stepDowns: 3, eventId: 'alert-1' }));
    await report(played({ playId: 'b', kind: null, startMs: null, durationMs: null }));
    assert.deepEqual(rows.map(row => [row.outcome, row.reason, row.data?.stepDowns, row.data?.eventId]), [['failed', 'no_start', 3, 'alert-1'], ['skipped', 'not_started', 0, undefined]]);
});

test('another channel’s private file gets no name; an unknown asset is dropped; a failed lookup records without a name', async () => {
    const { rows, report } = harness({ page: 'studio', names: { [ID]: { exists: true, name: null }, [OTHER]: { exists: false, name: null } } });
    await report(played({ eventId: 'alert-65f0' }));
    await report(played({ assetId: OTHER, playId: 'p-2' }));
    assert.deepEqual(rows.map(row => row.data?.file), [null]);
    resetCopyReports();
    const failing = harness({ names: { [ID]: new Error('mongo down') } });
    await failing.report(played());
    assert.deepEqual(failing.rows.map(row => row.data?.file), [null]);
});

test('invalid reports are ignored silently and use no cap slot', async () => {
    const { rows, lookups, report } = harness();
    for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE + 5; i += 1) await report(played({ playId: `p${i}`, failed: 'no' }));
    await report(played({ playId: 'ok' }));
    assert.deepEqual([rows.length, lookups.length], [1, 1]);
});

test('the same showing reported twice is one row; separate showings are separate rows with distinct dedupe keys', async () => {
    const { rows, report } = harness();
    await report(played({ playId: 'p-1', triggerID: 'job_1' }));
    await report(played({ playId: 'p-1', triggerID: 'job_1', kind: 'h264' }));
    await report(played({ playId: 'p-2', triggerID: 'job_1' }));
    await report(played({ playId: undefined }));
    await report(played({ playId: undefined }));
    assert.equal(rows.length, 4, 'reports without a play id are each their own showing');
    assert.equal(new Set(rows.map(row => row.dedupeKey)).size, 4);
    assert.ok(rows.every(row => typeof row.dedupeKey === 'string' && row.dedupeKey.startsWith('media_copy:trigger:')));
});

test('each socket is capped per minute; the window slides', async () => {
    const { rows, report, advance } = harness();
    for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE + 10; i += 1) await report(played({ playId: `p${i}` }));
    assert.equal(rows.length, SOCKET_REPORTS_PER_MINUTE);
    advance(60_000);
    await report(played({ playId: 'later' }));
    assert.equal(rows.length, SOCKET_REPORTS_PER_MINUTE + 1);
});

test('a channel page is capped across sockets; other channels and pages keep their own cap', async () => {
    const sockets = Array.from({ length: Math.ceil(CHANNEL_REPORTS_PER_MINUTE / SOCKET_REPORTS_PER_MINUTE) + 1 }, (_, i) => harness({ socketKey: `s${i}` }));
    let total = 0;
    for (const socket of sockets) {
        for (let i = 0; i < SOCKET_REPORTS_PER_MINUTE; i += 1) await socket.report(played({ playId: `p${i}` }));
        total += socket.rows.length;
    }
    assert.equal(total, CHANNEL_REPORTS_PER_MINUTE);
    const other = harness({ channelID: '222' });
    await other.report(played());
    const dimafx = harness({ page: 'dimafx' });
    await dimafx.report(played());
    assert.deepEqual([other.rows.length, dimafx.rows.length], [1, 1]);
});

test('names are cached per channel and asset (one lookup for a looping overlay)', async () => {
    const { lookups, report } = harness();
    for (let i = 0; i < 5; i += 1) await report(played({ playId: `p${i}` }));
    assert.equal(lookups.length, 1);
    const second = harness({ channelID: '222' });
    await second.report(played());
    assert.equal(second.lookups.length, 1, 'another channel looks it up for itself');
});

test('a throwing recorder never escapes the handler', async () => {
    const report = createCopyReporter({ page: 'trigger', channelID: '111', socketKey: 's', deps: {
        now: () => 0, lookup: async () => ({ exists: true, name: 'x' }), record: () => { throw new Error('boom'); }
    } });
    await report(played());
});
