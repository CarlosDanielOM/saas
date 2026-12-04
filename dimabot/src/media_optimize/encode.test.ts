import assert from 'node:assert/strict';
import { test } from 'node:test';
import { verifyVideoMetrics } from './encode.js';
import { averageFps } from './geometry.js';
import { encodeArgs } from './recipe.js';
import type { MediaProbe } from './types.js';

const source: MediaProbe = { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mov', width: 640,
    height: 480, fps: 25, durationSec: 8, probedAt: new Date() };
const output = { ...source, vcodec: 'h264', bitrateKbps: 3000 };

test('phone VFR with no usable frame-rate metadata uses passthrough and can still validate', () => {
    const phone = { ...source, fps: averageFps('0/0', '600/1') };
    const args = encodeArgs('in.mov', 'out.mp4', phone, { kind: 'h264', remux: false });
    assert.equal(args[args.indexOf('-fps_mode') + 1], 'passthrough');
    assert.doesNotMatch(args[args.indexOf('-vf') + 1], /fps=/);
    assert.doesNotThrow(() => verifyVideoMetrics(phone, { ...output, fps: undefined }, 'h264'));
    assert.throws(() => verifyVideoMetrics(source, { ...output, fps: undefined }, 'h264'), /frame rate/);
    assert.throws(() => verifyVideoMetrics(phone, { ...output, fps: 31 }, 'h264'), /frame rate/);
});

test('priming tolerance has a 150 ms floor and retains the 2% allowance for long clips', () => {
    assert.doesNotThrow(() => verifyVideoMetrics({ ...source, durationSec: 1 }, { ...output, durationSec: 1.14 }, 'h264'));
    assert.throws(() => verifyVideoMetrics({ ...source, durationSec: 1 }, { ...output, durationSec: 1.16 }, 'h264'), /duration/);
    assert.doesNotThrow(() => verifyVideoMetrics({ ...source, durationSec: 60 }, { ...output, durationSec: 61 }, 'h264'));
    assert.throws(() => verifyVideoMetrics({ ...source, durationSec: 60 }, { ...output, durationSec: 62 }, 'h264'), /duration/);
});

test('bitrate checks use individual video caps and include audio allowance only for streams with audio', () => {
    assert.doesNotThrow(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 6100 }, 'h264'));
    assert.throws(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 6200 }, 'h264'), /bitrate/);
    assert.doesNotThrow(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 4250, acodec: 'aac', audioBitrateKbps: 200 }, 'hevc'));
    assert.throws(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 4250 }, 'hevc'), /bitrate/);
    assert.doesNotThrow(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 4050, acodec: 'opus' }, 'vp9'));
    assert.throws(() => verifyVideoMetrics(source, { ...output, bitrateKbps: 4100, acodec: 'opus' }, 'vp9'), /bitrate/);
});

test('sub-three-second clips receive a 50% VBV burst allowance', () => {
    const short = { ...source, durationSec: 2 };
    assert.doesNotThrow(() => verifyVideoMetrics(short, { ...output, durationSec: 2, bitrateKbps: 5600, acodec: 'aac' }, 'hevc'));
    assert.throws(() => verifyVideoMetrics(short, { ...output, durationSec: 2, bitrateKbps: 5900, acodec: 'aac' }, 'hevc'), /bitrate/);
    assert.throws(() => verifyVideoMetrics({ ...source, durationSec: 3 }, { ...output, durationSec: 3, bitrateKbps: 5600, acodec: 'aac' }, 'hevc'), /bitrate/);
});

test('HEVC MOV remuxes receive the source bitrate limit plus audio, with the short-clip allowance', () => {
    const hevc = { ...source, vcodec: 'hevc', bitrateKbps: 5700, moovAtEnd: true };
    assert.doesNotThrow(() => verifyVideoMetrics(hevc, hevc, 'hevc', true));
    assert.throws(() => verifyVideoMetrics(hevc, hevc, 'hevc'), /bitrate/);
    const withAudio = { ...hevc, acodec: 'aac', audioBitrateKbps: 120 };
    assert.doesNotThrow(() => verifyVideoMetrics(hevc, { ...withAudio, bitrateKbps: 6700 }, 'hevc', true));
    assert.throws(() => verifyVideoMetrics(hevc, { ...withAudio, bitrateKbps: 6800 }, 'hevc', true), /bitrate/);
    const short = { ...hevc, durationSec: 2 };
    assert.doesNotThrow(() => verifyVideoMetrics(short, { ...short, bitrateKbps: 8900 }, 'hevc', true));
    assert.throws(() => verifyVideoMetrics(short, { ...short, bitrateKbps: 9100 }, 'hevc', true), /bitrate/);
});
