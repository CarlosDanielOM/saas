import { AI_CREDIT_LIMITS, AI_CREDITS_METER_ID, includesPolarPlanCredits, polarRequest } from './billing.js';
import { normalizePolarUsageEvent } from './ai_usage_receipts.js';

type Read = (path: string) => Promise<unknown>;
type State = {
    id: string;
    external_id?: string | null;
    deleted_at?: string | null;
    active_subscriptions: Array<{ product_id: string }>;
    active_meters: Array<{ meter_id: string; consumed_units: number; credited_units: number; created_at?: string; modified_at?: string | null }>;
};
type UsagePage = {
    items: Array<{ id: string; customer_id: string; name: string; source: string; timestamp: string;
        metadata: { credits: number; entry_kind?: string; category?: string } }>;
    pagination: { max_page: number; total_count: number } | { has_next_page: boolean };
};

const pageSize = 100;
const maxPages = 100;

async function readPolar(path: string): Promise<unknown> {
    return polarRequest(path, { method: 'GET', signal: AbortSignal.timeout(10_000) });
}

/**
 * The meter can include spent rollover credits from any earlier month.
 * Local Free receipts expire after 30 days, before some anniversary periods
 * have ended. Read the closed period from Polar and exclude newer usage.
 */
export async function readFreeResetUsage(
    { customerId, userId, start, end }: { customerId: string; userId: string; start: Date; end: Date },
    read: Read = readPolar
): Promise<number> {
    if (!customerId || !(start < end)) throw new Error('Invalid Free reset window');
    const readStartedAt = Date.now();
    const state = await read('/v1/customers/' + encodeURIComponent(customerId) + '/state') as State;
    if (state?.id !== customerId || state.deleted_at || (state.external_id && state.external_id !== userId)
        || !Array.isArray(state.active_meters) || !Array.isArray(state.active_subscriptions)
        || state.active_subscriptions.some(s => !s.product_id) || state.active_meters.some(m => !m.meter_id)) {
        throw new Error('Invalid Polar customer state for Free reset');
    }
    // Polar cycles native plan benefits itself, including legacy Free subscriptions.
    if (includesPolarPlanCredits(state.active_subscriptions)) return 0;
    const meters = state.active_meters.filter(m => m.meter_id === AI_CREDITS_METER_ID);
    if (meters.length > 1) throw new Error('Ambiguous Polar credit consumption');
    const [meter] = meters;
    if (!meter) return 0;
    const { consumed_units: consumed, credited_units: packs } = meter;
    if (!Number.isFinite(consumed) || !Number.isSafeInteger(packs) || packs < 0) {
        throw new Error('Invalid Polar credit meter for Free reset');
    }
    if (consumed <= 0) return 0;

    // Freeze the upper bound across pages. Include new-period debits reflected
    // in the meter so we can take them out of the refill ceiling.
    const until = new Date(meter.modified_at ?? meter.created_at ?? readStartedAt);
    if (!Number.isFinite(+until)) throw new Error('Invalid Polar meter timestamp');
    // At most the Free allowance can be restored. An exhausted account
    // recovers even after an idle month, without restoring any spent pack.
    const floorRefill = (deficit: number) => Math.max(0, deficit - packs);
    if (until < start) return Math.floor(Math.min(AI_CREDIT_LIMITS.free, floorRefill(consumed)));
    const query = new URLSearchParams({
        customer_id: customerId, name: 'ai_usage', source: 'user', sorting: '-timestamp',
        start_timestamp: new Date(+start - 1).toISOString(), end_timestamp: new Date(+until + 1).toISOString(),
        limit: String(pageSize)
    });
    let spent = 0;
    let newPeriodNet = 0;
    let total: number | undefined;
    let lastTimestamp = Infinity;
    const seen = new Set<string>();
    for (let page = 1; page <= maxPages; page++) {
        const { items, pagination } = await read('/v1/events/?' + query + '&page=' + page) as UsagePage;
        if (!Array.isArray(items) || !pagination) throw new Error('Missing Polar usage history for Free reset');
        let more: boolean;
        if ('has_next_page' in pagination) {
            more = pagination.has_next_page;
            if (typeof more !== 'boolean' || total !== undefined || items.length > pageSize || (more && items.length !== pageSize)) {
                throw new Error('Invalid Polar usage cursor for Free reset');
            }
        } else {
            const count = pagination.total_count;
            if (!Number.isSafeInteger(count) || count < 0 || (page > 1 && count !== total)
                || (count > 0 ? pagination.max_page !== Math.ceil(count / pageSize) : ![0, 1].includes(pagination.max_page))
                || items.length !== Math.min(pageSize, count - seen.size)) {
                throw new Error('Incomplete Polar usage history for Free reset');
            }
            total = count;
            more = page < pagination.max_page;
        }
        for (const item of items) {
            const row = normalizePolarUsageEvent(item);
            const at = Date.parse(item.timestamp);
            if (!row || item.customer_id !== customerId || !item.id || seen.has(item.id)
                || !Number.isFinite(item.metadata.credits) || !Number.isFinite(at) || at > lastTimestamp
                || (item.metadata.entry_kind !== undefined && !['usage', 'adjustment'].includes(item.metadata.entry_kind))) {
                throw new Error('Invalid Polar usage event for Free reset');
            }
            seen.add(item.id);
            lastTimestamp = at;
            if (at < +start) continue;
            if (at >= +end) newPeriodNet += row.credits;
            else if (row.credits > 0 && row.entryKind === 'usage' && row.category !== 'credit_adjustment') spent += row.credits;
        }
        const deficit = consumed - Math.max(0, newPeriodNet);
        const ceiling = Math.max(0, Math.min(AI_CREDIT_LIMITS.free, deficit));
        // Never repay historical pack spend. If a past overage left less
        // than 25k even with zero pack remainder, let that shortfall recover.
        const eligible = Math.max(spent, floorRefill(deficit));
        if (!more || (lastTimestamp < +end && eligible >= ceiling)) return Math.floor(Math.min(ceiling, eligible));
    }
    throw new Error('Polar usage history exceeds Free reset page limit');
}
