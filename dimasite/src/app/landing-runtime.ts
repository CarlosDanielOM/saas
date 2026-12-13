import type { SiteStats } from './models/site-stats.model';
import {
  FEATURED_AVATAR_PX,
  ROW_AVATAR_PX,
  type LandingLabels,
  type LiveBoardChannel,
  type LiveTag,
  formatViewers,
  liveBoard
} from './features/landing/landing-view';
import { createLandingActions } from './services/landing-actions';
import { rememberExperiments } from './shared/utils/experiments';
import {
  type LiveChannelBoardEntry,
  type SiteAnalyticsStatus,
  connectSiteAnalytics
} from './shared/utils/site-analytics-stream';

/** Storage keys owned by ThemeService and LanguageService. */
const THEME_KEY = 'theme';
const LANGUAGE_KEY = 'userLanguage';
/** CountUpDirective's timing: 2.5 s per 100 steps, at least 0.8 s, 80 ms stagger per tile. */
const COUNT_MS = 2500;
const COUNT_MIN_MS = 800;
const COUNT_STAGGER_MS = 80;

/** Plan tags carry the gold style; platform tags use the default chip. */
const TAG_CLASS: Partial<Record<LiveTag, string>> = { premium: 'lf-tag--premium', pro: 'lf-tag--pro' };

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
 * hooks, data-lf-labels), so this file holds only behaviour. Sign-in, plans, Discord and
 * growth signals belong to createLandingActions(); the live board uses the same stream and
 * view rules as the Angular page. The build decides when this runs instead of Angular
 * (language mismatch, other routes, previews use Angular).
 */
export function initLandingRuntime(): void {
  rememberExperiments();
  const actions = createLandingActions();
  const root = document.querySelector<HTMLElement>('app-landing-page .lf');
  if (!root) return;

  const html = document.documentElement;
  const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');
  let labels: LandingLabels | null = null;
  try {
    labels = JSON.parse(root.dataset['lfLabels'] ?? '') as LandingLabels;
  } catch {
    // Keep the prerendered strings; nothing below writes text without labels.
  }

  // ----- Theme: html.dark drives the page (and the button icon); the button's name follows.
  const themeButton = root.querySelector<HTMLElement>('[data-lf="theme"]');
  const showTheme = (dark: boolean) => {
    html.classList.toggle('dark', dark);
    html.setAttribute('data-theme', dark ? 'dark' : 'light');
    if (!themeButton || !labels) return;
    const name = dark ? labels.theme.darkName : labels.theme.lightName;
    themeButton.setAttribute('aria-label', name);
    themeButton.title = name;
    const label = themeButton.querySelector('.lf-btn__label');
    if (label) setText(label, dark ? labels.theme.dark : labels.theme.light);
  };
  // index.html already applied the stored theme; the prerendered button says "dark".
  if (!html.classList.contains('dark')) showTheme(false);

  // ----- Pricing: the active tier and the row toggle are attributes; CSS does the rest.
  const pricing = root.querySelector<HTMLElement>('#pricing');
  const matrix = root.querySelector('.lf-matrix');

  // ----- Clicks: one listener for every control (and the skip link, outside the landing root).
  document.addEventListener('click', (event) => {
    const target =
      event.target instanceof Element ? event.target.closest<HTMLElement>('[data-lf], a.skip-link') : null;
    if (!target) return;
    if (target.matches('a.skip-link')) {
      // As App.skipToMain: `#main` would resolve against <base href="/"> and leave /es.
      event.preventDefault();
      const main = document.querySelector<HTMLElement>('main, [role="main"]');
      if (!main) return;
      if (!main.hasAttribute('tabindex')) {
        main.setAttribute('tabindex', '-1');
        main.setAttribute('data-skip-target', '');
      }
      main.focus({ preventScroll: true });
      main.scrollIntoView({ block: 'start' });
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
      case 'scroll':
        document
          .getElementById(value)
          ?.scrollIntoView({ behavior: reducedMotion.matches ? 'auto' : 'smooth', block: 'start' });
        break;
      case 'tier':
        if (pricing) pricing.dataset['lfTier'] = value;
        for (const tab of root.querySelectorAll<HTMLElement>('[data-lf^="tier:"]')) {
          tab.setAttribute('aria-selected', String(tab === target));
          tab.tabIndex = tab === target ? 0 : -1;
        }
        break;
      case 'rows': {
        const all = !!matrix?.classList.toggle('lf-matrix--all');
        target.setAttribute('aria-expanded', String(all));
        if (labels) setText(target, all ? labels.rows.less : labels.rows.more);
        break;
      }
    }
  });

  // ----- Pricing tabs (as the Angular page): arrows wrap, Home/End jump; the click selects.
  root.querySelector('[role="tablist"]')?.addEventListener('keydown', (event) => {
    const { key, currentTarget, target, altKey, ctrlKey, metaKey, shiftKey } = event as KeyboardEvent;
    if (altKey || ctrlKey || metaKey || shiftKey) return;
    const tabs = [...(currentTarget as Element).querySelectorAll<HTMLElement>('[role="tab"]')];
    const index = tabs.indexOf(target as HTMLElement);
    const last = tabs.length - 1;
    const next =
      key === 'ArrowRight' ? (index + 1) % tabs.length
      : key === 'ArrowLeft' ? (index + last) % tabs.length
      : key === 'Home' ? 0
      : key === 'End' ? last
      : -1;
    if (index < 0 || next < 0) return;
    event.preventDefault();
    tabs[next].focus();
    tabs[next].click();
  });

  // ----- Sticky nav border once the page scrolls.
  const nav = root.querySelector('.lf-nav');
  let scrolled = false;
  const onScroll = () => {
    if (scrolled === window.scrollY > 8) return;
    scrolled = !scrolled;
    nav?.classList.toggle('lf-nav--scrolled', scrolled);
  };
  window.addEventListener('scroll', onScroll, { passive: true });
  // Do not read scrollY while parsing. It forces a synchronous layout.

  // ----- Metric tiles: CountUpDirective's behaviour, and no animation for reduced motion.
  // Below the fold a number updates quietly; it counts up once its tile is on screen.
  const locale = html.lang || undefined;
  const onScreen = new Map<Element, () => void>();
  const tileObserver = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        tileObserver.unobserve(entry.target);
        onScreen.get(entry.target)?.();
      }
    },
    { threshold: 0.15 }
  );
  const counters = [...root.querySelectorAll<HTMLElement>('[data-lf-stat]')].map((el, index) => {
    let shown = 0;
    let target = 0;
    let seen = false;
    let frame = 0;
    let delay: ReturnType<typeof setTimeout> | undefined;
    const write = (value: number) => {
      shown = value;
      setText(el, value.toLocaleString(locale));
    };
    const animate = () => {
      cancelAnimationFrame(frame);
      clearTimeout(delay);
      const from = shown;
      const to = target;
      if (from === to || reducedMotion.matches) {
        write(to);
        return;
      }
      const duration = Math.max(COUNT_MIN_MS, Math.min(COUNT_MS, (COUNT_MS * Math.abs(to - from)) / 100));
      delay = setTimeout(() => {
        const start = performance.now();
        const step = (now: number) => {
          const progress = Math.min((now - start) / duration, 1);
          write(progress < 1 ? Math.floor(from + (to - from) * (1 - (1 - progress) ** 3)) : to);
          if (progress < 1) frame = requestAnimationFrame(step);
        };
        frame = requestAnimationFrame(step);
      }, index * COUNT_STAGGER_MS);
    };
    onScreen.set(el, () => {
      seen = true;
      animate();
    });
    tileObserver.observe(el);
    const update = (value: number) => {
      if (value === target) return;
      target = value;
      if (seen) animate();
      else write(value);
    };
    return [el.dataset['lfStat'] as keyof SiteStats, update] as const;
  });

  // ----- Live board: rows are built here, so they get the component's style scope attribute.
  const spotlight = root.querySelector<HTMLElement>('#live');
  const head = spotlight?.querySelector('.lf-spotlight__head');
  const empty = spotlight?.querySelector('.lf-empty-inline');
  const liveCount = spotlight?.querySelector('[data-lf-live-count]');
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
    const { featured, others } = liveBoard(channels);
    const key = JSON.stringify([channels.length, featured, others]);
    if (!spotlight || !head || key === boardKey) return;
    boardKey = key;
    const previous = avatars;
    avatars = new Map();
    const avatar = (channel: LiveBoardChannel, px: number) => {
      const id = `${px} ${channel.channelID || channel.channel}`;
      let img = avatars.has(id) ? undefined : previous.get(id);
      if (!img) {
        img = h('img', '') as HTMLImageElement;
        // Decorative (the name follows); `loading` before `src`, so the picture loads lazily.
        const attributes = { alt: '', loading: 'lazy', decoding: 'async', width: px, height: px };
        for (const [name, value] of Object.entries(attributes)) img.setAttribute(name, String(value));
      }
      if (img.getAttribute('src') !== channel.profileImageUrl) img.src = channel.profileImageUrl;
      avatars.set(id, img);
      return img;
    };
    const tags = (channel: LiveBoardChannel, className: string) =>
      h('div', className, ...channel.tags.map((tag) => h('span', TAG_CLASS[tag] ?? '', text.tags[tag])));
    root.classList.toggle('lf--live', channels.length > 0);
    if (liveCount) setText(liveCount, String(channels.length));
    const rows = others.map((channel) =>
      h(
        'div',
        'lf-spotlight__row',
        avatar(channel, ROW_AVATAR_PX),
        h('span', 'lf-spotlight__row-name', channel.channel),
        tags(channel, 'lf-tags lf-tags--sm'),
        h('span', 'lf-spotlight__row-viewers', formatViewers(channel.viewers))
      )
    );
    // Same structure as the template: header, featured card (or the "nobody is live" line), list.
    spotlight.replaceChildren(
      head,
      featured
        ? h(
            'div',
            'lf-spotlight__main',
            avatar(featured, FEATURED_AVATAR_PX),
            h(
              'div',
              '',
              h('p', 'lf-spotlight__name', featured.channel),
              h('p', 'lf-spotlight__meta', `${formatViewers(featured.viewers)} ${text.viewers}`),
              tags(featured, 'lf-tags')
            )
          )
        : (empty ?? ''),
      ...(rows.length > 0 ? [h('div', 'lf-spotlight__list', ...rows)] : [])
    );
  };

  const feed = root.querySelector<HTMLElement>('.lf-feed');
  const showStatus = (status: SiteAnalyticsStatus, text: LandingLabels) => {
    if (!feed) return;
    feed.dataset['lfStatus'] = status;
    setText(feed, text.status[status]);
  };

  let stopBoard: (() => void) | null = null;
  const startBoard = () => {
    const text = labels;
    if (stopBoard || !text) return;
    stopBoard = connectSiteAnalytics({
      snapshot: ({ stats, liveChannels }) => {
        for (const [key, update] of counters) update(stats[key] ?? 0);
        renderBoard(liveChannels, text);
      },
      status: (status) => showStatus(status, text)
    });
  };
  // Give the prerendered controls the first paint. Fetch the live board on
  // the following frame. A background tab need not stream until it is visible.
  let boardFrame = requestAnimationFrame(() => {
    boardFrame = requestAnimationFrame(startBoard);
  });

  // ----- Back/forward cache and same-document history.
  const bootLanguage = readStorage(LANGUAGE_KEY);
  const bootPath = location.pathname;
  window.addEventListener('pagehide', () => {
    // An open stream keeps the page out of the back/forward cache and runs while it is hidden.
    cancelAnimationFrame(boardFrame);
    stopBoard?.();
    stopBoard = null;
  });
  window.addEventListener('pageshow', (event) => {
    if (!event.persisted) return;
    onScroll();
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
