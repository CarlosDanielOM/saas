// Isolated API behavior check: the owner's activity feed names who signed up, signed in, approved the bot on
// Twitch (first time, back after turning it off, new permissions, reconnect, cancelled, failed) and turned the
// bot or its chat presence on or off (kind `account`, dimabot/ADMIN_CONSOLE.md → Activity log).
// Disposable Mongo/Redis, dummy env and provider mocks from ops/checks/ai-chat-fixtures:
//
//   scripts/saas-ops verify api-<run> --dependency mongo --dependency redis \
//     --test-env ops/checks/ai-chat-fixtures/test-env.json --fixtures ops/checks/ai-chat-fixtures \
//     --check ops/checks/account-activity-api.mjs
//
// Twitch, Polar and email are mocked by the fixture: nothing leaves the test network.
import assert from 'node:assert/strict';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { ActivityLog } from '/app/dist/schemas/activity_log.schema.js';
import { encrypt } from '/app/dist/utils/crypto.js';

const LOCAL = 'http://127.0.0.1:3000';
await getMongoDBConnection('account-activity-check');
const redis = await getDragonflyClient('account-activity-check');

const NEW = '910000001', BACK = '910000002', NO_EMAIL = '910000003', GHOST = '910000009';
const DAY = 86_400_000;
// An account made 150 days ago that approved the bot once and turned it off later: the "old user came back" case.
await Users.collection.insertOne({
  name: 'acct_back', email: 'acct-back@example.invalid', language: 'en', plan_tier: 'free', token_balance: 0,
  created_at: new Date(Date.now() - 150 * DAY), updated_at: new Date(),
  accounts: [{ type: 'twitch', id: BACK, name: 'acct_back', email: 'acct-back@example.invalid',
    access_token: encrypt('old-access'), refresh_token: encrypt('old-refresh'),
    actived: false, chat_enabled: false, has_permissions: true, up_to_date_permissions: true }]
});
// Tokens the API already knows (what the auth middleware stores after asking Twitch).
await redis.hSet('token:acct-check-new', { id: NEW, login: 'acct_new', display_name: 'Acct_New' });
await redis.hSet('token:acct-check-noemail', { id: NO_EMAIL, login: 'acct_noemail', display_name: 'Acct_NoEmail' });
await redis.hSet('token:acct-check-back', { id: BACK, login: 'acct_back', display_name: 'Acct_Back' });

const post = async (path, token, body, method = 'POST') => {
  const response = await fetch(`${LOCAL}${path}`, {
    method, headers: { 'content-type': 'application/json', Authorization: `Bearer ${token}` }, body: JSON.stringify(body)
  });
  return { status: response.status, json: await response.json().catch(() => ({})) };
};
const callback = async (path) => (await fetch(`${LOCAL}${path}`, { redirect: 'manual' })).status;

/** Rows of kind `account` matching `filter`, waiting for the writer's ~1 s batch. */
async function rows(filter, atLeast = 1) {
  const deadline = Date.now() + 8000;
  for (;;) {
    const found = await ActivityLog.collection.find({ kind: 'account', ...filter }).sort({ at: 1 }).toArray();
    if (found.length >= atLeast || Date.now() > deadline) return found;
    await new Promise(resolve => setTimeout(resolve, 200));
  }
}
const one = async (filter, label) => {
  const found = await rows(filter);
  assert.equal(found.length, 1, `${label}: exactly one row (${JSON.stringify(found.map(r => [r.name, r.outcome, r.reason, r.data]))})`);
  return found[0];
};

// ---- Sign up: a new account, and a Twitch account that shares no email.
const signup = await post('/auth/login', 'acct-check-new', { language: 'es' });
assert.equal(signup.status, 201, `sign-up: ${JSON.stringify(signup.json)}`);
const signupRow = await one({ name: 'signup', channelID: NEW }, 'sign-up');
assert.equal(signupRow.outcome, 'ok');
assert.equal(signupRow.actorLogin, 'acct_new');
assert.equal(signupRow.data.language, 'es');
assert.equal(JSON.stringify(signupRow).includes('@example.invalid'), false, 'no email in the row');

const noEmail = await post('/auth/login', 'acct-check-noemail', { language: 'en' });
assert.equal(noEmail.status, 400);
const noEmailRow = await one({ name: 'signup', actorID: NO_EMAIL }, 'sign-up without email');
assert.equal(noEmailRow.outcome, 'blocked');
assert.equal(noEmailRow.reason, 'email_denied');
assert.equal(noEmailRow.channelID, '', 'no account, so no channel: the row is still kept');
assert.equal(noEmailRow.actorLogin, 'acct_noemail');
assert.equal(noEmailRow.text, '', 'the login is on the actor, not in the quoted text');

// ---- Sign in: the returning account, with its age.
const signin = await post('/auth/login', 'acct-check-back', { language: 'en' });
assert.equal(signin.status, 200, `sign-in: ${JSON.stringify(signin.json)}`);
const signinRow = await one({ name: 'signin', channelID: BACK }, 'sign-in');
assert.equal(signinRow.data.accountDays, 150);
assert.equal(signinRow.data.botOn, false);
assert.equal(signinRow.data.plan, 'free');

// ---- Twitch approvals.
// The returning account approves again after turning the bot off.
assert.equal(await callback('/auth/register?code=account-check-back&state=acct_back'), 302);
const returned = await one({ name: 'access', channelID: BACK, 'data.change': 'returned' }, 'returned approval');
assert.equal(returned.outcome, 'ok');
assert.equal(returned.data.via, 'register');
assert.equal(returned.data.accountDays, 150);
assert.equal(returned.actorLogin, 'acct_back');
assert.equal((await Users.collection.findOne({ 'accounts.id': BACK })).accounts[0].actived, true);
assert.equal(await Users.db.collection('billing_emails').countDocuments({}), 0, 'coming back is not a first activation: no welcome email');

// The new account's first full access.
assert.equal(await callback('/auth/register?code=account-check-new&state=acct_new'), 302);
{ // The Go billing-emails worker sends the welcome from this row (checks/cases/scheduled_billing_emails.go reads the same shape).
  const user = await Users.collection.findOne({ 'accounts.id': NEW });
  const [row, ...more] = await Users.db.collection('billing_emails').find({ userId: String(user._id) }).toArray();
  assert.equal(more.length, 0);
  const { _id, occurredAt, nextAttemptAt, createdAt, expiresAt, ...rest } = row;
  assert.deepEqual(rest, { key: `welcome:${user._id}`, kind: 'welcome', status: 'pending', attempts: 0, userId: String(user._id) }, 'welcome email row, without an address');
  for (const date of [occurredAt, nextAttemptAt, createdAt]) assert.ok(Math.abs(Date.now() - date) < 60_000);
  assert.ok(expiresAt > Date.now() + 399 * DAY);
  console.log('PASS first activation queues one welcome email');
}
const first = await one({ name: 'access', channelID: NEW, 'data.change': 'first' }, 'first approval');
assert.equal(first.data.accountDays, 0);

// Reconnect while active: renewed; after a permission-list change: updated.
assert.equal(await callback('/auth/reauthenticate?code=account-check-back&state=acct_back'), 302);
const renewed = await one({ name: 'access', channelID: BACK, 'data.change': 'renewed' }, 'renewed approval');
assert.equal(renewed.data.via, 'reconnect');
await Users.collection.updateOne({ 'accounts.id': BACK }, { $set: { 'accounts.0.up_to_date_permissions': false } });
assert.equal(await callback('/auth/reauthenticate?code=account-check-back&state=acct_back'), 302);
await one({ name: 'access', channelID: BACK, 'data.change': 'updated' }, 'updated approval');

// Before Twitch says who it is (a cancel, a bad code) the only name is the `state` anyone can type: no row.
const beforeUnverified = (await rows({}, 0)).length;
assert.equal(await callback('/auth/register?error=access_denied&error_description=The+user+denied&state=acct_back'), 400);
assert.equal(await callback('/auth/reauthenticate?error=access_denied&state=acct_back'), 400);
assert.equal(await callback('/auth/register?code=account-check-bad&state=acct_back'), 400);
assert.equal(await callback('/auth/reauthenticate?code=account-check-bad&state=made%20up%20text'), 400);

// An approval from someone with no account here: Twitch said who it is.
assert.equal(await callback('/auth/register?code=account-check-ghost&state=acct_ghost'), 404);
const ghost = await one({ name: 'access', reason: 'no_account' }, 'no account');
assert.equal(ghost.actorID, GHOST);
assert.equal(ghost.channelID, '');
assert.equal(ghost.text, '');
assert.equal((await rows({}, 0)).length, beforeUnverified + 1, 'cancels and bad codes wrote nothing; only the no-account row');

// ---- Bot and chat switches.
const off = await post(`/users/active/${BACK}`, 'acct-check-back', { active: false }, 'PUT');
assert.equal(off.status, 200, `bot off: ${JSON.stringify(off.json)}`);
const botRow = await one({ name: 'bot', channelID: BACK }, 'bot off');
assert.equal(botRow.data.on, false);
assert.equal(botRow.data.forChannel, false);
const chatOff = await post(`/users/chat/${BACK}`, 'acct-check-back', { enabled: false });
assert.equal(chatOff.status, 200, `chat off: ${JSON.stringify(chatOff.json)}`);
const chatRow = await one({ name: 'chat', channelID: BACK }, 'chat off');
assert.equal(chatRow.data.on, false);
// Chat on: a row that matches what the API answered.
const chatOn = await post(`/users/chat/${BACK}`, 'acct-check-back', { enabled: true });
const chatOnRow = await one({ name: 'chat', channelID: BACK, 'data.on': true }, 'chat on');
assert.equal(chatOnRow.outcome, chatOn.status === 200 ? 'ok' : chatOnRow.outcome, `chat on answered ${chatOn.status}`);
if (chatOn.status !== 200) assert.notEqual(chatOnRow.outcome, 'ok', `a refused chat join is not ok: ${JSON.stringify(chatOn.json)}`);
assert.equal(chatOnRow.data.forChannel, false);

// The bot is off now: a "Reconnect Twitch" link runs the full activation and reads as returned, via reconnect.
assert.equal(await callback('/auth/reauthenticate?code=account-check-back&state=acct_back'), 302);
await one({ name: 'access', channelID: BACK, 'data.change': 'returned', 'data.via': 'reconnect' }, 'returned through reconnect');

// Someone else's channel is refused and leaves no row.
assert.equal((await post(`/users/active/${NEW}`, 'acct-check-back', { active: false }, 'PUT')).status, 403);
await new Promise(resolve => setTimeout(resolve, 1500));
assert.equal((await rows({ name: 'bot', channelID: NEW }, 0)).length, 0, 'a refused switch writes nothing');

// Nothing in any account row carries an email or a token.
const all = await rows({}, 0);
for (const row of all) {
  const raw = JSON.stringify(row);
  assert.equal(/@example\.invalid|fixture-refresh|acct-back"|old-access/.test(raw), false, `row leaks a secret: ${raw}`);
}

console.log(`PASS account activity: ${all.length} rows — sign-up (ok, email denied), sign-in with account age, approvals first/returned (both ways in)/renewed/updated, cancels and bad codes write nothing, no account, bot and chat switches, refused switch writes nothing, no emails or tokens`);
process.exit(0);
