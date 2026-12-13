import { createHash } from 'node:crypto';
import type { GrowthEvent } from './events.js';
import { createFetchDelivery, deliverGrowthOutbox, enqueueGrowthEvent, ensureGrowthOutboxIndexes,
    scrubGrowthOutboxCreator, type GrowthOutboxDoc, type GrowthOutbox } from './outbox.js';
import { healthCounters, QUEUE_COLLECTIONS } from './health_counters.js';

type Gate = { _id: string; version: number; blocked: boolean; expires_at?: Date };
const key = (ref: string) => createHash('sha256').update('growth-queue/v1/' + ref).digest('hex');
let opened: ReturnType<typeof openQueues> | undefined;
async function openQueues() {
    const { default: mongoose } = await import('mongoose');
    const db = mongoose.connection.db;
    if (!db) throw new Error('growth database unavailable');
    const runtime = db.collection<GrowthOutboxDoc>(QUEUE_COLLECTIONS.runtime);
    const product = db.collection<GrowthOutboxDoc>(QUEUE_COLLECTIONS.product);
    const gates = db.collection<Gate>('growth_delivery_preferences');
    return { runtime, product, gates };
}

export function queues() {
    return opened ??= openQueues().catch(err => { opened = undefined; throw err; });
}
export async function initializeQueues(role: 'runtime' | 'product') {
    const db = await queues();
    await ensureGrowthOutboxIndexes(db[role]);
    await db.gates.createIndex({expires_at: 1}, {expireAfterSeconds: 0});
    return db[role];
}

export async function scrubQueues(ref: string) {
    const { runtime, product } = await queues();
    await Promise.all([runtime, product].map(outbox => scrubGrowthOutboxCreator(outbox, ref)));
}

// The engine owns preferences. Mirror only the delivery veto, so one opted-out
// channel cannot continually poison other channels' batches. Ignore stale GETs.
export async function syncGate(ref: string, version: number, blocked: boolean, erased = false) {
    const { gates } = await queues();
    const _id = key(ref);
    const expires_at = new Date(Date.now() + 8 * 86400_000);
    const state: Gate = { _id, version, blocked, ...(!blocked || erased ? { expires_at } : {}) };
    try {
        await gates.replaceOne({ _id, version: { $lte: version } }, state, {upsert: true});
    } catch (error) {
        if ((error as {code?:number}).code !== 11000) throw error;
        return;
    }
    if (blocked) await scrubQueues(ref);
}

const writes = new Set<Promise<boolean>>();
let warnedAt = 0;
export function deliveryWarning() {
    if (Date.now() - warnedAt < 60_000) return;
    warnedAt = Date.now();
    console.warn('[growth] delivery unavailable or saturated');
}

export function saveEvent(event: GrowthEvent): Promise<boolean> {
    if (writes.size >= 2048) { healthCounters().dropped(); deliveryWarning(); return Promise.resolve(false); }
    const write = persist(event).catch(() => { deliveryWarning(); return false; });
    writes.add(write);
    void write.then(() => writes.delete(write));
    return write;
}

async function persist(event: GrowthEvent) {
    // Health counts what reached the outbox (a later opt-out scrub removes queued
    // rows too) and what was lost before it: database errors, invalid events and
    // conflicting content. Vetoed and duplicate events are neither.
    const state = { stored: false };
    try {
        return await enqueueOnce(event, state);
    } catch (err) {
        if (!state.stored) healthCounters().dropped();
        throw err;
    }
}

async function enqueueOnce(event: GrowthEvent, state: { stored: boolean }) {
    const db = await queues();
    const role = event.type === 'product_action' ? 'product' : 'runtime';
    const ref = 'creator_ref' in event ? event.creator_ref : undefined;
    const vetoed = () => ref && db.gates.findOne({ _id: key(ref), blocked: true }, {timeoutMS: 2000});
    if (await vetoed()) return false;
    const result = await enqueueGrowthEvent(db[role], event, {role});
    // The queued row with the same event_id stands; this content is lost.
    if (result === 'conflict') { healthCounters().dropped(); return false; }
    state.stored = true;
    if (result === 'queued') healthCounters().queued();
    // A concurrent erasure/opt-out may have completed during the insert.
    if (await vetoed()) {
        await db[role].deleteOne({ _id: event.event_id });
        return false;
    }
    if (role === 'product') wakeProduct();
    return true;
}

export async function waitForWrites() {
    await Promise.all([...writes]);
}

export async function drain(outbox: GrowthOutbox, role: 'runtime' | 'product') {
    const url = process.env.GROWTH_URL;
    const ingestKey = role === 'product' ? process.env.GROWTH_PRODUCT_KEY : process.env.GROWTH_INGEST_KEY;
    if (!ingestKey || url !== 'http://dima-growth:3212') throw new Error('missing growth delivery role');
    const counters = healthCounters();
    const send = createFetchDelivery({url, ingestKey, role, timeoutMs: 4000,
        onAck: (accepted, deduplicated) => counters.ack(role, accepted, deduplicated)});
    let report;
    try {
        report = await deliverGrowthOutbox(outbox, send, {budgetMs: 12_000, leaseMs: 90_000, maxAttempts: 100, backoffMaxMs: 7200_000});
        return report;
    } finally {
        // Preserve positive ACKs even when finalization or a later claim fails.
        await counters.settled(role, report);
    }
}

// Only the API has the product key. Wake up on startup, new writes and the
// earliest scheduled retry. Empty queues have no polling loop.
let timer: NodeJS.Timeout | undefined;
let draining = false, dirty = false, scheduledAt = Infinity;
export function wakeProduct(delay = 200) {
    if (draining) { dirty = true; return; }
    const due = Date.now() + delay;
    if (due >= scheduledAt) return;
    scheduledAt = due;
    clearTimeout(timer);
    timer = setTimeout(flushProduct, delay);
    timer.unref();
}
let indexed = false;
async function flushProduct() {
    scheduledAt = Infinity;
    draining = true;
    let delay: number | undefined;
    try {
        const { product } = await queues();
        if (!indexed) { await initializeQueues('product'); indexed = true; }
        const report = await drain(product, 'product');
        if (report.halted || report.exhausted || report.rejected) deliveryWarning();
        const next = await product.findOne({ next_at: { $lt: new Date(Date.now() + 8 * 86400_000) },
            expires_at: { $gt: new Date() } }, {sort: {next_at: 1}, projection: {next_at: 1}});
        if (next) delay = Math.max(0, +next.next_at - Date.now());
    } catch { deliveryWarning(); delay = 5000; }
    finally {
        draining = false;
        if (dirty || delay !== undefined) wakeProduct(dirty ? 0 : delay);
        dirty = false;
    }
}
