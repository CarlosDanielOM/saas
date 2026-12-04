import { exceedsObsVideoLimits, type VideoFacts } from './triggers.model';

/**
 * Reads a picked video's display size and length in the browser, within `timeoutMs`. Null when the browser can't read
 * it (an iPhone HEVC video in a browser without HEVC, a broken file) or takes too long: unknown never blocks an upload.
 * The temporary object URL is always revoked.
 */
export function readVideoFacts(file: Blob, timeoutMs = 3000): Promise<VideoFacts | null> {
  return new Promise(resolve => {
    if (typeof document === 'undefined' || typeof URL.createObjectURL !== 'function') { resolve(null); return; }
    const video = document.createElement('video');
    const url = URL.createObjectURL(file);
    let done = false;
    const finish = (facts: VideoFacts | null) => {
      if (done) return;
      done = true; clearTimeout(timer);
      video.removeAttribute('src'); video.load(); URL.revokeObjectURL(url);
      resolve(facts);
    };
    const timer = setTimeout(() => finish(null), timeoutMs);
    video.addEventListener('loadedmetadata', () => finish(video.videoWidth > 0 && video.videoHeight > 0
      ? { width: video.videoWidth, height: video.videoHeight, duration: video.duration } : null), { once: true });
    video.addEventListener('error', () => finish(null), { once: true });
    video.preload = 'metadata'; video.muted = true; video.src = url;
  });
}

/** Whether to tell the streamer we'll make a 1080p/30 copy for OBS (false when the video can't be read). */
export async function needsObsVideoCopy(file: File): Promise<boolean> {
  const facts = await readVideoFacts(file);
  return !!facts && exceedsObsVideoLimits(facts, file.size);
}
