/**
 * Moves keyboard and screen-reader focus to a skip link's target: the element its fragment
 * names (the landing's `<main id="home">`), else the page's main region. Shared by
 * App.skipToMain and the prerendered landing runtime (landing-runtime.ts), so both behave
 * alike. A target without a tabindex gets `tabindex="-1"` and `data-skip-target` (no focus
 * ring around the whole page, styles.css).
 */
export function focusSkipTarget(link: HTMLAnchorElement, doc: Document = document): void {
  let id = '';
  try {
    id = decodeURIComponent(link.hash.slice(1));
  } catch {
    // A malformed fragment: fall back to <main>.
  }
  const target =
    (id ? doc.getElementById(id) : null) ?? doc.querySelector<HTMLElement>('main, [role="main"]');
  if (!target) return;
  if (!target.hasAttribute('tabindex')) {
    target.setAttribute('tabindex', '-1');
    target.setAttribute('data-skip-target', '');
  }
  target.focus({ preventScroll: true });
  target.scrollIntoView({ block: 'start' });
}
