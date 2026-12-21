#!/usr/bin/env node
// Operator commands. Secrets and keys come from files named by environment variables, never from arguments.
//   status        --spool DIR                       latch, counters and spool size (needs MM_SPOOL_KEY_FILE)
//   clear-abort   --spool DIR --reason TEXT
//   unlock        --spool DIR --role receiver|replayer --confirm-stopped
//   gen-key       --out FILE                        new 32-byte spool key, mode 600, never overwrites
//   pause install|drain|close|release --file FILE --reason TEXT
//   pause status  --file FILE --ack-dir DIR --expect api,bot,cron [--assume-stopped NAME,...]
//   pause pause-when-drained (same options as status)
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import { AbortLatch } from '../src/state.mjs';
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { readSecretFile } from '../src/fs-atomic.mjs';
import * as pause from '../src/writer-pause.mjs';

const [command, ...rest] = process.argv.slice(2);
const sub = command === 'pause' ? rest.shift() : null;
const options = {};
for (let i = 0; i < rest.length; i += 1) {
    const key = rest[i];
    if (!key.startsWith('--')) throw new Error(`Unexpected argument ${key}`);
    const next = rest[i + 1];
    if (next === undefined || next.startsWith('--')) options[key.slice(2)] = true;
    else { options[key.slice(2)] = next; i += 1; }
}
const list = (value) => String(value || '').split(',').map((v) => v.trim()).filter(Boolean);
const print = (value) => console.log(JSON.stringify(value, null, 2));

async function main() {
    switch (command) {
        case 'status': {
            const latch = await AbortLatch.open(options.spool);
            const counters = JSON.parse(await fs.readFile(`${options.spool}/counters.json`, 'utf8').catch(() => 'null'));
            const key = parseMasterKey(await readSecretFile(process.env.MM_SPOOL_KEY_FILE, 'spool key'));
            const spool = await Spool.open({ dir: options.spool, masterKey: key, role: 'inspect' });
            const byState = {};
            for (const state of ['pending', 'replayed', 'conflicts']) {
                byState[state] = {};
                for (const entry of await spool.list(state)) byState[state][entry.envelope.source] = (byState[state][entry.envelope.source] || 0) + 1;
            }
            print({ abort: latch.state, spool: spool.stats(), entries: byState, counters });
            return latch.latched ? 2 : 0;
        }
        case 'clear-abort': await AbortLatch.clear(options.spool, options.reason); print({ cleared: true }); return 0;
        case 'unlock':
            if (options['confirm-stopped'] !== true) throw new Error('unlock needs --confirm-stopped after checking the old process is gone');
            await Spool.unlock({ dir: options.spool, role: options.role || 'receiver' }); print({ unlocked: options.role || 'receiver' }); return 0;
        case 'gen-key': {
            const handle = await fs.open(options.out, 'wx', 0o600);
            await handle.writeFile(crypto.randomBytes(32).toString('hex') + '\n'); await handle.sync(); await handle.close();
            print({ written: options.out }); return 0;
        }
        case 'pause': {
            const file = options.file;
            if (['install', 'drain', 'close', 'release'].includes(sub)) {
                const fn = { install: pause.install, drain: pause.beginDrain, close: pause.close, release: pause.release }[sub];
                print(await fn(file, options.reason || sub)); return 0;
            }
            const args = { file, ackDir: options['ack-dir'], expected: list(options.expect), assumeStopped: list(options['assume-stopped']), reason: options.reason };
            if (sub === 'status') { const status = await pause.drainStatus(args); print(status); return status.drained ? 0 : 3; }
            if (sub === 'pause-when-drained') { const result = await pause.pauseWhenDrained(args); print(result); return result.paused ? 0 : 3; }
            throw new Error(`Unknown pause command ${sub}`);
        }
        default: throw new Error('Commands: status, clear-abort, unlock, gen-key, pause <install|drain|close|release|status|pause-when-drained>');
    }
}

main().then((code) => process.exit(code), (error) => { console.error(error.message); process.exit(1); });
