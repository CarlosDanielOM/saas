import assert from 'node:assert/strict';
import test from 'node:test';
import type { IChannelAIPersonality } from '../../schemas/channel_ai_personality.schema.js';
import { defaultPersonalityText, localizeDefaultPersonality, needsOwnerLanguage } from './default_personality.js';

const channel = 'Sample_42';

function legacy(name: string, language = 'Spanish'): string {
    return `You are a friendly and playful Twitch chat moderator for ${name}. You speak in ${language} by default but can adapt to other languages. You have a good sense of humor and enjoy interacting with chat users. You maintain a fun and engaging atmosphere while still being able to moderate when necessary.`;
}

function document(personality: string, language: IChannelAIPersonality['language'] = null): IChannelAIPersonality {
    const doc: Partial<IChannelAIPersonality> = {
        channel, language, personality, profiles: [], activeProfileId: '', enabled: false
    };
    return doc as IChannelAIPersonality;
}

test('explicit channel language wins, then owner language, then the current viewer', () => {
    const doc = document(legacy(channel), 'es');
    assert.equal(needsOwnerLanguage(doc), false);
    assert.match(localizeDefaultPersonality(doc, 'en').personality, /Spanish by default/);
    doc.language = null;
    assert.equal(needsOwnerLanguage(doc), true);
    const english = localizeDefaultPersonality(doc, 'en');
    assert.match(english.personality, /English by default.*earlier chat.*explicitly asks/);
    assert.equal(english.language, null);
    const adaptive = localizeDefaultPersonality(english);
    assert.match(adaptive.personality, /language of the viewer’s current message/);
    assert.doesNotMatch(adaptive.personality, /English|Spanish/);
    assert.equal(localizeDefaultPersonality(adaptive, 'es').personality, defaultPersonalityText(channel, 'es'));
});

test('renamed channels, historical channel suffix, schema and generated defaults remain localizable', () => {
    for (const text of [
        legacy(channel), legacy('Previous_handle'), legacy(`${channel} channel`), legacy('this channel'),
        'You are a friendly Twitch chat moderator who speaks in Spanish by default but can adapt to other languages. You have a good sense of humor and can be playful with chat users.',
        defaultPersonalityText('this channel'), defaultPersonalityText('Previous_handle', 'es'), defaultPersonalityText(channel, 'en'),
    ]) {
        assert.equal(localizeDefaultPersonality(document(text)).personality, defaultPersonalityText(channel));
    }
});

test('custom text stays byte-for-byte intact, including one-word edits', () => {
    for (const text of [
        'You speak in Spanish by default but can adapt to other languages.',
        legacy(channel) + ' ',
        legacy(channel) + ' Be concise.',
        legacy(channel, 'English'),
        legacy('my favorite channel'),
        defaultPersonalityText(channel, 'es').replace('friendly', 'feisty'),
    ]) {
        const doc = document(text);
        assert.equal(needsOwnerLanguage(doc), false);
        assert.deepEqual(localizeDefaultPersonality(doc, 'en'), doc);
    }
});

test('stock profiles localize independently without changing custom profiles or the active selection', () => {
    const doc = document(' Keep my custom voice! ');
    doc.activeProfileId = 'chosen';
    doc.profiles = [
        { profileID: 'other', name: 'Original', personality: legacy(channel) },
        { profileID: 'chosen', name: 'Custom', personality: doc.personality },
    ] as IChannelAIPersonality['profiles'];
    const before = structuredClone(doc);
    assert.equal(needsOwnerLanguage(doc), true);
    const view = localizeDefaultPersonality(doc, 'en');
    assert.deepEqual(doc, before);
    before.profiles[0].personality = defaultPersonalityText(channel, 'en');
    assert.deepEqual(view, before);
});
