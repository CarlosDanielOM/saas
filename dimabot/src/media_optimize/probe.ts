// CONTRACT STUB: implemented by the media-optimize worker task. Signatures are fixed; see MEDIA_OPTIMIZE.md.
import type { MediaProbe } from './types.js';

export interface ProbeOptions {
    /** Hard timeout for ffprobe (API uses 10 s, worker 20 s). */
    timeoutMs: number;
    /** Original MIME type and file name as uploaded; used for container hints and image/animation detection. */
    mimeType?: string;
    fileName?: string;
}

/**
 * Safe, bounded ffprobe of a local file (`-protocol_whitelist file,pipe`, `-enable_drefs 0`, no shell,
 * `maxBuffer` 2 MiB, format allowlist). Throws `MediaProbeError` with code 'timeout' | 'unsupported' | 'invalid'.
 */
export async function probeMediaFile(_path: string, _options: ProbeOptions): Promise<MediaProbe> {
    throw new MediaProbeError('invalid', 'probeMediaFile not implemented yet');
}

export class MediaProbeError extends Error {
    constructor(public readonly code: 'timeout' | 'unsupported' | 'invalid', message: string) {
        super(message);
        this.name = 'MediaProbeError';
    }
}
