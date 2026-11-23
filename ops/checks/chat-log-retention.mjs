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
import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const app = '/app';
const uri = new URL(process.env.MONGO_URI || '');
assert.equal(decodeURIComponent(uri.pathname.slice(1)), 'chat_log_retention_fixture', 'disposable fixture database only');
assert.equal(uri.hostname, 'mongo');
assert.equal(process.env.QDRANT_HOST, 'qdrant.test', 'Qdrant is the fixture mock');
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

await group('the supervisor starts the worker and it stays up waiting for 00:00 UTC', async () => {
    let first = [];
    for (let attempt = 0; attempt < 60 && first.length === 0; attempt++) { first = workerPids(); if (!first.length) await sleep(250); }
    assert.equal(first.length, 1, 'one supervised retention worker');
    await sleep(4000);
    assert.deepEqual(workerPids(), first, 'no crash loop: the same process after 4 s');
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
    'ret-pastdue': { plan_tier: 'free', customer: 'customer-pastdue', subs: [{ id: 's1', status: 'past_due', product_id: PRODUCT_IDS.PRO, ended_at: null, current_period_end: iso(-10) }], tier: 'pro' },
    'ret-downgraded': { plan_tier: 'premium', customer: 'customer-downgraded', subs: [{ id: 's2', status: 'active', product_id: PRODUCT_IDS.PREMIUM, current_period_end: iso(20) }], tier: 'premium' },
    'ret-ended': { plan_tier: 'free', customer: 'customer-ended', subs: [{ id: 's3', status: 'canceled', product_id: PRODUCT_IDS.PRO, ended_at: iso(-1), ends_at: iso(-1) }], tier: 'free' },
    'ret-manual': { plan_tier: 'pro', customer: null, subs: [], tier: 'pro' },
    'ret-polar-down': { plan_tier: 'free', customer: 'customer-down', subs: [], tier: null },
    'ret-unknown': { user: false, tier: 'free' },
};
const subscriptions = {};
for (const [channel, row] of Object.entries(channels)) {
    if (row.user === false) continue;
    if (row.customer) subscriptions[row.customer] = row.subs;
    await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: channel, name: channel }], plan_tier: row.plan_tier,
        plan_tier_until: null, polar_sh_customer_id: row.customer, created_at: new Date() });
}
writeFileSync('/tmp/saas-fixtures/polar-subscriptions.json', JSON.stringify(subscriptions));
const ages = [5, 16, 46, 121];
const points = Object.keys(channels).flatMap(channel => ages.map(age => ({
    id: `${channel}-${age}`, payload: { channel_id: channel, message: `age ${age}`, timestamp: nowUnix - age * day } })));
const state = '/tmp/saas-fixtures/qdrant-run-state.json';
writeFileSync(state, JSON.stringify({ points, requests: [] }));

await group('a nightly run keeps each channel by its tier, counts before deleting, and skips unresolved tiers', async () => {
    const child = spawn(process.execPath, ['dist/workers/chat_log_retention.worker.js'], { cwd: app,
        env: { ...process.env, CHAT_LOG_RETENTION_RUN_ON_START: 'true', QDRANT_FIXTURE_STATE: state, CRON_WORKER_NAME: 'chat-log-retention' },
        stdio: ['ignore', 'pipe', 'pipe'] });
    let output = '';
    child.stdout.on('data', chunk => { output += chunk; });
    child.stderr.on('data', chunk => { output += chunk; });
    const exited = new Promise(resolve => child.once('exit', (code, signal) => resolve({ code, signal })));
    const end = Date.now() + 30000;
    while (!output.includes('Chat log retention run finished') && Date.now() < end) await sleep(100);
    assert.match(output, /Chat log retention run finished/, output.slice(-3000));
    child.kill('SIGTERM');
    const { code } = await exited;
    assert.equal(code, 0, 'stops cleanly on SIGTERM');

    const left = JSON.parse(readFileSync(state, 'utf8'));
    const keptAges = channel => left.points.filter(point => point.payload.channel_id === channel).map(point => Number(point.id.split('-').at(-1))).sort((a, b) => a - b);
    const expected = { pro: [5, 16, 46], premium: [5, 16], free: [5], null: [5, 16, 46, 121] };
    for (const [channel, row] of Object.entries(channels)) assert.deepEqual(keptAges(channel), expected[row.tier], channel);

    const requests = left.requests.map(request => request.path.split('/').at(-1));
    assert.equal(requests[0], 'facet');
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
