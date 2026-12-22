import { Schema, model, type HydratedDocument, Types } from "mongoose";

export const BILLING_REMINDER_DAYS = [1, 2, 3];
export const DEFAULT_BILLING_REMINDER_DAYS = 3;

interface IToken {
    iv: string;
    content: string;
}

export interface IAccounts {
    /** Unmarked legacy accounts are broadcasters. Never infer a role from array order. */
    account_role?: 'broadcaster' | 'bot';
    _id: Types.ObjectId;
    type: 'twitch' | 'youtube' | 'kick' | 'tiktok' | 'spotify';
    id: string;
    name: string;
    email: string;
    refresh_token: IToken;
    access_token: IToken;
    access_token_expires_at: number | null;
    actived: boolean;
    chat_enabled: boolean;
    has_permissions: boolean;
    up_to_date_permissions: boolean;
}

export interface IUsers {
    _id: Types.ObjectId;
    name: string;
    email: string;
    accounts: IAccounts[];
    language?: 'en' | 'es' | null;
    /** Days before a renewal to email the streamer; missing = 3. Read by the Go billing-emails worker. */
    billing_reminder_days?: number;
    /** No longer read or written (2026-11-24): every channel defaults to the standard voice. */
    tts_default_provider?: 'kokoro';
    polar_sh_customer_id: string;
    polar_plan_event_at?: Date;
    polar_plan_event_key?: string;
    polar_plan_effects_pending?: boolean;
    polar_plan_entitlement_fingerprint?: string;
    polar_credit_snapshot?: {
        occurredAt: Date;
        eventKey: string;
        meters: Array<{ meter_id: string; consumed_units?: number; credited_units?: number; balance?: number; includesPlanCredits?: boolean }>;
    };
    plan_tier: 'free' | 'premium' | 'pro';
    plan_tier_until: Date | null;
    last_app_activity_at: Date | null;
    refreshed_at: Date;
    created_at: Date;
    updated_at: Date;
    referrerId?: Types.ObjectId;
    referralCodeUsed?: string;
    /**
     * How the referrer was set: `manual` = by the owner in the admin console (no 10% first-subscription
     * discount; the referrer is still rewarded through `referralCodeUsed`). Missing/null = signed up with a code.
     */
    referralSource?: 'code' | 'manual' | null;
    /** When the owner last set or changed the referrer by hand. */
    referralSetAt?: Date | null;
    token_balance?: number;
    applied_credit_transaction_ids?: Types.ObjectId[];
    reminder_sent_at?: Date | null;
    free_credit_reset?: {
        periodStart: Date;
        periodEnd: Date;
        status: 'initialized' | 'pending' | 'completed';
        credits: number;
        externalId: string;
        updatedAt: Date;
        completedAt?: Date | null;
    };
}

const accountsSchema = new Schema<IAccounts>({
    account_role: { type: String, enum: ['broadcaster', 'bot'] },
    type: { type: String, default: 'twitch', enum: ['twitch', 'youtube', 'kick', 'tiktok', 'spotify'] },
    id: { type: String, default: null },
    name: { type: String, default: null },
    email: { type: String, default: null },
    refresh_token: { 
        iv: { type: String, default: null },
        content: { type: String, default: null },
    },
    access_token: { 
        iv: { type: String, default: null },
        content: { type: String, default: null },
    },
    access_token_expires_at: { type: Number, default: null },
    actived: { type: Boolean, default: true },
    chat_enabled: { type: Boolean, default: true },
    has_permissions: { type: Boolean, default: true },
    up_to_date_permissions: { type: Boolean, default: true },
});

const usersSchema = new Schema<IUsers>({
    name: String,
    email: String,
    accounts: [accountsSchema],
    language: { type: String, enum: ['en', 'es'], default: null },
    billing_reminder_days: { type: Number, enum: BILLING_REMINDER_DAYS },
    tts_default_provider: { type: String, enum: ['kokoro'] },
    polar_sh_customer_id: { type: String, default: null },
    polar_plan_event_at: { type: Date },
    polar_plan_event_key: { type: String },
    polar_plan_effects_pending: { type: Boolean },
    polar_plan_entitlement_fingerprint: { type: String },
    polar_credit_snapshot: {
        type: new Schema({
            occurredAt: { type: Date, required: true },
            eventKey: { type: String, required: true },
            meters: { type: [Schema.Types.Mixed], required: true }
        }, { _id: false }),
        select: false
    },
    plan_tier: { type: String, default: 'free', enum: ['free', 'premium', 'pro'] },
    plan_tier_until: { type: Date, default: null },
    last_app_activity_at: { type: Date, default: null },
    refreshed_at: { type: Date, default: Date.now },
    referrerId: { type: Schema.Types.ObjectId, ref: 'users', default: null },
    referralCodeUsed: { type: String, default: null },
    referralSource: { type: String, enum: ['code', 'manual', null], default: null },
    referralSetAt: { type: Date, default: null },
    token_balance: { type: Number, default: 0 },
    applied_credit_transaction_ids: { type: [Schema.Types.ObjectId], default: undefined, select: false },
    reminder_sent_at: { type: Date, default: null },
    free_credit_reset: {
        type: new Schema({
            periodStart: { type: Date, required: true },
            periodEnd: { type: Date, required: true },
            status: { type: String, enum: ['initialized', 'pending', 'completed'], required: true },
            credits: { type: Number, required: true, min: 0 },
            externalId: { type: String, required: true },
            updatedAt: { type: Date, required: true },
            completedAt: { type: Date, default: null }
        }, { _id: false }),
        default: undefined
    },
}, { timestamps: { createdAt: 'created_at', updatedAt: 'updated_at' }})

export type UserDocument = HydratedDocument<IUsers>;

const UsersSchema = model<IUsers>('users', usersSchema);

export default UsersSchema;
