import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { runWorker } from './worker_loop.js';

const IDLE_MS = 10_000;

await runWorker({
    name: 'media-optimize', prefix: 'media_optimize', batchMetric: 'batch_assets',
    dryRun: 'media-optimize: check host pressure, then optimize at most one asset per pass',
    onFailure: 'retry',
    async setup(stopping) {
        const [{ getMongoDBConnection }, { MediaAssetSchema }, { mongoOptimizeStore }, storage, { encodeVariant },
            { optimizePass, MAX_INPUT_BYTES }, { prepareWorkDirectory, readHostPressure, stopOrphanEncoders }, { probeWorkerFile }] = await Promise.all([
            import('../utils/databases/mongodb.database.js'), import('../schemas/media_asset.schema.js'),
            import('../media_optimize/mongo_store.js'), import('../utils/s3.js'), import('../media_optimize/encode.js'),
            import('../media_optimize/optimize_job.js'), import('../media_optimize/host.js'), import('../media_optimize/probe.js'),
        ]);
        const configuredLimit = process.env.MEDIA_OPTIMIZE_BACKFILL_LIMIT;
        const backfillLimit = configuredLimit === undefined ? Infinity : Number(configuredLimit);
        if (configuredLimit !== undefined && (!/^\d+$/.test(configuredLimit) || !Number.isSafeInteger(backfillLimit))) {
            throw new Error('MEDIA_OPTIMIZE_BACKFILL_LIMIT must be a non-negative integer');
        }
        const directory = join(tmpdir(), 'dima-media-optimize');
        await stopOrphanEncoders();
        await prepareWorkDirectory(directory);
        await getMongoDBConnection('MediaOptimizeWorker');
        const database = MediaAssetSchema.db.getClient().db(MediaAssetSchema.db.name);
        const store = await mongoOptimizeStore(database, MediaAssetSchema.collection.name, backfillLimit);
        console.log('media-optimize: ready');
        return {
            pass: optimizePass({
                store, directory, readPressure: readHostPressure, encode: encodeVariant,
                log: (message, details) => console.warn(`media-optimize: ${message}`, details),
                probe: (path, job, signal) => probeWorkerFile(path, { timeoutMs: 20_000, mimeType: job.mimeType, fileName: job.fileName }, signal),
                storage: {
                    async download(job, path, signal) {
                        try {
                            await storage.downloadS3ObjectToFile(job.s3Key, path, { maxBytes: MAX_INPUT_BYTES, timeoutMs: 90_000, signal });
                            return 'downloaded';
                        } catch (error) {
                            if (error instanceof storage.S3DownloadTooLargeError) return 'too_large';
                            throw error;
                        }
                    },
                    upload: (key, path, variant, signal) => storage.uploadMediaVariantToS3(key, path, { ...variant, timeoutMs: 90_000, signal }),
                    delete: keys => storage.deleteS3Keys(keys, { signal: AbortSignal.timeout(8_000) }),
                },
            }, stopping, backfillLimit),
            // No pacing delay for ready work. Idle queries and the load gate are polled every 10 seconds.
            delayMs: outcome => outcome?.events ? 0 : IDLE_MS,
        };
    },
});
