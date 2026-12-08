import { RenderMode, ServerRoute } from '@angular/ssr';

import { COMPETITORS } from './features/compare/compare-data';

/**
 * Hybrid rendering route modes.
 *
 * Only truly public, static pages are prerendered. Live telemetry on
 * the landing page is NOT prerendered — SiteAnalyticsService only opens its
 * SSE connection in the browser, so prerendered HTML contains the static
 * landing content plus the deterministic empty state of the live board.
 *
 * Everything else (authenticated app routes, login, tip/commands pages, design
 * mocks, status pages) stays client-rendered and is served via the generated
 * `index.csr.html` SPA fallback.
 */
export const serverRoutes: ServerRoute[] = [
  // Public pages — prerendered so crawlers and AI assistants get complete HTML with
  // their own title, description, canonical and hreflang (SeoService). Keep this list,
  // public/sitemap.xml and the routes' `seo` data in step.
  { path: '', renderMode: RenderMode.Prerender },
  { path: 'es', renderMode: RenderMode.Prerender },
  { path: 'accessibility', renderMode: RenderMode.Prerender },
  { path: 'download', renderMode: RenderMode.Prerender },
  { path: 'vs', renderMode: RenderMode.Prerender },
  { path: 'es/vs', renderMode: RenderMode.Prerender },
  ...COMPETITORS.flatMap(({ slug }): ServerRoute[] => [
    { path: `vs/${slug}`, renderMode: RenderMode.Prerender },
    { path: `es/vs/${slug}`, renderMode: RenderMode.Prerender }
  ]),

  // Application routes, auth flows, dynamic public pages (tip/:streamer,
  // commands/:streamer), design mocks and status pages — client-side rendering.
  {
    path: '**',
    renderMode: RenderMode.Client
  }
];
