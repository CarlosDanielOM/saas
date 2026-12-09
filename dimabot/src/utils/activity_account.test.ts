import test from 'node:test';
import assert from 'node:assert/strict';
import { accessChange, accountAge, recordAccountActivity } from './activity_account.js';
import { pendingActivityRowsForTests, setActivityLogSinkForTests } from './activity_log.js';

const NOW = Date.parse('2026-12-09T12:00:00.000Z');

test('an approval reads as first, returned, updated or renewed from the flags before it was stored', () => {
    assert.equal(accessChange({ actived: false, has_permissions: false }), 'first');
    assert.equal(accessChange({}), 'first');
    // Approved once, then the bot was turned off: this is the "old user came back" case.
    assert.equal(accessChange({ actived: false, has_permissions: true }), 'returned');
    assert.equal(accessChange({ actived: false, has_permissions: true, up_to_date_permissions: false }), 'returned');
    assert.equal(accessChange({ actived: true, has_permissions: true, up_to_date_permissions: false }), 'updated');
    // A lost token clears both flags but leaves the bot on: reconnecting repairs it, it is not a new permission list.
    assert.equal(accessChange({ actived: true, has_permissions: false, up_to_date_permissions: false }), 'repaired');
    assert.equal(accessChange({ actived: true, has_permissions: true, up_to_date_permissions: true }), 'renewed');
    // Accounts from before the flag existed have no value: not "updated".
    assert.equal(accessChange({ actived: true, has_permissions: true }), 'renewed');
});

test('account age comes from created_at, else the ObjectId time, else nothing', () => {
    assert.deepEqual(accountAge(new Date('2026-09-01T08:00:00Z'), null, NOW), { signedUp: '2026-09-01', accountDays: 99 });
    assert.deepEqual(accountAge('2026-12-09T11:00:00Z', null, NOW), { signedUp: '2026-12-09', accountDays: 0 });
    const objectId = { getTimestamp: () => new Date('2025-12-09T12:00:00Z') };
    assert.deepEqual(accountAge(undefined, objectId, NOW), { signedUp: '2025-12-09', accountDays: 365 });
    assert.deepEqual(accountAge(undefined, null, NOW), { signedUp: null, accountDays: null });
    assert.deepEqual(accountAge(new Date(NOW + 86_400_000), null, NOW), { signedUp: null, accountDays: null }, 'a future time is not trusted');
    assert.deepEqual(accountAge(undefined, { getTimestamp: () => { throw new Error('bad id'); } }, NOW), { signedUp: null, accountDays: null });
});

test('rows are kind account, keep the facts, never throw, and a dedupe key gives one id', async () => {
    setActivityLogSinkForTests(async () => { /* keep rows pending */ });
    try {
        const before = pendingActivityRowsForTests().length;
        recordAccountActivity({
            name: 'access', channelID: '123', actor: { id: '123', login: 'Streamer_A', name: 'Streamer A' },
            data: { change: 'returned', via: 'register', signedUp: '2026-03-01', accountDays: 283, plan: 'free' }
        });
        recordAccountActivity({ name: 'chat', channelID: '123', outcome: 'blocked', reason: 'chat_permission_missing', dedupeKey: 'k1' });
        recordAccountActivity({ name: 'chat', channelID: '123', outcome: 'blocked', reason: 'chat_permission_missing', dedupeKey: 'k1' });
        // Bad input is dropped by the writer, not thrown.
        assert.doesNotThrow(() => recordAccountActivity({ name: '' as never }));
        const rows = pendingActivityRowsForTests().slice(before);
        assert.equal(rows.length, 3);
        assert.equal(rows[0].kind, 'account');
        assert.equal(rows[0].name, 'access');
        assert.equal(rows[0].actorLogin, 'streamer_a');
        assert.deepEqual(rows[0].data, { change: 'returned', via: 'register', signedUp: '2026-03-01', accountDays: 283, plan: 'free' });
        assert.equal(rows[1].outcome, 'blocked');
        assert.equal(rows[1].reason, 'chat_permission_missing');
        assert.equal(rows[1]._id, rows[2]._id, 'the same key is one row in Mongo');
    } finally {
        setActivityLogSinkForTests(null);
    }
});
