/** Wait for the actual displayed pictures and videos, including async signed-URL resolution.
 * A separate preloaded <img> is insufficient for no-store URLs or newly mounted variants.
 * Pictures must be loaded and decoded; videos must have their first frame (HAVE_CURRENT_DATA).
 * Resolves once every item is ready (true) or some have failed (false), or at `timeoutMs`.
 * A failed item never ends the wait for healthy ones; a removed root no longer counts.
 * A layer marked `data-overlay-retrying` (looking up the copies of a trigger file, or replacing a failed copy with the
 * next one) is neither ready nor failed: the wait goes on, within the same overall `timeoutMs`, for the copy that plays.
 * On a layer marked `data-overlay-has-fallback` (another copy is left) a failed element is not final either: the
 * browser may expose the failure before the layer's error handler swaps in the next copy. A healthy copy there is
 * ready as soon as it loads.
 */
export function waitForOverlayMedia(root: HTMLElement, signal: AbortSignal, timeoutMs = 8000): Promise<boolean> {
  return new Promise(resolve => {
    let finished = false;
    let poll: ReturnType<typeof setTimeout> | undefined;
    const deadline = setTimeout(() => finish(false), timeoutMs);
    const finish = (ready: boolean) => {
      if (finished) return;
      finished = true; clearTimeout(deadline); clearTimeout(poll);
      signal.removeEventListener('abort', abort); resolve(ready);
    };
    const abort = () => finish(false);
    const snapshot = () => [...root.querySelectorAll<HTMLElement>('[data-overlay-image],[data-overlay-video]')].map(layer => {
      if (layer.hasAttribute?.('data-overlay-retrying')) return { element: null as Element | null, img: null, failed: false, ready: false };
      // A layer that reported failure may have replaced its element with a message.
      const marked = !!layer.hasAttribute?.('data-overlay-failed');
      const fallback = !!layer.hasAttribute?.('data-overlay-has-fallback');
      if (layer.hasAttribute?.('data-overlay-video')) {
        const video = layer.querySelector('video'), broken = !!video?.error;
        return { element: video as Element | null, img: null, failed: marked || broken && !fallback, ready: !marked && !broken && !!video && !video.seeking && video.readyState >= 2 /* HAVE_CURRENT_DATA */ };
      }
      const img = layer.querySelector('img');
      const broken = !!img && img.complete && !!img.currentSrc && !img.naturalWidth;
      return { element: img as Element | null, img, failed: marked || broken && !fallback, ready: !marked && !broken && !!img?.complete && !!img.naturalWidth };
    });
    const inspect = async () => {
      if (finished) return;
      if (root.isConnected === false) { finish(true); return; }
      const states = snapshot();
      if (states.every(state => state.failed || state.ready)) {
        const decoded = await Promise.allSettled(states.filter(state => state.ready && state.img).map(state => state.img!.decode()));
        if (finished) return;
        // If a variant, element or its readiness changed while decoding (a video seeking), wait again.
        const current = snapshot();
        if (current.length === states.length && current.every((state, i) => state.element === states[i].element && state.failed === states[i].failed && state.ready === states[i].ready)) {
          finish(states.every(state => state.ready) && decoded.every(result => result.status === 'fulfilled')); return;
        }
      }
      if (!finished) poll = setTimeout(() => void inspect(), 25);
    };
    signal.addEventListener('abort', abort, { once: true });
    if (signal.aborted) abort(); else void inspect();
  });
}
