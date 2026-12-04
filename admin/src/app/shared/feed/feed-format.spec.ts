import { describe, expect, it } from 'vitest';
import type { FeedItem } from '../../services/feed-api.service';
import { feedFacts, feedLine } from './feed-format';

type Data = Record<string, string | number | boolean | null>;
const copyRow = (data: Data, outcome: FeedItem['outcome'] = 'ok', reason: string | null = null, durationMs: number | null = 9000): FeedItem => ({
  id: 'activity:1', at: '2026-12-04T06:00:00.000Z', kind: 'system', name: 'media_copy', outcome, reason,
  channelID: '111', channel: null, actor: null, text: null, credits: null, providerUSD: null, durationMs,
  data, ref: { type: 'activity', id: '1' },
});
const smooth: Data = { kind: 'vp9', page: 'studio', file: 'Moon_meme', eventId: 'alert-1', stepDowns: 0, startMs: 400, stalls: 0, stallMs: 0, dropped: 1, frames: 300, hw: true };

describe('media copy rows (how an OBS page played a trigger file)', () => {
  it('reads like the owner asked: file · copy, then the numbers that are not zero and the page', () => {
    expect(feedLine(copyRow(smooth))).toMatchObject({ title: 'Moon_meme · WebM copy', detail: 'started in 0.4 s · 0.3% frames dropped · Overlay Studio', tone: 'ok', icon: 'play' });
    expect(feedLine(copyRow({ ...smooth, stalls: 2, stallMs: 1300, dropped: 9, frames: 300 }))).toMatchObject({
      title: 'Moon_meme · WebM copy', detail: 'started in 0.4 s · 2 stalls (1.3 s) · 3% frames dropped · Overlay Studio', tone: 'warn' });
    expect(feedLine(copyRow({ ...smooth, kind: 'h264', page: 'trigger', startMs: 0, dropped: 0, hw: false, stepDowns: 1 }))).toMatchObject({
      title: 'Moon_meme · H.264 copy', detail: 'no hardware decode (browser check) · switched copy once · Trigger page', tone: 'ok' });
    expect(feedLine(copyRow({ ...smooth, loadMs: 1200 })).detail).toBe('loaded in 1.2 s · started in 0.4 s · 0.3% frames dropped · Overlay Studio');
    expect(feedLine(copyRow({ ...smooth, loadMs: 20 })).detail, 'an instant load is left out').toBe('started in 0.4 s · 0.3% frames dropped · Overlay Studio');
    expect(feedLine(copyRow({ ...smooth, kind: 'webp', page: 'dimafx', dropped: null, frames: null, hw: null }))).toMatchObject({ title: 'Moon_meme · WebP copy', icon: 'image' });
    expect(feedLine(copyRow({ ...smooth, kind: 'original', file: null })).title).toBe('A trigger file · original');
    expect(feedLine(copyRow({ ...smooth, kind: null })).title).toBe('Moon_meme · copy unknown');
  });
  it('a very short stall reads <0.1 s, never 0.0 s', () => {
    expect(feedLine(copyRow({ ...smooth, stalls: 1, stallMs: 30 })).detail).toBe('started in 0.4 s · 1 stall (<0.1 s) · 0.3% frames dropped · Overlay Studio');
    expect(feedLine(copyRow({ ...smooth, stalls: 1, stallMs: 0 })).detail).toContain('1 stall (<0.1 s)');
    expect(feedLine(copyRow({ ...smooth, stalls: 1, stallMs: 50 })).detail).toContain('1 stall (0.1 s)');
  });
  it('marks laggy plays: a slow start, any stall, more than 5% dropped frames', () => {
    expect(feedLine(copyRow({ ...smooth, startMs: 3200 })).tone).toBe('warn');
    expect(feedLine(copyRow({ ...smooth, dropped: 16, frames: 300 })).tone).toBe('warn');
    expect(feedLine(copyRow({ ...smooth, dropped: 15, frames: 300 })).tone).toBe('ok');
  });
  it('failed and skipped showings', () => {
    expect(feedLine(copyRow({ ...smooth, kind: null, startMs: null, stepDowns: 2, dropped: null, frames: null, hw: null }, 'failed', 'no_start', null)))
      .toMatchObject({ title: "Moon_meme didn't play", detail: 'tried 3 copies · Overlay Studio', tone: 'danger' });
    expect(feedLine(copyRow(smooth, 'failed', 'media_error')).title).toBe('Moon_meme · WebM copy · failed while playing');
    expect(feedLine(copyRow({ ...smooth, kind: null, startMs: null }, 'skipped', 'not_started', null))).toMatchObject({ title: 'Moon_meme stopped before it started', tone: 'muted' });
  });
  it('shows the facts in plain words, without zero counts', () => {
    expect(feedFacts(copyRow({ kind: 'hevc', page: 'dimafx', file: 'Boom', triggerID: 'job_1', stepDowns: 0, loadMs: 800, startMs: 1250, stalls: 1, stallMs: 400, dropped: 0, frames: 240, hw: false }))).toEqual([
      { label: 'Copy', value: 'HEVC', mono: false }, { label: 'Page', value: 'DimaFX', mono: false }, { label: 'File', value: 'Boom', mono: false },
      { label: 'Trigger', value: 'job_1', mono: true }, { label: 'Loaded in', value: '800 ms', mono: false }, { label: 'Started in', value: '1.3 s', mono: false }, { label: 'Stalls', value: '1', mono: false },
      { label: 'Stalled for', value: '400 ms', mono: false }, { label: 'Frames shown', value: '240', mono: false }, { label: 'Hardware decode (browser check)', value: 'No', mono: false },
      { label: 'Played for', value: '9.0 s', mono: false },
    ]);
  });
  it('says one time when loading and starting took the same, and hides zero frames on a file that never started', () => {
    expect(feedLine(copyRow({ ...smooth, kind: 'webp', loadMs: 420, startMs: 430, dropped: null, frames: null, hw: null })).detail)
      .toBe('started in 0.4 s · Overlay Studio');
    expect(feedFacts(copyRow({ ...smooth, kind: null, startMs: null, dropped: 0, frames: 0, hw: null }, 'failed', 'no_start', null))
      .some(fact => /frames/i.test(fact.label))).toBe(false);
  });
});
