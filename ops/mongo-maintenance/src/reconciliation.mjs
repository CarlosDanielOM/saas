// Reconciliation ledger and the clean-handoff gate. The ledger lists every spool entry the app could not
// settle on its own (unresolved: still pending), or settled but needs an operator decision (review: e.g. a
// revocation whose subscription must be recreated or deliberately dropped), plus every receipt conflict.
// Items hold the entry's HMAC name, seq, source, kind, event type and a fixed reason code: never bodies,
// provider IDs, user IDs or secrets. Only the replayer (one at a time, spool role 'replayer') writes it.
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import path from 'node:path';
import { writeFileAtomic } from './fs-atomic.mjs';
import { AbortLatch } from './state.mjs';

/** An error whose message was written here and is safe to print. Any other error prints only its name/code. */
export class OperatorError extends Error {
    constructor(message) { super(message); this.name = 'OperatorError'; this.safe = true; }
}

export function safeErrorText(error) {
    if (error?.safe === true) return error.message;
    return `${error?.name || 'Error'}${typeof error?.code === 'string' || typeof error?.code === 'number' ? ` ${error.code}` : ''} (details withheld: they can contain credentials or customer data)`;
}

/** Identifies one spool (its key check blob), so a report from another spool or key never counts. */
export async function spoolFingerprint(dir) {
    return crypto.createHash('sha256').update(await fs.readFile(path.join(dir, 'keycheck'))).digest('hex').slice(0, 16);
}

/** Number of DimaFX receipts the spool has carried through (replayed or conflicts): a report is stale if it changed. */
export async function dimafxSpooledCount(spool) {
    let count = 0;
    for (const state of ['replayed', 'conflicts']) for (const entry of await spool.list(state)) if (entry.envelope.source === 'dimafx') count += 1;
    return count;
}

export function parseWindow(from, to) {
    const iso = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d{1,3})?)?(Z|[+-]\d{2}:\d{2})$/;
    if (typeof from !== 'string' || typeof to !== 'string' || !iso.test(from) || !iso.test(to)) throw new OperatorError('--from and --to must be ISO 8601 times with a zone, e.g. 2026-12-28T12:00:00Z');
    const fromMs = Date.parse(from), toMs = Date.parse(to);
    if (!Number.isFinite(fromMs) || !Number.isFinite(toMs) || fromMs >= toMs) throw new OperatorError('--from must be before --to');
    if (toMs - fromMs > 7 * 86400_000) throw new OperatorError('The window is limited to 7 days');
    return { fromMs, toMs };
}

export const LEDGER_FILE = 'reconciliation.json';
export const EXTENSION_REPORT_FILE = 'extension-reconciliation.json';

async function readJson(file) {
    try { return JSON.parse(await fs.readFile(file, 'utf8')); } catch (error) {
        if (error.code === 'ENOENT') return null;
        throw error;
    }
}

export async function readLedger(dir) {
    const ledger = await readJson(path.join(dir, LEDGER_FILE));
    if (ledger === null) return { v: 1, items: {} };
    if (ledger.v !== 1 || !ledger.items || typeof ledger.items !== 'object') throw new OperatorError('Reconciliation ledger is malformed');
    return ledger;
}

export async function writeLedger(dir, ledger) {
    await writeFileAtomic(path.join(dir, LEDGER_FILE), JSON.stringify(ledger, null, 1));
}

const short = (value, max = 80) => String(value ?? '').slice(0, max);

/** Add or refresh an open item. A resolved item is reopened only if the entry is still pending. */
export function noteItem(ledger, { name, seq, source, kind, type, state, reason }, at = new Date().toISOString()) {
    const existing = ledger.items[name];
    if (existing?.resolvedAt && state !== 'unresolved') return existing;
    ledger.items[name] = {
        seq, source, kind: short(kind, 40), type: short(type), state, reason: short(reason, 60),
        firstAt: existing?.firstAt || at, lastAt: at, resolvedAt: null, note: null
    };
    return ledger.items[name];
}

export function openItems(ledger) {
    return Object.entries(ledger.items).filter(([, item]) => !item.resolvedAt).map(([name, item]) => ({ name, ...item }));
}

/**
 * Operator decision on one item, with a written note (no secrets or viewer data). An unresolved item's entry
 * is still pending: `settle: true` moves it to replayed (the operator settled it outside the app, e.g. a manual
 * credit or a deliberate drop). Without it, a pending item cannot be resolved.
 */
export async function resolveItem({ spool, name, note, settle = false }) {
    if (typeof note !== 'string' || note.trim().length < 8) throw new OperatorError('resolve needs a note of at least 8 characters');
    const ledger = await readLedger(spool.dir);
    const item = ledger.items[name];
    if (!item) throw new OperatorError('No reconciliation item with that name');
    if (item.resolvedAt) return { name, ...item, alreadyResolved: true };
    const pending = (await spool.list('pending')).some((entry) => entry.name === name);
    if (pending) {
        if (!settle) throw new OperatorError('Entry is still pending: replay it, or pass --settle to record a manual settlement');
        await spool.markReplayed(name);
    }
    Object.assign(item, { resolvedAt: new Date().toISOString(), note: note.trim().slice(0, 500), settled: pending });
    await writeLedger(spool.dir, ledger);
    return { name, ...item };
}

/**
 * Clean handoff = no abort latched, nothing pending, every conflict and review item resolved, and a complete,
 * clean, applied extension transaction reconciliation of THIS spool, covering the given maintenance window,
 * made after its end and after the last DimaFX receipt the spool carried. Anything else blocks retiring the
 * receiver. The window is required.
 */
export async function handoffStatus({ spool, window }) {
    const { fromMs, toMs } = parseWindow(window?.from, window?.to);
    const blockers = [];
    const latch = await AbortLatch.open(spool.dir);
    if (latch.latched) blockers.push({ reason: 'abort-latched' });
    const pending = await spool.list('pending');
    if (pending.length) blockers.push({ reason: 'pending', count: pending.length });
    const ledger = await readLedger(spool.dir);
    const conflicts = await spool.list('conflicts');
    for (const entry of conflicts) {
        if (!ledger.items[entry.name]?.resolvedAt) blockers.push({ reason: 'conflict', name: entry.name, seq: entry.seq });
    }
    for (const item of openItems(ledger)) {
        if (!conflicts.some((entry) => entry.name === item.name)) blockers.push({ reason: item.reason, name: item.name, seq: item.seq, state: item.state });
    }
    let report = null;
    try { report = await readJson(path.join(spool.dir, EXTENSION_REPORT_FILE)); } catch { blockers.push({ reason: 'extension-report-unreadable' }); }
    if (!report) { if (!blockers.some((b) => b.reason === 'extension-report-unreadable')) blockers.push({ reason: 'extension-reconciliation-missing' }); }
    else {
        const reportFrom = Date.parse(report.window?.from), reportTo = Date.parse(report.window?.to), reportAt = Date.parse(report.at);
        if (report.v !== 1 || ![reportFrom, reportTo, reportAt].every(Number.isFinite)) blockers.push({ reason: 'extension-report-malformed' });
        else {
            if (report.spool !== await spoolFingerprint(spool.dir)) blockers.push({ reason: 'extension-report-other-spool' });
            if (report.mode !== 'apply') blockers.push({ reason: 'extension-report-dry-run' });
            if (!(report.complete === true && report.clean === true)) blockers.push({ reason: 'extension-reconciliation-not-clean', counts: report.counts });
            if (reportFrom > fromMs || reportTo < toMs) blockers.push({ reason: 'extension-reconciliation-window', window: report.window });
            if (reportAt < reportTo) blockers.push({ reason: 'extension-report-before-window-end' });
            if (report.dimafxSpooled !== await dimafxSpooledCount(spool)) blockers.push({ reason: 'extension-report-stale' });
        }
    }
    return { clean: blockers.length === 0, blockers };
}
