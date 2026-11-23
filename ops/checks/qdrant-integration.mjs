// Integration check for dimabot's Qdrant code against a real, disposable Qdrant 1.20 server.
// saas-ops verify has no Qdrant dependency, so run this next to a throwaway server instead:
//
//   docker run -d --name qdrant-it --memory 1g -p 127.0.0.1:16333:6333 \
//     -e QDRANT__SERVICE__API_KEY=disposable-test-key qdrant/qdrant:v1.20.2
//   # from dimabot/ with sources:     APP_ROOT=$PWD/src  npx tsx ../ops/checks/qdrant-integration.mjs
//   # or inside a built image:        APP_ROOT=/app/dist node qdrant-integration.mjs
//
// Environment: QDRANT_HOST/QDRANT_PORT/QDRANT_API_KEY of the disposable server, DRAGONFLY_HOST/PORT
// of a disposable Valkey (the logger writes there), QDRANT_INTEGRATION_DISPOSABLE=yes. Embeddings
// are synthetic (the embeddings service is mocked), so no model, provider or production data is used.
// The check refuses a server that already has collections.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { setTimeout as sleep } from 'node:timers/promises';

assert.equal(process.env.QDRANT_INTEGRATION_DISPOSABLE, 'yes', 'set QDRANT_INTEGRATION_DISPOSABLE=yes for a throwaway server');
assert(!['10.10.0.22', 'qdrant'].includes(String(process.env.QDRANT_HOST)), 'never run against a production Qdrant');
const APP = process.env.APP_ROOT || '/app/dist';
process.env.LFM2_EMBEDDINGS_URL = 'http://embeddings.test/v1/embeddings';

// ---------------------------------------------------------------- synthetic embeddings
const DIM = 1024;
const unit = index => { const v = new Array(DIM).fill(0); v[index] = 1; return v; };
let nextUnique = 100;
/** A unit vector whose cosine with basis vector `topic` is exactly `cosine`. */
const along = (topic, cosine) => {
    const v = unit(topic), u = nextUnique++;
    v[topic] = cosine; v[u] = Math.sqrt(1 - cosine * cosine);
    return v;
};
const VECTORS = new Map();
const vectorFor = text => {
    if (!VECTORS.has(text)) VECTORS.set(text, along(99, 0.01)); // unrelated filler
    return VECTORS.get(text);
};
const realFetch = globalThis.fetch;
globalThis.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
    if (url.hostname !== 'embeddings.test') return realFetch(input, init);
    const body = JSON.parse(String(init.body || '{}'));
    const inputs = Array.isArray(body.input) ? body.input : [body.input];
    return new Response(JSON.stringify({ object: 'list', model: 'fixture',
        data: inputs.map((text, index) => ({ object: 'embedding', index, embedding: vectorFor(text) })) }),
    { headers: { 'content-type': 'application/json' } });
};

const load = file => import(`${APP}/${file}`);
const { getQdrantConnection } = await load('utils/databases/qdrant.database.js');
const { QDRANT_COLLECTIONS } = await load('config/qdrant/collections.js');
const { createQdrantCollection } = await load('utils/qdrant/functions/collections/create.collecion.js');
const { storeChatMessageEmbeddingBatched } = await load('utils/qdrant/functions/chat_logs/store_chat_log.qdrant.js');
const { retrieveSemanticChatContext } = await load('utils/qdrant/functions/chat_logs/retrieve_chat_context.qdrant.js');
const { retrieveChannelChatWindow } = await load('utils/qdrant/functions/chat_logs/retrieve_chat_window.qdrant.js');
const { hybridSearch } = await load('utils/qdrant/functions/hybrid_search.qdrant.js');
const { retrieveChannelMemoryContext } = await load('utils/qdrant/functions/memory/retrieve_memory_context.qdrant.js');
const { upsertChannelMemoryEmbedding } = await load('utils/qdrant/functions/memory/sync_memory.qdrant.js');
const retention = await load('utils/qdrant/functions/chat_logs/chat_log_retention.qdrant.js');

const client = await getQdrantConnection('qdrant-integration');
assert.equal((await client.getCollections()).collections.length, 0, 'the disposable server must start empty');
const passed = [];
const group = async (name, run) => { await run(); passed.push(name); console.log(`ok ${passed.length} - ${name}`); };
const CHAT = 'twitch_chat_logs', MEMORY = 'twitch_channel_memories';
const nowUnix = Math.floor(Date.now() / 1000);

await group('collections are created with the owner-approved layout, and left alone when they exist', async () => {
    for (const definition of QDRANT_COLLECTIONS) assert.equal((await createQdrantCollection(definition)).status, 201);
    for (const definition of QDRANT_COLLECTIONS) assert.equal((await createQdrantCollection(definition)).status, 409);
    const chat = await client.getCollection(CHAT);
    assert.deepEqual(chat.config.params.vectors, { size: 1024, distance: 'Cosine', memory: 'cached', datatype: 'turbo8' });
    assert.equal(chat.config.hnsw_config.m, 0);
    assert.equal(chat.config.hnsw_config.payload_m, 16);
    assert.equal(chat.config.quantization_config ?? null, null);
    const schema = Object.fromEntries(Object.entries(chat.payload_schema).map(([key, value]) => [key, value.params]));
    assert.deepEqual(Object.keys(schema).sort(), ['channel_id', 'language', 'message', 'timestamp', 'user_id', 'username']);
    assert.equal(schema.channel_id.is_tenant, true);
    assert.equal(schema.timestamp.type, 'integer');
    assert.deepEqual({ ...schema.message }, { type: 'text', tokenizer: 'multilingual', lowercase: true,
        stopwords: { languages: ['english', 'spanish'] }, memory: 'cached', scoring: { type: 'bm25' }, ...pick(schema.message, ['min_token_len', 'max_token_len', 'phrase_matching', 'ascii_folding', 'stemmer', 'enable_hnsw', 'nested']) });
    for (const field of ['username', 'user_id', 'language']) assert.equal(schema[field].memory, 'cold', field);
    const memory = await client.getCollection(MEMORY);
    assert.equal(memory.config.params.vectors.datatype, 'turbo8');
    assert.equal(memory.config.hnsw_config.m, 0);
    const memorySchema = Object.fromEntries(Object.entries(memory.payload_schema).map(([key, value]) => [key, value.params]));
    assert.deepEqual(Object.keys(memorySchema).sort(), ['channel_id', 'content', 'status', 'subject_scope', 'summary']);
    assert.equal(memorySchema.channel_id.is_tenant, true);
    for (const field of ['content', 'summary']) {
        assert.equal(memorySchema[field].tokenizer, 'multilingual');
        assert.deepEqual(memorySchema[field].scoring, { type: 'bm25' });
    }
});
function pick(object, keys) { return Object.fromEntries(keys.filter(key => key in object).map(key => [key, object[key]])); }

// ---------------------------------------------------------------- chat messages through the batcher
const A = 'it-channel-a', B = 'it-channel-b';
const chat = [
    { channel: A, text: 'I love chess openings', cosine: 0.85 },
    { channel: A, text: 'I love chess openings', cosine: 0.84 },
    { channel: A, text: 'chess tournament tonight', cosine: 0.80 },
    { channel: A, text: 'zugzwang is a chess word', cosine: 0.86 },
    { channel: A, text: 'pizza party later', cosine: 0.72 },
    { channel: A, text: 'pizza margherita please', cosine: 0.71 },
    { channel: A, text: 'unrelated words here', cosine: 0.30 },
    ...Array.from({ length: 6 }, (_, index) => ({ channel: B, text: `chess chess zugzwang ${index}`, cosine: 0.95 })),
];
const ids = [];
await group('chat messages are stored with the EventSub message_id as point ID and payload field', async () => {
    for (const [index, row] of chat.entries()) {
        const id = randomUUID();
        ids.push(id);
        // Duplicate texts get distinct vectors so the dedupe is what removes them.
        const key = `${row.text}${chat.findIndex(other => other.text === row.text) === index ? '' : ' '}`;
        VECTORS.set(key, along(1, row.cosine));
        await storeChatMessageEmbeddingBatched({ message_id: id, channel_id: row.channel, channel_name: row.channel,
            message: key, username: `user${index}`, user_id: String(index), timestamp: nowUnix - 60 + index });
    }
    await storeChatMessageEmbeddingBatched({ message_id: 'not-a-uuid', channel_id: A, message: 'never stored', username: 'x', user_id: 'x', timestamp: nowUnix });
    const end = Date.now() + 15000;
    while ((await client.count(CHAT, { exact: true })).count < chat.length && Date.now() < end) await sleep(100);
    assert.equal((await client.count(CHAT, { exact: true })).count, chat.length, 'all valid messages stored, the invalid ID skipped');
    const [stored] = await client.retrieve(CHAT, { ids: [ids[0]], with_payload: true });
    assert.equal(stored.id, ids[0]);
    assert.equal(stored.payload.message_id, ids[0]);
    assert.equal(stored.payload.channel_id, A);
    // A point written by the previous code during the cutover (numeric ID, no message_id) still reads fine.
    await client.upsert(CHAT, { wait: true, points: [{ id: 123456789, vector: along(1, 0.2), payload: {
        channel_id: A, username: 'legacy', user_id: 'legacy', message: 'legacy point', timestamp: nowUnix - 30, language: 'en' } }] });
});

await group('combined search: meaning thresholds kept, keyword hits fused, channel-scoped, deduped', async () => {
    VECTORS.set('zugzwang chess', unit(1));
    const result = await retrieveSemanticChatContext({ channelID: A, query: 'zugzwang chess', limit: 6 });
    assert.equal(result.error, false, result.message);
    assert.equal(result.selectedPass, 'high');
    const messages = result.items.map(item => item.message.trim());
    assert.deepEqual([...messages].sort(), ['I love chess openings', 'chess tournament tonight', 'zugzwang is a chess word']);
    assert(result.items.every(item => item.channel_id === A && item.score >= 0.75), 'cosine scores, primary threshold');
    assert(result.items.every(item => item.score <= 1.01 && item.fused_score < 0.1), 'items carry cosine, not fused, scores');
    assert.equal(result.items.find(item => item.message.startsWith('zugzwang')).keyword_match, true);
    assert.equal(messages[0], 'zugzwang is a chess word', 'the meaning + rare-keyword match ranks first');

    VECTORS.set('pizza margherita', unit(1));
    const hybrid = await hybridSearch(client, { collection: CHAT, embedding: unit(1), text: 'pizza margherita',
        textFields: ['message'], filter: { must: [{ key: 'channel_id', match: { value: A } }] },
        idfCorpus: { must: [{ key: 'channel_id', match: { value: A } }] }, limit: 4, minScore: 0.69 });
    const keywordOnly = hybrid.candidates.find(candidate => String(candidate.payload.message).startsWith('pizza margherita'));
    assert(keywordOnly, 'a keyword hit outside the meaning top 4 is still found');
    assert.equal(keywordOnly.denseRank, undefined);
    assert(Math.abs(keywordOnly.cosine - 0.71) < 0.02, `keyword-only hit has its own cosine (${keywordOnly.cosine})`);
    assert(!hybrid.candidates.some(candidate => String(candidate.payload.message).startsWith('unrelated')), 'below the threshold stays out');

    VECTORS.set('pizza party', unit(1));
    const fallback = await retrieveSemanticChatContext({ channelID: A, query: 'pizza party', limit: 2, primaryMinScore: 0.9, fallbackMinScore: 0.69 });
    assert.equal(fallback.selectedPass, 'fallback');
    assert.equal(fallback.items[0].message.trim(), 'pizza party later', 'fallback pass ranks the keyword + meaning match first');
    assert.deepEqual(fallback.passResults.map(pass => pass.pass), ['high', 'fallback']);
});

await group('BM25 statistics are computed per channel', async () => {
    const filter = { must: [{ key: 'channel_id', match: { value: A } }] };
    const query = corpus => client.query(CHAT, { query: { text: 'zugzwang' }, using: 'message', filter, limit: 5,
        ...(corpus ? { params: { idf: { corpus: filter } } } : {}) });
    const scoped = await query(true), global = await query(false);
    assert.equal(scoped.points.length, 1);
    assert(scoped.points.every(point => point.id === ids[3]));
    // Channel B uses "zugzwang" a lot, which lowers the global IDF but not channel A's.
    assert(scoped.points[0].score > global.points[0].score, `${scoped.points[0].score} > ${global.points[0].score}`);
});

await group('chat window: ordered by timestamp; a larger window is spread over its whole span', async () => {
    const W = 'it-channel-window', start = 10_000;
    await client.upsert(CHAT, { wait: true, points: Array.from({ length: 60 }, (_, index) => ({ id: randomUUID(), vector: along(5, 0.5),
        payload: { channel_id: W, username: 'w', user_id: 'w', message: `window ${index}`, timestamp: start + (59 - index), language: 'en' } })) });
    const all = await retrieveChannelChatWindow({ channelID: W, fromUnix: start, toUnix: start + 59, limit: 100 });
    assert.equal(all.error, false);
    assert.deepEqual(all.items.map(item => item.timestamp), Array.from({ length: 60 }, (_, index) => start + index));
    const spread = await retrieveChannelChatWindow({ channelID: W, fromUnix: start, toUnix: start + 59, limit: 12 });
    assert.equal(spread.total, 60);
    assert.deepEqual(spread.items.map(item => item.timestamp), [...Array.from({ length: 11 }, (_, index) => start + index * 5), start + 59], 'spread over the stream, ending with its last message');
    const legacy = await retrieveChannelChatWindow({ channelID: A, fromUnix: nowUnix - 120, toUnix: nowUnix, limit: 50 });
    assert(legacy.items.some(item => item.message === 'legacy point'), 'numeric-ID points from the cutover are read too');
});

await group('memories: hybrid recall with the passive rule, explicit cut and subject scope', async () => {
    const memories = [
        { id: 1, channel: A, scope: 'channel', summary: 'Alex streams chess on Fridays', cosine: 0.80 },
        { id: 2, channel: A, scope: 'channel', summary: 'Community night happens monthly', cosine: 0.58 },
        { id: 3, channel: A, scope: 'channel', summary: 'Viewers love the blue hat', cosine: 0.60 },
        { id: 4, channel: A, scope: 'user', summary: 'Sam likes community events', cosine: 0.80 },
        { id: 5, channel: B, scope: 'channel', summary: 'Community night in another channel', cosine: 0.95 },
        { id: 6, channel: A, scope: 'channel', summary: 'Community garden project', cosine: 0.40 },
    ];
    for (const memory of memories) {
        const content = `${memory.summary}.`;
        VECTORS.set(`${memory.summary}\n${content}`, along(2, memory.cosine));
        const result = await upsertChannelMemoryEmbedding({ qdrantPointID: memory.id, memoryId: `memory-${memory.id}`, channelID: memory.channel,
            memoryType: 'channel_lore', status: 'confirmed', risk: 'low', confidence: 0.9, subjectScope: memory.scope,
            content, summary: memory.summary, createdAtUnix: nowUnix, updatedAtUnix: nowUnix });
        assert.equal(result.error, false, result.message);
    }
    // "the" is shared with the unrelated "blue hat" memory: a stopword must not count as a keyword match.
    VECTORS.set('When is the community night?', unit(2));
    const ids = items => items.map(item => item.memory_id).sort();
    const passive = await retrieveChannelMemoryContext({ channelID: A, query: 'When is the community night?', limit: 6 });
    assert.equal(passive.error, false, passive.message);
    assert.deepEqual(ids(passive.items), ['memory-1', 'memory-2'], 'strong match, or 0.45+ with a keyword match (stopwords do not count)');
    assert.equal(passive.items.find(item => item.memory_id === 'memory-1').keyword_match, false);
    assert.equal(passive.items.find(item => item.memory_id === 'memory-2').keyword_match, true);
    const any = await retrieveChannelMemoryContext({ channelID: A, query: 'When is the community night?', limit: 6, subjectScope: 'any' });
    assert.deepEqual(ids(any.items), ['memory-1', 'memory-2', 'memory-4']);
    const explicit = await retrieveChannelMemoryContext({ channelID: A, query: 'When is the community night?', limit: 6, mode: 'explicit' });
    assert.deepEqual(ids(explicit.items), ['memory-1', 'memory-2', 'memory-3'], 'explicit recall: cosine >= 0.55, no keyword gate');
    assert(explicit.items.every(item => item.score >= 0.55 && item.channel_id === A));
});

await group('retention: per-tier cutoffs, count then delete, unresolved tiers skipped', async () => {
    const tiers = { 'it-ret-free': 'free', 'it-ret-premium': 'premium', 'it-ret-pro': 'pro', 'it-ret-error': null };
    const ages = [10, 20, 50, 130];
    const points = [];
    for (const channel of Object.keys(tiers)) for (const age of ages) points.push({ id: randomUUID(), vector: along(6, 0.5),
        payload: { channel_id: channel, username: 'r', user_id: 'r', message: `age ${age}`, timestamp: nowUnix - age * 86_400, language: 'en' } });
    await client.upsert(CHAT, { wait: true, points });
    const { channels } = await retention.listChatLogChannels(client);
    for (const channel of [A, B, ...Object.keys(tiers)]) assert(channels.includes(channel), channel);
    // Paging with `except` over the real tenant index lists the same channels.
    assert.deepEqual(await retention.listChatLogChannels(client, 2), { channels, truncated: false });
    const now = new Date(nowUnix * 1000);
    const resolve = async channel => { if (tiers[channel] === null) throw new Error('Polar unreachable'); return tiers[channel] || 'free'; };
    const outcomes = {};
    for (const channel of Object.keys(tiers)) outcomes[channel] = await retention.processRetentionChannel(client, channel, now, resolve);
    assert.equal(outcomes['it-ret-free'].result.deleted, 3);
    assert.equal(outcomes['it-ret-premium'].result.deleted, 2);
    assert.equal(outcomes['it-ret-pro'].result.deleted, 1);
    assert.match(outcomes['it-ret-error'].skipped, /^tier:/);
    const left = async channel => (await client.count(CHAT, { exact: true, filter: { must: [{ key: 'channel_id', match: { value: channel } }] } })).count;
    assert.deepEqual([await left('it-ret-free'), await left('it-ret-premium'), await left('it-ret-pro'), await left('it-ret-error')], [1, 2, 3, 4]);
    // Recent chat in other channels is untouched by a free-tier run.
    assert.equal((await retention.processRetentionChannel(client, A, now, async () => 'free')).result.deleted, 0);
});

console.log(`qdrant-integration: ${passed.length} groups passed`);
process.exit(0);
