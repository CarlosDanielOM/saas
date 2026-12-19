import assert from 'node:assert/strict';
import test, { mock } from 'node:test';
import { createDefaultChannelTtsSettings } from '../../schemas/channel_tts_settings.schema.js';
import { createExecutionContext, evaluate } from './evaluator.js';
import { parse } from './parser.js';

let settings = createDefaultChannelTtsSettings('fixture');
const requests: Record<string, any>[] = [];
const catalogLookup = mock.fn(async () => ['Kappa', 'channelWave', 'ethand14Gojoseggs']);
mock.module('../tts/emote_names.util.js', { namedExports: { getTtsEmoteNames: catalogLookup } });
mock.module('../../schemas/channel_tts_settings.schema.js', { namedExports: {
    getChannelTtsSettings: async () => settings
} });
mock.module('../../functions/chats/speech.chat.js', { namedExports: {
    requestTts: async (_channelID: string, payload: Record<string, any>) => {
        requests.push(payload);
        return { error: false, message: 'Queued' };
    }
} });
const { registerTtsFunctions } = await import('./functions/tts.functions.js');
registerTtsFunctions();

async function run(name: string, message: string, fragments = [{ type: 'emote', text: 'Kappa' }]): Promise<string> {
    const ast = parse(`$(${name} ${name === 'tts.clone' || name === 'tts.fish' ? 'rias_gremory ' : ''}${message})`);
    assert.equal(ast.error, undefined);
    const context = createExecutionContext({ broadcasterId: 'fixture', eventData: { message: { fragments } } });
    return String((await evaluate(ast.ast, context)).value);
}

test('"Allow any tag" reaches chat/AST speech on Fish only', async () => {
    for (const name of ['tts', 'tts.standard', 'tts.speak', 'tts.ai', 'tts.clone', 'tts.fish']) {
        settings = createDefaultChannelTtsSettings('fixture');
        settings.provider = 'fish';
        settings.filters.expressiveTags.happy = false;
        requests.length = 0;
        await run(name, '[happy] [sad in a nervous voice] Hello', []);
        assert.equal(requests.at(-1)!.text, 'Hello', `${name} off by default`);
        settings.filters.freeformTags = true;
        await run(name, '[happy] [sad in a nervous voice] Hello', []);
        assert.equal(requests.at(-1)!.text, ['tts.standard', 'tts.speak'].includes(name) ? 'Hello' : '[sad in a nervous voice] Hello', `${name} on`);
    }
});

for (const name of ['tts', 'tts.standard', 'tts.speak', 'tts.ai', 'tts.clone', 'tts.fish']) {
    test(`${name} respects emote, link, whitespace and emotion settings`, async () => {
        settings = createDefaultChannelTtsSettings('fixture');
        settings.provider = 'fish';
        settings.filters.expressiveTags.angry = false;
        requests.length = 0;
        assert.equal(await run(name, '[angry] Hello   Kappa [happy] https://example.com'), '');
        const payload = requests.at(-1)!;
        assert.equal(payload.text, ['tts.standard', 'tts.speak'].includes(name) ? 'Hello [link]' : 'Hello [happy] [link]');
        assert.equal(payload.meta.source, 'ast');
        if (name === 'tts.clone' || name === 'tts.fish') {
            assert.equal(payload.cloneName, 'rias_gremory');
            assert.equal(payload.provider, 'fish');
        }
        if (name === 'tts.ai') assert.equal(payload.provider, 'fish');
        if (name === 'tts.standard' || name === 'tts.speak') assert.equal(payload.provider, 'kokoro');
    });

    test(`${name} preserves emotes when filtering is disabled`, async () => {
        settings = createDefaultChannelTtsSettings('fixture');
        settings.filters.skipEmotes = false;
        requests.length = 0;
        assert.equal(await run(name, 'Hello Kappa'), '');
        assert.equal(requests.at(-1)!.text, 'Hello Kappa');
    });

    test(`${name} rejects emote-only text and disabled TTS without queueing`, async () => {
        settings = createDefaultChannelTtsSettings('fixture');
        requests.length = 0;
        assert.match(await run(name, 'Kappa'), /No speakable text/);
        assert.equal(requests.length, 0);
        settings.enabled = false;
        assert.match(await run(name, 'Hello'), /disabled/);
        assert.equal(requests.length, 0);
    });
}

test('disabled emotion cues are removed before the length limit', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    settings.filters.maxLength = 5;
    assert.equal(await run('tts', '[angry] Hello'), '');
    assert.equal(requests.at(-1)!.text, 'Hello');
});

test('AST without a triggering chat message remains supported', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    const context = createExecutionContext({ broadcasterId: 'fixture' });
    assert.equal(String((await evaluate(parse('$(tts Hello)').ast, context)).value), '');
    assert.equal(requests.at(-1)!.text, 'Hello');
});

test('redemption AST removes global and channel emotes without chat fragments', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    for (const name of ['tts', 'tts.clone', 'tts.fish']) {
        const context = createExecutionContext({ broadcasterId: 'fixture', eventData: { user_input: 'Hello Kappa channelWave' } });
        const source = `$(${name} ${name === 'tts' ? '' : 'rias_gremory '}Hello Kappa channelWave)`;
        assert.equal(String((await evaluate(parse(source).ast, context)).value), '');
        assert.equal(requests.at(-1)!.text, 'Hello');
    }
    assert.ok(catalogLookup.mock.callCount() > 0);
});

test('redemption reproducer strips repeated ethand14Gojoseggs before truncation', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    const text = `Ahuevo ya vengo voy al baño ${Array(19).fill('ethand14Gojoseggs').join(' ')}`;
    const context = createExecutionContext({ broadcasterId: 'fixture', argument: text, eventData: { user_input: text } });
    assert.equal(String((await evaluate(parse('$(tts)').ast, context)).value), '');
    assert.equal(requests.at(-1)!.text, 'Ahuevo ya vengo voy al baño');
});

test('tts.standard speaks the channel Standard voice, takes a leading voice id, and the legacy names keep working', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    settings.provider = 'fish';
    const context = createExecutionContext({ broadcasterId: 'fixture' });
    // No voice: the channel's female/male voice for the message language (resolved by the speech route).
    assert.equal(String((await evaluate(parse('$(tts.standard Hello [happy] Kappa)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.voice, requests.at(-1)!.text], ['kokoro', undefined, 'Hello']);
    // A leading Standard voice id picks that voice; a word that is not one stays part of the message.
    assert.equal(String((await evaluate(parse('$(tts.standard ef_dora Hola chat)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.voice, requests.at(-1)!.text], ['kokoro', 'ef_dora', 'Hola chat']);
    assert.equal(String((await evaluate(parse('$(tts.standard gojo hello)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.voice, requests.at(-1)!.text], [undefined, 'gojo hello']);
    assert.equal(settings.provider, 'fish', 'the saved tier never changes');
    // Legacy names: tts.speak / tts.piper (channel voice), tts.kokoro (required voice id).
    for (const name of ['tts.speak', 'tts.piper']) {
        assert.equal(String((await evaluate(parse(`$(${name} Hello)`).ast, context)).value), '');
        assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.voice], ['kokoro', undefined], name);
    }
    assert.equal(String((await evaluate(parse('$(tts.kokoro af_heart Hello [happy] Kappa)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.voice, requests.at(-1)!.text], ['kokoro', 'af_heart', 'Hello']);
    const count = requests.length;
    assert.match(String((await evaluate(parse('$(tts.kokoro af_heart)').ast, context)).value), /Usage/);
    assert.equal(requests.length, count);
});

test('tts.ai always speaks AI Voices; voice: picks one and a plain first word is never a voice', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    settings.provider = 'kokoro';
    const context = createExecutionContext({ broadcasterId: 'fixture' });
    assert.equal(String((await evaluate(parse('$(tts.ai gojo is here)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.mode, requests.at(-1)!.cloneName, requests.at(-1)!.text], ['fish', 'clone', undefined, 'gojo is here']);
    assert.equal(String((await evaluate(parse('$(tts.ai voice:rias_gremory Welcome)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.cloneName, requests.at(-1)!.text], ['fish', 'rias_gremory', 'Welcome']);
    // Legacy tts.clone / tts.fish keep their required voice name.
    for (const name of ['tts.clone', 'tts.fish']) {
        assert.equal(String((await evaluate(parse(`$(${name} gojo Hello)`).ast, context)).value), '');
        assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.cloneName, requests.at(-1)!.text], ['fish', 'gojo', 'Hello'], name);
    }
    // The default tier is still what $(tts) uses.
    assert.equal(String((await evaluate(parse('$(tts Hello)').ast, context)).value), '');
    assert.equal(requests.at(-1)!.provider, 'kokoro');
});

test('tts.quality queues MiniMax Quality voice and accepts an optional curated voice id', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    settings.provider = 'kokoro';
    const context = createExecutionContext({ broadcasterId: 'fixture' });
    assert.equal(String((await evaluate(parse('$(tts.quality Hola chat)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.mode, requests.at(-1)!.voice, requests.at(-1)!.text], ['minimax', 'speak', undefined, 'Hola chat']);
    assert.equal(String((await evaluate(parse('$(tts.quality Spanish_SereneWoman ¡Hola!)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.mode, requests.at(-1)!.voice, requests.at(-1)!.text], ['minimax', 'speak', 'Spanish_SereneWoman', '¡Hola!']);
    // A plain first word that is not a Quality voice id stays part of the message.
    assert.equal(String((await evaluate(parse('$(tts.quality Hello world)').ast, context)).value), '');
    assert.deepEqual([requests.at(-1)!.provider, requests.at(-1)!.voice, requests.at(-1)!.text], ['minimax', undefined, 'Hello world']);
});

test('a channel-point redemption is labeled for usage and spoken exactly like any AST voice', async () => {
    settings = createDefaultChannelTtsSettings('fixture');
    requests.length = 0;
    const speak = async (eventData: Record<string, unknown>) => {
        const ast = parse('$(tts Hello there)');
        const context = createExecutionContext({ broadcasterId: 'fixture', userId: '42', userLogin: 'viewer', userDisplayName: 'Viewer', eventData });
        await evaluate(ast.ast, context);
        return requests.at(-1)!;
    };
    const redeemed = await speak({ id: 'r1', user_id: '42', user_login: 'viewer', user_name: 'Viewer', user_input: 'Hello there',
        reward: { id: 'reward-1', title: 'Speak', cost: 100, prompt: '' }, status: 'fulfilled', redeemed_at: '2026-11-13T12:00:00Z' });
    const chatted = await speak({ message: { text: 'Hello there', fragments: [] } });
    assert.equal(redeemed.meta.source, 'redemption');
    assert.equal(chatted.meta.source, 'ast');
    assert.equal(redeemed.text, chatted.text);
    assert.deepEqual(redeemed.requestedBy, chatted.requestedBy);
    // A reward-shaped value without a redemption time is not a redemption.
    assert.equal((await speak({ reward: { id: 'x' } })).meta.source, 'ast');
});
