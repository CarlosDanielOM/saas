import { localizePersonalityText } from '../../utils/ai/default_personality.js';
import { Types } from 'mongoose';
import { PetRuntime } from '../../schemas/pet_runtime.schema.js';
import { PetSettingsSchema, type PetSettings } from '../../schemas/pet_settings.schema.js';
import { ChannelAIPersonalitySchema } from '../../schemas/channel_ai_personality.schema.js';
import { FEATURED_VOICES, KOKORO_VOICES, DEFAULT_STANDARD_GENDER, featuredVoiceChoice, kokoroVoiceGender, kokoroVoiceLanguage, mapPiperVoice, normalizeTtsProvider, resolveStandardVoice } from '../../utils/tts/kokoro_voices.util.js';
import { QUALITY_PROVIDER_BRAND, QUALITY_VOICE_CATALOG, featuredQualityVoiceChoice, qualityVoiceLanguage } from '../../utils/tts/minimax_voices.util.js';
import { FISH_VOICES } from './tts/fish_tts.service.js';
import { findAsset, registerAssetConsumer, withAssetLibrary } from '../../assets/library.js';
import { invalidatePet } from '../../pets/state.js';
import { validatePetSessions } from '../../pets/peers.js';
import { hasSharedVtsReadiness } from '../../pets/readiness.js';
import { PET_DEFAULT_QUEUE_SIZE, PET_MAX_QUEUE_SIZE } from '../../pets/queue_limits.js';
import UsersSchema from '../../schemas/users.schema.js';
import { warnPetMood } from '../../pets/mood_warnings.js';
import { defaultPetMoods, savedPetMoods, validatePetMoods, moodConfiguration, MOOD_NAMES, moodImageSlots, moodImageLimit } from '../../pets/moods.js';

export class PetSettingsError extends Error {
    constructor(public code: string, public status = 400) { super(code); }
}

export async function requirePetPlan(userId: string, channelID: string) {
    const user = await UsersSchema.findOne({ _id: userId,
        accounts: { $elemMatch: { type: 'twitch', id: channelID } } }).select('plan_tier').lean();
    if (!user) throw new PetSettingsError('access_denied', 403);
    if (user.plan_tier !== 'premium' && user.plan_tier !== 'pro') throw new PetSettingsError('plan_required', 403);
    return user.plan_tier;
}

/** Standard voices (`kokoro`), Quality voices (`minimax`), and the built-in AI voices (`fish`). */
export const PET_VOICES = [
    ...KOKORO_VOICES.map(id => ({ provider: 'kokoro', id,
        name: id.split('_')[1].replace(/^./, c => c.toUpperCase()),
        language: kokoroVoiceLanguage(id) ?? 'other', gender: kokoroVoiceGender(id), featured: !!featuredVoiceChoice(id) })),
    ...QUALITY_VOICE_CATALOG.map(v => ({ provider: 'minimax', id: v.id,
        name: v.name,
        language: qualityVoiceLanguage(v.id) ?? 'other', gender: v.gender, featured: !!featuredQualityVoiceChoice(v.id) })),
    ...Object.keys(FISH_VOICES).map(id => ({ provider: 'fish', id: FISH_VOICES[id],
        name: id.split('_').map(word => word.replace(/^./, c => c.toUpperCase())).join(' '), language: 'any' }))
];

/** A stored pet voice: Piper (and its Ryan/Ald voices) read as the Standard voice that replaced it. */
export function normalizePetTts(tts: PetSettings['tts']): PetSettings['tts'] {
    const provider = normalizeTtsProvider(tts.provider) ?? 'kokoro';
    if (provider === tts.provider) return tts;
    return { ...tts, provider, voice: provider === 'kokoro' ? resolveStandardVoice(tts.voice, tts.language) : tts.voice };
}

export function defaultPetSettings(): PetSettings {
    return { moods: defaultPetMoods(), sources: { independent: true, readTts: false }, ttsAudio: 'pet', appearance: { kind: 'png', idleAssetId: null, talkingAssetId: null },
        playback: { target: 'browser', desktopSessionId: null, vtsSessionId: null }, enabled: false, name: 'Dima',
        tts: { enabled: true, provider: 'kokoro', language: 'es', voice: FEATURED_VOICES.es[DEFAULT_STANDARD_GENDER] },
        personality: { source: 'custom', profileId: '', prompt: 'You are a friendly, playful virtual companion. Keep replies short and respectful.' },
        rules: [], behavior: { respondToChat: true, respondToEvents: true, cooldownSeconds: 15, maxReplyLength: 280, queueSize: PET_DEFAULT_QUEUE_SIZE, askLane: 'independent' } };
}

function object(value: unknown, keys: string[]): Record<string, unknown> {
    if (!value || typeof value !== 'object' || Array.isArray(value) ||
        Object.keys(value).some(key => !keys.includes(key))) throw new PetSettingsError('invalid_settings');
    return value as Record<string, unknown>;
}
function text(value: unknown, max: number, empty = false): string {
    if (typeof value !== 'string' || value.length > max || (!empty && !value.trim()) || /[\u0000-\u0008\u000b\u000c\u000e-\u001f]/.test(value)) {
        throw new PetSettingsError('invalid_settings');
    }
    return value.trim();
}
function bool(value: unknown): boolean {
    if (typeof value !== 'boolean') throw new PetSettingsError('invalid_settings');
    return value;
}
function integer(value: unknown, min: number, max: number): number {
    if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < min || value > max) throw new PetSettingsError('invalid_settings');
    return value;
}

export function validatePetSettings(input: unknown): PetSettings {
    const value = object(input, ['enabled', 'name', 'tts', 'personality', 'rules', 'behavior', 'appearance', 'playback', 'sources', 'ttsAudio', 'moods']);
    const sources = object(value.sources ?? defaultPetSettings().sources, ['independent', 'readTts']);
    const ttsAudio = value.ttsAudio ?? 'pet';
    if (!['pet', 'overlay'].includes(String(ttsAudio))) throw new PetSettingsError('invalid_settings');
    const appearance = object(value.appearance ?? defaultPetSettings().appearance, ['kind', 'idleAssetId', 'talkingAssetId']);
    const playback = object(value.playback ?? defaultPetSettings().playback, ['target', 'desktopSessionId', 'vtsSessionId']);
    if (!['png', 'vts'].includes(String(appearance.kind)) || !['browser', 'desktop'].includes(String(playback.target))) throw new PetSettingsError('invalid_settings');
    const nullableId = (id: unknown): string | null => {
        if (id === null) return null;
        if (typeof id !== 'string' || !/^[a-f0-9]{24}$/i.test(id)) throw new PetSettingsError('invalid_settings');
        return id;
    };
    const tts = object(value.tts, ['enabled', 'provider', 'language', 'voice']);
    const personality = object(value.personality, ['source', 'profileId', 'prompt']);
    const behavior = object(value.behavior, ['respondToChat', 'respondToEvents', 'cooldownSeconds', 'maxReplyLength', 'queueSize', 'askLane']);
    const askLane = behavior.askLane ?? 'independent';
    if (askLane !== 'independent' && askLane !== 'tts') throw new PetSettingsError('invalid_settings');
    // `piper` (a page loaded before 2026-11-24) is the Standard voice; its Ryan/Ald voice maps to the Standard one.
    const provider = normalizeTtsProvider(tts.provider);
    if (!provider || !['en', 'es'].includes(String(tts.language)) ||
        !['custom', 'profile'].includes(String(personality.source))) throw new PetSettingsError('invalid_settings');
    // Only Ryan/Ald map; any other voice sent with `piper` must still match the Standard voice list.
    const sentVoice = text(tts.voice, 100);
    const voice = tts.provider === 'piper' ? mapPiperVoice(sentVoice) ?? sentVoice : sentVoice;
    // Fish also supports custom public reference IDs; never accept a URL or a filesystem path.
    const voiceValid = provider === 'fish' ? /^[a-f0-9]{32}$/i.test(voice) :
        PET_VOICES.some(item => item.provider === provider && item.id === voice && item.language === tts.language);
    if (sources.independent !== false && !voiceValid) throw new PetSettingsError('invalid_voice');
    if (!Array.isArray(value.rules) || value.rules.length > 20) throw new PetSettingsError('invalid_rules');
    let moods;
    try { moods = validatePetMoods(Object.hasOwn(value, 'moods') ? value.moods : defaultPetMoods()); } catch { moods = defaultPetMoods(); warnPetMood('settings_invalid'); }
    return { moods, sources: { independent: bool(sources.independent), readTts: bool(sources.readTts) }, ttsAudio: ttsAudio as 'pet' | 'overlay', appearance: { kind: appearance.kind as 'png' | 'vts', idleAssetId: nullableId(appearance.idleAssetId), talkingAssetId: nullableId(appearance.talkingAssetId) },
        playback: { target: playback.target as 'browser' | 'desktop', desktopSessionId: nullableId(playback.desktopSessionId), vtsSessionId: nullableId(playback.vtsSessionId) }, enabled: bool(value.enabled), name: text(value.name, 40),
        tts: { enabled: bool(tts.enabled), provider,
            language: tts.language as 'en' | 'es', voice },
        personality: { source: personality.source as 'custom' | 'profile',
            profileId: text(personality.profileId, 100, personality.source === 'custom'),
            prompt: text(personality.prompt, 4000, personality.source === 'profile') },
        rules: value.rules.map(rule => text(rule, 300)),
        behavior: { respondToChat: bool(behavior.respondToChat), respondToEvents: bool(behavior.respondToEvents),
            cooldownSeconds: integer(behavior.cooldownSeconds, 0, 3600), maxReplyLength: integer(behavior.maxReplyLength, 30, 500),
            queueSize: integer(behavior.queueSize ?? PET_DEFAULT_QUEUE_SIZE, 1, PET_MAX_QUEUE_SIZE), askLane } };
}

export async function getPetConfiguration(userId: string, channelID: string) {
    const planTier = await requirePetPlan(userId, channelID);
    const [record, personality, runtimeRecord] = await Promise.all([
        PetSettingsSchema.findOne({ userId }).lean(),
        ChannelAIPersonalitySchema.findOne({ channelID }).select('channel profiles rules').lean(),
        PetRuntime.findById(userId).lean()
    ]);
    const settings = { ...(record?.settings ?? defaultPetSettings()),
        moods: savedPetMoods(record?.settings.moods),
        sources: { independent: record?.settings.sources?.independent ?? true, readTts: record?.settings.sources?.readTts ?? false },
        ttsAudio: record?.settings.ttsAudio ?? 'pet',
        appearance: record?.settings.appearance ?? defaultPetSettings().appearance,
        playback: record?.settings.playback ?? defaultPetSettings().playback };
    // Saved before the Standard voice replaced Piper (2026-11-24): read it as Standard without writing.
    settings.tts = normalizePetTts(settings.tts);
    // Saved before the queue settings existed: normalize on read without writing.
    settings.behavior = { ...settings.behavior, queueSize: settings.behavior.queueSize ?? PET_DEFAULT_QUEUE_SIZE, askLane: settings.behavior.askLane ?? 'independent' };
    const profiles = (personality?.profiles ?? []).map(profile => ({ id: profile.profileID, name: profile.name }));
    const profile = settings.personality.source === 'profile' ?
        personality?.profiles.find(item => item.profileID === settings.personality.profileId) : null;
    const issues = settings.sources.independent && settings.personality.source === 'profile' && !profile ? ['personality_unavailable'] : [];
    if (settings.appearance.kind === 'png') {
        try {
            const ids = [settings.appearance.idleAssetId, settings.appearance.talkingAssetId];
            if (ids.some(id => !id)) throw new Error('Missing PNG asset');
            for (const id of ids) {
                const asset = await findAsset(channelID, id!);
                if (asset.kind !== 'image' || !['image/png', 'image/jpeg', 'image/gif', 'image/webp'].includes(asset.mime)) throw new Error('Invalid PNG asset');
            }
        } catch { issues.push('appearance_unavailable'); }
    } else if (!await hasSharedVtsReadiness(userId, runtimeRecord?.generation, record?.revision ?? 0, settings.playback.vtsSessionId)) issues.push('vts_unavailable');
    // Only explicit persona fields are shared. Memories, known users and moderation tools are excluded.
    const resolvedPersonality = profile ? {
        prompt: localizePersonalityText(profile.personality, personality?.channel || 'this channel', settings.tts.language),
        personaMode: profile.personaMode,
        personaReference: profile.personaReference, tonePreset: profile.tonePreset,
        voiceProfile: profile.voiceProfile, rules: [...(personality?.rules ?? []), ...settings.rules] } :
        { prompt: settings.personality.prompt, rules: settings.rules };
    return { schemaVersion: 3, revision: record?.revision ?? 0, updatedAt: record?.updatedAt ?? null,
        settings, planTier, moodImageLimit: moodImageLimit(planTier), moods: moodConfiguration(settings.moods, planTier), profiles, voices: PET_VOICES, qualityBrand: QUALITY_PROVIDER_BRAND, runtime: { enabled: settings.enabled && !issues.length,
            issues, readTtsEnabled: settings.enabled && settings.sources.readTts && !issues.some(issue => issue !== 'personality_unavailable'), personality: resolvedPersonality, playbackAvailable: !!runtimeRecord?.lease && runtimeRecord.lease.expiresAt.getTime() > Date.now() } };
}

export async function savePetConfiguration(userId: string, channelID: string, input: unknown) {
    const planTier = await requirePetPlan(userId, channelID);
    const request = object(input, ['revision', 'settings']);
    const revision = integer(request.revision, 0, Number.MAX_SAFE_INTEGER - 1);
    const previous = await PetSettingsSchema.findOne({ userId }).lean();
    const rawSettings = object(request.settings, ['enabled', 'name', 'tts', 'personality', 'rules', 'behavior', 'appearance', 'playback', 'sources', 'ttsAudio', 'moods']);
    const settings = validatePetSettings({ ...rawSettings, moods: Object.hasOwn(rawSettings, 'moods') ? rawSettings.moods : savedPetMoods(previous?.settings.moods) });
    if (settings.sources.independent && settings.personality.source === 'profile' && !await ChannelAIPersonalitySchema.exists({
        channelID, 'profiles.profileID': settings.personality.profileId
    })) throw new PetSettingsError('personality_unavailable');
    await validatePetSessions(userId, settings.playback, previous?.settings.playback);
    return withAssetLibrary(channelID, async () => {
    const previousMoods = savedPetMoods(previous?.settings.moods);
    let slots = moodImageSlots(settings.moods!);
    if (slots.length > moodImageLimit(planTier) && slots.length > moodImageSlots(previousMoods).length) {
        settings.moods!.images = structuredClone(previousMoods.images);
        slots = moodImageSlots(settings.moods!);
        warnPetMood('image_limit', channelID);
    }
    for (const { mood, key, assetId } of slots) {
        if (previousMoods.images[mood]?.[key] === assetId) continue;
        try {
            const asset = await findAsset(channelID, assetId, true);
            if (asset.purpose !== 'pet-mood' || asset.kind !== 'image') throw new Error('invalid_asset');
        } catch {
            const previousId = previousMoods.images[mood]?.[key];
            if (previousId) settings.moods!.images[mood]![key] = previousId;
            else delete settings.moods!.images[mood]![key];
            warnPetMood('invalid_image', channelID);
        }
    }
    for (const id of [settings.appearance.idleAssetId, settings.appearance.talkingAssetId]) {
        if (!id) continue;
        const asset = await findAsset(channelID, id);
        if (asset.kind !== 'image' || !['image/png', 'image/jpeg', 'image/gif', 'image/webp'].includes(asset.mime)) throw new PetSettingsError('invalid_asset');
    }
    const update = { settings, revision: revision + 1, updatedAt: new Date() };
    // The first write must wait for the account uniqueness index, including on a new install.
    await PetSettingsSchema.init();
    try {
        if (revision === 0) await PetSettingsSchema.create({ userId: new Types.ObjectId(userId), ...update });
        else if (!await PetSettingsSchema.findOneAndUpdate({ userId, revision }, { $set: update }, { runValidators: true })) {
            throw new PetSettingsError('settings_conflict', 409);
        }
    } catch (error) {
        if ((error as { code?: number }).code === 11000) throw new PetSettingsError('settings_conflict', 409);
        throw error;
    }
    await invalidatePet(userId, 'settings_changed');
    return getPetConfiguration(userId, channelID);
    });
}

registerAssetConsumer('pet', async (channelID, assetId) => {
    const user = await UsersSchema.findOne({ accounts: { $elemMatch: { type: 'twitch', id: channelID } } }).select('_id').lean();
    return !!user && !!await PetSettingsSchema.exists({ userId: user._id, $or: [
        { 'settings.appearance.idleAssetId': assetId }, { 'settings.appearance.talkingAssetId': assetId },
        ...MOOD_NAMES.flatMap(mood => [{ [`settings.moods.images.${mood}.idleAssetId`]: assetId }, { [`settings.moods.images.${mood}.talkingAssetId`]: assetId }])
    ] });
});
