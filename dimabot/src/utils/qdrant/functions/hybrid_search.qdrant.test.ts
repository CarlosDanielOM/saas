import assert from 'node:assert/strict';
import test from 'node:test';
import { RRF_K, buildHybridSearches, hybridSearch, mergeHybridResults } from './hybrid_search.qdrant.js';
import { selectChatPass } from './chat_logs/retrieve_chat_context.qdrant.js';
import { selectMemoryItems } from './memory/retrieve_memory_context.qdrant.js';
import { allocateSliceQuotas, planWindowSlices, retrieveChannelChatWindow } from './chat_logs/retrieve_chat_window.qdrant.js';
import { buildChatLogPoint, isChatMessagePointId } from './chat_logs/chat_log_point.qdrant.js';

const filter = { must: [{ key: 'channel_id', match: { value: 'c1' } }] };
const base = { collection: 'x', embedding: [1, 0], text: 'chess pizza', textFields: ['message'], filter, idfCorpus: filter, limit: 5, minScore: 0.69 };
const point = (id: string, score: number, payload: Record<string, unknown> = {}) => ({ id, version: 1, score, payload });

test('one batch: meaning search, BM25 per field with channel IDF, and the BM25 hits re-scored by meaning', () => {
    const searches = buildHybridSearches({ ...base, textFields: ['summary', 'content'] });
    assert.equal(searches.length, 4);
    assert.deepEqual(searches[0], { query: [1, 0], filter, limit: 5, score_threshold: 0.69, with_payload: true, with_vector: false });
    assert.deepEqual(searches[1], { query: { text: 'chess pizza' }, using: 'summary', filter, params: { idf: { corpus: filter } }, limit: 5, with_payload: true, with_vector: false });
    assert.equal(searches[2].using, 'content');
    assert.equal(searches[3].score_threshold, 0.69);
    assert.deepEqual(searches[3].query, [1, 0]);
    assert.deepEqual((searches[3].prefetch as unknown[]).map((prefetch) => (prefetch as { using: string }).using), ['summary', 'content']);
    assert.equal(buildHybridSearches({ ...base, text: '  ?! ' }).length, 1, 'no searchable words: meaning search only');
});

test('RRF orders candidates; every candidate keeps its cosine; keyword-only hits use the re-scored cosine', () => {
    const responses = [
        { points: [point('d1', 0.9, { message: 'dense only' }), point('both', 0.8, { message: 'both lists' })] },
        { points: [point('both', 7.1, { message: 'both lists' }), point('kw-high', 6.0, { message: 'keyword high' }), point('kw-low', 5.0, { message: 'keyword low' })] },
        // Re-scored list: kw-low is under the threshold so Qdrant did not return it.
        { points: [point('both', 0.8), point('kw-high', 0.71)] },
    ];
    const merged = mergeHybridResults(responses, 1, 0.69);
    assert.deepEqual(merged.candidates.map((candidate) => candidate.id), ['both', 'd1', 'kw-high']);
    assert.deepEqual(merged.candidates.map((candidate) => candidate.cosine), [0.8, 0.9, 0.71]);
    assert.equal(merged.candidates[0].fusedScore, 1 / (RRF_K + 2) + 1 / (RRF_K + 1));
    assert.equal(merged.candidates[2].payload.message, 'keyword high');
    assert.equal(merged.denseMatches, 2);
    assert.equal(merged.keywordMatches, 3);
});

test('chat passes: primary threshold first, fallback only when it is empty, dedupe and tier limit kept', () => {
    const responses = [
        { points: [point('a', 0.8, { channel_id: 'c1', message: 'same text', timestamp: 1 }), point('b', 0.78, { channel_id: 'c1', message: 'same text', timestamp: 2 }),
            point('c', 0.72, { channel_id: 'c1', message: 'fallback only', timestamp: 3 }), point('d', 0.71, { channel_id: 'c1', message: 'ok', timestamp: 4 })] },
        { points: [point('c', 3, { channel_id: 'c1', message: 'fallback only', timestamp: 3 })] },
        { points: [point('c', 0.72)] },
    ];
    const { candidates } = mergeHybridResults(responses, 1, 0.69);
    const high = selectChatPass('c1', candidates, 0.75, 5);
    assert.equal(high.raw, 2);
    assert.deepEqual(high.items.map((item) => item.message), ['same text'], 'deduped by message, < 3 characters dropped');
    assert.equal(high.items[0].score, 0.8);
    const fallback = selectChatPass('c1', candidates, 0.7, 1);
    assert.deepEqual(fallback.items.map((item) => [item.message, item.keyword_match]), [['fallback only', true]], 'keyword+meaning ranks first; limit kept');
});

test('memory: passive recall keeps cosine >= 0.72, or >= 0.45 with a keyword match; explicit keeps the cosine cut only', () => {
    const memory = (id: string, score: number) => point(id, score, { channel_id: 'c1', memory_id: id, status: 'confirmed', content: id, summary: id, updated_at: 1 });
    const responses = [
        { points: [memory('strong', 0.75), memory('weak-no-kw', 0.6), memory('weak-kw', 0.5)] },
        { points: [memory('weak-kw', 4)] },
        { points: [memory('kw-only', 2)] },
        { points: [memory('kw-only', 0.46), memory('weak-kw', 0.5)] },
    ];
    const { candidates } = mergeHybridResults(responses, 2, 0.45);
    const passive = selectMemoryItems(candidates, { channelID: 'c1', limit: 10, minScore: 0.45, passiveGate: true });
    assert.deepEqual(passive.map((item) => item.memory_id).sort(), ['kw-only', 'strong', 'weak-kw']);
    assert.equal(passive.find((item) => item.memory_id === 'kw-only')?.score, 0.46);
    const explicit = selectMemoryItems(candidates, { channelID: 'c1', limit: 10, minScore: 0.55, passiveGate: false });
    assert.deepEqual(explicit.map((item) => item.memory_id).sort(), ['strong', 'weak-no-kw']);
    const otherChannel = selectMemoryItems(candidates, { channelID: 'c2', limit: 10, minScore: 0.45, passiveGate: false });
    assert.equal(otherChannel.length, 0);
});

test('hybridSearch refuses a batch answer of the wrong length', async () => {
    await assert.rejects(hybridSearch({ queryBatch: async () => [{ points: [] }] } as never, base), /1 results for 3 searches/);
});

test('chat window: a full window is read in time order; a larger one is spread over the stream', async () => {
    assert.deepEqual(planWindowSlices(100, 111, 6).map((slice) => [slice.gte, slice.lt ?? slice.lte]),
        [[100, 102], [102, 104], [104, 106], [106, 108], [108, 110], [110, 111]]);
    assert.equal(planWindowSlices(0, 3599, 250).length, 12);
    assert.deepEqual(allocateSliceQuotas([10, 10, 10], 6), [2, 2, 2]);
    assert.deepEqual(allocateSliceQuotas([0, 300, 1, 0], 250), [0, 249, 1, 0], 'a quiet slice gives its share to the busy one');
    assert.deepEqual(allocateSliceQuotas([3, 3], 10), [3, 3]);
    assert.equal(allocateSliceQuotas([5, 7, 1, 90, 0, 40], 100).reduce((sum, quota) => sum + quota, 0), 100);

    const scrolls: unknown[] = [];
    let stored = Array.from({ length: 30 }, (_, index) => ({ id: index, payload: { channel_id: 'c1', message: `m${index}`, timestamp: 1000 + index } }));
    type Range = { gte: number; lt?: number; lte?: number };
    const inRange = (timestamp: number, range: Range) => timestamp >= range.gte && (range.lt === undefined || timestamp < range.lt)
        && (range.lte === undefined || timestamp <= range.lte);
    const client = {
        count: async (_: string, args: { filter: { must: Array<{ range?: Range }> } }) =>
            ({ count: stored.filter((p) => inRange(p.payload.timestamp, args.filter.must[1].range!)).length }),
        scroll: async (_: string, args: { order_by: { direction: 'asc' | 'desc' }; limit: number; filter: { must: Array<{ range?: Range }> } }) => {
            scrolls.push(args.order_by);
            const sign = args.order_by.direction === 'desc' ? -1 : 1;
            const points = stored.filter((p) => inRange(p.payload.timestamp, args.filter.must[1].range!))
                .sort((a, b) => sign * (a.payload.timestamp - b.payload.timestamp)).slice(0, args.limit);
            return { points, next_page_offset: null };
        },
    };
    const small = await retrieveChannelChatWindow({ channelID: 'c1', fromUnix: 1000, toUnix: 1029, limit: 50 }, client as never);
    assert.equal(small.items.length, 30);
    assert.deepEqual(scrolls, [{ key: 'timestamp', direction: 'asc' }]);
    const spread = await retrieveChannelChatWindow({ channelID: 'c1', fromUnix: 1000, toUnix: 1029, limit: 6 }, client as never);
    assert.equal(spread.total, 30);
    assert.deepEqual(spread.items.map((item) => item.timestamp), [1000, 1005, 1010, 1015, 1020, 1029], 'the last slice gives its newest message');

    // A stream whose chat all happened in its last minutes still returns `limit` messages.
    stored = Array.from({ length: 300 }, (_, index) => ({ id: index, payload: { channel_id: 'c1', message: `late${index}`, timestamp: 3500 + (index % 100) } }));
    const late = await retrieveChannelChatWindow({ channelID: 'c1', fromUnix: 1, toUnix: 3600, limit: 250 }, client as never);
    assert.equal(late.error, false);
    assert.equal(late.items.length, 250);

    // A quiet end: the last messages are not in the last time slice, but the stream's last message still comes back.
    stored = [104, 105, 106, 107].map((timestamp) => ({ id: timestamp, payload: { channel_id: 'c1', message: `q${timestamp}`, timestamp } }));
    const quietTail = await retrieveChannelChatWindow({ channelID: 'c1', fromUnix: 100, toUnix: 159, limit: 3 }, client as never);
    assert.equal(quietTail.items.at(-1)?.timestamp, 107);
    assert.equal(quietTail.items.length, 3);
});

test('chat points use the EventSub message_id as ID and payload field', () => {
    const messageID = '5F6B3C1E-1B2A-4C3D-9E8F-0123456789AB';
    assert.equal(isChatMessagePointId(messageID), true);
    assert.equal(isChatMessagePointId('12345'), false);
    assert.equal(isChatMessagePointId(undefined), false);
    const built = buildChatLogPoint({ message_id: messageID, channel_id: 'c1', message: 'hola a todos', username: 'u', user_id: '1', timestamp: 5, language: 'es' }, [0.1]);
    assert.equal(built.id, messageID.toLowerCase());
    assert.equal(built.payload.message_id, messageID.toLowerCase());
    assert.equal(built.payload.timestamp, 5);
});
