import TwitchStreamers from '../../../classes/twitch_streamers.class.js';
import { formatBadges, type IBadge } from '../../badges.js';
import { getDragonflyClient } from '../../databases/dragonfly.database.js';
import { isAiCreditsExhausted } from '../../billing.js';
import { ingestPolarSHEvent, providerReportedCostUsd } from '../../polarsh.js';
import { readBrandBannerEligible } from '../../brand_banner_discount.js';
import { usageActorFromChatTags } from '../../ai_usage_event.js';
import { constructChatSystemMessages } from '../prompts.ai.js';
import { MODELS, TOKEN_LIMITS, selectChatModel } from '../constants.js';
import { createFetchWithRetry } from '../fetch.utils.js';
import { extractOpenRouterError, getChannelPersonality, LAST_RESPONSE_DEBUG_TTL_SECONDS, type ExtractedError } from './ai.js';
import { error, debug } from '../../logger.js';
import { randomUUID } from 'node:crypto';

const OPENROUTER_TIMEOUT = 30000;
const fetchWithRetry = createFetchWithRetry({ timeout: OPENROUTER_TIMEOUT, retries: 3 });

// ============================================================================
// INTERFACES
// ============================================================================

interface IStreamerData {
    name?: string;
    plan_tier?: 'free' | 'premium' | 'pro';
    polar_sh_customer_id?: string;
    [key: string]: any;
}

interface IUsageData {
    prompt_tokens: number;
    completion_tokens: number;
    total_tokens: number;
    cost_details?: {
        upstream_inference_prompt_cost?: number;
        upstream_inference_completions_cost?: number;
    };
}

interface IChatHistoryMessage {
    timestamp: number;
    badges?: string;
    username: string;
    message: string;
}

interface IToolContext {
    name: string;
    context: any;
}

interface IAIResponse {
    error?: boolean;
    message?: string;
    status?: number;
    type?: string;
    content?: string;
}

interface IOpenRouterResponse {
    choices?: Array<{
        message?: {
            content?: string;
        };
    }>;
    usage?: IUsageData;
    error?: boolean;
    message?: string;
    status?: number;
}

type IAPIOption = Record<string, any>;

interface IChatMessageTags {
    badges: IBadge[];
    chatter_user_name?: string;
    chatter_user_login?: string;
    [key: string]: any;
}

export { MODELS, TOKEN_LIMITS };

// ============================================================================
// HELPER FUNCTIONS
// ============================================================================

function getTokenLimit(model: string): number {
    return TOKEN_LIMITS[model as keyof typeof TOKEN_LIMITS] || TOKEN_LIMITS.default;
}

function generateTimeLeftToNextMonthInSeconds(): number {
    const now = new Date();
    const dayOfMonth = now.getDate();
    const timeLeft = 30 - dayOfMonth;

    const timeLeftInSeconds = timeLeft * 24 * 3600 -
        now.getHours() * 3600 -
        now.getMinutes() * 60 -
        now.getSeconds() -
        now.getMilliseconds();

    return Math.max(timeLeftInSeconds, 3600); // Minimum 1 hour
}

// ============================================================================
// MAIN CHAT HANDLER
// ============================================================================

export async function AiResponse(
    channelID: string,
    message: string,
    model: string | null = null,
    context: IChatHistoryMessage[] = [],
    tags: IChatMessageTags | null = null,
    options: IAPIOption[] = [],
    toolContext: IToolContext[] = []
): Promise<string | IAIResponse> {
    const usageRequestId = randomUUID();
    const cacheClient = await getDragonflyClient('Messages');
    // The logo banner discount is decided once, when the turn starts (never rejects; false on any error).
    const brandBanner = readBrandBannerEligible(channelID, cacheClient);

    // Get streamer and personality data
    const streamer = await TwitchStreamers.getTwitchAccountById(channelID);
    const effectivePersonality = await getChannelPersonality(channelID);

    if (effectivePersonality.enabled === false) {
        return {
            error: true,
            message: 'AI chat responses are disabled for this channel'
        };
    }

    // Check if user has exhausted AI credits
    const isExhausted = await isAiCreditsExhausted(channelID, cacheClient);

    // Select model based on streamer tier
    const selectedModel = isExhausted ? selectChatModel(streamer, true) : (model || selectChatModel(streamer));
    const maxTokens = getTokenLimit(selectedModel);

    // Build user context from EventSub message structure
    const { formattedBadges } = await formatBadges({ badges: tags?.badges || [] });
    const userContext = {
        username: tags?.username || tags?.chatter_user_name || tags?.chatter_user_login || 'Anonymous',
        badges: formattedBadges
    };

    // Build chat history context
    const chatHistory = context.map(msg => ({
        timestamp: msg.timestamp,
        badges: msg.badges || '',
        username: msg.username,
        message: msg.message
    }));

    // Use shared utility to construct messages
    const messages = constructChatSystemMessages(
        streamer,
        effectivePersonality,
        userContext,
        message,
        chatHistory,
        toolContext,
        undefined,
        null,
        null,
        { toolsEnabled: false }
    );

    // API headers
    const headers = {
        'Content-Type': 'application/json',
        'Authorization': `Bearer ${process.env.OPENROUTER_API_KEY}`,
        'HTTP-Referer': 'https://domdimabot.com',
        'X-Title': 'DomDimaBot',
        'X-Description': 'DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.'
    };

    // Build request body
    const body: any = {
        model: selectedModel,
        messages: messages,
        max_tokens: maxTokens,
        user: `${channelID}`,
        usage: {
            include: true
        }
    };

    // Apply additional options
    for (const option of options) {
        if (typeof option === 'object') {
            for (const [key, value] of Object.entries(option)) {
                body[key] = value;
            }
        }
    }

    try {
        const response = await fetchWithRetry('https://openrouter.ai/api/v1/chat/completions', {
            method: 'POST',
            headers: headers as Record<string, string>,
            body: JSON.stringify(body)
        });

        // Check for HTTP errors before parsing JSON
        if (!response.ok) {
            const errorText = await response.text();
            await error({
                function: 'AiMessage',
                error: 'OpenRouter HTTP error',
                status: response.status,
                statusText: response.statusText,
                errorBody: errorText,
                model: selectedModel,
                channelId: channelID
            }, { channelId: channelID, destination: 'both' });

            return {
                error: true,
                message: `OpenRouter API error: ${response.status} ${response.statusText}`,
                status: response.status,
                type: 'http_error'
            };
        }

        const data: IOpenRouterResponse = await response.json();

        // Handle API errors
        if (data.error) {
            const extractedError = extractOpenRouterError(data);
            await error({
                function: 'AiMessage',
                error: 'OpenRouter API error',
                openRouterResponse: data,
                extractedError,
                model: selectedModel,
                channelId: channelID
            }, { channelId: channelID, destination: 'both' });

            return {
                error: true,
                message: extractedError.message || 'API error occurred',
                status: extractedError.status || data.status,
                type: extractedError.type || extractedError.code || 'api_error'
            };
        }

        const messageData = data.choices?.[0]?.message;
        const usageData = data.usage;

        // Store last response for debugging
        if (channelID) {
            // Debug copy only; it expires (see LAST_RESPONSE_DEBUG_TTL_SECONDS).
            await cacheClient.set(`${channelID}:chatbot:response:last`, JSON.stringify({
                messageData,
                usageData,
                model: selectedModel,
                timestamp: new Date().toISOString()
            }), { EX: LAST_RESPONSE_DEBUG_TTL_SECONDS });
        }

        // Track usage statistics
        if (usageData && channelID) {
            try {
                await cacheClient.hIncrBy(`${channelID}:chatbot:usage`, 'total_tokens', usageData.total_tokens || 0);
                await cacheClient.hIncrBy(`${channelID}:chatbot:usage`, 'prompt_tokens', usageData.prompt_tokens || 0);
                await cacheClient.hIncrBy(`${channelID}:chatbot:usage`, 'completion_tokens', usageData.completion_tokens || 0);
                await cacheClient.expire(`${channelID}:chatbot:usage`, generateTimeLeftToNextMonthInSeconds());
            } catch (cacheError) {
                await error({ function: 'AiMessage', error: 'Cache error tracking AI usage', err: cacheError instanceof Error ? cacheError.message : String(cacheError) }, { channelId: channelID, destination: 'both' });
            }
        }

        const actualCost = (usageData?.cost_details?.upstream_inference_prompt_cost || 0) +
                         (usageData?.cost_details?.upstream_inference_completions_cost || 0);

        if ((streamer as any)?.polar_sh_customer_id) {
            void brandBanner.then((eligible) => ingestPolarSHEvent({
                customerId: (streamer as any).polar_sh_customer_id,
                channelID,
                cost: actualCost,
                reason: 'messages',
                llm: {
                    model: selectedModel,
                    usage: usageData as any
                },
                mode: 'batch',
                discount: { mode: 'apply', eligible },
                usage: {
                    requestId: usageRequestId,
                    source: 'chat',
                    provider: 'openrouter',
                    resourceType: 'llm_generation',
                    receipt: { actor: usageActorFromChatTags(tags), costUsd: providerReportedCostUsd(usageData) }
                }
            }));
        }

        return messageData?.content || '';

    } catch (fetchError) {
        await error({ function: 'AiMessage', error: 'OpenRouter fetch error', err: fetchError instanceof Error ? fetchError.message : String(fetchError) }, { channelId: channelID, destination: 'both' });
        return {
            error: true,
            message: 'Connection error',
            status: 500,
            type: 'fetch_error'
        };
    }
}
