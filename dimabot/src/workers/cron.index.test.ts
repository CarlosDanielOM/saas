import test, { mock } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { existsSync } from 'node:fs';
import { EventEmitter } from 'node:events';
import childProcess, { type ChildProcess, type SpawnOptions, type spawn as spawnType } from 'node:child_process';
import { syncBuiltinESMExports } from 'node:module';
import dotenv from 'dotenv';
import type { SupervisorConfig, WorkerDefinition } from './cron.index.js';

// Importing the supervisor must not load environment files or launch anything.
const envMock = mock.method(dotenv, 'config', () => { throw new Error('unexpected environment load'); });
const spawnMock = mock.method(childProcess, 'spawn', () => { throw new Error('unexpected process launch'); });
syncBuiltinESMExports();
const { WORKERS, WorkerSupervisor, SHUTDOWN_MS, resolveWorkerLaunch, resolveSupervisorConfig, workerMetricPrefix } = await import('./cron.index.js');
const importCalls = [envMock.mock.callCount(), spawnMock.mock.callCount()];
envMock.mock.restore(); spawnMock.mock.restore(); syncBuiltinESMExports();

const config: SupervisorConfig = { runtime: 'node', once: false, dryRun: false, restartDelayMs: 5000 };
const flush = (): Promise<void> => new Promise(resolve => setImmediate(resolve));

class Clock {
    now = 0;
    delays: number[] = [];
    private next = 1;
    private timers = new Map<number, { at: number; callback: () => void }>();
    setTimeout = ((callback: () => void, ms = 0) => {
        const id = this.next++;
        this.delays.push(ms); this.timers.set(id, { at: this.now + ms, callback });
        return id as unknown as ReturnType<typeof setTimeout>;
    }) as typeof setTimeout;
    clearTimeout = ((id: ReturnType<typeof setTimeout>) => {
        this.timers.delete(id as unknown as number);
    }) as typeof clearTimeout;
    advance(ms: number): void {
        const end = this.now + ms;
        for (;;) {
            const next = [...this.timers].filter(([, timer]) => timer.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
            if (!next) break;
            this.now = next[1].at; this.timers.delete(next[0]); next[1].callback();
        }
        this.now = end;
    }
}

class FakeChild extends EventEmitter {
    exitCode: number | null = null;
    signalCode: NodeJS.Signals | null = null;
    signals: NodeJS.Signals[] = [];
    closeOnTerm = false;
    constructor(readonly pid: number) { super(); }
    kill(signal: NodeJS.Signals): boolean {
        this.signals.push(signal);
        if (signal === 'SIGKILL' || this.closeOnTerm) queueMicrotask(() => this.finish(signal === 'SIGKILL' ? 1 : 0));
        return true;
    }
    finish(code = 0): void {
        this.exitCode = code; this.emit('exit', code, null); this.emit('close', code, null);
    }
}

function fixture(overrides: Partial<SupervisorConfig> = {}, definitions: WorkerDefinition[] = WORKERS.slice(0, 2),
    env: NodeJS.ProcessEnv = {}) {
    const children: FakeChild[] = [], launches: { command: string; args: string[]; options: SpawnOptions }[] = [];
    const errors: unknown[] = [], observed: [string, string, number, string][] = [], clock = new Clock();
    const dependencies = {
        spawn: ((command: string, args: string[], options: SpawnOptions) => {
            launches.push({ command, args, options });
            const child = new FakeChild(1000 + children.length); children.push(child);
            queueMicrotask(() => child.emit('spawn'));
            return child as unknown as ChildProcess;
        }) as typeof spawnType,
        observe: (kind: string, name: string, value = 0, outcome = 'ok') => { observed.push([kind, name, value, outcome]); },
        env, setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout,
        info: async () => ({ success: true }), warn: async () => ({ success: true }),
        error: async (data: unknown) => { errors.push(data); return { success: true }; },
    };
    return { children, launches, errors, observed, clock, dependencies, config: { ...config, ...overrides }, definitions };
}

test('helper imports never read dotenv files or launch processes', () => {
    assert.deepEqual(importCalls, [0, 0]);
});

test('registry holds all 31 workers, with the seven former Rust workers back in their original places', async () => {
    assert.deepEqual(WORKERS.map(worker => worker.name), [
        'dashboard-activity', 'raid-analytics', 'stream-activity', 'goals', 'duel', 'widgets', 'credit-gifts',
        'semantic-moderation', 'roulette-actions', 'roulette-completion', 'follow-defense-baseline', 'raid-sessions',
        'follow-defense-actions', 'follow-defense', 'follow-ledger', 'stream-analytics', 'domain-events',
        'eventsub-reconciliation', 'free-credit-reset', 'ai-usage-receipts', 'ai-usage-backfill', 'tts-usage', 'stream-memory',
        'temporary-roles', 'timer', 'activation-reminder', 'vod-clip-recommender', 'chat-log-retention', 'media-optimize', 'growth-commercial', 'growth-delivery',
    ]);
    // Every registered entry exists on disk and compiles to the registered dist path.
    for (const worker of WORKERS) {
        assert(existsSync(path.resolve(worker.sourceEntry)), worker.sourceEntry);
        assert.equal(worker.distEntry, worker.sourceEntry.replace(/^src\//, 'dist/').replace(/\.ts$/, '.js'));
    }
    assert.equal(new Set(WORKERS.map(workerMetricPrefix)).size, WORKERS.length);
    assert.equal(workerMetricPrefix(WORKERS.find(worker => worker.name === 'roulette-completion')!), 'roulette_completion');
    const f = fixture({}, WORKERS, { EVENTSUB_RECONCILIATION_ENABLED: 'false' });
    const supervisor = new WorkerSupervisor(f.config, f.definitions, f.dependencies);
    supervisor.start(); supervisor.start();
    assert.equal(f.launches.length, 30);
    assert(!f.launches.some(launch => launch.options.env?.CRON_WORKER_NAME === 'eventsub-reconciliation'));
    // Nothing but Node entry files is ever launched: no binaries, no second supervisor.
    assert(f.launches.every(launch => launch.command === process.execPath && /\/workers\/[a-z_-]+\.worker\.js$/.test(launch.args[0])));
    for (const child of f.children) child.closeOnTerm = true;
    await supervisor.shutdown('SIGTERM');
});

test('TS enabled rules disable only the exact false value', async () => {
    const gated = WORKERS.filter(worker => worker.enabledEnv);
    assert.deepEqual(gated.map(worker => worker.enabledEnv), [
        'EVENTSUB_RECONCILIATION_ENABLED', 'FREE_CREDIT_RESET_ENABLED', 'AI_USAGE_RECEIPTS_ENABLED', 'AI_USAGE_BACKFILL_ENABLED',
        'CHAT_LOG_RETENTION_ENABLED', 'MEDIA_OPTIMIZE_ENABLED', 'GROWTH_COMMERCIAL_ENABLED', 'GROWTH_DELIVERY_ENABLED',
    ]);
    for (const value of [undefined, 'true', 'False', '0', '', 'false ', 'false']) {
        const f = fixture({ once: true }, gated, Object.fromEntries(gated.map(worker => [worker.enabledEnv!, value])));
        const supervisor = new WorkerSupervisor(f.config, gated, f.dependencies);
        supervisor.start();
        assert.equal(f.children.length, value === 'false' ? 0 : gated.length);
        f.children.forEach(child => child.finish()); await supervisor.wait();
        assert(supervisor.workers.every(worker => worker.exitCode === 0));
    }
});

test('node/tsx selection, complete TS environment, stdio and flag combinations are preserved', () => {
    const env = { SECRET_KEY: 'ts-only', NODE_OPTIONS: '--trace-warnings', OTHER_SETTING: 'preserved',
        CRON_SUPERVISOR: 'wrong', CRON_WORKER_NAME: 'wrong' };
    const moduleDirectory = path.dirname(fileURLToPath(import.meta.url));
    for (const runtime of ['node', 'tsx'] as const) for (const once of [false, true]) for (const dryRun of [false, true]) {
        for (const definition of WORKERS) {
            const launch = resolveWorkerLaunch(definition, { ...config, runtime, once, dryRun }, env);
            assert.equal(launch.command, runtime === 'node' ? process.execPath : 'tsx');
            assert.deepEqual(launch.args, [runtime === 'node' ? path.resolve(moduleDirectory, path.basename(definition.distEntry))
                : path.resolve(process.cwd(), definition.sourceEntry), ...(dryRun ? ['--dry-run'] : []), ...(once ? ['--once'] : [])]);
            assert.deepEqual(launch.options, { stdio: 'inherit', env: { ...env, CRON_SUPERVISOR: 'true', CRON_WORKER_NAME: definition.name } });
        }
    }
    assert.equal(env.CRON_SUPERVISOR, 'wrong');
});

test('restart config retains 5s default, 1s minimum and finite-number fallback', () => {
    assert.deepEqual(resolveSupervisorConfig({}, []), config);
    for (const [value, expected] of [['', 5000], ['0', 1000], ['-5', 1000], ['500', 1000],
        [' ', 1000], ['1000', 1000], ['7500', 7500], ['NaN', 5000], ['Infinity', 5000], ['bad', 5000]] as const) {
        assert.equal(resolveSupervisorConfig({ CRON_WORKER_RESTART_DELAY_MS: value }, []).restartDelayMs, expected);
    }
    assert.deepEqual(resolveSupervisorConfig({ CRON_WORKER_RUNTIME: 'tsx' }, ['--dry-run', '--once']),
        { ...config, runtime: 'tsx', dryRun: true, once: true });
    assert.equal(resolveSupervisorConfig({ CRON_WORKER_RUNTIME: 'other' }, []).runtime, 'node');
});

test('TS child failure schedules only its own restart at the existing delay and fences stale events', async () => {
    const f = fixture(), supervisor = new WorkerSupervisor(f.config, f.definitions, f.dependencies);
    supervisor.start(); await flush();
    const [first, sibling] = f.children;
    first.emit('error', new Error('fixture')); first.emit('error', new Error('duplicate')); first.finish(1);
    first.emit('close', 1, null);
    assert.deepEqual(supervisor.workers.map(worker => worker.restartCount), [1, 0]);
    f.clock.advance(4999); assert.equal(f.children.length, 2);
    f.clock.advance(1); assert.equal(f.children.length, 3);
    assert.equal(supervisor.workers[1].process, sibling);
    first.emit('close', 0, null); first.emit('error', new Error('late'));
    assert.equal(supervisor.workers[0].process, f.children[2]);
    assert.equal(f.errors.length, 1);
    // One error and one restart, reported under the failed worker's own process name only.
    const prefix = workerMetricPrefix(f.definitions[0]);
    assert.deepEqual(f.observed, [['worker', `${prefix}.errors`, 1, 'error'], ['worker', `${prefix}.restarts`, 1, 'error']]);
    sibling.closeOnTerm = true; f.children[2].closeOnTerm = true;
    await supervisor.shutdown('SIGTERM');
});

test('TS synchronous and asynchronous spawn failures aggregate in once mode without retry', async () => {
    const f = fixture({ once: true }), supervisor = new WorkerSupervisor(f.config, f.definitions, {
        ...f.dependencies, spawn: ((...args: Parameters<typeof spawnType>) => {
            if (f.launches.length === 0) {
                f.launches.push({ command: 'fixture', args: [], options: {} }); throw new Error('missing');
            }
            return f.dependencies.spawn(...args);
        }) as typeof spawnType,
    });
    supervisor.start();
    f.children[0].emit('error', new Error('failed exec')); f.children[0].emit('close', -2, null);
    await supervisor.wait(); f.clock.advance(50000);
    assert.deepEqual(supervisor.workers.map(worker => worker.exitCode), [1, 1]);
    assert.deepEqual(supervisor.workers.map(worker => worker.restartCount), [0, 0]);
    assert.equal(f.launches.length, 2);
});

test('TS synchronous launch failure keeps the same delayed self-healing path in normal mode', async () => {
    const f = fixture(); let attempts = 0;
    const supervisor = new WorkerSupervisor(f.config, f.definitions, { ...f.dependencies,
        spawn: ((...args: Parameters<typeof spawnType>) => {
            if (++attempts === 1) throw Object.assign(new Error('fixture'), { code: 'ENOENT' });
            return f.dependencies.spawn(...args);
        }) as typeof spawnType });
    supervisor.start(); assert.equal(attempts, 2); assert.equal(f.children.length, 1);
    f.clock.advance(4999); assert.equal(attempts, 2);
    f.clock.advance(1); assert.equal(attempts, 3);
    assert.deepEqual(supervisor.workers.map(worker => worker.restartCount), [1, 0]);
    f.children.forEach(child => { child.closeOnTerm = true; }); await supervisor.shutdown('SIGTERM');
});

test('TS shutdown cancels pending restarts and shares one 25s grace across children', async () => {
    const f = fixture(), supervisor = new WorkerSupervisor(f.config, f.definitions, f.dependencies);
    supervisor.start(); f.children[0].finish(1);
    const stopping = supervisor.shutdown('SIGTERM');
    assert.equal(supervisor.shutdown('SIGINT'), stopping);
    assert.deepEqual(f.children[1].signals, ['SIGTERM']);
    f.clock.advance(24999); await flush();
    assert.equal(f.children.length, 2); assert.deepEqual(f.children[1].signals, ['SIGTERM']);
    f.clock.advance(1); await stopping; await flush();
    assert.deepEqual(f.children[1].signals, ['SIGTERM', 'SIGKILL']);
    assert.equal(supervisor.workers[1].process, null);
    supervisor.start(); f.clock.advance(50000); assert.equal(f.children.length, 2);
    assert.equal(SHUTDOWN_MS, 25000);
});

test('growth key material is split between producers and delivery', () => {
    const env = {GROWTH_HMAC_KEY:'producer', GROWTH_INGEST_KEY:'delivery', GROWTH_BUSINESS_KEY:'commerce', GROWTH_URL:'private'};
    for (const worker of WORKERS) {
        const {options} = resolveWorkerLaunch(worker, config, env);
        const delivery = worker.name === 'growth-delivery';
        assert.equal(options.env?.GROWTH_HMAC_KEY, delivery ? undefined : 'producer');
        assert.equal(options.env?.GROWTH_INGEST_KEY, delivery ? 'delivery' : undefined);
        const commercial = worker.name === 'growth-commercial';
        assert.equal(options.env?.GROWTH_BUSINESS_KEY, commercial ? 'commerce' : undefined);
        assert.equal(options.env?.GROWTH_URL, delivery || commercial ? 'private' : undefined);
    }
});
