import type { IQdrantCollectionOptions } from "../../../../interfaces/qdrant/collections.interface.js";

/** Confirmed channel memories; point IDs are stored on the Mongo memory (`qdrantPointID`). */
export const TwitchChannelMemoriesQdrantCollection: IQdrantCollectionOptions = {
    collection_name: 'twitch_channel_memories',
    vectors: {
        size: 1024,
        distance: 'Cosine',
        datatype: 'turbo8',
        memory: 'cached',
    },
    hnsw_config: {
        m: 0,
        payload_m: 16,
    },
    payload_indexes: [
        { field_name: 'channel_id', field_schema: { type: 'keyword', is_tenant: true } },
        { field_name: 'status', field_schema: { type: 'keyword' } },
        { field_name: 'subject_scope', field_schema: { type: 'keyword' } },
        // Stopwords keep words like "the" or "de" from counting as a keyword match in the passive recall rule.
        { field_name: 'content', field_schema: { type: 'text', tokenizer: 'multilingual', lowercase: true, stopwords: { languages: ['english', 'spanish'] }, scoring: { type: 'bm25' } } },
        { field_name: 'summary', field_schema: { type: 'text', tokenizer: 'multilingual', lowercase: true, stopwords: { languages: ['english', 'spanish'] }, scoring: { type: 'bm25' } } },
    ],
};
