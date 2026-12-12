import { afterEach, describe, expect, it, vi } from 'vitest';

import { WebsocketService } from './websocket.service';

const io = vi.hoisted(() => vi.fn(() => ({
  on: vi.fn(),
  off: vi.fn(),
  disconnect: vi.fn()
})));
vi.mock('socket.io-client', () => ({ io }));

describe('dashboard transport', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.clearAllMocks();
  });

  it('does not open a socket for a page left before the lazy import resolves', async () => {
    vi.stubGlobal('window', { location: { hostname: 'localhost' } });
    const service = new WebsocketService();
    service.on('/a', 'status', vi.fn());
    service.disconnect('/a');
    service.on('/b', 'status', vi.fn());
    service.disconnectAll();
    await vi.dynamicImportSettled();
    expect(io).not.toHaveBeenCalled();
  });

  it('shares an opening connection, honors unsubscribe and starts clean on reentry', async () => {
    vi.stubGlobal('window', { location: { hostname: 'localhost' } });
    const service = new WebsocketService();
    service.on('/a', 'status', vi.fn())();
    const unsubscribe = service.on('/a', 'snapshot', vi.fn());
    await vi.dynamicImportSettled();
    expect(io).toHaveBeenCalledOnce();
    const socket = io.mock.results[0].value;
    expect(socket.on).toHaveBeenCalledExactlyOnceWith('snapshot', expect.any(Function));
    unsubscribe();
    expect(socket.off).toHaveBeenCalledWith('snapshot', socket.on.mock.calls[0][1]);
    service.disconnect('/a');
    expect(socket.disconnect).toHaveBeenCalledOnce();
    service.on('/a', 'status', vi.fn());
    await vi.dynamicImportSettled();
    expect(io).toHaveBeenCalledTimes(2);
    service.disconnectAll();
  });
});
