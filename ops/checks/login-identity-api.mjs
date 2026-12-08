// Isolated API behavior check: POST /auth/login learns who is logging in from Twitch, through the
// access token, never from the request body (security report 2026-11, H1).
// Disposable Mongo/Redis, dummy env and provider mocks from ops/checks/ai-chat-fixtures:
//
//   scripts/saas-ops verify api-<run> --dependency mongo --dependency redis \
//     --test-env ops/checks/ai-chat-fixtures/test-env.json --fixtures ops/checks/ai-chat-fixtures \
//     --check ops/checks/login-identity-api.mjs
//
// Before: a body with someone's Twitch id returned that account's email, plan and channel list, could
// rename the stored Twitch name, and a made-up id and email created an account and a Polar customer.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';

const LOCAL = 'http://127.0.0.1:3000';
const mongo = await getMongoDBConnection('login-identity-check');
const redis = await getDragonflyClient('login-identity-check');
const polarCalls = () => {
  try { return fs.readFileSync('/tmp/saas-fixtures/calls.jsonl', 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse).filter(c => c.provider === 'polar'); }
  catch { return []; }
};

const ALICE = '900000101', BOB = '900000202', NOBODY = '900000555', NEW_VIEWER = '900000777', NO_EMAIL = '900000888', BANNED = '1104868478';
const account = (id, name, email) => ({ type: 'twitch', id, name, email, actived: true, chat_enabled: true, has_permissions: true, up_to_date_permissions: true });
await Users.collection.insertMany([
  { name: 'alice', email: 'alice@example.invalid', language: 'en', plan_tier: 'free', token_balance: 0, accounts: [account(ALICE, 'alice', 'alice@example.invalid')] },
  { name: 'bob', email: 'bob-private@example.invalid', language: 'en', plan_tier: 'pro', token_balance: 0, accounts: [account(BOB, 'bob', 'bob-private@example.invalid')] }
]);
// Tokens the API already knows (what the auth middleware stores after asking Twitch).
await redis.hSet('token:login-check-alice', { id: ALICE, login: 'alice_renamed', display_name: 'Alice' });
await redis.hSet('token:login-check-nobody', { id: NOBODY, login: 'nobody', display_name: 'Nobody' });
await redis.hSet('token:login-check-banned', { id: BANNED, login: 'banned', display_name: 'Banned' });

const login = async (token, body) => {
  const response = await fetch(`${LOCAL}/auth/login`, {
    method: 'POST',
    headers: { 'content-type': 'application/json', ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    body: JSON.stringify(body)
  });
  return { status: response.status, json: await response.json().catch(() => ({})) };
};
const user = id => Users.collection.findOne({ 'accounts.id': id });
const bobIsUntouched = async (label) => {
  const bob = await user(BOB);
  assert.equal(bob.accounts[0].name, 'bob', `${label}: Bob's stored Twitch name is unchanged`);
  assert.equal(bob.email, 'bob-private@example.invalid', `${label}: Bob's email is unchanged`);
};
const claimsBob = { id: BOB, name: 'renamed_by_someone', login: 'renamed_by_someone', email: 'attacker@example.invalid', language: 'en' };

// 1. No token: nothing about Bob comes back and nothing changes.
{
  const answer = await login(null, claimsBob);
  assert.equal(answer.status, 401, 'no token is refused');
  assert.equal(answer.json.data, undefined, 'no account data without a token');
  assert.doesNotMatch(JSON.stringify(answer.json), /bob-private/, 'no email leaks');
  await bobIsUntouched('no token');
}

// 2. A token Twitch does not know.
{
  const answer = await login('twitch-never-issued-this', claimsBob);
  assert.equal(answer.status, 401, 'an unknown token is refused');
  assert.doesNotMatch(JSON.stringify(answer.json), /bob-private/, 'no email leaks');
  await bobIsUntouched('unknown token');
}

// 3. Alice's token with a body that names Bob: Alice logs in as Alice.
{
  const answer = await login('login-check-alice', claimsBob);
  assert.equal(answer.status, 200, JSON.stringify(answer.json));
  assert.equal(answer.json.data.twitch_user_id, ALICE, 'the account is the token owner');
  assert.equal(answer.json.data.email, 'alice@example.invalid');
  assert.doesNotMatch(JSON.stringify(answer.json), /bob-private|"pro"/, "nothing of Bob's account comes back");
  await bobIsUntouched("Alice's token");
  const alice = await user(ALICE);
  assert.equal(alice.accounts[0].name, 'alice_renamed', "the stored Twitch name follows Twitch's login for the token owner");
  assert.equal(alice.email, 'alice@example.invalid', 'the body email does not replace the stored one');
}

// 4. A real Twitch user with no account while Twitch does not answer the profile request: nothing is
// created from the body, and the answer says "try again", not "no email".
{
  const before = polarCalls().length;
  const answer = await login('login-check-nobody', { id: NOBODY, name: 'nobody', login: 'nobody', email: 'attacker@example.invalid' });
  assert.equal(answer.status, 503, JSON.stringify(answer.json));
  assert.equal(answer.json.type, 'twitch_unavailable');
  assert.equal(await user(NOBODY), null, 'no account is created');
  assert.equal(await Users.collection.countDocuments({ email: 'attacker@example.invalid' }), 0, 'no account with the body email');
  assert.equal(polarCalls().length, before, 'no Polar customer is created');
}

// 4b. A Twitch account that shares no email: the body's email is not used in its place.
{
  const before = polarCalls().length;
  const answer = await login('login-check-no-email', { id: NO_EMAIL, name: 'noemail', login: 'noemail', email: 'attacker@example.invalid' });
  assert.equal(answer.status, 400, JSON.stringify(answer.json));
  assert.equal(answer.json.code, 'AUTH_MISSING_EMAIL');
  assert.equal(await user(NO_EMAIL), null, 'no account is created');
  assert.equal(await Users.collection.countDocuments({ email: 'attacker@example.invalid' }), 0, 'no account with the body email');
  assert.equal(polarCalls().length, before, 'no Polar customer is created');
}

// 5. A new viewer: the account and the Polar customer get the id, name and email Twitch has for the
// token, whatever the body says.
{
  const answer = await login('login-check-new-viewer', { id: ALICE, name: 'alice', login: 'alice', email: 'attacker@example.invalid', language: 'es' });
  assert.equal(answer.status, 201, JSON.stringify(answer.json));
  assert.equal(answer.json.data.twitch_user_id, NEW_VIEWER);
  assert.equal(answer.json.data.email, 'real-from-twitch@example.invalid');
  assert.equal(answer.json.data.language, 'es', 'the language choice still comes from the body');
  const created = await user(NEW_VIEWER);
  assert.equal(created.name, 'newviewer');
  assert.equal(created.email, 'real-from-twitch@example.invalid');
  assert.equal(created.accounts[0].email, 'real-from-twitch@example.invalid');
  assert.equal(await Users.collection.countDocuments({ email: 'attacker@example.invalid' }), 0, 'no account with the body email');
  assert.equal(await Users.collection.countDocuments({ 'accounts.id': ALICE }), 1, 'no second account for the id in the body');
  const customer = polarCalls().at(-1);
  assert.ok(customer, 'one Polar customer request');
  assert.equal(customer.body.email, 'real-from-twitch@example.invalid', 'Polar gets the Twitch email');
  assert.equal(customer.body.metadata.twitch_user_id, NEW_VIEWER);
  // The second login of the same viewer is a normal login.
  const again = await login('login-check-new-viewer', {});
  assert.equal(again.status, 200, JSON.stringify(again.json));
  assert.equal(again.json.data.twitch_user_id, NEW_VIEWER);
}

// 6. The blocked account stays blocked, now by its real id.
assert.equal((await login('login-check-banned', { id: ALICE })).status, 403, 'the blocked account cannot log in by naming another id');

await mongo.connection.close();
redis.destroy();
console.log('PASS login identity: no token and unknown token refused; a body naming another account changes and reveals nothing; no account from the body email when Twitch gives none or does not answer; new accounts and Polar customers use the id, name and email Twitch has for the token; blocked account stays blocked');
process.exit(0);
