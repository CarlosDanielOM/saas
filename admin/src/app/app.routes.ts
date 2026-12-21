import { Routes } from '@angular/router';

import { adminAuthGuard } from './guards/admin-auth.guard';
import { analyticsAuthGuard } from './guards/analytics-auth.guard';
import { LayoutComponent } from './features/layout/layout.component';

export const routes: Routes = [
  {
    path: '',
    redirectTo: 'dashboard',
    pathMatch: 'full',
  },
  {
    path: 'login',
    loadComponent: () =>
      import('./pages/login/login-page.component').then((m) => m.LoginPageComponent),
    title: 'Login | DimaBot Admin',
  },
  {
    path: 'access-denied',
    loadComponent: () =>
      import('./pages/access-denied/access-denied-page.component').then(
        (m) => m.AccessDeniedPageComponent,
      ),
    title: 'Access Denied | DimaBot Admin',
  },
  {
    path: 'observability',
    component: LayoutComponent,
    canActivate: [analyticsAuthGuard],
    children: [
      {
        path: '',
        loadComponent: () => import('./pages/observability/observability-page.component').then(m => m.ObservabilityPageComponent),
        title: 'System analytics | DimaBot',
      },
    ],
  },
  {
    path: '',
    component: LayoutComponent,
    canActivate: [adminAuthGuard],
    canActivateChild: [adminAuthGuard],
    children: [
      {
        path: 'dashboard',
        loadComponent: () =>
          import('./pages/dashboard/dashboard-page.component').then(
            (m) => m.DashboardPageComponent,
          ),
        title: 'Overview | DimaBot Admin',
      },
      {
        // Owner reports beside the Overview; they share its report tabs and keep the Overview tab lit.
        path: 'growth',
        loadComponent: () =>
          import('./pages/growth/growth-page.component').then((m) => m.GrowthPageComponent),
        title: 'Growth | DimaBot Admin',
      },
      {
        path: 'commercial',
        loadComponent: () =>
          import('./pages/commercial/commercial-page.component').then((m) => m.CommercialPageComponent),
        title: 'Commercial | DimaBot Admin',
      },
      {
        path: 'insights',
        loadComponent: () =>
          import('./pages/insights/insights-page.component').then((m) => m.InsightsPageComponent),
        title: 'Insights | DimaBot Admin',
      },
      {
        // Growth's stream engagement report: everyone, or the creator behind one broadcaster account (all linked accounts).
        path: 'engagement',
        loadComponent: () =>
          import('./pages/engagement/engagement-page.component').then((m) => m.EngagementPageComponent),
        title: 'Stream engagement | DimaBot Admin',
      },
      {
        path: 'engagement/:platform/:channelID',
        loadComponent: () =>
          import('./pages/engagement/engagement-page.component').then((m) => m.EngagementPageComponent),
        title: 'Creator engagement | DimaBot Admin',
      },
      {
        // Growth's named creator list: who's using Dima, with links to each creator's workspace, engagement and replays.
        path: 'creators',
        loadComponent: () => import('./pages/creators/creators-page.component').then((m) => m.CreatorsPageComponent),
        title: 'Creators | DimaBot Admin',
      },
      {
        // Growth's "who may need help on stream" list: setup outcomes, live use, comparisons and payments, by name.
        path: 'creator-health',
        loadComponent: () =>
          import('./pages/creator-health/creator-health-page.component').then((m) => m.CreatorHealthPageComponent),
        title: 'Creator health | DimaBot Admin',
      },
      {
        // One creator's combined timeline (all linked accounts); opened from Creator health, Creators, Engagement or Activity.
        path: 'creator-timeline/:platform/:channelID',
        loadComponent: () =>
          import('./pages/creator-timeline/creator-timeline-page.component').then((m) => m.CreatorTimelinePageComponent),
        title: 'Creator timeline | DimaBot Admin',
      },
      {
        // Owner-only dashboard interaction replays (opt-in by each creator); `?platform=&channelID=` narrows to one creator.
        path: 'replays',
        loadComponent: () => import('./pages/replays/replays-page.component').then((m) => m.ReplaysPageComponent),
        title: 'Replays | DimaBot Admin',
      },
      {
        path: 'users',
        loadComponent: () =>
          import('./pages/users/users-page.component').then((m) => m.UsersPageComponent),
        title: 'Users | DimaBot Admin',
      },
      {
        // One streamer: a shared header and tabs, one child page per tab.
        path: 'channels/:channelID',
        loadComponent: () =>
          import('./pages/channel/channel-shell.component').then((m) => m.ChannelShellComponent),
        children: [
          {
            path: '',
            pathMatch: 'full',
            loadComponent: () =>
              import('./pages/channel/channel-detail.component').then((m) => m.ChannelDetailComponent),
            title: 'Channel | DimaBot Admin',
          },
          {
            path: 'activity',
            loadComponent: () =>
              import('./pages/channel/channel-activity.component').then((m) => m.ChannelActivityComponent),
            title: 'Channel activity | DimaBot Admin',
          },
          {
            path: 'commands',
            loadComponent: () =>
              import('./pages/channel/channel-commands.component').then((m) => m.ChannelCommandsComponent),
            title: 'Channel commands | DimaBot Admin',
          },
          {
            path: 'eventsubs',
            loadComponent: () =>
              import('./pages/channel/channel-eventsubs.component').then((m) => m.ChannelEventsubsComponent),
            title: 'Channel Twitch events | DimaBot Admin',
          },
          {
            path: 'protection',
            loadComponent: () =>
              import('./pages/channel/channel-protection.component').then((m) => m.ChannelProtectionComponent),
            title: 'Channel chat protection | DimaBot Admin',
          },
          {
            path: 'usage',
            loadComponent: () =>
              import('./pages/channel/channel-usage.component').then((m) => m.ChannelUsageComponent),
            title: 'Channel AI usage | DimaBot Admin',
          },
          {
            path: 'referrals',
            loadComponent: () =>
              import('./pages/channel/channel-referrals.component').then((m) => m.ChannelReferralsComponent),
            title: 'Channel referrals | DimaBot Admin',
          },
          {
            path: 'logs',
            loadComponent: () =>
              import('./pages/channel/channel-logs.component').then((m) => m.ChannelLogsComponent),
            title: 'Channel bot log | DimaBot Admin',
          },
        ],
      },
      {
        path: 'activity',
        loadComponent: () =>
          import('./pages/activity/activity-page.component').then((m) => m.ActivityPageComponent),
        title: 'Activity | DimaBot Admin',
      },
      {
        path: 'ai',
        loadComponent: () => import('./pages/ai/ai-hub-page.component').then((m) => m.AiHubPageComponent),
        title: 'AI | DimaBot Admin',
      },
      {
        path: 'ai/decisions',
        loadComponent: () =>
          import('./pages/decisions/decisions-page.component').then((m) => m.DecisionsPageComponent),
        title: 'Chat protection decisions | DimaBot Admin',
      },
      {
        path: 'ai/usage',
        loadComponent: () => import('./pages/usage/usage-page.component').then((m) => m.UsagePageComponent),
        title: 'AI usage | DimaBot Admin',
      },
      {
        path: 'ai/assistant',
        loadComponent: () =>
          import('./pages/assistants/assistant-page.component').then((m) => m.AssistantPageComponent),
        title: 'Dima assistant | DimaBot Admin',
      },
      {
        path: 'ai/docs',
        loadComponent: () =>
          import('./pages/assistants/docs-ai-page.component').then((m) => m.DocsAiPageComponent),
        title: 'Docs AI | DimaBot Admin',
      },
      {
        path: 'analytics',
        loadComponent: () =>
          import('./pages/dashboard/dashboard-page.component').then(
            (m) => m.DashboardPageComponent,
          ),
        title: 'Analytics | DimaBot Admin',
      },
      {
        path: 'moderation-review',
        loadComponent: () =>
          import('./pages/moderation-review/moderation-review-page.component').then(
            (m) => m.ModerationReviewPageComponent,
          ),
        title: 'Chat protection review | DimaBot Admin',
      },
      {
        path: 'assistant-refusals',
        loadComponent: () =>
          import('./pages/assistant-refusals/assistant-refusals-page.component').then(
            (m) => m.AssistantRefusalsPageComponent,
          ),
        title: 'Assistant refusals | DimaBot Admin',
      },
      {
        path: 'gifts',
        loadComponent: () => import('./pages/gifts/gifts-page.component').then((m) => m.GiftsPageComponent),
        title: 'Gifted credits | DimaBot Admin',
      },
      {
        path: 'logo-banners',
        loadComponent: () =>
          import('./pages/logo-banners/logo-banners-page.component').then((m) => m.LogoBannersPageComponent),
        title: 'Logo banners | DimaBot Admin',
      },
      {
        path: 'settings',
        loadComponent: () =>
          import('./pages/settings/settings-page.component').then((m) => m.SettingsPageComponent),
        title: 'Settings | DimaBot Admin',
      },
      {
        path: 'read-tool',
        loadComponent: () =>
          import('./pages/read-tool/read-tool-page.component').then((m) => m.ReadToolPageComponent),
        title: 'Read Tool | DimaBot Admin',
      },
      {
        path: 'email-test',
        loadComponent: () =>
          import('./pages/email-test/email-test-page.component').then(
            (m) => m.EmailTestPageComponent,
          ),
        title: 'Email Test | DimaBot Admin',
      },
    ],
  },
  {
    path: '**',
    redirectTo: 'dashboard',
  },
];
