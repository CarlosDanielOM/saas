import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import * as pause from '../src/writer-pause.mjs';
import { tempDir } from './helpers.mjs';

async function setup(t) {
    const root = await tempDir(t);
    const ackDir = path.join(root, 'acks');
    await fs.mkdir(ackDir);
    return { root, file: path.join(root, 'writer-pause.json'), ackDir };
}
const gateFor = (s, instance, extra = {}) => pause.createWriterGate({ file: s.file, ackDir: s.ackDir, instance, pollMs: 20, ...extra });

test('a replacement missing the pause configuration cannot start', () => {
    assert.throws(() => pause.createWriterGate({ file: '' }), /DIMA_WRITER_PAUSE_FILE is required/);
});

test('fails closed on a missing, corrupt, tampered, unknown or older-epoch state file', async (t) => {
    const s = await setup(t);
    const gate = gateFor(s, 'api');
    await gate.refresh();
    assert.equal(gate.allowsWrites(), false, 'missing file');
    await assert.rejects(gate.run('write', async () => {}), pause.WriterPausedError);
    for (const bad of ['{', '[]', JSON.stringify({ format: pause.FORMAT, state: 'open', epoch: 5, changedAt: 'x', reason: '', checksum: 'nope' }),
        JSON.stringify({ format: pause.FORMAT, state: 'opened', epoch: 5, changedAt: 'x', reason: '', checksum: pause.checksumOf({ format: pause.FORMAT, state: 'opened', epoch: 5, changedAt: 'x', reason: '' }) })]) {
        await fs.writeFile(s.file, bad);
        await gate.refresh();
        assert.equal(gate.allowsWrites(), false, bad);
    }
    await fs.writeFile(s.file, pause.encodeState({ state: 'open', epoch: 10 }));
    await gate.refresh();
    assert.equal(gate.allowsWrites(), true);
    await fs.writeFile(s.file, pause.encodeState({ state: 'open', epoch: 9 }));
    await gate.refresh();
    assert.equal(gate.allowsWrites(), false, 'epoch went backwards');
});

test('a stale read fails closed', async (t) => {
    const s = await setup(t);
    await pause.install(s.file, 'test');
    let clock = Date.now();
    const gate = gateFor(s, 'api', { now: () => clock, staleMs: 1000 });
    await gate.refresh();
    assert.equal(gate.allowsWrites(), true);
    clock += 5000;
    assert.equal(gate.allowsWrites(), false);
    assert.equal(gate.readiness().httpStatus, 503);
});

test('install refuses to replace a corrupt or existing file; only close may', async (t) => {
    const s = await setup(t);
    await fs.writeFile(s.file, 'garbage');
    await assert.rejects(pause.install(s.file, 'x'), /invalid/);
    await assert.rejects(pause.release(s.file, 'x'), /invalid/);
    await assert.rejects(pause.beginDrain(s.file, 'x'), /invalid/);
    const closed = await pause.close(s.file, 'recover');
    assert.equal(closed.state, 'paused');
    await assert.rejects(pause.install(s.file, 'x'), /Cannot go from paused/);
    await assert.rejects(pause.beginDrain(s.file, 'x'), /Cannot go from paused/);
    const opened = await pause.release(s.file, 'resume');
    assert.ok(opened.epoch > closed.epoch);
});

test('drain: running writes finish, new writes are refused, pause only after every ack shows zero in flight', async (t) => {
    const s = await setup(t);
    await pause.install(s.file, 'install');
    const api = gateFor(s, 'api'); const bot = gateFor(s, 'bot');
    await api.start(); await bot.start();
    t.after(async () => { await api.stop(); await bot.stop(); });
    let finish;
    const running = api.run('long write', () => new Promise((resolve) => { finish = resolve; }));
    await new Promise((r) => setTimeout(r, 10));
    await pause.beginDrain(s.file, 'maintenance');
    await api.refresh(); await bot.refresh();
    await assert.rejects(bot.run('new write', async () => {}), pause.WriterPausedError);
    const opts = { file: s.file, ackDir: s.ackDir, expected: ['api', 'bot'] };
    let status = await pause.drainStatus(opts);
    assert.equal(status.drained, false);
    assert.match(status.blockers.map((b) => b.why).join(';'), /1 writes in flight/);
    assert.equal((await pause.pauseWhenDrained(opts)).paused, false);
    finish('done');
    assert.equal(await running, 'done');
    await new Promise((r) => setTimeout(r, 60));
    status = await pause.drainStatus(opts);
    assert.equal(status.drained, true, JSON.stringify(status));
    const paused = await pause.pauseWhenDrained(opts);
    assert.equal(paused.paused, true);
    await new Promise((r) => setTimeout(r, 60));
    assert.equal((await pause.drainStatus(opts)).drained, true, 'acks confirm the paused epoch');
    assert.equal(api.readiness().state, 'paused');
    await api.stop(); await bot.stop();
});

test('drainStatus rejects missing, foreign, future, stale and mismatched acknowledgements and bad names', async (t) => {
    const s = await setup(t);
    await pause.install(s.file, 'install');
    const { epoch } = await pause.beginDrain(s.file, 'drain');
    const base = { file: s.file, ackDir: s.ackDir };
    const ack = (name, fields) => fs.writeFile(path.join(s.ackDir, `${name}.json`), JSON.stringify({ instance: name, epoch, state: 'draining', inflight: 0, at: new Date().toISOString(), ...fields }));
    assert.match(JSON.stringify(await pause.drainStatus({ ...base, expected: ['api'] })), /no acknowledgement/);
    await ack('api', { instance: 'bot' });
    assert.match(JSON.stringify(await pause.drainStatus({ ...base, expected: ['api'] })), /another instance/);
    await ack('api', { at: new Date(Date.now() + 60_000).toISOString() });
    assert.match(JSON.stringify(await pause.drainStatus({ ...base, expected: ['api'] })), /future/);
    await ack('api', { at: new Date(Date.now() - 60_000).toISOString() });
    assert.match(JSON.stringify(await pause.drainStatus({ ...base, expected: ['api'] })), /stale/);
    await ack('api', { epoch: epoch - 1 });
    assert.match(JSON.stringify(await pause.drainStatus({ ...base, expected: ['api'] })), /epoch/);
    await ack('api', {});
    assert.equal((await pause.drainStatus({ ...base, expected: ['api'] })).drained, true);
    assert.equal((await pause.drainStatus({ ...base, expected: ['../api'] })).drained, false);
    assert.equal((await pause.drainStatus({ ...base, expected: [] })).drained, false);
    assert.equal((await pause.drainStatus({ ...base, expected: ['api'], assumeStopped: ['cron'] })).drained, false, 'assume-stopped must be expected');
    const assumed = await pause.drainStatus({ ...base, expected: ['api', 'cron'], assumeStopped: ['cron'] });
    assert.equal(assumed.drained, true);
    assert.deepEqual(assumed.assumedStopped, ['cron']);
});

test('startup gate waits while paused, keeps the process alive, and resolves once released', async (t) => {
    const s = await setup(t);
    await pause.close(s.file, 'maintenance');
    // Child process with no other handles: it must not exit while waiting.
    const lib = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'src', 'writer-pause.mjs');
    const script = `import { createWriterGate } from ${JSON.stringify(lib)};
const gate = createWriterGate({ file: ${JSON.stringify(s.file)}, ackDir: ${JSON.stringify(s.ackDir)}, instance: 'api', pollMs: 20 });
await gate.waitForOpen(); console.log('opened');`;
    const child = spawn(process.execPath, ['--input-type=module', '-e', script], { stdio: ['ignore', 'pipe', 'pipe'] });
    t.after(() => child.kill('SIGTERM'));
    let out = '';
    child.stdout.on('data', (d) => { out += d; });
    const exited = new Promise((resolve) => child.on('exit', (code) => resolve(code)));
    await new Promise((r) => setTimeout(r, 300));
    assert.equal(child.exitCode, null, 'still waiting, not exited');
    assert.equal(out, '');
    await pause.release(s.file, 'done');
    assert.equal(await exited, 0);
    assert.match(out, /opened/);
});
