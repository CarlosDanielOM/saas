import UsersSchema from '../../../../schemas/users.schema.js';
import { getChatRetentionPlanTier } from '../../../billing.js';
import type { ChatLogRetentionTier } from './chat_log_retention.qdrant.js';

/**
 * Retention tier of a channel's owner (see `getChatRetentionPlanTier`). A channel with no known
 * user is free. Mongo and Polar errors are thrown so the nightly run skips the channel.
 */
export async function resolveChannelRetentionTier(channelID: string, now: Date): Promise<ChatLogRetentionTier> {
    const user = await UsersSchema.findOne({ accounts: { $elemMatch: { type: 'twitch', id: channelID } } })
        .select('_id plan_tier plan_tier_until polar_sh_customer_id polar_plan_event_key')
        .maxTimeMS(5_000)
        .lean()
        .exec();
    return getChatRetentionPlanTier(user, now);
}
