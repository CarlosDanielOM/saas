// Isolated API behavior check for routes that used to answer anyone (security report 2026-11: C1, M3, M7).
// Disposable Mongo/Redis, dummy env and provider mocks from ops/checks/ai-chat-fixtures:
//
//   scripts/saas-ops verify api-<run> --dependency mongo --dependency redis \
//     --test-env ops/checks/ai-chat-fixtures/test-env.json --fixtures ops/checks/ai-chat-fixtures \
//     --check ops/checks/open-routes-api.mjs
//
// 1. POST /auth/mock-login answers only to this machine (loopback) with MOCK_LOGIN_TOKEN.
// 2. There is no list of every channel's commands; a channel's own list is capped at 1000 rows.
// 3. Responses do not name the framework.
// 4. The AI has no code-running tool and the image has no Deno (removed 2026-12-08).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { networkInterfaces } from 'node:os';
import { request as httpRequest } from 'node:http';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { CommandsSchema } from '/app/dist/schemas/commands.schema.js';

const LOCAL = 'http://127.0.0.1:3000';
const token = process.env.MOCK_LOGIN_TOKEN;
assert.ok(token, 'the test env sets MOCK_LOGIN_TOKEN');
const outside = Object.values(networkInterfaces()).flat().find(a => a && a.family === 'IPv4' && !a.internal)?.address;
assert.ok(outside, 'the test container has a non-loopback address');
const REMOTE = `http://${outside}:3000`;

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

const mockLogin = (body) => fetch(`${LOCAL}/auth/mock-login`, {
  method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body)
});

// 1. Mock login.
// How the proxy and other containers arrive: the route does not exist, even with the right token
// and a forged forwarding header.
for (const headers of [{}, { 'x-forwarded-for': '127.0.0.1' }, { 'x-real-ip': '127.0.0.1', forwarded: 'for=127.0.0.1' }]) {
  const remote = await rawRequest(`${REMOTE}/auth/mock-login`,
    { method: 'POST', headers: { 'content-type': 'application/json', ...headers }, body: JSON.stringify({ token }) });
  assert.equal(remote.status, 404, `mock login is absent for other machines: ${JSON.stringify(headers)}`);
  // An open gate would also say 404 here ("User not found": the fixture database has no such account),
  // so the message must be the gate's own.
  assert.equal(JSON.parse(remote.text).message, 'Not found', 'the 404 comes from the gate, not from the account lookup');
  assert.equal(JSON.parse(remote.text).data, undefined, 'a refused call returns no session');
}
// A remote caller with a bad or missing token also gets 404: an open gate would say 401.
for (const body of [{}, { token: 'wrong' }]) {
  const remote = await rawRequest(`${REMOTE}/auth/mock-login`,
    { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
  assert.equal(remote.status, 404, `other machines never learn whether a token is right: ${JSON.stringify(body)}`);
  assert.equal(JSON.parse(remote.text).message, 'Not found');
}
// The same remote address does reach the API for ordinary routes, so that 404 is the gate and not the network.
assert.equal((await rawRequest(`${REMOTE}/commands/saas-open-routes-none?limit=1`)).status, 200, 'the API answers on its outside address');
// On this machine a wrong, missing or non-string token is refused.
// (one of them has the right length and one wrong character: comparing lengths alone is not enough)
const sameLength = token.slice(0, -1) + (token.endsWith('x') ? 'y' : 'x');
assert.equal(sameLength.length, token.length);
for (const body of [{}, { token: '' }, { token: 'localhost-dev-533538623' }, { token: token + 'x' }, { token: sameLength }, { token: [token] }, { token: { $ne: '' } }]) {
  const refused = await mockLogin(body);
  assert.equal(refused.status, 401, `mock login with a bad token: ${JSON.stringify(body)}`);
  assert.equal((await refused.json()).data, undefined, 'a refused call returns no session');
}
// With the right token on this machine the gate opens: the answer is about the account
// (the fixture database has no such user), no longer about the caller.
const opened = await mockLogin({ token });
assert.equal(opened.status, 404, 'the gate opens for this machine with the token');
assert.equal((await opened.json()).message, 'User not found');

// 2. Commands.
await getMongoDBConnection('open-routes-check');
const channelID = 'saas-open-routes-1';
const otherChannel = 'saas-open-routes-2';
await CommandsSchema.insertMany([
  ...Array.from({ length: 1005 }, (_, i) => ({ channelID, name: `cmd${String(i).padStart(4, '0')}`, message: `reply ${i}` })),
  { channelID: otherChannel, name: 'other', message: 'another channel' }
]);

for (const path of ['/commands', '/commands/', '/commands?limit=5', '/commands?limit=100000&skip=0&activation=all']) {
  const all = await fetch(LOCAL + path);
  assert.equal(all.status, 404, `no list of every channel's commands: ${path}`);
  assert.doesNotMatch(await all.text(), /reply \d|another channel/, 'the refused list leaks no command');
}

const list = async (query) => {
  const response = await fetch(`${LOCAL}/commands/${channelID}${query}`);
  assert.equal(response.status, 200, `channel list ${query}`);
  const body = await response.json();
  assert.ok(body.commands.every(command => command.channelID === channelID), 'only this channel');
  return body.commands;
};
assert.equal((await list('')).length, 100, 'default page is 100');
assert.equal((await list('?limit=3')).length, 3);
assert.equal((await list('?limit=1000')).length, 1000, 'the commands page asks for 1000 and gets them');
assert.equal((await list('?limit=5000')).length, 1000, 'a larger page is capped at 1000');
assert.equal((await list('?limit=1000&skip=1000')).length, 5, 'the rest is reachable with skip');
// 0, negative, fractional and junk limits used to mean "no limit" or reached the database as NaN.
for (const limit of ['0', '-1', '-5000', '1e9', 'abc', '', '10.5', '99999999999999999999']) {
  assert.equal((await list(`?limit=${encodeURIComponent(limit)}`)).length, 100, `limit=${limit} falls back to 100`);
}
assert.equal((await list('?limit[]=5000&limit[]=1')).length, 100, 'a repeated limit falls back to 100');
for (const skip of ['-3', 'abc', '1.5', '']) {
  const rows = await list(`?limit=2&skip=${encodeURIComponent(skip)}`);
  assert.deepEqual(rows.map(row => row.name), ['cmd0000', 'cmd0001'], `skip=${skip} falls back to 0`);
}
assert.deepEqual((await list('?limit=2&skip=3')).map(row => row.name), ['cmd0003', 'cmd0004'], 'a good skip is used');

// 3. No framework header, on a normal answer, a refusal and an unknown path.
for (const path of [`/commands/${channelID}?limit=1`, '/commands', '/nothing-here']) {
  assert.equal((await fetch(LOCAL + path)).headers.get('x-powered-by'), null, `no x-powered-by on ${path}`);
}

// 4. No code-running tool, no Deno.
assert.equal(spawnSync('deno', ['--version']).error?.code, 'ENOENT', 'the image has no deno binary');
for (const dir of (process.env.PATH || '').split(':')) assert.ok(!existsSync(`${dir}/deno`), `no deno in ${dir}`);
const { getToolDefinitions, getRegisteredToolNames, hasTool, executeTool } = await import('/app/dist/utils/ai/tools/index.js');
const offered = getToolDefinitions().map(tool => tool.function.name);
assert.deepEqual(offered, ['search', 'AST_PARSER', 'ast_docs', 'chat_summary', 'stream_stats', 'recall_memory', 'create_memory']);
assert.equal(hasTool('code_execution'), false);
assert.deepEqual(getRegisteredToolNames().sort(), [...offered].sort(), 'nothing can run that is not offered');
// Only the seven declared names are tools: inherited object names a model could ask for are not.
for (const name of ['constructor', 'toString', 'valueOf', 'hasOwnProperty', '__proto__', '']) {
  assert.equal(hasTool(name), false, `${name || '(empty)'} is not a tool`);
  assert.equal((await executeTool(name, {}, {})).success, false, `${name || '(empty)'} does not run`);
}
assert.deepEqual(await executeTool('code_execution', { code: 'return 1', request: 'x' }, {}),
  { success: false, error: "Tool 'code_execution' not found in registry" }, 'a model that still asks for it gets a refusal');
assert.ok(offered.every(name => hasTool(name)), 'every offered tool can run');
assert.ok(!existsSync('/app/dist/utils/ai/tools/code_execution.tool.js') && !existsSync('/app/dist/utils/ai/sandbox'), 'no compiled sandbox');
const walk = (dir) => readdirSync(dir, { withFileTypes: true }).flatMap(entry =>
  entry.isDirectory() ? walk(`${dir}/${entry.name}`) : entry.name.endsWith('.js') ? [`${dir}/${entry.name}`] : []);
const startsDeno = walk('/app/dist').filter(file => /\b(?:spawn|exec|fork)\w*\(\s*['"`]deno\b/.test(readFileSync(file, 'utf8')));
assert.deepEqual(startsDeno, [], 'no compiled file starts deno');

console.log('PASS mock login only from this machine with the token; no all-channels command list; channel list capped at 1000; no framework header; no code-running tool and no deno');
process.exit(0);
