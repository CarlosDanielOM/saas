// Bundled inline only on prerendered / and /es. The shell's module URL is supplied at build time.
import { initLandingRuntime } from './app/landing-runtime';

declare const ANGULAR_ENTRY: string;
declare const ANGULAR_PRELOADS: string;
declare global {
  interface Window {
    __jsaction_bootstrap?: (root: HTMLElement, app: string, events: string[], capture: string[]) => void;
  }
}

function prefersSpanish(): boolean {
  try {
    const saved = localStorage.getItem('userLanguage');
    if (saved === 'en' || saved === 'es') return saved === 'es';
  } catch { /* Storage is optional. */ }
  return navigator.language.toLowerCase().startsWith('es');
}

// The English prerender cannot serve a returning Spanish reader as-is. Let
// Angular handle this case, as well as requests for the literal /index.html.
const path = location.pathname.replace(/\/$/, '') || '/';
if (path === '/es' || (path === '/' && !prefersSpanish())) {
  initLandingRuntime();
} else {
  window.__jsaction_bootstrap?.(document.body, 'ng', ['click', 'keydown'], []);
  // Only the fallback needs Angular. Discover its static modules in parallel
  // with the entry, as on a regular app page.
  for (const href of ANGULAR_PRELOADS.split(' ')) {
    const link = document.createElement('link');
    link.rel = 'modulepreload';
    link.href = href;
    document.head.appendChild(link);
  }
  // An inline module executes after the document (including ng-state) is parsed.
  void import(ANGULAR_ENTRY);
}
