import Users from '../../../schemas/users.schema.js';
import { createGrowthIds, type Platform } from '../../../utils/growth/events.js';
import { AdminRequestError } from './shared.js';

type Account = { name: string; platform: Platform; channelID: string };
type Creator = Account & { plan: string; accounts: Account[] };
type DirectoryUser = {
    _id: unknown; plan_tier?: string;
    accounts: Array<{ type: string; id: string; account_role?: string; name?: string }>;
};

function validName(name: unknown): name is string {
    return typeof name === 'string' && /^[a-zA-Z0-9_-]{1,64}$/.test(name);
}

// A missing display name must not hide an otherwise available report.
export async function oneBroadcaster(platform: unknown, channelID: unknown) {
    accountKey(platform,channelID);
    const owners = await Users.find({accounts:{$elemMatch:{type:platform,id:channelID,account_role:{$ne:'bot'}}}})
        .select('_id accounts.type accounts.id accounts.account_role accounts.name').limit(2).maxTimeMS(1500).lean();
    const account = owners.length === 1 && owners[0].accounts.find(a => a.type===platform && a.id===channelID &&
        (a.account_role == null || a.account_role==='broadcaster'));
    if (!account) throw new AdminRequestError('Broadcaster unavailable',404);
    const ref = createGrowthIds(process.env.GROWTH_HMAC_KEY ?? '').creatorRef(String(owners[0]._id));
    return {ref,name:validName(account.name) ? account.name : undefined};
}

export function accountKey(platform: unknown, channelID: unknown) {
    if ((platform !== 'twitch' && platform !== 'kick') || typeof channelID !== 'string' || !/^[1-9]\d{0,19}$/.test(channelID)) {
        throw new AdminRequestError('Invalid broadcaster');
    }
    return platform + ':' + channelID;
}

// Build a request-local reverse index. No persistent mapping or cached names.
// Check every account before using it as a link to a workspace. A shared
// channel ID on different platforms is fine, an ambiguous owner is not.
export function creatorDirectory(users: DirectoryUser[], key: string) {
    const ids = createGrowthIds(key);
    const channels = new Map<string, string | null>();
    const candidates = new Map<string, {plan: string; accounts: Account[]}>();
    for (const user of users) {
        const ref = ids.creatorRef(String(user._id));
        const accounts: Account[] = [];
        for (const a of user.accounts ?? []) {
            if (!a || (a.account_role != null && a.account_role !== 'broadcaster')) continue;
            if ((a.type !== 'twitch' && a.type !== 'kick') || typeof a.id !== 'string' || !/^[1-9]\d{0,19}$/.test(a.id)) continue;
            const channel = accountKey(a.type, a.id);
            channels.set(channel, channels.has(channel) && channels.get(channel) !== ref ? null : ref);
            // Never use the Mongo profile name, free text, or an email address.
            if (validName(a.name) && !accounts.some(item=>item.platform===a.type && item.channelID===a.id)) {
                accounts.push({platform:a.type,channelID:a.id,name:a.name});
            }
        }
        const plan = user.plan_tier;
        candidates.set(ref,{accounts,plan: plan === 'free' || plan === 'premium' || plan === 'pro' ? plan : 'unknown'});
    }
    const people = new Map<string, Creator>();
    for (const [ref, row] of candidates) {
        const accounts = row.accounts.filter(a=>channels.get(accountKey(a.platform,a.channelID))===ref);
        const primary = accounts.find(a=>a.platform==='twitch') ?? accounts[0];
        if (primary) people.set(ref,{...primary,plan:row.plan,accounts});
    }
    return {
        people,
        resolve(platform: unknown, channelID: unknown) {
            const ref = channels.get(accountKey(platform,channelID));
            const account = ref && people.get(ref)?.accounts.find(a=>a.platform===platform && a.channelID===channelID);
            if (!ref || !account) throw new AdminRequestError('Broadcaster unavailable',404);
            return { ref, account };
        }
    };
}

export async function directory() {
    // At the current scale this is one small projected query. Never join a
    // partial index: it could hide a second owner for the same channel.
    const limit = 10000;
    const users = await Users.find({ 'accounts.type': { $in: ['twitch','kick'] } })
        .select('_id plan_tier accounts.type accounts.id accounts.account_role accounts.name')
        .limit(limit+1).maxTimeMS(3000).lean();
    if (users.length > limit) throw new Error('Creator directory unavailable');
    return creatorDirectory(users,process.env.GROWTH_HMAC_KEY ?? '');
}
