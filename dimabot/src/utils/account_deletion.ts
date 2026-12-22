import { eraseGrowth } from '../utils/growth/enrollment.js';
import TwitchStreamers from '../classes/twitch_streamers.class.js';
import EventsubSchema from '../schemas/eventsub.schema.js';
import { AdminSchema } from '../schemas/admin.schema.js';
import { AstVariablesSchema } from '../schemas/ast_variables.schema.js';
import { ChannelAIMemorySchema } from '../schemas/channel_ai_memory.schema.js';
import { ChannelAIPersonalitySchema } from '../schemas/channel_ai_personality.schema.js';
import { ChannelStreamSummarySchema } from '../schemas/channel_stream_summary.schema.js';
import { ClipDesignSchema } from '../schemas/clip_design.schema.js';
import { CommandTimerSchema } from '../schemas/command_timer.schema.js';
import { CommandUserVariablesSchema } from '../schemas/command_user_variables.schema.js';
import { CommandsSchema } from '../schemas/commands.schema.js';
import { CountdownTimerConfigSchema } from '../schemas/countdown_timer_config.schema.js';
import { CountdownTimerSchema } from '../schemas/countdown_timer.schema.js';
import { RedemptionRewardSchema } from '../schemas/redemption_reward.schema.js';
import { TitleConfigSchema } from '../schemas/title_config.schema.js';
import { TriggerFileSchema } from '../schemas/trigger_file.schema.js';
import { TriggerSchema } from '../schemas/trigger.schema.js';
import UsersSchema from '../schemas/users.schema.js';
import { unsubscribeTwitchEvent } from './eventsub.js';
import { cleanupChannelMediaOwnership } from './media_cleanup.js';
import { deleteChannelDimafxData, type IDeleteChannelDimafxResult } from './dimafx_data.js';
import { deleteChannelSiteAgentData } from '../site_agent/cleanup.js';
import { decrementSiteAnalytics } from './siteanalytics.js';
import { deleteChannelMemoryEmbeddingsByChannel } from './qdrant/functions/memory/sync_memory.qdrant.js';
import { revokeUserOAuth } from '../server/oauth/service.js';
import { revokePolarSubscriptionsForAccount } from './polar_account_cancellation.js';
import { ModerationDecision } from '../schemas/moderation_decision.schema.js';
import { InteractionDisposition } from '../schemas/interaction_disposition.schema.js';
import { purgeChannelActivity } from './activity_log.js';
import { ChatSoundChannel } from '../chat_sound/service.js';
import { BrandBannerSessions } from '../overlays/live/brand_banner.live.js';

export interface IDeleteAccountOptions {
    channelID: string;
    channelName?: string;
    userID: string;
    authorizedAccountsCount: number;
}

export interface IDeleteAccountResult extends IDeleteChannelDimafxResult {
    polarSubscriptionsRevoked: number;
    commandsDeleted: number;
    commandVariablesDeleted: number;
    eventsubsDeleted: number;
    rewardsDeleted: number;
    triggersDeleted: number;
    adminsDeleted: number;
    triggerFilesDeleted: number;
    clipDesignsDeleted: number;
    titleConfigsDeleted: number;
    countdownTimersDeleted: number;
    countdownConfigsDeleted: number;
    commandTimersDeleted: number;
    personalitiesDeleted: number;
    memoriesDeleted: number;
    streamSummariesDeleted: number;
    adminAssignmentsDeleted: number;
    usersDeleted: number;
    mediaLibraryItemsRemoved: number;
    privateAssetsDeleted: number;
    publicAssetsTransferred: number;
    mediaAssetCountsUpdated: number;
}

export async function deleteAccountPermanently(options: IDeleteAccountOptions): Promise<IDeleteAccountResult> {
    const { channelID, channelName, userID, authorizedAccountsCount } = options;

    if (!channelID || !userID) {
        throw new Error('channelID and userID are required for account deletion');
    }

    // End billing first: if Polar can't confirm, nothing is deleted and the user can retry,
    // instead of being charged for an account that no longer exists.
    const polarSubscriptionsRevoked = await revokePolarSubscriptionsForAccount(userID);

    // Block delayed telemetry replays before removing our only reliable creator mapping.
    await eraseGrowth(userID);

    // Revoke before deletion; cached access tokens must fail immediately afterward.
    await revokeUserOAuth(userID, channelID);

    console.log('[ACCOUNT_DELETION] Starting permanent deletion', {
        channelID,
        channelName,
        userID,
        polarSubscriptionsRevoked,
        timestamp: new Date().toISOString()
    });

    const existingEventsubs = await EventsubSchema.find({ channelID }).select('id').lean();
    console.log('[ACCOUNT_DELETION] Found eventsubs to unsubscribe', {
        channelID,
        count: existingEventsubs.length
    });

    let unsubscribedEventsubs = 0;
    let failedEventsubUnsubscribes = 0;
    for (const eventsub of existingEventsubs) {
        if (!eventsub.id) {
            continue;
        }

        try {
            const unsubscribeResult = await unsubscribeTwitchEvent(eventsub.id);
            if (unsubscribeResult?.error || Number(unsubscribeResult?.status || 0) !== 204) {
                failedEventsubUnsubscribes++;
                console.error('[ACCOUNT_DELETION] Failed to unsubscribe eventsub', {
                    channelID,
                    eventsubID: eventsub.id,
                    timestamp: new Date().toISOString()
                });
            } else {
                unsubscribedEventsubs++;
            }
        } catch (error) {
            failedEventsubUnsubscribes++;
            console.error('[ACCOUNT_DELETION] Error unsubscribing eventsub', {
                channelID,
                eventsubID: eventsub.id,
                error: error instanceof Error ? error.message : String(error),
                timestamp: new Date().toISOString()
            });
        }
    }
    if (failedEventsubUnsubscribes > 0) {
        throw new Error(`Failed to unsubscribe ${failedEventsubUnsubscribes} Twitch event subscription(s)`);
    }

    const memoryEmbeddingDelete = await deleteChannelMemoryEmbeddingsByChannel(channelID);
    if (memoryEmbeddingDelete.error) {
        throw new Error(memoryEmbeddingDelete.message || 'Failed to delete channel memory embeddings');
    }

    const [commandsDelete, astVariablesDelete, commandVariablesDelete, eventsubsDelete, rewardsDelete, triggersDelete, adminsDelete] = await Promise.all([
        CommandsSchema.deleteMany({ channelID }),
        // Include older trigger and login scopes, even when the original command is gone.
        AstVariablesSchema.deleteMany({ channelID }),
        CommandUserVariablesSchema.deleteMany({ channelID }),
        EventsubSchema.deleteMany({ channelID }),
        RedemptionRewardSchema.deleteMany({ channelID }),
        TriggerSchema.deleteMany({ channelID }),
        AdminSchema.deleteMany({ channelID })
    ]);

    console.log('[ACCOUNT_DELETION] Phase 1 complete - core deletions', {
        channelID,
        commandsDeleted: commandsDelete.deletedCount ?? 0,
        eventsubsDeleted: eventsubsDelete.deletedCount ?? 0
    });

    if ((commandsDelete.deletedCount ?? 0) > 0) {
        await decrementSiteAnalytics('total_commands', commandsDelete.deletedCount ?? 0);
    }

    const [
        mediaCleanup,
        triggerFilesDelete,
        clipDesignsDelete,
        titleConfigsDelete,
        countdownTimersDelete,
        countdownConfigsDelete,
        commandTimersDelete,
        personalitiesDelete,
        memoriesDelete,
        streamSummariesDelete,
        dimafxDelete,
        siteAgentDelete,
        moderationDecisionsDelete,
        activityLogsDelete,
        chatSoundDelete,
        bannerSessionsDelete,
        billingEmailsDelete
    ] = await Promise.all([
        cleanupChannelMediaOwnership({ channelID, userID }),
        TriggerFileSchema.deleteMany({ channelID }),
        ClipDesignSchema.deleteMany({ channelID }),
        TitleConfigSchema.deleteMany({ channelID }),
        CountdownTimerSchema.deleteMany({ channelID }),
        CountdownTimerConfigSchema.deleteMany({ channelID }),
        CommandTimerSchema.deleteMany({ channelID }),
        ChannelAIPersonalitySchema.deleteMany({ channelID }),
        ChannelAIMemorySchema.deleteMany({ channelID }),
        ChannelStreamSummarySchema.deleteMany({ channelID }),
        deleteChannelDimafxData(channelID),
        deleteChannelSiteAgentData(channelID).catch((err: unknown) => {
            console.error('[ACCOUNT_DELETION] Site agent cleanup failed', { channelID, error: err instanceof Error ? err.message : String(err) });
            return { sessionsDeleted: 0, changesDeleted: 0 };
        }),
        // Chat messages reviewed by chat protection, including the ones an operator labelled and kept for tuning.
        ModerationDecision.deleteMany({ channelID }),
        // The owner's debug trail for this channel (commands, chat lines, alerts), including rows other processes still hold.
        purgeChannelActivity(channelID),
        // Which finished polls and predictions were already announced or canceled.
        InteractionDisposition.deleteMany({ channelID }),
        // Chat sound settings and the channel's private OBS link.
        ChatSoundChannel.deleteOne({ _id: channelID }),
        // When the logo banner was verified on this channel.
        BrandBannerSessions.deleteMany({ channelId: channelID }),
        // Which billing emails were sent. The Go billing-emails worker owns this collection.
        UsersSchema.db.collection('billing_emails').deleteMany({ userId: String(userID) })
    ]);

    console.log('[ACCOUNT_DELETION] Phase 2 complete - additional deletions', {
        channelID,
        triggerFilesDeleted: triggerFilesDelete.deletedCount ?? 0,
        personalitiesDeleted: personalitiesDelete.deletedCount ?? 0,
        assistantSessionsDeleted: siteAgentDelete.sessionsDeleted,
        assistantChangesDeleted: siteAgentDelete.changesDeleted,
        moderationDecisionsDeleted: moderationDecisionsDelete.deletedCount ?? 0,
        activityLogsDeleted: activityLogsDelete,
        chatSoundDeleted: chatSoundDelete.deletedCount ?? 0,
        bannerSessionsDeleted: bannerSessionsDelete.deletedCount ?? 0,
        billingEmailsDeleted: billingEmailsDelete.deletedCount ?? 0,
        ...dimafxDelete
    });

    const [adminsAsAdminDelete, userDelete] = await Promise.all([
        AdminSchema.deleteMany({ adminID: channelID }),
        UsersSchema.deleteOne({
            _id: userID,
            accounts: { $elemMatch: { type: 'twitch', id: channelID, account_role: { $ne: 'bot' } } }
        })
    ]);

    console.log('[ACCOUNT_DELETION] Phase 3 complete - user deletion', {
        channelID,
        adminAssignmentsDeleted: adminsAsAdminDelete.deletedCount ?? 0,
        usersDeleted: userDelete.deletedCount ?? 0
    });

    await TwitchStreamers.updateTwitchAccountsInCache();

    if ((userDelete.deletedCount ?? 0) > 0) {
        await decrementSiteAnalytics('registered', 1);
        if (authorizedAccountsCount > 0) {
            await decrementSiteAnalytics('active', authorizedAccountsCount);
        }
    }

    const result: IDeleteAccountResult = {
        polarSubscriptionsRevoked,
        commandsDeleted: commandsDelete.deletedCount ?? 0,
        commandVariablesDeleted: (astVariablesDelete.deletedCount ?? 0) + (commandVariablesDelete.deletedCount ?? 0),
        eventsubsDeleted: unsubscribedEventsubs + (eventsubsDelete.deletedCount ?? 0),
        rewardsDeleted: rewardsDelete.deletedCount ?? 0,
        triggersDeleted: triggersDelete.deletedCount ?? 0,
        adminsDeleted: adminsDelete.deletedCount ?? 0,
        triggerFilesDeleted: triggerFilesDelete.deletedCount ?? 0,
        clipDesignsDeleted: clipDesignsDelete.deletedCount ?? 0,
        titleConfigsDeleted: titleConfigsDelete.deletedCount ?? 0,
        countdownTimersDeleted: countdownTimersDelete.deletedCount ?? 0,
        countdownConfigsDeleted: countdownConfigsDelete.deletedCount ?? 0,
        commandTimersDeleted: commandTimersDelete.deletedCount ?? 0,
        personalitiesDeleted: personalitiesDelete.deletedCount ?? 0,
        memoriesDeleted: memoriesDelete.deletedCount ?? 0,
        streamSummariesDeleted: streamSummariesDelete.deletedCount ?? 0,
        adminAssignmentsDeleted: adminsAsAdminDelete.deletedCount ?? 0,
        usersDeleted: userDelete.deletedCount ?? 0,
        mediaLibraryItemsRemoved: mediaCleanup.libraryItemsRemoved,
        privateAssetsDeleted: mediaCleanup.privateAssetsDeleted,
        publicAssetsTransferred: mediaCleanup.publicAssetsTransferred,
        mediaAssetCountsUpdated: mediaCleanup.assetCountsUpdated,
        ...dimafxDelete
    };

    console.log('[ACCOUNT_DELETION] Deletion complete', {
        channelID,
        channelName,
        result,
        timestamp: new Date().toISOString()
    });

    return result;
}
