// MongoDB adapters for the commercial sync. Importing this module loads no
// models and opens nothing; call openCommercialStore() after the worker's
// Mongo connection is up.
//
// Read only: the domain event journal (topic `domain`, source `polar-webhook`),
// `ai_usage_receipts`, `users` and `growth_delivery_preferences`.
// Written: only `growth_commercial_state`, one document per source holding the
// first-run cutoff, the two cursors, counters and delivery status. No event
// payloads, refs or raw IDs other than the source rows' own `_id` cursors.
import { createHash } from 'node:crypto';
import {
    POLAR_COMMERCIAL_TYPES, projectPolarRow, projectUsageReceipt,
    type Owner, type OwnerKey, type PolarJournalRow, type UsageReceiptRow, ownerKeyId,
} from './commercial_projection.js';
import type {
    CommercialSource, CommercialStateStore, DeliveryStatus, LaneState, OwnerDirectory, SourceName, Totals,
} from './commercial_sync.js';

export const COMMERCIAL_STATE_COLLECTION = 'growth_commercial_state';
const JOURNALED = { writeConcern: { w: 1 as const, j: true } };
const READ_MS = 5_000;

/** The delivery veto mirror's document ID (`key` in delivery.ts). */
export const vetoKey = (creatorRef: string) => createHash('sha256').update('growth-queue/v1/' + creatorRef).digest('hex');

const toOwner = (u: { _id: unknown; plan_tier?: unknown }): Owner => ({
    id: String(u._id),
    plan: u.plan_tier === 'free' || u.plan_tier === 'premium' || u.plan_tier === 'pro' ? u.plan_tier : 'unknown',
});
const unique = <T>(list: T[]) => [...new Set(list)];

export interface CommercialStoreOptions {
    /** How long a resolved owner (or a refusal) is reused, default 60 s. */
    ownerCacheMs?: number;
    now?: () => number;
}

export interface CommercialHealth {
    rejected: number;
    unowned: number;
    vetoed: number;
    invalid: number;
    accepted: number;
    failures: number;
    halted: boolean;
}

export async function openCommercialStore(options: CommercialStoreOptions = {}) {
    const now = options.now ?? Date.now;
    const ownerCacheMs = options.ownerCacheMs ?? 60_000;
    const { default: mongoose } = await import('mongoose');
    const db = mongoose.connection.db;
    if (!db) throw new Error('growth database unavailable');
    const [{ DomainEventSchema: Journal }, { default: Receipts }, { default: Users }] = await Promise.all([
        import('../../schemas/domain_event.schema.js'),
        import('../../schemas/ai_usage_receipt.schema.js'),
        import('../../schemas/users.schema.js'),
    ]);
    const state = db.collection(COMMERCIAL_STATE_COLLECTION);
    const gates = db.collection('growth_delivery_preferences');

    // --- state ---------------------------------------------------------------

    const store: CommercialStateStore = {
        async open(source, cutoff): Promise<LaneState> {
            const at = new Date(now());
            const fresh = { cutoff_at: cutoff.at, cursor: cutoff.id, trail: cutoff.id, created_at: at, updated_at: at, failures: 0, halted: false };
            let doc;
            try {
                doc = await state.findOneAndUpdate({ _id: source as never }, { $setOnInsert: fresh },
                    { upsert: true, returnDocument: 'after', ...JOURNALED });
            } catch (error) {
                // Two first starts at once: the other insert won, read it.
                if ((error as { code?: number }).code !== 11000) throw error;
                doc = await state.findOne({ _id: source as never });
            }
            if (!doc) throw new Error('commercial state unavailable');
            return { cursor: doc.cursor, trail: doc.trail, cutoffAt: doc.cutoff_at };
        },
        async advance(source, lane, from, to, totals) {
            const filter = lane === 'cursor' ? { _id: source as never, cursor: from } : { _id: source as never, trail: from };
            const inc = increments(totals);
            const res = await state.updateOne(filter, {
                $set: { [lane]: to, updated_at: new Date(now()) },
                ...(Object.keys(inc).length ? { $inc: inc } : {}),
            }, JOURNALED);
            return res.matchedCount === 1;
        },
        async note(source, totals, status?: DeliveryStatus) {
            const inc = increments(totals);
            const set: Record<string, unknown> = { updated_at: new Date(now()) };
            if (status) Object.assign(set, { failures: status.failures, last_error: status.lastError, halted: status.halted },
                status.failures === 0 && !status.halted ? { last_ok_at: new Date(now()) } : {});
            if (!Object.keys(inc).length && !status) return;
            await state.updateOne({ _id: source as never }, { $set: set, ...(Object.keys(inc).length ? { $inc: inc } : {}) });
        },
        async scanned(source, at, through) {
            // Health only (growthHealth): the newest successful scan and how far it had resolved.
            await state.updateOne({ _id: source as never }, { $set: { last_scan_at: at, scanned_through: through } }, { timeoutMS: 3_000 });
        },
    };

    function increments(totals: Totals) {
        const inc: Record<string, number> = {};
        for (const [name, value] of Object.entries(totals)) {
            if (/^[a-z_]{1,40}$/.test(name) && Number.isSafeInteger(value) && value > 0) inc[`totals.${name}`] = value;
        }
        return inc;
    }

    async function health(): Promise<CommercialHealth> {
        const docs = await state.find({ _id: { $in: ['polar', 'usage'] as never[] } }).maxTimeMS(1_500).toArray();
        const sum = (name: string) => docs.reduce((n, d) => n + (Number(d.totals?.[name]) || 0), 0);
        return {
            rejected: sum('rejected'), unowned: sum('skip_unowned'), vetoed: sum('skip_vetoed'), invalid: sum('skip_invalid'),
            accepted: sum('accepted'),
            failures: docs.reduce((n, d) => Math.max(n, Number(d.failures) || 0), 0),
            halted: docs.some(d => d.halted === true),
        };
    }

    // --- owners and vetoes -------------------------------------------------

    const cache = new Map<string, { owner: Owner | null; until: number }>();
    const directory: OwnerDirectory = {
        async resolve(keys) {
            const out = new Map<string, Owner | null>();
            const misses: OwnerKey[] = [];
            const at = now();
            for (const key of keys) {
                const hit = cache.get(ownerKeyId(key));
                if (hit && hit.until > at) out.set(ownerKeyId(key), hit.owner);
                else misses.push(key);
            }
            const customers = misses.filter((k): k is Extract<OwnerKey, { kind: 'customer' }> => k.kind === 'customer');
            const channels = misses.filter((k): k is Extract<OwnerKey, { kind: 'channel' }> => k.kind === 'channel');
            if (customers.length) {
                const customerIds = unique(customers.map(k => k.customerId));
                const ownerIds = unique(customers.flatMap(k => (k.ownerUserId ? [k.ownerUserId] : [])));
                const users = await Users.find({ $or: [
                    { polar_sh_customer_id: { $in: customerIds } },
                    ...(ownerIds.length ? [{ _id: { $in: ownerIds } }] : []),
                ] }).select({ _id: 1, polar_sh_customer_id: 1, plan_tier: 1 }).lean().maxTimeMS(READ_MS).exec();
                for (const key of customers) {
                    // Unique owner: at most one user links this customer, and a pinned
                    // journal owner must be that user (or not linked elsewhere).
                    const linked = users.filter(u => u.polar_sh_customer_id === key.customerId);
                    let owner: Owner | null = null;
                    if (linked.length <= 1) {
                        if (key.ownerUserId) {
                            const user = users.find(u => String(u._id) === key.ownerUserId);
                            if (user && (!linked.length || String(linked[0]._id) === key.ownerUserId)
                                && (!user.polar_sh_customer_id || user.polar_sh_customer_id === key.customerId)) owner = toOwner(user);
                        } else if (linked.length === 1) owner = toOwner(linked[0]);
                    }
                    out.set(ownerKeyId(key), owner);
                }
            }
            if (channels.length) {
                const channelIDs = unique(channels.map(k => k.channelID));
                // Broadcaster accounts only: a channel linked as someone's bot account is never its creator.
                const users = await Users.find({ accounts: { $elemMatch: { type: 'twitch', id: { $in: channelIDs }, account_role: { $ne: 'bot' } } } })
                    .select({ _id: 1, polar_sh_customer_id: 1, plan_tier: 1, 'accounts.type': 1, 'accounts.id': 1, 'accounts.account_role': 1 })
                    .lean().maxTimeMS(READ_MS).exec();
                for (const key of channels) {
                    const candidates = users.filter(u => (u.accounts ?? []).some(a => a.type === 'twitch' && a.id === key.channelID && a.account_role !== 'bot'));
                    // The billed customer must be that creator's own Polar customer.
                    out.set(ownerKeyId(key), candidates.length === 1 && candidates[0].polar_sh_customer_id === key.customerId
                        ? toOwner(candidates[0]) : null);
                }
            }
            if (cache.size > 10_000) cache.clear();
            for (const key of misses) cache.set(ownerKeyId(key), { owner: out.get(ownerKeyId(key)) ?? null, until: at + ownerCacheMs });
            return out;
        },
        async vetoed(refs) {
            if (!refs.length) return new Set();
            const byKey = new Map(refs.map(ref => [vetoKey(ref), ref]));
            const blocked = await gates.find({ _id: { $in: [...byKey.keys()] as never[] }, blocked: true }, { projection: { _id: 1 } })
                .maxTimeMS(2_000).toArray();
            return new Set(blocked.flatMap(doc => { const ref = byKey.get(String(doc._id)); return ref ? [ref] : []; }));
        },
    };

    // --- sources -------------------------------------------------------------

    const POLAR = { topic: 'domain', source: 'polar-webhook' };
    const range = (after: string, before: string) => ({ _id: { $gt: after, $lt: before } });

    /** Two steps: ids and types first, payloads only for commercial types. */
    async function polarRows(head: Array<{ _id: unknown; type: string }>): Promise<PolarJournalRow[]> {
        const wanted = head.filter(h => POLAR_COMMERCIAL_TYPES.includes(h.type)).map(h => h._id);
        const full = wanted.length ? await Journal.find({ _id: { $in: wanted } })
            .select({ _id: 1, eventKey: 1, type: 1, occurredAt: 1, ownerUserId: 1, subject: 1, payload: 1 })
            .lean().maxTimeMS(READ_MS).exec() : [];
        const byId = new Map(full.map(row => [String(row._id), row]));
        return head.map(h => {
            const id = String(h._id), row = byId.get(id);
            return row ? { id, type: row.type, eventKey: row.eventKey, occurredAt: row.occurredAt, ownerUserId: row.ownerUserId ?? null,
                subject: row.subject ?? null, payload: row.payload } : { id, type: h.type };
        });
    }

    const polar: CommercialSource<PolarJournalRow> = {
        name: 'polar',
        async read(after, before, limit) {
            const head = await Journal.find({ ...POLAR, ...range(after, before) }).sort({ _id: 1 }).limit(limit)
                .select({ _id: 1, type: 1 }).lean().maxTimeMS(READ_MS).exec();
            return polarRows(head);
        },
        async ids(after, before, limit) {
            const rows = await Journal.find({ ...POLAR, ...range(after, before) }).sort({ _id: 1 }).limit(limit)
                .select({ _id: 1 }).lean().maxTimeMS(READ_MS).exec();
            return rows.map(row => String(row._id));
        },
        async byIds(ids) {
            if (!ids.length) return [];
            const head = await Journal.find({ ...POLAR, _id: { $in: [...ids] } }).select({ _id: 1, type: 1 }).lean().maxTimeMS(READ_MS).exec();
            return polarRows(head);
        },
        count: (after, before, cap) => Journal.countDocuments({ ...POLAR, ...range(after, before) }).limit(cap).maxTimeMS(1_500).exec(),
        project: projectPolarRow,
    };

    const RECEIPT_FIELDS = { _id: 1, channelID: 1, customerId: 1, entryId: 1, occurredAt: 1, entryKind: 1, category: 1, operation: 1,
        source: 1, adjustmentType: 1, provider: 1, model: 1, credits: 1, costUsd: 1 } as const;
    type ReceiptLean = { _id: unknown } & Omit<UsageReceiptRow, 'id'>;
    const receiptRow = (doc: ReceiptLean): UsageReceiptRow => ({
        id: String(doc._id), channelID: doc.channelID, customerId: doc.customerId, entryId: doc.entryId, occurredAt: doc.occurredAt,
        entryKind: doc.entryKind, category: doc.category, operation: doc.operation ?? null, source: doc.source ?? null,
        adjustmentType: doc.adjustmentType ?? null, provider: doc.provider ?? null, model: doc.model ?? null,
        credits: doc.credits, costUsd: doc.costUsd ?? null,
    });

    const usage: CommercialSource<UsageReceiptRow> = {
        name: 'usage',
        async read(after, before, limit) {
            const docs = await Receipts.find(range(after, before)).sort({ _id: 1 }).limit(limit)
                .select(RECEIPT_FIELDS).lean().maxTimeMS(READ_MS).exec();
            return docs.map(doc => receiptRow(doc as unknown as ReceiptLean));
        },
        async ids(after, before, limit) {
            const rows = await Receipts.find(range(after, before)).sort({ _id: 1 }).limit(limit)
                .select({ _id: 1 }).lean().maxTimeMS(READ_MS).exec();
            return rows.map(row => String(row._id));
        },
        async byIds(ids) {
            if (!ids.length) return [];
            const docs = await Receipts.find({ _id: { $in: [...ids] } }).select(RECEIPT_FIELDS).lean().maxTimeMS(READ_MS).exec();
            return docs.map(doc => receiptRow(doc as unknown as ReceiptLean));
        },
        count: (after, before, cap) => Receipts.countDocuments(range(after, before)).limit(cap).maxTimeMS(1_500).exec(),
        project: projectUsageReceipt,
    };

    const sources: readonly [CommercialSource<PolarJournalRow>, CommercialSource<UsageReceiptRow>] = [polar, usage];
    return { store, directory, sources, health, names: sources.map(s => s.name) as SourceName[] };
}
