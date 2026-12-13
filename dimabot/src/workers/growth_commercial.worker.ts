import { runWorker, type PassOutcome, type WorkerRuntime } from './worker_loop.js';

// Projects the Polar billing journal and fresh AI credit receipts to the private
// growth engine's commercial reporting (POST /v1/commercial/events). Read only:
// no billing writes, no provider calls, no local payload outbox.
const OTHER_GROWTH_ROLES = ['INGEST', 'ADMIN_READ', 'READ', 'ERASE', 'PREFERENCES', 'PRODUCT', 'SIGNALS'];
const TOKEN = /^[\x21-\x7e]{32,512}$/;
const IDLE_MS = 10_000;
const HALT_MS = 300_000;
const MAX_BACKOFF_MS = 300_000;
const UNCONFIGURED_MS = 60_000;

type Outcome = PassOutcome & { more?: boolean; halted?: boolean };

await runWorker({
    name: 'growth-commercial', prefix: 'growth_commercial', batchMetric: 'batch_events',
    dryRun: 'Growth commercial: Polar billing journal and AI credit receipts to the private growth engine (read only)',
    onFailure: 'retry', watchdogMs: 90_000,
    async setup(stopping): Promise<WorkerRuntime<Outcome>> {
        const env = process.env;
        // Only the commercial role key turns this on; local and isolated installations stay inert.
        if (!env.GROWTH_BUSINESS_KEY) {
            return { pass: async () => ({ events: 0 }), delayMs: () => UNCONFIGURED_MS };
        }
        const url = env.GROWTH_URL, businessKey = env.GROWTH_BUSINESS_KEY, hmacKey = env.GROWTH_HMAC_KEY;
        if (url !== 'http://dima-growth:3212' || !TOKEN.test(businessKey) || !hmacKey || Buffer.byteLength(hmacKey, 'utf8') < 32
            || hmacKey === businessKey || OTHER_GROWTH_ROLES.some(role => env['GROWTH_' + role + '_KEY'])) {
            throw new Error('invalid growth commercial credentials');
        }
        // First-run cutoff: nothing that happened or was stored before the first start is sent.
        const startedAt = Date.now();
        const { getMongoDBConnection } = await import('../utils/databases/mongodb.database.js');
        await getMongoDBConnection('growth-commercial');
        const [{ createCommercialIds }, { createCommercialDelivery, createCommercialSync }, { openCommercialStore }] = await Promise.all([
            import('../utils/growth/commercial_events.js'),
            import('../utils/growth/commercial_sync.js'),
            import('../utils/growth/commercial_store.js'),
        ]);
        const db = await openCommercialStore();
        const sync = createCommercialSync({
            sources: db.sources, directory: db.directory, store: db.store, ids: createCommercialIds(hmacKey),
            deliver: createCommercialDelivery({ url, businessKey, timeoutMs: 5_000 }),
        }, {
            startedAt, stopping, budgetMs: 12000,
            // Codes, types and counts only: never refs, IDs or values.
            warn: (message, fields) => console.warn(`[growth] ${message}`, fields ?? {}),
        });
        // The cron producer's heartbeat (growthHealth): at most one write per minute.
        const { healthCounters } = await import('../utils/growth/health_counters.js');
        const counters = healthCounters();
        counters.identify('cron');
        return {
            async pass() {
                await counters.beat();
                // Scan time and resolved-through mark for health are written by sync.pass (store.scanned, throttled).
                const r = await sync.pass();
                return { events: r.sent + r.deduplicated, failed: r.failed, more: r.more, halted: r.halted };
            },
            delayMs(outcome) {
                if (!outcome) return 5_000;
                if (outcome.halted) return HALT_MS;
                if (outcome.failed) return Math.min(MAX_BACKOFF_MS, 5_000 * 2 ** Math.max(0, sync.consecutiveFailures() - 1));
                return outcome.more ? 0 : IDLE_MS;
            },
            async health() {
                const [h, backlog] = await Promise.all([db.health(), sync.backlog()]);
                return {
                    polar_backlog: backlog.polar ?? null, usage_backlog: backlog.usage ?? null,
                    accepted: h.accepted, rejected: h.rejected, unowned: h.unowned, vetoed: h.vetoed, invalid: h.invalid,
                    failures: h.failures, halted: h.halted, seen_rows: sync.seenSize(),
                };
            },
        };
    },
});
