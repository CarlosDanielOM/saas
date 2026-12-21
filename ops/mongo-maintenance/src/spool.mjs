// Bounded, encrypted, crash-safe spool for protected deliveries (Twitch paid/unknown events and revocations,
// Polar webhooks, DimaFX verified Bits receipts). It lives on a private disk directory outside the migrating
// database and outside RAM-backed /tmp. One file per provider ID: a second delivery with the same ID is a
// duplicate and is never written twice; a delivery that reuses an ID with different identity data is kept
// separately as a conflict and never replaces the original.
//
// Durability rules:
// - put() calls run one at a time, from the capacity check through the directory fsync, so concurrent
//   deliveries can neither overshoot the limits nor be acknowledged as a duplicate of a write that is not
//   yet durable. A duplicate is acknowledged only after its existing file and directory are fsynced again.
// - On open, the key must decrypt the key check file and every entry before any delivery is accepted.
// - The receiver lock is never taken over automatically. A lock left by a crash needs an explicit operator
//   unlock after confirming the old receiver is gone. A failed heartbeat or a lock that changed owner makes
//   the spool unhealthy: every later put() fails, so the caller answers 503 and latches the abort.
import path from 'node:path';
import crypto from 'node:crypto';
import { assertPrivate, createFileExclusive, defaultIo, renameDurable, syncExisting, writeFileAtomic } from './fs-atomic.mjs';
import { deriveKeys, entryName, HEADER_BYTES, open as openBox, seal } from './crypto-box.mjs';

export class SpoolError extends Error {
    constructor(message, { cause, code = 'SPOOL_ERROR' } = {}) {
        super(message, cause ? { cause } : undefined);
        this.name = 'SpoolError';
        this.code = code;
    }
}
export class SpoolFullError extends SpoolError {
    constructor(message) { super(message, { code: 'SPOOL_FULL' }); this.name = 'SpoolFullError'; }
}
export class SpoolIntegrityError extends SpoolError {
    constructor(message, name, cause) { super(message, { cause, code: 'SPOOL_INTEGRITY' }); this.name = 'SpoolIntegrityError'; this.entry = name; }
}

const STATES = ['pending', 'replayed', 'conflicts'];
const NAME_RE = /^[0-9a-f]{48}$/;
const CONFLICT_RE = /^[0-9a-f]{48}-[0-9a-f]{16}$/;
const KEYCHECK = 'keycheck';
const KEYCHECK_TEXT = 'dima-mongo-maintenance spool key check v1';
export const SOURCES = Object.freeze(['twitch', 'polar', 'dimafx']);
const LOCK_FILES = { receiver: 'lock.json', replayer: 'replay.lock' };

function canonical(value) {
    if (value === undefined) return 'null';
    if (value === null || typeof value !== 'object') return JSON.stringify(value);
    if (Array.isArray(value)) return `[${value.map(canonical).join(',')}]`;
    return `{${Object.keys(value).sort().map((key) => `${JSON.stringify(key)}:${canonical(value[key])}`).join(',')}}`;
}

export const DEFAULT_LIMITS = Object.freeze({
    maxEntries: 50_000,
    maxBytes: 256 * 1024 * 1024,
    maxEnvelopeBytes: 1536 * 1024, // 1 MiB raw plus base64 encoding and authenticated metadata
    minFreeBytes: 512 * 1024 * 1024
});

export class Spool {
    #io; #dir; #keys; #limits; #role; #count = 0; #bytes = 0; #maxSeq = 0;
    #queue = Promise.resolve(); #lockFile = null; #lockTimer = null; #instance = crypto.randomUUID();
    #heartbeatRun = null;
    #closed = false; #unhealthy = null;

    constructor({ io, dir, keys, limits, role }) {
        this.#io = io; this.#dir = dir; this.#keys = keys; this.#limits = limits; this.#role = role;
    }

    /**
     * role 'receiver' (one per spool, takes lock.json), 'replayer' (one at a time, takes replay.lock, may run
     * while the receiver still accepts deliveries) or 'inspect' (read-only, no lock).
     */
    static async open({ dir, masterKey, limits = {}, role = 'receiver', io = defaultIo, heartbeatMs = 5_000 }) {
        for (const [name, value] of Object.entries(limits)) {
            if (!Object.hasOwn(DEFAULT_LIMITS, name) || !Number.isSafeInteger(value) || value < (name === 'minFreeBytes' ? 0 : 1)) {
                throw new SpoolError('Invalid spool limit');
            }
        }
        if (!dir || !path.isAbsolute(dir)) throw new SpoolError('Spool directory must be an absolute path');
        if (!Buffer.isBuffer(masterKey) || masterKey.length !== 32) throw new SpoolError('Spool key must be 32 bytes');
        if (!['receiver', 'replayer', 'inspect'].includes(role)) throw new SpoolError(`Unknown spool role ${role}`);
        await assertPrivate(dir, 'spool directory', { io });
        for (const sub of [...STATES, 'tmp']) {
            await io.mkdir(path.join(dir, sub), { mode: 0o700 }).catch((error) => { if (error.code !== 'EEXIST') throw error; });
            await assertPrivate(path.join(dir, sub), `spool ${sub} directory`, { io });
        }
        const spool = new Spool({ io, dir, keys: deriveKeys(masterKey), limits: { ...DEFAULT_LIMITS, ...limits }, role });
        await spool.#checkKey(role === 'receiver');
        if (role !== 'inspect') await spool.#takeLock(LOCK_FILES[role], heartbeatMs);
        try {
            if (role === 'receiver') {
                // Leftover temporary files are incomplete writes from a crash: never data that was acknowledged.
                for (const name of await io.readdir(path.join(dir, 'tmp'))) await io.unlink(path.join(dir, 'tmp', name)).catch(() => {});
            }
            await spool.#scan();
        } catch (error) {
            await spool.close();
            throw error;
        }
        return spool;
    }

    /** Operator only, after confirming the previous receiver or replayer process is gone. */
    static async unlock({ dir, role = 'receiver', io = defaultIo }) {
        const file = path.join(dir, LOCK_FILES[role] || '');
        if (!LOCK_FILES[role]) throw new SpoolError(`Unknown spool role ${role}`);
        await io.unlink(file);
    }

    get dir() { return this.#dir; }
    get keys() { return this.#keys; }
    get healthy() { return !this.#closed && this.#unhealthy === null; }
    get unhealthyReason() { return this.#unhealthy; }

    async #checkKey(createIfMissing) {
        const file = path.join(this.#dir, KEYCHECK);
        let buffer = null;
        try { buffer = await this.#io.readFile(file); } catch (error) { if (error.code !== 'ENOENT') throw error; }
        if (!buffer) {
            const entries = (await Promise.all(STATES.map((state) => this.#io.readdir(path.join(this.#dir, state))))).flat();
            // Entries without a key check file mean the spool was tampered with or comes from another layout.
            if (entries.some((name) => NAME_RE.test(name) || CONFLICT_RE.test(name)) || !createIfMissing) {
                throw new SpoolIntegrityError('Spool key check file is missing', KEYCHECK);
            }
            await writeFileAtomic(file, seal(this.#keys, KEYCHECK, 0, Buffer.from(KEYCHECK_TEXT)), { io: this.#io });
            return;
        }
        try {
            if (openBox(this.#keys, KEYCHECK, buffer).plaintext.toString() !== KEYCHECK_TEXT) throw new Error('mismatch');
        } catch (error) {
            throw new SpoolIntegrityError('Spool key does not match this spool', KEYCHECK, error);
        }
    }

    async #takeLock(file, heartbeatMs) {
        const lockPath = path.join(this.#dir, file);
        const body = () => JSON.stringify({ instance: this.#instance, pid: process.pid, heartbeatAt: new Date().toISOString() });
        const created = await createFileExclusive(lockPath, body(), { io: this.#io });
        if (!created) {
            throw new SpoolError(`Spool ${file} exists: another instance holds it, or one crashed. Confirm it is gone, then run maintenance-ctl unlock`, { code: 'SPOOL_LOCKED' });
        }
        this.#lockFile = lockPath;
        this.#lockTimer = setInterval(() => {
            this.#heartbeatRun ??= this.#heartbeat(lockPath, body).finally(() => { this.#heartbeatRun = null; });
        }, heartbeatMs);
        this.#lockTimer.unref();
    }

    async #heartbeat(lockPath, body) {
        if (this.#closed || this.#unhealthy) return;
        try {
            const holder = JSON.parse(await this.#io.readFile(lockPath, 'utf8'));
            if (holder.instance !== this.#instance) { this.#unhealthy = 'lock owned by another instance'; return; }
            await writeFileAtomic(lockPath, body(), { io: this.#io });
        } catch {
            this.#unhealthy = 'lock heartbeat failed';
        }
    }

    async #scan() {
        // Full decrypt of every entry: a wrong key, a changed file or a renamed file stops the start.
        let count = 0; let bytes = 0; let maxSeq = 0;
        for (const state of STATES) {
            for (const name of await this.#io.readdir(path.join(this.#dir, state))) {
                if (!NAME_RE.test(name) && !CONFLICT_RE.test(name)) continue;
                const entry = await this.#readEntry(state, name);
                if (!entry) continue;
                count += 1; bytes += entry.size; maxSeq = Math.max(maxSeq, entry.seq);
            }
        }
        this.#count = count; this.#bytes = bytes; this.#maxSeq = maxSeq;
    }

    stats() {
        return { entries: this.#count, bytes: this.#bytes, maxSeq: this.#maxSeq, limits: { ...this.#limits }, healthy: this.healthy };
    }

    async #readEntry(state, name) {
        const file = path.join(this.#dir, state, name);
        let buffer;
        try { buffer = await this.#io.readFile(file); } catch (error) {
            if (error.code === 'ENOENT') return null;
            throw new SpoolError(`Spool entry ${state}/${name} could not be read`, { cause: error });
        }
        try {
            const { seq, plaintext } = openBox(this.#keys, name, buffer);
            return { name, state, seq, size: buffer.length, envelope: JSON.parse(plaintext.toString('utf8')) };
        } catch (error) {
            throw new SpoolIntegrityError(`Spool entry ${state}/${name} failed its integrity check`, name, error);
        }
    }

    async #checkCapacity(size) {
        if (size > this.#limits.maxEnvelopeBytes) throw new SpoolFullError('Delivery is larger than the spool allows per entry');
        if (this.#count + 1 > this.#limits.maxEntries) throw new SpoolFullError('Spool entry limit reached');
        if (this.#bytes + size > this.#limits.maxBytes) throw new SpoolFullError('Spool size limit reached');
        if (this.#limits.minFreeBytes > 0 && typeof this.#io.statfs === 'function') {
            const fsInfo = await this.#io.statfs(this.#dir);
            if (Number(fsInfo.bavail) * Number(fsInfo.bsize) - size < this.#limits.minFreeBytes) throw new SpoolFullError('Spool disk is below its free-space floor');
        }
    }

    /**
     * Store a verified delivery durably before it is acknowledged. Resolves to
     * { status: 'stored' | 'duplicate' | 'conflict', seq, state } only once the data is on disk. Throws
     * SpoolError on any doubt: the caller answers with a retryable 503 and latches the migration abort.
     */
    put(input) {
        const run = this.#queue.then(() => this.#put(input));
        this.#queue = run.catch(() => {});
        return run;
    }

    async #put({ source, kind, providerId, binding = null, meta = {}, body }) {
        if (this.#closed || this.#role !== 'receiver') throw new SpoolError('Spool is not open for writing');
        if (this.#unhealthy) throw new SpoolError(`Spool is unhealthy: ${this.#unhealthy}`, { code: 'SPOOL_UNHEALTHY' });
        if (!SOURCES.includes(source)) throw new SpoolError('Unknown spool source');
        if (typeof kind !== 'string' || !/^[a-z][a-z0-9_.-]{0,40}$/.test(kind)) throw new SpoolError('Invalid spool kind');
        if (typeof providerId !== 'string' || !providerId || providerId.length > 256) throw new SpoolError('Provider ID must be 1 to 256 characters');
        if (!Buffer.isBuffer(body)) throw new SpoolError('Delivery body must be the raw bytes');
        const name = entryName(this.#keys, source, providerId);
        try {
            // pending before replayed: the replayer only moves pending → replayed, so this order cannot miss it.
            for (const state of ['pending', 'replayed']) {
                const existing = await this.#readEntry(state, name);
                if (!existing) continue;
                if (existing.envelope.source !== source || existing.envelope.providerId !== providerId) {
                    throw new SpoolIntegrityError('Spool name collision', name);
                }
                if (canonical(existing.envelope.binding) !== canonical(binding)) {
                    return await this.#putConflict({ name, source, kind, providerId, binding, meta, body, original: existing });
                }
                // A crash or failed fsync may have left this file visible but not durable: sync again first.
                try {
                    await syncExisting(path.join(this.#dir, state, name), { io: this.#io });
                } catch (error) {
                    if (state !== 'pending' || error.code !== 'ENOENT') throw error;
                    // Replay can move this entry between our read and fsync.
                    const moved = await this.#readEntry('replayed', name);
                    if (moved?.seq !== existing.seq) throw new SpoolIntegrityError('Duplicate disappeared', name);
                    await syncExisting(path.join(this.#dir, 'replayed', name), { io: this.#io });
                    return { status: 'duplicate', seq: moved.seq, state: 'replayed' };
                }
                return { status: 'duplicate', seq: existing.seq, state };
            }
            const envelope = { v: 1, source, kind, providerId, binding, receivedAt: new Date().toISOString(), meta, body: body.toString('base64') };
            const sealed = await this.#write('pending', name, envelope);
            return { status: 'stored', seq: sealed.seq, state: 'pending' };
        } catch (error) {
            if (error instanceof SpoolError) throw error;
            throw new SpoolError('Spool write failed', { cause: error, code: error?.code === 'ENOSPC' ? 'SPOOL_FULL' : 'SPOOL_ERROR' });
        }
    }

    async #write(state, name, envelope) {
        const plaintext = Buffer.from(JSON.stringify(envelope));
        await this.#checkCapacity(plaintext.length + HEADER_BYTES + 16);
        const seq = this.#maxSeq + 1;
        const sealed = seal(this.#keys, name, seq, plaintext);
        const file = path.join(this.#dir, state, name);
        let created;
        try {
            created = await createFileExclusive(file, sealed, { io: this.#io, tmpDir: path.join(this.#dir, 'tmp') });
        } catch (error) {
            // The link may have succeeded before the directory fsync failed: count it so limits stay exact.
            // The delivery is not acknowledged; its retry finds the file and syncs it before answering.
            if (await this.#io.access(file).then(() => true, () => false)) { this.#maxSeq = seq; this.#count += 1; this.#bytes += sealed.length; }
            throw error;
        }
        // Writes are serialized and the name was absent, so an existing file means another writer: fail closed.
        if (!created) throw new SpoolIntegrityError('Spool entry appeared during a serialized write', name);
        this.#maxSeq = seq; this.#count += 1; this.#bytes += sealed.length;
        return { seq };
    }

    async #putConflict({ name, source, kind, providerId, binding, meta, body, original }) {
        // Keep the conflicting attempt (bounded like any entry) so reconciliation sees both; never overwrite.
        const bindingHash = crypto.createHash('sha256').update(canonical(binding)).digest('hex').slice(0, 16);
        const conflictName = `${name}-${bindingHash}`;
        const file = path.join(this.#dir, 'conflicts', conflictName);
        const exists = await this.#io.access(file).then(() => true, () => false);
        if (exists) await syncExisting(file, { io: this.#io });
        else await this.#write('conflicts', conflictName, { v: 1, source, kind, providerId, binding, receivedAt: new Date().toISOString(), meta, body: body.toString('base64'), conflictOf: original.seq });
        return { status: 'conflict', seq: original.seq, state: original.state };
    }

    /** Decrypted entries of one state in arrival (seq) order. Any unreadable entry stops the listing. */
    async list(state = 'pending') {
        if (!STATES.includes(state)) throw new SpoolError(`Unknown spool state ${state}`);
        const pattern = state === 'conflicts' ? CONFLICT_RE : NAME_RE;
        const entries = [];
        for (const name of await this.#io.readdir(path.join(this.#dir, state))) {
            if (!pattern.test(name)) continue;
            const entry = await this.#readEntry(state, name);
            if (entry) entries.push(entry);
        }
        return entries.sort((a, b) => a.seq - b.seq);
    }

    async markReplayed(name) {
        if (this.#role !== 'replayer') throw new SpoolError('Only the replayer marks entries replayed');
        if (this.#unhealthy) throw new SpoolError(`Spool is unhealthy: ${this.#unhealthy}`, { code: 'SPOOL_UNHEALTHY' });
        if (!NAME_RE.test(name)) throw new SpoolError('Invalid spool entry name');
        await renameDurable(path.join(this.#dir, 'pending', name), path.join(this.#dir, 'replayed', name), { io: this.#io });
    }

    async close() {
        if (this.#closed) return;
        await this.#queue;
        this.#closed = true;
        if (this.#lockTimer) clearInterval(this.#lockTimer);
        await this.#heartbeatRun;
        if (this.#lockFile) {
            const holder = await this.#io.readFile(this.#lockFile, 'utf8').then(JSON.parse).catch(() => null);
            if (holder?.instance === this.#instance) await this.#io.unlink(this.#lockFile);
        }
    }
}
