import { canCopyMp4Audio, type MediaOptimizePlan } from './classify.js';
import { targetFps, targetSize } from './geometry.js';
import { MOV_FORMAT } from './probe.js';
import type { MediaProbe, MediaVariantKind } from './types.js';

export const ENCODE_MARKER = 'comment=dima-media-optimize';
export const VARIANT_FILE = {
    h264: { ext: 'mp4', mimeType: 'video/mp4', codec: 'h264' },
    hevc: { ext: 'mp4', mimeType: 'video/mp4', codec: 'hevc' },
    vp9: { ext: 'webm', mimeType: 'video/webm', codec: 'vp9' },
    webp: { ext: 'webp', mimeType: 'image/webp', codec: 'webp' },
} satisfies Record<MediaVariantKind, { ext: string; mimeType: string; codec: string }>;

export const VIDEO_BITRATE_CAP_KBPS = { h264: 5600, hevc: 3800, vp9: 3600 } as const;
export const AUDIO_BITRATE_KBPS = { aac: 160, opus: 128 } as const;

export function ffmpegInput(path: string, probe: MediaProbe): string[] {
    const args = ['-protocol_whitelist', 'file,pipe', '-format_whitelist', probe.formatName, '-threads', '4'];
    if (probe.formatName === MOV_FORMAT) args.push('-enable_drefs', '0');
    if (probe.alpha && probe.vcodec === 'vp8') args.push('-c:v', 'libvpx');
    if (probe.alpha && probe.vcodec === 'vp9') args.push('-c:v', 'libvpx-vp9');
    if (probe.container === 'gif') args.push('-min_delay', '0');
    return [...args, '-i', path];
}

const codecs = {
    h264: ['-c:v', 'libx264', '-preset', 'slow', '-crf', '20', '-maxrate', `${VIDEO_BITRATE_CAP_KBPS.h264}k`, '-bufsize', '11200k', '-profile:v', 'high'],
    hevc: ['-c:v', 'libx265', '-preset', 'medium', '-crf', '24', '-x265-params', `vbv-maxrate=${VIDEO_BITRATE_CAP_KBPS.hevc}:vbv-bufsize=7600:pools=6:frame-threads=2`],
    vp9: ['-c:v', 'libvpx-vp9', '-deadline', 'good', '-cpu-used', '4', '-row-mt', '1', '-crf', '32', '-b:v', `${VIDEO_BITRATE_CAP_KBPS.vp9}k`],
};

function hdrFilters(probe: MediaProbe): string[] {
    const first = ['t=linear', 'npl=100'];
    if (!probe.colorPrimaries || probe.colorPrimaries === 'unknown') first.push('pin=bt2020');
    if (!probe.colorSpace || probe.colorSpace === 'unknown') first.push('min=bt2020nc');
    if (probe.colorTransfer === 'smpte2084' || probe.colorTransfer === 'arib-std-b67') first.push(`tin=${probe.colorTransfer}`);
    // Remove source HDR metadata from the SDR frames while preserving the original in storage.
    const oddSize = (probe.codedWidth ?? probe.width ?? 0) % 2 || (probe.codedHeight ?? probe.height ?? 0) % 2;
    return [`zscale=${first.join(':')}`, 'format=gbrpf32le', 'zscale=p=bt709', 'tonemap=hable:desat=0',
        'zscale=t=bt709:m=bt709:r=tv', oddSize ? 'format=yuv444p' : 'format=yuv420p', ...dropHdrSideData()];
}

function dropHdrSideData(): string[] {
    return ['MASTERING_DISPLAY_METADATA', 'CONTENT_LIGHT_LEVEL', 'DYNAMIC_HDR_PLUS', 'DYNAMIC_HDR_VIVID',
        'DOVI_RPU_BUFFER', 'DOVI_METADATA', 'AMBIENT_VIEWING_ENVIRONMENT'].map(type => `sidedata=mode=delete:type=${type}`);
}

export function encodeArgs(input: string, output: string, probe: MediaProbe, copy: MediaOptimizePlan['copies'][number]): string[] {
    const { kind, remux } = copy;
    const image = kind === 'webp';
    const hdrAlpha = kind === 'vp9' && !remux && probe.hdr && probe.alpha;
    const args = ffmpegInput(input, probe);
    if (!hdrAlpha) args.push('-map', '0:V:0');
    args.push('-sn', '-dn', '-map_chapters', '-1', '-map_metadata', '-1');
    if (image) args.push('-an');
    else args.push('-map', '0:a:0?');

    if (remux) {
        args.push('-c:v', 'copy');
    } else {
        const { width, height } = targetSize(probe.width!, probe.height!, image);
        if (!width || !height) throw new Error('Media is too narrow for the output pixel format');
        const filters: string[] = [];
        if (!image && probe.hdr && !hdrAlpha) filters.push(...hdrFilters(probe));
        else if (!image && probe.hasDolbyVision) filters.push(...dropHdrSideData());
        // FFmpeg autorotates before the user filter chain, so scale takes the display orientation.
        filters.push(`scale=${width}:${height}`, 'setsar=1');
        const fps = image ? undefined : targetFps(probe.fps);
        if (fps) filters.push(`fps=${fps}`);
        if (hdrAlpha) {
            // Tone mapping uses RGB without alpha. Keep the decoded mask alongside it until the merge.
            const color = hdrFilters(probe).join(',');
            args.push('-filter_complex', `[0:V:0]split=2[color][mask];[color]${color}[sdr];[mask]alphaextract[alpha];` +
                `[sdr][alpha]alphamerge,${filters.join(',')}[video]`, '-map', '[video]');
        } else {
            args.push('-vf', filters.join(','));
        }
        args.push('-fps_mode', fps ? 'cfr' : 'passthrough',
            '-enc_time_base', image ? '1:1000' : fps ? 'filter' : 'demux', '-threads:v', '6');
        if (image) {
            args.push('-c:v', probe.animated ? 'libwebp_anim' : 'libwebp', '-quality', '80', '-loop', '0');
            if (!probe.animated) args.push('-frames:v', '1');
        } else {
            args.push(...codecs[kind], '-pix_fmt', probe.alpha && kind === 'vp9' ? 'yuva420p' : 'yuv420p');
            if (probe.alpha && kind === 'vp9') args.push('-auto-alt-ref', '0');
            if (probe.hdr || probe.hasDolbyVision || !probe.colorPrimaries || probe.colorPrimaries === 'unknown') args.push('-color_primaries', 'bt709');
            if (probe.hdr || probe.hasDolbyVision || !probe.colorTransfer || probe.colorTransfer === 'unknown') args.push('-color_trc', 'bt709');
            if (probe.hdr || probe.hasDolbyVision || !probe.colorSpace || probe.colorSpace === 'unknown') args.push('-colorspace', 'bt709');
        }
    }

    if (!image && probe.acodec) {
        if (kind === 'vp9') args.push('-c:a', 'libopus', '-b:a', `${AUDIO_BITRATE_KBPS.opus}k`, '-ac', '2');
        else if (canCopyMp4Audio(probe)) args.push('-c:a', 'copy');
        else args.push('-c:a', 'aac', '-b:a', `${AUDIO_BITRATE_KBPS.aac}k`, '-ac', '2');
    }
    if (kind === 'h264' || kind === 'hevc') args.push('-movflags', '+faststart');
    if (kind === 'hevc') args.push('-tag:v', 'hvc1');
    if (kind === 'vp9') args.push('-cues_to_front', '1');
    return [...args, '-metadata', ENCODE_MARKER, output];
}
