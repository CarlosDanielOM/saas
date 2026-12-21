import { httpTelemetry, bindChannel, observe } from '../utils/observability/telemetry.js';
import crypto from 'crypto';
import express from 'express';
import type { ITwitchEventData, ITwitchSubscriptionData } from '../interfaces/twitch/eventsub.interface.js';
import { getDragonflyClient } from '../utils/databases/dragonfly.database.js';
import { endEventsubHandlerMetric, observeEventsubNotification, startEventsubHandlerMetric } from '../utils/observability/bot_runtime_metrics.js';
import {
    isDurableTwitchEventsubType,
    normalizeTwitchEventsubDomainEvent
} from '../domain_events/twitch_eventsub_events.js';
import { journalDomainEvent } from '../utils/domain_events.js';
import { DOMAIN_EVENT_PRODUCERS, ingestDomainEvent } from '../domain_events/domain_event_producers.js';
import type { DomainEventOwnerResolver } from '../domain_events/domain_event.types.js';
import { createTwitchEffectContext } from '../utils/ast_parser/effects.js';
import { eventChannelID, recordHandlerError, recordTwitchEvent } from '../utils/activity_events.js';

const EVENTSUB_MESSAGE_DEDUPE_TTL_SECONDS = Math.max(300, Number(process.env.TWITCH_EVENTSUB_MESSAGE_TTL_SECONDS || 600));
const EVENTSUB_MESSAGE_MAX_AGE_MS = Math.max(60_000, Number(process.env.TWITCH_EVENTSUB_MESSAGE_MAX_AGE_MS || 10 * 60 * 1000));
const EVENTSUB_RETRY_MAX_AGE_MS = Math.max(
    EVENTSUB_MESSAGE_MAX_AGE_MS,
    Number(process.env.TWITCH_EVENTSUB_RETRY_MAX_AGE_MS || 24 * 60 * 60 * 1000)
);
const EVENTSUB_PORT = 3333;

export function acceptEventsubMessageTimestamp(
    timestamp: string,
    retryHeader: string,
    durableNotification: boolean
): { accepted: boolean; staleRetry: boolean } {
    const parsed = new Date(timestamp).getTime();
    if (!Number.isFinite(parsed)) {
        return { accepted: false, staleRetry: false };
    }
    const ageMs = Date.now() - parsed;
    if (Math.abs(ageMs) <= EVENTSUB_MESSAGE_MAX_AGE_MS) {
        return { accepted: true, staleRetry: false };
    }
    const retryCount = Number(retryHeader);
    const accepted = durableNotification
        && Number.isInteger(retryCount)
        && retryCount > 0
        && ageMs > EVENTSUB_MESSAGE_MAX_AGE_MS
        && ageMs <= EVENTSUB_RETRY_MAX_AGE_MS;
    return { accepted, staleRetry: accepted };
}

export function createTwitchEventsubApp({
    journalEvent = journalDomainEvent,
    resolveOwner = DOMAIN_EVENT_PRODUCERS.twitch.resolveOwner,
    handleEvent = async (...args) => {
        const { eventsubHandler } = await import('../handlers/eventsub.handler.js');
        return eventsubHandler(...args);
    }
}: {
    journalEvent?: typeof journalDomainEvent;
    resolveOwner?: DomainEventOwnerResolver;
    handleEvent?: typeof import('../handlers/eventsub.handler.js').eventsubHandler;
} = {}) {
    if (!getSecret()) {
        throw new Error('TWITCH_EVENTSUB_SECRET is not set');
    }
    const app = express();
    app.disable('x-powered-by');
    app.use(httpTelemetry);

    const TWITCH_MESSAGE_ID = 'Twitch-Eventsub-Message-Id'.toLocaleLowerCase();
    const TWITCH_MESSAGE_TIMESTAMP = 'Twitch-Eventsub-Message-Timestamp'.toLocaleLowerCase();
    const TWITCH_MESSAGE_SIGNATURE = 'Twitch-Eventsub-Message-Signature'.toLocaleLowerCase();
    const TWITCH_MESSAGE_RETRY = 'Twitch-Eventsub-Message-Retry'.toLocaleLowerCase();
    const MESSAGE_TYPE = 'Twitch-Eventsub-Message-Type'.toLocaleLowerCase();

    //? Notification message types
    const MESSAGE_TYPE_VERIFICATION = 'webhook_callback_verification';
    const MESSAGE_TYPE_NOTIFICATION = 'notification';
    const MESSAGE_TYPE_REVOCATION = 'revocation';

    //? Prepend this string to the HMAC that's created from the message
    const HMAC_PREFIX = 'sha256=';
    const HMAC_DIGEST = 'hex';

    app.use(express.raw({ type: 'application/json' }));

    async function claimEventsubMessage(messageId: string): Promise<boolean> {
        if (!messageId) {
            return true;
        }

        try {
            const cache = await getDragonflyClient('TwitchEventsubWebhook');
            const dedupeKey = `twitch:eventsub:message:${messageId}`;
            const result = await cache.set(dedupeKey, new Date().toISOString(), {
                NX: true,
                EX: EVENTSUB_MESSAGE_DEDUPE_TTL_SECONDS
            });

            return result === 'OK';
        } catch (error) {
            console.error('Failed to claim EventSub message dedupe key:', {
                messageId,
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return true;
        }
    }

    const receiveEventsub = async (req: express.Request, res: express.Response) => {
        // Only a JSON body arrives as bytes (express.raw above). Anything else cannot be a signed
        // Twitch message, and hashing it would throw.
        if (!Buffer.isBuffer(req.body)) {
            res.sendStatus(400);
            return;
        }
        const messageId = String(req.headers[TWITCH_MESSAGE_ID] || '');
        const messageTimestamp = String(req.headers[TWITCH_MESSAGE_TIMESTAMP] || '');
        const messageSignature = String(req.headers[TWITCH_MESSAGE_SIGNATURE] || '');
        const secret = getSecret();
        const hmac = HMAC_PREFIX + getHmac(secret, messageId, messageTimestamp, req.body);

        if (verifyMessage(hmac, messageSignature)) {
            let notification: any;
            try {
                notification = JSON.parse(req.body.toString('utf8'));
            } catch {
                res.sendStatus(400);
                return;
            }

            const eventType = String(notification?.subscription?.type || 'unknown');
            const messageType = String(req.headers[MESSAGE_TYPE] || '');
            const messageRetry = String(req.headers[TWITCH_MESSAGE_RETRY] || '');
            const timestampDecision = acceptEventsubMessageTimestamp(
                messageTimestamp,
                messageRetry,
                messageType === MESSAGE_TYPE_NOTIFICATION && isDurableTwitchEventsubType(eventType)
            );
            if (!timestampDecision.accepted) {
                console.log('Message timestamp verification failed');
                res.sendStatus(403);
                return;
            }
            const payloadBytes = Buffer.isBuffer(req.body)
                ? req.body.length
                : Buffer.byteLength(String(req.body || ''));

            if (MESSAGE_TYPE_VERIFICATION === messageType) {
                if (typeof notification.challenge !== 'string') {
                    res.sendStatus(400);
                    return;
                }
                res.set('Content-Type', 'text/plain').status(200).send(notification.challenge);
                return;
            }

            if (MESSAGE_TYPE_REVOCATION === messageType) {
                if (!notification.subscription) {
                    res.sendStatus(400);
                    return;
                }
                const { revocationHandler } = await import('../handlers/revocation.handler.js');
                const revocationResult = await revocationHandler(notification.subscription as ITwitchSubscriptionData);
                res.sendStatus(revocationResult.error ? 503 : 204);
                return;
            }

            if (MESSAGE_TYPE_NOTIFICATION === messageType) {
                if (!messageId) {
                    res.sendStatus(400);
                    return;
                }
                if (!notification.subscription || !notification.event) {
                    res.sendStatus(400);
                    return;
                }
                if (eventType === 'channel.raid') {
                    const { acceptsRaidNotification } = await import('../utils/raid_subscriptions.js');
                    if (!await acceptsRaidNotification(notification.subscription, notification.event)) { res.sendStatus(204); return; }
                }
                bindChannel(notification.event?.broadcaster_user_id
                    || (notification.subscription.condition?.from_broadcaster_user_id ? notification.event?.from_broadcaster_user_id : notification.event?.to_broadcaster_user_id));
                observe('event', eventType, 0);
                observeEventsubNotification(eventType, payloadBytes);

                // Twitch sends null for anonymous chatters. The journal and its Go consumers use empty strings.
                if (eventType === 'channel.chat.notification' && notification.event.chatter_is_anonymous === true) {
                    for (const field of ['chatter_user_id', 'chatter_user_login', 'chatter_user_name']) {
                        if (notification.event[field] === null) notification.event[field] = '';
                    }
                }

                const producerInput = {
                    messageId,
                    messageTimestamp,
                    messageRetry: Number.parseInt(messageRetry, 10) || 0,
                    staleRetry: timestampDecision.staleRetry,
                    subscription: notification.subscription,
                    event: notification.event,
                    durableChatHandled: true,
                    durableDefenseHandled: true
                };
                let durableEvent;
                let durableEventKey = '';
                try {
                    durableEvent = normalizeTwitchEventsubDomainEvent(producerInput);
                } catch (normalizationError) {
                    console.error('Invalid durable EventSub notification:', {
                        eventType,
                        messageId,
                        error: normalizationError instanceof Error ? normalizationError.message : String(normalizationError),
                        timestamp: new Date().toISOString()
                    });
                    res.sendStatus(400);
                    return;
                }

                if (durableEvent) {
                    try {
                        const journalResult = await ingestDomainEvent(DOMAIN_EVENT_PRODUCERS.twitch, producerInput, {
                            journal: journalEvent,
                            resolveOwner
                        });
                        if (!journalResult) throw new Error('Durable Twitch producer returned no event');
                        durableEventKey = journalResult.event?.eventKey || '';
                        if (!journalResult.inserted) {
                            res.sendStatus(204);
                            return;
                        }
                    } catch (journalError) {
                        console.error('Failed to durably journal EventSub notification:', {
                            eventType,
                            messageId,
                            error: journalError instanceof Error ? journalError.message : String(journalError),
                            stack: journalError instanceof Error ? journalError.stack : undefined,
                            timestamp: new Date().toISOString()
                        });
                        res.sendStatus(503);
                        return;
                    }
                } else {
                    const claimed = await claimEventsubMessage(messageId);
                    if (!claimed) {
                        res.sendStatus(204);
                        return;
                    }
                    recordTwitchEvent(eventType, messageId, notification.event, notification.subscription.condition);
                }

                const tracker = startEventsubHandlerMetric(eventType);
                const chatEffectContext = eventType === 'channel.chat.message' ? createTwitchEffectContext({
                    channelId: notification.event.broadcaster_user_id,
                    origin: { kind: 'chat-command', id: notification.event.message_id, occurredAt: messageTimestamp },
                    actor: { userId: notification.event.chatter_user_id, displayName: notification.event.chatter_user_name || '',
                        chat: { login: notification.event.chatter_user_login || '', message: notification.event.message?.text || '',
                            badges: (notification.event.badges || []).map((badge: any) => ({ set_id: badge.set_id || '', id: badge.id || '', info: badge.info || '' })) } }
                }) : undefined;
                res.sendStatus(204);
                void handleEvent(
                    notification.subscription as ITwitchSubscriptionData,
                    notification.event as ITwitchEventData,
                    {
                        durableChatHandled: Boolean(durableEvent),
                        messageId,
                        ...(timestampDecision.staleRetry ? { staleRetry: true } : {}),
                        ...(chatEffectContext ? { chatEffectContext } : {}),
                        ...(durableEvent?.metadata?.durableDefenseHandled === true
                            ? { durableDefenseHandled: true } : {})
                    }
                )
                    .then(() => {
                        endEventsubHandlerMetric(tracker, false);
                    })
                    .catch((handlerError) => {
                        endEventsubHandlerMetric(tracker, true);
                        console.error('Error handling EventSub notification:', {
                            eventType,
                            messageId,
                            error: handlerError instanceof Error ? handlerError.message : String(handlerError),
                            stack: handlerError instanceof Error ? handlerError.stack : undefined,
                            timestamp: new Date().toISOString()
                        });
                        recordHandlerError(eventType,
                            eventChannelID(eventType, notification.event, notification.subscription.condition),
                            durableEventKey || messageId, handlerError);
                    });
            } else {
                res.sendStatus(204);
                console.log(`Unknown message type: ${messageType}`);
            }
        } else {
            console.log('Message verification failed');
            console.log('403 Forbidden');
            res.sendStatus(403);
        }
    };

    // Express 4 does not catch a rejected async handler: without this, one request that makes the
    // handler throw would end the bot process for every channel.
    app.post('/eventsub', (req, res) => {
        receiveEventsub(req, res).catch((error: unknown) => {
            console.error('EventSub webhook request failed:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });
            if (!res.headersSent) {
                res.sendStatus(500);
            }
        });
    });

    function getSecret(): string {
        return String(process.env.TWITCH_EVENTSUB_SECRET || '');
    }

    function getHmac(secret: string, messageId: string, timestamp: string, body: Buffer): string {
        return crypto.createHmac('sha256', secret)
            .update(messageId)
            .update(timestamp)
            .update(body)
            .digest(HMAC_DIGEST);
    }

    function verifyMessage(hmac: string, verifySignature: string): boolean {
        if (!hmac || !verifySignature) {
            return false;
        }
        // Compare byte lengths, not string lengths: a header with non-ASCII characters can have the
        // same number of characters and more bytes, and timingSafeEqual throws on unequal lengths.
        const expected = Buffer.from(hmac);
        const received = Buffer.from(verifySignature);
        return expected.length === received.length && crypto.timingSafeEqual(expected, received);
    }

    return app;
}

export const twitchEventsub = () => {
    const app = createTwitchEventsubApp();
    return app.listen(EVENTSUB_PORT, () => {
        console.log(`App listening on port ${EVENTSUB_PORT}`);
    });
}
