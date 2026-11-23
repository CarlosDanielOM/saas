import { runWorker } from './worker_loop.js';

// Deletes chat logs older than each channel's retention (free 15, premium 45, pro 120 days) once a
// day at 00:00 UTC. Pauses, reviewed for this worker:
// - until the next 00:00 UTC: the work is future-due. The loop wakes at least every minute so its
//   health card stays current, and never earlier than midnight;
// - none between channels while a run is in progress: each channel is its own bounded pass
//   (yield only), and Polar is asked one channel at a time;
// - 60 s after a failed channel listing (Qdrant unreachable), then the listing is retried;
// - 60 s after Polar answers 429 (its rate limit) before the next channel.
// A run that did not finish (restart, crash) is started again when the worker starts, as long as
// today's run has not completed (Valkey `worker:chat-log-retention:last-completed`) and fewer than
// three runs were started today; a run is idempotent. If Valkey cannot be read, it waits for midnight.
// To run a whole pass by hand, start it with CHAT_LOG_RETENTION_RUN_ON_START=true (not `--once`, which
// stops after the first channel because each channel is one pass).
const ENABLED = process.env.CHAT_LOG_RETENTION_ENABLED !== 'false';
const RUN_ON_START = process.env.CHAT_LOG_RETENTION_RUN_ON_START === 'true';
const IDLE_WAKE_MS = 60_000;
const RETRY_MS = 60_000;
const COMPLETED_KEY = 'worker:chat-log-retention:last-completed';
const attemptsKey = (day: string) => `worker:chat-log-retention:attempts:${day}`;
const MAX_RUNS_PER_DAY = 3;

/** One JSON line per event, so `docker logs dima-cron | grep chat_log_retention` reads per channel. */
function log(level: 'info' | 'warn', message: string, fields: Record<string, unknown>): void {
    const line = JSON.stringify({ worker: 'chat_log_retention', level, message, ...fields, at: new Date().toISOString() });
    if (level === 'warn') console.warn(line); else console.log(line);
}

if (!ENABLED) {
    console.log(JSON.stringify({ worker: 'chat_log_retention', message: 'Chat log retention worker disabled', enabled: false }));
} else await runWorker({
    name: 'chat-log-retention', prefix: 'chat_log_retention', batchMetric: 'batch_channels',
    dryRun: JSON.stringify({ worker: 'chat_log_retention', schedule: 'daily at 00:00 UTC',
        retentionDays: { free: 15, premium: 45, pro: 120 }, runOnStart: RUN_ON_START }),
    // Per-channel failures are skipped inside the pass; a failed listing is retried after a minute.
    onFailure: 'retry',
    // One channel per pass: a count, one Polar lookup (15 s timeout) and one filtered delete.
    watchdogMs: 5 * 60_000,
    async setup() {
        const [{ getMongoDBConnection }, { getQdrantConnection }, { getDragonflyClient }, retention, { resolveChannelRetentionTier }] = await Promise.all([
            import('../utils/databases/mongodb.database.js'),
            import('../utils/databases/qdrant.database.js'),
            import('../utils/databases/dragonfly.database.js'),
            import('../utils/qdrant/functions/chat_logs/chat_log_retention.qdrant.js'),
            import('../utils/qdrant/functions/chat_logs/chat_log_retention_tier.js'),
        ]);
        await getMongoDBConnection('ChatLogRetentionWorker');
        const qdrant = await getQdrantConnection('ChatLogRetentionWorker');
        const cache = await getDragonflyClient('ChatLogRetentionWorker');

        // Catch up today's run when it has not completed (see the header).
        let catchUp = false;
        const startedUp = new Date();
        const today = retention.utcDay(startedUp);
        try {
            if (await cache.get(COMPLETED_KEY) !== today) catchUp = Number(await cache.get(attemptsKey(today)) || 0) < MAX_RUNS_PER_DAY;
        } catch (error) {
            log('warn', 'Run state unreadable; waiting for 00:00 UTC', { error: error instanceof Error ? error.name : 'unknown' });
        }
        let nextRunAt = RUN_ON_START || catchUp ? startedUp.getTime() : retention.nextUtcMidnight(startedUp).getTime();
        let run: { startedAt: Date; queue: string[]; channels: number; deleted: number; skipped: number } | null = null;
        let attemptRecordedFor = '';
        let rateLimited = false;
        log('info', 'Chat log retention worker ready', { nextRunAt: new Date(nextRunAt).toISOString() });

        return {
            async pass() {
                if (!run) {
                    if (Date.now() < nextRunAt) return { events: 0 };
                    const startedAt = new Date();
                    const day = retention.utcDay(startedAt);
                    // Counted before the listing, so a run that hangs there still uses up one of today's starts.
                    if (attemptRecordedFor !== day) {
                        attemptRecordedFor = day;
                        await cache.multi().incr(attemptsKey(day)).expire(attemptsKey(day), 2 * 86_400).exec()
                            .catch(() => log('warn', 'Could not record the run start; the restart limit is not enforced for it', { day }));
                    }
                    const { channels, truncated } = await retention.listChatLogChannels(qdrant);
                    if (truncated) log('warn', 'More channels than the facet page bound; the rest are not processed', { channels: channels.length });
                    run = { startedAt, queue: channels, channels: channels.length, deleted: 0, skipped: 0 };
                    log('info', 'Chat log retention run started', { channels: channels.length, startedAt: startedAt.toISOString() });
                }

                let events = 0, failed = false;
                rateLimited = false;
                const channelID = run.queue.shift();
                if (channelID) {
                    events = 1;
                    // Every channel of a run uses the run's start time, so cutoffs are consistent.
                    const outcome = await retention.processRetentionChannel(qdrant, channelID, run.startedAt, resolveChannelRetentionTier);
                    if (outcome.result) {
                        run.deleted += outcome.result.deleted;
                        log('info', 'Chat log retention applied', { channelID, tier: outcome.result.tier, cutoff: outcome.result.cutoff,
                            cutoffAt: new Date(outcome.result.cutoff * 1000).toISOString(), deleted: outcome.result.deleted });
                    } else {
                        failed = true;
                        rateLimited = Boolean(outcome.rateLimited);
                        run.skipped += 1;
                        log('warn', 'Chat log retention skipped channel', { channelID, reason: outcome.skipped });
                    }
                }

                if (run.queue.length === 0) {
                    log('info', 'Chat log retention run finished', { channels: run.channels, deleted: run.deleted, skipped: run.skipped,
                        durationMs: Date.now() - run.startedAt.getTime() });
                    nextRunAt = retention.nextUtcMidnight(run.startedAt).getTime();
                    // A run that skipped channels is not complete: a restart today runs it again (bounded per day).
                    if (run.skipped === 0) {
                        await cache.set(COMPLETED_KEY, retention.utcDay(run.startedAt), { EX: 8 * 86_400 })
                            .catch(() => log('warn', 'Could not record the completed run', {}));
                    }
                    run = null;
                }
                return { events, failed };
            },
            delayMs(outcome) {
                if (!outcome) return RETRY_MS;
                // Polar's rate limit: wait a minute before asking about the next channel.
                if (run && rateLimited) return RETRY_MS;
                if (run) return 0;
                return Math.max(0, Math.min(IDLE_WAKE_MS, nextRunAt - Date.now()));
            },
            health: async () => ({
                pending_channels: run ? run.queue.length : 0,
                next_run_in_seconds: run ? 0 : Math.max(0, Math.round((nextRunAt - Date.now()) / 1000)),
            }),
        };
    },
});
