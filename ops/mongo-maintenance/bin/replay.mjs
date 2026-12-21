#!/usr/bin/env node
// Replay and reconciliation commands. Secrets come from files named by environment variables, never from
// arguments: MM_SPOOL_KEY_FILE, MM_TWITCH_SECRET_FILE, MM_POLAR_SECRET_FILE, MM_DIMAFX_TOKEN_FILE,
// MM_MONGO_URI_FILE (the database chosen at the cutover decision), MM_EXTENSION_CLIENT_ID_FILE and
// MM_EXTENSION_CLIENT_SECRET_FILE (DimaFX extension app credentials, reconcile-extension only).
//   replay               --spool DIR --dimabot DIR --authority local|remote --expect-host HOST:PORT
//                        [--private-network] [--sources twitch,polar,dimafx] [--limit N]
//   reconcile-extension  --spool DIR --dimabot DIR --authority local|remote --expect-host HOST:PORT
//                        [--private-network] --from ISO --to ISO [--max-pages 50] [--min-age-minutes 15] [--apply-credits]
//   open-items           --spool DIR
//   resolve              --spool DIR --entry NAME --note TEXT [--settle]
//   handoff              --spool DIR --from ISO --to ISO
// --authority names the recorded cutover decision; the first replay pins it for the spool. --private-network
// (remote only) selects the owner-approved unencrypted rs0 transport on 10.10.0.21:27017; the default stays TLS
// and every later run must repeat the same choice. Without
// --apply-credits, reconcile-extension is a dry run (posts nothing, writes the dry-run report).
// Exit codes: 0 done/clean, 3 something left (pending, unresolved, stopped, blocked, dry run), 1 error.
// Errors print only their name and code unless the message was written here (it can hold credentials).
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { readSecretFile } from '../src/fs-atomic.mjs';
import { replaySpool } from '../src/replay.mjs';
import { checkUriForAuthority, claimReplayAuthority, createAppConsumer, createRouteDispatcher, loadDimabotRuntime } from '../src/app-replay.mjs';
import { createAppTokenSource, createHelixTransactionsProvider, reconcileExtensionTransactions } from '../src/extension-reconcile.mjs';
import { OperatorError, handoffStatus, openItems, readLedger, resolveItem, safeErrorText } from '../src/reconciliation.mjs';
import { SOURCES } from '../src/spool.mjs';

const [command, ...rest] = process.argv.slice(2);
const options = Object.create(null);
const allowed = new Map([
    ['replay', ['spool', 'dimabot', 'authority', 'expect-host', 'private-network', 'limit', 'sources']],
    ['reconcile-extension', ['spool', 'dimabot', 'authority', 'expect-host', 'private-network', 'from', 'to', 'max-pages', 'min-age-minutes', 'apply-credits']],
    ['handoff', ['spool', 'from', 'to']], ['open-items', ['spool']], ['resolve', ['spool', 'entry', 'note', 'settle']]
]);
const FLAGS = new Set(['settle', 'apply-credits', 'private-network']);
function parseArgs() {
    for (let i = 0; i < rest.length; i += 1) {
        const key = rest[i];
        if (!key.startsWith('--')) throw new OperatorError('Unexpected argument');
        const name = key.slice(2);
        if (!allowed.get(command)?.includes(name) || Object.hasOwn(options, name)) throw new OperatorError('Unknown or repeated option');
        if (FLAGS.has(name)) { options[name] = true; continue; }
        const next = rest[i + 1];
        if (next === undefined || next.startsWith('--')) throw new OperatorError(`--${name} needs a value`);
        options[name] = next; i += 1;
    }
}
function integer(name, { min, max, fallback }) {
    if (options[name] === undefined) return fallback;
    const value = Number(options[name]);
    if (!/^\d+$/.test(options[name]) || !Number.isSafeInteger(value) || value < min || value > max) throw new OperatorError(`--${name} must be an integer ${min}–${max}`);
    return value;
}
function sources() {
    if (options.sources === undefined) return undefined;
    const list = String(options.sources).split(',');
    if (!list.length || !list.every((s) => SOURCES.includes(s)) || new Set(list).size !== list.length) throw new OperatorError(`--sources must be a list of ${SOURCES.join(', ')}`);
    return list;
}
const print = (value) => console.log(JSON.stringify(value, null, 2));
const secret = (env, label) => readSecretFile(process.env[env], label);
const need = (name) => { if (typeof options[name] !== 'string') throw new OperatorError(`--${name} is required`); return options[name]; };

async function openSpool(role = 'replayer') {
    return Spool.open({ dir: need('spool'), masterKey: parseMasterKey(await secret('MM_SPOOL_KEY_FILE', 'spool key')), role });
}

/**
 * Real compiled app, connected to the database the authority names (URI rules, then hello: rs0 primary for
 * remote, standalone for local), index and collection creation off, pinned in replay-authority.json, with
 * the DimaFX route on a private socket.
 */
async function withRuntime(spool, fn) {
    const authority = need('authority'), expectHost = need('expect-host'), privateNetwork = options['private-network'] === true;
    const token = await secret('MM_DIMAFX_TOKEN_FILE', 'DimaFX service token');
    const uri = await secret('MM_MONGO_URI_FILE', 'MongoDB URI');
    checkUriForAuthority({ uri, authority, expectHost, privateNetwork }); // fail before loading the app
    process.env.DIMAFX_SERVICE_TOKEN = token; // the route's internalServiceAuth reads it per request
    const runtime = await loadDimabotRuntime({ dimabotDir: need('dimabot') });
    const target = await runtime.connect({ uri, authority, expectHost, privateNetwork });
    try {
        await claimReplayAuthority({ dir: spool.dir, authority, host: target.host, db: target.db, privateNetwork });
        const dispatcher = await createRouteDispatcher({ handler: runtime.dimafxApp, serviceToken: token });
        try { return await fn(runtime, dispatcher); } finally { await dispatcher.close(); }
    } finally {
        await runtime.mongoose.disconnect();
    }
}

async function main() {
    switch (command) {
        case 'replay': {
            const verify = { twitchSecret: await secret('MM_TWITCH_SECRET_FILE', 'Twitch secret'), polarSecret: await secret('MM_POLAR_SECRET_FILE', 'Polar secret') };
            const spool = await openSpool();
            try {
                const filter = sources(), limit = integer('limit', { min: 1, max: 100_000, fallback: Infinity });
                const summary = await withRuntime(spool, (runtime, dispatcher) => replaySpool({
                    spool, verify, sources: filter, limit,
                    consumer: createAppConsumer({ ...runtime.deps, dimafx: { postPurchase: dispatcher.postPurchase } })
                }));
                print(summary);
                return summary.stopped || summary.remaining || summary.unresolved ? 3 : 0;
            } finally { await spool.close(); }
        }
        case 'reconcile-extension': {
            if (options['private-network'] && !options['apply-credits']) throw new OperatorError('--private-network needs --apply-credits (a dry run connects to no database)');
            const clientId = await secret('MM_EXTENSION_CLIENT_ID_FILE', 'extension client ID');
            const clientSecret = await secret('MM_EXTENSION_CLIENT_SECRET_FILE', 'extension client secret');
            const listPage = createHelixTransactionsProvider({ clientId, getToken: createAppTokenSource({ clientId, clientSecret }) });
            const spool = await openSpool();
            try {
                const maxPages = integer('max-pages', { min: 1, max: 200, fallback: 50 });
                const minAgeMs = integer('min-age-minutes', { min: 5, max: 1440, fallback: 15 }) * 60_000;
                const run = (postPurchase) => reconcileExtensionTransactions({
                    spool, listPage, postPurchase, from: need('from'), to: need('to'), maxPages, minAgeMs,
                    mode: options['apply-credits'] ? 'apply' : 'dry-run'
                });
                // A dry run needs neither the app nor the database.
                const report = options['apply-credits'] ? await withRuntime(spool, (runtime, dispatcher) => run(dispatcher.postPurchase)) : await run(undefined);
                print({ ...report, items: undefined, itemCount: report.items.length });
                return report.clean ? 0 : 3;
            } finally { await spool.close(); }
        }
        case 'open-items': {
            const items = openItems(await readLedger(need('spool')));
            print(items);
            return items.length ? 3 : 0;
        }
        case 'resolve': {
            const spool = await openSpool();
            try { print(await resolveItem({ spool, name: need('entry'), note: need('note'), settle: options.settle === true })); return 0; }
            finally { await spool.close(); }
        }
        case 'handoff': {
            const spool = await openSpool('inspect');
            try {
                const status = await handoffStatus({ spool, window: { from: need('from'), to: need('to') } });
                print(status);
                return status.clean ? 0 : 3;
            } finally { await spool.close(); }
        }
        default: throw new OperatorError('Commands: replay, reconcile-extension, open-items, resolve, handoff');
    }
}

Promise.resolve().then(() => { parseArgs(); return main(); })
    .then((code) => process.exit(code), (error) => { console.error(safeErrorText(error)); process.exit(1); });
