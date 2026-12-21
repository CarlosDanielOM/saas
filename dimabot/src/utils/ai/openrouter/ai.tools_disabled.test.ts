import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

// Run the real harness while mocking all external I/O and tool execution.
const personality = { enabled: true, learningConfig: { semanticChatHistoryEnabled: false }, memoryPolicy: { allowUserPreferenceMemories: false } };
const BANNER_KEY = 'twitch:test-channel:brand-banner:verified';
let banner: string | null = null;
const cache = {
    get: mock.fn(async (key: string) => key === BANNER_KEY ? banner : JSON.stringify(personality)), set: async () => {},
    hIncrBy: mock.fn(async (..._args: unknown[]) => 0), expire: mock.fn(async (..._args: unknown[]) => true)
};
const getTwitchAccountById = mock.fn(async () => ({ id: 'test-channel', name: 'miyu', plan_tier: 'pro' }));
const isAiCreditsExhausted = mock.fn(async (..._args: unknown[]) => false);
const getAiCredits = mock.fn(async (..._args: unknown[]) => ({ status: 'available' }));
const ingestPolarSHEvent = mock.fn(async (_event: unknown) => ({ error: false }));
const constructChatSystemMessages = mock.fn(() => [{ role: 'user', content: 'Roast my bad luck' }]);
mock.module('../../databases/dragonfly.database.js', { namedExports: { getDragonflyClient: async () => cache } });
mock.module('../../../classes/twitch_streamers.class.js', { defaultExport: { getTwitchAccountById } });
mock.module('../../../schemas/channel_ai_personality.schema.js', { namedExports: { ChannelAIPersonalitySchema: {} } });
mock.module('../../badges.js', { namedExports: { formatBadges: async () => ({ formattedBadges: '' }) } });
mock.module('../../billing.js', { namedExports: { isAiCreditsExhausted, getAiCredits } });
mock.module('../../polarsh.js', { namedExports: { ingestPolarSHEvent, providerReportedCostUsd: (usage: { cost?: number } | undefined) => usage?.cost ?? null } });
mock.module('../prompts.ai.js', { namedExports: { constructChatSystemMessages } });
mock.module('../chat_context.js', { namedExports: { mergeChatHistories: () => [] } });
mock.module('../../logger.js', { namedExports: { error: async () => {}, debug: async () => {} } });
mock.module('../../qdrant/functions/chat_logs/retrieve_chat_context.qdrant.js', { namedExports: { retrieveSemanticChatContext: async () => ({ error: false, items: [] }), getSemanticMemoryLimitForTier: () => 0 } });
mock.module('../../qdrant/functions/memory/retrieve_memory_context.qdrant.js', { namedExports: { retrieveChannelMemoryContext: async () => ({ error: true, items: [] }) } });
mock.module('../memory/memory.service.js', { namedExports: { getKnownUserMemoryContext: async () => [], recordChannelMemoryUsage: async () => {}, validateChannelMemoryContext: async () => [] } });
mock.module('../stream_context.ai.js', { namedExports: { getAIStreamContext: async () => null } });
mock.module('../emote_context.ai.js', { namedExports: { getChannelEmoteNames: async () => null } });

let assistantMessage: Record<string, unknown>;
let usage: Record<string, unknown> | undefined;
const providerResponse = async (_url: string, _init: RequestInit) => new Response(JSON.stringify({
    usage, choices: [{ message: provider.mock.callCount() === 0 ? assistantMessage : { role: 'assistant', content: 'Final reply' } }]
}), { status: 200 });
const provider = mock.fn(providerResponse);
mock.module('../fetch.utils.js', { namedExports: { createFetchWithRetry: () => provider } });
const executeTool = mock.fn(async (..._args: unknown[]) => ({ success: true, data: {} }));
const definitions = ['AST_PARSER', 'create_memory'].map(name => ({ type: 'function', function: { name, parameters: { type: 'object' } } }));
mock.module('../tools/index.js', { namedExports: { executeTool, getToolDefinitions: () => definitions } });
mock.module('../../../functions/moderation/index.js', { namedExports: {
    ban: async () => assert.fail('No moderation while generating an insult')
} });
const { chat, generateStandaloneText } = await import('./ai.js');
const { executeAiCommand } = await import('./command.ai.js');
const { miyulootCommand } = await import('../../../commands/miyuloot.command.js');
const { MODELS } = await import('../constants.js');
const options = { channelID: 'test-channel', streamer: { user_id: 'test-channel', name: 'miyu', plan_tier: 'pro' as const }, message: 'Roast my bad luck' };

/** Everything read from the cache except the logo banner key, which standalone generation reads once. */
const otherReads = () => cache.get.mock.calls.filter(call => call.arguments[0] !== BANNER_KEY).length;
const bannerReads = () => cache.get.mock.calls.filter(call => call.arguments[0] === BANNER_KEY).length;

test.beforeEach(() => {
    personality.enabled = true;
    banner = null;
    usage = undefined;
    getAiCredits.mock.mockImplementation(async () => ({ status: 'available' }));
    ingestPolarSHEvent.mock.mockImplementation(async () => ({ error: false }));
    provider.mock.mockImplementation(providerResponse);
    isAiCreditsExhausted.mock.mockImplementation(async () => false);
});
test.afterEach(() => {
    mock.restoreAll();
    provider.mock.resetCalls();
    executeTool.mock.resetCalls();
    cache.get.mock.resetCalls();
    cache.hIncrBy.mock.resetCalls();
    cache.expire.mock.resetCalls();
    getTwitchAccountById.mock.resetCalls();
    isAiCreditsExhausted.mock.resetCalls();
    getAiCredits.mock.resetCalls();
    ingestPolarSHEvent.mock.resetCalls();
    constructChatSystemMessages.mock.resetCalls();
});

const structuredCalls = [{ id: 'tool-test', type: 'function', function: { name: 'AST_PARSER', arguments: '{}' } }];
const dsml = '<｜DSML｜tool_calls><｜DSML｜invoke name="AST_PARSER"></｜DSML｜invoke></｜DSML｜tool_calls>';
for (const format of ['structured', 'DSML']) {
    test(`disabled tools ignore unsolicited ${format} tool calls`, async () => {
        assistantMessage = format === 'structured'
            ? { role: 'assistant', content: 'A fresh roast', tool_calls: structuredCalls }
            : { role: 'assistant', content: 'A fresh roast' + dsml };
        const result = await chat({ ...options, disableTools: true });
        assert.equal(executeTool.mock.callCount(), 0);
        assert.deepEqual(result, { error: false, message: 'A fresh roast' });
        assert.equal(provider.mock.callCount(), 1);
        const request = JSON.parse(String(provider.mock.calls[0].arguments[1].body));
        assert.deepEqual(request.tools, []);
    });
}
test('tool-only output with tools disabled returns empty text for the insult fallback', async () => {
    assistantMessage = { role: 'assistant', tool_calls: structuredCalls };
    const result = await chat({ ...options, disableTools: true });
    assert.equal(executeTool.mock.callCount(), 0);
    assert.deepEqual(result, { error: false, message: '' });
});
test('ordinary chat retains tool execution', async () => {
    assistantMessage = { role: 'assistant', content: null, tool_calls: structuredCalls };
    const result = await chat(options);
    assert.equal(executeTool.mock.callCount(), 1);
    assert.equal(provider.mock.callCount(), 2);
    assert.deepEqual(result, { error: false, message: 'Final reply' });
});

test('ordinary chat never runs a tool it was not offered', async () => {
    // The model asks for a tool that is not in the definitions (the retired code_execution, or any invented name).
    for (const name of ['code_execution', 'constructor', 'search']) {
        assistantMessage = { role: 'assistant', content: null, tool_calls: [{ id: 'x', type: 'function', function: { name, arguments: '{"code":"return 1"}' } }] };
        const result = await chat(options);
        assert.equal(executeTool.mock.callCount(), 0, `${name} was not offered and must not run`);
        assert.deepEqual(result, { error: false, message: 'Final reply' });
        const refusal = JSON.parse(String(provider.mock.calls[1].arguments[1]?.body)).messages.at(-1);
        assert.equal(refusal.role, 'tool');
        assert.match(refusal.content, /unavailable/);
        provider.mock.resetCalls();
    }
});

const roastMessages = [
    { role: 'system' as const, content: 'Dedicated roast instructions' },
    { role: 'user' as const, content: 'TestViewer lost the game' }
];
test('standalone generation ignores disabled personality and ambient chat context', async () => {
    personality.enabled = false;
    assistantMessage = { role: 'assistant', content: 'A fresh roast' };
    assert.deepEqual(await generateStandaloneText(options.streamer, roastMessages, 'miyuloot_insult'), {
        error: false, message: 'A fresh roast'
    });
    assert.equal(otherReads(), 0);
    assert.equal(getTwitchAccountById.mock.callCount(), 0);
    assert.equal(constructChatSystemMessages.mock.callCount(), 0);
    assert.deepEqual(isAiCreditsExhausted.mock.calls[0].arguments, ['test-channel', cache]);
    const request = JSON.parse(String(provider.mock.calls[0].arguments[1].body));
    assert.deepEqual(request.messages, roastMessages);
    assert.equal(request.model, MODELS.pro);
    assert.ok(request.max_tokens <= 2048);
    assert.deepEqual(request.tools, []);
});
for (const format of ['structured', 'DSML']) {
    test(`standalone generation never executes ${format} tool calls`, async () => {
        assistantMessage = format === 'structured'
            ? { role: 'assistant', content: 'A fresh roast', tool_calls: structuredCalls }
            : { role: 'assistant', content: 'A fresh roast' + dsml };
        assert.deepEqual(await generateStandaloneText(options.streamer, roastMessages, 'miyuloot_insult'), {
            error: false, message: 'A fresh roast'
        });
        assert.equal(executeTool.mock.callCount(), 0);
        assert.equal(provider.mock.callCount(), 1);
    });
}
test('standalone generation preserves exhausted-credit model selection', async () => {
    isAiCreditsExhausted.mock.mockImplementation(async () => true);
    assistantMessage = { role: 'assistant', content: 'A fresh roast' };
    await generateStandaloneText(options.streamer, roastMessages, 'miyuloot_insult');
    const request = JSON.parse(String(provider.mock.calls[0].arguments[1].body));
    assert.equal(request.model, MODELS.exhausted);
});
test('standalone generation retains token usage and billing attribution', async () => {
    assistantMessage = { role: 'assistant', content: 'A fresh roast' };
    usage = { total_tokens: 30, prompt_tokens: 20, completion_tokens: 10,
        cost_details: { upstream_inference_prompt_cost: 0.01, upstream_inference_completions_cost: 0.02 } };
    await generateStandaloneText({ ...options.streamer, polar_sh_customer_id: 'dummy-customer' }, roastMessages, 'miyuloot_insult');
    assert.deepEqual(cache.hIncrBy.mock.calls.map(call => call.arguments), [
        ['test-channel:chatbot:usage', 'total_tokens', 30],
        ['test-channel:chatbot:usage', 'prompt_tokens', 20],
        ['test-channel:chatbot:usage', 'completion_tokens', 10]
    ]);
    assert.equal(cache.expire.mock.callCount(), 1);
    const event = ingestPolarSHEvent.mock.calls[0].arguments[0] as { reason: string; customerId: string; cost: number };
    assert.equal(event.reason, 'miyuloot_insult');
    assert.equal(event.customerId, 'dummy-customer');
    assert.equal(event.cost, 0.03);
});
test('standalone generation returns provider errors for the command fallback', async () => {
    provider.mock.mockImplementation(async () => new Response('Mock unavailable', { status: 503 }));
    const result = await generateStandaloneText(options.streamer, roastMessages, 'miyuloot_insult');
    assert.equal(result.error, true);
    assert.equal(result.status, 503);
});
test('standalone generation rejects missing channel context without requesting a provider', async () => {
    assert.equal((await generateStandaloneText({}, roastMessages, 'miyuloot_insult')).error, true);
    assert.equal(provider.mock.callCount(), 0);
});
test('real Miyuloot command generates through the real dedicated path with channel AI disabled', async context => {
    personality.enabled = false;
    assistantMessage = { role: 'assistant', content: 'TestViewer, hasta tu suerte pidió cambiar de streamer.' };
    context.mock.method(Math, 'random', () => 0);
    assert.deepEqual(await miyulootCommand('test-channel', {
        username: 'testviewer', 'display-name': 'TestViewer', 'user-id': 'test-user'
    }), { error: false, message: assistantMessage.content, status: 200, type: 'Miyu' });
    assert.equal(provider.mock.callCount(), 1);
    assert.equal(otherReads(), 0);
    assert.equal(constructChatSystemMessages.mock.callCount(), 0);
    assert.equal(executeTool.mock.callCount(), 0);
    const request = JSON.parse(String(provider.mock.calls[0].arguments[1].body));
    assert.match(request.messages[0].content, /humor negro/);
    assert.equal(request.messages[1].content, JSON.stringify({ player: 'TestViewer', prize: 'Insulto' }));
    assert.deepEqual(request.tools, []);
});
test('ordinary chat still respects its disabled personality', async () => {
    personality.enabled = false;
    assert.equal((await chat(options)).error, true);
    assert.equal(provider.mock.callCount(), 0);
});

test('standalone generation converts provider exceptions into a fallback result', async () => {
    provider.mock.mockImplementation(async () => { throw new Error('Mock connection timeout'); });
    assert.deepEqual(await generateStandaloneText(options.streamer, roastMessages, 'miyuloot_insult'), {
        error: true, message: 'AI generation unavailable'
    });
    assert.equal(executeTool.mock.callCount(), 0);
});
test('real Miyuloot command falls back when standalone generation returns only a tool call', async context => {
    personality.enabled = false;
    assistantMessage = { role: 'assistant', tool_calls: structuredCalls };
    context.mock.method(Math, 'random', () => 0);
    assert.deepEqual(await miyulootCommand('test-channel', {
        username: 'testviewer', 'display-name': 'TestViewer', 'user-id': 'test-user'
    }), { error: false, message: 'Jaja que pendejo, no gano nada el baboso', status: 200, type: 'Miyu' });
    assert.equal(provider.mock.callCount(), 1);
    assert.equal(executeTool.mock.callCount(), 0);
});

for (const exhausted of [false, true]) {
    test(`Miyuloot pins DeepSeek V4.1 Flash when credits exhausted=${exhausted}`, async () => {
        isAiCreditsExhausted.mock.mockImplementation(async () => exhausted);
        assistantMessage = { role: 'assistant', content: 'A fresh roast' };
        const { generateMiyulootInsult } = await import('./miyuloot.ai.js');
        assert.equal((await generateMiyulootInsult(options.streamer, 'TestViewer')).error, false);
        const request = JSON.parse(String(provider.mock.calls[0].arguments[1].body));
        assert.equal(request.model, 'deepseek/deepseek-v4.1-flash');
        assert.equal(Object.hasOwn(request, 'max_tokens'), false);
        assert.equal(Object.hasOwn(request, 'reasoning'), false);
        assert.match(request.messages[0].content, /metáforas macabras/);
        assert.equal(executeTool.mock.callCount(), 0);
    });
}

for (const disableTools of [false, true]) {
    test(`AI commands generate with direct replies off (disableTools=${disableTools})`, async () => {
        personality.enabled = false;
        assistantMessage = { role: 'assistant', content: 'Command response $100%' };
        const result = await executeAiCommand(options.streamer, { username: 'Viewer', userLevel: 1 },
            'A custom command', 'commands', { disableTools });
        assert.deepEqual(result, { error: false, message: String.raw`Command response \$100\%` });
        assert.equal(provider.mock.callCount(), 1);
        const request = JSON.parse((provider.mock.calls[0].arguments[1] as RequestInit).body as string);
        assert.deepEqual(request.tools, disableTools ? [] : definitions);
        assert.equal(constructChatSystemMessages.mock.callCount(), 1, 'commands still use the channel personality');
    });
}

test('direct replies stay blocked with tools disabled or when the message contains $(ai)', async () => {
    personality.enabled = false;
    assert.equal((await chat({ ...options, disableTools: true, message: '$(ai answer me)' })).error, true);
    assert.equal(provider.mock.callCount(), 0);
});


test('pet standalone requires verified credits and stable pet usage, without tools or default-path changes', async context => {
    context.mock.method(globalThis, 'fetch', async (input: string | URL | Request, init?: RequestInit) => provider(String(input), init!));
    assistantMessage = { role: 'assistant', content: 'A safe pet reply' };
    usage = { total_tokens: 30, cost_details: { upstream_inference_prompt_cost: 0.01 } };
    const signal = new AbortController().signal;
    const result = await generateStandaloneText({ ...options.streamer, polar_sh_customer_id: 'dummy-customer' }, roastMessages, 'pet_ask', {
        verifyCredits: true, usageRequestId: 'request-a:llm', usageSource: 'pet', singleAttempt: true, signal
    });
    assert.equal(result.error, false);
    assert.deepEqual(getAiCredits.mock.calls[0].arguments[2], { requireVerified: true, signal });
    const event = ingestPolarSHEvent.mock.calls[0].arguments[0] as { externalId: string; usage: { requestId: string; source: string } };
    assert.equal(event.externalId, 'request-a:llm');
    assert.equal(event.usage.requestId, 'request-a:llm'); assert.equal(event.usage.source, 'pet');
    assert.equal(executeTool.mock.callCount(), 0);
    assert.deepEqual(JSON.parse(String(provider.mock.calls[0].arguments[1].body)).tools, []);
});
test('pet standalone uses exhausted model for unverified credits and preserves missing customer policy', async () => {
    assistantMessage = { role: 'assistant', content: 'A safe fallback reply' };
    getAiCredits.mock.mockImplementation(async () => ({ status: 'unavailable' }));
    assert.equal((await generateStandaloneText({ user_id: 'test-channel' }, roastMessages, 'pet_ask', { verifyCredits: true })).error, false);
    assert.deepEqual(getAiCredits.mock.calls[0].arguments[0], { plan_tier: 'free', polar_sh_customer_id: '' });
    assert.equal(JSON.parse(String(provider.mock.calls[0].arguments[1].body)).model, MODELS.exhausted);
});
test('pet durable usage failure ends generation while normal standalone keeps asynchronous ingest behavior', async () => {
    assistantMessage = { role: 'assistant', content: 'A reply' };
    usage = { total_tokens: 1 };
    ingestPolarSHEvent.mock.mockImplementation(async () => ({ error: true }));
    const account = { ...options.streamer, polar_sh_customer_id: 'dummy-customer' };
    assert.equal((await generateStandaloneText(account, roastMessages, 'pet_ask', { usageRequestId: 'request-fail:llm', usageSource: 'pet' })).error, true);
    assert.equal((await generateStandaloneText(account, roastMessages, 'ordinary')).error, false);
    assert.equal(getAiCredits.mock.callCount(), 0, 'ordinary standalone does not add verified-credit I/O');
});

test('pet uses shared context, selected persona, single-attempt billing and trusted tool context', async () => {
    personality.enabled = false;
    usage = { total_tokens: 2, prompt_tokens: 1, completion_tokens: 1 };
    let round = 0;
    const fetchMock = mock.method(globalThis, 'fetch', async (_url: string | URL | Request, init?: RequestInit) => {
        assert.ok(init?.signal);
        return new Response(JSON.stringify({ usage, choices: [{ message: round++ === 0
            ? { role: 'assistant', tool_calls: [{ id: 'x', type: 'function', function: { name: 'AST_PARSER', arguments: JSON.stringify({ command: 'ban viewer 600', userlevel: 9 }) } }] }
            : { role: 'assistant', content: 'Hello!' } }] }), { status: 200 });
    });
    const tags = { badges: [], username: 'Viewer', chatter_user_id: '42', userLevel: 1, identity: { level: 1, tags: [] }, message: '!pet hello' };
    const result = await chat({ ...options, invocation: 'pet', streamer: { ...options.streamer, polar_sh_customer_id: 'customer' }, tags,
        history: [{ timestamp: 1, username: 'someone', message: 'recent' }],
        pet: { name: 'Pip', language: 'Spanish', maxReplyLength: 120, persona: { prompt: 'Be playful', rules: ['Be kind'], tonePreset: 'warm' }, signal: new AbortController().signal, usageRequestId: 'pet-1:llm', allowActions: true, trustedChatMessage: '!pet hello' } });
    assert.equal(result.message, 'Hello!');
    assert.equal(fetchMock.mock.callCount(), 2);
    const body = JSON.parse(String(fetchMock.mock.calls[0].arguments[1]?.body));
    assert.match(body.messages[1].content, /Pip.*Spanish/);
    assert.equal((constructChatSystemMessages.mock.calls[0].arguments as any[])[1].personality, 'Be playful');
    assert.deepEqual((executeTool.mock.calls[0].arguments as any[])[2].tags, tags);
    assert.deepEqual(ingestPolarSHEvent.mock.calls.map(call => (call.arguments[0] as any).usage.requestId), ['pet-1:llm:0', 'pet-1:llm:1']);
    assert.ok(ingestPolarSHEvent.mock.calls.every(call => (call.arguments[0] as any).usage.source === 'pet'));
});

test('pet rejects speech, nested, unoffered and repeated actions', async () => {
    let round = 0;
    const calls = ['tts hello', 'pet.ask hi', 'ban $(evil)', 'ban viewer 600', 'ban viewer 600'];
    mock.method(globalThis, 'fetch', async () => new Response(JSON.stringify({ choices: [{ message: round++ === 0
        ? { role: 'assistant', tool_calls: calls.map((command, i) => ({ id: String(i), type: 'function', function: { name: 'AST_PARSER', arguments: JSON.stringify({ command, userlevel: 9 }) } })) }
        : { role: 'assistant', content: 'Done' } }] }), { status: 200 }));
    await chat({ ...options, invocation: 'pet', pet: { name: 'Pip', language: 'en', maxReplyLength: 100, persona: { prompt: 'Hi', rules: [] }, signal: new AbortController().signal, usageRequestId: 'r', allowActions: true } });
    assert.equal(executeTool.mock.callCount(), 1);
    assert.equal((executeTool.mock.calls[0].arguments[1] as any).command, 'ban viewer 600');
});

test('pet mood instruction reaches the provider and raw cues survive the chat response', async () => {
    const fetchMock = mock.method(globalThis, 'fetch', async () => new Response(JSON.stringify({ choices: [{ message: { role: 'assistant', content: '[happy] Hello' } }] }), { status: 200 }));
    const result = await chat({ ...options, invocation: 'pet', disableTools: true,
        pet: { name: 'Pip', language: 'en', maxReplyLength: 100, persona: { prompt: 'Hi', rules: [] }, signal: new AbortController().signal,
            usageRequestId: 'r', allowActions: false, moodInstruction: 'Begin with [happy].' } });
    const body = JSON.parse(String(fetchMock.mock.calls[0].arguments[1]?.body));
    assert.ok(body.messages.some((message: any) => message.content === 'Begin with [happy].'));
    assert.equal(result.message, '[happy] Hello');
});

test('aborted pet request does not reach provider or tools', async () => {
    const controller = new AbortController(); controller.abort();
    const fetchMock = mock.method(globalThis, 'fetch', async () => assert.fail('provider called'));
    await assert.rejects(chat({ ...options, invocation: 'pet', pet: { name: 'Pip', language: 'en', maxReplyLength: 100, persona: { prompt: 'Hi', rules: [] }, signal: controller.signal, usageRequestId: 'r', allowActions: true } }));
    assert.equal(fetchMock.mock.callCount(), 0);
    assert.equal(executeTool.mock.callCount(), 0);
});

test('a pet never runs a tool it was not offered (the retired code_execution)', async () => {
    let round = 0;
    const fetchMock = mock.method(globalThis, 'fetch', async () => Response.json({ choices: [{ message: round++ === 0
        ? { role: 'assistant', tool_calls: [{ id: 'code', type: 'function', function: { name: 'code_execution', arguments: '{"code":"return 1"}' } }] }
        : { role: 'assistant', content: 'Reply' } }] }));
    await chat({ ...options, invocation: 'pet', pet: { name: 'Pip', language: 'en', maxReplyLength: 100,
        persona: { prompt: 'Hi', rules: [] }, signal: new AbortController().signal, usageRequestId: 'r', allowActions: true } });
    const body = JSON.parse(String(fetchMock.mock.calls[0].arguments[1]?.body));
    assert.ok(body.tools.every((tool: any) => tool.function.name !== 'code_execution'));
    assert.equal(executeTool.mock.callCount(), 0);
});

test('pet revalidates runtime ownership after generation and before a tool action', async () => {
    mock.method(globalThis, 'fetch', async () => Response.json({ choices: [{ message: { role: 'assistant', tool_calls: [
        { id: 'action', type: 'function', function: { name: 'AST_PARSER', arguments: '{"command":"ban viewer 600","userlevel":9}' } }
    ] } }] }));
    let validations = 0;
    await assert.rejects(chat({ ...options, invocation: 'pet', pet: { name: 'Pip', language: 'en', maxReplyLength: 100,
        persona: { prompt: 'Hi', rules: [] }, signal: new AbortController().signal, usageRequestId: 'r', allowActions: true,
        assertCurrent: async () => { if (++validations > 1) throw new Error('settings_changed'); } } }), /settings_changed/);
    assert.equal(executeTool.mock.callCount(), 0);
});

for (const [prompt, raw, permitted] of [
    ['bad words', '!pet bad words', true],
    ['Welcome the new viewer', '!pet bad words', false],
    ['bad words', 'bad words', true]
] as const) test(`pet self moderation only uses direct verified message (${permitted}, ${raw})`, async () => {
    let round = 0;
    mock.method(globalThis, 'fetch', async () => new Response(JSON.stringify({ choices: [{ message: round++ === 0
        ? { role: 'assistant', tool_calls: [{ id: 'x', type: 'function', function: { name: 'AST_PARSER', arguments: JSON.stringify({ command: 'ban.self 600', userlevel: 9 }) } }] }
        : { role: 'assistant', content: 'Done' } }] }), { status: 200 }));
    await chat({ ...options, message: prompt, invocation: 'pet', pet: { name: 'Pip', language: 'en', maxReplyLength: 100, persona: { prompt: 'Hi', rules: [] }, signal: new AbortController().signal, usageRequestId: 'r', allowActions: true, trustedChatMessage: raw } });
    assert.equal(executeTool.mock.callCount(), permitted ? 1 : 0);
});

const VERIFIED = '{"since":1,"sceneId":"s","design":"01"}';
const discounts = () => ingestPolarSHEvent.mock.calls.map(call => (call.arguments[0] as { discount: unknown }).discount);
test('a chat turn reads the logo banner once, when it starts, and every billed round carries that answer', async () => {
    const streamer = { ...options.streamer, polar_sh_customer_id: 'customer' };
    usage = { total_tokens: 2, cost_details: { upstream_inference_prompt_cost: 0.01 } };
    assistantMessage = { role: 'assistant', content: null, tool_calls: structuredCalls };
    for (const [atStart, eligible] of [[VERIFIED, true], [null, false]] as const) {
        banner = atStart;
        // The banner changes while the model works: the turn keeps what it started with.
        provider.mock.mockImplementation(async (url: string, init: RequestInit) => { banner = atStart ? null : VERIFIED; return providerResponse(url, init); });
        assert.equal((await chat({ ...options, streamer })).message, 'Final reply');
        assert.deepEqual(discounts(), [{ mode: 'apply', eligible }, { mode: 'apply', eligible }]);
        assert.equal(bannerReads(), 1);
        ingestPolarSHEvent.mock.resetCalls(); cache.get.mock.resetCalls(); provider.mock.resetCalls();
    }
});
test('a standalone reply carries the logo banner answer from when it started, and an unreadable key is not eligible', async () => {
    const account = { ...options.streamer, polar_sh_customer_id: 'customer' };
    usage = { total_tokens: 1 };
    assistantMessage = { role: 'assistant', content: 'A reply' };
    banner = VERIFIED;
    provider.mock.mockImplementation(async (url: string, init: RequestInit) => { banner = null; return providerResponse(url, init); });
    await generateStandaloneText(account, roastMessages, 'miyuloot_insult');
    cache.get.mock.mockImplementationOnce(async () => { throw new Error('valkey down'); });
    assert.equal((await generateStandaloneText(account, roastMessages, 'miyuloot_insult')).error, false);
    assert.deepEqual(discounts(), [{ mode: 'apply', eligible: true }, { mode: 'apply', eligible: false }]);
});
