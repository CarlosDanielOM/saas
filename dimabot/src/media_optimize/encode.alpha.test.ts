import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { mock, test } from 'node:test';
import type { MediaProbe } from './types.js';

const source: MediaProbe = { formatName: 'matroska,webm', container: 'webm', vcodec: 'vp9', width: 640,
    height: 480, fps: 25, durationSec: 8, alpha: true, bitrateKbps: 1200, probedAt: new Date() };

let outputProbe: MediaProbe;
let sourceMinimum: number;
let outputMinimum: number;
let input: string;
const decoded: string[] = [];

mock.module('./ffmpeg.js', { namedExports: {
    MAX_OUTPUT_BYTES: 500_000_000,
    encodeTimeoutMs: () => 120_000,
    async runFfmpeg(args: string[], options: { output?: string; readStdout?: (chunk: Buffer) => void }) {
        if (options.output) {
            await writeFile(options.output, 'encoded video fixture');
            return;
        }
        const path = args[args.indexOf('-i') + 1];
        decoded.push(path);
        assert(options.readStdout);
        options.readStdout(Buffer.from(`lavfi.signalstats.YMIN=${path === input ? sourceMinimum : outputMinimum}\n`));
    },
} });
mock.module('./probe.js', { namedExports: {
    MOV_FORMAT: 'mov,mp4,m4a,3gp,3g2,mj2',
    probeWorkerFile: async () => outputProbe,
} });
mock.module('./webm.js', { namedExports: { webmCuesAtFront: async () => true } });
const { encodeVariant } = await import('./encode.js');

test('opaque alpha can be discarded but transparency must survive encoding', async t => {
    const directory = await mkdtemp(join(process.env.MEDIA_OPTIMIZE_TEST_TMP ?? tmpdir(), 'media-alpha-'));
    t.after(() => rm(directory, { recursive: true }));
    input = join(directory, 'original.webm');
    const output = join(directory, 'encoded.webm');
    const signal = new AbortController().signal;
    const encode = () => encodeVariant(input, output, source, { kind: 'vp9', remux: false }, signal);

    outputProbe = { ...source, alpha: false };
    sourceMinimum = 255;
    assert.equal((await encode())?.alpha, false);
    assert.deepEqual(decoded.splice(0), [input]);

    outputProbe = source;
    outputMinimum = 255;
    assert(await encode());
    assert.deepEqual(decoded.splice(0), [output, input]);

    sourceMinimum = 128;
    await assert.rejects(encode(), /lost transparency/);
    assert.deepEqual(decoded.splice(0), [output, input]);

    outputProbe = { ...source, alpha: false };
    await assert.rejects(encode(), /lost transparency/);
    assert.deepEqual(decoded.splice(0), [input]);

    outputProbe = source;
    outputMinimum = 128;
    assert.equal((await encode())?.alpha, true);
    assert.deepEqual(decoded, [output]);
});
