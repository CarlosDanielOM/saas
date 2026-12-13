import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const TRIGGER = 'a'.repeat(24);
const sent: Array<{ channel: string; data: Record<string, unknown>; queue: boolean }> = [];
const counted: Array<{ channel: string; source: string | undefined }> = [];
let sendResult = { error: false, message: 'Trigger sent' };
mock.module('../../../schemas/trigger.schema.js', { namedExports: { TriggerSchema: {
    findOne: async (filter: { name: string }) => filter.name === 'airhorn' ? { _id: TRIGGER, name: 'airhorn', isEnabled: true, volume: 40, file: 'a.mp3', channelID: 'chan' } : null
} } });
mock.module('../../../functions/triggers/resolve_trigger_file.trigger.js', { namedExports: {
    resolveTriggerPlaybackAsset: async () => ({ fileUrl: 'https://api.domdimabot.com/media/x?k=sig', fileType: 'audio/mpeg' })
} });
mock.module('../../../functions/triggers/send_trigger.trigger.js', { namedExports: {
    sendTrigger: async (channel: string, data: Record<string, unknown>, queue: boolean) => { sent.push({ channel, data, queue }); return sendResult; }
} });
mock.module('../../../functions/triggers/trigger_usage.js', { namedExports: {
    triggerRunSource: (eventData: { message_id?: string } | undefined) => eventData?.message_id ? `chat:${eventData.message_id}` : undefined,
    recordTriggerSent: (channel: string, source: string | undefined) => { counted.push({ channel, source }); }
} });

const { registerTriggerFunctions } = await import('./trigger.functions.js');
const { getFunctionHandler, createExecutionContext } = await import('../evaluator.js');
registerTriggerFunctions();
const handler = getFunctionHandler('trigger.send')!;

test.beforeEach(() => { sent.length = 0; counted.length = 0; sendResult = { error: false, message: 'Trigger sent' }; });

test('a chatter in the context is sent as firedBy, with the resolved file', async () => {
    assert.equal(await handler(['airhorn', 'true'], createExecutionContext({ broadcasterId: 'chan', userId: '42', userLogin: 'ada', userDisplayName: 'Ada' })), '');
    assert.deepEqual(sent, [{ channel: 'chan', queue: true, data: { triggerId: TRIGGER, name: 'airhorn', url: 'https://api.domdimabot.com/media/x?k=sig', mediaType: 'audio/mpeg', volume: 40,
        firedBy: { id: '42', login: 'ada', name: 'Ada' } } }]);
});

test('empty fields are omitted; no user at all omits firedBy', async () => {
    await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan', userLogin: 'ada', userDisplayName: '  ' }));
    assert.deepEqual(sent[0].data.firedBy, { login: 'ada' });
    await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan' }));
    assert.equal(Object.hasOwn(sent[1].data, 'firedBy'), false);
});

test('timers (whose context is the streamer) send no firedBy', async () => {
    await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan', userId: 'chan', userLogin: 'streamer', userDisplayName: 'Streamer', scopeType: 'timer' }));
    assert.equal(sent.length, 1);
    assert.equal(Object.hasOwn(sent[0].data, 'firedBy'), false);
});

test('unknown trigger never sends', async () => {
    assert.equal(await handler(['nope'], createExecutionContext({ broadcasterId: 'chan', userLogin: 'ada' })), 'Trigger not found: nope');
    assert.equal(sent.length, 0);
});

test('growth counts only real sends the API accepted', async () => {
    await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan', userLogin: 'ada', eventData: { message_id: 'm-1' } }));
    assert.deepEqual(counted, [{ channel: 'chan', source: 'chat:m-1' }]);
    sendResult = { error: true, message: 'No trigger overlay clients connected' };
    assert.equal(await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan', userLogin: 'ada' })), 'No trigger overlay clients connected');
    await handler(['nope'], createExecutionContext({ broadcasterId: 'chan', userLogin: 'ada' }));
    sendResult = { error: false, message: 'Trigger sent' };
    await handler(['airhorn'], createExecutionContext({ broadcasterId: 'chan', simulation: {} as never }));
    assert.equal(counted.length, 1, 'refused sends, unknown triggers and simulations are not counted');
});
