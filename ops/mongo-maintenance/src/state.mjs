// Abort latch and drop/protect counters. Both live next to the spool, contain no request bodies, IDs or
// secrets, and survive restarts.
import path from 'node:path';
import { defaultIo, renameDurable, writeFileAtomic } from './fs-atomic.mjs';

/**
 * Once any protected delivery cannot be stored, the migration must abort. The latch is written to disk and
 * stays set across restarts until an operator clears it with a reason (maintenance-ctl clear-abort).
 * If even the latch file cannot be written, it is held in memory and reported as `persisted: false`.
 */
export class AbortLatch {
    #io; #file; #state = null;
    constructor(io, file, state) { this.#io = io; this.#file = file; this.#state = state; }

    static async open(dir, { io = defaultIo } = {}) {
        const file = path.join(dir, 'abort.json');
        let state = null;
        try {
            state = JSON.parse(await io.readFile(file, 'utf8'));
        } catch (error) {
            // A file that exists but cannot be parsed still means "aborted": fail closed.
            if (error.code !== 'ENOENT') state = { reason: 'abort file unreadable', at: new Date().toISOString(), persisted: true };
        }
        return new AbortLatch(io, file, state);
    }

    get latched() { return this.#state !== null; }
    get state() { return this.#state ? { ...this.#state } : null; }

    async latch(reason) {
        const safeReason = String(reason || 'unspecified').replace(/[^A-Za-z0-9 _.:-]/g, '').slice(0, 120);
        if (this.#state?.persisted) return;
        const state = { reason: safeReason, at: this.#state?.at || new Date().toISOString(), persisted: true };
        this.#state = { ...state, persisted: false };
        try {
            await writeFileAtomic(this.#file, JSON.stringify(state), { io: this.#io });
            this.#state = state;
        } catch {
            // Stays latched in memory; health reports it.
        }
    }

    static async clear(dir, note, { io = defaultIo } = {}) {
        if (!note || String(note).trim().length < 8) throw new Error('Clearing the abort latch needs a reason of at least 8 characters');
        const file = path.join(dir, 'abort.json');
        try {
            await io.access(path.join(dir, 'lock.json'));
            throw new Error('Stop the receiver before clearing its abort latch');
        } catch (error) {
            if (error.code !== 'ENOENT') throw error;
        }
        await io.access(file);
        const stamp = new Date().toISOString().replace(/[:.]/g, '-');
        const record = { clearedAt: new Date().toISOString(), note: String(note).slice(0, 200) };
        await writeFileAtomic(path.join(dir, `abort-cleared-${stamp}.json`), JSON.stringify(record), { io });
        await renameDurable(file, path.join(dir, `abort-${stamp}.json`), { io });
    }
}

const TYPE_RE = /^[a-z0-9_.]{1,80}$/;
const MAX_TYPES = 200;

export class Counters {
    #io; #file; #data; #timer = null; #dirty = false;
    constructor(io, file, data) { this.#io = io; this.#file = file; this.#data = data; }

    static empty() {
        return {
            twitch: { dropped: {}, protected: {}, duplicates: 0, verifications: 0, rejected: {} },
            polar: { stored: 0, duplicates: 0, rejected: {} },
            dimafx: { receiptsStored: 0, receiptDuplicates: 0, receiptConflicts: 0, overlayStatus: 0, refused: 0, rejected: {} },
            http: { maintenance: 0, websocketRefused: 0, tooLarge: 0 },
            storageFailures: 0,
            since: new Date().toISOString()
        };
    }

    static async open(dir, { io = defaultIo, flushMs = 5_000 } = {}) {
        const file = path.join(dir, 'counters.json');
        let data = Counters.empty();
        try {
            const loaded = JSON.parse(await io.readFile(file, 'utf8'));
            if (loaded && typeof loaded === 'object' && loaded.twitch && loaded.polar && loaded.dimafx) data = { ...data, ...loaded };
        } catch {}
        const counters = new Counters(io, file, data);
        counters.#timer = setInterval(() => { void counters.flush(); }, flushMs);
        counters.#timer.unref();
        return counters;
    }

    static typeKey(type) {
        const value = String(type || '');
        return TYPE_RE.test(value) ? value : 'invalid';
    }

    bump(pathParts, amount = 1) {
        let node = this.#data;
        for (let i = 0; i < pathParts.length - 1; i += 1) node = node[pathParts[i]];
        let key = pathParts[pathParts.length - 1];
        if (!(key in node) && Object.keys(node).length >= MAX_TYPES && typeof node === 'object') key = 'other';
        node[key] = (node[key] || 0) + amount;
        this.#dirty = true;
    }

    snapshot() { return JSON.parse(JSON.stringify(this.#data)); }

    async flush() {
        if (!this.#dirty) return;
        this.#dirty = false;
        try { await writeFileAtomic(this.#file, JSON.stringify(this.#data), { io: this.#io }); } catch { this.#dirty = true; }
    }

    async close() {
        if (this.#timer) clearInterval(this.#timer);
        await this.flush();
    }
}
