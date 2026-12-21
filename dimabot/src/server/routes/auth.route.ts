import { broadcasterQuery, recordAuthorization, recordLogin, recordReturn } from '../../utils/growth/enrollment.js';
import express, { type Request, type Response } from "express";
import { getDirname } from "../../utils/pollyfills.js";
import UsersSchema, { type IUsers, type UserDocument } from "../../schemas/users.schema.js";
import { Types } from "mongoose";
import { CommandsSchema } from "../../schemas/commands.schema.js";
import TwitchStreamers from "../../classes/twitch_streamers.class.js";
import { addModerator } from "../../functions/channels/add_moderator.channel.js";
import { encrypt } from "../../utils/crypto.js";
import { SUBSCRIPTION_TYPES, migrateLegacyBitsEventsubs, subscribeTwitchEvent, unsubscribeTwitchEvent } from "../../utils/eventsub.js";
import { incrementSiteAnalytics } from "../../utils/siteanalytics.js";
import { ingestPolarSHEvent, getPolarShClient } from "../../utils/polarsh.js";
import { NO_BRAND_BANNER_DISCOUNT } from "../../utils/brand_banner_discount.js";
import { applyReferralCode } from "../../utils/referral.js";
import { sendEmail, DASHBOARD_URL, DEFAULT_DISCOUNT_CODE } from "../../utils/email/email.service.js";
import { WelcomeEmail, getWelcomeEmailSubject } from "../../utils/email/templates/welcome.js";
import EventsubSchema from "../../schemas/eventsub.schema.js";
import { AdminSchema } from "../../schemas/admin.schema.js";
import { TriggerSchema } from "../../schemas/trigger.schema.js";
import { TriggerFileSchema } from "../../schemas/trigger_file.schema.js";
import { RedemptionRewardSchema } from "../../schemas/redemption_reward.schema.js";
import { CommandUserVariablesSchema } from "../../schemas/command_user_variables.schema.js";
import { authMiddleware } from "../../middleware/auth.middleware.js";
import { mockAuthGate } from "../services/mock_auth_gate.js";
import {
    getChannelAccessContext,
    getChannelAccessDecisions,
    MAX_ACCESS_PERMISSIONS,
    parsePermissionList
} from "../../middleware/admin.middleware.js";
import { CHANNEL_WEBSITE_ACCESS_PERMISSIONS } from "../../middleware/channel_permissions.js";
import { ensureReservedCommands } from "../services/command_defaults.service.js";
import { seedDefaultModerationSettings } from '../../utils/moderation/defaults.js';
import { cleanupChannelMediaOwnership } from '../../utils/media_cleanup.js';
import { getDragonflyClient } from '../../utils/databases/dragonfly.database.js';
import { decrypt } from "../../utils/crypto.js";
import { refreshTwitchToken } from "../../utils/tokens.js";
import { deleteAccountPermanently } from "../../utils/account_deletion.js";
import { buildExpectedEventsubCondition } from '../../utils/eventsub_condition.js';
import { raidDirection } from '../../utils/raid_direction.js';
import { shouldRepairRaid } from '../../utils/raid_subscriptions.js';
import { accessChange, accountAge, recordAccountActivity } from '../../utils/activity_account.js';

const __dirname = getDirname(import.meta.url);

interface OAuthCallbackRequest {
    code?: string;
    state?: string;
}

interface OAuthAuthorizeRequest {
    state?: string;
    action?: 'activate' | 'reauthenticate' | 'update';
}

/** The site still sends id, name, login and email; they are ignored (the identity comes from Twitch). */
interface LoginRequestBody {
    growthVisitor?: unknown;
    referralCode?: string;
    language?: string;
}

interface ExchangeCodeRequestBody {
    code?: string;
    redirectUri?: string;
    state?: string;
}

interface MockLoginRequestBody {
    token?: string;
}

interface StandardResponse {
    error: boolean;
    message: string;
    status?: number;
    type?: string;
    data?: any;
}

interface AdminChannelSummary {
    channelID: string;
    channelName: string;
}

interface AuthenticatedUserSession {
    twitch: {
        id: string;
        login: string;
        display_name: string;
        profile_image_url?: string;
        email?: string;
    };
    app: {
        name: string;
        email: string;
        language?: 'en' | 'es' | null;
        plan_tier: string;
        plan_tier_until?: Date | null;
        actived: boolean;
        chat_enabled: boolean;
        twitch_user_id: string;
        has_permissions: boolean;
        up_to_date_permissions: boolean;
        administrating: AdminChannelSummary[];
    };
}

function resolvePersistedLanguage(language?: string | null): 'en' | 'es' {
    return String(language || '').trim().toLowerCase() === 'es' ? 'es' : 'en';
}

function resolveSessionLanguage(language?: string | null): 'en' | 'es' | null {
    if (language === 'en' || language === 'es') {
        return language;
    }

    if (typeof language === 'string' && language.trim() !== '') {
        return 'en';
    }

    return null;
}

function bearerToken(req: Request): string {
    const header = req.headers.authorization;
    if (typeof header !== 'string') return '';
    return header.startsWith('Bearer ') ? header.slice(7) : header;
}

function normalizeTwitchLogin(value?: string | null): string {
    return String(value || '').trim().toLowerCase();
}

async function getAdministratingChannels(adminID: string): Promise<AdminChannelSummary[]> {
    const rows = await AdminSchema.find({
        adminID,
        actived: true,
        permissions: { $in: CHANNEL_WEBSITE_ACCESS_PERMISSIONS }
    })
        .select('channelID channelName -_id')
        .lean();

    const deduped = new Map<string, AdminChannelSummary>();
    for (const row of rows) {
        if (!row.channelID) {
            continue;
        }

        if (!deduped.has(row.channelID)) {
            deduped.set(row.channelID, {
                channelID: row.channelID,
                channelName: row.channelName || row.channelID
            });
        }
    }

    return Array.from(deduped.values());
}

async function createReservedCommands(channelID: string, channelName: string): Promise<void> {
    await ensureReservedCommands(channelID, channelName);
}

async function subscribeAllEventSubs(channelID: string): Promise<void> {
    for (const subscription of SUBSCRIPTION_TYPES) {
        const condition = buildExpectedEventsubCondition(subscription, channelID);
        if (subscription.type === 'channel.raid' && !await shouldRepairRaid(channelID, raidDirection(condition))) continue;

        const response = await subscribeTwitchEvent(
            channelID,
            subscription.type,
            subscription.version,
            condition,
            subscription.config
        );

        if (response.error) {
            console.error(`Failed to subscribe to ${subscription.type}:`, response);
        }
    }
}

async function getUserByTwitchID(twitchID: string): Promise<UserDocument | null> {
    return UsersSchema.findOne(broadcasterQuery('twitch', twitchID));
}

async function getUserByUsername(username: string): Promise<UserDocument | null> {
    return await UsersSchema.findOne({
        'accounts.name': username,
        'accounts.type': 'twitch'
    });
}

async function syncAccountName(
    userId: Types.ObjectId,
    platformType: 'twitch' | 'youtube' | 'kick' | 'tiktok' | 'spotify',
    platformId: string,
    newName: string,
    oldName: string
): Promise<void> {
    if (!newName || !platformId || newName === oldName) {
        return;
    }

    await UsersSchema.updateOne(
        {
            _id: userId,
            accounts: { $elemMatch: { type: platformType, id: platformId, account_role: { $ne: 'bot' } } }
        },
        { $set: { 'accounts.$.name': newName } }
    );

    console.info('[AUTH] Platform account name synced', {
        userId: userId.toString(),
        platform: platformType,
        platformId,
        oldName,
        newName,
        timestamp: new Date().toISOString()
    });
}

async function getTwitchUserFromToken(accessToken: string): Promise<{
    id: string;
    login: string;
    display_name: string;
    profile_image_url?: string;
    email?: string;
} | null> {
    const response = await fetch('https://api.twitch.tv/helix/users', {
        headers: {
            'Authorization': `Bearer ${accessToken}`,
            'Client-Id': process.env.CLIENT_ID!
        }
    });

    if (!response.ok) {
        return null;
    }

    const payload = await response.json() as {
        data?: Array<{
            id: string;
            login: string;
            display_name: string;
            profile_image_url?: string;
            email?: string;
        }>;
    };

    if (!payload.data || payload.data.length === 0) {
        return null;
    }

    return payload.data[0];
}

async function getAccessContext(requesterID: string, channelID: string, permission: string): Promise<{ allowed: boolean; role: 'owner' | 'admin' | 'none' }> {
    return getChannelAccessContext(requesterID, channelID, permission);
}

function buildSessionPayload(user: IUsers, administrating: AdminChannelSummary[], id?: string): AuthenticatedUserSession {
    const twitchAccount = user.accounts.find(account => account.type === 'twitch' && account.id === id && account.account_role !== 'bot');

    return {
        twitch: {
            id: twitchAccount?.id || '',
            login: twitchAccount?.name || '',
            display_name: twitchAccount?.name || user.name,
            email: twitchAccount?.email || user.email
        },
        app: {
            name: user.name,
            email: user.email,
            language: resolveSessionLanguage(user.language),
            plan_tier: user.plan_tier,
            plan_tier_until: user.plan_tier_until,
            actived: twitchAccount?.actived || false,
            chat_enabled: twitchAccount?.chat_enabled || false,
            twitch_user_id: twitchAccount?.id || '',
            has_permissions: twitchAccount?.has_permissions || false,
            up_to_date_permissions: twitchAccount?.up_to_date_permissions || false,
            administrating
        }
    };
}

function buildSessionPayloadWithAuthenticatedUser(
    user: IUsers,
    administrating: AdminChannelSummary[],
    authenticatedUser?: {
        id?: string;
        login?: string;
        display_name?: string;
        profile_image_url?: string;
    }
): AuthenticatedUserSession {
    const payload = buildSessionPayload(user, administrating, authenticatedUser?.id);

    if (authenticatedUser?.id) {
        payload.twitch.id = authenticatedUser.id;
    }

    if (authenticatedUser?.login) {
        payload.twitch.login = authenticatedUser.login;
    }

    if (authenticatedUser?.display_name) {
        payload.twitch.display_name = authenticatedUser.display_name;
    }

    if (authenticatedUser?.profile_image_url) {
        payload.twitch.profile_image_url = authenticatedUser.profile_image_url;
    }

    return payload;
}

/**
 * The account that owns the Twitch token. Only the verified Twitch user id counts: the OAuth
 * `state` (a username) is not trusted, or one Twitch account's tokens could be saved onto
 * another streamer's account.
 */
async function resolveOAuthUser(accessToken: string): Promise<{
    user: UserDocument | null;
    twitchUser: {
        id: string;
        login: string;
        display_name: string;
        profile_image_url?: string;
        email?: string;
    } | null;
}> {
    const twitchUser = await getTwitchUserFromToken(accessToken);

    if (twitchUser?.id) {
        const userById = await getUserByTwitchID(twitchUser.id);
        if (userById) {
            return {
                user: userById,
                twitchUser
            };
        }
    }

    return {
        user: null,
        twitchUser
    };
}

function resolveMockLoginChannelID(token: string): string | null {
    const configured = process.env.MOCK_LOGIN_TWITCH_ID?.trim();
    if (configured) {
        return configured;
    }

    const suffix = token.split('-').pop() || '';
    return /^\d+$/.test(suffix) ? suffix : null;
}

function isAllowedRedirectUri(redirectUri: string): boolean {
    try {
        const parsed = new URL(redirectUri);
        if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
            return false;
        }

        if (parsed.hostname === 'localhost') {
            return true;
        }

        return parsed.hostname === 'domdimabot.com' || parsed.hostname.endsWith('.domdimabot.com');
    } catch {
        return false;
    }
}

const TWITCH_AUTH_SCOPES = [
    "analytics:read:extensions", "analytics:read:games", "bits:read", "channel:manage:ads", "channel:read:ads", "channel:manage:broadcast", "channel:read:charity", "channel:edit:commercial", "channel:read:editors", "channel:manage:extensions", "channel:read:goals", "channel:read:guest_star", "channel:manage:guest_star", "channel:read:hype_train", "channel:manage:moderators", "channel:read:polls", "channel:manage:polls", "channel:read:predictions", "channel:manage:predictions", "channel:manage:raids", "channel:read:redemptions", "channel:manage:redemptions", "channel:manage:schedule", "channel:read:subscriptions", "channel:manage:videos", "channel:read:vips", "channel:manage:vips", "clips:edit", "moderation:read", "moderator:manage:announcements", "moderator:manage:automod", "moderator:read:automod_settings", "moderator:manage:automod_settings", "moderator:manage:banned_users", "moderator:read:blocked_terms", "moderator:manage:blocked_terms", "moderator:read:chat_messages", "moderator:manage:chat_messages", "moderator:read:chat_settings", "moderator:manage:chat_settings", "moderator:read:chatters", "moderator:read:followers", "moderator:read:guest_star", "moderator:manage:guest_star", "moderator:read:shield_mode", "moderator:manage:shield_mode", "moderator:read:shoutouts", "moderator:manage:shoutouts", "user:edit", "user:edit:follows", "user:read:blocked_users", "user:manage:blocked_users", "user:read:broadcast", "user:manage:chat_color", "user:read:email", "user:read:follows", "user:read:subscriptions", "user:manage:whispers", "channel:bot", "channel:moderate", "chat:edit", "chat:read", "user:bot", "user:read:chat", "whispers:read", "whispers:edit", "user:write:chat", "channel:manage:clips", "moderator:read:suspicious_users", "moderator:read:unban_requests", "moderator:manage:unban_requests", "moderator:read:warnings", "moderator:manage:warnings"
];

async function exchangeOAuthCode(code: string, redirectUri: string): Promise<{ access_token: string; refresh_token: string; expires_in: number; error?: string }> {
    const params = new URLSearchParams({
        client_id: process.env.CLIENT_ID!,
        client_secret: process.env.CLIENT_SECRET!,
        code: code,
        grant_type: 'authorization_code',
        redirect_uri: redirectUri
    });

    // Credentials go in the POST body (per Twitch docs), never in the URL query string.
    const response = await fetch('https://id.twitch.tv/oauth2/token', {
        method: 'POST',
        headers: {
            'Content-Type': 'application/x-www-form-urlencoded'
        },
        body: params.toString()
    });

    const data = await response.json();

    if (data.error) {
        return { access_token: '', refresh_token: '', expires_in: 0, error: data.error };
    }

    return {
        access_token: data.access_token,
        refresh_token: data.refresh_token,
        expires_in: typeof data.expires_in === 'number' ? data.expires_in : 7200,
    };
}

async function seedTwitchTokenCache(channelID: string, accessToken: string, refreshToken: string, expiresIn: number): Promise<void> {
    const cache = await getDragonflyClient('AuthRoute token cache');
    const expiresAt = Math.floor(Date.now() / 1000) + expiresIn;

    await cache.hSet(`accounts:twitch:${channelID}:data`, 'access_token', accessToken);
    await cache.hSet(`accounts:twitch:${channelID}:data`, 'refresh_token', refreshToken);
    await cache.hSet(`accounts:twitch:${channelID}:data`, 'expires_at', String(expiresAt));
    await cache.hSet(`accounts:twitch:${channelID}:data`, 'has_permissions', 'true');
    await cache.hSet(`accounts:twitch:${channelID}:data`, 'up_to_date_permissions', 'true');
    // Persist current-state reconciliation after the new credentials are usable.
    // The cron recovery path retries this request without replaying old streams.
    const { enqueueStreamOperationsReconciliation } = await import('../../domain_events/stream_operations_events.js');
    await enqueueStreamOperationsReconciliation(channelID);
}

async function cleanupLegacyBitsSubscriptions(channelID: string): Promise<void> {
    try {
        const migrationResult = await migrateLegacyBitsEventsubs(channelID);

        if (migrationResult.errors.length > 0) {
            console.error('[AUTH] Legacy bits cleanup encountered errors', {
                channelID,
                errors: migrationResult.errors,
                timestamp: new Date().toISOString()
            });
        }
    } catch (error) {
        console.error('[AUTH] Legacy bits cleanup failed', {
            channelID,
            error: error instanceof Error ? error.message : String(error),
            stack: error instanceof Error ? error.stack : undefined,
            timestamp: new Date().toISOString()
        });
    }
}

async function updateUserDataTokens(
    userId: string,
    channelId: string,
    accessToken: string,
    refreshToken: string,
    activate: boolean = false,
    expiresIn?: number,
    options: { setChatEnabled?: boolean } = {}
): Promise<UserDocument | StandardResponse | null> {
    if (!accessToken || !refreshToken) {
        return {
            error: true,
            message: '[⚠️] Missing access token or refresh token, please try again [/⚠️]',
            status: 400,
            type: 'error'
        };
    }
    
    const encryptedToken = encrypt(accessToken);
    const encryptedRefreshToken = encrypt(refreshToken);

    const updateData: any = {
        'accounts.$.access_token': encryptedToken,
        'accounts.$.refresh_token': encryptedRefreshToken,
    };

    if (typeof expiresIn === 'number' && Number.isFinite(expiresIn) && expiresIn > 0) {
        updateData['accounts.$.access_token_expires_at'] = Math.floor(Date.now() / 1000) + expiresIn;
    }

    if (activate) {
        updateData['accounts.$.actived'] = true;
        // Only flows that also create the chat subscription may mark the bot as in chat.
        if (options.setChatEnabled !== false) {
            updateData['accounts.$.chat_enabled'] = true;
        }
        updateData['accounts.$.up_to_date_permissions'] = true;
        updateData['accounts.$.has_permissions'] = true;
    }

    return await UsersSchema.findOneAndUpdate(
        { _id: userId, ...broadcasterQuery('twitch', channelId) },
        { $set: updateData },
        { new: true }
    );
}

/**
 * Full access ("activation") after a successful Twitch approval: stores the broadcaster token,
 * makes the bot a moderator, subscribes the Twitch events and adds the default commands.
 * First activation also grants the free benefits, sends the welcome email and seeds automod.
 * Shared by /register and by /reauthenticate when the verified account never activated.
 */
async function activateFromOAuth(
    res: Response,
    user: UserDocument,
    twitchUser: Awaited<ReturnType<typeof resolveOAuthUser>>['twitchUser'],
    access_token: string,
    refresh_token: string,
    expires_in: number,
    via: 'register' | 'reconnect'
): Promise<Response | void> {
    const twitchAccountIndex = user.accounts.findIndex(acc => acc.type === 'twitch' && acc.id === twitchUser?.id && acc.account_role !== 'bot');
    if (twitchAccountIndex === -1) {
        return res.status(404).send('Twitch account not found');
    }

    const twitchAccount = user.accounts[twitchAccountIndex];
    const channelID = twitchAccount.id;
    const wasFirstActivation = !twitchAccount.actived;
    // Read before the tokens are stored: what this approval meant for the owner's activity feed.
    const change = accessChange(twitchAccount);
    const streamerActor = { id: channelID, login: twitchUser?.login || twitchAccount.name, name: twitchUser?.display_name || null };

    const updatedUser = await updateUserDataTokens(
        user._id.toString(), channelID,
        access_token,
        refresh_token,
        true,
        expires_in
    );

    if (!updatedUser) {
        return res.status(500).send('Internal server error');
    }

    if (wasFirstActivation && (updatedUser as IUsers).polar_sh_customer_id) {
        const ingestResult = await ingestPolarSHEvent({
            customerId: (updatedUser as IUsers).polar_sh_customer_id,
            cost: -25,
            reason: 'Free benefits',
            mode: 'immediate',
            // Activation credits are a grant: never discounted.
            discount: NO_BRAND_BANNER_DISCOUNT
        });

        if (ingestResult.error) {
            console.error('[AUTH/REGISTER] PolarSH ingest failed', {
                error: ingestResult,
                channelID,
                timestamp: new Date().toISOString()
            });
        }
    }

    // Send welcome email on first activation
    if (wasFirstActivation) {
        const userEmail = (updatedUser as IUsers).email || twitchAccount.email;
        if (userEmail) {
            const streamerName = twitchAccount.name || (updatedUser as IUsers).name || 'Streamer';
            const discountCode = DEFAULT_DISCOUNT_CODE || '';
            const userLanguage = (updatedUser as IUsers).language === 'es' ? 'es' : 'en';
            void sendEmail({
                to: userEmail,
                subject: getWelcomeEmailSubject(userLanguage),
                emailComponent: WelcomeEmail({
                    streamerName,
                    discountCode: discountCode || undefined,
                    dashboardLink: DASHBOARD_URL,
                    language: userLanguage
                })
            }).catch((emailError) => {
                console.error('[AUTH/REGISTER] Failed to send welcome email', {
                    error: emailError instanceof Error ? emailError.message : String(emailError),
                    userId: (updatedUser as IUsers)._id.toString(),
                    email: userEmail,
                    timestamp: new Date().toISOString()
                });
            });
        }
    }

    // Seed before the bot cache / EventSub so chat cannot cache a
    // 5-minute "no settings" miss ahead of the default-on document.
    if (wasFirstActivation) {
        await seedDefaultModerationSettings(channelID, twitchAccount.name || twitchUser?.login || '');
    }

    await TwitchStreamers.updateTwitchAccountsInCache();
    await seedTwitchTokenCache(channelID, access_token, refresh_token, expires_in);

    const streamer = await TwitchStreamers.getTwitchAccountById(channelID);

    if (streamer) {
        const addedModerator = await addModerator(channelID, '698614112');

        if (addedModerator.error && addedModerator.message !== 'user is already a mod') {
            console.error('[AUTH/REGISTER] Add moderator failed', {
                error: addedModerator,
                channelID,
                timestamp: new Date().toISOString()
            });
            recordAccountActivity({
                name: 'access', channelID, outcome: 'failed', reason: 'mod_failed', actor: streamerActor,
                data: { change, via, ...accountAge(user.created_at, user._id), plan: user.plan_tier || 'free' }
            });
            return res.status(addedModerator.status).json(addedModerator);
        }

        await subscribeAllEventSubs(channelID);

        await createReservedCommands(channelID, streamer.name);
    }

    if (twitchUser?.login && twitchAccount.name !== twitchUser.login) {
        await syncAccountName(user._id, 'twitch', channelID, twitchUser.login, twitchAccount.name);
        twitchAccount.name = twitchUser.login; // keep in-memory object consistent
    }

    await incrementSiteAnalytics('active', 1);

    recordAuthorization(user, 'twitch', channelID);
    recordAccountActivity({
        name: 'access', channelID, actor: streamerActor,
        data: { change, via, ...accountAge(user.created_at, user._id), plan: user.plan_tier || 'free' }
    });

    return res.redirect(`https://domdimabot.com/login`);
}

/**
 * A Twitch approval that broke after Twitch told us who it was. Failures before that (a cancel, a bad code)
 * are not written: the only name there is the `state` the browser sent, which anyone can make up.
 */
function recordVerifiedError(twitchUser: { id?: string; login?: string; display_name?: string } | null, via: 'register' | 'reconnect'): void {
    if (!twitchUser?.id) return;
    recordAccountActivity({
        name: 'access', channelID: twitchUser.id, outcome: 'failed', reason: 'error',
        actor: { id: twitchUser.id, login: twitchUser.login || null, name: twitchUser.display_name || null },
        data: { via }
    });
}

/** Twitch approved someone who has no account here (they never signed in on the site first). */
function recordNoAccount(twitchUser: { id?: string; login?: string; display_name?: string } | null, via: 'register' | 'reconnect'): void {
    recordAccountActivity({
        name: 'access', outcome: 'failed', reason: 'no_account',
        actor: twitchUser?.id ? { id: twitchUser.id, login: twitchUser.login || null, name: twitchUser.display_name || null } : null,
        data: { via }
    });
}

const router = express.Router();

router.get('/authorize', async (req: Request<{}, {}, {}, OAuthAuthorizeRequest>, res: Response) => {
        const username = req.query.state;
        const action = req.query.action;

        if (!username) {
            return res.status(400).json({
                error: true,
                message: 'Missing state',
                status: 400
            });
        }

        const endpoint = action === 'activate' ? 'register' : 'reauthenticate';
        const host = req.get('host') || 'api.domdimabot.com';
        const protocol = host.includes('localhost') ? 'http' : 'https';
        const redirectUri = `${protocol}://${host}/auth/${endpoint}`;

        const params = new URLSearchParams({
            response_type: 'code',
            force_verify: 'false',
            client_id: process.env.CLIENT_ID!,
            redirect_uri: redirectUri,
            scope: TWITCH_AUTH_SCOPES.join(' '),
            state: username
        });

        return res.redirect(`https://id.twitch.tv/oauth2/authorize?${params.toString()}`);
    });

router.get('/register', async (req: Request<{}, {}, {}, OAuthCallbackRequest>, res: Response) => {
        const token = req.query.code;
        const username = req.query.state;

        if (!token || !username) {
            return res.status(400).send('Missing token or username');
        }

        // Who Twitch says this is, once known: an error after that point is still tied to them.
        let verified: { id?: string; login?: string; display_name?: string } | null = null;
        try {
            const host = req.get('host') || 'api.domdimabot.com';
            const protocol = host.includes('localhost') ? 'http' : 'https';
            const oauthResult = await exchangeOAuthCode(token, `${protocol}://${host}/auth/register`);

            if (oauthResult.error) {
                console.error('[AUTH/REGISTER] OAuth token exchange failed', {
                    error: oauthResult.error,
                    username,
                    timestamp: new Date().toISOString()
                });
                return res.status(400).send(oauthResult.error);
            }

            const { access_token, refresh_token, expires_in } = oauthResult;

            const { user, twitchUser } = await resolveOAuthUser(access_token);
            verified = user ? twitchUser : null;

            if (!user) {
                recordNoAccount(twitchUser, 'register');
                return res.status(404).send('User not found');
            }

            return await activateFromOAuth(res, user, twitchUser, access_token, refresh_token, expires_in, 'register');

        } catch (error) {
            recordVerifiedError(verified, 'register');
            console.error('Error in /auth/register:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString(),
                username
            });

            return res.status(500).send('Internal server error');
        }
    });

router.get('/reauthenticate', async (req: Request<{}, {}, {}, OAuthCallbackRequest>, res: Response) => {
        const token = req.query.code;
        const username = req.query.state;

        if (!token || !username) {
            return res.status(400).send('Missing token or username');
        }

        let verified: { id?: string; login?: string; display_name?: string } | null = null;
        try {
            const host = req.get('host') || 'api.domdimabot.com';
            const protocol = host.includes('localhost') ? 'http' : 'https';
            const oauthResult = await exchangeOAuthCode(token, `${protocol}://${host}/auth/reauthenticate`);

            if (oauthResult.error) {
                console.error('[AUTH/REAUTHENTICATE] OAuth token exchange failed', {
                    error: oauthResult.error,
                    username,
                    timestamp: new Date().toISOString()
                });
                return res.status(400).send(oauthResult.error);
            }

            const { access_token, refresh_token, expires_in } = oauthResult;

            const { user, twitchUser } = await resolveOAuthUser(access_token);
            verified = user ? twitchUser : null;

            if (!user) {
                recordNoAccount(twitchUser, 'reconnect');
                return res.status(404).send('User not found');
            }

            const accountBefore = user.accounts.find((acc) => acc.type === 'twitch' && acc.id === twitchUser?.id && acc.account_role !== 'bot');

            // A "Reconnect Twitch" link used before full access: the verified account never
            // activated, so run the full activation instead of only storing tokens.
            if (!accountBefore?.actived) {
                return await activateFromOAuth(res, user, twitchUser, access_token, refresh_token, expires_in, 'reconnect');
            }

            const updatedUser = await updateUserDataTokens(
                user._id.toString(), accountBefore.id,
                access_token,
                refresh_token,
                true,
                expires_in,
                // Reauthentication refreshes tokens only; it doesn't join chat, so keep
                // the streamer's own join/leave choice.
                { setChatEnabled: false }
            );

            if (!updatedUser) {
                return res.status(500).send('Internal server error');
            }

            await TwitchStreamers.updateTwitchAccountsInCache();

            const twitchAccount = (updatedUser as IUsers).accounts.find(acc => acc.type === 'twitch' && acc.id === accountBefore.id && acc.account_role !== 'bot');

            if (twitchAccount) {
                await seedTwitchTokenCache(twitchAccount.id, access_token, refresh_token, expires_in);
                await TwitchStreamers.getTwitchAccountById(twitchAccount.id);

                if (twitchUser?.login && twitchAccount.name !== twitchUser.login) {
                    await syncAccountName(user._id, 'twitch', twitchAccount.id, twitchUser.login, twitchAccount.name);
                    twitchAccount.name = twitchUser.login;
                }

                recordAuthorization(user, 'twitch', twitchAccount.id);
                recordAccountActivity({
                    name: 'access', channelID: twitchAccount.id,
                    actor: { id: twitchAccount.id, login: twitchUser?.login || twitchAccount.name, name: twitchUser?.display_name || null },
                    data: { change: accessChange(accountBefore), via: 'reconnect', ...accountAge(user.created_at, user._id), plan: user.plan_tier || 'free' }
                });
            }

            return res.redirect(`https://domdimabot.com/login`);

        } catch (error) {
            recordVerifiedError(verified, 'reconnect');
            console.error('Error in /auth/reauthenticate:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString(),
                username
            });

            return res.status(500).send('Internal server error');
        }
    });

router.post('/exchange-code', async (req: Request<{}, {}, ExchangeCodeRequestBody>, res: Response) => {
        const { code, redirectUri, state } = req.body;

        if (!code || !redirectUri) {
            return res.status(400).json({
                error: true,
                message: 'Missing code or redirectUri',
                status: 400
            });
        }

        if (!isAllowedRedirectUri(redirectUri)) {
            return res.status(400).json({
                error: true,
                message: 'Invalid redirectUri',
                status: 400
            });
        }

        try {
            const oauthResult = await exchangeOAuthCode(code, redirectUri);

            if (oauthResult.error) {
                return res.status(400).json({
                    error: true,
                    message: oauthResult.error,
                    status: 400
                });
            }

            const twitchUser = await getTwitchUserFromToken(oauthResult.access_token);
            if (!twitchUser) {
                return res.status(401).json({
                    error: true,
                    message: 'Unable to fetch Twitch user from token',
                    status: 401
                });
            }

            return res.status(200).json({
                error: false,
                message: 'Code exchanged successfully',
                status: 200,
                data: {
                    access_token: oauthResult.access_token,
                    refresh_token: oauthResult.refresh_token,
                    twitch_user: twitchUser,
                    state: state || null
                }
            });
        } catch (error) {
            console.error('Error in POST /auth/exchange-code:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.get('/session', authMiddleware as any, async (req: any, res: Response) => {
        const requesterID = req.user?.id;

        if (!requesterID) {
            return res.status(401).json({
                error: true,
                message: 'Unauthorized',
                status: 401
            });
        }

        try {
            const user = await getUserByTwitchID(requesterID);
            if (!user) {
                return res.status(404).json({
                    error: true,
                    message: 'User not found',
                    status: 404
                });
            }

            const administrating = await getAdministratingChannels(requesterID);
            recordReturn(String(user._id));

            return res.status(200).json({
                error: false,
                message: 'Session fetched successfully',
                status: 200,
                data: buildSessionPayloadWithAuthenticatedUser(user, administrating, req.user)
            });
        } catch (error) {
            console.error('Error in GET /auth/session:', {
                requesterID,
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.get('/access/:channelID', authMiddleware as any, async (req: any, res: Response) => {
        const requesterID = req.user?.id;
        const permission = req.query.permission || 'dashboard:view';
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;

        if (!requesterID) {
            return res.status(401).json({
                error: true,
                message: 'Unauthorized',
                status: 401
            });
        }

        // Batch form: ?permissions=a,b,c answers every permission for this channel in one request.
        const batch = parsePermissionList(req.query.permissions);
        if (batch !== null) {
            if (batch.length === 0) {
                return res.status(400).json({
                    error: true,
                    message: `permissions must list 1-${MAX_ACCESS_PERMISSIONS} permission names`,
                    status: 400
                });
            }

            try {
                const decisions = await getChannelAccessDecisions(requesterID, channelIdStr, batch);
                return res.status(200).json({
                    error: false,
                    message: 'Access resolved',
                    status: 200,
                    data: {
                        allowed: Object.values(decisions.permissions).every(Boolean),
                        role: decisions.role,
                        channelID: channelIdStr,
                        permissions: decisions.permissions
                    }
                });
            } catch (error) {
                console.error('Error in GET /auth/access/:channelID (batch):', {
                    requesterID,
                    channelID: channelIdStr,
                    permissions: batch,
                    error: error instanceof Error ? error.message : String(error),
                    timestamp: new Date().toISOString()
                });
                return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
            }
        }

        try {
            const access = await getAccessContext(requesterID, channelIdStr, permission);

            return res.status(access.allowed ? 200 : 403).json({
                error: !access.allowed,
                message: access.allowed ? 'Access granted' : 'You do not have permission to access this route',
                status: access.allowed ? 200 : 403,
                data: {
                    allowed: access.allowed,
                    role: access.role,
                    channelID: channelIdStr,
                    permission
                }
            });
        } catch (error) {
            console.error('Error in GET /auth/access/:channelID:', {
                requesterID,
                channelID: channelIdStr,
                permission,
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

// Who is logging in comes from Twitch, through the access token the browser just received, never
// from the request body: a body can name anyone (security report 2026-11, H1). authMiddleware checks
// the token with Twitch for our application and gives the Twitch id and login.
router.post('/login', authMiddleware as any, async (req: any, res: Response) => {
        const body = (req.body ?? {}) as LoginRequestBody;
        const { referralCode, language } = body;
        const visitor = req.get('sec-gpc') === '1' || req.get('dnt') === '1' ? undefined : body.growthVisitor;
        const id = String(req.user?.id || '');
        const normalizedLogin = normalizeTwitchLogin(req.user?.login);

        if (!id) {
            return res.status(401).json({
                error: true,
                message: 'No token provided',
                status: 401,
                type: 'no_token'
            });
        }

        if (id === '1104868478') {
            return res.status(403).json({
                error: true,
                message: 'You are not allowed to login with this account',
                status: 403,
                type: 'error'
            });
        }

        try {
            const existingUser = await getUserByTwitchID(id);
            const persistedLanguage = resolvePersistedLanguage(language);

            if (existingUser) {
                if (!existingUser.language) {
                    existingUser.language = persistedLanguage;
                    await UsersSchema.updateOne(
                        { _id: existingUser._id },
                        { $set: { language: persistedLanguage } }
                    );
                }

                const twitchAccount = existingUser.accounts.find(acc => acc.type === 'twitch' && acc.id === id && acc.account_role !== 'bot');
                if (!twitchAccount) {
                    return res.status(404).json({
                        error: true,
                        message: 'Twitch account not found',
                        status: 404
                    });
                }

                // Sync platform account name if the Twitch username changed since last login
                if (normalizedLogin && twitchAccount.name !== normalizedLogin) {
                    await syncAccountName(existingUser._id, 'twitch', id, normalizedLogin, twitchAccount.name);
                    twitchAccount.name = normalizedLogin; // keep in-memory object consistent for response
                }

                await cleanupLegacyBitsSubscriptions(twitchAccount.id);

                recordAccountActivity({
                    name: 'signin', channelID: twitchAccount.id,
                    actor: { id, login: normalizedLogin || twitchAccount.name, name: req.user?.display_name || null },
                    data: {
                        ...accountAge(existingUser.created_at, existingUser._id),
                        plan: existingUser.plan_tier || 'free',
                        botOn: Boolean(twitchAccount.actived),
                        inChat: Boolean(twitchAccount.chat_enabled)
                    }
                });

                const administrating = await getAdministratingChannels(id);
                recordLogin(String(existingUser._id), visitor, false);

                return res.status(200).json({
                    error: false,
                    message: 'User already exists',
                    data: {
                        name: existingUser.name,
                        email: existingUser.email,
                        language: resolveSessionLanguage(existingUser.language),
                        plan_tier: existingUser.plan_tier,
                        plan_tier_until: existingUser.plan_tier_until,
                        actived: twitchAccount.actived,
                        chat_enabled: twitchAccount.chat_enabled,
                        twitch_user_id: twitchAccount.id,
                        has_permissions: twitchAccount.has_permissions,
                        up_to_date_permissions: twitchAccount.up_to_date_permissions,
                        administrating
                    }
                });
            }

            // A future bot-only link must never create a second creator or billing customer.
            if (await UsersSchema.exists({ accounts: { $elemMatch: { type: 'twitch', id, account_role: 'bot' } } })) {
                return res.status(403).json({ error: true, status: 403, message: 'A broadcaster account is required' });
            }

            // A new account: its email is the one Twitch has for this token. No answer from Twitch is
            // not the same as "no email": the visitor can simply try again.
            const twitchProfile = await getTwitchUserFromToken(bearerToken(req));
            if (!twitchProfile || twitchProfile.id !== id) {
                console.warn('[AUTH/LOGIN] Twitch gave no profile for a new account', {
                    twitchUserId: id,
                    answered: Boolean(twitchProfile),
                    timestamp: new Date().toISOString()
                });
                return res.status(503).json({
                    error: true,
                    message: 'Twitch did not answer. Please try again.',
                    status: 503,
                    type: 'twitch_unavailable'
                });
            }
            const email = String(twitchProfile.email || '').trim();

            if (!normalizedLogin || !email) {
                const reason = !email ? 'email_denied' : 'missing_name';
                console.warn('[AUTH/LOGIN] Email scope likely denied by user', {
                    twitchUserId: id,
                    hasEmail: Boolean(email),
                    hasName: Boolean(normalizedLogin),
                    timestamp: new Date().toISOString()
                });
                // No account yet, so no channel: the actor names the Twitch account instead.
                recordAccountActivity({
                    name: 'signup', outcome: 'blocked', reason,
                    actor: { id, login: normalizedLogin || twitchProfile.login || null, name: twitchProfile.display_name || null }
                });
                return res.status(400).json({
                    error: true,
                    message: 'Missing name or email',
                    status: 400,
                    code: 'AUTH_MISSING_EMAIL',
                    type: reason
                });
            }

            const encryptedAccessToken = encrypt('');
            const encryptedRefreshToken = encrypt('');

            const newUser = new UsersSchema({
                name: normalizedLogin,
                email: email,
                language: persistedLanguage,
                accounts: [{
                    type: 'twitch',
                    id: id,
                    name: normalizedLogin,
                    email: email,
                    refresh_token: encryptedRefreshToken,
                    access_token: encryptedAccessToken,
                    actived: false,
                    chat_enabled: false,
                    has_permissions: false,
                    up_to_date_permissions: false
                }],
                plan_tier: 'free',
                plan_tier_until: null,
                last_app_activity_at: new Date(),
                token_balance: 0
            });

            try {
                const polarshClient = await getPolarShClient('auth login');

                const customer = await polarshClient.customers.create({
                    email: newUser.email,
                    externalId: newUser._id.toString(),
                    name: newUser.name,
                    billingAddress: {
                        country: 'US'
                    },
                    metadata: {
                        twitch_user_id: id,
                        twitch_user_name: normalizedLogin
                    }
                });

                newUser.polar_sh_customer_id = customer.id;

                await newUser.save();
                recordLogin(String(newUser._id), visitor, true);

                const normalizedReferralCode = String(referralCode || '').trim().toLowerCase();
                let referralApplied = false;
                if (normalizedReferralCode) {
                    try {
                        referralApplied = await applyReferralCode(newUser._id, normalizedReferralCode);
                    } catch (referralError) {
                        console.error('[AUTH/LOGIN] Failed to apply referral code during user creation', {
                            referralCode: normalizedReferralCode,
                            userId: newUser._id.toString(),
                            error: referralError instanceof Error ? referralError.message : String(referralError),
                            stack: referralError instanceof Error ? referralError.stack : undefined,
                            timestamp: new Date().toISOString()
                        });
                    }
                }

                const administrating = await getAdministratingChannels(id);

                await incrementSiteAnalytics('registered', 1);

                recordAccountActivity({
                    name: 'signup', channelID: id,
                    actor: { id, login: normalizedLogin, name: twitchProfile.display_name || null },
                    // Only a code that worked: anything else is just text someone typed.
                    data: { language: persistedLanguage, referral: referralApplied ? normalizedReferralCode : null }
                });

                return res.status(201).json({
                    error: false,
                    message: 'User created',
                    data: {
                        name: newUser.name,
                        email: newUser.email,
                        language: resolveSessionLanguage(newUser.language),
                        plan_tier: newUser.plan_tier,
                        plan_tier_until: newUser.plan_tier_until,
                        actived: newUser.accounts[0].actived,
                        chat_enabled: newUser.accounts[0].chat_enabled,
                        twitch_user_id: newUser.accounts[0].id,
                        has_permissions: newUser.accounts[0].has_permissions,
                        up_to_date_permissions: newUser.accounts[0].up_to_date_permissions,
                        administrating
                    }
                });

            } catch (polarshError) {
                recordAccountActivity({
                    name: 'signup', outcome: 'failed', reason: 'billing_error',
                    actor: { id, login: normalizedLogin, name: twitchProfile.display_name || null }
                });
                console.error('[AUTH/LOGIN] PolarSH customer creation failed', {
                    error: polarshError,
                    timestamp: new Date().toISOString(),
                    id,
                    name: normalizedLogin
                });
                return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
            }

        } catch (error) {
            console.error('Error in /auth/login:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString(),
                id,
                name: normalizedLogin
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.post('/mock-login', async (req: Request<{}, {}, MockLoginRequestBody>, res: Response) => {
        // Same-machine callers only, with the token (see mock_auth_gate.ts).
        const providedToken = typeof req.body?.token === 'string' ? req.body.token : '';
        const gate = mockAuthGate(req, providedToken);
        if (gate === 'not-found') {
            return res.status(404).json({
                error: true,
                message: 'Not found',
                status: 404
            });
        }

        if (gate === 'unauthorized') {
            return res.status(401).json({
                error: true,
                message: 'Unauthorized',
                status: 401
            });
        }

        const channelID = resolveMockLoginChannelID(providedToken);
        if (!channelID) {
            return res.status(400).json({
                error: true,
                message: 'Mock login channel is not configured',
                status: 400
            });
        }

        try {
            const user = await getUserByTwitchID(channelID);
            if (!user) {
                return res.status(404).json({
                    error: true,
                    message: 'User not found',
                    status: 404
                });
            }

            const twitchAccount = user.accounts.find((account) => account.type === 'twitch' && account.id === channelID);
            if (!twitchAccount) {
                return res.status(404).json({
                    error: true,
                    message: 'Twitch account not found',
                    status: 404
                });
            }

            let accessToken = decrypt(twitchAccount.access_token) || '';
            let refreshToken = decrypt(twitchAccount.refresh_token) || '';

            if (!accessToken && !refreshToken) {
                return res.status(401).json({
                    error: true,
                    message: 'Stored Twitch tokens are missing',
                    status: 401
                });
            }

            let twitchUser = accessToken ? await getTwitchUserFromToken(accessToken) : null;
            if (!twitchUser && refreshToken) {
                const refreshed = await refreshTwitchToken(refreshToken, channelID, {
                    endpoint: 'POST /auth/mock-login',
                    url: '/auth/mock-login'
                });

                if (refreshed.kind !== 'success' || !refreshed.token || !refreshed.refreshToken) {
                    return res.status(401).json({
                        error: true,
                        message: 'Unable to refresh stored Twitch token',
                        status: 401
                    });
                }

                accessToken = refreshed.token;
                refreshToken = refreshed.refreshToken;
                twitchUser = await getTwitchUserFromToken(accessToken);
            }

            if (!twitchUser) {
                return res.status(401).json({
                    error: true,
                    message: 'Unable to fetch Twitch user from token',
                    status: 401
                });
            }

            const administrating = await getAdministratingChannels(channelID);
            const session = buildSessionPayloadWithAuthenticatedUser(user, administrating, twitchUser);

            return res.status(200).json({
                error: false,
                message: 'Mock login successful',
                status: 200,
                data: {
                    access_token: accessToken,
                    refresh_token: refreshToken,
                    twitch_user: twitchUser,
                    app: session.app
                }
            });
        } catch (error) {
            console.error('Error in POST /auth/mock-login:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.get('/mock-register', async (req: Request<{}, {}, {}, OAuthCallbackRequest>, res: Response) => {
        // Same gate as mock login: same-machine callers only, token in the `x-mock-login-token` header.
        const gate = mockAuthGate(req, req.get('x-mock-login-token'));
        if (gate === 'not-found') {
            return res.status(404).json({ error: true, message: 'Not found', status: 404 });
        }

        if (gate === 'unauthorized') {
            return res.status(401).json({ error: true, message: 'Unauthorized', status: 401 });
        }

        // A plain string only: a query object (`?state[$ne]=x`) must never reach the database filter.
        const username = typeof req.query.state === 'string' ? req.query.state : '';

        if (!username) {
            return res.status(400).json({ error: true, message: 'Missing username' });
        }

        try {
            const user = await getUserByUsername(username);

            if (!user) {
                return res.status(404).json({ error: true, message: 'User not found' });
            }

            const twitchAccount = user.accounts.find(acc => acc.type === 'twitch');
            if (!twitchAccount) {
                return res.status(404).json({ error: true, message: 'Twitch account not found' });
            }

            const channelID = twitchAccount.id;
            const wasFirstActivation = !twitchAccount.actived;

            if (wasFirstActivation && user.polar_sh_customer_id) {
                const ingestResult = await ingestPolarSHEvent({
                    customerId: user.polar_sh_customer_id,
                    cost: -25,
                    reason: 'Free benefits',
                    mode: 'immediate',
                    discount: NO_BRAND_BANNER_DISCOUNT
                });

                if (ingestResult.error) {
                    console.error('[AUTH/MOCK-REGISTER] PolarSH ingest failed', {
                        error: ingestResult,
                        channelID,
                        timestamp: new Date().toISOString()
                    });
                }
            }

            if (wasFirstActivation) {
                await seedDefaultModerationSettings(channelID, twitchAccount.name || username);
            }

            await TwitchStreamers.updateTwitchAccountsInCache();

            const streamer = await TwitchStreamers.getTwitchAccountById(channelID);

            if (streamer) {
                const addedModerator = await addModerator(channelID, '698614112');

                if (addedModerator.error && addedModerator.message !== 'user is already a mod') {
                    console.error('[AUTH/MOCK-REGISTER] Add moderator failed', {
                        error: addedModerator,
                        channelID,
                        timestamp: new Date().toISOString()
                    });
                    return res.status(addedModerator.status).json(addedModerator);
                }

                await subscribeAllEventSubs(channelID);

                await createReservedCommands(channelID, streamer.name);

                await UsersSchema.updateOne(
                    { _id: user._id, accounts: { $elemMatch: { type: 'twitch', id: channelID } } },
                    { $set: { 'accounts.$.actived': true, 'accounts.$.chat_enabled': true } }
                );

                await incrementSiteAnalytics('active', 1);

                // Send welcome email on activation
                const userEmail = user.email || twitchAccount.email;
                if (userEmail) {
                    const streamerName = twitchAccount.name || user.name || 'Streamer';
                    const discountCode = DEFAULT_DISCOUNT_CODE || '';
                    const userLanguage = user.language === 'es' ? 'es' : 'en';
                    void sendEmail({
                        to: userEmail,
                        subject: getWelcomeEmailSubject(userLanguage),
                        emailComponent: WelcomeEmail({
                            streamerName,
                            discountCode: discountCode || undefined,
                            dashboardLink: DASHBOARD_URL,
                            language: userLanguage
                        })
                    }).catch((emailError) => {
                        console.error('[AUTH/MOCK-REGISTER] Failed to send welcome email', {
                            error: emailError instanceof Error ? emailError.message : String(emailError),
                            userId: user._id.toString(),
                            email: userEmail,
                            timestamp: new Date().toISOString()
                        });
                    });
                }
            }

            return res.redirect(`https://domdimabot.com/login`);

        } catch (error) {
            console.error('Error in /auth/mock-register:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString(),
                username
            });

            return res.status(500).send('Internal server error');
        }
    });

async function performFactoryReset(channelID: string, channelName: string, userID: string): Promise<Record<string, number>> {
    const existingEventsubs = await EventsubSchema.find({ channelID }).select('id').lean();
    for (const eventsub of existingEventsubs) {
        if (!eventsub.id) {
            continue;
        }

        const unsubscribeResult = await unsubscribeTwitchEvent(eventsub.id);
        if ((unsubscribeResult as any)?.error) {
            console.error('[AUTH/FACTORY-RESET] Failed to unsubscribe eventsub', {
                channelID,
                eventsubID: eventsub.id,
                unsubscribeResult,
                timestamp: new Date().toISOString()
            });
        }
    }

    const [
        commandsDelete,
        commandVariablesDelete,
        eventsubsDelete,
        rewardsDelete,
        triggersDelete,
        adminsDelete
    ] = await Promise.all([
        CommandsSchema.deleteMany({ channelID }),
        CommandUserVariablesSchema.deleteMany({ channelID }),
        EventsubSchema.deleteMany({ channelID }),
        RedemptionRewardSchema.deleteMany({ channelID }),
        TriggerSchema.deleteMany({ channelID }),
        AdminSchema.deleteMany({ channelID })
    ]);

    const [mediaCleanup, triggerFilesDelete] = await Promise.all([
        cleanupChannelMediaOwnership({ channelID, userID }),
        TriggerFileSchema.deleteMany({ channelID })
    ]);

    await subscribeAllEventSubs(channelID);
    await createReservedCommands(channelID, channelName);

    return {
        commandsDeleted: commandsDelete.deletedCount ?? 0,
        commandVariablesDeleted: commandVariablesDelete.deletedCount ?? 0,
        eventsubsDeleted: eventsubsDelete.deletedCount ?? 0,
        rewardsDeleted: rewardsDelete.deletedCount ?? 0,
        triggersDeleted: triggersDelete.deletedCount ?? 0,
        adminsDeleted: adminsDelete.deletedCount ?? 0,
        triggerFilesDeleted: triggerFilesDelete.deletedCount ?? 0,
        mediaLibraryItemsRemoved: mediaCleanup.libraryItemsRemoved,
        privateAssetsDeleted: mediaCleanup.privateAssetsDeleted,
        publicAssetsTransferred: mediaCleanup.publicAssetsTransferred,
        mediaAssetCountsUpdated: mediaCleanup.assetCountsUpdated
    };
}

router.post('/repair', authMiddleware as any, async (req: any, res: Response) => {
        if (!req.user || !req.user.id) {
            return res.status(401).json({
                error: true,
                message: 'Unauthorized',
                status: 401
            });
        }

        try {
            const user = await getUserByTwitchID(req.user.id);

            if (!user) {
                return res.status(404).json({
                    error: true,
                    message: 'User not found',
                    status: 404
                });
            }

            const twitchAccount = user.accounts.find(acc => acc.type === 'twitch' && acc.id === req.user.id && acc.account_role !== 'bot');
            if (!twitchAccount) {
                return res.status(404).json({
                    error: true,
                    message: 'Twitch account not found',
                    status: 404
                });
            }

            const channelID = twitchAccount.id;

            const legacyBitsCleanup = await migrateLegacyBitsEventsubs(channelID);

            const existingEventSubs = await EventsubSchema.find({ channelID }).select('type condition').lean();

            const missingSubscriptions = SUBSCRIPTION_TYPES.filter(
                sub => !existingEventSubs.some(existing => existing.type === sub.type
                    && (sub.type !== 'channel.raid' || raidDirection(existing.condition) === raidDirection(sub.condition)))
            );

            let subscribedCount = 0;

            for (const subscription of missingSubscriptions) {
                const condition = buildExpectedEventsubCondition(subscription, channelID);
                if (subscription.type === 'channel.raid' && !await shouldRepairRaid(channelID, raidDirection(condition))) continue;

                const response = await subscribeTwitchEvent(
                    channelID,
                    subscription.type,
                    subscription.version,
                    condition,
                    subscription.config
                );

                if (!response.error) {
                    subscribedCount++;
                } else {
                    console.error('[AUTH/REPAIR] Subscription failed', {
                        subscriptionType: subscription.type,
                        error: response,
                        channelID,
                        timestamp: new Date().toISOString()
                    });
                }
            }

            return res.status(200).json({
                error: false,
                message: `Repaired ${subscribedCount} missing event subscriptions`,
                data: {
                    subscribedCount,
                    totalNeeded: missingSubscriptions.length,
                    legacyBitsRemoved: legacyBitsCleanup.removedLegacyCount,
                    legacyBitsCanonicalCreated: legacyBitsCleanup.createdCanonical
                }
            });

        } catch (error) {
            console.error('Error in /auth/repair:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString(),
                userId: req.user?.id
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.post('/factory-reset', authMiddleware as any, async (req: any, res: Response) => {
        try {
            const channelID = req.user?.id;
            if (!channelID) {
                return res.status(401).json({
                    error: true,
                    message: 'Unauthorized',
                    status: 401
                });
            }

            const user = await getUserByTwitchID(channelID);
            if (!user) {
                return res.status(404).json({
                    error: true,
                    message: 'User not found',
                    status: 404
                });
            }

            const twitchAccount = user.accounts.find(acc => acc.type === 'twitch' && acc.id === channelID && acc.account_role !== 'bot');
            if (!twitchAccount) {
                return res.status(404).json({
                    error: true,
                    message: 'Twitch account not found',
                    status: 404
                });
            }

            const counts = await performFactoryReset(channelID, twitchAccount.name || req.user?.login || channelID, String(user._id));

            return res.status(200).json({
                error: false,
                message: 'Factory reset completed',
                status: 200,
                data: counts
            });
        } catch (error) {
            console.error('Error in /auth/factory-reset:', {
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

router.delete('/account', authMiddleware as any, async (req: any, res: Response) => {
        try {
            const channelID = req.user?.id;
            if (!channelID) {
                return res.status(401).json({
                    error: true,
                    message: 'Unauthorized',
                    status: 401
                });
            }

            const user = await getUserByTwitchID(channelID);
            if (!user) {
                return res.status(404).json({
                    error: true,
                    message: 'User not found',
                    status: 404
                });
            }

            const twitchAccount = user.accounts.find(acc => acc.type === 'twitch' && acc.id === channelID && acc.account_role !== 'bot');
            const channelName = twitchAccount?.name || req.user?.login || channelID;

            const counts = await deleteAccountPermanently({
                channelID,
                channelName,
                userID: String(user._id),
                authorizedAccountsCount: user.accounts.filter((account) => account.actived).length
            });

            return res.status(200).json({
                error: false,
                message: 'Account and related data deleted permanently',
                status: 200,
                data: counts
            });
        } catch (error) {
            console.error('Error in DELETE /auth/account:', {
                userID: req.user?.id,
                error: error instanceof Error ? error.message : String(error),
                stack: error instanceof Error ? error.stack : undefined,
                timestamp: new Date().toISOString()
            });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        }
    });

export const authRoute = router;
