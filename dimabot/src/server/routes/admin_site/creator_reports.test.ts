import { test } from 'node:test';
import assert from 'node:assert/strict';
import { healthEvidence, timelineEvents, reportMetadata } from './creator_reports.js';

const at = '2026-12-15T00:00:00.123456Z';
const period = {streams: 1, used: 1, quiet_enabled: 0, disabled: 0, unknown: 0, uses: 3, modules: {commands: 3}, active: true};
const row = {current: period, previous: period, first_stream: 'used', setup_module: 'commands', setup_at: at,
    last_active_at: at, first_stream_at: at, setup_used: true, signup_at: null, lost_modules: [],
    paid_at: null, cancel_at: at, cancel_status: 'canceling', before_paid: null, before_cancel: period};

test('creator health projects only defined evidence and validates nested stream data', () => {
    const hidden = {creator_ref: 'private'};
    assert.deepEqual(healthEvidence({...row, ...hidden, current: {...period, ...hidden}}), row);
    assert.deepEqual(reportMetadata({window: {from: at, to: at, days: 7, ...hidden}, truncated: false, ...hidden}),
        {window: {from: at, to: at, days: 7}, truncated: false});
    for (const change of [{streams: 2}, {uses: -1}, {modules: hidden}, {active: 'true'}]) {
        assert.throws(() => healthEvidence({...row, previous: {...period, ...change}}));
    }
    assert.throws(() => healthEvidence({...row, lost_modules: ['channel_ref']}));
});

test('only eligible timeline rows can carry a replay link, never raw metadata', () => {
    const session = 'aaaaaaaa-bbbb-4222-8999-000000000000';
    const replay = {kind: 'replay', session, errors: 2, repeats: 1, at};
    assert.deepEqual(timelineEvents([{...replay, frames: ['private']}, {kind: 'signup', session, at}]),
        [replay, {kind: 'signup', at}]);
    for (const change of [{session:'x'}, {at:'y'}, {kind:'private'}, {errors:null}, {repeats:-1}]) {
        assert.throws(() => timelineEvents([{...replay, ...change}]));
    }
    assert.throws(() => timelineEvents(Array(301).fill(replay)));
});
