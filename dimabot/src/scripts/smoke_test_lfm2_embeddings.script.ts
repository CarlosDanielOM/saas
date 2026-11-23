/**
 * E2E smoke test: generate an embedding via the LFM2 service through
 * the real dimabot code path, then verify the resulting vector is
 * stored in Qdrant with the right dimension and L2 norm. The test point
 * is deleted again at the end.
 *
 * Run from the dimabot/ directory:
 *   npx tsx src/scripts/smoke_test_lfm2_embeddings.script.ts
 */
import { randomUUID } from 'node:crypto';
import { generateEmbedding } from '../utils/ai/lfm2_embeddings/index.js';
import { getQdrantConnection } from '../utils/databases/qdrant.database.js';
import { buildChatLogPoint, CHAT_LOGS_COLLECTION } from '../utils/qdrant/functions/chat_logs/chat_log_point.qdrant.js';

async function main() {
    const testMessage = `LFM2.5 embeddings smoke test ${Date.now()}`;
    const messageID = randomUUID();

    console.log('Step 1: Direct embedding generation (no DB) ...');
    const direct = await generateEmbedding(testMessage, 'lfm2.5-embedding-350m', 'document');
    if (direct.error || !direct.embedding) {
        console.error('FAIL: direct embedding failed:', direct.message);
        process.exit(1);
    }
    const norm = Math.sqrt(direct.embedding.reduce((s, x) => s + x * x, 0));
    console.log(`  model:   ${direct.model}`);
    console.log(`  dim:     ${direct.embedding.length}`);
    console.log(`  L2 norm: ${norm.toFixed(4)}`);
    if (direct.embedding.length !== 1024) {
        console.error(`FAIL: expected 1024-dim, got ${direct.embedding.length}`);
        process.exit(1);
    }
    if (Math.abs(norm - 1.0) > 0.01) {
        console.error(`FAIL: L2 norm is ${norm}, expected ~1.0`);
        process.exit(1);
    }

    console.log('Step 2: Chat point builder -> Qdrant ...');
    const qc = await getQdrantConnection('smoke-test');
    const point = buildChatLogPoint({
        message_id: messageID,
        channel_id: 'smoke-test-channel',
        channel_name: 'smoke-test',
        message: testMessage,
        username: 'smoke',
        user_id: 'smoke-test-user',
        timestamp: Math.floor(Date.now() / 1000),
    }, direct.embedding);
    await qc.upsert(CHAT_LOGS_COLLECTION, { wait: true, points: [point] });

    try {
        console.log('Step 3: Verify vector exists in Qdrant ...');
        const pts = await qc.retrieve(CHAT_LOGS_COLLECTION, { ids: [messageID], with_vector: true, with_payload: true });
        if (!pts || pts.length === 0) {
            console.error(`FAIL: point ${messageID} not found in Qdrant`);
            process.exitCode = 1;
            return;
        }
        const stored = pts[0];
        const storedVec = stored.vector as number[];
        const storedNorm = Math.sqrt(storedVec.reduce((s, x) => s + x * x, 0));
        console.log(`  point id:     ${stored.id}`);
        console.log(`  vector dim:   ${storedVec.length}`);
        console.log(`  L2 norm:      ${storedNorm.toFixed(4)}`);
        console.log(`  payload msg:  ${(stored.payload as { message?: string })?.message}`);
        if (storedVec.length !== 1024) {
            console.error(`FAIL: Qdrant vector is ${storedVec.length}-dim, expected 1024`);
            process.exitCode = 1;
            return;
        }
        // turbo8 storage keeps 8 bits per dimension, so the norm is close to, not exactly, 1.
        if (Math.abs(storedNorm - 1.0) > 0.05) {
            console.error(`FAIL: stored L2 norm is ${storedNorm}, expected ~1.0`);
            process.exitCode = 1;
            return;
        }
        console.log('\nOK: end-to-end LFM2.5 embeddings -> Qdrant verified.');
    } finally {
        await qc.delete(CHAT_LOGS_COLLECTION, { wait: true, points: [messageID] });
    }
}

main().then(() => process.exit(process.exitCode || 0)).catch((err) => {
    console.error('FATAL:', err);
    process.exit(1);
});
