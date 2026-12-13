import { recordChannel } from '../utils/growth/enrollment.js';
import { traced, traceOutcome, observe, beginSpan } from '../utils/observability/telemetry.js';
import { deliverAstMessage } from '../utils/ast_command_delivery.js';
import TwitchStreamers from "../classes/twitch_streamers.class.js";
import ChatHistory from "../classes/chat_history.js";
import { commandHandler } from "./commands.handler.js";
import { handleKeywords } from './keywords.handler.js';
import { runChatModeration } from "./moderation.handler.js";
import { promo } from "../functions/promo/chat.promo.js";
import { chat as aiChat, getChannelPersonality } from "../utils/ai/openrouter/ai.js";
import { handleShoutoutCommand } from "../commands/shoutout.command.js";
import { formatBadges } from "../utils/badges.js";
import { error as logError, debug as logDebug } from "../utils/logger.js";

import { COOLDOWN } from "../classes/cooldown.class.js";
import { storeChatMessageEmbeddingBatched } from "../utils/qdrant/functions/chat_logs/store_chat_log.qdrant.js";

const commandsRegex = new RegExp(/^!([\p{L}\p{N}]+)(?:\W@?)?(.*)?$/u);
const linkRegex = new RegExp(/((http|https):\/\/)?(www\.)?[a-zA-Z-]+(\.[a-zA-Z-]{2})+(:\d+)?(\/\S*)?(\?\S+)?/gi);
const MODERATOR_BADGE_IDS = new Set(['moderator', 'lead_moderator']);

//? TODO: Import commands
import { getDragonflyClient } from "../utils/databases/dragonfly.database.js";
import type { IChatMessage } from "../interfaces/twitch/eventsub.interface.js";
import { sendTwitchChatMessage } from "../functions/chats/send_message.chat.js";
import Commands from "../classes/command.class.js";
import {
    commandAllowed,
    inspectExpression,
    resolveUserIdentity,
    serializeUserIdentity,
    shouldLogPermissionError,
    type UserIdentity
} from "../utils/permissions/index.js";
import { sumimetroCommand } from "../commands/sumimetro.command.js";
import { indexCommands } from "../commands/index.commands.js";
import { sendAnnouncement } from "../functions/chats/announcement.chat.js";
import { clearChat } from "../functions/chats/clear_chat.chat.js";
import { createCommand, deleteCommand, editCommand } from "../commands/command_manager.command.js";
import { createTimer, deleteTimer, editTimer, listTimers } from "../commands/timer_manager.command.js";
import { incrementSiteAnalytics } from "../utils/siteanalytics.js";
import { recordStreamCommandEvent, recordStreamMessageEvent } from "../utils/stream_analytics.js";
import { captureStreamActivity } from '../utils/stream_activity.js';
import { appendAssistantTurnToThread, resolveUserThreadForMessage } from "../utils/ai/threading/thread_router.js";
import { endMessageHandlerMetric, recordRedisOpsEstimate, startMessageHandlerMetric } from "../utils/observability/bot_runtime_metrics.js";
import { trackCommand } from "../utils/posthog_events.js";
import { splitAiResponseForTwitch, removeAiReplyRecipientTag } from "../utils/twitch/chat_message_chunks.js";
import { parseTimerFrequencyInput } from "../utils/timer_policy.js";
import type { AstEffectContext } from '../utils/ast_parser/effects.js';
import { TWITCH_BOT_ACCOUNT_ID } from '../utils/header.js';
import { builtInFailureOutcome, chatActor, commandResultOutcome, errorText, recordCommandActivity } from '../utils/activity_command.js';

const modID = '698614112';
const CHANNEL_INSTANCES = new Map<string, COOLDOWN>();

let isMod = false;
let tries = 0;

export const messageHandler = async (channelID: string, messageEventData: IChatMessage, effectContext?: AstEffectContext) => traced('chat', 'message', async () => {
    // Our own messages can contain mentions or commands; never react to them.
    if (messageEventData.chatter_user_id === TWITCH_BOT_ACCOUNT_ID) return;
    const receivedAt = Date.now();
    const metricTracker = startMessageHandlerMetric();
    let messageHandlerFailed = false;
    try {
        const STREAMER = await TwitchStreamers.getTwitchAccountById(channelID);

        if (!STREAMER) {
            return;
        }

        // Full identity resolution: legacy numeric level + complete role-tag
        // set (editor/admin from the canonical twitch: cache keys).
        const identity: UserIdentity = await traced('chat_stage', 'identity', () => resolveUserIdentity(channelID, messageEventData));
        const userLevel = identity.level;

        const formattedBadges = await formatBadges({ badges: messageEventData.badges });

        await ChatHistory.addMessage(channelID, messageEventData.chatter_user_name!, messageEventData.message.text, formattedBadges.badgeList, 'twitch', messageEventData.message_id, receivedAt);

        void incrementSiteAnalytics('total_messages', 1).catch((analyticsError) => {
            console.error('Error incrementing site analytics from message handler:', {
                function: 'messageHandler.incrementSiteAnalytics',
                channelID,
                error: analyticsError instanceof Error ? analyticsError.message : String(analyticsError),
                timestamp: new Date().toISOString()
            });
        });

        void recordStreamMessageEvent({ channelID, userID: messageEventData.chatter_user_id, actorLabel: messageEventData.chatter_user_name, receivedAt, messageID: messageEventData.message_id, message: messageEventData.message }).catch((analyticsError) => {
            console.error('Error recording stream message analytics from message handler:', {
                function: 'messageHandler.recordStreamMessageEvent',
                channelID,
                error: analyticsError instanceof Error ? analyticsError.message : String(analyticsError),
                timestamp: new Date().toISOString()
            });
        });

        storeChatMessageEmbeddingBatched({
            message_id: messageEventData.message_id,
            channel_id: channelID,
            channel_name: STREAMER?.name,
            message: messageEventData.message.text,
            username: messageEventData.chatter_user_name!,
            user_id: messageEventData.chatter_user_id || 'unknown',
            timestamp: Math.floor(Date.now() / 1000)
        });

        // Every chat message passes through moderation before command or timer
        // dispatch. A taken action stops the rest of the message pipeline.
        const moderationResult = await traced('chat_stage', 'moderation', () => runChatModeration(channelID, messageEventData, identity, receivedAt));
        if (moderationResult.actionTaken) {
            traceOutcome('moderated');
            return;
        }

        await traced('chat_stage', 'keywords', () => handleKeywords(channelID, messageEventData, identity, effectContext)).catch(async error => {
            await logError({ function: 'messageHandler.keywords', channelID,
                error: error instanceof Error ? error.message : String(error) }, { channelId: channelID, destination: 'both' });
        });

        let on_cooldown = false;
        if(!CHANNEL_INSTANCES.has(channelID)) {
            CHANNEL_INSTANCES.set(channelID, new COOLDOWN());
        }
        const channelInstance = CHANNEL_INSTANCES.get(channelID);
        if(!channelInstance) {
            return;
        }

        if(messageEventData.badges.some(badge => MODERATOR_BADGE_IDS.has(badge.set_id)) || messageEventData.chatter_user_id === channelID) isMod = true;

        const [raw, command, argument] = messageEventData.message.text.match(commandsRegex) || [];
        observe('chat_stage', 'receive_to_route', Date.now() - receivedAt, raw ? 'command' : 'message', channelID);
        const streamerArgument = argument ? argument.trim() : '';

        const tags = {
            id: messageEventData.chatter_user_id!,
            username: messageEventData.chatter_user_login!,
            'display-name': messageEventData.chatter_user_name!,
            'user-id': messageEventData.chatter_user_id!,
            mod: isMod
        };

        const commandLower = String(command || '').toLowerCase();

        // Determine effective subcommand and payload — aliases (cct/ect/dct) are single-purpose shortcuts
        let effectiveSubCommand: string | null = null;
        let timerPayload: string[] = [];

        if (commandLower === 'cct') {
            effectiveSubCommand = 'create';
            timerPayload = streamerArgument.split(/\s+/).filter(Boolean);
        } else if (commandLower === 'ect') {
            effectiveSubCommand = 'edit';
            timerPayload = streamerArgument.split(/\s+/).filter(Boolean);
        } else if (commandLower === 'dct') {
            effectiveSubCommand = 'delete';
            timerPayload = streamerArgument.split(/\s+/).filter(Boolean);
        } else if (['timer', 'timers'].includes(commandLower)) {
            const timerArgs = streamerArgument.split(/\s+/).filter(Boolean);
            effectiveSubCommand = String(timerArgs[0] || '').toLowerCase();
            timerPayload = timerArgs.slice(1);
        }

        // Only process as timer command if we matched one of the aliases or subcommands
        if (effectiveSubCommand === null) {
            // not a timer command — fall through
        } else {
            const timerStartedAt = Date.now();
            const timerAttempt = { channelID, name: `!${commandLower}`, trigger: 'chat' as const, func: 'timer', event: messageEventData };
            const replyDelivery = { origin: 'command' as const, actor: chatActor(messageEventData) };
            if (userLevel < 7) {
                recordCommandActivity({ ...timerAttempt, outcome: 'blocked', reason: 'permission_denied' });
                sendTwitchChatMessage(channelID, 'You need moderator permissions to manage timers.', null, undefined, replyDelivery);
                return;
            }

            let timerResponse: { error: boolean; message: string; status?: number } = {
                error: true,
                message: 'Invalid timer command. Usage: !timer <create|edit|delete|list>'
            };

            switch (effectiveSubCommand) {
                case 'create':
                case 'add': {
                    const [timerName, timerFrequencyRaw, ...timerMessageParts] = timerPayload;
                    const timerFrequency = parseTimerFrequencyInput(timerFrequencyRaw);
                    const timerMessage = timerMessageParts.join(' ').trim();
                    if (!timerName || !timerFrequencyRaw || !timerMessage || timerFrequency === null) {
                        timerResponse = {
                            error: true,
                            message: 'Usage: !timer create <name> <minutes> <message> | Free: 10/20/30/40/50/60 | Premium: 5-minute intervals up to 180 | Pro: any whole minute up to 180'
                        };
                        break;
                    }
                    timerResponse = await createTimer(channelID, timerName, timerFrequency, timerMessage);
                    break;
                }
                case 'edit':
                case 'update':
                case 'modify': {
                    const [timerName, timerFrequencyOrMessage, ...remainingParts] = timerPayload;
                    const parsedFrequency = parseTimerFrequencyInput(timerFrequencyOrMessage);
                    const timerFrequency = parsedFrequency ?? undefined;
                    const timerMessage = parsedFrequency === null
                        ? [timerFrequencyOrMessage, ...remainingParts].filter(Boolean).join(' ').trim()
                        : remainingParts.join(' ').trim();
                    if (!timerName || (!timerFrequencyOrMessage && !timerMessage)) {
                        timerResponse = {
                            error: true,
                            message: 'Usage: !timer edit <name> <frequency?> <message?>'
                        };
                        break;
                    }
                    timerResponse = await editTimer(
                        channelID,
                        timerName,
                        timerFrequency,
                        timerMessage || undefined
                    );
                    break;
                }
                case 'delete':
                case 'remove':
                case 'del': {
                    const [timerName] = timerPayload;
                    if (!timerName) {
                        timerResponse = { error: true, message: 'Usage: !timer delete <name>' };
                        break;
                    }
                    timerResponse = await deleteTimer(channelID, timerName);
                    break;
                }
                case 'list':
                case 'show':
                case 'ls': {
                    timerResponse = await listTimers(channelID);
                    break;
                }
                default:
                    timerResponse = {
                        error: true,
                        message: 'Invalid timer subcommand. Use create, edit, delete, or list.'
                    };
            }

            void recordStreamCommandEvent({ channelID }).catch((analyticsError) => {
                console.error('Error recording stream command analytics from timer command:', {
                    function: 'messageHandler.recordStreamCommandEvent.timer',
                    channelID,
                    command: commandLower,
                    error: analyticsError instanceof Error ? analyticsError.message : String(analyticsError),
                    timestamp: new Date().toISOString()
                });
            });

            const timerFailure = timerResponse.error ? builtInFailureOutcome(timerResponse.message) : null;
            recordCommandActivity({ ...timerAttempt, outcome: timerFailure?.outcome ?? 'ok', reason: timerFailure?.reason ?? null,
                error: timerFailure ? errorText(timerResponse.message) : null, durationMs: Date.now() - timerStartedAt });

            await captureStreamActivity({ channelID, eventID: messageEventData.message_id, kind: 'command',
                key: commandLower, label: `!${commandLower}`, actor: messageEventData.chatter_user_id,
                actorLabel: messageEventData.chatter_user_name, occurredAt: new Date(receivedAt),
                outcome: timerResponse.error ? 'error' : 'ok' }).catch(error => console.error('Command tracking failed', error));

            sendTwitchChatMessage(channelID, timerResponse.message, null, undefined, replyDelivery);
            return;
        }

        if(!command) {
            if(messageEventData.message.text.startsWith('@domdimabot') || messageEventData.message.text.startsWith('@DomDimaBot') || messageEventData.message.text.includes('@domdimabot') || messageEventData.message.text.includes('@DomDimaBot')) {
                const aiPersonality = await getChannelPersonality(channelID);
                if (aiPersonality?.enabled === false) {
                    await logDebug({
                        message: '[AI Mention] Skipping AI response because personality is disabled',
                        channelID,
                        streamer: STREAMER.name
                    }, { channelId: channelID, destination: 'both' });
                    return;
                }

                if (STREAMER.name == 'ozbellvt' || STREAMER.name == 'littlehuntervt') return;

                const planTier = STREAMER.plan_tier === 'pro' || STREAMER.plan_tier === 'premium' ? STREAMER.plan_tier : 'free';
                const aiMessageText = messageEventData.message.text.replace(/@domdimabot/ig, '').trim();
                let threadID: string | null = null;
                let threadContext: Array<{ timestamp: number; badges?: string; username: string; message: string }> = [];

                try {
                    const resolution = await resolveUserThreadForMessage({
                        channelID,
                        userID: String(messageEventData.chatter_user_id || 'unknown'),
                        username: String(messageEventData.chatter_user_name || messageEventData.chatter_user_login || 'unknown'),
                        message: aiMessageText,
                        planTier,
                        sourceMessageId: messageEventData.message_id
                    });
                    threadID = resolution.threadID;
                    threadContext = resolution.promptContext;
                } catch (threadingError) {
                    console.error('Error resolving AI thread in message handler:', {
                        channelID,
                        userID: messageEventData.chatter_user_id,
                        error: threadingError instanceof Error ? threadingError.message : String(threadingError),
                        timestamp: new Date().toISOString()
                    });
                }

                const contextWindowLimit = aiPersonality?.contextWindow ?? (STREAMER.plan_tier === 'pro' ? 15 : 7);
                const recentMessages = await ChatHistory.getRecentMessages(channelID, contextWindowLimit);
                const chatHistory = recentMessages.map((msg: any) => ({
                    timestamp: msg.timestamp,
                    badges: msg.badges ? msg.badges.join(' ') : undefined,
                    username: msg.username,
                    message: msg.message
                }));

                const aiResponse = await aiChat({
                    channelID,
                    message: aiMessageText,
                    streamer: STREAMER,
                    history: chatHistory,
                    threadHistory: threadContext,
                    tags: {
                        badges: messageEventData.badges,
                        username: messageEventData.chatter_user_name,
                        chatter_user_id: messageEventData.chatter_user_id,
                        // Login as well as display name, so the usage receipt names the chatter both ways.
                        chatter_user_login: messageEventData.chatter_user_login,
                        userLevel,
                        identity: serializeUserIdentity(identity)
                    }
                });
                
                if (!aiResponse.error && aiResponse.message) {
                    const replyText = removeAiReplyRecipientTag(
                        aiResponse.message,
                        messageEventData.chatter_user_name || messageEventData.chatter_user_login || ''
                    );
                    const aiResponseChunks = splitAiResponseForTwitch(replyText);
                    const deliveryResults = [];
                    const aiDelivery = { origin: 'ai' as const, actor: chatActor(messageEventData) };

                    // Reply-thread the first chunk to the user's message so the
                    // answer is visually tied to the right chatter in busy chats.
                    for (let chunkIndex = 0; chunkIndex < aiResponseChunks.length; chunkIndex++) {
                        const replyTo = chunkIndex === 0 ? messageEventData.message_id : null;
                        deliveryResults.push(await sendTwitchChatMessage(channelID, aiResponseChunks[chunkIndex], replyTo, undefined, aiDelivery));
                    }

                    const delivered = deliveryResults.length > 0 && deliveryResults.every((result) => !result.error);

                    if (!delivered) {
                        await logError({
                            function: 'messageHandler.aiResponseDelivery',
                            channelID,
                            chunks: aiResponseChunks.length,
                            failedChunks: deliveryResults.filter((result) => result.error).length,
                            messageLength: Array.from(replyText).length
                        }, { channelId: channelID, destination: 'both' });
                    }

                    if (threadID) {
                        void appendAssistantTurnToThread({
                            channelID,
                            threadID,
                            message: replyText,
                            planTier,
                            sourceMessageId: messageEventData.message_id,
                            delivered
                        }).catch((threadError) => {
                            console.error('Error appending assistant turn to thread:', {
                                channelID,
                                threadID,
                                error: threadError instanceof Error ? threadError.message : String(threadError),
                                timestamp: new Date().toISOString()
                            });
                        });
                    }
                }
            }

            return;
        }

        let commandFunc = 'none';
        let commandCD = '0';
        let commandEnabled = 'false';
        let commandLevel = '0';
        let commandTagMode = false;

        let commandDBData = await Commands.getCommandFromDB(channelID, command);
        recordRedisOpsEstimate(1);
        if(!commandDBData.error && commandDBData.command) {
            commandFunc = commandDBData.command.func ?? 'none';
            commandCD = String(commandDBData.command.cooldown ?? 0);
            commandEnabled = String(commandDBData.command.enabled ?? false);
            commandLevel = String(commandDBData.command.userLevel ?? 0);
            // Tag mode is exclusive with level mode; a present invalid
            // expression is treated as tag mode here (numeric stays inert).
            commandTagMode = inspectExpression(commandDBData.command.permissionExpression).mode !== 'level';
        }

        const commandAttempt = { channelID, name: `!${commandDBData.command?.cmd || commandLower}`, trigger: 'chat' as const,
            func: commandFunc, event: messageEventData };

        // Silently skip disabled commands
        if (commandEnabled !== 'true') {
            // A word that is no command of this channel is ordinary chat: no row for it.
            if (!commandDBData.error && commandDBData.command) recordCommandActivity({ ...commandAttempt, outcome: 'skipped', reason: 'disabled' });
            return;
        }

        const permissionState = inspectExpression(commandDBData.command?.permissionExpression);
        if (
            permissionState.mode === 'invalid'
            && shouldLogPermissionError(`command:${channelID}:${commandLower}:${permissionState.error}`)
        ) {
            // Configuration error: surface it (channel + command name +
            // validation error, never the untrusted tree) and fail closed.
            void logError({
                function: 'messageHandler.commandPermission',
                message: 'Stored permission expression is invalid; command denied until repaired',
                channelID,
                command,
                error: permissionState.error
            }, { channelId: channelID, destination: 'both' }).catch(() => undefined);
        }

        if(!commandAllowed(commandDBData.command, identity)) {
            recordCommandActivity({ ...commandAttempt, outcome: 'blocked',
                reason: permissionState.mode === 'invalid' ? 'permission_invalid' : 'permission_denied' });
            return;
        }
        
        
        if(channelInstance!.hasCooldown(command)) {
            on_cooldown = true;
        }

        if(on_cooldown) {
            traceOutcome('cooldown');
            recordCommandActivity({ ...commandAttempt, outcome: 'skipped', reason: 'cooldown', data: { cooldownStore: 'memory' } });
            return;
        }
        
        const shouldTrackCommandUsage = !commandDBData.error && !!commandDBData.command;
        let res = null;
        let commandFailed = false;
        // The typed refusal from commandHandler (cooldown, permission, disabled), for the activity log.
        let commandFailureType: string | null = null;
        // What went wrong, for the owner's activity log (the handler's message or the thrown error).
        let commandFailureMessage: string | null = null;
        let commandThrew = false;
        let commandError: unknown = null;
        const commandStartedAt = Date.now();
        
        const commandSpan = beginSpan('command', commandDBData.command?.cmd || 'unconfigured', channelID);
        try {
        switch(commandFunc) {
            case 'sumimetro':
                res = await indexCommands.sumimetro(channelID, messageEventData.chatter_user_login!, messageEventData.message.text.split(`!${command}`)[1].trim(), command, messageEventData.chatter_user_id);
                break;
            case 'promo':
                if (!streamerArgument) {
                    res = { error: true, message: 'Please provide a streamer name to promo. Usage: !promo <streamer>' };
                    break;
                }
                const promoResult = await promo(channelID, streamerArgument, true);
                if (promoResult.error) {
                    res = { error: true, message: promoResult.message || 'Failed to promo streamer' };
                }
                break;
            case 'shoutout':
                if (!commandDBData.command?.reserved) {
                    const result = await commandHandler(channelID, messageEventData, command, argument, { origin: 'chat', identity }, undefined, effectContext);
                    commandFailed = result.error;
                    if (result.error) commandFailureType = result.type;
                    if (!result.error) res = { error: false, message: result.message, commandReferences: result.commandReferences };
                    break;
                }
                if (!streamerArgument) {
                    res = { error: true, message: 'Please provide a user to shoutout. Usage: !so <username>' };
                    break;
                }
                const shoutoutResult = await handleShoutoutCommand(channelID, streamerArgument, 'purple', '698614112', true);
                if (shoutoutResult.error) {
                    res = { error: true, message: shoutoutResult.message || 'Failed to send shoutout' };
                }
                break;
            case 'anuncio':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !anuncio <message>' };
                    break;
                }
                if (streamerArgument.length > 300) {
                    res = { error: true, message: 'Message cannot be longer than 300 characters' };
                    break;
                }
                const anuncioResult = await sendAnnouncement(channelID, messageEventData.chatter_user_id || modID, streamerArgument);
                if (anuncioResult.error) {
                    res = { error: true, message: anuncioResult.message || 'Failed to send announcement' };
                } else {
                    res = { error: false, message: 'Announcement sent' };
                }
                break;
            case 'ruletarusa':
                const ruletarusaBadges = await formatBadges({badges: messageEventData.badges});
                const ruletarusaMod = ruletarusaBadges.isMod;

                const ruletarusaResult = await indexCommands.ruletarusa(channelID, messageEventData.chatter_user_login!, ruletarusaMod);
                if (ruletarusaResult.error) {
                    res = { error: true, message: ruletarusaResult.message || 'Error en ruletarusa' };
                } else {
                    res = { error: false, message: ruletarusaResult.message };
                }
                break;
            case 'amor':
                if (!streamerArgument) {
                    res = { error: true, message: 'Se te olvido poner a la persona a la que quieres medir el amor. No mas por eso te quedaras solter@ toda tu vida.' };
                    break;
                }
                const amorResult = await indexCommands.amor(tags, streamerArgument);
                if (amorResult.error) {
                    res = { error: true, message: amorResult.message || 'Error al medir amor' };
                } else {
                    res = { error: false, message: amorResult.message };
                }
                break;
            case 'disableCommand':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !disable <command name>' };
                    break;
                }
                const disableCommandResult = await indexCommands.disableCommand(channelID, streamerArgument);
                if (disableCommandResult.error) {
                    res = { error: true, message: disableCommandResult.message || 'Error al deshabilitar comando' };
                } else {
                    res = { error: false, message: disableCommandResult.message };
                }
                break;
            case 'enableCommand':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !enable <command name>' };
                    break;
                }
                const enableCommandResult = await indexCommands.enableCommand(channelID, streamerArgument);
                if (enableCommandResult.error) {
                    res = { error: true, message: enableCommandResult.message || 'Error al habilitar comando' };
                } else {
                    res = { error: false, message: enableCommandResult.message };
                }
                break;
            case 'createCommand':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !cc <command name> <command function>' };
                    break;
                }
                const createCommandResult = await createCommand(channelID, streamerArgument);
                if (createCommandResult.error) {
                    res = { error: true, message: createCommandResult.message || 'Error creating command' };
                } else {
                    res = { error: false, message: createCommandResult.message || 'Command created' };
                }
                break;
            case 'deleteCommand':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !dc <command name>' };
                    break;
                }
                const deleteCommandResult = await deleteCommand(channelID, streamerArgument, userLevel);
                if (deleteCommandResult.error) {
                    res = { error: true, message: deleteCommandResult.message || 'Error deleting command' };
                } else {
                    res = { error: false, message: deleteCommandResult.message || 'Command deleted' };
                }
                break;
            case 'editCommand':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !ec <command name> <command function>' };
                    break;
                }
                const editCommandResult = await editCommand(channelID, streamerArgument, userLevel);
                if (editCommandResult.error) {
                    res = { error: true, message: editCommandResult.message || 'Error updating command' };
                } else {
                    res = { error: false, message: editCommandResult.message || 'Command updated' };
                }
                break;
            case 'clearChat':
                const clearChatResult = await clearChat(channelID, messageEventData.chatter_user_id || modID);
                if (clearChatResult.error) {
                    res = { error: true, message: clearChatResult.message || 'Failed to clear chat' };
                } else {
                    res = { error: false, message: `Chat cleared by ${messageEventData.chatter_user_name}` };
                }
                break;
            case 'commands':
                const commandListResult = await indexCommands.commandList(channelID, identity);
                if (commandListResult.error) {
                    res = { error: true, message: commandListResult.message || 'Error al listar comandos' };
                } else {
                    res = { error: false, message: commandListResult.message };
                }
                break;
            case 'followage':
                const followageResult = await indexCommands.followage(channelID, streamerArgument || messageEventData.chatter_user_login!);
                if (followageResult.error) {
                    res = { error: true, message: followageResult.message || 'Error al obtener followage' };
                } else {
                    res = { error: false, message: followageResult.message };
                }
                break;
            case 'title':
                const titleResult = await indexCommands.title(channelID, streamerArgument, userLevel, parseInt(commandLevel, 10), commandTagMode);
                if (titleResult.error) {
                    res = { error: true, message: titleResult.message || 'Error al obtener titulo' };
                } else {
                    res = { error: false, message: titleResult.message };
                }
                break;
            case 'game':
                const gameResult = await indexCommands.game(channelID, streamerArgument, userLevel, parseInt(commandLevel, 10), commandTagMode);
                if (gameResult.error) {
                    res = { error: true, message: gameResult.message || 'Error al obtener juego' };
                } else {
                    res = { error: false, message: gameResult.message };
                }
                break;
            case 'mod':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !mod @username' };
                    break;
                }
                const addModeratorResult = await indexCommands.addModerator(channelID, streamerArgument);
                if (addModeratorResult.error) {
                    res = { error: true, message: addModeratorResult.message || 'Error al agregar moderador' };
                } else {
                    res = { error: false, message: addModeratorResult.message };
                }
                break;
            case 'unmod':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !unmod @username' };
                    break;
                }
                const removeModeratorResult = await indexCommands.removeModerator(channelID, streamerArgument);
                if (removeModeratorResult.error) {
                    res = { error: true, message: removeModeratorResult.message || 'Error al remover moderador' };
                } else {
                    res = { error: false, message: removeModeratorResult.message };
                }
                break;
            case 'createClip':
                const createClipResult = await indexCommands.createClip(channelID, streamerArgument);
                if (createClipResult.error) {
                    res = { error: true, message: createClipResult.message || 'Error al crear clip' };
                } else {
                    res = { error: false, message: createClipResult.message };
                }
                break;
            case 'onlyemotes':
                const onlyEmotesResult = await indexCommands.onlyEmotes(channelID, streamerArgument);
                if (onlyEmotesResult.error) {
                    res = { error: true, message: onlyEmotesResult.message || 'Error al cambiar modo only emotes' };
                } else {
                    res = { error: false, message: onlyEmotesResult.message };
                }
                break;
            case 'vanish':
                const vanishResult = await indexCommands.vanish(channelID, tags, modID);
                if (vanishResult.error) {
                    res = { error: true, message: vanishResult.message || 'Error al hacer vanish' };
                } else {
                    res = { error: false, message: vanishResult.message };
                }
                break;
            case 'duel':
                const duelResult = await indexCommands.duel(channelID, messageEventData.chatter_user_login!, isMod, streamerArgument, modID);
                if (duelResult.error) {
                    res = { error: true, message: duelResult.message || 'Error en duelo' };
                } else {
                    res = { error: false, message: duelResult.message };
                }
                break;
            case 'vip':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !vip @username [duration]' };
                    break;
                }
                const addVipResult = await indexCommands.addVip(channelID, streamerArgument, tags);
                if (addVipResult.error) {
                    res = { error: true, message: addVipResult.message || 'Error al agregar VIP' };
                } else {
                    res = { error: false, message: addVipResult.message };
                }
                break;
            case 'unvip':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !unvip @username' };
                    break;
                }
                const removeVipResult = await indexCommands.removeVip(channelID, streamerArgument);
                if (removeVipResult.error) {
                    res = { error: true, message: removeVipResult.message || 'Error al remover VIP' };
                } else {
                    res = { error: false, message: removeVipResult.message };
                }
                break;
            case 'poll':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !poll Title;Choice1/Choice2;duration' };
                    break;
                }
                const pollResult = await indexCommands.poll('CREATE', channelID, streamerArgument);
                if (pollResult.error) {
                    res = { error: true, message: pollResult.message || 'Error al crear poll' };
                } else {
                    res = { error: false, message: pollResult.message };
                }
                break;
            case 'endpoll':
                const endPollResult = await indexCommands.poll('END', channelID, '');
                if (endPollResult.error) {
                    res = { error: true, message: endPollResult.message || 'Error al terminar poll' };
                } else {
                    res = { error: false, message: endPollResult.message };
                }
                break;
            case 'archivepoll':
                const archivePollResult = await indexCommands.poll('ARCHIVE', channelID, '');
                if (archivePollResult.error) {
                    res = { error: true, message: archivePollResult.message || 'Error al archivar poll' };
                } else {
                    res = { error: false, message: archivePollResult.message };
                }
                break;
            case 'cancelpoll':
                const terminatePollResult = await indexCommands.poll('TERMINATE', channelID, '');
                if (terminatePollResult.error) {
                    res = { error: true, message: terminatePollResult.message || 'Error al terminar poll' };
                } else {
                    res = { error: false, message: terminatePollResult.message };
                }
                break;
            case 'predi':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !predi Title;Outcome1/Outcome2;duration' };
                    break;
                }
                const predictionResult = await indexCommands.prediction('CREATE', channelID, streamerArgument);
                if (predictionResult.error) {
                    res = { error: true, message: predictionResult.message || 'Error al crear prediction' };
                } else {
                    res = { error: false, message: predictionResult.message };
                }
                break;
            case 'endpredi':
                if (!streamerArgument) {
                    res = { error: true, message: 'Usage: !endpredi <option number>' };
                    break;
                }
                const resolvePredictionResult = await indexCommands.prediction('RESOLVED', channelID, streamerArgument);
                if (resolvePredictionResult.error) {
                    res = { error: true, message: resolvePredictionResult.message || 'Error al resolver prediction' };
                } else {
                    res = { error: false, message: resolvePredictionResult.message };
                }
                break;
            case 'cancelpredi':
                const cancelPredictionResult = await indexCommands.prediction('CANCELED', channelID, '');
                if (cancelPredictionResult.error) {
                    res = { error: true, message: cancelPredictionResult.message || 'Error al cancelar prediction' };
                } else {
                    res = { error: false, message: cancelPredictionResult.message };
                }
                break;
            case 'lockpredi':
                const lockPredictionResult = await indexCommands.prediction('LOCKED', channelID, '');
                if (lockPredictionResult.error) {
                    res = { error: true, message: lockPredictionResult.message || 'Error al bloquear prediction' };
                } else {
                    res = { error: false, message: lockPredictionResult.message };
                }
                break;
            default:
                // Direct chat: the command policy governs the chatter, so the
                // real resolved identity is the authorization identity.
                const cmdResult = await commandHandler(channelID, messageEventData, command, argument, {
                    origin: 'chat',
                    identity
                }, undefined, effectContext);
                commandFailed = cmdResult.error;
                if (cmdResult.error) { commandFailureType = cmdResult.type; commandFailureMessage = errorText(cmdResult.message); }
                if (!cmdResult.error) {
                    res = { error: false, message: cmdResult.message, commandReferences: cmdResult.commandReferences };
                }
                break;
            }

        } catch (error) { commandFailed = true; commandThrew = true; commandError = error; commandSpan.end('error'); throw error; }
        finally {
            commandSpan.end(res?.error || commandFailed ? 'error' : 'ok');
            // A built-in's error message is also what the bot replies in chat.
            const builtInFailed = !commandThrew && !!res?.error && !commandFailed;
            const commandOutcome = commandThrew ? { outcome: 'failed' as const, reason: 'error' }
                : builtInFailed ? builtInFailureOutcome(res?.message)
                : commandResultOutcome(commandFailureType, commandFailed);
            const failureText = commandThrew ? errorText(commandError) ?? 'The command crashed without a message'
                : builtInFailed ? errorText(res?.message) : commandFailureMessage;
            if (commandOutcome) recordCommandActivity({ ...commandAttempt, ...commandOutcome, durationMs: Date.now() - commandStartedAt,
                error: commandOutcome.outcome === 'failed' || commandOutcome.reason === 'usage' ? failureText : null,
                data: commandOutcome.reason === 'cooldown' ? { cooldownStore: 'shared' } : undefined });
            if (shouldTrackCommandUsage && commandOutcome?.outcome === 'ok' && messageEventData.message_id) {
                recordChannel(channelID, { type: 'module_used', module: 'commands', receipt: messageEventData.message_id });
            }
            if (shouldTrackCommandUsage) await captureStreamActivity({ channelID, eventID: messageEventData.message_id,
                kind: 'command', key: String(commandDBData.command?.cmd || commandLower).toLowerCase(),
                label: `!${commandDBData.command?.cmd || commandLower}`, actor: messageEventData.chatter_user_id,
                actorLabel: messageEventData.chatter_user_name, occurredAt: new Date(receivedAt),
                outcome: res?.error || commandFailed ? 'error' : 'ok' }).catch(error => console.error('Command tracking failed', error));
        }

        // Track command execution in PostHog
        trackCommand({
            channelID,
            channelName: STREAMER.name,
            command: commandLower,
            status: res?.error ? 'error' : 'success',
            userID: messageEventData.chatter_user_id || 'unknown',
            username: messageEventData.chatter_user_name || 'unknown',
            arguments: streamerArgument || undefined,
            errorMessage: res?.error ? res.message : undefined,
        });

        if (shouldTrackCommandUsage) {
            void recordStreamCommandEvent({ channelID }).catch((analyticsError) => {
                console.error('Error recording stream command analytics from message handler:', {
                    function: 'messageHandler.recordStreamCommandEvent',
                    channelID,
                    command,
                    error: analyticsError instanceof Error ? analyticsError.message : String(analyticsError),
                    timestamp: new Date().toISOString()
                });
            });
        }

        if(commandCD !== '0') {
            channelInstance!.setCooldown(command, parseInt(commandCD! ?? '0', 10));
        }

        // if(commandEnabled !== 'true') {
        //     tries++; 
        //     if(tries % 50 == 0) {
        //         sendTwitchChatMessage(channelID, 'Ando en mantenimiento, un bug cibernetico se comio mis circuitos');
        //     }
        //     return;
        // };

        if(res && res.error) {
            // logger({error: true, message: res.message, response: res, username: messageEventData.chatter_user_name, channel: messageEventData.channel_name}, true, channelID, `command-${channelID}-${command}-${messageEventData.chatter_user_name}`);
        }

        if (!res) return;
        await traced('chat_stage', 'delivery', () => deliverAstMessage(channelID, { parsedText: res!.message || '', commandReferences: res!.commandReferences,
            origin: 'command', actor: chatActor(messageEventData), referencePath: 'chat' }));
    } catch (err) {
        messageHandlerFailed = true;
        await logError({
            function: 'messageHandler',
            error: err instanceof Error ? err.message : String(err)
        }, { channelId: channelID, destination: 'both' });
    } finally {
        endMessageHandlerMetric(metricTracker, messageHandlerFailed);
        if (messageHandlerFailed) traceOutcome('error');
    }
}, channelID);

/**
 * Legacy wrapper kept for numeric call sites: delegates to the full identity
 * resolver and returns only the numeric level.
 */
async function giveUserLevel(channelID: string, messageEventData: IChatMessage): Promise<number> {
    const identity = await resolveUserIdentity(channelID, messageEventData);
    return identity.level;
}
