// Behavior check for the chat-log-retention cron worker and the Qdrant 1.20 code in a dimabot candidate.
//
//   scripts/saas-ops verify cron-<run-id> --check ops/checks/chat-log-retention.mjs \
//     --dependency mongo --dependency redis \
//     --test-env ops/checks/chat-log-retention-fixtures/test-env.json \
//     --fixtures ops/checks/chat-log-retention-fixtures
//
// It runs the compiled unit tests (tier rule, combined search merge, chat window, registry), checks
// that the real supervisor keeps the worker running until midnight, then starts the compiled worker
// entry for one run against disposable MongoDB users, a file-backed Qdrant mock and a Polar mock.
// Real Qdrant 1.20 behavior is covered by ops/checks/qdrant-integration.mjs (needs a disposable server).
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const app = '/app';
const uri = new URL(process.env.MONGO_URI || '');
assert.equal(decodeURIComponent(uri.pathname.slice(1)), 'chat_log_retention_fixture', 'disposable fixture database only');
assert.equal(uri.hostname, 'mongo');
assert.equal(process.env.QDRANT_HOST, 'qdrant.test', 'Qdrant is the fixture mock');
// The copied fixture folder keeps the host owner; runtime files go to /tmp/chat-log-retention.
mkdirSync('/tmp/chat-log-retention', { recursive: true });
const passed = [];
const group = async (name, run) => { await run(); passed.push(name); console.log(`ok ${passed.length} - ${name}`); };

await group('compiled unit tests pass in the candidate', async () => {
    const tests = spawnSync(process.execPath, ['--test',
        'dist/utils/qdrant/functions/chat_logs/chat_log_retention.test.js',
        'dist/utils/qdrant/functions/hybrid_search.qdrant.test.js',
        'dist/utils/qdrant/functions/collections/create.collecion.test.js',
        'dist/workers/cron.index.test.js',
    ], { cwd: app, encoding: 'utf8', env: { ...process.env, NODE_OPTIONS: '' } });
    assert.equal(tests.status, 0, tests.stdout + tests.stderr);
    const memory = spawnSync(process.execPath, ['dist/scripts/test_ai_memory_context.script.js'], { cwd: app, encoding: 'utf8', env: { ...process.env, NODE_OPTIONS: '' } });
    assert.equal(memory.status, 0, memory.stdout + memory.stderr);
});

const workerPids = () => readdirSync('/proc').filter(name => /^\d+$/.test(name)).filter(pid => {
    try { return readFileSync(`/proc/${pid}/cmdline`, 'utf8').includes('dist/workers/chat_log_retention.worker.js'); } catch { return false; }
});

const { getDragonflyClient } = await import(`${app}/dist/utils/databases/dragonfly.database.js`);
const cache = await getDragonflyClient('chat-log-retention-check');
const today = new Date().toISOString().slice(0, 10);

await group('the supervisor starts the worker; with no completed run today it runs at once, then stays up', async () => {
    let first = [];
    for (let attempt = 0; attempt < 60 && first.length === 0; attempt++) { first = workerPids(); if (!first.length) await sleep(250); }
    assert.equal(first.length, 1, 'one supervised retention worker');
    // Fresh Valkey: today's run has not completed, so the worker catches up immediately (over an empty mock).
    for (let attempt = 0; attempt < 80 && await cache.get('worker:chat-log-retention:last-completed') !== today; attempt++) await sleep(250);
    assert.equal(await cache.get('worker:chat-log-retention:last-completed'), today, 'catch-up run completed and recorded');
    assert.equal(await cache.get(`worker:chat-log-retention:attempts:${today}`), '1', 'one run start counted');
    await sleep(3000);
    assert.deepEqual(workerPids(), first, 'no crash loop: the same process after the run');
});

const runWorkerEntry = async (env, until, timeout = 30000) => {
    const child = spawn(process.execPath, ['dist/workers/chat_log_retention.worker.js'], { cwd: app,
        env: { ...process.env, CRON_WORKER_NAME: 'chat-log-retention', ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
    let output = '';
    child.stdout.on('data', chunk => { output += chunk; });
    child.stderr.on('data', chunk => { output += chunk; });
    const exited = new Promise(resolve => child.once('exit', code => resolve(code)));
    const end = Date.now() + timeout;
    while (!until(output) && Date.now() < end) await sleep(100);
    child.kill('SIGTERM');
    return { output, code: await exited };
};

await group('with today\'s run completed, a restarted worker waits for the next 00:00 UTC', async () => {
    const waitingState = '/tmp/chat-log-retention/qdrant-waiting-state.json';
    writeFileSync(waitingState, JSON.stringify({ points: [{ id: 'w', payload: { channel_id: 'ret-wait', message: 'old', timestamp: 1 } }], requests: [] }));
    const ready = await runWorkerEntry({ QDRANT_FIXTURE_STATE: waitingState }, output => output.includes('worker ready'));
    assert.equal(ready.code, 0, ready.output.slice(-2000));
    const line = JSON.parse(ready.output.split('\n').find(text => text.includes('worker ready')));
    const midnight = new Date(); midnight.setUTCHours(24, 0, 0, 0);
    assert.equal(line.nextRunAt, midnight.toISOString());
    await sleep(2000);
    const requests = JSON.parse(readFileSync(waitingState, 'utf8')).requests.map(request => request.path);
    assert(!requests.some(path => /facet|count|delete/.test(path)), `no run before midnight: ${requests.join(', ')}`);
});

// ------------------------------------------------------------------ one real run of the worker entry
const nowUnix = Math.floor(Date.now() / 1000);
const day = 86_400;
const iso = days => new Date((nowUnix + days * day) * 1000).toISOString();
const { getMongoDBConnection } = await import(`${app}/dist/utils/databases/mongodb.database.js`);
const { default: Users } = await import(`${app}/dist/schemas/users.schema.js`);
const { PRODUCT_IDS } = await import(`${app}/dist/utils/referral.js`);
await getMongoDBConnection('chat-log-retention-check');

const channels = {
    // Past due on day 10: plan_tier already free, the subscription has not ended.
    'ret-pastdue': { plan_tier: 'free', customer: 'customer-pastdue', subs: [{ id: 's1', status: 'past_due', product_id: PRODUCT_IDS.PRO, ended_at: null, current_period_end: iso(-10) }], tier: 'pro' },
    // Pro -> premium on a live subscription while Mongo still says pro (set by Polar earlier).
    'ret-downgraded': { plan_tier: 'pro', event: 'polar-webhook:stale', customer: 'customer-downgraded', subs: [{ id: 's2', status: 'active', product_id: PRODUCT_IDS.PREMIUM, current_period_end: iso(20) }], tier: 'premium' },
    // An ended subscription listed after an old canceled one: every page is read.
    'ret-ended': { plan_tier: 'free', customer: 'customer-ended', subs: [{ id: 's0', status: 'canceled', product_id: PRODUCT_IDS.PREMIUM, ended_at: iso(-200), ends_at: iso(-200) },
        { id: 's3', status: 'canceled', product_id: PRODUCT_IDS.PRO, ended_at: iso(-1), ends_at: iso(-1) }], tier: 'free' },
    // A live subscription on the second page.
    'ret-page-two': { plan_tier: 'free', customer: 'customer-pages', subs: [{ id: 's4', status: 'canceled', product_id: PRODUCT_IDS.PRO, ended_at: iso(-90) },
        { id: 's5', status: 'active', product_id: PRODUCT_IDS.PREMIUM, current_period_end: iso(10) }], tier: 'premium' },
    // Not linked to a Polar customer: found by external ID (the Mongo user ID).
    'ret-unlinked': { plan_tier: 'free', customer: null, external: [{ id: 's6', status: 'trialing', product_id: PRODUCT_IDS.PRO, current_period_end: iso(7) }], tier: 'pro' },
    'ret-manual': { plan_tier: 'pro', customer: null, subs: [], tier: 'pro' },
    'ret-polar-down': { plan_tier: 'free', customer: 'customer-down', subs: [], tier: null },
    'ret-unknown': { user: false, tier: 'free' },
};
const subscriptions = {};
for (const [channel, row] of Object.entries(channels)) {
    if (row.user === false) continue;
    if (row.customer) subscriptions[row.customer] = row.subs;
    const { insertedId } = await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: channel, name: channel }], plan_tier: row.plan_tier,
        plan_tier_until: null, polar_sh_customer_id: row.customer, ...(row.event ? { polar_plan_event_key: row.event } : {}), created_at: new Date() });
    if (row.external) subscriptions[`external:${insertedId}`] = row.external;
}
writeFileSync('/tmp/chat-log-retention/polar-subscriptions.json', JSON.stringify(subscriptions));
const ages = [5, 16, 46, 121];
const points = Object.keys(channels).flatMap(channel => ages.map(age => ({
    id: `${channel}-${age}`, payload: { channel_id: channel, message: `age ${age}`, timestamp: nowUnix - age * day } })));
const state = '/tmp/chat-log-retention/qdrant-run-state.json';
writeFileSync(state, JSON.stringify({ points, requests: [] }));

await group('a nightly run keeps each channel by its tier, counts before deleting, and skips unresolved tiers', async () => {
    const { output, code } = await runWorkerEntry({ CHAT_LOG_RETENTION_RUN_ON_START: 'true', QDRANT_FIXTURE_STATE: state },
        text => text.includes('Chat log retention run finished'));
    assert.match(output, /Chat log retention run finished/, output.slice(-3000));
    assert.equal(code, 0, 'stops cleanly on SIGTERM');

    const left = JSON.parse(readFileSync(state, 'utf8'));
    const keptAges = channel => left.points.filter(point => point.payload.channel_id === channel).map(point => Number(point.id.split('-').at(-1))).sort((a, b) => a - b);
    const expected = { pro: [5, 16, 46], premium: [5, 16], free: [5], null: [5, 16, 46, 121] };
    for (const [channel, row] of Object.entries(channels)) assert.deepEqual(keptAges(channel), expected[row.tier], channel);

    // After the startup GET /collections, the run starts with the channel listing.
    const requests = left.requests.map(request => request.path.split('/').at(-1)).filter(path => path !== 'collections');
    assert.equal(requests[0], 'facet');
    const polar = readFileSync('/tmp/chat-log-retention/polar-requests.jsonl', 'utf8').trim().split('\n').map(JSON.parse);
    assert(polar.some(request => request.customer === 'customer-pages' && request.page === 2), 'second Polar page read');
    for (const [channel, row] of Object.entries(channels)) {
        const own = left.requests.filter(request => JSON.stringify(request.body).includes(`"${channel}"`)).map(request => request.path.split('/').at(-1));
        assert.deepEqual(own, row.tier === null ? [] : ['count', 'delete'], `${channel}: count then delete, or nothing when skipped`);
    }
    for (const [channel, row] of Object.entries(channels)) {
        const line = output.split('\n').find(text => text.includes(channel) && /applied|skipped/.test(text));
        assert(line, `${channel} logged`);
        if (row.tier === null) assert.match(line, /skipped/);
        else {
            assert.match(line, new RegExp(`"tier":\\s*"${row.tier}"`));
            assert.match(line, /"cutoff":\s*\d+/);
            assert.match(line, new RegExp(`"deleted":\\s*${4 - expected[row.tier].length}\\b`));
        }
    }
    assert.match(output, /"skipped":\s*1/);
});

console.log(`chat-log-retention: ${passed.length} groups passed`);
process.exit(0);
