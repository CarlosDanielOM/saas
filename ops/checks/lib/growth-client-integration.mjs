// Copied into the isolated growth fixture next to the compiled TypeScript client.
import assert from 'node:assert/strict';

assert.equal(process.env.SAAS_TARGET, 'growth');
assert.equal(process.env.DATABASE_URL, 'postgres://postgres@postgres:5432/observability_test?sslmode=disable');
const { createGrowthClient, countCodePoints } = await import('./index.js');
const url = 'http://127.0.0.1:3212';
const config = {
    url,
    ingestKey: process.env.GROWTH_INGEST_KEY,
    eraseKey: process.env.GROWTH_ERASE_KEY,
    hmacKey: 'fixture-'.repeat(6),
};
const client = createGrowthClient(config);
const { ids } = client;
const creator_ref = ids.creatorRef('creator-test');
const anon_ref = ids.anonRef('anonymous-test');
const occurred_at = new Date(Date.now() - 60_000);
const common = {
    creator_ref, scope: 'authorized', platform: 'kick',
    channel_ref: ids.channelRef('kick', 'c'), stream_ref: ids.streamRef('kick', 'c', 's'),
};
const items = [
    { type: 'visit', anon_ref, source: 'referral', campaign: 'español' },
    { type: 'signup', anon_ref, creator_ref },
    { ...common, type: 'module_used', module: 'tts', tts_characters: countCodePoints('ñ🚀😀a'), voice_tier: 'ai', measured_by: 'provider', input_origin: 'kick', credits_spent: 6 },
    { ...common, type: 'module_used', module: 'commands', command_kind: 'built_in' },
    { ...common, type: 'module_used', module: 'overlays', overlay_seconds: 42 },
    { ...common, type: 'module_used', module: 'moderation', action: 'ban', outcome: 'applied', reason: 'follow_bot', initiator: 'automatic' },
    { ...common, type: 'stream_ended', stream_seconds: 3600 },
].map((e, i) => ({
    ...e, occurred_at,
    event_id: e.type === 'stream_ended' ? ids.streamEndedEventId('kick', 'c', 's') : ids.eventId({ type: e.type, receipt: 'r' + i }),
}));

async function wrap() {
    const response = await fetch(url + '/v1/wrap?year=' + occurred_at.getUTCFullYear(), {
        headers: { authorization: 'Bearer ' + process.env.GROWTH_READ_KEY, 'X-Creator-Ref': creator_ref },
    });
    assert.equal(response.status, 200);
    return response.json();
}

for (const expected of [7, 14]) {
    for (const item of items) assert.ok(client.submit(item));
    assert.equal((await client.flush()).sent, expected);
}
const recap = await wrap();
assert.equal(recap.uses, 4);
assert.equal(recap.identified_streams, 1);
assert.deepEqual(recap.measurements, {
    tts_credits_spent: 6, tts_characters: 4, stream_seconds: 3600, overlay_seconds: 42,
    commands_by_kind: { built_in: 1 }, tts_by_tier: { ai: 1 },
    moderation: [{ action: 'ban', reason: 'follow_bot', initiator: 'automatic', count: 1 }],
});
if (process.env.GROWTH_OUTBOX_TEST_MONGO_URI) {
    const uri = 'mongodb://mongo:27017/growth_outbox_test';
    assert.equal(process.env.GROWTH_OUTBOX_TEST_MONGO_URI, uri);
    const { MongoClient } = await import('mongodb');
    const growth = await import('./index.js');
    const mongo = new MongoClient(uri, { serverSelectionTimeoutMS: 5000 });
    try {
        const queue = mongo.db().collection('events');
        await growth.ensureGrowthOutboxIndexes(queue);
        const tts = items[2];
        assert.equal(await growth.enqueueGrowthEvent(queue, tts), 'queued');
        assert.equal(await growth.enqueueGrowthEvent(queue, tts), 'duplicate');
        const result = await growth.deliverGrowthOutbox(queue, growth.createFetchDelivery(config));
        assert.equal(result.sent, 1);
        assert.equal(await queue.countDocuments(), 0);
        assert.equal((await wrap()).uses, 4);
        const quantity = {...common, occurred_at, type:'module_metric', module:'ai', metric:'tokens', value:512,
            event_id:ids.eventId({type:'module_metric',receipt:'tokens'})};
        assert.equal(await growth.enqueueGrowthEvent(queue, quantity), 'queued');
        assert.equal((await growth.deliverGrowthOutbox(queue,growth.createFetchDelivery(config))).sent,1);
        assert.equal((await wrap()).metrics.ai.tokens,512);
        assert.equal((await wrap()).uses,4);
        const product = mongo.db().collection('product');
        await growth.ensureGrowthOutboxIndexes(product);
        const action = {creator_ref,occurred_at,type:'product_action',product_action:'overlay_saved',
            event_id:ids.eventId({type:'product_action',receipt:'owner'})};
        await assert.rejects(growth.enqueueGrowthEvent(queue,action));
        await assert.rejects(growth.enqueueGrowthEvent(product,quantity,{role:'product'}));
        await assert.rejects(growth.enqueueGrowthEvent(product,{...action,product_action:'credit_pack_purchased'},{role:'product'}));
        assert.equal(await growth.enqueueGrowthEvent(product,action,{role:'product'}),'queued');
        const sendProduct = growth.createFetchDelivery({url,ingestKey:process.env.GROWTH_PRODUCT_KEY,role:'product'});
        assert.equal((await growth.deliverGrowthOutbox(product,sendProduct)).sent,1);
        assert.equal(await product.countDocuments(),0);
        console.log('Verified MongoDB runtime and product queues, role isolation, quantities and exact acknowledgement from Go');
    } finally {
        await mongo.close();
    }
}
for (const [role, product_action, ingestKey] of [
    ['product', 'command_saved', process.env.GROWTH_PRODUCT_KEY],
    ['business', 'credit_pack_purchased', process.env.GROWTH_BUSINESS_KEY],
]) {
    const scoped = createGrowthClient({ url, hmacKey: config.hmacKey, role, ingestKey });
    assert.ok(scoped.submit({ creator_ref, occurred_at, type: 'product_action', product_action,
        event_id: ids.eventId({ type: 'product_action', receipt: product_action }) }));
    assert.equal((await scoped.close()).sent, 1);
}
await client.eraseCreator(creator_ref);
assert.equal((await wrap()).uses, 0);
const retry = createGrowthClient(config);
assert.ok(retry.submit(items[2]));
assert.ok(retry.submit({ ...items[0], anon_ref: ids.anonRef('other'), event_id: ids.eventId({ type: 'visit', receipt: 'ok' }) }));
const stats = await retry.close();
assert.equal(stats.rejectedByServer, 1);
assert.equal(stats.sent, 1);
await client.close();
console.log('Growth client and engine passed signup, Unicode, typed measurements, ban reasons, replay, erasure and conflict isolation');
