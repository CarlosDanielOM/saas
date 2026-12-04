import { execFile } from 'node:child_process';
import { resolve } from 'node:path';
import { promisify } from 'node:util';
import { mediaChildEnvironment } from './child_env.js';
import { averageFps, displaySize, MAX_ANIMATION_FRAMES, MAX_ANIMATION_PIXELS, MAX_INPUT_IMAGE_SIDE } from './geometry.js';
import { readMediaHeaders } from './media_headers.js';
import { moovAtEnd } from './moov.js';
import type { MediaProbe } from './types.js';

export interface ProbeOptions {
    /** Hard timeout for ffprobe (API uses 10 s, worker 20 s). */
    timeoutMs: number;
    mimeType?: string;
    fileName?: string;
}

export const MOV_FORMAT = 'mov,mp4,m4a,3gp,3g2,mj2';
const MATROSKA_FORMAT = 'matroska,webm';
const FORMATS = [MOV_FORMAT, MATROSKA_FORMAT, 'avi', 'flv', 'asf', 'gif', 'apng',
    'png_pipe', 'jpeg_pipe', 'bmp_pipe', 'tiff_pipe', 'webp_pipe', 'image2'];
const run = promisify(execFile);

export class MediaProbeError extends Error {
    constructor(public readonly code: 'timeout' | 'unsupported' | 'invalid', message: string) {
        super(message);
        this.name = 'MediaProbeError';
    }
}

interface ProbeStream {
    codec_type: string;
    codec_name?: string;
    profile?: string;
    pix_fmt?: string;
    width?: number;
    height?: number;
    sample_aspect_ratio?: string;
    channels?: number;
    bit_rate?: string;
    avg_frame_rate?: string;
    r_frame_rate?: string;
    duration?: string;
    nb_frames?: string;
    color_transfer?: string;
    color_primaries?: string;
    color_space?: string;
    tags?: Record<string, string>;
    side_data_list?: Array<{ rotation?: number; side_data_type?: string }>;
    disposition?: { attached_pic?: number };
}

type ProbeFormat = { format_name?: string; duration?: string; bit_rate?: string; size?: string; tags?: Record<string, string> };

function positive(value: unknown): number | undefined {
    const number = Number(value);
    return Number.isFinite(number) && number > 0 ? number : undefined;
}

function tag(tags: Record<string, string> | undefined, name: string) {
    return Object.entries(tags ?? {}).find(([key]) => key.toLowerCase() === name)?.[1];
}

function containerFor(formatName: string, headers: Awaited<ReturnType<typeof readMediaHeaders>>,
    format: ProbeFormat | undefined, options: ProbeOptions): MediaProbe['container'] {
    if (formatName === MOV_FORMAT) {
        const brand = (headers.isoBrand ?? tag(format?.tags, 'major_brand'))?.trim();
        if (brand === 'qt' || (!brand && (/\.mov$/i.test(options.fileName ?? '') || /^(video\/quicktime|video\/mov)$/i.test(options.mimeType ?? '')))) return 'mov';
        return brand && /^(3g|mj|M4A)/i.test(brand) ? 'other' : 'mp4';
    }
    if (formatName === MATROSKA_FORMAT) return headers.ebmlType ?? 'matroska';
    if (formatName === 'avi' || formatName === 'flv' || formatName === 'asf' || formatName === 'gif' || formatName === 'apng') return formatName;
    return 'image';
}

/** Safe, bounded ffprobe of a local file. */
export async function probeMediaFile(path: string, options: ProbeOptions): Promise<MediaProbe> {
    return probe(path, options, 'file,pipe');
}

export async function probeWorkerFile(path: string, options: ProbeOptions, signal: AbortSignal): Promise<MediaProbe> {
    return probe(path, options, 'file', signal);
}

async function probe(path: string, options: ProbeOptions, protocols: string, jobSignal?: AbortSignal): Promise<MediaProbe> {
    const deadline = AbortSignal.timeout(options.timeoutMs);
    const signal = jobSignal ? AbortSignal.any([deadline, jobSignal]) : deadline;
    const input = resolve(path);
    try {
        signal.throwIfAborted();
        if (options.mimeType?.toLowerCase() === 'image/svg+xml' || /\.svgz?$/i.test(options.fileName ?? '')) {
            throw new MediaProbeError('unsupported', 'SVG has no optimized copy');
        }
        const headers = await readMediaHeaders(input, signal);
        if (headers.playlist) throw new MediaProbeError('unsupported', 'Playlists are not supported');
        const { width, height, frames, animated, alpha, frameDurationsMs } = headers;
        const headerContainer = headers.imageFormat === 'gif' ? 'gif' : headers.imageFormat === 'png' && animated ? 'apng' : 'image';
        const headerFormat = headers.imageFormat === 'webp' ? 'webp_pipe' : headerContainer === 'image' ? 'png_pipe' : headerContainer;
        const animationDuration = animated ? positive(frameDurationsMs?.reduce((total, ms) => total + ms / 1000, 0)) : undefined;
        // ffmpeg cannot decode animated WebP. Header facts also keep enormous images out of its probe decoder.
        if ((headers.imageFormat === 'webp' && animated) || (width && height &&
            (width > MAX_INPUT_IMAGE_SIDE || height > MAX_INPUT_IMAGE_SIDE ||
            (frames ?? 0) > MAX_ANIMATION_FRAMES || (animated && width * height * (frames ?? 0) > MAX_ANIMATION_PIXELS)))) {
            return { formatName: headerFormat, container: headerContainer, vcodec: headers.imageFormat,
                width, height, alpha, animated, frames, durationSec: animationDuration, frameDurationsMs, probedAt: new Date() };
        }
        const { stdout } = await run('ffprobe', [
            '-v', 'error', '-protocol_whitelist', protocols, '-format_whitelist', FORMATS.join(','),
            '-enable_drefs', '0', '-threads', '4', '-max_streams', '64', '-max_pixels', String(MAX_INPUT_IMAGE_SIDE ** 2),
            '-show_entries', 'format=format_name,duration,bit_rate,size:format_tags=major_brand:' +
                'stream=codec_type,codec_name,profile,pix_fmt,width,height,sample_aspect_ratio,channels,bit_rate,avg_frame_rate,r_frame_rate,duration,nb_frames,color_transfer,color_primaries,color_space:' +
                'stream_disposition=attached_pic:stream_tags=rotate,alpha_mode:stream_side_data=rotation,side_data_type',
            '-of', 'json', '-i', input,
        ], { signal, env: jobSignal ? mediaChildEnvironment() : undefined, killSignal: 'SIGKILL', maxBuffer: 2 * 1024 * 1024 });
        const { streams = [], format } = JSON.parse(stdout) as { streams?: ProbeStream[]; format?: ProbeFormat };
        const formatName = format?.format_name;
        if (!formatName || !FORMATS.includes(formatName)) throw new MediaProbeError('unsupported', 'Unsupported media container');
        const video = streams.find(stream => stream.codec_type === 'video' && !stream.disposition?.attached_pic);
        const audio = streams.find(stream => stream.codec_type === 'audio');
        if (!video && !audio) throw new MediaProbeError('invalid', 'No playable stream');
        const codedWidth = positive(video?.width) ?? width;
        const codedHeight = positive(video?.height) ?? height;
        const rawRotation = video?.side_data_list?.find(data => Number.isFinite(data.rotation))?.rotation ?? Number(tag(video?.tags, 'rotate') ?? 0);
        const rotation = Number.isFinite(rawRotation) ? (Math.round(rawRotation / 90) * 90 % 360 + 360) % 360 : 0;
        const size = codedWidth && codedHeight ? displaySize(codedWidth, codedHeight, video?.sample_aspect_ratio, rotation) : {};
        const durationSec = animationDuration ?? (formatName === 'apng' || headers.imageFormat ? undefined : positive(format?.duration) ?? positive(video?.duration));
        const transfer = video?.color_transfer;
        const audioBitrate = positive(audio?.bit_rate);
        const hasDolbyVision = video?.side_data_list?.some(data => data.side_data_type?.includes('DOVI')) ?? false;
        return {
            formatName, container: containerFor(formatName, headers, format, options),
            vcodec: video?.codec_name, vprofile: video?.profile, pixFmt: video?.pix_fmt,
            acodec: audio?.codec_name, aprofile: audio?.profile, achannels: positive(audio?.channels),
            audioBitrateKbps: audioBitrate === undefined ? undefined : audioBitrate / 1000,
            ...size, codedWidth, codedHeight, rotation,
            fps: averageFps(video?.avg_frame_rate, video?.r_frame_rate),
            bitrateKbps: (positive(format?.bit_rate) ?? (durationSec ? Number(format?.size) * 8 / durationSec : NaN)) / 1000 || undefined,
            durationSec, moovAtEnd: formatName === MOV_FORMAT ? await moovAtEnd(input) : undefined,
            alpha: Boolean(alpha || tag(video?.tags, 'alpha_mode') === '1' || /^(yuva|rgba|argb|abgr|bgra|ya|gbrap|ayuv|vuya)/.test(video?.pix_fmt ?? '')),
            hdr: transfer === 'smpte2084' || transfer === 'arib-std-b67', hasDolbyVision,
            colorTransfer: transfer, colorPrimaries: video?.color_primaries, colorSpace: video?.color_space,
            frames: frames ?? positive(video?.nb_frames), animated, frameDurationsMs, probedAt: new Date(),
        };
    } catch (error) {
        jobSignal?.throwIfAborted();
        if (deadline.aborted) throw new MediaProbeError('timeout', 'Media probe timed out');
        if (error instanceof MediaProbeError) throw error;
        const stderr = (error as { stderr?: string }).stderr;
        if (stderr && /not on whitelist/i.test(stderr)) throw new MediaProbeError('unsupported', 'Unsupported media container');
        // Runtime errors (missing binary, I/O failure) must reach the worker retry path.
        if ((error as NodeJS.ErrnoException).code === 'ENOENT' || (error as NodeJS.ErrnoException).code === 'EIO') throw error;
        throw new MediaProbeError('invalid', 'Could not read the media file');
    }
}
