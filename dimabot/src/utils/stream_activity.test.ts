import assert from 'node:assert/strict';
import test from 'node:test';
import { Types } from 'mongoose';
import { StreamActivitySchema as Activity } from '../schemas/stream_activity.schema.js';
import { captureStreamActivity } from './stream_activity.js';
import { streamActivityWakeups } from './stream_activity_wakeups.js';

const session = { _id: new Types.ObjectId(), started_at: new Date(Date.now() - 60_000) };
const input = { channelID: '7', eventID: 'e', kind: 'message' as const, actor: 'a', session };
const upserted = { acknowledged: true, matchedCount: 0, modifiedCount: 0, upsertedCount: 1, upsertedId: 'id' };
const replayed = { acknowledged: true, matchedCount: 1, modifiedCount: 0, upsertedCount: 0, upsertedId: null };

test('a new journaled receipt wakes the projector once, after the write', async (t) => {
    const order: string[] = [];
    const update = t.mock.method(Activity, 'updateOne', (async (_filter: unknown, _update: unknown, options: { writeConcern?: unknown }) => {
        assert.deepEqual(options.writeConcern, { w: 1, j: true });
        order.push('write');
        return upserted;
    }) as never);
    const notify = t.mock.method(streamActivityWakeups, 'notify', () => { order.push('wake'); });
    await captureStreamActivity(input);
    assert.equal(update.mock.callCount(), 1);
    assert.equal(notify.mock.callCount(), 1);
    assert.deepEqual(order, ['write', 'wake']);
});

test('replayed, duplicate, failed and skipped captures send no hint', async (t) => {
    const notify = t.mock.method(streamActivityWakeups, 'notify', () => undefined);
    let outcome: () => Promise<unknown> = async () => replayed;
    const update = t.mock.method(Activity, 'updateOne', (() => outcome()) as never);
    await captureStreamActivity(input);
    outcome = async () => { throw Object.assign(new Error('E11000 duplicate key'), { code: 11000 }); };
    await captureStreamActivity(input);
    outcome = async () => { throw new Error('storage down'); };
    await assert.rejects(captureStreamActivity(input), /storage down/);
    await captureStreamActivity({ ...input, eventID: '' });
    await captureStreamActivity({ ...input, occurredAt: new Date(Date.now() - 91 * 86_400_000) });
    await captureStreamActivity({ ...input, session: { ...session, started_at: new Date(Date.now() + 30_000) } });
    assert.equal(update.mock.callCount(), 3, 'skipped captures never write');
    assert.equal(notify.mock.callCount(), 0);
});
