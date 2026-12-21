// Replay contract: hand stored envelopes, oldest first, to an in-process consumer that writes them to the
// database chosen at the cutover decision. Nothing is reposted over HTTP: no webhook endpoint, signature or
// provider sees a second delivery. The consumer must be idempotent by provider ID (Twitch message ID,
// Polar webhook-id, DimaFX Twitch transaction ID), because an entry can be applied again after a crash
// between apply() and markReplayed(), and the live path may receive the same ID concurrently.
import path from 'node:path';
import { writeFileAtomic } from './fs-atomic.mjs';
import { readLedger, writeLedger, noteItem } from './reconciliation.mjs';
import { verifyTwitchSignature } from './twitch.mjs';
import { polarSignature } from './polar.mjs';
import crypto from 'node:crypto';

export class ReplayStopped extends Error {
    constructor(message, entry, cause) { super(message, cause ? { cause } : undefined); this.name = 'ReplayStopped'; this.entry = entry; }
}

/** Decode a stored envelope into what a consumer needs. The raw body is the exact verified bytes. */
export function decodeEnvelope(entry) {
    const { envelope } = entry;
    return { ...envelope, seq: entry.seq, name: entry.name, rawBody: Buffer.from(envelope.body, 'base64') };
}

/**
 * Re-check the provider signature on the stored bytes (not the timestamp: a replay is late by design).
 * DimaFX receipts carry no provider signature here; the EBS verified them and the spool's authenticated
 * encryption guards them since.
 */
export function reverify(envelope, { twitchSecret, polarSecret } = {}) {
    if (envelope.source === 'twitch') {
        if (!twitchSecret) return false;
        return verifyTwitchSignature(twitchSecret, envelope.meta.messageId, envelope.meta.timestamp, envelope.rawBody, envelope.meta.signature);
    }
    if (envelope.source === 'polar') {
        if (!polarSecret) return false;
        const expected = Buffer.from(polarSignature(polarSecret, envelope.meta.webhookId, envelope.meta.timestamp, envelope.rawBody).split(',')[1]);
        return String(envelope.meta.signature).split(' ').some((versioned) => {
            const [version, signature] = versioned.split(',');
            const received = Buffer.from(signature || '');
            return version === 'v1' && received.length === expected.length && crypto.timingSafeEqual(received, expected);
        });
    }
    return envelope.source === 'dimafx';
}

/** A consumer result is 'applied' | 'duplicate', or { outcome: 'review' | 'unresolved', reason, holdSource }. */
function readOutcome(result) {
    if (typeof result === 'string') return { outcome: result };
    if (result && typeof result === 'object' && typeof result.outcome === 'string') return result;
    return { outcome: 'invalid' };
}

/**
 * Replay pending entries in seq order. consumer.apply(envelope) decides each entry:
 * - 'applied' / 'duplicate': moved to replayed/.
 * - { outcome: 'review', reason }: the app applied it, but an operator must decide something (a revocation);
 *   noted in reconciliation.json first, then moved. Blocks a clean handoff until resolved.
 * - { outcome: 'unresolved', reason, holdSource }: the app has no safe path for it (no journal producer,
 *   contract error, receipt conflict). Stays pending, noted, and the replay moves on; with holdSource every
 *   later entry of that source also waits (Polar order matters). Blocks a clean handoff.
 * Anything else, a throw (e.g. a database error), a failed re-check or an unreadable entry stops the replay
 * and leaves the rest pending, in order. replay-cursor.json holds the last seq of the contiguous replayed
 * prefix (only on unfiltered runs, and only while nothing was left behind in this run).
 */
export async function replaySpool({ spool, consumer, verify, sources, limit = Infinity }) {
    const summary = { applied: 0, duplicates: 0, reviews: 0, unresolved: 0, held: 0, lastSeq: null, remaining: 0, stopped: null };
    if (!spool.healthy) return { ...summary, stopped: { reason: 'unhealthy' } };
    let entries, ledger;
    try {
        entries = await spool.list('pending');
        ledger = await readLedger(spool.dir);
        let noted = false;
        for (const entry of await spool.list('conflicts')) {
            if (ledger.items[entry.name]) continue;
            noteItem(ledger, { name: entry.name, seq: entry.seq, source: entry.envelope.source, kind: entry.envelope.kind, type: entry.envelope.meta?.type, state: 'unresolved', reason: 'receipt-conflict' });
            noted = true;
        }
        if (noted) await writeLedger(spool.dir, ledger);
    } catch {
        summary.stopped = { reason: 'integrity' };
        return summary;
    }
    const todo = entries.filter((entry) => !sources || sources.includes(entry.envelope.source));
    const heldSources = new Set();
    let contiguous = !sources;
    let done = 0;
    for (const entry of todo) {
        if (!spool.healthy) { summary.stopped = { reason: 'unhealthy' }; break; }
        if (done >= limit) break;
        if (heldSources.has(entry.envelope.source)) { summary.held += 1; contiguous = false; continue; }
        const envelope = decodeEnvelope(entry);
        if (!reverify(envelope, verify)) { summary.stopped = { reason: 'signature', seq: entry.seq }; break; }
        let result;
        try { result = readOutcome(await consumer.apply(envelope)); } catch (error) {
            summary.stopped = { reason: 'consumer', seq: entry.seq, ...(error?.replayReason ? { detail: String(error.replayReason).slice(0, 80) } : {}) };
            break;
        }
        const { outcome } = result;
        if (!['applied', 'duplicate', 'review', 'unresolved'].includes(outcome)) { summary.stopped = { reason: 'consumer outcome', seq: entry.seq }; break; }
        if (outcome === 'review' || outcome === 'unresolved') {
            noteItem(ledger, { name: entry.name, seq: entry.seq, source: envelope.source, kind: envelope.kind, type: envelope.meta?.type || envelope.meta?.subscriptionType, state: outcome, reason: result.reason || outcome });
            try { await writeLedger(spool.dir, ledger); } catch { summary.stopped = { reason: 'ledger', seq: entry.seq }; break; }
        }
        done += 1;
        if (outcome === 'unresolved') {
            summary.unresolved += 1;
            contiguous = false;
            if (result.holdSource) heldSources.add(envelope.source);
            continue;
        }
        await spool.markReplayed(entry.name);
        summary[{ applied: 'applied', duplicate: 'duplicates', review: 'reviews' }[outcome]] += 1;
        summary.lastSeq = entry.seq;
        if (contiguous) {
            try {
                await writeFileAtomic(path.join(spool.dir, 'replay-cursor.json'), JSON.stringify({ lastSeq: entry.seq, at: new Date().toISOString() }));
            } catch {
                summary.stopped = { reason: 'cursor', seq: entry.seq };
                break;
            }
        }
    }
    summary.remaining = (await spool.list('pending')).filter((entry) => !sources || sources.includes(entry.envelope.source)).length;
    return summary;
}

/**
 * Stand-in consumer for tests and rehearsal: a "database" with a unique index on source + provider ID,
 * like the real targets (domain event journal by sourceEventId, Polar by webhook-id, DimafxTransactionClaim
 * _id = transactionID). `failOn` makes apply throw for chosen seq numbers; `crashAfterApply` applies, then
 * throws, to simulate a crash before markReplayed.
 */
export function createFakeConsumer({ failOn = new Set(), crashAfterApply = new Set() } = {}) {
    const rows = new Map();
    const calls = [];
    return {
        rows, calls,
        /** The live path (after cutover) writing the same provider ID directly. */
        liveInsert(source, providerId, value = {}) {
            const key = `${source}:${providerId}`;
            if (rows.has(key)) return 'duplicate';
            rows.set(key, { ...value, via: 'live' });
            return 'applied';
        },
        async apply(envelope) {
            calls.push(envelope.seq);
            if (failOn.has(envelope.seq)) throw new Error('simulated consumer failure');
            const key = `${envelope.source}:${envelope.providerId}`;
            let outcome = 'duplicate';
            if (!rows.has(key)) {
                rows.set(key, { via: 'replay', kind: envelope.kind, binding: envelope.binding, bytes: envelope.rawBody.length });
                outcome = 'applied';
            }
            if (crashAfterApply.has(envelope.seq)) { crashAfterApply.delete(envelope.seq); throw new Error('simulated crash after apply'); }
            return outcome;
        }
    };
}
