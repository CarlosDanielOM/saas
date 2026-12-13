import { petUsage } from '../pets/usage.js';
import { overlayUsage } from '../overlays/live/growth.live.js';
import { closeGrowth, startGrowth } from '../utils/growth/enrollment.js';
import { startTelemetry, instrumentFetch } from '../utils/observability/telemetry.js';
import path from 'path';
import dotenv from 'dotenv';

const isDev = process.env.NODE_ENV !== 'production';

if (isDev) {
    dotenv.config({ path: path.resolve(process.cwd(), '.env.local') });
}

dotenv.config({ path: path.resolve(process.cwd(), '.env') });

//? Imports after dotenv config
import { getDragonflyClient } from '../utils/databases/dragonfly.database.js';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import { getQdrantConnection } from '../utils/databases/qdrant.database.js';
import { QdrantStartUp } from '../utils/qdrant/start_up.qdrant.js';
import TwitchStreamers from '../classes/twitch_streamers.class.js';
import { pubSubManager } from '../classes/pubsub_manager.class.js';
import { server } from './server.js';
import { websocket } from './websocket.js';
import { clipQueueHandler } from '../handlers/clip_queue.handler.js';
import { ttsQueueHandler } from '../handlers/tts_queue.handler.js';
import { TTS_SESSION_ENDED } from '../utils/speech.js';
import { getPolarShClient } from '../utils/polarsh.js';
import { info, error } from '../utils/logger.js';
import { reconcileLiveSessionsOnStartup, startStreamAnalyticsWorker } from '../utils/stream_analytics.js';
import { startSiteAnalytics, refreshSiteAnalyticsSnapshot } from '../utils/siteanalytics.js';
import { initializeOAuth } from './oauth/service.js';
import { startDesktopAiRuntime } from '../desktop_ai/service.js';
import { startSiteAgentRuntime } from '../site_agent/runner.js';
import { keepRunningOnUnhandledRejection } from '../utils/process_guards.js';

startTelemetry();
instrumentFetch();

await getDragonflyClient('Server');
await getMongoDBConnection('Server');
await initializeOAuth();
await getQdrantConnection('Server');
await getPolarShClient('Server');
// Initialize PubSub for clip queue
await pubSubManager.init();
//! Qdrant Start Up
await QdrantStartUp();

await TwitchStreamers.getTwitchAccountsFromDB();

try {
    await startSiteAnalytics();
} catch (startError) {
    // Site analytics init failed (e.g. persisted snapshot had a stale
    // schema, Helix call timed out, Mongo connection dropped). The
    // route handlers will still serve the empty-cache default (zeros)
    // and the API server continues to boot, but we want this loud so
    // it shows up in the structured log channel alongside every other
    // dimabot error and is alertable.
    await error(
        {
            function: 'server-bootstrap',
            step: 'site-analytics-init',
            impact: 'landing-page-stats-will-show-zeros-until-recovery',
            error: startError instanceof Error ? startError.message : String(startError)
        },
        { destination: 'both' }
    );

    // Best-effort recovery: try to populate at least the Mongo-derived
    // counts (registeredUsers, totalCommands, totalMessages) so the
    // landing page isn't completely zero. Live channels / viewer count
    // are skipped — they will populate on the next periodic refresh
    // tick once the workers are up.
    try {
        await refreshSiteAnalyticsSnapshot();
        await info(
            {
                function: 'server-bootstrap',
                step: 'site-analytics-recovery',
                message: 'Site analytics recovered via inline refresh after init failure'
            },
            { destination: 'both' }
        );
    } catch (recoveryError) {
        await error(
            {
                function: 'server-bootstrap',
                step: 'site-analytics-recovery',
                error: recoveryError instanceof Error ? recoveryError.message : String(recoveryError)
            },
            { destination: 'both' }
        );
    }
}

// Initialize clip queue handler
await clipQueueHandler.init();
await ttsQueueHandler.init();
await pubSubManager.subscribe(TTS_SESSION_ENDED, value => {
    if (typeof value?.channelID === 'string' && /^\d{1,30}$/.test(value.channelID) && typeof value.session === 'string' && value.session.length <= 64)
        void ttsQueueHandler.handleSessionEnded(value.channelID, value.session).catch(() => {});
});
try {
    await ttsQueueHandler.releaseStaleProcessingLocks();
} catch (lockError) {
    await error(
        {
            function: 'server-bootstrap',
            step: 'tts-processing-locks',
            error: lockError instanceof Error ? lockError.message : String(lockError)
        },
        { destination: 'both' }
    );
}

if (process.env.STREAM_ANALYTICS_INLINE === 'true') {
    await reconcileLiveSessionsOnStartup();
    startStreamAnalyticsWorker();
}

// Run startup cleanup for clip queue
// TODO: Reactivate startup cleanup when testing is complete
// await clipQueueHandler.startupCleanup();

startGrowth('api');
if (process.env.GROWTH_URL) process.once('SIGTERM', () => {
    // Close connected-time windows before taking the snapshot of pending writes.
    overlayUsage.endAll();
    petUsage.endAll();
    // Let independent shutdown listeners finish even when the growth queue is empty.
    void Promise.allSettled([closeGrowth(), new Promise(resolve => setTimeout(resolve, 1500))])
        .then(() => process.exit(0));
});
const app = await server();
const websocketServer = await websocket(app);
await startDesktopAiRuntime();
startSiteAgentRuntime();

if (websocketServer) {
    websocketServer.listen(3000, () => {
        info({ message: 'Server listening on port 3000' }, { destination: 'console' });
    });
    // From here on a stray failed promise (Express 4 does not catch a rejected async route) is logged
    // instead of stopping the API, its sockets and every overlay. Startup above still exits on failure.
    keepRunningOnUnhandledRejection('api');
} else {
    await error({ message: 'Failed to initialize websocket server' }, { destination: 'both' });
    process.exit(1);
}
