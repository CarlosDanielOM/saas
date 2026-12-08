import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const guards = fileURLToPath(new URL('./process_guards.ts', import.meta.url));
// A real process each time: the point is whether Node exits.
const run = (install: boolean) => spawnSync(process.execPath, ['--import', 'tsx', '--input-type=module', '-e', `
    ${install ? `const { keepRunningOnUnhandledRejection } = await import(${JSON.stringify(guards)}); keepRunningOnUnhandledRejection('test');` : ''}
    Promise.reject(new Error('boom from a request'));
    Promise.reject({ not: 'an error' });
    const circular = {}; circular.self = circular; Promise.reject(circular);
    Promise.reject(undefined);
    setTimeout(() => { console.log('STILL RUNNING'); process.exit(0); }, 300);
`], { encoding: 'utf8', timeout: 30_000 });

test('without the guard one failed promise ends the process (why the guard exists)', () => {
    const result = run(false);
    assert.notEqual(result.status, 0);
    assert.doesNotMatch(result.stdout, /STILL RUNNING/);
});

test('with the guard failed promises are logged and the process keeps running', () => {
    const result = run(true);
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /STILL RUNNING/);
    assert.match(result.stderr, /Unhandled promise rejection \(process kept running\)/);
    assert.match(result.stderr, /service: 'test'/);
    assert.match(result.stderr, /Error: boom from a request/);
    assert.equal(result.stderr.match(/Unhandled promise rejection/g)?.length, 4, 'every failure is logged, odd values included');
});

test('a log function that throws does not take the process down', async () => {
    const { keepRunningOnUnhandledRejection } = await import('./process_guards.js');
    const before = process.listeners('unhandledRejection').length;
    keepRunningOnUnhandledRejection('test', () => { throw new Error('log is broken'); });
    const listener = process.listeners('unhandledRejection').at(-1) as (reason: unknown, promise: Promise<unknown>) => void;
    assert.equal(process.listeners('unhandledRejection').length, before + 1);
    assert.doesNotThrow(() => listener(new Error('x'), Promise.resolve()));
    process.removeListener('unhandledRejection', listener);
});

test('a log function that returns a failed promise does not come back as another failure', async () => {
    const { keepRunningOnUnhandledRejection } = await import('./process_guards.js');
    let calls = 0;
    keepRunningOnUnhandledRejection('test', (() => { calls++; return Promise.reject(new Error('async log is broken')); }) as never);
    const listener = process.listeners('unhandledRejection').at(-1) as (reason: unknown, promise: Promise<unknown>) => void;
    listener(new Error('x'), Promise.resolve());
    // If the failed log promise had no listener, Node would call the guard again (and again).
    await new Promise(resolve => setTimeout(resolve, 100));
    process.removeListener('unhandledRejection', listener);
    assert.equal(calls, 1);
});
