import { closeGrowth, startGrowth } from '../utils/growth/enrollment.js';
import { startTelemetry, instrumentFetch } from '../utils/observability/telemetry.js';
import dotenv from 'dotenv';
import path from 'path';

//? Imports after dotenv config
import { getDragonflyClient } from '../utils/databases/dragonfly.database.js';
import { getMongoDBConnection } from '../utils/databases/mongodb.database.js';
import { getQdrantConnection } from '../utils/databases/qdrant.database.js';
import { pubSubManager } from '../classes/pubsub_manager.class.js';
import { startKeywordCacheSubscription } from '../utils/keyword_cache.js';
import TwitchStreamers from '../classes/twitch_streamers.class.js';
import { twitchEventsub } from './eventsub.twitch.js';
import ChatHistory from '../classes/chat_history.js';
import { getPolarShClient } from '../utils/polarsh.js';
import { info } from '../utils/logger.js';
import { startBotRuntimeMetricsLoop } from '../utils/observability/bot_runtime_metrics.js';
import startSDKLogger from '../utils/opentelemetry_posthog.js';
import { startAstTimerScheduler } from '../utils/ast_timer_runtime.js';
import { ensureAstCatalogVectors } from '../utils/ai/ast_catalog/index.js';
import { keepRunningOnUnhandledRejection } from '../utils/process_guards.js';
//? TODO: Add other eventsub imports

const isDev = process.env.NODE_ENV !== 'production';

info({ env: process.env.NODE_ENV ?? 'No NODE_ENV found' }, { destination: 'console' });
if(isDev) {
    dotenv.config({ path: path.resolve(process.cwd(), '.env.local') });
    info({ message: 'Loaded .env.local' }, { destination: 'console' });
}

dotenv.config({ path: path.resolve(process.cwd(), '.env') });

startTelemetry();
instrumentFetch();

await getDragonflyClient('Bot');
await getMongoDBConnection('Bot');
await getQdrantConnection('Bot');
await getPolarShClient('Bot');
startSDKLogger('Bot').start();
startGrowth('bot');
if (process.env.GROWTH_URL) process.once('SIGTERM', () => {
    // Let independent shutdown listeners finish even when the growth queue is empty.
    void Promise.allSettled([closeGrowth(), new Promise(resolve => setTimeout(resolve, 1500))])
        .then(() => process.exit(0));
});
startBotRuntimeMetricsLoop();

// Initialize PubSub for clip queue
await pubSubManager.init();
await startKeywordCacheSubscription();

await TwitchStreamers.getTwitchAccountsFromDB();

await startAstTimerScheduler();

twitchEventsub();

// From here on a stray failed promise is logged instead of stopping the bot for every channel.
// (Startup above still exits on failure, so Docker restarts a bot that could not start.)
keepRunningOnUnhandledRejection('bot');

// Warm the AST command catalog vector index in the background (ast_docs).
// Never blocks boot; searches degrade to keyword matching until it is ready.
void ensureAstCatalogVectors();

//? TODO: Add refresh Tokens intervals
