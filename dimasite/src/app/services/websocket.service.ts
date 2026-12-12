import { Injectable } from '@angular/core';
import type { Socket } from 'socket.io-client';

interface Connection {
  socket?: Socket;
  ready: Promise<Socket | undefined>;
}

@Injectable({ providedIn: 'root' })
export class WebsocketService {
  private readonly connections = new Map<string, Connection>();

  // Only live dashboards use this transport. Channel switches can race the download.
  private connect(namespace: string): Connection {
    const existing = this.connections.get(namespace);
    if (existing) return existing;

    const connection: Connection = {
      ready: import('socket.io-client').then(({ io }) => {
        if (this.connections.get(namespace) !== connection) return;
        const origin = window.location.hostname === 'localhost'
          ? 'http://localhost:3000'
          : 'https://api.domdimabot.com';
        connection.socket = io(origin + namespace, {
          transports: ['websocket', 'polling'],
          reconnection: true,
          reconnectionAttempts: 5,
          reconnectionDelay: 800
        });
        return connection.socket;
      }).catch(() => {
        // HTTP live-status polling remains active when the transport is unavailable.
        if (this.connections.get(namespace) === connection) this.connections.delete(namespace);
        return undefined;
      })
    };
    this.connections.set(namespace, connection);
    return connection;
  }

  on<T>(namespace: string, event: string, callback: (payload: T) => void): () => void {
    const connection = this.connect(namespace);
    let active = true;
    const listener = (payload: T) => callback(payload);
    void connection.ready.then(socket => {
      if (active && this.connections.get(namespace) === connection) socket?.on(event, listener);
    });
    return () => {
      active = false;
      connection.socket?.off(event, listener);
    };
  }

  disconnect(namespace: string): void {
    const connection = this.connections.get(namespace);
    this.connections.delete(namespace);
    connection?.socket?.disconnect();
  }

  disconnectAll(): void {
    for (const namespace of this.connections.keys()) this.disconnect(namespace);
  }
}
