import { getChannelTtsSettings, type ChannelTtsSettingsData } from '../../../../schemas/channel_tts_settings.schema.js';
import { getFishVoiceFavorites } from '../../../../schemas/channel_fish_voice_favorites.schema.js';
import { updateChannelTtsSettingsIfUnchanged } from '../../../../server/services/tts_settings.service.js';
import { FISH_VOICES } from '../../../../server/services/tts/fish_tts.service.js';
import { KOKORO_VOICES, normalizeTtsProvider, resolveKokoroVoice } from '../../../../utils/tts/kokoro_voices.util.js';
import { QUALITY_VOICES, resolveQualityVoice } from '../../../../utils/tts/minimax_voices.util.js';
import { EXPRESSIVE_TTS_TAGS } from '../../../../utils/tts/expressive_tts_tags.util.js';
import { ToolInputError, type AgentTool, type ChangeProposal, type ToolContext } from '../../../types.js';
import { asObject, bool, int, oneOf, str } from '../../util.js';
import { assertUnchanged, changedPaths, channelName, conflict, display, pickPaths, requireSomething, routeMessage, tr, type FieldLabel } from './common.js';
import { MCP_APPLIES } from '../../mcp_text.js';

/** Text to Speech settings (Modules → Text to Speech). Route: PUT /speech/settings/:channelID (`tts:manage`). */

export const TTS_PERMISSIONS = ['tts:manage'] as const;

const LABELS: Record<string, FieldLabel> = {
    enabled: { en: 'Channel TTS on', es: 'TTS del canal activado' },
    provider: { en: 'Voice tier', es: 'Nivel de voz' },
    defaultLanguage: { en: 'Default language', es: 'Idioma predeterminado' },
    'voices.gender': { en: 'Standard voice', es: 'Voz estándar' },
    'voices.override': { en: 'Other Standard voice', es: 'Otra voz estándar' },
    'voices.qualityGender': { en: 'Quality voice', es: 'Voz de calidad' },
    'voices.qualityOverride': { en: 'Other Quality voice', es: 'Otra voz de calidad' },
    'voices.cloneDefault': { en: 'AI voice', es: 'Voz IA' },
    'filters.skipEmotes': { en: 'Skip emotes', es: 'Omitir emotes' },
    'filters.stripLinks': { en: 'Links become [link]', es: 'Los enlaces se leen como [link]' },
    'filters.normalizeWhitespace': { en: 'Tidy extra spaces', es: 'Quitar espacios de más' },
    'filters.maxLength': { en: 'Maximum characters per message', es: 'Máximo de caracteres por mensaje' },
    'queue.maxItems': { en: 'Maximum messages waiting', es: 'Máximo de mensajes en espera' },
    'playback.allOutputs': { en: 'Play on every open TTS link', es: 'Sonar en todas las URL de voz abiertas' }
};
const tagLabel = (path: string): FieldLabel | undefined => path.startsWith('filters.expressiveTags.')
    ? { en: `Voice tag [${path.slice(23)}]`, es: `Etiqueta de voz [${path.slice(23)}]` } : undefined;
const labelsFor = (paths: string[]): Record<string, FieldLabel> => Object.fromEntries(paths.map((path) => [path, LABELS[path] ?? tagLabel(path) ?? { en: path, es: path }]));

export interface TtsInput {
    enabled?: boolean;
    /** Internal provider id: `kokoro` = Standard, `minimax` = Quality, `fish` = AI Voices. */
    provider?: 'kokoro' | 'minimax' | 'fish';
    defaultLanguage?: 'en' | 'es';
    voiceGender?: 'female' | 'male';
    /** A Standard voice id, or null to use the female / male voice again. */
    otherVoice?: string | null;
    qualityGender?: 'female' | 'male';
    /** A Quality voice id, or null to use the female / male Quality voice again. */
    qualityOtherVoice?: string | null;
    fishVoice?: string;
    skipEmotes?: boolean;
    stripLinks?: boolean;
    normalizeWhitespace?: boolean;
    maxLength?: number;
    maxQueue?: number;
    playEverywhere?: boolean;
    voiceTagsOn?: string[];
    voiceTagsOff?: string[];
}

function tagList(input: Record<string, unknown>, key: string): string[] | undefined {
    const value = input[key];
    if (value === undefined || value === null) return undefined;
    if (!Array.isArray(value) || value.some((tag) => typeof tag !== 'string' || !(EXPRESSIVE_TTS_TAGS as readonly string[]).includes(tag.trim().toLowerCase()))) {
        throw new ToolInputError(`${key} must list AI voice tags such as whisper, laugh, excited (see get_settings area "tts")`);
    }
    return [...new Set((value as string[]).map((tag) => tag.trim().toLowerCase()))];
}

/** Approval-card values in the words the page uses: tier names, never the engines behind them. */
function readable(values: Record<string, unknown>, lang: 'en' | 'es'): Record<string, unknown> {
    const out = { ...values };
    if ('provider' in out) {
        out.provider = out.provider === 'fish'
            ? tr(lang, 'AI Voices', 'Voces IA')
            : out.provider === 'minimax'
                ? tr(lang, 'Quality', 'Calidad')
                : tr(lang, 'Standard', 'Estándar');
    }
    if ('voices.gender' in out) out['voices.gender'] = out['voices.gender'] === 'female' ? tr(lang, 'Female', 'Femenina') : tr(lang, 'Male', 'Masculina');
    if ('voices.override' in out && !out['voices.override']) out['voices.override'] = tr(lang, 'None (female/male voice)', 'Ninguna (voz femenina/masculina)');
    if ('voices.qualityGender' in out) out['voices.qualityGender'] = out['voices.qualityGender'] === 'female' ? tr(lang, 'Female', 'Femenina') : tr(lang, 'Male', 'Masculina');
    if ('voices.qualityOverride' in out && !out['voices.qualityOverride']) out['voices.qualityOverride'] = tr(lang, 'None (female/male voice)', 'Ninguna (voz femenina/masculina)');
    return out;
}

/** Resolves a Fish voice like the page does: built-in key, saved favorite (nickname or name), or a Fish voice ID. */
export async function resolveFishChoice(channelId: string, value: string): Promise<{ value: string; label: string } | null> {
    const requested = value.trim();
    const key = requested.toLowerCase().replaceAll(' ', '_');
    if (Object.hasOwn(FISH_VOICES, key)) return { value: key, label: key };
    const favorites = await getFishVoiceFavorites(channelId);
    const favorite = favorites.find((item) => item.alias.toLowerCase() === requested.toLowerCase())
        ?? favorites.find((item) => item.name.trim().toLowerCase() === requested.toLowerCase())
        ?? favorites.find((item) => item.id.toLowerCase() === requested.toLowerCase());
    if (favorite) return { value: favorite.id, label: favorite.alias || favorite.name };
    return /^[a-f\d]{32}$/i.test(requested) ? { value: requested.toLowerCase(), label: requested.toLowerCase() } : null;
}

async function loadCurrent(ctx: Pick<ToolContext, 'channelId'>): Promise<{ name: string; current: ChannelTtsSettingsData }> {
    const name = await channelName(ctx.channelId);
    return { name, current: await getChannelTtsSettings(ctx.channelId, name) };
}

/**
 * Compare-and-set write: changes only `values` (path → value), and only while every `expected` path
 * still has its value (checked inside the database write, so an edit in between wins and nothing is written).
 */
async function write(ctx: Pick<ToolContext, 'channelId' | 'lang'>, expected: Record<string, unknown>, values: Record<string, unknown>): Promise<ChannelTtsSettingsData> {
    const name = await channelName(ctx.channelId);
    const saved = await updateChannelTtsSettingsIfUnchanged(ctx.channelId, name, expected, values);
    if (saved.ok) return saved.settings;
    if ('conflict' in saved) {
        assertUnchanged(saved.current, expected, ctx.lang, tr(ctx.lang, 'The TTS settings', 'La configuración de TTS'), labelsFor(Object.keys(expected)));
        conflict(ctx.lang, 'The TTS settings changed while saving. Nothing was changed; ask again for a fresh proposal.',
            'La configuración de TTS cambió mientras se guardaba. No se cambió nada; vuelve a pedirlo para preparar uno nuevo.');
    }
    throw new Error(routeMessage(saved.body, 'Could not save the TTS settings'));
}

export const updateTtsSettings: AgentTool<TtsInput> = {
    name: 'update_tts_settings',
    kind: 'write',
    permissions: TTS_PERMISSIONS,
    description: [
        'Change Text to Speech settings (Modules → Text to Speech). TTS reads chat messages aloud on stream through the Speech URL browser source in OBS (`!s` command, `$(tts ...)` functions, rewards).',
        'Fields: enabled (channel TTS on/off; off refuses new speech); engine = default voice tier: "standard" (the Standard voice: female or male in English or Spanish, 1 credit per 15 characters, keeps speaking when credits run out), "quality" (Quality: more natural voices powered by MiniMax, 1 credit per 5 characters, models may change to offer the best quality at this price, uses the Standard voice when credits run out or it fails) or "ai_voices" (AI Voices: cloned voices, the only tier that reads voice tags, 1.5 credits per character, uses the Standard voice when credits run out or it fails);',
        `defaultLanguage (en/es); voiceGender ("female" or "male": the Standard voice for both languages); otherVoice (another Standard voice id that replaces the female/male voice, e.g. em_santa or bf_emma, or "none" to go back to female/male; ids: ${KOKORO_VOICES.join(', ')}); qualityGender ("female" or "male": the Quality voice for both languages); qualityOtherVoice (another Quality voice id, or "none"); aiVoice (the default AI voice: built-in gojo, rias_gremory, toji_fushiguro, carlos_bodoque, a saved favorite nickname, or a 32-character voice ID; it does not switch the tier, set engine "ai_voices" too);`,
        'skipEmotes (remove emote names), stripLinks (links become [link]), normalizeWhitespace (collapse spaces), maxLength (30–500 characters, longer messages are cut), maxQueue (1–20 messages waiting, counting the one playing);',
        'playEverywhere (off, the default: each message plays on one open Speech URL that can play it and moves to another copy if that one fails; on: every open copy plays every message at once, e.g. OBS plus a second PC);',
        'voiceTagsOn / voiceTagsOff (AI voice tags like whisper, laugh, excited that viewers may use or not).',
        'Only send fields that change. The user approves before anything is saved; it can be undone. The Speech URL is never shown here: tell the user to copy it from the TTS page. Name the tiers Standard and AI Voices, never their technical names.'
    ].join(' '),
    mcpDescription: [
        'Change Text to Speech settings (Modules → Text to Speech). TTS reads chat messages aloud on stream through the Speech URL browser source in OBS (the !s command, TTS functions in commands, rewards).',
        'Fields: enabled (through MCP only false, to turn channel TTS off; turning it on lets every stored TTS use speak again, so that is done on the website); engine = default voice tier: "standard" (the Standard voice: female or male in English or Spanish, 1 credit per 15 characters, keeps speaking when credits run out), "quality" (Quality: more natural voices powered by MiniMax, 1 credit per 5 characters, models may change to offer the best quality at this price, uses the Standard voice when credits run out or it fails) or "ai_voices" (AI Voices: cloned voices, the only tier that reads voice tags, 1.5 credits per character, uses the Standard voice when credits run out or it fails);',
        `defaultLanguage (en/es); voiceGender ("female" or "male": the Standard voice for both languages); otherVoice (another Standard voice id that replaces the female/male voice, e.g. em_santa or bf_emma, or "none" to go back to female/male; ids: ${KOKORO_VOICES.join(', ')}); qualityGender ("female" or "male": the Quality voice for both languages); qualityOtherVoice (another Quality voice id, or "none"); aiVoice (the default AI voice: built-in gojo, rias_gremory, toji_fushiguro, carlos_bodoque, a saved favorite nickname, or a 32-character voice ID; it does not switch the tier, set engine "ai_voices" too);`,
        'skipEmotes (remove emote names), stripLinks (links become [link]), normalizeWhitespace (collapse spaces), maxLength (30–500 characters, longer messages are cut), maxQueue (1–20 messages waiting, counting the one playing);',
        'playEverywhere (off, the default: each message plays on one open Speech URL that can play it and moves to another copy if that one fails; on: every open copy plays every message at once, e.g. OBS plus a second PC);',
        'voiceTagsOn / voiceTagsOff (AI voice tags like whisper, laugh, excited that viewers may use or not).',
        'Only send fields that change. The Speech URL is never shown here: tell the user to copy it from the TTS page. Name the tiers Standard and AI Voices, never their technical names.', MCP_APPLIES
    ].join(' '),
    mcpAnnotations: { destructive: true, idempotent: true, openWorld: false },
    parameters: {
        type: 'object',
        additionalProperties: false,
        properties: {
            enabled: { type: 'boolean' },
            engine: { type: 'string', enum: ['standard', 'quality', 'ai_voices'] },
            defaultLanguage: { type: 'string', enum: ['en', 'es'] },
            voiceGender: { type: 'string', enum: ['female', 'male'] },
            otherVoice: { type: 'string', enum: ['none', ...KOKORO_VOICES] },
            qualityGender: { type: 'string', enum: ['female', 'male'] },
            qualityOtherVoice: { type: 'string', enum: ['none', ...QUALITY_VOICES] },
            aiVoice: { type: 'string', maxLength: 100 },
            skipEmotes: { type: 'boolean' },
            stripLinks: { type: 'boolean' },
            normalizeWhitespace: { type: 'boolean' },
            maxLength: { type: 'integer', minimum: 30, maximum: 500 },
            maxQueue: { type: 'integer', minimum: 1, maximum: 20 },
            playEverywhere: { type: 'boolean' },
            voiceTagsOn: { type: 'array', items: { type: 'string' }, maxItems: 100 },
            voiceTagsOff: { type: 'array', items: { type: 'string' }, maxItems: 100 }
        }
    },
    label: (_input, lang) => tr(lang, 'Preparing TTS changes…', 'Preparando cambios de TTS…'),
    validate(raw) {
        const input = asObject(raw);
        // `kokoroVoice`, `fishVoice` and `provider` (piper/kokoro/minimax/fish) are the older input names; still accepted.
        const other = str(input, 'otherVoice', { max: 40 }) ?? str(input, 'kokoroVoice', { max: 40 });
        if (other !== undefined && other.toLowerCase() !== 'none' && !resolveKokoroVoice(other)) throw new ToolInputError('otherVoice is not a Standard voice id');
        const qualityOther = str(input, 'qualityOtherVoice', { max: 80 });
        if (qualityOther !== undefined && qualityOther.toLowerCase() !== 'none' && !resolveQualityVoice(qualityOther)) throw new ToolInputError('qualityOtherVoice is not a Quality voice id');
        const engine = oneOf(input, 'engine', ['standard', 'quality', 'ai_voices'] as const);
        const legacyProvider = input.provider === undefined ? undefined : normalizeTtsProvider(input.provider);
        if (input.provider !== undefined && !legacyProvider) throw new ToolInputError('engine must be "standard", "quality" or "ai_voices"');
        const value: TtsInput = {
            enabled: bool(input, 'enabled'),
            provider: engine === 'standard' ? 'kokoro' : engine === 'quality' ? 'minimax' : engine === 'ai_voices' ? 'fish' : legacyProvider ?? undefined,
            defaultLanguage: oneOf(input, 'defaultLanguage', ['en', 'es'] as const),
            voiceGender: oneOf(input, 'voiceGender', ['female', 'male'] as const),
            otherVoice: other === undefined ? undefined : other.toLowerCase() === 'none' ? null : resolveKokoroVoice(other)!,
            qualityGender: oneOf(input, 'qualityGender', ['female', 'male'] as const),
            qualityOtherVoice: qualityOther === undefined ? undefined : qualityOther.toLowerCase() === 'none' ? null : resolveQualityVoice(qualityOther)!,
            fishVoice: str(input, 'aiVoice', { max: 100 }) ?? str(input, 'fishVoice', { max: 100 }),
            skipEmotes: bool(input, 'skipEmotes'),
            stripLinks: bool(input, 'stripLinks'),
            normalizeWhitespace: bool(input, 'normalizeWhitespace'),
            maxLength: int(input, 'maxLength', { min: 30, max: 500 }),
            maxQueue: int(input, 'maxQueue', { min: 1, max: 20 }),
            playEverywhere: bool(input, 'playEverywhere'),
            voiceTagsOn: tagList(input, 'voiceTagsOn'),
            voiceTagsOff: tagList(input, 'voiceTagsOff')
        };
        if (value.voiceTagsOn?.some((tag) => value.voiceTagsOff?.includes(tag))) throw new ToolInputError('A voice tag cannot be both on and off');
        requireSomething(value, 'TTS setting');
        return value;
    },
    async run(input, ctx) {
        const { current } = await loadCurrent(ctx);
        const wanted: Record<string, unknown> = {};
        if (input.enabled !== undefined) wanted.enabled = input.enabled;
        if (input.provider !== undefined) wanted.provider = input.provider;
        if (input.defaultLanguage !== undefined) wanted.defaultLanguage = input.defaultLanguage;
        if (input.voiceGender !== undefined) wanted['voices.gender'] = input.voiceGender;
        if (input.otherVoice !== undefined) wanted['voices.override'] = input.otherVoice;
        if (input.qualityGender !== undefined) wanted['voices.qualityGender'] = input.qualityGender;
        if (input.qualityOtherVoice !== undefined) wanted['voices.qualityOverride'] = input.qualityOtherVoice;
        let fishLabel: string | null = null;
        if (input.fishVoice !== undefined) {
            const choice = await resolveFishChoice(ctx.channelId, input.fishVoice);
            if (!choice) throw new ToolInputError('aiVoice is not a built-in voice, a saved favorite or an AI voice ID');
            wanted['voices.cloneDefault'] = choice.value;
            fishLabel = choice.label;
        }
        if (input.skipEmotes !== undefined) wanted['filters.skipEmotes'] = input.skipEmotes;
        if (input.stripLinks !== undefined) wanted['filters.stripLinks'] = input.stripLinks;
        if (input.normalizeWhitespace !== undefined) wanted['filters.normalizeWhitespace'] = input.normalizeWhitespace;
        if (input.maxLength !== undefined) wanted['filters.maxLength'] = input.maxLength;
        if (input.maxQueue !== undefined) wanted['queue.maxItems'] = input.maxQueue;
        if (input.playEverywhere !== undefined) wanted['playback.allOutputs'] = input.playEverywhere;
        for (const tag of input.voiceTagsOn ?? []) wanted[`filters.expressiveTags.${tag}`] = true;
        for (const tag of input.voiceTagsOff ?? []) wanted[`filters.expressiveTags.${tag}`] = false;

        const paths = changedPaths(current, wanted);
        if (!paths.length) return { type: 'result', result: { unchanged: true, message: 'These TTS settings already have those values. Nothing to change.' }, summary: tr(ctx.lang, 'Already set', 'Ya estaba así') };
        const after = Object.fromEntries(paths.map((path) => [path, wanted[path]]));
        const before = pickPaths(current, paths);
        const labels = labelsFor(paths);
        const warnings: string[] = [];
        if (after.enabled === false) warnings.push(tr(ctx.lang, 'New speech requests will be refused while TTS is off.', 'Las nuevas solicitudes de voz se rechazarán mientras el TTS esté apagado.'));
        if (after.provider === 'fish') warnings.push(tr(ctx.lang, 'AI Voices use the most AI credits (1.5 per character).', 'Las Voces IA usan más créditos de IA (1.5 por carácter).'));
        if (after.provider === 'minimax') warnings.push(tr(ctx.lang, 'Quality uses 1 AI credit per 5 characters.', 'Calidad usa 1 crédito de IA por cada 5 caracteres.'));
        if (paths.some((path) => path.startsWith('filters.expressiveTags.')) && (after.provider ?? current.provider) !== 'fish') {
            warnings.push(tr(ctx.lang, 'Voice tags only work with AI Voices.', 'Las etiquetas de voz solo funcionan con las Voces IA.'));
        }
        const proposal: ChangeProposal = {
            tool: 'update_tts_settings',
            title: tr(ctx.lang, 'Change Text to Speech settings', 'Cambiar la configuración de Texto a voz'),
            area: 'tts',
            target: { type: 'tts_settings', id: ctx.channelId, label: tr(ctx.lang, 'Text to Speech', 'Texto a voz') },
            before: display(readable(before, ctx.lang), labels, ctx.lang),
            after: display(readable(fishLabel && 'voices.cloneDefault' in after ? { ...after, 'voices.cloneDefault': fishLabel } : after, ctx.lang), labels, ctx.lang),
            effects: [],
            warnings,
            permissions: [...TTS_PERMISSIONS],
            payload: { before, after, expected: before }
        };
        return { type: 'approval', proposal };
    },
    // Turning TTS on makes every stored $(tts …), !s and TTS reward on the channel speak again: too much to list, so MCP refuses it.
    executableFields: (_input, proposal) => (proposal.payload.after as Record<string, unknown>).enabled === true
        ? { texts: [], blocked: 'turning Text to Speech on lets every stored $(tts …) use, !s and TTS reward on the channel speak again' }
        : [],
    async apply(proposal, ctx) {
        const { before, after, expected } = proposal.payload as { before: Record<string, unknown>; after: Record<string, unknown>; expected: Record<string, unknown> };
        const saved = await write(ctx, expected, after);
        return {
            result: { saved: true, settings: pickPaths(saved, Object.keys(after)) },
            change: {
                area: 'tts', target: proposal.target, before: proposal.before, after: proposal.after,
                undo: { before, after }, summary: proposal.title
            }
        };
    },
    async undo(change, ctx) {
        const data = change.undo as { before: Record<string, unknown>; after: Record<string, unknown> };
        await write(ctx, data.after, data.before);
    }
};
