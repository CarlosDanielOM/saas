// Verify stock personality language and exhausted-credit routing through compiled AI commands with isolated providers.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { spawn, spawnSync } from 'node:child_process';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import { once } from 'node:events';
import { PetSettingsSchema } from '/app/dist/schemas/pet_settings.schema.js';
import { defaultPetSettings, getPetConfiguration } from '/app/dist/server/services/pet_settings.service.js';
import Users from '/app/dist/schemas/users.schema.js';
import { ChannelAIPersonalitySchema as Personalities } from '/app/dist/schemas/channel_ai_personality.schema.js';
import { readChannelPersonality, getOrCreatePersonality } from '/app/dist/server/services/ai_personality.service.js';
import { chat, getChannelPersonality } from '/app/dist/utils/ai/openrouter/ai.js';
import { executeAiCommand } from '/app/dist/utils/ai/openrouter/command.ai.js';
import { messageHandler } from '/app/dist/handlers/message.handler.js';
import { AiResponse } from '/app/dist/utils/ai/openrouter/messages.ai.js';
import { parseSpecialCommands } from '/app/dist/handlers/special_parser.handler.js';
import { getThreadLimitsForTier } from '/app/dist/utils/ai/threading/thread_limits.js';
import { createThread, appendThreadTurn, getThreadPromptContext } from '/app/dist/utils/ai/threading/thread_store.js';

const calls = () => {
    try { return fs.readFileSync('/tmp/saas-fixtures/calls.jsonl', 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse); }
    catch { return []; }
};
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
if (process.env.SAAS_TARGET === 'bot') {
    let ready = false;
    for (let attempt = 0; attempt < 60 && !ready; attempt++) {
        try { ready = (await fetch('http://127.0.0.1:3333/eventsub', { method: 'POST', body: '{}', headers: { 'content-type': 'application/json' } })).status === 403; } catch {}
        if (!ready) await pause(500);
    }
    assert.ok(ready, 'actual bot entrypoint rejects unsigned webhook requests');
    for (const [path, method] of [['/eventsub', 'POST'], ['/eventsub', 'GET'], ['/nothing-here', 'GET']]) {
        const answer = await fetch(`http://127.0.0.1:3333${path}`, { method, ...(method === 'POST' ? { body: '{}', headers: { 'content-type': 'application/json' } } : {}) });
        assert.equal(answer.headers.get('x-powered-by'), null, `the webhook listener does not name its framework: ${method} ${path}`);
    }
    // Requests that used to stop the whole bot process (security report 2026-11, H2): no JSON body, and a
    // signature with the right number of characters but more bytes. The real entrypoint must refuse them and live.
    const webhook = (init) => fetch('http://127.0.0.1:3333/eventsub', { method: 'POST', ...init });
    for (let round = 0; round < 3; round++) {
        assert.equal((await webhook({})).status, 400, 'a request with no body is refused');
        assert.equal((await webhook({ body: '{}', headers: { 'content-type': 'text/plain' } })).status, 400, 'a body that is not JSON is refused');
        assert.equal((await webhook({ body: '{}', headers: { 'content-type': 'application/json', 'twitch-eventsub-message-id': 'm',
            'twitch-eventsub-message-timestamp': new Date().toISOString(), 'twitch-eventsub-message-signature': `sha256=${'é'.repeat(64)}` } })).status, 403,
            'a signature with non-ASCII characters is only a wrong signature');
        // The telemetry middleware compares this header with a 64-character value: same characters, more bytes.
        assert.equal((await webhook({ body: '{}', headers: { 'content-type': 'application/json', traceparent: `00-${'a'.repeat(32)}-${'b'.repeat(16)}-01`,
            'x-observability-signature': 'é'.repeat(64) } })).status, 403, 'a trace signature with non-ASCII characters is ignored, not an error');
    }
    await pause(500);
    assert.equal((await webhook({ body: '{}', headers: { 'content-type': 'application/json' } })).status, 403, 'the bot is still running and answering after them');
}
if (process.env.SAAS_TARGET === 'api') {
    assert.equal((await fetch('http://127.0.0.1:3000/config/site/analytics')).status, 200);
}
if (process.env.SAAS_TARGET === 'cron') {
    await pause(2000);
    const cmdlines = fs.readdirSync('/proc').filter(name => /^\d+$/.test(name)).flatMap(pid => {
        try { return [fs.readFileSync(`/proc/${pid}/cmdline`, 'utf8')]; } catch { return []; }
    });
    assert.ok(cmdlines.some(cmd => cmd.includes('dist/workers/timer.worker.js')), 'cron supervisor starts timer consumer');
}
const tests = spawnSync(process.execPath, ['--test', '--experimental-test-module-mocks', 'dist/server/services/ai_personality.route.test.js', 'dist/utils/ai/default_personality.test.js', 'dist/utils/ai/openrouter/command.ai.test.js', 'dist/utils/ai/openrouter/ai.tools_disabled.test.js', 'dist/utils/ai/constants.test.js', 'dist/utils/ai_credit_status.test.js', 'dist/utils/ai/chat_context.test.js', 'dist/utils/ai/prompts.ai.test.js'], { encoding: 'utf8' });
assert.equal(tests.status, 0, tests.stdout + tests.stderr);
const memoryTests = spawnSync(process.execPath, ['dist/scripts/test_ai_memory_context.script.js'], { encoding: 'utf8' });
assert.equal(memoryTests.status, 0, memoryTests.stdout + memoryTests.stderr);

await getMongoDBConnection('ai-chat-behavior');
const redis = await getDragonflyClient('ai-chat-behavior');
await redis.set('app:twitch:token', 'dummy-app-token', { EX: 36000 });
await redis.hSet('accounts:twitch:698614112:data', {
    id: '698614112', access_token: 'dummy-token', expires_at: String(Math.floor(Date.now() / 1000) + 36000)
});
// Simulate a channel with a pre-release cached profile and a previous Spanish reply.
{
    const channelID = '990077001';
    const channel = 'example';
    const key = `twitch:${channelID}:chatbot:personality`;
    const stock = `You are a friendly and playful Twitch chat moderator for ${channel}. You speak in Spanish by default but can adapt to other languages. You have a good sense of humor and enjoy interacting with chat users. You maintain a fun and engaging atmosphere while still being able to moderate when necessary.`;
    const custom = stock + ' Always speak Spanish.';
    const doc = { channelID, channel, enabled: true, personality: stock, activeProfileId: 'default',
        profiles: [{ profileID: 'default', personality: stock }, { profileID: 'custom', personality: custom }],
        rules: [], knownUsers: [], learningConfig: { semanticChatHistoryEnabled: false } };
    const streamer = { id: channelID, name: channel, plan_tier: 'premium' };
    const { insertedId } = await Users.collection.insertOne({ language: 'en', name: channel, plan_tier: 'premium',
        accounts: [{ type: 'twitch', id: channelID, name: channel, actived: true, has_permissions: true, chat_enabled: true }] });
    await Personalities.collection.insertOne(doc);
    await redis.hSet(`accounts:twitch:${channelID}:data`, { ...streamer, has_permissions: 'true', access_token: 'dummy-streamer-token',
        expires_at: String(Math.floor(Date.now() / 1000) + 36000) });
    await redis.set(`twitch:${channelID}:ai:emotes`, '[]');
    await redis.set(key, JSON.stringify(doc));
    const reply = await chat({ channelID, streamer, message: 'say hi to everyone',
        threadHistory: [{ role: 'assistant', username: 'DomDimaBot', message: '¡Hola!', timestamp: 1000 }] });
    assert.equal(reply.error, false);
    const system = () => calls().filter(call => call.provider === 'openrouter').at(-1).body.messages[0].content;
    assert.match(system(), /English/);
    assert.doesNotMatch(system(), /Spanish by default/);
    await redis.del(key);
    const dbView = await getChannelPersonality(channelID);
    assert.match(dbView.personality, /English/);
    assert.equal(dbView.profiles[0].personality, dbView.personality);
    assert.equal(dbView.profiles[1].personality, custom);
    assert.equal((await readChannelPersonality(channelID)).personality, dbView.personality);
    assert.equal((await Personalities.collection.findOne({ channelID })).personality, stock);
    const settings = defaultPetSettings();
    settings.tts.language = 'en';
    settings.personality = { source: 'profile', profileId: 'default', prompt: '' };
    await PetSettingsSchema.collection.insertOne({ userId: insertedId, settings, revision: 1 });
    const pet = await getPetConfiguration(String(insertedId), channelID);
    assert.equal(pet.runtime.personality.prompt, dbView.personality);
    const petQuery = { userId: insertedId };
    await PetSettingsSchema.collection.updateOne(petQuery, { $set: { 'settings.tts.language': 'es' } });
    assert.match((await getPetConfiguration(String(insertedId), channelID)).runtime.personality.prompt, /Reply in Spanish/);
    await PetSettingsSchema.collection.updateOne(petQuery, { $set: { 'settings.personality.profileId': 'custom' } });
    assert.equal((await getPetConfiguration(String(insertedId), channelID)).runtime.personality.prompt, custom);
    if (process.env.SAAS_TARGET === 'cron') {
        const timer = { _id: 'language', name: 'hello', frequency: 1, frequencyUnit: 'minutes', message: '$(ai greet the audience)', active: true };
        await redis.hSet(`timer:channel:${channelID}:timers`, timer._id, JSON.stringify(timer));
        const offset = calls().length;
        await redis.sAdd('timer:active', channelID);
        const worker = spawn(process.execPath, ['dist/workers/timer.worker.js', '--once'], {
            stdio: 'inherit', env: { ...process.env, TIMER_WORKER_LOCK_KEY: 'worker:timer:lock:language-test' }
        });
        const exited = once(worker, 'exit');
        try {
            for (let i = 0; i < 150 && worker.exitCode === null; i++) {
                if (await redis.get(`timer:channel:${channelID}:heartbeat:language`) === '0') break;
                await pause(100);
            }
            const timerCalls = calls().slice(offset);
            assert.ok(worker.exitCode === null || worker.exitCode === 0, 'timer process did not fail');
            assert.equal(await redis.get(`timer:channel:${channelID}:heartbeat:language`), '0', 'timer tick completed');
            const prompt = timerCalls.find(call => call.provider === 'openrouter')?.body.messages;
            assert.ok(prompt, 'timer submitted the AI prompt');
            assert.match(prompt[0].content, /English/);
            assert.match(prompt.at(-1).content, /greet the audience/);
            assert.ok(timerCalls.some(call => call.provider === 'twitch' && call.path === '/helix/chat/messages' && call.body.message.includes('Fixture response')));
        } finally {
            await redis.sRem('timer:active', channelID);
            worker.kill('SIGTERM');
            await exited;
        }
    }
    await redis.set(key, JSON.stringify({ ...doc, language: 'es' }));
    assert.equal(await AiResponse(channelID, 'say hi'), '@Alice Fixture response.');
    assert.match(system(), /Spanish/);
    assert.doesNotMatch(system(), /English/);
    for (const [id, language, expected] of [['new_en', 'en', /English/], ['new_es', 'es', /Spanish/], ['new_auto', null, /current message/]]) {
        const owner = { name: id, language, accounts: [{ type: 'twitch', name: id, id }], plan_tier: 'free' };
        await Users.collection.insertOne(owner);
        await redis.hSet(`accounts:twitch:${id}:data`, { id, name: id, plan_tier: 'free' });
        if (language === 'es') await getOrCreatePersonality(id, owner);
        const created = await getChannelPersonality(id);
        assert.match(created.personality, expected);
        assert.equal(created.profiles[0].personality, created.personality);
        assert.equal((await Personalities.collection.findOne({ channelID: id })).personality, created.personality);
    }
    console.log('PASS default personality language: cache, history, Mongo, settings, overrides, custom profiles and creation');
}
for (const [tier, expected] of [['free', 10], ['premium', 40], ['pro', 100]]) {
    const channelID = `ai-chat-${tier}`;
    const streamer = { id: channelID, name: channelID, plan_tier: tier };
    await redis.hSet(`accounts:twitch:${channelID}:data`, {
        ...streamer, has_permissions: 'true', access_token: 'dummy-streamer-token',
        expires_at: String(Math.floor(Date.now() / 1000) + 36000)
    });
    await redis.set(`twitch:${channelID}:ai:emotes`, '[]');
    await redis.set(`twitch:${channelID}:chatbot:personality`, JSON.stringify({
        enabled: true, personality: 'Dry humor in Spanish. Keep jokes friendly.', rules: ['No spoilers.'],
        knownUsers: [], learningConfig: { semanticChatHistoryEnabled: false }
    }));
    const limits = getThreadLimitsForTier(tier);
    const thread = await createThread(channelID, 'alice-id', 'Alice', 'Games', 1000);
    for (let index = 0; index < expected + 4; index++) {
        await appendThreadTurn(channelID, thread.threadID, {
            role: index % 2 ? 'assistant' : 'user', username: index % 2 ? 'DomDimaBot' : 'Alice',
            message: `Direct message ${index}`, timestamp: 1000 + index, sourceMessageId: `event-${index}`
        }, limits);
    }
    const history = await getThreadPromptContext(channelID, thread.threadID, limits.promptTurns);
    assert.equal(history.length, expected, `${tier} can retain and supply its entire context window`);
    assert.equal(history[0].message, 'Direct message 4');
    const options = { channelID, streamer, message: 'CURRENT_TEST_MESSAGE', threadHistory: history,
        history: Array.from({ length: 100 }, (_, i) => ({ username: `Viewer${i}`, timestamp: 9000 + i, message: `Ambient ${i}` })),
        tags: { badges: [], username: 'Alice', chatter_user_id: 'alice-id', userLevel: 1, identity: { level: 1, tags: ['everyone'] } }
    };
    const result = await chat(options);
    assert.equal(result.error, false);
    const request = calls().filter(call => call.provider === 'openrouter').at(-1).body;
    assert.equal(request.model, 'deepseek/deepseek-v4.1-flash', `${tier} non-exhausted routing stays unchanged`);
    assert.equal(request.messages.filter(msg => msg.role === 'assistant').length, expected / 2);
    assert.match(JSON.stringify(request.messages), /Direct message 4/);
    assert.match(request.messages[0].content, /Dry humor in Spanish/);
    assert.doesNotMatch(request.messages[0].content, /Ambient 99/);
    assert.equal(JSON.parse(request.messages.at(-1).content).message, 'CURRENT_TEST_MESSAGE');
    // 7 since 2026-12-08: the code-running tool (code_execution) was removed with its Deno sandbox.
    assert.equal(request.tools.length, 7, 'all existing action tools remain available');
    assert.ok(request.tools.every(tool => tool.function.name !== 'code_execution'), 'no code-running tool is offered');

    if (tier === 'free') {
        const mention = {
            chatter_user_id: '698614112', chatter_user_login: 'domdimabot', chatter_user_name: 'DomDimaBot',
            message_id: 'bot-mention', badges: [], message: { text: '@domdimabot has been challenged', fragments: [] }
        };
        let mentionOffset = calls().length;
        await messageHandler(channelID, mention);
        assert.equal(calls().slice(mentionOffset).length, 0, 'bot-authored mention triggers no provider or Twitch call');
        mentionOffset = calls().length;
        await messageHandler(channelID, { ...mention, chatter_user_id: 'viewer-id', chatter_user_login: 'viewer',
            chatter_user_name: 'Viewer', message_id: 'viewer-mention', message: { text: '@DomDimaBot hello', fragments: [] } });
        assert.equal(calls().slice(mentionOffset).filter(call => call.provider === 'openrouter').length, 1,
            'viewer mentions still activate the AI');
        assert.equal(calls().slice(mentionOffset).filter(call => call.provider === 'twitch' && call.method === 'POST').length, 1,
            'viewer mention produces one Twitch response');
        let offset = calls().length;
        await chat({ ...options, message: 'REQUEST_TITLE_ACTION' });
        let actionCalls = calls().slice(offset);
        assert.equal(actionCalls.filter(call => call.provider === 'twitch' && call.method === 'PATCH').length, 0, 'viewer cannot change title');
        let finalRequest = actionCalls.filter(call => call.provider === 'openrouter').at(-1).body;
        assert.equal(JSON.parse(finalRequest.messages.at(-1).content).success, false);
        assert.match(finalRequest.messages.at(-1).content, /permission denied/i);

        offset = calls().length;
        await chat({ ...options, message: 'REQUEST_TITLE_ACTION', tags: { ...options.tags, userLevel: 7, badges: [{ set_id: 'moderator' }], identity: { level: 7, tags: ['everyone', 'mod'] } } });
        actionCalls = calls().slice(offset);
        finalRequest = actionCalls.filter(call => call.provider === 'openrouter').at(-1).body;
        assert.equal(actionCalls.filter(call => call.provider === 'twitch' && call.method === 'PATCH' && call.path === '/helix/channels').length, 1, `moderator title action executes once: ${finalRequest.messages.at(-1).content}`);
        assert.equal(JSON.parse(finalRequest.messages.at(-1).content).success, true);

        await chat({ ...options, disableTools: true });
        const announcement = calls().filter(call => call.provider === 'openrouter').at(-1).body;
        assert.equal(announcement.tools.length, 0);
        assert.doesNotMatch(announcement.messages[0].content, /AST_PARSER|create_memory/);
    }

    await redis.set(`twitch:${channelID}:ai:exhaust`, 'true');
    const exhausted = await executeAiCommand({ ...streamer, user_id: channelID },
        { username: 'Viewer', userLevel: 1 }, 'Congratulate Viewer on a 15-stream streak.');
    assert.equal(exhausted.error, false, `${tier} exhausted AI command returns text`);
    const exhaustedRequest = calls().filter(call => call.provider === 'openrouter').at(-1).body;
    assert.equal(exhaustedRequest.model, 'meta/muse-spark-1.3-contributor');
    assert.equal(exhaustedRequest.tools.length, 7, 'fallback retains the normal tool definitions');

    // Direct replies can be disabled without disabling command/template AI.
    const personalityKey = `twitch:${channelID}:chatbot:personality`;
    const savedPersonality = JSON.parse(await redis.get(personalityKey));
    await redis.set(personalityKey, JSON.stringify({ ...savedPersonality, enabled: false }));
    let offset = calls().length;
    assert.equal((await chat({ ...options, disableTools: true })).error, true);
    await messageHandler(channelID, {
        chatter_user_id: 'viewer-id', chatter_user_login: 'viewer', chatter_user_name: 'Viewer',
        message_id: `disabled-mention-${tier}`, badges: [], message: { text: '@DomDimaBot hello', fragments: [] }
    });
    assert.equal(calls().slice(offset).filter(call => call.provider === 'openrouter').length, 0,
        'disabled direct replies never reach the provider, including real chat mentions');
    for (const disableTools of [false, true]) {
        const generated = await executeAiCommand({ ...streamer, user_id: channelID },
            { username: 'Viewer', userLevel: 1 }, 'A command with direct replies disabled', 'commands', { disableTools });
        assert.equal(generated.error, false);
        assert.equal(generated.message, '@Alice Fixture response.');
        const request = calls().filter(call => call.provider === 'openrouter').at(-1).body;
        assert.match(request.messages[0].content, /Dry humor in Spanish/);
        assert.equal(request.tools.length, disableTools ? 0 : 7);
        assert.equal(request.model, 'meta/muse-spark-1.3-contributor', 'exhausted credit routing is retained');
    }
    const disabledTemplate = await parseSpecialCommands('$(ai Congratulate $(user)!)', {
        channelID, eventData: { chatter_user_name: 'Viewer', chatter_user_login: 'viewer', chatter_user_id: 'viewer-id' }
    });
    assert.equal(disabledTemplate.parsedText, '@Alice Fixture response.', 'real AST works while direct replies are off');
    // Command tools still respect the requesting chatter's authority.
    offset = calls().length;
    await executeAiCommand({ ...streamer, user_id: channelID },
        { username: 'Viewer', userLevel: 1 }, 'REQUEST_TITLE_ACTION');
    assert.equal(calls().slice(offset).filter(call => call.provider === 'twitch' && call.method === 'PATCH').length, 0);
    await redis.set(personalityKey, JSON.stringify(savedPersonality));

    const simpleResponse = await AiResponse(channelID, 'Congratulate Viewer on a 15-stream streak.');
    assert.equal(simpleResponse, '@Alice Fixture response.');
    assert.equal(calls().filter(call => call.provider === 'openrouter').at(-1).body.model,
        'meta/muse-spark-1.3-contributor', 'simple AI messages also use the exhausted fallback');

    const streak = await parseSpecialCommands('$(ai $(user) tiene una racha de $(twitch.streak) días, felicitalo!)', {
        channelID,
        eventData: { notice_type: 'watch_streak', chatter_user_name: 'Viewer',
            chatter_user_login: 'viewer', chatter_user_id: 'viewer-id',
            watch_streak: { streak_count: 15, channel_points_awarded: 450 } }
    });
    assert.equal(streak.parsedText, '@Alice Fixture response.');
    const streakRequest = calls().filter(call => call.provider === 'openrouter').at(-1).body;
    assert.equal(streakRequest.model, 'meta/muse-spark-1.3-contributor');
    assert.match(streakRequest.messages.at(-1).content, /racha de 15 días/);
}
console.log(`PASS ${process.env.SAAS_TARGET}: independent direct replies and AST AI commands; exhausted Muse Spark routing and actual streak template for all tiers; unchanged non-exhausted routing; chat/tool/credit regressions`);
await redis.quit();
process.exit(0);
