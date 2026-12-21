// Replay adapter: turns verified spool envelopes into the same app calls the live paths make, using the real
// compiled dimabot modules (injected, see loadDimabotRuntime). Nothing is reposted to a public endpoint.
//
// Twitch   rebuild the bot's producer input (same anonymous-chatter null → '' rule as eventsub.twitch.ts) and
//          ingestDomainEvent(twitch). Inline live reactions (eventsubHandler: alerts, chat replies) are NOT
//          re-run late; journal consumers get staleRetry: true. Revocations remain pending for separate reconciliation.
// Polar    deserialize the already verified bytes with the SDK's own inbound schema for that type (what
//          validateEvent does after its signature check; its timestamp check would reject a late replay),
//          then ingestDomainEvent(polar, { webhookId, event }).
// DimaFX   repost the stored EBS → API body to the real dimafxRoute purchase handler in this process (claim by
//          transaction ID, materializeBitsClaim, recoverBitsPurchase), over a private Unix socket.
//
// Outcomes are strict: a database or transport error throws (replay stops, entry stays pending); anything the
// app cannot settle safely is 'unresolved' (stays pending, blocks a clean handoff) and never guessed.
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { validBitsTransaction } from './dimafx.mjs';
import { writeFileAtomic } from './fs-atomic.mjs';
import { OperatorError } from './reconciliation.mjs';

const unresolved = (reason, extra = {}) => ({ outcome: 'unresolved', reason, ...extra });
class ReplayRetry extends Error {
    constructor(reason) { super(`replay must retry later: ${reason}`); this.replayReason = reason; }
}
const isPermanent = (error) => error?.permanent === true || error?.name === 'DomainEventContractError';

// ---- Polar: the SDK's own per-type inbound schemas -------------------------------------------------------

/** Every type @polar-sh/sdk webhooks.js parseEvent accepts (test/app-replay.test.mjs keeps it in step). */
export const POLAR_EVENT_TYPES = Object.freeze([
    'customer.created', 'customer.updated', 'customer.deleted', 'customer.state_changed',
    'customer_seat.assigned', 'customer_seat.claimed', 'customer_seat.revoked',
    'benefit.created', 'benefit_grant.created', 'benefit_grant.cycled', 'benefit_grant.revoked', 'benefit_grant.updated', 'benefit.updated',
    'checkout.created', 'checkout.updated',
    'order.created', 'order.paid', 'order.updated', 'order.refunded',
    'organization.updated', 'product.created', 'product.updated', 'refund.created', 'refund.updated',
    'subscription.active', 'subscription.canceled', 'subscription.created', 'subscription.revoked', 'subscription.uncanceled', 'subscription.updated'
]);

/** 'customer_seat.assigned' → { file: 'webhookcustomerseatassignedpayload', exportName: 'WebhookCustomerSeatAssignedPayload$inboundSchema' } */
export function polarSchemaRef(type) {
    const parts = type.split(/[._]/);
    return {
        file: `webhook${parts.join('')}payload`,
        exportName: `Webhook${parts.map((p) => p[0].toUpperCase() + p.slice(1)).join('')}Payload$inboundSchema`
    };
}

/** importSchema(file, exportName) → zod schema. Unknown types and schema failures throw. */
export function createPolarParser({ importSchema }) {
    const cache = new Map();
    return async function parsePolarEvent(parsed) {
        const type = parsed?.type;
        if (!POLAR_EVENT_TYPES.includes(type)) throw Object.assign(new Error('Unknown Polar event type'), { code: 'POLAR_UNKNOWN_TYPE' });
        if (!cache.has(type)) {
            const { file, exportName } = polarSchemaRef(type);
            const schema = await importSchema(file, exportName);
            if (!schema || typeof schema.parse !== 'function') throw new Error(`Polar SDK schema ${exportName} not found`);
            cache.set(type, schema);
        }
        try { return cache.get(type).parse(parsed); } catch (cause) {
            throw Object.assign(new Error('Polar SDK schema rejected the event', { cause }), { code: 'POLAR_SCHEMA' });
        }
    };
}

// ---- DimaFX route outcome ---------------------------------------------------------------------------------

/**
 * Strict reading of the purchase route's answer (dimabot/src/server/routes/dimafx.route.ts):
 * 200 → applied, or duplicate when data.duplicate; 409 and the two "retain this receipt" 503s → unresolved
 * conflict; other 4xx except auth → unresolved; 401/403, 429 and other 5xx → retry later (throws).
 */
export function classifyPurchaseResponse({ status, body }) {
    const message = typeof body?.message === 'string' ? body.message : '';
    if (status === 200 && body?.error === false) return { outcome: body.data?.duplicate === true ? 'duplicate' : 'applied', data: body.data || {} };
    if (status === 409) return unresolved('receipt-conflict');
    if (status === 503 && /claimed by another purchase|requires reconciliation/i.test(message)) return unresolved('receipt-conflict');
    if (status === 401 || status === 403) throw new ReplayRetry(`route-auth-${status}`);
    if (status >= 400 && status < 500 && status !== 429) return unresolved(`route-${status}`);
    throw new ReplayRetry(`route-${status}`);
}

// ---- Consumer --------------------------------------------------------------------------------------------

/**
 * deps.twitch  { ingest(input) → { inserted } | null, isDurableType(type) }
 * deps.polar   { parse(parsedJson) → event, ingest({ webhookId, event }) → { inserted } | null }
 * deps.dimafx  { postPurchase({ channelID, itemID, body: Buffer }) → { status, body } }
 */
export function createAppConsumer(deps) {
    const json = (buffer) => { try { return JSON.parse(buffer.toString('utf8')); } catch { return undefined; } };

    async function twitch(envelope) {
        const { meta } = envelope;
        const payload = json(envelope.rawBody);
        if (!payload || typeof payload !== 'object') return unresolved('malformed');
        if (meta.messageType === 'revocation') {
            const sub = payload.subscription;
            if (![sub?.id, sub?.type, sub?.version].every(v => typeof v === 'string' && v.trim())) return unresolved('malformed');
            // The live handler also changes Valkey and emits activity records. Never
            // run it as part of Mongo-only replay or mark the delivery settled.
            return unresolved('revocation');
        }
        if (meta.messageType !== 'notification') return unresolved('unknown-message-type');
        if (!payload.subscription || !payload.event || typeof payload.event !== 'object') return unresolved('malformed');
        const type = String(payload.subscription.type || '');
        const event = { ...payload.event };
        // Same rule as the live handler: Twitch sends null for anonymous chatters, the journal uses ''.
        if (type === 'channel.chat.notification' && event.chatter_is_anonymous === true) {
            for (const field of ['chatter_user_id', 'chatter_user_login', 'chatter_user_name']) if (event[field] === null) event[field] = '';
        }
        const input = {
            messageId: meta.messageId, messageTimestamp: meta.timestamp,
            messageRetry: Number.parseInt(meta.retry, 10) || 0,
            staleRetry: true, // a replay is late by design: consumers must not act as if it were live
            subscription: payload.subscription, event,
            durableChatHandled: true,
            durableDefenseHandled: false // the inline defense did not run for this delivery
        };
        let result;
        try { result = await deps.twitch.ingest(input); } catch (error) {
            if (isPermanent(error)) return unresolved('contract-error');
            throw error;
        }
        if (!result) return unresolved(deps.twitch.isDurableType(type) ? 'not-journaled-shared-chat' : 'no-journal-producer');
        return result.inserted ? 'applied' : 'duplicate';
    }

    async function polar(envelope) {
        const hold = { holdSource: true }; // later Polar events wait: billing order matters
        const parsed = json(envelope.rawBody);
        if (!parsed || typeof parsed !== 'object') return unresolved('malformed', hold);
        let event;
        try { event = await deps.polar.parse(parsed); } catch (error) {
            if (error?.code === 'POLAR_UNKNOWN_TYPE' || error?.code === 'POLAR_SCHEMA') return unresolved('sdk-parse', hold);
            throw error;
        }
        let result;
        try { result = await deps.polar.ingest({ webhookId: envelope.meta.webhookId, event }); } catch (error) {
            if (isPermanent(error)) return unresolved('contract-error', hold);
            throw error;
        }
        if (!result) return unresolved('no-journal-producer', hold);
        return result.inserted ? 'applied' : 'duplicate';
    }

    async function dimafx(envelope) {
        const { meta, binding } = envelope;
        const body = json(envelope.rawBody);
        const bits = body?.bitsTransaction;
        // The receiver stored only EBS-verified receipts; re-check that nothing in the envelope disagrees.
        if (envelope.kind !== 'bits-purchase' || !validBitsTransaction(bits, meta.channelID) || bits.transactionID !== envelope.providerId
            || meta.transactionID !== envelope.providerId || binding?.channelID !== meta.channelID || binding?.userID !== bits.userID
            || typeof meta.itemID !== 'string' || !meta.itemID) {
            return unresolved('receipt-mismatch');
        }
        const answer = await deps.dimafx.postPurchase({ channelID: meta.channelID, itemID: meta.itemID, body: envelope.rawBody });
        const result = classifyPurchaseResponse(answer);
        return result.outcome === 'unresolved' ? result : result.outcome;
    }

    return {
        async apply(envelope) {
            if (envelope.source === 'twitch') return twitch(envelope);
            if (envelope.source === 'polar') return polar(envelope);
            if (envelope.source === 'dimafx') return dimafx(envelope);
            return unresolved('unknown-source');
        }
    };
}

// ---- In-process route dispatch ---------------------------------------------------------------------------

/**
 * Serve `handler` (the real express app holding dimafxRoute) on a private Unix socket in this process and
 * post purchases to it. No TCP port; the socket directory is mode 700 and removed on close.
 */
export async function createRouteDispatcher({ handler, serviceToken, socketDir, mountPath = '/extensions/dimafx', timeoutMs = 30_000 }) {
    if (!serviceToken) throw new OperatorError('DimaFX service token is required');
    const dir = socketDir || await fs.mkdtemp(path.join(os.tmpdir(), 'mm-replay-'));
    await fs.chmod(dir, 0o700);
    const socketPath = path.join(dir, `route-${crypto.randomBytes(6).toString('hex')}.sock`);
    const server = http.createServer(handler);
    await new Promise((resolve, reject) => { server.once('error', reject); server.listen(socketPath, resolve); });
    await fs.chmod(socketPath, 0o600);
    function postPurchase({ channelID, itemID, body }) {
        const target = `${mountPath}/internal/channels/${encodeURIComponent(channelID)}/items/${encodeURIComponent(itemID)}/purchase`;
        return new Promise((resolve, reject) => {
            const req = http.request({ socketPath, method: 'POST', path: target, timeout: timeoutMs, headers: {
                'content-type': 'application/json', 'content-length': Buffer.byteLength(body), 'x-dimafx-service-token': serviceToken
            } }, (res) => {
                const chunks = [];
                res.on('data', (chunk) => chunks.push(chunk));
                res.on('end', () => {
                    let parsed = null;
                    try { parsed = JSON.parse(Buffer.concat(chunks).toString('utf8')); } catch { /* non-JSON → classified by status */ }
                    resolve({ status: res.statusCode, body: parsed });
                });
            });
            req.on('timeout', () => req.destroy(new ReplayRetry('route-timeout')));
            req.on('error', reject);
            req.end(body);
        });
    }
    async function close() {
        await new Promise((resolve) => server.close(resolve));
        await fs.rm(socketPath, { force: true });
        if (!socketDir) await fs.rmdir(dir).catch(() => {});
    }
    return { postPurchase, close, socketPath };
}

// ---- Chosen database: explicit authority, URI and hello checks ------------------------------------------

export const AUTHORITY_FILE = 'replay-authority.json';

/** mongodb://[user:pass@]host:port[,…]/db?params. mongodb+srv is refused (its hosts come from DNS). */
export function parseMongoUri(uri) {
    if (typeof uri !== 'string' || !uri.startsWith('mongodb://')) throw new OperatorError('MongoDB URI must start with mongodb:// (no +srv)');
    if (/[#\s]/.test(uri) || uri.indexOf('?') !== uri.lastIndexOf('?')) throw new OperatorError('Ambiguous MongoDB URI');
    const rest = uri.slice('mongodb://'.length);
    const slash = rest.indexOf('/');
    if (slash < 0) throw new OperatorError('MongoDB URI must name the database');
    const authority = rest.slice(0, slash);
    const hostPart = authority.slice(authority.lastIndexOf('@') + 1);
    const [dbPart, query = ''] = rest.slice(slash + 1).split('?');
    const hosts = hostPart.split(',').map((h) => (h.includes(':') ? h : `${h}:27017`).toLowerCase());
    if (!hosts.every((h) => /^[a-z0-9.-]+:\d{1,5}$/.test(h))) throw new OperatorError('MongoDB URI hosts are malformed');
    let db;
    try { db = decodeURIComponent(dbPart); } catch { throw new OperatorError('MongoDB URI database is malformed'); }
    return { hosts, db, params: new URLSearchParams(query) };
}

export const PRIVATE_NETWORK_HOST = '10.10.0.21:27017';
const TLS_OPTIONS = ['tls', 'ssl', 'tlsCAFile'];

/**
 * Static rules before connecting. local = the standalone source; remote = rs0 with verified TLS, or, only
 * when privateNetwork is selected explicitly (--private-network), rs0 on the private network with
 * authSource=admin and no TLS option at all. Neither transport falls back to the other.
 */
export function checkUriForAuthority({ uri, authority, expectHost, dbName = 'domdimabot', privateNetwork = false }) {
    if (authority !== 'local' && authority !== 'remote') throw new OperatorError('--authority must be local or remote (the recorded cutover decision)');
    if (typeof privateNetwork !== 'boolean') throw new OperatorError('privateNetwork must be true or false');
    if (privateNetwork && authority !== 'remote') throw new OperatorError('--private-network applies only to --authority remote');
    if (typeof expectHost !== 'string' || !/^[a-z0-9.-]+:\d{1,5}$/i.test(expectHost)) throw new OperatorError('--expect-host must be host:port');
    const parsed = parseMongoUri(uri);
    if (parsed.hosts.length !== 1 || parsed.hosts[0] !== expectHost.toLowerCase()) throw new OperatorError('MongoDB URI host does not match --expect-host');
    if (parsed.db !== dbName) throw new OperatorError(`MongoDB URI must name the ${dbName} database`);
    const p = parsed.params;
    const allowed = new Set(['authSource', 'tls', 'ssl', 'tlsCAFile', 'replicaSet']);
    for (const [name, value] of p) {
        if (!allowed.has(name) || p.getAll(name).length !== 1 || !value) throw new OperatorError('Unexpected or repeated MongoDB option');
    }
    if (authority === 'remote') {
        if (expectHost !== PRIVATE_NETWORK_HOST || p.get('replicaSet') !== 'rs0') throw new OperatorError('Remote authority needs the verified rs0 endpoint');
        if (privateNetwork) {
            if (dbName !== 'domdimabot') throw new OperatorError('--private-network applies only to the domdimabot database');
            if (TLS_OPTIONS.some((name) => p.has(name))) throw new OperatorError('Transport mismatch: --private-network URIs take no TLS options');
            if (p.get('authSource') !== 'admin') throw new OperatorError('--private-network URIs need exactly one authSource=admin');
        } else if ((p.has('tls') === p.has('ssl')) || (p.get('tls') ?? p.get('ssl')) !== 'true') {
            throw new OperatorError('Remote authority needs tls=true (or the explicit --private-network transport)');
        }
    } else if (p.has('replicaSet') || (dbName === 'domdimabot' && expectHost !== 'mongodb:27017')) {
        throw new OperatorError('Local authority must be the standalone source');
    }
    return { host: parsed.hosts[0], db: parsed.db };
}

/**
 * The journal's idempotency lives in two unique indexes (domain_event.schema.ts). A restored database without
 * them would journal a retried delivery twice, so replay refuses unless both exist exactly: same keys in the
 * same order, unique, no partial filter, no collation.
 */
export const REQUIRED_JOURNAL_INDEXES = Object.freeze([
    { name: 'eventKey', key: { eventKey: 1 } },
    { name: 'source+sourceEventId+type', key: { source: 1, sourceEventId: 1, type: 1 } }
]);

function missingIndexes(indexes, requiredKeys) {
    const same = (a, b) => JSON.stringify(Object.entries(a || {})) === JSON.stringify(Object.entries(b));
    return requiredKeys.filter((required) => !(indexes || []).some((index) =>
        same(index.key, required.key) && index.unique === true && index.partialFilterExpression === undefined && index.collation === undefined && index.hidden !== true
    )).map((required) => required.name);
}

export function checkJournalIndexes(indexes) {
    return missingIndexes(indexes, REQUIRED_JOURNAL_INDEXES).map(name => 'journal-index-' + name);
}

async function assertWalletIndex(collection) {
    let indexes;
    try { indexes = await collection.indexes(); } catch { throw new OperatorError('Could not list wallet indexes'); }
    const required = [{ name: 'wallet', key: { platform: 1, userID: 1, channelID: 1 } }];
    if (missingIndexes(indexes, required).length) throw new OperatorError('Missing unique wallet index');
}

/** Read-only (listIndexes). A missing collection or index throws before any replay write. */
export async function assertJournalIndexes(collection) {
    let indexes;
    try { indexes = await collection.indexes(); } catch { throw new OperatorError('Could not list the journal indexes (missing collection?)'); }
    const missing = checkJournalIndexes(indexes);
    if (missing.length) throw new OperatorError(`Journal is missing required unique indexes: ${missing.join(', ')}`);
}

/**
 * The first replay records which database is authoritative and over which transport; every later replay or
 * reconciliation run must name the same. A record without privateNetwork predates the option and means TLS.
 * Only the replayer (one at a time) writes it.
 */
export async function claimReplayAuthority({ dir, authority, host, db, privateNetwork = false }) {
    if (typeof privateNetwork !== 'boolean') throw new OperatorError('privateNetwork must be true or false');
    const file = path.join(dir, AUTHORITY_FILE);
    let current = null;
    try { current = JSON.parse(await fs.readFile(file, 'utf8')); } catch (error) {
        if (error.code !== 'ENOENT') throw new OperatorError('replay-authority.json is unreadable');
    }
    if (current) {
        if (current.authority !== authority || current.host !== host || current.db !== db) throw new OperatorError('This spool was already replayed to another database; recover per the runbook');
        if ((current.privateNetwork === true) !== privateNetwork) throw new OperatorError('Transport mismatch: this spool was replayed over another transport (--private-network); recover per the runbook');
        return current;
    }
    const record = { authority, host, db, privateNetwork, at: new Date().toISOString() };
    await writeFileAtomic(file, JSON.stringify(record));
    return record;
}

/**
 * Connect with index and collection creation off, then require the server to be what the authority says and,
 * when a journal collection is given, its unique indexes.
 */
export async function connectChosenDatabase({ mongoose, uri, authority, expectHost, dbName = 'domdimabot', privateNetwork = false, journalCollection, walletCollection }) {
    const target = checkUriForAuthority({ uri, authority, expectHost, dbName, privateNetwork });
    mongoose.set('autoIndex', false);
    mongoose.set('autoCreate', false);
    try {
        await mongoose.connect(uri, { serverSelectionTimeoutMS: 10_000, autoIndex: false, autoCreate: false });
    } catch { throw new OperatorError('Could not connect to the chosen database (details withheld)'); }
    let hello;
    try { hello = await mongoose.connection.db.admin().command({ hello: 1 }); } catch {
        await mongoose.disconnect();
        throw new OperatorError('hello failed on the chosen database');
    }
    const problems = [];
    if (mongoose.connection.db.databaseName !== dbName) problems.push('database');
    if (hello.isWritablePrimary !== true) problems.push('not-writable-primary');
    if (authority === 'remote' && (hello.setName !== 'rs0' || hello.me !== target.host || hello.primary !== target.host ||
        hello.hosts?.length !== 1 || hello.hosts[0] !== target.host || hello.arbiters?.length || hello.passives?.length)) problems.push('unexpected-rs0-topology');
    if (authority === 'local' && hello.setName !== undefined) problems.push('not-standalone');
    if (problems.length) {
        await mongoose.disconnect();
        throw new OperatorError(`Chosen database does not match --authority ${authority}: ${problems.join(', ')}`);
    }
    try {
        if (journalCollection) await assertJournalIndexes(journalCollection);
        if (walletCollection) await assertWalletIndex(walletCollection);
    } catch (error) { await mongoose.disconnect(); throw error; }
    return { ...target, setName: hello.setName ?? null };
}

// ---- Real compiled dependencies --------------------------------------------------------------------------

/**
 * Load the compiled dimabot modules from `dimabotDir` (its dist/ and node_modules/), e.g. inside a one-off
 * container from the exact deployed api image. The caller connects `mongoose` to the chosen database first
 * and provides the app environment (as the api has it, with DIMAFX_SERVICE_TOKEN set).
 */
export async function loadDimabotRuntime({ dimabotDir }) {
    process.env.DOMAIN_EVENTS_WAKEUPS_ENABLED = 'false';
    const dist = path.join(dimabotDir, 'dist');
    const fromDist = (file) => import(pathToFileURL(path.join(dist, file)).href);
    const require = createRequire(path.join(dimabotDir, 'package.json'));
    const fromPackage = async (name) => import(pathToFileURL(require.resolve(name)).href);
    const sdkRoot = path.dirname(require.resolve('@polar-sh/sdk/package.json'));
    // Before any model is compiled: no index builds or implicit collection creation (they are writes).
    const mongooseModule = await fromPackage('mongoose');
    const mongoose = mongooseModule.default || mongooseModule;
    mongoose.set('autoIndex', false);
    mongoose.set('autoCreate', false);
    const [{ DomainEventSchema }, { DOMAIN_EVENT_PRODUCERS, ingestDomainEvent }, { isDurableTwitchEventsubType }, { UserExtensionInventorySchema }, { dimafxRoute }, expressModule] = await Promise.all([
        fromDist('schemas/domain_event.schema.js'),
        fromDist('domain_events/domain_event_producers.js'),
        fromDist('domain_events/twitch_eventsub_events.js'),
        fromDist('schemas/user_extension_inventory.schema.js'),
        fromDist('server/routes/dimafx.route.js'),
        fromPackage('express')
    ]);
    // The app's models must live on this mongoose instance, or the checks below would test another connection.
    if (!Object.keys(mongoose.models).some((name) => /DimafxTransactionClaim/i.test(name))) throw new OperatorError('Compiled models are not on the loaded mongoose instance');
    const express = expressModule.default || expressModule;
    const importSchema = async (file, exportName) =>
        (await import(pathToFileURL(path.join(sdkRoot, 'dist/esm/models/components', `${file}.js`)).href))[exportName];
    return {
        mongoose,
        connect: (options) => connectChosenDatabase({ ...options, mongoose, journalCollection: DomainEventSchema.collection, walletCollection: UserExtensionInventorySchema.collection }),
        // Same mount and body parser as the API (server/server.ts mounts dimafxRoute at /extensions/dimafx after express.json()).
        dimafxApp: express().use(express.json()).use('/extensions/dimafx', dimafxRoute),
        deps: {
            twitch: { ingest: (input) => ingestDomainEvent(DOMAIN_EVENT_PRODUCERS.twitch, input), isDurableType: isDurableTwitchEventsubType },
            polar: { parse: createPolarParser({ importSchema }), ingest: (input) => ingestDomainEvent(DOMAIN_EVENT_PRODUCERS.polar, input) }
        }
    };
}
