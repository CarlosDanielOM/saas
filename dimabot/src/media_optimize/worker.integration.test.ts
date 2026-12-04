import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { once } from 'node:events';
import { readFile } from 'node:fs/promises';
import { createServer, type Server } from 'node:http';
import { join } from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';
import mongoose from 'mongoose';
import type { IMediaAsset } from '../schemas/media_asset.schema.js';
import { mongoOptimizeStore } from './mongo_store.js';
import type { MediaOptimizeState } from './types.js';

const mongoUri = process.env.MEDIA_OPTIMIZE_TEST_MONGO;
const fixtures = process.env.MEDIA_OPTIMIZE_FIXTURES;
const ObjectId = mongoose.mongo.ObjectId;
const exec = promisify(execFile);

function decodeAwsChunks(payload: Buffer): Buffer {
    const parts: Buffer[] = [];
    for (let offset = 0; offset < payload.length;) {
        const lineEnd = payload.indexOf('\r\n', offset);
        assert(lineEnd > offset, 'AWS chunk size line');
        const length = payload.toString('ascii', offset, lineEnd).split(';')[0];
        assert.match(length, /^[0-9a-f]+$/i);
        const size = Number.parseInt(length, 16);
        if (!size) return Buffer.concat(parts);
        const start = lineEnd + 2;
        const end = start + size;
        assert.equal(payload.toString('ascii', end, end + 2), '\r\n');
        parts.push(payload.subarray(start, end));
        offset = end + 2;
    }
    throw new Error('AWS chunked upload lacked the terminal chunk');
}

function optimize(status: MediaOptimizeState['status'], fields: Partial<MediaOptimizeState> = {}): MediaOptimizeState {
    return { status, version: 1, reasons: [], attempts: 0, pendingKeys: [], failedKinds: [], updatedAt: new Date(), ...fields };
}

function row(s3Key: string, fields: Partial<IMediaAsset> = {}): IMediaAsset {
    return { _id: new ObjectId(), s3Key, bucket: 'fixtures', bytes: 42, originalName: 'index-end.mp4', fileName: 'index-end.mp4',
        mimeType: 'video/mp4', mediaType: 'video', scope: 'private', createdAt: new Date(), deletedAt: null, ...fields } as IMediaAsset;
}

async function isolatedMongo() {
    const parsed = new URL(mongoUri!);
    assert.equal(parsed.hostname, '127.0.0.1');
    assert.equal(parsed.pathname, '/media-optimize-fixtures');
    const connection = await new mongoose.mongo.MongoClient(mongoUri!, { serverSelectionTimeoutMS: 4000 }).connect();
    const collection = connection.db().collection<IMediaAsset>('mediaassets');
    await collection.deleteMany({});
    await connection.db().collection('media_optimize_worker_state').deleteMany({});
    return { connection, collection };
}

function fixtureS3Endpoint(server: Server): string {
    const endpoint = server.address();
    assert(endpoint && typeof endpoint === 'object');
    return `http://127.0.0.1:${endpoint.port}`;
}

function runWorkerOnce(endpoint: string) {
    return exec(process.execPath, ['--import', 'tsx', 'src/workers/media_optimize.worker.ts', '--once'], {
        timeout: 20_000,
        env: { PATH: process.env.PATH, NODE_ENV: 'production', MONGO_URI: mongoUri!, S3_BUCKET: 'fixtures',
            S3_ENDPOINT_URL: endpoint, S3_REGION: 'test', S3_ACCESS_KEY: 'test', S3_SECRET_KEY: 'test',
            OTEL_SDK_DISABLED: 'true', MEDIA_OPTIMIZE_BACKFILL_LIMIT: '0' },
    });
}

test('Mongo claims newest eligible jobs, heartbeats, and atomically rejects obsolete leases and s3Keys', { skip: !mongoUri }, async () => {
    const { connection, collection } = await isolatedMongo();
    try {
        const now = new Date();
        const older = new Date(now.getTime() - 10_000);
        const old = row('old', { createdAt: older, optimize: optimize('pending', { nextAttemptAt: null }) });
        const current = row('current', { optimize: optimize('pending') });
        const crashed = row('crashed', { createdAt: older, optimize: optimize('running', { attempts: 3, leaseUntil: older, pendingKeys: ['old-key'] }) });
        const legacy = row('legacy');
        await collection.insertMany([old, current, crashed, legacy, row('system', { scope: 'system' }), row('library/thumbnails/frame.jpg'),
            row('deleted', { deletedAt: now, optimize: optimize('pending') }),
            row('retry', { optimize: optimize('pending', { nextAttemptAt: new Date(now.getTime() + 300_000) }) })]);
        const store = await mongoOptimizeStore(connection.db(), collection.collectionName);
        const exhausted = await store.claim('exhausted', 'terminal', now);
        assert.equal(exhausted?.id, crashed._id.toHexString());
        assert.equal(exhausted?.optimize.attempts, 3);
        assert.deepEqual(exhausted?.optimize.pendingKeys, ['old-key']);
        const first = await store.claim('fresh', 'first', now);
        assert.equal(first?.id, current._id.toHexString());
        assert.equal(first?.optimize.attempts, 1);
        assert.equal(await store.heartbeat(first!, now), true);
        assert.equal(await store.trackUpload(first!, 'first-key', now), true);
        await collection.updateOne({ _id: current._id }, { $set: { 'optimize.leaseUntil': older } });
        const second = await store.claim('fresh', 'second', now);
        assert.equal(second?.id, current._id.toHexString());
        assert.equal(second?.optimize.attempts, 2);
        assert.deepEqual(second?.optimize.pendingKeys, ['first-key']);
        assert.equal(await store.trackUpload(first!, 'obsolete-key', now), false);
        assert.equal(await store.finish(first!, optimize('done')), false);
        assert.equal(await store.trackUpload(second!, 'second-key', now), true);
        await collection.updateOne({ _id: current._id }, { $set: { s3Key: 'replacement' } });
        assert.equal(await store.finish(second!, optimize('done')), false);
        const backfill = await store.claim('backfill', 'legacy', now);
        assert.equal(backfill?.id, legacy._id.toHexString());
        assert.equal(backfill?.optimize.attempts, 1);
        assert.equal(await store.claim('backfill', 'unexpected', now), null);
        const next = await store.claim('fresh', 'old', now);
        assert.equal(next?.id, old._id.toHexString());
        assert.equal(await store.claim('fresh', 'unexpected', now), null);
    } finally { await connection.close(); }
});

test('bounded backfill survives a restart and deletion of the first claimed asset', { skip: !mongoUri }, async () => {
    const { connection, collection } = await isolatedMongo();
    try {
        const initial = await mongoOptimizeStore(connection.db(), collection.collectionName, 1);
        assert.equal(await initial.claim('backfill', 'empty', new Date()), null);
        const job = row('backfill-first');
        await collection.insertOne(job);
        assert.equal((await initial.claim('backfill', 'first', new Date()))?.id, job._id.toHexString());
        await collection.deleteOne({ _id: job._id });
        const next = row('backfill-second');
        await collection.insertOne(next);
        const restarted = await mongoOptimizeStore(connection.db(), collection.collectionName, 1);
        assert.equal(await restarted.claim('backfill', 'second', new Date()), null);
        const unlimited = await mongoOptimizeStore(connection.db(), collection.collectionName);
        assert.equal((await unlimited.claim('backfill', 'unlimited', new Date()))?.id, next._id.toHexString());
    } finally { await connection.close(); }
});

test('cron --once cleans crash-left S3 data and publishes through the production worker entry point', { skip: !mongoUri || !fixtures }, async () => {
    const { connection, collection } = await isolatedMongo();
    const source = await readFile(join(fixtures!, 'index-end.mp4'));
    const original = 'private/input.mp4';
    const orphan = 'private/opt/old-h264.mp4';
    const objects = new Map<string, Buffer>([[original, source], [orphan, Buffer.from('old variant')]]);
    const calls: string[] = [];
    const errors: unknown[] = [];
    // Minimal S3-compatible HTTP server. The AWS SDK uses real signed requests and streaming file bodies.
    const s3 = createServer((request, response) => {
        void (async () => {
            const key = decodeURIComponent(new URL(request.url!, 'http://127.0.0.1').pathname).replace(/^\/fixtures\//, '');
            calls.push(`${request.method} ${key}`);
            if (request.method === 'GET') {
                const object = objects.get(key);
                assert(object);
                response.setHeader('content-length', object.length);
                response.end(object);
            } else if (request.method === 'DELETE') {
                objects.delete(key);
                response.writeHead(204).end();
            } else {
                assert.equal(request.method, 'PUT');
                assert.equal(request.headers['x-amz-acl'], 'public-read');
                assert.equal(request.headers['cache-control'], 'public, max-age=31536000, immutable');
                assert.equal(request.headers['content-type'], 'video/mp4');
                const live = await collection.findOne({ s3Key: original });
                assert(live?.optimize?.pendingKeys.includes(key));
                const parts: Buffer[] = [];
                for await (const chunk of request) parts.push(chunk);
                const body = Buffer.concat(parts);
                const awsChunked = request.headers['content-encoding']?.includes('aws-chunked');
                const object = awsChunked ? decodeAwsChunks(body) : body;
                const length = awsChunked ? request.headers['x-amz-decoded-content-length'] : request.headers['content-length'];
                assert.equal(Number(length), object.length);
                objects.set(key, object);
                response.setHeader('etag', '"fixture-etag"');
                response.end();
            }
        })().catch(error => { errors.push(error); response.writeHead(500).end(); });
    });
    try {
        await collection.insertOne(row(original, { bytes: source.length, optimize: optimize('running', { attempts: 1,
            leaseUntil: new Date(0), pendingKeys: [orphan] }) }));
        s3.listen(0, '127.0.0.1');
        await once(s3, 'listening');
        const { stdout } = await runWorkerOnce(fixtureS3Endpoint(s3));
        assert.match(stdout, /media-optimize: ready/);
        assert.deepEqual(errors, []);
        const live = await collection.findOne({ s3Key: original });
        assert.equal(live?.optimize?.status, 'done');
        assert.equal(live?.optimize?.attempts, 2);
        assert.deepEqual(live?.optimize?.pendingKeys, []);
        assert.equal(live?.variants?.length, 1);
        const variant = live!.variants![0];
        assert.match(variant.s3Key, /^private\/opt\/[0-9a-f]{16}-h264\.mp4$/);
        assert.equal(variant.kind, 'h264');
        assert.equal(variant.remux, true);
        assert.equal(variant.bytes, objects.get(variant.s3Key)?.length);
        assert.deepEqual(calls, [`DELETE ${orphan}`, `GET ${original}`, `PUT ${variant.s3Key}`]);
        assert.deepEqual([...objects.keys()], [original, variant.s3Key]);
    } finally {
        s3.close();
        await connection.close();
    }
});

test('a tracked PUT landing after tombstoning is removed by the cron deletion sweep', { skip: !mongoUri }, async () => {
    const { connection, collection } = await isolatedMongo();
    const original = 'private/tombstoned.mp4';
    const thumbnail = 'library/thumbnails/example.jpg';
    const lateKey = 'private/opt/late-h264.mp4';
    const asset = row(original, { optimize: optimize('pending') });
    const objects = new Set([original, thumbnail]);
    const incoming = Promise.withResolvers<string>();
    const finishPut = Promise.withResolvers<void>();
    const s3 = createServer((request, response) => {
        const key = decodeURIComponent(new URL(request.url!, 'http://127.0.0.1').pathname).replace(/^\/fixtures\//, '');
        if (request.method === 'PUT') {
            request.resume();
            request.on('end', () => {
                incoming.resolve(key);
                void finishPut.promise.then(() => {
                    objects.add(key);
                    response.writeHead(200).end();
                });
            });
        } else if (request.method === 'DELETE') {
            objects.delete(key);
            response.writeHead(204).end();
        } else response.writeHead(405).end();
    });
    let upload: Promise<Response> | undefined;
    try {
        s3.listen(0, '127.0.0.1');
        await once(s3, 'listening');
        const endpoint = fixtureS3Endpoint(s3);
        const store = await mongoOptimizeStore(connection.db(), collection.collectionName);
        await collection.insertOne(asset);
        const now = new Date();
        const claimed = await store.claim('fresh', 'worker-claim', now);
        assert(claimed);
        assert.equal(await store.trackUpload(claimed, lateKey, now), true);
        upload = fetch(`${endpoint}/fixtures/${lateKey}`, { method: 'PUT', body: 'late variant', signal: AbortSignal.timeout(10_000) });
        assert.equal(await Promise.race([incoming.promise, upload.then(() => assert.fail('PUT completed before tombstoning'))]), lateKey);

        // Simulate the API's atomic tombstone followed by its immediate S3 deletes.
        const tombstone = await collection.findOneAndUpdate({ _id: asset._id, deletedAt: null }, [{ $set: {
            deletedAt: now, deletion: { requestedAt: now, keys: { $concatArrays: [[original, thumbnail], '$optimize.pendingKeys'] } },
            'optimize.claim': null, 'optimize.leaseUntil': null,
        } }], { returnDocument: 'after' });
        assert(tombstone?.deletion);
        assert.deepEqual(tombstone.deletion.keys, [original, thumbnail, lateKey]);
        for (const key of tombstone.deletion.keys) {
            assert((await fetch(`${endpoint}/fixtures/${key}`, { method: 'DELETE' })).ok);
        }
        assert.equal(objects.size, 0);
        assert.equal(await store.claim('fresh', 'new-job', now), null);
        assert.equal(await store.trackUpload(claimed, 'another-key', now), false);
        assert.equal(await store.finish(claimed, optimize('done')), false);

        finishPut.resolve();
        assert((await upload).ok);
        assert.deepEqual([...objects], [lateKey]);
        const early = await store.sweepDeletions(new Date(now.getTime() + 599_999), {
            deleteKeys: async () => assert.fail('tombstone is still in the grace period'), log: () => {}, stopping: new AbortController().signal,
        });
        assert.deepEqual(early, { events: 0, failed: false });
        await collection.updateOne({ _id: asset._id }, { $set: { 'deletion.requestedAt': new Date(now.getTime() - 600_000) } });

        const { stdout } = await runWorkerOnce(endpoint);
        assert.match(stdout, /media-optimize: ready/);
        assert.equal(await collection.findOne({ _id: asset._id }), null);
        assert.equal(objects.size, 0);
    } finally {
        finishPut.resolve();
        if (upload) await Promise.allSettled([upload]);
        s3.close();
        await connection.close();
    }
});

test('tombstone sweep uses all key sources, preserves a failed row, and ignores ordinary soft deletion', { skip: !mongoUri }, async () => {
    const { connection, collection } = await isolatedMongo();
    try {
        const now = new Date();
        const requestedAt = new Date(now.getTime() - 600_000);
        const snapshotKey = 'opt/snapshot-only';
        const pending = 'opt/pending';
        const variant = { kind: 'h264', s3Key: 'opt/ready', bytes: 42, mimeType: 'video/mp4', remux: true,
            version: 1, createdAt: requestedAt } as const;
        const deleted = row('original', { deletedAt: requestedAt, deletion: { requestedAt, keys: ['thumbnail', snapshotKey] },
            optimize: optimize('running', { pendingKeys: [snapshotKey, pending] }), variants: [variant] });
        const softDeleted = row('legacy-deleted', { deletedAt: requestedAt });
        await collection.insertMany([deleted, softDeleted]);
        const store = await mongoOptimizeStore(connection.db(), collection.collectionName);
        const logs: unknown[] = [];
        const calls: string[][] = [];
        let fail = true;
        const sweep = (time = now) => store.sweepDeletions(time, {
            deleteKeys: async keys => { calls.push(keys); return fail ? [pending] : []; },
            log: (_message, details) => logs.push(details), stopping: new AbortController().signal,
        });
        assert.deepEqual(await sweep(), { events: 1, failed: true });
        assert(await collection.findOne({ _id: deleted._id }));
        assert.deepEqual(logs, [{ id: deleted._id.toHexString(), keys: [pending] }]);
        fail = false;
        assert.deepEqual(await sweep(), { events: 0, failed: false });
        assert.deepEqual(await sweep(new Date(now.getTime() + 5 * 60_000)), { events: 1, failed: false });
        assert.deepEqual(calls, Array.from({ length: 2 }, () => ['original', 'thumbnail', snapshotKey, pending, variant.s3Key]));
        assert.equal(await collection.findOne({ _id: deleted._id }), null);
        assert(await collection.findOne({ _id: softDeleted._id }));
    } finally { await connection.close(); }
});
