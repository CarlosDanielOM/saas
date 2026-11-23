// Read-only production check of the Qdrant 1.20 code paths in a deployed dimabot container:
//   docker exec -i dima-cron node --input-type=module - < ops/checks/qdrant-live.mjs
// Picks the channel with the most chat points on the server and a channel with confirmed memories,
// then runs the real chat window, combined chat search and memory recall. Queries use the real
// embeddings service. It prints counts, scores and IDs only, never chat or memory text.
import assert from 'node:assert/strict';

const load = file => import(`/app/dist/${file}`);
const { getQdrantConnection } = await load('utils/databases/qdrant.database.js');
const { getMongoDBConnection } = await load('utils/databases/mongodb.database.js');
const { retrieveChannelChatWindow } = await load('utils/qdrant/functions/chat_logs/retrieve_chat_window.qdrant.js');
const { retrieveSemanticChatContext } = await load('utils/qdrant/functions/chat_logs/retrieve_chat_context.qdrant.js');
const { retrieveChannelMemoryContext } = await load('utils/qdrant/functions/memory/retrieve_memory_context.qdrant.js');
const { ChannelAIMemorySchema } = await load('schemas/channel_ai_memory.schema.js');

const client = await getQdrantConnection('qdrant-live-check');
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

// Chat points written since the switch.
const total = (await client.count('twitch_chat_logs', { exact: true })).count;
const facet = await client.facet('twitch_chat_logs', { key: 'channel_id', limit: 5, exact: true });
assert(facet.hits.length > 0, 'no chat points yet');
const recent = await client.scroll('twitch_chat_logs', { limit: 50, with_payload: ['message_id', 'channel_id', 'timestamp'],
    order_by: { key: 'timestamp', direction: 'desc' } });
const uuidPoints = recent.points.filter(point => UUID.test(String(point.id)) && point.payload?.message_id === point.id).length;
console.log(JSON.stringify({ chatPoints: total, channels: facet.hits.length, newest50: { uuidWithMessageId: uuidPoints, other: recent.points.length - uuidPoints },
    newestAt: new Date(Number(recent.points[0]?.payload?.timestamp) * 1000).toISOString() }));

const channelID = String(facet.hits[0].value);
const now = Math.floor(Date.now() / 1000);
const window = await retrieveChannelChatWindow({ channelID, fromUnix: now - 6 * 3600, toUnix: now, limit: 250 });
assert.equal(window.error, false, window.message);
const ordered = window.items.every((item, index, items) => index === 0 || items[index - 1].timestamp <= item.timestamp);
console.log(JSON.stringify({ chatWindow: { channelHits: facet.hits[0].count, stored: window.total, returned: window.items.length, ordered } }));
assert(ordered && window.items.length > 0);

const sample = window.items.at(-1);
const search = await retrieveSemanticChatContext({ channelID, query: sample.message, limit: 6 });
assert.equal(search.error, false, search.message);
console.log(JSON.stringify({ chatSearch: { pass: search.selectedPass, items: search.items.length,
    keywordMatches: search.items.filter(item => item.keyword_match).length,
    cosine: search.items.map(item => Number(item.score.toFixed(3))), sameChannel: search.items.every(item => item.channel_id === channelID) } }));
assert(search.items.every(item => item.channel_id === channelID && item.score >= 0.69));

// Memory recall on a channel with confirmed memories.
await getMongoDBConnection('qdrant-live-check');
const memoryChannel = (await ChannelAIMemorySchema.aggregate([{ $match: { status: 'confirmed', 'subject.scope': 'channel' } },
    { $group: { _id: '$channelID', n: { $sum: 1 } } }, { $sort: { n: -1 } }, { $limit: 1 }]))[0]?._id;
assert(memoryChannel, 'no confirmed channel memories');
const memory = await ChannelAIMemorySchema.findOne({ channelID: memoryChannel, status: 'confirmed', 'subject.scope': 'channel' }).sort({ updatedAt: -1 }).lean();
for (const mode of ['passive', 'explicit']) {
    const recall = await retrieveChannelMemoryContext({ channelID: memoryChannel, query: memory.summary, limit: 4, mode });
    assert.equal(recall.error, false, recall.message);
    const found = recall.items.find(item => item.memory_id === String(memory._id));
    console.log(JSON.stringify({ memoryRecall: { mode, items: recall.items.length, foundQueriedMemory: Boolean(found), cosine: found ? Number(found.score.toFixed(3)) : null,
        keywordMatches: recall.items.filter(item => item.keyword_match).length, sameChannel: recall.items.every(item => item.channel_id === memoryChannel) } }));
    assert(found, `${mode}: the memory queried by its own summary is returned`);
}
process.exit(0);
