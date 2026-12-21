// Rehearse a buyer closing the panel after the EBS verified its receipt.
// No Twitch, Polar, Valkey or other external connections. No consumers run.
import assert from 'node:assert/strict';
import { networkInterfaces } from 'node:os';
import { randomBytes } from 'node:crypto';
import { mkdtemp } from 'node:fs/promises';
import { createServer } from 'node:http';
import { once } from 'node:events';
import express from 'express';
import mongoose from 'mongoose';
import { replaySpool } from './maintenance/replay.mjs';
import { Spool } from './maintenance/spool.mjs';
import { AbortLatch, Counters } from './maintenance/state.mjs';
import { createMaintenanceServer } from './maintenance/server.mjs';
import { twitchSignature } from './maintenance/twitch.mjs';
import { polarSignature } from './maintenance/polar.mjs';

assert(Object.values(networkInterfaces()).flat().every(i => i.internal));
const secret = () => randomBytes(16).toString('hex');
const twitchSecret = secret(), polarSecret = secret(), dimafxServiceToken = secret();
const dir = await mkdtemp('/app/receipts-');
const config = { dir, masterKey: randomBytes(32) };
const spool = await Spool.open(config);
const latch = await AbortLatch.open(dir);
const counters = await Counters.open(dir);
const gateway = createMaintenanceServer({ twitchSecret, polarSecret, dimafxServiceToken, spool, latch, counters });
async function listen(server) {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return 'http://127.0.0.1:' + server.address().port;
}
const base = await listen(gateway);
Object.assign(process.env, {
  SECRET_KEY: secret(), DOMAIN_EVENTS_WAKEUPS_ENABLED: 'false',
  DIMAFX_SERVICE_TOKEN: dimafxServiceToken, DIMABOT_INTERNAL_API_URL: base, DIMABOT_PUBLIC_API_URL: base,
});
const { dimabotClient } = await import('./dimabot-client.ts');
const path = '/extensions/dimafx/internal/channels/42';
const purchase = path + '/items/missing/purchase';
const timestamp = new Date().toISOString();
const seconds = Math.floor(Date.now() / 1000);
const bitsTransaction = { transactionID: 'lab-tx', verifiedChannelID: '42', userID: '77',
  sku: 'bits5', amount: 5, inDevelopment: false, time: timestamp };
const post = (url, body, headers) => fetch(url, { method: 'POST', headers: { 'content-type': 'application/json', ...headers }, body });

assert.equal((await dimabotClient.get(path + '/overlay-status')).data.connected, false);
// The fallback logs request paths. Keep even synthetic receipt details out.
const warn = console.warn;
console.warn = () => {};
const receipt = await dimabotClient.post(purchase, { bitsTransaction }).finally(() => { console.warn = warn; });
assert.equal(receipt.status, 503);
assert.equal(counters.snapshot().dimafx.receiptsStored, 1);
assert.equal(counters.snapshot().dimafx.receiptDuplicates, 1); // real EBS fallback
const twitch = JSON.stringify({ subscription: { type: 'channel.cheer', version: '1' },
  event: { broadcaster_user_id: '42', user_id: '77', bits: 5 } });
assert.equal((await post(base + '/eventsub', twitch, {
  'twitch-eventsub-message-id': 'lab-cheer', 'twitch-eventsub-message-timestamp': timestamp,
  'twitch-eventsub-message-type': 'notification',
  'twitch-eventsub-message-signature': twitchSignature(twitchSecret, 'lab-cheer', timestamp, twitch),
})).status, 204);
const polar = JSON.stringify({ type: 'order.paid', timestamp,
  data: { id: 'lab-order', customer_id: 'lab-customer', status: 'paid', paid: true } });
assert.equal((await post(base + '/polar/webhook', polar, {
  'webhook-id': 'lab-paid', 'webhook-timestamp': String(seconds),
  'webhook-signature': polarSignature(polarSecret, 'lab-paid', seconds, polar),
})).status, 202);
assert(!latch.latched);
await new Promise(resolve => gateway.close(resolve));
await counters.close();
await spool.close();

// Restart with only the spool. Replay twice as if interrupted between the
// application commit and the durable move from pending to replayed.
await mongoose.connect('mongodb://127.0.0.1:27017/saas_ops_receipts_test');
const { dimafxRoute } = await import('./dist/server/routes/dimafx.route.js');
const { DOMAIN_EVENT_PRODUCERS, ingestDomainEvent } = await import('./dist/domain_events/domain_event_producers.js');
const { DomainEventSchema: Journal } = await import('./dist/schemas/domain_event.schema.js');
const { UserExtensionInventorySchema: Wallet } = await import('./dist/schemas/user_extension_inventory.schema.js');
const { ExtensionWalletTransactionSchema: Ledger, DimafxTransactionClaimSchema: Claim } =
  await import('./dist/schemas/extension_wallet_transaction.schema.js');
const api = createServer(express().use(express.json()).use('/extensions/dimafx', dimafxRoute));
const origin = await listen(api);
const replay = await Spool.open({ ...config, role: 'replayer' });
const committed = new Set();
const consumer = {
  async apply(e) {
    const event = JSON.parse(e.rawBody);
    const duplicate = committed.has(e.seq);
    if (e.source === 'dimafx') {
      const result = await post(origin + purchase, e.rawBody, { 'x-dimafx-service-token': dimafxServiceToken });
      assert.equal(result.status, 200);
      assert.equal((await result.json()).data.madeGood.credits, 5);
    } else {
      // Only the two synthetic event shapes above. Real Polar replay needs
      // full SDK deserialization and reconciliation of unsupported payloads.
      const input = e.source === 'twitch'
        ? { messageId: e.providerId, messageTimestamp: e.meta.timestamp, ...event }
        : { webhookId: e.providerId, event: { ...event, timestamp: new Date(event.timestamp),
            data: { ...event.data, customerId: event.data.customer_id } } };
      const result = await ingestDomainEvent(DOMAIN_EVENT_PRODUCERS[e.source], input);
      assert.equal(result.inserted, !duplicate);
    }
    if (!duplicate) {
      committed.add(e.seq);
      throw new Error('simulated interruption after commit');
    }
    return 'duplicate';
  },
};
for (let i = 0; i <= 3; i++) {
  const summary = await replaySpool({ spool: replay, consumer, verify: { twitchSecret, polarSecret } });
  assert.equal(summary.remaining, 3 - i);
  assert.equal(summary.stopped?.reason, i < 3 ? 'consumer' : undefined);
  assert.equal(committed.size, Math.min(3, i + 1));
}
assert.equal((await replay.list()).length, 0);
assert.equal(await Journal.countDocuments(), 2);
assert.equal(await Claim.countDocuments({ _id: 'lab-tx' }), 1);
assert.equal(await Ledger.countDocuments({ twitchTransactionID: 'lab-tx' }), 1);
assert.equal((await Wallet.findOne({ channelID: '42', userID: '77' })).balance, 5);
await replay.close();
await new Promise(resolve => api.close(resolve));
await mongoose.disconnect();
console.log('EBS fallback, closed panel, two journal events, one Bits make-good and duplicate replay passed');
process.exit(0);
