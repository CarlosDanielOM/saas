import { httpTelemetry } from '../utils/observability/telemetry.js';
import { observabilityRoute } from './routes/observability.route.js';
import { widgetsRoute } from './routes/widgets.route.js';
import { chatSoundRoute } from './routes/chat-sound.route.js';
import { goalsRoute } from './routes/goals.route.js';
import { overlayStudioRoute } from './routes/overlay-studio.route.js';
import { assetLibraryRoute } from './routes/asset-library.route.js';
import { rouletteRoute } from './routes/roulette.route.js';
import express, { type Express, type Request, type Response } from "express";
import { growthRoute } from './routes/growth.route.js';
import cors from "cors";
import path from "path";
import { getDirname } from "../utils/pollyfills.js";
import { fileRoute } from "./routes/file.route.js";
import { mediaRoute } from './routes/media.route.js';
import { clipRoute } from "./routes/clip.route.js";
import { speechRoute } from "./routes/speech.route.js";
import { userRoute } from "./routes/user.route.js";
import { adminRoute } from "./routes/admin.route.js";
import { adminToolsRoute } from "./routes/admin-tools.route.js";
import { emailTestRoute } from "./routes/email-test.route.js";
import { emailAuthRoute } from "./routes/email-auth.route.js";
import { referralRoute } from "./routes/referral.route.js";
import { commandRoute } from "./routes/command.route.js";
import { eventsubRoute } from "./routes/eventsub.route.js";
import { bitsRulesRoute } from "./routes/bits-rules.route.js";
import { authRoute } from "./routes/auth.route.js";
import { aiPersonalityRoute } from "./routes/aiPersonality.route.js";
import { memoriesRoute } from "./routes/memories.route.js";
import { rewardRoute } from "./routes/reward.route.js";
import { triggerRoute } from "./routes/trigger.route.js";
import { overlayRoute } from "./routes/overlay.route.js";
import { siteRoute } from "./routes/site.route.js";
import { polarshWebhook } from "./routes/webhooks/polarsh.webhook.js";
import { billingRoute } from "./routes/billing.route.js";
import { dashboardRoute } from "./routes/dashboard.route.js";
import { adminNamedRouter } from './routes/admin_site/growth.route.js';
import { adminSiteRoute } from "./routes/admin_site.route.js";
import { analyticsRoute } from "./routes/analytics.route.js";
import { timerRoute } from "./routes/timer.route.js";
import { followDefenseRoute } from "./routes/follow_defense.route.js";
import { moderationRoute } from "./routes/moderation.route.js";
import { streamSummaryRoute } from "./routes/stream-summary.route.js";
import { clipRecommendationsRoute } from "./routes/clip-recommendations.route.js";
import { dimafxRoute } from "./routes/dimafx.route.js";
import { getSiteAnalyticsSnapshot } from "../utils/siteanalytics.js";
import { getReservedCommandsPayload } from "./services/command_defaults.service.js";
import { oauthRoute, oauthApiRoute, oauthMetadata } from './oauth/routes.js';
import { petRoute } from './routes/pet.route.js';
import { docsAssistantRoute } from './routes/docs-assistant.route.js';
import { siteAgentRoute } from './routes/site-agent.route.js';
import { mcpHostBoundary } from './mcp/mcp.route.js';

const __dirname = getDirname(import.meta.url);

export const server = async (): Promise<Express.Application> => {
    try {
        let app = express();
        // Do not advertise the framework in every response.
        app.disable('x-powered-by');
        app.use(httpTelemetry);
        // MCP host (mcp.domdimabot.com): its own router, ahead of every webhook, parser and CORS policy.
        app.use(mcpHostBoundary);

        // Setup webhooks first (raw body required for signature validation)
        app.use('/polar/webhook', polarshWebhook);

        app.use('/overlay-studio', express.json({ limit: '5mb' }));
        // Block commands send their block tree (up to ~10k characters of command text).
        app.use('/commands', express.json({ limit: '1mb' }));
        // Public docs assistant: own CORS allowlist and body limit, ahead of the global parsers/CORS.
        app.use('/docs-assistant', docsAssistantRoute);
        // Roulette prize imports send up to 10k prizes in one atomic request (state is capped at 4 MB).
        app.use('/roulettes', express.json({ limit: '4mb' }));
        // Trigger looks: a stored look is up to 256 kB (plus the envelope); look text previews send up to 100 templates.
        app.use(['/triggers/:channelID/:triggerID/look', '/triggers/:channelID/look/render'], express.json({ limit: '320kb' }));
        app.use('/growth', growthRoute);
        app.use(express.json());
        app.use(express.urlencoded({ extended: true }));
        // OAuth has its own origin policy; keep it ahead of legacy permissive CORS.
        app.use('/oauth', oauthRoute);
        app.use('/v1', oauthApiRoute);
        app.all('/.well-known/oauth-authorization-server', oauthMetadata);
        app.use(express.static(path.join(__dirname, 'routes', 'public')));
        app.use('/admin-site', adminNamedRouter);
        app.use(cors());
        app.use('/observability', observabilityRoute);

        // Setup file routes
        app.use('/video', fileRoute);

        // Setup media routes
        app.use('/media', mediaRoute);

        // Setup clip routes
        app.use('/clip', clipRoute);

        // Setup speech routes
        app.use('/speech', speechRoute);

        // Setup auth routes
        app.use('/auth', authRoute);

        // Setup user routes
        app.use('/users', userRoute);

        // Setup admin routes
        app.use('/admins', adminRoute);

        // Setup admin tools routes
        app.use('/admin', adminToolsRoute);

        // Setup email test routes (for development only)
        app.use('/email', emailTestRoute);

        // Public email auth redirect endpoint (used by activation emails)
        app.use('/email', emailAuthRoute);

        // Setup referral routes
        app.use('/referrals', referralRoute);

        // Setup command routes
        app.use('/commands', commandRoute);

        // Site agent (dimasite assistant): sessions, turns (SSE), approvals, change log.
        app.use('/agent', siteAgentRoute);

        // Setup eventsub routes
        app.use('/eventsubs', eventsubRoute);
        app.use('/bits-rules', bitsRulesRoute);

        // Setup aiPersonality routes
        app.use('/ai-personality', aiPersonalityRoute);
        app.use('/pets', petRoute);

        // Setup memories routes
        app.use('/memories', memoriesRoute);

        // Setup reward routes
        app.use('/rewards', rewardRoute);
        
        // Setup trigger routes
        app.use('/triggers', triggerRoute);

        // Setup public overlay routes
        app.use('/', overlayRoute);

        // Setup site routes
        app.use('/site', siteRoute);

        // Setup billing routes
        app.use('/billing', billingRoute);

        // Setup dashboard routes
        app.use('/dashboard', dashboardRoute);

        // Setup analytics routes
        app.use('/analytics', analyticsRoute);

        // Setup timers routes
        app.use('/timers', timerRoute);
        app.use('/roulettes', rouletteRoute);
        app.use('/widgets', widgetsRoute);
        app.use('/chat-sound', chatSoundRoute);
        app.use('/goals', goalsRoute);
        app.use('/overlay-studio', overlayStudioRoute);
        app.use('/asset-library', assetLibraryRoute);

        // Setup follow defense routes
        app.use('/follow-defense', followDefenseRoute);

        // Setup moderation pipeline routes
        app.use('/moderation', moderationRoute);

        // Setup stream summaries routes
        app.use('/stream-summaries', streamSummaryRoute);

        // Setup VOD clip recommendations routes
        app.use('/clip-recommendations', clipRecommendationsRoute);

        // Setup DimaFX extension routes
        app.use('/extensions/dimafx', dimafxRoute);

        // Setup internal admin site routes
        app.use('/admin-site', adminSiteRoute);

        //? Route imports

        //? Webhooks Endpoints
        
        app.get('/config/commands/reserved', (req, res) => {
            const language = typeof req.query.language === 'string' ? req.query.language : undefined;
            const data = getReservedCommandsPayload(language);
            
            res.status(200).json({
                error: false,
                message: 'Commands fetched successfully',
                status: 200,
                data: data
            });
        });

        app.get('/config/site/analytics', async (_req: Request, res: Response) => {
            try {
                const snapshot = await getSiteAnalyticsSnapshot();

                return res.status(200).json({
                    error: false,
                    message: 'Site analytics fetched successfully',
                    status: 200,
                    data: snapshot
                });
            } catch (error) {
                console.error('Error in GET /config/site/analytics:', {
                    error: error instanceof Error ? error.message : String(error),
                    stack: error instanceof Error ? error.stack : undefined,
                    timestamp: new Date().toISOString()
                });

                return res.status(500).json({
                    error: true,
                    message: 'Internal server error',
                    status: 500
                });
            }
        });

        app.get('/config/site/analytics/stream', async (_req: Request, res: Response) => {
            try {
                res.setHeader('Content-Type', 'text/event-stream');
                res.setHeader('Cache-Control', 'no-cache');
                res.setHeader('Connection', 'keep-alive');
                res.flushHeaders();

                const sendSnapshot = async (): Promise<void> => {
                    const snapshot = await getSiteAnalyticsSnapshot();
                    res.write(`data: ${JSON.stringify(snapshot)}\n\n`);
                };

                await sendSnapshot();

                const interval = setInterval(() => {
                    void sendSnapshot().catch((error) => {
                        console.error('Error sending SSE analytics snapshot:', {
                            error: error instanceof Error ? error.message : String(error),
                            timestamp: new Date().toISOString()
                        });
                    });
                }, 500);
                interval.unref?.();

                const heartbeat = setInterval(() => {
                    res.write(': keep-alive\n\n');
                }, 30000);
                heartbeat.unref?.();

                res.on('close', () => {
                    clearInterval(interval);
                    clearInterval(heartbeat);
                    res.end();
                });
            } catch (error) {
                console.error('Error in GET /config/site/analytics/stream:', {
                    error: error instanceof Error ? error.message : String(error),
                    stack: error instanceof Error ? error.stack : undefined,
                    timestamp: new Date().toISOString()
                });

                if (!res.headersSent) {
                    return res.status(500).json({
                        error: true,
                        message: 'Internal server error',
                        status: 500
                    });
                }

                res.end();
            }
        });

        return app;

    } catch (error) {
        console.error('Error on server:', error);
        process.exit(1);
    }
}
