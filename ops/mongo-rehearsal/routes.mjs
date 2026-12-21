import http from 'node:http';
import assert from 'node:assert/strict';
import { networkInterfaces } from 'node:os';
import { setTimeout as sleep } from 'node:timers/promises';
import { randomBytes } from 'node:crypto';
import { mkdtemp } from 'node:fs/promises';
import { Spool } from './maintenance/spool.mjs';
import { AbortLatch, Counters } from './maintenance/state.mjs';
import { createMaintenanceServer } from './maintenance/server.mjs';
import { twitchSignature } from './maintenance/twitch.mjs';
import { polarSignature } from './maintenance/polar.mjs';

assert(Object.values(networkInterfaces()).flat().every(i => i.internal));
const mode = process.argv[2];
const key = 'synthetic-only';
if (mode === 'serve') {
  const dir = await mkdtemp('/app/routing-');
  const spool = await Spool.open({ dir, masterKey: randomBytes(32) });
  const receiver = createMaintenanceServer({ spool, latch: await AbortLatch.open(dir),
    counters: await Counters.open(dir), twitchSecret: key, polarSecret: key, dimafxServiceToken: key });
  receiver.listen(8099, '127.0.0.1');
  http.createServer((_, res) => res.end('normal')).listen(8098, '127.0.0.1');
} else {
  const hosts = JSON.parse(process.argv[3]);
  function request(host, path = '/', headers = {}, body, port = 8081) {
    return new Promise((resolve, reject) => {
      const r = http.request({ host: '127.0.0.1', port, path, agent: false, headers: { host, ...headers },
        method: body ? 'POST' : 'GET', timeout: 2000 }, res => {
        let data = '';
        res.on('data', chunk => { data += chunk; });
        res.on('end', () => resolve({ data, status: res.statusCode }));
      });
      r.on('error', reject);
      r.on('timeout', () => r.destroy(new Error('timeout')));
      r.end(body);
    });
  }
  const paused = mode === 'maintenance';
  for (let n = 0; n < 60; n++) {
    const response = await request(hosts[0]).catch(() => null);
    if (response?.status === (paused ? 503 : 200)) break;
    await sleep(50);
  }
  for (const host of hosts) {
    const response = await request(host, '/', { accept: 'text/html' });
    assert.equal(response.status, paused ? 503 : 200);
    if (!paused) assert.equal(response.data, 'normal');
    else if (host === hosts[2]) assert.equal(JSON.parse(response.data).jsonrpc, '2.0');
    else assert.match(response.data, /Maintenance/);
  }
  assert.equal((await request('dimafx.domdimabot.com')).data, 'ebs');
  if (paused) {
    const json = { 'content-type': 'application/json' };
    const ts = new Date().toISOString();
    const seconds = Math.floor(Date.now() / 1000);
    const challenge = JSON.stringify({ challenge: 'exact-challenge', subscription: { type: 'channel.follow' } });
    const twitch = await request(hosts[3], '/eventsub', { ...json,
      'twitch-eventsub-message-id': 'test', 'twitch-eventsub-message-type': 'webhook_callback_verification',
      'twitch-eventsub-message-timestamp': ts, 'twitch-eventsub-message-signature': twitchSignature(key, 'test', ts, challenge),
    }, challenge);
    assert.deepEqual(twitch, { status: 200, data: 'exact-challenge' });
    const event = JSON.stringify({ type: 'order.paid', data: {} }, null, 2);
    assert.equal((await request(hosts[1], '/polar/webhook', { ...json, 'webhook-id': 'test',
      'webhook-timestamp': String(seconds), 'webhook-signature': polarSignature(key, 'test', seconds, event) }, event)).status, 202);
    assert.equal((await request(hosts[1], '/polar/webhook', json, event)).status, 403);
    for (const port of [8081, 8099]) {
      const r = await request(hosts[1], '/extensions/dimafx/internal/channels/42/overlay-status',
        { 'x-dimafx-service-token': key }, undefined, port);
      assert.equal(JSON.parse(r.data).data.connected, false);
      assert.equal((await request(hosts[1], '/checkout', json, '{}', port)).status, 503);
    }
  }
}
