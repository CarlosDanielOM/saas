import { Injectable } from '@angular/core';

/**
 * Tells the opt-in replay recorder that the app hit a generic error (a failed request, an error
 * toast). Nothing about the error is passed on. Lives in the main bundle and does nothing unless
 * a recorder is listening.
 */
@Injectable({ providedIn: 'root' })
export class ReplayErrorSignal {
  private listener: (() => void) | null = null;

  get listening(): boolean {
    return this.listener !== null;
  }

  /** Returns the function that stops listening. */
  listen(listener: () => void): () => void {
    this.listener = listener;
    return () => {
      if (this.listener === listener) this.listener = null;
    };
  }

  report(): void {
    try {
      this.listener?.();
    } catch {
      /* Recording is best effort and must never break the app. */
    }
  }
}

/** Failures that point at a problem the creator met (not sign-in, permission or "not found"). */
export function countsAsReplayError(status: number): boolean {
  return status === 0 || status === 400 || status === 408 || status === 422 || status >= 500;
}

/** API paths whose failures are never reported: replay itself, sign-in, billing, the assistant chat. */
export function replayErrorPathIgnored(path: string): boolean {
  return /^\/(growth|auth|billing|agent)(\/|$)/.test(path);
}
