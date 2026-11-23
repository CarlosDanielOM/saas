import type { IQdrantCollectionOptions } from "../../../../interfaces/qdrant/collections.interface.js";

/**
 * Chat messages, one point per Twitch EventSub `message_id` (a UUID, also kept in the payload).
 * Every search filters by `channel_id`, so there is no global graph (`m: 0`): each channel gets
 * its own graph through the tenant index and `payload_m`.
 */
export const TwitchChatLogsQdrantCollection: IQdrantCollectionOptions = {
    collection_name: 'twitch_chat_logs',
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
        { field_name: 'timestamp', field_schema: { type: 'integer' } },
        {
            field_name: 'message',
            field_schema: {
                type: 'text',
                tokenizer: 'multilingual',
                lowercase: true,
                stopwords: { languages: ['english', 'spanish'] },
                scoring: { type: 'bm25' },
                memory: 'cached',
            },
        },
        // Kept for the planned streamer chat search; rarely read, so they stay on disk.
        { field_name: 'username', field_schema: { type: 'keyword', memory: 'cold' } },
        { field_name: 'user_id', field_schema: { type: 'keyword', memory: 'cold' } },
        { field_name: 'language', field_schema: { type: 'keyword', memory: 'cold' } },
    ],
};
