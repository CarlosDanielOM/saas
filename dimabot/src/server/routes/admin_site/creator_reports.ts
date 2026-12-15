// Only closed vocabulary and measured evidence cross the named Admin boundary.
// In particular, never spread private nested objects from the analytics service.
import { MODULES, PLATFORMS, PRODUCT_ACTIONS } from '../../../utils/growth/events.js';
import { replayID } from '../replay.js';

const streamStates = ['used', 'quiet_enabled', 'disabled', 'unknown'];
const kinds = ['signup', 'account_authorized', 'dashboard_return', 'feature_configured', 'product_action',
    'stream', 'offline_use', 'subscription_paid', 'subscription_state', 'pack_paid', 'replay'];
const plans = ['free', 'premium', 'pro', 'unknown'];
const statuses = ['trialing', 'active', 'past_due', 'canceling', 'ended'];

function requireValid(ok: unknown): asserts ok {
    if (!ok) throw new Error('Invalid creator report');
}

function object(value: unknown): Record<string, unknown> {
    requireValid(value && typeof value === 'object' && !Array.isArray(value));
    return value as Record<string, unknown>;
}

function choice(value: unknown, options: readonly string[]) {
    requireValid(typeof value === 'string' && options.includes(value));
    return value;
}

function count(value: unknown) {
    requireValid(typeof value === 'number' && Number.isSafeInteger(value) && value >= 0);
    return value;
}

function flag(value: unknown) {
    requireValid(typeof value === 'boolean');
    return value;
}

function timestamp(value: unknown) {
    requireValid(typeof value === 'string' && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value) && Number.isFinite(Date.parse(value)));
    return value;
}

function modules(value: unknown) {
    return Object.fromEntries(Object.entries(object(value)).map(([key, n]) => [choice(key, MODULES), count(n)]));
}

export function reportMetadata(value: unknown) {
    const data = object(value);
    const window = object(data.window);
    const days = count(window.days);
    requireValid([7, 30, 90, 365].includes(days));
    return { window: { from: timestamp(window.from), to: timestamp(window.to), days }, truncated: flag(data.truncated) };
}

function period(input: unknown) {
    const p = object(input);
    const streams = count(p.streams), used = count(p.used), quiet_enabled = count(p.quiet_enabled);
    const disabled = count(p.disabled), unknown = count(p.unknown);
    requireValid(used + quiet_enabled + disabled + unknown === streams);
    return { streams, used, quiet_enabled, disabled, unknown, uses: count(p.uses), modules: modules(p.modules), active: flag(p.active) };
}

export function healthEvidence(row: Record<string, unknown>) {
    const date = (key: string) => row[key] === null ? null : timestamp(row[key]);
    requireValid(Array.isArray(row.lost_modules) && row.lost_modules.length <= MODULES.length);
    return {
        current: period(row.current), previous: period(row.previous),
        last_active_at: date('last_active_at'), signup_at: date('signup_at'), setup_at: date('setup_at'),
        setup_module: row.setup_module === null ? null : choice(row.setup_module, MODULES),
        first_stream_at: date('first_stream_at'), setup_used: flag(row.setup_used),
        first_stream: choice(row.first_stream, [...streamStates, 'no_setup', 'waiting', 'pending']),
        lost_modules: row.lost_modules.map(key => choice(key, MODULES)),
        paid_at: date('paid_at'), cancel_at: date('cancel_at'),
        cancel_status: row.cancel_status === null ? null : choice(row.cancel_status, ['canceling', 'ended']),
        before_paid: row.before_paid === null ? null : period(row.before_paid),
        before_cancel: row.before_cancel === null ? null : period(row.before_cancel),
    };
}

export function timelineEvents(value: unknown) {
    requireValid(Array.isArray(value) && value.length <= 300);
    return value.map(item => {
        const row = object(item);
        const kind = choice(row.kind, kinds);
        const event = { at: timestamp(row.at), kind };
        const platform = () => choice(row.platform, PLATFORMS);
        switch (kind) {
            case 'stream':
                return { ...event, platform: platform(), state: choice(row.state, streamStates),
                    count: count(row.count), modules: modules(row.modules),
                    ended_at: row.ended_at === undefined ? undefined : timestamp(row.ended_at) };
            case 'offline_use':
                return { ...event, platform: platform(), module: choice(row.module, MODULES), count: count(row.count) };
            case 'account_authorized':
                return { ...event, platform: platform() };
            case 'feature_configured':
                return { ...event, platform: platform(), module: choice(row.module, MODULES) };
            case 'product_action':
                return { ...event, action: choice(row.action, PRODUCT_ACTIONS) };
            case 'subscription_paid':
            case 'pack_paid':
            case 'subscription_state':
                return { ...event, plan: choice(row.plan, plans),
                    status: kind === 'subscription_state' ? choice(row.status, statuses) : undefined,
                    amount_cents: row.amount_cents === undefined ? undefined : count(row.amount_cents) };
            case 'replay':
                requireValid(typeof row.session === 'string' && replayID.test(row.session));
                return { ...event, session: row.session, errors: count(row.errors), repeats: count(row.repeats) };
            default:
                return event;
        }
    });
}
