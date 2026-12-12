import { DestroyRef, Directive, ElementRef, inject } from '@angular/core';

let inert: Document | undefined;

/**
 * Lets the browser free a picture that left the page. Chromium keeps a removed <img> reachable from the page's
 * viewport while it still belongs to the page's document, and with it the whole detached alert around it; clearing
 * `src` alone does not change that. Moving it into a document without a window first does. A picture still on the
 * page (its removal deferred) is left alone.
 */
export function releaseImage(img: HTMLImageElement): void {
  if (img.isConnected) return;
  try { (inert ??= img.ownerDocument.implementation.createHTMLDocument('')).adoptNode(img); } catch { /* no DOM implementation (server) */ }
  img.removeAttribute('srcset'); img.removeAttribute('src');
}

/** Releases its <img> when Angular removes it (its view ends, or its source swaps in a new element). */
@Directive({ selector: 'img[appReleaseImage]' })
export class ReleaseImageDirective {
  constructor() {
    const img = inject<ElementRef<HTMLImageElement>>(ElementRef).nativeElement;
    // DestroyRef callbacks run after Angular removed the view's nodes and its (error)/(load) listeners.
    inject(DestroyRef).onDestroy(() => releaseImage(img));
  }
}
