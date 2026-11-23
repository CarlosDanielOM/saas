import type { QdrantClient } from "@qdrant/qdrant-js";
import type { IQdrantCollectionIndexOptions, IQdrantCollectionOptions } from "../../../../interfaces/qdrant/collections.interface.js";
import type { IReturn } from "../../../../interfaces/tbd/return.interface.js";
import { getQdrantConnection } from "../../../databases/qdrant.database.js";

type CreateCollectionConfig = Parameters<QdrantClient['createCollection']>[1];

/** The create-collection body for a definition; quantization is sent only when the definition has one. */
export function buildQdrantCollectionConfig(collection: IQdrantCollectionOptions): CreateCollectionConfig {
    const config: CreateCollectionConfig = {
        vectors: {
            size: collection.vectors.size,
            distance: collection.vectors.distance,
            ...(collection.vectors.datatype ? { datatype: collection.vectors.datatype } : {}),
            ...(collection.vectors.memory ? { memory: collection.vectors.memory } : {}),
        },
    };
    if (collection.hnsw_config) config.hnsw_config = { ...collection.hnsw_config };
    if (collection.quantization_config) config.quantization_config = collection.quantization_config as CreateCollectionConfig['quantization_config'];
    return config;
}

type ExistingIndex = { data_type?: string; params?: Record<string, unknown> } | undefined;

/** Whether an existing index can serve the definition: same type and the parameters queries depend on. */
function indexMatches(index: IQdrantCollectionIndexOptions, existing: NonNullable<ExistingIndex>): boolean {
    const wanted = index.field_schema;
    const params = existing.params ?? {};
    if (existing.data_type !== wanted.type) return false;
    if (wanted.type === 'keyword') return !wanted.is_tenant || params.is_tenant === true;
    if (wanted.type !== 'text') return true;
    const languages = (value: unknown) => [...((value as { languages?: string[] } | undefined)?.languages ?? [])].sort().join(',');
    return (!wanted.tokenizer || params.tokenizer === wanted.tokenizer)
        && (wanted.lowercase === undefined || (params.lowercase ?? true) === wanted.lowercase)
        && (!wanted.stopwords || languages(params.stopwords) === languages(wanted.stopwords))
        && (!wanted.scoring || (params.scoring as { type?: string } | undefined)?.type === wanted.scoring.type);
}

/** Index fields of the definition that the collection lacks or holds with other settings. Exported for tests. */
export function missingPayloadIndexes(
    collection: IQdrantCollectionOptions,
    payloadSchema: Record<string, ExistingIndex> | null | undefined
): { missing: string[]; mismatched: string[] } {
    const missing: string[] = [], mismatched: string[] = [];
    for (const index of collection.payload_indexes) {
        const existing = payloadSchema?.[index.field_name];
        if (!existing) missing.push(index.field_name);
        else if (!indexMatches(index, existing)) mismatched.push(index.field_name);
    }
    return { missing, mismatched };
}

async function createIndexes(client: QdrantClient, collection: IQdrantCollectionOptions, fields?: string[]): Promise<void> {
    for (const index of collection.payload_indexes) {
        if (fields && !fields.includes(index.field_name)) continue;
        // The index parameters (tokenizer, tenant flag, memory tier, BM25) live inside field_schema.
        await client.createPayloadIndex(collection.collection_name, {
            wait: true,
            field_name: index.field_name,
            field_schema: index.field_schema,
        });
    }
}

/**
 * Creates a missing collection and then its payload indexes, before any data arrives (per-tenant
 * graphs are built only for indexes that exist when points are indexed). An existing collection is
 * not changed, except that an empty one missing some of its indexes (an interrupted creation) gets
 * them. A non-empty collection with missing or different indexes is reported as an error.
 */
export const createQdrantCollection = async (
    collection: IQdrantCollectionOptions,
    client?: QdrantClient
): Promise<IReturn<any>> => {
    const qdrantClient = client ?? await getQdrantConnection('createQdrantCollection');

    try {
        const exists = await qdrantClient.collectionExists(collection.collection_name);
        if (exists.exists) {
            const info = await qdrantClient.getCollection(collection.collection_name);
            // Qdrant always reports payload_schema; without it (a test stub) there is nothing to compare.
            const schema = info?.payload_schema && typeof info.payload_schema === 'object' ? info.payload_schema as Record<string, ExistingIndex> : null;
            const { missing, mismatched } = schema ? missingPayloadIndexes(collection, schema) : { missing: [], mismatched: [] };
            // Only a collection known to be empty is completed; an unknown point count is treated as data.
            if (mismatched.length || (missing.length && info.points_count !== 0)) {
                const reason = `Collection ${collection.collection_name} exists without the expected payload indexes`
                    + `${missing.length ? `; missing: ${missing.join(', ')}` : ''}${mismatched.length ? `; different settings: ${mismatched.join(', ')}` : ''}`;
                return { error: true, message: reason, reason, status: 500, type: 'collection_incomplete', data: { missing, mismatched } };
            }
            if (missing.length) {
                await createIndexes(qdrantClient, collection, missing);
                return {
                    error: false,
                    message: `Collection ${collection.collection_name} completed: created ${missing.join(', ')}`,
                    reason: null,
                    status: 201,
                    type: 'success',
                    data: { completed: missing }
                };
            }
            return {
                error: true,
                message: `Collection ${collection.collection_name} already exists`,
                reason: null,
                status: 409,
                type: 'collection_already_exists',
                data: null
            };
        }

        await qdrantClient.createCollection(collection.collection_name, buildQdrantCollectionConfig(collection));
        await createIndexes(qdrantClient, collection);

        return {
            error: false,
            message: `Collection ${collection.collection_name} created`,
            reason: null,
            status: 201,
            type: 'success',
            data: null
        };
    } catch (error) {
        console.error(`Error creating Qdrant collection ${collection.collection_name}`, error);
        return {
            error: true,
            message: `Error creating Qdrant collection ${collection.collection_name}`,
            reason: (error as Error).message,
            status: 500,
            type: 'error',
            data: null
        };
    }

}
