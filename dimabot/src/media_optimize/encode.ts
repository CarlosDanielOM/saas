import { open, stat } from 'node:fs/promises';
import type { MediaOptimizePlan } from './classify.js';
import { encodeTimeoutMs, MAX_OUTPUT_BYTES, runFfmpeg } from './ffmpeg.js';
import { exceedsBox, MAX_VIDEO_KBPS, VIDEO_LONG_SIDE, VIDEO_SHORT_SIDE } from './geometry.js';
import { readMediaHeaders } from './media_headers.js';
import { probeWorkerFile } from './probe.js';
import { ENCODE_MARKER, encodeArgs, ffmpegInput, VARIANT_FILE } from './recipe.js';
import type { MediaProbe } from './types.js';
import { webmCuesAtFront } from './webm.js';

interface EncodedFile {
    bytes: number;
    width: number;
    height: number;
    alpha: boolean;
}

/** ANMF stores integer milliseconds. FFmpeg's WebP encoder estimates the last frame duration. */
async function preserveAnimationTiming(path: string, probe: MediaProbe, offsets: number[], actual: number[], signal: AbortSignal) {
    let time = 0;
    const intended = probe.frameDurationsMs?.map(delay => {
        const start = Math.round(time);
        time += delay;
        return Math.round(time) - start;
    });
    if (!intended || intended.length !== offsets.length || intended.some(ms => ms < 0 || ms > 0xffffff)) return false;
    if (intended.every((ms, index) => ms === actual[index])) return true;
    const file = await open(path, 'r+');
    try {
        const delay = Buffer.alloc(3);
        for (let index = 0; index < offsets.length; index++) {
            signal.throwIfAborted();
            if (intended[index] === actual[index]) continue;
            delay.writeUIntLE(intended[index], 0, 3);
            if ((await file.write(delay, 0, 3, offsets[index])).bytesWritten !== 3) throw new Error('Could not write WebP frame duration');
        }
        return true;
    } finally {
        await file.close();
    }
}

async function hasTransparency(path: string, probe: MediaProbe, signal: AbortSignal): Promise<boolean> {
    let transparent = false;
    let tail = '';
    await runFfmpeg([...ffmpegInput(path, probe), '-map', '0:V:0', '-an', '-sn', '-dn',
        '-vf', 'alphaextract,scale=in_range=full:out_range=full,format=yuv444p,signalstats,metadata=print:key=lavfi.signalstats.YMIN:file=-',
        '-metadata', ENCODE_MARKER, '-threads:v', '1', '-f', 'null', '-'], {
        signal, timeoutMs: encodeTimeoutMs(probe.durationSec),
        readStdout(chunk) {
            if (transparent) return;
            const lines = (tail + chunk.toString()).split('\n');
            tail = lines.pop()?.slice(-256) ?? '';
            transparent = lines.some(line => {
                const minimum = /^lavfi\.signalstats\.YMIN=(\d+)$/.exec(line)?.[1];
                return minimum !== undefined && Number(minimum) < 255;
            });
        },
    });
    return transparent;
}

async function verifyVideo(path: string, source: MediaProbe, output: MediaProbe, kind: 'h264' | 'hevc' | 'vp9', signal: AbortSignal) {
    if (!output.width || !output.height || exceedsBox(output.width, output.height, VIDEO_LONG_SIDE, VIDEO_SHORT_SIDE)) {
        throw new Error('Encoded video exceeds the display size limit');
    }
    if (output.vcodec !== VARIANT_FILE[kind].codec || output.fps === undefined || output.fps > 30.5 ||
        output.bitrateKbps === undefined || output.bitrateKbps > MAX_VIDEO_KBPS * 1.1) {
        throw new Error('Encoded video failed codec, frame rate or bitrate validation');
    }
    const duration = output.durationSec;
    if (duration === undefined || (source.durationSec !== undefined && Math.abs(duration - source.durationSec) > source.durationSec * 0.02)) {
        throw new Error(`Encoded video duration ${duration} differs from source duration ${source.durationSec}`);
    }
    const indexed = kind === 'vp9' ? output.container === 'webm' && await webmCuesAtFront(path) : output.container === 'mp4' && output.moovAtEnd === false;
    if (!indexed) throw new Error('Encoded video is missing its front index');
    if (output.hdr || output.hasDolbyVision) throw new Error('Encoded video still carries HDR metadata');
    if (source.alpha && (!output.alpha || !await hasTransparency(path, output, signal))) throw new Error('Encoded video lost transparency');
    return { width: output.width, height: output.height, alpha: Boolean(output.alpha) };
}

export async function encodeVariant(input: string, output: string, probe: MediaProbe, copy: MediaOptimizePlan['copies'][number],
    signal: AbortSignal): Promise<EncodedFile | null> {
    await runFfmpeg(encodeArgs(input, output, probe, copy), { output, signal, timeoutMs: encodeTimeoutMs(probe.durationSec) });
    const { size: bytes } = await stat(output);
    if (!bytes || bytes > MAX_OUTPUT_BYTES) throw new Error('Invalid encoded file size');
    if (copy.kind === 'webp' && bytes >= (await stat(input)).size) return null;
    const outputProbe = await probeWorkerFile(output, { timeoutMs: 20_000 }, signal);
    if (copy.kind !== 'webp') return { bytes, ...await verifyVideo(output, probe, outputProbe, copy.kind, signal) };

    const { width, height, alpha } = outputProbe;
    if (outputProbe.vcodec !== 'webp' || !width || !height || width > VIDEO_LONG_SIDE || height > VIDEO_SHORT_SIDE || (probe.alpha && !alpha)) {
        throw new Error('Encoded WebP failed codec, geometry or alpha validation');
    }
    if (probe.animated) {
        if (!outputProbe.animated || outputProbe.frames !== probe.frames) return null;
        const { webpDurationOffsets, frameDurationsMs } = await readMediaHeaders(output, signal);
        if (!await preserveAnimationTiming(output, probe, webpDurationOffsets ?? [], frameDurationsMs ?? [], signal)) return null;
    }
    return { bytes, width, height, alpha: Boolean(alpha) };
}
