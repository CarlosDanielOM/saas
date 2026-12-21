// Rehearse a buyer closing the panel after the EBS verified its receipt.
// No Twitch, Polar, Valkey or other external connections. No consumers run.
import assert from 'node:assert/strict';
import { networkInterfaces } from 'node:os';
import { randomBytes } from 'node:crypto';
import { mkdtemp } from 'node:fs/promises';
import { claimReplayAuthority, createAppConsumer, createRouteDispatcher, loadDimabotRuntime } from './maintenance/app-replay.mjs';
import { once } from 'node:events';
import mongoose from 'mongoose';
import { createHelixTransactionsProvider, reconcileExtensionTransactions } from './maintenance/extension-reconcile.mjs';
import { handoffStatus } from './maintenance/reconciliation.mjs';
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
  SECRET_KEY: secret(), DOMAIN_EVENTS_WAKEUPS_ENABLED: 'true',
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
  data: {
    id: 'lab-order', customer_id: 'lab-customer', status: 'paid', paid: true,
    created_at: timestamp, modified_at: null, subtotal_amount: 500, discount_amount: 0,
    net_amount: 500, tax_amount: 0, total_amount: 500, applied_balance_amount: 0, due_amount: 0,
    refunded_amount: 0, refunded_tax_amount: 0, currency: 'usd', billing_reason: 'purchase',
    billing_name: null, billing_address: null, invoice_number: 'test', is_invoice_generated: false,
    product_id: null, discount_id: null, subscription_id: null, checkout_id: null, metadata: {},
    platform_fee_amount: 0, platform_fee_currency: null, user_id: 'lab', product: null,
    discount: null, subscription: null, items: [], description: 'fixture',
    customer: { id: 'lab-customer', created_at: timestamp, modified_at: null, metadata: {},
      external_id: null, email: 'lab@example.test', email_verified: false, name: null,
      billing_address: null, tax_id: null, organization_id: 'lab', deleted_at: null, avatar_url: '' },
  },
});
assert.equal((await post(base + '/polar/webhook', polar, {
  'webhook-id': 'lab-paid', 'webhook-timestamp': String(seconds),
  'webhook-signature': polarSignature(polarSecret, 'lab-paid', seconds, polar),
})).status, 202);
const revocation = JSON.stringify({ subscription: { id: 's1', type: 'channel.chat.message', version: '1',
  status: 'authorization_revoked', condition: { broadcaster_user_id: '42' } } });
assert.equal((await post(base + '/eventsub', revocation, {
  'twitch-eventsub-message-id': 'lab-revoke', 'twitch-eventsub-message-timestamp': timestamp,
  'twitch-eventsub-message-type': 'revocation',
  'twitch-eventsub-message-signature': twitchSignature(twitchSecret, 'lab-revoke', timestamp, revocation),
})).status, 204);
assert(!latch.latched);
await new Promise(resolve => gateway.close(resolve));
await counters.close();
await spool.close();

// Restart with only the spool. Replay twice as if interrupted between the
// application commit and the durable move from pending to replayed.
const chosen = { uri: 'mongodb://127.0.0.1:27017/saas_ops_receipts_test', authority: 'local',
  expectHost: '127.0.0.1:27017', dbName: 'saas_ops_receipts_test' };
const { connect, dimafxApp, deps, mongoose: runtimeMongo } = await loadDimabotRuntime({ dimabotDir: '/app' });
assert.equal(runtimeMongo, mongoose);
assert.equal(process.env.DOMAIN_EVENTS_WAKEUPS_ENABLED, 'false');
const { DomainEventSchema: Journal } = await import('./dist/schemas/domain_event.schema.js');
const { UserExtensionInventorySchema: Wallet } = await import('./dist/schemas/user_extension_inventory.schema.js');
const { ExtensionWalletTransactionSchema: Ledger, DimafxTransactionClaimSchema: Claim } =
  await import('./dist/schemas/extension_wallet_transaction.schema.js');
// Recreate the restored unique definitions explicitly. Replay must never create indexes.
await assert.rejects(connect(chosen), /journal indexes/);
assert.equal(mongoose.connection.readyState, 0);
await mongoose.connect(chosen.uri);
await Journal.createIndexes();
await Wallet.createCollection();
await mongoose.disconnect();
await assert.rejects(connect(chosen), /unique wallet index/);
await mongoose.connect(chosen.uri);
for (const model of [Wallet, Ledger, Claim]) await model.createIndexes();
await mongoose.disconnect();
const target = await connect(chosen);
await claimReplayAuthority({ dir, authority: chosen.authority, host: target.host, db: target.db });
await assert.rejects(claimReplayAuthority({ dir, authority: 'remote', host: target.host, db: target.db }));
const { ChannelExtensionItemSchema: Item } = await import('./dist/schemas/channel_extension_item.schema.js');
const activeItem = new mongoose.Types.ObjectId();
await Item.collection.insertOne({ _id: activeItem, channelID: '42', isEnabled: true, deletedAt: null,
  category: 'tts', tts: { mode: 'fixed' }, bitsPrice: 5, sku: 'bits5' });
const dispatcher = await createRouteDispatcher({ handler: dimafxApp, serviceToken: dimafxServiceToken });
// A real enabled item with no connected player follows the route's normal
// make-good path. This test never synthesizes speech or connects a player.
for (const duplicate of [false, true]) {
  const { status, body } = await dispatcher.postPurchase({ channelID: '42', itemID: String(activeItem),
    body: Buffer.from(JSON.stringify({ action: 'save', identityShared: true,
      bitsTransaction: { ...bitsTransaction, transactionID: 'lab-active', userID: '79' } })) });
  assert.equal(status, 200);
  assert.equal(Boolean(body.data.duplicate), duplicate);
  assert.equal(body.data.madeGood.credits, 5);
}
assert.equal((await Wallet.findOne({ channelID: '42', userID: '79' })).balance, 5);
const app = createAppConsumer({ ...deps, dimafx: dispatcher });
const replay = await Spool.open({ ...config, role: 'replayer' });
const committed = new Set();
const consumer = {
  async apply(e) {
    const result = await app.apply(e);
    if (e.kind === 'revocation') {
      assert.deepEqual(result, { outcome: 'unresolved', reason: 'revocation' });
      return result;
    }
    assert(['applied', 'duplicate'].includes(result));
    if (!committed.has(e.seq)) {
      assert.equal(result, 'applied');
      committed.add(e.seq);
      throw new Error('simulated interruption after commit');
    }
    assert.equal(result, 'duplicate');
    return result;
  },
};
for (let i = 0; i <= 3; i++) {
  const summary = await replaySpool({ spool: replay, consumer, verify: { twitchSecret, polarSecret } });
  assert.equal(summary.remaining, 4 - i);
  assert.equal(summary.stopped?.reason, i < 3 ? 'consumer' : undefined);
  assert.equal(committed.size, Math.min(3, i + 1));
}
assert.deepEqual((await replay.list()).map(row => row.envelope.kind), ['revocation']);
assert.equal(await Journal.countDocuments(), 2);
assert.equal(await Claim.countDocuments({ _id: 'lab-tx' }), 1);
assert.equal(await Ledger.countDocuments({ twitchTransactionID: 'lab-tx' }), 1);
assert.equal((await Wallet.findOne({ channelID: '42', userID: '77' })).balance, 5);
// The other buyer closed Twitch before the EBS could verify a receipt.
// Only the synthetic provider reports this transaction. Reconcile twice to
// exercise an interruption after the wallet commit and before handoff.
const window = { from: new Date(Date.now() - 60000).toISOString(), to: new Date().toISOString() };
const providerTransaction = {
  id: 'lab-gap', broadcaster_id: '42', user_id: '78', timestamp, product_type: 'BITS_IN_EXTENSION',
  product_data: { sku: 'bits5', inDevelopment: false, cost: { type: 'bits', amount: 5 } },
};
const status = () => handoffStatus({ spool: replay, window });
assert.equal((await status()).clean, false);
for (const outcome of ['applied', 'duplicate']) {
  const report = await reconcileExtensionTransactions({
    spool: replay, mode: 'apply', listPage: createHelixTransactionsProvider({ clientId: 'fixture', getToken: async () => 'fixture',
      fetchImpl: async () => Response.json({ data: [providerTransaction], pagination: {} }) }),
    postPurchase: dispatcher.postPurchase, ...window, now: Date.now() + 20 * 60000,
  });
  assert.equal(report.clean, true);
  assert.equal(report.counts[outcome], 1);
}
assert.equal(await Claim.countDocuments({ _id: 'lab-gap' }), 1);
assert.equal(await Ledger.countDocuments({ twitchTransactionID: 'lab-gap' }), 1);
assert.equal((await Wallet.findOne({ channelID: '42', userID: '78' })).balance, 5);
assert.equal((await status()).clean, false);
assert((await status()).blockers.some(b => b.reason === 'revocation'));
await replay.close();
await dispatcher.close();
await mongoose.disconnect();
console.log('EBS fallback, panel exit before and after confirmation, two journal events, three single credits, held revocation and duplicate replay passed');
process.exit(0);
