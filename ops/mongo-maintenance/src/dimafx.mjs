// DimaFX extension server (EBS) → API internal calls during maintenance. The EBS reaches the API by the
// internal address first and falls back to the public one for GETs, overlay-status and Bits purchases
// (dimafx/server/src/services/dimabot-client.ts), so both addresses must route here.
//
// - Every internal call needs the DimaFX service token (same check as dimafx.route.ts internalServiceAuth).
// - overlay-status (GET and POST) answers connected:false, which closes checkout in already-open panels on
//   their next 5-second poll.
// - A purchase that carries an EBS-verified Bits transaction is stored by Twitch transaction ID, then
//   answered with a retryable 503 so the panel keeps its receipt. If the viewer closes Twitch, the stored
//   receipt is still completed by replay after maintenance.
// - Everything else is a retryable 503.
import crypto from 'node:crypto';

const INTERNAL_PREFIX = '/extensions/dimafx/internal/';
const OVERLAY_RE = /^\/extensions\/dimafx\/internal\/channels\/([^/]{1,64})\/overlay-status$/;
const PURCHASE_RE = /^\/extensions\/dimafx\/internal\/channels\/([^/]{1,64})\/items\/([^/]{1,64})\/purchase$/;

export function isDimafxInternalPath(pathname) { return pathname.startsWith(INTERNAL_PREFIX); }

function json(status, payload, extra = {}) {
    return { status, headers: { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store', ...extra }, body: JSON.stringify(payload) };
}

function tokenMatches(configured, headers) {
    const header = headers['x-dimafx-service-token'];
    const auth = headers.authorization;
    const provided = (typeof header === 'string' && header) || (typeof auth === 'string' && auth.startsWith('Bearer ') ? auth.slice(7) : '');
    if (!provided) return false;
    const a = Buffer.from(provided); const b = Buffer.from(configured);
    return a.length === b.length && crypto.timingSafeEqual(a, b);
}

/** Same shape rules as the API's purchase route, so a stored receipt can be fulfilled later as is. */
export function validBitsTransaction(bits, channelID) {
    return Boolean(bits) && typeof bits === 'object'
        && bits.verifiedChannelID === channelID
        && typeof bits.transactionID === 'string' && bits.transactionID.length > 0 && bits.transactionID.length <= 200
        && typeof bits.userID === 'string' && bits.userID.length > 0 && bits.userID.length <= 64
        && typeof bits.sku === 'string' && bits.sku.length > 0 && bits.sku.length <= 64
        && Number.isSafeInteger(bits.amount) && bits.amount >= 0
        && !(bits.inDevelopment === true && bits.amount !== 0)
        && !(bits.amount === 0 && bits.inDevelopment !== true)
        && (bits.time === undefined || typeof bits.time === 'string');
}

export function createDimafxHandler({ serviceToken, spool, latch, counters, retryAfterSeconds = 120 }) {
    if (!serviceToken) throw new Error('DimaFX service token is required');
    const retry = { 'retry-after': String(retryAfterSeconds) };
    const unavailable = (message = 'DimaFX is under planned maintenance. Please retry later.') =>
        json(503, { error: true, status: 503, code: 'MAINTENANCE', retryable: true, message }, retry);

    return async function handleDimafx({ method, pathname, headers, body }) {
        if (!tokenMatches(serviceToken, headers)) {
            counters.bump(['dimafx', 'rejected', 'token']);
            return json(401, { error: true, status: 401, message: 'Invalid DimaFX service token' });
        }
        const overlay = OVERLAY_RE.exec(pathname);
        if (overlay && (method === 'GET' || method === 'POST')) {
            counters.bump(['dimafx', 'overlayStatus']);
            return json(200, { error: false, status: 200, data: { connected: false, maintenance: true }, meta: { maintenance: true } });
        }
        const purchase = PURCHASE_RE.exec(pathname);
        if (purchase && method === 'POST') {
            let parsed;
            try { parsed = JSON.parse(body.toString('utf8') || '{}'); } catch {
                counters.bump(['dimafx', 'rejected', 'malformed']);
                return json(400, { error: true, status: 400, message: 'Malformed request' });
            }
            const bits = parsed?.bitsTransaction;
            if (bits === undefined || bits === null) { counters.bump(['dimafx', 'refused']); return unavailable(); }
            let channelID, itemID;
            try {
                channelID = decodeURIComponent(purchase[1]);
                itemID = decodeURIComponent(purchase[2]);
            } catch {
                counters.bump(['dimafx', 'rejected', 'malformed']);
                return json(400, { error: true, status: 400, message: 'Malformed purchase path' });
            }
            if (!validBitsTransaction(bits, channelID)) {
                counters.bump(['dimafx', 'rejected', 'transaction']);
                return json(400, { error: true, status: 400, message: 'Malformed verified Bits transaction' });
            }
            try {
                const result = await spool.put({
                    source: 'dimafx', kind: 'bits-purchase', providerId: bits.transactionID,
                    // Same identity check as the API's transaction claim: another channel or buyer never takes it over.
                    binding: { channelID, userID: bits.userID },
                    meta: { channelID, itemID, transactionID: bits.transactionID },
                    body
                });
                if (result.status === 'conflict') {
                    counters.bump(['dimafx', 'receiptConflicts']);
                    return unavailable('Transaction claimed by another purchase; retain this receipt until its outcome is recorded');
                }
                counters.bump(['dimafx', result.status === 'duplicate' ? 'receiptDuplicates' : 'receiptsStored']);
                return json(503, {
                    error: true, status: 503, code: 'MAINTENANCE_RECEIPT_KEPT', retryable: true,
                    message: 'DimaFX is under maintenance. Your Bits receipt is saved and completes after maintenance.'
                }, retry);
            } catch (error) {
                counters.bump(['storageFailures']);
                await latch.latch(`dimafx ${error?.code || 'SPOOL_ERROR'}`);
                return unavailable('Recovery pending; retry your receipt');
            }
        }
        counters.bump(['dimafx', 'refused']);
        return unavailable();
    };
}
