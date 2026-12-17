import assert from 'node:assert/strict';
import test from 'node:test';
import { audioWindows, duplicateCut, reviewWindow, shiftCandidate, shortlist } from './clip_windows.js';

const moment = (startSeconds: number, confidence = 0.8) => ({
    startSeconds, payoffSeconds: startSeconds + 10, endSeconds: startSeconds + 20, confidence, reason: 'setup and reaction'
});

test('audio windows use real media duration, local offsets and half-open cores', () => {
    assert.throws(() => audioWindows(Infinity));
    assert.deepEqual(audioWindows(603.25), [
        { start: 0, durationSeconds: 315, coreStartSeconds: 0, coreEndSeconds: 300 },
        { start: 285, durationSeconds: 318.25, coreStartSeconds: 15, coreEndSeconds: 315 },
        { start: 585, durationSeconds: 18.25, coreStartSeconds: 15, coreEndSeconds: 18.25 }
    ]);
    const long = audioWindows(14400);
    assert.equal(long.length, 48);
    assert.equal(long.reduce((n, w) => n + w.coreEndSeconds - w.coreStartSeconds, 0), 14400);
    assert.deepEqual(shiftCandidate(moment(5), 285), moment(290));
});

test('rank first, suppress overlapping cuts and near-identical payoffs, cap review volume', () => {
    const best = moment(40, 0.99);
    const nearby = { ...moment(55), payoffSeconds: 57 };
    const pool = [moment(31), nearby, moment(90), moment(140), moment(190), moment(240), best];
    assert.deepEqual(shortlist(pool, 3508), [best, moment(90), moment(140), moment(190)]);
    assert.deepEqual(shortlist(pool, 300), [best]);
    assert.deepEqual(shortlist([], 14400), []);
    assert.ok(duplicateCut(moment(30), moment(38)));
    assert.ok(!duplicateCut(moment(30), moment(50)));
});

test('review context clamps at either edge without losing fractional VOD times', () => {
    assert.equal(reviewWindow(moment(2), 80).start, 0);
    const window = reviewWindow(moment(160.25), 181.5);
    assert.equal(window.start, 152);
    assert.equal(window.durationSeconds, 29.5);
    assert.deepEqual(shiftCandidate(window.candidate, window.start), moment(160.25));
});
