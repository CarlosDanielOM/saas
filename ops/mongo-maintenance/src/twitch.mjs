// Twitch EventSub during maintenance. Same checks as dimabot/src/bot/eventsub.twitch.ts: HMAC-SHA256 over
// message ID + timestamp + raw body, a 10-minute timestamp window (24 h for retried protected notifications),
// and the exact raw challenge for verification. Protected deliveries (anything that may involve money,
// unknown types, revocations, unknown message types) are stored in the spool before the 2xx. Ordinary
// notifications get 200 and are dropped, counted by type, never logged.
import crypto from 'node:crypto';
import { Counters } from './state.mjs';

export const MESSAGE_MAX_AGE_MS = 10 * 60 * 1000;
export const RETRY_MAX_AGE_MS = 24 * 60 * 60 * 1000;

/**
 * Mirror of the keys of TWITCH_DOMAIN_EVENT_TYPES (dimabot/src/domain_events/domain_event_contracts.ts), i.e.
 * isDurableTwitchEventsubType. Only these notification types may arrive as a retried message older than
 * 10 minutes (up to 24 h), exactly as in the bot. test/twitch-sync.test.mjs fails when the bot's list changes.
 */
export const DURABLE_TYPES = new Set([
    'channel.poll.begin', 'channel.poll.progress', 'channel.poll.end',
    'channel.prediction.begin', 'channel.prediction.progress', 'channel.prediction.lock', 'channel.prediction.end',
    'channel.hype_train.begin', 'channel.hype_train.progress', 'channel.hype_train.end',
    'channel.ad_break.begin',
    'channel.goal.begin', 'channel.goal.progress', 'channel.goal.end',
    'channel.bits.use', 'channel.cheer', 'channel.bit.use',
    'channel.follow', 'channel.raid', 'channel.chat.notification',
    'channel.subscribe', 'channel.subscription.message', 'channel.subscription.gift', 'channel.subscription.end',
    'stream.online', 'stream.offline'
]);

export function isDurableType(type) { return DURABLE_TYPES.has(type); }

/** Types that can carry or reflect Bits, subscriptions or other paid value. Always stored. */
export const PROTECTED_TYPES = new Set([
    'channel.cheer',
    'channel.bits.use',
    'channel.bit.use',
    'channel.subscribe',
    'channel.subscription.message',
    'channel.subscription.gift',
    'channel.subscription.end',
    // Carries subs, resubs, gift subs, community gifts, Bits badge tiers, Pay It Forward and more.
    'channel.chat.notification',
    // Hype trains and Creator Goals progress on Bits and subscriptions.
    'channel.hype_train.begin', 'channel.hype_train.progress', 'channel.hype_train.end',
    'channel.goal.begin', 'channel.goal.progress', 'channel.goal.end',
    'channel.channel_points_automatic_reward_redemption.add',
    'extension.bits_transaction.create',
    'channel.charity_campaign.donate'
]);

/**
 * Types the owner accepted to drop during maintenance (counted). Anything neither listed here nor
 * protected is unknown, and unknown types are stored.
 */
export const ORDINARY_TYPES = new Set([
    'channel.chat.message', // unless it is paid (see isProtectedNotification)
    'channel.chat.message_delete',
    'channel.chat.clear',
    'channel.chat.clear_user_messages',
    'channel.follow',
    'channel.raid',
    'channel.ban',
    'channel.update',
    'channel.shoutout.receive',
    'channel.channel_points_custom_reward_redemption.add',
    'channel.ad_break.begin',
    'channel.poll.begin', 'channel.poll.progress', 'channel.poll.end',
    'channel.prediction.begin', 'channel.prediction.progress', 'channel.prediction.lock', 'channel.prediction.end',
    'automod.message.hold',
    'stream.online',
    'stream.offline',
    'user.update'
]);

/** Paid chat: a cheer inside the message, or a Power-up (gigantified emote, message effect) paid with Bits. */
export function isPaidChatMessage(event) {
    if (!event || typeof event !== 'object') return false;
    if (event.cheer !== null && event.cheer !== undefined) return true;
    return String(event.message_type || '').startsWith('power_ups_');
}

export function isProtectedNotification(type, event) {
    if (PROTECTED_TYPES.has(type)) return true;
    if (!ORDINARY_TYPES.has(type)) return true;
    return type === 'channel.chat.message' && isPaidChatMessage(event);
}

/** Same rule as acceptEventsubMessageTimestamp in the bot: `durableNotification` = notification of a durable type. */
export function acceptTimestamp(timestamp, retryHeader, durableNotification, now = Date.now()) {
    const parsed = new Date(timestamp).getTime();
    if (!timestamp || !Number.isFinite(parsed)) return { accepted: false, staleRetry: false };
    const ageMs = now - parsed;
    if (Math.abs(ageMs) <= MESSAGE_MAX_AGE_MS) return { accepted: true, staleRetry: false };
    const retryCount = Number(retryHeader);
    const accepted = durableNotification && Number.isInteger(retryCount) && retryCount > 0
        && ageMs > MESSAGE_MAX_AGE_MS && ageMs <= RETRY_MAX_AGE_MS;
    return { accepted, staleRetry: accepted };
}

export function twitchSignature(secret, messageId, timestamp, body) {
    return 'sha256=' + crypto.createHmac('sha256', secret).update(messageId).update(timestamp).update(body).digest('hex');
}

export function verifyTwitchSignature(secret, messageId, timestamp, body, signature) {
    if (!secret || !signature) return false;
    const expected = Buffer.from(twitchSignature(secret, messageId, timestamp, body));
    const received = Buffer.from(String(signature));
    return expected.length === received.length && crypto.timingSafeEqual(expected, received);
}

/** Bounded memory of ordinary message IDs so Twitch retries are not counted twice. */
class SeenIds {
    #max; #set = new Set();
    constructor(max) { this.#max = max; }
    add(id) {
        if (this.#set.has(id)) return false;
        this.#set.add(id);
        if (this.#set.size > this.#max) this.#set.delete(this.#set.values().next().value);
        return true;
    }
}

const text = (status, body = '') => ({ status, headers: { 'content-type': 'text/plain; charset=utf-8' }, body });
const empty = (status) => ({ status, headers: {}, body: '' });

export function createTwitchHandler({ secret, spool, latch, counters, now = () => Date.now(), seenLimit = 100_000 }) {
    if (!secret) throw new Error('Twitch EventSub secret is required');
    const seen = new SeenIds(seenLimit);
    const reject = (reason, status) => { counters.bump(['twitch', 'rejected', reason]); return empty(status); };

    async function protect(kind, providerId, type, headers, body) {
        try {
            const result = await spool.put({
                source: 'twitch', kind, providerId, binding: null, body,
                meta: {
                    messageId: providerId, type,
                    messageType: headers['twitch-eventsub-message-type'] || '',
                    timestamp: headers['twitch-eventsub-message-timestamp'] || '',
                    retry: headers['twitch-eventsub-message-retry'] || '',
                    signature: headers['twitch-eventsub-message-signature'] || '',
                    subscriptionType: headers['twitch-eventsub-subscription-type'] || '',
                    subscriptionVersion: headers['twitch-eventsub-subscription-version'] || ''
                }
            });
            if (result.status === 'duplicate') counters.bump(['twitch', 'duplicates']);
            else counters.bump(['twitch', 'protected', Counters.typeKey(kind === 'notification' ? type : kind)]);
            return empty(204);
        } catch (error) {
            counters.bump(['storageFailures']);
            await latch.latch(`twitch ${error?.code || 'SPOOL_ERROR'}`);
            return empty(503);
        }
    }

    return async function handleTwitch({ headers, body, contentType }) {
        if (!Buffer.isBuffer(body) || !/^application\/json\b/i.test(contentType || '')) return reject('malformed', 400);
        const messageId = String(headers['twitch-eventsub-message-id'] || '');
        const timestamp = String(headers['twitch-eventsub-message-timestamp'] || '');
        const signature = String(headers['twitch-eventsub-message-signature'] || '');
        if (!verifyTwitchSignature(secret, messageId, timestamp, body, signature)) return reject('signature', 403);
        let notification;
        try { notification = JSON.parse(body.toString('utf8')); } catch { return reject('malformed', 400); }
        if (!notification || typeof notification !== 'object') return reject('malformed', 400);
        const messageType = String(headers['twitch-eventsub-message-type'] || '');
        const type = String(notification.subscription?.type || 'unknown');
        const isNotification = messageType === 'notification';
        const durableNotification = isNotification && isDurableType(type);
        if (!acceptTimestamp(timestamp, headers['twitch-eventsub-message-retry'], durableNotification, now()).accepted) {
            return reject('timestamp', 403);
        }
        if (messageType === 'webhook_callback_verification') {
            if (typeof notification.challenge !== 'string') return reject('malformed', 400);
            counters.bump(['twitch', 'verifications']);
            return text(200, notification.challenge);
        }
        if (!messageId) return reject('malformed', 400);
        if (messageType === 'revocation') {
            if (!notification.subscription || typeof notification.subscription !== 'object') return reject('malformed', 400);
            return protect('revocation', messageId, type, headers, body);
        }
        if (!isNotification) return protect('other', messageId, type, headers, body);
        if (!notification.subscription || typeof notification.subscription !== 'object'
            || !notification.event || typeof notification.event !== 'object') return reject('malformed', 400);
        if (isProtectedNotification(type, notification.event)) return protect('notification', messageId, type, headers, body);
        if (seen.add(messageId)) counters.bump(['twitch', 'dropped', Counters.typeKey(type)]);
        else counters.bump(['twitch', 'duplicates']);
        return empty(200);
    };
}
