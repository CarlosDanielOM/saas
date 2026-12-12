import { describe, expect, it, vi } from 'vitest';

import { connectSiteAnalytics } from '../shared/utils/site-analytics-stream';
import { compareLiveChannels } from './live-channel-order';
import type { LiveChannelBoardEntry } from './site-analytics.service';

function channel(channel: string, viewers: number, botPlatforms: LiveChannelBoardEntry['botPlatforms']): LiveChannelBoardEntry {
  return { channelID: channel, channel, viewers, profileImageUrl: '', botPlatforms, planTier: 'free' };
}

describe('landing live channel order', () => {
  it('features active bot channels before inactive channels, then sorts each group by viewers', () => {
    const channels = [
      channel('inactive-large', 500, []),
      channel('active-small', 10, ['twitch']),
      channel('inactive-medium', 300, []),
      channel('active-large', 100, ['kick']),
      channel('inactive-small', 20, [])
    ];

    expect(channels.sort(compareLiveChannels).map((entry) => entry.channel)).toEqual([
      'active-large',
      'active-small',
      'inactive-large',
      'inactive-medium',
      'inactive-small'
    ]);
  });
});

it('ignores late snapshots and does not reconnect a stream after leaving the page', async () => {
  vi.useFakeTimers();
  const close = vi.fn();
  const stream = { close, onmessage: (_event: MessageEvent<string>) => {}, onerror: () => {} };
  const fetchSnapshot = vi.fn(() => Promise.resolve({ ok: true, json: () => ({ data: { liveUsers: 1 } }) }));
  vi.stubGlobal('fetch', fetchSnapshot);
  vi.stubGlobal('EventSource', vi.fn(function () { return stream; }));
  const listener = { snapshot: vi.fn(), status: vi.fn() };
  try {
    const stop = connectSiteAnalytics(listener);
    stream.onmessage(new MessageEvent('message', { data: JSON.stringify({ liveUsers: 2 }) }));
    await vi.advanceTimersByTimeAsync(0);
    expect(listener.snapshot).toHaveBeenCalledOnce();
    expect(listener.snapshot.mock.calls[0][0].stats.liveUsers).toBe(2);
    stop();
    stream.onerror();
    await vi.advanceTimersByTimeAsync(4000);
    expect(close).toHaveBeenCalledOnce();
    expect(fetchSnapshot).toHaveBeenCalledOnce();
    expect(EventSource).toHaveBeenCalledOnce();
  } finally {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  }
});
