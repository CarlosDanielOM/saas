import { describe, expect, it } from 'vitest';
import { exceedsObsVideoLimits, getTriggerUploadIssue, isMovUpload, mergeOptimizeStates, optimizeBadge, readOptimizeSummary, triggerUploadMediaType, type MediaLibraryItem } from './triggers.model';

const MB = 1024 * 1024;
const file = (name: string, type: string) => ({ name, type });

describe('what can be uploaded for triggers', () => {
  it('refuses HEIC photos by type or by name', () => {
    expect(getTriggerUploadIssue(file('IMG_0001.HEIC', 'image/heic'))).toBe('heic');
    expect(getTriggerUploadIssue(file('IMG_0002.heic', ''))).toBe('heic');
    expect(getTriggerUploadIssue(file('IMG_0003.HEIF', 'image/heif'))).toBe('heic');
  });
  it('asks before uploading an iPhone video (MOV), whatever type the browser reports for it', () => {
    expect(getTriggerUploadIssue(file('IMG_0004.MOV', 'video/quicktime'))).toBe('mov');
    expect(getTriggerUploadIssue(file('clip.mov', 'video/mov'))).toBe('mov');
    expect(getTriggerUploadIssue(file('IMG_0005.mov', ''))).toBe('mov');
    expect(getTriggerUploadIssue(file('IMG_0006.MOV', 'application/octet-stream'))).toBe('mov');
    // Some browsers report an iPhone .mov as MP4: the name still counts.
    expect(isMovUpload(file('IMG_0007.MOV', 'video/mp4'))).toBe(true);
    expect(getTriggerUploadIssue(file('IMG_0007.MOV', 'video/mp4'))).toBe('mov');
    expect(triggerUploadMediaType(file('IMG_0007.MOV', 'video/mp4'))).toBe('video');
    // A QuickTime type with another name is still a MOV; an MP4 named .mp4 is not.
    expect(isMovUpload(file('clip.mp4', 'video/quicktime'))).toBe(true);
    expect(isMovUpload(file('clip.mp4', 'video/mp4'))).toBe(false);
    expect(isMovUpload(file('movie.mov.mp4', 'video/mp4'))).toBe(false);
  });
  it('refuses types OBS cannot play and accepts the usual ones', () => {
    for (const [name, type] of [['logo.svg', 'image/svg+xml'], ['scan.tiff', 'image/tiff'], ['clip.avi', 'video/x-msvideo'], ['clip.mp4', '']]) {
      expect(getTriggerUploadIssue(file(name, type))).toBe('unsupported');
    }
    for (const [name, type] of [['a.png', 'image/png'], ['a.gif', 'image/gif'], ['a.mp4', 'video/mp4'], ['a.webm', 'video/webm'], ['a.mp3', 'audio/mpeg']]) {
      expect(getTriggerUploadIssue(file(name, type))).toBeNull();
    }
  });
  it('counts a MOV without a type as a video', () => {
    expect(triggerUploadMediaType(file('IMG_0005.mov', ''))).toBe('video');
    expect(triggerUploadMediaType(file('a.gif', 'image/gif'))).toBe('gif');
    expect(triggerUploadMediaType(file('a.png', 'image/png'))).toBe('image');
    expect(triggerUploadMediaType(file('a.mp3', 'audio/mpeg'))).toBe('audio');
    expect(triggerUploadMediaType(file('a.bin', ''))).toBeNull();
  });
});

describe('videos heavier than OBS plays reliably', () => {
  it('goes by the long and short side, in either orientation', () => {
    expect(exceedsObsVideoLimits({ width: 1920, height: 1080, duration: 10 }, 1 * MB)).toBe(false);
    expect(exceedsObsVideoLimits({ width: 1080, height: 1920, duration: 10 }, 1 * MB)).toBe(false);
    expect(exceedsObsVideoLimits({ width: 1080, height: 1080, duration: 10 }, 1 * MB)).toBe(false);
    expect(exceedsObsVideoLimits({ width: 1440, height: 1440, duration: 10 }, 1 * MB)).toBe(true);
    expect(exceedsObsVideoLimits({ width: 2560, height: 1440, duration: 10 }, 1 * MB)).toBe(true);
    expect(exceedsObsVideoLimits({ width: 1440, height: 2560, duration: 10 }, 1 * MB)).toBe(true);
  });
  it('goes by the average bitrate (size × 8 / length) over 6 Mbps', () => {
    expect(exceedsObsVideoLimits({ width: 1080, height: 1080, duration: 20 }, 29 * MB)).toBe(true); // the 11.6 Mbps Moon clip
    expect(exceedsObsVideoLimits({ width: 1080, height: 1080, duration: 20 }, 10 * MB)).toBe(false);
    expect(exceedsObsVideoLimits({ width: 1280, height: 720, duration: Number.POSITIVE_INFINITY }, 90 * MB)).toBe(false);
    expect(exceedsObsVideoLimits({ width: 1280, height: 720, duration: 0 }, 90 * MB)).toBe(false);
  });
});

describe('optimization badges', () => {
  it('shows "optimizing" while copies are made and "saved" for a copy at least 1 MB smaller', () => {
    expect(optimizeBadge({ status: 'pending', reasons: [], originalBytes: 0 })).toEqual({ state: 'working' });
    expect(optimizeBadge({ status: 'running', reasons: ['bitrate'], originalBytes: 29 * MB })).toEqual({ state: 'working' });
    expect(optimizeBadge({ status: 'done', reasons: [], originalBytes: 29 * MB, optimizedBytes: 12 * MB })).toEqual({ state: 'saved', savedBytes: 17 * MB });
    expect(optimizeBadge({ status: 'done', reasons: [], originalBytes: 2 * MB, optimizedBytes: 1.5 * MB })).toBeNull();
    expect(optimizeBadge({ status: 'done', reasons: [], originalBytes: 2 * MB })).toBeNull();
  });
  it('shows nothing for skipped, failed, unknown or missing states', () => {
    for (const status of ['skipped', 'failed', 'unknown'] as const) expect(optimizeBadge({ status, reasons: [], originalBytes: 9 * MB, optimizedBytes: 1 })).toBeNull();
    expect(optimizeBadge(undefined)).toBeNull();
  });
  it('reads the API summary defensively', () => {
    expect(readOptimizeSummary(undefined)).toBeUndefined();
    expect(readOptimizeSummary('done')).toBeUndefined();
    expect(readOptimizeSummary({ status: 'weird', reasons: ['fps', 3], originalBytes: '12', optimizedBytes: null })).toEqual({ status: 'unknown', reasons: ['fps'], originalBytes: 12 });
    expect(readOptimizeSummary({ status: 'done', reasons: [], originalBytes: 20, optimizedBytes: 5 })).toEqual({ status: 'done', reasons: [], originalBytes: 20, optimizedBytes: 5 });
  });
});

describe('refreshing optimize states', () => {
  const item = (id: string, status?: 'pending' | 'done'): MediaLibraryItem => ({
    _id: id, assetID: 'a' + id, relationType: 'owner_upload', localAlias: null, quotaBytesCharged: 0, assetScope: 'private',
    mediaType: 'video', isActive: true, createdAt: '', updatedAt: '',
    asset: { _id: 'a' + id, ownerChannelID: '1', ownerChannelName: 'x', displayName: id, fileName: id, extension: 'mp4', mimeType: 'video/mp4',
      mediaType: 'video', bytes: 1, storageUrl: '', playbackUrl: '', scope: 'private', marketplaceStatus: 'not_listed', createdAt: '', updatedAt: '',
      ...(status ? { optimize: { status, reasons: [], originalBytes: 1 } } : {}) }
  });
  it('updates only the optimize states of rows already on screen', () => {
    const shown = [item('1', 'pending'), item('2')];
    const merged = mergeOptimizeStates(shown, [item('1', 'done'), item('3', 'pending')])!;
    expect(merged.map(entry => entry._id)).toEqual(['1', '2']);
    expect(merged[0].asset?.optimize?.status).toBe('done');
    expect(merged[1]).toBe(shown[1]);
  });
  it('reports no change when nothing moved', () => {
    expect(mergeOptimizeStates([item('1', 'pending')], [item('1', 'pending')])).toBeNull();
  });
});
