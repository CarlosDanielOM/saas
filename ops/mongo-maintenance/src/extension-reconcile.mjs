// Buyer-exit gap: a viewer can pay Bits and close Twitch before the panel hands the receipt to the EBS, so
// neither the EBS nor this spool ever sees it. Twitch Helix (Get Extension Transactions, app access token of
// the DimaFX extension) is the trusted record of those payments. After the spool's DimaFX receipts are
// replayed, list the extension's transactions for the maintenance window and send each one the spool did not
// carry through the real purchase route, with a non-item ID: the route claims it by transaction ID and, since
// the chosen item is unknown, converts it to DimaFX credits of exactly the paid Bits (recoverBitsPurchase →
// refundBitsPurchase). Already claimed transactions come back as duplicates. Test (in-development)
// transactions fund nothing and are skipped. One request at a time; pages and age are bounded.
import crypto from 'node:crypto';
import path from 'node:path';
import { writeFileAtomic } from './fs-atomic.mjs';
import { validBitsTransaction } from './dimafx.mjs';
import { classifyPurchaseResponse } from './app-replay.mjs';
import { EXTENSION_REPORT_FILE, OperatorError, dimafxSpooledCount, parseWindow, spoolFingerprint } from './reconciliation.mjs';

export const HELIX_TRANSACTIONS_URL = 'https://api.twitch.tv/helix/extensions/transactions';
/** Not an ObjectId: the route marks the claim `unavailable`, so it can only become credits, never a play. */
export const DRY_RUN_REPORT_FILE = 'extension-reconciliation.dry-run.json';
export const RECONCILE_ITEM_ID = 'maintenance-reconciled';

/** Set only by createHelixTransactionsProvider: credits are applied only from that provider. */
const TRUSTED = Symbol('trusted Helix transactions provider');
export const isTrustedProvider = (listPage) => typeof listPage === 'function' && listPage[TRUSTED] === true;

export class ProviderError extends Error {
    constructor(reason) { super(`Twitch Helix: ${reason}`); this.reason = reason; }
}

/** App access token for the extension (client credentials). Cached until a minute before expiry. */
export function createAppTokenSource({ clientId, clientSecret, fetchImpl = fetch }) {
    let cached;
    return async function getToken({ refresh = false } = {}) {
        if (!refresh && cached && cached.validUntil > Date.now()) return cached.value;
        const response = await fetchImpl('https://id.twitch.tv/oauth2/token', {
            method: 'POST', redirect: 'error', signal: AbortSignal.timeout(5000),
            body: new URLSearchParams({ client_id: clientId, client_secret: clientSecret, grant_type: 'client_credentials' })
        });
        if (!response.ok) throw new ProviderError(`token-http-${response.status}`);
        const data = await response.json();
        if (!data?.access_token || !data?.expires_in) throw new ProviderError('token-incomplete');
        cached = { value: data.access_token, validUntil: Date.now() + (data.expires_in - 60) * 1000 };
        return cached.value;
    };
}

/** One Helix page per call. A 401 refreshes the token once; any other failure throws ProviderError. */
export function createHelixTransactionsProvider({ clientId, getToken, fetchImpl = fetch, pageSize = 100, timeoutMs = 5000 }) {
    if (!clientId) throw new OperatorError('Extension client ID is required');
    if (!Number.isSafeInteger(pageSize) || pageSize < 1 || pageSize > 100) throw new OperatorError('Helix page size must be 1–100');
    async function listPage(cursor) {
        const url = new URL(HELIX_TRANSACTIONS_URL);
        url.search = new URLSearchParams({ extension_id: clientId, first: String(pageSize), ...(cursor ? { after: cursor } : {}) }).toString();
        for (let attempt = 0; attempt < 2; attempt += 1) {
            const token = await getToken({ refresh: attempt > 0 });
            let response;
            try {
                response = await fetchImpl(url, { headers: { 'Client-Id': clientId, Authorization: `Bearer ${token}` }, redirect: 'error', signal: AbortSignal.timeout(timeoutMs) });
            } catch { throw new ProviderError('request-failed'); }
            if (response.status === 401 && attempt === 0) continue;
            if (!response.ok) throw new ProviderError(`http-${response.status}`);
            const body = await response.json().catch(() => null);
            if (!body || !Array.isArray(body.data)) throw new ProviderError('malformed-page');
            const next = body.pagination?.cursor;
            return { data: body.data, cursor: typeof next === 'string' && next ? next : null };
        }
        throw new ProviderError('unauthorized');
    }
    Object.defineProperty(listPage, TRUSTED, { value: true });
    return listPage;
}

const hashId = (id) => crypto.createHash('sha256').update(String(id)).digest('hex').slice(0, 16);
const shortString = (value, max) => typeof value === 'string' && value.length > 0 && value.length <= max;

/** Same acceptance as dimafx/server/src/services/twitch-transactions.ts confirmTransaction, minus the receipt. */
export function readHelixTransaction(tx) {
    if (!tx || typeof tx !== 'object' || !shortString(tx.id, 200) || !shortString(tx.broadcaster_id, 64) || !shortString(tx.user_id, 64)) return { invalid: 'fields' };
    const time = Date.parse(tx.timestamp);
    if (!Number.isFinite(time)) return { invalid: 'timestamp' };
    if (tx.product_type !== 'BITS_IN_EXTENSION') return { invalid: 'product-type' };
    const product = tx.product_data;
    if (!product || !shortString(product.sku, 64) || typeof product.inDevelopment !== 'boolean') return { invalid: 'product' };
    const { type, amount } = product.cost || {};
    if (typeof type !== 'string' || type.toLowerCase() !== 'bits' || !Number.isSafeInteger(amount) || amount < 0) return { invalid: 'cost' };
    if (product.inDevelopment) return { development: true, id: tx.id, time };
    if (amount < 1) return { invalid: 'cost' };
    return {
        id: tx.id, time,
        bitsTransaction: { verifiedChannelID: tx.broadcaster_id, transactionID: tx.id, userID: tx.user_id, sku: product.sku, amount, time: new Date(time).toISOString(), inDevelopment: false }
    };
}

export const MIN_AGE_LIMITS_MS = Object.freeze({ min: 5 * 60_000, max: 24 * 3600_000 });
export const MAX_PAGES_LIMIT = 200;

/**
 * Reconcile [from, to). Requires: no DimaFX entry still pending in the spool (replay those first: they carry
 * the item and action), and `to` at least minAgeMs in the past (a buyer whose panel still holds the receipt
 * gets to retry it live first). mode 'dry-run' (default) posts nothing and reports what would be credited;
 * mode 'apply' posts, and only with the trusted Helix provider. Writes extension-reconciliation.json (counts,
 * hashed IDs, no user data). clean = applied run, every page read, nothing invalid or unresolved, no stop.
 */
export async function reconcileExtensionTransactions({ spool, listPage, postPurchase, from, to, now = Date.now(), minAgeMs = 15 * 60_000, maxPages = 50, mode = 'dry-run' }) {
    const { fromMs, toMs } = parseWindow(from, to);
    if (!['dry-run', 'apply'].includes(mode)) throw new OperatorError('mode must be dry-run or apply');
    if (!Number.isSafeInteger(maxPages) || maxPages < 1 || maxPages > MAX_PAGES_LIMIT) throw new OperatorError(`--max-pages must be an integer 1–${MAX_PAGES_LIMIT}`);
    if (!Number.isSafeInteger(minAgeMs) || minAgeMs < MIN_AGE_LIMITS_MS.min || minAgeMs > MIN_AGE_LIMITS_MS.max) throw new OperatorError('--min-age-minutes must be an integer 5–1440');
    if (toMs > now - minAgeMs) throw new OperatorError(`The window must end at least ${Math.round(minAgeMs / 60_000)} minutes ago`);
    if (mode === 'apply' && !isTrustedProvider(listPage)) throw new OperatorError('Credits are applied only from the trusted Twitch Helix provider');
    if (mode === 'apply' && typeof postPurchase !== 'function') throw new OperatorError('apply needs the purchase route');
    if ((await spool.list('pending')).some((entry) => entry.envelope.source === 'dimafx')) throw new OperatorError('Replay the spool\'s pending DimaFX receipts first');
    const spooled = new Set();
    for (const state of ['replayed', 'conflicts']) {
        for (const entry of await spool.list(state)) if (entry.envelope.source === 'dimafx') spooled.add(entry.envelope.providerId);
    }

    const counts = { seen: 0, outOfWindow: 0, spooled: 0, development: 0, invalid: 0, wouldPost: 0, applied: 0, duplicate: 0, unresolved: 0 };
    const items = [];
    const seen = new Set();
    let cursor = null, pages = 0, reachedEnd = false, stopped = null;
    pagesLoop: while (pages < maxPages) {
        let page;
        try { page = await listPage(cursor); } catch (error) { stopped = { reason: error instanceof ProviderError ? error.reason : 'provider' }; break; }
        pages += 1;
        for (const tx of page.data) {
            // Legacy product shapes outside this window cannot affect this settlement.
            // Missing or malformed times cannot prove exclusion and must block it.
            const time = typeof tx?.timestamp === 'string' ? Date.parse(tx.timestamp) : NaN;
            if (time < fromMs || time >= toMs) { counts.seen += 1; counts.outOfWindow += 1; continue; }
            const read = Number.isFinite(time) ? readHelixTransaction(tx) : { invalid: 'timestamp' };
            const id = read.id ?? tx?.id;
            if (id !== undefined && seen.has(id)) continue;
            if (id !== undefined) seen.add(id);
            counts.seen += 1;
            if (read.invalid) { counts.invalid += 1; items.push({ tx: hashId(id), outcome: 'invalid', reason: read.invalid }); continue; }
            if (read.development) { counts.development += 1; continue; }
            if (spooled.has(read.id)) { counts.spooled += 1; continue; }
            const { bitsTransaction } = read;
            if (!validBitsTransaction(bitsTransaction, bitsTransaction.verifiedChannelID)) { counts.invalid += 1; items.push({ tx: hashId(read.id), outcome: 'invalid', reason: 'shape' }); continue; }
            if (mode === 'dry-run') { counts.wouldPost += 1; items.push({ tx: hashId(read.id), outcome: 'would-post' }); continue; }
            const body = Buffer.from(JSON.stringify({ userID: bitsTransaction.userID, identityShared: false, action: 'use_now', bitsTransaction }));
            let result;
            try {
                result = classifyPurchaseResponse(await postPurchase({ channelID: bitsTransaction.verifiedChannelID, itemID: RECONCILE_ITEM_ID, body }));
            } catch (error) {
                stopped = { reason: error?.replayReason || 'route', tx: hashId(read.id) };
                break pagesLoop;
            }
            if (result.outcome === 'applied' && result.data?.madeGood?.credits !== bitsTransaction.amount) {
                result = { outcome: 'unresolved', reason: 'credit-mismatch' };
            }
            counts[result.outcome] += 1;
            items.push({ tx: hashId(read.id), outcome: result.outcome, ...(result.reason ? { reason: result.reason } : {}) });
        }
        cursor = page.cursor;
        if (!cursor) { reachedEnd = true; break; }
    }
    const complete = reachedEnd && !stopped;
    const report = {
        v: 1, mode, at: new Date(now).toISOString(), window: { from: new Date(fromMs).toISOString(), to: new Date(toMs).toISOString() },
        spool: await spoolFingerprint(spool.dir), dimafxSpooled: await dimafxSpooledCount(spool),
        pages, complete, stopped, clean: mode === 'apply' && complete && counts.invalid === 0 && counts.unresolved === 0, counts, items
    };
    // A dry run never replaces the applied report the handoff reads.
    await writeFileAtomic(path.join(spool.dir, mode === 'apply' ? EXTENSION_REPORT_FILE : DRY_RUN_REPORT_FILE), JSON.stringify(report, null, 1));
    return report;
}
