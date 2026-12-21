// Replay contract: hand stored envelopes, oldest first, to an in-process consumer that writes them to the
// database chosen at the cutover decision. Nothing is reposted over HTTP: no webhook endpoint, signature or
// provider sees a second delivery. The consumer must be idempotent by provider ID (Twitch message ID,
// Polar webhook-id, DimaFX Twitch transaction ID), because an entry can be applied again after a crash
// between apply() and markReplayed(), and the live path may receive the same ID concurrently.
import path from 'node:path';
import { writeFileAtomic } from './fs-atomic.mjs';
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

/**
 * Replay pending entries in seq order. Stops at the first failure (later entries wait: order matters for
 * payments and subscriptions). Records the last replayed seq in replay-cursor.json for the execution sheet.
 * consumer.apply(envelope) resolves to 'applied' or 'duplicate'; anything else stops the replay.
 */
export async function replaySpool({ spool, consumer, verify, sources, limit = Infinity }) {
    const summary = { applied: 0, duplicates: 0, lastSeq: null, remaining: 0, stopped: null };
    if (!spool.healthy) return { ...summary, stopped: { reason: 'unhealthy' } };
    let entries;
    try { entries = await spool.list('pending'); } catch (error) {
        summary.stopped = { reason: 'integrity' };
        return summary;
    }
    const todo = entries.filter((entry) => !sources || sources.includes(entry.envelope.source));
    let done = 0;
    for (const entry of todo) {
        if (!spool.healthy) { summary.stopped = { reason: 'unhealthy' }; break; }
        if (done >= limit) break;
        const envelope = decodeEnvelope(entry);
        if (!reverify(envelope, verify)) { summary.stopped = { reason: 'signature', seq: entry.seq }; break; }
        let outcome;
        try { outcome = await consumer.apply(envelope); } catch (error) {
            summary.stopped = { reason: 'consumer', seq: entry.seq };
            break;
        }
        if (outcome !== 'applied' && outcome !== 'duplicate') { summary.stopped = { reason: 'consumer outcome', seq: entry.seq }; break; }
        await spool.markReplayed(entry.name);
        summary[outcome === 'applied' ? 'applied' : 'duplicates'] += 1;
        summary.lastSeq = entry.seq;
        done += 1;
        if (!sources) {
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
