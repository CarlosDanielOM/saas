// Polar webhooks during maintenance: the Standard Webhooks check that @polar-sh/sdk validateEvent performs
// (key = the UTF-8 bytes of POLARSH_WEBHOOK_SECRET, HMAC-SHA256 over "id.timestamp.body", any matching v1
// signature, 5-minute tolerance both ways). Every verified Polar event is money-related, so all of them are
// stored by webhook-id before the 202. Polar's delivery history reconciles by the same webhook-id.
import crypto from 'node:crypto';

export const POLAR_TOLERANCE_SECONDS = 5 * 60;

export function polarSignature(secret, id, timestampSeconds, body) {
    const payload = Buffer.isBuffer(body) ? body.toString() : String(body);
    return 'v1,' + crypto.createHmac('sha256', Buffer.from(secret, 'utf8')).update(`${id}.${timestampSeconds}.${payload}`).digest('base64');
}

export function verifyPolar(secret, headers, body, nowMs = Date.now()) {
    const id = headers['webhook-id'];
    const timestamp = headers['webhook-timestamp'];
    const signatures = headers['webhook-signature'];
    if (!id || !timestamp || !signatures) return { ok: false, reason: 'headers' };
    if (!/^\d{1,12}$/.test(String(timestamp))) return { ok: false, reason: 'timestamp' };
    const seconds = Number.parseInt(timestamp, 10);
    const now = Math.floor(nowMs / 1000);
    if (now - seconds > POLAR_TOLERANCE_SECONDS || seconds > now + POLAR_TOLERANCE_SECONDS) return { ok: false, reason: 'timestamp' };
    const expected = Buffer.from(polarSignature(secret, id, seconds, body).split(',')[1]);
    for (const versioned of String(signatures).split(' ')) {
        const [version, signature] = versioned.split(',');
        if (version !== 'v1' || !signature) continue;
        const received = Buffer.from(signature);
        if (received.length === expected.length && crypto.timingSafeEqual(received, expected)) return { ok: true, id: String(id), seconds };
    }
    return { ok: false, reason: 'signature' };
}

export function createPolarHandler({ secret, spool, latch, counters, now = () => Date.now() }) {
    if (!secret) throw new Error('Polar webhook secret is required');
    const reject = (reason, status) => { counters.bump(['polar', 'rejected', reason]); return { status, headers: {}, body: '' }; };
    return async function handlePolar({ headers, body, contentType }) {
        if (!Buffer.isBuffer(body) || !/^application\/json\b/i.test(contentType || '')) return reject('malformed', 400);
        const check = verifyPolar(secret, headers, body, now());
        if (!check.ok) return reject(check.reason, 403);
        let event;
        try { event = JSON.parse(body.toString('utf8')); } catch { return reject('malformed', 400); }
        if (!event || typeof event !== 'object' || typeof event.type !== 'string') return reject('malformed', 400);
        if (check.id.length > 256) return reject('malformed', 400);
        try {
            const result = await spool.put({
                source: 'polar', kind: 'webhook', providerId: check.id, binding: null, body,
                meta: { webhookId: check.id, timestamp: String(check.seconds), signature: String(headers['webhook-signature']), type: event.type.slice(0, 80) }
            });
            counters.bump(['polar', result.status === 'duplicate' ? 'duplicates' : 'stored']);
            return { status: 202, headers: {}, body: '' };
        } catch (error) {
            counters.bump(['storageFailures']);
            await latch.latch(`polar ${error?.code || 'SPOOL_ERROR'}`);
            return { status: 503, headers: { 'retry-after': '60' }, body: '' };
        }
    };
}
