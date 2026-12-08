// Isolated API behavior check. Run with disposable Mongo/Redis, dummy env in
// ops/checks/ai-chat-fixtures/test-env.json, and its provider mock fixtures.
//
// /auth/mock-register answers only to this machine (loopback) with the fixture MOCK_LOGIN_TOKEN:
// the check first proves every other caller is refused and changes nothing.
import assert from 'node:assert/strict';
import { networkInterfaces } from 'node:os';
import { request as httpRequest } from 'node:http';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import UsersSchema from '/app/dist/schemas/users.schema.js';
import { encrypt } from '/app/dist/utils/crypto.js';
import { ChannelModerationSettingsSchema } from '/app/dist/schemas/channel_moderation_settings.schema.js';
import { moderationSettingsCacheKey, NO_SETTINGS_SENTINEL } from '/app/dist/handlers/moderation.handler.js';

// A plain HTTP request: the fixtures replace global fetch and pass only 127.0.0.1 through.
const rawRequest = (url, { method = 'GET', headers = {}, body } = {}) => new Promise((resolve, reject) => {
  const request = httpRequest(url, { method, headers }, (response) => {
    let text = '';
    response.setEncoding('utf8');
    response.on('data', (chunk) => { text += chunk; });
    response.on('end', () => resolve({ status: response.statusCode, text }));
  });
  request.on('error', reject);
  request.end(body);
});

await getMongoDBConnection('auth-activation-check');
const redis = await getDragonflyClient('auth-activation-check');
const channelID = 'saas-auth-activation-1';
const name = 'saas_auth_fixture';
await UsersSchema.create({
  name,
  accounts: [{ type: 'twitch', id: channelID, name, email: '',
    access_token: encrypt('fixture-access'), refresh_token: encrypt('fixture-refresh'),
    access_token_expires_at: Math.floor(Date.now() / 1000) + 3600, actived: false, chat_enabled: false, has_permissions: true, up_to_date_permissions: true }],
  plan_tier: 'free'
});
await redis.set(moderationSettingsCacheKey(channelID), NO_SETTINGS_SENTINEL);
const token = process.env.MOCK_LOGIN_TOKEN;
assert.ok(token, 'the test env sets MOCK_LOGIN_TOKEN');
const mockHeaders = { 'x-mock-login-token': token };
const stillInactive = async (why) => assert.equal(
  (await UsersSchema.findOne({ 'accounts.id': channelID }).lean()).accounts.find(a => a.id === channelID).actived, false, why);

// From another address (how the proxy and other containers arrive) the route does not exist, even with the token
// and a forged forwarding header.
const outside = Object.values(networkInterfaces()).flat().find(a => a && a.family === 'IPv4' && !a.internal)?.address;
assert.ok(outside, 'the test container has a non-loopback address');
const remote = await rawRequest(`http://${outside}:3000/auth/mock-register?state=${name}`,
  { headers: { ...mockHeaders, 'x-forwarded-for': '127.0.0.1' } });
assert.equal(remote.status, 404, 'mock-register is absent for callers that are not on this machine');
assert.equal(JSON.parse(remote.text).message, 'Not found', 'the 404 comes from the gate');
await stillInactive('a refused remote call activates nothing');

// On this machine it still needs the token.
for (const headers of [{}, { 'x-mock-login-token': 'wrong' }, { 'x-mock-login-token': token + 'x' },
  { 'x-mock-login-token': 'x' + token.slice(1) }, { 'x-mock-login-token': token.slice(0, -1) + 'x' }]) {
  const refused = await fetch(`http://127.0.0.1:3000/auth/mock-register?state=${name}`, { redirect: 'manual', headers });
  assert.equal(refused.status, 401, `mock-register without the right token: ${JSON.stringify(headers)}`);
}
// The old way in (token in the query, as mock login never accepted) is not a token.
assert.equal((await fetch(`http://127.0.0.1:3000/auth/mock-register?state=${name}&token=${token}`, { redirect: 'manual' })).status, 401);
await stillInactive('a call without the token activates nothing');

// A query object must not reach the database filter (`?state[$ne]=x` used to pick any user).
const injected = await fetch('http://127.0.0.1:3000/auth/mock-register?state[$ne]=x', { redirect: 'manual', headers: mockHeaders });
assert.equal(injected.status, 400, 'a non-string state is refused');
await stillInactive('operator injection activates nothing');

const response = await fetch(`http://127.0.0.1:3000/auth/mock-register?state=${name}`, { redirect: 'manual', headers: mockHeaders });
const body = await response.text();
const settings = await ChannelModerationSettingsSchema.findOne({ channelID }).lean();
assert.ok(settings, `registration response ${response.status}: ${body}`);
assert.equal(settings.enabled, true, 'first activation seeds enabled moderation settings');
assert.notEqual(await redis.get(moderationSettingsCacheKey(channelID)), NO_SETTINGS_SENTINEL,
  'first activation replaces stale no-settings cache');
assert.equal(response.status, 302, `mock registration should complete: ${body}`);
const user = await UsersSchema.findOne({ 'accounts.id': channelID }).lean();
assert.equal(user.accounts.find(a => a.id === channelID).actived, true);
await ChannelModerationSettingsSchema.updateOne({ channelID }, { $set: { enabled: false } });
const repeat = await fetch(`http://127.0.0.1:3000/auth/mock-register?state=${name}`, { redirect: 'manual', headers: mockHeaders });
assert.equal(repeat.status, 302, 'subsequent registration completes');
const saved = await ChannelModerationSettingsSchema.findOne({ channelID }).lean();
assert.equal(saved.enabled, false, 'subsequent registration preserves a configured moderation switch');
console.log('PASS mock-register refuses remote callers, missing tokens and query objects; first activation seeds moderation before cache refresh; repeat activation preserves settings');
process.exit(0);
