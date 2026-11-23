import { error, warn } from '../../../logger.js';
import EmbeddingBatcher from '../../../../classes/embedding_batcher.class.js';
import type { IChatMessageData } from './chat_log_point.qdrant.js';

export type { IChatMessageData } from './chat_log_point.qdrant.js';

export async function storeChatMessageEmbeddingBatched(data: IChatMessageData): Promise<void> {
    try {
        if (!data.message || data.message.trim().length === 0) {
            return;
        }
        // One invalid ID would make Qdrant reject the whole batch, so the batcher never queues it.
        if (!EmbeddingBatcher.addMessage({ ...data })) {
            void warn({
                message: 'Chat message not stored in Qdrant: message_id is not a UUID',
                channel_id: data.channel_id,
                user_id: data.user_id
            }, { channelId: data.channel_id, destination: 'cache' });
        }
    } catch (err) {
        error({
            message: 'Error adding message to embedding batcher',
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channel_id: data.channel_id,
            username: data.username,
            user_id: data.user_id,
            chatMessage: data.message.substring(0, 100)
        });
    }
}
