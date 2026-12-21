import type { SiteStats } from './models/site-stats.model';
import { readLandingLabels, wireLanding } from './features/landing/landing-interactions';
import {
  AVATAR_PX,
  type LandingLabels,
  type LiveRow,
  type LiveTag,
  formatCount,
  formatViewers,
  liveHeadline,
  liveRows
} from './features/landing/landing-view';
import { createLandingActions } from './services/landing-actions';
import { rememberExperiments } from './shared/utils/experiments';
import { focusSkipTarget } from './shared/utils/skip-link';
import {
  type LiveChannelBoardEntry,
  type SiteAnalyticsStatus,
  connectSiteAnalytics
} from './shared/utils/site-analytics-stream';

/** Storage keys owned by ThemeService and LanguageService. */
const THEME_KEY = 'theme';
const LANGUAGE_KEY = 'userLanguage';
/** Paid plans stand out; platform tags use the default look. */
const TAG_CLASS: Partial<Record<LiveTag, string>> = { premium: 'lf-tag--paid', pro: 'lf-tag--paid' };

const readStorage = (key: string): string | null => {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
};

const setText = (node: Node, text: string) => {
  if (node.textContent !== text) node.textContent = text;
};

/**
 * Runs the prerendered landing page (/ and /es, production) without Angular: the
 * markup and every string come from the prerendered LandingPageComponent (data-lf
 * hooks, data-lf-labels), so this file holds only behaviour. The page's own controls are in
 * wireLanding(); sign-in, plans, Discord and growth signals belong to createLandingActions();
 * the live board uses the same poller and view rules as the Angular page. The build decides
 * when this runs instead of Angular (language mismatch, other routes, previews use Angular).
 */
export function initLandingRuntime(): void {
  rememberExperiments();
  const actions = createLandingActions();
  const root = document.querySelector<HTMLElement>('app-landing-page .lf');
  if (!root) return;

  const html = document.documentElement;
  // Without labels the prerendered strings stay; nothing below writes text.
  const labels = readLandingLabels(root);
  wireLanding(root);

  // ----- Theme: html.dark drives the page (and the button icon); the button's name follows.
  const themeButton = root.querySelector<HTMLElement>('[data-lf="theme"]');
  const showTheme = (dark: boolean) => {
    html.classList.toggle('dark', dark);
    html.setAttribute('data-theme', dark ? 'dark' : 'light');
    if (!themeButton || !labels) return;
    const name = dark ? labels.theme.dark : labels.theme.light;
    themeButton.setAttribute('aria-label', name);
    themeButton.title = name;
  };
  // index.html already applied the stored theme; the prerendered button says "dark".
  if (!html.classList.contains('dark')) showTheme(false);

  // ----- Clicks that leave the page or change it as a whole (and the skip link, outside the root).
  document.addEventListener('click', (event) => {
    const target =
      event.target instanceof Element ? event.target.closest<HTMLElement>('[data-lf], a.skip-link') : null;
    if (!target) return;
    if (target.matches('a.skip-link')) {
      // As App.skipToMain. The href (#home, /es#home) also works on its own; this keeps the
      // reader on a URL with a query string and focuses the target the same way everywhere.
      event.preventDefault();
      focusSkipTarget(target as HTMLAnchorElement);
      return;
    }
    const [action, value = ''] = (target.dataset['lf'] ?? '').split(':');
    switch (action) {
      case 'login':
        actions.login();
        break;
      case 'plan':
        if (value === 'free' || value === 'premium' || value === 'pro') actions.choosePlan(value);
        break;
      case 'discord':
        actions.openDiscord();
        break;
      case 'theme': {
        const dark = !html.classList.contains('dark');
        showTheme(dark);
        try {
          localStorage.setItem(THEME_KEY, dark ? 'dark' : 'light');
        } catch {
          // Storage blocked: the choice lasts for this page.
        }
        break;
      }
      case 'language': {
        // The real href opens the other prerendered page; a plain click also keeps the choice
        // for later visits (new-tab clicks don't, as on the Angular page).
        const mouse = event as MouseEvent;
        if (mouse.button || mouse.ctrlKey || mouse.metaKey || mouse.shiftKey || mouse.altKey) break;
        const language = target.getAttribute('hreflang');
        if (language !== 'en' && language !== 'es') break;
        try {
          localStorage.setItem(LANGUAGE_KEY, language);
        } catch {
          // Storage blocked: the URL still sets the language.
        }
        break;
      }
    }
  });

  // ----- Totals: written as they arrive. Before that the page shows a rounded-down total.
  const totals = [...root.querySelectorAll<HTMLElement>('[data-lf-stat]')];
  const showTotals = (stats: SiteStats) => {
    for (const el of totals) {
      const value = stats[el.dataset['lfStat'] as keyof SiteStats];
      if (value) setText(el, formatCount(value));
    }
  };

  // ----- Live board: rows are built here, so they get the component's style scope attribute.
  const list = root.querySelector('[data-lf-rows]');
  // "Your channel here" closes the list, also when nobody is live.
  const yours = list?.lastElementChild;
  const headline = root.querySelector('[data-lf-live]');
  const scope = root.getAttributeNames().find((name) => name.startsWith('_ngcontent-'));
  const h = (tag: string, className: string, ...children: Array<Node | string>): HTMLElement => {
    const node = document.createElement(tag);
    if (scope) node.setAttribute(scope, '');
    if (className) node.className = className;
    node.append(...children);
    return node;
  };
  // Avatar elements are reused per channel, so a viewer-count update never reloads one.
  let avatars = new Map<string, HTMLImageElement>();
  let boardKey = '';
  const renderBoard = (channels: LiveChannelBoardEntry[], text: LandingLabels) => {
    const rows = liveRows(channels);
    const key = JSON.stringify([channels.length, rows]);
    if (!list || !yours || key === boardKey) return;
    boardKey = key;
    const previous = avatars;
    avatars = new Map();
    const avatar = (channel: LiveRow) => {
      const id = channel.channelID || channel.channel;
      let img = avatars.has(id) ? undefined : previous.get(id);
      if (!img) {
        img = h('img', '') as HTMLImageElement;
        // Decorative (the name follows); `loading` before `src`, so the picture loads lazily.
        const attributes = { alt: '', loading: 'lazy', decoding: 'async', width: AVATAR_PX, height: AVATAR_PX };
        for (const [name, value] of Object.entries(attributes)) img.setAttribute(name, String(value));
      }
      if (img.getAttribute('src') !== channel.profileImageUrl) img.src = channel.profileImageUrl;
      avatars.set(id, img);
      return img;
    };
    if (headline) setText(headline, liveHeadline(channels.length, text));
    // Same structure as the template. The last row stays in place, so it keeps the focus.
    while (list.firstElementChild !== yours) list.firstElementChild!.remove();
    yours.before(
      ...rows.map((channel) =>
        h(
          'li',
          'lf-row',
          avatar(channel),
          h(
            'div',
            'lf-row__who',
            h('b', '', channel.channel),
            h('span', 'lf-tags', ...channel.tags.map((tag) => h('span', TAG_CLASS[tag] ?? '', text.tags[tag])))
          ),
          h('span', 'lf-row__viewers', `${formatViewers(channel.viewers)} ${text.viewers}`)
        )
      )
    );
  };

  const feed = root.querySelector<HTMLElement>('.lf-feed');
  const showStatus = (status: SiteAnalyticsStatus, text: LandingLabels) => {
    if (!feed) return;
    feed.dataset['lfStatus'] = status;
    setText(feed, text.status[status]);
  };

  let boardStarted = false;
  const startBoard = () => {
    const text = labels;
    if (boardStarted || !text) return;
    boardStarted = true;
    connectSiteAnalytics({
      snapshot: ({ stats, liveChannels }) => {
        showTotals(stats);
        renderBoard(liveChannels, text);
      },
      status: (status) => showStatus(status, text)
    });
  };
  // Give the prerendered controls the first paint. Fetch the live board on
  // the following frame. The poller itself waits while the tab is hidden.
  let boardFrame = requestAnimationFrame(() => {
    boardFrame = requestAnimationFrame(startBoard);
  });

  // ----- Back/forward cache and same-document history.
  const bootLanguage = readStorage(LANGUAGE_KEY);
  const bootPath = location.pathname;
  window.addEventListener('pagehide', () => {
    // A board not started yet starts on pageshow. A running one pauses and resumes by
    // itself (connectSiteAnalytics), keeping its data and status, so a restored page
    // does not flash "reconnecting".
    cancelAnimationFrame(boardFrame);
  });
  window.addEventListener('pageshow', (event) => {
    if (!event.persisted) return;
    // A language chosen on another page may need the other rendering of this URL: let the
    // build's start-up check pick it again.
    if (bootPath === '/' && readStorage(LANGUAGE_KEY) !== bootLanguage) {
      location.reload();
      return;
    }
    // A theme chosen on another page while this one was cached.
    const theme = readStorage(THEME_KEY);
    if (theme && (theme !== 'light') !== html.classList.contains('dark')) showTheme(theme !== 'light');
    startBoard();
  });
  // This page has no router: a script that changes the path (history.pushState + popstate)
  // gets the page for the new URL.
  window.addEventListener('popstate', () => {
    if (location.pathname !== bootPath) location.reload();
  });
}
