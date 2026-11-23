import assert from 'node:assert/strict';
import test from 'node:test';
import { TwitchChatLogsQdrantCollection } from '../../collections/twitch/message.qdrant.collection.js';
import { buildQdrantCollectionConfig, createQdrantCollection, missingPayloadIndexes } from './create.collecion.js';

const full: Record<string, { data_type: string; params: Record<string, unknown> }> = Object.fromEntries(TwitchChatLogsQdrantCollection.payload_indexes.map((index) =>
    [index.field_name, { data_type: index.field_schema.type, params: { ...index.field_schema } }]));

function fakeClient(state: { exists: boolean; points: number; schema: Record<string, { data_type: string; params?: Record<string, unknown> }> }) {
    const calls: Array<[string, unknown]> = [];
    return {
        calls,
        client: {
            collectionExists: async () => ({ exists: state.exists }),
            getCollection: async () => ({ points_count: state.points, payload_schema: state.schema }),
            createCollection: async (_: string, config: unknown) => { calls.push(['create', config]); return true; },
            createPayloadIndex: async (_: string, args: { field_name: string }) => { calls.push(['index', args]); return { status: 'completed' }; },
        } as never,
    };
}

test('a new collection is created with the full layout, then every index with its parameters inside field_schema', async () => {
    const { client, calls } = fakeClient({ exists: false, points: 0, schema: {} });
    assert.equal((await createQdrantCollection(TwitchChatLogsQdrantCollection, client)).status, 201);
    assert.deepEqual(calls[0], ['create', buildQdrantCollectionConfig(TwitchChatLogsQdrantCollection)]);
    assert.deepEqual(buildQdrantCollectionConfig(TwitchChatLogsQdrantCollection), {
        vectors: { size: 1024, distance: 'Cosine', datatype: 'turbo8', memory: 'cached' }, hnsw_config: { m: 0, payload_m: 16 } });
    const message = calls.find(([kind, args]) => kind === 'index' && (args as { field_name: string }).field_name === 'message')?.[1];
    assert.deepEqual(message, { wait: true, field_name: 'message', field_schema: { type: 'text', tokenizer: 'multilingual', lowercase: true,
        stopwords: { languages: ['english', 'spanish'] }, scoring: { type: 'bm25' }, memory: 'cached' } });
});

test('an existing complete collection is left alone', async () => {
    const { client, calls } = fakeClient({ exists: true, points: 10, schema: full });
    assert.equal((await createQdrantCollection(TwitchChatLogsQdrantCollection, client)).status, 409);
    assert.equal(calls.length, 0);
});

test('an interrupted creation is completed while empty, and reported once it holds data', async () => {
    const partial = { channel_id: full.channel_id };
    const empty = fakeClient({ exists: true, points: 0, schema: partial });
    const completed = await createQdrantCollection(TwitchChatLogsQdrantCollection, empty.client);
    assert.equal(completed.status, 201);
    assert.deepEqual(empty.calls.map(([, args]) => (args as { field_name: string }).field_name), ['timestamp', 'message', 'username', 'user_id', 'language']);

    const live = fakeClient({ exists: true, points: 5, schema: partial });
    const reported = await createQdrantCollection(TwitchChatLogsQdrantCollection, live.client);
    assert.equal(reported.status, 500);
    assert.match(String(reported.reason), /missing: timestamp, message/);
    assert.equal(live.calls.length, 0, 'a collection with data is never changed');
    assert.deepEqual(missingPayloadIndexes(TwitchChatLogsQdrantCollection, { ...full, timestamp: { data_type: 'keyword' } }), { missing: [], mismatched: ['timestamp'] });
    // The 1.17 layout: word tokenizer (the tokenizer was dropped), no BM25, no tenant flag.
    const old = { ...full, message: { data_type: 'text', params: { type: 'text', tokenizer: 'word' } }, channel_id: { data_type: 'keyword', params: { type: 'keyword' } } };
    assert.deepEqual(missingPayloadIndexes(TwitchChatLogsQdrantCollection, old), { missing: [], mismatched: ['channel_id', 'message'] });
    const oldClient = fakeClient({ exists: true, points: 0, schema: old });
    assert.equal((await createQdrantCollection(TwitchChatLogsQdrantCollection, oldClient.client)).status, 500, 'different settings are never accepted');
    assert.equal(oldClient.calls.length, 0);
    const noStopwords = { ...full, message: { data_type: 'text', params: { ...full.message.params, stopwords: { languages: ['english'] } } } };
    assert.deepEqual(missingPayloadIndexes(TwitchChatLogsQdrantCollection, noStopwords).mismatched, ['message']);
    const unknownCount = fakeClient({ exists: true, points: null as unknown as number, schema: partial });
    assert.equal((await createQdrantCollection(TwitchChatLogsQdrantCollection, unknownCount.client)).status, 500, 'unknown point count is not empty');
    const stub = fakeClient({ exists: true, points: undefined as unknown as number, schema: undefined as never });
    assert.equal((await createQdrantCollection(TwitchChatLogsQdrantCollection, stub.client)).status, 409, 'no metadata: left alone');
    assert.equal(stub.calls.length, 0);
});
