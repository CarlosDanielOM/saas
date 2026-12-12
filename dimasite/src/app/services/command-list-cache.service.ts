import { Injectable, inject, untracked } from '@angular/core';

import type { Command } from '../models/command.model';
import { PrimaryRouteReads } from './primary-route-reads.service';

export interface CommandListOptions {
  limit?: number;
  skip?: number;
  skipCache?: boolean;
  activation?: 'command' | 'keyword' | 'all';
}

// Keep the request and its cache key identical for the resolver and the lazy commands service.
export function commandListPath(channelID: string, language: string, options: CommandListOptions): string {
  const { limit = 100, skip = 0, activation = 'command' } = options;
  return `/commands/${channelID}?language=${encodeURIComponent(language)}&limit=${limit}&skip=${skip}&activation=${activation}`;
}

@Injectable({ providedIn: 'root' })
export class CommandListCache {
  private readonly lists = inject(PrimaryRouteReads).forLogin(
    () => new Map<string, { data: Command[]; timestamp: number }>()
  );

  get(path: string): Command[] | undefined {
    const entry = untracked(this.lists).get(path);
    if (entry && Date.now() - entry.timestamp < 5 * 60 * 1000) return entry.data;
    return undefined;
  }

  set(path: string, data: Command[]): void {
    untracked(this.lists).set(path, { data, timestamp: Date.now() });
  }

  update(channelID: string, updater: (commands: Command[]) => Command[]): void {
    for (const path of untracked(this.lists).keys()) {
      if (!path.startsWith(`/commands/${channelID}?`)) continue;
      const cached = this.get(path);
      if (cached) this.set(path, updater(cached));
    }
  }

  clear(): void {
    untracked(this.lists).clear();
  }
}
