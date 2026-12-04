export const VIDEO_LONG_SIDE = 1920;
export const VIDEO_SHORT_SIDE = 1080;
export const MAX_INPUT_VIDEO_LONG_SIDE = 3840;
export const MAX_INPUT_VIDEO_SHORT_SIDE = 2160;
export const MAX_INPUT_VIDEO_SECONDS = 600;
export const MAX_INPUT_IMAGE_SIDE = 8192;
export const MAX_ANIMATION_FRAMES = 1000;
export const MAX_ANIMATION_PIXELS = 400_000_000;
export const MAX_VIDEO_FPS = 30.5;
export const MAX_VIDEO_KBPS = 6000;

export function rational(value?: string): number | undefined {
    if (!value) return undefined;
    const [numerator, denominator = '1'] = value.split(/[:/]/);
    const rate = Number(numerator) / Number(denominator);
    return Number.isFinite(rate) && rate > 0 ? rate : undefined;
}

export function averageFps(average?: string, nominal?: string): number | undefined {
    const fps = rational(average);
    if (fps !== undefined) return fps;
    if (average && average !== '0/0') return undefined;
    const fallback = rational(nominal);
    return fallback !== undefined && fallback <= 120 ? fallback : undefined;
}

export function targetFps(fps?: number): 25 | 30 | undefined {
    if (fps === undefined || fps <= MAX_VIDEO_FPS) return undefined;
    return fps >= 49 && fps <= 51 ? 25 : 30;
}

export function displaySize(width: number, height: number, sar: string | undefined, rotation: number) {
    const displayWidth = width * (rational(sar) ?? 1);
    return rotation === 90 || rotation === 270
        ? { width: height, height: displayWidth }
        : { width: displayWidth, height };
}

export function exceedsBox(width: number, height: number, long: number, short: number): boolean {
    return Math.max(width, height) > long || Math.min(width, height) > short;
}

export function targetSize(width: number, height: number, image = false) {
    const maxWidth = !image && height > width ? VIDEO_SHORT_SIDE : VIDEO_LONG_SIDE;
    const maxHeight = !image && height > width ? VIDEO_LONG_SIDE : VIDEO_SHORT_SIDE;
    const scale = Math.min(1, maxWidth / width, maxHeight / height);
    // WebP supports odd and one-pixel sides; only the 4:2:0 video outputs require even dimensions.
    const step = image ? 1 : 2;
    return {
        width: Math.floor((width * scale + 1e-8) / step) * step,
        height: Math.floor((height * scale + 1e-8) / step) * step,
    };
}
