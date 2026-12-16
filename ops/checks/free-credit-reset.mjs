// Free monthly credit reset, cron candidate behavior check.
//
// Run with the fixtures in ops/checks/free-credit-reset-fixtures (provider mock, Polar data,
// cron isolation) and --dependency mongo --dependency redis. The candidate's supervisor stays
// up with inert worker stand-ins; this check runs the real dist/workers/free_credit_reset.worker.js
// --once itself, three times:
//   run 1: Polar read failures injected; every other account resolves.
//   run 2: failures cleared; the deferred accounts complete.
//   run 3: nothing is due; no grant and no Polar read.
//
// The worker must read GET /v1/customers/{id}/state (never the cached credits), and when the AI
// meter's consumed_units is positive, page through GET /v1/events/ (ai_usage, source=user) from the
// previous anniversary. Only that period’s spending and any shortfall below the Free
// allowance can be restored. Native subscriptions are already reset by Polar.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import { resolveFreeCreditPeriod } from '/app/dist/utils/ai_usage_receipts.js';
import { AI_CREDITS_METER_ID } from '/app/dist/utils/billing.js';
import { PRODUCT_IDS } from '/app/dist/utils/referral.js';
import UsersSchema from '/app/dist/schemas/users.schema.js';
import { CustomerState$inboundSchema } from '/app/node_modules/@polar-sh/sdk/dist/esm/models/components/customerstate.js';
import { ListResourceEvent$inboundSchema } from '/app/node_modules/@polar-sh/sdk/dist/esm/models/components/listresourceevent.js';
import {
  creditedEvent, customerState, eventsPage, freeSubscription, grantEvent, usageEvent,
} from '/tmp/saas-fixtures/polar-data.mjs';

const workerEntry = path.join(process.cwd(), 'dist/workers/free_credit_reset.worker.js');
const fixtureDir = '/tmp/saas-fixtures';
const callsPath = `${fixtureDir}/polar-calls.jsonl`;
const readsPath = `${fixtureDir}/polar-reads.jsonl`;
const scenarioPath = `${fixtureDir}/polar-scenario.json`;
const cronJournalPath = '/tmp/free-credit-reset-cron.jsonl';
const FREE_LIMIT = 25_000;
const HOUR = 60 * 60_000;
const DAY = 24 * HOUR;

function runWorker() {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [workerEntry, '--once'], {
      cwd: process.cwd(),
      env: { ...process.env, FREE_CREDIT_RESET_ENABLED: 'true' },
    });
    let output = '';
    const capture = (chunk) => { output += chunk.toString(); };
    child.stdout.on('data', capture);
    child.stderr.on('data', capture);
    const timeout = setTimeout(() => child.kill('SIGKILL'), 60_000);
    child.on('error', reject);
    child.on('close', (code, signal) => {
      clearTimeout(timeout);
      if (code !== 0) {
        reject(new Error(`worker exited ${code}/${signal}\n${output}`));
        return;
      }
      resolve(output);
    });
  });
}

const readJsonl = (file) => (fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : '')
  .split('\n').filter(Boolean).map((line) => JSON.parse(line));
const ingestedEvents = () => readJsonl(callsPath).flatMap((call) => call.events || []);
const reads = (phase) => readJsonl(readsPath).filter((read) => read.phase === phase);

function twitchAccount(id) {
  return [{
    type: 'twitch', id, name: id, email: `${id}@example.invalid`, actived: true,
    chat_enabled: true, has_permissions: true, up_to_date_permissions: true,
  }];
}

// --- Cron isolation: the supervisor booted and every worker child it spawned is inert. ---
{
  const deadline = Date.now() + 20_000;
  while (!readJsonl(cronJournalPath).some((row) => row.type === 'boot') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
  const rows = readJsonl(cronJournalPath);
  assert.ok(rows.some((row) => row.type === 'boot'), 'cron supervisor must boot under the fixture isolation');
  const spawned = rows.filter((row) => row.type === 'spawn');
  assert.ok(spawned.length > 0, 'supervisor must start its workers (as inert stand-ins)');
  assert.ok(spawned.every((row) => row.inert === true), 'no unrelated worker may run against the test MongoDB');
  assert.ok(!spawned.some((row) => row.worker === 'free-credit-reset'),
    'FREE_CREDIT_RESET_ENABLED=false keeps the supervisor from starting a second reset worker');
}

await getMongoDBConnection('free-credit-reset-check');
const redis = await getDragonflyClient('free-credit-reset-check');
await UsersSchema.deleteMany({});
await redis.flushDb();
fs.writeFileSync(callsPath, '');
fs.writeFileSync(readsPath, '');

const now = new Date();
const anchor = new Date(Date.UTC(2025, 0, now.getUTCDate() === 7 ? 5 : 7, 10, 30));
const current = resolveFreeCreditPeriod(anchor, now);
assert.ok(current, 'current free period must resolve');
const prior = resolveFreeCreditPeriod(anchor, new Date(current.start.getTime() - 1));
assert.ok(prior, 'prior free period must resolve');
const periodDay = current.start.toISOString().slice(0, 10);

// Times inside each window, never on a boundary.
const priorLength = current.start.getTime() - prior.start.getTime();
const inPrior = (fraction) => new Date(prior.start.getTime() + Math.floor(priorLength * fraction));
const elapsed = Math.max(2, now.getTime() - current.start.getTime());
const inCurrent = (fraction) => new Date(current.start.getTime() + Math.max(1, Math.floor(elapsed * fraction)));
const beforePrior = (days) => new Date(prior.start.getTime() - days * DAY);

// --- Accounts. Meter consumed_units = the net sum of every ai_usage event (grants are negative). ---
const accounts = [];
function account(key, digit, spec) {
  const customerId = `${digit.repeat(8)}-${digit.repeat(4)}-4${digit.repeat(3)}-8${digit.repeat(3)}-${digit.repeat(12)}`;
  const channel = `${key}-channel`;
  const entry = { key, customerId, channel, ...spec };
  entry.events = (spec.events || ((c) => []))({ customerId, channelId: channel });
  accounts.push(entry);
  return entry;
}
const charges = (count, credits, at, extra = {}) => (ctx) => Array.from({ length: count }, (_, index) =>
  usageEvent({ ...ctx, credits, timestamp: at(index, count), ...extra }));
const spread = (from, to) => (index, count) => inPrior(from + ((to - from) * (index + 0.5)) / count);
const compose = (...parts) => (ctx) => parts.flatMap((part) => part(ctx));
const one = (credits, timestamp, extra) => (ctx) => [usageEvent({ ...ctx, credits, timestamp, ...extra })];
const grant = (credits, timestamp, extra) => (ctx) => [grantEvent({ ...ctx, credits, timestamp, ...extra })];
const pack = (units, timestamp) => ({ customerId }) => [creditedEvent({ customerId, units, timestamp, meterId: AI_CREDITS_METER_ID })];

const due = account('due', '1', {
  // Last reset granted 3,000 just after the previous anniversary (an adjustment, never usage),
  // then 5,000 was spent in the previous cycle. The cache says 12,000 used: stale, ignored.
  events: compose(one(3_000, beforePrior(5)), grant(3_000, new Date(prior.start.getTime() + HOUR)),
    one(2_500, inPrior(0.2)), one(1_500, inPrior(0.5), { category: 'tts', operation: 'synthesize', provider: 'fish', usageSource: 'tts', model: 'fish-drama-3' }),
    one(1_000, inPrior(0.8), { category: 'mcp', operation: 'tool', provider: 'dima', usageSource: 'mcp' })),
  consumed: 5_000, cachedUsed: 12_000, expected: 5_000,
});
const idlePack = account('idle-pack', '4', {
  // 1,312 from a credit pack spent before the previous cycle; nothing used since.
  events: compose(pack(2_000, beforePrior(20)), one(1_312, beforePrior(10))),
  consumed: 1_312, credited: 2_000, expected: 0,
});
const mixed = account('mixed', '5', {
  // Old 1,312 + 5,000 in the previous cycle + a late 207 after the current anniversary.
  events: compose(pack(40_000, beforePrior(20)), one(1_312, beforePrior(10)), charges(4, 1_250, spread(0.1, 0.9)), one(207, inCurrent(0.5))),
  consumed: 6_519, credited: 40_000, expected: 5_000,
});
const heavy = account('heavy', '6', {
  // 26,312 in the previous cycle over 132 events (two pages), on top of a 5,000 pack and the
  // previous reset grant. Capped at the Free allowance.
  events: compose(pack(5_000, beforePrior(3)), one(5_000, beforePrior(2)), grant(5_000, new Date(prior.start.getTime() + HOUR)),
    charges(131, 200, spread(0.05, 0.95)), one(112, inPrior(0.97))),
  consumed: 26_312, credited: 5_000, expected: FREE_LIMIT,
});
const gifted = account('gifted', '7', {
  // 5,000 used, then an owner gift of 4,000 in the previous cycle, then 300 this cycle:
  // consumed 1,300 - 300 new charges = 1,000 is the binding cap.
  events: compose(charges(2, 2_500, spread(0.1, 0.3)),
    grant(4_000, inPrior(0.6), { reason: 'admin_credit_grant', usageSource: 'admin_credit_grant', adminLogin: 'owner-fixture' }),
    one(300, inCurrent(0.4))),
  consumed: 1_300, expected: 1_000,
});
const nativeFree = account('native-free', '8', {
  // A Polar-native Free subscription credits its own meter each cycle.
  events: charges(2, 2_500, spread(0.2, 0.6)), consumed: 5_000, nativeFree: true, expected: 0,
});
const zeroConsumed = account('zero-consumed', '9', {
  // Fully reset already: no positive consumption, so no event read at all.
  events: compose(one(2_000, beforePrior(4)), grant(2_000, new Date(prior.start.getTime() + HOUR))),
  consumed: 0, expected: 0,
});
const overage = account('overage', 'e', {
  // The pack is spent. Cover the remaining 5k Free shortfall, with nothing restored to the pack.
  events: compose(pack(40_000, beforePrior(4)), one(45_000, beforePrior(3))),
  consumed: 45_000, credited: 40_000, expected: 5_000,
});
const pending = account('pending', 'f', {
  // An interrupted grant repeats the persisted amount and key without recomputing it.
  events: one(900, inPrior(0.5)), consumed: 900, expected: 700,
});
const stateFails = account('state-fails', 'a', {
  events: charges(2, 1_000, spread(0.3, 0.7)), consumed: 2_000, expected: 2_000, failRun1: { stateStatus: 503 },
});
const eventsFail = account('events-fail', 'b', {
  // 150 charges = two pages; page 2 fails in run 1.
  events: compose(pack(40_000, beforePrior(4)), charges(150, 20, spread(0.05, 0.95))), consumed: 3_000, credited: 40_000, expected: 3_000, failRun1: { eventsFailPage: 2 },
});
const stateMismatch = account('state-mismatch', 'c', {
  events: charges(3, 500, spread(0.2, 0.8)), consumed: 1_500, expected: 1_500,
  failRun1: { stateIdOverride: 'dddddddd-dddd-4ddd-8ddd-dddddddddddd' },
});
const dueAccounts = accounts;

function writeScenario(phase) {
  const customers = {};
  for (const entry of dueAccounts) {
    const state = {
      email: `${entry.key}@example.invalid`, createdAt: anchor,
      meter: { meterId: AI_CREDITS_METER_ID, consumed: entry.consumed, credited: entry.credited ?? 0 },
      subscriptions: entry.nativeFree ? [freeSubscription({
        productId: PRODUCT_IDS.FREE, meterId: AI_CREDITS_METER_ID, periodStart: current.start, periodEnd: current.end,
        startedAt: anchor, consumed: entry.consumed,
      })] : [],
    };
    customers[entry.customerId] = { state, events: entry.events, ...(phase === 'run1' ? entry.failRun1 : {}) };
  }
  fs.writeFileSync(scenarioPath, JSON.stringify({ phase, customers }));
  return customers;
}

// The fixture's own shapes must be what the candidate's Polar SDK accepts.
{
  const customers = writeScenario('shape');
  for (const [id, customer] of Object.entries(customers)) {
    const parsed = CustomerState$inboundSchema.safeParse(JSON.parse(JSON.stringify(customerState({ ...customer.state, id }))));
    assert.ok(parsed.success, `fixture customer state must match the Polar SDK schema: ${parsed.error?.message}`);
    const params = new URLSearchParams({ customer_id: id, limit: '100', page: '1' });
    const page = ListResourceEvent$inboundSchema.safeParse(JSON.parse(JSON.stringify(eventsPage(customer.events, params))));
    assert.ok(page.success, `fixture events page must match the Polar SDK schema: ${page.error?.message}`);
  }
  const empty = eventsPage(idlePack.events, new URLSearchParams({
    customer_id: idlePack.customerId, name: 'ai_usage', source: 'user', start_timestamp: prior.start.toISOString(), limit: '100',
  }));
  assert.deepEqual(empty.pagination, { total_count: 0, max_page: 0 }, 'an empty Polar page reports max_page 0');
  assert.ok(ListResourceEvent$inboundSchema.safeParse(empty).success);
  // Usage arithmetic the expectations rely on.
  for (const entry of dueAccounts) {
    const net = entry.events.filter((event) => event.name === 'ai_usage').reduce((sum, event) => sum + event.metadata.credits, 0);
    assert.equal(net, entry.consumed, `${entry.key}: meter consumed_units must equal the net ai_usage history`);
  }
}

// --- Users. Every due account completed the previous period; baseline has no record; paid is skipped. ---
const users = new Map();
for (const entry of dueAccounts) {
  const user = await UsersSchema.create({
    name: entry.key, email: `${entry.key}@example.invalid`, created_at: anchor, plan_tier: 'free',
    polar_sh_customer_id: entry.customerId, accounts: twitchAccount(entry.channel),
    free_credit_reset: {
      periodStart: prior.start, periodEnd: prior.end, status: 'completed', credits: 0,
      externalId: `free-credit-reset-${entry.key}-${prior.start.toISOString().slice(0, 10)}`,
      updatedAt: prior.end, completedAt: prior.end,
    },
  });
  users.set(entry.key, user);
  if (entry === pending) {
    await UsersSchema.updateOne({ _id: user._id }, { $set: { free_credit_reset: {
      periodStart: current.start, periodEnd: current.end, status: 'pending', credits: entry.expected,
      externalId: `free-credit-reset-${user._id}-${periodDay}`, updatedAt: current.start,
    } } });
  }
}
const baseline = await UsersSchema.create({
  name: 'baseline-free', email: 'baseline@example.invalid', created_at: anchor,
  plan_tier: 'free', polar_sh_customer_id: '22222222-2222-4222-8222-222222222222',
  accounts: twitchAccount('baseline-channel'),
});
// This anniversary just passed. Leave the prior record untouched while
// Polar finishes applying usage that arrived close to the boundary.
const justClosed = new Date(Date.now() - 10_000);
const recentAnchor = new Date(justClosed);
recentAnchor.setUTCFullYear(justClosed.getUTCFullYear() - 4);
const recentPrior = resolveFreeCreditPeriod(recentAnchor, new Date(+justClosed - 1));
const settling = await UsersSchema.create({
  name: 'settling', created_at: recentAnchor, plan_tier: 'free',
  polar_sh_customer_id: 'dddddddd-dddd-4ddd-8ddd-dddddddddddd', accounts: twitchAccount('settling-channel'),
  free_credit_reset: {
    periodStart: recentPrior.start, periodEnd: recentPrior.end, status: 'completed', credits: 0,
    externalId: 'earlier-reset', updatedAt: recentPrior.start, completedAt: recentPrior.start,
  },
});
await UsersSchema.create({
  name: 'paid', email: 'paid@example.invalid', created_at: anchor,
  plan_tier: 'premium', polar_sh_customer_id: '33333333-3333-4333-8333-333333333333',
  accounts: twitchAccount('paid-channel'),
});

for (const [channel, used] of [[due.channel, due.cachedUsed], ['baseline-channel', 7_000]]) {
  await redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({
    version: 3, used, limit: FREE_LIMIT, balance: FREE_LIMIT - used,
    meterId: AI_CREDITS_METER_ID, updatedAt: now.toISOString(), available: true, status: 'available',
  }));
  await redis.set(`twitch:${channel}:ai:exhaust`, 'true');
  await redis.set(`${channel}:ai:exhaust`, 'true');
}

const record = async (entry) => (await UsersSchema.findById(users.get(entry.key)._id).lean().exec())?.free_credit_reset;
const isCurrent = (reset) => reset?.periodStart && new Date(reset.periodStart).getTime() === current.start.getTime();
const grantsFor = (entry) => ingestedEvents().filter((event) => event.customer_id === entry.customerId);

function assertGrant(entry) {
  const events = grantsFor(entry);
  assert.equal(events.length, 1, `${entry.key}: exactly one Polar grant`);
  const [event] = events;
  assert.equal(event.name, 'ai_usage');
  assert.equal(event.external_id, `free-credit-reset-${users.get(entry.key)._id}-${periodDay}`);
  assert.equal(event.metadata.credits, -entry.expected, `${entry.key}: granted credits`);
  assert.equal(event.metadata.cost, 0);
  assert.equal(event.metadata._cost, undefined, 'a credit grant has no provider cost');
  assert.equal(event.metadata.reason, 'free_monthly_credit_reset');
  assert.equal(event.metadata.usage_source, 'free_credit_reset_worker');
  assert.equal(event.metadata.entry_kind, 'adjustment');
}

async function assertCompleted(entry) {
  const reset = await record(entry);
  assert.ok(isCurrent(reset), `${entry.key}: ledger moved to the current period`);
  assert.equal(reset.status, 'completed', `${entry.key}: completed`);
  assert.equal(reset.credits, entry.expected, `${entry.key}: recorded credits`);
  if (entry.expected > 0) {
    assertGrant(entry);
    assert.equal(await redis.exists(`twitch:${entry.channel}:ai:credits`), 0, `${entry.key}: cached credits cleared`);
  } else {
    assert.equal(grantsFor(entry).length, 0, `${entry.key}: no Polar grant`);
  }
}

function assertEventReads(phase, entry) {
  const own = reads(phase).filter((read) => read.kind === 'events');
  for (const read of own) {
    assert.ok(read.query.customer_id, 'every events read is scoped to one customer');
    assert.equal(read.query.name, 'ai_usage', 'events read only ai_usage');
    assert.equal(read.query.source, 'user', 'events read only source=user');
    assert.equal(read.query.sorting, '-timestamp', 'events read newest first');
    assert.equal(Number(read.query.limit), 100, 'events read 100 per page');
    assert.ok(read.query.start_timestamp && read.query.end_timestamp, 'events read is bounded in time');
  }
  return own.filter((read) => read.query.customer_id === entry.customerId);
}

// ---------------- Run 1: failures injected. ----------------
writeScenario('run1');
const firstOutput = await runWorker();
assert.match(firstOutput, /Free credit reset scan completed/);

const baselineAfterFirst = await UsersSchema.findById(baseline._id).lean().exec();
assert.equal(baselineAfterFirst?.free_credit_reset?.status, 'initialized');
assert.equal(baselineAfterFirst?.free_credit_reset?.credits, 0);
assert.equal(await redis.exists('twitch:baseline-channel:ai:credits'), 1);

const run1Reads = reads('run1');
assert.equal((await UsersSchema.findById(settling._id).lean()).free_credit_reset.externalId, 'earlier-reset');
assert.ok(!run1Reads.some(r => r.customerId === settling.polar_sh_customer_id), 'wait for final meter updates');
for (const id of ['22222222-2222-4222-8222-222222222222', '33333333-3333-4333-8333-333333333333']) {
  assert.ok(!run1Reads.some((read) => read.customerId === id || read.query?.customer_id === id),
    'baseline and paid accounts never read Polar usage');
}

await assertCompleted(pending);
assert.ok(!run1Reads.some(r => r.customerId === pending.customerId || r.query?.customer_id === pending.customerId));
for (const entry of [due, idlePack, mixed, heavy, gifted, nativeFree, zeroConsumed, overage]) {
  assert.ok(run1Reads.some((read) => read.kind === 'state' && read.customerId === entry.customerId),
    `${entry.key}: reads the live Polar customer state`);
  await assertCompleted(entry);
}
for (const entry of [due, idlePack, mixed, heavy, gifted]) {
  const own = assertEventReads('run1', entry);
  assert.ok(own.length > 0, `${entry.key}: positive consumption reads ai_usage events`);
  assert.ok(own.some((read) => new Date(read.query.start_timestamp).getTime() <= prior.start.getTime()
    && new Date(read.query.end_timestamp).getTime() >= current.start.getTime()),
  `${entry.key}: events cover the previous anniversary through the current cycle`);
}
assert.deepEqual([...new Set(assertEventReads('run1', heavy).map((read) => Number(read.query.page)))].sort(), [1, 2],
  'heavy: both pages of 132 events read');
assert.ok(assertEventReads('run1', idlePack).every((read) => Number(read.query.page || 1) === 1),
  'idle-pack: an empty result (max_page 0) is not paged further');
assert.equal(assertEventReads('run1', zeroConsumed).length, 0, 'zero-consumed: no events read without positive consumption');
assert.equal(assertEventReads('run1', nativeFree).length, 0, 'native Free refills are owned by Polar');

// Due account: the stale 12,000 in the cache never decided the grant.
assert.equal(await redis.exists(`twitch:${due.channel}:ai:exhaust`), 0);
assert.equal(await redis.exists(`${due.channel}:ai:exhaust`), 0);

for (const entry of [stateFails, eventsFail, stateMismatch]) {
  const reset = await record(entry);
  assert.ok(!(isCurrent(reset) && reset.status === 'completed'), `${entry.key}: failed Polar data must not complete the period`);
  assert.equal(grantsFor(entry).length, 0, `${entry.key}: no grant from failed Polar data`);
}
assert.ok(run1Reads.some((read) => read.kind === 'events' && read.query.customer_id === eventsFail.customerId
  && Number(read.query.page) === 2 && read.status === 500), 'events-fail: page 2 outage was hit');

// ---------------- Run 2: failures cleared; deferred accounts retry and complete. ----------------
const completedAt = (await record(due)).completedAt.toISOString();
writeScenario('run2');
const secondOutput = await runWorker();
assert.match(secondOutput, /Free credit reset scan completed/);
for (const entry of dueAccounts) await assertCompleted(entry);
assert.equal((await record(due)).completedAt.toISOString(), completedAt, 'a completed period is not touched again');
const run2Reads = reads('run2');
for (const entry of dueAccounts.filter(entry => !entry.failRun1)) {
  assert.ok(!run2Reads.some((read) => read.customerId === entry.customerId || read.query?.customer_id === entry.customerId),
    `${entry.key}: completed period does not read Polar again`);
}

// ---------------- Run 3: nothing due. ----------------
const grantsBefore = ingestedEvents().length;
writeScenario('run3');
const thirdOutput = await runWorker();
assert.match(thirdOutput, /Free credit reset scan completed/);
assert.equal(ingestedEvents().length, grantsBefore, 'a completed period must not grant twice');
assert.equal(reads('run3').length, 0, 'nothing due: no Polar reads');
assert.equal(ingestedEvents().length, dueAccounts.filter((entry) => entry.expected > 0).length, 'one grant per granted account');

redis.destroy();
console.log('free credit reset: live state + previous-cycle usage cap (5,000 / idle pack 0 / late 207 / 25k cap / gift cap 1,000),'
  + ' grants excluded, native Free 0, Polar failures retried, baseline, stale cache ignored, cache cleared, idempotent reruns passed');
process.exit(0);
