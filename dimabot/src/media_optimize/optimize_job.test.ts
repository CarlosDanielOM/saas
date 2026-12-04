import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { optimizeJob, optimizePass, variantKey, type ClaimedMedia, type OptimizeDependencies, type OptimizeQueue } from './optimize_job.js';
import type { MediaProbe, MediaVariant } from './types.js';

const ready = { load: 1, availableMiB: 12_000 };
const h264: MediaProbe = { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mov', vcodec: 'h264', vprofile: 'High',
    pixFmt: 'yuv420p', width: 640, height: 480, fps: 25, durationSec: 8, probedAt: new Date() };

async function fixture(t: TestContext) {
    const directory = await mkdtemp(join(process.env.MEDIA_OPTIMIZE_TEST_TMP ?? tmpdir(), 'media-job-'));
    t.after(() => rm(directory, { recursive: true }));
    const job: ClaimedMedia = { id: 'existing-id', claim: 'existing-token', s3Key: 'files/original.mp4', fileName: 'original.mp4', mimeType: 'video/mp4',
        mediaType: 'video', bytes: 42, optimize: { status: 'running', version: 1, reasons: [], attempts: 1,
            pendingKeys: [], failedKinds: [], updatedAt: new Date() } };
    const state = { owner: job.claim, deleted: false, pending: new Set<string>(), objects: new Set<string>(),
        variants: [] as MediaVariant[], finished: undefined as Parameters<OptimizeDependencies['store']['finish']>[1] | undefined,
        calls: [] as string[][] };
    const owns = (row: ClaimedMedia) => row.claim === state.owner && !state.deleted;
    const stop = new AbortController();
    const deps: OptimizeDependencies = {
        directory, readPressure: async () => ready, log: () => {},
        probe: async () => h264, encode: async () => ({ bytes: 20, width: 640, height: 480, alpha: false }),
        store: {
            claim: async () => null,
            heartbeat: async row => owns(row),
            async trackUpload(row, key) {
                state.calls.push(['track', key]);
                if (!owns(row)) return false;
                state.pending.add(key);
                return true;
            },
            async finish(row, result, _probe, variants) {
                state.calls.push(['finish', result.status]);
                if (!owns(row)) return false;
                state.finished = result;
                state.pending = new Set(result.pendingKeys);
                if (variants) state.variants = variants;
                return true;
            },
        },
        storage: {
            download: async () => { state.calls.push(['download']); return 'downloaded'; },
            async upload(key) {
                state.calls.push(['upload', key]);
                assert(state.pending.has(key), 'key has to reach Mongo before upload');
                state.objects.add(key);
            },
            async delete(keys) {
                state.calls.push(['delete', ...keys]);
                keys.forEach(key => state.objects.delete(key));
                return [];
            },
        },
    };
    return { job, deps, state, stop };
}

test('publishes the tracked output and deletes crash-left keys before downloading', async t => {
    const { job, deps, state, stop } = await fixture(t);
    job.optimize.pendingKeys = ['old-output'];
    state.objects.add('old-output');
    assert.equal(await optimizeJob(job, deps, stop.signal), true);
    assert.deepEqual(state.calls.slice(0, 2), [['delete', 'old-output'], ['download']]);
    assert.equal(state.finished?.status, 'done');
    assert.deepEqual(state.finished?.pendingKeys, []);
    assert.match(state.variants[0].s3Key, /^files\/opt\/[0-9a-f]{16}-h264\.mp4$/);
    assert.deepEqual([...state.objects], [state.variants[0].s3Key]);
});

test('a stale publisher deletes only its own keys and preserves the new claim’s objects', async t => {
    const { job, deps, state, stop } = await fixture(t);
    const upload = deps.storage.upload;
    deps.storage.upload = async (...args) => {
        await upload(...args);
        state.owner = 'winner';
        state.pending.add('winner-s3-key');
        state.objects.add('winner-s3-key');
    };
    assert.equal(await optimizeJob(job, deps, stop.signal), false);
    assert.deepEqual([...state.objects], ['winner-s3-key']);
    assert.equal(state.finished, undefined);
    assert(state.pending.has('winner-s3-key'));
});

test('winning publication survives a lost Mongo acknowledgment', async t => {
    const { job, deps, state, stop } = await fixture(t);
    const finish = deps.store.finish;
    deps.store.finish = async (...args) => {
        await finish(...args);
        throw new Error('simulated dropped reply');
    };
    assert.equal(await optimizeJob(job, deps, stop.signal), false);
    assert.equal(state.finished?.status, 'done');
    assert.deepEqual([...state.objects], [state.variants[0].s3Key]);
});

test('deletion during encode prevents upload even if a new row has the same file name', async t => {
    const { job, deps, state, stop } = await fixture(t);
    const encode = deps.encode;
    deps.encode = async (...args) => {
        state.deleted = true;
        state.objects.add('reupload-original.mp4');
        return encode(...args);
    };
    assert.equal(await optimizeJob(job, deps, stop.signal), false);
    assert.deepEqual([...state.objects], ['reupload-original.mp4']);
    assert(!state.calls.some(call => call[0] === 'upload'));
    assert.equal(state.finished, undefined);
});

test('expired third lease cleans its keys and transitions to failed without an encode or fourth attempt', async t => {
    const { job, deps, state, stop } = await fixture(t);
    job.optimize.attempts = 3;
    job.optimize.pendingKeys = ['third-try'];
    state.objects.add('third-try');
    deps.store.claim = async queue => queue === 'exhausted' ? job : assert.fail(`unexpected ${queue} claim`);
    assert.deepEqual(await optimizePass(deps, stop.signal, 0)(), { events: 1, failed: true });
    assert.equal(state.finished?.status, 'failed');
    assert.equal(state.finished?.attempts, 3);
    assert.equal(state.objects.size, 0);
    assert.deepEqual(state.calls, [['delete', 'third-try'], ['finish', 'failed']]);
});

test('shutdown and intermediate host pressure refund the attempt and remove unpublished uploads', async t => {
    for (const reason of ['shutdown', 'host pressure']) {
        const { job, deps, state, stop } = await fixture(t);
        deps.probe = async () => ({ ...h264, fps: 60 });
        const upload = deps.storage.upload;
        deps.storage.upload = async (...args) => {
            await upload(...args);
            if (reason === 'shutdown') stop.abort();
            else deps.readPressure = async () => ({ load: 9, availableMiB: 15_000 });
        };
        assert.equal(await optimizeJob(job, deps, stop.signal), false);
        assert.equal(state.finished?.status, 'pending');
        assert.equal(state.finished?.attempts, 0);
        assert.equal(state.finished?.nextAttemptAt, null);
        assert.equal(state.objects.size, 0);
    }
});

test('failed cleanup keeps pending keys durable with retry backoff', async t => {
    const { job, deps, state, stop } = await fixture(t);
    job.optimize.pendingKeys = ['old-key'];
    deps.storage.delete = async keys => keys;
    const started = Date.now();
    assert.equal(await optimizeJob(job, deps, stop.signal), false);
    assert.equal(state.finished?.status, 'pending');
    assert.deepEqual(state.finished?.pendingKeys, ['old-key']);
    assert(state.finished.nextAttemptAt!.getTime() >= started + 600_000);
    assert(!state.calls.some(call => call[0] === 'download'));
});

test('independent outputs still publish when another encode or upload fails', async t => {
    const { job, deps, state, stop } = await fixture(t);
    deps.probe = async () => ({ ...h264, fps: 60 });
    const encode = deps.encode;
    deps.encode = async (...args) => {
        if (args[3].kind === 'vp9') throw new Error('bad encode');
        return encode(...args);
    };
    const upload = deps.storage.upload;
    deps.storage.upload = async (...args) => {
        await upload(...args);
        if (args[2].kind === 'hevc') throw new Error('upload acknowledgment lost');
    };
    assert.equal(await optimizeJob(job, deps, stop.signal), true);
    assert.deepEqual(state.finished?.failedKinds, ['vp9', 'hevc']);
    assert.deepEqual(state.variants.map(variant => variant.kind), ['h264']);
    assert.deepEqual([...state.objects], [state.variants[0].s3Key]);
});

test('load gate precedes all claims and fresh work alternates with bounded backfill', async t => {
    const { job, deps, state, stop } = await fixture(t);
    const claimed: OptimizeQueue[] = [];
    deps.store.claim = async (queue, token) => {
        if (queue === 'exhausted') return null;
        claimed.push(queue);
        state.owner = token;
        return { ...job, claim: token };
    };
    const pass = optimizePass(deps, stop.signal, 2);
    deps.readPressure = async () => ({ load: 1, availableMiB: 8100 });
    assert.deepEqual(await pass(), { events: 0 });
    assert.deepEqual(claimed, []);
    deps.readPressure = async () => ready;
    for (let index = 0; index < 6; index++) assert.deepEqual(await pass(), { events: 1, failed: false });
    assert.deepEqual(claimed, ['fresh', 'backfill', 'fresh', 'backfill', 'fresh', 'fresh']);
});

test('variant keys use a random suffix in the original directory or at bucket root', () => {
    assert.match(variantKey('original.mp4', 'vp9'), /^opt\/[0-9a-f]{16}-vp9\.webm$/);
    assert.match(variantKey('directory/sub/original.png', 'webp'), /^directory\/sub\/opt\/[0-9a-f]{16}-webp\.webp$/);
    assert.notEqual(variantKey('file', 'h264'), variantKey('file', 'h264'));
});

test('sustained severe host pressure aborts an in-flight encode and refunds its attempt', async t => {
    const { job, deps, state, stop } = await fixture(t);
    t.mock.timers.enable({ apis: ['setInterval'] });
    let now = 0;
    t.mock.method(performance, 'now', () => now);
    const encoding = Promise.withResolvers<void>();
    let encodingSignal: AbortSignal | undefined;
    deps.encode = async (_input, _output, _probe, _copy, signal) => {
        encodingSignal = signal;
        encoding.resolve();
        return new Promise((_resolve, reject) => signal.addEventListener('abort', () => reject(signal.reason), { once: true }));
    };
    const result = optimizeJob(job, deps, stop.signal);
    await encoding.promise;
    const sample = async (load: number) => {
        deps.readPressure = async () => ({ ...ready, load });
        now += 5000;
        t.mock.timers.tick(5000);
        await new Promise(resolve => setImmediate(resolve));
    };
    await sample(17);
    await sample(17);
    await sample(8); // A healthy sample resets the sustained-pressure window.
    for (let count = 0; count < 3; count++) {
        await sample(17);
        assert.equal(encodingSignal?.aborted, false);
    }
    await sample(17);
    assert.equal(await result, false);
    assert.equal(encodingSignal?.aborted, true);
    assert.equal(state.finished?.status, 'pending');
    assert.equal(state.finished?.attempts, 0);
});

test('deletion sweep waits for the load gate and runs at most once per five minutes', async t => {
    const { deps, stop } = await fixture(t);
    t.mock.timers.enable({ apis: ['Date'], now: new Date('2026-12-04T00:00:00Z') });
    const sweeps: number[] = [];
    deps.sweepDeletions = async now => { sweeps.push(now.getTime()); return { events: 0, failed: false }; };
    const pass = optimizePass(deps, stop.signal, 0);
    deps.readPressure = async () => ({ ...ready, load: 9 });
    await pass();
    assert.equal(sweeps.length, 0);
    deps.readPressure = async () => ready;
    await pass();
    t.mock.timers.tick(299_999);
    await pass();
    assert.equal(sweeps.length, 1);
    t.mock.timers.tick(1);
    await pass();
    assert.equal(sweeps.length, 2);
    assert.equal(sweeps[1] - sweeps[0], 300_000);
});
