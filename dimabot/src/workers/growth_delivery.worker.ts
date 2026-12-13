import { idleBackoff, runWorker } from './worker_loop.js';

await runWorker({
    name: 'growth-delivery', prefix: 'growth_delivery', batchMetric: 'batch_events',
    dryRun: 'Growth delivery: leased runtime events to the private growth engine',
    onFailure: 'retry', watchdogMs: 75_000,
    async setup() {
        const idle = idleBackoff();
        // Keep local and isolated installations with no growth configuration inert.
        if (!process.env.GROWTH_URL && !process.env.GROWTH_INGEST_KEY) {
            return { pass: async () => ({events: 0, failed: false}), delayMs: () => 60_000 };
        }
        if (process.env.GROWTH_URL !== 'http://dima-growth:3212' || !process.env.GROWTH_INGEST_KEY ||
            ['HMAC','ADMIN_READ','READ','BUSINESS','ERASE','PREFERENCES','PRODUCT','SIGNALS'].some(role => process.env['GROWTH_' + role + '_KEY'])) {
            throw new Error('invalid growth delivery credentials');
        }
        const { getMongoDBConnection } = await import('../utils/databases/mongodb.database.js');
        await getMongoDBConnection('growth-delivery');
        const { initializeQueues, drain } = await import('../utils/growth/delivery.js');
        const queue = await initializeQueues('runtime');
        return {
            async pass() {
                const r = await drain(queue, 'runtime');
                const failed = !!(r.halted || r.retried || r.rejected || r.exhausted);
                if (failed) console.warn('[growth] delivery pass', r);
                return { events: r.sent, failed };
            },
            delayMs: outcome => !outcome || (outcome.failed && !outcome.events) ? 5000 : idle(outcome.events > 0),
            async health() {
                const now = new Date();
                const due = {next_at: {$lte: now}, expires_at: {$gt: now}};
                const [backlog, dead, oldest] = await Promise.all([
                    queue.countDocuments(due), queue.countDocuments({dead: {$exists: true}}),
                    queue.findOne(due, {sort: {next_at: 1}, projection: {next_at: 1}}),
                ]);
                return { backlog, dead, oldest_due_ms: oldest ? +now - +oldest.next_at : null };
            },
        };
    },
});
