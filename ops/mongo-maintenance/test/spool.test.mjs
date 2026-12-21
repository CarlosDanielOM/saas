import test from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import * as nodeFs from 'node:fs/promises';
import path from 'node:path';
import { Spool, SpoolError } from '../src/spool.mjs';
import { tempDir } from './helpers.mjs';

const key = () => crypto.randomBytes(32);
const put = (spool, id, extra = {}) => spool.put({ source: 'polar', kind: 'webhook', providerId: id, body: Buffer.from(`{"id":"${id}"}`), ...extra });
const noFreeFloor = { minFreeBytes: 0 };

async function spoolDir(t) {
    const root = await tempDir(t);
    const dir = path.join(root, 'spool');
    await fs.mkdir(dir, { mode: 0o700 });
    return dir;
}

test('stores, deduplicates and keeps entries across a restart; names reveal no IDs', async (t) => {
    const dir = await spoolDir(t); const masterKey = key();
    let spool = await Spool.open({ dir, masterKey, limits: noFreeFloor });
    assert.equal((await put(spool, 'wh_1')).status, 'stored');
    assert.equal((await put(spool, 'wh_1')).status, 'duplicate');
    assert.equal((await put(spool, 'wh_2')).status, 'stored');
    await spool.close();
    const names = await fs.readdir(path.join(dir, 'pending'));
    assert.equal(names.length, 2);
    assert.ok(names.every((n) => !n.includes('wh_')));
    const raw = await fs.readFile(path.join(dir, 'pending', names[0]));
    assert.ok(!raw.includes(Buffer.from('wh_')), 'contents are encrypted');
    spool = await Spool.open({ dir, masterKey, limits: noFreeFloor });
    t.after(() => spool.close());
    assert.equal(spool.stats().entries, 2);
    assert.equal((await put(spool, 'wh_1')).status, 'duplicate');
    const third = await put(spool, 'wh_3');
    assert.equal(third.seq, 3, 'seq continues after restart');
    assert.deepEqual((await spool.list()).map((e) => e.envelope.providerId), ['wh_1', 'wh_2', 'wh_3']);
});

test('a restart with the wrong key is refused before anything is accepted', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: noFreeFloor });
    await put(spool, 'wh_1');
    await spool.close();
    await assert.rejects(Spool.open({ dir, masterKey: key(), limits: noFreeFloor }), /key does not match/);
    // Removing the key check file does not help: entries without it are refused too.
    await fs.unlink(path.join(dir, 'keycheck'));
    await assert.rejects(Spool.open({ dir, masterKey: key(), limits: noFreeFloor }), /key check file is missing/);
});

test('a changed or renamed entry stops the start (full integrity scan)', async (t) => {
    const dir = await spoolDir(t); const masterKey = key();
    const spool = await Spool.open({ dir, masterKey, limits: noFreeFloor });
    await put(spool, 'wh_1'); await put(spool, 'wh_2');
    await spool.close();
    const [a, b] = await fs.readdir(path.join(dir, 'pending'));
    const file = path.join(dir, 'pending', a);
    const bytes = await fs.readFile(file); bytes[bytes.length - 20] ^= 0xff; await fs.writeFile(file, bytes);
    await assert.rejects(Spool.open({ dir, masterKey, limits: noFreeFloor }), /integrity/);
    bytes[bytes.length - 20] ^= 0xff; await fs.writeFile(file, bytes);
    await fs.rename(path.join(dir, 'pending', b), path.join(dir, 'pending', 'f'.repeat(48)));
    await assert.rejects(Spool.open({ dir, masterKey, limits: noFreeFloor }), /integrity/);
});

test('the receiver lock is never taken over; an operator unlock is required', async (t) => {
    const dir = await spoolDir(t); const masterKey = key();
    const first = await Spool.open({ dir, masterKey, limits: noFreeFloor });
    await assert.rejects(Spool.open({ dir, masterKey, limits: noFreeFloor }), (e) => e.code === 'SPOOL_LOCKED');
    // Simulate a crash: the lock file stays, its heartbeat goes stale. Still refused.
    await fs.writeFile(path.join(dir, 'lock.json'), JSON.stringify({ instance: 'old', pid: 1, heartbeatAt: '2000-01-01T00:00:00Z' }));
    await assert.rejects(Spool.open({ dir, masterKey, limits: noFreeFloor }), (e) => e.code === 'SPOOL_LOCKED');
    await Spool.unlock({ dir });
    const second = await Spool.open({ dir, masterKey, limits: noFreeFloor });
    t.after(() => second.close());
    await first.close();
    await assert.rejects(Spool.open({ dir, masterKey, limits: noFreeFloor }), (e) => e.code === 'SPOOL_LOCKED');
});

test('a lock taken by another instance or a failed heartbeat makes every later put fail', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: noFreeFloor, heartbeatMs: 20 });
    t.after(() => spool.close());
    await fs.writeFile(path.join(dir, 'lock.json'), JSON.stringify({ instance: 'intruder', heartbeatAt: new Date().toISOString() }));
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(spool.healthy, false);
    await assert.rejects(put(spool, 'wh_1'), (e) => e.code === 'SPOOL_UNHEALTHY');
});

test('limits hold under concurrent puts (entries, bytes, per-entry size)', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: { ...noFreeFloor, maxEntries: 5 } });
    t.after(() => spool.close());
    const results = await Promise.allSettled(Array.from({ length: 20 }, (_, i) => put(spool, `wh_${i}`)));
    assert.equal(results.filter((r) => r.status === 'fulfilled').length, 5);
    assert.ok(results.filter((r) => r.status === 'rejected').every((r) => r.reason.code === 'SPOOL_FULL'));
    assert.equal((await fs.readdir(path.join(dir, 'pending'))).length, 5);
    // A duplicate of a stored entry is still acknowledged when full.
    assert.equal((await put(spool, 'wh_0')).status, 'duplicate');

    const dir2 = await spoolDir(t);
    const small = await Spool.open({ dir: dir2, masterKey: key(), limits: { ...noFreeFloor, maxBytes: 600, maxEnvelopeBytes: 400 } });
    t.after(() => small.close());
    await assert.rejects(small.put({ source: 'polar', kind: 'webhook', providerId: 'big', body: Buffer.alloc(500) }), (e) => e.code === 'SPOOL_FULL');
    const bytes = await Promise.allSettled(Array.from({ length: 6 }, (_, i) => put(small, `w${i}`)));
    const stored = bytes.filter((r) => r.status === 'fulfilled').length;
    assert.ok(stored >= 1 && stored < 6);
    assert.ok(small.stats().bytes <= 600);
});

test('concurrent puts of one ID store it once and acknowledge the rest as duplicates', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: noFreeFloor });
    t.after(() => spool.close());
    const results = await Promise.all(Array.from({ length: 10 }, () => put(spool, 'same')));
    assert.equal(results.filter((r) => r.status === 'stored').length, 1);
    assert.equal(results.filter((r) => r.status === 'duplicate').length, 9);
});

test('different identity under the same ID is kept as a conflict and never replaces the original', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: noFreeFloor });
    t.after(() => spool.close());
    const base = { source: 'dimafx', kind: 'bits-purchase', providerId: 'tx-1', body: Buffer.from('{}') };
    assert.equal((await spool.put({ ...base, binding: { channelID: '1', userID: 'a' } })).status, 'stored');
    assert.equal((await spool.put({ ...base, binding: { channelID: '1', userID: 'b' } })).status, 'conflict');
    assert.equal((await spool.put({ ...base, binding: { channelID: '1', userID: 'b' } })).status, 'conflict');
    const pending = await spool.list('pending');
    assert.equal(pending.length, 1);
    assert.deepEqual(pending[0].envelope.binding, { channelID: '1', userID: 'a' });
    assert.equal((await spool.list('conflicts')).length, 1);
});

function faultyIo({ failDirSync = 0, enospc = false } = {}) {
    let dirSyncFailures = failDirSync;
    return {
        ...nodeFs,
        async open(file, flags, mode) {
            if (enospc && flags === 'wx') { const e = new Error('no space'); e.code = 'ENOSPC'; throw e; }
            const handle = await nodeFs.open(file, flags, mode);
            const isDir = (await handle.stat()).isDirectory();
            if (isDir && flags === 'r' && dirSyncFailures > 0) {
                return { sync: async () => { dirSyncFailures -= 1; const e = new Error('EIO'); e.code = 'EIO'; throw e; }, close: () => handle.close(), stat: () => handle.stat() };
            }
            return handle;
        }
    };
}

test('a failed fsync is not acknowledged; the retry re-syncs before answering duplicate', async (t) => {
    const dir = await spoolDir(t); const masterKey = key();
    // First open normally to create the key check file, then reopen with a failing directory fsync.
    await (await Spool.open({ dir, masterKey, limits: noFreeFloor })).close();
    const io = faultyIo();
    const spool = await Spool.open({ dir, masterKey, limits: noFreeFloor, io });
    t.after(() => spool.close());
    const flaky = faultyIo({ failDirSync: 1 });
    Object.assign(io, { open: flaky.open });
    await assert.rejects(put(spool, 'wh_1'), SpoolError);
    assert.equal(spool.stats().entries, 1, 'linked file counted against the limits');
    assert.equal((await put(spool, 'wh_1')).status, 'duplicate', 'retry syncs the file and directory, then acknowledges');
    // A duplicate whose re-sync fails is not acknowledged either.
    Object.assign(io, { open: faultyIo({ failDirSync: 1 }).open });
    await assert.rejects(put(spool, 'wh_1'), SpoolError);
});

test('ENOSPC is reported as SPOOL_FULL', async (t) => {
    const dir = await spoolDir(t); const masterKey = key();
    await (await Spool.open({ dir, masterKey, limits: noFreeFloor })).close();
    const io = faultyIo();
    const spool = await Spool.open({ dir, masterKey, limits: noFreeFloor, io });
    t.after(() => spool.close());
    Object.assign(io, { open: faultyIo({ enospc: true }).open });
    await assert.rejects(put(spool, 'wh_1'), (e) => e.code === 'SPOOL_FULL');
});

test('free-space floor refuses writes', async (t) => {
    const dir = await spoolDir(t);
    const spool = await Spool.open({ dir, masterKey: key(), limits: { minFreeBytes: Number.MAX_SAFE_INTEGER } });
    t.after(() => spool.close());
    await assert.rejects(put(spool, 'wh_1'), (e) => e.code === 'SPOOL_FULL');
});

test('refuses a spool directory others can read, and leftover temp files are removed', async (t) => {
    const dir = await spoolDir(t);
    await fs.chmod(dir, 0o755);
    await assert.rejects(Spool.open({ dir, masterKey: key() }), /group or others/);
    await fs.chmod(dir, 0o700);
    await fs.mkdir(path.join(dir, 'tmp'), { mode: 0o700 });
    await fs.writeFile(path.join(dir, 'tmp', '.tmp-crash'), 'partial');
    const spool = await Spool.open({ dir, masterKey: key(), limits: noFreeFloor });
    t.after(() => spool.close());
    assert.deepEqual(await fs.readdir(path.join(dir, 'tmp')), []);
});

test('bad configuration cannot silently disable storage limits', async (t) => {
    const dir = await spoolDir(t);
    for (const limits of [{ maxEntries: NaN }, { maxBytes: Infinity }, { maxBytes: -1 }, { minFreeBytes: NaN }]) {
        await assert.rejects(Spool.open({ dir, masterKey: key(), limits }), /Invalid spool limit/);
    }
});

test('a duplicate handed off during fsync is checked in replayed', async (t) => {
    const dir = await spoolDir(t);
    const masterKey = key();
    let move;
    const io = { ...nodeFs, async open(file, flags, mode) {
        if (move && flags === 'r' && path.dirname(file) === path.join(dir, 'pending')) await move();
        return nodeFs.open(file, flags, mode);
    } };
    const receiver = await Spool.open({ dir, masterKey, io });
    const replay = await Spool.open({ dir, masterKey, role: 'replayer' });
    t.after(async () => { await receiver.close(); await replay.close(); });
    await put(receiver, 'retry');
    const [item] = await replay.list();
    move = () => replay.markReplayed(item.name);
    assert.deepEqual(await put(receiver, 'retry'), { status: 'duplicate', seq: item.seq, state: 'replayed' });
});
