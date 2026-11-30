import type * as THREE from 'three';

/** The three.js module namespace, as returned by `loadThree()`. */
export type ThreeModule = typeof THREE;

let threeModule: Promise<ThreeModule> | null = null;

/**
 * Loads three.js on demand.
 *
 * Shared UI (toasts, modals, loading indicator) only needs three.js for
 * decorative 3D effects, so it must not import it statically: that would put
 * three.js in the startup bundle of the login page and every dashboard page.
 * Call this at the moment a 3D effect actually starts, after any CSS-fallback,
 * reduced-motion or quality checks, and re-check that the effect is still
 * wanted (component alive, inputs unchanged) when the promise resolves.
 *
 * Every caller shares one request. A failed request is forgotten, so a later
 * effect can try again; callers keep their non-3D state on failure.
 */
export function loadThree(): Promise<ThreeModule> {
  if (!threeModule) {
    threeModule = import('three').catch((error: unknown) => {
      threeModule = null;
      throw error;
    });
  }
  return threeModule;
}
