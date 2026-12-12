import type { IChannelAIPersonality } from '../../schemas/channel_ai_personality.schema.js';

type Language = IChannelAIPersonality['language'];

function moderatorText(channel: string, instruction: string): string {
    return `You are a friendly and playful Twitch chat moderator for ${channel}. ${instruction} You have a good sense of humor and enjoy interacting with chat users. You maintain a fun and engaging atmosphere while still being able to moderate when necessary.`;
}

export function defaultPersonalityText(channel: string, language?: Language): string {
    const instruction = language === 'en' || language === 'es'
        ? `Reply in ${language === 'en' ? 'English' : 'Spanish'} by default, even if earlier chat messages or your previous replies are in another language. Switch languages only when the viewer explicitly asks.`
        : 'Reply in the language of the viewer’s current message unless they explicitly request another language.';
    return moderatorText(channel || 'this channel', instruction);
}

// A channel may have been renamed. Only the handle slot can vary in a stock
// template. The old generator only emitted Spanish, so even a one-word edit
// from Spanish to English in the old wording must be treated as custom text.
function isStock(text: string): boolean {
    if (text === 'You are a friendly Twitch chat moderator who speaks in Spanish by default but can adapt to other languages. You have a good sense of humor and can be playful with chat users.') return true;
    const name = /^You are a friendly and playful Twitch chat moderator for ([a-zA-Z0-9_]{1,25}(?: channel)?)\. /.exec(text)?.[1];
    if (!name) return false;
    return text === moderatorText(name, 'You speak in Spanish by default but can adapt to other languages.') ||
        text === defaultPersonalityText(name) ||
        text === defaultPersonalityText(name, 'en') ||
        text === defaultPersonalityText(name, 'es');
}

export function localizePersonalityText(text: string, channel: string, language?: Language): string {
    return isStock(text) ? defaultPersonalityText(channel, language) : text;
}

export function needsOwnerLanguage(doc: IChannelAIPersonality): boolean {
    if (doc.language === 'en' || doc.language === 'es') return false;
    return isStock(doc.personality) ||
        !!doc.profiles?.some(profile => isStock(profile.personality));
}

/** Localize a plain read view without persisting an inherited language or editing the source. */
export function localizeDefaultPersonality(doc: IChannelAIPersonality, ownerLanguage?: Language): IChannelAIPersonality {
    const language = doc.language === 'en' || doc.language === 'es' ? doc.language : ownerLanguage;
    const localized = defaultPersonalityText(doc.channel, language);
    const view = { ...doc };
    if (isStock(doc.personality)) view.personality = localized;
    if (doc.profiles) {
        view.profiles = doc.profiles.map(profile => isStock(profile.personality)
            ? { ...profile, personality: localized }
            : profile);
    }
    return view;
}
