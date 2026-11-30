import { DOCUMENT, DestroyRef, EnvironmentInjector, Type, createComponent, inject } from '@angular/core';

const MARK = 'data-page-styles';

/**
 * Loads a page-only part of the former global stylesheet (`src/styles.css`) for as long as the
 * calling component lives, so pages that never use it don't download it.
 *
 * `sheet` is a style carrier: a component with an empty template, a `styleUrl` and
 * `ViewEncapsulation.None`, so its selectors keep their global meaning (`.dark` ancestors, rules
 * that reach into child components). It is created detached: it never enters the page DOM, so it
 * can't change `:first-child`, sibling or layout rules. Angular counts the users of a style and
 * removes it after the last one is destroyed.
 *
 * Angular appends component styles at the end of `<head>`. This moves the carrier's new style
 * element up to right after the global stylesheet `<link>`, so its rules cascade exactly as they
 * did at the end of styles.css: after every global rule, before every component's own styles.
 *
 * Call it from a field initializer or constructor of every component whose template uses the
 * sheet's classes.
 */
export function usePageStyles(sheet: Type<unknown>): void {
  const head = inject(DOCUMENT).head;
  const styleNodes = () => Array.from(head.querySelectorAll('style, link[rel="stylesheet"]'));
  const before = new Set(styleNodes());
  const ref = createComponent(sheet, { environmentInjector: inject(EnvironmentInjector) });
  inject(DestroyRef).onDestroy(() => ref.destroy());

  // The global sheet is `styles-<hash>.css` today; also accept a leading path or CDN prefix.
  const globalSheet = Array.from(head.querySelectorAll('link[rel="stylesheet"]')).find((link) =>
    /(?:^|\/)styles(?:-[^/?]+)?\.css(?:\?|$)/.test(link.getAttribute('href') ?? ''));
  if (!globalSheet?.parentNode) return;
  let at: Element = globalSheet;
  while (at.nextElementSibling?.hasAttribute(MARK)) at = at.nextElementSibling;
  for (const node of styleNodes()) {
    if (before.has(node)) continue;
    node.setAttribute(MARK, '');
    globalSheet.parentNode.insertBefore(node, at.nextSibling);
    at = node;
  }
}
