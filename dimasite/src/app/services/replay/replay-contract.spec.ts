import { describe, expect, it } from 'vitest';

import {
  REPLAY_LIMITS,
  isReplaySessionId,
  isValidReplayBatch,
  isValidReplayFrame,
  normalizeBox,
  normalizePoint,
  parseReplayPreference,
  replayBatchBytes,
  replayPageFor,
  replayPreferenceAllowsRecording,
  replaySessionIdFromBytes,
  scrollPercent,
  type ReplayFrame
} from './replay-contract';

const owner = { login: 'test', id: '999991' };
const page = (path: string) => replayPageFor(path.split('/').filter(Boolean), owner);

const frame = (extra: Partial<ReplayFrame> = {}): ReplayFrame => ({
  seq: 0, ms: 0, page: 'dashboard', kind: 'open', width: 390, height: 844, x: 0, y: 0, scroll: 0,
  boxes: [{ role: 'panel', x: 0, y: 0, w: 1000, h: 1000 }], ...extra
});

describe('replay pages', () => {
  it('maps own allowlisted dashboard routes, by login or channel id', () => {
    expect(page('/test/dashboard')).toBe('dashboard');
    expect(page('/TEST/dashboard')).toBe('dashboard');
    expect(page('/999991/commands')).toBe('commands');
    expect(page('/test/modules')).toBe('modules');
    expect(page('/test/modules/triggers')).toBe('triggers');
    expect(page('/test/modules/widgets/duel')).toBe('widgets');
    expect(page('/test/modules/widgets/dbd')).toBe('widgets');
    expect(page('/test/modules/analytics')).toBe('analytics');
    expect(page('/test/modules/analytics/timeline')).toBe('timeline');
    expect(page('/test/modules/analytics/follows')).toBe('follows');
    expect(page('/test/modules/follow-defense')).toBe('follow-defense');
    expect(page('/test/modules/library')).toBe('library');
  });

  it('never records private, billing, editor or other channels', () => {
    for (const path of [
      '/test', '/test/profile', '/test/settings', '/test/usage', '/test/credits', '/test/admin-hub', '/test/403',
      '/test/modules/overlays', '/test/modules/app', '/test/modules/ai-personality', '/test/modules/memories',
      '/test/modules/stream-summaries', '/test/modules/clip-recommendations', '/test/modules/widgets/other',
      '/test/modules/analytics/other', '/test/modules/triggers/extra', '/test/dashboard/extra',
      '/someone/dashboard', '/someone/modules/tts', '/login', '/overlays/abc', '/mocks/dev/demo', ''
    ]) {
      expect(page(path), path).toBeNull();
    }
    expect(replayPageFor(['', 'dashboard'], owner)).toBeNull();
    expect(replayPageFor(['test', 'dashboard'], { login: '', id: '' })).toBeNull();
  });
});

describe('replay preference', () => {
  it('accepts only {enabled, version} and treats anything else as off', () => {
    expect(parseReplayPreference({ enabled: true, version: 3 })).toEqual({ enabled: true, version: 3 });
    expect(parseReplayPreference({ enabled: false, version: 0, extra: 1 })).toEqual({ enabled: false, version: 0 });
    expect(parseReplayPreference({ enabled: 'yes', version: 3 })).toBeNull();
    expect(parseReplayPreference({ enabled: true, version: 1.5 })).toBeNull();
    expect(parseReplayPreference({ enabled: true, version: -1 })).toBeNull();
    expect(parseReplayPreference({ error: false, data: { enabled: true, version: 1 } })).toBeNull();
    expect(parseReplayPreference(null)).toBeNull();
    expect(parseReplayPreference([true, 1])).toBeNull();
  });

  it('records only when on with a saved version', () => {
    expect(replayPreferenceAllowsRecording({ enabled: true, version: 1 })).toBe(true);
    expect(replayPreferenceAllowsRecording({ enabled: true, version: 0 })).toBe(false);
    expect(replayPreferenceAllowsRecording({ enabled: false, version: 4 })).toBe(false);
    expect(replayPreferenceAllowsRecording(null)).toBe(false);
  });
});

describe('replay geometry', () => {
  it('normalizes pointer positions and scroll to whole numbers in range', () => {
    expect(normalizePoint(195, 422, 390, 844)).toEqual({ x: 500, y: 500 });
    expect(normalizePoint(-5, 9999, 390, 844)).toEqual({ x: 0, y: 1000 });
    expect(normalizePoint(10, 10, 0, 844)).toEqual({ x: 0, y: 0 });
    expect(scrollPercent(0, 2000, 800)).toBe(0);
    expect(scrollPercent(600, 2000, 800)).toBe(50);
    expect(scrollPercent(5000, 2000, 800)).toBe(100);
    expect(scrollPercent(100, 800, 800)).toBe(0);
  });

  it('clips boxes to the viewport and keeps x + w and y + h within 1000', () => {
    expect(normalizeBox('button', { left: 0, top: 0, right: 390, bottom: 844 }, 390, 844)).toEqual({ role: 'button', x: 0, y: 0, w: 1000, h: 1000 });
    expect(normalizeBox('save', { left: -50, top: 800, right: 100, bottom: 900 }, 390, 844)).toEqual({ role: 'save', x: 0, y: 947, w: 257, h: 53 });
    const edge = normalizeBox('link', { left: 389, top: 843, right: 400, bottom: 900 }, 390, 844);
    expect(edge).not.toBeNull();
    expect(edge!.x).toBeLessThanOrEqual(999);
    expect(edge!.x + edge!.w).toBeLessThanOrEqual(1000);
    expect(edge!.y + edge!.h).toBeLessThanOrEqual(1000);
    expect(edge!.w).toBeGreaterThanOrEqual(1);
    expect(normalizeBox('panel', { left: 0, top: 900, right: 390, bottom: 1000 }, 390, 844)).toBeNull();
    expect(normalizeBox('panel', { left: 400, top: 0, right: 500, bottom: 10 }, 390, 844)).toBeNull();
  });
});

describe('replay sessions and frames', () => {
  it('makes lowercase UUIDv4 session ids', () => {
    const id = replaySessionIdFromBytes(new Uint8Array(16).fill(255));
    expect(isReplaySessionId(id)).toBe(true);
    expect(id).toBe(id.toLowerCase());
    expect(isReplaySessionId(replaySessionIdFromBytes(new Uint8Array(16)))).toBe(true);
    expect(isReplaySessionId('ABCDEFAB-0000-4000-8000-000000000000')).toBe(false);
    expect(isReplaySessionId('not-a-uuid')).toBe(false);
  });

  it('validates frames exactly like the API', () => {
    expect(isValidReplayFrame(frame())).toBe(true);
    expect(isValidReplayFrame({ ...frame(), extra: 1 })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), seq: 600 })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), ms: REPLAY_LIMITS.sessionMs + 1 })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), page: 'profile' })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), kind: 'keydown' })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), x: 1.5 })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), width: 0 })).toBe(false);
    expect(isValidReplayFrame(frame({ boxes: [{ role: 'panel', x: 999, y: 0, w: 2, h: 1 }] }))).toBe(false);
    expect(isValidReplayFrame(frame({ boxes: [{ role: 'panel', x: 0, y: 0, w: 0, h: 1 }] }))).toBe(false);
    expect(isValidReplayFrame({ ...frame(), boxes: [{ role: 'text', x: 0, y: 0, w: 1, h: 1 }] })).toBe(false);
    expect(isValidReplayFrame({ ...frame(), boxes: [{ role: 'panel', x: 0, y: 0, w: 1, h: 1, label: 'x' }] })).toBe(false);
    expect(isValidReplayFrame(frame({ boxes: Array.from({ length: 33 }, () => ({ role: 'panel' as const, x: 0, y: 0, w: 1, h: 1 })) }))).toBe(false);
  });

  it('keeps full batches within 12 frames and 48 KiB', () => {
    const boxes = Array.from({ length: 32 }, (_, i) => ({ role: 'button' as const, x: i, y: 900, w: 100, h: 99 }));
    const frames = Array.from({ length: 12 }, (_, seq) => frame({ seq, ms: seq * 10, kind: 'click', x: 1000, y: 1000, scroll: 100, width: 10000, height: 10000, boxes }));
    const batch = { session: replaySessionIdFromBytes(new Uint8Array(16).fill(7)), version: 1, frames };
    expect(replayBatchBytes(batch)).toBeLessThanOrEqual(REPLAY_LIMITS.batchBytes);
    expect(isValidReplayBatch(batch)).toBe(true);
    expect(isValidReplayBatch({ ...batch, frames: [...frames, frames[0]] })).toBe(false);
    expect(isValidReplayBatch({ ...batch, version: 0 })).toBe(false);
    expect(isValidReplayBatch({ ...batch, frames: [] })).toBe(false);
  });
});
