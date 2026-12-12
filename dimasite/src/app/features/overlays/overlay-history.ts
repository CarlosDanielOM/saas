import { signal } from '@angular/core';
import type { AlertDesign, AlertEvent, OverlayScene } from './overlay-model.generated';
import { sameJson } from './overlay-same-json';

type DraftScene = Omit<OverlayScene, 'publicId' | 'revision' | 'published'>;
type DraftDesign = Omit<AlertDesign, 'revision'>;
export interface OverlayEditSnapshot {
  document: { scenes: DraftScene[]; designs: DraftDesign[]; designDraft: DraftDesign | null };
  sceneId: string;
  designEvent: AlertEvent;
  variantId?: string | null;
  selectedId: string | null;
}

/** Session history contains draft content only; server revisions and published URLs never rewind. */
export class OverlayHistory {
  readonly undoCount = signal(0);
  readonly redoCount = signal(0);
  private past: string[] = [];
  private future: string[] = [];
  private group: object | string | null = null;
  private readonly maxSteps = 100;
  private readonly maxBytes = 16 * 1024 * 1024;

  record(before: OverlayEditSnapshot, after: OverlayEditSnapshot, group: object | string | null = null): boolean {
    // An edit that changed nothing is no step (and keeps Redo); unchanged objects compare by reference.
    if (sameJson(before.document, after.document)) return false;
    if (!group || group !== this.group || !this.past.length) this.past.push(JSON.stringify(before));
    this.future = [];
    this.group = group;
    this.sync();
    return true;
  }

  undo(current: OverlayEditSnapshot): OverlayEditSnapshot | null {
    const previous = this.past.pop();
    if (!previous) return null;
    this.future.push(JSON.stringify(current));
    this.endGroup(); this.sync();
    return JSON.parse(previous) as OverlayEditSnapshot;
  }

  redo(current: OverlayEditSnapshot): OverlayEditSnapshot | null {
    const next = this.future.pop();
    if (!next) return null;
    this.past.push(JSON.stringify(current));
    this.endGroup(); this.sync();
    return JSON.parse(next) as OverlayEditSnapshot;
  }

  endGroup(): void { this.group = null; }
  /** Sets the steps aside (a trigger look opened inside the Studio gets its own history) and empties the history. */
  stash(): { past: string[]; future: string[] } { const steps = { past: this.past, future: this.future }; this.past = []; this.future = []; this.endGroup(); this.sync(); return steps; }
  /** Brings back steps set aside by `stash`. */
  restore(steps: { past: string[]; future: string[] }): void { this.past = steps.past; this.future = steps.future; this.endGroup(); this.sync(); }
  clear(): void { this.past = []; this.future = []; this.endGroup(); this.sync(); }
  /** Changes every stored step, e.g. to drop layers of a custom widget deleted from the account (Undo must not bring them back). */
  rewrite(change: (snapshot: OverlayEditSnapshot) => OverlayEditSnapshot): void {
    const map = (entry: string) => JSON.stringify(change(JSON.parse(entry) as OverlayEditSnapshot));
    this.past = this.past.map(map); this.future = this.future.map(map); this.endGroup(); this.sync();
  }

  private sync(): void {
    let bytes = [...this.past, ...this.future].reduce((total, entry) => total + entry.length * 2, 0);
    while (this.past.length + this.future.length > this.maxSteps || bytes > this.maxBytes) {
      const removed = this.past.length ? this.past.shift() : this.future.shift();
      if (!removed) break;
      bytes -= removed.length * 2;
    }
    this.undoCount.set(this.past.length); this.redoCount.set(this.future.length);
  }
}
