import { formatTtsStatus } from '../../tts/tts_status.js';
import { queueDefaultTts } from '../../../utils/tts/queue_default_tts.util.js';
import { emoteNamesFromEventData } from '../../../utils/tts/normalize_tts_message.util.js';
import { registerFunction, type FunctionHandler } from '../evaluator.js';
import { trackTts } from '../../../utils/posthog_events.js';
import { resolveKokoroVoice } from '../../../utils/tts/kokoro_voices.util.js';

/**
 * Result from queueTts - includes both the output string and metadata for tracking
 */
interface QueueTtsResult {
    output: string;
    success: boolean;
    mode: 'speak' | 'clone';
    provider?: 'fish' | 'kokoro';
    errorMessage?: string;
}

/**
 * Resolve the user identity attached to TTS analytics. When the AST runs
 * without a triggering chatter (timers, nested command refs, server-side
 * renders), attribute the event to the channel instead of sending empty
 * user fields to PostHog.
 */
function resolveTrackingIdentity(ctx: Parameters<FunctionHandler>[1]): { userID: string; username: string } {
    return {
        userID: ctx.userId || ctx.broadcasterId,
        username: ctx.userDisplayName || ctx.userLogin || ctx.streamer?.name || ctx.broadcasterId
    };
}

function parseRawArgument(args: unknown[], fallback?: string): string {
    if (args.length > 0) {
        return args.map((arg) => String(arg)).join(' ').trim();
    }

    return String(fallback || '').trim();
}

function parseCloneArgument(args: unknown[], fallback?: string): { cloneName: string; message: string } {
    if (args.length > 1) {
        return {
            cloneName: String(args[0] || '').trim(),
            message: args.slice(1).map((arg) => String(arg)).join(' ').trim()
        };
    }

    const raw = String(fallback || '').trim();
    if (!raw) {
        return { cloneName: '', message: '' };
    }

    const [cloneName, ...messageParts] = raw.split(/\s+/).filter(Boolean);
    return {
        cloneName: String(cloneName || '').trim(),
        message: messageParts.join(' ').trim()
    };
}

/** Channel-point redemptions (custom and automatic rewards) carry the reward and when it was redeemed. */
function isRedemptionEvent(eventData: Record<string, unknown> | undefined): boolean {
    return !!eventData && typeof eventData.reward === 'object' && eventData.reward !== null && typeof eventData.redeemed_at === 'string';
}

async function queueTts(
    mode: 'default' | 'speak' | 'clone' | 'kokoro',
    message: string,
    ctx: Parameters<FunctionHandler>[1],
    cloneName?: string
): Promise<QueueTtsResult> {
    const result = await queueDefaultTts({
        channelID: ctx.broadcasterId,
        rawMessage: message,
        source: 'ast',
        redemption: isRedemptionEvent(ctx.eventData),
        preferredMode: mode,
        cloneName,
        userID: ctx.userId,
        userLogin: ctx.userLogin,
        userName: ctx.userDisplayName,
        userLevel: ctx.userLevel,
        emoteNames: emoteNamesFromEventData(ctx.eventData)
    });

    return {
        output: result.error ? result.message : '',
        success: !result.error,
        mode: mode === 'clone' ? 'clone' : 'speak',
        provider: mode === 'clone' ? 'fish' : mode === 'kokoro' ? 'kokoro' : undefined,
        errorMessage: result.error ? result.message : undefined
    };
}

/** Analytics for one spoken request: `ttsType` is the function name actually called (new or legacy). */
function track(ctx: Parameters<FunctionHandler>[1], ttsType: string, message: string, result: QueueTtsResult, provider?: QueueTtsResult['provider']): void {
    trackTts({
        channelID: ctx.broadcasterId,
        channelName: ctx.streamer?.name || ctx.broadcasterId,
        source: 'ast',
        ttsType,
        characters: message.length,
        message,
        status: result.success ? 'success' : 'error',
        mode: result.mode,
        provider: provider ?? result.provider,
        ...resolveTrackingIdentity(ctx),
        errorMessage: result.errorMessage,
    });
}

/** `$(tts message)`: the channel's default tier (Standard or AI Voices). */
const ttsSpeakHandler: FunctionHandler = async (args, ctx) => {
    const message = parseRawArgument(args, ctx.argument);
    if (!message) {
        return 'Usage: $(tts message)';
    }
    const result = await queueTts('default', message, ctx);
    track(ctx, 'tts', message, result);
    return result.output;
};

/** A leading Standard voice id (`af_heart`, `em_alex`, …) picks that voice; anything else is the message. */
function splitStandardVoice(args: unknown[], fallback?: string): { voice?: string; message: string } {
    const raw = parseRawArgument(args, fallback);
    const [first, ...rest] = raw.split(/\s+/);
    const voice = resolveKokoroVoice(first);
    return voice && rest.join(' ').trim() ? { voice, message: rest.join(' ').trim() } : { message: raw };
}

/**
 * `$(tts.standard [voice] message)`, and the legacy `$(tts.speak …)` / `$(tts.piper …)`: always the Standard
 * voice, the channel's female or male voice for the message language unless a Standard voice id comes first.
 */
function createStandardHandler(ttsType: 'tts.standard' | 'tts.speak' | 'tts.piper'): FunctionHandler {
    return async (args, ctx) => {
        // Only the new name takes a leading voice id; stored $(tts.speak …)/$(tts.piper …) text is read as written.
        const { voice, message } = ttsType === 'tts.standard' ? splitStandardVoice(args, ctx.argument) : { voice: undefined, message: parseRawArgument(args, ctx.argument) };
        if (!message) return `Usage: $(${ttsType} message)`;
        const result = voice ? await queueTts('kokoro', message, ctx, voice) : await queueTts('speak', message, ctx);
        track(ctx, ttsType, message, result, 'kokoro');
        return result.output;
    };
}

/** Until Quality launches at its own price, nothing is queued or charged and nothing falls back to Standard. */
const QUALITY_COMING_SOON = {
    en: 'Quality voices are coming soon.',
    es: 'Las voces de Calidad llegarán pronto.'
} as const;

const ttsQualityHandler: FunctionHandler = async (args, ctx) => {
    if (!parseRawArgument(args, ctx.argument)) return 'Usage: $(tts.quality message)';
    let language: 'en' | 'es' = 'es';
    try {
        const { getChannelTtsSettings } = await import('../../../schemas/channel_tts_settings.schema.js');
        language = (await getChannelTtsSettings(ctx.broadcasterId)).defaultLanguage;
    } catch {
        // The notice still answers; Spanish is the channel default.
    }
    return QUALITY_COMING_SOON[language];
};

/** `voice:<name>` first picks an AI voice (built-in name, saved favorite nickname or voice id). */
function splitAiVoice(args: unknown[], fallback?: string): { voice?: string; message: string } {
    const raw = parseRawArgument(args, fallback);
    // The parser may split `voice:gojo` around the colon; both spellings mean the same.
    const match = /^voice\s*:\s*(\S+)\s+([\s\S]+)$/i.exec(raw);
    return match ? { voice: match[1], message: match[2].trim() } : { message: raw };
}

/** `$(tts.ai [voice:name] message)`: always AI Voices, the channel's default AI voice unless `voice:` names one. */
const ttsAiHandler: FunctionHandler = async (args, ctx) => {
    const { voice, message } = splitAiVoice(args, ctx.argument);
    if (!message) {
        return 'Usage: $(tts.ai message)';
    }
    const result = await queueTts('clone', message, ctx, voice);
    track(ctx, 'tts.ai', message, result, 'fish');
    return result.output;
};

/** Legacy `$(tts.clone voice message)` / `$(tts.fish voice message)`: AI Voices with a required voice. */
function createCloneHandler(ttsType: 'tts.clone' | 'tts.fish'): FunctionHandler {
    return async (args, ctx) => {
        const { cloneName, message } = parseCloneArgument(args, ctx.argument);

        if (!cloneName || !message) {
            return `Usage: $(${ttsType} clone_name message)`;
        }

        const result = await queueTts('clone', message, ctx, cloneName);
        track(ctx, ttsType, message, result, 'fish');
        return result.output;
    };
}

const ttsCloneHandler = createCloneHandler('tts.clone');
const ttsFishHandler = createCloneHandler('tts.fish');

/** Legacy `$(tts.kokoro voice message)`: a required Standard voice id. */
const ttsKokoroHandler: FunctionHandler = async (args, ctx) => {
    const { cloneName: voice, message } = parseCloneArgument(args, ctx.argument);
    if (!voice || !message) return 'Usage: $(tts.kokoro voice_name text)';
    const result = await queueTts('kokoro', message, ctx, voice);
    track(ctx, 'tts.kokoro', message, result, 'kokoro');
    return result.output;
};

export function registerTtsFunctions(): void {
    for (const name of ['tts.status', 'tts.connected', 'tts.queue.length'] as const) {
        registerFunction(name, async (args, ctx) => {
            const failedValue = () => name === 'tts.connected' ? false : name === 'tts.queue.length' ? -1 : 'Error: Unable to read TTS status';
            if (args.length || ctx.platform !== 'twitch') return name === 'tts.status'
                ? (args.length ? `Usage: $(${name})` : 'Error: TTS status currently requires a Twitch channel') : failedValue();
            const { getTtsStatus } = await import('../../../functions/chats/control_tts.chat.js');
            const result = await getTtsStatus(ctx.broadcasterId);
            if (result.error) return name === 'tts.status' ? `Error: ${result.message}` : failedValue();
            return name === 'tts.connected' ? result.data.connected
                : name === 'tts.queue.length' ? result.data.queueLength : formatTtsStatus(result.data);
        }, {
            description: {
                'tts.status': 'Reports the channel speech overlay connection, playing/preparing/idle state and waiting TTS count. Includes Global Overlay Studio. Read-only.',
                'tts.connected': 'Returns a boolean: true when a speech overlay or TTS-enabled Studio source is connected. False when disconnected or lookup fails. Read-only.',
                'tts.queue.length': 'Returns the number of waiting TTS messages, including retained Studio deliveries, excluding current speech. Duplicate OBS sources count once. Returns -1 if lookup fails. Read-only.'
            }[name],
            syntax: name, category: 'tts', examples: [name], minUserLevel: 1,
            keywords: ['tts', 'status', 'connected', 'queue', 'estado', 'cola']
        });
    }
    for (const action of ['skip', 'clear', 'refresh'] as const) {
        const name = `tts.${action}`;
        const description = {
            skip: 'Stops the current TTS item and advances to the next waiting request.',
            clear: 'Stops current TTS playback and removes all waiting TTS requests.',
            refresh: 'Resets connected speech playback and reconnects overlay sockets, discarding interrupted speech while preserving waiting TTS requests. An offline OBS source must be reopened manually.'
        }[action];
        registerFunction(name, async (args, ctx) => {
            if (args.length) return `Usage: $(${name})`;
            if (ctx.platform !== 'twitch') return 'Error: TTS controls currently require a Twitch channel';
            const { controlTts } = await import('../../../functions/chats/control_tts.chat.js');
            const result = await controlTts(ctx.broadcasterId, action);
            return result.error ? `Error: ${result.message}` : '';
        }, {
            description, syntax: name, category: 'tts', examples: [name],
            minUserLevel: 7, destructive: true,
            keywords: ['tts', action, 'speech', 'queue', 'voz', 'cola']
        });
    }
    registerFunction('tts', ttsSpeakHandler, {
        description: "Speaks a message out loud with the channel's default voice tier (Standard or AI Voices, set on the Text to Speech page).",
        syntax: 'tts message',
        category: 'tts',
        examples: ['tts Hello chat!'],
        keywords: ['tts', 'speak', 'text to speech', 'hablar', 'voz', 'di esto']
    });
    registerFunction('tts.standard', createStandardHandler('tts.standard'), {
        description: "Speaks a message with the Standard voice: the channel's female or male voice for the message language. Put a Standard voice id first (af_heart, am_michael, ef_dora, em_alex, …) to use that voice. 1 credit per 15 characters, rounded up; keeps speaking when credits run out.",
        syntax: 'tts.standard [voice_id] message',
        category: 'tts',
        examples: ['tts.standard Hello chat!', 'tts.standard ef_dora ¡Hola chat!'],
        keywords: ['tts', 'standard', 'standard voice', 'female voice', 'male voice', 'voz estándar', 'voz femenina', 'voz masculina', 'hablar']
    });
    registerFunction('tts.quality', ttsQualityHandler, {
        description: 'Quality voices are coming soon. Until they launch this queues nothing, spends no credits and replies that Quality is coming soon.',
        syntax: 'tts.quality message',
        category: 'tts',
        examples: ['tts.quality Hello chat!'],
        keywords: ['tts', 'quality', 'calidad', 'coming soon', 'próximamente']
    });
    registerFunction('tts.ai', ttsAiHandler, {
        description: "Speaks a message with AI Voices (cloned voices) using the channel's default AI voice. Start with voice:<name> (a built-in voice such as gojo, a saved favorite nickname, or a voice ID) to pick another. 1.5 credits per character; uses the Standard voice when credits run out or the AI voice fails.",
        syntax: 'tts.ai [voice:name] message',
        category: 'tts',
        examples: ['tts.ai Hello chat!', 'tts.ai voice:gojo Welcome!'],
        keywords: ['tts', 'ai voices', 'ai voice', 'clone voice', 'voces ia', 'voz clonada', 'gojo', 'rias_gremory', 'carlos_bodoque', 'toji_fushiguro']
    });
    // Older names: they keep working for stored commands and are never suggested (`legacy` hides them
    // from the catalog, authoring docs and the block editor; name lookup still finds them).
    registerFunction('tts.speak', createStandardHandler('tts.speak'), {
        description: 'Older name of tts.standard.', syntax: 'tts.speak message', category: 'tts', examples: ['tts.speak Hello chat!'],
        keywords: ['tts'], aliasOf: 'tts.standard', legacy: true
    });
    registerFunction('tts.piper', createStandardHandler('tts.piper'), {
        description: 'Older name of tts.standard.', syntax: 'tts.piper message', category: 'tts', examples: ['tts.piper Hello chat!'],
        keywords: ['tts'], aliasOf: 'tts.standard', legacy: true
    });
    registerFunction('tts.kokoro', ttsKokoroHandler, {
        description: 'Older name of tts.standard with a required Standard voice id.', syntax: 'tts.kokoro voice_id message', category: 'tts',
        examples: ['tts.kokoro af_heart Hello chat!'], keywords: ['tts'], aliasOf: 'tts.standard', legacy: true
    });
    registerFunction('tts.clone', ttsCloneHandler, {
        description: 'Older name of tts.ai with a required voice name.', syntax: 'tts.clone voice_name message', category: 'tts',
        examples: ['tts.clone gojo Hello chat!'], keywords: ['tts'], aliasOf: 'tts.ai', legacy: true
    });
    registerFunction('tts.fish', ttsFishHandler, {
        description: 'Older name of tts.ai with a required voice name.', syntax: 'tts.fish voice_name message', category: 'tts',
        examples: ['tts.fish gojo Hello chat!'], keywords: ['tts'], aliasOf: 'tts.ai', legacy: true
    });
}
