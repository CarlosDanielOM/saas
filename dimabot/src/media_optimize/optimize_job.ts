import { randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { classifyMedia, type MediaOptimizePlan } from './classify.js';
import { canStartEncode, shouldStopEncode, type HostPressure } from './host.js';
import { MediaProbeError } from './probe.js';
import { VARIANT_FILE } from './recipe.js';
import { MEDIA_OPTIMIZE_VERSION, type MediaOptimizeState, type MediaProbe, type MediaVariant, type MediaVariantKind } from './types.js';

export const MAX_INPUT_BYTES = 210_000_000;
export const JOB_LEASE_MS = 60_000;
export const MAX_ATTEMPTS = 3;
const HEARTBEAT_MS = 20_000;
const PRESSURE_INTERVAL_MS = 5_000;
const SUSTAINED_PRESSURE_MS = 15_000;
const DELETION_SWEEP_INTERVAL_MS = 5 * 60_000;
const RETRY_DELAY_MS = [10 * 60_000, 60 * 60_000];

export type OptimizeQueue = 'fresh' | 'backfill' | 'exhausted';

export interface ClaimedMedia {
    id: string;
    s3Key: string;
    fileName: string;
    mimeType: string;
    mediaType: 'video' | 'audio' | 'image' | 'gif';
    bytes: number;
    claim: string;
    optimize: MediaOptimizeState;
}

type FinishedState = Omit<MediaOptimizeState, 'claim' | 'leaseUntil'>;

export interface OptimizeStore {
    claim(queue: OptimizeQueue, token: string, now: Date): Promise<ClaimedMedia | null>;
    heartbeat(job: ClaimedMedia, now: Date): Promise<boolean>;
    trackUpload(job: ClaimedMedia, key: string, now: Date): Promise<boolean>;
    finish(job: ClaimedMedia, state: FinishedState, probe?: MediaProbe, variants?: MediaVariant[]): Promise<boolean>;
}

export interface OptimizeStorage {
    /** Returns 'too_large' for an advertised or streamed size over MAX_INPUT_BYTES. */
    download(job: ClaimedMedia, path: string, signal: AbortSignal): Promise<'downloaded' | 'too_large'>;
    upload(key: string, path: string, variant: MediaVariant, signal: AbortSignal): Promise<void>;
    delete(keys: string[]): Promise<string[]>;
}

export interface OptimizeDependencies {
    store: OptimizeStore;
    storage: OptimizeStorage;
    directory: string;
    readPressure(): Promise<HostPressure>;
    sweepDeletions?(now: Date): Promise<{ events: number; failed: boolean }>;
    probe(path: string, job: ClaimedMedia, signal: AbortSignal): Promise<MediaProbe>;
    encode(input: string, output: string, probe: MediaProbe, copy: MediaOptimizePlan['copies'][number], signal: AbortSignal):
        Promise<Pick<MediaVariant, 'bytes' | 'width' | 'height' | 'alpha'> | null>;
    log(message: string, details?: unknown): void;
}

class JobInterrupted extends Error {
    constructor(readonly kind: 'shutdown' | 'pressure' | 'lost') { super(kind); }
}

class PublishUncertain extends Error {
    constructor(cause: unknown) { super('Could not confirm media publication', { cause }); }
}

export function variantKey(s3Key: string, kind: MediaVariantKind): string {
    const prefix = s3Key.slice(0, s3Key.lastIndexOf('/') + 1);
    return `${prefix}opt/${randomBytes(8).toString('hex')}-${kind}.${VARIANT_FILE[kind].ext}`;
}

function errorText(error: unknown): string {
    const message = error instanceof Error ? error.message : String(error);
    return message.slice(-2000);
}

export async function optimizeJob(job: ClaimedMedia, deps: OptimizeDependencies, stopping: AbortSignal, exhausted = false): Promise<boolean> {
    const { store, storage } = deps;
    const controller = new AbortController();
    const { signal } = controller;
    const stop = () => controller.abort(new JobInterrupted('shutdown'));
    stopping.addEventListener('abort', stop, { once: true });
    if (stopping.aborted) stop();
    let renewing = false;
    const heartbeat = setInterval(() => {
        if (signal.aborted || renewing) return;
        renewing = true;
        void store.heartbeat(job, new Date()).then(owned => {
            if (!owned) controller.abort(new JobInterrupted('lost'));
        }).catch(error => {
            deps.log('Heartbeat failed', errorText(error));
            controller.abort(new JobInterrupted('lost'));
        }).finally(() => { renewing = false; });
    }, HEARTBEAT_MS);
    let checkingPressure = false;
    let pressuredSince: number | undefined;
    const pressure = setInterval(() => {
        if (signal.aborted || checkingPressure) return;
        checkingPressure = true;
        void deps.readPressure().then(snapshot => {
            if (!shouldStopEncode(snapshot)) {
                pressuredSince = undefined;
                return;
            }
            const now = performance.now();
            pressuredSince ??= now;
            if (now - pressuredSince >= SUSTAINED_PRESSURE_MS) controller.abort(new JobInterrupted('pressure'));
        }).catch(error => {
            deps.log('Host pressure check failed', errorText(error));
            controller.abort(new JobInterrupted('pressure'));
        }).finally(() => { checkingPressure = false; });
    }, PRESSURE_INTERVAL_MS);

    let directory: string | undefined;
    let probe: MediaProbe | undefined;
    let reasons = job.optimize.reasons;
    let pending = new Set(job.optimize.pendingKeys);
    const owned = new Set<string>();
    const variants: MediaVariant[] = [];
    const failedKinds: MediaVariantKind[] = [];
    let lastError: string | null = null;

    const clean = async (keys: Iterable<string>) => {
        const listed = [...keys];
        if (!listed.length) return [];
        const failed = await storage.delete(listed).catch(() => listed);
        const failedSet = new Set(failed);
        for (const key of listed) {
            if (!failedSet.has(key)) {
                owned.delete(key);
                pending.delete(key);
            }
        }
        if (failed.length) deps.log('Could not delete unpublished variant keys', failed);
        return failed;
    };
    const finish = (status: FinishedState['status'], attempts = job.optimize.attempts,
        nextAttemptAt: Date | null = null, published?: MediaVariant[]) => {
        return store.finish(job, { status, attempts, nextAttemptAt, reasons, failedKinds, lastError,
            version: MEDIA_OPTIMIZE_VERSION, pendingKeys: published ? [] : [...pending], updatedAt: new Date() }, probe, published);
    };
    const skip = (reason?: MediaOptimizePlan['reasons'][number]) => {
        if (reason) reasons = [reason];
        signal.throwIfAborted();
        return finish('skipped');
    };
    const publish = async () => {
        signal.throwIfAborted();
        let published: boolean;
        try {
            published = await finish('done', job.optimize.attempts, null, variants);
        } catch (error) {
            // A lost response can follow a committed update. Leave keys for the next lease to clean if it never committed.
            throw new PublishUncertain(error);
        }
        if (!published) await clean(owned);
        return published;
    };

    try {
        if (exhausted) {
            await clean(pending);
            lastError = 'Lease expired on the final attempt';
            await finish('failed');
            return false;
        }
        signal.throwIfAborted();
        if ((await clean(pending)).length) throw new Error('Could not clean a previous attempt');
        signal.throwIfAborted();
        if (job.mediaType === 'audio') return await skip('audio');
        if (job.bytes > MAX_INPUT_BYTES) return await skip('too_large');
        directory = await mkdtemp(join(deps.directory, 'job-'));
        const input = join(directory, 'original');
        if (await storage.download(job, input, signal) === 'too_large') return await skip('too_large');
        try {
            probe = await deps.probe(input, job, signal);
        } catch (error) {
            if (error instanceof MediaProbeError && error.code !== 'timeout') return await skip('unsupported');
            throw error;
        }
        const plan = classifyMedia(probe, job);
        reasons = plan.reasons;
        if (plan.status === 'skipped') return await skip();

        for (const [index, copy] of plan.copies.entries()) {
            signal.throwIfAborted();
            if (index && !canStartEncode(await deps.readPressure())) throw new JobInterrupted('pressure');
            signal.throwIfAborted();
            const output = join(directory, `variant.${VARIANT_FILE[copy.kind].ext}`);
            try {
                const encoded = await deps.encode(input, output, probe, copy, signal);
                signal.throwIfAborted();
                if (!encoded) continue;
                const s3Key = variantKey(job.s3Key, copy.kind);
                if (!await store.trackUpload(job, s3Key, new Date())) throw new JobInterrupted('lost');
                // The key is durable before PutObject, including when the request outcome is uncertain.
                pending.add(s3Key);
                owned.add(s3Key);
                signal.throwIfAborted();
                const variant: MediaVariant = { ...encoded, ...copy, s3Key, mimeType: VARIANT_FILE[copy.kind].mimeType,
                    version: MEDIA_OPTIMIZE_VERSION, createdAt: new Date() };
                await storage.upload(s3Key, output, variant, signal);
                variants.push(variant);
            } catch (error) {
                signal.throwIfAborted();
                if (error instanceof JobInterrupted) throw error;
                failedKinds.push(copy.kind);
                lastError = errorText(error);
            } finally {
                await rm(output, { force: true });
            }
        }
        if (!variants.length && failedKinds.length) throw new Error(lastError ?? 'All copies failed');
        const publishedKeys = new Set(variants.map(variant => variant.s3Key));
        if ((await clean([...owned].filter(key => !publishedKeys.has(key)))).length) throw new Error('Could not clean failed uploads');
        return await publish();
    } catch (originalError) {
        if (exhausted) throw originalError;
        if (originalError instanceof PublishUncertain) {
            deps.log(originalError.message, errorText(originalError.cause));
            return false;
        }
        const error: unknown = signal.aborted ? signal.reason : originalError;
        await clean(error instanceof JobInterrupted && error.kind === 'lost' ? owned : pending);
        if (error instanceof JobInterrupted) {
            if (error.kind !== 'lost') await finish('pending', Math.max(0, job.optimize.attempts - 1));
            return false;
        }
        lastError = errorText(error);
        const attempts = job.optimize.attempts;
        if (attempts >= MAX_ATTEMPTS) await finish('failed');
        else await finish('pending', attempts, new Date(Date.now() + RETRY_DELAY_MS[attempts - 1]));
        deps.log('Job failed', { id: job.id, attempts, error: lastError });
        return false;
    } finally {
        clearInterval(heartbeat);
        clearInterval(pressure);
        stopping.removeEventListener('abort', stop);
        if (directory) await rm(directory, { recursive: true, force: true });
    }
}

export function optimizePass(deps: OptimizeDependencies, stopping: AbortSignal, backfillLimit: number) {
    let backfilled = 0;
    let preferBackfill = false;
    let nextDeletionSweep = 0;
    return async () => {
        if (stopping.aborted || !canStartEncode(await deps.readPressure())) return { events: 0 };
        const now = new Date();
        if (!stopping.aborted && deps.sweepDeletions && now.getTime() >= nextDeletionSweep) {
            nextDeletionSweep = now.getTime() + DELETION_SWEEP_INTERVAL_MS;
            const swept = await deps.sweepDeletions(now);
            if (swept.events || swept.failed) return swept;
        }
        const claim = (queue: OptimizeQueue) => stopping.aborted ? Promise.resolve(null) :
            deps.store.claim(queue, randomBytes(16).toString('hex'), new Date());
        const expired = await claim('exhausted');
        if (expired) {
            await optimizeJob(expired, deps, stopping, true);
            return { events: 1, failed: true };
        }
        const queues: OptimizeQueue[] = preferBackfill ? ['backfill', 'fresh'] : ['fresh', 'backfill'];
        for (const queue of queues) {
            if (queue === 'backfill' && backfilled >= backfillLimit) continue;
            const job = await claim(queue);
            if (!job) continue;
            if (queue === 'backfill') backfilled++;
            preferBackfill = queue === 'fresh';
            return { events: 1, failed: !await optimizeJob(job, deps, stopping) };
        }
        return { events: 0 };
    };
}
