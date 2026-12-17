// DimaFX extension-server check (no database dependencies).
// Verifies auth expiry, signed Bits receipts, forged/wrong-user rejection,
// logged-out mutation gates, identity-safe TTS pre-checks and service proxying.
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import http from 'node:http';

const root = process.env.DIMAFX_SERVER_CHECK_URL || 'http://127.0.0.1:8080';
const secret = process.env.TWITCH_EXTENSION_SECRET;
assert.ok(secret, 'TWITCH_EXTENSION_SECRET is required');

const b64u = (value) => Buffer.from(value).toString('base64url');
const jwt = (payload, key = Buffer.from(secret, 'base64')) => {
  const unsigned = `${b64u(JSON.stringify({ alg: 'HS256', typ: 'JWT' }))}.${b64u(JSON.stringify(payload))}`;
  return `${unsigned}.${createHmac('sha256', key).update(unsigned).digest('base64url')}`;
};
const validJwt = (overrides = {}) => jwt({
  channel_id: '555777', user_id: 'u-1', opaque_user_id: 'Uop-1', role: 'viewer',
  exp: Math.floor(Date.now() / 1000) + 3600, ...overrides,
});

const receipt = (data = {}, product = {}, key) => jwt({ topic: 'bits_transaction_receipt', exp: 1, data: {
  transactionId: 'tx-fixture', userId: 'u-1', time: new Date().toISOString(),
  product: { sku: 'bits5', cost: { amount: 5, type: 'bits' }, inDevelopment: true, ...product }, ...data,
} }, key);

const received = [];
const stub = http.createServer((req, res) => {
  let body = '';
  req.on('data', (chunk) => (body += chunk));
  req.on('end', () => {
    received.push({ method: req.method, url: req.url, body: body ? JSON.parse(body) : null, serviceToken: req.headers['x-dimafx-service-token'] });
    if (req.url.endsWith('/items')) {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      return res.end(JSON.stringify({ error: false, status: 200, data: [], meta: { itemsRev: 'sample-rev' } }));
    }
    if (req.url.endsWith('/long/tts-check')) {
      res.writeHead(400, { 'Content-Type': 'application/json' });
      return res.end(JSON.stringify({ error: true, status: 400, maxChars: 500, code: 'TTS_TOO_LONG' }));
    }
    if (req.url.includes('/limited/')) {
      const status = req.url.endsWith('/use-credit') ? 409 : 429;
      res.writeHead(status, { 'Content-Type': 'application/json' });
      return res.end(JSON.stringify({ error: true, status, code: status === 409 ? 'PRICE_CHANGED' : 'COOLDOWN_ACTIVE',
        meta: { cooldowns: [{ scope: 'tts', durationMs: 60000, remainingMs: 13400 }] } }));
    }
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ error: false, status: 200, meta: { cooldowns: [{ scope: 'viewer', durationMs: 10000, remainingMs: 5200 }] },
      data: req.url.endsWith('/overlay-status') ? { connected: false, itemsRev: 'sample-rev' } : { ok: true } }));
  });
});
await new Promise((resolve) => stub.listen(4099, '127.0.0.1', resolve));

// Only the two positive checkout cases use this second loopback listener. It runs
// the same compiled server with a fake Twitch transport inside the isolated network.
const realFetch = globalThis.fetch;
globalThis.fetch = async (input, options) => {
  const url = new URL(String(input));
  if (url.hostname === 'dimafx') return new Response('normal');
  if (url.hostname === '127.0.0.1') return realFetch(input, options);
  if (url.href === 'https://id.twitch.tv/oauth2/token') return Response.json({ access_token: 'fixture', expires_in: 3600 });
  assert.equal(url.origin + url.pathname, 'https://api.twitch.tv/helix/extensions/transactions');
  return Response.json({ data: [{ id: url.searchParams.get('id'), user_id: 'u-1', broadcaster_id: '555777',
    product_type: 'BITS_IN_EXTENSION', timestamp: new Date().toISOString(),
    product_data: { sku: 'bits5', inDevelopment: true, cost: { amount: 5, type: 'bits' } } }] });
};
const { createServer } = await import('/app/dist/server.js');
process.env.DIMAFX_DIAGNOSTIC_CHANNEL_ID = '555777';
const local = createServer().listen(0, '127.0.0.1');
await new Promise(resolve => local.once('listening', resolve));
const localUrl = 'http://127.0.0.1:' + local.address().port;
const post = (path, token, body, origin = root) =>
  fetch(`${origin}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
    body: JSON.stringify(body),
  }).then(async (response) => ({ status: response.status, ...(await response.json()) }));

try {
  assert.equal((await fetch(root + '/review/')).status, 404, 'review portal requires an explicit invite configuration');
  // Diagnostic mode is explicitly enabled on the isolated listener only.
  const path = '/v1/diagnostic';
  const event = { event: 'host.bits', ms: 14, seq: 1, info: { didConfirm: false, delay: 7 } };
  const sample = { run: 'd1a2a3a4a5a6', batch: [event] };
  const trace = (body, token = validJwt(), target = localUrl) => realFetch(target + path, {
    method: 'POST', headers: { Authorization: 'Bearer '+token, 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  }).then(r => r.status);
  assert.equal(await trace(sample, validJwt(), root), 404, 'disabled by default');
  assert.equal((await fetch(root + '/diagnostic/probe.js')).status, 404);
  for (const view of ['panel', 'mobile']) {
    const d = await fetch(localUrl + '/' + view + '.html?state=testing&mode=viewer');
    assert.equal(d.status, 200);
    assert.equal(d.headers.get('cache-control'), 'no-store');
    assert.match(d.headers.get('content-security-policy'), /frame-ancestors/);
    const html = await d.text();
    assert.match(html, /data-version="D1"/);
    assert.doesNotMatch(html, /panel\.js|<script(?! src=)|555777/);
    assert.equal(await fetch(localUrl + '/' + view + '.html?state=hosted_test').then(r=>r.text()), 'normal');
  }
  for(const file of ['view.js','style.css','probe.js']) {
    assert.equal((await fetch(localUrl+'/diagnostic/'+file+'?v=1')).status,200);
  }
  assert.equal((await fetch(localUrl+'/diagnostic/secret.txt')).status,404);
  assert.equal(await trace(sample,'bad'), 401);
  assert.equal(await trace(sample,validJwt({channel_id:'other'})),403);
  assert.equal(await trace(sample,validJwt({opaque_user_id:'A-nobody'})),403);
  const logs = [];
  const original = console.log;
  try {
    console.log = (...args) => logs.push(args.join(' '));
    assert.equal(await trace({...sample, unknown:'private'}),204);
    assert.equal(logs.length,1);
    assert.match(logs[0], /host.bits/);
    assert.doesNotMatch(logs[0], /private|Uop-1|u-1|555777/);
    for(const body of [
      {...sample,run:'unsafe'}, {...sample,batch:Array(13).fill(event)}, {...sample,batch:[]},
      {...sample,batch:[{...event,event:'private'}]}, {...sample,batch:[{...event,info:{token:'private'}}]},
      {...sample,batch:[{...event,info:{didConfirm:'private'}}]}, {...sample,batch:[{...event,info:{delay:-1}}]},
      {...sample,batch:[{...event,info:{delay:99999999}}]}, {...sample,unknown:'x'.repeat(9000)},
    ]) assert.equal(await trace(body),400);
    assert.equal(logs.length,1);
    for(let i=0;i<90;i++) assert.equal(await trace(sample,validJwt({opaque_user_id:'U-limit'})),204);
    assert.equal(await trace(sample,validJwt({opaque_user_id:'U-limit'})),429);
    assert.equal(await trace(sample),204);
  } finally { console.log = original; }
  console.log('PASS D1 local-only views, auth, safe traces, bounds and limits');

  const health = await fetch(`${root}/health`).then((r) => r.json());
  assert.equal(health.data.ok, true, 'health endpoint');

  const statusResponse = await fetch(`${root}/v1/channels/555777/overlay-status`, { headers: { Authorization: `Bearer ${validJwt()}` } });
  assert.equal(statusResponse.status, 200);
  assert.equal(statusResponse.headers.get('cache-control'), 'no-store');
  assert.deepEqual((await statusResponse.json()).data, { connected: false, itemsRev: 'sample-rev' });
  assert.ok(received.some(r => r.url === '/extensions/dimafx/internal/channels/555777/overlay-status' && r.serviceToken === 'fixture-service-token'));
  const lastPoll = received.at(-1);
  assert.equal(lastPoll.method, 'POST');
  assert.deepEqual(lastPoll.body, {userID:'u-1', opaqueUserID:'Uop-1'});
  const catalog = await fetch(`${root}/v1/channels/555777/items`, { headers: { Authorization: `Bearer ${validJwt()}` } });
  assert.equal(catalog.headers.get('cache-control'), 'no-store');
  assert.equal((await catalog.json()).meta.itemsRev, 'sample-rev');
  const tooLong = await post('/v1/channels/555777/items/long/tts-check', validJwt(), { ttsText: 'x'.repeat(501) });
  assert.equal(tooLong.status, 400);
  assert.equal(tooLong.code, 'TTS_TOO_LONG');
  assert.equal(tooLong.maxChars,500);
  const limited = await post('/v1/channels/555777/items/limited/tts-check', validJwt(), { ttsText: 'test' });
  assert.equal(limited.status, 429);
  assert.equal(limited.code, 'COOLDOWN_ACTIVE');
  assert.equal(limited.meta.cooldowns[0].remainingMs, 13400);
  const stale = await post('/v1/channels/555777/items/limited/use-credit', validJwt(), { expectedPrice: 1 });
  assert.equal(stale.status, 409);
  assert.equal(stale.code, 'PRICE_CHANGED');
  const statusMismatch = await fetch(`${root}/v1/channels/999000/overlay-status`, { headers: { Authorization: `Bearer ${validJwt()}` } });
  assert.equal(statusMismatch.status, 403);

  // Purchase: TTS text and identity are proxied to dimabot.
  const purchase = await post('/v1/channels/555777/items/item-1/purchase', validJwt(), {
    sku: 'client-sku-is-ignored', transactionID: 'client-id-is-ignored', transactionReceipt: receipt(), action: 'use_now', ttsText: 'hello fixture',
  }, localUrl);
  assert.equal(purchase.status, 200, JSON.stringify(purchase));
  const proxied = received.find((r) => r.url === '/extensions/dimafx/internal/channels/555777/items/item-1/purchase');
  assert.ok(proxied, 'purchase proxied to dimabot');
  assert.equal(proxied.serviceToken, 'fixture-service-token', 'service token forwarded');
  assert.equal(proxied.body.userID, 'u-1');
  assert.equal(proxied.body.ttsText, 'hello fixture', 'viewer TTS text forwarded on purchase');
  assert.equal(proxied.body.transactionID, undefined);
  assert.equal(proxied.body.bitsTransaction.transactionID, 'tx-fixture');
  assert.equal(proxied.body.bitsTransaction.sku, 'bits5');
  assert.equal(proxied.body.bitsTransaction.amount, 0, 'simulation cannot generate real credits');
  assert.equal(proxied.body.bitsTransaction.verifiedChannelID, '555777');
  assert.equal(proxied.body.bitsTransaction.inDevelopment, true);

  // Credit flow forwards TTS text too.
  const credit = await post('/v1/channels/555777/items/item-1/use-credit', validJwt(), { action: 'use_now', ttsText: 'credit fixture', expectedPrice: 25 });
  assert.equal(credit.status, 200, JSON.stringify(credit));
  const proxiedCredit = received.find((r) => r.url === '/extensions/dimafx/internal/channels/555777/items/item-1/use-credit');
  assert.equal(proxiedCredit?.body.expectedPrice, 25);
  assert.equal(credit.meta.cooldowns[0].remainingMs, 5200);
  assert.equal(proxiedCredit?.body.ttsText, 'credit fixture', 'viewer TTS text forwarded on credit use');

  // Caller-supplied identity never overrides the verified Twitch JWT. The API
  // makes the final item decision using this trusted identity and its catalog.
  const anonymous = await post('/v1/channels/555777/items/item-2/purchase', validJwt({ user_id: undefined }), {
    sku: 'bits5', transactionID: 'tx-anonymous', transactionReceipt: receipt({ transactionId: 'tx-anonymous' }), action: 'use_now', ttsText: 'anonymous input',
    userID: 'spoofed-user', identityShared: true, displayName: 'spoofed-name',
  }, localUrl);
  assert.equal(anonymous.status, 200);
  const anonymousProxy = received.at(-1);
  assert.equal(anonymousProxy.body.userID, undefined, 'body cannot spoof a shared Twitch ID');
  assert.equal(anonymousProxy.body.identityShared, false, 'sharing flag is not trusted');
  assert.equal(anonymousProxy.body.displayName, undefined, 'display name is not trusted');
  assert.equal(anonymousProxy.body.opaqueUserID, 'Uop-1');
  const beforeAnonymousCredit = received.length;
  const anonymousCredit = await post('/v1/channels/555777/items/item-2/use-credit', validJwt({ user_id: undefined }), { userID: 'spoofed-user', identityShared: true, ttsText: 'anonymous input' });
  assert.equal(anonymousCredit.status, 403);
  assert.equal(received.length, beforeAnonymousCredit, 'anonymous credit attempt never proxied');

  // Channel mismatch is rejected before proxying.
  const before = received.length;
  const mismatch = await post('/v1/channels/555777/items/item-1/purchase', validJwt({ channel_id: '999000' }), { sku: 'x', transactionID: 'y' });
  assert.equal(mismatch.status, 403, 'channel mismatch rejected');
  assert.equal(received.length, before, 'mismatched request never reaches dimabot');

  // Bad signature and expired tokens are rejected.
  const badSig = await post('/v1/channels/555777/items/item-1/purchase', validJwt({ exp: Math.floor(Date.now() / 1000) + 3600 }).slice(0, -2) + 'xx', { sku: 'x', transactionID: 'z' });
  assert.equal(badSig.status, 401, 'bad signature rejected');
  const expired = await post('/v1/channels/555777/items/item-1/purchase', validJwt({ exp: Math.floor(Date.now() / 1000) - 60 }), { sku: 'x', transactionID: 'w' });
  assert.equal(expired.status, 401, 'expired token rejected');

  const beforeInvalidReceipt = received.length;
  for (const transactionReceipt of [receipt({}, {}, Buffer.from('forged')), receipt({ userId: 'someone-else' })]) {
    const rejected = await post('/v1/channels/555777/items/item-1/purchase', validJwt(), { transactionReceipt });
    assert.equal(rejected.status, 400);
    assert.equal(rejected.code, 'INVALID_BITS_RECEIPT');
  }
  // The actual candidate process has no access to Twitch. It must preserve the receipt for retry.
  assert.equal((await post('/v1/channels/555777/items/item-1/purchase', validJwt(), { transactionReceipt: receipt() })).status, 503);
  assert.equal(received.length, beforeInvalidReceipt, 'invalid receipts never reach the ledger');
  const loggedOut = validJwt({ user_id: undefined, opaque_user_id: 'Aanonymous' });
  for (const mutation of ['purchase', 'use-credit', 'redeem', 'tts-check']) {
    assert.equal((await post(`/v1/channels/555777/items/item-1/${mutation}`, loggedOut, { sku: 'free' })).status, 403);
  }
  for (const exp of [undefined, '9999999999']) assert.equal((await post('/v1/channels/555777/items/item-1/purchase', validJwt({ exp }), {})).status, 401);
  const ttsCheck = await post('/v1/channels/555777/items/item-1/tts-check', validJwt(), { userID: 'spoofed', ttsText: 'hello' });
  assert.equal(ttsCheck.status, 200);
  assert.equal(received.at(-1).body.userID, 'u-1');

  console.log('PASS: signed Bits receipt verification, auth expiry, logged-out gating, trusted TTS identity and service proxying');
} finally {
  local.close();
  globalThis.fetch = realFetch;
  stub.close();
}

// Exercise the live transaction verification logic with mocked Twitch responses inside the isolated candidate.
const { execFileSync } = await import('node:child_process');
execFileSync(process.execPath, ['--test', '--test-concurrency=1', '/app/dist/money-path.test.js', '/app/dist/review.test.js'], { stdio: 'inherit',
  env: { PATH: process.env.PATH, NODE_ENV: 'test', DIMABOT_INTERNAL_API_URL: 'http://127.0.0.1:4099', DIMABOT_PUBLIC_API_URL: 'http://127.0.0.1:4099' } });
