import { generateEmbeddings } from '../utils/ai/lfm2_embeddings/index.js';
import { EMBEDDING_MODELS } from '../utils/ai/constants.js';
import { getQdrantConnection } from '../utils/databases/qdrant.database.js';
import { error } from '../utils/logger.js';
import { buildChatLogPoint, CHAT_LOGS_COLLECTION, isChatMessagePointId, type IChatMessageData } from '../utils/qdrant/functions/chat_logs/chat_log_point.qdrant.js';

/** A chat message waiting for its embedding; `message_id` is the EventSub UUID and becomes the point ID. */
export type IQueuedMessage = IChatMessageData;

class EmbeddingBatcher {
    private queue: IQueuedMessage[] = [];
    private timer: NodeJS.Timeout | null = null;
    private readonly BATCH_SIZE_LIMIT = 500;
    private readonly BATCH_INTERVAL = 350;
    private readonly MAX_RETRIES = 3;
    private isProcessing = false;

    /** Queues a message; returns false (and drops it) when its message_id is not a UUID, which would fail the whole batch. */
    addMessage(message: IQueuedMessage): boolean {
        if (!isChatMessagePointId(message.message_id)) return false;
        this.queue.push(message);

        if (this.queue.length >= this.BATCH_SIZE_LIMIT) {
            clearTimeout(this.timer!);
            this.timer = null;
            this.processBatch();
        } else if (!this.timer && !this.isProcessing) {
            this.timer = setTimeout(() => {
                this.processBatch();
            }, this.BATCH_INTERVAL);
        }
        return true;
    }

    private async processBatch(): Promise<void> {
        if (this.isProcessing || this.queue.length === 0) {
            return;
        }

        this.isProcessing = true;
        this.timer = null;

        const messagesToProcess = [...this.queue];
        this.queue = [];

        try {
            await this.sendBatch(messagesToProcess, 1);
        } catch (err) {
            error({
                message: 'Critical error in batch processing',
                error: err instanceof Error ? err.message : String(err),
                stack: err instanceof Error ? err.stack : undefined,
                batchSize: messagesToProcess.length
            });
        } finally {
            this.isProcessing = false;

            if (this.queue.length > 0 && !this.timer) {
                this.timer = setTimeout(() => {
                    this.processBatch();
                }, this.BATCH_INTERVAL);
            }
        }
    }

    private async sendBatch(messages: IQueuedMessage[], attempt: number): Promise<void> {
        try {
            const startTime = Date.now();

            const result = await generateEmbeddings(
                messages.map(m => m.message),
                EMBEDDING_MODELS.default,
                'document'  // these are chat messages being indexed for retrieval
            );

            if (result.error || !result.embeddings) {
                throw new Error(result.message || 'Failed to generate embeddings');
            }

            const embeddingTime = Date.now() - startTime;

            await this.storeInQdrant(messages, result.embeddings);

            const totalTime = Date.now() - startTime;
        } catch (err) {
            if (attempt < this.MAX_RETRIES) {
                const delay = attempt * 1000;
                await new Promise(resolve => setTimeout(resolve, delay));
                await this.sendBatch(messages, attempt + 1);
            } else {
                error({
                    message: 'Batch failed after maximum retries',
                    error: err instanceof Error ? err.message : String(err),
                    batchSize: messages.length,
                    attempts: attempt
                });
                throw err;
            }
        }
    }

    private async storeInQdrant(messages: IQueuedMessage[], embeddings: number[][]): Promise<void> {
        try {
            const qdrantClient = await getQdrantConnection('EmbeddingBatcher');

            if (embeddings.length !== messages.length) {
                throw new Error(`Embedding count ${embeddings.length} does not match ${messages.length} messages`);
            }
            const points = messages.map((msg, index) => buildChatLogPoint(msg, embeddings[index]));

            await qdrantClient.upsert(CHAT_LOGS_COLLECTION, {
                wait: false,
                points
            });
        } catch (err) {
            error({
                message: 'Error storing batch embeddings in Qdrant',
                error: err instanceof Error ? err.message : String(err),
                stack: err instanceof Error ? err.stack : undefined,
                batchSize: messages.length
            });
            throw err;
        }
    }

    getQueueSize(): number {
        return this.queue.length;
    }

    isProcessingBatch(): boolean {
        return this.isProcessing;
    }
}

export default new EmbeddingBatcher();
