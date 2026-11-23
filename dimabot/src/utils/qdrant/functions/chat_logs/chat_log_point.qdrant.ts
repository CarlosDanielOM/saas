import { detectLanguage } from '../../../ai/openrouter/embeddings.ai.js';

export interface IChatMessageData {
    /** Twitch EventSub `message_id` (a UUID). It is the Qdrant point ID, so a redelivered message overwrites itself only. */
    message_id: string;
    channel_id: string;
    channel_name?: string;
    message: string;
    username: string;
    user_id: string;
    /** Unix seconds. */
    timestamp: number;
    language?: string;
}

export const CHAT_LOGS_COLLECTION = 'twitch_chat_logs';

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Qdrant accepts unsigned integers or UUIDs as point IDs; chat points always use the EventSub UUID. */
export function isChatMessagePointId(value: unknown): value is string {
    return typeof value === 'string' && UUID_RE.test(value);
}

export interface IChatLogPoint {
    id: string;
    vector: number[];
    payload: {
        message_id: string;
        channel_id: string;
        channel_name?: string;
        username: string;
        user_id: string;
        message: string;
        timestamp: number;
        language: string;
    };
}

export function buildChatLogPoint(message: IChatMessageData, vector: number[]): IChatLogPoint {
    const messageID = message.message_id.toLowerCase();
    return {
        id: messageID,
        vector,
        payload: {
            message_id: messageID,
            channel_id: message.channel_id,
            channel_name: message.channel_name,
            username: message.username,
            user_id: message.user_id,
            message: message.message,
            timestamp: message.timestamp,
            language: message.language || detectLanguage(message.message)
        }
    };
}
