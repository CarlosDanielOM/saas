// Read-only Qdrant check for the api, bot, cron and analytics containers after a Qdrant configuration change.
// It connects with the service's own settings (QDRANT_HOST/QDRANT_PORT/QDRANT_API_KEY for dimabot,
// QDRANT_URL/QDRANT_API_KEY for dima-analytics), requires Qdrant 1.20, requires that the server refuses
// requests without the key, and checks what that service uses:
//   - dimabot: both collections exist with the 1.20 layout (turbo8 vectors, m 0 + payload_m 16, tenant index,
//     BM25 text indexes, timestamp index);
//   - analytics: /metrics answers with Prometheus text.
// It prints the host, port, version and point counts, never the key.
//
//   scripts/saas-ops config-apply RUN --check ops/checks/qdrant-server.mjs     (piped into the new container)
import assert from 'node:assert/strict';

const env = process.env;
const key = env.QDRANT_API_KEY || '';
const base = env.QDRANT_HOST
    ? `http://${env.QDRANT_HOST}:${env.QDRANT_PORT || 6333}`
    : String(env.QDRANT_URL || '').replace(/\/$/, '');
assert(base, 'no Qdrant settings in this container (QDRANT_HOST or QDRANT_URL)');
assert(key, 'QDRANT_API_KEY is empty');
const target = new URL(base);
const get = async (path, withKey = true) => {
    const response = await fetch(`${base}${path}`, { headers: withKey ? { 'api-key': key } : {}, signal: AbortSignal.timeout(5000) });
    return { status: response.status, text: await response.text() };
};

const root = await get('/');
assert.equal(root.status, 200, `GET / answered ${root.status}`);
const version = JSON.parse(root.text).version;
assert.match(String(version), /^1\.20\./, `expected Qdrant 1.20.x, got ${version}`);
assert.equal((await get('/collections', false)).status, 401, 'the server must refuse requests without the API key');

if (env.QDRANT_HOST) {
    for (const name of ['twitch_chat_logs', 'twitch_channel_memories']) {
        const response = await get(`/collections/${name}`);
        assert.equal(response.status, 200, `${name} is missing (${response.status})`);
        const info = JSON.parse(response.text).result;
        assert.equal(info.config.params.vectors.datatype, 'turbo8', `${name} vectors`);
        assert.equal(info.config.hnsw_config.m, 0, `${name} hnsw m`);
        assert.equal(info.config.hnsw_config.payload_m, 16, `${name} payload_m`);
        assert.equal(info.payload_schema?.channel_id?.params?.is_tenant, true, `${name} channel_id tenant index`);
        // The text fields the combined search ranks with BM25.
        for (const field of name === 'twitch_chat_logs' ? ['message'] : ['summary', 'content']) {
            const params = info.payload_schema?.[field]?.params || {};
            assert.equal(params.tokenizer, 'multilingual', `${name}.${field} tokenizer`);
            assert.equal(params.scoring?.type, 'bm25', `${name}.${field} BM25 scoring`);
            assert.deepEqual([...(params.stopwords?.languages || [])].sort(), ['english', 'spanish'], `${name}.${field} stopwords`);
        }
        if (name === 'twitch_chat_logs') assert.equal(info.payload_schema?.timestamp?.data_type, 'integer', 'timestamp index for order_by');
        console.log(`${name}: ${info.points_count} points, status ${info.status}`);
    }
} else {
    const metrics = await get('/metrics');
    assert.equal(metrics.status, 200, `/metrics answered ${metrics.status}`);
    assert.match(metrics.text, /^# (HELP|TYPE) /m, '/metrics is not Prometheus text');
    console.log(`/metrics: ${metrics.text.split('\n').filter(line => line && !line.startsWith('#')).length} samples`);
}
console.log(`Qdrant ${version} at ${target.hostname}:${target.port || (target.protocol === 'https:' ? 443 : 80)}`);
