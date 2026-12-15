import { inject } from '@angular/core';
import { CanDeactivateFn, Routes } from '@angular/router';

import { authenticatedGuard } from './guards/authenticated.guard';
import { dashboardAccessGuard } from './guards/dashboard-access.guard';
import { channelOwnerGuard, permissionGuard } from './guards/permission.guard';
import { streamerRouteShapeGuard, validStreamerGuard } from './guards/streamer-route.guard';
import { overlayDraftGuard } from './features/overlays/overlay-draft.guard';
import { triggerLookLeaveGuard } from './features/triggers/trigger-look-leave.guard';
import { petPlanGuard } from './features/pet/pet-plan.guard';
import { LanguageService, type SupportedLanguage } from './services/language.service';
import { primaryLoaders, startPrimaryRead } from './services/primary-route-loading';
import type { SeoRouteData } from './services/seo.service';
import { LANDING_FAQ } from './features/landing/landing-faq';
import { COMPARE_UPDATED, COMPETITORS, compareFaq } from './features/compare/compare-data';

// Error pages load on demand like every other page; keeping them out of the startup
// bundle also keeps the icon library out of it.
const loadErrorPage = () =>
  import('./features/errors/error-page.component').then((m) => m.ErrorPageComponent);

const loadLandingPage = () =>
  import('./features/landing/landing-page.component').then((m) => m.LandingPageComponent);

/** The landing page in each language (hreflang). */
const LANDING_ALTERNATES = { en: '/', es: '/es' } as const;
/**
 * The skip link's target on each landing page: its <main id="home">, on the page's own URL
 * (`#home` alone would resolve against <base href="/"> and leave /es). Same as the brand link.
 */
const LANDING_SKIP_HREF = { en: '#home', es: '/es#home' } as const;

/** Language-pinned URL families: /es and /es/… are Spanish, /vs and /vs/… are English. */
const PAGE_FAMILY: Record<SupportedLanguage, RegExp> = { es: /^\/es(?:[/?#]|$)/, en: /^\/vs(?:[/?#]|$)/ };

/**
 * A page whose URL sets its language (the server renders it in that language too). Leaving the
 * family (login, dashboard, a page in the other language) shows the visitor's own language again.
 */
function pageLanguage(language: SupportedLanguage) {
  return {
    resolve: { language: () => inject(LanguageService).useRouteLanguage(language) },
    canDeactivate: [((_component, _route, _state, next) => {
      if (!PAGE_FAMILY[language].test(next.url)) inject(LanguageService).releaseRouteLanguage();
      return true;
    }) as CanDeactivateFn<unknown>]
  };
}
const SPANISH_PAGE = pageLanguage('es');

const loadComparePage = () =>
  import('./features/compare/compare-page.component').then((m) => m.ComparePageComponent);

/** "DomDimaBot vs …" pages in English and Spanish; prerendered (app.routes.server.ts) and in sitemap.xml. */
const COMPARE_ROUTES: Routes = [
  ...(['en', 'es'] as const).map((language) => ({
    path: language === 'es' ? 'es/vs' : 'vs',
    pathMatch: 'full' as const,
    loadComponent: loadComparePage,
    title: 'pageTitles.compare',
    ...pageLanguage(language),
    data: { seo: { path: language === 'es' ? '/es/vs' : '/vs', alternates: { en: '/vs', es: '/es/vs' }, descriptionKey: 'compare.hub.description', updated: COMPARE_UPDATED } satisfies SeoRouteData }
  })),
  ...COMPETITORS.flatMap(({ slug }) => (['en', 'es'] as const).map((language) => ({
    path: language === 'es' ? `es/vs/${slug}` : `vs/${slug}`,
    pathMatch: 'full' as const,
    loadComponent: loadComparePage,
    title: `pageTitles.vs.${slug}`,
    ...pageLanguage(language),
    data: {
      competitor: slug,
      seo: {
        path: language === 'es' ? `/es/vs/${slug}` : `/vs/${slug}`,
        alternates: { en: `/vs/${slug}`, es: `/es/vs/${slug}` },
        descriptionKey: `compare.${slug}.description`,
        faq: compareFaq(slug),
        updated: COMPARE_UPDATED
      } satisfies SeoRouteData
    }
  })))
];

/** Pages no person uses (OBS browser sources, the demo-video recorder): the root component shows no skip link there. */
const NO_SKIP_LINK = { skipLink: false };

export const routes: Routes = [
  { path: 'download', loadComponent: () => import('./features/dima-app-downloads/dima-app-downloads.component').then(m => m.DimaAppDownloadsComponent), title: 'pageTitles.dimaApp', data: { seo: { path: '/download', descriptionKey: 'seo.download' } satisfies SeoRouteData } },
  { path: 'pet/:capability', data: NO_SKIP_LINK, loadComponent: () => import('./features/pet/pet-runtime.component').then(m => m.PetRuntimeComponent), title: 'pageTitles.pet' },
  { path: 'oauth/authorize', loadComponent: () => import('./features/auth/oauth-page.component').then(m => m.OAuthPageComponent), title: 'pageTitles.connectApplication' },
  { path: 'oauth/connections', loadComponent: () => import('./features/auth/oauth-page.component').then(m => m.OAuthPageComponent), title: 'pageTitles.connectedApplications' },
  { path: 'observability', loadComponent: () => import('./features/observability/observability-page.component').then(m => m.ObservabilityPageComponent), title: 'pageTitles.observability' },
  { path: 'overlays/:publicId', data: NO_SKIP_LINK, loadComponent: () => import('./features/overlays/overlay-runtime.component').then(m => m.OverlayRuntimeComponent), title: 'pageTitles.overlayStudio' },
  { path: 'overlays/duel/:channelID/leaderboard', data: NO_SKIP_LINK, loadComponent: () => import('./features/widgets/duel/duel-leaderboard-overlay.component').then(m => m.DuelLeaderboardOverlayComponent), title: 'pageTitles.duelLeaderboard' },
  { path: 'overlays/duel/:channelID', data: NO_SKIP_LINK, loadComponent: () => import('./features/widgets/duel/duel-overlay.component').then(m => m.DuelOverlayComponent), title: 'pageTitles.duelOverlay' },
  { path: 'overlays/widgets/:channelID', data: NO_SKIP_LINK, loadComponent: () => import('./features/widgets/widgets-overlay.component').then(m => m.WidgetsOverlayComponent), title: 'pageTitles.widgetsOverlay' },
  { path: 'overlays/roulette/:channelID', data: NO_SKIP_LINK, loadComponent: () => import('./features/roulette/roulette-overlay.component').then(m => m.RouletteOverlayComponent), title: 'pageTitles.rouletteOverlay' },
  { path: 'overlays/chat-sound/:channelID', data: NO_SKIP_LINK, loadComponent: () => import('./features/chat-sound/chat-sound-overlay.component').then(m => m.ChatSoundOverlayComponent), title: 'pageTitles.chatSoundOverlay' },
  {
    path: '',
    pathMatch: 'full',
    loadComponent: loadLandingPage,
    title: 'pageTitles.landing',
    resolve: { language: () => inject(LanguageService).releaseRouteLanguage() },
    data: {
      seo: { path: '/', alternates: LANDING_ALTERNATES, descriptionKey: 'seo.landing', faq: LANDING_FAQ, product: true } satisfies SeoRouteData,
      skipHref: LANDING_SKIP_HREF.en
    }
  },
  {
    // Spanish landing: its own URL so Spanish searches find a Spanish page.
    // Twitch logins are at least 4 characters, so it never shadows a /:streamer route.
    path: 'es',
    pathMatch: 'full',
    loadComponent: loadLandingPage,
    title: 'pageTitles.landing',
    ...SPANISH_PAGE,
    data: {
      seo: { path: '/es', alternates: LANDING_ALTERNATES, descriptionKey: 'seo.landing', faq: LANDING_FAQ, product: true } satisfies SeoRouteData,
      skipHref: LANDING_SKIP_HREF.es
    }
  },
  ...COMPARE_ROUTES,
  // === Design Mocks (public, no auth) ===
  {
    path: 'mock',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-index.component').then((m) => m.LandingMockIndexComponent),
    title: 'Landing Mocks | DomDimaBot'
  },
  {
    path: 'mock/1',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-1.component').then((m) => m.LandingMock1Component),
    title: 'Mock 1: Pure Minimal | DomDimaBot'
  },
  {
    path: 'mock/2',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-2.component').then((m) => m.LandingMock2Component),
    title: 'Mock 2: Gradient Pop | DomDimaBot'
  },
  {
    path: 'mock/3',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-3.component').then((m) => m.LandingMock3Component),
    title: 'Mock 3: Neon Console | DomDimaBot'
  },
  {
    path: 'mock/4',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-4.component').then((m) => m.LandingMock4Component),
    title: 'Mock 4: Twitch Energy | DomDimaBot'
  },
  {
    path: 'mock/5',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-5.component').then((m) => m.LandingMock5Component),
    title: 'Mock 5: Squad Glow | DomDimaBot'
  },
  {
    path: 'mock/6',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-6.component').then((m) => m.LandingMock6Component),
    title: 'Mock 6: Stream Glow | DomDimaBot'
  },
  {
    path: 'mock/7',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-7.component').then((m) => m.LandingMock7Component),
    title: 'Mock 7: Neon Riot | DomDimaBot'
  },
  {
    path: 'mock/8',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-8.component').then((m) => m.LandingMock8Component),
    title: 'Mock 8: Sunset Hype | DomDimaBot'
  },
  {
    path: 'mock/9',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-9.component').then((m) => m.LandingMock9Component),
    title: 'Mock 9: Cosmic Pulse | DomDimaBot'
  },
  {
    path: 'mock/10',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-10.component').then((m) => m.LandingMock10Component),
    title: 'Mock 10: Grid Terminal | DomDimaBot'
  },
  {
    path: 'mock/11',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-11.component').then((m) => m.LandingMock11Component),
    title: 'Mock 11: Synth Console | DomDimaBot'
  },
  {
    path: 'mock/12',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-12.component').then((m) => m.LandingMock12Component),
    title: 'Mock 12: Abyss Terminal | DomDimaBot'
  },
  {
    path: 'mock/13',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-13.component').then((m) => m.LandingMock13Component),
    title: 'Mock 13: Refined Dark | DomDimaBot'
  },
  {
    path: 'mock/14',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-14.component').then((m) => m.LandingMock14Component),
    title: 'Mock 14: Quiet Control | DomDimaBot'
  },
  {
    path: 'mock/15',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-15.component').then((m) => m.LandingMock15Component),
    title: 'Mock 15: Operational Clarity | DomDimaBot'
  },
  {
    path: 'mock/16',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-16.component').then((m) => m.LandingMock16Component),
    title: 'Mock 16: Platform Pulse | DomDimaBot'
  },
  {
    path: 'mock/17',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-17.component').then((m) => m.LandingMock17Component),
    title: 'Mock 17: Live Network | DomDimaBot'
  },
  {
    path: 'mock/18',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-18.component').then((m) => m.LandingMock18Component),
    title: 'Mock 18: Global Metrics | DomDimaBot'
  },
  {
    path: 'mock/19',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-19.component').then((m) => m.LandingMock19Component),
    title: 'Mock 19: Editorial Spread | DomDimaBot'
  },
  {
    path: 'mock/20',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-20.component').then((m) => m.LandingMock20Component),
    title: 'Mock 20: Aurora Stream | DomDimaBot'
  },
  {
    path: 'mock/21',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-21.component').then((m) => m.LandingMock21Component),
    title: 'Mock 21: Brutalist Mesh | DomDimaBot'
  },
  {
    path: 'mock/22',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-22.component').then((m) => m.LandingMock22Component),
    title: 'Mock 22: Signal Ticker | DomDimaBot'
  },
  {
    path: 'mock/23',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-23.component').then((m) => m.LandingMock23Component),
    title: 'Mock 23: Constellation | DomDimaBot'
  },
  {
    path: 'mock/24',
    loadComponent: () =>
      import('./features/landing-mocks/landing-mock-24.component').then((m) => m.LandingMock24Component),
    title: 'Mock 24: Mission Control | DomDimaBot'
  },
  {
    path: 'mock/dashboard-23',
    loadComponent: () =>
      import('./features/landing-mocks/landing-dashboard-mock-23.component').then(
        (m) => m.LandingDashboardMock23Component
      ),
    title: 'Dashboard · Constellation | DomDimaBot'
  },
  {
    path: 'login',
    loadComponent: () =>
      import('./features/auth/login-page.component').then((m) => m.LoginPageComponent),
    title: 'pageTitles.login'
  },
  {
    path: 'r/:refCode',
    loadComponent: () =>
      import('./features/referral/referral-capture-page.component').then(
        (m) => m.ReferralCapturePageComponent
      ),
    title: 'pageTitles.referral'
  },
  {
    path: 'commands/:streamer',
    loadComponent: () =>
      import('./features/commands/public-commands-page.component').then((m) => m.PublicCommandsPageComponent),
    title: 'pageTitles.commands'
  },
  {
    path: 'accessibility',
    loadComponent: () =>
      import('./features/accessibility/accessibility-page.component').then((m) => m.AccessibilityPageComponent),
    title: 'pageTitles.accessibility',
    data: { seo: { path: '/accessibility', descriptionKey: 'seo.accessibility' } satisfies SeoRouteData }
  },
  {
    path: 'tip/:streamer',
    loadComponent: () =>
      import('./features/tip/tip-page.component').then((m) => m.TipPageComponent),
    title: 'pageTitles.tip'
  },
  ...(['401', '403', '404', '500', '503'] as const).map((code) => ({
    path: code,
    loadComponent: loadErrorPage,
    data: { code },
    title: `${code} | DomDimaBot`
  })),
  {
    path: 'mocks/dev',
    children: [
      {
        path: '',
        pathMatch: 'full',
        loadComponent: () =>
          import('./features/landing-mocks/dev/dev-mock-index.component').then(
            (m) => m.DevMockIndexComponent
          ),
        title: 'Dev Mocks | DomDimaBot'
      },
      {
        path: 'duel',
        loadComponent: () =>
          import('./features/landing-mocks/dev/duel-mock.component').then(
            (m) => m.DuelMockComponent
          ),
        title: 'Duel Overlay Prototype | DomDimaBot'
      },
      {
        path: 'clips',
        loadComponent: () =>
          import('./features/landing-mocks/dev/clip-overlay-playground.component').then(
            (m) => m.ClipOverlayPlaygroundComponent
          ),
        title: 'Clip Overlay Mocks | DomDimaBot'
      },
      {
        path: 'overlay-studio',
        loadComponent: () =>
          import('./features/landing-mocks/dev/overlay-studio-wide/overlay-studio-wide.component').then(
            (m) => m.OverlayStudioWideMockComponent
          ),
        title: 'Overlay Studio · Wide | DomDimaBot'
      },
      {
        path: 'overlay-editor',
        loadComponent: () =>
          import('./features/landing-mocks/dev/overlay-editor-mock.component').then(
            (m) => m.OverlayEditorMockComponent
          ),
        title: 'Overlay Editor Mock | DomDimaBot'
      },
      {
        path: 'command-ast',
        loadComponent: () =>
          import('./features/landing-mocks/dev/command-ast/command-ast-mock.component').then(
            (m) => m.CommandAstMockComponent
          ),
        title: 'Command AST Blocks | DomDimaBot'
      },
      {
        path: 'roulette-astra',
        loadComponent: () =>
          import('./features/landing-mocks/dev/roulette-astra.component').then(
            (m) => m.RouletteAstraComponent
          ),
        title: 'Roulette · Astra Concepts | DomDimaBot'
      },
      {
        path: 'roulette',
        loadComponent: () =>
          import('./features/landing-mocks/dev/roulette-mock.component').then(
            (m) => m.RouletteMockComponent
          ),
        title: 'Roulette Designs | DomDimaBot'
      },
      {
        path: 'lf-status',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-auth-status-hub.component').then(
            (m) => m.LfAuthStatusHubComponent
          ),
        title: 'LF Auth & Status Mocks | DomDimaBot'
      },
      {
        path: 'oauth-consent',
        loadComponent: () =>
          import('./features/landing-mocks/dev/oauth-consent-mock.component').then(
            (m) => m.OAuthConsentMockComponent
          ),
        title: 'OAuth Consent Mock | DomDimaBot'
      },
      {
        path: 'lf-login',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-login-mock.component').then(
            (m) => m.LfLoginMockComponent
          ),
        title: 'LF Login Mock | DomDimaBot'
      },
      {
        path: 'lf-404',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-error-mock.component').then(
            (m) => m.LfErrorMockComponent
          ),
        data: { code: '404' },
        title: 'LF 404 Mock | DomDimaBot'
      },
      {
        path: 'lf-403',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-error-mock.component').then(
            (m) => m.LfErrorMockComponent
          ),
        data: { code: '403', permission: 'settings:view', fromPath: '/cdom201/settings' },
        title: 'LF 403 Mock | DomDimaBot'
      },
      {
        path: 'lf-403-embedded',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-error-mock.component').then(
            (m) => m.LfErrorMockComponent
          ),
        data: {
          code: '403',
          embedded: true,
          permission: 'modules:edit',
          fromPath: '/cdom201/modules/follow-defense'
        },
        title: 'LF 403 Embedded Mock | DomDimaBot'
      },
      {
        path: 'lf-500',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-error-mock.component').then(
            (m) => m.LfErrorMockComponent
          ),
        data: { code: '500' },
        title: 'LF 500 Mock | DomDimaBot'
      },
      {
        path: 'lf-503',
        loadComponent: () =>
          import('./features/landing-mocks/dev/lf-error-mock.component').then(
            (m) => m.LfErrorMockComponent
          ),
        data: { code: '503' },
        title: 'LF 503 Mock | DomDimaBot'
      },
      {
        path: 'tip',
        loadComponent: () =>
          import('./features/landing-mocks/dev/tip-mock.component').then((m) => m.TipMockComponent),
        title: 'Tip Page Mock | DomDimaBot'
      },
      {
        path: 'landing',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-b2b-mock.component').then(
            (m) => m.LandingB2bMockComponent
          ),
        title: 'Landing Proposal | DomDimaBot'
      },
      {
        path: 'landing-next',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-next-mock.component').then(
            (m) => m.LandingNextMockComponent
          ),
        title: 'Landing proposal | DomDimaBot'
      },
      {
        // Promo video player: marketing/video records it frame by frame (window.__dimaDemo). Not tracked by analytics.
        path: 'demo',
        data: NO_SKIP_LINK,
        loadComponent: () =>
          import('./features/demo-video/demo-player.component').then((m) => m.DemoPlayerComponent),
        title: 'Demo Video Player | DomDimaBot'
      },
      {
        // Proposal: the default alerts every streamer gets (plays through the real overlay renderer).
        path: 'default-alerts',
        loadComponent: () =>
          import('./features/landing-mocks/dev/default-alerts/default-alerts-mock.component').then(
            (m) => m.DefaultAlertsMockComponent
          ),
        title: 'Default alerts · proposal | DomDimaBot'
      },
      {
        path: 'landing-redesign',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-proposals/landing-redesign.component').then(
            (m) => m.LandingRedesignComponent
          ),
        title: 'DomDimaBot · Twitch bot, alerts and AI co-host'
      },
      {
        path: 'landing-showcase',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-proposals/landing-showcase.component').then(
            (m) => m.LandingShowcaseComponent
          ),
        title: 'DomDimaBot · Twitch bot, alerts and AI co-host'
      },
      {
        path: 'landing-switch',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-proposals/landing-switch.component').then(
            (m) => m.LandingSwitchComponent
          ),
        title: 'DomDimaBot · Twitch bot, alerts and AI co-host'
      },
      {
        path: 'landing-start',
        loadComponent: () =>
          import('./features/landing-mocks/dev/landing-proposals/landing-start.component').then(
            (m) => m.LandingStartComponent
          ),
        title: 'DomDimaBot · Twitch bot, alerts and AI co-host'
      },
      {
        path: '',
        loadComponent: () =>
          import('./features/landing-mocks/dev/dev-mock-shell.component').then(
            (m) => m.DevMockShellComponent
          ),
        children: [
          {
            path: 'prod-dashboard',
            loadComponent: () =>
              import('./features/landing-mocks/dev/prod-dashboard-mock.component').then(
                (m) => m.ProdDashboardMockComponent
              ),
            title: 'Dashboard | DomDimaBot'
          },
          {
            path: 'dashboard-refresh',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-refresh-mock.component').then(
                (m) => m.DashboardRefreshMockComponent
              ),
            title: 'Dashboard proposal A | DomDimaBot'
          },
          {
            path: 'dashboard-studio',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-studio-mock.component').then(
                (m) => m.DashboardStudioMockComponent
              ),
            title: 'Dashboard proposal B | DomDimaBot'
          },
          {
            path: 'dashboard-pulse',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-pulse-mock.component').then(
                (m) => m.DashboardPulseMockComponent
              ),
            title: 'Dashboard · Pulse | DomDimaBot'
          },
          {
            path: 'dashboard-path',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-path-mock.component').then(
                (m) => m.DashboardPathMockComponent
              ),
            title: 'Dashboard · Path | DomDimaBot'
          },
          {
            path: 'dashboard-coach',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-coach-mock.component').then(
                (m) => m.DashboardCoachMockComponent
              ),
            title: 'Dashboard · Coach | DomDimaBot'
          },
          {
            path: 'dashboard-split',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-split-mock.component').then(
                (m) => m.DashboardSplitMockComponent
              ),
            title: 'Dashboard · Split | DomDimaBot'
          },
          {
            path: 'dashboard-widgets',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-widgets-mock.component').then(
                (m) => m.DashboardWidgetsMockComponent
              ),
            title: 'Dashboard · Widgets | DomDimaBot'
          },
          {
            path: 'dashboard-briefing',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-briefing-mock.component').then(
                (m) => m.DashboardBriefingMockComponent
              ),
            title: 'Dashboard · Briefing | DomDimaBot'
          },
          {
            path: 'dashboard-mix',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-mix-mock.component').then(
                (m) => m.DashboardMixMockComponent
              ),
            title: 'Dashboard · Split + Widgets | DomDimaBot'
          },
          {
            path: 'dashboard-split-briefing',
            loadComponent: () =>
              import('./features/landing-mocks/dev/dashboard-split-briefing-mock.component').then(
                (m) => m.DashboardSplitBriefingMockComponent
              ),
            title: 'Dashboard · Split + Briefing | DomDimaBot'
          },
          {
            path: 'prod-commands',
            loadComponent: () =>
              import('./features/landing-mocks/dev/prod-commands-mock.component').then(
                (m) => m.ProdCommandsMockComponent
              ),
            title: 'Commands | DomDimaBot'
          },
          {
            path: 'prod-modules',
            loadComponent: () =>
              import('./features/landing-mocks/dev/prod-stub-page.component').then(
                (m) => m.ProdStubPageComponent
              ),
            data: {
              titleKey: 'devMocks.stub.modulesTitle',
              blurbKey: 'devMocks.stub.modulesBlurb'
            },
            title: 'Modules | DomDimaBot'
          },
          {
            path: 'prod-settings',
            loadComponent: () =>
              import('./features/landing-mocks/dev/prod-stub-page.component').then(
                (m) => m.ProdStubPageComponent
              ),
            data: {
              titleKey: 'devMocks.stub.settingsTitle',
              blurbKey: 'devMocks.stub.settingsBlurb'
            },
            title: 'Settings | DomDimaBot'
          },
          {
            path: 'prod-profile',
            loadComponent: () =>
              import('./features/landing-mocks/dev/prod-stub-page.component').then(
                (m) => m.ProdStubPageComponent
              ),
            data: {
              titleKey: 'devMocks.stub.profileTitle',
              blurbKey: 'devMocks.stub.profileBlurb'
            },
            title: 'Profile | DomDimaBot'
          }
        ]
      }
    ]
  },
  {
    path: 'mocks/grok',
    children: [
      {
        path: '',
        pathMatch: 'full',
        loadComponent: () =>
          import('./features/landing-mocks/grok/grok-mock-index.component').then(
            (m) => m.GrokMockIndexComponent
          ),
        title: 'Grok Landing Mocks | DomDimaBot'
      },
      {
        path: '1',
        loadComponent: () =>
          import('./features/landing-mocks/grok/grok-mock-1.component').then(
            (m) => m.GrokMock1Component
          ),
        title: 'Split Studio · Grok Mock | DomDimaBot'
      },
      {
        path: '2',
        loadComponent: () =>
          import('./features/landing-mocks/grok/grok-mock-2.component').then(
            (m) => m.GrokMock2Component
          ),
        title: 'Night Signal · Grok Mock | DomDimaBot'
      },
      {
        path: '3',
        loadComponent: () =>
          import('./features/landing-mocks/grok/grok-mock-3.component').then(
            (m) => m.GrokMock3Component
          ),
        title: 'Warm Desk · Grok Mock | DomDimaBot'
      },
      // OpenCode mocks (design-skill explorations)
      {
        path: 'oc1',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-1.component').then(
            (m) => m.OpencodeMock1Component
          ),
        title: 'Broadcast Brutal · OpenCode Mock | DomDimaBot'
      },
      {
        path: 'oc2',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-2.component').then(
            (m) => m.OpencodeMock2Component
          ),
        title: 'Editorial Void · OpenCode Mock | DomDimaBot'
      },
      {
        path: 'oc3',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-3.component').then(
            (m) => m.OpencodeMock3Component
          ),
        title: 'Command Bento · OpenCode Mock | DomDimaBot'
      },
      // Lineage of OC3 — Command Bento
      {
        path: 'oc3a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-3a.component').then(
            (m) => m.OpencodeMock3aComponent
          ),
        title: 'Night Deck · OpenCode OC3a | DomDimaBot'
      },
      {
        path: 'oc3b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-3b.component').then(
            (m) => m.OpencodeMock3bComponent
          ),
        title: 'Cream Studio · OpenCode OC3b | DomDimaBot'
      },
      {
        path: 'oc3c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/opencode-mock-3c.component').then(
            (m) => m.OpencodeMock3cComponent
          ),
        title: 'Live First · OpenCode OC3c | DomDimaBot'
      },
      // Sol OpenCode landing explorations
      {
        path: 'soloc1',
        loadComponent: () =>
          import(
            './features/landing-mocks/grok/opencode/sol/sol-opencode-mock-1.component'
          ).then((m) => m.SolOpencodeMock1Component),
        title: 'Streamside Guide · Sol OpenCode Mock | DomDimaBot'
      },
      {
        path: 'soloc2',
        loadComponent: () =>
          import(
            './features/landing-mocks/grok/opencode/sol/sol-opencode-mock-2.component'
          ).then((m) => m.SolOpencodeMock2Component),
        title: 'Live Ops Grid · Sol OpenCode Mock | DomDimaBot'
      },
      {
        path: 'soloc3',
        loadComponent: () =>
          import(
            './features/landing-mocks/grok/opencode/sol/sol-opencode-mock-3.component'
          ).then((m) => m.SolOpencodeMock3Component),
        title: 'Channel 24 · Sol OpenCode Mock | DomDimaBot'
      },
      // OpenCode lineage of Mock 18 — Global Metrics
      {
        path: 'oc18a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-18a.component').then(
            (m) => m.Opencode18aComponent
          ),
        title: 'Metric Terminal · OpenCode OC18a | DomDimaBot'
      },
      {
        path: 'oc18b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-18b.component').then(
            (m) => m.Opencode18bComponent
          ),
        title: 'Paper Ops · OpenCode OC18b | DomDimaBot'
      },
      {
        path: 'oc18c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-18c.component').then(
            (m) => m.Opencode18cComponent
          ),
        title: 'Signal Columns · OpenCode OC18c | DomDimaBot'
      },
      // OpenCode lineage of Mock 20 — Aurora Stream
      {
        path: 'oc20a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-20a.component').then(
            (m) => m.Opencode20aComponent
          ),
        title: 'Prism Flow · OpenCode OC20a | DomDimaBot'
      },
      {
        path: 'oc20b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-20b.component').then(
            (m) => m.Opencode20bComponent
          ),
        title: 'Mist Glass · OpenCode OC20b | DomDimaBot'
      },
      {
        path: 'oc20c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-20c.component').then(
            (m) => m.Opencode20cComponent
          ),
        title: 'Coral Bloom · OpenCode OC20c | DomDimaBot'
      },
      // OpenCode lineage of Mock 23 — Constellation
      {
        path: 'oc23a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-23a.component').then(
            (m) => m.Opencode23aComponent
          ),
        title: 'Star Lattice · OpenCode OC23a | DomDimaBot'
      },
      {
        path: 'oc23b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-23b.component').then(
            (m) => m.Opencode23bComponent
          ),
        title: 'Observatory · OpenCode OC23b | DomDimaBot'
      },
      {
        path: 'oc23c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/opencode/lineage/opencode-23c.component').then(
            (m) => m.Opencode23cComponent
          ),
        title: 'Core Pulse · OpenCode OC23c | DomDimaBot'
      },
      // Lineage of Mock 18 — Global Metrics (Grok)
      {
        path: '18a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-18a.component').then(
            (m) => m.GrokLineage18aComponent
          ),
        title: 'Pulse Board · Grok 18a | DomDimaBot'
      },
      {
        path: '18b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-18b.component').then(
            (m) => m.GrokLineage18bComponent
          ),
        title: 'Quiet Ledger · Grok 18b | DomDimaBot'
      },
      {
        path: '18c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-18c.component').then(
            (m) => m.GrokLineage18cComponent
          ),
        title: 'Focus Strip · Grok 18c | DomDimaBot'
      },
      // Lineage of Mock 20 — Aurora Stream
      {
        path: '20a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-20a.component').then(
            (m) => m.GrokLineage20aComponent
          ),
        title: 'Tide Glass · Grok 20a | DomDimaBot'
      },
      {
        path: '20b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-20b.component').then(
            (m) => m.GrokLineage20bComponent
          ),
        title: 'Soft Horizon · Grok 20b | DomDimaBot'
      },
      {
        path: '20c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-20c.component').then(
            (m) => m.GrokLineage20cComponent
          ),
        title: 'Bloom Panel · Grok 20c | DomDimaBot'
      },
      // Lineage of Mock 23 — Constellation
      {
        path: '23a',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-23a.component').then(
            (m) => m.GrokLineage23aComponent
          ),
        title: 'Orbit Rings · Grok 23a | DomDimaBot'
      },
      {
        path: '23b',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-23b.component').then(
            (m) => m.GrokLineage23bComponent
          ),
        title: 'Deep Catalog · Grok 23b | DomDimaBot'
      },
      {
        path: '23c',
        loadComponent: () =>
          import('./features/landing-mocks/grok/lineage/grok-lineage-23c.component').then(
            (m) => m.GrokLineage23cComponent
          ),
        title: 'Nebula Core · Grok 23c | DomDimaBot'
      },
      // MiniMax M3 mocks — three independent directions via OpenCode + UI/UX skill
      {
        path: 'm3-1',
        loadComponent: () =>
          import('./features/landing-mocks/grok/m3/m3-mock-1.component').then(
            (m) => m.M3Mock1Component
          ),
        title: 'Terminal Co-op · M3 Mock | DomDimaBot'
      },
      {
        path: 'm3-2',
        loadComponent: () =>
          import('./features/landing-mocks/grok/m3/m3-mock-2.component').then(
            (m) => m.M3Mock2Component
          ),
        title: 'Print Editorial · M3 Mock | DomDimaBot'
      },
      {
        path: 'm3-3',
        loadComponent: () =>
          import('./features/landing-mocks/grok/m3/m3-mock-3.component').then(
            (m) => m.M3Mock3Component
          ),
        title: 'Now Playing · M3 Mock | DomDimaBot'
      }
    ]
  },
  {
    path: ':streamer',
    canMatch: [streamerRouteShapeGuard],
    loadComponent: () =>
      import('./features/layout/authenticated-layout.component').then(
        (m) => m.AuthenticatedLayoutComponent
      ),
    canActivate: [validStreamerGuard, authenticatedGuard, dashboardAccessGuard],
    title: 'pageTitles.dashboard',
    children: [
      {
        path: '',
        pathMatch: 'full',
        redirectTo: 'dashboard'
      },
      {
        path: '403',
        loadComponent: loadErrorPage,
        data: {
          code: '403',
          embeddedLayout: true
        },
        title: '403 | DomDimaBot'
      },
      {
        path: 'dashboard',
        loadComponent: primaryLoaders.dashboard,
        canActivate: [permissionGuard],
        resolve: { primaryRead: startPrimaryRead },
        data: {
          permission: 'dashboard:view'
        },
        title: 'pageTitles.dashboard'
      },
      {
        path: 'usage',
        loadComponent: () =>
          import('./features/usage/usage-page.component').then((m) => m.UsagePageComponent),
        canActivate: [permissionGuard],
        data: {
          permission: 'billing:view'
        },
        title: 'pageTitles.aiUsage'
      },
      {
        path: 'credits',
        loadComponent: () =>
          import('./features/credit-packs/credit-packs-page.component').then(
            (m) => m.CreditPacksPageComponent
          ),
        canActivate: [permissionGuard],
        data: {
          permission: 'billing:view'
        },
        title: 'pageTitles.creditStore'
      },
      {
        path: 'commands',
        loadComponent: primaryLoaders.commands,
        canActivate: [permissionGuard],
        resolve: { primaryRead: startPrimaryRead },
        data: {
          permission: 'commands:view'
        },
        title: 'pageTitles.commands'
      },
      {
        path: 'modules',
        children: [
          {
            path: '',
            pathMatch: 'full',
            loadComponent: primaryLoaders.modules,
            canActivate: [permissionGuard],
            data: {
              permission: 'dashboard:view'
            },
            title: 'pageTitles.modules'
          },
          {
            path: 'app',
            loadComponent: () => import('./features/dima-app-downloads/app-module.component').then(m => m.AppModuleComponent),
            title: 'pageTitles.app'
          },
          {
            path: 'overlays', loadComponent: () => import('./features/overlays/overlay-editor.component').then(m => m.OverlayEditorComponent), canActivate: [permissionGuard, channelOwnerGuard], canDeactivate: [overlayDraftGuard], data: { permission: 'dashboard:view' }, title: 'pageTitles.overlayStudioAlpha'
          },
          { path: 'widgets', loadComponent: () => import('./features/widgets/widgets-hub.component').then(m => m.WidgetsHubComponent), canActivate: [permissionGuard], data: { permission: '*' }, title: 'pageTitles.widgetsAlpha' },
          { path: 'widgets/duel', loadComponent: () => import('./features/widgets/duel/duel-page.component').then(m => m.DuelPageComponent), canActivate: [permissionGuard], data: { permission: '*' }, title: 'pageTitles.duelWidget' },
          { path: 'widgets/dbd', loadComponent: () => import('./features/widgets/widgets-page.component').then(m => m.WidgetsPageComponent), canActivate: [permissionGuard], data: { permission: '*' }, title: 'pageTitles.deadByDaylightWidget' },
          { path: 'chat-sound', loadComponent: () => import('./features/chat-sound/chat-sound-page.component').then(m => m.ChatSoundPageComponent), canActivate: [permissionGuard], data: { permission: '*' }, title: 'pageTitles.chatSound' },
          {
            path: 'roulette',
            loadComponent: () => import('./features/roulette/roulette-page.component').then(m => m.RoulettePageComponent),
            canActivate: [permissionGuard], data: { permission: '*' }, title: 'pageTitles.rouletteAlpha'
          },
          {
            path: 'clips',
            loadComponent: () =>
              import('./features/clips/clips-page.component').then((m) => m.ClipsPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'clips:view'
            },
            title: 'pageTitles.clips'
          },
          {
            path: 'chat-events',
            loadComponent: () =>
              import('./features/chat-events/chat-events-page.component').then((m) => m.ChatEventsPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'eventsubs:view'
            },
              title: 'pageTitles.chatEvents'
          },
          {
            path: 'triggers',
            loadComponent: () =>
              import('./features/triggers/triggers-page.component').then((m) => m.TriggersPageComponent),
            canActivate: [permissionGuard],
            canDeactivate: [triggerLookLeaveGuard],
            data: {
              permission: 'triggers:view'
            },
            title: 'pageTitles.triggers'
          },
          {
            path: 'dimafx',
            loadComponent: () =>
              import('./features/dimafx/dimafx-page.component').then((m) => m.DimafxPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'dimafx:view'
            },
            title: 'pageTitles.dimafx'
          },
          {
            path: 'ai-personality',
            loadComponent: () =>
              import('./features/ai-personality/ai-personality-page.component').then(
                (m) => m.AiPersonalityPageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'ai:view'
            },
            title: 'pageTitles.aiPersonality'
          },
          {
            path: 'pet',
            loadComponent: () => import('./features/pet/pet-page.component').then(m => m.PetPageComponent),
            canActivate: [channelOwnerGuard, petPlanGuard],
            title: 'pageTitles.pet'
          },
          {
            path: 'memories',
            loadComponent: () =>
              import('./features/memories/memories-page.component').then(
                (m) => m.MemoriesPageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'memories:view'
            },
            title: 'pageTitles.memories'
          },
          {
            path: 'analytics',
            children: [
              {
                path: '',
                pathMatch: 'full',
                loadComponent: () =>
                  import('./features/analytics/analytics-hub-page.component').then(
                    (m) => m.AnalyticsHubPageComponent
                  ),
                canActivate: [permissionGuard],
                data: {
                  permission: 'analytics:view'
                },
                title: 'pageTitles.analytics'
              },
          {
            path: 'timeline',
            loadComponent: () => import('./features/analytics/stream-timeline-page.component').then(m => m.StreamTimelinePageComponent),
            canActivate: [permissionGuard], data: { permission: 'analytics:view' }, title: 'pageTitles.streamTimeline'
          },
          {
            path: 'follows',
                loadComponent: () =>
                  import('./features/analytics/follow-ledger-page.component').then(
                    (m) => m.FollowLedgerPageComponent
                  ),
                canActivate: [permissionGuard],
                data: {
                  permission: 'analytics:view'
                },
                title: 'pageTitles.followLedger'
              }
            ]
          },
          {
            path: 'referrals',
            loadComponent: () =>
              import('./features/referrals/referrals-page.component').then((m) => m.ReferralsPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'referrals:view'
            },
            title: 'pageTitles.referrals'
          },
          {
            path: 'redemptions',
            loadComponent: () =>
              import('./features/redemptions/redemptions-page.component').then((m) => m.RedemptionsPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'rewards:view'
            },
            title: 'pageTitles.redemptions'
          },
          {
            path: 'tts',
            loadComponent: () =>
              import('./features/tts/tts-page.component').then((m) => m.TtsPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'tts:view'
            },
            title: 'pageTitles.textToSpeech'
          },
          {
            path: 'follow-defense',
            loadComponent: () =>
              import('./features/follow-defense/follow-defense-page.component').then(
                (m) => m.FollowDefensePageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'moderation:view'
            },
            title: 'pageTitles.followDefense'
          },
          {
            path: 'moderation',
            loadComponent: () =>
              import('./features/moderation/moderation-page.component').then(
                (m) => m.ModerationPageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'moderation:view'
            },
            title: 'pageTitles.chatModeration'
          },
          {
            path: 'stream-summaries',
            loadComponent: () =>
              import('./features/stream-summaries/stream-summaries-page.component').then(
                (m) => m.StreamSummariesPageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'summaries:view'
            },
            title: 'pageTitles.streamSummaries'
          },
          {
            path: 'clip-recommendations',
            loadComponent: () =>
              import('./features/clip-recommendations/clip-recommendations-page.component').then(
                (m) => m.ClipRecommendationsPageComponent
              ),
            canActivate: [permissionGuard],
            data: {
              permission: 'clips:view'
            },
            title: 'pageTitles.clipRecommendations'
          },
          {
            path: 'library',
            loadComponent: () =>
              import('./features/library/media-library-page.component').then((m) => m.MediaLibraryPageComponent),
            canActivate: [permissionGuard],
            data: {
              permission: 'triggers:view'
            },
            title: 'pageTitles.mediaLibrary'
          }
        ]
      },
      {
        path: 'settings',
        loadComponent: () =>
          import('./features/settings/settings-page.component').then((m) => m.SettingsPageComponent),
        canActivate: [permissionGuard],
        data: {
          permission: 'admins:view'
        },
        title: 'pageTitles.settings'
      },
      {
        path: 'admin-hub',
        loadComponent: () =>
          import('./features/admin-hub/admin-hub-page.component').then((m) => m.AdminHubPageComponent),
        canActivate: [permissionGuard],
        data: {
          permission: 'dashboard:view'
        },
        title: 'pageTitles.adminHub'
      },
      {
        path: 'profile',
        loadComponent: () =>
          import('./features/profile/profile-page.component').then((m) => m.ProfilePageComponent),
        canActivate: [permissionGuard],
        data: {
          permission: 'settings:view'
        },
        title: 'pageTitles.profile'
      }
    ]
  },
  {
    path: '**',
    redirectTo: '404'
  }
];
