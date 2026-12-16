import assert from 'node:assert/strict';
import { after, test, mock } from 'node:test';
import { createHmac } from 'node:crypto';
import type { AddressInfo } from 'node:net';

process.env.TWITCH_EXTENSION_SECRET = Buffer.from('fixture-extension-secret').toString('base64');
process.env.DIMAFX_SERVICE_TOKEN = 'fixture-service-token';
process.env.NODE_ENV = 'test';
process.env.TWITCH_EXTENSION_CLIENT_ID = 'fixture-id';
process.env.TWITCH_EXTENSION_CLIENT_SECRET = 'fixture-secret';
const product = { inDevelopment: false, sku: 'bits5', cost: { amount: 5, type: 'bits' } };
const tx = { timestamp: new Date().toISOString(), id: 'verified-tx', broadcaster_id: '42', user_id: '77', product_type: 'BITS_IN_EXTENSION', product_data: product };
let helix = () => Response.json({ data: [tx] });
const httpFetch = globalThis.fetch;
globalThis.fetch = async (input, options) => {
  const url = new URL(String(input));
  if (url.hostname === 'dimafx') {
    assert.equal(options?.headers, undefined);
    assert.equal(url.search, '');
    return new Response(url.pathname);
  }
  if (url.hostname === '127.0.0.1') return httpFetch(input, options);
  if (url.href === 'https://id.twitch.tv/oauth2/token') return Response.json({ access_token: 'fixture', expires_in: 3600 });
  assert.equal(url.href, 'https://api.twitch.tv/helix/extensions/transactions?extension_id=fixture-id&id=verified-tx');
  assert.equal(new Headers(options?.headers).get('Authorization'), 'Bearer fixture');
  return helix();
};
after(() => { globalThis.fetch = httpFetch; });
const { verifyBitsReceipt, assertProductionConfiguration } = await import('./middleware/twitch-extension-auth.js');
const { createServer } = await import('./server.js');
const { dimabotClient, DimabotClient } = await import('./services/dimabot-client.js');
const secret = Buffer.from(process.env.TWITCH_EXTENSION_SECRET, 'base64');
const jwt = (payload: object, key = secret) => {
  const body = `${Buffer.from(JSON.stringify({ alg: 'HS256' })).toString('base64url')}.${Buffer.from(JSON.stringify(payload)).toString('base64url')}`;
  return `${body}.${createHmac('sha256', key).update(body).digest('base64url')}`;
};
const auth = (extra = {}) => jwt({ channel_id: '42', user_id: '77', opaque_user_id: 'U77', exp: Date.now() / 1000 + 3600, ...extra });
const receipt = (extra = {}, product = {}, top = {}) => jwt({ topic: 'bits_transaction_receipt', exp: 1,
  data: { transactionId: 'verified-tx', userId: '77', time: new Date().toISOString(), product: { sku: 'bits5', cost: { amount: 5, type: 'bits' }, ...product }, ...extra }, ...top });
const identity = { channelID: '42', userID: '77', token: '', identityShared: true };
const calls: Record<string, unknown>[] = [];
mock.method(dimabotClient, 'post', async (_path: string, body: Record<string, unknown>) => { calls.push(body); return { error: false, status: 200, data: { accepted: true, inventory: { balance: 5 } } }; });
const server = createServer().listen(0, '127.0.0.1');
await new Promise<void>(resolve => server.once('listening', resolve));
const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
after(() => new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve())));
const post = async (body: object, token = auth(), path = 'purchase') => {
  const response = await fetch(`${base}/v1/channels/42/items/item/${path}`, { method: 'POST', headers: { 'content-type': 'application/json', authorization: `Bearer ${token}` }, body: JSON.stringify(body) });
  return { status: response.status, body: await response.json() };
};

test('forged, wrong-user, wrong-topic and non-Bits receipts are rejected before forwarding', async () => {
  const forged = jwt({ topic: 'bits_transaction_receipt' }, Buffer.from('attacker'));
  const before = calls.length;
  for (const transactionReceipt of [forged, receipt({ userId: '88' }), receipt({}, {}, { topic: 'other' }), receipt({}, { cost: { amount: 5, type: 'money' } })]) {
    assert.equal((await post({ transactionReceipt })).status, 400);
  }
  assert.equal(calls.length, before);
});
test('verified receipt fields replace client identity, SKU, transaction and price; expired receipt can resume', async () => {
  assert.equal((await post({ transactionReceipt: receipt(), transactionID: 'fake', sku: 'fake', userID: 'fake', amount: 999, action: 'use_now' })).status, 200);
  const body = calls.at(-1)!;
  assert.equal(body.transactionID, undefined);
  assert.deepEqual(body.bitsTransaction, { verifiedChannelID: '42', transactionID: 'verified-tx', userID: '77', sku: 'bits5', amount: 5, time: (body.bitsTransaction as { time: string }).time, inDevelopment: false });
  assert.equal(body.userID, '77');
});
test('signed time prevents replay after claim TTL; Hosted Test products have an explicit switch', () => {
  assert.equal(verifyBitsReceipt(receipt({ time: new Date(Date.now() - 31 * 86400_000).toISOString() }), identity), null);
  assert.equal(verifyBitsReceipt(receipt({}, { inDevelopment: true }), identity), null, 'test receipts take no Bits: rejected by default');
  process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS = 'true';
  assert.equal(verifyBitsReceipt(receipt({}, { inDevelopment: true }), identity)?.inDevelopment, true, 'allowed only while testing');
  delete process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS;
});
test('A viewers cannot mutate free, credits, saved copies or config; Bits receipt supplies unshared buyer', async () => {
  const token = auth({ opaque_user_id: 'A77', user_id: undefined });
  for (const path of ['purchase', 'use-credit', 'redeem']) assert.equal((await post({ sku: 'free' }, token, path)).status, 403);
  const result = await post({ transactionReceipt: receipt() }, token);
  assert.equal(result.status, 200);
  assert.equal((result.body as { data: { inventory?: unknown } }).data.inventory, undefined);
  assert.equal(calls.at(-1)!.userID, undefined);
  assert.equal((calls.at(-1)!.bitsTransaction as { userID: string }).userID, '77');
  const config = await fetch(`${base}/v1/channels/42/me/config`, { method: 'PATCH', headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' }, body: '{}' });
  assert.equal(config.status, 403);
});
test('TTS pre-check requires a logged-in shared identity and forwards only JWT identity', async () => {
  assert.equal((await post({ userID: 'spoofed', ttsText: 'hello' }, auth({ user_id: undefined }), 'tts-check')).status, 403);
  assert.equal((await post({ userID: 'spoofed', ttsText: 'hello' }, auth(), 'tts-check')).status, 200);
  assert.equal(calls.at(-1)!.userID, '77'); assert.equal(calls.at(-1)!.ttsText, 'hello');
});
test('auth JWT requires numeric future exp; production rejects missing credentials or bypass mode', async () => {
  for (const exp of [undefined, '9999999999', 1, null]) assert.equal((await post({}, auth({ exp }))).status, 401);
  process.env.NODE_ENV = 'production'; process.env.DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT = 'true';
  assert.throws(assertProductionConfiguration, /must be disabled/);
  delete process.env.DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT;
  process.env.TWITCH_EXTENSION_SECRET = '';
  assert.throws(assertProductionConfiguration, /TWITCH_EXTENSION_SECRET/);
  process.env.TWITCH_EXTENSION_SECRET = secret.toString('base64'); process.env.NODE_ENV = 'test';
});
test('ambiguous mutations are never retried; only reads and receipt-claimed purchases may fall back', async () => {
  const nativeFetch = globalThis.fetch;
  let attempts = 0;
  globalThis.fetch = async () => { attempts++; throw new Error('ambiguous network failure'); };
  try {
    const client = new DimabotClient();
    for (const path of ['/use-credit', '/redeem', '/purchase']) { attempts = 0; await client.post(path, {}); assert.equal(attempts, 1, path); }
    attempts = 0; await client.patch('/config', {}); assert.equal(attempts, 1);
    attempts = 0; await client.post('/purchase', { bitsTransaction: {} }); assert.equal(attempts, 2);
    attempts = 0; await client.get('/items'); assert.equal(attempts, 2);
  } finally { globalThis.fetch = nativeFetch; }
});

test('live Bits require Helix attribution and recover from transient errors before forwarding', async () => {
  const before = calls.length;
  for (const change of [{ broadcaster_id: '99' }, { user_id: '9' }, { product_data: { ...product, sku: 'bits100' } },
    { product_data: { ...product, cost: { type: 'bits', amount: 10 } } }]) {
    helix = () => Response.json({ data: [{ ...tx, ...change }] });
    assert.equal((await post({ transactionReceipt: receipt() })).status, 403);
  }
  for (const status of [200, 401, 429, 503]) {
    helix = () => Response.json({ data: [] }, { status });
    assert.equal((await post({ transactionReceipt: receipt() })).status, 503);
  }
  assert.equal(calls.length, before);
  helix = () => Response.json({ data: [tx] });
  assert.equal((await post({ transactionReceipt: receipt() })).status, 200);
  assert.equal(calls.length, before + 1);
});

test('Local Test only serves the seven Twitch client files and strips viewer request details', async () => {
  for (const path of ['panel.html', 'mobile.html', 'config.html', 'panel.js', 'config.js', 'storefront.css', 'assets/logo-mark-white.png']) {
    const response = await fetch(base + '/' + path + '?language=es', { headers: { authorization: 'Bearer fixture' } });
    assert.equal(response.status, 200);
    assert.equal(await response.text(), '/' + path);
  }
  for (const file of ['server/package.json', 'docker-compose.yml', 'AGENTS.md', 'nginx.conf']) {
    assert.equal((await fetch(base + '/' + file)).status, 404);
  }
});

test('signed compact test receipts require matching Helix records and never fund a wallet', async () => {
  const before = calls.length;
  const timestamp = new Date().toISOString();
  const data = { transactionId: tx.id, userId: tx.user_id, time: String(Math.floor(Date.now() / 1000)) };
  const stale = Date.now() - 31 * 86400_000;
  for (const time of [String(Math.floor(stale / 1000)), stale, Date.now() + 3600000]) {
    assert.equal(verifyBitsReceipt(receipt({ time }), identity), null);
  }
  const transactionReceipt = jwt({ topic: 'bits_transaction_receipt', data });
  const dev = { ...tx, timestamp, product_data: { sku: 'bits25', cost: { type: 'bits', amount: 25 }, inDevelopment: true } };
  helix = () => Response.json({ data: [dev] });
  assert.equal((await post({ transactionReceipt })).status, 403);
  process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS = 'true';
  try {
    for (const change of [{ broadcaster_id: '43' }, { user_id: '78' }, { product_type: 'OTHER' },
      { timestamp: new Date(Date.now() - 31 * 86400_000).toISOString() },
      { product_data: { ...dev.product_data, cost: { amount: 25, type: 'money' } } }]) {
      helix = () => Response.json({ data: [{ ...dev, ...change }] });
      assert.equal((await post({ transactionReceipt })).status, 403);
    }
    helix = () => Response.json({ data: [] });
    assert.equal((await post({ transactionReceipt })).status, 503);
    assert.equal(calls.length, before);
    helix = () => Response.json({ data: [{ ...dev, product_data: { ...dev.product_data, inDevelopment: undefined } }] });
    assert.equal((await post({ transactionReceipt })).status, 503);
    helix = () => Response.json({ data: [tx] });
    assert.equal((await post({ transactionReceipt: receipt({}, { inDevelopment: true }) })).status, 403);
    assert.equal(calls.length, before);
    helix = () => Response.json({ data: [dev] });
    for (const signed of [data, { ...data, product: { sku: '', cost: { type: 'BITS', amount: null }, inDevelopment: false } }, JSON.stringify(data), { transactionID: tx.id, userID: 77, time: Date.now() }, { ...data, product: { sku: 'bits25', inDevelopment: true, cost: { type: 'bits', amount: '0' } } }]) {
      const result = await post({ transactionReceipt: jwt({ topic: 'bits_transaction_receipt', data: signed }), transactionID: 'client', sku: 'bits10000' });
      assert.equal(result.status, 200);
      assert.deepEqual(calls.at(-1)?.bitsTransaction, { verifiedChannelID: '42', transactionID: tx.id, userID: '77',
        sku: 'bits25', amount: 0, time: timestamp, inDevelopment: true });
    }
  } finally { delete process.env.DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS; }
});
