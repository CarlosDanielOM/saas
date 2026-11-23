/**
 * Creates the app's Qdrant collections on a server before any app connects to it, then prints
 * each collection's configuration and payload indexes. Existing collections are left untouched.
 *
 *   npx tsx src/scripts/create_qdrant_collections.script.ts --url http://10.10.0.22:6333 --key-file /path/to/key
 *
 * The API key is read from the file (mode 0600) inside this process; it never appears on a
 * command line or in the output. Without --key-file, QDRANT_API_KEY from the environment is used.
 */
import { readFileSync, statSync } from 'node:fs';
import { QdrantClient } from '@qdrant/qdrant-js';
import { QDRANT_COLLECTIONS } from '../config/qdrant/collections.js';
import { createQdrantCollection } from '../utils/qdrant/functions/collections/create.collecion.js';

function argument(name: string): string | undefined {
    const index = process.argv.indexOf(name);
    return index >= 0 ? process.argv[index + 1] : undefined;
}

function readKey(file: string): string {
    const mode = statSync(file).mode & 0o777;
    if (mode & 0o077) throw new Error(`Key file must not be readable by group or others (mode ${mode.toString(8)})`);
    const key = readFileSync(file, 'utf8').trim();
    if (!key) throw new Error('Key file is empty');
    return key;
}

async function main(): Promise<void> {
    const url = argument('--url');
    if (!url || !/^https?:\/\/[^\s/]+(:\d+)?\/?$/.test(url)) throw new Error('--url http://host:port is required');
    const keyFile = argument('--key-file');
    const apiKey = keyFile ? readKey(keyFile) : process.env.QDRANT_API_KEY;
    if (!apiKey) throw new Error('No API key: pass --key-file or set QDRANT_API_KEY');

    const client = new QdrantClient({ url: url.replace(/\/$/, ''), apiKey, checkCompatibility: false });
    const version = await client.versionInfo();
    console.log(`Qdrant ${version.version} at ${url}`);

    let failed = false;
    for (const definition of QDRANT_COLLECTIONS) {
        const result = await createQdrantCollection(definition, client);
        console.log(`${definition.collection_name}: ${result.status === 409 ? 'already exists, left unchanged' : result.message}${result.error && result.status !== 409 ? ` (${result.reason})` : ''}`);
        if (result.error && result.status !== 409) failed = true;
    }

    for (const definition of QDRANT_COLLECTIONS) {
        const info = await client.getCollection(definition.collection_name);
        console.log(JSON.stringify({
            collection: definition.collection_name,
            status: info.status,
            points: info.points_count,
            vectors: info.config.params.vectors,
            hnsw_config: info.config.hnsw_config,
            quantization_config: info.config.quantization_config ?? null,
            payload_schema: Object.fromEntries(Object.entries(info.payload_schema ?? {})
                .map(([field, schema]) => [field, (schema as { params?: unknown; data_type?: unknown }).params ?? (schema as { data_type?: unknown }).data_type])),
        }, null, 2));
    }
    if (failed) process.exitCode = 1;
}

main().then(() => process.exit(process.exitCode || 0)).catch((error) => {
    console.error('FATAL:', error instanceof Error ? error.message : String(error));
    process.exit(1);
});
