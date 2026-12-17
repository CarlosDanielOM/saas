import assert from 'node:assert/strict';
import { after, test, mock } from 'node:test';
import express from 'express';
import mongoose, { Types } from 'mongoose';
import type { AddressInfo } from 'node:net';

// Run only against an explicitly supplied, disposable saas-ops database.
const uri = process.env.DIMAFX_TEST_MONGO_URI;
if (uri !== 'mongodb://mongo:27017/saas_ops_dimafx_money') throw new Error('DIMAFX_TEST_MONGO_URI must identify disposable saas-ops Mongo');
process.env.DIMAFX_SERVICE_TOKEN = 'fixture-service-token';
process.env.SECRET_KEY = 'fixture-secret';
let connected = true;
let captions = true;
let namesAvailable = true;
let requester = '';
let decisionMode: number | 'refusal' = 0;
let providerCalls = 0;
let synthesisGate: Promise<void> | undefined;
let synthesisStarted = false;
let autoAck: string | undefined = 'completed';
const emissions: { channelID: string; event: string; body: { triggerID: string; durationMs?: number } }[] = [];
let handler: typeof import('../../handlers/dimafx_queue.handler.js').dimafxQueueHandler;
mock.module('../websocket.js', { namedExports: { getIO: () => ({ of: (namespace: string) => ({ sockets: new Map(connected ? [['socket', {
  connected: true, data: { dimafxReady: true, dimafxCaptions: captions }, emit: (event: string, body: { triggerID: string }) => {
    const channelID = namespace.split('/').at(-1)!;
    emissions.push({ channelID, event, body });
    if (event === 'dimafx-play' && autoAck !== 'none') void handler.handleTriggerEnded(channelID, body.triggerID, autoAck);
  },
}]] : []) }) }) } });
mock.module('../../functions/users/get_user_by_id.users.js', { namedExports: { getTwitchUserById: async () => namesAvailable ? { error: false, data: { display_name: 'Viewer Name', login: 'viewername' } } : null } });
mock.module('./media_library.service.js', { namedExports: { buildMediaPlaybackUrl: (id: unknown) => `https://fixture.invalid/media/${id}` } });
mock.module('../../utils/thumbnail_generator.js', { namedExports: { scheduleThumbnailGeneration: () => {} } });
mock.module('../../middleware/auth.middleware.js', { namedExports: { authMiddleware: (req: express.Request & { user?: object }, _res: express.Response, next: express.NextFunction) => { req.user = { id: requester || req.params.channelID }; next(); } } });
mock.module('../../middleware/admin.middleware.js', { namedExports: { hasGlobalChannelOwnerAccess: async () => false } });
mock.module('./tts/kokoro_tts.service.js', { namedExports: { kokoroTtsService: { synthesize: async () => { synthesisStarted = true; if (synthesisGate) await synthesisGate; return { error: false, outputPath: '/tmp/dimafx-fixture-nonexistent.mp3', publicPath: 'https://fixture.invalid/speech', mimeType: 'audio/mpeg' }; } } } });
mock.module('../../utils/tts/tts_playback_timeout.util.js', { namedExports: { getAudioFileDurationMs: async () => 50 } });
const { ChannelModerationSettingsSchema: Rules } = await import('../../schemas/channel_moderation_settings.schema.js');
const { dimafxQueueHandler } = await import('../../handlers/dimafx_queue.handler.js');
handler = dimafxQueueHandler;
const { dimafxRoute, recoverDimafxPurchases } = await import('../routes/dimafx.route.js');
const { ChannelExtensionItemSchema: Items } = await import('../../schemas/channel_extension_item.schema.js');
const { UserExtensionInventorySchema: Wallets } = await import('../../schemas/user_extension_inventory.schema.js');
const { ExtensionWalletTransactionSchema: Ledgers, DimafxTransactionClaimSchema: Claims } = await import('../../schemas/extension_wallet_transaction.schema.js');
const { DimafxPlaybackSchema: Jobs, DimafxQueueGateSchema: Gates, DimafxFreePaceSchema: Pace } = await import('../../schemas/dimafx_playback.schema.js');
const { MediaAssetSchema: Assets } = await import('../../schemas/media_asset.schema.js');
const { refundDeletedDimafxItem } = await import('./dimafx-deletion.service.js');
const { deleteChannelDimafxData } = await import('../../utils/dimafx_data.js');
const { DimafxCooldownStateSchema: Timers, DimafxCooldownSettingsSchema: CooldownSettings } = await import('../../schemas/dimafx_cooldown.schema.js');
await mongoose.connect(uri, { dbName: 'saas_ops_dimafx_money' });
// Reproduce the actual production legacy NON-UNIQUE transaction index.
await Promise.all([Ledgers.init(), Claims.init(), Jobs.init(), Gates.init(), Wallets.init(), Pace.init(), Items.init(), Timers.init(), CooldownSettings.init()]);
assert.equal((await Ledgers.collection.indexes()).find(index => index.name === 'twitchTransactionID_1')?.unique, undefined);
const app = express(); app.use(express.json()); app.use('/extensions/dimafx', dimafxRoute);
const server = app.listen(0, '127.0.0.1');
await new Promise<void>(resolve => server.once('listening', resolve));
const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}/extensions/dimafx`;
process.env.OPENROUTER_API_KEY = 'fixture-decisions-key';
const nativeFetch = globalThis.fetch;
globalThis.fetch = async (url, init) => {
  if (String(url) !== 'https://openrouter.ai/api/alpha/decisions') return nativeFetch(url, init);
  providerCalls++;
  const request = JSON.parse(String(init?.body));
  assert.deepEqual(request.provider, { data_collection: 'deny' });
  assert.equal(request.model, 'openai/gpt-6-luna-decisions');
  if (typeof decisionMode === 'number' && decisionMode > 1) return new Response('{}', { status: decisionMode });
  return new Response(JSON.stringify({ id: 'decision-fixture', model: 'openai/gpt-6-luna-decisions-20261006',
    answers: { violation: decisionMode === 'refusal' ? { type: 'refusal' } : { type: 'noul', noul: decisionMode } },
  }), { status: 200 });
};
const wait = async (condition: () => unknown | Promise<unknown>, label = 'condition') => {
  const until = Date.now() + 6000;
  while (!await condition()) { assert.ok(Date.now() < until, label); await new Promise(resolve => setTimeout(resolve, 10)); }
};
let serial = 0;
async function fixture(price = 5) {
  connected = true; captions = true; namesAvailable = true; requester = ''; decisionMode = 0; autoAck = 'completed';
  const channelID = `money-${++serial}`;
  const assetID = new Types.ObjectId();
  await Assets.collection.insertOne({ _id: assetID, s3Key: String(assetID), mimeType: 'video/mp4', deletedAt: null });
  const item = await Items.create({ channelID, channelName: 'fixture', createdByUserID: channelID, assetID, name: 'Fixture', category: 'video', mediaType: 'video', durationMs: 50, bitsPrice: price, sku: price ? 'bits5' : 'free' });
  const wallet = await Wallets.create({ channelID, userID: 'buyer', balance: 100 });
  const post = async (body: object, route = 'purchase', itemID = String(item._id)) => {
    const response = await fetch(`${base}/internal/channels/${channelID}/items/${itemID}/${route}`, { method: 'POST', headers: { 'content-type': 'application/json', 'x-dimafx-service-token': 'fixture-service-token' }, body: JSON.stringify(body) });
    return { status: response.status, body: await response.json() };
  };
  const bits = (transactionID: string, extra = {}) => ({ userID: 'buyer', opaqueUserID: 'Ubuyer', identityShared: true, action: 'use_now',
    bitsTransaction: { verifiedChannelID: channelID, transactionID, userID: 'buyer', sku: 'bits5', amount: 5, time: new Date().toISOString(), inDevelopment: false }, ...extra });
  const balance = async () => (await Wallets.findById(wallet._id).lean())!.balance;
  const drained = () => wait(async () => !await Jobs.exists({ channelID, state: { $nin: ['completed', 'refunded', 'removed_by_broadcaster'] } }), 'queue drained');
  return { channelID, item, wallet, post, bits, balance, drained };
}
after(async () => {
  connected = false;
  await wait(() => (handler as unknown as { processingChannels: Set<string> }).processingChannels.size === 0, 'queue stopped');
  await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));
  globalThis.fetch = nativeFetch;
  await mongoose.connection.dropDatabase(); await mongoose.disconnect();
});

test('concurrent first deliveries claim a Twitch transaction exactly once despite the non-unique legacy index', async () => {
  const f = await fixture();
  const responses = await Promise.all(Array.from({ length: 20 }, () => f.post(f.bits('concurrent'))));
  assert.ok(responses.every(result => [200, 503].includes(result.status)), JSON.stringify(responses));
  await f.drained();
  assert.equal(await Claims.countDocuments({ _id: 'concurrent' }), 1);
  assert.equal(await Ledgers.countDocuments({ twitchTransactionID: 'concurrent' }), 1);
  assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 1);
  const resumed = await f.post(f.bits('concurrent', { sku: 'tampered', transactionID: 'tampered' }));
  assert.equal(resumed.status, 200); assert.equal(resumed.body.data.duplicate, true);
  assert.equal(await f.balance(), 100);
});
test('Bits plays and saves return one viewer deadline across retry and shared identity reload', async () => {
  const init = async (channelID: string, userID: string) => {
    const response = await fetch(`${base}/internal/channels/${channelID}/viewers/${userID}/init`, {
      method: 'POST', headers: { 'x-dimafx-service-token': 'fixture-service-token' },
    });
    assert.equal(response.status, 200);
    return response.json();
  };
  for (const action of ['use_now', 'save']) {
    const f = await fixture();
    const id = 'deadline-' + action;
    const body = f.bits(id, { action });
    if (action === 'save') {
      body.bitsTransaction.amount = 0;
      body.bitsTransaction.inDevelopment = true;
    }
    const first = await f.post(body);
    assert.equal(first.status, 200);
    const [pause] = first.body.meta.cooldowns;
    assert.equal(pause.scope, 'viewer');
    assert.equal(pause.durationMs, 10000);
    assert.ok(pause.remainingMs > 0 && pause.remainingMs <= 10000);
    await f.drained();
    assert.equal((await init(f.channelID, 'other')).meta, undefined);
    const match = { twitchTransactionID: id };
    await Ledgers.collection.updateOne(match, { $set: { createdAt: new Date(Date.now() - 6000) } });
    const resume = await f.post(body);
    assert.equal(resume.body.data.duplicate, true);
    const left = resume.body.meta.cooldowns[0].remainingMs;
    assert.ok(left > 0 && left <= 4000);
    const afterReload = (await init(f.channelID, 'buyer')).meta.cooldowns[0];
    assert.ok(afterReload.remainingMs > 0 && afterReload.remainingMs <= left);
    await Ledgers.collection.updateOne(match, { $set: { createdAt: new Date(Date.now() - 11000) } });
    assert.equal((await f.post(body)).body.meta, undefined);
    assert.equal((await init(f.channelID, 'buyer')).meta, undefined);
    assert.equal(await f.balance(), 100);
    assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), action === 'save' ? 0 : 1);
  }
});
test('price changes, deleted/disabled items, wrong SKU, unavailable save and offline overlay make good paid receipts', async () => {
  for (const reason of ['price', 'deleted', 'disabled', 'sku', 'save', 'offline', 'invalid-id']) {
    const f = await fixture();
    if (reason === 'price') await Items.updateOne({ _id: f.item._id }, { $set: { bitsPrice: 10 } });
    if (reason === 'deleted') await Items.updateOne({ _id: f.item._id }, { $set: { deletedAt: new Date() } });
    if (reason === 'disabled') await Items.updateOne({ _id: f.item._id }, { $set: { isEnabled: false } });
    if (reason === 'offline') connected = false;
    const body = f.bits(`unavailable-${reason}`, reason === 'save' ? { action: 'save', identityShared: false, userID: undefined } : { userID: undefined, identityShared: false });
    if (reason === 'sku') body.bitsTransaction.sku = 'bits10';
    const result = await f.post(body, 'purchase', reason === 'invalid-id' ? 'invalid' : undefined);
    assert.equal(result.status, 200, JSON.stringify(result)); assert.equal(result.body.data.madeGood.credits, 5);
    assert.equal(result.body.meta, undefined);
    assert.equal(result.body.data.inventory.userID, 'buyer'); assert.equal(await f.balance(), 105);
    assert.equal((await f.post(body)).status, 200); assert.equal(await f.balance(), 105);
    assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 0);
  }
});
test('free route cannot consume a paid SKU or bypass receipts; server IDs and atomic free pacing limit concurrent plays', async () => {
  const paid = await fixture();
  assert.equal((await paid.post({ userID: 'buyer', opaqueUserID: 'Ubuyer', sku: 'bits5', transactionID: 'forged' })).status, 400);
  const f = await fixture(0);
  assert.equal((await f.post({ userID: 'buyer', opaqueUserID: 'Ubuyer', sku: 'bits5' })).status, 400);
  const results = await Promise.all(Array.from({ length: 12 }, () => f.post({ userID: 'buyer', opaqueUserID: 'Ubuyer', sku: 'free', transactionID: 'client-controlled' })));
  assert.equal(results.filter(result => result.status === 200).length, 1);
  assert.equal(results.filter(result => result.status === 429).length, 11);
  const success = results.find(result => result.status === 200)!;
  assert.match(success.body.data.triggerID, /^free-/); assert.notEqual(success.body.data.triggerID, 'client-controlled');
  assert.equal(await Ledgers.countDocuments({ channelID: f.channelID }), 0);
  await f.drained();
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 20, purchasePriceBits: 0, source: 'bits_purchase', acquiredAt: new Date() } } });
  await Pace.deleteMany({ channelID: f.channelID });
  assert.equal((await f.post({ userID: 'buyer', opaqueUserID: 'Ubuyer', sku: 'free', action: 'save' })).status, 429);
});
test('player-reported failure makes good once; legacy acknowledgements still succeed', async () => {
  const f = await fixture(); autoAck = 'failed';
  assert.equal((await f.post(f.bits('player-failure'))).status, 200);
  await f.drained(); assert.equal(await f.balance(), 105);
  const reload = await fetch(`${base}/internal/channels/${f.channelID}/viewers/buyer/init`, {
    method: 'POST', headers: { 'x-dimafx-service-token': 'fixture-service-token' },
  });
  assert.equal(reload.status, 200);
  assert.equal((await reload.json()).meta, undefined);
  const duplicate = await f.post(f.bits('player-failure'));
  assert.equal(duplicate.body.meta, undefined);
  assert.equal(duplicate.status, 200); assert.equal(duplicate.body.data.madeGood.credits, 5); assert.equal(await f.balance(), 105);
  autoAck = undefined;
  assert.equal((await f.post(f.bits('legacy-success'))).status, 200);
  await f.drained(); assert.equal(await f.balance(), 105);
  assert.equal((await Jobs.findOne({ channelID: f.channelID, state: 'completed' }).lean())?.state, 'completed');
});
test('no acknowledgement is uncertain: stop the timed-out job and make good, then advance', async () => {
  const f = await fixture(); autoAck = 'none';
  const patch = mock.method(handler as unknown as { deadlineFor: () => number }, 'deadlineFor', () => 35);
  try {
    const first = await f.post(f.bits('timeout-one')); const second = await f.post(f.bits('timeout-two'));
    assert.equal(first.status, 200); assert.equal(second.status, 200);
    await f.drained(); assert.equal(await f.balance(), 110);
    const events = emissions.filter(event => event.channelID === f.channelID);
    assert.ok(events.findIndex(event => event.event === 'dimafx-stop') < events.findIndex(event => event.event === 'dimafx-play' && event.body.triggerID === second.body.data.triggerID));
    assert.equal(events[0].body.durationMs, 50);
  } finally { patch.mock.restore(); }
});
test('atomic queue admission never exceeds 25 parallel reservations', async () => {
  const f = await fixture(); autoAck = 'none';
  const processing = mock.method(handler, 'processNext', async () => {});
  try {
    const results = await Promise.all(Array.from({ length: 40 }, (_, i) => handler.enqueue({ channelID: f.channelID, triggerID: `capacity-${i}`, item: f.item.toObject(), asset: { _id: f.item.assetID, mimeType: 'video/mp4' } as never, source: 'test' })));
    assert.equal(results.filter(result => result.ok).length, 25);
    assert.equal((await Gates.findById(f.channelID).lean())?.slots.length, 25);
    assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 25);
  } finally { processing.mock.restore(); await Jobs.updateMany({ channelID: f.channelID }, { $set: { state: 'completed' } }); }
});
test('credit debit survives crash before enqueue, and persisted-then-thrown enqueue never restores a playable spend', async () => {
  for (const persistFirst of [false, true]) {
    const f = await fixture();
    const original = handler.enqueue.bind(handler);
    const injection = mock.method(handler, 'enqueue', async (input: import('../../handlers/dimafx_queue.handler.js').DimafxEnqueueInput) => { if (persistFirst) await original(input); throw new Error('simulated process interruption'); });
    try { assert.equal((await f.post({ userID: 'buyer', action: 'use_now' }, 'use-credit')).status, 500); }
    finally { injection.mock.restore(); }
    assert.equal(await f.balance(), 95);
    const ledger = await Ledgers.findOne({ channelID: f.channelID, type: 'credit_purchase' }).lean(); assert.ok(ledger);
    await Ledgers.updateOne({ _id: ledger._id }, { $set: { updatedAt: new Date(Date.now() - 31_000) } }, { timestamps: false });
    await recoverDimafxPurchases(f.channelID); await f.drained();
    assert.equal(await f.balance(), 95); assert.equal(await Jobs.countDocuments({ _id: `spend-${ledger._id}` }), 1);
  }
});
test('saved debit survives interruption; definite admission failure restores exactly one copy', async () => {
  const f = await fixture();
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 2, purchasePriceBits: 5, acquiredAt: new Date(), source: 'bits_purchase' } } });
  const injection = mock.method(handler, 'enqueue', async () => { throw new Error('simulated interruption'); });
  try { assert.equal((await f.post({ userID: 'buyer' }, 'redeem')).status, 500); } finally { injection.mock.restore(); }
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.items[0].quantity, 1);
  const ledger = await Ledgers.findOne({ channelID: f.channelID, type: 'redeem_saved' }).lean(); assert.ok(ledger);
  await Ledgers.updateOne({ _id: ledger._id }, { $set: { updatedAt: new Date(Date.now() - 31_000) } }, { timestamps: false });
  await recoverDimafxPurchases(f.channelID); await f.drained();
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.items[0].quantity, 1);
  const reject = mock.method(handler, 'enqueue', async () => ({ ok: false as const, status: 429, message: 'full' }));
  try { assert.equal((await f.post({ userID: 'buyer' }, 'redeem')).status, 200); } finally { reject.mock.restore(); }
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.items[0].quantity, 1);
  await recoverDimafxPurchases(f.channelID);
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.items[0].quantity, 1);
});
test('claim-only crash recovers its immutable ledger; claim and admission data are deleted with channel data', async () => {
  const f = await fixture();
  const ledgerID = new Types.ObjectId();
  await Claims.create({ _id: 'claim-only', channelID: f.channelID, userID: 'buyer', materialized: false, ledger: {
    _id: ledgerID, platform: 'twitch', userID: 'buyer', channelID: f.channelID, type: 'bits_purchase', amountBits: 5,
    balanceDelta: 0, channelExtensionItemID: f.item._id, twitchTransactionID: 'claim-only', sku: 'bits5', metadata: { fulfillment: 'pending', action: 'use_now', identityShared: true },
  } });
  assert.equal((await f.post(f.bits('claim-only'))).status, 200); await f.drained();
  assert.equal(await Ledgers.countDocuments({ _id: ledgerID }), 1);
  await deleteChannelDimafxData(f.channelID);
  assert.equal(await Claims.countDocuments({ channelID: f.channelID }), 0); assert.equal(await Gates.countDocuments({ _id: f.channelID }), 0);
});
test('delete refunds resume after audit interruption and do not overwrite concurrent wallet changes', async () => {
  const f = await fixture();
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 3, purchasePriceBits: 5, source: 'bits_purchase', acquiredAt: new Date() } } });
  await Items.updateOne({ _id: f.item._id }, { $set: { deletedAt: new Date(), isEnabled: false, refundSavedPending: true } });
  const original = Ledgers.updateOne.bind(Ledgers);
  const callOriginal = original as unknown as (...args: unknown[]) => ReturnType<typeof Ledgers.updateOne>;
  const fail = mock.method(Ledgers, 'updateOne', (filter: unknown, update: unknown, options?: unknown) => {
    if ((update as { $setOnInsert?: { metadata?: { reason?: string } } }).$setOnInsert?.metadata?.reason === 'channel_extension_item_deleted') throw new Error('audit interrupted');
    return callOriginal(filter, update, options);
  });
  try { await assert.rejects(refundDeletedDimafxItem(f.channelID, String(f.item._id)), /audit interrupted/); } finally { fail.mock.restore(); }
  assert.equal(await f.balance(), 115);
  await Wallets.updateOne({ _id: f.wallet._id }, { $inc: { balance: 7 } });
  await refundDeletedDimafxItem(f.channelID, String(f.item._id));
  await refundDeletedDimafxItem(f.channelID, String(f.item._id));
  assert.equal(await f.balance(), 122);
  assert.equal(await Ledgers.countDocuments({ channelID: f.channelID, type: 'refund_credit' }), 1);
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.dimafxDeletionRefunds.length, 0);
});

async function customFixture() {
  const f = await fixture();
  await Items.updateOne({ _id: f.item._id }, { $set: { category: 'tts', mediaType: 'audio', assetID: null, tts: { mode: 'custom', text: '', voice: 'fixture-voice', language: 'en' } } });
  return f;
}

test('TTS pre-check and post-payment share one cached decision; allowed viewer jobs persist attribution and moderation', async () => {
  const f = await customFixture();
  const before = providerCalls;
  const check = await f.post({ userID: 'buyer', ttsText: 'Hello everyone' }, 'tts-check');
  assert.equal(check.status, 200); assert.equal(check.body.data.allowed, true); assert.equal(await f.balance(), 100);
  autoAck = 'none';
  const result = await f.post(f.bits('moderated-allowed', { ttsText: 'Hello everyone' }));
  assert.equal(result.status, 200);
  await wait(() => emissions.some(event => event.channelID === f.channelID && event.event === 'dimafx-play'));
  const queue = await handler.snapshot(f.channelID);
  assert.equal(queue.playing?.viewerName, 'Viewer Name'); assert.equal(queue.playing?.text, 'Hello everyone');
  await handler.handleTriggerEnded(f.channelID, result.body.data.triggerID); await f.drained();
  assert.equal(providerCalls - before, 1);
  const job = await Jobs.findOne({ channelID: f.channelID }).lean(); assert.ok(job);
  assert.equal(job.payload.viewer?.name, 'Viewer Name'); assert.equal(job.payload.viewer?.text, 'Hello everyone');
  assert.equal(job.payload.moderation?.model, 'openai/gpt-6-luna-decisions-20261006');
  const ledger = await Ledgers.findOne({ channelID: f.channelID, type: 'bits_purchase' }).lean();
  assert.equal((ledger?.metadata.moderation as { score: number }).score, 0);
});
test('blocked, refusal and unavailable decisions fail closed; credits never debit and paid receipts are made good', async () => {
  for (const mode of [0.5, 'refusal', 400, 402, 429, 500, 524, 529] as const) {
    const f = await customFixture(); decisionMode = mode;
    const text = `Blocked fixture ${mode}`;
    const before = providerCalls;
    const check = await f.post({ userID: 'buyer', ttsText: text }, 'tts-check');
    assert.equal(check.status, 200); assert.equal(check.body.data.allowed, false);
    assert.equal(check.body.data.reason, mode === 0.5 ? 'blocked' : 'unavailable');
    const credit = await f.post({ userID: 'buyer', ttsText: text }, 'use-credit');
    assert.equal(credit.status, 200); assert.equal(credit.body.data.blocked, true); assert.equal(await f.balance(), 100);
    const result = await f.post(f.bits(`moderated-${mode}`, { ttsText: text }));
    assert.equal(result.status, 200); assert.equal(result.body.data.blocked, true); assert.equal(result.body.data.madeGood.credits, 5);
    assert.equal(await f.balance(), 105); assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 0);
    assert.equal(providerCalls - before, mode === 0.5 ? 1 : 3);
    assert.equal((await f.post(f.bits(`moderated-${mode}`, { ttsText: text }))).body.data.blocked, true);
  }
});
test('TTS pre-check requires shared identity and enforces ten checks per minute', async () => {
  const f = await customFixture();
  assert.equal((await f.post({ ttsText: 'Hi' }, 'tts-check')).status, 403);
  const results = await Promise.all(Array.from({ length: 12 }, () => f.post({ userID: 'buyer', ttsText: 'Hi' }, 'tts-check')));
  assert.equal(results.filter(result => result.status === 200).length, 10);
  assert.equal(results.filter(result => result.status === 429).length, 2);
  for (const result of results.filter(r => r.status === 429)) {
    const limit = result.body.meta.cooldowns[0];
    assert.equal(limit.scope, 'tts');
    assert.equal(limit.durationMs, 60000);
    assert.ok(limit.remainingMs > 0 && limit.remainingMs <= 60000);
  }
});
test('viewer text never reaches a legacy player or plays without a resolvable username', async () => {
  for (const reason of ['legacy', 'no-name']) {
    const f = await customFixture();
    if (reason === 'legacy') captions = false; else namesAvailable = false;
    const result = await f.post(f.bits(`attribution-${reason}`, { ttsText: 'Hi there' }));
    assert.equal(result.status, 200); assert.equal(result.body.data.madeGood.credits, 5);
    assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 0);
  }
});
test('broadcaster queue APIs expose attribution, enforce permissions, clear only queued entries and skip with no make-good', async () => {
  const f = await fixture(); autoAck = 'none';
  const first = await f.post(f.bits('remove-one')); const second = await f.post(f.bits('remove-two')); const third = await f.post(f.bits('remove-three')); const fourth = await f.post(f.bits('remove-four'));
  const manage = async (path: string, body?: object) => {
    const response = await fetch(`${base}/${f.channelID}/queue${path}`, { method: body ? 'POST' : 'GET', headers: { 'content-type': 'application/json' }, ...(body ? { body: JSON.stringify(body) } : {}) });
    return { status: response.status, body: await response.json() };
  };
  await wait(() => emissions.some(event => event.channelID === f.channelID && event.event === 'dimafx-play'));
  const state = await manage(''); assert.equal(state.body.data.playing.id, first.body.data.triggerID); assert.equal(state.body.data.queued.length, 3);
  assert.deepEqual(Object.keys(state.body.data.playing).sort(), ['category', 'createdAt', 'id', 'itemID', 'itemName', 'source', 'text', 'viewerName'].sort());
  requester = 'intruder';
  for (const [path, body] of [['', undefined], ['/skip', {}], ['/clear', {}]] as const) assert.equal((await manage(path, body)).status, 403);
  requester = '';
  const specific = await manage('/skip', { id: second.body.data.triggerID }); assert.equal(specific.body.data.skipped, second.body.data.triggerID);
  const cleared = await manage('/clear', {}); assert.equal(cleared.body.data.removed, 2);
  assert.equal((await Jobs.findById(first.body.data.triggerID).lean())?.state, 'playing');
  const skipped = await manage('/skip', {}); assert.equal(skipped.body.data.skipped, first.body.data.triggerID);
  await f.drained();
  assert.equal(await f.balance(), 100);
  for (const id of [first.body.data.triggerID, second.body.data.triggerID, third.body.data.triggerID, fourth.body.data.triggerID]) assert.equal((await Jobs.findById(id).lean())?.state, 'removed_by_broadcaster');
  assert.ok(emissions.some(event => event.channelID === f.channelID && event.event === 'dimafx-stop'));
  assert.equal((await f.post(f.bits('remove-one'))).body.data.madeGood, undefined);
});

test('a persisted queue reservation survives interruption before job insertion', async () => {
  const f = await fixture();
  const persistence = mock.method(handler as unknown as { persistReservation: (...args: unknown[]) => Promise<void> }, 'persistReservation', async () => { throw new Error('job insertion interrupted'); });
  try { assert.equal((await f.post({ userID: 'buyer', action: 'use_now' }, 'use-credit')).status, 500); } finally { persistence.mock.restore(); }
  assert.equal(await f.balance(), 95);
  assert.equal((await Gates.findById(f.channelID).lean())?.slots.length, 1);
  assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 0);
  const ledger = await Ledgers.findOne({ channelID: f.channelID, type: 'credit_purchase' }).lean(); assert.ok(ledger);
  await Ledgers.updateOne({ _id: ledger._id }, { $set: { updatedAt: new Date(Date.now() - 31_000) } }, { timestamps: false });
  await recoverDimafxPurchases(f.channelID); await handler.resumeIfIdle(f.channelID); await f.drained();
  assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 1); assert.equal(await f.balance(), 95);
});
test('interrupted compensation remains a terminal refund decision and never queues the refunded spend', async () => {
  const f = await fixture();
  const enqueue = mock.method(handler, 'enqueue', async () => ({ ok: false as const, status: 429, message: 'full' }));
  const original = Ledgers.updateOne.bind(Ledgers) as unknown as (...args: unknown[]) => ReturnType<typeof Ledgers.updateOne>;
  const finalize = mock.method(Ledgers, 'updateOne', (filter: unknown, update: unknown, options?: unknown) => {
    if ((update as { $set?: Record<string, string> }).$set?.['metadata.fulfillment'] === 'refunded') throw new Error('refund finalization interrupted');
    return original(filter, update, options);
  });
  try { assert.equal((await f.post({ userID: 'buyer', action: 'use_now' }, 'use-credit')).status, 500); }
  finally { enqueue.mock.restore(); finalize.mock.restore(); }
  assert.equal(await f.balance(), 100);
  const ledger = await Ledgers.findOne({ channelID: f.channelID, type: 'credit_purchase' }).lean(); assert.ok(ledger); assert.equal(ledger.metadata.fulfillment, 'refund_pending');
  await Ledgers.updateOne({ _id: ledger._id }, { $set: { updatedAt: new Date(Date.now() - 31_000) } }, { timestamps: false });
  const noEnqueue = mock.method(handler, 'enqueue', async () => { throw new Error('must not enqueue compensated spend'); });
  try { await recoverDimafxPurchases(f.channelID); } finally { noEnqueue.mock.restore(); }
  assert.equal(await f.balance(), 100); assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 0);
  assert.equal((await Ledgers.findById(ledger._id).lean())?.metadata.fulfillment, 'refunded');
});

test('skip during synthesis advances immediately and the late speech result can never be dispatched', async () => {
  const f = await customFixture(); autoAck = 'none'; synthesisStarted = false;
  let release!: () => void;
  synthesisGate = new Promise<void>(resolve => { release = resolve; });
  try {
    const custom = await f.post(f.bits('skip-synthesis', { ttsText: 'Hello queued speech' }));
    await wait(() => synthesisStarted, 'synthesis started');
    const mediaItem = await Items.create({ channelID: f.channelID, channelName: 'fixture', createdByUserID: f.channelID, assetID: f.item.assetID, name: 'After skipped speech', category: 'video', mediaType: 'video', bitsPrice: 5, sku: 'bits5' });
    const media = await f.post(f.bits('after-synthesis-skip'), 'purchase', String(mediaItem._id));
    assert.equal(await handler.skip(f.channelID), custom.body.data.triggerID);
    await wait(() => emissions.some(event => event.channelID === f.channelID && event.event === 'dimafx-play' && event.body.triggerID === media.body.data.triggerID), 'next job starts before synthesis resolves');
    release(); synthesisGate = undefined;
    await new Promise(resolve => setTimeout(resolve, 30));
    assert.equal(emissions.filter(event => event.channelID === f.channelID && event.event === 'dimafx-play' && event.body.triggerID === custom.body.data.triggerID).length, 0);
    await handler.handleTriggerEnded(f.channelID, media.body.data.triggerID); await f.drained();
    assert.equal(await f.balance(), 100);
  } finally { release(); synthesisGate = undefined; }
});

test('broadcaster custom-TTS voice tests use only the application fixed sample', async () => {
  const f = await customFixture(); captions = false;
  const before = providerCalls;
  const response = await fetch(`${base}/${f.channelID}/items/${f.item._id}/test`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ ttsText: 'caller text must be ignored' }) });
  assert.equal(response.status, 200); await f.drained();
  const job = await Jobs.findOne({ channelID: f.channelID }).lean(); assert.ok(job);
  assert.equal(job.payload.ttsMode, 'fixed'); assert.equal(job.payload.tts?.text, 'This is a DimaFX test trigger.');
  assert.equal(job.payload.viewer, undefined); assert.equal(providerCalls, before); assert.equal(await f.balance(), 100);
});

test('channel blacklist precedes cached allows and provider outages can be retried immediately', async () => {
  const f = await customFixture();
  const check = (ttsText: string) => f.post({ userID: 'buyer', ttsText }, 'tts-check');
  const before = providerCalls;
  decisionMode = 500;
  assert.equal((await check('Cafe time')).body.data.reason, 'unavailable');
  decisionMode = 0;
  assert.equal((await check('Cafe time')).body.data.allowed, true);
  await Rules.collection.insertOne({ channelID: f.channelID, enabled: true, settingsVersion: 2,
    rules: [{ type: 'blacklist', enabled: true, terms: ['café'], patterns: [] }] });
  assert.equal((await check('Cafe time')).body.data.reason, 'blocked');
  assert.equal((await f.post({ userID: 'buyer', ttsText: 'Cafe time' }, 'use-credit')).body.data.blocked, true);
  assert.equal(providerCalls - before, 2);
  assert.equal(await f.balance(), 100);
});

test('a saved play refused after deletion returns credits once and hides internal wallet records', async () => {
  const f = await fixture();
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 1, purchasePriceBits: 5, acquiredAt: new Date(), source: 'bits_purchase' } } });
  const reject = mock.method(handler, 'enqueue', async () => {
    await Items.updateOne({ _id: f.item._id }, { $set: { deletedAt: new Date() } });
    return { ok: false as const, status: 429, message: 'full' };
  });
  try {
    const { body } = await f.post({ userID: 'buyer' }, 'redeem');
    assert.equal(body.data.madeGood.credits, 5);
    assert.equal(body.data.inventory.dimafxReceipts, undefined);
    assert.equal(body.data.inventory.dimafxDeletionRefunds, undefined);
    assert.equal(await f.balance(), 105);
    await recoverDimafxPurchases(f.channelID);
    assert.equal(await f.balance(), 105);
  } finally { reject.mock.restore(); }
});

test('dashboard TTS writes change only the affected channel revision and refetch exposes current items', async () => {
  const f = await fixture(), other = await fixture();
  const read = async (id: string, route: string) => {
    const response = await fetch(`${base}/internal/channels/${id}/${route}`, { headers: { 'x-dimafx-service-token': 'fixture-service-token' } });
    assert.equal(response.status, 200);
    return response.json();
  };
  const revision = async (id = f.channelID) => (await read(id, 'overlay-status')).data.itemsRev;
  const previous = await revision(), unrelated = await revision(other.channelID);
  assert.ok(previous && unrelated && previous !== unrelated);
  const write = async (method: string, id: string, body: object) => {
    const response = await fetch(`${base}/${f.channelID}/items${id}`, { method, headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
    assert.ok(response.ok, method + ' ' + response.status);
    return response.json();
  };
  const created = await write('POST', '', { category: 'tts', name: 'New voice', bitsPrice: 25 });
  const added = await revision();
  assert.notEqual(added, previous);
  const items = await read(f.channelID, 'items');
  assert.equal(items.meta.itemsRev, added);
  assert.ok(items.data.some((i: { name: string }) => i.name === 'New voice'));
  const id = '/' + created.data.id;
  await write('PATCH', id, { isEnabled: false });
  const hidden = await revision();
  assert.notEqual(hidden, added);
  assert.equal((await read(f.channelID, 'items')).data.length, 1);
  await write('DELETE', id, {});
  assert.notEqual(await revision(), hidden);
  assert.equal(await revision(other.channelID), unrelated);
});

test('stale credit amount never debits the new amount', async () => {
  const f = await fixture(25);
  const stale = await f.post({ userID: 'buyer', expectedPrice: 5 }, 'use-credit');
  assert.equal(stale.status, 409);
  assert.equal(stale.body.code, 'PRICE_CHANGED');
  assert.equal(await f.balance(), 100);
  assert.equal((await f.post({ userID: 'buyer', expectedPrice: 25, action: 'save' }, 'use-credit')).status, 200);
  assert.equal(await f.balance(), 75);
});

test('free saves and zero-value redeems share the persisted deadline, including on rejection', async () => {
  const f = await fixture(0);
  const viewer = { userID: 'buyer', opaqueUserID: 'Ubuyer' };
  const saved = await f.post({ ...viewer, sku: 'free', action: 'save' });
  assert.equal(saved.status, 200);
  assert.equal(saved.body.meta.cooldowns[0].scope, 'viewer');
  assert.equal(saved.body.meta.cooldowns[0].durationMs, 10000);
  assert.ok(saved.body.meta.cooldowns[0].remainingMs > 0);
  await Pace.updateOne({ channelID: f.channelID }, { $set: { nextAt: new Date(Date.now() + 2600) } });
  const blocked = await f.post(viewer, 'redeem');
  assert.equal(blocked.status, 429);
  assert.equal(blocked.body.code, 'COOLDOWN_ACTIVE');
  assert.ok(blocked.body.meta.cooldowns[0].remainingMs > 0 && blocked.body.meta.cooldowns[0].remainingMs <= 2600);
  await Pace.updateOne({ channelID: f.channelID }, { $set: { nextAt: new Date(0) } });
  const played = await f.post(viewer, 'redeem');
  assert.equal(played.status, 200);
  assert.equal(played.body.meta.cooldowns[0].durationMs, 10000);
  await f.drained();
});

// Streamer cooldowns: shared channel pause, personal pause and per-item pause, running side by side.
type CooldownEntry = { scope: string; itemID?: string; durationMs: number; remainingMs: number; freeOnly?: boolean };
const cooldownsOf = (body: { meta?: { cooldowns?: CooldownEntry[] } }) => body.meta?.cooldowns ?? [];
const cooldownOf = (body: { meta?: { cooldowns?: CooldownEntry[] } }, scope: string, itemID?: string) =>
  cooldownsOf(body).find(entry => entry.scope === scope && (itemID === undefined || entry.itemID === itemID));
const asViewer = (id: string) => ({ userID: id, opaqueUserID: `U${id}` });
const dashboard = async (method: string, path: string, body?: object) => {
  const response = await fetch(`${base}/${path}`, { method, headers: { 'content-type': 'application/json' }, ...(body ? { body: JSON.stringify(body) } : {}) });
  return { status: response.status, body: await response.json() };
};
const setCooldowns = (channelID: string, body: object) => dashboard('PATCH', `${channelID}/cooldowns`, body);
const pollStatus = async (channelID: string, identity?: object) => {
  const headers = { 'content-type': 'application/json', 'x-dimafx-service-token': 'fixture-service-token' };
  const response = await fetch(`${base}/internal/channels/${channelID}/overlay-status`,
    identity ? { method: 'POST', headers, body: JSON.stringify(identity) } : { headers });
  assert.equal(response.status, 200);
  return response.json();
};
const fund = (channelID: string, userID: string) => Wallets.create({ channelID, userID, balance: 100 });
const timerEnd = async (channelID: string, key: string) =>
  (await Timers.findById(channelID).lean())?.timers.find(timer => timer.k === key)?.u;
const shiftViewerPause = (channelID: string, id: string, until: Date) => Timers.collection.updateOne({ _id: channelID } as import("mongodb").Document,
  { $set: { 'timers.$[t].u': until } }, { arrayFilters: [{ 't.k': { $in: [`v:u:${id}`, `v:o:U${id}`] } }] });

test('cooldown settings: defaults, strict validation, permission, item field and account deletion', async () => {
  const f = await fixture();
  const listed = await dashboard('GET', `${f.channelID}/items`);
  assert.equal(listed.status, 200);
  assert.deepEqual(listed.body.meta.cooldownSettings, { globalSeconds: 0, userSeconds: 10 });
  await Items.collection.updateOne({ _id: f.item._id }, { $unset: { cooldownSeconds: '' } });
  assert.equal((await dashboard('GET', `${f.channelID}/items`)).body.data[0].cooldownSeconds, 0, 'rows without the field read as 0');
  for (const bad of [-1, 21601, 1.5, '5', null, true]) {
    assert.equal((await setCooldowns(f.channelID, { globalSeconds: bad })).status, 400, `globalSeconds ${String(bad)}`);
    assert.equal((await setCooldowns(f.channelID, { userSeconds: bad })).status, 400, `userSeconds ${String(bad)}`);
  }
  assert.equal((await setCooldowns(f.channelID, {})).status, 400);
  requester = 'intruder';
  assert.equal((await setCooldowns(f.channelID, { globalSeconds: 3 })).status, 403);
  requester = '';
  assert.equal(await CooldownSettings.countDocuments({ _id: f.channelID }), 0, 'refused writes store nothing');
  const saved = await setCooldowns(f.channelID, { globalSeconds: 3, userSeconds: 21600 });
  assert.equal(saved.status, 200);
  assert.deepEqual(saved.body.data, { globalSeconds: 3, userSeconds: 21600 });
  assert.deepEqual((await setCooldowns(f.channelID, { userSeconds: 0 })).body.data, { globalSeconds: 3, userSeconds: 0 });
  assert.deepEqual((await dashboard('GET', `${f.channelID}/items`)).body.meta.cooldownSettings, { globalSeconds: 3, userSeconds: 0 });

  for (const bad of [21601, -1, 2.5, '60']) {
    assert.equal((await dashboard('POST', `${f.channelID}/items`, { category: 'tts', name: 'Bad', bitsPrice: 25, cooldownSeconds: bad })).status, 400);
  }
  const created = await dashboard('POST', `${f.channelID}/items`, { category: 'tts', name: 'Paused', bitsPrice: 25, cooldownSeconds: 60 });
  assert.equal(created.status, 201);
  assert.equal(created.body.data.cooldownSeconds, 60);
  assert.equal((await dashboard('POST', `${f.channelID}/items`, { category: 'tts', name: 'Plain', bitsPrice: 25 })).body.data.cooldownSeconds, 0);
  const itemPath = `${f.channelID}/items/${created.body.data.id}`;
  assert.equal((await dashboard('PATCH', itemPath, { cooldownSeconds: -5 })).status, 400);
  assert.equal((await dashboard('PATCH', itemPath, { name: 'Renamed' })).body.data.cooldownSeconds, 60, 'omitted keeps the value');
  assert.equal((await dashboard('PATCH', itemPath, { cooldownSeconds: 0 })).body.data.cooldownSeconds, 0);
  const internal = await fetch(`${base}/internal/channels/${f.channelID}/items`, { headers: { 'x-dimafx-service-token': 'fixture-service-token' } });
  const storefront = await internal.json();
  assert.deepEqual(storefront.meta.cooldownSettings, { globalSeconds: 3, userSeconds: 0 });
  assert.ok(storefront.data.every((item: { cooldownSeconds: unknown }) => item.cooldownSeconds === 0));

  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status, 200);
  assert.equal(await Timers.countDocuments({ _id: f.channelID }), 1);
  await f.drained();
  await deleteChannelDimafxData(f.channelID);
  assert.equal(await CooldownSettings.countDocuments({ _id: f.channelID }), 0);
  assert.equal(await Timers.countDocuments({ _id: f.channelID }), 0);
});

test('default personal pause: one paid play per viewer every ten seconds, saves never paused, other viewers free to play', async () => {
  const f = await fixture();
  const first = await f.post(asViewer('buyer'), 'use-credit');
  assert.equal(first.status, 200); assert.equal(first.body.data.queued, true);
  const pause = cooldownOf(first.body, 'viewer')!;
  assert.equal(pause.durationMs, 10000); assert.ok(pause.remainingMs > 9000 && pause.remainingMs <= 10000);
  assert.equal(cooldownOf(first.body, 'channel'), undefined); assert.equal(cooldownOf(first.body, 'item'), undefined);
  const again = await f.post(asViewer('buyer'), 'use-credit');
  assert.equal(again.status, 429); assert.equal(again.body.code, 'COOLDOWN_ACTIVE'); assert.ok(cooldownOf(again.body, 'viewer'));
  assert.equal(await f.balance(), 95);
  const save = await f.post({ ...asViewer('buyer'), action: 'save' }, 'use-credit');
  assert.equal(save.status, 200); assert.equal(save.body.meta, undefined); assert.equal(await f.balance(), 90);
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 1, purchasePriceBits: 5, acquiredAt: new Date(), source: 'bits_purchase' } } });
  const redeem = await f.post(asViewer('buyer'), 'redeem');
  assert.equal(redeem.status, 429); assert.ok(cooldownOf(redeem.body, 'viewer'));
  assert.equal((await Wallets.findById(f.wallet._id).lean())!.items.reduce((sum, item) => sum + item.quantity, 0), 2, 'refused redeem keeps the copy');
  await fund(f.channelID, 'other');
  assert.equal((await f.post(asViewer('other'), 'use-credit')).status, 200);
  // The logged-in opaque ID alone sees the same pause (unsharing identity cannot skip it).
  const polled = await pollStatus(f.channelID, { opaqueUserID: 'Ubuyer' });
  assert.equal(polled.data.connected, true); assert.ok(polled.data.itemsRev);
  assert.ok(cooldownOf(polled, 'viewer'));
  // Lowering the personal pause shortens the running one, counted from its start.
  assert.equal((await setCooldowns(f.channelID, { userSeconds: 2 })).status, 200);
  const shorter = cooldownOf(await pollStatus(f.channelID, asViewer('buyer')), 'viewer')!;
  assert.equal(shorter.durationMs, 2000); assert.ok(shorter.remainingMs <= 2000);
  await f.drained();
});

test('shared pause: after any play everyone waits, and the longest running timer wins', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID, { globalSeconds: 3, userSeconds: 10 });
  await fund(f.channelID, 'late');
  const a = await f.post(asViewer('buyer'), 'use-credit');
  assert.equal(a.status, 200);
  assert.equal(cooldownOf(a.body, 'channel')!.durationMs, 3000); assert.equal(cooldownOf(a.body, 'viewer')!.durationMs, 10000);
  const blocked = await f.post(asViewer('late'), 'use-credit');
  assert.equal(blocked.status, 429); assert.ok(cooldownOf(blocked.body, 'channel')); assert.equal(cooldownOf(blocked.body, 'viewer'), undefined);
  // A played at 0 s and D plays at 9 s: the shared pause ended and A has one second of their own left.
  await Timers.collection.updateOne({ _id: f.channelID } as import("mongodb").Document, { $set: { channelUntil: new Date(Date.now() - 1) } });
  await shiftViewerPause(f.channelID, 'buyer', new Date(Date.now() + 1000));
  assert.equal((await f.post(asViewer('late'), 'use-credit')).status, 200);
  const waiting = await f.post(asViewer('buyer'), 'use-credit');
  assert.equal(waiting.status, 429);
  const shared = cooldownOf(waiting.body, 'channel')!, own = cooldownOf(waiting.body, 'viewer')!;
  assert.ok(shared.remainingMs > 2000 && own.remainingMs <= 1000, JSON.stringify(waiting.body.meta));
  const polled = await pollStatus(f.channelID, asViewer('buyer'));
  assert.ok(cooldownOf(polled, 'channel') && cooldownOf(polled, 'viewer'));
  const anonymous = await pollStatus(f.channelID);
  assert.equal(anonymous.meta, undefined, 'the legacy GET status is unchanged');
  assert.equal(anonymous.data.connected, true);
  await f.drained();
});

test('per-item pause is per viewer and per item; an item at 0 follows only the shared and personal pauses', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID, { userSeconds: 0 });
  await Items.updateOne({ _id: f.item._id }, { $set: { cooldownSeconds: 60 } });
  const plain = await Items.create({ channelID: f.channelID, channelName: 'fixture', createdByUserID: f.channelID, assetID: f.item.assetID, name: 'Plain', category: 'video', mediaType: 'video', durationMs: 50, bitsPrice: 5, sku: 'bits5' });
  await fund(f.channelID, 'other');
  const first = await f.post(asViewer('buyer'), 'use-credit');
  assert.equal(first.status, 200);
  assert.equal(cooldownOf(first.body, 'item', String(f.item._id))!.durationMs, 60000);
  assert.equal(cooldownOf(first.body, 'viewer'), undefined);
  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status, 429);
  for (let i = 0; i < 2; i++) assert.equal((await f.post(asViewer('buyer'), 'use-credit', String(plain._id))).status, 200);
  assert.equal((await f.post(asViewer('other'), 'use-credit')).status, 200);
  const polled = await pollStatus(f.channelID, asViewer('buyer'));
  assert.deepEqual(cooldownsOf(polled).map(entry => [entry.scope, entry.itemID]), [['item', String(f.item._id)]]);
  assert.equal((await dashboard('PATCH', `${f.channelID}/items/${f.item._id}`, { cooldownSeconds: 5 })).status, 200);
  const shorter = cooldownOf(await pollStatus(f.channelID, asViewer('buyer')), 'item', String(f.item._id))!;
  assert.equal(shorter.durationMs, 5000); assert.ok(shorter.remainingMs <= 5000);
  await f.drained();
});

test('parallel credit and saved plays by one viewer, and parallel free plays under a shared pause, let exactly one through', async () => {
  const f = await fixture();
  await Wallets.updateOne({ _id: f.wallet._id }, { $push: { items: { channelExtensionItemID: f.item._id, quantity: 5, purchasePriceBits: 5, acquiredAt: new Date(), source: 'bits_purchase' } } });
  const results = await Promise.all([
    ...Array.from({ length: 6 }, () => f.post(asViewer('buyer'), 'use-credit')),
    ...Array.from({ length: 6 }, () => f.post(asViewer('buyer'), 'redeem')),
  ]);
  assert.equal(results.filter(result => result.status === 200).length, 1, JSON.stringify(results.map(result => result.status)));
  assert.equal(results.filter(result => result.status === 429).length, 11);
  const wallet = (await Wallets.findById(f.wallet._id).lean())!;
  assert.equal((100 - wallet.balance) / 5 + (5 - wallet.items[0].quantity), 1, 'one debit in total');
  await f.drained();
  assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 1);

  const free = await fixture(0);
  await setCooldowns(free.channelID, { globalSeconds: 30, userSeconds: 0 });
  const plays = await Promise.all(Array.from({ length: 8 }, (_, i) => free.post({ ...asViewer(`viewer-${i}`), sku: 'free' })));
  assert.equal(plays.filter(result => result.status === 200).length, 1, JSON.stringify(plays.map(result => result.status)));
  assert.ok(plays.filter(result => result.status === 429).every(result => cooldownOf(result.body, 'channel')));
  await free.drained();
  assert.equal(await Jobs.countDocuments({ channelID: free.channelID }), 1);
});

test('confirmed Bits are never paused, start timers from the receipt time, and retries never restart them', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID, { globalSeconds: 3, userSeconds: 10 });
  await Items.updateOne({ _id: f.item._id }, { $set: { cooldownSeconds: 60 } });
  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status, 200);
  const paid = await f.post(f.bits('paused-bits'));
  assert.equal(paid.status, 200); assert.equal(paid.body.data.queued, true); assert.equal(paid.body.data.madeGood, undefined);
  assert.equal(cooldownOf(paid.body, 'channel')!.durationMs, 3000);
  assert.equal(cooldownOf(paid.body, 'item', String(f.item._id))!.durationMs, 60000);
  const ledger = (await Ledgers.findOne({ twitchTransactionID: 'paused-bits' }).lean())!;
  const frozen = ledger.metadata.cooldown as Record<string, unknown>;
  assert.deepEqual([frozen.channelMs, frozen.viewerMs, frozen.itemMs, frozen.itemID], [3000, 10000, 60000, String(f.item._id)]);
  const itemKey = `i:u:buyer:${f.item._id}`;
  const started = (await timerEnd(f.channelID, itemKey))!;
  assert.equal(started.getTime(), ledger.createdAt.getTime() + 60000);
  // Raising the pauses later changes neither the running timers nor this receipt's retries.
  await setCooldowns(f.channelID, { globalSeconds: 60, userSeconds: 600 });
  await Items.updateOne({ _id: f.item._id }, { $set: { cooldownSeconds: 600 } });
  const retry = await f.post(f.bits('paused-bits'));
  assert.equal(retry.status, 200); assert.equal(retry.body.data.duplicate, true);
  assert.equal(cooldownOf(retry.body, 'item', String(f.item._id))!.durationMs, 60000);
  assert.equal((await timerEnd(f.channelID, itemKey))!.getTime(), started.getTime());
  assert.equal(await Jobs.countDocuments({ channelID: f.channelID }), 2);
  await f.drained();

  // A Bits save starts only the personal pause; a credit save stays possible, a credit play waits.
  const s = await fixture();
  const saved = await s.post(s.bits('saved-bits', { action: 'save' }));
  assert.equal(saved.status, 200); assert.ok(saved.body.data.inventory);
  assert.deepEqual(cooldownsOf(saved.body).map(entry => entry.scope), ['viewer']);
  assert.deepEqual(cooldownsOf(await pollStatus(s.channelID, asViewer('buyer'))).map(entry => entry.scope), ['viewer']);
  assert.equal((await s.post({ ...asViewer('buyer'), action: 'save' }, 'use-credit')).status, 200);
  assert.equal((await s.post(asViewer('buyer'), 'use-credit')).status, 429);
  assert.equal(await Jobs.countDocuments({ channelID: s.channelID }), 0);
});

test('plays that do not happen give their timers back: refused queue, missing credits, refused speech, Bits refunded by OBS', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID, { globalSeconds: 3 });
  const reject = mock.method(handler, 'enqueue', async () => ({ ok: false as const, status: 429, message: 'full' }));
  try {
    const refused = await f.post(asViewer('buyer'), 'use-credit');
    assert.equal(refused.status, 200); assert.equal(refused.body.data.madeGood.credits, 5); assert.equal(refused.body.meta, undefined);
  } finally { reject.mock.restore(); }
  assert.equal(cooldownsOf(await pollStatus(f.channelID, asViewer('buyer'))).length, 0);
  await Wallets.updateOne({ _id: f.wallet._id }, { $set: { balance: 0 } });
  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status, 402);
  assert.equal(cooldownsOf(await pollStatus(f.channelID, asViewer('buyer'))).length, 0);
  await Wallets.updateOne({ _id: f.wallet._id }, { $set: { balance: 100 } });
  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status, 200);
  await f.drained();

  const c = await customFixture(); decisionMode = 0.5;
  const blocked = await c.post({ ...asViewer('buyer'), ttsText: 'Refused cooldown words' }, 'use-credit');
  assert.equal(blocked.status, 200); assert.equal(blocked.body.data.blocked, true);
  assert.equal(await Timers.countDocuments({ _id: c.channelID, 'timers.u': { $gt: new Date() } }), 0);
  decisionMode = 0;

  const b = await fixture(); autoAck = 'failed';
  await Items.updateOne({ _id: b.item._id }, { $set: { cooldownSeconds: 60 } });
  assert.equal((await b.post(b.bits('obs-refund'))).status, 200);
  await b.drained();
  assert.equal(await b.balance(), 105);
  assert.equal(cooldownsOf(await pollStatus(b.channelID, asViewer('buyer'))).length, 0, 'OBS failure clears timers without reloading or retrying');
  const retried = await b.post(b.bits('obs-refund'));
  assert.equal(retried.body.data.madeGood.credits, 5); assert.equal(retried.body.meta, undefined);
  assert.equal(cooldownsOf(await pollStatus(b.channelID, asViewer('buyer'))).length, 0);
  autoAck = 'completed';
  assert.equal((await b.post(asViewer('buyer'), 'use-credit')).status, 200);
  await b.drained();
});

test('free items keep their own ten-second pace with the personal pause off, and status polls never write', async () => {
  const f = await fixture(0);
  await setCooldowns(f.channelID, { userSeconds: 0 });
  assert.deepEqual((await pollStatus(f.channelID, asViewer('buyer'))).meta, {cooldownsComplete:true, cooldowns:[]});
  assert.equal(await Timers.countDocuments({ _id: f.channelID }), 0);
  assert.equal(await Pace.countDocuments({ channelID: f.channelID }), 0);
  const played = await f.post({ ...asViewer('buyer'), sku: 'free' });
  assert.equal(played.status, 200);
  const pace = cooldownOf(played.body, 'viewer')!;
  assert.equal(pace.durationMs, 10000); assert.equal(pace.freeOnly, true);
  assert.equal(await Timers.countDocuments({ _id: f.channelID }), 0, 'nothing to start, nothing stored');
  assert.equal((await f.post({ ...asViewer('buyer'), sku: 'free' })).status, 429);
  assert.equal(cooldownOf(await pollStatus(f.channelID, asViewer('buyer')), 'viewer')!.freeOnly, true);
  await f.drained();
});

test('only the authorized streamer side can assign an AI voice and approve its charges', async () => {
  const f = await fixture();
  const voice = 'fish:7b5626abdaa044babfc3829ec15acf31';
  const baseItem = { category: 'tts', name: 'Streamer selection', bitsPrice: 25, tts: { mode: 'custom', language: 'en', voice } };
  const write = (method: string, suffix: string, body: object) => fetch(base + '/' + f.channelID + '/items' + suffix,
    { method, headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
  assert.equal((await write('POST', '', baseItem)).status,409);
  assert.equal((await write('POST', '', { ...baseItem, tts: {voice: 'fish:unknown'}, confirmVoiceCost:true })).status,400);
  const added = await write('POST', '', { ...baseItem, confirmVoiceCost:true });
  assert.equal(added.status,201);
  const {data} = await added.json();
  assert.equal(data.tts.voice, voice);
  const id = '/' + data.id;
  assert.equal((await write('POST', id+'/test', {})).status,409);
  assert.equal((await write('POST', id+'/test', {confirmVoiceCost:true, expectedVoice:'fish:wrong'})).status,409);
  const read = await fetch(base + '/internal/channels/' + f.channelID + '/items', {headers:{'x-dimafx-service-token':'fixture-service-token'}});
  assert.equal(read.status,200);
  assert.equal(JSON.stringify(await read.json()).includes(voice),false);
  assert.equal((await write('PATCH', id, { tts: {voice:'af_bella',language:'en'} })).status,200);
  assert.equal((await write('PATCH', id, { tts: {voice} })).status,409);
  assert.equal((await Items.findById(data.id).lean())?.tts?.voice,'af_bella');
  assert.equal((await write('PATCH', id, { tts: {voice}, confirmVoiceCost:true })).status,200);
  assert.equal((await Items.findById(data.id).lean())?.tts?.voice,voice);
  assert.equal(await Jobs.countDocuments({channelID:f.channelID}),0);
});

test('refunded credit plays release long waits immediately and old Bits replies cannot restore removed pauses', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID,{globalSeconds:3,userSeconds:10});
  await Items.updateOne({_id:f.item._id},{$set:{cooldownSeconds:60}});
  autoAck = 'failed';
  assert.equal((await f.post(asViewer('buyer'), 'use-credit')).status,200);
  await f.drained();
  assert.equal(cooldownsOf(await pollStatus(f.channelID, asViewer('buyer'))).length,0);
  autoAck = 'completed';
  const paid = f.bits('reduce-pauses');
  assert.equal((await f.post(paid)).status,200);
  await f.drained();
  await setCooldowns(f.channelID,{globalSeconds:0,userSeconds:0});
  assert.equal((await dashboard('PATCH', `${f.channelID}/items/${f.item._id}`, {cooldownSeconds:0})).status,200);
  assert.equal(cooldownsOf((await f.post(paid)).body).length,0);
  assert.equal(cooldownsOf(await pollStatus(f.channelID, asViewer('buyer'))).length,0);
});

test('custom message limits apply at creation, edit, moderation, debit and late receipt recovery', async () => {
  const f = await customFixture();
  const path = f.channelID + '/items';
  const edit = (maxChars?: unknown) => dashboard('PATCH', path + '/' + f.item._id, {tts:{ mode:'custom',maxChars }});
  const create = await dashboard('POST', path, {name:'New voice', category:'tts', bitsPrice:5, tts:{mode:'custom'}});
  assert.equal(create.status,201);
  assert.equal(create.body.data.tts.maxChars,500);
  assert.equal((await edit()).body.data.tts.maxChars,280);
  for (const invalid of [0,-1,'30',1.2,501,null]) assert.equal((await edit(invalid)).status,400);
  assert.equal((await edit(1)).body.data.tts.maxChars,1);
  assert.equal((await edit()).body.data.tts.maxChars,1);
  const viewer = { ...asViewer('buyer'), ttsText:'ab' };
  const before = providerCalls;
  for (const route of ['tts-check','use-credit']) {
    const tooLong = await f.post(viewer,route);
    assert.equal(tooLong.status,400);
    assert.equal(tooLong.body.code,'TTS_TOO_LONG');
  }
  assert.equal(providerCalls,before);
  assert.equal(await f.balance(),100);
  const paid = f.bits('changed-length',{ttsText:'ab'});
  for (let i=0;i<2;i++) assert.equal((await f.post(paid)).body.data.madeGood.credits,5);
  assert.equal(await f.balance(),105);
  assert.equal(await Jobs.countDocuments({channelID:f.channelID}),0);
  assert.equal((await edit(500)).status,200);
  assert.equal((await f.post({...viewer,ttsText:'x'.repeat(501)},'tts-check')).status,400);
  await Items.updateOne({_id:f.item._id},{$set:{bitsPrice:0,sku:'free'}});
  assert.equal((await f.post({...viewer,sku:'free',ttsText:'x'.repeat(501)})).status,400);
  const ok=await f.post({...viewer,sku:'free',ttsText:'x'.repeat(500)});
  assert.equal(ok.status,200);
  await f.drained();
  assert.equal((await Jobs.findOne({channelID:f.channelID}).lean())?.payload.tts?.text.length,500);
});

test('only the amount from verified Bits and a consumed Bits copy funds speech, once', async () => {
  const f = await fixture();
  await setCooldowns(f.channelID,{userSeconds:0});
  const received: (number | undefined)[] = [];
  const original = handler.enqueue.bind(handler);
  const spy = mock.method(handler, 'enqueue', async (input: Parameters<typeof original>[0]) => {
    received.push(input.fundedBits);
    return original(input);
  });
  try {
    assert.equal((await f.post(f.bits('cover-direct',{fundedBits:999}))).status,200);
    await f.drained();
    assert.equal((await f.post(f.bits('cover-direct'))).status,200);
    const viewer = {...asViewer('buyer'),fundedBits:999};
    assert.equal((await f.post(viewer,'use-credit')).status,200);
    await f.drained();
    assert.equal((await f.post(f.bits('cover-saved',{action:'save'}))).status,200);
    await Items.updateOne({_id:f.item._id},{$set:{bitsPrice:25,sku:'bits25'}});
    assert.equal((await f.post(viewer,'redeem')).status,200);
    await f.drained();
    assert.notEqual((await f.post(viewer,'redeem')).status,200);
    assert.equal((await f.post({...viewer,action:'save'},'use-credit')).status,200);
    assert.equal((await f.post(viewer,'redeem')).status,200);
    await f.drained();
    assert.deepEqual(received,[5,undefined,5,undefined]);
  } finally { spy.mock.restore(); }
});

test('only an issued receipt on the original channel gets the recorded coverage breakdown', async () => {
  const {withDimafxCoverage} = await import('./dimafx-coverage.service.js');
  const f = await fixture();
  const id = 'bits-' + new Types.ObjectId();
  const receipt = {id:'dimafx_tts_' + id, credits:0};
  const breakdown = {fundedBits:5,grossCredits:300,coveredCredits:300};
  await Jobs.collection.insertOne({_id:id,channelID:f.channelID,state:'completed',
    payload:{speechCoverage:{...breakdown,netCredits:0,estimatedDeveloperRevenueUsd:0.01}}} as never);
  assert.deepEqual(await withDimafxCoverage(f.channelID,[receipt]), [{...receipt,dimafxCoverage:breakdown}]);
  assert.deepEqual(await withDimafxCoverage('other',[receipt]), [receipt]);
  assert.deepEqual(await withDimafxCoverage(f.channelID,[{...receipt,credits:300}]), [{...receipt,credits:300}]);
});
